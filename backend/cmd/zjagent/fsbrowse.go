// Agent 侧只读目录浏览（fs_list），供面板跨主机文件传输与运维 Agent 的资源选择器使用。
//
// 只列目录与文件元信息，不读取内容；配置了 fileRoots 时只允许浏览这些根目录内
// 的路径，与 transfer_source/transfer_sink 的路径约束一致。
// mode=resolve 时按「目录展开 / 文件回传自身 / 不存在则前缀补全」解析，默认只列目录。
package main

import (
	"encoding/json"

	"zjpanel/backend/internal/fsbrowse"
)

func (c *client) fsListCmd(p map[string]any) (bool, string) {
	dir := strVal(p["path"])
	var (
		res *fsbrowse.Result
		err error
	)
	if strVal(p["mode"]) == "resolve" {
		res, err = fsbrowse.Resolve(dir, c.cfg.FileRoots)
	} else {
		res, err = fsbrowse.Browse(dir, c.cfg.FileRoots)
	}
	if err != nil {
		return false, err.Error()
	}
	b, _ := json.Marshal(res)
	return true, string(b)
}
