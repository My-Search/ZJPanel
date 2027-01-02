package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"time"

	"zjpanel/backend/internal/agentproto"
	"zjpanel/backend/internal/pkg"
)

func logState(ctx context.Context, source, state string) {
	updateMonitor(func(h *agentproto.DefenseHealth) {
		if ctx.Err() == nil {
			h.Source = source
			h.LogStatus = state
		}
	})
}
func publishLine(ctx context.Context, out chan<- string, line string) error {
	if line == "" {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case out <- line:
		updateMonitor(func(h *agentproto.DefenseHealth) { h.LastRead = time.Now().Unix(); h.LogStatus = "ready" })
		return nil
	}
}

func streamSSH(ctx context.Context, out chan<- string) {
	for ctx.Err() == nil {
		logState(ctx, "", "starting")
		if _, err := exec.LookPath("journalctl"); err == nil {
			// 无权限或不存在日志单元时 journalctl 也可能成功启动，先检查可读性。
			probe, cancel := context.WithTimeout(ctx, 4*time.Second)
			last, err := pkg.CommandContext(probe, "journalctl", "-q", "-u", "ssh", "-u", "sshd", "-n", "1", "-o", "cat", "--no-pager").Output()
			cancel()
			if err == nil && len(last) > 0 {
				followJournal(ctx, out)
			}
		}
		for _, p := range []string{"/var/log/auth.log", "/var/log/secure"} {
			if ctx.Err() != nil {
				return
			}
			if err := followAuth(ctx, p, time.Second, out); err != nil && !errors.Is(err, os.ErrNotExist) {
				logf("SSH 认证日志读取中断：%v", err)
			}
		}
		logState(ctx, "", "error")
		select {
		case <-ctx.Done():
			return
		case <-time.After(15 * time.Second):
		}
	}
}
func followJournal(parent context.Context, out chan<- string) {
	ctx, cancel := context.WithCancel(parent)
	cmd := pkg.CommandContext(ctx, "journalctl", "-f", "-q", "-o", "cat", "-n", "0", "-u", "ssh", "-u", "sshd")
	pipe, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		cancel()
		return
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	logState(ctx, "journald", "ready")
	sc := bufio.NewScanner(pipe)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		if publishLine(ctx, out, sc.Text()) != nil {
			return
		}
	}
}

// ReadSlice 到 EOF 后仍可继续读取；半行跨轮询拼接，换 inode 或 copytruncate 则从头读新文件。
func followAuth(ctx context.Context, name string, interval time.Duration, out chan<- string) error {
	f, err := os.Open(name)
	if err != nil {
		return err
	}
	return followAuthFile(ctx, name, f, interval, out)
}

// name 始终指向当前日志。f 可能在打开后、首次读取前就已被轮换。
func followAuthFile(ctx context.Context, name string, f *os.File, interval time.Duration, out chan<- string) error {
	defer func() { _ = f.Close() }()
	pos, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	logState(ctx, name, "ready")
	r := bufio.NewReaderSize(f, 64<<10)
	tk := time.NewTicker(interval)
	defer tk.Stop()
	// copytruncate 后若新日志在一次轮询内已经长过旧游标，仅比较大小会漏读。
	// 保留游标之前最多 64 字节作为锚点，不将认证日志写入状态文件。
	var anchor [64]byte
	anchorLen := int(min(pos, int64(len(anchor))))
	if anchorLen > 0 {
		if _, err := f.ReadAt(anchor[:anchorLen], pos-int64(anchorLen)); err != nil {
			return err
		}
	}
	var partial []byte
	discard := false
	for ctx.Err() == nil {
		piece, e := r.ReadSlice('\n')
		pos += int64(len(piece))
		if len(piece) >= len(anchor) {
			anchorLen = copy(anchor[:], piece[len(piece)-len(anchor):])
		} else if len(piece) > 0 {
			keep := min(anchorLen, len(anchor)-len(piece))
			copy(anchor[:], anchor[anchorLen-keep:anchorLen])
			anchorLen = keep + copy(anchor[keep:], piece)
		}
		if len(partial)+len(piece) > 1<<20 {
			discard = true
			partial = nil
			logState(ctx, name, "partial")
		}
		if !discard {
			partial = append(partial, piece...)
		}
		if e == nil {
			if !discard && len(partial) > 0 {
				if err = publishLine(ctx, out, string(partial[:len(partial)-1])); err != nil {
					return err
				}
			}
			partial = partial[:0]
			discard = false
			continue
		}
		if errors.Is(e, bufio.ErrBufferFull) {
			continue
		}
		if !errors.Is(e, io.EOF) {
			return e
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tk.C:
		}
		st, e := os.Stat(name)
		if e != nil {
			logState(ctx, name, "error")
			if errors.Is(e, os.ErrNotExist) {
				continue
			}
			return e
		}
		cur, e := f.Stat()
		if e != nil {
			return e
		}
		rotated := !os.SameFile(st, cur) || st.Size() < pos
		if !rotated && anchorLen > 0 {
			var check [64]byte
			if _, err := f.ReadAt(check[:anchorLen], pos-int64(anchorLen)); err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			rotated = !bytes.Equal(check[:anchorLen], anchor[:anchorLen])
		}
		if rotated {
			nf, e := os.Open(name)
			if e != nil {
				return e
			}
			_ = f.Close()
			f = nf
			r.Reset(f)
			pos = 0
			anchorLen = 0
			partial = nil
			discard = false
		}
		logState(ctx, name, "ready")
	}
	return ctx.Err()
}
