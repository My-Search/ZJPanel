package nginx

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Probe 通过 Nginx 自己的本地监听器核验配置代次，不读磁盘或面板缓存。
// 运行目录仅允许服务账户访问，探针不经过站点、Lua 或业务 upstream。
type Probe string

var probePath = regexp.MustCompile(`^/[A-Za-z0-9_./-]+$`)

func (p Probe) Config(version uint64) (string, error) {
	if !probePath.MatchString(string(p)) || len(p) > 107 || version == 0 {
		return "", fmt.Errorf("invalid nginx revision probe")
	}
	return fmt.Sprintf("server { listen unix:%s; server_name localhost; access_log off; return 200 '%d'; }\n", p, version), nil
}

func (p Probe) Current() uint64 {
	conn, err := net.DialTimeout("unix", string(p), 250*time.Millisecond)
	if err != nil {
		return 0
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(500 * time.Millisecond))
	if _, err = io.WriteString(conn, "GET / HTTP/1.0\r\nHost: localhost\r\n\r\n"); err != nil {
		return 0
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 32))
	if err != nil {
		return 0
	}
	version, err := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
	if err != nil {
		return 0
	}
	return version
}

// master 启动新 worker 后约 100ms 才通知旧 worker 停止接收连接。
// 首次发布时仅新一代有探针，单次读到新版本并不意味着业务监听器已经切换。
func (p Probe) Wait(version uint64) error {
	var since time.Time
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(40 * time.Millisecond) {
		if p.Current() != version {
			since = time.Time{}
			continue
		}
		if since.IsZero() {
			since = time.Now()
		} else if time.Since(since) >= 200*time.Millisecond {
			return nil
		}
	}
	return fmt.Errorf("nginx did not confirm revision %d", version)
}
