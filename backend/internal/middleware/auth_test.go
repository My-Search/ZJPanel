package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"zjpanel/backend/internal/pkg"
)

func authContext(ck *http.Cookie) (*gin.Context, *httptest.ResponseRecorder) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "https://panel.example/", nil)
	if ck != nil {
		c.Request.AddCookie(ck)
	}
	return c, w
}

func TestSessionRotationExpiryAndLogout(t *testing.T) {
	a := NewAuth(func(uint) (string, bool) { return pkg.PwFingerprint("fixture"), true })
	c, w := authContext(nil)
	a.Login(c, 1, "operator", "fixture")
	first := w.Result().Cookies()[0]
	if !first.HttpOnly || !first.Secure || first.SameSite != http.SameSiteLaxMode || first.MaxAge != 86400 {
		t.Fatal("invalid secure cookie attributes")
	}
	c, w = authContext(first)
	original := a.Current(c)
	if original == nil || !a.Current(c).Expires.Equal(original.Expires) {
		t.Fatal("requests must not extend the absolute lifetime")
	}
	a.UpdateUsername(1, "renamed")
	if original.Username != "operator" || a.Current(c).Username != "renamed" {
		t.Fatal("session snapshot changed after it was returned")
	}
	a.Login(c, 1, "renamed", "fixture")
	if a.Current(c) != nil || original.lifetime.Err() == nil {
		t.Fatal("rotation left the original session active")
	}
	second := w.Result().Cookies()[0]
	c, w = authContext(second)
	if a.Current(c) == nil {
		t.Fatal("missing new session")
	}
	a.Logout(c)
	if a.Current(c) != nil || w.Result().Cookies()[0].MaxAge >= 0 {
		t.Fatal("logout failed")
	}
	c, w = authContext(nil)
	a.Login(c, 1, "renamed", "fixture")
	third := w.Result().Cookies()[0]
	c, _ = authContext(third)
	a.sessions[third.Value].Expires = time.Now().Add(-time.Second)
	if a.Current(c) != nil {
		t.Fatal("accepted an expired session")
	}
}

func TestConcurrentRevokeDuringFingerprintCheck(t *testing.T) {
	started, resume := make(chan struct{}), make(chan struct{})
	a := NewAuth(func(uint) (string, bool) {
		close(started)
		<-resume
		return pkg.PwFingerprint("fixture"), true
	})
	c, w := authContext(nil)
	a.Login(c, 7, "operator", "fixture")
	request, _ := authContext(w.Result().Cookies()[0])
	result := make(chan *session, 1)
	go func() { result <- a.Current(request) }()
	<-started
	a.RevokeAllForUser(7)
	close(resume)
	if <-result != nil {
		t.Fatal("revoked session returned by in-flight verification")
	}
}
