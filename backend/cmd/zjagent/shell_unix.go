//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/exec"

	"github.com/creack/pty"

	"zjpanel/backend/internal/pkg"
)

type unixShell struct {
	f   *os.File
	cmd *exec.Cmd
}

// startShell Unix/macOS：优先 bash，回退 sh；PTY 提供完整的交互能力（vim/htop 等）。
func startShell(cols, rows int) (shellProc, error) {
	shell := "/bin/bash"
	if _, err := os.Stat(shell); err != nil {
		shell = "/bin/sh"
	}
	cmd := pkg.Command(shell)
	cmd.Env = append(os.Environ(), "TERM=xterm-256color", "LANG=C.UTF-8")
	f, err := pty.StartWithSize(cmd, &pty.Winsize{
		Cols: uint16(orInt(cols, 80)), Rows: uint16(orInt(rows, 24)),
	})
	if err != nil {
		return nil, fmt.Errorf("启动 %s 失败: %w", shell, err)
	}
	return &unixShell{f: f, cmd: cmd}, nil
}

func (s *unixShell) Read(p []byte) (int, error)  { return s.f.Read(p) }
func (s *unixShell) Write(p []byte) (int, error) { return s.f.Write(p) }

func (s *unixShell) Resize(cols, rows int) error {
	return pty.Setsize(s.f, &pty.Winsize{Cols: uint16(orInt(cols, 80)), Rows: uint16(orInt(rows, 24))})
}

func (s *unixShell) Close() error {
	if s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
	}
	return s.f.Close()
}

func (s *unixShell) Wait() (int, error) {
	err := s.cmd.Wait()
	if err == nil {
		return 0, nil
	}
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode(), nil
	}
	return -1, err
}
