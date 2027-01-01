package security

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	maxminddb "github.com/oschwald/maxminddb-golang"

	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/logmap"
	"zjpanel/backend/internal/paneltz"
	"zjpanel/backend/internal/pkg"
)

// Block 一条封禁记录：Until 为零值表示永久；Auto=true 表示规则引擎自动下发。
type Block struct {
	Site      string    `json:"site,omitempty"`
	Value     string    `json:"value"`
	Until     time.Time `json:"until"`
	Reason    string    `json:"reason"`
	CreatedAt time.Time `json:"createdAt"`
	Auto      bool      `json:"auto"`
}

// Policy 安全策略（持久化到 data/security/policy.json，配置文件由它渲染）。
type Policy struct {
	Enabled        bool     `json:"enabled"`
	Observe        bool     `json:"observe"` // 观察模式：只判定不拦截（上线前先跑一天）
	SiteAutoBan    bool     `json:"siteAutoBan"`
	AutoBan        bool     `json:"autoBan"`            // 日志规则和扫描/爆破共用这一份开关
	BanEpoch       uint64   `json:"banEpoch,omitempty"` // 服务端维护，随待下发任务一起跨重启保留
	Whitelist      []string `json:"whitelist"`
	BlockIPs       []Block  `json:"blockIps"`
	BlockCountries []Block  `json:"blockCountries"`
	CCEnabled      bool     `json:"ccEnabled"`
	CCRate         int      `json:"ccRate"`
	CCBurst        int      `json:"ccBurst"`
	Status         int      `json:"status"` // 444 直接断连 / 403
	// RealIPEnabled 开启 CDN/反代真实 IP 还原：nginx 只信任 RealIPFrom 网段送来的
	// RealIPHeader，用它覆盖 $remote_addr，日志/geo/limit_req 才按真实客户端地址工作。
	RealIPEnabled bool      `json:"realIpEnabled"`
	RealIPHeader  string    `json:"realIpHeader"` // 如 CF-Connecting-IP / X-Forwarded-For
	RealIPFrom    []string  `json:"realIpFrom"`   // 可信 CDN/反代网段；同时作为自动封禁的免封段
	UpdatedAt     time.Time `json:"updatedAt"`
}

// PolicyView 快照里的策略摘要（不把完整 CIDR 列表每秒推给前端）。
type PolicyView struct {
	banEpoch         uint64
	Enabled          bool   `json:"enabled"`
	Observe          bool   `json:"observe"`
	SiteAutoBan      bool   `json:"siteAutoBan"`
	AutoBan          bool   `json:"autoBan"`
	BlockedIPs       int    `json:"blockedIps"`
	BlockedCountries int    `json:"blockedCountries"`
	Whitelist        int    `json:"whitelist"`
	CCEnabled        bool   `json:"ccEnabled"`
	CCRate           int    `json:"ccRate"`
	CCBurst          int    `json:"ccBurst"`
	Status           int    `json:"status"`
	RealIPEnabled    bool   `json:"realIpEnabled"`
	RealIPHeader     string `json:"realIpHeader"`
	RealIPFrom       int    `json:"realIpFrom"`
	RealIPSupported  bool   `json:"realIpSupported"` // nginx 是否编译了 http_realip_module
	RealIPWarning    string `json:"realIpWarning,omitempty"`
	// 请求地图地区屏蔽的真实拦截叠加状态（不改变用户手动封禁列表）。
	MaskMode      string `json:"maskMode,omitempty"` // off | block | allow
	MaskCountries int    `json:"maskCountries"`
	MaskEnforced  bool   `json:"maskEnforced"`
	// MaskWarning 未生效原因（GeoIP 缺失/nginx 不可用等）：前端据此提示，避免「显示拦截中但不生效」。
	MaskWarning string    `json:"maskWarning,omitempty"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

func defaultPolicy() *Policy {
	return &Policy{
		Enabled: true, Status: 444, CCRate: 20, CCBurst: 30,
		Whitelist:     []string{"127.0.0.1", "::1"},
		RealIPEnabled: true,
		RealIPHeader:  "CF-Connecting-IP",
		RealIPFrom:    append([]string(nil), pkg.CloudflareCIDRs...),
	}
}

func policyViewOf(p *Policy) PolicyView {
	return PolicyView{
		banEpoch: p.BanEpoch, Enabled: p.Enabled, Observe: p.Observe, AutoBan: p.AutoBan, SiteAutoBan: p.SiteAutoBan,
		BlockedIPs: len(p.BlockIPs), BlockedCountries: len(p.BlockCountries),
		Whitelist: len(p.Whitelist), CCEnabled: p.CCEnabled, CCRate: p.CCRate,
		CCBurst: p.CCBurst, Status: p.Status,
		RealIPEnabled: p.RealIPEnabled, RealIPHeader: p.RealIPHeader, RealIPFrom: len(p.RealIPFrom),
		UpdatedAt: p.UpdatedAt,
	}
}

// withRealIPSupport 补上运行态能力标记：模块缺失时前端明确提示，而不是静默不生效。
func (s *Service) withRealIPSupport(v PolicyView) PolicyView {
	v.RealIPSupported = s.nginx != nil && s.nginx.RealIPSupported()
	return s.withMaskView(v)
}

// withMaskView 叠加请求地图地区屏蔽的拦截状态（供安全态势页展示）。
func (s *Service) withMaskView(v PolicyView) PolicyView {
	s.maskMu.Lock()
	defer s.maskMu.Unlock()
	v.MaskMode = s.maskMode
	v.MaskCountries = len(s.maskCountries)
	v.MaskEnforced = s.maskMode != "" && s.maskMode != logmap.MaskModeOff
	v.MaskWarning = s.maskWarning
	return v
}

func (s *Service) maskSnapshot() (string, []string) {
	s.maskMu.Lock()
	defer s.maskMu.Unlock()
	return s.maskMode, append([]string(nil), s.maskCountries...)
}

// MaskWarning 真实拦截未生效原因（供请求地图摘要展示）。已生效或无拦截意图时返回空串。
func (s *Service) MaskWarning() string {
	s.maskMu.Lock()
	defer s.maskMu.Unlock()
	return s.maskWarning
}

// SetMaskState 只更新内存中的地区拦截状态，不立即下发（启动装配时先设置、再 Start）。
func (s *Service) SetMaskState(cfg logmap.MaskConfig) {
	rule := cfg.Active()
	// 拦截维度为空（含 EnforceCountries）等同未启用，避免把全站默认拦截。
	enabled := cfg.Enforce && cfg.Mode != logmap.MaskModeOff && !rule.Empty()
	codes := cfg.EnforcedCountries()
	if enabled && len(codes) == 0 {
		enabled = false
	}
	warning := ""
	if enabled {
		// GeoIP 缺失时无法展开国家 CIDR：视为未启用，避免状态显示误导。
		if s.cfg == nil {
			// 单测/未装配完整依赖时不做 GeoIP 预检（cidrsFor 依赖 cfg.DataDir）。
		} else if _, err := s.cidrsFor(codes[0]); err != nil {
			enabled = false
			warning = i18n.L("security.warn.geoip_unavailable", map[string]any{"error": err.Error()})
		}
	}
	if cfg.Enforce && cfg.Mode != logmap.MaskModeOff && !enabled && warning == "" {
		warning = i18n.L("security.warn.no_country_match", nil)
	}
	s.maskMu.Lock()
	if !enabled {
		s.maskMode, s.maskCountries, s.maskWarning = logmap.MaskModeOff, nil, warning
	} else {
		s.maskMode, s.maskCountries, s.maskWarning = cfg.Mode, codes, ""
	}
	s.maskMu.Unlock()
}

// SetMaskEnforcement 更新地区拦截状态并立即下发（请求地图保存规则时调用）。
// 仅当拦截状态/国家集合实际变化时才 reload nginx：纯展示规则（未开启拦截）不打扰线上。
func (s *Service) SetMaskEnforcement(cfg logmap.MaskConfig) error {
	// 先预检：GeoIP 库缺失/规则匹配不到国家时国家无法展开成 CIDR，明确报错，
	// 避免 UI 显示「拦截中」但实际没下发。预检失败不改内存状态。
	if cfg.Enforce && cfg.Mode != logmap.MaskModeOff && !cfg.Active().Empty() {
		codes := cfg.EnforcedCountries()
		if len(codes) == 0 {
			return fmt.Errorf("当前规则未匹配到任何国家，无法真实拦截（GeoIP 为国家级精度，请改用按国家选择或让前端提交 enforceCountries）")
		}
		if s.cfg != nil {
			if _, err := s.cidrsFor(codes[0]); err != nil {
				return fmt.Errorf("GeoIP 库不可用，无法按国家拦截: %w", err)
			}
		}
	}

	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	s.maskMu.Lock()
	oldMode := s.maskMode
	oldCountries := append([]string(nil), s.maskCountries...)
	oldWarning := s.maskWarning
	s.maskMu.Unlock()

	s.SetMaskState(cfg)

	s.maskMu.Lock()
	newMode := s.maskMode
	newCountries := append([]string(nil), s.maskCountries...)
	s.maskMu.Unlock()
	if oldMode == newMode && equalStrings(oldCountries, newCountries) {
		return nil
	}
	p := s.PolicyCopy()
	if _, err := s.publish(&p, false); err != nil {
		// 下发失败：回滚内存状态，避免 UI 显示「拦截中」而 nginx 实际未生效。
		s.maskMu.Lock()
		s.maskMode, s.maskCountries, s.maskWarning = oldMode, oldCountries, oldWarning
		s.maskMu.Unlock()
		return fmt.Errorf("真实拦截下发失败（已回滚状态）: %w", err)
	}
	return nil
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (s *Service) policyPath() string {
	return filepath.Join(s.cfg.DataDir, "security", "policy.json")
}

func (s *Service) loadPolicy() error {
	b, err := os.ReadFile(s.policyPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var p Policy
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	normalizePolicy(&p)
	s.setTrusted(p.Whitelist)
	s.setProtected(p.RealIPFrom)
	s.mu.Lock()
	s.pol.Store(&p)
	s.view = s.withRealIPSupport(policyViewOf(&p))
	s.mu.Unlock()
	return nil
}

func (s *Service) savePolicy(p *Policy) error {
	dir := filepath.Dir(s.policyPath())
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.policyPath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.policyPath())
}

func (s *Service) PolicyCopy() Policy {
	current := s.pol.Load()
	if current == nil {
		return Policy{}
	}
	p := *current
	p.Whitelist = slices.Clone(p.Whitelist)
	p.RealIPFrom = slices.Clone(p.RealIPFrom)
	p.BlockIPs = slices.Clone(p.BlockIPs)
	p.BlockCountries = slices.Clone(p.BlockCountries)
	return p
}

// SetPolicy 保存并立即下发（含观察模式/CC 开关/白名单变更）。
func (s *Service) SetPolicy(p Policy) error {
	// 必须在规范化前区分「字段缺省」和显式清空；后者代表管理员取消全部封禁。
	keepIPs, keepCountries := p.BlockIPs == nil, p.BlockCountries == nil
	normalizePolicy(&p)
	if err := s.validatePolicy(&p); err != nil {
		return err
	}
	p.UpdatedAt = time.Now()
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	// 版本只取自最后一次成功提交。切回原范围也不能复用旧证据或恢复旧任务。
	old := s.PolicyCopy()
	p.BanEpoch = old.BanEpoch
	if p.AutoBan != old.AutoBan || p.SiteAutoBan != old.SiteAutoBan {
		p.BanEpoch++
	}
	// 设置页不回写可能已经过期的列表，取锁后合并最新的自动封禁。
	if keepIPs {
		p.BlockIPs = old.BlockIPs
	}
	if keepCountries {
		p.BlockCountries = old.BlockCountries
	}
	_, err := s.publish(&p, true)
	return err
}

func normalizePolicy(p *Policy) {
	if p.Status != 444 && p.Status != 403 {
		p.Status = 444
	}
	if p.CCRate <= 0 {
		p.CCRate = 20
	}
	if p.CCRate > 2000 {
		p.CCRate = 2000
	}
	if p.CCBurst < 0 {
		p.CCBurst = 0
	}
	if p.CCBurst > 2000 {
		p.CCBurst = 2000
	}
	// 真实 IP 还原：老版本 policy.json 没有这三个字段（RealIPFrom 为 nil）时补默认 CF 配置；
	// 用户显式清空（[]）则尊重其选择，不反复回填。
	p.RealIPHeader = strings.TrimSpace(p.RealIPHeader)
	if p.RealIPHeader == "" {
		p.RealIPHeader = "CF-Connecting-IP"
	}
	if p.RealIPFrom == nil {
		p.RealIPFrom = append([]string(nil), pkg.CloudflareCIDRs...)
		p.RealIPEnabled = true
	}
	seenRealIP := map[string]bool{}
	realIPFrom := make([]string, 0, len(p.RealIPFrom))
	for _, v := range p.RealIPFrom {
		v = strings.TrimSpace(v)
		if v == "" || seenRealIP[v] {
			continue
		}
		seenRealIP[v] = true
		realIPFrom = append(realIPFrom, v)
	}
	p.RealIPFrom = realIPFrom
	var wl []string
	seen := map[string]bool{}
	for _, w := range p.Whitelist {
		w = strings.TrimSpace(w)
		if w == "" || seen[w] {
			continue
		}
		seen[w] = true
		wl = append(wl, w)
	}
	p.Whitelist = wl
	now := time.Now()
	var ips []Block
	for _, b := range p.BlockIPs {
		if !b.Until.IsZero() && b.Until.Before(now) {
			continue
		}
		if strings.TrimSpace(b.Value) != "" {
			ips = append(ips, b)
		}
	}
	p.BlockIPs = ips
	var cs []Block
	for _, b := range p.BlockCountries {
		v := strings.ToUpper(strings.TrimSpace(b.Value))
		if len(v) != 2 || !b.Until.IsZero() && b.Until.Before(now) {
			continue
		}
		b.Value = v
		cs = append(cs, b)
	}
	p.BlockCountries = cs
}

var realIPHeaderRe = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// realIPRangeTooBroad 拒绝 /0：真实 IP 头由客户端控制，信任全部来源等于允许伪造 IP。
func realIPRangeTooBroad(v string) bool {
	_, n, err := net.ParseCIDR(v)
	if err != nil || n == nil {
		return false
	}
	ones, _ := n.Mask.Size()
	return ones == 0
}

func (s *Service) validatePolicy(p *Policy) error {
	for _, w := range p.Whitelist {
		if err := validIPOrCIDR(w); err != nil {
			return fmt.Errorf("白名单 %q 不是合法 IP/CIDR", w)
		}
	}
	for _, b := range p.BlockIPs {
		if b.Site != "" && (!validBanSite(b.Site) || net.ParseIP(b.Value) == nil) {
			return fmt.Errorf("无效的站点 IP 封禁")
		}
		if err := validIPOrCIDR(b.Value); err != nil {
			return fmt.Errorf("封禁项 %q 不是合法 IP/CIDR", b.Value)
		}
	}
	if !realIPHeaderRe.MatchString(p.RealIPHeader) {
		return fmt.Errorf("真实 IP 头 %q 非法（只允许字母、数字、下划线、连字符）", p.RealIPHeader)
	}
	if p.RealIPEnabled && len(p.RealIPFrom) == 0 {
		return fmt.Errorf("启用真实 IP 还原时，可信 CDN/反代网段不能为空")
	}
	for _, v := range p.RealIPFrom {
		if err := validIPOrCIDR(v); err != nil {
			return fmt.Errorf("真实 IP 可信网段 %q 不是合法 IP/CIDR", v)
		}
		if realIPRangeTooBroad(v) {
			return fmt.Errorf("真实 IP 可信网段 %q 过大（不能信任全部地址，否则可伪造来源 IP）", v)
		}
	}
	return nil
}

func validIPOrCIDR(v string) error {
	if net.ParseIP(v) != nil {
		return nil
	}
	if _, _, err := net.ParseCIDR(v); err == nil {
		return nil
	}
	return fmt.Errorf("invalid ip/cidr")
}

// ccThreshold 读取当前策略的 CC 速率阈值（r/s）；策略缺失或未配置时回落到默认值。
func (s *Service) ccThreshold() int {
	p := s.pol.Load()
	if p == nil || p.CCRate <= 0 {
		return 20
	}
	return p.CCRate
}

// ipInList 纯函数版白名单判定：调用方已持有/不需要策略锁时使用。
func ipInList(ip string, wl []string) bool {
	parsed := net.ParseIP(strings.TrimSuffix(ip, "/32"))
	if parsed == nil {
		return false
	}
	for _, w := range wl {
		if w == ip {
			return true
		}
		if _, ipnet, err := net.ParseCIDR(w); err == nil && ipnet.Contains(parsed) {
			return true
		}
	}
	return false
}

type cidrEntry struct {
	cidrs []string
	at    time.Time
}

// cidrsFor 枚举 GeoIP 库中指定国家的全部 CIDR（10 分钟缓存）。
// 这是"没有 lua/geoip 模块也能按国家封禁"的关键：把国家展开成原生 geo 规则。
func (s *Service) cidrsFor(code string) ([]string, error) {
	s.cidrMu.Lock()
	if e, ok := s.cidrCache[code]; ok && time.Since(e.at) < 10*time.Minute {
		s.cidrMu.Unlock()
		return e.cidrs, nil
	}
	s.cidrMu.Unlock()

	path := filepath.Join(s.cfg.DataDir, "geoip", "GeoLite2-Country.mmdb")
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("GeoIP 库未就绪（请先在请求地图页上传 GeoLite2 库）")
	}
	db, err := maxminddb.Open(path)
	if err != nil {
		return nil, fmt.Errorf("GeoIP 库打开失败: %w", err)
	}
	defer db.Close()

	var cidrs []string
	nw := db.Networks(maxminddb.SkipAliasedNetworks)
	for nw.Next() {
		var rec struct {
			Country struct {
				ISOCode string `maxminddb:"iso_code"`
			} `maxminddb:"country"`
		}
		ipnet, err := nw.Network(&rec)
		if err != nil || ipnet == nil {
			continue
		}
		if rec.Country.ISOCode == code {
			cidrs = append(cidrs, ipnet.String())
			if len(cidrs) > 60000 {
				return nil, fmt.Errorf("该国家 CIDR 超过 6 万条，拒绝生成（避免配置过大）")
			}
		}
	}
	if err := nw.Err(); err != nil {
		return nil, err
	}
	sort.Strings(cidrs)
	s.cidrMu.Lock()
	s.cidrCache[code] = cidrEntry{cidrs: cidrs, at: time.Now()}
	s.cidrMu.Unlock()
	return cidrs, nil
}

// realIPConfig 渲染 http 级真实 IP 还原配置。
// 必须放在 conf.d（http 上下文）里才能同时作用于日志、geo 与 limit_req；模块缺失时跳过，
// 否则 nginx -t 会直接失败，整个策略下发回滚。
func (s *Service) realIPConfig(p *Policy) (string, []string) {
	return renderRealIP(p, s.nginx != nil && s.nginx.RealIPSupported())
}

// renderRealIP 纯渲染（supported 由调用方探测），便于单测覆盖模块缺失分支。
func renderRealIP(p *Policy, supported bool) (string, []string) {
	if !p.RealIPEnabled {
		return "# 真实 IP 还原：已关闭\n\n", nil
	}
	if len(p.RealIPFrom) == 0 {
		return "# 真实 IP 还原：未配置可信网段，已跳过\n\n",
			[]string{i18n.L("security.warn.realip_no_trusted", nil)}
	}
	if !supported {
		return "# 真实 IP 还原：当前 nginx 未安装或未编译 http_realip_module，已跳过\n\n",
			[]string{i18n.L("security.warn.realip_unsupported", nil)}
	}
	var b strings.Builder
	b.WriteString("# 真实 IP 还原：仅信任下列 CDN/反代网段送来的 " + p.RealIPHeader + "\n")
	for _, v := range p.RealIPFrom {
		b.WriteString("set_real_ip_from " + v + ";\n")
	}
	b.WriteString("real_ip_header " + p.RealIPHeader + ";\n")
	b.WriteString("real_ip_recursive on;\n\n")
	return b.String(), nil
}

// render 渲染 http 级策略与站点级 include。
func (s *Service) render(p *Policy) (conf string, inc string, warnings []string) {
	var b strings.Builder
	b.WriteString("# 由 ZJPanel 安全中心自动生成，请勿手动修改（下次保存策略会覆盖）\n")
	b.WriteString("# 生成时间 " + paneltz.Now().Format("2006-01-02 15:04:05") + "\n\n")
	realIP, realIPWarns := s.realIPConfig(p)
	b.WriteString(realIP)
	warnings = append(warnings, realIPWarns...)
	maskMode, maskCountries := s.maskSnapshot()
	b.WriteString("geo $zjp_blocked {\n")
	if maskMode == logmap.MaskModeAllow {
		// 开放模式：默认拦截，只有下方显式放行的国家/白名单地址返回 0。
		b.WriteString("    default 1;\n")
	} else {
		b.WriteString("    default 0;\n")
	}
	// 封禁始终生效（含开放模式）：nginx geo 取最长前缀匹配，手动封禁的具体 IP/CIDR
	// 比国家网段更精确，因此即使「地区开放」把默认设为拦截，手动封禁仍能盖住被放行国家里的坏 IP。
	for _, blk := range p.BlockIPs {
		if blk.Site != "" {
			continue
		}
		b.WriteString("    " + geoEntry(blk.Value) + " 1;\n")
	}
	for _, blk := range p.BlockCountries {
		cidrs, err := s.cidrsFor(blk.Value)
		if err != nil {
			warnings = append(warnings, i18n.L("security.warn.country_rule_failed", map[string]any{"country": blk.Value, "error": err}))
			continue
		}
		b.WriteString("    # 封禁国家 " + blk.Value + "\n")
		for _, c := range cidrs {
			b.WriteString("    " + c + " 1;\n")
		}
	}
	// 请求地图「地区屏蔽/开放」真实拦截：国家码或图形质心落在规则内的国家。
	if maskMode == logmap.MaskModeBlock {
		b.WriteString("    # 请求地图地区屏蔽（真实拦截）\n")
	}
	if len(maskCountries) > 0 {
		action := "1"
		if maskMode == logmap.MaskModeAllow {
			action = "0"
			b.WriteString("    # 请求地图地区开放（仅放行以下国家）\n")
		}
		for _, code := range maskCountries {
			cidrs, err := s.cidrsFor(code)
			if err != nil {
				warnings = append(warnings, i18n.L("security.warn.mask_country_rule_failed", map[string]any{"country": code, "error": err}))
				continue
			}
			for _, c := range cidrs {
				b.WriteString("    " + c + " " + action + ";\n")
			}
		}
	}
	// 白名单最后写入：同前缀时后者覆盖，且白名单地址始终放行（哪怕落在封禁国家/地区内）。
	wl := append([]string{"127.0.0.1", "::1"}, p.Whitelist...)
	seen := map[string]bool{}
	for _, w := range wl {
		key := geoEntry(w)
		if seen[key] {
			continue
		}
		seen[key] = true
		b.WriteString("    " + key + " 0;\n")
	}
	b.WriteString("}\n")
	if p.CCEnabled {
		fmt.Fprintf(&b, "\nlimit_req_zone $binary_remote_addr zone=zjp_cc:10m rate=%dr/s;\n", p.CCRate)
	}

	scoped := renderSiteBans(&b, p)
	var c strings.Builder
	c.WriteString("# 由 ZJPanel 安全中心自动生成，请勿手动修改\n")
	if p.Enabled && !p.Observe {
		fmt.Fprintf(&c, "if ($zjp_blocked = 1) { return %d; }\n", p.Status)
		if scoped {
			fmt.Fprintf(&c, "if ($zjp_site_blocked = 1) { return %d; }\n", p.Status)
		}
	} else {
		c.WriteString("# 观察/停用模式：仅记录不拦截\n")
	}
	if p.CCEnabled {
		if p.CCBurst == 0 {
			c.WriteString("limit_req zone=zjp_cc;\n")
		} else {
			fmt.Fprintf(&c, "limit_req zone=zjp_cc burst=%d nodelay;\n", p.CCBurst)
		}
	}
	if s.cfg != nil && s.cfg.WAFSocket != "" {
		// 首次发布前没有匹配的文件，原站点行为不变。
		fmt.Fprintf(&c, "include %s;\n", filepath.ToSlash(filepath.Join(s.cfg.NginxPrefix, "zjp-security", "edge-*.inc")))
	}
	return b.String(), c.String(), warnings
}

// panelSecurityInclude 从安全片段中去掉 Edge WAF 的 include，供面板自身管理站点使用。
func (s *Service) panelSecurityInclude(inc string) string {
	if s.cfg == nil || s.cfg.WAFSocket == "" {
		return inc
	}
	line := fmt.Sprintf("include %s;\n", filepath.ToSlash(filepath.Join(s.cfg.NginxPrefix, "zjp-security", "edge-*.inc")))
	return strings.Replace(inc, line, "", 1)
}

// geoEntry 单条 geo 记录：裸 IP 补 /32，避免 nginx 把 IPv6 误判。
func geoEntry(v string) string {
	if strings.Contains(v, "/") {
		return v
	}
	if ip := net.ParseIP(v); ip != nil && ip.To4() == nil {
		return v + "/128"
	}
	return v + "/32"
}

// DryRunResult 封禁前预演：先看清会影响多少正常流量，再决定是否下手。
type DryRunResult struct {
	Kind         string  `json:"kind"`
	Value        string  `json:"value"`
	Minutes      int     `json:"minutes"`
	Requests     int64   `json:"requests"`
	OK           int64   `json:"ok"`
	OKPct        float64 `json:"okPct"`
	IPs          int64   `json:"ips"`
	MatchedCIDRs int     `json:"matchedCidrs"`
	Warning      string  `json:"warning"`
}
