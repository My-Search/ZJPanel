package wafdetect

import (
	"html"
	"regexp"
	"strings"

	libinjection "github.com/corazawaf/libinjection-go"
)

var (
	sensitiveFile  = regexp.MustCompile(`(?i)(?:^|/)(\.env(?:\.[^/]*)?|\.git|\.svn|\.hg|\.aws|\.ssh|\.ds_store|wp-config\.php(?:\.(?:bak|old|save|swp|txt|zip))?|web\.config|composer\.(?:json|lock)|package-lock\.json|yarn\.lock|docker-compose\.ya?ml|id_rsa(?:\.pub)?|authorized_keys|proc/self/(?:environ|cmdline)|etc/(?:passwd|shadow|group|hosts|sudoers)|web-inf/web\.xml|meta-inf/application\.xml|server-status|server-info)(?:/|$)`)
	publicArtifact = regexp.MustCompile(`^(?:\.env\.(?:example|sample|template)|id_rsa\.pub|composer\.(?:json|lock)|package-lock\.json|yarn\.lock|docker-compose\.ya?ml|server-status|server-info|\.aws|\.ssh)$`)
	adminPath      = regexp.MustCompile(`(?i)^/(wp-admin|wp-login\.php|xmlrpc\.php|phpmyadmin|adminer|actuator|manager/html|config\.php|admin\.php|db\.php|backup)(?:/|$)`)
)

// SensitiveTarget 取首个强证据。目录本身仅供观察时，仍需检查后面的文件名。
func SensitiveTarget(p string) string {
	var weak string
	for len(p) >= 4 {
		m := sensitiveFile.FindStringSubmatchIndex(p)
		if m == nil {
			break
		}
		target := strings.ToLower(p[m[2]:m[3]])
		if !publicArtifact.MatchString(target) {
			return target
		}
		weak = target
		p = p[m[3]:] // 保留分隔斜杠，避免漏掉紧邻的下一段。
	}
	return weak
}

// ProbeTarget 仅用于失败访问的行为分析；同一配置文件的不同后缀不算新目标。
func ProbeTarget(p string) string {
	if target := SensitiveTarget(p); target != "" {
		switch {
		case strings.HasPrefix(target, ".env."):
			return ".env"
		case strings.HasPrefix(target, "wp-config.php."):
			return "wp-config.php"
		}
		return target
	}
	if m := adminPath.FindStringSubmatch(p); m != nil {
		return strings.ToLower(m[1])
	}
	return ""
}

var (
	// 单独的函数名、十六进制常量、算式、SQL 词汇和自然语言均不足以判定注入。
	sqlStructure = regexp.MustCompile(`(?i)(?:\bunion\s+(?:all\s+)?select\s+\S+.{0,200}?\s+from\s+\S|;\s*(?:drop\s+(?:table|database)|truncate\s+table|insert\s+into|delete\s+from|alter\s+table)\s+\S|\binto\s+(?:out|dump)file\s+['"]|['"\)]\s*(?:or|and)\s+(?:'[^']*'|"[^"]*"|\d+)\s*=\s*(?:'[^']*'|"[^"]*"|\d+))`)
	sqlContext   = regexp.MustCompile(`(?i)(?:\bunion\s+(?:all\s+)?select\b|;\s*(?:select|insert|update|delete|drop|alter|truncate)\b|^\s*[-+]?\d+\s+(?:or|and)\s+\d+\s*=\s*\d+|['"]\s*(?:--|/\*|#|(?:or|and)\b)|\b(?:or|and|select|where)\s+(?:sleep|benchmark|pg_sleep|extractvalue|updatexml)\s*\()`)
	sqlFunction  = regexp.MustCompile(`(?i)^\s*(?:sleep|benchmark|pg_sleep|extractvalue|updatexml)\s*\(\s*\d`)
	xssSignal    = regexp.MustCompile(`(?i)<[a-z!/]|\bon[a-z]+\s*=|javascript:|srcdoc\s*=|data:text/html`)
	jsEscapes    = strings.NewReplacer(`\u003c`, "<", `\u003e`, ">", `\x3c`, "<", `\x3e`, ">")
	// 需要执行上下文，不能把换行后的 ID 标签、字段分隔符或单独的类名当成命令。
	execContext  = regexp.MustCompile(`(?i)(?:\$\{jndi:(?:ldap|rmi|dns|iiop|http)s?://|runtime\.getruntime\(\)\.exec\s*\(|\bnew\s+(?:java\.lang\.)?processbuilder\s*\([^)]*\)\s*\.start\s*\()`)
	commandChain = regexp.MustCompile(`(?i)(?:;|&&|\|\||\||` + "`" + `|\$\(|\r|\n)\s*(?:(?:/usr)?/bin/)?(?:(?:cat|ls|whoami|uname|wget|curl|bash|sh|zsh|nc|ncat|python[0-9.]*|perl|busybox|chmod|rm|ruby|powershell|cmd)\s+(?:[./~$\\-]|https?://|[a-z]:\\)|id[ \t]+--?[a-z])`)
	// 换行后的单独网页请求可能是文档示例；不把含参数或命令串的整行降级。
	documentURL = regexp.MustCompile(`(?i)^[\r\n]\s*(?:curl|wget)[ \t]+https?://[^\s;&|\x60$<>\\]+[ \t]*(?:[\r\n]|$)`)
	commandOnly  = regexp.MustCompile(`(?i)(?:;|&&|\|\||\$\()\s*(?:whoami|uname|id|ls)\s*(?:$|[;&)]|\|)`)
	sensitiveLocalFile = regexp.MustCompile(`(?i)(?:^|/)(?:etc/(?:passwd|shadow|group|hosts|sudoers)|proc/self/(?:environ|cmdline)|web-inf/web\.xml|meta-inf/application\.xml|windows/win\.ini)(?:$|[?#/])`)
	fileWrapper = regexp.MustCompile(`(?i)(?:php|expect|zip|phar)://(?:filter|input|text/plain|data)|data://text/plain;base64,`)
	scriptPath   = regexp.MustCompile(`(?i)\.(?:php[0-9]?|phtml|jsp|jspx|asp|aspx|ashx|asmx|asa|cgi|pl)(?:$|/)`)
	shellCommand = regexp.MustCompile(`(?i)^\s*(?:whoami|uname|ipconfig|net\s+user|id|ls|cat|wget|curl|bash|sh|nc)(?:\s+(?:\S.*)?|$)`)
	scriptEval   = regexp.MustCompile(`(?i)\b(?:eval|assert|system|exec|shell_exec|passthru|popen|base64_decode)\s*\(`)
)

func sqlStrength(v string) Strength {
	if !strings.ContainsAny(v, `'";=() `) {
		return noMatch
	}
	if sqlStructure.MatchString(v) {
		return Strong
	}
	if sqlContext.MatchString(v) {
		if ok, _ := libinjection.IsSQLi(v); ok {
			// 词法指纹和上下文吻合，但未匹配明确结构时仅保护本次请求。
			return RequestOnly
		}
		return Weak
	}
	if sqlFunction.MatchString(v) {
		return Weak
	}
	return noMatch
}

func xssStrength(value string) Strength {
	if !strings.ContainsAny(value, `<>"'&:\`) {
		return noMatch
	}
	decoded := html.UnescapeString(value)
	if strings.Contains(decoded, `\`) {
		decoded = jsEscapes.Replace(decoded)
	}
	if !xssSignal.MatchString(decoded) || !libinjection.IsXSS(decoded) {
		return noMatch
	}
	if articleEmbed(decoded) {
		return Weak
	}
	return Strong
}

func commandStrength(v string) Strength {
	if !strings.ContainsAny(v, ";&|`$(\r\n") {
		return noMatch
	}
	if execContext.MatchString(v) || commandOnly.MatchString(v) {
		return Strong
	}
	level := noMatch
	for {
		at := commandChain.FindStringIndex(v)
		if at == nil {
			return level
		}
		prefix := strings.TrimRight(v[:at[0]], " \t")
		if !(strings.HasSuffix(prefix, ":") || strings.HasSuffix(prefix, "：")) || !documentURL.MatchString(v[at[0]:]) {
			return Strong
		}
		level = Weak
		v = v[at[1]:] // 同一字段后续可能还有更强证据。
	}
}

func fileStrength(key, value string) Strength {
	if !strings.ContainsAny(value, `/\`) {
		return noMatch
	}
	v := strings.ReplaceAll(strings.TrimSpace(value), `\`, "/")
	if strings.Contains(v, "://") && fileWrapper.MatchString(v) {
		return Strong
	}
	at := sensitiveLocalFile.FindStringIndex(v)
	if at == nil {
		return noMatch
	}
	if traversal(v) || strings.HasPrefix(strings.ToLower(v), "file://") {
		return Strong
	}
	// 敏感文件名可能只是搜索词、说明文字或引用链接。直接读取参数中的路径
	// 可以拒绝当前请求，但没有路径穿越等佐证时，不据此封禁整个来源。
	if at[0] == 0 || at[0] == 2 && v[1] == ':' {
		switch fieldLeaf(key) {
		case "file", "filename", "filepath", "path", "include", "require", "template", "document", "download":
			return RequestOnly
		}
	}
	return Weak
}

func inspectValue(p, key, v string, emit func(Match) bool) bool {
	hit := func(rule int, level Strength) bool {
		return level == noMatch || emit(Match{Rule: rule, Param: key, Value: v, Weak: level == Weak, RequestOnly: level == RequestOnly})
	}
	if !hit(SQLi, sqlStrength(v)) || !hit(XSS, xssStrength(v)) || !hit(RCE, commandStrength(v)) || !hit(LFI, fileStrength(key, v)) {
		return false
	}
	switch strings.ToLower(key) {
	case "cmd", "command", "exec", "shell", "eval", "system", "assert", "base64_decode", "passthru":
		if scriptEval.MatchString(v) || scriptPath.MatchString(p) && shellCommand.MatchString(v) {
			return hit(Webshell, Strong)
		}
	}
	return true
}
