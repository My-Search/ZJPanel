//go:build linux || darwin

package main

import (
	"os"
	"os/user"
	"strconv"
	"syscall"
)

// diskUsageOS 取文件系统容量（Linux 目标机实际路径）。
func diskUsageOS(path string) (total, used uint64) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0
	}
	total = st.Blocks * uint64(st.Bsize)
	free := st.Bavail * uint64(st.Bsize)
	return total, total - free
}

func isRoot() bool { return syscall.Geteuid() == 0 }

// fileOwnerGroup 返回文件的属主名与属组名；无法解析时退回数字 ID。
func fileOwnerGroup(fi os.FileInfo) (owner, group string) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return "", ""
	}
	owner = strconv.FormatUint(uint64(st.Uid), 10)
	if u, err := user.LookupId(owner); err == nil {
		owner = u.Username
	}
	group = strconv.FormatUint(uint64(st.Gid), 10)
	if g, err := user.LookupGroupId(group); err == nil {
		group = g.Name
	}
	return owner, group
}
