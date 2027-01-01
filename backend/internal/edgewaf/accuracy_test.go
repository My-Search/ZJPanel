package edgewaf

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"strings"
	"testing"
	"time"

	"zjpanel/backend/internal/pkg"
	"zjpanel/backend/internal/wafdetect"
)

func TestBindOnlyPublishedExceptions(t *testing.T) {
	m, err := New(&pkg.Config{DataDir: t.TempDir()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	x := Exception{Site: "a.example.org", Path: "/products", Method: "GET", Rule: RuleSQLi, Arg: "text", Location: "query"}
	c := policy()
	c.Exceptions = []Exception{x}
	data, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	live := Revision{Data: data, Published: true}
	if err := m.db.Create(&live).Error; err != nil {
		t.Fatal(err)
	}
	if err := m.db.Create(&Revision{Data: []byte(`{"exceptions":[]}`)}).Error; err != nil {
		t.Fatal(err)
	}
	calls := 0
	if err := m.BindExceptions(func(id uint, set wafdetect.Exceptions) {
		calls++
		if _, ok := set[x]; !ok || id != live.ID || len(set) != 1 {
			t.Fatal("只能装载已发布版本的例外")
		}
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Publish(live.ID, Defaults()); !errors.Is(err, ErrOffline) {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatal("发布失败不能替换已生效的例外")
	}
}

func TestBusinessTraffic(t *testing.T) {
	e, err := Compile(t.TempDir(), policy())
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	for _, value := range []string{
		"How to sleep (better)", "time.sleep(1)", "CONCAT(A1,B1)", "Java ProcessBuilder", "0xFF336699",
		"Order status; ID: 42", "订单咨询\nID: 12345", "name|id", "name|cat", "C++ benchmark results",
		"国内航班; select the date", "a and 2=2", "Please review the code: assert(true)",
	} {
		for _, method := range []string{"GET", "POST"} {
			q := sample()
			q.Method = method
			data := url.Values{"ticket[message]": {value}}.Encode()
			if method == "GET" {
				q.URI += "?" + data
			} else {
				q.Headers.Set("Content-Type", "application/x-www-form-urlencoded")
				q.Body = []byte(data)
			}
			if d := e.Evaluate(q, time.Now()); d.Code != 0 {
				t.Errorf("%s %q: %+v", method, value, d)
			}
		}
	}
	for _, uri := range []string{"/docs/.../index.html", "/index.php?cmd=list", "/wp-admin/admin-ajax.php", "/assets/vendor/scripts.js"} {
		q := sample()
		q.URI = uri
		q.Path, _, _ = strings.Cut(uri, "?")
		if d := e.Evaluate(q, time.Now()); d.Code != 0 {
			t.Errorf("%s: %+v", uri, d)
		}
	}
}

func TestBracketExceptionAndMixedEvidence(t *testing.T) {
	c := policy()
	c.Exceptions = []Exception{{Site: "a.example.org", Method: "POST", Path: "/products", Rule: RuleSQLi, Arg: "ticket[message]", Location: "form"}}
	e, err := Compile(t.TempDir(), c)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	q := sample()
	q.Method = "POST"
	q.Headers.Set("Content-Type", "application/x-www-form-urlencoded")
	q.Body = []byte("ticket%5Bmessage%5D=1%27+OR+%271%27%3D%271")
	if d := e.Evaluate(q, time.Now()); d.Code != 0 || d.Event.Outcome != "allow" {
		t.Fatal(d)
	}
	q.URI += "?q=sleep%281%29"
	if d := e.Evaluate(q, time.Now()); d.Code != 0 || d.Event.Outcome != "observe" {
		t.Fatal(d)
	}
	q.Body = append(q.Body, []byte("&other=1%27+OR+%271%27%3D%271")...)
	if d := e.Evaluate(q, time.Now()); d.Code != 403 || d.Event.Param != "other" {
		t.Fatal(d)
	}
	q.Body = []byte(strings.Repeat("a", 81) + "=1%27+OR+%271%27%3D%271")
	if d := e.Evaluate(q, time.Now()); d.Code != 403 || d.Event.Param != "" {
		t.Fatal("超长参数名仍应检测，但不能写入事件或生成例外")
	}
}

func TestCompressedBodiesKeepPolicy(t *testing.T) {
	c := policy()
	p := c.Profiles["live"]
	p.BodyKB = 1
	c.Profiles["live"] = p
	e, err := Compile(t.TempDir(), c)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	for _, v := range []struct {
		media, body string
		code        int
	}{
		{"application/json", `{"message":"订单咨询"}`, 0},
		{"application/problem+json", `{"message":`, 403},
		{"application/json", `"` + strings.Repeat("a", 1024) + `"`, 413},
		{"application/x-www-form-urlencoded", "text=1%27+OR+%271%27%3D%271", 403},
	} {
		q := sample()
		q.Method = "POST"
		q.Headers.Set("Content-Type", v.media)
		for _, encoding := range []string{"gzip", "deflate"} {
			q.Headers.Set("Content-Encoding", encoding)
			var b bytes.Buffer
			var w io.WriteCloser
			if encoding == "gzip" {
				w = gzip.NewWriter(&b)
			} else {
				w = zlib.NewWriter(&b)
			}
			if _, err := io.WriteString(w, v.body); err != nil {
				t.Fatal(err)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			q.Body = b.Bytes()
			if d := e.Evaluate(q, time.Now()); d.Code != v.code {
				t.Errorf("%s %s want %d: %+v", encoding, v.media, v.code, d)
			}
			if v.code == 0 {
				q.Body = q.Body[:len(q.Body)-1]
				if d := e.Evaluate(q, time.Now()); d.Code != 403 || d.Event.Reason != "parse" {
					t.Errorf("截断的 %s 流没有报解析错误: %+v", encoding, d)
				}
			}
		}
	}
}
