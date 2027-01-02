package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sync"
	"time"

	"zjpanel/backend/internal/agentproto"
	"zjpanel/backend/internal/honeypot"
)

var (
	hpMu     sync.Mutex
	hpEngine *honeypot.Engine
	hpHash   string
)

func startHoneypot(ctx context.Context, c *client) {
	defer func() {
		hpMu.Lock()
		if hpEngine != nil {
			hpEngine.Close()
			hpEngine = nil
		}
		hpMu.Unlock()
	}()
	reconcile := func() {
		p := currentPolicy()
		hpPol := agentproto.HoneypotPolicy{}
		if p.Honeypot != nil {
			hpPol = *p.Honeypot
		}
		hash := hpPolKey(p)
		hpMu.Lock()
		defer hpMu.Unlock()
		if hpEngine != nil && hpHash == hash {
			return
		}
		cfg := honeypot.Config{
			Policy:     hpPol,
			Whitelist:  p.Whitelist,
			BanPrivate: p.BanPrivate,
			Exceptions: p.Exceptions,
			StateDir:   filepath.Join(stateDir, "honeypot"),
			HTTPBind:   "0.0.0.0",
			Emit: func(ev agentproto.Event) {
				b, err := json.Marshal(ev)
				if err != nil {
					return
				}
				var m map[string]any
				if json.Unmarshal(b, &m) == nil {
					c.emitEvent(m)
				}
			},
			Ban: func(ip string, seconds int) (bool, string, error) {
				ok, msg := banIP(map[string]any{"ip": ip, "seconds": seconds})
				return ok, msg, nil
			},
			SSH: honeypot.DefaultSSHController(filepath.Join(stateDir, "honeypot")),
		}
		if hpEngine == nil {
			hpEngine = honeypot.New(cfg)
		} else {
			hpEngine.Apply(cfg)
		}
		hpHash = hash
	}
	reconcile()
	t := time.NewTicker(3 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			reconcile()
		}
	}
}

func hpPolKey(p defensePolicy) string {
	b, _ := json.Marshal(struct {
		HP *agentproto.HoneypotPolicy `json:"hp"`
		WL []string                   `json:"wl"`
		BP bool                       `json:"bp"`
		Ex []agentproto.Exception     `json:"ex"`
	}{p.Honeypot, p.Whitelist, p.BanPrivate, p.Exceptions})
	return string(b)
}

func currentHoneypotStatus() agentproto.HoneypotStatus {
	hpMu.Lock()
	defer hpMu.Unlock()
	if hpEngine == nil {
		return agentproto.HoneypotStatus{State: "disabled"}
	}
	return hpEngine.Status()
}
