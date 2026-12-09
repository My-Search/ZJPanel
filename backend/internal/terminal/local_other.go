//go:build !unix

package terminal

import (
	"errors"

	"zjpanel/backend/internal/i18n"
)

// 非 Linux 平台（本地开发）不支持本地 PTY 终端；SSH 终端不受影响。
func newLocalPty(cols, rows int, onOutput func([]byte), onClose func()) (ptyHandle, error) {
	return nil, errors.New(i18n.L("terminal.local_unsupported", nil))
}

type ptyHandle interface {
	Write([]byte) error
	Resize(cols, rows int) error
	Close()
}
