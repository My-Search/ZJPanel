package agent

import (
	"encoding/base64"
	"fmt"
	"sync"
)

// ExecStream 面板侧的非交互命令执行流（host_exec 的 Agent 通道）。
//
// 与 ShellStream 的区别：
//   - 没有 PTY，Agent 回传的是纯 stdout+stderr 与最终退出码，可直接作为工具结果；
//   - 一条流只跑一条命令，进程结束即结束（面板侧后台/await 语义由 opsagent 负责）。
//
// 帧协议（控制 WS 上的数据面，不属于指令队列）：
//
//	面板 → Agent: {"type":"exec_start","id","command","shell","cwd"}
//	              {"type":"exec_cancel","id"}
//	Agent → 面板: {"type":"exec_output","id","data":"<base64>"}
//	              {"type":"exec_exit","id","code","error"}
//
// 走数据面而不是 cmd 队列的原因：cmdQueue 是「一次请求一次 ack」的短指令模型，
// 没有流式输出、没有中途取消、也没有断连即终止的语义，长命令会把超时打穿。
type ExecStream struct {
	HostID   uint
	ID       string
	conn     *conn
	onOutput func([]byte)
	onExit   func(code int, errMsg string)
	exitOnce sync.Once
}

// maxExecStreams 面板侧单主机并发执行上限：Agent 侧另有 maxExecSessions 兜底，
// 这里先挡一层，避免超出上限的请求把错误拖到数据面才暴露。
const maxExecStreams = 32

func execKey(hostID uint, id string) string {
	return fmt.Sprintf("%d/%s", hostID, id)
}

// StartExec 向 Agent 下发一条命令并开始接收输出。
// shell 为空表示目标机的平台默认外壳（Unix sh、Windows cmd）。
func (s *Service) StartExec(hostID uint, id, command, shell, cwd string,
	onOutput func([]byte), onExit func(code int, errMsg string)) error {
	if id == "" {
		return fmt.Errorf("缺少执行会话 ID")
	}
	if command == "" {
		return fmt.Errorf("命令为空")
	}
	if !s.Online(hostID) {
		return fmt.Errorf("Agent 离线，无法执行命令")
	}
	if !s.Supports(hostID, "exec") {
		return fmt.Errorf("Agent 版本过低：远程执行需要重新安装/升级 Agent")
	}
	s.mu.Lock()
	ac, ok := s.conns[hostID]
	s.mu.Unlock()
	if !ok {
		return fmt.Errorf("Agent 离线，无法执行命令")
	}

	st := &ExecStream{HostID: hostID, ID: id, conn: ac, onOutput: onOutput, onExit: onExit}
	s.execMu.Lock()
	if len(s.execs) >= maxExecStreams {
		s.execMu.Unlock()
		return fmt.Errorf("本机并发执行的命令数已达上限（%d）", maxExecStreams)
	}
	if _, exists := s.execs[execKey(hostID, id)]; exists {
		s.execMu.Unlock()
		return fmt.Errorf("执行会话已存在")
	}
	s.execs[execKey(hostID, id)] = st
	s.execMu.Unlock()

	payload := map[string]any{"type": "exec_start", "id": id, "command": command}
	if shell != "" {
		payload["shell"] = shell
	}
	if cwd != "" {
		payload["cwd"] = cwd
	}
	if err := ac.send(payload); err != nil {
		s.execMu.Lock()
		if s.execs[execKey(hostID, id)] == st {
			delete(s.execs, execKey(hostID, id))
		}
		s.execMu.Unlock()
		return fmt.Errorf("下发执行失败: %w", err)
	}
	return nil
}

// CancelExec 通知 Agent 终止命令（整棵进程树）。
// 目标流不存在时返回错误，调用方据此判断「是否还在运行」。
func (s *Service) CancelExec(hostID uint, id string) error {
	st := s.execStream(hostID, id)
	if st == nil {
		return fmt.Errorf("执行会话不存在")
	}
	return st.conn.send(map[string]any{"type": "exec_cancel", "id": id})
}

func (s *Service) execStream(hostID uint, id string) *ExecStream {
	s.execMu.Lock()
	defer s.execMu.Unlock()
	return s.execs[execKey(hostID, id)]
}

func (s *Service) removeExecStream(hostID uint, id string, st *ExecStream) {
	s.execMu.Lock()
	if s.execs != nil && s.execs[execKey(hostID, id)] == st {
		delete(s.execs, execKey(hostID, id))
	}
	s.execMu.Unlock()
}

func (s *Service) onExecOutput(hostID uint, msg map[string]any) {
	st := s.execStream(hostID, str(msg["id"]))
	if st == nil || st.onOutput == nil {
		return
	}
	raw, err := base64.StdEncoding.DecodeString(str(msg["data"]))
	if err != nil || len(raw) == 0 {
		return
	}
	st.onOutput(raw)
}

func (s *Service) onExecExit(hostID uint, msg map[string]any) {
	id := str(msg["id"])
	st := s.execStream(hostID, id)
	if st == nil {
		return
	}
	s.removeExecStream(hostID, id, st)
	code := int(intVal(msg["code"]))
	errMsg := str(msg["error"])
	st.exitOnce.Do(func() {
		if st.onExit != nil {
			st.onExit(code, errMsg)
		}
	})
}

// closeExecsForConn 连接断开：该连接上运行的命令已无人消费输出，逐个通知调用方
// （opsagent 借它把任务收尾成失败），避免任务永远停在 running。
//
// 这里不负责终止目标机进程：Agent 侧连接断开时会自己 closeAllExecs。
func (s *Service) closeExecsForConn(c *conn, reason string) {
	s.execMu.Lock()
	var closed []*ExecStream
	for k, st := range s.execs {
		if st.conn == c {
			delete(s.execs, k)
			closed = append(closed, st)
		}
	}
	s.execMu.Unlock()
	for _, st := range closed {
		st.exitOnce.Do(func() {
			if st.onExit != nil {
				st.onExit(-1, reason)
			}
		})
	}
}
