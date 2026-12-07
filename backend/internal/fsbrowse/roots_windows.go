//go:build windows

package fsbrowse

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// Roots Windows 下返回全部盘符（如 C:\、D:\），供选择器直接跳转。
func Roots() []string {
	mask, err := windows.GetLogicalDrives()
	if err != nil || mask == 0 {
		if sys := os.Getenv("SystemDrive"); sys != "" {
			return []string{sys + `\`}
		}
		return []string{`C:\`}
	}
	out := make([]string, 0, 8)
	for i := 0; i < 26; i++ {
		if mask&(1<<uint(i)) != 0 {
			out = append(out, fmt.Sprintf("%c:\\", 'A'+i))
		}
	}
	if len(out) == 0 {
		out = append(out, `C:\`)
	}
	return out
}
