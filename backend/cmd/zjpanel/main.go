package main

import (
	"log/slog"
	"os"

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