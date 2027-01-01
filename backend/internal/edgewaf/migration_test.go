package edgewaf

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPolicySnapshotMigration(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	oldProfile := `"standard":{"mode":"block","bodyKB":1024,"files":-1,"onLimit":"limit","burst":20,"banSeconds":300,"extensions":[]}`
	oldExceptions := `[
		{"site":"a.example.org","path":"/editor","method":"GET","rule":941100,"arg":"title","location":"query"},
		{"site":"a.example.org","path":"/editor","method":"GET","rule":910200,"arg":"q"},
		{"site":"a.example.org","path":"/editor","method":"GET","rule":910200,"arg":""},
		{"site":"a.example.org","path":"/editor","method":"POST","rule":910200,"arg":"x","location":"json"}
	]`
	old := []byte(`{"default":"standard","profiles":{` + oldProfile + `},"sites":{},"routes":[],"exceptions":` + oldExceptions + `,"groups":{},"rules":[]}`)
	published := Revision{Data: old, Published: true}
	unpublished := Revision{Data: old}
	if err := s.db.Create(&published).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Create(&unpublished).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Exec("DELETE FROM schema_meta WHERE key = ?", "policy_config").Error; err != nil {
		t.Fatal(err)
	}
	s.Close()

	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	id, cfg, err := reopened.current()
	if err != nil || id != published.ID {
		t.Fatalf("current policy: id=%d err=%v", id, err)
	}
	p := cfg.Profiles["standard"]
	if p.ParseMode != "observe" || p.Inspection != "off" || p.BodyLimitMode != "off" || p.TimeoutMode != "off" || !p.FailOpen || p.RuleModes[RuleSQLi] != "block" || p.RuleModes[910300] != "observe" {
		t.Fatalf("profile not migrated to safe defaults: %+v", p)
	}
	want := []Exception{
		{Site: "a.example.org", Path: "/editor", Method: "GET", Rule: RuleSQLi, Arg: "q", Location: "query"},
		{Site: "a.example.org", Path: "/editor", Method: "GET", Rule: RuleSQLi, Arg: "q", Location: "form"},
		{Site: "a.example.org", Path: "/editor", Method: "POST", Rule: RuleSQLi, Arg: "x", Location: "json"},
	}
	if len(cfg.Exceptions) != len(want) {
		t.Fatalf("migrated exceptions: %+v", cfg.Exceptions)
	}
	for i := range want {
		if cfg.Exceptions[i] != want[i] {
			t.Fatalf("exception %d: got %+v want %+v", i, cfg.Exceptions[i], want[i])
		}
	}
	if err := cfg.validate(); err != nil {
		t.Fatalf("migrated policy failed validation: %v", err)
	}
	var rows []Revision
	if err := reopened.db.Order("id").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		var stored Config
		if err := json.Unmarshal(row.Data, &stored); err != nil {
			t.Fatal(err)
		}
		if stored.Profiles["standard"].ParseMode != "observe" || stored.Profiles["standard"].Inspection != "off" || stored.Profiles["standard"].BodyLimitMode != "off" {
			t.Fatalf("revision %d not migrated: %s", row.ID, row.Data)
		}
		if strings.Contains(string(row.Data), "941100") || strings.Contains(string(row.Data), `"location":""`) {
			t.Fatalf("revision %d still has legacy exception: %s", row.ID, row.Data)
		}
	}
	reopened.Close()

	again, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if _, cfg, err := again.current(); err != nil || len(cfg.Exceptions) != len(want) {
		t.Fatalf("migration not idempotent: %+v %v", cfg, err)
	}
}

func TestPolicyMigrationFailureStopsOpen(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.db.Create(&Revision{Data: []byte(`{"default":`), Published: true}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Exec("DELETE FROM schema_meta WHERE key = ?", "policy_config").Error; err != nil {
		t.Fatal(err)
	}
	s.Close()
	if store, err := Open(dir); err == nil {
		store.Close()
		t.Fatal("损坏的策略快照应阻止启动")
	}
}
