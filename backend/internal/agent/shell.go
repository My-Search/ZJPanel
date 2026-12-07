package agent

import (
	"encoding/base64"
	"fmt"
	"sync"
)

// ShellStream 面板侧终端会话与 Agent 交互 shell 的桥接对象。
// Agent 只负责启动本地 shell 并按帧回传输出，面板负责会话常驻/回放（见 internal/terminal）。
type ShellStream struct {
	HostID   uint
	ID       string
	conn     *conn
	onOutput func([]byte)
	onExit   func(code int, errMsg string)
	exitOnce sync.Once
}

func shellKey(hostID uint, id string) string {
	return fmt.Sprintf("%d/%s", hostID, id)
}

// OpenShell 请求 Agent 启动一个交互式 shell。id 由面板生成（终端会话 ID），
// Agent 侧同一 id 重复打开会被拒绝。
func (s *Service) OpenShell(hostID uint, id string, cols, rows int, onOutput func([]byte), onExit func(code int, errMsg string)) error {
	if id == "" {
		return fmt.Errorf("缺少终端会话 ID")
	}
	if !s.Online(hostID) {
		return fmt.Errorf("Agent 离线，无法打开终端")
	}
	if !s.Supports(hostID, "shell") {
		return fmt.Errorf("Agent 版本过低：交互终端需要重新安装/升级 Agent")
	}
	s.mu.Lock()
	ac, ok := s.conns[hostID]
	s.mu.Unlock()
	if !ok {
		return fmt.Errorf("Agent 离线，无法打开终端")
	}
	st := &ShellStream{HostID: hostID, ID: id, conn: ac, onOutput: onOutput, onExit: onExit}
	s.shellMu.Lock()
	if len(s.shells) >= 512 {
		s.shellMu.Unlock()
		return fmt.Errorf("终端会话数量已达上限")
	}
	if _, exists := s.shells[shellKey(hostID, id)]; exists {
		s.shellMu.Unlock()
		return fmt.Errorf("终端会话已存在")
	}
	s.shells[shellKey(hostID, id)] = st
	s.shellMu.Unlock()

	if err := ac.send(map[string]any{
		"type": "shell_open", "id": id, "cols": cols, "rows": rows,
	}); err != nil {
		s.shellMu.Lock()
		if s.shells[shellKey(hostID, id)] == st {
			delete(s.shells, shellKey(hostID, id))
		}
		s.shellMu.Unlock()
		return fmt.Errorf("打开终端失败: %w", err)
	}
	return nil
}

// ShellInput 向 Agent shell 写入键盘输入。
func (s *Service) ShellInput(hostID uint, id string, data []byte) error {
	st := s.shellStream(hostID, id)
	if st == nil {
		return fmt.Errorf("终端会话不存在")
	}
	return st.conn.send(map[string]any{
		"type": "shell_input", "id": id,
		"data": base64.StdEncoding.EncodeToString(data),
	})
}

// ShellResize 调整 Agent shell 的终端尺寸。
func (s *Service) ShellResize(hostID uint, id string, cols, rows int) error {
	st := s.shellStream(hostID, id)
	if st == nil {
		return fmt.Errorf("终端会话不存在")
	}
	return st.conn.send(map[string]any{
		"type": "shell_resize", "id": id, "cols": cols, "rows": rows,
	})
}

// CloseShell 关闭 Agent shell（用户显式关闭终端时调用）。
func (s *Service) CloseShell(hostID uint, id string) {
	s.shellMu.Lock()
	st := s.shells[shellKey(hostID, id)]
	if st != nil {
		delete(s.shells, shellKey(hostID, id))
	}
	s.shellMu.Unlock()
	if st != nil {
		_ = st.conn.send(map[string]any{"type": "shell_close", "id": id})
	}
}

func (s *Service) shellStream(hostID uint, id string) *ShellStream {
	s.shellMu.Lock()
	defer s.shellMu.Unlock()
	return s.shells[shellKey(hostID, id)]
}

func (s *Service) onShellOutput(hostID uint, msg map[string]any) {
	id := str(msg["id"])
	st := s.shellStream(hostID, id)
	if st == nil || st.onOutput == nil {
		return
	}
	raw, err := base64.StdEncoding.DecodeString(str(msg["data"]))
	if err != nil || len(raw) == 0 {
		return
	}
	st.onOutput(raw)
}

func (s *Service) onShellExit(hostID uint, msg map[string]any) {
	id := str(msg["id"])
	s.shellMu.Lock()
	st := s.shells[shellKey(hostID, id)]
	if st != nil {
		delete(s.shells, shellKey(hostID, id))
	}
	s.shellMu.Unlock()
	if st == nil {
		return
	}
	code := int(intVal(msg["code"]))
	errMsg := str(msg["error"])
	st.exitOnce.Do(func() {
		if st.onExit != nil {
			st.onExit(code, errMsg)
		}
	})
}

// closeShellsForConn 连接断开：该连接上打开的 shell 全部通知关闭，
// 避免面板终端会话误以为还活着。
func (s *Service) closeShellsForConn(c *conn, reason string) {
	s.shellMu.Lock()
	var closed []*ShellStream
	for k, st := range s.shells {
		if st.conn == c {
			delete(s.shells, k)
			closed = append(closed, st)
		}
	}
	s.shellMu.Unlock()
	for _, st := range closed {
		st.exitOnce.Do(func() {
			if st.onExit != nil {
				st.onExit(0, reason)
			}
		})
	}
}
