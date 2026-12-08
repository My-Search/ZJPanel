//go:build !windows

package main

import "fmt"

// runUpgradeHelper 仅 Windows 需要（服务不能覆盖运行中的 exe）。
func runUpgradeHelper(args []string) {
	fmt.Println("upgrade-helper 仅在 Windows 上使用")
}

// takeUpgradeResult 非 Windows 没有升级结果文件。
func takeUpgradeResult() map[string]any { return nil }

// startUpgradeHelper 非 Windows 走 symlink/直接替换，不需要辅助进程。
func startUpgradeHelper(staged, dst, conf, service string) error {
	return fmt.Errorf("当前平台不需要升级辅助进程")
}

// cleanupUpgradeStage 非 Windows 没有暂存区。
func cleanupUpgradeStage() {}

// upgradeResultFile 占位常量，保持与 Windows 实现的命名一致。
const upgradeResultFile = "upgrade-result.json"
