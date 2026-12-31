package edgewaf

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/corazawaf/coraza/v3"
	"github.com/corazawaf/coraza/v3/types/variables"
	"github.com/oschwald/maxminddb-golang"
)

type Request struct {
	Site, IP, Method, URI, Path, Protocol string
	Port, ServerPort                      int
	ServerIP                              string
	Headers                               http.Header
	Body                                  []byte
	Incomplete                            bool
}

type Decision struct {
	Code  int
	Proof string
	Event Event
}

type compiledRule struct {
	Rule
	agent *regexp.Regexp
	ips   []netip.Prefix
}

type Engine struct {
	config  Config
	engines map[string]coraza.WAF
	rules   []compiledRule
	asn     *maxminddb.Reader
	country *maxminddb.Reader
	limits  limiter
	key     [32]byte
}

func Compile(dir string, c Config) (*Engine, error) {
	if err := c.validate(); err != nil {
		return nil, err
	}
	e := &Engine{config: c, engines: map[string]coraza.WAF{}}
	if _, err := rand.Read(e.key[:]); err != nil {
		return nil, err
	}
	cache := map[string]coraza.WAF{}
	for _, name := range c.activeProfiles() {
		p := c.Profiles[name]
		directives := c.directives(p)
		key := p.Bundle + directives
		if cached := cache[key]; cached != nil {
			e.engines[name] = cached
			continue
		}
		// 限制不同 CRS 实例数，避免策略组合导致单次发布占用过多内存。
		if len(cache) >= 8 {
			return nil, ErrInvalid
		}
		root, err := rulesFS(dir, p.Bundle)
		if err != nil {
			return nil, err
		}
		w, err := coraza.NewWAF(coraza.NewWAFConfig().WithRootFS(root).WithDirectives("Include @coraza.conf-recommended\nInclude @crs-setup.conf.example\n" + directives + "Include @owasp_crs/*.conf\n"))
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrBundle, err)
		}
		cache[key] = w
		e.engines[name] = w
	}
	for _, r := range c.Rules {
		if r.Disabled {
			continue
		}
		cr := compiledRule{Rule: r}
		cr.agent, _ = regexp.Compile(r.Agent)
		for _, s := range c.Groups[r.IPGroup] {
			n, _ := prefix(s)
			cr.ips = append(cr.ips, n)
		}
		if r.Country != "" && e.country == nil {
			var err error
			e.country, err = maxminddb.Open(filepath.Join(filepath.Dir(dir), "geoip", "GeoLite2-Country.mmdb"))
			if err != nil {
				e.Close()
				return nil, ErrInvalid
			}
		}
		if r.ASN != 0 && e.asn == nil {
			var err error
			e.asn, err = maxminddb.Open(filepath.Join(filepath.Dir(dir), "geoip", "GeoLite2-ASN.mmdb"))
			if err != nil {
				e.Close()
				return nil, ErrInvalid
			}
		}
		e.rules = append(e.rules, cr)
	}
	sort.SliceStable(e.rules, func(i, j int) bool { return e.rules[i].Priority < e.rules[j].Priority })
	return e, nil
}

func (e *Engine) Close() {
	if e.asn != nil {
		_ = e.asn.Close()
	}
	if e.country != nil {
		_ = e.country.Close()
	}
}

// 同一请求中多条组合规则共用查询结果，不信任来自客户端的地理位置请求头。
type sourceInfo struct {
	country string
	asn     uint
}

func (e *Engine) source(ip string) sourceInfo {
	var info sourceInfo
	if e.country != nil {
		var rec struct {
			Country struct {
				Code string `maxminddb:"iso_code"`
			} `maxminddb:"country"`
		}
		if e.country.Lookup(net.ParseIP(ip), &rec) == nil {
			info.country = rec.Country.Code
		}
	}
	if e.asn != nil {
		var rec struct {
			Number uint `maxminddb:"autonomous_system_number"`
		}
		if e.asn.Lookup(net.ParseIP(ip), &rec) == nil {
			info.asn = rec.Number
		}
	}
	return info
}

// 分类仅用于记录、挑战和限制，不能作为可信身份或免检凭据。
var (
	crawlerUA    = regexp.MustCompile(`(?i)(bot\b|crawler|spider|slurp|archiver)`)
	automationUA = regexp.MustCompile(`(?i)(headlesschrome|puppeteer|playwright|selenium|python-requests|go-http-client|curl/|wget/)`)
)

func clientMatches(kind, ua string) bool {
	switch kind {
	case "":
		return true
	case "empty":
		return strings.TrimSpace(ua) == ""
	case "crawler":
		return crawlerUA.MatchString(ua)
	case "automation":
		return automationUA.MatchString(ua)
	default:
		return false
	}
}

func (r compiledRule) matches(q Request, src sourceInfo, now time.Time) bool {
	if r.Site != "" && r.Site != q.Site || r.Method != "" && r.Method != q.Method || !strings.HasPrefix(q.Path, r.Prefix) {
		return false
	}
	ua := q.Headers.Get("User-Agent")
	if !clientMatches(r.Client, ua) || !r.agent.MatchString(ua) {
		return false
	}
	if len(r.Hours) == 2 {
		h, a, b := now.UTC().Hour(), r.Hours[0], r.Hours[1]
		if (a < b && (h < a || h >= b)) || (a > b && h < a && h >= b) {
			return false
		}
	}
	if r.ASN != 0 && src.asn != r.ASN || r.Country != "" && src.country != r.Country {
		return false
	}
	if r.IPGroup == "" {
		return true
	}
	ip, _ := netip.ParseAddr(q.IP)
	for _, p := range r.ips {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// 只根据本机回传的 server_name 选择策略，不信任客户端 Host。GET 验证仅证明浏览器可交互，
// 不对 API/POST 进行跳转，也不豁免后续 CRS 检查。
func (e *Engine) proof(q Request, period int64) string {
	h := hmac.New(sha256.New, e.key[:])
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%d", q.Site, q.IP, q.Headers.Get("User-Agent"), period)
	return hex.EncodeToString(h.Sum(nil))
}

func (e *Engine) checkBrowser(q Request, now time.Time) string {
	t := now.Unix() / 300
	cookie, err := (&http.Request{Header: q.Headers}).Cookie("zjp_verified")
	if err == nil {
		for _, p := range []int64{t, t - 1} {
			if hmac.Equal([]byte(e.proof(q, p)), []byte(cookie.Value)) {
				return ""
			}
		}
	}
	return e.proof(q, t)
}

func (e *Engine) Evaluate(q Request, now time.Time) Decision {
	name, scope := e.config.resolve(q.Site, q.Path, q.Method)
	p := e.config.Profiles[name]
	if p.Mode == "off" {
		return Decision{}
	}
	ev := Event{Time: now, Site: q.Site, IP: q.IP, Profile: name, Method: q.Method, Path: short(q.Path, 512), Outcome: "allow"}
	key := q.Site + "|" + scope + "|" + q.IP
	finish := func(action, reason string) Decision {
		ev.Reason = reason
		if reason != "custom" {
			ev.Custom = "" // 先前只记录的规则不是最终拒绝原因。
		}
		ev.Outcome = "observe"
		d := Decision{Event: ev}
		if p.Mode != "block" || action == "log" {
			return d
		}
		switch action {
		case "challenge":
			d.Code = 429
			if q.Method == "GET" && strings.Contains(q.Headers.Get("Accept"), "text/html") {
				d.Proof = e.checkBrowser(q, now)
			}
		case "limit":
			d.Code = 429
		case "ban":
			d.Event.BanUntil = e.limits.ban(key, p.BanSeconds, now)
			d.Code = 403
		case "size":
			d.Code = 413
		default:
			d.Code = 403
		}
		d.Event.Outcome = "requested"
		d.Event.Status = d.Code
		return d
	}
	if q.Incomplete || len(q.Body) > p.BodyKB*1024 {
		return finish("size", "incomplete")
	}
	limited, until := e.limits.check(q.Site+"|"+scope, key, p, now)
	if until.After(now) {
		ev.BanUntil = until
		return finish("deny", "temporary_ban")
	}
	if limited && (p.OnLimit != "challenge" || e.checkBrowser(q, now) != "") {
		d := finish(p.OnLimit, "rate")
		if d.Code != 0 {
			return d
		}
	}
	src := e.source(q.IP)
	// 同一条请求只生成一个结果。只记录的规则保留最高优先级命中，不覆盖后续真正的处置。
	for _, r := range e.rules {
		if !r.matches(q, src, now) {
			continue
		}
		if r.Action == "challenge" && e.checkBrowser(q, now) == "" {
			continue
		}
		if ev.Custom != "" && (p.Mode == "observe" || r.Action == "log") {
			continue
		}
		ev.Custom = r.Name
		d := finish(r.Action, "custom")
		if d.Code != 0 {
			return d
		}
	}
	if reason := inspectFiles(q, p); reason != "" {
		return finish("deny", reason)
	}
	tx := e.engines[name].NewTransaction()
	defer tx.Close()
	tx.ProcessConnection(q.IP, q.Port, q.ServerIP, q.ServerPort)
	tx.ProcessURI(q.URI, q.Method, q.Protocol)
	tx.SetServerName(q.Site)
	for k, values := range q.Headers {
		for _, v := range values {
			tx.AddRequestHeader(k, v)
		}
	}
	intr := tx.ProcessRequestHeaders()
	if intr == nil && len(q.Body) > 0 {
		var err error
		intr, _, err = tx.WriteRequestBody(q.Body)
		if err != nil {
			return finish("deny", "parse")
		}
	}
	if intr == nil {
		var err error
		intr, err = tx.ProcessRequestBody()
		if err != nil {
			return finish("deny", "parse")
		}
	}
	for _, match := range tx.MatchedRules() {
		id := match.Rule().ID()
		// MatchedRules 还包含初始化、变量赋值、跳过未启用 PL 等 nolog 控制规则。
		// Coraza v3 的具体匹配结果提供 Log()，公共接口到 v4 才会声明它。
		logged, ok := match.(interface{ Log() bool })
		if id == 0 || (intr == nil || intr.RuleID != id) && (!ok || !logged.Log()) {
			continue
		}
		if len(ev.RuleIDs) < 512 {
			ev.RuleIDs += strconv.Itoa(id) + ","
		}
		for _, data := range match.MatchedDatas() {
			if id == 949110 {
				if n, err := strconv.Atoi(data.Value()); err == nil {
					ev.Score = n
				}
			}
			if ev.Param == "" && id >= 910000 && id < 949000 && (data.Variable() == variables.Args || data.Variable() == variables.ArgsGet || data.Variable() == variables.ArgsPost) && argOK.MatchString(data.Key()) {
				ev.Param = data.Key()
				ev.Rule = id
			}
		}
	}
	ev.RuleIDs = strings.TrimSuffix(ev.RuleIDs, ",")
	if intr != nil {
		return finish("deny", "crs")
	}
	if ev.RuleIDs != "" && ev.Reason == "" {
		return finish("log", "crs")
	}
	return Decision{Event: ev}
}

func inspectFiles(q Request, p Profile) string {
	value := q.Headers.Get("Content-Type")
	if !strings.HasPrefix(strings.ToLower(value), "multipart/") {
		return ""
	}
	_, params, err := mime.ParseMediaType(value)
	if err != nil || params["boundary"] == "" {
		return "parse"
	}
	r := multipart.NewReader(bytes.NewReader(q.Body), params["boundary"])
	count := 0
	for parts := 0; parts < 1024; parts++ {
		part, err := r.NextPart()
		if errors.Is(err, io.EOF) {
			return ""
		}
		if err != nil {
			return "parse"
		}
		name := part.FileName()
		if name == "" {
			continue
		}
		count++
		if p.Files >= 0 && count > p.Files {
			return "file_count"
		}
		if p.FileKB > 0 {
			n, err := io.Copy(io.Discard, part)
			if err != nil {
				return "parse"
			}
			if n > int64(p.FileKB)*1024 {
				return "file_size"
			}
		}
		if len(p.Extensions) > 0 {
			ext := strings.TrimPrefix(filepath.Ext(name), ".")
			allowed := false
			for _, v := range p.Extensions {
				if strings.EqualFold(v, ext) {
					allowed = true
					break
				}
			}
			if !allowed {
				return "file_type"
			}
		}
	}
	return "parse"
}

func short(s string, n int) string { return strings.ToValidUTF8(s[:min(len(s), n)], "") }
