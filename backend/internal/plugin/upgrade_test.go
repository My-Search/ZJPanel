package plugin

import (
	"os"
	"strings"
	"testing"

	"zjpanel/backend/internal/model"
)

func TestUpgradeProtectsExistingSettings(t *testing.T) {
	m, _ := newBadgeTestManager(t)
	defer m.StopAll()
	installApproved(t, m, samplePackage(t, "1.0.0", "mcp.register", configYAML, ""))
	if err := m.SaveSettings("sample", map[string]string{"credential": "one", "name": "two"}); err != nil {
		t.Fatal(err)
	}
	upgrade := func(settings string) error {
		data := samplePackage(t, "2.0.0", "mcp.register", settings, "")
		info, err := Inspect(data)
		if err != nil {
			t.Fatal(err)
		}
		return m.Upgrade("sample", data, info.Digest, "zip")
	}
	if err := upgrade("settings:\n  - {key: credential, type: text}"); err == nil {
		t.Fatal("允许将密码降级为明文字段")
	}
	if err := upgrade("settings:\n  - {key: credential, type: password}\nrenameSettings: {credential: name}"); err == nil {
		t.Fatal("旧键覆盖了目标键")
	}
	if err := upgrade("settings:\n  - {key: name, type: password}\n  - {key: credential, type: password}"); err != nil {
		t.Fatal(err)
	}
	var row model.PluginSetting
	if err := m.db.Where("plugin_id = ? AND key = ?", "sample", "name").First(&row).Error; err != nil || !strings.HasPrefix(row.Value, "v2:") {
		t.Fatal("同名密码没有加密", err)
	}
	if err := m.Enable("sample"); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"credential": "one", "name": "two"} {
		if got, err := m.current("sample").ctx.SettingGet(key); err != nil || got != want {
			t.Fatal("迁移未保留原值", key, err)
		}
	}
}

func TestInterruptedUpgradeRecovery(t *testing.T) {
	m, _ := newBadgeTestManager(t)
	defer m.StopAll()
	old := installApproved(t, m, samplePackage(t, "1.0.0", "mcp.register", "", ""))
	final, backup := m.extDir("sample"), m.extDir(".rollback-sample")
	if err := os.Rename(final, backup); err != nil {
		t.Fatal(err)
	}
	data := samplePackage(t, "2.0.0", "mcp.register", "", "")
	if _, _, err := unzipPlugin(data, m.extRoot()); err != nil {
		t.Fatal(err)
	}
	m.recoverPackages()
	restored, err := readBundle(final)
	if err != nil || restored.digest != old.Digest {
		t.Fatal("数据库未提交时应恢复旧包", err)
	}
	if err := os.Mkdir(backup, 0700); err != nil {
		t.Fatal(err)
	}
	m.recoverPackages()
	if _, err := os.Stat(backup); !os.IsNotExist(err) {
		t.Fatal("包与提交摘要一致时未清理备份")
	}
	if err := m.Enable("sample"); err != nil {
		t.Fatal(err)
	}
	checkVersion(t, m, "1.0.0")
}
