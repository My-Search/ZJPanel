package agent

import (
	"log/slog"
	"path/filepath"
	"time"

	"zjpanel/backend/internal/agentproto"
	"zjpanel/backend/internal/honeypot"
	"zjpanel/backend/internal/model"
)

func (s *Service) localHostRecord() (model.SshHost, error) {
	var h model.SshHost
	err := s.db.Where("local = ?", true).First(&h).Error
	return h, err
}

func (s *Service) syncLocalHoneypot() (string, agentproto.HoneypotStatus) {
	if s.cfg == nil {
		return "", agentproto.HoneypotStatus{State: "disabled"}
	}
	s.hpMu.Lock()
	defer s.hpMu.Unlock()
	if s.hpClosed {
		return "", agentproto.HoneypotStatus{State: "disabled"}
	}
	h, err := s.localHostRecord()
	if err != nil {
		return "", agentproto.HoneypotStatus{State: "disabled"}
	}
	view, err := s.DefensePolicy(h.ID, "host", false)
	if err != nil {
		return "", agentproto.HoneypotStatus{State: "disabled"}
	}
	p := view.Effective
	hpPol := agentproto.HoneypotPolicy{}
	if p.Honeypot != nil {
		hpPol = *p.Honeypot
	}
	hostID := h.ID
	cfg := honeypot.Config{
		Policy:     hpPol,
		Whitelist:  p.Whitelist,
		BanPrivate: p.BanPrivate,
		Exceptions: p.Exceptions,
		StateDir:   filepath.Join(s.cfg.DataDir, "honeypot"),
		HTTPBind:   "127.0.0.1",
		Emit: func(ev Event) {
			ev.UID = randomHex(16)
			go func() {
				if err := s.storeDefenseEvents(hostID, []Event{ev}); err != nil {
					slog.Warn("蜜罐事件入库失败", "err", err)
				}
			}()
		},
		Ban: func(ip string, seconds int) (bool, string, error) {
			msg, err := s.banIPAs(hostID, ip, seconds, "hp_auto_ban")
			return err == nil, msg, err
		},
		SSH: honeypot.DefaultSSHController(filepath.Join(s.cfg.DataDir, "honeypot")),
	}
	if s.hpEngine == nil {
		s.hpEngine = honeypot.New(cfg)
	} else {
		s.hpEngine.Apply(cfg)
	}
	snippet := s.hpEngine.NginxSnippet(s.cfg.WAFSocket != "")
	st := s.hpEngine.Status()
	if s.hpSnippet != snippet && s.hpSnippetCB != nil {
		s.hpSnippet = snippet
		cb := s.hpSnippetCB
		go cb(snippet)
	} else {
		s.hpSnippet = snippet
	}
	return snippet, st
}

func (s *Service) LocalHoneypotNginxSnippet() string {
	s.hpMu.Lock()
	defer s.hpMu.Unlock()
	if s.hpEngine == nil {
		return ""
	}
	return s.hpEngine.NginxSnippet(s.cfg.WAFSocket != "")
}

func (s *Service) StartLocalHoneypot(onSnippetChange func(string)) {
	s.hpMu.Lock()
	s.hpSnippetCB = onSnippetChange
	if s.hpStop == nil {
		s.hpStop = make(chan struct{})
		s.hpClosed = false
		stop := s.hpStop
		go func() {
			t := time.NewTicker(30 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-stop:
					return
				case <-t.C:
					s.syncLocalHoneypot()
				}
			}
		}()
	}
	s.hpMu.Unlock()
	s.syncLocalHoneypot()
}

func (s *Service) CloseLocalHoneypot() {
	s.hpMu.Lock()
	defer s.hpMu.Unlock()
	if s.hpStop != nil {
		close(s.hpStop)
		s.hpStop = nil
	}
	s.hpClosed = true
	if s.hpEngine != nil {
		s.hpEngine.Close()
		s.hpEngine = nil
	}
	s.hpSnippet = ""
}

func (s *Service) localHoneypotStatus() agentproto.HoneypotStatus {
	s.hpMu.Lock()
	defer s.hpMu.Unlock()
	if s.hpEngine == nil {
		return agentproto.HoneypotStatus{State: "disabled"}
	}
	return s.hpEngine.Status()
}

func (s *Service) setLocalHoneypotBan(hostID uint, ip string, seconds int) (bool, string, error) {
	msg, err := s.banIPAs(hostID, ip, seconds, "hp_auto_ban")
	return err == nil, msg, err
}

func monitorState(enabled bool) agentproto.MonitorStatus {
	state := "disabled"
	if enabled {
		state = "ready"
	}
	return agentproto.MonitorStatus{State: state}
}

func (s *Service) localDefenseReport(id uint) DefenseReport {
	v, err := s.DefensePolicy(id, "host", false)
	if err != nil {
		return DefenseReport{Status: "offline"}
	}
	p := v.Effective
	hp := s.localHoneypotStatus()
	st := "disabled"
	switch hp.State {
	case "running":
		st = "ready"
	case "partial", "error":
		st = "degraded"
	}
	logStatus := "disabled"
	if hp.State == "running" || hp.State == "partial" {
		logStatus = "ready"
	}
	banStatus := "disabled"
	if p.Honeypot != nil && p.Honeypot.Enabled && p.Honeypot.AutoBan && hp.State != "disabled" {
		banStatus = "ready"
	}
	files, processes := agentproto.MonitorStatus{State: "na"}, agentproto.MonitorStatus{State: "na"}
	return DefenseReport{
		DefenseHealth: agentproto.DefenseHealth{
			Enabled: p.Enabled, Revision: p.Revision, Hash: v.Hash, Persisted: true,
			Source: v.Source, LogStatus: logStatus, BanStatus: banStatus,
			Files:     files,
			Processes: processes,
			Honeypot:  &hp,
		},
		ReceivedAt: time.Now(),
		Status:     st,
	}
}

func (s *Service) HoneypotOverview(id uint) map[string]any {
	v, err := s.DefensePolicy(id, "host", false)
	if err != nil {
		return map[string]any{"status": agentproto.HoneypotStatus{State: "disabled"}}
	}
	pol := agentproto.DefaultHoneypotPolicy()
	pol.Enabled = false
	if v.Effective.Honeypot != nil {
		pol = *v.Effective.Honeypot
	}
	var st agentproto.HoneypotStatus
	if local, lerr := s.hostLocal(id); lerr == nil && local {
		st = s.localHoneypotStatus()
	} else {
		r := s.DefenseReport(id)
		if r.Honeypot != nil {
			st = *r.Honeypot
		} else if r.Status == "offline" || r.Status == "stale" {
			st = agentproto.HoneypotStatus{State: "offline"}
		} else {
			st = agentproto.HoneypotStatus{State: "disabled"}
		}
	}
	return map[string]any{
		"status":  st,
		"policy":  pol,
		"version": v.Version,
	}
}

func (s *Service) RecoverHoneypot(id uint) error {
	view, err := s.DefensePolicy(id, "host", false)
	if err != nil {
		return err
	}
	p := view.Effective
	if p.Honeypot == nil {
		return nil
	}
	hp := *p.Honeypot
	hp.TakeoverSSH = false
	hp.UnlockChain = nil
	if hp.SSHPort == 22 {
		hp.SSHPort = 2222
	}
	p.Honeypot = &hp
	_, err = s.ChangeDefensePolicy(id, PolicyChange{Scope: "host", Version: &view.Version, Policy: p})
	if local, lerr := s.hostLocal(id); lerr == nil && local {
		s.syncLocalHoneypot()
	} else if err == nil {
		s.PushDefensePolicy(id)
	}
	return err
}
