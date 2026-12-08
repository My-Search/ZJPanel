//go:build !windows

package main

// ensureWintunDLL 只有 Windows 需要 Wintun 驱动；其它平台是空操作。
func ensureWintunDLL() error { return nil }
