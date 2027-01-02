package agentproto

import (
	"fmt"
	"strings"
)

type HoneypotPolicy struct {
	Enabled         bool     `json:"enabled"`
	SSHPort         int      `json:"sshPort"`
	HTTPDecoy       bool     `json:"httpDecoy"`
	HTTPPort        int      `json:"httpPort"`
	AutoBan         bool     `json:"autoBan"`
	BanThreshold    int      `json:"banThreshold"`
	BanWindowSecs   int      `json:"banWindowSecs"`
	BanSeconds      int      `json:"banSeconds"`
	MaxPerIP        int      `json:"maxPerIp"`
	TakeoverSSH      bool     `json:"takeoverSsh"`
	UnlockChain      []string `json:"unlockChain"`
	ChainTimeoutSecs int      `json:"chainTimeoutSecs"`
	UnlockSeconds    int      `json:"unlockSeconds"`
}

var TakeoverSSHPort = 22

func DefaultHoneypotPolicy() HoneypotPolicy {
	return HoneypotPolicy{
		SSHPort:          2222,
		HTTPDecoy:        true,
		HTTPPort:         18089,
		AutoBan:          false,
		BanThreshold:     3,
		BanWindowSecs:    600,
		BanSeconds:       21600,
		MaxPerIP:         10,
		ChainTimeoutSecs: 180,
		UnlockSeconds:    180,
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
	if p.ChainTimeoutSecs == 0 {
		p.ChainTimeoutSecs = 180
	}
	if p.UnlockSeconds == 0 {
		p.UnlockSeconds = 180
	}
	if p.TakeoverSSH && p.SSHPort != TakeoverSSHPort {
		p.SSHPort = TakeoverSSHPort
	}
	if p.SSHPort < 1 || p.SSHPort > 65535 || (!p.TakeoverSSH && p.SSHPort == 22) {
		return fmt.Errorf("honeypot.sshPort")
	}
	if p.UnlockChain == nil {
		p.UnlockChain = []string{}
	}
	if len(p.UnlockChain) > 16 {
		return fmt.Errorf("honeypot.unlockChain")
	}
	for i, s := range p.UnlockChain {
		if s == "" || len(s) > 128 || strings.ContainsAny(s, "\r\n") {
			return fmt.Errorf("honeypot.unlockChain")
		}
		p.UnlockChain[i] = s
	}
	if p.HTTPPort < 1024 || p.HTTPPort > 65535 || p.HTTPPort == p.SSHPort {
		return fmt.Errorf("honeypot.httpPort")
	}
	p.BanThreshold = max(1, min(100, p.BanThreshold))
	p.BanWindowSecs = max(60, min(86400, p.BanWindowSecs))
	p.BanSeconds = max(60, min(604800, p.BanSeconds))
	p.MaxPerIP = max(1, min(64, p.MaxPerIP))
	p.ChainTimeoutSecs = max(1, min(3600, p.ChainTimeoutSecs))
	p.UnlockSeconds = max(5, min(3600, p.UnlockSeconds))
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
	TakeoverOn       bool   `json:"takeoverOn,omitempty"`
	RealSSHRunning   bool   `json:"realSshRunning,omitempty"`
	UnlockActive     bool   `json:"unlockActive,omitempty"`
	UnlockIP         string `json:"unlockIp,omitempty"`
	UnlockUntil      int64  `json:"unlockUntil,omitempty"`
	ChainProgress    int    `json:"chainProgress"`
	ChainTotal       int    `json:"chainTotal"`
	ChainIP          string `json:"chainIp,omitempty"`
	ChainExpiresAt   int64  `json:"chainExpiresAt,omitempty"`
}
