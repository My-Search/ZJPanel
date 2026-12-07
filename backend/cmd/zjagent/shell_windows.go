//go:build windows

package main

import (
	"context"
	"fmt"
	"os/exec"

	"github.com/UserExistsError/conpty"
)

type conPtyShell struct {
	p *conpty.ConPty
}

// startShell Windows 使用 ConPTY（Windows 10 1809+）：powershell.exe 优先，回退 cmd.exe。
// 老系统没有 ConPTY 时明确报错，面板终端会提示改用 SSH。
func startShell(cols, rows int) (shellProc, error) {
	if !conpty.IsConPtyAvailable() {
		return nil, fmt.Errorf("当前 Windows 版本不支持 ConPTY（需要 Windows 10 1809 及以上）")
	}
	cmdLine := "powershell.exe -NoLogo"
	if _, err := exec.LookPath("powershell.exe"); err != nil {
		if _, err2 := exec.LookPath("cmd.exe"); err2 != nil {
			return nil, fmt.Errorf("未找到 powershell.exe 或 cmd.exe")
		}
		cmdLine = "cmd.exe"
	}
	p, err := conpty.Start(cmdLine, conpty.ConPtyDimensions(orInt(cols, 80), orInt(rows, 24)))
	if err != nil {
		return nil, err
	}
	return &conPtyShell{p: p}, nil
}

func (s *conPtyShell) Read(p []byte) (int, error)  { return s.p.Read(p) }
func (s *conPtyShell) Write(p []byte) (int, error) { return s.p.Write(p) }

func (s *conPtyShell) Resize(cols, rows int) error {
	return s.p.Resize(orInt(cols, 80), orInt(rows, 24))
}

func (s *conPtyShell) Close() error { return s.p.Close() }

func (s *conPtyShell) Wait() (int, error) {
	code, err := s.p.Wait(context.Background())
	if err != nil {
		return -1, err
	}
	return int(code), nil
}
