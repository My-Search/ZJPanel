package extmcp

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
)

// SSE 的 POST 地址来自首次响应。只检查配置时的 URL 不足以覆盖客户端随后发出的请求。
func TestScopedClientChecksEveryDestination(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/blocked", http.StatusFound)
		}
	}))
	defer server.Close()
	denied := errors.New("scope")
	client, err := newHTTPClient(Server{AllowPrivate: true, CheckURL: func(u *url.URL) error {
		if u.Path != "/redirect" {
			return denied
		}
		return nil
	}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	if _, err = client.Get(server.URL + "/redirect"); !errors.Is(err, denied) {
		t.Fatal("redirect was not checked", err)
	}
	if _, err = client.Post(server.URL+"/messages", "application/json", nil); !errors.Is(err, denied) {
		t.Fatal("message endpoint was not checked", err)
	}
	if calls.Load() != 1 {
		t.Fatal("out-of-scope request reached the destination")
	}
}
