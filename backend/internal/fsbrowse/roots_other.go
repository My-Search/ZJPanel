//go:build !windows

package fsbrowse

// Roots 非 Windows 平台只有根目录一个起点。
func Roots() []string { return []string{"/"} }
