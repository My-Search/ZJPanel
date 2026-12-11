package main

import (
	"context"
	"encoding/json"

	"zjpanel/backend/internal/procstat"
)

// processCollector 进程采集器长期复用：CPU% 依赖两次采样之间的时间差，
// 每次新建 Collector 会让所有进程退化成「自启动以来的平均值」。
var processCollector = procstat.NewCollector()

// processesCmd 采集本机进程列表（排序/过滤/分页参数由面板下发）。
func processesCmd(p map[string]any) (bool, string) {
	q := procstat.Query{
		Sort:   str(p["sort"]),
		Desc:   str(p["order"]) != "asc",
		Limit:  intOf(p["limit"], 200),
		Search: str(p["q"]),
	}
	list, err := processCollector.Collect(context.Background(), q)
	if err != nil {
		return false, "采集进程失败: " + err.Error()
	}
	b, _ := json.Marshal(list)
	return true, string(b)
}
