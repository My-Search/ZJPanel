package opsagent

// host_exec 的三条执行通道统一到 commandProcess 接口：
//
//	内置「本机」  → 面板进程内 os/exec（与面板同机，走内部壳，无需凭据）
//	Agent 托管主机 → Agent exec 流（命令在目标机由 Agent 本机执行，不需要 SSH）
//	其余主机      → SSH（Agent 离线/版本过旧时的回退，保持既有行为）
//
// 三条通道的差别只在「命令在哪跑、以谁的身份跑」，输出缓冲、退出码、前台等待、
// 超时转后台、await/cancel 全部复用同一套后台任务实现（见 background.go）。

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"zjpanel/backend/internal/agent"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
	"zjpanel/backend/internal/shellexec"
)

// execCancelAckTimeout 取消命令后等待 Agent 确认退出的最长时间。
// 超时即本地收尾：主机侧进程树已由 Agent 自己终止（断连时 Agent 会 closeAllExecs），
// 面板不能因为收不到最后一帧就把任务永远挂在 running。
const execCancelAckTimeout = 15 * time.Second

// execDrainGrace 命令退出后等待「输出排空」的宽限期。
//
// 管道解耦后 Wait 不再顺带等输出，若立刻收尾，调用方读到的可能是「命令成功但
// 输出为空」。命令退出时它写过的数据最多还剩一个管道缓冲（64KB），排空在毫秒级
// 完成；后台子进程可能仍持有写端导致永远等不到 EOF，所以只等有界宽限期。
const execDrainGrace = 500 * time.Millisecond

// startHostProcess 按通道选路启动命令。shell 为空表示各通道的平台默认外壳，
// 可选 bash/sh（Unix、Windows 上需有 Git Bash）/powershell（仅 Windows）。
//
// 选路顺序：Agent（在线且有 exec 能力）→ SSH（有凭据）。优先 Agent 的理由：
//   - Agent 托管主机（authType=none）本来就没有凭据，这是唯一通道；
//   - 同一台机器上「谁在执行」应当唯一：Agent 就是面板在这台机器上的托管身份，
//     文件工具（fs_read/fs_write）早已按这个规则选路，命令执行保持一致，
//     否则同一份文件「读得到、改得了，却执行不了」。
func (s *Service) startHostProcess(host model.SshHost, command, shell string) (commandProcess, error) {
	// 测试注入：保持既有单测对执行语义的覆盖点。
	if s.startProcess != nil {
		return s.startProcess(host, command)
	}
	if host.Local {
		return startLocalCommandProcess(command, shell)
	}
	if s.agent != nil && s.agent.Online(host.ID) && s.agent.Supports(host.ID, "exec") {
		return startAgentCommandProcess(s.agent, host, command, shell)
	}
	if !hostHasSSH(&host) {
		if s.agent != nil && s.agent.Online(host.ID) {
			return nil, fmt.Errorf("主机 #%d「%s」的 Agent 版本过旧，不支持远程执行；请升级 Agent 后重试", host.ID, host.Name)
		}
		return nil, fmt.Errorf("主机 #%d「%s」的 Agent 不在线且没有 SSH 凭据，无法执行命令；请确认 Agent 在线，或在主机设置中补充 SSH 凭据", host.ID, host.Name)
	}
	remote, err := wrapShellCommand(host.OS, command, shell)
	if err != nil {
		return nil, err
	}
	return s.startSSHProcess(host, remote)
}

// wrapShellCommand SSH 通道没有「解释器」参数（远端用自己的登录 shell），
// 指定 shell 时显式套一层，保证三条通道对 shell 参数的语义一致。
func wrapShellCommand(hostOS, command, shell string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(shell)) {
	case "":
		return command, nil
	case "sh", "bash":
		if hostOS == "windows" {
			return "", fmt.Errorf("主机是 Windows，不能使用 %s 外壳（可用 cmd 或 powershell）", shell)
		}
		return shell + " -lc " + shellQuote(command), nil
	case "cmd":
		if hostOS != "windows" {
			return "", fmt.Errorf("主机不是 Windows，不能使用 cmd 外壳（可用 sh 或 bash）")
		}
		return `cmd.exe /d /s /c ` + shellQuote(command), nil
	case "powershell", "pwsh":
		if hostOS != "windows" {
			return "", fmt.Errorf("主机不是 Windows，不能使用 powershell 外壳（可用 sh 或 bash）")
		}
		return "powershell.exe -NoProfile -NonInteractive -Command " + shellQuote(command), nil
	default:
		return "", fmt.Errorf("不支持的外壳: %s（可用 sh/bash，Windows 另可用 cmd/powershell）", shell)
	}
}

// shellQuote 把命令包成单个 shell 参数（POSIX 与 cmd 都认双引号内的空间）。
// 命令里含双引号时按 POSIX 规则转义，避免破坏外层引号。
func shellQuote(s string) string {
	if !strings.ContainsAny(s, " \t\"'") {
		return s
	}
	return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
}

// agentCommandProcess 通过主机 Agent 的 exec 流执行命令。
type agentCommandProcess struct {
	agent  *agent.Service
	hostID uint
	id     string
	buf    *outputBuffer
	done   chan struct{}

	stopOnce   sync.Once
	finishOnce sync.Once
	mu         sync.Mutex
	code       int
	errMsg     string
}

func startAgentCommandProcess(agentSvc *agent.Service, host model.SshHost, command, shell string) (commandProcess, error) {
	id, err := newExecStreamID()
	if err != nil {
		return nil, err
	}
	p := &agentCommandProcess{
		agent: agentSvc, hostID: host.ID, id: id,
		buf: &outputBuffer{}, done: make(chan struct{}),
	}
	// 回调在 StartExec 内部绑定后才下发，因此不会漏掉极快退出时的 exec_exit。
	if err := agentSvc.StartExec(host.ID, id, command, shell, "", p.write, p.finish); err != nil {
		return nil, err
	}
	return p, nil
}

func (p *agentCommandProcess) output() *outputBuffer { return p.buf }

func (p *agentCommandProcess) write(b []byte) {
	_, _ = p.buf.Write(b)
}

func (p *agentCommandProcess) finish(code int, errMsg string) {
	p.finishOnce.Do(func() {
		p.mu.Lock()
		p.code, p.errMsg = code, errMsg
		p.mu.Unlock()
		close(p.done)
	})
}

func (p *agentCommandProcess) wait() (int, error) {
	<-p.done
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.errMsg != "" {
		return p.code, errors.New(p.errMsg)
	}
	return p.code, nil
}

func (p *agentCommandProcess) stop() {
	p.stopOnce.Do(func() {
		_ = p.agent.CancelExec(p.hostID, p.id)
		go func() {
			select {
			case <-p.done:
			case <-time.After(execCancelAckTimeout):
				p.finish(-1, "已取消（未收到 Agent 确认退出，且已无法观察该进程）")
			}
		}()
	})
}

// localCommandProcess 在面板进程内执行命令（内置「本机」主机）。
// 面板容器/二进制所在的机器就是目标机，命令以面板进程身份运行。
type localCommandProcess struct {
	cmd  *exec.Cmd
	buf  *outputBuffer
	done chan struct{}

	stopOnce   sync.Once
	finishOnce sync.Once
	mu         sync.Mutex
	code       int
	errMsg     string
}

func startLocalCommandProcess(command, shell string) (commandProcess, error) {
	cmd, err := shellexec.New(command, shell, "")
	if err != nil {
		return nil, err
	}
	p := &localCommandProcess{cmd: cmd, buf: &outputBuffer{}, done: make(chan struct{})}
	// stdout/stderr 合并到同一个有界缓冲（Write 带互斥），与 Agent/SSH 通道形态一致。
	//
	// 这里必须用自建管道 + 独立排空协程，不能直接把 p.buf 赋给 cmd.Stdout：
	// os/exec 在 Stdout 是 io.Writer（非 *os.File）时会自建管道，而 cmd.Wait 会
	// 等管道读到 EOF 才返回。命令里若有后台子进程（`sleep 100 &`、`nohup x &`、
	// 守护脚本），它们继承了管道写端且不会退出 ⇒ 命令本体早已结束，Wait 却一直
	// 阻塞到子进程退出，表现为 host_exec 卡住直到超时。
	// 自建管道后由我们决定何时停止读取：Wait 只等命令本体，排空协程在写端全部
	// 关闭（含后台子进程退出）时自然结束，两者互不阻塞。
	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("创建输出管道失败: %w", err)
	}
	cmd.Stdout = pw
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		_ = pr.Close()
		_ = pw.Close()
		return nil, fmt.Errorf("启动命令失败: %w", err)
	}
	// 父进程必须立刻关掉写端：否则即使命令退出，排空协程也永远等不到 EOF。
	_ = pw.Close()
	drainStop, drainDone := pkg.DrainPipe(pr, p.buf)
	go func() {
		err := cmd.Wait()
		code, errMsg := 0, ""
		if err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				code = ee.ExitCode()
			} else {
				code = -1
				errMsg = err.Error()
			}
		}
		// 等排空协程把已产生的输出收进缓冲再收尾：管道解耦后 Wait 不再顺带等
		// 输出，若立刻 finish，调用方读到的可能是「命令成功但输出为空」。
		// 后台子进程可能仍持有写端，所以只等有界宽限期，超时后停止转发
		// （读取继续，避免子进程被 SIGPIPE 杀掉或阻塞在满管道上）。
		select {
		case <-drainDone:
		case <-time.After(execDrainGrace):
			drainStop()
		}
		p.finish(code, errMsg)
	}()
	return p, nil
}

func (p *localCommandProcess) output() *outputBuffer { return p.buf }

func (p *localCommandProcess) finish(code int, errMsg string) {
	p.finishOnce.Do(func() {
		p.mu.Lock()
		p.code, p.errMsg = code, errMsg
		p.mu.Unlock()
		close(p.done)
	})
}

func (p *localCommandProcess) wait() (int, error) {
	<-p.done
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.errMsg != "" {
		return p.code, errors.New(p.errMsg)
	}
	return p.code, nil
}

func (p *localCommandProcess) stop() {
	p.stopOnce.Do(func() {
		shellexec.Kill(p.cmd)
		go func() {
			select {
			case <-p.done:
			case <-time.After(execCancelAckTimeout):
				p.finish(-1, "已取消（本地进程未在预期时间内退出）")
			}
		}()
	})
}

// newExecStreamID 生成一次执行流的 ID（面板侧按 主机+ID 索引，进程级不共享）。
func newExecStreamID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("生成执行会话 ID 失败: %w", err)
	}
	return "exec-" + hex.EncodeToString(b), nil
}
