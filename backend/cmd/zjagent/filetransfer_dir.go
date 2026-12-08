// 目录传输：把整个目录按「帧流」打包进同一条 HTTP 数据流。
//
// 数据面复用单文件传输的通道（源 Agent POST → 面板 io.Pipe → 目标 Agent GET），
// 只是把文件内容换成自描述帧，面板仍然只做字节中转、不落盘、不解析内容。
//
// 帧格式（每帧 = 一行 JSON 头 + 可选原始负载）：
//
//	{"path":"a/b.txt","size":123,"mode":420}\n<123 字节内容>
//	{"path":"a","dir":true,"mode":493}\n
//	{"end":true}\n
//
// path 一律用 / 分隔；空 path 表示源目录自身（只携带根目录权限）。
// 源端与目标端都对整条字节流算 SHA256，沿用单文件传输的校验与 commit 语义：
// 目标端先写同目录暂存目录，校验通过后原子 rename 成最终目录。
package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

const (
	// transferDirMaxEntries 目录条目上限：防止误选 / 这类超大目录把面板和目标端拖死。
	transferDirMaxEntries = 200000
	// transferDirHeaderMax 单帧 JSON 头上限，防止对端发超长行打爆内存。
	transferDirHeaderMax = 4096
)

// dirFrame 目录流的帧头。
type dirFrame struct {
	Path string `json:"path,omitempty"`
	Dir  bool   `json:"dir,omitempty"`
	Size int64  `json:"size,omitempty"`
	Mode int64  `json:"mode,omitempty"`
	End  bool   `json:"end,omitempty"`
}

// transferDirEntry 扫描结果：帧头预先序列化，保证「统计的字节数」与「实际写出的字节数」完全一致。
type transferDirEntry struct {
	rel  string // 相对源根的路径（/ 分隔），根自身为空
	hdr  []byte
	dir  bool
	size int64
}

// scanTransferDir 预扫描目录，返回按字典序遍历的帧列表与整条流的总字节数。
// 符号链接与非常规文件（设备、FIFO 等）跳过并计数，避免跨主机传出无意义条目。
func scanTransferDir(root string, maxBytes int64) ([]transferDirEntry, int64, int, error) {
	info, err := os.Stat(root)
	if err != nil {
		return nil, 0, 0, err
	}
	if !info.IsDir() {
		return nil, 0, 0, fmt.Errorf("源路径不是目录")
	}
	rootHdr, err := json.Marshal(dirFrame{Dir: true, Mode: int64(info.Mode().Perm())})
	if err != nil {
		return nil, 0, 0, err
	}
	endHdr, err := json.Marshal(dirFrame{End: true})
	if err != nil {
		return nil, 0, 0, err
	}
	entries := make([]transferDirEntry, 0, 32)
	entries = append(entries, transferDirEntry{hdr: rootHdr, dir: true})
	total := int64(len(rootHdr) + 1)
	skipped := 0

	walkErr := filepath.WalkDir(root, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if p == root {
			return nil
		}
		if len(entries) >= transferDirMaxEntries {
			return fmt.Errorf("目录条目过多（超过 %d 项），请改用压缩包传输", transferDirMaxEntries)
		}
		// 符号链接不跟随：可能指向目录外，也可能造成环。
		if d.Type()&fs.ModeSymlink != 0 {
			skipped++
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			skipped++
			return nil
		}
		fi, ierr := d.Info()
		if ierr != nil {
			skipped++
			return nil
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			hdr, merr := json.Marshal(dirFrame{Path: rel, Dir: true, Mode: int64(fi.Mode().Perm())})
			if merr != nil {
				return merr
			}
			entries = append(entries, transferDirEntry{rel: rel, hdr: hdr, dir: true})
			total += int64(len(hdr) + 1)
			return nil
		}
		if !fi.Mode().IsRegular() {
			skipped++
			return nil
		}
		hdr, merr := json.Marshal(dirFrame{Path: rel, Size: fi.Size(), Mode: int64(fi.Mode().Perm())})
		if merr != nil {
			return merr
		}
		total += int64(len(hdr)+1) + fi.Size()
		if total > maxBytes {
			return fmt.Errorf("目录总大小超过传输上限（%d 字节）", maxBytes)
		}
		entries = append(entries, transferDirEntry{rel: rel, hdr: hdr, size: fi.Size()})
		return nil
	})
	if walkErr != nil {
		return nil, 0, 0, walkErr
	}
	total += int64(len(endHdr) + 1)
	entries = append(entries, transferDirEntry{hdr: endHdr})
	return entries, total, skipped, nil
}

// writeDirFrames 按扫描结果写出全部帧。文件在扫描后被改动（变大/变小）会直接报错，
// 而不是把内容截断后当成成功。
func writeDirFrames(w io.Writer, root string, entries []transferDirEntry) error {
	buf := bufio.NewWriterSize(w, 256<<10)
	for _, e := range entries {
		if _, err := buf.Write(e.hdr); err != nil {
			return err
		}
		if err := buf.WriteByte('\n'); err != nil {
			return err
		}
		// 目录帧、结束帧与空文件都没有负载。
		if e.dir || e.size == 0 {
			continue
		}
		f, err := os.Open(filepath.Join(root, filepath.FromSlash(e.rel)))
		if err != nil {
			return fmt.Errorf("读取源文件 %s 失败: %w", e.rel, err)
		}
		n, cerr := io.Copy(buf, io.LimitReader(f, e.size))
		_ = f.Close()
		if cerr != nil {
			return fmt.Errorf("读取源文件 %s 失败: %w", e.rel, cerr)
		}
		if n != e.size {
			return fmt.Errorf("文件 %s 在传输过程中被修改（预期 %d 字节，实际 %d）", e.rel, e.size, n)
		}
	}
	return buf.Flush()
}

// safeRelPath 把帧里的相对路径转成本机路径，并挡掉绝对路径与 .. 穿越。
func safeRelPath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", nil
	}
	if strings.ContainsRune(p, 0) {
		return "", fmt.Errorf("路径包含非法字符")
	}
	clean := path.Clean(strings.ReplaceAll(p, `\`, "/"))
	if clean == "." {
		return "", nil
	}
	if strings.HasPrefix(clean, "/") || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("非法的相对路径: %s", p)
	}
	local := filepath.FromSlash(clean)
	if filepath.VolumeName(local) != "" {
		return "", fmt.Errorf("非法的相对路径: %s", p)
	}
	// Windows 盘符在非 Windows 目标上不会被 VolumeName 识别，单独挡掉，
	// 否则 "C:\a\b" 会变成暂存目录里一个叫 "C:" 的怪目录。
	if len(clean) >= 2 && clean[1] == ':' {
		return "", fmt.Errorf("非法的相对路径: %s", p)
	}
	return local, nil
}

// runDirSource 源端把目录帧流推给面板。与单文件一致：整个流算 SHA256，结束时上报 done。
func (c *client) runDirSource(ctx context.Context, id, root, url, ticket string, entries []transferDirEntry, size int64, cancel context.CancelFunc) {
	defer cancel()
	defer func() {
		c.transferMu.Lock()
		delete(c.sources, id)
		c.transferMu.Unlock()
	}()
	pr, pw := io.Pipe()
	// 出错提前返回时解除写端阻塞。
	defer pr.CloseWithError(context.Canceled)
	go func() {
		_ = pw.CloseWithError(writeDirFrames(pw, root, entries))
	}()

	full := strings.TrimRight(c.cfg.Panel, "/") + "/" + strings.TrimLeft(url, "/")
	hasher := sha256.New()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, full, io.TeeReader(pr, hasher))
	if err != nil {
		c.reportTransfer(id, "source", "error", 0, "", err.Error())
		return
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set(transferTicketHeader, ticket)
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

// resolveSinkDirPath 目标端解析最终目录路径，语义与 resolveSinkPath 对齐：
// 目标是已存在目录或以分隔符结尾 → 追加源目录名；否则把目标路径本身当最终目录。
func resolveSinkDirPath(dest, name string) (string, error) {
	dest = strings.TrimSpace(dest)
	if dest == "" {
		return "", fmt.Errorf("目标路径不能为空")
	}
	if !filepath.IsAbs(dest) {
		return "", fmt.Errorf("目标路径必须是绝对路径")
	}
	name = baseNameAny(name)
	if name == "" || name == "." || name == ".." || name == string(os.PathSeparator) {
		name = "dir"
	}
	if st, err := os.Stat(dest); err == nil && st.IsDir() {
		return filepath.Join(dest, name), nil
	}
	if strings.HasSuffix(dest, string(os.PathSeparator)) || strings.HasSuffix(dest, "/") || strings.HasSuffix(dest, `\`) {
		return filepath.Join(dest, name), nil
	}
	return dest, nil
}

// startDirSink 目标端准备暂存目录并发起下载。暂存目录与最终目录同父级，
// 提交时用 rename 原子生效；覆盖时先删旧目录再 rename（不可原子替换目录）。
func (c *client) startDirSink(id, destPath, name, url, ticket string, overwrite bool, maxBytes int64) (bool, string) {
	dest, err := resolveSinkDirPath(destPath, name)
	if err != nil {
		return false, err.Error()
	}
	if err := validateTransferPath(dest, true, c.cfg.FileRoots); err != nil {
		return false, err.Error()
	}
	// 目录自身可能已存在：再按「自身路径」校验一次，避免 fileRoots 只覆盖父级的漏洞。
	if err := validateTransferPath(dest, false, c.cfg.FileRoots); err != nil {
		return false, err.Error()
	}
	if st, err := os.Stat(dest); err == nil {
		if !st.IsDir() {
			return false, "目标路径已存在且不是目录"
		}
		if !overwrite {
			return false, "目标目录已存在（未勾选允许覆盖）"
		}
	}
	parent := filepath.Dir(dest)
	if parent != "" && parent != "." {
		if err := os.MkdirAll(parent, 0o755); err != nil {
			return false, "创建目标目录失败: " + err.Error()
		}
	}
	temp, err := os.MkdirTemp(parent, ".zjagent-"+id+"-*.part")
	if err != nil {
		return false, "创建暂存目录失败: " + err.Error()
	}
	sess := &transferSinkSession{
		id: id, dest: dest, temp: temp, over: overwrite, isDir: true,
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
	go c.runDirSink(ctx, sess, url, ticket, maxBytes)
	out, _ := json.Marshal(map[string]any{"path": dest, "isDir": true})
	return true, string(out)
}

// runDirSink 目标端边收边落盘到暂存目录，收到 end 帧后上报 staged，等待 commit。
func (c *client) runDirSink(ctx context.Context, sess *transferSinkSession, url, ticket string, maxBytes int64) {
	cleanup := func() {
		_ = os.RemoveAll(sess.temp)
		c.removeSink(sess.id, sess)
	}
	full := strings.TrimRight(c.cfg.Panel, "/") + "/" + strings.TrimLeft(url, "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, full, nil)
	if err != nil {
		cleanup()
		c.reportTransfer(sess.id, "sink", "error", 0, "", err.Error())
		return
	}
	req.Header.Set(transferTicketHeader, ticket)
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

	// 计数器包在最内层：统计的正是「数据面收到的字节」，与源端上报的总字节可直接比对。
	counter := &countingReader{r: resp.Body}
	hasher := sha256.New()
	br := bufio.NewReaderSize(io.TeeReader(counter, hasher), 256<<10)
	fail := func(msg string) {
		cleanup()
		c.reportTransfer(sess.id, "sink", "error", counter.n, "", msg)
	}
	var payload int64
	// 目录权限延后回填：源目录可能是只读（0555），边收边 Chmod 会让后续子文件写不进去。
	type dirMode struct {
		path string
		mode os.FileMode
	}
	var dirModes []dirMode
	for {
		line, rerr := readFrameHeader(br)
		if rerr != nil {
			fail("读取目录流失败: " + rerr.Error())
			return
		}
		var fr dirFrame
		if err := json.Unmarshal(line, &fr); err != nil {
			fail("目录流帧头解析失败: " + err.Error())
			return
		}
		if fr.End {
			break
		}
		rel, perr := safeRelPath(fr.Path)
		if perr != nil {
			fail(perr.Error())
			return
		}
		if fr.Dir {
			dir := sess.temp
			if rel != "" {
				dir = filepath.Join(sess.temp, rel)
			}
			if err := os.MkdirAll(dir, 0o755); err != nil {
				fail("创建目录失败: " + err.Error())
				return
			}
			if fr.Mode != 0 {
				dirModes = append(dirModes, dirMode{path: dir, mode: os.FileMode(fr.Mode)})
			}
			continue
		}
		if rel == "" {
			fail("目录流缺少文件路径")
			return
		}
		if fr.Size < 0 {
			fail("目录流文件大小非法")
			return
		}
		dest := filepath.Join(sess.temp, rel)
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			fail("创建目录失败: " + err.Error())
			return
		}
		f, oerr := os.OpenFile(dest, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
		if oerr != nil {
			fail("创建文件失败: " + oerr.Error())
			return
		}
		n, werr := io.CopyN(f, br, fr.Size)
		cerr := f.Close()
		if werr != nil {
			fail(fmt.Sprintf("写入 %s 失败: %v", fr.Path, werr))
			return
		}
		if cerr != nil {
			fail(fmt.Sprintf("写入 %s 失败: %v", fr.Path, cerr))
			return
		}
		payload += n
		if payload > maxBytes {
			fail("目录总大小超过传输上限")
			return
		}
		if fr.Mode != 0 {
			_ = os.Chmod(dest, os.FileMode(fr.Mode))
		}
	}
	// end 帧之后不应再有内容，读空以保证 SHA 覆盖整条流、并与源端字节数一致。
	if _, err := io.Copy(io.Discard, br); err != nil {
		fail("读取目录流失败: " + err.Error())
		return
	}
	// 全部内容落盘后再回填目录权限，从深到浅，避免父目录先变只读影响子项。
	for i := len(dirModes) - 1; i >= 0; i-- {
		_ = os.Chmod(dirModes[i].path, dirModes[i].mode)
	}
	total := counter.n
	sum := hex.EncodeToString(hasher.Sum(nil))
	c.reportTransfer(sess.id, "sink", "staged", total, sum, "")

	select {
	case action := <-sess.commit:
		if action != "commit" {
			cleanup()
			c.reportTransfer(sess.id, "sink", "aborted", total, sum, "")
			sess.result <- transferResult{true, "已取消"}
			return
		}
		if st, err := os.Stat(sess.dest); err == nil {
			if !sess.over {
				cleanup()
				sess.result <- transferResult{false, "目标目录已存在（未勾选允许覆盖）"}
				c.reportTransfer(sess.id, "sink", "error", total, sum, "目标目录已存在")
				return
			}
			if !st.IsDir() {
				cleanup()
				sess.result <- transferResult{false, "目标路径已存在且不是目录"}
				c.reportTransfer(sess.id, "sink", "error", total, sum, "目标路径已存在且不是目录")
				return
			}
			if err := os.RemoveAll(sess.dest); err != nil {
				cleanup()
				sess.result <- transferResult{false, "清理旧目标目录失败: " + err.Error()}
				c.reportTransfer(sess.id, "sink", "error", total, sum, "清理旧目标目录失败: "+err.Error())
				return
			}
		}
		if err := os.Rename(sess.temp, sess.dest); err != nil {
			cleanup()
			sess.result <- transferResult{false, "落盘失败: " + err.Error()}
			c.reportTransfer(sess.id, "sink", "error", total, sum, "落盘失败: "+err.Error())
			return
		}
		c.removeSink(sess.id, sess)
		sess.result <- transferResult{true, "已落盘"}
		c.reportTransfer(sess.id, "sink", "committed", total, sum, "")
	case <-time.After(2 * time.Minute):
		cleanup()
		c.reportTransfer(sess.id, "sink", "error", total, sum, "等待提交超时")
		sess.result <- transferResult{false, "等待提交超时"}
	case <-ctx.Done():
		cleanup()
		c.reportTransfer(sess.id, "sink", "error", total, sum, "连接关闭")
	}
}

// readFrameHeader 读一行帧头（不含换行），长度上限 transferDirHeaderMax。
// 不用 ReadBytes：对端发一条没有换行的超长"帧头"时它会一直往内存里堆。
func readFrameHeader(br *bufio.Reader) ([]byte, error) {
	buf := make([]byte, 0, 128)
	for {
		b, err := br.ReadByte()
		if err != nil {
			return nil, err
		}
		if b == '\n' {
			return buf, nil
		}
		if len(buf) >= transferDirHeaderMax {
			return nil, fmt.Errorf("目录流帧头过长（超过 %d 字节）", transferDirHeaderMax)
		}
		buf = append(buf, b)
	}
}

// countingReader 统计实际从数据面读取的字节数（含帧头），用于与源端上报的总字节比对。
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}
