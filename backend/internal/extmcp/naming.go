package extmcp

import (
	"fmt"
	"hash/fnv"
	"strings"
)

// 工具命名：暴露给模型的名字必须满足 OpenAI function name 约束
//（字母/数字/下划线/连字符，1-64 字符），并带 ext_<serverId>_ 前缀防冲突。
// 反向解析一律走内存映射表，不解析字符串（工具名本身可能含下划线）。

const maxToolNameLen = 64

// cleanToolName 仅保留 [a-zA-Z0-9_-]，其余字符替换为下划线；空名用 "tool" 兜底。
func cleanToolName(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	out := b.String()
	if out == "" {
		out = "tool"
	}
	return out
}

func fnvSuffix(raw string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(raw))
	return fmt.Sprintf("%06x", h.Sum32()&0xffffff)
}

// ExposedName 生成暴露名：ext_<serverId>_<cleanTool>；超长时确定性截断并附 6 位哈希。
func ExposedName(serverID, tool string) string {
	return ComposeToolName("ext_"+serverID+"_", tool)
}

// ComposeToolName 通用工具名拼装：prefix（含分隔符）+ 清洗后的远端名；
// 超长时确定性截断并附 6 位哈希。插件继承 MCP 复用同一规则。
// 若 prefix 本身过长（超长插件 ID + 声明 ID），连 prefix 一起截断，保证结果 ≤64。
func ComposeToolName(prefix, raw string) string {
	clean := cleanToolName(raw)
	if len(prefix)+len(clean) <= maxToolNameLen {
		return prefix + clean
	}
	suffix := "_" + fnvSuffix(raw) // 1 下划线 + 6 哈希
	room := maxToolNameLen - len(suffix)
	if len(prefix) >= room {
		// prefix 已占满可用空间：保留其前 room-1 个字符，再留 1 个字符给远端名。
		return prefix[:room-1] + clean[:1] + suffix
	}
	n := room - len(prefix)
	if n > len(clean) {
		n = len(clean)
	}
	if n < 1 {
		n = 1
	}
	return prefix + clean[:n] + suffix
}

// ToolLabel 展示用短名（github/search_repositories）。
func ToolLabel(serverID, tool string) string {
	return serverID + "/" + tool
}
