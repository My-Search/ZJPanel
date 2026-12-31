package plugin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"zjpanel/backend/internal/model"
)

func upgradeSample(t *testing.T, m *Manager, data []byte) {
	t.Helper()
	p, err := Inspect(data)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Upgrade(p.ID, data, p.Digest, "zip"); err != nil {
		t.Fatal(err)
	}
}

func TestDisabledUpgradeFirstInitFailure(t *testing.T) {
	m, _ := newBadgeTestManager(t)
	defer m.StopAll()
	old := installApproved(t, m, samplePackage(t, "1.0.0", "mcp.register", configYAML, ""))
	if err := m.SaveSettings(old.ID, map[string]string{"name": "original", "credential": "fixture"}); err != nil {
		t.Fatal(err)
	}
	if err := m.Enable(old.ID); err != nil {
		t.Fatal(err)
	}
	if err := m.Disable(old.ID); err != nil {
		t.Fatal(err)
	}
	upgradeSample(t, m, samplePackage(t, "1.1.0", "mcp.register", "settings: [{key: title, type: text}]\nrenameSettings: {title: name}", `c.Logf("candidate ran"); return errors.New("init failed")`))
	if m.current(old.ID) != nil || strings.Contains(strings.Join(m.Logs(old.ID), "\n"), "candidate ran") {
		t.Fatal("disabled upgrade executed code")
	}
	if err := m.SaveSettings(old.ID, map[string]string{"title": "changed"}); err != nil {
		t.Fatal(err)
	}
	m.recoverPackages()
	if err := m.Enable(old.ID); err == nil || !strings.Contains(err.Error(), "init failed") {
		t.Fatal("missing init error", err)
	}
	var rec model.PluginRecord
	if err := m.db.Where("plugin_id = ?", old.ID).First(&rec).Error; err != nil || rec.Enabled || rec.PackageDigest != old.Digest || rec.ApprovedDigest != old.Digest || m.current(old.ID) != nil {
		t.Fatal("previous package and disabled state not restored", err)
	}
	if err := m.Enable(old.ID); err != nil {
		t.Fatal(err)
	}
	checkVersion(t, m, "1.0.0")
	for k, want := range map[string]string{"name": "original", "credential": "fixture"} {
		if got, err := m.current(old.ID).ctx.SettingGet(k); err != nil || got != want {
			t.Fatal("snapshot not restored", k, err)
		}
	}
	if _, err := m.current(old.ID).ctx.SettingGet("title"); err == nil {
		t.Fatal("candidate-only setting retained")
	}
}

func TestDNSProviderPerOrder(t *testing.T) {
	m, _ := newBadgeTestManager(t)
	defer m.StopAll()
	const source = `package main
import sdk "zjpanel/backend/sdk/plugin"
import "context"
type P struct{}
func New()sdk.Plugin{return &P{}}
func(p *P)Meta()sdk.Meta{return sdk.Meta{ID:"sample",Version:"1.0.0"}}
func(p *P)OnShutdown(){}
func(p *P)OnInit(c sdk.Context)error{
 c.RegisterDNSProvider("fixture", "Fixture", nil, func(cfg map[string]string)(sdk.DNSProvider,error){return &P{},nil})
 return nil
}
func(p *P)Present(ctx context.Context,a,b,c string)error{return nil}
func(p *P)CleanUp(ctx context.Context,a,b,c string)error{return nil}`
	installApproved(t, m, pluginZip(t, "id: sample\nname: Sample\nversion: 1.0.0\npermissions: [cert.dns]\n", source))
	if err := m.Enable("sample"); err != nil {
		t.Fatal(err)
	}
	def, err := m.dns.Get("fixture")
	if err != nil {
		t.Fatal(err)
	}
	p, err := def.Factory(nil)
	if err != nil {
		t.Fatal(err)
	}
	other, err := def.Factory(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, fn := range []func(context.Context, string, string, string) error{p.Present, p.CleanUp} {
		for _, name := range []string{"one.example", "two.example"} {
			if err := fn(t.Context(), name, "", ""); err != nil {
				t.Fatal(name, err)
			}
		}
	}
	closer, ok := p.(io.Closer)
	if !ok || closer.Close() != nil || closer.Close() != nil {
		t.Fatal("missing idempotent order close")
	}
	if err := p.Present(t.Context(), "expired.example", "", ""); err == nil {
		t.Fatal("provider outlived order")
	}
	if err := other.Present(t.Context(), "other.example", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := other.(io.Closer).Close(); err != nil {
		t.Fatal(err)
	}
}

func installChain(t *testing.T, m *Manager) {
	t.Helper()
	dep := ""
	for _, id := range []string{"base", "middle", "leaf"} {
		manifest := fmt.Sprintf("id: %s\nname: %s\nversion: 1.0.0\npermissions: [mcp.register]\n%s", id, id, dep)
		source := `package main
import sdk "zjpanel/backend/sdk/plugin"
type P struct{}
func New()sdk.Plugin{return &P{}}
func(p *P)Meta()sdk.Meta{return sdk.Meta{ID:"` + id + `",Version:"1.0.0"}}
func(p *P)OnShutdown(){}
func(p *P)OnInit(c sdk.Context)error{
 c.RegisterMCPToolWithOptions("check","check",nil,sdk.MCPToolOptions{Mutating:true},func(m map[string]any)(string,error){return "ok",nil})
 return nil
}`
		installApproved(t, m, pluginZip(t, manifest, source))
		if err := m.Enable(id); err != nil {
			t.Fatal(err)
		}
		dep = "dependencies: {" + id + ": '*'}\n"
	}
}

func TestWorkerFailureStopsTransitiveDependents(t *testing.T) {
	m, _ := newBadgeTestManager(t)
	defer m.StopAll()
	installChain(t, m)
	old := m.mcp.Get("leaf_check")
	m.workerFailed(m.current("base"), errors.New("fixture exit"))
	for _, id := range []string{"base", "middle", "leaf"} {
		if m.current(id) != nil || m.mcp.Get(id+"_check") != nil {
			t.Fatal("still available:", id)
		}
	}
	if _, err := old.Handler(nil); err == nil {
		t.Fatal("stale tool still works")
	}
	if err := m.Enable("base"); err != nil {
		t.Fatal(err)
	}
	if m.mcp.Get("leaf_check") == nil {
		t.Fatal("dependent did not recover")
	}
}

func TestWorkerCallbackFailuresReported(t *testing.T) {
	m, _ := newBadgeTestManager(t)
	defer m.StopAll()
	var tick func()
	m.addCron = func(_ string, fn func()) any { tick = fn; return 1 }
	installApproved(t, m, samplePackage(t, "1.0.0", "mcp.register, events, cron", "", `
 c.SubscribeEvent("fixture.event",func(d map[string]any){if d["ok"]==nil {panic("fixture event")}})
 c.RegisterCron("* * * * *",func(){panic("fixture cron")})`))
	if err := m.Enable("sample"); err != nil {
		t.Fatal(err)
	}
	m.bus.Publish("fixture.event", nil)
	m.bus.Publish("fixture.event", nil)
	tick()
	logs := strings.Join(m.Logs("sample"), "\n")
	for _, kind := range []string{"event#1: panic", "cron#2: panic"} {
		if !strings.Contains(logs, kind) {
			t.Errorf("missing %s failure", kind)
		}
	}
	p := pluginInfo(t, m, "sample")
	if !p.Running || p.Health != "degraded" || len(p.Callbacks) != 2 {
		t.Fatal("callback failures did not degrade a live worker")
	}
	m.bus.Publish("fixture.event", map[string]any{"ok": true})
	p = pluginInfo(t, m, "sample")
	if p.Health != "degraded" {
		t.Fatal("event success hid a separate cron failure")
	}
	for _, cb := range p.Callbacks {
		if cb.Name == "event#1" && (cb.Calls != 3 || cb.Failures != 2 || cb.Consecutive != 0 || cb.LastFailure == nil || cb.LastSuccess == nil || cb.LastError != "panic") {
			t.Fatal("event diagnostics missing after recovery")
		}
	}
	records, err := m.Diagnostics("sample")
	if err != nil || len(records) != 3 || records[0].Reason != "recovered" || records[1].Kind != "cron#2" || records[2].Kind != "event#1" {
		t.Fatal("expected only failure and recovery transitions", err)
	}
}

func TestSettingLiteralPrefix(t *testing.T) {
	m, _ := newBadgeTestManager(t)
	defer m.StopAll()
	installApproved(t, m, samplePackage(t, "1.0.0", "mcp.register", configYAML, ""))
	if err := m.SaveSettings("sample", map[string]string{"name": "v2:demo"}); err != nil {
		t.Fatal(err)
	}
	if err := m.Enable("sample"); err != nil {
		t.Fatal(err)
	}
	ctx := m.current("sample").ctx
	if got, err := ctx.SettingGet("name"); err != nil || got != "v2:demo" {
		t.Fatal("literal did not round-trip", err)
	}
	if err := ctx.SettingSet("custom", "v2:custom"); err != nil {
		t.Fatal(err)
	}
	if got, err := ctx.SettingGet("custom"); err != nil || got != "v2:custom" {
		t.Fatal("custom value", err)
	}
}
