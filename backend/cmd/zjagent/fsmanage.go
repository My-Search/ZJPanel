// Agent 侧文件管理指令：fs_manage（元数据/文本/压缩解压）与 fs_stream（面板↔Agent 大文件流式上传下载）。
//
// 文件管理走 Agent 自有控制/数据通道，不依赖目标机 SSH 密码或私钥：主机改密码、换密钥后
// 终端与文件管理均不受影响。路径约束与文件传输一致（fileRoots 非空时限制在允许根内）。
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"zjpanel/backend/internal/fsops"
)

// fsStreamTicketHeader 面板↔Agent 文件流数据面一次性票据头。
const fsStreamTicketHeader = "X-Fs-Stream-Ticket"

func (c *client) fsManageCmd(p map[string]any) (bool, string) {
	op := strVal(p["op"])
	roots := c.cfg.FileRoots
	okResult := func(v any) (bool, string) {
		b, _ := json.Marshal(v)
		return true, string(b)
	}
	switch op {
	case "list":
		r, err := fsops.List(strVal(p["path"]), roots)
		if err != nil {
			return false, err.Error()
		}
		return okResult(r)
	case "listRoots":
		r, err := fsops.ListRoots(roots)
		if err != nil {
			return false, err.Error()
		}
		return okResult(r)
	case "stat":
		e, err := fsops.Stat(strVal(p["path"]), roots)
		if err != nil {
			return false, err.Error()
		}
		return okResult(map[string]any{"stat": e})
	case "read":
		r, err := fsops.Read(strVal(p["path"]), roots)
		if err != nil {
			return false, err.Error()
		}
		return okResult(map[string]any{"read": r})
	case "write":
		if err := fsops.Write(strVal(p["path"]), strVal(p["content"]), roots); err != nil {
			return false, err.Error()
		}
		return okResult(map[string]any{"ok": true})
	case "mkdir":
		if err := fsops.Mkdir(strVal(p["path"]), roots); err != nil {
			return false, err.Error()
		}
		return okResult(map[string]any{"ok": true})
	case "touch":
		if err := fsops.Touch(strVal(p["path"]), roots); err != nil {
			return false, err.Error()
		}
		return okResult(map[string]any{"ok": true})
	case "rename":
		if err := fsops.Rename(strVal(p["from"]), strVal(p["to"]), roots); err != nil {
			return false, err.Error()
		}
		return okResult(map[string]any{"ok": true})
	case "chmod":
		if err := fsops.Chmod(strVal(p["path"]), strVal(p["mode"]), roots); err != nil {
			return false, err.Error()
		}
		return okResult(map[string]any{"ok": true})
	case "delete":
		paths := make([]string, 0)
		if raw, ok := p["paths"].([]any); ok {
			for _, v := range raw {
				if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
					paths = append(paths, s)
				}
			}
		}
		if err := fsops.Delete(paths, roots); err != nil {
			return false, err.Error()
		}
		return okResult(map[string]any{"ok": true})
	case "compress":
		paths := make([]string, 0)
		if raw, ok := p["paths"].([]any); ok {
			for _, v := range raw {
				if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
					paths = append(paths, s)
				}
			}
		}
		if err := fsops.Compress(paths, strVal(p["format"]), strVal(p["dest"]), roots); err != nil {
			return false, err.Error()
		}
		return okResult(map[string]any{"ok": true})
	case "decompress":
		if err := fsops.Decompress(strVal(p["path"]), strVal(p["destDir"]), roots); err != nil {
			return false, err.Error()
		}
		return okResult(map[string]any{"ok": true})
	default:
		return false, "未知的文件管理操作: " + op
	}
}

// fsStreamCmd 大文件流式传输：同步完成本地打开/临时文件创建校验后立即 ack，
// 后台 goroutine 走面板 HTTP 数据面传输，绝不阻塞控制 WS 指令循环。
//   - mode=push（下载到浏览器）：Agent 读取本地文件 POST 到面板 stream 端点；
//   - mode=pull（浏览器上传到 Agent）：Agent 从面板 stream 端点 GET 拉流写临时文件，收满预期字节后原子 rename。
func (c *client) fsStreamCmd(p map[string]any) (bool, string) {
	id := strVal(p["id"])
	mode := strVal(p["mode"])
	path := strVal(p["path"])
	url := strVal(p["url"])
	ticket := strVal(p["ticket"])
	size := int64(-1)
	if v, exists := p["size"]; exists {
		size = int64Val(v)
	}
	if id == "" || path == "" || url == "" || ticket == "" {
		return false, "缺少 id/path/url/ticket"
	}
	if !strings.HasPrefix(url, "/api/agent/fs-bridge/") {
		return false, "非法的数据面地址"
	}
	if err := validateTransferPath(path, mode == "pull", c.cfg.FileRoots); err != nil {
		return false, err.Error()
	}
	ctx := c.rootCtx
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithCancel(ctx)
	c.transferMu.Lock()
	if c.fsStreams == nil {
		c.fsStreams = map[string]context.CancelFunc{}
	}
	c.fsStreams[id] = cancel
	c.transferMu.Unlock()

	full := strings.TrimRight(c.cfg.Panel, "/") + "/" + strings.TrimLeft(url, "/")
	switch mode {
	case "push":
		f, err := os.Open(path)
		if err != nil {
			cancel()
			c.fsStreamDone(id)
			return false, "无法打开文件: " + err.Error()
		}
		st, err := f.Stat()
		if err != nil || st.IsDir() || !st.Mode().IsRegular() {
			f.Close()
			cancel()
			c.fsStreamDone(id)
			return false, "目标不是可下载的普通文件"
		}
		if size < 0 {
			size = st.Size()
		}
		go func() {
			defer c.fsStreamDone(id)
			defer f.Close()
			defer cancel()
			c.fsStreamPush(ctx, full, ticket, f, size)
		}()
		return true, fmt.Sprintf(`{"size":%d}`, size)
	case "pull":
		if st, err := os.Stat(path); err == nil && st.IsDir() {
			cancel()
			c.fsStreamDone(id)
			return false, "目标路径是目录"
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			cancel()
			c.fsStreamDone(id)
			return false, "创建目标目录失败: " + err.Error()
		}
		tmp, err := os.CreateTemp(filepath.Dir(path), ".zjfs-up-"+id+"-*.part")
		if err != nil {
			cancel()
			c.fsStreamDone(id)
			return false, "创建临时文件失败: " + err.Error()
		}
		go func() {
			defer c.fsStreamDone(id)
			defer cancel()
			c.fsStreamPull(ctx, full, ticket, path, size, tmp)
		}()
		return true, `{"started":true}`
	default:
		cancel()
		c.fsStreamDone(id)
		return false, "未知的传输方向: " + mode
	}
}

func (c *client) fsStreamDone(id string) {
	c.transferMu.Lock()
	if c.fsStreams != nil {
		delete(c.fsStreams, id)
	}
	c.transferMu.Unlock()
}

// fsStreamReport 向面板数据面结果端点回报终态（供 pull 上传结束后面板唤醒浏览器请求）。
func (c *client) fsStreamReport(ctx context.Context, url, ticket string, ok bool, size int64, errMsg string) {
	body, _ := json.Marshal(map[string]any{"ok": ok, "size": size, "error": errMsg})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimRight(c.cfg.Panel, "/")+"/api/agent/fs-bridge/result", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(fsStreamTicketHeader, ticket)
	resp, err := newPanelHTTPClient(0).Do(req)
	if err == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}
}

func (c *client) fsStreamPush(ctx context.Context, full, ticket string, f *os.File, size int64) {
	errMsg := ""
	defer func() {
		c.fsStreamReport(context.Background(), full, ticket, errMsg == "", size, errMsg)
	}()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, full, io.LimitReader(f, size))
	if err != nil {
		errMsg = err.Error()
		return
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set(fsStreamTicketHeader, ticket)
	resp, err := panelStreamHTTPClient().Do(req)
	if err != nil {
		errMsg = "推送文件流失败: " + err.Error()
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		errMsg = fmt.Sprintf("面板接收文件流返回 HTTP %d", resp.StatusCode)
	}
}

func (c *client) fsStreamPull(ctx context.Context, full, ticket, dest string, size int64, tmp *os.File) {
	tmpName := tmp.Name()
	okFlag, errMsg := false, ""
	written := int64(0)
	defer func() {
		_ = tmp.Close()
		if !okFlag {
			_ = os.Remove(tmpName)
		}
		c.fsStreamReport(context.Background(), full, ticket, okFlag, written, errMsg)
	}()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, full, nil)
	if err != nil {
		errMsg = err.Error()
		return
	}
	req.Header.Set(fsStreamTicketHeader, ticket)
	resp, err := panelStreamHTTPClient().Do(req)
	if err != nil {
		errMsg = "拉取文件流失败: " + err.Error()
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		errMsg = fmt.Sprintf("面板下发文件流返回 HTTP %d", resp.StatusCode)
		return
	}
	var rdr io.Reader = resp.Body
	if size >= 0 {
		rdr = io.LimitReader(resp.Body, size+1)
	}
	written, err = io.Copy(tmp, rdr)
	if err != nil {
		errMsg = "写入临时文件失败: " + err.Error()
		return
	}
	if size >= 0 && written != size {
		errMsg = fmt.Sprintf("文件流不完整：收到 %d 字节，预期 %d 字节", written, size)
		return
	}
	if err := tmp.Sync(); err != nil {
		errMsg = "落盘失败: " + err.Error()
		return
	}
	if err := tmp.Close(); err != nil {
		errMsg = "关闭临时文件失败: " + err.Error()
		return
	}
	if err := os.Rename(tmpName, dest); err != nil {
		errMsg = "替换目标文件失败: " + err.Error()
		return
	}
	okFlag = true
}
