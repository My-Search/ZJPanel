//go:build windows

package main

import (
	"os"

	"github.com/shirou/gopsutil/v4/disk"
	"golang.org/x/sys/windows"
)

func diskUsageOS(path string) (total, used uint64) {
	if u, err := disk.Usage(path); err == nil {
		return u.Total, u.Used
	}
	return 0, 0
}

// isRoot 在 Windows 表示当前进程令牌已提升（服务以 LocalSystem 运行即 true）。
func isRoot() bool {
	return windows.GetCurrentProcessToken().IsElevated()
}

func fileOwnerGroup(os.FileInfo) (string, string) { return "", "" }
