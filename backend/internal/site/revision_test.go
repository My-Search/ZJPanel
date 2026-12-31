package site

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestConfRevisionRoundTrip(t *testing.T) {
	s, st := newChangeTest(t)
	before, err := s.ConfRevision(st.ID)
	if err != nil || before.Version == "" || !before.Enabled || before.Advanced || !before.Restorable {
		t.Fatalf("invalid baseline: enabled=%t restorable=%t err=%v", before.Enabled, before.Restorable, err)
	}
	updated := s.PrepareConf(strings.ReplaceAll(before.Content, ":8080", ":8081"))
	after, err := s.ReplaceConf(st.ID, before.Version, updated, true)
	if err != nil || !after.Advanced || after.Version == before.Version || after.Content != updated || !strings.Contains(after.Content, ":8081") {
		t.Fatalf("apply: %v", err)
	}
	if _, err := s.ReplaceConf(st.ID, before.Version, before.Content, false); !errors.Is(err, ErrConfChanged) {
		t.Fatalf("stale approval: %v", err)
	}
	restored, err := s.ReplaceConf(st.ID, after.Version, before.Content, before.Advanced)
	if err != nil || restored.Content != before.Content || restored.Advanced != before.Advanced || !restored.Enabled {
		t.Fatalf("restore: %v", err)
	}
	if err := os.WriteFile(s.ng.AvailablePath(st.Domain), []byte("edited by operator"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReplaceConf(st.ID, restored.Version, updated, true); !errors.Is(err, ErrConfChanged) {
		t.Fatalf("operator drift ignored: %v", err)
	}
	if data, err := os.ReadFile(s.ng.AvailablePath(st.Domain)); err != nil || string(data) != "edited by operator" {
		t.Fatal("lost newer edit")
	}
}

func TestConfRevisionDoesNotRecreateMissingBaseline(t *testing.T) {
	s, st := newChangeTest(t)
	file := s.ng.AvailablePath(st.Domain)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConfRevision(st.ID); err == nil {
		t.Fatal("expected missing baseline")
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("preflight recreated config")
	}
}
