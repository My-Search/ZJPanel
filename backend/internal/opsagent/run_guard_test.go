package opsagent

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"zjpanel/backend/internal/model"
)

func TestOpsRestartReconcilesUnfinishedRecords(t *testing.T) {
	s := newLongRunTestService(t, "", nil)
	for i, tc := range []struct{ change, run, expectChange, expectRun string }{
		{"executing", "running", "unknown", "unknown"},
		{"restoring", "verified", "unknown", "unknown"},
		{"planned", "running", "rejected", "interrupted"},
		{"verified", "verified", "verified", "verified"},
	} {
		r := model.OpsRun{SessionID: uint(i + 1), Status: tc.run}
		if err := s.db.Create(&r).Error; err != nil {
			t.Fatal(err)
		}
		c := model.OpsChange{RunID: r.ID, MessageID: uint(i + 1), Status: tc.change, Approval: "pending", Recovery: "manual", Snapshot: "test"}
		if err := s.db.Create(&c).Error; err != nil {
			t.Fatal(err)
		}
		s.recoverOperations()
		s.recoverOperations()
		if err := s.db.First(&c, c.ID).Error; err != nil {
			t.Fatal(err)
		}
		if c.Status != tc.expectChange || s.LatestRun(r.SessionID).Status != tc.expectRun {
			t.Fatalf("%s not reconciled", tc.change)
		}
		if tc.change == "verified" {
			if c.Snapshot == "" {
				t.Fatal("lost completed recovery point")
			}
		} else if c.Recovery != "none" || c.Snapshot != "" {
			t.Fatal("replayable unknown change")
		}
		if tc.change == "planned" && c.Approval != "stopped" {
			t.Fatal("stale approval")
		}
	}
}

func TestOpsProgressAndNoProgress(t *testing.T) {
	g := guardFor(&model.OpsAgentSession{Source: "event:sitecheck.down"})
	query := registeredCall{ToolCall: llmCall("r", "app_admin", `{"action":"job","projectId":1}`)}
	for n := 0; n < 10; n++ {
		if !g.allow(query, false) {
			t.Fatal("progress mistaken for repeated result")
		}
		g.observe(toolOutcome{Text: fmt.Sprint(n)})
	}
	for n := 0; n < 5; n++ {
		if !g.allow(query, false) {
			t.Fatal("premature stop")
		}
		g.observe(toolOutcome{Text: "no change"})
	}
	if g.allow(query, false) {
		t.Fatal("stalled query allowed")
	}
	for n := 0; n < 3; n++ {
		call := registeredCall{ToolCall: llmCall("w", "host_exec", fmt.Sprintf(`{"command":"test","hostId":7,"timeoutSec":%d}`, n+1))}
		if g.allow(call, true) != (n < 2) {
			t.Fatal("wait time changed command retry budget")
		}
	}
	for n := 0; n < 4; n++ {
		g.observe(toolOutcome{Text: fmt.Sprint(n), Failed: true})
	}
	if g.allow(query, false) {
		t.Fatal("too many consecutive failures")
	}
	if !g.allow(registeredCall{ToolCall: llmCall("c", "cancel", "{}")}, false) {
		t.Fatal("cleanup blocked")
	}
}

func TestOpsMemoryPrioritizesBoundProcedure(t *testing.T) {
	s := newLongRunTestService(t, "", nil)
	host := uint(7)
	sess := &model.OpsAgentSession{ID: 1, HostID: &host}
	s.toolMemorySave(sess, map[string]any{"scope": "host", "key": "safety", "kind": "procedure", "content": "read before writing", "ttlDays": 30})
	for i := 0; i < 22; i++ {
		s.toolMemorySave(sess, map[string]any{"key": fmt.Sprint(i), "content": "unverified clue"})
	}
	s.toolMemorySave(sess, map[string]any{"key": "expired", "content": "old", "kind": "preference"})
	s.db.Model(&model.OpsAgentMemory{}).Where("key = ?", "expired").Update("expires_at", time.Now().Add(-time.Hour))
	rows := s.relatedMemories(sess)
	if len(rows) != 20 || rows[0].Key != "safety" || !strings.Contains(memoryProvenance(rows[0]), "host:7 procedure session:1") {
		t.Fatal("host-specific provenance missing")
	}
	for _, m := range s.relatedMemories(&model.OpsAgentSession{}) {
		if m.Key == "safety" || m.Key == "expired" {
			t.Fatal("unrelated memory injected")
		}
	}
	for _, v := range []any{1.5, -1, 366, "bad"} {
		s.toolMemorySave(sess, map[string]any{"key": "invalid", "content": "invalid", "ttlDays": v})
	}
	if strings.Contains(s.toolMemorySearch(map[string]any{"query": "invalid"}), "[invalid]") {
		t.Fatal("invalid expiration saved")
	}
}
