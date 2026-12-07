// Agent 侧只读目录浏览（fs_list），供面板跨主机文件传输的路径选择器使用。
//
// 只列目录与文件元信息，不读取内容；配置了 fileRoots 时只允许浏览这些根目录内
// 的路径，与 transfer_source/transfer_sink 的路径约束一致。
package main

import (
	"encoding/json"

	"zjpanel/backend/internal/fsbrowse"
)

func (c *client) fsListCmd(p map[string]any) (bool, string) {
	dir := strVal(p["path"])
	res, err := fsbrowse.Browse(dir, c.cfg.FileRoots)
	if err != nil {
		return false, err.Error()
	}
	b, _ := json.Marshal(res)
	return true, string(b)
}
