// Agent 侧文件内容读写（fs_read / fs_write）。
//
// 供面板「AI 运维智能体」的 read_file / write_file / edit_file 在 Agent 托管主机
// （没有 SSH 凭据、authType=none）上使用；与 fs_list 共用 fileRoots 约束。
//
// 控制 WS 单条消息有大小上限，所以单次读写限制在 fsFileMaxBytes 以内：
// 更大的文件请走跨主机文件传输，或用 host_exec（仅配置了 SSH 凭据的主机）。
package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"zjpanel/backend/internal/fsrange"
)

// fsFileMaxBytes 旧通道（整文件读取）的单次上限：base64 编码后消息体积约 4/3 倍，
// 面板与 Agent 两侧的控制 WS 读取上限同步放宽到 16MB。
// 新窗口通道（mode=window）不受此限制：文件再大也只传窗口字节。
const fsFileMaxBytes = 8 << 20

// fsReadCmd 读取文件内容 / 元信息，三种模式：
//   - mode=stat：只返回 {size,isDir}，用来判断目录/大小而不搬文件；
//   - mode=window：按 offsetBytes / tailLines / lineOffset 读取字节窗口，返回
//     {size,offset,truncated,content(base64)}，文件多大都只传窗口；
//   - 其它（旧面板）：读取文件开头，受 fsFileMaxBytes 限制，返回 {size,content}。
func (c *client) fsReadCmd(p map[string]any) (bool, string) {
	path := strVal(p["path"])
	if path == "" {
		return false, "缺少 path"
	}
	if err := validateTransferPath(path, false, c.cfg.FileRoots); err != nil {
		return false, err.Error()
	}
	st, err := os.Stat(path)
	if err != nil {
		return false, "无法读取文件: " + err.Error()
	}
	if st.IsDir() {
		out, _ := json.Marshal(map[string]any{"size": st.Size(), "isDir": true})
		return true, string(out)
	}
	if !st.Mode().IsRegular() {
		return false, "目标不是普通文件"
	}
	switch strVal(p["mode"]) {
	case "stat":
		out, _ := json.Marshal(map[string]any{"size": st.Size()})
		return true, string(out)
	case "window":
		return c.fsReadWindow(path, st.Size(), p)
	}
	if st.Size() > fsFileMaxBytes {
		return false, fmt.Sprintf("文件超过 %dMB，请用跨主机文件传输或 host_exec 处理", fsFileMaxBytes>>20)
	}
	limit := int64Val(p["maxBytes"])
	if limit <= 0 || limit > fsFileMaxBytes {
		limit = fsFileMaxBytes
	}
	f, err := os.Open(path)
	if err != nil {
		return false, "无法读取文件: " + err.Error()
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return false, "读取失败: " + err.Error()
	}
	if int64(len(data)) > limit {
		data = data[:limit]
	}
	out, _ := json.Marshal(map[string]any{
		"size":    st.Size(),
		"content": base64.StdEncoding.EncodeToString(data),
	})
	return true, string(out)
}

// fsReadWindow 按字节窗口读取：位移计算与面板侧共用 internal/fsrange，
// 保证两边对 tail/行游标/字节游标的语义一致。
func (c *client) fsReadWindow(path string, size int64, p map[string]any) (bool, string) {
	f, err := os.Open(path)
	if err != nil {
		return false, "无法读取文件: " + err.Error()
	}
	defer f.Close()
	req := fsrange.Request{
		StartByte:  int64Val(p["offsetBytes"]),
		MaxBytes:   fsrange.NormalizeMaxBytes(int(int64Val(p["maxBytes"]))),
		TailLines:  int(int64Val(p["tailLines"])),
		LineOffset: int(int64Val(p["lineOffset"])),
	}
	start, err := fsrange.Resolve(f, size, req)
	if err != nil {
		return false, err.Error()
	}
	data, err := fsrange.Read(f, size, start, req.MaxBytes)
	if err != nil {
		return false, "读取失败: " + err.Error()
	}
	out, _ := json.Marshal(map[string]any{
		"size":      size,
		"offset":    start,
		"truncated": start+int64(len(data)) < size,
		"content":   base64.StdEncoding.EncodeToString(data),
	})
	return true, string(out)
}

// fsWriteCmd 写入文件内容（整体覆盖或追加），content 为 base64。
// 返回 {path,bytes,append}；权限缺省时覆盖写保留原权限，新文件用 0644。
func (c *client) fsWriteCmd(p map[string]any) (bool, string) {
	path := strVal(p["path"])
	if path == "" {
		return false, "缺少 path"
	}
	raw := strVal(p["content"])
	data, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return false, "content 不是合法的 base64: " + err.Error()
	}
	if len(data) > fsFileMaxBytes {
		return false, fmt.Sprintf("写入内容超过 %dMB，请拆分后写入", fsFileMaxBytes>>20)
	}
	appendMode := boolVal(p["append"])
	if err := validateTransferPath(path, true, c.cfg.FileRoots); err != nil {
		return false, err.Error()
	}
	mode := os.FileMode(int64Val(p["mode"]))
	explicitMode := mode != 0
	if !explicitMode {
		mode = 0o644
	}
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return false, "拒绝通过符号链接写入: " + path
		}
		if fi.IsDir() {
			return false, "目标是目录: " + path
		}
		if !explicitMode && !appendMode {
			mode = fi.Mode().Perm()
		}
	}
	if !appendMode {
		if dir := filepath.Dir(path); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return false, "创建目标目录失败: " + err.Error()
			}
		}
		if err := os.WriteFile(path, data, mode); err != nil {
			return false, "写入失败: " + err.Error()
		}
	} else {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, mode)
		if err != nil {
			return false, "写入失败: " + err.Error()
		}
		_, werr := f.Write(data)
		cerr := f.Close()
		if werr != nil {
			return false, "写入失败: " + werr.Error()
		}
		if cerr != nil {
			return false, "关闭文件失败: " + cerr.Error()
		}
	}
	out, _ := json.Marshal(map[string]any{"path": path, "bytes": len(data), "append": appendMode})
	return true, string(out)
}
