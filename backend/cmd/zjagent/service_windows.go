//go:build windows

package main

import (
	"context"

	"golang.org/x/sys/windows/svc"
)

type agentServiceHandler struct {
	fn func(context.Context)
}

func (h *agentServiceHandler) Execute(_ []string, r <-chan svc.ChangeRequest, changes chan<- svc.Status) (bool, uint32) {
	const accepted = svc.AcceptStop | svc.AcceptShutdown
	changes <- svc.Status{State: svc.StartPending}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go h.fn(ctx)
	changes <- svc.Status{State: svc.Running, Accepts: accepted}

	for req := range r {
		switch req.Cmd {
		case svc.Interrogate:
			changes <- req.CurrentStatus
		case svc.Stop, svc.Shutdown:
			changes <- svc.Status{State: svc.StopPending}
			cancel()
			return false, 0
		}
	}
	cancel()
	return false, 0
}

// runAsService 仅在 SCM 拉起时成功；控制台误加 --service 会快速返回 false，调用方回退。
func runAsService(fn func(context.Context)) bool {
	return svc.Run("zjagent", &agentServiceHandler{fn: fn}) == nil
}
