// 非交互命令执行（Agent 侧数据面）。
//
// 面板通过控制 WS 下发 exec_start / exec_cancel，Agent 用系统外壳在本机启动命令，
// stdout+stderr 合并成一路 exec_output 帧流式回传，进程结束时回 exec_exit（带退出码）。
//
// 与 shell_open（交互式 PTY）的区别：没有提示符、没有回显、没有换行转换，
// 输出与退出码可直接作为工具结果交给模型，并支持面板侧的后台转交/await/cancel。
package main

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"

	"zjpanel/backend/internal/shellexec"
)

// 单个 Agent 同时执行的命令数上限：host_exec 允许后台运行（面板侧最多 8 条/会话，
// 多会话叠加），留足余量但不能无限，避免一台主机被命令把资源吃光。
const maxExecSessions = 16

// execOutputChunk 单帧输出上限（base64 后约 43KB），远低于 WS 读限制，
// 既避免一条 16MB 的命令输出把面板的连接内存打爆，也保证输出能及时前进。
const execOutputChunk = 32 * 1024

// agentExecSession 一条运行中的命令。kill 幂等：取消与断连清理可能同时发生。
type agentExecSession struct {
	id   string
	cmd  *exec.Cmd
	once sync.Once
}

func (s *agentExecSession) kill() {
	s.once.Do(func() { shellexec.Kill(s.cmd) })
}

func (c *client) execStart(msg map[string]any) {
	id := str(msg["id"])
	command := str(msg["command"])
	if id == "" || strings.TrimSpace(command) == "" {
		c.sendExecExit(id, -1, "exec_start 缺少 id/command")
		return
	}
	c.execMu.Lock()
	if c.execs == nil {
		c.execs = map[string]*agentExecSession{}
	}
	if _, exists := c.execs[id]; exists {
		c.execMu.Unlock()
		c.sendExecExit(id, -1, "执行会话 ID 重复")
		return
	}
	if len(c.execs) >= maxExecSessions {
		c.execMu.Unlock()
		c.sendExecExit(id, -1, fmt.Sprintf("同时执行的命令已达上限（%d）", maxExecSessions))
		return
	}
	c.execMu.Unlock()

	cmd, err := shellexec.New(command, str(msg["shell"]), str(msg["cwd"]))
	if err != nil {
		c.sendExecExit(id, -1, err.Error())
		return
	}
	// stdout/stderr 合并成同一路：SSH 路径也是合并输出，模型看到的形态保持一致。
	// 同一个 writer 内串行化，跨流顺序不会错乱。
	cmd.Stdout = &execOutputWriter{c: c, id: id}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		c.sendExecExit(id, -1, "启动命令失败: "+err.Error())
		return
	}
	sess := &agentExecSession{id: id, cmd: cmd}
	c.execMu.Lock()
	c.execs[id] = sess
	c.execMu.Unlock()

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
		c.execMu.Lock()
		if c.execs != nil && c.execs[id] == sess {
			delete(c.execs, id)
		}
		c.execMu.Unlock()
		c.sendExecExit(id, code, errMsg)
	}()
}

// execCancel 终止一条运行中的命令（整棵进程树）。命令不存在时静默忽略：
// 面板可能在进程刚好退出时并发取消，属于正常竞态。
func (c *client) execCancel(msg map[string]any) {
	id := str(msg["id"])
	c.execMu.Lock()
	sess := c.execs[id]
	c.execMu.Unlock()
	if sess != nil {
		sess.kill()
	}
}

// closeAllExecs 连接断开：命令输出已经无人消费，立即终止本地进程树，
// 避免主机上留下面板看不到、也管不到的孤儿命令。
func (c *client) closeAllExecs() {
	c.execMu.Lock()
	list := make([]*agentExecSession, 0, len(c.execs))
	for id, sess := range c.execs {
		list = append(list, sess)
		delete(c.execs, id)
	}
	c.execMu.Unlock()
	for _, sess := range list {
		sess.kill()
	}
}

func (c *client) sendExecExit(id string, code int, errMsg string) {
	if id == "" {
		return
	}
	msg := map[string]any{"type": "exec_exit", "id": id, "code": code}
	if errMsg != "" {
		msg["error"] = errMsg
	}
	_ = c.send(msg)
}

// execOutputWriter 把命令输出切成帧发回面板。
// 写失败不返回 error：面板连接抖动不应让正在跑的命令（可能做到一半）无声失败，
// 断连场景由 closeAllExecs 统一终止。
type execOutputWriter struct {
	c  *client
	id string
	mu sync.Mutex
}

func (w *execOutputWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for off := 0; off < len(p); off += execOutputChunk {
		end := off + execOutputChunk
		if end > len(p) {
			end = len(p)
		}
		_ = w.c.send(map[string]any{
			"type": "exec_output", "id": w.id,
			"data": base64.StdEncoding.EncodeToString(p[off:end]),
		})
	}
	return len(p), nil
}
