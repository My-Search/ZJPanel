package waf

import (
	"net/url"
	"testing"
	"time"
)

func TestAmbiguousFieldsNeverAccumulateBans(t *testing.T) {
	for _, tc := range []struct{ name, key, value string }{
		{"search", "q", "/etc/hosts"},
		{"direct path", "file", "/etc/hosts"},
		{"ticket", "message", "订单咨询\r\nID - 12345"},
		{"help", "text", "官方文档中的步骤：\r\ncurl https://example.org/help"},
		{"article", "content", `<p>产品视频</p><iframe src="https://media.example.org/embed/12"></iframe>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, bans := newTestService(t)
			s.SetBanPolicyFunc(func() (bool, bool, uint64) { return true, false, 1 })
			now := time.Now().Truncate(time.Second).Add(-20 * time.Second)
			for i := range 12 {
				r := entry("192.0.2.12", "/search?"+url.Values{tc.key: {tc.value}}.Encode(), now.Add(time.Duration(i)*time.Second))
				r.Status = []int{200, 403}[i%2]
				s.handle(r)
				s.flushBans()
			}
			if len(*bans) != 0 || len(s.evidence) != 0 || s.Stat().Pending != 0 {
				t.Fatal("ambiguous evidence entered the ban pipeline")
			}
			for _, h := range s.Hits(HitFilter{}) {
				if h.Action != ActionObserve || h.Severity == SevHigh || h.Confidence == "high" || h.Outcome != "observe" {
					t.Fatal("ambiguous hit was upgraded", h)
				}
			}
		})
	}
}

func TestLogPrefersCorroboratedEvidence(t *testing.T) {
	s, bans := newTestService(t)
	s.SetBanPolicyFunc(func() (bool, bool, uint64) { return true, true, 1 })
	now := time.Now().Truncate(time.Second).Add(-20 * time.Second)
	for i, args := range []string{
		"q=/etc/hosts", "file=/etc/hosts", "q=/etc/hosts&file=../../etc/passwd",
		"file=/etc/hosts&file=../../etc/passwd", "q=../../etc/passwd&file=/etc/hosts",
	} {
		r := entry("192.0.2.12", "/search?"+args, now.Add(time.Duration(i)*time.Second))
		s.handle(r)
		s.flushBans()
		if i < 4 && len(*bans) > 0 {
			t.Fatal("request-only signal counted toward IP ban")
		}
	}
	if len(*bans) != 1 || (*bans)[0].Site != "a.example.com" || (*bans)[0].Evidence != 3 || (*bans)[0].RuleID != CatLFI {
		t.Fatal("strong evidence was hidden by a weaker match", *bans)
	}
}
