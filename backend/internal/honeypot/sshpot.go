package honeypot

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"zjpanel/backend/internal/agentproto"
)

const (
	sshHandshakeTimeout = 20 * time.Second
	sshMaxDuration      = 5 * time.Minute
	sshMaxCommands      = 100
	sshMaxConnsTotal    = 128
)

func (e *Engine) hostSigner() (ssh.Signer, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if s := e.keys.signer; s != nil {
		return s, nil
	}
	dir := e.cfg.StateDir
	if dir == "" {
		dir = os.TempDir()
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "ssh_host_rsa_key")
	if b, err := os.ReadFile(path); err == nil {
		if s, err := ssh.ParsePrivateKey(b); err == nil {
			e.keys.signer = s
			return s, nil
		}
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	if err := os.WriteFile(path, pemBytes, 0o600); err != nil {
		return nil, err
	}
	s, err := ssh.ParsePrivateKey(pemBytes)
	if err != nil {
		return nil, err
	}
	e.keys.signer = s
	return s, nil
}

type hostKeyCache struct {
	signer ssh.Signer
}

func evAction(action string) string {
	if action == "banned" {
		return "banned"
	}
	return "alert"
}

func (e *Engine) buildSSHCfg() (*ssh.ServerConfig, error) {
	signer, err := e.hostSigner()
	if err != nil {
		return nil, err
	}
	sshCfg := &ssh.ServerConfig{
		ServerVersion: "SSH-2.0-OpenSSH_8.9p1 Ubuntu-3ubuntu0.10",
		PasswordCallback: func(c ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			ip := clientIPFromRemote(c.RemoteAddr().String())
			if e.tryUnlockChain(ip, string(pass)) || e.isChainSecret(string(pass)) {
				return nil, nil
			}
			action, n := e.hit(ip)
			if e.allowEmit(ip, "hp_login", 2*time.Second) {
				e.mu.Lock()
				e.status.Logins++
				e.mu.Unlock()
				e.emit(agentproto.Event{
					Kind: "hp_ssh_login", Severity: "warn", IP: ip,
					User: c.User(), Method: "password", Process: "sshd", Action: evAction(action),
					Detail:   "蜜罐捕获 SSH 口令尝试",
					Evidence: map[string]any{"password": string(pass), "clientVersion": string(c.ClientVersion()), "windowHits": n},
				})
			}
			return nil, nil
		},
		PublicKeyCallback: func(c ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			ip := clientIPFromRemote(c.RemoteAddr().String())
			action, n := e.hit(ip)
			if e.allowEmit(ip, "hp_pubkey", 5*time.Second) {
				e.emit(agentproto.Event{
					Kind: "hp_ssh_login", Severity: "info", IP: ip,
					User: c.User(), Method: "publickey", Process: "sshd", Action: evAction(action),
					Detail:   "蜜罐捕获 SSH 公钥尝试",
					Evidence: map[string]any{"fingerprint": ssh.FingerprintSHA256(key), "clientVersion": string(c.ClientVersion()), "windowHits": n},
				})
			}
			return nil, nil
		},
	}
	sshCfg.AddHostKey(signer)
	return sshCfg, nil
}

func (e *Engine) startSSH(ctx context.Context) error {
	sshCfg, err := e.buildSSHCfg()
	if err != nil {
		return err
	}
	e.mu.Lock()
	e.sshCfg = sshCfg
	e.rootCtx = ctx
	e.mu.Unlock()
	return e.listenSSH(ctx, sshCfg)
}

func (e *Engine) listenSSH(parent context.Context, sshCfg *ssh.ServerConfig) error {
	cfg := e.snapshotCfg()
	ln, err := net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", cfg.Policy.SSHPort))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(parent)
	e.mu.Lock()
	e.sshLn = ln
	e.sshCancel = cancel
	e.status.SSHAddr = ln.Addr().String()
	e.status.SSHErr = ""
	e.mu.Unlock()
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	go func() {
		var backoff time.Duration
		for {
			conn, err := ln.Accept()
			if err != nil {
				select {
				case <-ctx.Done():
					return
				default:
				}
				if backoff == 0 {
					backoff = 10 * time.Millisecond
				} else {
					backoff *= 2
				}
				if backoff > time.Second {
					backoff = time.Second
				}
				time.Sleep(backoff)
				continue
			}
			backoff = 0
			ip := clientIPFromRemote(conn.RemoteAddr().String())
			perIP, total := e.incConns(ip, 1)
			if perIP > cfg.Policy.MaxPerIP || total > sshMaxConnsTotal {
				e.incConns(ip, -1)
				_ = conn.Close()
				continue
			}
			go func(c net.Conn, clientIP string) {
				defer e.incConns(clientIP, -1)
				defer c.Close()
				e.serveSSH(ctx, c, clientIP, sshCfg)
			}(conn, ip)
		}
	}()
	return nil
}

func (e *Engine) stopSSHListener() {
	e.mu.Lock()
	cancel := e.sshCancel
	ln := e.sshLn
	e.sshCancel = nil
	e.sshLn = nil
	e.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if ln != nil {
		_ = ln.Close()
	}
}

func (e *Engine) restartSSHListener() {
	e.mu.Lock()
	parent := e.rootCtx
	cfg := e.sshCfg
	port := e.cfg.Policy.SSHPort
	e.mu.Unlock()
	if parent == nil {
		return
	}
	if cfg == nil {
		sshCfg, err := e.buildSSHCfg()
		if err != nil {
			e.mu.Lock()
			e.status.SSHErr = err.Error()
			e.mu.Unlock()
			return
		}
		cfg = sshCfg
	}
	_ = WaitPortFree(port, 4*time.Second)
	if err := e.listenSSH(parent, cfg); err != nil {
		e.mu.Lock()
		e.status.SSHErr = err.Error()
		e.mu.Unlock()
	}
}

func (e *Engine) serveSSH(ctx context.Context, raw net.Conn, ip string, sshCfg *ssh.ServerConfig) {
	_ = raw.SetDeadline(time.Now().Add(sshHandshakeTimeout))
	sc, chans, reqs, err := ssh.NewServerConn(raw, sshCfg)
	if err != nil {
		return
	}
	defer sc.Close()
	_ = raw.SetDeadline(time.Time{})
	go ssh.DiscardRequests(reqs)

	sessionCtx, cancel := context.WithTimeout(ctx, sshMaxDuration)
	defer cancel()
	go func() {
		<-sessionCtx.Done()
		_ = sc.Close()
	}()

	st := &sessionState{cwd: "/root", user: sc.User()}
	started := time.Now()
	e.mu.Lock()
	e.status.ActiveSessions++
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		e.status.ActiveSessions--
		e.mu.Unlock()
	}()

	var wg sync.WaitGroup
	for newCh := range chans {
		if newCh.ChannelType() != "session" {
			_ = newCh.Reject(ssh.Prohibited, "administratively prohibited")
			continue
		}
		ch, chReqs, err := newCh.Accept()
		if err != nil {
			continue
		}
		wg.Add(1)
		go func(c ssh.Channel, r <-chan *ssh.Request) {
			defer wg.Done()
			defer c.Close()
			e.handleSession(c, r, st)
		}(ch, chReqs)
	}
	wg.Wait()
	cmds, downloads, method := st.summary()
	ev := map[string]any{"commands": cmds, "durationSec": int(time.Since(started).Seconds()), "method": method}
	if len(downloads) > 0 {
		ev["downloads"] = downloads
	}
	if n := len(cmds); n > 0 {
		e.mu.Lock()
		e.status.Commands += uint64(n)
		e.mu.Unlock()
	}
	if len(cmds) > 0 || len(downloads) > 0 {
		e.emit(agentproto.Event{
			Kind: "hp_ssh_session", Severity: "warn", IP: ip, User: sc.User(), Process: "sshd",
			Method: method, Action: "alert", Detail: "蜜罐交互会话结束", Evidence: ev,
		})
	}
}

type sessionState struct {
	mu         sync.Mutex
	cmds       []string
	downloads  []string
	cwd        string
	user       string
	methodUsed string
}

func (s *sessionState) add(cmd, method string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.cmds) >= sshMaxCommands {
		return false
	}
	cmd = strings.TrimSpace(cmd)
	if cmd != "" {
		if len(cmd) > 512 {
			cmd = cmd[:512]
		}
		s.cmds = append(s.cmds, cmd)
		if method != "" {
			s.methodUsed = method
		}
	}
	return len(s.cmds) < sshMaxCommands
}

func (s *sessionState) runCommand(raw, method string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out, quit := fakeCommand(raw, &s.cwd, s.cmds)
	cmd := strings.TrimSpace(raw)
	if cmd != "" && len(s.cmds) < sshMaxCommands {
		if len(cmd) > 512 {
			cmd = cmd[:512]
		}
		s.cmds = append(s.cmds, cmd)
		if method != "" {
			s.methodUsed = method
		}
		fields := strings.Fields(cmd)
		if fields[0] == "curl" || fields[0] == "wget" {
			for _, f := range fields[1:] {
				if strings.HasPrefix(f, "http://") || strings.HasPrefix(f, "https://") || strings.HasPrefix(f, "ftp://") {
					if len(s.downloads) < 32 {
						s.downloads = append(s.downloads, f)
					}
				}
			}
		}
	}
	return out, quit
}

func (s *sessionState) summary() (cmds, downloads []string, method string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cmds = append([]string{}, s.cmds...)
	downloads = append([]string{}, s.downloads...)
	method = s.methodUsed
	if method == "" {
		method = "shell"
	}
	return
}

func (e *Engine) handleSession(ch ssh.Channel, reqs <-chan *ssh.Request, st *sessionState) {
	for req := range reqs {
		switch req.Type {
		case "env", "pty-req", "window-change":
			_ = req.Reply(true, nil)
		case "shell":
			_ = req.Reply(true, nil)
			st.add("", "shell")
			e.fakeShell(ch, st)
			_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			return
		case "exec":
			var payload struct{ Command string }
			_ = ssh.Unmarshal(req.Payload, &payload)
			_ = req.Reply(true, nil)
			out, _ := st.runCommand(payload.Command, "exec")
			_, _ = io.WriteString(ch, crlf(out))
			_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
			return
		default:
			_ = req.Reply(false, nil)
		}
	}
}

func (e *Engine) fakeShell(ch ssh.Channel, st *sessionState) {
	prompt := func() string {
		st.mu.Lock()
		cwd, user := st.cwd, st.user
		st.mu.Unlock()
		if user == "" {
			user = "root"
		}
		return user + "@web-prod-01:" + shortCwd(cwd) + "# "
	}
	_, _ = io.WriteString(ch, "Welcome to Ubuntu 22.04.4 LTS (GNU/Linux 5.15.0-91-generic x86_64)\r\n\r\n")
	_, _ = io.WriteString(ch, prompt())
	buf := make([]byte, 1024)
	var line []byte
	lastCR := false
	runLine := func() bool {
		cmd := string(line)
		line = line[:0]
		_, _ = io.WriteString(ch, "\r\n")
		out, quit := st.runCommand(cmd, "shell")
		if out != "" {
			_, _ = io.WriteString(ch, crlf(out))
		}
		if quit {
			_, _ = io.WriteString(ch, prompt())
			return false
		}
		_, _ = io.WriteString(ch, prompt())
		return true
	}
	for {
		n, err := ch.Read(buf)
		if n == 0 && err != nil {
			return
		}
		for _, b := range buf[:n] {
			switch {
			case b == '\r':
				lastCR = true
				if !runLine() {
					return
				}
			case b == '\n':
				if lastCR {
					lastCR = false
					continue
				}
				lastCR = false
				if !runLine() {
					return
				}
			case b == 0x7f || b == 0x08:
				if len(line) > 0 {
					line = line[:len(line)-1]
					_, _ = ch.Write([]byte("\b \b"))
				}
			case b == 0x03:
				line = line[:0]
				_, _ = io.WriteString(ch, "^C\r\n"+prompt())
			case b == 0x04:
				if len(line) == 0 {
					_, _ = io.WriteString(ch, "logout\r\n")
					return
				}
			case b >= 0x20:
				lastCR = false
				if len(line) < 512 {
					line = append(line, b)
					_, _ = ch.Write([]byte{b})
				}
			}
		}
		if err != nil {
			return
		}
	}
}

func crlf(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\n", "\r\n")
}

func shortCwd(cwd string) string {
	if cwd == "/root" || cwd == "" {
		return "~"
	}
	return cwd
}
