package extmcp

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// ImportOptions JSON 导入选项。
type ImportOptions struct {
	Overwrite    bool // 同 ID 时覆盖（保留未提交的旧密钥）
	AllowPrivate bool // 强制允许私网地址（默认按条目 allowPrivate）
}

// ImportResult 导入结果。
type ImportResult struct {
	Added   []string `json:"added"`
	Updated []string `json:"updated"`
	Skipped []string `json:"skipped"`
}

// ImportJSON 兼容常见 MCP 配置 JSON：
//   - Claude Desktop / Cursor: {"mcpServers":{"name":{"command":"...","args":[],"env":{}}}}
//   - VS Code:                 {"servers":{"name":{"type":"stdio","command":"...","env":{}}}}
//   - 远程:                    {"mcpServers":{"name":{"url":"https://...","headers":{}}}}
//   - 裸对象/数组:             {"name":"x","url":"..."} / [{"name":"x",...}]
//
// command/url 二选一决定传输；type=stdio|sse|http 可显式指定。
func ParseImportJSON(raw string) ([]Server, error) {
	var root any
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &root); err != nil {
		return nil, fmt.Errorf("JSON 解析失败: %w", err)
	}
	entries, err := flattenEntries(root)
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("未找到任何 MCP Server 配置（支持 mcpServers/servers 或单个对象）")
	}
	ids := make([]string, 0, len(entries))
	for id := range entries {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]Server, 0, len(entries))
	used := map[string]bool{}
	for _, key := range ids {
		m := entries[key]
		id := importID(key, m, used)
		name := strings.TrimSpace(asString(m["name"]))
		if name == "" {
			name = key
		}
		if name == "" {
			name = id
		}
		srv, err := serverFromImport(id, name, m)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", key, err)
		}
		out = append(out, srv)
	}
	return out, nil
}

func flattenEntries(root any) (map[string]map[string]any, error) {
	switch v := root.(type) {
	case []any:
		out := map[string]map[string]any{}
		for i, item := range v {
			m, ok := item.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("数组第 %d 项不是对象", i+1)
			}
			key := strings.TrimSpace(asString(m["name"]))
			if key == "" {
				key = strings.TrimSpace(asString(m["id"]))
			}
			if key == "" {
				key = fmt.Sprintf("server_%d", i+1)
			}
			out[key] = m
		}
		return out, nil
	case map[string]any:
		for _, wrapper := range []string{"mcpServers", "servers", "mcp"} {
			if sub, ok := v[wrapper]; ok {
				switch sm := sub.(type) {
				case map[string]any:
					out := map[string]map[string]any{}
					for k, item := range sm {
						m, ok := item.(map[string]any)
						if !ok {
							return nil, fmt.Errorf("%s.%s 不是对象", wrapper, k)
						}
						out[k] = m
					}
					return out, nil
				case []any:
					return flattenEntries(sm)
				default:
					return nil, fmt.Errorf("%s 必须是对象或数组", wrapper)
				}
			}
		}
		// 无 wrapper：若像单个 Server 则按一个处理，否则视为 name -> object 映射
		if _, ok := v["url"]; ok {
			return map[string]map[string]any{importKey(v): v}, nil
		}
		if _, ok := v["serverUrl"]; ok {
			return map[string]map[string]any{importKey(v): v}, nil
		}
		if _, ok := v["endpoint"]; ok {
			return map[string]map[string]any{importKey(v): v}, nil
		}
		if _, ok := v["command"]; ok {
			return map[string]map[string]any{importKey(v): v}, nil
		}
		out := map[string]map[string]any{}
		for k, item := range v {
			m, ok := item.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("字段 %s 不是对象", k)
			}
			out[k] = m
		}
		return out, nil
	default:
		return nil, fmt.Errorf("配置根节点必须是对象或数组")
	}
}

func importKey(m map[string]any) string {
	if s := strings.TrimSpace(asString(m["name"])); s != "" {
		return s
	}
	if s := strings.TrimSpace(asString(m["id"])); s != "" {
		return s
	}
	return "server"
}

func importID(key string, m map[string]any, used map[string]bool) string {
	raw := strings.TrimSpace(asString(m["id"]))
	if raw == "" {
		raw = key
	}
	id := sanitizeServerID(raw)
	if id == "" {
		id = "server"
	}
	base := id
	for i := 2; used[id]; i++ {
		suffix := "_" + strconv.Itoa(i)
		if len(base) > 24-len(suffix) {
			base = base[:24-len(suffix)]
		}
		id = base + suffix
	}
	used[id] = true
	return id
}

func sanitizeServerID(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	out := strings.Trim(b.String(), "_")
	for strings.Contains(out, "__") {
		out = strings.ReplaceAll(out, "__", "_")
	}
	if len(out) > 24 {
		out = strings.TrimRight(out[:24], "_")
	}
	return out
}

func serverFromImport(id, name string, m map[string]any) (Server, error) {
	s := Server{
		ID: id, Name: name, Enabled: true,
		Transport:  strings.ToLower(strings.TrimSpace(asString(m["transport"]))),
		URL:        strings.TrimSpace(firstString(m["url"], m["serverUrl"], m["endpoint"])),
		Command:    "",
		Cwd:        strings.TrimSpace(asString(m["cwd"])),
		TimeoutSec: int(asFloat(m["timeoutSec"])),
		MaxTools:   int(asFloat(m["maxTools"])),
		ToolMode:   strings.ToLower(strings.TrimSpace(asString(m["toolMode"]))),
	}
	if v, ok := m["enabled"]; ok && v != nil {
		s.Enabled = asBool(v)
	}
	if s.Transport == "" {
		s.Transport = strings.ToLower(strings.TrimSpace(asString(m["type"])))
	}
	if s.Transport == "" {
		// 少数客户端把传输写成对象：{"transport":{"type":"http"}}
		if tm, ok := m["transport"].(map[string]any); ok {
			s.Transport = strings.ToLower(strings.TrimSpace(asString(tm["type"])))
		}
	}
	// Claude Desktop 的 command 允许写成数组
	switch cmd := m["command"].(type) {
	case string:
		s.Command = strings.TrimSpace(cmd)
	case []any:
		for i, it := range cmd {
			part := asString(it)
			if i == 0 {
				s.Command = strings.TrimSpace(part)
			} else if part != "" {
				s.Args = append(s.Args, part)
			}
		}
	}
	for _, a := range asStringSlice(m["args"]) {
		s.Args = append(s.Args, a)
	}
	if s.Transport == "" {
		if s.Command != "" {
			s.Transport = TransportStdio
		} else {
			s.Transport = TransportHTTP
		}
	}
	switch s.Transport {
	case "streamablehttp", "streamable-http", "http":
		s.Transport = TransportHTTP
	case "sse", "http+sse", "httpsse":
		s.Transport = TransportSSE
	case "stdio", "process":
		s.Transport = TransportStdio
	}
	if v, ok := m["allowPrivate"]; ok {
		s.AllowPrivate = asBool(v)
	}
	if v, ok := m["allowBackgroundAuto"]; ok {
		s.AllowBackgroundAuto = asBool(v)
	}
	if v, ok := m["proxy"]; ok {
		s.Proxy = strings.TrimSpace(asString(v))
	}
	if v := asString(m["authMode"]); v != "" {
		s.AuthMode = strings.ToLower(strings.TrimSpace(v))
	} else if s.Transport != TransportStdio {
		for _, k := range []string{"token", "bearerToken", "apiKey"} {
			if token := strings.TrimSpace(asString(m[k])); token != "" {
				s.AuthMode = AuthBearer
				s.Token = token
				break
			}
		}
	}
	if h := strings.TrimSpace(asString(m["authHeader"])); h != "" {
		s.AuthHeader = h
		if s.AuthMode == "" || s.AuthMode == AuthNone {
			s.AuthMode = AuthHeader
			s.Token = strings.TrimSpace(asString(m["authHeaderValue"]))
		}
	}

	env := asStringMap(m["env"])
	plainEnv, secretEnv := splitEnv(env)
	s.Env, s.SecretEnv = plainEnv, secretEnv

	headers := asStringMap(m["headers"])
	plainHeaders, secretHeaders := splitHeaders(headers)
	s.Headers, s.SecretHeaders = plainHeaders, secretHeaders

	if v := asString(m["toolMode"]); v != "" {
		s.ToolMode = strings.ToLower(strings.TrimSpace(v))
	}
	s.EnabledTools = asStringSlice(m["enabledTools"])
	s.ReadOnlyTools = asStringSlice(m["readOnlyTools"])
	if s.Transport == TransportStdio {
		s.URL = ""
	}
	if s.Transport != TransportStdio && s.Command != "" && s.URL == "" {
		return Server{}, fmt.Errorf("同时出现 command 与空 URL，无法判断传输类型")
	}
	s.Normalize()
	if err := s.Validate(); err != nil {
		return Server{}, err
	}
	return s, nil
}

func splitHeaders(in map[string]string) (map[string]string, map[string]string) {
	plain, secret := map[string]string{}, map[string]string{}
	for k, v := range in {
		if isSensitiveKey(k) {
			secret[k] = v
		} else {
			plain[k] = v
		}
	}
	return plain, secret
}

func splitEnv(in map[string]string) (map[string]string, map[string]string) {
	plain, secret := map[string]string{}, map[string]string{}
	for k, v := range in {
		if isSensitiveKey(k) {
			secret[k] = v
		} else {
			plain[k] = v
		}
	}
	return plain, secret
}

func isSensitiveKey(k string) bool {
	k = strings.ToLower(strings.TrimSpace(k))
	norm := strings.NewReplacer(".", "_", "-", "_").Replace(k)
	for _, part := range strings.Split(norm, "_") {
		switch part {
		case "token", "secret", "password", "passwd", "authorization", "cookie", "credential", "pat":
			return true
		}
	}
	// api_key / apiKey 这类被分隔符拆开的组合
	compact := strings.ReplaceAll(norm, "_", "")
	return strings.Contains(compact, "apikey") || strings.Contains(compact, "privatekey")
}

func firstString(vs ...any) string {
	for _, v := range vs {
		if s := strings.TrimSpace(asString(v)); s != "" {
			return s
		}
	}
	return ""
}

func asString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	default:
		return ""
	}
}

func asFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case json.Number:
		f, _ := x.Float64()
		return f
	case string:
		f, _ := strconv.ParseFloat(x, 64)
		return f
	default:
		return 0
	}
}

func asBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		b, _ := strconv.ParseBool(strings.TrimSpace(x))
		return b
	case float64:
		return x != 0
	default:
		return false
	}
}

func asStringSlice(v any) []string {
	switch x := v.(type) {
	case []any:
		out := make([]string, 0, len(x))
		for _, it := range x {
			if s := asString(it); s != "" {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return append([]string{}, x...)
	case string:
		// 兼容一行一个参数 / 空格分隔？按换行拆分最稳，单个字符串不猜空格
		var out []string
		for _, line := range strings.Split(x, "\n") {
			if s := strings.TrimSpace(line); s != "" {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func asStringMap(v any) map[string]string {
	out := map[string]string{}
	switch x := v.(type) {
	case map[string]any:
		for k, it := range x {
			if s := asString(it); s != "" {
				out[k] = s
			}
		}
	case map[string]string:
		for k, s := range x {
			if s != "" {
				out[k] = s
			}
		}
	}
	return out
}
