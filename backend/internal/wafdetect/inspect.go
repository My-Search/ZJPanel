// Package wafdetect 统一实时与访问日志可见的攻击证据。检测不负责封禁，也不记录原始值。
package wafdetect

import (
	"iter"
	"net/url"
	"path"
	"strings"
	"time"
)

const (
	DangerousMethod = 910100
	PathTraversal   = 910110
	SensitivePath   = 910120
	SQLi            = 910200
	XSS             = 910210
	RCE             = 910220
	LFI             = 910230
	Webshell        = 910240
	RFI             = 910250
	SSRF            = 910260
	XXE             = 910270
	SSTI            = 910280
	NoSQL           = 910290
	Protocol        = 910300
	Upload          = 910310
	LDAP            = 910320
	XPath           = 910330
)

var reasons = map[int]string{
	LDAP: "ldap", XPath: "xpath",
	DangerousMethod: "bad_method", PathTraversal: "traversal", SensitivePath: "sensitive_path",
	SQLi: "sqli", XSS: "xss", RCE: "rce", LFI: "lfi", Webshell: "webshell",
	RFI: "rfi", SSRF: "ssrf", XXE: "xxe", SSTI: "ssti", NoSQL: "nosql", Protocol: "protocol", Upload: "upload",
}

func Reason(rule int) string { return reasons[rule] }

type Exception struct {
	Site     string `json:"site"`
	Path     string `json:"path"`
	Method   string `json:"method"`
	Rule     int    `json:"rule"`
	Arg      string `json:"arg"`
	Location string `json:"location,omitempty"`
	Expires  int64  `json:"expires,omitempty"`
}

// Exceptions 发布后不可变。精确匹配单个字段，绝不提前放行同请求的其他参数或规则。
type Exceptions map[Exception]int64

func Index(items []Exception) Exceptions {
	if len(items) == 0 {
		return nil
	}
	set := make(Exceptions, len(items))
	for _, x := range items {
		until := x.Expires
		x.Expires = 0
		if prev, ok := set[x]; !ok || until == 0 || prev != 0 && until > prev {
			set[x] = until
		}
	}
	return set
}

type Scope struct {
	Site, Method, Path string
	Exceptions         Exceptions
	Now                time.Time
}

type Match struct {
	Extended     bool // 只适用于显式启用扩展检测的配置，与规则编号无关
	Location     string
	Rule         int
	Param, Value string // Value 仅供本次规则试算，不持久化
	Weak         bool   // 弱信号仅供观察，不能升级为拦截或自动封禁
	RequestOnly  bool   // 足以保护当前资源，但不能作为封禁整个 IP 的证据
}

// LogPath 从访问日志中的原始请求目标还原常规 Nginx $uri，保留尾斜杠边界。
func LogPath(uri string) string {
	p, _, _ := strings.Cut(uri, "?")
	if decoded, err := url.PathUnescape(p); err == nil {
		p = decoded
	}
	if !strings.HasPrefix(p, "/") {
		return p
	}
	clean := path.Clean(p)
	if clean != "/" && (strings.HasSuffix(p, "/") || strings.HasSuffix(p, "/.") || strings.HasSuffix(p, "/..")) {
		clean += "/"
	}
	return clean
}

// 先拆分原始参数再解码；只在第一层将表单的 + 视为空格，保留编码后的字面加号。
func decode(raw string, query bool) string {
	if query && strings.Contains(raw, "+") {
		raw = strings.ReplaceAll(raw, "+", " ")
	}
	for range 2 {
		if !strings.Contains(raw, "%") {
			break
		}
		next, err := url.PathUnescape(raw)
		if err != nil {
			break
		}
		raw = next
	}
	return raw
}

// Exempt 在每次判定时检查有效期，不依赖重新发布。未指定位置的例外只覆盖原有输入面。
func (s Scope) Exempt(m Match) bool {
	if len(s.Exceptions) == 0 {
		return false
	}
	x := Exception{Site: s.Site, Path: s.Path, Method: strings.ToUpper(s.Method), Rule: m.Rule, Arg: m.Param, Location: m.Location}
	active := func() bool {
		until, ok := s.Exceptions[x]
		if !ok || until == 0 {
			return ok
		}
		now := s.Now
		if now.IsZero() {
			now = time.Now()
		}
		return now.Unix() < until
	}
	if active() {
		return true
	}
	switch m.Location {
	case "method", "path", "query", "form":
		x.Location = ""
		return active()
	}
	return false
}

// Fields 先切分再解码，保留重复字段，不用 map 覆盖同名参数。
type Field struct{ Location, Name, Value string }

func Fields(data, location string) iter.Seq[Field] {
	return func(yield func(Field) bool) {
		for pair := range strings.SplitSeq(data, "&") {
			if pair == "" {
				continue
			}
			key, value, ok := strings.Cut(pair, "=")
			if !ok {
				key, value = "", key
			}
			if !yield(Field{location, decode(key, true), decode(value, true)}) {
				return
			}
		}
	}
}

func (s Scope) RequestMatches(uri string) iter.Seq[Match] {
	return func(yield func(Match) bool) {
		emit := func(m Match) bool { return s.Exempt(m) || yield(m) }
		method := strings.ToUpper(s.Method)
		switch method {
		case "TRACE", "TRACK", "CONNECT":
			if !emit(Match{Location: "method", Rule: DangerousMethod, Value: method}) {
				return
			}
		}
		p := s.normalPath(uri)
		if traversal(p) {
			if !emit(Match{Location: "path", Rule: PathTraversal, Value: p}) {
				return
			}
		} else if target := SensitiveTarget(p); target != "" {
			if !emit(Match{Location: "path", Rule: SensitivePath, Value: p, Weak: publicArtifact.MatchString(target)}) {
				return
			}
		}
		if strings.Contains(p, "<") && xssStrength(p) != noMatch {
			emit(Match{Location: "path", Rule: XSS, Value: p})
		}
	}
}
func (s Scope) normalPath(uri string) string {
	raw, _, _ := strings.Cut(uri, "?")
	if raw == "" {
		raw = s.Path
	}
	return strings.ReplaceAll(decode(raw, false), `\`, "/")
}

// 访问日志与实时检测共用同一个请求/字段入口；扩展检查只由显式开启的策略调用。
func (s Scope) Inspect(uri, form string) iter.Seq[Match] {
	return func(yield func(Match) bool) {
		for m := range s.RequestMatches(uri) {
			if !yield(m) {
				return
			}
		}
		_, query, _ := strings.Cut(uri, "?")
		for _, src := range []struct{ data, loc string }{{query, "query"}, {form, "form"}} {
			if src.data == "" {
				continue
			}
			for f := range Fields(src.data, src.loc) {
				if !s.InspectField(f, false, yield) {
					return
				}
			}
		}
	}
}

// fieldLeaf 还原表单、JSON 和 XML 中嵌套字段的末级名，只用于判断语境，不改变例外匹配。
func fieldLeaf(name string) string {
	name = strings.TrimRight(name, "[]")
	if i := strings.LastIndexAny(name, "[./"); i >= 0 {
		name = name[i+1:]
	}
	return strings.ToLower(name)
}

func (s Scope) InspectField(f Field, extended bool, yield func(Match) bool) bool {
	emit := func(m Match) bool { m.Location = f.Location; return s.Exempt(m) || yield(m) }
	if strings.ContainsAny(f.Name, `'"<>()`) && !inspectValue(s.Path, "", f.Name, emit) {
		return false
	}
	if f.Value != "" && !inspectValue(s.Path, f.Name, f.Value, emit) {
		return false
	}
	if extended {
		return extraSignals(f, emit)
	}
	return true
}

func traversal(p string) bool {
	if strings.ContainsRune(p, '\x00') {
		return true
	}
	if strings.Contains(p, "..") {
		for part := range strings.SplitSeq(p, "/") {
			if part == ".." {
				return true
			}
		}
	}
	return false
}
