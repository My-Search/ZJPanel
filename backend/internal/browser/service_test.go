package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/ws"
)

func newTestService(t *testing.T) (*Service, func()) {
	t.Helper()
	dsn := fmt.Sprintf("file:browser_%d?mode=memory&cache=shared", time.Now().UnixNano())
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.BrowserProfile{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return New(db, ws.NewHub()), func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	}
}

func eventually(t *testing.T, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("等待状态超时")
}

func TestExtensionVisibilityBoundary(t *testing.T) {
	svc, closeSvc := newTestService(t)
	defer closeSvc()
	profile, token, err := svc.Pair("test")
	if err != nil {
		t.Fatalf("Pair: %v", err)
	}

	mux := http.NewServeMux()
	var srv *httptest.Server
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		svc.ServeExtension(conn, "127.0.0.1", "test-agent", srv.URL)
	})
	srv = httptest.NewServer(mux)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/ws", nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")

	hello, _ := json.Marshal(map[string]any{"type": "hello", "token": token, "version": "test"})
	if err := conn.Write(ctx, websocket.MessageText, hello); err != nil {
		t.Fatalf("write hello: %v", err)
	}
	_, welcome, err := conn.Read(ctx)
	if err != nil || !strings.Contains(string(welcome), `"welcome"`) {
		t.Fatalf("welcome: %s %v", welcome, err)
	}
	event, _ := json.Marshal(map[string]any{
		"type": "event", "event": "tabs",
		"data": map[string]any{"tabs": []map[string]any{
			{"tabId": 1, "windowId": 1, "index": 0, "title": "Agent Tab", "url": "https://agent.example.com", "active": true, "status": "complete", "owner": "agent", "agentVisible": true},
			{"tabId": 2, "windowId": 1, "index": 1, "title": "Private Tab", "url": "https://private.example.com", "status": "complete", "owner": "human", "agentVisible": false},
		}},
	})
	if err := conn.Write(ctx, websocket.MessageText, event); err != nil {
		t.Fatalf("write tabs: %v", err)
	}

	eventually(t, func() bool { return len(svc.State().Tabs) == 2 })
	if got := svc.AgentTabs(0); len(got) != 1 || got[0].ID != tabID(profile.ID, 1) {
		t.Fatalf("AgentTabs 只应返回可见标签: %+v", got)
	}
	if _, err := svc.requireTab(tabID(profile.ID, 2), 0, true); err != ErrHiddenTab {
		t.Fatalf("隐藏标签应被拒绝，得到 %v", err)
	}
	visibleRef := tabID(profile.ID, 1)
	if _, err := svc.requireTab(visibleRef, 0, true); err != nil {
		t.Fatalf("可见标签应可访问: %v", err)
	}
	if state := svc.AgentState(); state["hiddenTabs"] != 1 {
		t.Fatalf("AgentState 泄露/计数异常: %+v", state)
	}
}
