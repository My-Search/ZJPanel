package agent

import (
	"encoding/json"
	"fmt"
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
