package terminal

import (
	"fmt"
	"log/slog"
	"sync"

	"golang.org/x/crypto/ssh"
	"gorm.io/gorm"

	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
)

// DialHostByID 供证书部署目标等模块复用：按主机 ID 建立SSH 连接。
func DialHostByID(db *gorm.DB, box *pkg.SecretBox, hostID uint) (*ssh.Client, error) {
	var host model.SshHost
	if err := db.First(&host, hostID).Error; err != nil {
		return nil, fmt.Errorf("SSH 主机不存在")
	}
	return dialSSH(host, box)
}

// dialSSH 用保存的主机凭证建立 SSH 连接（密码或私钥）。
func dialSSH(host model.SshHost, box *pkg.SecretBox) (*ssh.Client, error) {
	cfg := &ssh.ClientConfig{
		User:            host.Username,
		Auth:            []ssh.AuthMethod{},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), // 面板场景：信任用户添加的主机
		Timeout:         15 * timeSec,
	}
	switch host.AuthType {
	case "password":
		pass, err := box.OpenCtx(pkg.CtxSSHPassword, host.PasswordEnc)
		if err != nil {
			return nil, fmt.Errorf("密码解密失败: %w", err)
		}
		cfg.Auth = append(cfg.Auth, ssh.Password(pass))
	case "key":
		pem, err := box.OpenCtx(pkg.CtxSSHPrivateKey, host.PrivateKeyEnc)
		if err != nil {
			return nil, fmt.Errorf("私钥解密失败: %w", err)
		}
		var signer ssh.Signer
		if host.PassphraseEnc != "" {
			pass, err := box.OpenCtx(pkg.CtxSSHPassphrase, host.PassphraseEnc)
			if err != nil {
				return nil, err
			}
			signer, err = ssh.ParsePrivateKeyWithPassphrase([]byte(pem), []byte(pass))
			if err != nil {
				return nil, fmt.Errorf("私钥解析失败: %w", err)
			}
		} else {
			signer, err = ssh.ParsePrivateKey([]byte(pem))
			if err != nil {
				return nil, fmt.Errorf("私钥解析失败: %w", err)
			}
		}
		cfg.Auth = append(cfg.Auth, ssh.PublicKeys(signer))
	case "none":
		// 命令安装 / 仅 Agent 的主机没有 SSH 凭据：文件与命令应走 Agent，
		// 不能把它当成「未知认证类型」抛给运维 Agent，让人误以为是配置写错。
		return nil, fmt.Errorf("主机未配置 SSH 凭据（Agent 托管主机），请通过主机 Agent 操作")
	case "local":
		return nil, fmt.Errorf("内置本机不支持 SSH 连接")
	default:
		return nil, fmt.Errorf("未知认证类型: %s", host.AuthType)
	}
	addr := fmt.Sprintf("%s:%d", host.Host, orDefault(host.Port, 22))
	client, err := ssh.Dial("tcp", addr, cfg)
	if err != nil {
		return nil, fmt.Errorf("SSH 连接失败: %w", err)
	}
	return client, nil
}

// sshClient 返回会话当前的 SSH 连接（断线重连后会换成新连接；不可用时 ok=false）。
func (s *Session) sshClient() (*ssh.Client, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.pty.(*sshPty)
	if !ok || p == nil || p.client == nil {
		return nil, false
	}
	return p.client, true
}

// sshPty 封装一个 SSH shell 通道（双向泵 + resize + 关闭）。
type sshPty struct {
	client  *ssh.Client
	session *ssh.Session
	stdin   ioWriter
	out     ioReader
	closeFn func()
	mu      sync.Mutex
}

func newSSHPty(client *ssh.Client, cols, rows int, onOutput func([]byte), onClose func()) (*sshPty, error) {
	sess, err := client.NewSession()
	if err != nil {
		return nil, err
	}
	term := "xterm-256color"
	if err := sess.RequestPty(term, orDefault(rows, 24), orDefault(cols, 80), nil); err != nil {
		_ = sess.Close()
		return nil, fmt.Errorf("申请 PTY 失败: %w", err)
	}
	stdin, err := sess.StdinPipe()
	if err != nil {
		_ = sess.Close()
		return nil, err
	}
	stdout, err := sess.StdoutPipe()
	if err != nil {
		_ = sess.Close()
		return nil, err
	}
	stderr, err := sess.StderrPipe()
	if err != nil {
		_ = sess.Close()
		return nil, err
	}
	p := &sshPty{client: client, session: sess, stdin: stdin, out: stdout}
	go func() {
		buf := make([]byte, 8192)
		for {
			n, err := stdout.Read(buf)
			if n > 0 {
				onOutput(append([]byte(nil), buf[:n]...))
			}
			if err != nil {
				// stderr 简单排空一次后结束
				_, _ = stderr.Read(make([]byte, 1024))
				onClose()
				return
			}
		}
	}()
	if err := sess.Shell(); err != nil {
		_ = sess.Close()
		return nil, fmt.Errorf("启动 shell 失败: %w", err)
	}
	slog.Debug("ssh pty 建立")
	return p, nil
}

func (p *sshPty) Write(data []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, err := p.stdin.Write(data)
	return err
}

func (p *sshPty) Resize(cols, rows int) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.session.WindowChange(rows, cols)
}

func (p *sshPty) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	_ = p.session.Close()
	_ = p.client.Close()
}
