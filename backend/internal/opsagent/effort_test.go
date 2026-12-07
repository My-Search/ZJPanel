package opsagent

import (
	"encoding/json"
	"testing"

	"zjpanel/backend/internal/model"
)

// 思考强度回落：值不在可选列表时先落到更高档，没有更高再落到更低档。
func TestResolveEffortFallback(t *testing.T) {
	presets := []string{"minimal", "low", "medium", "high"}
	cases := []struct {
		name string
		list []string
		want string
		def  string
		exp  string
	}{
		{"命中列表", presets, "high", "medium", "high"},
		{"空 want 用默认", presets, "", "medium", "medium"},
		{"移除 low 后 want low 落到更高 medium", []string{"minimal", "medium", "high"}, "low", "medium", "medium"},
		{"移除 high 后 want high 落到更低 medium", []string{"minimal", "low", "medium"}, "high", "medium", "medium"},
		{"want medium 缺失且存在更高 → 取最近更高 high", []string{"low", "high"}, "medium", "low", "high"},
		{"want high 缺失且无更高 → 取最近更低 low", []string{"minimal", "low"}, "high", "low", "low"},
		{"自定义值在列表内直接用", []string{"low", "high", "xhigh"}, "xhigh", "high", "xhigh"},
		{"已移除的自定义值回落当前最高档", []string{"low", "high", "xhigh"}, "max", "high", "xhigh"},
		{"默认值被移除 → 先高后低", []string{"low", "high"}, "", "medium", "high"},
		{"none 视为最弱档", []string{"low", "high"}, "none", "low", "low"},
		{"空 want + 模型默认默认值", presets, "", EffortModelDefault, EffortModelDefault},
		{"显式模型默认不受列表影响", presets, EffortModelDefault, "high", EffortModelDefault},
	}
	for _, c := range cases {
		if got := resolveEffort(c.list, c.want, c.def); got != c.exp {
			t.Fatalf("%s: resolveEffort(%v, %q, %q) = %q, 期望 %q", c.name, c.list, c.want, c.def, got, c.exp)
		}
	}
}

func TestNormalizeEfforts(t *testing.T) {
	got, err := normalizeEfforts([]string{" low ", "LOW", "high", "", "medium"})
	if err != nil {
		t.Fatalf("归一化失败: %v", err)
	}
	if len(got) != 3 || got[0] != "low" || got[1] != "high" || got[2] != "medium" {
		t.Fatalf("去重/去空白结果异常: %v", got)
	}
	if _, err := normalizeEfforts(nil); err == nil {
		t.Fatal("空列表应报错（至少保留一档）")
	}
	if _, err := normalizeEfforts([]string{"a b"}); err == nil {
		t.Fatal("含空白的名称应报错")
	}
	if _, err := normalizeEfforts([]string{"Default"}); err == nil {
		t.Fatal("模型默认保留值应拒绝作为强度名")
	}
	many := make([]string, 21)
	for i := range many {
		many[i] = string(rune('a' + i))
	}
	if _, err := normalizeEfforts(many); err == nil {
		t.Fatal("超过 20 个应报错")
	}
}

// 首次安装/旧配置：补全七档预设，默认「模型默认（不发送）」；旧版「四档+medium」未改动时升级到新预设。
func TestLoadLLMSettingEffortDefaults(t *testing.T) {
	s := &Service{db: testDB(t)}

	// 无配置 → 七档 + 模型默认
	st := s.loadLLMSetting()
	if len(st.ReasoningEfforts) != 7 || st.DefaultReasoningEffort != EffortModelDefault {
		t.Fatalf("首次安装应七档 + 模型默认，实际 %v / %q", st.ReasoningEfforts, st.DefaultReasoningEffort)
	}
	if st.ReasoningEfforts[0] != "none" || st.ReasoningEfforts[6] != "max" {
		t.Fatalf("预设顺序异常: %v", st.ReasoningEfforts)
	}

	// 旧版默认值（四档 + medium，EffortVersion 缺省 = 旧版，用户未改）→ 升级为七档 + 模型默认
	legacy, _ := json.Marshal(llmSetting{BaseURL: "https://api.example.com", Model: "m",
		ContextTokens: 300000, ReasoningEfforts: []string{"minimal", "low", "medium", "high"}, DefaultReasoningEffort: "medium"})
	if err := s.db.Save(&model.Setting{Key: settingLLMKey, Value: string(legacy)}).Error; err != nil {
		t.Fatal(err)
	}
	st = s.loadLLMSetting()
	if len(st.ReasoningEfforts) != 7 || st.DefaultReasoningEffort != EffortModelDefault {
		t.Fatalf("旧默认配置应升级为七档 + 模型默认，实际 %v / %q", st.ReasoningEfforts, st.DefaultReasoningEffort)
	}

	// 用户改过的配置（列表被删过一档）→ 完全尊重现状，不迁移
	custom, _ := json.Marshal(llmSetting{BaseURL: "https://api.example.com", Model: "m",
		ContextTokens: 300000, EffortVersion: 2, ReasoningEfforts: []string{"low", "high"}, DefaultReasoningEffort: "low"})
	s.db.Save(&model.Setting{Key: settingLLMKey, Value: string(custom)})
	st = s.loadLLMSetting()
	if len(st.ReasoningEfforts) != 2 || st.DefaultReasoningEffort != "low" {
		t.Fatalf("用户自定义配置不应被迁移，实际 %v / %q", st.ReasoningEfforts, st.DefaultReasoningEffort)
	}
}

// 保存配置：默认值被移除时自动回落到更高档；未携带列表时不覆盖旧列表。
func TestSaveLLMReasoningEfforts(t *testing.T) {
	s := &Service{db: testDB(t)}
	if err := s.SaveLLM("https://api.example.com", "", "m", 300000,
		[]string{"minimal", "low", "medium", "high"}, "medium"); err != nil {
		t.Fatalf("保存失败: %v", err)
	}
	st := s.loadLLMSetting()
	// 显式保存过的配置不再被旧版迁移改写（EffortVersion>=2），列表与默认值原样保留。
	if len(st.ReasoningEfforts) != 4 || st.DefaultReasoningEffort != "medium" {
		t.Fatalf("保存后配置异常: %+v", st)
	}

	// 移除默认值 medium（保留 low/high）：应回落到更高的 high。
	if err := s.SaveLLM("https://api.example.com", "", "m", 0,
		[]string{"low", "high"}, ""); err != nil {
		t.Fatalf("保存失败: %v", err)
	}
	st = s.loadLLMSetting()
	if st.DefaultReasoningEffort != "high" {
		t.Fatalf("默认值被移除后应回落到更高档 high，实际 %q", st.DefaultReasoningEffort)
	}

	// nil 列表 = 请求未携带，保留旧列表。
	if err := s.SaveLLM("https://api.example.com", "", "m", 0, nil, ""); err != nil {
		t.Fatalf("保存失败: %v", err)
	}
	st = s.loadLLMSetting()
	if len(st.ReasoningEfforts) != 2 {
		t.Fatalf("未携带列表时不应覆盖: %v", st.ReasoningEfforts)
	}

	// 空切片 = 试图删空，必须拒绝。
	if err := s.SaveLLM("https://api.example.com", "", "m", 0, []string{}, ""); err == nil {
		t.Fatal("空列表应报错")
	}
}

// 会话级思考强度：创建默认取配置默认值；指定值缺失时回落；运行中不可切换。
func TestSessionReasoningEffort(t *testing.T) {
	s := &Service{db: testDB(t)}
	if err := s.SaveLLM("https://api.example.com", "", "m", 0,
		[]string{"low", "medium", "high"}, "medium"); err != nil {
		t.Fatal(err)
	}

	// 未指定 → 配置默认
	sess, err := s.CreateSession("默认强度", "manual", nil, "user", "hi", ModeObserve)
	if err != nil {
		t.Fatal(err)
	}
	if sess.ReasoningEffort != "medium" {
		t.Fatalf("新会话应默认 medium，实际 %q", sess.ReasoningEffort)
	}

	// 指定 low → 直接用
	sess2, err := s.CreateSessionWithAttachments("指定强度", "manual", nil, "user", "hi", ModeObserve, "low", nil)
	if err != nil {
		t.Fatal(err)
	}
	if sess2.ReasoningEffort != "low" {
		t.Fatalf("应使用指定值 low，实际 %q", sess2.ReasoningEffort)
	}

	// 指定已移除的 minimal → 回落到更高 low
	sess3, err := s.CreateSessionWithAttachments("回落强度", "manual", nil, "user", "hi", ModeObserve, "minimal", nil)
	if err != nil {
		t.Fatal(err)
	}
	if sess3.ReasoningEffort != "low" {
		t.Fatalf("minimal 不在列表应回落到 low，实际 %q", sess3.ReasoningEffort)
	}

	// 空闲切换生效
	applied, err := s.SetReasoningEffort(sess.ID, "high")
	if err != nil {
		t.Fatal(err)
	}
	if applied != "high" {
		t.Fatalf("切换后应返回 high，实际 %q", applied)
	}
	var reloaded model.OpsAgentSession
	if err := s.db.First(&reloaded, sess.ID).Error; err != nil || reloaded.ReasoningEffort != "high" {
		t.Fatalf("切换未落库: %v %+v", err, reloaded.ReasoningEffort)
	}

	// 运行中拒绝切换
	s.db.Model(&model.OpsAgentSession{}).Where("id = ?", sess.ID).Update("status", "running")
	if _, err := s.SetReasoningEffort(sess.ID, "low"); err == nil {
		t.Fatal("运行中的会话应拒绝切换思考强度")
	}
}

// 配置默认 = 模型默认：新会话快照保留特殊值，请求期转成空字符串（不发送 reasoning_effort）。
func TestSessionModelDefaultEffort(t *testing.T) {
	s := &Service{db: testDB(t)}
	if err := s.SaveLLM("https://api.example.com", "", "m", 0,
		[]string{"low", "high"}, EffortModelDefault); err != nil {
		t.Fatal(err)
	}
	st := s.loadLLMSetting()
	if st.DefaultReasoningEffort != EffortModelDefault {
		t.Fatalf("默认值应为模型默认，实际 %q", st.DefaultReasoningEffort)
	}
	sess, err := s.CreateSession("模型默认", "manual", nil, "user", "hi", ModeObserve)
	if err != nil {
		t.Fatal(err)
	}
	if sess.ReasoningEffort != EffortModelDefault {
		t.Fatalf("新会话快照应为模型默认，实际 %q", sess.ReasoningEffort)
	}
	if got := effortForRequest(sess.ReasoningEffort); got != "" {
		t.Fatalf("模型默认在请求期应不发送（空串），实际 %q", got)
	}
	// 空闲切换为具体档位仍然生效
	applied, err := s.SetReasoningEffort(sess.ID, "high")
	if err != nil || applied != "high" {
		t.Fatalf("切换到 high 失败: %v %q", err, applied)
	}
}
