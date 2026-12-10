package main

import (
	"log/slog"
	"os"
	// 内嵌 IANA 时区数据：Windows/macOS 宿主机未安装 tzdata 时，面板时区仍可解析。
	_ "time/tzdata"

	"zjpanel/backend/internal/boot"
)

func main() {
	// 致命初始化失败必须非零退出：systemd Restart=on-failure、Windows 服务与
	// supervisord 都依赖退出码判断「需要拉起」，退出码 0 会让面板永久离线且无人重启。
	if err := boot.Run(); err != nil {
		slog.Error("ZJPanel 启动失败", "err", err)
		os.Exit(1)
	}
}