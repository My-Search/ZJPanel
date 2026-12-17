package opsagent

import (
	"encoding/json"
	"testing"

	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
)

func newProviderTestService(t *testing.T) *Service {
	return &Service{db: testDB(t), box: pkg.NewSecretBox([]byte("0123456789abcdef0123456789abcdef"))}
}

// 旧版单模型配置（没有 providers 列表）加载时迁移为一个当前使用的提供商；保存后落盘为新结构，不再写旧字段。
func TestLLMSettingMigratesLegacySingleProvider(t *testing.T) {
	s := newProviderTestService(t)
	legacy, _ := json.Marshal(map[string]any{
		"baseURL": "https://old.example.com", "model": "old-model", "contextTokens": 128000,
	})
	if err := s.db.Save(&model.Setting{Key: settingLLMKey, Value: string(legacy)}).Error; err != nil {
		t.Fatal(err)
	}
	st := s.loadLLMSetting()
	if len(st.Providers) != 1 || st.ActiveID != st.Providers[0].ID {
		t.Fatalf("旧配置应迁移为 1 个当前使用的提供商，实际 active=%q providers=%+v", st.ActiveID, st.Providers)
	}
	p := st.Providers[0]
	if p.BaseURL != "https://old.example.com" || p.Model != "old-model" || p.ContextTokens != 128000 || p.Name != "old-model" {
		t.Fatalf("迁移后的提供商字段异常: %+v", p)
	}
	cfg, err := s.LLMDetail()
	if err != nil || cfg.BaseURL != "https://old.example.com" || cfg.Model != "old-model" {
		t.Fatalf("迁移后 LLMDetail 应读到旧配置: %+v %v", cfg, err)
	}
	// 任意一次保存后落盘为新结构，旧顶层字段不再出现
	if err := s.SaveLLMProviders(nil, "", nil, ""); err != nil {
		t.Fatal(err)
	}
	var rec model.Setting
	if err := s.db.Where("key = ?", settingLLMKey).First(&rec).Error; err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(rec.Value), &raw); err != nil {
		t.Fatal(err)
	}
	if _, has := raw["baseURL"]; has {
		t.Fatalf("新配置不应再落盘旧字段 baseURL: %s", rec.Value)
	}
	if _, has := raw["providers"]; !has {
		t.Fatalf("新配置应包含 providers: %s", rec.Value)
	}
}

// 多提供商保存、使用切换、密钥沿用与删除回落。
func TestLLMProvidersSaveUseSwitch(t *testing.T) {
	s := newProviderTestService(t)
	inputs := []LLMProviderInput{
		{ID: "a", Name: "DeepSeek", BaseURL: "https://api.deepseek.com", APIKey: "sk-aaa", Model: "deepseek-chat", ContextTokens: 64000},
		{ID: "", Name: "", BaseURL: "https://api.openai.com/v1", APIKey: "sk-bbb", Model: "gpt-4o", ContextTokens: 0},
	}
	if err := s.SaveLLMProviders(inputs, "", []string{"low", "high"}, "low"); err != nil {
		t.Fatalf("保存提供商失败: %v", err)
	}
	st := s.loadLLMSetting()
	if len(st.Providers) != 2 {
		t.Fatalf("应有 2 个提供商，实际 %d", len(st.Providers))
	}
	if st.ActiveID != "a" {
		t.Fatalf("activeId 为空时应回落到第一个提供商，实际 %q", st.ActiveID)
	}
	p2 := st.Providers[1]
	if p2.ID == "" || p2.Name != "gpt-4o" || p2.ContextTokens != defaultContextTokens {
		t.Fatalf("未填 ID/名称/窗口的提供商应自动补齐，实际 %+v", p2)
	}
	if p2.APIKey == "" || p2.APIKey == "sk-bbb" {
		t.Fatalf("API Key 应加密存储，实际 %q", p2.APIKey)
	}
	cfg, err := s.LLMDetail()
	if err != nil || cfg.APIKey != "sk-aaa" || cfg.Model != "deepseek-chat" {
		t.Fatalf("当前使用提供商应为首个: %+v %v", cfg, err)
	}
	if got := s.contextLimit(); got != 64000 {
		t.Fatalf("上下文窗口应取当前提供商配置 64000，实际 %d", got)
	}

	// 「使用」切到第二个：LLMDetail 与上下文窗口一起跟随
	if err := s.UseLLMProvider(p2.ID); err != nil {
		t.Fatalf("切换提供商失败: %v", err)
	}
	cfg, err = s.LLMDetail()
	if err != nil || cfg.APIKey != "sk-bbb" || cfg.BaseURL != "https://api.openai.com/v1" || cfg.Model != "gpt-4o" {
		t.Fatalf("切换后应使用第二个提供商: %+v %v", cfg, err)
	}
	if got := s.contextLimit(); got != defaultContextTokens {
		t.Fatalf("切换后上下文窗口应跟随第二个提供商，实际 %d", got)
	}

	// 保存列表时 apiKey 留空 = 沿用同 ID 旧密文；编辑非当前提供商不影响当前使用项
	kept := []LLMProviderInput{
		{ID: "a", Name: "DeepSeek", BaseURL: "https://api.deepseek.com/v2", APIKey: "", Model: "deepseek-chat", ContextTokens: 64000},
		{ID: p2.ID, Name: p2.Name, BaseURL: p2.BaseURL, APIKey: "", Model: p2.Model, ContextTokens: 128000},
	}
	if err := s.SaveLLMProviders(kept, p2.ID, nil, ""); err != nil {
		t.Fatalf("编辑保存失败: %v", err)
	}
	st = s.loadLLMSetting()
	if st.ActiveID != p2.ID {
		t.Fatalf("编辑列表不应改变当前使用项，实际 %q", st.ActiveID)
	}
	cfg, ok := s.LLMProviderConfig("a")
	if !ok || cfg.APIKey != "sk-aaa" || cfg.BaseURL != "https://api.deepseek.com/v2" {
		t.Fatalf("留空 apiKey 应沿用旧密文且地址已更新: %+v %v", cfg, ok)
	}
	cfg, err = s.LLMDetail()
	if err != nil || cfg.APIKey != "sk-bbb" {
		t.Fatalf("第二个提供商的密钥应保留: %+v %v", cfg, err)
	}

	// 删除当前使用项：回落到剩下的第一个
	if err := s.SaveLLMProviders(kept[:1], p2.ID, nil, ""); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	st = s.loadLLMSetting()
	if st.ActiveID != "a" {
		t.Fatalf("删除使用中的提供商应回落到第一个，实际 %q", st.ActiveID)
	}

	// 不存在的 ID 不可切换
	if err := s.UseLLMProvider("missing"); err == nil {
		t.Fatal("切换到不存在的提供商应报错")
	}

	// 空列表 = 删除全部提供商
	if err := s.SaveLLMProviders([]LLMProviderInput{}, "", nil, ""); err != nil {
		t.Fatalf("清空提供商失败: %v", err)
	}
	if _, err := s.LLMDetail(); err == nil {
		t.Fatal("没有提供商时 LLMDetail 应报错")
	}
	view := s.LLMView()
	if list, ok := view["providers"].([]map[string]any); !ok || len(list) != 0 {
		t.Fatalf("清空后视图 providers 应为空列表，实际 %v", view["providers"])
	}
	if view["ready"] != false {
		t.Fatalf("没有提供商时 ready 应为 false，实际 %v", view["ready"])
	}
}
