package backup

import (
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"zjpanel/backend/internal/model"
)

// fakeRemote 内存假远程存储：验证上传后按保留份数同步清理。
type fakeRemote struct {
	objects map[string]bool
}

func (f *fakeRemote) Upload(localPath, remoteName string, step func(string)) error {
	if _, err := os.Stat(localPath); err != nil {
		return err
	}
	f.objects[remoteName] = true
	return nil
}
func (f *fakeRemote) Download(string, string, func(string)) error { return nil }
func (f *fakeRemote) Delete(name string) error                    { delete(f.objects, name); return nil }
func (f *fakeRemote) List() ([]string, error) {
	names := make([]string, 0, len(f.objects))
	for n := range f.objects {
		names = append(names, n)
	}
	sort.Strings(names)
	return names, nil
}
func (f *fakeRemote) Test() error { return nil }

func mkBackupFile(t *testing.T, data, name string, age time.Duration) {
	t.Helper()
	dir := filepath.Join(data, "backups")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	st := time.Now().Add(-age)
	if err := os.Chtimes(p, st, st); err != nil {
		t.Fatal(err)
	}
}

func localNames(t *testing.T, s *Service) []string {
	t.Helper()
	list, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, rec := range list {
		if isBackupObjectName(rec.Name) {
			names = append(names, rec.Name)
		}
	}
	sort.Strings(names)
	return names
}

func remoteNames(f *fakeRemote) []string {
	var names []string
	for n := range f.objects {
		if isBackupObjectName(n) {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	return names
}

func eqStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestPruneKeepUsesTimestampNotMtime 「最新」按文件名时间戳判定，不被 mtime 干扰；
// keep=1 仅留最新一份，keep=0 清空全部 zjpanel-backup-*（临时包/外来文件不碰）。
func TestPruneKeepUsesTimestampNotMtime(t *testing.T) {
	data := t.TempDir()
	s := New(testConfig(data), nil, nil, nil, nil)
	// 旧包 mtime 最新、新包 mtime 最旧：仍必须保留 20260103。
	mkBackupFile(t, data, "zjpanel-backup-20260101-000000.tar.gz", 0)
	mkBackupFile(t, data, "zjpanel-backup-20260102-000000.tar.gz", time.Hour)
	mkBackupFile(t, data, "zjpanel-backup-20260103-000000.tar.gz", 5*time.Hour)
	mkBackupFile(t, data, "restore-tmp.tar.gz", time.Hour)

	if n := s.pruneKeep(1); n != 2 {
		t.Fatalf("keep=1 应清理 2 个，实际 %d", n)
	}
	got := localNames(t, s)
	if !eqStrings(got, []string{"zjpanel-backup-20260103-000000.tar.gz"}) {
		t.Fatalf("keep=1 应只保留最新一份，实际 %v", got)
	}
	// 恢复临时包不能被误删。
	if _, err := os.Stat(filepath.Join(data, "backups", "restore-tmp.tar.gz")); err != nil {
		t.Fatalf("临时包被误删: %v", err)
	}
	// keep=0 清空全部本地备份。
	if n := s.pruneKeep(0); n != 1 {
		t.Fatalf("keep=0 应清理剩余 1 个，实际 %d", n)
	}
	if got := localNames(t, s); len(got) != 0 {
		t.Fatalf("keep=0 应清空本地备份，实际 %v", got)
	}
}

// TestAfterBuildRetentionReconcilesLocalAndRemote 手动触发的新备份收尾：
// 自动上传后本地与远程严格收敛到各自配置份数（1=仅最新，0=本地全删）。
func TestAfterBuildRetentionReconcilesLocalAndRemote(t *testing.T) {
	data := t.TempDir()
	db := testScheduleDB(t)
	db.Where("key IN ?", []string{settingScheduleKey, settingRemoteKey}).Delete(&model.Setting{})
	s := New(testConfig(data), db, nil, nil, nil)
	fake := &fakeRemote{objects: map[string]bool{
		"zjpanel-backup-20260101-000000.tar.gz.enc": true,
		"zjpanel-backup-20260102-000000.tar.gz":     true,
		"zjpanel-backup-20260103-000000.tar.gz.enc": true,
		"other-file.tar.gz":                         true,
	}}
	s.providerFactory = func(RemoteConfig) (Provider, error) { return fake, nil }

	mk := func(name string) string {
		mkBackupFile(t, data, name, time.Hour)
		return name
	}
	// 先造 3 个旧本地包（与远程对应）。
	mk("zjpanel-backup-20260101-000000.tar.gz")
	mk("zjpanel-backup-20260102-000000.tar.gz")
	mk("zjpanel-backup-20260103-000000.tar.gz")

	runAfterBuild := func(recName string) {
		t.Helper()
		j := &BackupJob{ID: "t-" + recName, Kind: JobCreate, Target: recName, Trigger: TriggerManual, StartedAt: time.Now(), status: "running"}
		if err := s.afterBuild(j, &BackupRecord{Name: recName}, TriggerManual); err != nil {
			t.Fatalf("afterBuild(%s): %v", recName, err)
		}
	}

	// 场景 1：本地保留 2、云端保留 2；新包上传后两边各留最新 2 份。
	keep2 := 2
	if err := s.SaveRemote(RemoteConfig{Kind: StorageWebDAV, URL: "https://dav.example.com", RemoteKeep: &keep2}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveSchedule(ScheduleConfig{Enabled: false, Cron: "0 3 * * *", Items: []string{ItemCerts}, Keep: 2, UploadRemote: true}); err != nil {
		t.Fatal(err)
	}
	mk("zjpanel-backup-20260104-000000.tar.gz")
	runAfterBuild("zjpanel-backup-20260104-000000.tar.gz")
	wantLocal := []string{"zjpanel-backup-20260103-000000.tar.gz", "zjpanel-backup-20260104-000000.tar.gz"}
	if got := localNames(t, s); !eqStrings(got, wantLocal) {
		t.Fatalf("keep=2 本地应保留最新 2 份 %v，实际 %v", wantLocal, got)
	}
	wantRemote := []string{"zjpanel-backup-20260103-000000.tar.gz.enc", "zjpanel-backup-20260104-000000.tar.gz"}
	if got := remoteNames(fake); !eqStrings(got, wantRemote) {
		t.Fatalf("keep=2 远程应保留最新 2 份（加密包需计入）%v，实际 %v", wantRemote, got)
	}

	// 场景 2：本地 1、云端 1 → 两边都只剩最新一份。
	keep1 := 1
	if err := s.SaveRemote(RemoteConfig{Kind: StorageWebDAV, URL: "https://dav.example.com", RemoteKeep: &keep1}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveSchedule(ScheduleConfig{Enabled: false, Cron: "0 3 * * *", Items: []string{ItemCerts}, Keep: 1, UploadRemote: true}); err != nil {
		t.Fatal(err)
	}
	mk("zjpanel-backup-20260105-000000.tar.gz")
	runAfterBuild("zjpanel-backup-20260105-000000.tar.gz")
	if got := localNames(t, s); !eqStrings(got, []string{"zjpanel-backup-20260105-000000.tar.gz"}) {
		t.Fatalf("keep=1 本地应只留最新一份，实际 %v", got)
	}
	if got := remoteNames(fake); !eqStrings(got, []string{"zjpanel-backup-20260105-000000.tar.gz"}) {
		t.Fatalf("keep=1 远程应只留最新一份，实际 %v", got)
	}

	// 场景 3：本地 0、云端 1 → 本地全部删除（含新包），云端仍保留最新一份。
	if _, err := s.SaveSchedule(ScheduleConfig{Enabled: false, Cron: "0 3 * * *", Items: []string{ItemCerts}, Keep: 0, UploadRemote: true}); err != nil {
		t.Fatal(err)
	}
	mk("zjpanel-backup-20260106-000000.tar.gz")
	runAfterBuild("zjpanel-backup-20260106-000000.tar.gz")
	if got := localNames(t, s); len(got) != 0 {
		t.Fatalf("keep=0 本地应全部删除，实际 %v", got)
	}
	if got := remoteNames(fake); !eqStrings(got, []string{"zjpanel-backup-20260106-000000.tar.gz"}) {
		t.Fatalf("keep=0 本地场景下远程应保留最新一份，实际 %v", got)
	}

	// 场景 4：未开启自动上传，但收尾仍按配置收敛远程已有旧包；本地按 1 份收敛。
	if _, err := s.SaveSchedule(ScheduleConfig{Enabled: false, Cron: "0 3 * * *", Items: []string{ItemCerts}, Keep: 1, UploadRemote: false}); err != nil {
		t.Fatal(err)
	}
	fake.objects["zjpanel-backup-20251231-000000.tar.gz"] = true // 云端多出一份更旧包
	mk("zjpanel-backup-20260107-000000.tar.gz")
	runAfterBuild("zjpanel-backup-20260107-000000.tar.gz")
	if got := localNames(t, s); !eqStrings(got, []string{"zjpanel-backup-20260107-000000.tar.gz"}) {
		t.Fatalf("本地应保留最新一份，实际 %v", got)
	}
	// 未上传新包：云端只保留它已有的最新一份（20260106）。
	if got := remoteNames(fake); !eqStrings(got, []string{"zjpanel-backup-20260106-000000.tar.gz"}) {
		t.Fatalf("未开启自动上传时云端也应收敛为 1 份，实际 %v", got)
	}
}

// TestIsBackupObjectName 远程列表识别明文与 age 加密备份包，忽略无关对象。
func TestIsBackupObjectName(t *testing.T) {
	for _, ok := range []string{
		"zjpanel-backup-20260101-000000.tar.gz",
		"zjpanel-backup-20260101-000000.tar.gz.enc",
	} {
		if !isBackupObjectName(ok) {
			t.Fatalf("应识别为备份包: %s", ok)
		}
	}
	for _, bad := range []string{
		"other.tar.gz",
		"zjpanel-backup-20260101-000000.json",
		"zjpanel-backup-20260101-000000.tar.gz.tmp",
	} {
		if isBackupObjectName(bad) {
			t.Fatalf("不应识别为备份包: %s", bad)
		}
	}
}
