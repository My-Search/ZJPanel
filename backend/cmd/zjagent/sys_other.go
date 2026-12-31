//go:build !linux && !darwin && !windows

package main

import "os"

// 其他平台（js/wasm 等）仅用于编译占位。
func diskUsageOS(string) (total, used uint64) { return 0, 0 }

func isRoot() bool { return false }

func fileOwnerGroup(os.FileInfo) (string, string) { return "", "" }
