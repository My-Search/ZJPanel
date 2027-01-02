package agentproto

import "fmt"

type HoneypotPolicy struct {
	Enabled       bool `json:"enabled"`
	SSHPort       int  `json:"sshPort"`
	HTTPDecoy     bool `json:"httpDecoy"`
	HTTPPort      int  `json:"httpPort"`
	AutoBan       bool `json:"autoBan"`
	BanThreshold  int  `json:"banThreshold"`
	BanWindowSecs int  `json:"banWindowSecs"`
	BanSeconds    int  `json:"banSeconds"`
	MaxPerIP      int  `json:"maxPerIp"`
}

func DefaultHoneypotPolicy() HoneypotPolicy {
	return HoneypotPolicy{
		SSHPort:       2222,
		HTTPDecoy:     true,
		HTTPPort:      18089,
		AutoBan:       false,
		BanThreshold:  3,
		BanWindowSecs: 600,
		BanSeconds:    21600,
		MaxPerIP:      10,
	}
}

func (p *HoneypotPolicy) Normalize() error {
	if p.SSHPort == 0 {
		p.SSHPort = 2222
	}
	if p.HTTPPort == 0 {
		p.HTTPPort = 18089
	}
	if p.BanThreshold == 0 {
		p.BanThreshold = 3
	}
	if p.BanWindowSecs == 0 {
		p.BanWindowSecs = 600
	}
	if p.BanSeconds == 0 {
		p.BanSeconds = 21600
	}
	if p.MaxPerIP == 0 {
		p.MaxPerIP = 10
	}
	if p.SSHPort < 1 || p.SSHPort > 65535 || p.SSHPort == 22 {
		return fmt.Errorf("honeypot.sshPort")
	}
	if p.HTTPPort < 1024 || p.HTTPPort > 65535 || p.HTTPPort == p.SSHPort {
		return fmt.Errorf("honeypot.httpPort")
	}
	p.BanThreshold = max(1, min(100, p.BanThreshold))
	p.BanWindowSecs = max(60, min(86400, p.BanWindowSecs))
	p.BanSeconds = max(60, min(604800, p.BanSeconds))
	p.MaxPerIP = max(1, min(64, p.MaxPerIP))
	return nil
}

type HoneypotStatus struct {
	State          string `json:"state"`
	SSHAddr        string `json:"sshAddr,omitempty"`
	HTTPAddr       string `json:"httpAddr,omitempty"`
	SSHErr         string `json:"sshErr,omitempty"`
	HTTPErr        string `json:"httpErr,omitempty"`
	ActiveConns    int    `json:"activeConns"`
	ActiveSessions int    `json:"activeSessions"`
	Logins         uint64 `json:"logins"`
	Commands       uint64 `json:"commands"`
	HTTPHits       uint64 `json:"httpHits"`
	Bans           uint64 `json:"bans"`
	HTTPDecoyOn    bool   `json:"httpDecoyOn"`
	Err            string `json:"err,omitempty"`
}
