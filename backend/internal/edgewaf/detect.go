package edgewaf

import (
	"bytes"
	"encoding/json"
	"html"
	"mime"
	"net/url"
	"regexp"
	"strings"

	libinjection "github.com/corazawaf/libinjection-go"
)

// 精确检测只覆盖可确定的高置信攻击特征，不做通用负向打分。
// 规则号供事件、误报例外与前端日志统一引用。
const (
	RuleDangerousMethod = 910100
	RulePathTraversal   = 910110
	RuleSensitivePath   = 910120
	RuleSQLi            = 910200
	RuleXSS             = 910210
	RuleRCE             = 910220
	RuleLFI             = 910230
	RuleWebshell        = 910240
)

func knownRule(id int) bool {
	switch id {
	case RuleDangerousMethod, RulePathTraversal, RuleSensitivePath,
		RuleSQLi, RuleXSS, RuleRCE, RuleLFI, RuleWebshell:
		return true
	}
	return false
}

// Hit 是一次命中的检测结果。Param 为空表示 URL 路径或请求级命中。
type Hit struct {
	Rule   int
	Param  string
	Reason string
}

var (
	reSensitivePath = regexp.MustCompile(`(?i)(?:^|/)(?:\.env(?:\.[^/]*)?|\.git(?:/|$)|\.svn(?:/|$)|\.hg(?:/|$)|\.ds_store|wp-config\.php(?:\.(?:bak|old|save|swp|txt|zip))?|web\.config|composer\.(?:json|lock)|package-lock\.json|yarn\.lock|docker-compose\.ya?ml|id_rsa(?:\.pub)?|authorized_keys|proc/self/(?:environ|cmdline)|etc/(?:passwd|shadow|group|hosts|sudoers)|web-inf/web\.xml|meta-inf/application\.xml|server-status|server-info)(?:/|$)`)
	reSQLMeta       = regexp.MustCompile(`(?i)(?:union\s+(?:all\s+)?select\b|;\s*(?:select|insert|update|delete|drop|alter|truncate)\b|\b(?:sleep|benchmark|pg_sleep|extractvalue|updatexml)\s*\(|\binto\s+(?:out|dump)file\b|(?:'|"|\))\s*(?:or|and)\s+(?:'[^']*'|\d+)\s*=\s*(?:'[^']*'|\d+)|\b(?:or|and)\s+\d+\s*=\s*\d+\b)`)
	reRCEPatterns   = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\$\{jndi:(?:ldap|rmi|dns|iiop|http)s?://`),
		regexp.MustCompile(`(?i)(?:runtime\.getruntime\(\)\.exec|processbuilder\s*\(|java\.lang\.runtime)`),
		regexp.MustCompile(`(?i)(?:;|&&|\|\||\||` + "`" + `|\$\(|\r|\n)\s*(?:cat|ls|id|whoami|uname|wget|curl|bash|sh|zsh|nc|ncat|python[0-9.]*|perl|busybox|chmod|rm)\b`),
		regexp.MustCompile(`(?i)(?:^|\s)/(?:bin|usr/bin)/(?:sh|bash|wget|curl|nc)\b`),
	}
	reLFIPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)(?:^|/)(?:etc/(?:passwd|shadow|group|hosts|sudoers)|proc/self/(?:environ|cmdline)|web-inf/web\.xml|meta-inf/application\.xml)(?:$|[?#/])`),
		regexp.MustCompile(`(?i)(?:php|expect|zip|phar)://(?:filter|input|text/plain|data)`),
		regexp.MustCompile(`(?i)data://text/plain;base64,`),
	}
	reCommandValue = regexp.MustCompile(`(?i)(?:^|[\s;|&])(?:cat|ls|id|whoami|uname|wget|curl|bash|sh|nc|whoami|ipconfig|net\s+user)\b`)
	reScriptEval   = regexp.MustCompile(`(?i)(?:eval|assert|system|exec|shell_exec|passthru|popen)\s*\(|base64_decode\s*\(`)
	reFilename     = regexp.MustCompile(`(?i)\.(?:php[0-9]?|phtml|jsp|jspx|asp|aspx|ashx|asmx)(?:$|/)`)
	webshellParams = map[string]bool{"cmd": true, "command": true, "exec": true, "shell": true, "eval": true, "system": true}
)

func decodeLayers(s string, layers int, query bool) string {
	for range layers {
		var next string
		var err error
		if query {
			next, err = url.QueryUnescape(s)
		} else {
			next, err = url.PathUnescape(s)
		}
		if err != nil || next == s {
			break
		}
		s = next
	}
	return s
}

func pathTarget(q Request) string {
	raw := q.Path
	if q.URI != "" {
		raw = q.URI
		if i := strings.IndexByte(raw, '?'); i >= 0 {
			raw = raw[:i]
		}
	}
	return decodeLayers(raw, 2, false)
}

type paramValue struct {
	Name  string
	Value string
}

// requestParams 只检查 query 与 urlencoded 表单；JSON 与 multipart 的自由文本不参与内容规则，
// 避免聊天内容、代码片段、文章正文被当作 SQL/XSS 而误杀。
func requestParams(q Request) []paramValue {
	var out []paramValue
	if raw := queryPart(q.URI); raw != "" {
		out = append(out, parseValues(raw)...)
	}
	mediaType, _, _ := mime.ParseMediaType(q.Headers.Get("Content-Type"))
	if mediaType == "application/x-www-form-urlencoded" && len(q.Body) > 0 {
		out = append(out, parseValues(string(q.Body))...)
	}
	return out
}

func queryPart(uri string) string {
	if i := strings.IndexByte(uri, '?'); i >= 0 {
		return uri[i+1:]
	}
	return ""
}

// parseValues 按 & 拆分参数名和值并逐项解码。标准库 ParseQuery 会因值里出现未编码的 ;
// 返回错误并丢掉参数名，这里保留参数名与值，且同一参数的多个值不会互相覆盖。
func parseValues(raw string) []paramValue {
	var out []paramValue
	for _, pair := range strings.Split(raw, "&") {
		if pair == "" {
			continue
		}
		key, value, ok := strings.Cut(pair, "=")
		if !ok {
			out = append(out, paramValue{Name: "", Value: decodeLayers(pair, 2, true)})
			continue
		}
		out = append(out, paramValue{Name: decodeLayers(key, 2, true), Value: decodeLayers(value, 2, true)})
	}
	return out
}

// inspectRequest 按确定性优先级返回所有命中，由 Evaluate 结合例外决定是否放行。
func inspectRequest(q Request) []Hit {
	var hits []Hit
	switch strings.ToUpper(q.Method) {
	case "TRACE", "TRACK", "CONNECT":
		hits = append(hits, Hit{Rule: RuleDangerousMethod, Reason: "bad_method"})
	}
	path := pathTarget(q)
	if path != "" {
		normalized := strings.ReplaceAll(path, `\`, "/")
		if strings.ContainsRune(normalized, '\x00') || hasDotDotSegment(normalized) {
			hits = append(hits, Hit{Rule: RulePathTraversal, Reason: "traversal"})
		} else if reSensitivePath.MatchString(normalized) {
			hits = append(hits, Hit{Rule: RuleSensitivePath, Reason: "sensitive_path"})
		}
	}
	for _, p := range requestParams(q) {
		hits = append(hits, paramHits(p, path)...)
	}
	if mediaType, _, _ := mime.ParseMediaType(q.Headers.Get("Content-Type")); len(q.Body) > 0 && (mediaType == "application/json" || strings.HasSuffix(mediaType, "+json")) {
		body := bytes.TrimPrefix(q.Body, []byte{0xEF, 0xBB, 0xBF})
		if !json.Valid(body) {
			hits = append(hits, Hit{Reason: "parse"})
		}
	}
	return hits
}

func hasDotDotSegment(path string) bool {
	for _, seg := range strings.Split(path, "/") {
		if len(seg) >= 2 && strings.Trim(seg, ".") == "" {
			return true
		}
	}
	return false
}

func paramHits(p paramValue, path string) []Hit {
	var hits []Hit
	if sqliValue(p.Value) {
		hits = append(hits, Hit{Rule: RuleSQLi, Param: p.Name, Reason: "sqli"})
	}
	if xssValue(p.Value) {
		hits = append(hits, Hit{Rule: RuleXSS, Param: p.Name, Reason: "xss"})
	}
	for _, re := range reRCEPatterns {
		if re.MatchString(p.Value) {
			hits = append(hits, Hit{Rule: RuleRCE, Param: p.Name, Reason: "rce"})
			break
		}
	}
	for _, re := range reLFIPatterns {
		if re.MatchString(p.Value) {
			hits = append(hits, Hit{Rule: RuleLFI, Param: p.Name, Reason: "lfi"})
			break
		}
	}
	if webshellParams[strings.ToLower(p.Name)] && (reScriptEval.MatchString(p.Value) || reFilename.MatchString(path) && reCommandValue.MatchString(p.Value)) {
		hits = append(hits, Hit{Rule: RuleWebshell, Param: p.Name, Reason: "webshell"})
	}
	return hits
}

func sqliValue(value string) bool {
	if value == "" {
		return false
	}
	strong := reSQLMeta.MatchString(value)
	if !strong && !strings.ContainsAny(value, `'"`) {
		return false
	}
	if strong {
		return true
	}
	ok, _ := libinjection.IsSQLi(value)
	return ok
}

func xssValue(value string) bool {
	if value == "" {
		return false
	}
	decoded := html.UnescapeString(value)
	if !strings.ContainsAny(decoded, `<>'"`) && !strings.Contains(strings.ToLower(decoded), "javascript:") {
		return false
	}
	return libinjection.IsXSS(decoded)
}
