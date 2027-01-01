package wafdetect

import (
	"net/netip"
	"net/url"
	"regexp"
	"strings"
)

// 只从请求本身提取证据，不发起 DNS 或 HTTP 请求；内网链接本身不足以判定为攻击。
var (
	// 要求结构边界和注入语境同时成立，正常的目录筛选或 XML 路径不触发。
	ldapBreak         = regexp.MustCompile(`(?i)(?:\*|[^()\s]+)\)\s*\(\s*[|&!]\s*\(\s*(?:uid|cn|objectclass|mail|samaccountname)\s*=\s*\*\s*\)`)
	xpathBreak        = regexp.MustCompile(`(?i)(?:['"]\s*\]|['"]\s+(?:or|and)\s+)(?:\s*\|\s*//[a-z_*]|\s*(?:count|string-length|substring|normalize-space|local-name|name)\s*\(\s*(?:/|@|\.))`)
	templateExecution = regexp.MustCompile(`(?is)(?:\{\{|\{%|<#assign|\$\{).{0,200}(?:__subclasses__|__globals__|freemarker\.template\.utility\.execute|runtime\.getruntime\(|\.getclass\(\)).{0,160}(?:\}\}|%\}|\}|>)`)
	remoteScript      = regexp.MustCompile(`(?i)\.(?:php[0-9]?|phtml|jsp|aspx?|cgi|phar)(?:/|$)`)
	queryOperator     = regexp.MustCompile(`(?i)(?:^|\.|\[)\$(?:where|ne|gt|gte|lt|lte|regex|nin|exists|expr|function)\]?$`)
)

func extraSignals(f Field, emit func(Match) bool) bool {
	hit := func(id int, weak bool) bool {
		return emit(Match{Extended: true, Rule: id, Param: f.Name, Value: f.Value, Weak: weak})
	}
	if strings.Contains(f.Value, ")") && ldapBreak.MatchString(f.Value) && !hit(LDAP, false) {
		return false
	}
	if strings.ContainsAny(f.Value, `'"`) && xpathBreak.MatchString(f.Value) && !hit(XPath, false) {
		return false
	}
	if queryOperator.MatchString(f.Name) {
		// 普通数据过滤表达式也可能使用查询操作符，不将合法筛选单独视为攻击。
		key := strings.ToLower(strings.TrimSuffix(f.Name, "]"))
		executable := (strings.HasSuffix(key, "$where") || strings.HasSuffix(key, "$function")) && strings.Contains(f.Value, "function(")
		if !hit(NoSQL, !executable) {
			return false
		}
	}
	v := strings.TrimSpace(f.Value)
	if strings.ContainsAny(v, "{<") && templateExecution.MatchString(v) && !hit(SSTI, false) {
		return false
	}
	if !strings.Contains(v, "://") {
		return true
	}
	name := fieldLeaf(f.Name)
	u, err := url.Parse(v)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return true
	}
	switch name {
	case "include", "require", "template", "file", "page":
		// page 常用于上报当前页面，仅凭脚本页面 URL 没有远程加载语义。
		if remoteScript.MatchString(u.Path) && !hit(RFI, name == "page") {
			return false
		}
	case "url", "target", "dest", "endpoint", "proxy", "callback", "webhook", "image", "src", "fetch":
		host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
		ip, _ := netip.ParseAddr(host)
		ip = ip.Unmap()
		if host == "metadata.google.internal" || ip.IsLinkLocalUnicast() {
			return hit(SSRF, false)
		}
		if ip.IsPrivate() || ip.IsLoopback() || ip.IsUnspecified() || host == "localhost" {
			return hit(SSRF, true)
		}
	}
	return true
}
