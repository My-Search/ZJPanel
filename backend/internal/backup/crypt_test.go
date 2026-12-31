package backup

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
)

// TestEncryptedBackupRoundTrip 加密往返：Build 产出 age 加密 .enc 包，恢复自动解密；
// 密码不符时恢复失败并给出可理解的错误。
func TestEncryptedBackupRoundTrip(t *testing.T) {
	data := t.TempDir()
	s := newArchiveService(t, data)

	if err := os.MkdirAll(filepath.Join(data, "certs/1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "certs/1/fullchain.pem"), []byte("cert-body"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 启用加密（密码加密落库，脱敏回显只给 passwordSet）。
	if err := s.SaveCrypt(CryptConfig{Enabled: true, Password: "test-pass-123"}); err != nil {
		t.Fatalf("保存加密配置失败: %v", err)
	}
	if v, err := s.CryptView(); err != nil || !v.Enabled || !v.PasswordSet {
		t.Fatalf("加密视图异常: %+v, err=%v", v, err)
	}

	rec, err := s.Build([]string{ItemCerts}, func(string) {
		if files, _ := filepath.Glob(filepath.Join(s.backupsDir, "*.tar.gz")); len(files) != 0 {
			t.Fatal("打包期间不应产生可下载的明文归档")
		}
	})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if !rec.Encrypted || !strings.HasSuffix(rec.Name, ".tar.gz.enc") {
		t.Fatalf("产物应为加密包: name=%s encrypted=%v", rec.Name, rec.Encrypted)
	}
	dataOnDisk, err := os.ReadFile(rec.Path)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(dataOnDisk)
	if rec.SHA256 != hex.EncodeToString(digest[:]) || rec.Size != int64(len(dataOnDisk)) {
		t.Fatal("摘要和大小必须与最终密文一致")
	}
	// 不应产生明文 tar.gz。
	if _, err := os.Stat(filepath.Join(s.backupsDir, strings.TrimSuffix(rec.Name, ".enc"))); !os.IsNotExist(err) {
		t.Fatal("明文包未被删除")
	}
	// 文件头是 age 魔数（不再能直接 gunzip）。
	f, _ := os.Open(rec.Path)
	br := bufio.NewReader(f)
	if !isAgeFile(br) {
		t.Fatal("加密包缺少 age 格式头")
	}
	_ = f.Close()

	// 列表应能看到加密标记，且清单 json 用基础名寻址。
	list, err := s.List()
	if err != nil || len(list) != 1 || !list[0].Encrypted {
		t.Fatalf("列表未正确展示加密包: %+v err=%v", list, err)
	}

	// 正确密码恢复：内容一致。
	_ = os.RemoveAll(filepath.Join(data, "certs"))
	res, err := s.Restore(rec.Path, []string{ItemCerts}, nil)
	if err != nil {
		t.Fatalf("解密恢复失败: %v", err)
	}
	if len(res.Restored) == 0 {
		t.Fatal("恢复无文件")
	}
	b, err := os.ReadFile(filepath.Join(data, "certs/1/fullchain.pem"))
	if err != nil || string(b) != "cert-body" {
		t.Fatalf("恢复内容不符: %v", err)
	}

	// 密码不符：解密失败且报错可理解。
	if err := s.SaveCrypt(CryptConfig{Enabled: true, Password: "another-pass"}); err != nil {
		t.Fatalf("改密码失败: %v", err)
	}
	if _, err := s.Restore(rec.Path, []string{ItemCerts}, nil); err == nil || !strings.Contains(err.Error(), "解密失败") {
		t.Fatalf("密码错误应导致解密失败，实际: %v", err)
	}
}

func TestCryptRequiresStoreAndSecretBox(t *testing.T) {
	s := newArchiveService(t, t.TempDir())
	missingDB := New(s.cfg, nil, s.box, nil, nil)
	missingBox := New(s.cfg, s.db, nil, nil, nil)
	for _, svc := range []*Service{missingDB, missingBox} {
		if _, err := svc.Build([]string{ItemCerts}, nil); err == nil {
			t.Error("missing dependency treated as an opt-out of encryption")
		}
		if _, err := svc.CryptView(); err == nil {
			t.Fatal("missing dependency reported as a valid policy")
		}
		if err := svc.SaveCrypt(CryptConfig{Enabled: true, Password: pkg.RandomHex(12)}); err == nil {
			t.Fatal("saved a password without a usable secret store")
		}
	}
	if v, err := s.CryptView(); err != nil || v.PasswordSet || v.Enabled {
		t.Fatal("failed save changed stored settings")
	}
}

func TestScheduledBackupStopsBeforeUploadAndRetentionOnKeyError(t *testing.T) {
	data := t.TempDir()
	s := newArchiveService(t, data)
	password := pkg.RandomHex(12)
	if err := s.SaveCrypt(CryptConfig{Enabled: true, Password: password}); err != nil {
		t.Fatal(err)
	}
	var stored model.Setting
	if err := s.db.First(&stored, "key = ?", settingCryptKey).Error; err != nil || strings.Contains(stored.Value, password) {
		t.Fatal("backup password was not stored securely")
	}
	if err := s.SaveRemote(RemoteConfig{Kind: StorageWebDAV, URL: "https://storage.example.invalid"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveSchedule(ScheduleConfig{Enabled: true, Items: []string{ItemCerts}, UploadRemote: true, Keep: 0}); err != nil {
		t.Fatal(err)
	}
	s.saveLastRun("previous.tar.gz.enc", nil)
	const old = "zjpanel-backup-20260101-000000.tar.gz.enc"
	mkBackupFile(t, data, old, 0)
	otherKey := make([]byte, 32)
	otherKey[0] = 1
	restarted := New(s.cfg, s.db, pkg.NewSecretBox(otherKey), nil, nil)
	remoteCalled := false
	restarted.providerFactory = func(RemoteConfig) (Provider, error) {
		remoteCalled = true
		return &fakeRemote{objects: map[string]bool{}}, nil
	}
	restarted.runScheduled()
	job := restarted.LatestJob()
	if job == nil || job.Trigger != TriggerSchedule {
		t.Fatal("scheduled job did not start")
	}
	waitJob(t, job)
	result := job.View(0)
	if result.Status != "error" || result.Error == "" || strings.Contains(result.Error, password) {
		t.Fatal("expected a non-sensitive failure in task history")
	}
	if remoteCalled || !eqStrings(localNames(t, restarted), []string{old}) {
		t.Fatal("failed job must not upload, publish a new archive or prune previous backups")
	}
	view := restarted.ScheduleView()
	if view.LastRun == nil || view.LastRun.OK || view.LastRun.Error == "" || view.LastRun.Name != "" {
		t.Fatal("last scheduled run still reports success after a blocked backup")
	}
	if !view.Enabled || !view.UploadRemote || view.Keep != 0 {
		t.Fatal("recording failure changed the schedule")
	}
	if v, err := s.CryptView(); err != nil || !v.Enabled || !v.PasswordSet {
		t.Fatal("the original key should still open the unmodified policy")
	}
}

func TestCryptSettingsFailClosed(t *testing.T) {
	db := testScheduleDB(t)
	s := New(testConfig(t.TempDir()), db, pkg.NewSecretBox(make([]byte, 32)), nil, nil)
	checkBlocked := func(t *testing.T) {
		t.Helper()
		if _, err := s.CryptView(); err == nil {
			t.Fatal("unreadable policy reported as disabled")
		}
		if err := s.SaveCrypt(CryptConfig{}); err == nil {
			t.Fatal("reused an unreadable password")
		}
		started := false
		if _, err := s.Build([]string{ItemCerts}, func(string) { started = true }); err == nil || started {
			t.Fatal("archive started without a valid policy")
		}
		if files, _ := os.ReadDir(s.backupsDir); len(files) != 0 {
			t.Fatal("unexpected output files")
		}
	}
	for _, raw := range []string{`{`, `null`, `{}`, `{"enabled":null}`, `{"enabled":"false"}`, `{"enabled":true,"password":"invalid"}`} {
		if err := db.Save(&model.Setting{Key: settingCryptKey, Value: raw}).Error; err != nil {
			t.Fatal(err)
		}
		checkBlocked(t)
	}
	if err := s.SaveCrypt(CryptConfig{Enabled: true, Password: "replacement-fixture"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveCrypt(CryptConfig{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if v, err := s.CryptView(); err != nil || !v.Enabled || !v.PasswordSet {
		t.Fatal("explicit repair or password reuse failed")
	}
	if err := db.Migrator().DropTable(&model.Setting{}); err != nil {
		t.Fatal(err)
	}
	checkBlocked(t)
}

func TestCryptExplicitlyDisabledOrNotConfigured(t *testing.T) {
	for _, configured := range []bool{false, true} {
		s := newArchiveService(t, t.TempDir())
		if configured {
			if err := s.SaveCrypt(CryptConfig{Enabled: false}); err != nil {
				t.Fatal(err)
			}
		}
		if rec, err := s.Build([]string{ItemCerts}, nil); err != nil || rec.Encrypted {
			t.Fatalf("changed normal policy, configured=%t, err=%v", configured, err)
		}
	}
}

// TestEncryptedWithoutPassword 启用加密但未配置密码：Build 直接报错而非产出明文包。
func TestEncryptedWithoutPassword(t *testing.T) {
	data := t.TempDir()
	s := newArchiveService(t, data)
	if err := s.SaveCrypt(CryptConfig{Enabled: true}); err == nil {
		t.Fatal("不应保存没有密码的加密配置")
	}
	// 模拟来自旧版本的无密码记录，打包时仍需独立校验。
	if err := s.db.Save(&model.Setting{Key: settingCryptKey, Value: `{"enabled":true}`}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.Build([]string{ItemCerts}, nil); err == nil {
		t.Fatal("应拒绝无密码加密")
	}
	entries, _ := os.ReadDir(s.backupsDir)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tar.gz") {
			t.Fatalf("不应产出任何备份包: %s", e.Name())
		}
	}
}
