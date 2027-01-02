package nginx

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// SecurityIncludeRel 站点 conf 引用的安全策略片段（相对 NginxPrefix）。
// 该文件由安全中心渲染：统一封禁判定 + CC 限速 + Edge WAF，站点 conf 只负责 include。
const SecurityIncludeRel = "zjp-security/server.inc"

// HoneypotIncludeRel 蜜罐 HTTP 诱饵独立片段（相对 NginxPrefix）。
// 仅由安全中心渲染并按需 include；停用时为空文件，不影响任何站点行为。
const HoneypotIncludeRel = "zjp-security/honeypot.inc"

// PanelSecurityIncludeRel 反代到面板自身的管理站点专用片段：保留封禁判定与 CC 限速，
// 但绝不包含 Edge WAF。Edge WAF 面向业务站点，规则误判时不能连管理面一起拦截，
// 否则面板 API 被自己的策略 403 后将无法打开页面自救。
const PanelSecurityIncludeRel = "zjp-security/server-panel.inc"

// SecurityIncludeLine 生成注入到 server 块的 include 行。
func SecurityIncludeLine(prefix string) string {
	return securityIncludeLine(prefix, SecurityIncludeRel)
}

// PanelSecurityIncludeLine 生成管理面站点专用的安全 include 行。
func PanelSecurityIncludeLine(prefix string) string {
	return securityIncludeLine(prefix, PanelSecurityIncludeRel)
}

func HoneypotIncludeLine(prefix string) string {
	return securityIncludeLine(prefix, HoneypotIncludeRel)
}

func securityIncludeLine(prefix, rel string) string {
	return fmt.Sprintf("    include %s;", filepath.ToSlash(filepath.Join(prefix, rel)))
}

// serverNameRe 只匹配真正的 server_name 指令行（行首可空白），
// 避免把注释里的 server_name 或 server_names_hash_bucket_size 误当锚点。
var serverNameRe = regexp.MustCompile(`(?m)^[ \t]*server_name[ \t]`)

// EnsureSecurityInclude 幂等注入安全 include：每个 server 块的 server_name 行后各插一行。
// 一个站点 conf 可能有 80/443 两个 server 块，只插第一个会导致 HTTPS 完全不受策略约束，
// 所以这里按出现次数逐个检查；某块已有 include 时跳过该块，不因其它块已有就整份跳过。
func EnsureSecurityInclude(content, prefix string) string {
	return ensureSecurityInclude(content, prefix, SecurityIncludeRel)
}

// EnsurePanelSecurityInclude 为管理面站点注入不含 Edge WAF 的安全 include。
func EnsurePanelSecurityInclude(content, prefix string) string {
	return ensureSecurityInclude(content, prefix, PanelSecurityIncludeRel)
}

func ensureSecurityInclude(content, prefix, rel string) string {
	if rel == PanelSecurityIncludeRel {
		// 管理面配置里如果还引用通用片段（含 Edge WAF），直接切换为管理面片段。
		content = strings.ReplaceAll(content, SecurityIncludeRel, PanelSecurityIncludeRel)
		content = RemoveHoneypotInclude(content, prefix)
	}
	line := securityIncludeLine(prefix, rel) + "\n"
	hasInclude := func(s string) bool {
		return strings.Contains(s, SecurityIncludeRel) || strings.Contains(s, PanelSecurityIncludeRel)
	}
	var b strings.Builder
	rest := content
	for {
		loc := serverNameRe.FindStringIndex(rest)
		if loc == nil {
			b.WriteString(rest)
			break
		}
		end := strings.Index(rest[loc[1]:], "\n")
		if end < 0 {
			b.WriteString(rest)
			if !hasInclude(rest[loc[1]:]) {
				b.WriteString("\n" + line)
			}
			break
		}
		pos := loc[1] + end + 1
		// 当前 server 块的检查区间：本条 server_name 到下一个 server_name / 文件末尾。
		segEnd := len(rest)
		if next := serverNameRe.FindStringIndex(rest[pos:]); next != nil {
			segEnd = pos + next[0]
		}
		b.WriteString(rest[:pos])
		if !hasInclude(rest[pos:segEnd]) {
			b.WriteString(line)
		}
		rest = rest[pos:]
	}
	return b.String()
}

// EnsureHoneypotInclude 为业务站点 server 块幂等注入蜜罐独立 include；管理面站点永不注入。
func EnsureHoneypotInclude(content, prefix string) string {
	if strings.Contains(content, PanelSecurityIncludeRel) {
		return content
	}
	line := HoneypotIncludeLine(prefix) + "\n"
	if strings.Contains(content, HoneypotIncludeRel) {
		return content
	}
	var b strings.Builder
	rest := content
	for {
		loc := serverNameRe.FindStringIndex(rest)
		if loc == nil {
			b.WriteString(rest)
			break
		}
		end := strings.Index(rest[loc[1]:], "\n")
		if end < 0 {
			b.WriteString(rest)
			if !strings.Contains(rest[loc[1]:], HoneypotIncludeRel) {
				b.WriteString("\n" + line)
			}
			break
		}
		pos := loc[1] + end + 1
		segEnd := len(rest)
		if next := serverNameRe.FindStringIndex(rest[pos:]); next != nil {
			segEnd = pos + next[0]
		}
		b.WriteString(rest[:pos])
		if !strings.Contains(rest[pos:segEnd], HoneypotIncludeRel) {
			b.WriteString(line)
		}
		rest = rest[pos:]
	}
	return b.String()
}

// RemoveHoneypotInclude 移除所有已注入的蜜罐 include 行（关闭 HTTP 诱饵时使用）。
func RemoveHoneypotInclude(content, prefix string) string {
	return strings.ReplaceAll(content, HoneypotIncludeLine(prefix)+"\n", "")
}

type fileBak struct {
	abs     string
	old     []byte
	existed bool
}

// SaveFilesAndReload 原子写入多个 nginx 配置文件（相对 NginxPrefix）→ nginx -t → reload；
// 任一步失败则恢复全部原文件，避免"只写了一半"把线上配置打坏。
func (s *Service) SaveFilesAndReload(files map[string]string) (string, error) {
	var baks []fileBak
	for rel, content := range files {
		abs, err := safeJoin(s.cfg.NginxPrefix, rel)
		if err != nil {
			return "", err
		}
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			return "", err
		}
		old, rerr := os.ReadFile(abs)
		baks = append(baks, fileBak{abs: abs, old: old, existed: rerr == nil})
		if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
			restoreBaks(baks)
			return "", err
		}
	}
	if !s.nginxAvailable() {
		return "nginx 未安装，仅写入（本地开发模式）", nil
	}
	out, err := s.TestConfig()
	if err != nil {
		restoreBaks(baks)
		return out, fmt.Errorf("nginx -t 未通过，已回滚: %s", errString(out))
	}
	out2, err2 := s.Reload()
	if err2 != nil {
		restoreBaks(baks)
		return out2, fmt.Errorf("reload 失败，已回滚: %s", errString(out2))
	}
	return out, nil
}

func restoreBaks(baks []fileBak) {
	for _, b := range baks {
		if b.existed {
			_ = os.WriteFile(b.abs, b.old, 0o644)
		} else {
			_ = os.Remove(b.abs)
		}
	}
}
