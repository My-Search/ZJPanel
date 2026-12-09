package security

import (
	"strings"
	"testing"
	"time"

	"zjpanel/backend/internal/i18n"
)

// 站点失血事件必须落到具体域名，不能只报「全站」；取 5xx 次数最多的站点。
func TestBleedingEventNamesWorstSite(t *testing.T) {
	// 事件详情按最近浏览器语言生成；本用例断言中文文案中的站点计数。
	i18n.SetLastSeen(i18n.ZH)
	t.Cleanup(func() { i18n.SetLastSeen(i18n.EN) })
	s := &Service{lastEmit: map[string]time.Time{}}
	w := &win{
		total: 100,
		s5:    20,
		sites: map[string]*siteTick{
			"a.example.com": {total: 40, e5: 18},
			"b.example.com": {total: 60, e5: 2},
		},
		paths: map[string]int64{"/": 30},
	}

	s.detect(w, L4Stat{}, time.Now())

	if len(s.events) != 1 {
		t.Fatalf("events = %d, want 1", len(s.events))
	}
	e := s.events[0]
	if e.Kind != "站点失血" {
		t.Fatalf("kind = %q", e.Kind)
	}
	if e.Site != "a.example.com" {
		t.Fatalf("site = %q, want a.example.com", e.Site)
	}
	if !strings.Contains(e.Detail, "该站 18 次（45.0%）") {
		t.Fatalf("detail = %q", e.Detail)
	}
	// 5xx 也可能来自业务错误或后端故障，文案只陈述事实并给排查方向，不下「被打挂」结论。
	if strings.Contains(e.Detail, "打挂") || !strings.Contains(e.Detail, "请排查业务错误") {
		t.Fatalf("detail = %q, want neutral wording", e.Detail)
	}
}
