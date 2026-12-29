package backup

import (
	"archive/tar"
	"compress/gzip"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// 模拟旧版包：即使新版本不再收集面板目录，旧包也不能经 compose/ 路径改写运行库。
func restoreFixture(t *testing.T, entries map[string]string) string {
	t.Helper()
	file, err := os.Create(filepath.Join(t.TempDir(), "restore-test.tar.gz"))
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(file)
	tw := tar.NewWriter(gz)
	for name, body := range entries {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(tw.Close(), gz.Close(), file.Close()); err != nil {
		t.Fatal(err)
	}
	return file.Name()
}

func TestComposeExcludesPanelOnBackupAndLegacyRestore(t *testing.T) {
	for _, explicit := range []bool{true, false} {
		name := "自动识别数据目录"
		if explicit {
			name = "显式部署目录"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			deploy := filepath.Join(root, "custom-panel")
			cfg := testConfig(filepath.Join(deploy, "data"))
			cfg.ComposeRoot = root
			if explicit {
				cfg.DeployDir = deploy
			}
			entries := map[string]string{
				"compose/custom-panel/docker-compose.yml":      "panel",
				"compose/custom-panel/data/backups/old.tar.gz": "previous",
				"compose/custom-panel/data/zjpanel.db":         "snapshot",
				"compose/blog/docker-compose.yml":              "app",
				"compose/blog/data/backups/media":              "uploads",
			}
			for name := range entries {
				path := filepath.Join(root, filepath.FromSlash(name[len("compose/"):]))
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("live"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			s := New(cfg, nil, nil, nil, nil)
			files, err := s.collect([]string{ItemCompose})
			if err != nil {
				t.Fatal(err)
			}
			if len(files) != 2 {
				t.Errorf("应只打包 blog 的两个文件: %+v", files)
			}
			res, err := s.Restore(restoreFixture(t, entries), []string{ItemCompose}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Restored) != 2 || len(res.Skipped) != 3 || res.RestartRequired {
				t.Errorf("旧包恢复范围异常: %+v", res)
			}
			for rel, want := range map[string]string{"custom-panel/data/zjpanel.db": "live", "custom-panel/docker-compose.yml": "live", "custom-panel/data/backups/old.tar.gz": "live", "blog/data/backups/media": "uploads"} {
				if b, err := os.ReadFile(filepath.Join(root, rel)); err != nil || string(b) != want {
					t.Errorf("%s=%q, err=%v", rel, b, err)
				}
			}
		})
	}
}

func TestRestoreJobRejectsIncompleteData(t *testing.T) {
	for name, entries := range map[string]map[string]string{
		"数据库校验失败": {"db/zjpanel.db": "not sqlite"},
		"部分写入失败":  {"certs/a": "ok", "certs/busy": "blocked"},
		"没有可恢复项":  {"nginx/conf.d/a.conf": "unselected"},
	} {
		t.Run(name, func(t *testing.T) {
			data := t.TempDir()
			if err := os.MkdirAll(filepath.Join(data, "certs", "busy"), 0700); err != nil {
				t.Fatal(err)
			}
			s := New(testConfig(data), nil, nil, nil, nil)
			called := false
			s.SetOnRestoreComplete(func() { called = true })
			job, err := s.StartRestore(restoreFixture(t, entries), []string{ItemDatabase, ItemCerts})
			if err != nil {
				t.Fatal(err)
			}
			waitJob(t, job)
			if v := job.View(0); v.Status != "error" || v.Error == "" || called {
				t.Fatalf("恢复失败被当成成功: %+v, callback=%t", v, called)
			}
			if _, err := os.Stat(filepath.Join(data, restorePendingFile)); !os.IsNotExist(err) {
				t.Fatalf("失败恢复不应生效: %v", err)
			}
			history := New(testConfig(data), nil, nil, nil, nil).JobSummaries()
			if len(history) != 1 || history[0].Status != "error" || history[0].Error == "" {
				t.Fatalf("重启后丢失错误: %+v", history)
			}
		})
	}
}

func TestDatabaseSnapshotAndPendingRestore(t *testing.T) {
	data := t.TempDir()
	path := filepath.Join(data, "zjpanel.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{"PRAGMA journal_mode=WAL", "CREATE TABLE example (val TEXT)", "INSERT INTO example VALUES ('before')"} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	s := New(testConfig(data), nil, nil, nil, nil)
	rec, err := s.Build([]string{ItemDatabase}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if rec.FileCount != 1 {
		t.Errorf("应只有一个自包含数据库快照，实际 %d", rec.FileCount)
	}
	if _, err := db.Exec("UPDATE example SET val='after'"); err != nil {
		t.Fatal(err)
	}
	res, err := s.Restore(rec.Path, []string{ItemDatabase}, nil)
	if err != nil || !res.RestartRequired {
		t.Fatalf("暂存失败: %+v %v", res, err)
	}
	// 连续成功时只保留最新的暂存目录，包损坏时不替换已发布标记。
	if _, err := s.Restore(rec.Path, []string{ItemDatabase}, nil); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(data, restorePendingFile)
	before, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(rec.Path)
	if err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(t.TempDir(), "truncated.tar.gz")
	if err := os.WriteFile(broken, body[:len(body)-4], 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Restore(broken, []string{ItemDatabase}, nil); err == nil {
		t.Error("gzip 缺少校验尾部")
	}
	// 再次恢复坏包不能污染上一次已校验的待生效快照。
	if _, err := s.Restore(restoreFixture(t, map[string]string{"db/zjpanel.db": "invalid"}), []string{ItemDatabase}, nil); err == nil {
		t.Error("坏包应返回错误")
	}
	if after, err := os.ReadFile(marker); err != nil || string(before) != string(after) {
		t.Fatalf("坏包覆盖了原标记: %v", err)
	}
	if dirs, err := filepath.Glob(filepath.Join(data, restoreStagingDir+"-*")); err != nil || len(dirs) != 1 {
		t.Fatalf("暂存目录未清理: %v %v", dirs, err)
	}
	check := func(db *sql.DB, want string) {
		t.Helper()
		var v string
		if err := db.QueryRow("SELECT val FROM example").Scan(&v); err != nil || v != want {
			t.Fatalf("value=%q want=%q err=%v", v, want, err)
		}
	}
	check(db, "after")
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := ApplyPendingRestore(data); err != nil {
		t.Fatal(err)
	}
	restored, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	check(restored, "before")
}

func TestPendingMarkerOwnership(t *testing.T) {
	data := t.TempDir()
	writeMarker := func(dir string) {
		t.Helper()
		b, err := json.Marshal(pendingRestore{Dir: dir})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(data, restorePendingFile), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	// 无效标记不能引起目录清理或替换。
	for _, dir := range []string{filepath.Join(t.TempDir(), restoreStagingDir), filepath.Join(data, "unrelated")} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		writeMarker(dir)
		if err := ApplyPendingRestore(data); err == nil {
			t.Fatal("应拒绝无效标记")
		}
		if _, err := os.Stat(dir); err != nil {
			t.Fatal(err)
		}
	}
	// 旧版固定目录仍可生效。
	legacy := filepath.Join(data, restoreStagingDir)
	if err := os.Mkdir(legacy, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(legacy, "zjpanel.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE legacy (id INTEGER)"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	writeMarker(legacy)
	if err := ApplyPendingRestore(data); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(data, "zjpanel.db")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("旧目录未清理：%v", err)
	}
}

func TestSnapshotFailureCleansUp(t *testing.T) {
	for _, name := range []string{"损坏库", "空间不足"} {
		t.Run(name, func(t *testing.T) {
			data := t.TempDir()
			path := filepath.Join(data, "zjpanel.db")
			if name == "损坏库" {
				if err := os.WriteFile(path, []byte("invalid"), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				// 使用有效数据库，确保失败确实来自快照的预留空间检查。
				db, err := sql.Open("sqlite", path)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := db.Exec("CREATE TABLE example (id INTEGER)"); err != nil {
					t.Fatal(err)
				}
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
				stubFree(t, minFreeBytes+1)
			}
			s := New(testConfig(data), nil, nil, nil, nil)
			if _, err := s.Build([]string{ItemDatabase}, nil); err == nil {
				t.Fatal("不应发布无效快照")
			}
			if files, err := os.ReadDir(s.backupsDir); err != nil || len(files) != 0 {
				t.Fatalf("残留快照或半截包: %v, %v", files, err)
			}
		})
	}
}
