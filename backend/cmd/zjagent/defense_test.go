package main

import (
	"encoding/json"
	"runtime"
	"strings"
	"testing"
)

func TestBanRejectsInvalidIP(t *testing.T) {
	for _, ip := range []string{"", "not-an-ip", "127.0.0.1; rm -rf /", "999.1.1.1"} {
		if ok, _ := banIP(map[string]any{"ip": ip}); ok {
			t.Fatalf("非法地址 %q 不应通过", ip)
		}
	}
}

func TestWebshellPatterns(t *testing.T) {
	samples := []string{
		`<?php eval($_POST['cmd']); ?>`,
		`<?php system($_GET['c']); ?>`,
		`<?php $x = base64_decode($_REQUEST['x']); ?>`,
	}
	for _, s := range samples {
		matched := false
		for _, p := range webPatterns {
			if p.re.MatchString(s) && p.risk == "critical" {
				matched = true
				break
			}
		}
		if !matched {
			t.Fatalf("未命中样本: %s", s)
		}
	}
	safe := `<?php echo "hello"; $name = $_POST['name']; ?>`
	for _, p := range webPatterns {
		if p.re.MatchString(safe) && p.risk == "critical" {
			t.Fatalf("安全样本被误报: %s (%s)", p.label, safe)
		}
	}
}

func TestIsLoopbackAddr(t *testing.T) {
	cases := map[string]bool{
		"127.0.0.1": true, "0.0.0.0": false, "192.168.1.5": false,
		"203.0.113.9": false, "v6:00000001": true, "v6:abcdef01": false,
	}
	for addr, want := range cases {
		if got := isLoopbackAddr(addr); got != want {
			t.Fatalf("%s: 期望 %v，实际 %v", addr, want, got)
		}
	}
}

func TestExecDispatchDefense(t *testing.T) {
	c := &client{}
	if runtime.GOOS != "linux" {
		// 非 Linux 平台显式返回 unsupported，而不是执行 Linux 专用命令。
		for _, kind := range []string{"webshell_audit", "firewall_status", "exposure_audit"} {
			if ok, out := c.exec(kind, nil); ok || !strings.Contains(out, "unsupported:") {
				t.Fatalf("%s 在 %s 上应返回 unsupported，实际 ok=%v out=%s", kind, runtime.GOOS, ok, out)
			}
		}
		return
	}
	for _, kind := range []string{"webshell_audit", "firewall_status", "exposure_audit"} {
		ok, out := c.exec(kind, nil)
		if !ok {
			t.Fatalf("%s 应成功，返回: %s", kind, out)
		}
		if !strings.Contains(out, "findings") && !strings.Contains(out, "backend") {
			t.Fatalf("%s 返回结构异常: %s", kind, out)
		}
	}
	if ok, _ := c.exec("ban_ip", map[string]any{"ip": "not-an-ip"}); ok {
		t.Fatal("非法 IP 不应封禁成功")
	}
}

func TestAuditPayloadShape(t *testing.T) {
	ok, out := auditPayload([]finding{{Key: "k", Value: "v", Risk: "ok"}})
	if !ok {
		t.Fatal("auditPayload 应返回成功")
	}
	var payload struct {
		Findings []finding `json:"findings"`
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Findings) != 1 || payload.Findings[0].Key != "k" {
		t.Fatalf("findings 结构异常: %s", out)
	}
	if !strings.Contains(out, "checkedAt") {
		t.Fatalf("缺少 checkedAt: %s", out)
	}
}
