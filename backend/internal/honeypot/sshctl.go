package honeypot

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"zjpanel/backend/internal/pkg"
)

type sshdSystemd struct {
	mu sync.Mutex
}

func (s *sshdSystemd) Running() bool {
	for _, unit := range []string{"ssh", "sshd"} {
		if out, err := pkg.Command("systemctl", "is-active", unit).Output(); err == nil && strings.TrimSpace(string(out)) == "active" {
			return true
		}
	}
	return false
}

func (s *sshdSystemd) Stop() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.Running() {
		return nil
	}
	for _, unit := range []string{"ssh", "sshd"} {
		if err := pkg.Command("systemctl", "stop", unit).Run(); err == nil {
			return nil
		}
	}
	return nil
}

func (s *sshdSystemd) Start() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Running() {
		return nil
	}
	for _, unit := range []string{"ssh", "sshd"} {
		if err := pkg.Command("systemctl", "start", unit).Run(); err == nil {
			return nil
		}
	}
	return os.ErrInvalid
}

func DefaultSSHController(dataDir string) SSHController {
	if os.Getenv("OS") == "Windows_NT" {
		return nil
	}
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return nil
	}
	if _, err := exec.LookPath("systemctl"); err != nil {
		return nil
	}
	marker := filepath.Join(dataDir, ".takeover")
	if _, err := os.Stat(marker); err != nil {
		_ = os.MkdirAll(filepath.Dir(marker), 0o700)
		_ = os.WriteFile(marker, []byte(time.Now().Format(time.RFC3339)), 0o600)
	}
	return &sshdSystemd{}
}
