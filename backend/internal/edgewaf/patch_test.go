package edgewaf

import (
	"testing"
)

func patchBaseConfig() Config {
	c := Defaults()
	c.Default = "standard"
	c.Sites = map[string]string{}
	c.Routes = []Route{}
	return c
}

func TestSiteCustomIsolationAndInherit(t *testing.T) {
	c := patchBaseConfig()
	pname, err := EnsureSiteCustomProfile(&c, "API.Example.com")
	if err != nil {
		t.Fatal(err)
	}
	if pname == "standard" || pname == c.Default {
		t.Fatalf("单独配置不应复用全局模板: %s", pname)
	}
	pname2, err := EnsureSiteCustomProfile(&c, "api.example.com")
	if err != nil || pname2 != pname {
		t.Fatalf("重复开启单独配置应幂等复用同一隔离 profile: %q vs %q err=%v", pname, pname2, err)
	}
	if _, err := PatchProfile(&c, ProfileTarget{Site: "api.example.com"}, map[string]any{"mode": "block", "bodyLimitMode": "block"}); err != nil {
		t.Fatal(err)
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("合法补丁应通过校验: %v", err)
	}
	if c.Profiles[pname].Mode != "block" {
		t.Fatal("站点 mode 未更新")
	}
	if c.Profiles["standard"].BodyLimitMode != "off" {
		t.Fatal("修改网站策略不得影响全局正文超限默认值")
	}
	c.Profiles["shared"] = cloneProfile(c.Profiles["standard"])
	c.Sites["b.example.com"] = "shared"
	c.Sites["api.example.com"] = "shared"
	pname3, err := EnsureSiteCustomProfile(&c, "api.example.com")
	if err != nil || pname3 == "shared" {
		t.Fatalf("共享命名模板必须先拆分再编辑: got %q err=%v", pname3, err)
	}
	if _, err := PatchProfile(&c, ProfileTarget{Site: "api.example.com"}, map[string]any{"timeoutMode": "block"}); err != nil {
		t.Fatal(err)
	}
	if c.Profiles[pname3].FailOpen {
		t.Fatal("timeoutMode=block 时 FailOpen 必须为 false")
	}
	if c.Profiles["shared"].TimeoutMode == "block" {
		t.Fatal("共享命名模板不应被连带修改")
	}
	if err := SetSiteInherit(&c, "api.example.com"); err != nil {
		t.Fatal(err)
	}
	if _, exists := c.Sites["api.example.com"]; exists {
		t.Fatal("恢复继承后 sites 不应再有该域名")
	}
	if _, exists := c.Profiles[pname3]; exists {
		t.Fatal("无人引用的 site_ 独立 profile 应在恢复继承后清理")
	}
	if _, exists := c.Profiles["shared"]; !exists {
		t.Fatal("b.example.com 仍在引用的命名 profile 不应被清理")
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestPatchProfileValidationAndRuleModes(t *testing.T) {
	c := patchBaseConfig()
	if _, err := PatchProfile(&c, ProfileTarget{}, map[string]any{"unknownField": 1}); err == nil {
		t.Fatal("未知字段必须被拒绝")
	}
	if _, err := PatchProfile(&c, ProfileTarget{}, map[string]any{"timeoutMode": "block"}); err != nil {
		t.Fatal(err)
	}
	if c.Profiles["standard"].FailOpen || c.Profiles["standard"].TimeoutMode != "block" {
		t.Fatal("全局默认 patch timeoutMode 未生效")
	}
	if _, err := PatchProfile(&c, ProfileTarget{}, map[string]any{"ruleModes": map[string]any{"910200": "observe"}}); err != nil {
		t.Fatal(err)
	}
	p := c.Profiles["standard"]
	if p.RuleModes[910200] != "observe" || p.RuleModes[910110] != "block" {
		t.Fatalf("ruleModes 必须增量合并: %+v", p.RuleModes)
	}
	if _, err := SetRuleModes(&c, ProfileTarget{Site: "sub.example.org"}, map[int]string{999999: "block"}); err == nil {
		t.Fatal("未知规则编号必须被拒绝")
	}
	if _, err := SetRuleModes(&c, ProfileTarget{Site: "sub.example.org"}, map[int]string{910260: "block"}); err != nil {
		t.Fatal(err)
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if _, err := PatchProfile(&c, ProfileTarget{}, map[string]any{"riskThreshold": 8}); err != nil {
		t.Fatal(err)
	}
	if c.Profiles["standard"].RiskAction != "log" {
		t.Fatal("设置风险阈值后未自动补齐默认动作 log")
	}
}

func TestProfileLifecycleAndAccessObjects(t *testing.T) {
	c := patchBaseConfig()
	if err := CreateProfile(&c, "strict", "standard", false); err != nil {
		t.Fatal(err)
	}
	if err := CreateProfile(&c, "strict", "standard", false); err == nil {
		t.Fatal("重名模板应拒绝")
	}
	c.Routes = append(c.Routes, Route{Site: "a.com", Prefix: "/admin", Method: "POST", Profile: "strict"})
	if err := DeleteProfile(&c, "strict"); err == nil {
		t.Fatal("仍被路径引用的模板不应允许删除")
	}
	if err := UpsertRoute(&c, Route{Site: "A.COM", Prefix: "/admin", Method: "PUT", Profile: "standard"}); err != nil {
		t.Fatal(err)
	}
	if len(c.Routes) != 2 {
		t.Fatalf("不同 method 的路径策略应各自保留: %d", len(c.Routes))
	}
	if err := UpsertRoute(&c, Route{Site: "a.com", Prefix: "/admin", Method: "POST", Profile: "strict"}); err != nil {
		t.Fatal(err)
	}
	if len(c.Routes) != 2 {
		t.Fatal("相同 site+method+prefix 路径策略应覆盖更新而不是新增")
	}
	if name, _ := c.ResolveRequest("a.com", "/admin/users", "POST"); name != "strict" {
		t.Fatalf("POST 路径应命中 strict，实际 %s", name)
	}
	if removed := DeleteRoute(&c, "a.com", "/admin", "POST"); removed != 1 {
		t.Fatalf("应删除 1 条路径，实际 %d", removed)
	}
	if err := DeleteProfile(&c, "strict"); err != nil {
		t.Fatal(err)
	}
	if err := SetDefaultProfile(&c, "strict"); err == nil {
		t.Fatal("设为全局默认时模板必须存在")
	}

	ex := Exception{Site: "A.COM", Method: "post", Path: "/login", Rule: 910200, Arg: "sql", Location: "body"}
	ex.Location = "form"
	if err := UpsertException(&c, ex); err != nil {
		t.Fatal(err)
	}
	_ = UpsertException(&c, ex)
	if len(c.Exceptions) != 1 || c.Exceptions[0].Site != "a.com" || c.Exceptions[0].Method != "POST" {
		t.Fatalf("例外去重/规范化失败: %+v", c.Exceptions)
	}
	if removed := DeleteExceptions(&c, Exception{Site: "a.com", Rule: 910200}); len(removed) != 1 || len(c.Exceptions) != 0 {
		t.Fatal("按站点+规则删除例外失败")
	}

	r := Rule{Name: "block-bot", IPGroup: "office", Action: "deny"}
	idx, err := UpsertAccessRule(&c, r, -1)
	if err != nil || idx != 0 {
		t.Fatalf("添加规则失败: idx=%d err=%v", idx, err)
	}
	if err := c.Validate(); err == nil {
		t.Fatal("IPGroup 不存在时配置校验必须失败")
	}
	if err := SetIPGroup(&c, "office", []string{"10.0.0.0/8", "10.0.0.0/8"}, false); err != nil {
		t.Fatal(err)
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("补齐 IP 组后应通过校验: %v", err)
	}
	r.Action = ""
	if _, err := UpsertAccessRule(&c, r, -1); err != nil {
		t.Fatal(err)
	}
	if len(c.Rules) != 1 || c.Rules[0].Action != "log" {
		t.Fatalf("同名 upsert 应更新原规则且默认 action=log: %+v", c.Rules)
	}
	if err := SetIPGroup(&c, "office", nil, true); err != nil {
		t.Fatal(err)
	}
	if err := c.Validate(); err == nil {
		t.Fatal("删除仍被规则引用的 IP 组后校验必须失败")
	}
	if removed, err := DeleteAccessRules(&c, 0, ""); err != nil || len(removed) != 1 {
		t.Fatalf("删除规则失败: %v", err)
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
}
