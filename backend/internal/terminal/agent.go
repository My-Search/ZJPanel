package terminal

import (
	"fmt"
	"log/slog"

	"zjpanel/backend/internal/model"
)

// AgentShell 主机 Agent 的交互式 shell 能力。由 agent.Service 实现，
// terminal 只依赖该接口，避免与 Agent 控制面互相引用。
type AgentShell interface {
	OpenShell(hostID uint, id string, cols, rows int, onOutput func([]byte), onExit func(code int, errMsg string)) error
	ShellInput(hostID uint, id string, data []byte) error
	ShellResize(hostID uint, id string, cols, rows int) error
	CloseShell(hostID uint, id string)
}

// agentPresence 由实现了 AgentShell 的 agent.Service 通过类型断言自动提供，
// 用于「Agent 在线时优先走 Agent 终端」的路由判断。
type agentPresence interface {
	Online(hostID uint) bool
	Supports(hostID uint, cap string) bool
}

// SetAgentShell 注入 Agent shell 能力（boot 装配时调用）。
func (m *Manager) SetAgentShell(a AgentShell) {
	m.mu.Lock()
	m.agentShell = a
	m.agentPresence, _ = a.(agentPresence)
	m.mu.Unlock()
}

// CanUseAgent 报告主机的 Agent 当前是否可承载交互式 shell（在线且具备 shell 能力位）。
func (m *Manager) CanUseAgent(hostID uint) bool {
	m.mu.Lock()
	as, pres := m.agentShell, m.agentPresence
	m.mu.Unlock()
	return as != nil && pres != nil && pres.Online(hostID) && pres.Supports(hostID, "shell")
}

// CreatePreferred 创建远程主机终端会话：Agent 在线且支持 shell 时优先走 Agent
// （主机改密码、换 SSH 密钥均不影响，也免去 SSH 认证失败白等超时）；否则回退 SSH。
// 若 Agent 打开 shell 瞬时失败且主机配了 SSH 凭据，再兜底尝试一次 SSH。
func (m *Manager) CreatePreferred(hostID uint) (*Session, error) {
	var host model.SshHost
	if err := m.db.First(&host, hostID).Error; err != nil {
		return nil, fmt.Errorf("主机不存在")
	}
	if host.Local {
		return m.CreateLocal()
	}
	if m.CanUseAgent(hostID) {
		sess, err := m.CreateAgent(hostID)
		if err == nil {
			return sess, nil
		}
		slog.Warn("Agent 终端打开失败，回退 SSH", "hostId", hostID, "err", err)
		if host.AuthType != "password" && host.AuthType != "key" {
			return nil, err
		}
	}
	return m.CreateSSH(hostID)
}

// CreateAgent 通过主机 Agent 打开交互式 shell。
// Windows/macOS/Linux 走各自平台实现（Windows 为 ConPTY），不依赖目标机 SSH。
func (m *Manager) CreateAgent(hostID uint) (*Session, error) {
	var host model.SshHost
	if err := m.db.First(&host, hostID).Error; err != nil {
		return nil, fmt.Errorf("主机不存在")
	}
	if host.Local {
		return nil, fmt.Errorf("本机请使用本地终端")
	}
	m.mu.Lock()
	as := m.agentShell
	m.mu.Unlock()
	if as == nil {
		return nil, fmt.Errorf("Agent 终端未装配")
	}
	label := host.Name
	if label == "" {
		label = host.Host
	}
	sess := newSession("agent", label+" · Agent", nil)
	sess.HostID = hostID
	p := &agentPty{shell: as, hostID: hostID, id: sess.ID}
	sess.pty = p
	// 先注册会话再打开 shell：shell 立刻退出时 onExit 能正确关闭并移除会话。
	m.mu.Lock()
	m.sessions[sess.ID] = sess
	m.mu.Unlock()

	err := as.OpenShell(hostID, sess.ID, 80, 24,
		func(out []byte) { sess.broadcast(out) },
		func(code int, errMsg string) {
			if errMsg != "" {
				sess.broadcast([]byte("\r\n\x1b[31m[" + errMsg + "]\x1b[0m\r\n"))
			}
			m.ptyGoneIfCurrent(sess, p)
		})
	if err != nil {
		m.mu.Lock()
		delete(m.sessions, sess.ID)
		m.mu.Unlock()
		return nil, err
	}
	if sess.isClosed() {
		return nil, fmt.Errorf("Agent 终端启动后立即退出")
	}
	return sess, nil
}

// agentPty 把 Agent shell 包装成 ptyHandle：输入/尺寸/关闭全部经 Agent 控制通道转发。
type agentPty struct {
	shell  AgentShell
	hostID uint
	id     string
}

func (p *agentPty) Write(data []byte) error {
	return p.shell.ShellInput(p.hostID, p.id, data)
}

func (p *agentPty) Resize(cols, rows int) error {
	return p.shell.ShellResize(p.hostID, p.id, cols, rows)
}

func (p *agentPty) Close() {
	p.shell.CloseShell(p.hostID, p.id)
}
