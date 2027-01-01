package edgewaf

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

func challengeNonce(token string) string {
	for nonce := uint64(0); nonce < 1<<24; nonce++ {
		value := token + ":" + strconv.FormatUint(nonce, 10)
		if fnv1a32(value)&(1<<challengeBits-1) == 0 {
			return value
		}
	}
	return ""
}

func TestRateLimitVerificationPending(t *testing.T) {
	for _, action := range []string{"challenge", "captcha"} {
		t.Run(action, func(t *testing.T) {
			c := policy()
			p := c.Profiles["live"]
			p.Rate, p.Burst, p.OnLimit = 1, 0, action
			c.Profiles["live"] = p
			c.Routes = []Route{{"a.example.org", "/other", "", "standard"}}
			e := checkedEngine(t, c)
			now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
			if d := e.Evaluate(sample(), now); d.Code != 0 {
				t.Fatalf("first request: %+v", d)
			}
			// 非 HTML 的 API/POST 请求超限同样进入验证页流程。
			api := sample()
			api.Method, api.Path, api.URI = http.MethodPost, "/api/sync", "/api/sync"
			api.Headers.Set("Accept", "application/json")
			api.Headers.Set("Content-Type", "application/json")
			api.Body = []byte(`{"ok":true}`)
			d := e.Evaluate(api, now)
			if d.Code != 403 || d.Mitigation != action || d.Event.Reason != "rate" || d.Event.Status != 403 {
				t.Fatalf("over-limit response: %+v", d)
			}
			if action == "challenge" {
				if d.Proof == "" {
					t.Fatal("challenge proof missing")
				}
			} else {
				id, image, ok := strings.Cut(d.Captcha, ":")
				if !ok || id == "" || len(image) < 100 {
					t.Fatal("captcha image missing")
				}
			}
			// 待验证状态绑定 UA、来源 IP 与策略，不扩散到其他客户端或其他路径策略。
			other := sample()
			other.Headers.Set("User-Agent", "OtherBrowser/1.0")
			if d := e.Evaluate(other, now.Add(2*time.Second)); d.Code != 0 {
				t.Fatalf("pending state crossed UA: %+v", d)
			}
			otherProfile := sample()
			otherProfile.Path, otherProfile.URI = "/other", "/other"
			if d := e.Evaluate(otherProfile, now.Add(4*time.Second)); d.Code != 0 {
				t.Fatalf("pending state crossed profile: %+v", d)
			}
			// 验证通过前，即使速率桶恢复，同客户端仍持续要求验证。
			later := now.Add(6 * time.Second)
			d2 := e.Evaluate(sample(), later)
			if d2.Code != 403 || d2.Mitigation != action || d2.Event.Reason != "rate" {
				t.Fatalf("pending state lost: %+v", d2)
			}
			// 验证成功后清除待验证状态并签发可用于 Cookie 的证明。
			var proof string
			if action == "challenge" {
				valid := challengeNonce(d.Proof)
				if valid == "" {
					t.Fatal("no valid nonce")
				}
				proof = e.solveChallenge(sample(), later, valid)
			} else {
				id, _, _ := strings.Cut(d.Captcha, ":")
				solve := sample()
				solve.Headers.Set("X-Zjp-Captcha", id+":"+e.captchas.pending[id].answer)
				proof = e.solve(solve, later)
			}
			if proof == "" {
				t.Fatal("valid verification rejected")
			}
			solved := sample()
			if action == "challenge" {
				solved.Headers.Set("Cookie", "zjp_verified="+proof)
			} else {
				solved.Headers.Set("Cookie", "zjp_captcha="+proof)
			}
			if d := e.Evaluate(solved, later); d.Code != 0 {
				t.Fatalf("verified request blocked: %+v", d)
			}
			// 待验证状态已清除：令牌桶恢复后，不带 Cookie 也不会继续卡在验证页。
			if d := e.Evaluate(sample(), later.Add(2*time.Second)); d.Code != 0 {
				t.Fatalf("pending state not cleared: %+v", d)
			}
		})
	}
}

func TestVerificationPendingTTL(t *testing.T) {
	c := policy()
	p := c.Profiles["live"]
	p.Rate, p.Burst, p.OnLimit = 1, 0, "challenge"
	c.Profiles["live"] = p
	e := checkedEngine(t, c)
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	if d := e.Evaluate(sample(), now); d.Code != 0 {
		t.Fatal(d)
	}
	if d := e.Evaluate(sample(), now); d.Code != 403 || d.Mitigation != "challenge" {
		t.Fatalf("expected pending challenge: %+v", d)
	}
	if d := e.Evaluate(sample(), now.Add(verificationTTL+time.Second)); d.Code != 0 {
		t.Fatalf("pending state did not expire: %+v", d)
	}
}

func TestVerificationAppliesToCustomRuleRequests(t *testing.T) {
	c := policy()
	c.Rules = []Rule{{Name: "verify", Action: "captcha", Prefix: "/api"}}
	e := checkedEngine(t, c)
	q := sample()
	q.Method, q.Path, q.URI = http.MethodPost, "/api/upload", "/api/upload"
	q.Headers.Set("Accept", "*/*")
	d := e.Evaluate(q, time.Now())
	if d.Code != 403 || d.Mitigation != "captcha" || d.Event.Reason != "custom" {
		t.Fatalf("non-HTML custom rule response: %+v", d)
	}
	if id, image, ok := strings.Cut(d.Captcha, ":"); !ok || id == "" || len(image) < 100 {
		t.Fatal("non-HTML request did not receive captcha page")
	}
}
