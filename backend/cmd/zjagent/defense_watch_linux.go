//go:build linux

package main

import (
	"context"
	"fmt"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func markOwner(st os.FileInfo) string {
	s := st.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%d:%d", s.Uid, s.Gid)
}

type fileWatch struct {
	fd          int
	descriptors map[string]int
}

func newFileWatch() *fileWatch { return &fileWatch{fd: -1} }
func (w *fileWatch) close() {
	if w.fd >= 0 {
		_ = unix.Close(w.fd)
		w.fd = -1
	}
	w.descriptors = nil
}
func (w *fileWatch) reset(dirs []string) bool {
	if len(dirs) == 0 {
		w.close()
		return false
	}
	if w.fd < 0 {
		fd, e := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
		if e != nil {
			return false
		}
		w.fd = fd
	}
	wanted := map[string]int{}
	all := true
	// 对路径重新 add 可修复目录被替换后失效的 watch；同一 inode 返回已有 wd。
	for _, p := range dirs {
		wd, err := unix.InotifyAddWatch(w.fd, p, unix.IN_CREATE|unix.IN_DELETE|unix.IN_CLOSE_WRITE|unix.IN_MOVED_FROM|unix.IN_MOVED_TO|unix.IN_ATTRIB|unix.IN_DELETE_SELF|unix.IN_MOVE_SELF|unix.IN_ONLYDIR|unix.IN_DONT_FOLLOW)
		if err != nil {
			all = false
			continue
		}
		wanted[p] = wd
	}
	for path, wd := range w.descriptors {
		if _, exists := wanted[path]; !exists {
			_, _ = unix.InotifyRmWatch(w.fd, uint32(wd))
		}
	}
	w.descriptors = wanted
	return all
}
func (w *fileWatch) wait(ctx context.Context, maxDelay time.Duration) bool {
	if w.fd < 0 {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(maxDelay):
			return true
		}
	}
	deadline := time.Now().Add(maxDelay)
	fds := []unix.PollFd{{Fd: int32(w.fd), Events: unix.POLLIN}}
	for time.Now().Before(deadline) && ctx.Err() == nil {
		n, err := unix.Poll(fds, 500)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			w.close()
			break
		}
		if n > 0 {
			// 只用通知唤醒；不信任事件携带的文件名。合并一轮部署产生的一连串写入。
			select {
			case <-ctx.Done():
				return false
			case <-time.After(time.Second):
			}
			var b [64 << 10]byte
			for range 16 {
				if n, err := unix.Read(w.fd, b[:]); err != nil || n == 0 {
					break
				}
			}
			break
		}
	}
	return ctx.Err() == nil
}
