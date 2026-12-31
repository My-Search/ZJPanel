package plugin

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
)

func pluginInfo(t *testing.T, m *Manager, id string) PluginInfo {
	t.Helper()
	for _, p := range m.List() {
		if p.ID == id {
			return p
		}
	}
	t.Fatalf("missing plugin %s", id)
	return PluginInfo{}
}

func awaitRunning(t *testing.T, m *Manager, id string) *runtime {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if rt := m.current(id); rt != nil && rt.active.Load() {
			return rt
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s did not recover: %s", id, m.runtimeStatus(id).State)
	return nil
}

func TestAutomaticRecoveryHonorsDisabledDependents(t *testing.T) {
	m, _ := newBadgeTestManager(t)
	defer m.StopAll()
	m.restartDelay = 300 * time.Millisecond
	installChain(t, m)
	base := m.current("base")
	m.workerFailed(base, errors.New("unexpected exit"))
	for _, id := range []string{"leaf", "middle"} {
		p := pluginInfo(t, m, id)
		if !p.Enabled || p.State != "blocked" || p.BlockedBy != "base" || p.Running {
			t.Fatal("lost dependency state", id, p.State)
		}
	}
	if err := m.Disable("leaf"); err != nil {
		t.Fatal(err)
	}
	awaitRunning(t, m, "middle")
	if m.current("leaf") != nil || m.mcp.Get("leaf_check") != nil {
		t.Fatal("disabled dependent restarted")
	}
	if err := m.Disable("base"); err == nil {
		t.Fatal("running dependent ignored")
	}
	m.workerFailed(base, errors.New("stale generation"))
	if m.current("middle") == nil {
		t.Fatal("old worker exit invalidated new generation")
	}
}

func TestCrashBudgetAndManualOverride(t *testing.T) {
	m, _ := newBadgeTestManager(t)
	defer m.StopAll()
	m.restartDelay = time.Millisecond
	p := installApproved(t, m, samplePackage(t, "1.0.0", "mcp.register,events", "", `c.SubscribeEvent("fixture.once",func(d map[string]any){c.Logf("once only")})`))
	if err := m.Enable(p.ID); err != nil {
		t.Fatal(err)
	}
	m.bus.Publish("fixture.once", nil)
	for i := 0; i < 3; i++ {
		before := m.current(p.ID)
		m.workerFailed(before, errors.New("crash"))
		if awaitRunning(t, m, p.ID) == before {
			t.Fatal("old runtime reused")
		}
	}
	m.workerFailed(m.current(p.ID), errors.New("fourth crash"))
	state := pluginInfo(t, m, p.ID)
	if state.Running || state.State != "crashed" || state.Retries != 3 || state.RetryAt != nil || !state.Enabled {
		t.Fatal("crash budget not enforced", state.State, state.Retries)
	}
	if strings.Count(strings.Join(m.Logs(p.ID), "\n"), "once only") != 1 {
		t.Fatal("event replayed")
	}
	if err := m.Enable(p.ID); err != nil {
		t.Fatal(err)
	}
	rt := m.current(p.ID)
	if err := m.UpdatePolicy(p.ID, p.Digest, ResourceScope{}, false); err != nil {
		t.Fatal(err)
	}
	if m.current(p.ID) != rt {
		t.Fatal("changing restart preference restarted plugin")
	}
	m.workerFailed(rt, errors.New("manual"))
	if st := pluginInfo(t, m, p.ID); st.State != "crashed" || st.AutoRestart || st.RetryAt != nil {
		t.Fatal("manual preference ignored")
	}
}

func TestStopDuringBackoff(t *testing.T) {
	for _, action := range []string{"disable", "revoke", "uninstall", "shutdown", "manual"} {
		t.Run(action, func(t *testing.T) {
			m, _ := newBadgeTestManager(t)
			defer m.StopAll()
			m.restartDelay = time.Hour
			p := installApproved(t, m, samplePackage(t, "1.0.0", "mcp.register", "", ""))
			if err := m.Enable(p.ID); err != nil {
				t.Fatal(err)
			}
			m.workerFailed(m.current(p.ID), errors.New("fixture"))
			if m.runtimeStatus(p.ID).RetryAt == nil {
				t.Fatal("no retry pending")
			}
			var err error
			switch action {
			case "disable":
				err = m.Disable(p.ID)
			case "revoke":
				err = m.Approve(p.ID, "")
			case "uninstall":
				err = m.Uninstall(p.ID)
			case "shutdown":
				m.StopAll()
			case "manual":
				err = m.UpdatePolicy(p.ID, p.Digest, ResourceScope{}, false)
			}
			if err != nil || m.recoveries[p.ID] != nil || m.current(p.ID) != nil {
				t.Fatal("retry not cancelled", err)
			}
		})
	}
}

func TestHistoryRestoresSnapshotNotPermissions(t *testing.T) {
	m, _ := newBadgeTestManager(t)
	defer m.StopAll()
	old := installApproved(t, m, samplePackage(t, "1.0.0", "mcp.register", configYAML, ""))
	if err := m.SaveSettings(old.ID, map[string]string{"name": "v2:literal", "credential": "fixture-secret"}); err != nil {
		t.Fatal(err)
	}
	if err := m.Enable(old.ID); err != nil {
		t.Fatal(err)
	}
	upgradeSample(t, m, samplePackage(t, "2.0.0", "mcp.register", configYAML, ""))
	if err := m.SaveSettings(old.ID, map[string]string{"name": "changed"}); err != nil {
		t.Fatal(err)
	}
	current := pluginInfo(t, m, old.ID)
	if !current.Verified || current.PendingValidation {
		t.Fatal("running upgrade not verified")
	}
	if err := m.UpdatePolicy(old.ID, current.Digest, ResourceScope{Hosts: []uint{}, Events: []string{"one"}}, false); err != nil {
		t.Fatal(err)
	}
	history, err := m.History(old.ID)
	if err != nil || len(history) != 1 || history[0].Digest != old.Digest || !history[0].Verified {
		t.Fatal("history missing", err)
	}
	var stored model.PluginRevision
	if err := m.db.First(&stored, history[0].ID).Error; err != nil || bytes.Contains(stored.Settings, []byte("fixture-secret")) {
		t.Fatal("snapshot did not preserve encryption", err)
	}
	out, _ := json.Marshal(stored)
	if bytes.Contains(out, []byte("settings")) || bytes.Contains(out, []byte("v2:literal")) {
		t.Fatal("snapshot exposed over API")
	}
	before := m.current(old.ID)
	if m.Rollback(old.ID, history[0].ID, old.Digest, "stale") == nil || m.Rollback(old.ID, history[0].ID, "wrong", current.Digest) == nil || m.current(old.ID) != before {
		t.Fatal("stale rollback accepted")
	}
	if err := m.Rollback(old.ID, history[0].ID, old.Digest, current.Digest); err != nil {
		t.Fatal(err)
	}
	checkVersion(t, m, "1.0.0")
	restored := pluginInfo(t, m, old.ID)
	if restored.Scope.Hosts == nil || restored.AutoRestart || restored.Digest != old.Digest {
		t.Fatal("rollback changed active policy")
	}
	for k, want := range map[string]string{"name": "v2:literal", "credential": "fixture-secret"} {
		if got, err := m.current(old.ID).ctx.SettingGet(k); err != nil || got != want {
			t.Fatal("restored setting mismatch", k, err)
		}
	}
	if h, err := m.History(old.ID); err != nil || len(h) != 2 || h[0].Action != "rollback" {
		t.Fatal("missing rollback lineage", err)
	}
	if err := m.Uninstall(old.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(m.historyDir(old.ID)); !os.IsNotExist(err) {
		t.Fatal("uninstall left archives")
	}
	if h, err := m.History(old.ID); err != nil || len(h) != 0 {
		t.Fatal("uninstall left history", err)
	}
}

func TestPendingUpgradeAcrossRestarts(t *testing.T) {
	m, _ := newBadgeTestManager(t)
	defer m.StopAll()
	p := installApproved(t, m, samplePackage(t, "1.0.0", "mcp.register", configYAML, ""))
	if err := m.Enable(p.ID); err != nil {
		t.Fatal(err)
	}
	if err := m.Disable(p.ID); err != nil {
		t.Fatal(err)
	}
	upgradeSample(t, m, samplePackage(t, "1.1.0", "mcp.register", configYAML, ""))
	upgradeSample(t, m, samplePackage(t, "1.2.0", "mcp.register", configYAML, `return errors.New("bad init")`))
	m.StopAll()
	m = New(m.cfg, m.db, m.box, m.bus, m.mcp, m.dns, m.tgt, m.addCron, m.rmCron)
	defer m.StopAll()
	m.StartAll()
	if st := pluginInfo(t, m, p.ID); !st.PendingValidation || st.Running || st.Verified {
		t.Fatal("lost pending validation")
	}
	if err := m.Enable(p.ID); err == nil {
		t.Fatal("broken candidate accepted")
	}
	if st := pluginInfo(t, m, p.ID); st.Digest != p.Digest || st.Enabled || st.PendingValidation || st.State != "rolled_back" {
		t.Fatal("did not restore last verified version", st.Version, st.State)
	}
	upgradeSample(t, m, samplePackage(t, "2.0.0", "mcp.register", configYAML, ""))
	if err := m.Enable(p.ID); err != nil {
		t.Fatal(err)
	}
	if st := pluginInfo(t, m, p.ID); st.PendingValidation || !st.Verified {
		t.Fatal("validation marker not cleared")
	}
}

func TestRollbackRepairsDamagedInstallation(t *testing.T) {
	m, _ := newBadgeTestManager(t)
	defer m.StopAll()
	p := installApproved(t, m, samplePackage(t, "1.0.0", "mcp.register", "", ""))
	if err := m.Enable(p.ID); err != nil {
		t.Fatal(err)
	}
	if err := m.Disable(p.ID); err != nil {
		t.Fatal(err)
	}
	upgradeSample(t, m, samplePackage(t, "2.0.0", "mcp.register", "", ""))
	h, err := m.History(p.ID)
	if err != nil || len(h) != 1 {
		t.Fatal("missing history", err)
	}
	if err := os.Remove(filepath.Join(m.extDir(p.ID), "main.go")); err != nil {
		t.Fatal(err)
	}
	current := pluginInfo(t, m, p.ID)
	if current.Problem != "invalid_package" || current.Approved {
		t.Fatal("damaged package marked usable")
	}
	if err := m.Rollback(p.ID, h[0].ID, p.Digest, current.Digest); err != nil {
		t.Fatal(err)
	}
	if got := pluginInfo(t, m, p.ID); got.Digest != p.Digest || got.Running || got.PendingValidation {
		t.Fatal("failed to repair disabled installation")
	}
	h, err = m.History(p.ID)
	if err != nil || len(h) != 2 || !h[0].Unavailable {
		t.Fatal("broken package became a restore point", err)
	}
	if m.Rollback(p.ID, h[0].ID, current.Digest, p.Digest) == nil {
		t.Fatal("broken package accepted")
	}
}

func TestRevokeAlsoInvalidatesPendingApproval(t *testing.T) {
	m, _ := newBadgeTestManager(t)
	defer m.StopAll()
	p := installApproved(t, m, samplePackage(t, "1.0.0", "mcp.register", "", ""))
	upgradeSample(t, m, samplePackage(t, "2.0.0", "mcp.register", "", `return errors.New("bad init")`))
	current := pluginInfo(t, m, p.ID)
	if err := m.Approve(p.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := m.Approve(p.ID, current.Digest); err != nil {
		t.Fatal(err)
	}
	if m.Enable(p.ID) == nil {
		t.Fatal("broken package started")
	}
	if got := pluginInfo(t, m, p.ID); got.Approved || got.Digest != p.Digest || m.Enable(p.ID) == nil {
		t.Fatal("automatic rollback restored revoked authority")
	}
}

func TestRejectTamperedHistory(t *testing.T) {
	m, _ := newBadgeTestManager(t)
	defer m.StopAll()
	p := installApproved(t, m, samplePackage(t, "1.0.0", "mcp.register", "", ""))
	upgradeSample(t, m, samplePackage(t, "2.0.0", "mcp.register", "", ""))
	h, err := m.History(p.ID)
	if err != nil || len(h) != 1 {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(m.historyDir(p.ID), p.Digest, "main.go"), []byte("package main"), 0600); err != nil {
		t.Fatal(err)
	}
	current := pluginInfo(t, m, p.ID)
	if err = m.Rollback(p.ID, h[0].ID, p.Digest, current.Digest); err == nil || pluginInfo(t, m, p.ID).Digest != current.Digest {
		t.Fatal("tampered snapshot accepted")
	}
}

func TestLegacySettingsClassification(t *testing.T) {
	m, _ := newBadgeTestManager(t)
	defer m.StopAll()
	p := installApproved(t, m, samplePackage(t, "1.0.0", "mcp.register", configYAML, ""))
	enc, err := m.box.SealECtx(pkg.CtxPluginSetting(p.ID, "credential"), "example")
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"credential": enc, "name": "v2:demo"} {
		if err := m.db.Create(&model.PluginSetting{PluginID: p.ID, Key: k, Value: v}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := m.Enable(p.ID); err != nil {
		t.Fatal(err)
	}
	for _, def := range p.Settings {
		want := map[string]string{"credential": "example", "name": "v2:demo"}[def.Key]
		if v, err := m.current(p.ID).ctx.SettingGet(def.Key); err != nil || v != want {
			t.Fatal("legacy read", def.Key, err)
		}
		if def.Type == "password" {
			want = PasswordMask
		}
		if v, err := m.SettingView(p.ID, def); err != nil || v != want {
			t.Fatal("legacy UI mask", def.Key, err)
		}
		var row model.PluginSetting
		if err := m.db.Where("plugin_id = ? AND key = ?", p.ID, def.Key).First(&row).Error; err != nil || row.Kind != def.Type || row.Encrypted != (def.Type == "password") {
			t.Fatal("missing metadata", def.Key, err)
		}
	}
}

func TestResourceScopeEnforcement(t *testing.T) {
	m, _ := newBadgeTestManager(t)
	defer m.StopAll()
	p := installApproved(t, m, samplePackage(t, "1.0.0", "mcp.register, events, host.exec, network.http", "", `
 c.SubscribeEvent("one",func(d map[string]any){c.Logf("first received")})
 c.SubscribeEvent("two",func(d map[string]any){c.Logf("second received")})`))
	if err := m.Enable(p.ID); err != nil {
		t.Fatal(err)
	}
	before := m.current(p.ID)
	if !before.ctx.allowHost(42) || before.scope.Events != nil || before.scope.Domains != nil {
		t.Fatal("old approval narrowed by default")
	}
	if err := m.UpdatePolicy(p.ID, p.Digest, ResourceScope{Domains: []string{"https://example.org/path"}}, true); err == nil {
		t.Fatal("non-domain accepted")
	}
	scope := ResourceScope{Hosts: []uint{17}, Domains: []string{"EXAMPLE.org"}, Events: []string{"one"}}
	if err := m.UpdatePolicy(p.ID, "stale", scope, true); err == nil || m.current(p.ID) != before {
		t.Fatal("stale scope changed runtime")
	}
	if err := m.UpdatePolicy(p.ID, p.Digest, scope, true); err != nil {
		t.Fatal(err)
	}
	rt := m.current(p.ID)
	if before.active.Load() || rt == before || rt.ctx.allowHost(42) || !rt.ctx.allowHost(17) {
		t.Fatal("host restriction not applied")
	}
	if _, err := rt.ctx.SSHExecStreamCtx(t.Context(), 42, "", 1, nil); err == nil || !strings.Contains(err.Error(), "permissions") {
		t.Fatal("host check did not precede routing")
	}
	for _, raw := range []string{"https://sub.example.org", "https://example.org.invalid", "http://example.org", "https://example.org@other.example/"} {
		u, _ := url.Parse(raw)
		if rt.scope.checkURL(u) == nil {
			t.Fatal("unexpected URL allowed")
		}
	}
	u, _ := url.Parse("https://example.org/path")
	if err := rt.scope.checkURL(u); err != nil {
		t.Fatal(err)
	}
	if _, _, err := rt.ctx.Fetch("GET", "https://other.example", nil, nil); err == nil || !strings.Contains(err.Error(), "permissions") {
		t.Fatal("request was not denied before sending")
	}
	m.bus.Publish("one", nil)
	m.bus.Publish("two", nil)
	logs := strings.Join(m.Logs(p.ID), "\n")
	if !strings.Contains(logs, "first received") || strings.Contains(logs, "second received") {
		t.Fatal("event scope not applied")
	}
}
