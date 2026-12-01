package extmcp

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"gorm.io/gorm"

	"zjpanel/backend/internal/model"
)

// 外部 MCP 接入配置。设计基线见 docs/design-external-mcp.md：
// 第三方工具只对运维 Agent 可见，不进 mcp.Registry（避免被 /mcp 端点对外暴露）。
const (
	// SettingKey 配置所在 Setting 行（Token/SecretHeaders 为 SecretBox v2 密文）。
	SettingKey = "opsagent.extmcp"
	// CacheFile 工具快照派生文件名（位于面板 data 目录，体积大，与 Setting 表分离）。
	CacheFile = "extmcp-cache.json"

	TransportHTTP  = "http"  // Streamable HTTP
	TransportSSE   = "sse"   // 旧版 HTTP+SSE（GET 事件流 + POST 消息端点）
	TransportStdio = "stdio" // 本机进程 stdio（JSON-RPC over stdin/stdout）

	AuthNone   = "none"
	AuthBearer = "bearer"
	AuthHeader = "header"

	ToolModeAll      = "all"
	ToolModeReadonly = "readonly"

	DefaultTimeoutSec = 30
	DefaultMaxTools   = 20
	GlobalMaxTools    = 40
)

var serverIDPattern = regexp.MustCompile(`^[a-z0-9_]{1,24}$`)

// headerNamePattern RFC 7230 token 的简化校验，防止 CRLF 注入。
var headerNamePattern = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]+$")

// envKeyPattern 环境变量名（POSIX 风格），防止向子进程注入异常键。
var envKeyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Config 整体配置。
type Config struct {
	Version    int      `json:"version"`    // 1，预留迁移
	AllowStdio bool     `json:"allowStdio"` // 全局开关：允许 stdio 型 Server（本机命令执行，高风险，默认关）
	Servers    []Server `json:"servers"`
}

// Server 一个第三方 MCP Server。
type Server struct {
	ID      string `json:"id"` // 稳定短标识（工具前缀 + 密钥 AAD 绑定），创建后不可改
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`

	Transport string `json:"transport"` // http | sse | stdio
	URL       string `json:"url"`       // http/sse 端点；stdio 为空
	// stdio 型：本机命令 + 参数 + 工作目录。命令以 argv 方式执行，不经过 shell。
	Command string   `json:"command"`
	Args    []string `json:"args"`
	Cwd     string   `json:"cwd"`
	// Env 非敏感环境变量；SecretEnv 敏感环境变量（value 落盘为密文，接口只回显键名）。
	Env       map[string]string `json:"env"`
	SecretEnv map[string]string `json:"secretEnv"`

	AuthMode   string            `json:"authMode"`   // none | bearer | header
	Token      string            `json:"token"`      // 输入：明文；落盘：SecretBox 密文（bearer/header 时为目标值）
	AuthHeader string            `json:"authHeader"` // AuthMode=header 时的头名
	Headers    map[string]string `json:"headers"`    // 普通附加头（明文）
	// SecretHeaders 敏感附加头：key 明文、value 输入为明文 / 落盘为密文；
	// 留空表示沿用已保存值（接口只回显 secretHeaderKeys）。
	SecretHeaders map[string]string `json:"secretHeaders"`

	TimeoutSec   int    `json:"timeoutSec"`
	Proxy        string `json:"proxy"`
	AllowPrivate bool   `json:"allowPrivate"`

	ToolMode            string   `json:"toolMode"` // all | readonly
	EnabledTools        []string `json:"enabledTools"`
	ReadOnlyTools       []string `json:"readOnlyTools"`
	AllowBackgroundAuto bool     `json:"allowBackgroundAuto"`
	MaxTools            int      `json:"maxTools"`

	// PrevID 仅 API 输入使用：编辑已有 Server 时携带原 ID，用于强制「ID 创建后不可修改」。
	// 该字段不落库（保存前清空）。
	PrevID string `json:"prevId,omitempty"`
}

// Normalize 填充默认值（不改变语义，只补齐缺省）。
func (s *Server) Normalize() {
	s.Transport = strings.ToLower(strings.TrimSpace(s.Transport))
	if s.Transport == "" {
		if strings.TrimSpace(s.Command) != "" {
			s.Transport = TransportStdio
		} else {
			s.Transport = TransportHTTP
		}
	}
	s.Command = strings.TrimSpace(s.Command)
	s.Cwd = strings.TrimSpace(s.Cwd)
	s.URL = strings.TrimSpace(s.URL)
	if s.Transport == TransportStdio {
		// stdio 不使用网络字段；清空防止误用与敏感数据残留
		s.URL = ""
		s.Proxy = ""
		s.AllowPrivate = false
		s.AuthMode = AuthNone
		s.AuthHeader = ""
		s.Token = ""
		s.Headers = map[string]string{}
		s.SecretHeaders = map[string]string{}
	} else {
		s.Command = ""
		s.Args = nil
		s.Cwd = ""
		s.Env = map[string]string{}
		s.SecretEnv = map[string]string{}
	}
	s.AuthMode = strings.ToLower(strings.TrimSpace(s.AuthMode))
	if s.AuthMode == "" {
		s.AuthMode = AuthNone
	}
	s.ToolMode = strings.ToLower(strings.TrimSpace(s.ToolMode))
	if s.ToolMode == "" {
		s.ToolMode = ToolModeAll
	}
	if s.TimeoutSec <= 0 {
		s.TimeoutSec = DefaultTimeoutSec
	}
	if s.TimeoutSec < 5 {
		s.TimeoutSec = 5
	}
	if s.TimeoutSec > 120 {
		s.TimeoutSec = 120
	}
	if s.MaxTools <= 0 {
		s.MaxTools = DefaultMaxTools
	}
	if s.MaxTools > GlobalMaxTools {
		s.MaxTools = GlobalMaxTools
	}
	if s.Headers == nil {
		s.Headers = map[string]string{}
	}
	if s.SecretHeaders == nil {
		s.SecretHeaders = map[string]string{}
	}
	if s.Env == nil {
		s.Env = map[string]string{}
	}
	if s.SecretEnv == nil {
		s.SecretEnv = map[string]string{}
	}
}

// Validate 保存/测试前的规则校验（不含网络探测）。
func (s *Server) Validate() error {
	s.Normalize()
	if !serverIDPattern.MatchString(s.ID) {
		return fmt.Errorf("Server ID 非法（只允许小写字母、数字、下划线，1-24 位）: %q", s.ID)
	}
	s.Name = strings.TrimSpace(s.Name)
	if s.Name == "" {
		return fmt.Errorf("Server 名称必填")
	}
	switch s.Transport {
	case TransportHTTP, TransportSSE:
		u, err := url.Parse(strings.TrimSpace(s.URL))
		if err != nil || u.Host == "" {
			return fmt.Errorf("URL 非法")
		}
		if u.Scheme != "http" && u.Scheme != "https" {
			return fmt.Errorf("URL 仅支持 http/https")
		}
		if !s.AllowPrivate {
			if err := checkHostLiteral(u.Hostname()); err != nil {
				return err
			}
		}
	case TransportStdio:
		if s.Command == "" {
			return fmt.Errorf("stdio 型 Server 必须填写可执行命令")
		}
		for _, a := range s.Args {
			if strings.ContainsRune(a, 0) {
				return fmt.Errorf("参数包含非法 NUL 字符")
			}
		}
		if s.Cwd != "" && strings.ContainsRune(s.Cwd, 0) {
			return fmt.Errorf("工作目录包含非法 NUL 字符")
		}
	default:
		return fmt.Errorf("传输类型非法: %s", s.Transport)
	}
	if s.Transport != TransportStdio && s.Proxy != "" {
		pu, err := url.Parse(strings.TrimSpace(s.Proxy))
		if err != nil || pu.Host == "" {
			return fmt.Errorf("代理地址非法")
		}
		if pu.Scheme != "http" && pu.Scheme != "https" {
			return fmt.Errorf("代理暂只支持 http/https（本地 Clash 等请填 HTTP 代理端口）")
		}
	}
	switch s.AuthMode {
	case AuthNone, AuthBearer:
	case AuthHeader:
		if strings.TrimSpace(s.AuthHeader) == "" {
			return fmt.Errorf("自定义鉴权头名必填")
		}
		if !headerNamePattern.MatchString(strings.TrimSpace(s.AuthHeader)) {
			return fmt.Errorf("鉴权头名非法: %q", s.AuthHeader)
		}
	default:
		return fmt.Errorf("鉴权模式非法: %s", s.AuthMode)
	}
	for k := range s.Headers {
		if !headerNamePattern.MatchString(k) {
			return fmt.Errorf("请求头名非法: %q", k)
		}
	}
	for k := range s.SecretHeaders {
		if !headerNamePattern.MatchString(k) {
			return fmt.Errorf("敏感请求头名非法: %q", k)
		}
	}
	for k, v := range s.Env {
		if !envKeyPattern.MatchString(k) {
			return fmt.Errorf("环境变量名非法: %q", k)
		}
		if strings.ContainsRune(v, 0) {
			return fmt.Errorf("环境变量 %s 包含非法 NUL 字符", k)
		}
	}
	for k := range s.SecretEnv {
		if !envKeyPattern.MatchString(k) {
			return fmt.Errorf("敏感环境变量名非法: %q", k)
		}
	}
	if s.ToolMode != ToolModeAll && s.ToolMode != ToolModeReadonly {
		return fmt.Errorf("工具模式非法: %s", s.ToolMode)
	}
	return nil
}

// SecretField 密钥 AAD 的字段名：Bearer 固定 token，自定义头按头名区分。
func (s *Server) SecretField() string {
	if s.AuthMode == AuthHeader {
		return "header." + strings.TrimSpace(s.AuthHeader)
	}
	return "token"
}

// RequiresAuth 是否需要鉴权值。
func (s *Server) RequiresAuth() bool { return s.AuthMode == AuthBearer || s.AuthMode == AuthHeader }

// ReadOnly 工具是否被人工标记为只读（唯一授权依据）。
func (s *Server) ReadOnly(tool string) bool {
	for _, t := range s.ReadOnlyTools {
		if t == tool {
			return true
		}
	}
	return false
}

// ToolEnabled 工具是否在启用范围内（只读白名单模式下列表外的工具不注入）。
func (s *Server) ToolEnabled(tool string) bool {
	if s.ToolMode == ToolModeReadonly {
		return s.ReadOnly(tool)
	}
	if len(s.EnabledTools) == 0 {
		return true
	}
	for _, t := range s.EnabledTools {
		if t == tool {
			return true
		}
	}
	return false
}

// Find 按 ID 查 Server（返回副本）。
func (c Config) Find(id string) (Server, bool) {
	for _, s := range c.Servers {
		if s.ID == id {
			return s, true
		}
	}
	return Server{}, false
}

// loadConfig 读取配置（密文原样保留）。空/损坏时返回空配置，不阻塞启动。
func loadConfig(db *gorm.DB) Config {
	cfg := Config{Version: 1}
	var rec model.Setting
	if err := db.Where("key = ?", SettingKey).First(&rec).Error; err == nil && rec.Value != "" {
		_ = json.Unmarshal([]byte(rec.Value), &cfg)
	}
	if cfg.Version == 0 {
		cfg.Version = 1
	}
	return cfg
}

func saveConfig(db *gorm.DB, cfg Config) error {
	cfg.Version = 1
	b, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	return db.Save(&model.Setting{Key: SettingKey, Value: string(b)}).Error
}
