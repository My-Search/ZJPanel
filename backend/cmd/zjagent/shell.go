// 交互式终端（Agent 侧数据面）。
//
// 面板通过控制 WS 下发 shell_open/shell_input/shell_resize/shell_close，
// Agent 在本地启动登录 Shell（Windows 用 ConPTY，Unix 用 PTY），
// 输出经 shell_output 帧回传。只接受已通过 token 认证的长连接上的指令。
package main

import (
	"encoding/base64"
	"fmt"
	"sync"
)

// 单个 Agent 同时允许的 shell 会话数（防止误开/泄漏耗尽主机资源）。
const maxShellSessions = 8

// shellProc 平台无关的交互式 Shell 抽象：Unix 用 PTY，Windows 用 ConPTY。
type shellProc interface {
	Read([]byte) (int, error)
	Write([]byte) (int, error)
	Resize(cols, rows int) error
	Close() error
	Wait() (int, error)
}

func orInt(v, def int) int {
	if v > 0 {
		return v
	}
	return def
}

type agentShellSession struct {
	id   string
	proc shellProc
	once sync.Once
	done chan struct{}
	// exited 进程退出信号：Windows ConPTY 的 Read 在子进程自己退出后不会返回 EOF
	// （读端句柄仍被 pty 持有），只靠 Read 出错判断会让 shell_exit 永远发不出去，
	// 面板终端就一直显示「运行中」。这里由平台实现单独监视进程退出。
	exited chan struct{}
}

func (s *agentShellSession) close() {
	s.once.Do(func() {
		_ = s.proc.Close()
	})
}

func (c *client) shellSession(id string) *agentShellSession {
	c.shellMu.Lock()
	defer c.shellMu.Unlock()
	if c.shells == nil {
		return nil
	}
	return c.shells[id]
}

func (c *client) shellOpen(msg map[string]any) {
	id := str(msg["id"])
	if id == "" {
		return
	}
	c.shellMu.Lock()
	if c.shells == nil {
		c.shells = map[string]*agentShellSession{}
	}
	if _, exists := c.shells[id]; exists {
		c.shellMu.Unlock()
		return
	}
	if len(c.shells) >= maxShellSessions {
		c.shellMu.Unlock()
		c.sendShellExit(id, -1, fmt.Sprintf("终端会话数已达上限（%d）", maxShellSessions))
		return
	}
	c.shellMu.Unlock()

	cols := intOf(msg["cols"], 80)
	rows := intOf(msg["rows"], 24)
	proc, err := startShell(cols, rows)
	if err != nil {
		c.sendShellExit(id, -1, "启动本地 Shell 失败: "+err.Error())
		return
	}
	sess := &agentShellSession{id: id, proc: proc, done: make(chan struct{}), exited: make(chan struct{})}
	c.shellMu.Lock()
	c.shells[id] = sess
	c.shellMu.Unlock()
	go c.shellPump(sess)
	go c.shellWatchExit(sess)
}

// shellWatchExit 监视进程退出：Windows ConPTY 的子进程自己 exit 时 Read 不会 EOF，
// 必须单独 Wait 才能把 shell_exit 发给面板（否则终端永远显示运行中）。
// 由 pump 关闭时同样会走到这里，两处都只触发一次 exit。
func (c *client) shellWatchExit(sess *agentShellSession) {
	code, _ := sess.proc.Wait()
	sess.close()
	select {
	case <-sess.exited:
		return
	default:
		close(sess.exited)
	}
	c.sendShellExit(sess.id, code, "")
}

func (c *client) shellPump(sess *agentShellSession) {
	defer func() {
		sess.close()
		c.shellMu.Lock()
		if c.shells != nil && c.shells[sess.id] == sess {
			delete(c.shells, sess.id)
		}
		c.shellMu.Unlock()
		close(sess.done)
	}()
	buf := make([]byte, 16*1024)
	for {
		n, err := sess.proc.Read(buf)
		if n > 0 {
			_ = c.send(map[string]any{
				"type": "shell_output", "id": sess.id,
				"data": base64.StdEncoding.EncodeToString(buf[:n]),
			})
		}
		if err != nil {
			break
		}
	}
	// 退出通知由 shellWatchExit 统一发（ConPTY 读端不 EOF，这里只负责回收）。
}

func (c *client) shellInput(msg map[string]any) {
	sess := c.shellSession(str(msg["id"]))
	if sess == nil {
		return
	}
	raw, err := base64.StdEncoding.DecodeString(str(msg["data"]))
	if err != nil || len(raw) == 0 {
		return
	}
	_, _ = sess.proc.Write(raw)
}

func (c *client) shellResize(msg map[string]any) {
	sess := c.shellSession(str(msg["id"]))
	if sess == nil {
		return
	}
	_ = sess.proc.Resize(intOf(msg["cols"], 80), intOf(msg["rows"], 24))
}

func (c *client) shellClose(msg map[string]any) {
	id := str(msg["id"])
	c.shellMu.Lock()
	sess := c.shells[id]
	if sess != nil {
		delete(c.shells, id)
	}
	c.shellMu.Unlock()
	if sess != nil {
		// 用户主动关闭：面板侧会话已经在销毁，不必再回一条 shell_exit。
		select {
		case <-sess.exited:
		default:
			close(sess.exited)
		}
		sess.close()
	}
}

func (c *client) closeAllShells() {
	c.shellMu.Lock()
	list := make([]*agentShellSession, 0, len(c.shells))
	for id, sess := range c.shells {
		list = append(list, sess)
		delete(c.shells, id)
	}
	c.shellMu.Unlock()
	for _, sess := range list {
		// 连接已断开：退出通知发给谁都没用，标记为已通知避免 shellWatchExit 再尝试写 WS。
		select {
		case <-sess.exited:
		default:
			close(sess.exited)
		}
		sess.close()
	}
}

func (c *client) sendShellExit(id string, code int, errMsg string) {
	msg := map[string]any{"type": "shell_exit", "id": id, "code": code}
	if errMsg != "" {
		msg["error"] = errMsg
	}
	_ = c.send(msg)
}
