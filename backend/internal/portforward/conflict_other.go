//go:build !windows

package portforward

// diagnoseConflictOS 非 Windows 平台统一走 ss 解析（conflict.go 的公共实现），
// 这里只声明「未处理」让调用方继续用 ss。
func diagnoseConflictOS(_ int, _ string) (ConflictOwner, bool) { return ConflictOwner{}, false }
