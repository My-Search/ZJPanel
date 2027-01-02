package opsagent

import "testing"

// 目录里的 Key 必须唯一，且细分事件的 Key 不能与主题同名（否则旧配置迁移会误判）。
func TestEventCatalogKeys(t *testing.T) {
	seen := map[string]bool{}
	for _, e := range EventCatalog {
		if e.Key == "" || e.Topic == "" || e.Group == "" || e.Desc == "" {
			t.Fatalf("目录项字段缺失: %+v", e)
		}
		if seen[e.Key] {
			t.Fatalf("目录 Key 重复: %s", e.Key)
		}
		seen[e.Key] = true
		// 站点失血/地区突变虽走 security.attack 总线，但不是攻击事件，不能触发 AttackMode
		if (e.Key == "security.attack.site_bleed" || e.Key == "security.attack.region_shift") && e.Attack {
			t.Fatalf("%s 不应标记为攻击事件", e.Key)
		}
	}
	if !seen["host.security.ssh_bruteforce"] || !seen["security.attack.cc"] {
		t.Fatal("主机/Web 细分攻击事件缺失")
	}
}

// 旧版大类订阅展开为细分事件：只展开勾选的大类，删掉旧键，且幂等。
func TestExpandLegacyEventKeys(t *testing.T) {
	events := map[string]bool{
		"host.security":   true,
		"security.attack": false,
		"sitecheck.down":  true,
	}
	expandLegacyEventKeys(events)
	if _, ok := events["host.security"]; ok {
		t.Fatal("旧键 host.security 应被删除")
	}
	if _, ok := events["security.attack"]; ok {
		t.Fatal("旧键 security.attack 应被删除")
	}
	for _, key := range []string{
		"host.security.ssh_bruteforce",
		"host.security.ssh_breakin",
	} {
		if !events[key] {
			t.Fatalf("旧版勾选的大类应展开 %s", key)
		}
	}
	for _, e := range EventCatalog {
		if e.Topic == "security.attack" && events[e.Key] {
			t.Fatalf("未勾选的大类不应展开 %s", e.Key)
		}
		if e.Topic == "host.security" && !events[e.Key] {
			t.Fatalf("旧版勾选的大类应展开 %s", e.Key)
		}
	}
	if !events["sitecheck.down"] {
		t.Fatal("普通事件不应受影响")
	}

	// 幂等：再展开一次不改变结果
	expandLegacyEventKeys(events)
	if len(events) != 1+len(hostSecurityKeys()) {
		t.Fatalf("重复展开应幂等，实际 %+v", events)
	}
}

func hostSecurityKeys() []string {
	var keys []string
	for _, e := range EventCatalog {
		if e.Topic == "host.security" {
			keys = append(keys, e.Key)
		}
	}
	return keys
}

// 事件门控按主题 + kind 精确匹配：只命中已勾选的具体事件。
func TestMatchEventEntry(t *testing.T) {
	events := map[string]bool{"host.security.ssh_bruteforce": true}
	if _, ok := matchEventEntry(events, "host.security", map[string]any{"kind": "ssh_breakin"}); ok {
		t.Fatal("未勾选的 ssh_breakin 不应命中")
	}
	if e, ok := matchEventEntry(events, "host.security", map[string]any{"kind": "ssh_bruteforce"}); !ok || e.Key != "host.security.ssh_bruteforce" {
		t.Fatalf("ssh_bruteforce 应命中，实际 %+v %v", e, ok)
	}

	events = map[string]bool{"security.attack.cc": true}
	if _, ok := matchEventEntry(events, "security.attack", map[string]any{"kind": "扫描探测"}); ok {
		t.Fatal("未勾选的扫描探测不应命中")
	}
	if e, ok := matchEventEntry(events, "security.attack", map[string]any{"kind": "CC 攻击"}); !ok || e.Group != "Web 攻击" {
		t.Fatalf("CC 攻击应命中，实际 %+v %v", e, ok)
	}

	// 非细分主题（Kind 为空）不依赖载荷 kind
	events = map[string]bool{"sitecheck.down": true}
	if e, ok := matchEventEntry(events, "sitecheck.down", map[string]any{"domain": "example.com"}); !ok || e.Key != "sitecheck.down" {
		t.Fatalf("sitecheck.down 应命中，实际 %+v %v", e, ok)
	}
}
