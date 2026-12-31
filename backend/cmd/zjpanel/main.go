package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"zjpanel/backend/internal/edgewaf"
	"zjpanel/backend/internal/pkg"
	"zjpanel/backend/internal/plugin"
	"zjpanel/backend/internal/plugin/worker"
	// 内嵌 IANA 时区数据：Windows/macOS 宿主机未安装 tzdata 时，面板时区仍可解析。
	_ "time/tzdata"

	"zjpanel/backend/internal/boot"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == worker.Command {
		if err := worker.Run(); err != nil {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "plugin" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := plugin.RunCLI(ctx, os.Args[2:]); err != nil {
			slog.Error("插件命令失败", "err", err)
			os.Exit(1)
		}
		return
	}
	// 容器冷启动时先恢复上次中断的发布；此时 Nginx 尚未运行，不发送 reload。
	if len(os.Args) == 2 && os.Args[1] == "waf-restore" {
		m, err := edgewaf.New(pkg.LoadConfig(), nil)
		if err == nil {
			err = m.RecoverPending()
			m.Close()
		}
		if err != nil {
			slog.Error("WAF 恢复未完成", "err", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "waf-worker" {
		cfg := pkg.LoadConfig()
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := edgewaf.Serve(ctx, cfg.DataDir, cfg.WAFSocket); err != nil && ctx.Err() == nil {
			slog.Error("独立 WAF 启动失败", "err", err)
			os.Exit(1)
		}
		return
	}
	// 致命初始化失败必须非零退出：systemd Restart=on-failure、Windows 服务与
	// supervisord 都依赖退出码判断「需要拉起」，退出码 0 会让面板永久离线且无人重启。
	if err := boot.Run(); err != nil {
		slog.Error("ZJPanel 启动失败", "err", err)
		os.Exit(1)
	}
}
