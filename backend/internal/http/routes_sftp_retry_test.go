package httpapi

import (
	"errors"
	"io"
	"os"
	"testing"

	sftplib "github.com/pkg/sftp"
)

// SFTP 应用级错误（路径不存在/无权限）不能触发 Drop+重拨：
// 连接本身是好的，Drop 会关掉其它并发请求正在用的共享连接。
func TestIsConnErr(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"no such file", &sftplib.StatusError{Code: uint32(sftplib.ErrSSHFxNoSuchFile)}, false},
		{"permission denied", &sftplib.StatusError{Code: uint32(sftplib.ErrSSHFxPermissionDenied)}, false},
		{"os not exist", os.ErrNotExist, false},
		{"os permission", os.ErrPermission, false},
		{"io eof", io.EOF, true},
		{"closed pipe", io.ErrClosedPipe, true},
		{"unknown", errors.New("boom"), true},
	}
	for _, c := range cases {
		if got := isConnErr(c.err); got != c.want {
			t.Errorf("%s: isConnErr=%v, want %v", c.name, got, c.want)
		}
	}
}