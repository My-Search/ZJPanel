package edgewaf

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"encoding/json"
	"io"
	"mime"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"zjpanel/backend/internal/wafdetect"
)

// 公共策略与历史事件的规则号保持不变。
const (
	RuleDangerousMethod = wafdetect.DangerousMethod
	RulePathTraversal   = wafdetect.PathTraversal
	RuleSensitivePath   = wafdetect.SensitivePath
	RuleSQLi            = wafdetect.SQLi
	RuleXSS             = wafdetect.XSS
	RuleRCE             = wafdetect.RCE
	RuleLFI             = wafdetect.LFI
	RuleWebshell        = wafdetect.Webshell
)

func knownRule(id int) bool { return wafdetect.Reason(id) != "" }

// 只解码需要解析的正文副本。原始和解压后的大小都受同一策略限制，不影响转发数据。
func decodedBody(q Request, limit int) ([]byte, string) {
	if len(q.Body) == 0 {
		return nil, ""
	}
	var r io.ReadCloser
	var err error
	switch strings.ToLower(strings.TrimSpace(strings.Join(q.Headers.Values("Content-Encoding"), ","))) {
	case "", "identity":
		return q.Body, ""
	case "gzip", "x-gzip":
		r, err = gzip.NewReader(bytes.NewReader(q.Body))
	case "deflate":
		r, err = zlib.NewReader(bytes.NewReader(q.Body))
	default:
		return nil, "parse"
	}
	if err != nil {
		return nil, "parse"
	}
	defer r.Close()
	body, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if len(body) > limit {
		return nil, "incomplete"
	}
	if err != nil {
		return nil, "parse"
	}
	return body, ""
}

type Evidence = wafdetect.Evidence

type compiledCondition struct {
	Condition
	pattern *regexp.Regexp
}
type fieldKey struct{ location, name string }
type inspection struct {
	profile       Profile
	scope         wafdetect.Scope
	needs         map[string]bool
	fields        map[fieldKey][]string
	deadline      time.Time
	count         int
	partial       bool
	invalidForm   bool
	bodyInspected bool
	evidence      []Evidence
	primary       Evidence
	reason        string
	observe       bool
}

func (in *inspection) overBudget() bool {
	return !in.deadline.IsZero() && time.Now().After(in.deadline)
}
func (in *inspection) step() bool { return in.consume(fieldUnits) }

func (in *inspection) consume(units int) bool {
	in.count += units
	return in.count <= maxFields*fieldUnits && !in.overBudget()
}
func (in *inspection) matchField(f wafdetect.Field) {
	if !in.needs[f.Location] {
		return
	}
	if in.fields == nil {
		in.fields = make(map[fieldKey][]string)
	}
	k := fieldKey{f.Location, f.Name}
	in.fields[k] = append(in.fields[k], f.Value)
}
func (in *inspection) matches(conditions []compiledCondition) bool {
	for _, c := range conditions {
		if in.overBudget() || !slices.ContainsFunc(in.fields[fieldKey{c.Location, c.Name}], c.pattern.MatchString) {
			return false
		}
	}
	return true
}
func (in *inspection) ruleIDs() string {
	var ids []string
	for _, v := range in.evidence {
		id := strconv.Itoa(v.Rule)
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return strings.Join(ids, ",")
}
func (in *inspection) signal(h wafdetect.Match, extra bool) {
	p := in.profile
	mode := p.RuleModes[h.Rule]
	if mode == "off" || extra && !p.enhanced() || in.scope.Exempt(h) {
		return
	}
	item := h.Evidence(mode == "observe" || extra && p.Inspection != "block")
	observe := item.Observe
	// 优先保留真正拒绝请求的依据；动作相同时采用更强证据，不覆盖已有策略约束。
	primary := in.reason == "" || in.observe && !observe ||
		in.observe == observe && in.primary.Rule != 0 && h.Strength() > in.primary.Strength()
	if primary {
		in.primary = item
		in.reason = wafdetect.Reason(h.Rule)
		in.observe = observe
	}
	if len(in.evidence) < 12 {
		if !slices.Contains(in.evidence, item) {
			in.evidence = append(in.evidence, item)
		}
	} else if primary {
		in.evidence[11] = item
	}
}
func (in *inspection) field(f wafdetect.Field) string {
	if len(f.Value) > maxFieldBytes || len(f.Name) > 512 {
		return "complexity"
	}
	in.matchField(f)
	if in.profile.enhanced() {
		in.scope.InspectField(f, true, func(h wafdetect.Match) bool { in.signal(h, true); return !in.overBudget() })
	}
	return ""
}
func (in *inspection) issue(reason string, extra bool) {
	if reason == "" {
		return
	}
	switch reason {
	case "parse", "incomplete", "complexity":
		in.partial = true
	}
	observe := extra && in.profile.Inspection != "block"
	if observe && in.reason != "" && !in.observe {
		return
	}
	in.reason = reason
	in.observe = observe
	in.primary = Evidence{}
}

func (e *Engine) inspect(q Request, p Profile, now, start time.Time, needs map[string]bool) inspection {
	in := inspection{scope: wafdetect.Scope{Site: q.Site, Method: q.Method, Path: q.Path, Exceptions: e.exceptions, Now: now}, profile: p, needs: needs, partial: q.BodySkipped}
	if p.BudgetMS > 0 {
		in.deadline = start.Add(time.Duration(p.BudgetMS) * time.Millisecond)
	} else if p.enhanced() || len(needs) > 0 {
		in.deadline = start.Add(200 * time.Millisecond)
	}
	media, _, err := mime.ParseMediaType(q.Headers.Get("Content-Type"))
	isJSON := media == "application/json" || strings.HasSuffix(media, "+json")
	isXML := media == "application/xml" || media == "text/xml" || strings.HasSuffix(media, "+xml")
	isForm := media == "application/x-www-form-urlencoded"
	multipart := strings.HasPrefix(strings.ToLower(q.Headers.Get("Content-Type")), "multipart/")
	text := strings.HasPrefix(media, "text/") && !isXML
	if err != nil && q.Headers.Get("Content-Type") != "" && p.enhanced() {
		in.signal(wafdetect.Match{Rule: wafdetect.Protocol, Location: "header", Param: "Content-Type"}, true)
	}
	if isJSON || isForm || multipart || isXML && (p.enhanced() || in.needs["xml"]) || text && (p.enhanced() || in.needs["text"]) {
		body, reason := decodedBody(q, p.BodyKB*1024)
		if reason != "" {
			in.issue(reason, isXML || text)
			if !in.observe {
				return in
			}
		}
		q.Body = body
	}
	for h := range in.scope.RequestMatches(q.URI) {
		in.signal(h, false)
	}
	_, query, _ := strings.Cut(q.URI, "?")
	inputs := [2]string{query, ""}
	if isForm {
		inputs[1] = string(q.Body)
		if p.ParseMode == "observe" || p.ParseMode == "block" {
			in.invalidForm = !validEncoding(inputs[1])
		}
	}
	for i, data := range inputs {
		loc := "query"
		if i == 1 {
			loc = "form"
		}
		for f := range wafdetect.Fields(data, loc) {
			if in.overBudget() {
				return in
			}
			if (p.enhanced() || in.needs[loc]) && (!in.step() || len(f.Value) > maxFieldBytes || len(f.Name) > 512) {
				in.issue("complexity", true)
				if !in.observe {
					return in
				}
			} else {
				in.matchField(f)
			}
			in.scope.InspectField(f, p.enhanced(), func(h wafdetect.Match) bool {
				in.signal(h, h.Extended)
				return !in.overBudget()
			})
		}
	}
	if p.enhanced() || in.needs["header"] || in.needs["cookie"] {
		in.issue(in.headers(q.Headers), true)
	}
	switch {
	case multipart:
		reason := in.files(q)
		in.issue(reason, reason == "complexity")
	case isJSON && len(q.Body) > 0:
		body := bytes.TrimPrefix(q.Body, []byte{0xEF, 0xBB, 0xBF})
		if !json.Valid(body) {
			in.issue("parse", false)
		} else if p.enhanced() || in.needs["json"] {
			in.issue(in.jsonBody(body), true)
		}
	case isXML && (p.enhanced() || in.needs["xml"]) && len(q.Body) > 0:
		in.issue(in.xmlBody(q.Body), true)
	case text && (p.enhanced() || in.needs["text"]):
		in.issue(in.field(wafdetect.Field{Location: "text", Value: string(q.Body)}), true)
	}
	// 仅统计完整走过内容检测的正文；收到字节、只验 JSON 语法或只匹配访问条件都不等于扩展检查。
	in.bodyInspected = p.enhanced() && len(q.Body) > 0 && !in.partial &&
		(isForm || isJSON || isXML || multipart || text) && !strings.HasPrefix(in.reason, "file_")
	return in
}
