package agent

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"zjpanel/backend/internal/fsbrowse"
)

// FsList 让目标主机 Agent 浏览目录：mode=browse 直接列目录，mode=resolve 做路径补全。
// 返回值与面板本机 fsbrowse 同构，前端选择器按 Roots/Sep/Entries[].Path 跨平台消费。
func (s *Service) FsList(hostID uint, dir, mode string, timeout time.Duration) (*fsbrowse.Result, error) {
	params := map[string]any{"path": dir}
	if mode != "" {
		params["mode"] = mode
	}
	res, err := s.Exec(hostID, "fs_list", params, timeout)
	if err != nil {
		return nil, err
	}
	if res == nil || !res.OK {
		msg := "目录浏览失败"
		if res != nil && strings.TrimSpace(res.Output) != "" {
			msg = res.Output
		}
		return nil, fmt.Errorf("%s", msg)
	}
	var out fsbrowse.Result
	if err := json.Unmarshal([]byte(res.Output), &out); err != nil {
		return nil, fmt.Errorf("解析目录浏览结果失败: %w", err)
	}
	if out.Sep == "" {
		if strings.Contains(out.Path, `\`) {
			out.Sep = `\`
		} else {
			out.Sep = "/"
		}
	}
	// 旧 Agent（fs_list 只有 browse 语义）返回的条目没有完整路径，用当前目录补全，
	// 保证升级过渡期前端仍能引用文件，而不是拿到一串空 path。
	if out.Path != "" {
		for i := range out.Entries {
			if out.Entries[i].Path == "" {
				out.Entries[i].Path = joinFsPath(out.Path, out.Entries[i].Name, out.Sep)
			}
		}
	}
	return &out, nil
}

func joinFsPath(dir, name, sep string) string {
	if dir == "" {
		return name
	}
	if strings.HasSuffix(dir, "/") || strings.HasSuffix(dir, `\`) {
		return dir + name
	}
	return dir + sep + name
}

// FsReadResult Agent 文件读取结果：Data 是原始字节（Agent 侧 base64 传输），
// Size 是文件真实大小，IsDir 表示目标其实是目录。
type FsReadResult struct {
	Data  []byte
	Size  int64
	IsDir bool
}

// FsRead 让目标主机 Agent 读取文件内容（fs_read），供没有 SSH 凭据的
// Agent 托管主机上的 read_file / edit_file 使用。单次上限由 Agent 侧约束。
func (s *Service) FsRead(hostID uint, path string, maxBytes int, timeout time.Duration) (*FsReadResult, error) {
	params := map[string]any{"path": path}
	if maxBytes > 0 {
		params["maxBytes"] = maxBytes
	}
	res, err := s.Exec(hostID, "fs_read", params, timeout)
	if err != nil {
		return nil, err
	}
	if res == nil || !res.OK {
		msg := "文件读取失败"
		if res != nil && strings.TrimSpace(res.Output) != "" {
			msg = res.Output
		}
		return nil, fmt.Errorf("%s", msg)
	}
	var out struct {
		Size    int64  `json:"size"`
		IsDir   bool   `json:"isDir"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal([]byte(res.Output), &out); err != nil {
		return nil, fmt.Errorf("解析文件读取结果失败: %w", err)
	}
	data, err := base64.StdEncoding.DecodeString(out.Content)
	if err != nil {
		return nil, fmt.Errorf("解析文件内容失败: %w", err)
	}
	return &FsReadResult{Data: data, Size: out.Size, IsDir: out.IsDir}, nil
}

// FsWrite 让目标主机 Agent 写入文件（fs_write），content 由面板侧 base64 编码。
// appendMode=false 为整体覆盖；mode 为 0 时 Agent 保留原权限或使用 0644。
func (s *Service) FsWrite(hostID uint, path string, content []byte, appendMode bool, mode os.FileMode, timeout time.Duration) (int, error) {
	params := map[string]any{
		"path":    path,
		"content": base64.StdEncoding.EncodeToString(content),
		"append":  appendMode,
	}
	if mode != 0 {
		params["mode"] = int64(mode)
	}
	res, err := s.Exec(hostID, "fs_write", params, timeout)
	if err != nil {
		return 0, err
	}
	if res == nil || !res.OK {
		msg := "文件写入失败"
		if res != nil && strings.TrimSpace(res.Output) != "" {
			msg = res.Output
		}
		return 0, fmt.Errorf("%s", msg)
	}
	var out struct {
		Bytes int `json:"bytes"`
	}
	if err := json.Unmarshal([]byte(res.Output), &out); err != nil {
		// 老版本 Agent 可能不回结构化结果；写入成功即可，字节数由调用方计算。
		return len(content), nil
	}
	return out.Bytes, nil
}
