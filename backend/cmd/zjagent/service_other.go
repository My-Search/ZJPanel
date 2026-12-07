//go:build !windows

package main

import "context"

// 非 Windows 平台由 systemd / launchd 管理前台进程，--service 不适用。
func runAsService(func(context.Context)) bool { return false }
