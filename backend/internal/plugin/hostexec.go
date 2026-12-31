package plugin

// 插件侧主机命令执行通道（sdk.Context 的 SSHExec / SSHExecStream / SSHExecStreamCtx）。
//
// 选路与终端、文件管理、运维 Agent 的 host_exec 保持一致：
//   - 目标主机 Agent 在线且支持 exec → 走 Agent exec 流（命令由 Agent 在目标机本机执行，
//     不依赖主机 SSH 密码/密钥；主机改密码、换密钥都不影响插件任务）；
//   - 否则回退 SSH（使用主机页保存的凭据），保持既有行为。
//
// 两条通道对外语义一致：登录 shell 环境、stdout+stderr 合并、退出码透传；
// Unix 目标都先写 pid 文件，停止/超时时先按 pid 文件 TERM 整棵进程树（留给脚本 trap
// 收尾），grace 内没退再 KILL，确认收尾后才返回。

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"zjpanel/backend/internal/model"
	sdk "zjpanel/backend/sdk/plugin"
)

// agentExec 插件运行时对主机 Agent 执行通道的最小依赖（*agent.Service 满足）。
// 收敛成接口便于单测注入假实现，不把整个 Agent 控制面拖进插件包测试。
type agentExec interface {
	Online(hostID uint) bool
	Supports(hostID uint, cap string) bool
	StartExec(hostID uint, id, command, shell, cwd string,
		onOutput func([]byte), onExit func(code int, errMsg string)) error
	CancelExec(hostID uint, id string) error
}

// SetAgent 注入主机 Agent 服务：主机命令执行在 Agent 在线时优先走 Agent 通道。
// 须在 StartAll 之前调用。
func (m *Manager) SetAgent(a agentExec) { m.agent = a }

// agentTarget 判断目标主机当前是否应走 Agent 执行通道。
// 返回 false 时调用方按原 SSH 逻辑处理（离线/版本过旧/内置本机/主机不存在）。
func (c *ctxImpl) agentTarget(hostID uint) (model.SshHost, bool) {
	a := c.mgr.agent
	if a == nil || !a.Online(hostID) || !a.Supports(hostID, "exec") {
		return model.SshHost{}, false
	}
	var h model.SshHost
	if err := c.mgr.db.First(&h, hostID).Error; err != nil || h.Local {
		return model.SshHost{}, false
	}
	return h, true
}

// agentExecExit 一条 Agent 执行流的终态（由 Agent 的 exec_exit 帧回调）。
type agentExecExit struct {
	code   int
	errMsg string
}

// newAgentExecID 生成一次插件执行流的 ID（面板侧按 主机+ID 索引，进程内唯一即可）。
func newAgentExecID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("生成执行会话 ID 失败: %w", err)
	}
	return "plugin-" + hex.EncodeToString(b), nil
}

// agentExecRun 经 Agent exec 流执行一条命令：输出实时交给 sink（可为 nil），
// 返回远端退出码。timeoutSec<=0 不设超时；超时/ctx 取消时按 pid 文件回收整棵进程树。
func (c *ctxImpl) agentExecRun(ctx context.Context, host model.SshHost, command string, timeoutSec int, sink func([]byte)) (int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	id, err := newAgentExecID()
	if err != nil {
		return -1, err
	}
	// Unix 目标沿用 SSH 通道的包装（写 pidfile + 登录 shell），停止时才能优雅回收；
	// Windows 目标交给 Agent 平台默认外壳（cmd），没有 POSIX 包装与 pidfile。
	pidfile := ""
	runCmd := command
	if !strings.EqualFold(strings.TrimSpace(host.OS), "windows") {
		pidfile = remoteExecPidFile()
		runCmd = wrapRemoteExec(command, pidfile)
	}
	done := make(chan agentExecExit, 1)
	onOutput := func(b []byte) {
		if sink != nil {
			sink(b)
		}
	}
	if err := c.mgr.agent.StartExec(host.ID, id, runCmd, "", "", onOutput, func(code int, errMsg string) {
		done <- agentExecExit{code: code, errMsg: errMsg}
	}); err != nil {
		return -1, err
	}
	finish := func(r agentExecExit) (int, error) {
		if r.errMsg != "" {
			return -1, errors.New(r.errMsg)
		}
		if r.code != 0 {
			return r.code, fmt.Errorf("命令执行失败（退出码 %d）", r.code)
		}
		return 0, nil
	}
	var timeoutC <-chan time.Time
	if timeoutSec > 0 {
		t := time.NewTimer(time.Duration(timeoutSec) * time.Second)
		defer t.Stop()
		timeoutC = t.C
	}
	select {
	case r := <-done:
		return finish(r)
	case <-timeoutC:
		if r, ok := tryAgentExit(done); ok {
			return finish(r)
		}
		c.stopAgentExec(host, id, pidfile)
		return -1, fmt.Errorf("%w（>%ds）", sdk.ErrExecTimeout, timeoutSec)
	case <-ctx.Done():
		if r, ok := tryAgentExit(done); ok {
			return finish(r)
		}
		c.stopAgentExec(host, id, pidfile)
		return -1, fmt.Errorf("%w（%v）", sdk.ErrExecStopped, ctx.Err())
	}
}

// tryAgentExit 非阻塞取终态：超时/取消与命令自然退出同时到达时以真实退出码为准。
func tryAgentExit(done <-chan agentExecExit) (agentExecExit, bool) {
	select {
	case r := <-done:
		return r, true
	default:
		return agentExecExit{}, false
	}
}

// stopAgentExec 停止经 Agent 运行中的命令：与 SSH 通道同一语义——先按 pid 文件把
// 整棵进程树 TERM（给脚本 trap 收尾的宽限），grace 内没退再 KILL，等回收脚本跑完
// 后再通知 Agent 兜底清掉该执行流。
func (c *ctxImpl) stopAgentExec(host model.SshHost, id, pidfile string) {
	if pidfile != "" {
		grace := remoteExecGraceSec
		_, _ = c.agentExecRun(context.Background(), host, killRemoteExec(pidfile, grace), grace+10, nil)
	}
	_ = c.mgr.agent.CancelExec(host.ID, id)
}
