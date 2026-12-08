package meshtun

import "runtime"

// platformDeviceName 各平台默认网卡名。
//
// Linux 用 zj0（短名，ip 命令输出易读）；
// Windows 用 ZJPanel（在「网络连接」里可辨认）；
// macOS 必须交给内核分配 utunN，传空串。
func platformDeviceName() string {
	switch runtime.GOOS {
	case "linux":
		return "zj0"
	case "windows":
		return "ZJPanel"
	default:
		return ""
	}
}
