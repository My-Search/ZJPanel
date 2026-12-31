package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"zjpanel/backend/internal/backup"
	"zjpanel/backend/internal/logmap"
	"zjpanel/backend/internal/middleware"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
	"zjpanel/backend/internal/ws"
)

func newAuthFixture(t *testing.T) *Server {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.User{}, &model.AuditLog{}, &model.Setting{}); err != nil {
		t.Fatal(err)
	}
	auth := middleware.NewAuth(func(id uint) (string, bool) {
		var u model.User
		err := db.First(&u, id).Error
		return pkg.PwFingerprint(u.Password), err == nil
	})
	t.Cleanup(func() { auth.RevokeAllForUser(1) })
	cfg := &pkg.Config{DataDir: t.TempDir()}
	return NewServer(cfg, db, auth, ws.NewHub(), pkg.NewSecretBox(make([]byte, 32)))
}

func serveAuth(t *testing.T, s *Server, path string, data any, cookie *http.Cookie, want int) *httptest.ResponseRecorder {
	t.Helper()
	method := http.MethodPost
	if data == nil {
		method = http.MethodGet
	}
	body, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(method, "/api/auth/"+path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	s.Engine().ServeHTTP(w, req)
	if w.Code != want {
		t.Fatalf("%s returned %d, expected %d", path, w.Code, want)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("authentication response must not be cached")
	}
	return w
}

func seedTestAdmin(t *testing.T, s *Server) map[string]string {
	t.Helper()
	password := pkg.RandomHex(12)
	hash, err := pkg.BcryptHash(password)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.db.Create(&model.User{Username: "operator", Password: hash}).Error; err != nil {
		t.Fatal(err)
	}
	return map[string]string{"username": "operator", "password": password}
}

func TestChangePasswordRevokesSessionsAndSocket(t *testing.T) {
	s := newAuthFixture(t)
	s.registerWSRoutes()
	admin := seedTestAdmin(t, s)
	first := serveAuth(t, s, "login", admin, nil, 200).Result().Cookies()[0]
	second := serveAuth(t, s, "login", admin, nil, 200).Result().Cookies()[0]
	server := httptest.NewServer(s.Engine())
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/api/ws?topic=fixture", &websocket.DialOptions{
		HTTPHeader: http.Header{"Cookie": {second.Name + "=" + second.Value}},
	})
	if err != nil {
		t.Fatal("failed to establish session socket")
	}
	defer conn.CloseNow()
	if err := conn.Write(ctx, websocket.MessageText, []byte("ready")); err != nil {
		t.Fatal(err)
	}
	change := map[string]string{"old": admin["password"], "new": strings.Repeat("字", 25)}
	serveAuth(t, s, "change-password", change, first, 400)
	change["new"] = pkg.RandomHex(12)
	current := serveAuth(t, s, "change-password", change, first, 200).Result().Cookies()[0]
	if _, _, err := conn.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatal("old websocket did not close on password change")
	}
	for _, ck := range []*http.Cookie{first, second, current} {
		r := serveAuth(t, s, "status", nil, ck, 200)
		var status struct{ LoggedIn bool }
		if err := json.Unmarshal(r.Body.Bytes(), &status); err != nil || status.LoggedIn != (ck == current) {
			t.Fatal("incorrect session after password change")
		}
	}
	serveAuth(t, s, "logout", map[string]string{}, current, 200)
	serveAuth(t, s, "change-password", change, current, 401)
}

func TestLogoutClosesLogStream(t *testing.T) {
	s := newAuthFixture(t)
	// 使用手动位置，避免日志服务预热时发起在线查询。
	geo := filepath.Join(s.cfg.DataDir, "geoip")
	if err := os.MkdirAll(geo, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(geo, "serverloc.json"), []byte(`{"manual":{"source":"manual"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s.Logmap = logmap.New(s.cfg)
	defer s.Logmap.Close()
	s.registerLogmapRoutes()
	ck := serveAuth(t, s, "login", seedTestAdmin(t, s), nil, 200).Result().Cookies()[0]
	server := httptest.NewServer(s.Engine())
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/logmap/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(ck)
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatal("expected an active log stream")
	}
	serveAuth(t, s, "logout", map[string]string{}, ck, 200)
	if n, err := io.Copy(io.Discard, resp.Body); err != nil || n == 0 || ctx.Err() != nil {
		t.Fatal("log stream should end after its initial summary when the user signs out")
	}
}

func TestDirectSetupCreatesOnlyOneAdmin(t *testing.T) {
	s := newAuthFixture(t)
	input := map[string]string{"username": "operator", "password": strings.Repeat("字", 25)}
	serveAuth(t, s, "init", input, nil, 400)
	input["password"] = pkg.RandomHex(12)
	ck := serveAuth(t, s, "init", input, nil, 200).Result().Cookies()[0]
	input["username"] = "other"
	serveAuth(t, s, "init", input, nil, 400)
	var users []model.User
	if err := s.db.Find(&users).Error; err != nil || len(users) != 1 || users[0].Username != "operator" || !pkg.BcryptVerify(users[0].Password, input["password"]) {
		t.Fatal("setup should create only the first valid administrator")
	}
	serveAuth(t, s, "change-username", input, ck, 200)
	status := serveAuth(t, s, "status", nil, ck, 200)
	var state struct {
		Username              string
		Initialized, LoggedIn bool
	}
	if err := json.Unmarshal(status.Body.Bytes(), &state); err != nil || !state.Initialized || !state.LoggedIn || state.Username != "other" {
		t.Fatal("expected a signed-in administrator with an updated username")
	}
}

func TestAuthStatusDoesNotOfferSetupOnDatabaseError(t *testing.T) {
	s := newAuthFixture(t)
	if err := s.db.Migrator().DropTable(&model.User{}); err != nil {
		t.Fatal(err)
	}
	serveAuth(t, s, "status", nil, nil, 503)
	serveAuth(t, s, "init", map[string]string{}, nil, 503)
	serveAuth(t, s, "login", map[string]string{"username": "operator"}, nil, 503)
	if len(s.logins.records) != 0 {
		t.Fatal("a database outage is not a failed password check")
	}
}

func TestLoginAuditAndLimit(t *testing.T) {
	s := newAuthFixture(t)
	name := "unverified-fixture"
	data := map[string]string{"username": name, "password": pkg.RandomHex(12)}
	for range loginFailMax {
		serveAuth(t, s, "login", data, nil, 401)
	}
	serveAuth(t, s, "login", data, nil, 429)
	var logs []model.AuditLog
	if err := s.db.Find(&logs).Error; err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, l := range logs {
		if l.Detail != "" || l.IP == "" {
			t.Fatal("failed login audit must record source but not supplied credentials")
		}
		counts[l.Action]++
	}
	if counts["auth.login-failed"] != loginFailMax || counts["auth.login-limited"] != 1 {
		t.Fatal("expected bounded failure and rate limit audit events")
	}
}

func TestPendingVerificationsConsumeSlots(t *testing.T) {
	var limiter verificationLimiter
	key := "fixture:" + t.Name()
	var pending []func(verificationResult) bool
	for range loginFailMax {
		finish := limiter.reserve(key)
		if finish == nil {
			t.Fatal("limit reached early")
		}
		pending = append(pending, finish)
	}
	if limiter.reserve(key) != nil {
		t.Fatal("in-flight checks were not counted")
	}
	for _, finish := range pending {
		finish(verificationPassed)
	}
	if len(limiter.records) != 0 {
		t.Fatal("success leaked rate-limit slots")
	}
	limiter.reserve(key)(verificationFailed)
	limiter.reserve(key)(verificationUnavailable)
	if v := limiter.records[key]; v == nil || v.count != 1 || v.pending != 0 {
		t.Fatal("service failure must release its reservation and preserve previous failures")
	}
}

func TestBackupCryptRouteRejectsUnknownPolicy(t *testing.T) {
	s := newAuthFixture(t)
	s.Backup = backup.New(s.cfg, s.db, s.box, nil, nil)
	s.registerBackupRoutes()
	admin := seedTestAdmin(t, s)
	ck := serveAuth(t, s, "login", admin, nil, 200).Result().Cookies()[0]
	if err := s.db.Save(&model.Setting{Key: "backup.crypt", Value: "{"}).Error; err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, body string
		want         int
	}{
		{"GET", "", 500}, {"PUT", `{}`, 400}, {"PUT", `{"enabled":false}`, 500},
		{"PUT", `{"enabled":true,"password":"fixture-only"}`, 200}, {"GET", "", 200},
	} {
		req := httptest.NewRequest(tc.method, "/api/backup/crypt", strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(ck)
		w := httptest.NewRecorder()
		s.Engine().ServeHTTP(w, req)
		if w.Code != tc.want || strings.Contains(w.Body.String(), "fixture-only") {
			t.Fatalf("%s unexpected status %d or password in response", tc.method, w.Code)
		}
		if tc.method == "GET" && w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("encryption policy must not be cached")
		}
	}
	if err := s.db.Migrator().DropTable(&model.Setting{}); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/backup/crypt", nil)
	req.AddCookie(ck)
	w := httptest.NewRecorder()
	s.Engine().ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"code":"backup.crypt_unavailable"`) {
		t.Fatal("unavailable settings store should invite retry, not password replacement")
	}
}
