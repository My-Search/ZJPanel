package opsagent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"zjpanel/backend/internal/compose"
	"zjpanel/backend/internal/docker"
	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/site"
)

type testWorkloads []docker.Workload

func (w testWorkloads) ComposeRuntime(context.Context, string) ([]docker.Workload, error) {
	return w, nil
}

func TestOpsDeploymentChecks(t *testing.T) {
	for _, tc := range []struct {
		name, status, state, health string
		code                        int
		want                        string
	}{
		{"healthy", "success", "running", "healthy", 200, "verified"},
		{"upstream unavailable", "success", "running", "healthy", 502, "failed"},
		{"upstream timeout", "success", "running", "healthy", 0, "unverified"},
		{"restarting", "success", "restarting", "", 200, "failed"},
		{"missing healthcheck", "success", "running", "", 200, "unverified"},
		{"healthcheck failed", "success", "running", "unhealthy", 200, "failed"},
		{"wrong file", "success", "running", "healthy", 200, "unverified"},
		{"unpublished port", "success", "running", "healthy", 200, "unverified"},
		{"job replaced", "success", "running", "healthy", 0, "unknown"},
		{"build failed", "error", "running", "healthy", 0, "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newLongRunTestService(t, "", nil)
			sess := opsTestSession(t, s, ModeAuto)
			project := model.ComposeProject{Name: "demo", Dir: "/demo", Services: `[{"name":"web"}]`, Files: `[{"file":"compose.yml","primary":true,"services":[{"name":"web","ports":["8080:80"]}]}]`}
			if err := s.db.Create(&project).Error; err != nil {
				t.Fatal(err)
			}
			cert := model.CertTask{Name: "demo-cert", Domains: `["demo.test"]`, DeployTargets: `other-private-config`}
			if err := s.db.Create(&cert).Error; err != nil {
				t.Fatal(err)
			}
			if err := s.db.Create(&model.Site{Domain: "demo.test", ComposeProjectID: &project.ID, CertTaskID: &cert.ID}).Error; err != nil {
				t.Fatal(err)
			}
			f := &scenarioSite{samples: []int{tc.code}}
			s.SetSiteServices(f, f)
			job := compose.JobView{ID: "job-1", ProjectID: project.ID, Action: "up", Status: "running"}
			w := docker.Workload{Name: "demo-web", File: "compose.yml", Service: "web", State: tc.state, Health: tc.health, Ports: []string{"8080:80"}}
			if tc.name == "wrong file" {
				w.File = "compose.other.yml"
			}
			if tc.name == "unpublished port" {
				w.Ports = nil
			}
			s.apps = applicationServices{job: func(id uint, file string) *compose.JobView {
				if id != project.ID || file != "" {
					t.Fatal("wrong job target")
				}
				return &job
			}, runtime: testWorkloads{w}}
			var writes int
			if err := s.reg.Register(&mcp.Tool{Name: "app_admin", Actions: map[string]mcp.ActionSpec{"action": {Mutating: true}}, Handler: func(map[string]any) (string, error) {
				writes++
				return `{"ok":true,"jobId":"job-1","status":"running"}`, nil
			}}); err != nil {
				t.Fatal(err)
			}
			call := testRegisteredCall(t, s, sess.ID, llmCall("op", "app_admin", `{"action":"action","dir":"/demo"}`))
			run := &sessionRun{}
			if s.execCall(sess.ID, sess, context.Background(), run, call) || len(run.deployments) != 1 || run.deployments[0].Status != "unverified" {
				t.Fatal("async acceptance must not be success")
			}
			job.Status = tc.status
			if tc.name == "job replaced" {
				job.ID = "job-2"
			}
			var wantErr error
			if tc.want == "failed" || tc.want == "unknown" {
				wantErr = errDeploymentHalted
			}
			if changed, err := s.settleDeployments(context.Background(), run, false); err != wantErr || !changed || len(run.deployments) > 0 {
				t.Fatalf("missing settlement or wrong halt decision: %v", err)
			}
			var row model.OpsChange
			if err := s.db.Where("message_id = ?", call.RowID).First(&row).Error; err != nil {
				t.Fatal(err)
			}
			if row.Status != tc.want || writes != 1 || len(row.SiteNames) != 1 {
				t.Fatalf("verdict=%s, writes=%d, evidence=%s", row.Status, writes, row.Evidence)
			}
			if tc.name == "healthy" {
				facts := s.operationsContext(context.Background(), sess, map[string]any{"domain": "demo.test"})
				if !strings.Contains(facts.Text, "demo-web") || !strings.Contains(facts.Text, "demo-cert") || strings.Contains(facts.Text, "other-private-config") {
					t.Fatal("invalid projection")
				}
			}
		})
	}
}

func TestOpsRevisionCancelsRemainder(t *testing.T) {
	var rounds, writes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if rounds.Add(1) == 1 {
			fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"change reason","tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"apply_test","arguments":"{}"}},{"index":1,"id":"b","type":"function","function":{"name":"apply_test","arguments":"{}"}}]}}]}`+"\n\n")
		} else {
			body, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(body), "revise-target") {
				t.Error("revision not sent to planner")
			}
			fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"replanning"}}]}`+"\n\n")
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()
	s := newLongRunTestService(t, srv.URL, nil)
	defer s.Close()
	if err := s.reg.Register(&mcp.Tool{Name: "apply_test", Mutating: true, Handler: func(map[string]any) (string, error) { writes.Add(1); return "", nil }}); err != nil {
		t.Fatal(err)
	}
	sess := opsTestSession(t, s, ModeConfirm)
	if err := s.StartRunner(sess); err != nil {
		t.Fatal(err)
	}
	card := waitCard(t, s, sess.ID, "a")
	if card.Plan == nil || card.Plan.Reason != "change reason" {
		t.Fatal("missing structured plan")
	}
	if s.ConfirmWithFeedback(sess.ID, "a", card.MessageID, true, "revise-target") == nil {
		t.Fatal("ambiguous action accepted")
	}
	if err := s.ConfirmWithFeedback(sess.ID, "a", card.MessageID, false, "revise-target"); err != nil {
		t.Fatal(err)
	}
	if s.Confirm(sess.ID, "a", card.MessageID, true) == nil {
		t.Fatal("revised plan still valid")
	}
	waitSettled(t, s, sess.ID, 5*time.Second)
	var changes []model.OpsChange
	s.db.Where("session_id = ?", sess.ID).Find(&changes)
	if len(changes) != 1 || changes[0].Approval != "revised" || changes[0].Status != "rejected" || writes.Load() != 0 || rounds.Load() != 2 {
		t.Fatal("remainder of old plan was not skipped")
	}
}

func TestOpsRestoreResettlesReport(t *testing.T) {
	s := newLongRunTestService(t, "", nil)
	sess := opsTestSession(t, s, ModeAuto)
	path := filepath.Join(t.TempDir(), "settings.txt")
	if err := os.WriteFile(path, []byte("prior"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.reg.Register(&mcp.Tool{Name: "write_file", Mutating: true, RichHandler: s.ToolWriteFile}); err != nil {
		t.Fatal(err)
	}
	run := &sessionRun{record: model.OpsRun{SessionID: sess.ID, Status: "running"}}
	if err := s.db.Create(&run.record).Error; err != nil {
		t.Fatal(err)
	}
	call := testRegisteredCall(t, s, sess.ID, llmCall("one", "write_file", string(mustJSON(map[string]any{"path": path, "content": "new"}))))
	if s.execCall(sess.ID, sess, context.Background(), run, call) {
		t.Fatal("unexpected stop")
	}
	var c model.OpsChange
	if err := s.db.First(&c).Error; err != nil {
		t.Fatal(err)
	}
	if c.DiffEnc == "" || strings.Contains(c.DiffEnc, "prior") || s.RestoreChange(context.Background(), c.ID) == nil {
		t.Fatal("snapshot available for concurrent rollback or plaintext diff")
	}
	if err := s.db.Model(&run.record).Update("status", "verified").Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Create(&model.OpsSignal{IncidentID: 3, SessionID: sess.ID}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteSession(sess.ID); err != nil {
		t.Fatal(err)
	}
	data, err := s.Records("changes", 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(data)
	if !strings.Contains(string(b), "- prior") || strings.Contains(string(b), c.Snapshot) || strings.Contains(string(b), c.DiffEnc) {
		t.Fatal("diff not recovered or ciphertext exposed")
	}
	if err := s.RestoreChange(context.Background(), c.ID); err != nil {
		t.Fatal(err)
	}
	if latest := s.LatestRun(sess.ID); latest == nil || latest.Status != "rolled_back" {
		t.Fatal("stale run status")
	}
	report, err := s.IncidentReport(3)
	if err != nil || report.Sessions != 1 || report.Changes != 1 || len(report.Recent) != 1 || report.Recent[0].Status != "rolled_back" {
		t.Fatalf("missing evidence: %+v %v", report, err)
	}
}

func TestOpsVerificationPreservesToolRejection(t *testing.T) {
	s := newLongRunTestService(t, "", nil)
	sess := opsTestSession(t, s, ModeAuto)
	const rejection = `{"ok":false,"reason":"site_exists","siteId":9}`
	if err := s.reg.Register(&mcp.Tool{Name: "app_admin", Actions: map[string]mcp.ActionSpec{"import": {Mutating: true}}, Handler: func(map[string]any) (string, error) {
		return rejection, nil
	}}); err != nil {
		t.Fatal(err)
	}
	change, _ := changeCall(t, s, sess, "app_admin", map[string]any{"action": "import", "domain": "demo.test"})
	var row model.OpsAgentMessage
	if err := s.db.First(&row, change.MessageID).Error; err != nil || row.Content != rejection || change.Status != "failed" {
		t.Fatalf("lost handler evidence: %v, status=%s", err, change.Status)
	}
}

func TestOpsPreflightFailureDoesNotFallBack(t *testing.T) {
	s := newLongRunTestService(t, "", nil)
	sess := opsTestSession(t, s, ModeAuto)
	if err := s.db.Create(&model.Site{ID: 1, Domain: "demo.test"}).Error; err != nil {
		t.Fatal(err)
	}
	f := &scenarioSite{revision: site.ConfRevision{}}
	s.SetSiteServices(f, f)
	if err := s.reg.Register(&mcp.Tool{Name: "site_admin", Actions: map[string]mcp.ActionSpec{"conf_save": {Mutating: true}}, Handler: func(map[string]any) (string, error) { t.Error("unguarded write"); return "", nil }}); err != nil {
		t.Fatal(err)
	}
	c, stop := changeCall(t, s, sess, "site_admin", map[string]any{"action": "conf_save", "siteId": 1, "conf": "updated"})
	if !stop || c.Status != "conflict" || f.writes != 0 {
		t.Fatal("unavailable site revision must block dispatch")
	}
}
