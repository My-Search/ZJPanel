package agent

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"zjpanel/backend/internal/procstat"
)

// Processes 让 Agent 采集目标主机进程列表（processes 指令）。
// 排序/过滤在 Agent 侧完成，面板只转发参数与结果，避免大列表整包回传。
func (s *Service) Processes(hostID uint, q procstat.Query, timeout time.Duration) (*procstat.List, error) {
	order := "desc"
	if !q.Desc {
		order = "asc"
	}
	params := map[string]any{
		"sort":  q.Sort,
		"order": order,
		"limit": q.Limit,
	}
	if strings.TrimSpace(q.Search) != "" {
		params["q"] = q.Search
	}
	res, err := s.Exec(hostID, "processes", params, timeout)
	if err != nil {
		return nil, err
	}
	if res == nil || !res.OK {
		msg := "进程列表读取失败"
		if res != nil && strings.TrimSpace(res.Output) != "" {
			msg = res.Output
		}
		return nil, fmt.Errorf("%s", msg)
	}
	var out procstat.List
	if err := json.Unmarshal([]byte(res.Output), &out); err != nil {
		return nil, fmt.Errorf("解析进程列表失败: %w", err)
	}
	return &out, nil
}
