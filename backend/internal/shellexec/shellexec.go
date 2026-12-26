// Package shellexec 按平台构造「一次性命令」的 exec.Cmd，并负责整棵进程树的终止。
//
// 使用方：
//   - cmd/zjagent：host_exec 的 Agent 通道（面板下发命令，Agent 在本机执行）；
//   - internal/opsagent：内置「本机」主机的命令执行（面板进程内直接跑）。
//
// 设计要点：
//   - 一律经系统外壳执行，这样 && / 管道 / 重定向 / 环境变量都按用户直觉工作；
//   - 默认外壳取平台常识值（Unix sh -lc、Windows cmd /c），可用 shell 参数显式指定
//     bash / powershell，指定了但系统没有该外壳时明确报错，不静默降级成另一种语义；
//   - 命令以独立进程组/会话启动，取消时按整棵树终止：只杀首进程会给主机留下
//     一堆被拉起的子进程（nginx、sleep、后台脚本），下一次同端口操作就撞占用。
package shellexec

import (
	"fmt"
	"os/exec"
	"strings"
)

// New 构造命令。shell 为空表示平台默认外壳；cwd 为空表示继承调用方工作目录。
func New(command, shell, cwd string) (*exec.Cmd, error) {
	if strings.TrimSpace(command) == "" {
		return nil, fmt.Errorf("命令为空")
	}
	cmd, err := newCommand(command, shell)
	if err != nil {
		return nil, err
	}
	if cwd != "" {
		cmd.Dir = cwd
	}
	return cmd, nil
}

// ShellNames 返回当前平台支持的外壳名（用于错误提示，按平台排列）。
func ShellNames() []string { return shellNames }

// envDefault 是命令环境缺失/为空时补上的键值。systemd 之类的服务环境往往没有
// HOME/USER，sh -lc 启动后 go 等工具会因找不到用户目录而报 module cache not found。
type envDefault struct {
	key   string
	value string
}

// withEnvDefaults 补齐缺失或值为空的环境变量，保留调用方已有值；空值也按缺失处理。
func withEnvDefaults(env []string, defaults []envDefault) []string {
	out := append([]string(nil), env...)
	index := make(map[string]int, len(out))
	for i, kv := range out {
		key, _, ok := strings.Cut(kv, "=")
		if !ok || key == "" {
			continue
		}
		if _, exists := index[key]; !exists {
			index[key] = i
		}
	}
	for _, d := range defaults {
		if d.key == "" || d.value == "" {
			continue
		}
		if i, ok := index[d.key]; ok {
			if _, value, _ := strings.Cut(out[i], "="); strings.TrimSpace(value) != "" {
				continue
			}
			out[i] = d.key + "=" + d.value
			continue
		}
		index[d.key] = len(out)
		out = append(out, d.key+"="+d.value)
	}
	return out
}
