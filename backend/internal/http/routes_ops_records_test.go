package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/opsagent"
)

func TestOpsRecordsAPI(t *testing.T) {
	h := newMCPKeyHarness(t)
	defer h.s.OpsAgent.Close()
	h.s.registerOpsAgentRoutes()
	db := h.s.db
	if err := db.AutoMigrate(&model.OpsChange{}, &model.OpsRun{}, &model.OpsSignal{}, &model.OpsIncident{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.OpsIncident{ID: 1, Resource: "site:demo.test", Status: "open"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.OpsSignal{IncidentID: 1, SessionID: 7, Event: "sitecheck.down"}).Error; err != nil {
		t.Fatal(err)
	}
	for i := uint(1); i <= 32; i++ {
		item := model.OpsChange{MessageID: i, SessionID: 7, Status: "unverified", Recovery: "none", Snapshot: "not-for-api", Revision: "not-for-api", DiffEnc: "not-for-api"}
		if i == 32 {
			item.SessionID = 8
		}
		if err := db.Create(&item).Error; err != nil {
			t.Fatal(err)
		}
	}
	const base = "/api/opsagent/"
	get := func(path string, want int) string {
		t.Helper()
		r := h.adminRequest(http.MethodGet, base+path, nil)
		if r.Code != want || strings.Contains(r.Body.String(), "not-for-api") {
			t.Fatalf("unexpected response for %s: %d", path, r.Code)
		}
		return r.Body.String()
	}
	var page struct {
		Items []model.OpsChange `json:"items"`
	}
	if json.Unmarshal([]byte(get("records/changes?sessionId=7", 200)), &page) != nil || len(page.Items) != 30 || page.Items[0].ID != 31 || page.Items[29].ID != 2 {
		t.Fatal("wrong filtered page")
	}
	if json.Unmarshal([]byte(get("records/changes?sessionId=7&before=2", 200)), &page) != nil || len(page.Items) != 1 || page.Items[0].ID != 1 {
		t.Fatal("cursor duplicated or lost change")
	}
	var detail struct {
		Report opsagent.IncidentReport `json:"report"`
	}
	if json.Unmarshal([]byte(get("records/signals?incidentId=1", 200)), &detail) != nil || detail.Report.Changes != 31 || detail.Report.Sessions != 1 || len(detail.Report.Recent) != 12 {
		t.Fatal("report missing or mixed sessions")
	}
	get("records/signals", 400)
	get("records/changes?before=-1", 400)
	if r := h.adminRequest(http.MethodPost, base+"changes/1/restore", map[string]any{"changeId": 2}); r.Code != 400 {
		t.Fatal("mismatched identity accepted")
	}
	if r := h.adminRequest(http.MethodPost, base+"changes/1/restore", map[string]any{"changeId": 1}); r.Code != 409 {
		t.Fatal("nonrecoverable change accepted")
	}
	if r := h.adminRequest(http.MethodPut, base+"incidents/1/review", map[string]any{"review": "checked", "days": 30, "resolve": true}); r.Code != 200 {
		t.Fatalf("review: %d", r.Code)
	}
	if !strings.Contains(get("records/incidents?sessionId=7", 200), `"status":"resolved"`) {
		t.Fatal("review not visible in associated session")
	}
}
