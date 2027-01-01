package waf

import (
	"regexp"
	"strings"

	"zjpanel/backend/internal/wafdetect"
)

// 仅自定义正则使用原有的拼接、解码语义，内置规则与实时检测共用逐字段解析。
type scan struct{ pathD, queryD, ua, referer string }

func newScan(req Request) *scan {
	path, query := splitPath(req.Path)
	return &scan{pathD: decodeLayers(path, 3), queryD: decodeLayers(query, 3), ua: req.UA, referer: decodeLayers(req.Referer, 2)}
}

func builtinRules() []Rule {
	return []Rule{
		{ID: CatSQLi, Name: "SQL 注入", Category: CatSQLi, Severity: SevHigh, Action: ActionBlock, Enabled: true, Builtin: true,
			Desc: "按参数核实 SQL 结构和词法信号，孤立函数特征只观察"},
		{ID: CatXSS, Name: "XSS 跨站脚本", Category: CatXSS, Severity: SevHigh, Action: ActionBlock, Enabled: true, Builtin: true,
			Desc: "对查询串参数值做 libinjection 判定，并要求含可执行上下文信号（标签/事件/伪协议）"},
		{ID: CatRCE, Name: "命令/代码执行", Category: CatRCE, Severity: SevHigh, Action: ActionBlock, Enabled: true, Builtin: true,
			Desc: "结合命令拼接、参数和执行上下文检测，不依赖孤立关键词"},
		{ID: CatLFI, Name: "路径穿越/文件读取", Category: CatLFI, Severity: SevHigh, Action: ActionBlock, Enabled: true, Builtin: true,
			Desc: "路径穿越和敏感文件访问特征"},
		{ID: CatWebshell, Name: "Webshell 访问", Category: CatWebshell, Severity: SevHigh, Action: ActionBlock, Enabled: true, Builtin: true,
			Desc: "控制参数与实际命令或代码执行特征组合"},
		{ID: CatScanner, Name: "扫描器 UA", Category: CatScanner, Severity: SevMedium, Action: ActionObserve, Enabled: true, Builtin: true,
			Desc: "按独立工具名识别，仅记录，不凭 UA 封禁"},
		{ID: CatSensitive, Name: "敏感路径探测", Category: CatSensitive, Severity: SevMedium, Action: ActionObserve, Enabled: true, Builtin: true,
			Desc: "敏感文件及失败的后台路径探测；默认只观察"},
	}
}

func isBuiltin(id string) bool {
	switch id {
	case CatSQLi, CatXSS, CatRCE, CatLFI, CatWebshell, CatScanner, CatSensitive:
		return true
	}
	return false
}

// UA 是客户端自报信息，即使命中了工具名也不是主动攻击的证据。
var scannerUA = regexp.MustCompile(`(?i)\b(?:sqlmap|nikto|nmap|masscan|zmap|dirbuster|dirb|gobuster|wfuzz|ffuf|wpscan|joomscan|droopescan|acunetix|w3af|netsparker|appscan|openvas|nessus|nuclei|zgrab|fscan|goby|vega|jaeles|xray|awvs|whatweb|skipfish|arachni|censys|shodan|qualys|hydra|medusa)\b`)

func builtinMatches(req Request, exceptions wafdetect.Exceptions) map[string]wafdetect.Match {
	var hits map[string]wafdetect.Match
	add := func(id string, h wafdetect.Match) {
		if hits == nil {
			hits = make(map[string]wafdetect.Match)
		}
		// 每个类别每个请求最多一条；弱信号不能遮蔽同类的明确攻击。
		if prev, ok := hits[id]; !ok || h.Strength() > prev.Strength() {
			hits[id] = h
		}
	}
	scope := wafdetect.Scope{Site: strings.ToLower(req.Site), Method: req.Method, Path: wafdetect.LogPath(req.Path), Exceptions: exceptions}
	for h := range scope.Inspect(req.Path, "") {
		switch h.Rule {
		case wafdetect.DangerousMethod:
			continue // 方法限制由实时层负责
		case wafdetect.PathTraversal:
			add(CatLFI, h)
		case wafdetect.SensitivePath:
			add(CatSensitive, h)
		default:
			add(wafdetect.Reason(h.Rule), h)
		}
	}
	if req.Status >= 400 && req.Status < 500 && wafdetect.SensitiveTarget(scope.Path) == "" && wafdetect.ProbeTarget(scope.Path) != "" {
		add(CatSensitive, wafdetect.Match{Location: "path", Value: scope.Path, Weak: true})
	}
	if scannerUA.MatchString(req.UA) {
		add(CatScanner, wafdetect.Match{Location: "header", Param: "User-Agent", Value: req.UA, Weak: true})
	}
	return hits
}
