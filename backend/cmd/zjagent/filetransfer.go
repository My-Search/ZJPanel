// 主机间文件传输的 Agent 数据面。
//
// 大文件不经过控制 WS：源 Agent 向面板 POST 文件流，目标 Agent 从面板 GET；
// 面板用 io.Pipe 对接两侧，不落盘。控制 WS 只传完成/校验结果。
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const transferTicketHeader = "X-Transfer-Ticket"

type transferSinkSession struct {
	id     string
	dest   string
	temp   string
	over   bool
	isDir  bool
	mode   os.FileMode
	commit chan string // "commit" | "abort"
	result chan transferResult
}

type transferResult struct {
	ok  bool
	out string
}

func (c *client) transferSourceCmd(p map[string]any) (bool, string) {
	id := strVal(p["id"])
	path := strVal(p["path"])
	url := strVal(p["url"])
	ticket := strVal(p["ticket"])
	maxBytes := int64Val(p["maxBytes"])
	if id == "" || path == "" || url == "" || ticket == "" {
		return false, "缺少 id/path/url/ticket"
	}
	if err := validateTransferPath(path, false, c.cfg.FileRoots); err != nil {
		return false, err.Error()
	}
	st, err := os.Stat(path)
	if err != nil {
		return false, "源路径不可用: " + err.Error()
	}
	maxBytes = effectiveMaxBytes(c.cfg, maxBytes)
	if st.IsDir() {
		return c.startDirSource(id, path, url, ticket, maxBytes)
	}
	if !st.Mode().IsRegular() {
		return false, "源路径既不是普通文件也不是目录"
	}
	if st.Size() > maxBytes {
		return false, fmt.Sprintf("文件超过传输上限（%d 字节 > %d）", st.Size(), maxBytes)
	}
	cancelRoot := c.rootCtx
	if cancelRoot == nil {
		cancelRoot = context.Background()
	}
	ctx, cancel := context.WithCancel(cancelRoot)
	c.transferMu.Lock()
	if c.sources == nil {
		c.sources = map[string]context.CancelFunc{}
	}
	c.sources[id] = cancel
	c.transferMu.Unlock()

	size := st.Size()
	mode := int64(st.Mode().Perm())
	go c.runSource(ctx, id, path, url, ticket, size, maxBytes, cancel)

	out, _ := json.Marshal(map[string]any{
		"size": size, "mode": mode, "name": baseNameAny(path),
	})
	return true, string(out)
}

// startDirSource 目录源：先预扫描（拿到精确总字节数给面板做 Content-Length 与进度），
// 再异步按帧流上传。
func (c *client) startDirSource(id, path, url, ticket string, maxBytes int64) (bool, string) {
	entries, size, skipped, err := scanTransferDir(path, maxBytes)
	if err != nil {
		return false, err.Error()
	}
	cancelRoot := c.rootCtx
	if cancelRoot == nil {
		cancelRoot = context.Background()
	}
	ctx, cancel := context.WithCancel(cancelRoot)
	c.transferMu.Lock()
	if c.sources == nil {
		c.sources = map[string]context.CancelFunc{}
	}
	c.sources[id] = cancel
	c.transferMu.Unlock()

	go c.runDirSource(ctx, id, path, url, ticket, entries, size, cancel)
	out, _ := json.Marshal(map[string]any{
		"size": size, "mode": 0, "name": baseNameAny(path), "isDir": true, "skipped": skipped,
	})
	return true, string(out)
}

// baseNameAny 跨平台取文件名：filepath.Base 只认当前 OS 的分隔符，
// Windows 源 → Linux 目标时 "D:\a\b.txt" 在 Linux Agent 上会原样返回整串路径。
// 这里两种分隔符都切，确保目标端拿到的是纯文件名。
func baseNameAny(p string) string {
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		p = p[i+1:]
	}
	p = strings.TrimSpace(p)
	if p == "" || p == "." || p == ".." {
		return "file"
	}
	return p
}

func (c *client) runSource(ctx context.Context, id, path, url, ticket string, size, maxBytes int64, cancel context.CancelFunc) {
	defer cancel()
	defer func() {
		c.transferMu.Lock()
		delete(c.sources, id)
		c.transferMu.Unlock()
	}()
	f, err := os.Open(path)
	if err != nil {
		c.reportTransfer(id, "source", "error", 0, "", err.Error())
		return
	}
	defer f.Close()

	full := strings.TrimRight(c.cfg.Panel, "/") + "/" + strings.TrimLeft(url, "/")
	hasher := sha256.New()
	body := io.TeeReader(io.LimitReader(f, size), hasher)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, full, body)
	if err != nil {
		c.reportTransfer(id, "source", "error", 0, "", err.Error())
		return
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set(transferTicketHeader, ticket)
	// 数据面两个方向都用长连接客户端：不限制响应头等待时间。
	resp, err := panelStreamHTTPClient().Do(req)
	if err != nil {
		c.reportTransfer(id, "source", "error", 0, "", "上传失败: "+err.Error())
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		c.reportTransfer(id, "source", "error", 0, "", fmt.Sprintf("面板返回 HTTP %d", resp.StatusCode))
		return
	}
	c.reportTransfer(id, "source", "done", size, hex.EncodeToString(hasher.Sum(nil)), "")
}

func (c *client) transferSinkCmd(p map[string]any) (bool, string) {
	id := strVal(p["id"])
	path := strVal(p["path"])
	name := strVal(p["name"])
	url := strVal(p["url"])
	ticket := strVal(p["ticket"])
	overwrite := boolVal(p["overwrite"])
	maxBytes := int64Val(p["maxBytes"])
	isDir := boolVal(p["isDir"])
	if id == "" || path == "" || url == "" || ticket == "" {
		return false, "缺少 id/path/url/ticket"
	}
	mode := os.FileMode(int64Val(p["mode"]))
	maxBytes = effectiveMaxBytes(c.cfg, maxBytes)
	if isDir {
		return c.startDirSink(id, path, name, url, ticket, overwrite, maxBytes)
	}
	dest, err := resolveSinkPath(path, name)
	if err != nil {
		return false, err.Error()
	}
	if err := validateTransferPath(dest, true, c.cfg.FileRoots); err != nil {
		return false, err.Error()
	}
	if st, err := os.Stat(dest); err == nil {
		if st.IsDir() {
			return false, "目标路径是目录，且无法追加文件名"
		}
		if !overwrite {
			return false, "目标文件已存在（未勾选允许覆盖）"
		}
	}
	if dir := filepath.Dir(dest); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return false, "创建目标目录失败: " + err.Error()
		}
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".zjagent-"+id+"-*.part")
	if err != nil {
		return false, "创建临时文件失败: " + err.Error()
	}
	sess := &transferSinkSession{
		id: id, dest: dest, temp: tmp.Name(), over: overwrite, mode: mode,
		commit: make(chan string, 1), result: make(chan transferResult, 1),
	}
	c.transferMu.Lock()
	if c.sinks == nil {
		c.sinks = map[string]*transferSinkSession{}
	}
	c.sinks[id] = sess
	c.transferMu.Unlock()

	ctx := c.rootCtx
	if ctx == nil {
		ctx = context.Background()
	}
	go c.runSink(ctx, sess, url, ticket, maxBytes, tmp)
	out, _ := json.Marshal(map[string]any{"path": dest})
	return true, string(out)
}

func (c *client) runSink(ctx context.Context, sess *transferSinkSession, url, ticket string, maxBytes int64, tmp *os.File) {
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(sess.temp)
		c.transferMu.Lock()
		if c.sinks[sess.id] == sess {
			delete(c.sinks, sess.id)
		}
		c.transferMu.Unlock()
	}
	full := strings.TrimRight(c.cfg.Panel, "/") + "/" + strings.TrimLeft(url, "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, full, nil)
	if err != nil {
		cleanup()
		c.reportTransfer(sess.id, "sink", "error", 0, "", err.Error())
		return
	}
	req.Header.Set(transferTicketHeader, ticket)
	// 数据面两个方向都用长连接客户端：不限制响应头等待时间。
	resp, err := panelStreamHTTPClient().Do(req)
	if err != nil {
		cleanup()
		c.reportTransfer(sess.id, "sink", "error", 0, "", "下载失败: "+err.Error())
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		cleanup()
		c.reportTransfer(sess.id, "sink", "error", 0, "", fmt.Sprintf("面板返回 HTTP %d", resp.StatusCode))
		return
	}
	hasher := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, hasher), io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		cleanup()
		c.reportTransfer(sess.id, "sink", "error", n, "", "写入失败: "+err.Error())
		return
	}
	if n > maxBytes {
		cleanup()
		c.reportTransfer(sess.id, "sink", "error", n, "", "文件超过传输上限")
		return
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		c.reportTransfer(sess.id, "sink", "error", n, "", "落盘失败: "+err.Error())
		return
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		c.reportTransfer(sess.id, "sink", "error", n, "", "关闭临时文件失败: "+err.Error())
		return
	}
	sum := hex.EncodeToString(hasher.Sum(nil))
	c.reportTransfer(sess.id, "sink", "staged", n, sum, "")

	select {
	case action := <-sess.commit:
		if action != "commit" {
			_ = os.Remove(sess.temp)
			c.removeSink(sess.id, sess)
			c.reportTransfer(sess.id, "sink", "aborted", n, sum, "")
			sess.result <- transferResult{true, "已取消"}
			return
		}
		if !sess.over {
			if _, err := os.Stat(sess.dest); err == nil {
				_ = os.Remove(sess.temp)
				c.removeSink(sess.id, sess)
				sess.result <- transferResult{false, "目标文件已存在（未勾选允许覆盖）"}
				c.reportTransfer(sess.id, "sink", "error", n, sum, "目标文件已存在")
				return
			}
		}
		if err := os.Rename(sess.temp, sess.dest); err != nil {
			_ = os.Remove(sess.temp)
			c.removeSink(sess.id, sess)
			sess.result <- transferResult{false, "落盘失败: " + err.Error()}
			c.reportTransfer(sess.id, "sink", "error", n, sum, "落盘失败: "+err.Error())
			return
		}
		if sess.mode != 0 {
			_ = os.Chmod(sess.dest, sess.mode)
		}
		c.removeSink(sess.id, sess)
		sess.result <- transferResult{true, "已落盘"}
		c.reportTransfer(sess.id, "sink", "committed", n, sum, "")
	case <-time.After(2 * time.Minute):
		_ = os.Remove(sess.temp)
		c.removeSink(sess.id, sess)
		c.reportTransfer(sess.id, "sink", "error", n, sum, "等待提交超时")
		sess.result <- transferResult{false, "等待提交超时"}
	case <-ctx.Done():
		_ = os.Remove(sess.temp)
		c.removeSink(sess.id, sess)
		c.reportTransfer(sess.id, "sink", "error", n, sum, "连接关闭")
	}
}

func (c *client) transferCommitCmd(p map[string]any) (bool, string) {
	return c.finishSink(strVal(p["id"]), "commit")
}

func (c *client) transferAbortCmd(p map[string]any) (bool, string) {
	id := strVal(p["id"])
	c.transferMu.Lock()
	if cancel, ok := c.sources[id]; ok {
		delete(c.sources, id)
		c.transferMu.Unlock()
		cancel()
		return true, "已取消源端上传"
	}
	c.transferMu.Unlock()
	return c.finishSink(id, "abort")
}

func (c *client) finishSink(id, action string) (bool, string) {
	if id == "" {
		return false, "缺少 transferId"
	}
	c.transferMu.Lock()
	sess := c.sinks[id]
	c.transferMu.Unlock()
	if sess == nil {
		return false, "目标端没有等待提交的传输"
	}
	select {
	case sess.commit <- action:
	case <-time.After(2 * time.Second):
		return false, "传输已结束"
	}
	select {
	case res := <-sess.result:
		return res.ok, res.out
	case <-time.After(30 * time.Second):
		return false, "等待落盘超时"
	}
}

func (c *client) removeSink(id string, sess *transferSinkSession) {
	c.transferMu.Lock()
	if c.sinks[id] == sess {
		delete(c.sinks, id)
	}
	c.transferMu.Unlock()
}

func (c *client) reportTransfer(id, role, phase string, bytes int64, sha, errMsg string) {
	tr := map[string]any{"id": id, "role": role, "phase": phase, "bytes": bytes}
	if sha != "" {
		tr["sha256"] = sha
	}
	if errMsg != "" {
		tr["error"] = errMsg
	}
	_ = c.send(map[string]any{"type": "transfer", "transfer": tr})
}

// ---- 路径与参数 ----

func defaultMaxTransferBytes() int64 { return 10 << 30 }

// effectiveMaxBytes 面板指令上限与本地配置上限取更严格者；都未配置时用 10GB。
func effectiveMaxBytes(cfg config, requested int64) int64 {
	max := requested
	if cfg.MaxTransferBytes > 0 && (max <= 0 || max > cfg.MaxTransferBytes) {
		max = cfg.MaxTransferBytes
	}
	if max <= 0 {
		max = defaultMaxTransferBytes()
	}
	return max
}

func validateTransferPath(p string, forWrite bool, roots []string) error {
	p = strings.TrimSpace(p)
	if p == "" {
		return fmt.Errorf("路径不能为空")
	}
	if !filepath.IsAbs(p) {
		return fmt.Errorf("必须使用绝对路径")
	}
	clean := filepath.Clean(p)
	if len(roots) == 0 {
		return nil
	}
	check := clean
	if forWrite {
		check = filepath.Dir(check)
	}
	check = evalExisting(check)
	for _, root := range roots {
		root = evalExisting(filepath.Clean(root))
		rel, err := filepath.Rel(root, check)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			return nil
		}
	}
	return fmt.Errorf("路径不在允许的文件根目录内")
}

func evalExisting(p string) string {
	if v, err := filepath.EvalSymlinks(p); err == nil {
		return v
	}
	return p
}

func resolveSinkPath(dest, name string) (string, error) {
	dest = strings.TrimSpace(dest)
	if dest == "" {
		return "", fmt.Errorf("目标路径不能为空")
	}
	if !filepath.IsAbs(dest) {
		return "", fmt.Errorf("目标路径必须是绝对路径")
	}
	// 目标端也要按两种分隔符切：源是 Windows、目标可能是 Linux（反之亦然），
	// 只切本机分隔符会把 "a\b.txt" 当整个文件名写进目录。
	name = baseNameAny(name)
	if name == "" || name == "." || name == ".." || name == string(os.PathSeparator) {
		return "", fmt.Errorf("缺少源文件名")
	}
	if st, err := os.Stat(dest); err == nil && st.IsDir() {
		return filepath.Join(dest, name), nil
	}
	if strings.HasSuffix(dest, string(os.PathSeparator)) || strings.HasSuffix(dest, "/") || strings.HasSuffix(dest, `\`) {
		return filepath.Join(dest, name), nil
	}
	return dest, nil
}

func strVal(v any) string {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func int64Val(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case int64:
		return x
	case int:
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	case string:
		n, _ := strconv.ParseInt(x, 10, 64)
		return n
	}
	return 0
}

func boolVal(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x == "1" || strings.EqualFold(x, "true")
	}
	return false
}
