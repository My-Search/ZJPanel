package plugin

import (
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"

	sdk "zjpanel/backend/sdk/plugin"
)

// Manifest plugin.yaml 结构。
type Manifest struct {
	ID          string `yaml:"id" json:"id"`
	Name        string `yaml:"name" json:"name"`
	Version     string `yaml:"version" json:"version"`
	Description string `yaml:"description" json:"description"`
	// MCPToolsSummary 收纳组说明：只写已注册成 MCP 工具的能力（见 sdk.Meta 同名注释）。
	MCPToolsSummary string   `yaml:"mcpToolsSummary" json:"mcpToolsSummary,omitempty"`
	Permissions     []string `yaml:"permissions" json:"permissions"`
	Menu            []struct {
		Title string `yaml:"title" json:"title"`
		Icon  string `yaml:"icon" json:"icon"`
		Path  string `yaml:"path" json:"path"`
	} `yaml:"menu" json:"menu"`
	// I18n 与 sdk.Meta.I18n 同构；旧面板忽略未知字段，旧插件不填则回落默认中文。
	I18n map[string]sdk.MetaI18n `yaml:"i18n" json:"i18n,omitempty"`
}

func parseManifestBytes(b []byte) (*Manifest, error) {
	var mf Manifest
	if err := yaml.Unmarshal(b, &mf); err != nil {
		return nil, fmt.Errorf("plugin.yaml 解析失败: %w", err)
	}
	if mf.ID == "" || !nameRe.MatchString(mf.ID) {
		return nil, fmt.Errorf("plugin.yaml id 非法: %q", mf.ID)
	}
	return &mf, nil
}

func loadManifestDir(dir string) (*Manifest, error) {
	b, err := os.ReadFile(filepath.Join(dir, "plugin.yaml"))
	if err != nil {
		return nil, fmt.Errorf("缺少 plugin.yaml")
	}
	return parseManifestBytes(b)
}
