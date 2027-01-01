package waf

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gorm.io/gorm"

	"zjpanel/backend/internal/cleanup"
	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/logmap"
	"zjpanel/backend/internal/logretention"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
)

const (
	dedupeWindow = 30 * time.Second // 同 IP + 同规则在窗口内合并为一条，只累加次数
	notifyGap    = 10 * time.Minute // 同类严重告警节流
	maxImport    = 50_000           // 一次性导入历史证据文件的行数上限（防超大文件拖慢启动）
)

var nowFunc = time.Now

// offense 同一 IP 的累犯计数：命中次数决定阶梯封禁时长，超窗清零。
type offense struct {
	Count int
	Last  time.Time
}

// Service 日志层 WAF：订阅 logmap 实时条目 → 规则判定 → 命中聚合/落盘 → 阶梯封禁。
type Service struct {
	cfg *pkg.Config
	lm  *logmap.Service
	db  *gorm.DB

	mu       sync.Mutex
	settings Settings
	rules    []Rule
	engine   *Engine
	agg      map[string]*Hit
	aggIDs   map[string]uint // 聚合键 -> 库行 ID（窗口内合并时同步更新库里的 count/time）
	offenses map[string]*offense
	banned   map[string]time.Time // IP -> 当前封禁到期时刻（未到期不重复升级阶梯）
	pend     map[string]BanRequest
	policy   logPolicy
	evidence map[evidenceKey]observations

	exempt atomic.Pointer[exemptSet]

	readBanPolicy  func() (enabled, scoped bool, epoch uint64)
	evidencePolicy banPolicy
	lastCDNWarn    atomic.Int64 // CDN 节点来源告警节流（Unix 秒）

	banFn       func([]BanRequest) (map[string]string, error)
	retryAt     time.Time
	retryEpoch  uint64
	retryDelay  time.Duration
	inFlight    map[string]uint64 // 目标 -> 占用下发位置的策略版本
	failedSaves atomic.Uint64
	workers     sync.WaitGroup
	notifyMu    sync.Mutex
	notifyFn    func(title, body string)
	lastNote    map[string]time.Time

	liveFile *os.File
	liveSize int64

	stop chan struct{}
	once sync.Once
}

// exemptSet 预解析的豁免网段：热路径按 IP 判定，不做字符串比较。
type exemptSet struct {
	exact map[string]bool
	nets  []*net.IPNet
}

func New(cfg *pkg.Config, lm *logmap.Service, db *gorm.DB) *Service {
	return &Service{
		cfg: cfg, lm: lm, db: db, engine: NewEngine(),
		inFlight: map[string]uint64{}, agg: map[string]*Hit{}, aggIDs: map[string]uint{}, offenses: map[string]*offense{},
		banned: map[string]time.Time{}, pend: map[string]BanRequest{},
		lastNote: map[string]time.Time{},
		stop:     make(chan struct{}),
	}
}

// SetBanFunc 注入封禁下发回调（boot 接到 security.Service.BanAuto，批量合并后一次 reload）。
func (s *Service) SetBanFunc(fn BanFunc) {
	s.SetBanResults(func(reqs []BanRequest) (map[string]string, error) {
		n, err := fn(reqs)
		out := map[string]string{}
		for _, r := range reqs {
			if err != nil {
				out[r.key()] = "failed"
			} else if n == len(reqs) {
				out[r.key()] = "submitted"
			} else {
				out[r.key()] = "unknown"
			}
		}
		return out, err
	})
}

func (s *Service) SetBanResults(fn func([]BanRequest) (map[string]string, error)) {
	s.mu.Lock()
	s.banFn = fn
	s.inFlight = map[string]uint64{}
	s.mu.Unlock()
}

type banPolicy struct {
	enabled, scoped bool
	epoch           uint64
}

// SetBanPolicyFunc 由安全中心提供同一次提交的开关、范围和版本。
func (s *Service) SetBanPolicyFunc(fn func() (enabled, scoped bool, epoch uint64)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.readBanPolicy = fn
}

// 持有 s.mu。独立使用时仍由 BanFunc 决定是否执行。
func (s *Service) banPolicy() banPolicy {
	if s.readBanPolicy == nil {
		return banPolicy{enabled: true}
	}
	enabled, scoped, epoch := s.readBanPolicy()
	return banPolicy{enabled: enabled, scoped: scoped, epoch: epoch}
}

func (b BanRequest) key() string { return logmap.SiteIPKey(b.Site, b.IP) }

// SetNotify 注入统一通知回调。
func (s *Service) SetNotify(fn func(title, body string)) {
	s.notifyMu.Lock()
	s.notifyFn = fn
	s.notifyMu.Unlock()
}

// Start 加载配置 → 导入历史证据 → 订阅日志 → 起判定与处置循环。
func (s *Service) Start() {
	st, rules, err := loadConfig(s.cfg.DataDir)
	if err != nil {
		slog.Warn("waf 配置读取失败，使用默认", "err", err)
	}
	s.mu.Lock()
	s.settings, s.rules = st, rules
	s.mu.Unlock()
	s.setExempt(st.Exempt)
	if warns := s.engine.Rebuild(rules, st.BlockMode); len(warns) > 0 {
		for _, w := range warns {
			slog.Warn("waf 规则加载", "warn", w)
		}
	}
	s.importEvidence()
	s.restoreBans()

	ch, unreg := s.lm.SubscribeSecurity()
	s.workers.Add(2)
	go func() {
		defer s.workers.Done()
		defer unreg()
		for {
			select {
			case e, ok := <-ch:
				if !ok {
					return
				}
				s.handle(e)
			case <-s.stop:
				return
			}
		}
	}()
	go func() { defer s.workers.Done(); s.loop() }()
}

func (s *Service) Close() {
	s.once.Do(func() {
		close(s.stop)
		s.workers.Wait()
		s.saveBans()
		s.mu.Lock()
		if s.liveFile != nil {
			_ = s.liveFile.Close()
			s.liveFile = nil
		}
		s.mu.Unlock()
	})
}

func (s *Service) loop() {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-s.stop:
			return
		case now := <-t.C:
			s.flushBans()
			s.prune(now)
		}
	}
}

func (s *Service) setExempt(list []string) {
	set := &exemptSet{exact: map[string]bool{}}
	for _, v := range list {
		if strings.Contains(v, "/") {
			if _, n, err := net.ParseCIDR(v); err == nil {
				set.nets = append(set.nets, n)
			}
			continue
		}
		set.exact[v] = true
	}
	s.exempt.Store(set)
}

func (s *Service) isExempt(ip string) bool {
	set := s.exempt.Load()
	if set == nil {
		return false
	}
	if set.exact[ip] {
		return true
	}
	parsed := net.ParseIP(ip)
	if parsed == nil {
		return false
	}
	for _, n := range set.nets {
		if n.Contains(parsed) {
			return true
		}
	}
	return false
}

// handle 一条实时访问日志的检测入口。
func (s *Service) handle(e logmap.Entry) {
	s.mu.Lock()
	enabled, policy, scope := s.settings.Enabled, s.policy, s.banPolicy()
	s.mu.Unlock()
	if !enabled || s.isExempt(e.IP) {
		return
	}
	req := Request{
		RequestID: e.RequestID, IP: e.IP, Country: e.Country, Site: e.Site, Method: e.Method,
		Path: e.Path, UA: e.UA, Referer: e.Referer, Status: e.Status, Time: e.Time,
	}
	hits := s.engine.evaluate(req, policy)
	if len(hits) == 0 {
		return
	}
	// 来源仍是 CF 边缘地址 → realip 没生效。记录照常，但给出明确告警：
	// 后续自动封禁会拒绝这类地址（避免封掉 CF 段切断全部站点），排查入口在这里。
	if pkg.IsCloudflareIP(e.IP) {
		s.warnCDNSource(e.IP)
	}
	s.record(hits, scope)
}

// warnCDNSource 10 分钟最多告警一次，避免被扫时日志刷屏。
func (s *Service) warnCDNSource(ip string) {
	now := time.Now().Unix()
	last := s.lastCDNWarn.Load()
	if now-last < 600 || !s.lastCDNWarn.CompareAndSwap(last, now) {
		return
	}
	slog.Warn("WAF 命中来源是 Cloudflare 节点地址：真实 IP 还原可能未生效（CDN 节点不会被自动封禁）", "ip", ip)
}

// record 命中聚合 → 落库/落盘 → 累犯计数 → 排队封禁。
// 窗口内合并：内存 agg 累加次数，库里对应行同步更新 count/time（bump），列表与统计口径一致。
func (s *Service) record(hits []Hit, captured banPolicy) {
	type countBump struct {
		id    uint
		count int
		at    time.Time
	}
	var fresh []*Hit
	var freshKeys []string
	var bumps []countBump
	var cancelled []uint
	var bans []BanRequest
	indexes := map[string]int{}
	// 唯一开关来自安全策略 policy.autoBan；关闭时命中照常记录，但不进入累犯/下发。
	s.mu.Lock()
	current := s.banPolicy()
	if s.evidencePolicy != current {
		clear(s.evidence)
		s.evidencePolicy = current
	}
	// 评估期间若切换过策略，仍记录命中，但不能用新范围解释原请求。
	autoBan, scoped := current.enabled && captured == current, current.scoped
	for i := range hits {
		h := sanitize(hits[i])
		h.Outcome = "observe"
		key := h.IP + "|" + h.Site + "|" + h.RuleID + "|" + h.Severity + "|" + h.Action + "|" + fmt.Sprint(autoBan)
		site := ""
		if scoped {
			site = strings.ToLower(h.Site)
		}
		target := logmap.SiteIPKey(site, h.IP)
		until, wasBanned := s.banned[target]
		expired := wasBanned && !h.Time.Before(until)
		queued, pending := s.pend[target]
		if pending && queued.BanEpoch != current.epoch {
			// 不等下一次定时下发；同一目标的新证据不能被合并到已作废的任务。
			delete(s.pend, target)
			pending = false
			if queued.HitID != 0 {
				cancelled = append(cancelled, queued.HitID)
			}
		}
		flightEpoch, sending := s.inFlight[target]
		// 判定先于日志聚合；同一请求的多条命中不会跨越阈值，达标的证据独立保留回执。
		eligible := (!scoped || logmap.KnownSite(site)) && autoBan && h.Action == ActionBlock && s.settings.Enabled && s.settings.BlockMode == ActionBlock
		if eligible {
			switch {
			case wasBanned && !expired:
				h.Outcome = "existing"
			case pending || sending && flightEpoch == current.epoch:
				h.Outcome = "coalesced"
			case s.confirmed(h):
				h.Outcome = "pending"
			}
		}
		if h.Outcome != "observe" {
			h.BanSite = site
		}
		key += "|" + h.Outcome + "|" + h.BanSite + "|" + strconv.Itoa(h.Detector) + "|" + h.Location + "|" + h.Param + "|" + strconv.FormatUint(uint64(h.Revision), 10)
		if old, ok := s.agg[key]; ok && h.Outcome != "pending" && !expired && h.Time.Sub(old.Time) <= dedupeWindow && !h.Time.Before(old.Time) {
			old.Count++
			old.Time = h.Time
			if id := s.aggIDs[key]; id > 0 {
				bumps = append(bumps, countBump{id: id, count: old.Count, at: old.Time})
			}
			continue
		}
		delete(s.aggIDs, key)
		if expired {
			delete(s.banned, target)
		}
		hp := &h
		s.agg[key] = hp
		fresh = append(fresh, hp)
		freshKeys = append(freshKeys, key)

		if hp.Outcome != "pending" {
			continue
		}
		attempt := 1
		if off := s.offenses[target]; off != nil && h.Time.Sub(off.Last) <= time.Duration(s.settings.BanResetHours)*time.Hour {
			attempt = off.Count + 1
		}
		minutes := s.settings.banMinutes(attempt)
		s.inFlight[target] = current.epoch
		indexes[key] = len(bans)
		// 封禁原因落库/展示时用当前偏好的规则名（内置规则名在 catalog，旧自定义规则回退原文）。
		reason := i18n.TOr(i18n.LastSeen(), "waf.rule."+hp.RuleID+".name", nil, hp.RuleName)
		b := BanRequest{BanEpoch: current.epoch, Site: site, IP: hp.IP, Minutes: minutes, Reason: reason, At: h.Time, Attempt: attempt, RuleID: h.RuleID}
		if isBuiltin(h.RuleID) {
			b.Evidence = evidenceRequired
			b.Revision = h.Revision
		}
		bans = append(bans, b)
	}
	s.mu.Unlock()

	s.updateOutcome(cancelled, "cancelled")
	for i, h := range fresh {
		if id := s.saveHit(h); id > 0 {
			s.mu.Lock()
			s.aggIDs[freshKeys[i]] = id
			if h.Outcome == "pending" {
				bans[indexes[freshKeys[i]]].HitID = id
			}
			s.mu.Unlock()
		}
		if err := s.persist(h); err != nil {
			s.failedSaves.Add(1)
		}
		s.maybeNotify(h)
	}
	for _, b := range bumps {
		if err := s.db.Model(&model.WafHit{}).Where("id = ?", b.id).
			Updates(map[string]any{"count": b.count, "time": b.at}).Error; err != nil {
			s.failedSaves.Add(1)
		}
	}
	if len(bans) > 0 {
		s.mergeBans(bans)
	}
}

// mergeBans 同一秒内同 IP 多次命中只保留最长的一次封禁。
func (s *Service) mergeBans(bans []BanRequest) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, b := range bans {
		if old, ok := s.pend[b.key()]; ok && old.Minutes >= b.Minutes {
			continue
		}
		delete(s.inFlight, b.key())
		s.pend[b.key()] = b
	}
}

// flushBans 每秒批量下发一次封禁：攻击期间逐条下发会把 nginx reload 变成拒绝服务。
func (s *Service) flushBans() {
	s.mu.Lock()
	if len(s.pend) == 0 || s.banFn == nil || nowFunc().Before(s.retryAt) && s.retryEpoch == s.banPolicy().epoch {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	s.saveBans()
	s.mu.Lock()
	var bans, skipped []BanRequest
	results := map[string]string{}
	current := s.banPolicy()
	s.retryEpoch = current.epoch
	for _, b := range s.pend {
		s.inFlight[b.key()] = b.BanEpoch
		active := current.enabled && current.epoch == b.BanEpoch && current.scoped == (b.Site != "") &&
			s.settings.Enabled && s.settings.BlockMode == ActionBlock && !s.isExempt(b.IP)
		if active && isBuiltin(b.RuleID) {
			active = !s.policy.unavailable && b.Revision == s.policy.revision && b.Evidence >= evidenceRequired
		}
		if active {
			active = false
			for _, rule := range s.rules {
				if rule.ID == b.RuleID && rule.Enabled && rule.Action == ActionBlock {
					active = true
					break
				}
			}
		}
		if !active || nowFunc().After(b.At.Add(time.Duration(b.Minutes)*time.Minute)) {
			results[b.key()] = "cancelled"
			skipped = append(skipped, b)
			continue
		}
		bans = append(bans, b)
	}
	s.pend = map[string]BanRequest{}
	banFn := s.banFn
	s.mu.Unlock()
	sort.Slice(bans, func(i, j int) bool { return bans[i].IP < bans[j].IP })
	var err error
	if len(bans) > 0 {
		var output map[string]string
		output, err = banFn(bans)
		for _, b := range bans {
			results[b.key()] = output[b.key()]
			if err != nil && results[b.key()] == "" {
				results[b.key()] = "failed"
			}
		}
	}
	s.settle(append(bans, skipped...), results, err)
}

// prune 回收累犯表与聚合索引，避免被打时随请求量无限增长。
func (s *Service) prune(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneEvidence(now)
	reset := time.Duration(s.settings.BanResetHours) * time.Hour
	for ip, off := range s.offenses {
		if now.Sub(off.Last) > reset {
			delete(s.offenses, ip)
		}
	}
	for ip, until := range s.banned {
		// 去重窗口内保留到期边界，让迟到的日志仍可区分两个封禁周期。
		if now.Sub(until) > dedupeWindow {
			delete(s.banned, ip)
		}
	}
	// 告警节流表同样要回收：被打时会有大量不同 IP+规则组合，不清理会随运行时长增长
	s.notifyMu.Lock()
	if len(s.lastNote) > 2000 {
		for k, t := range s.lastNote {
			if now.Sub(t) > notifyGap*2 {
				delete(s.lastNote, k)
			}
		}
	}
	s.notifyMu.Unlock()
	if len(s.agg) > 4000 {
		for k, h := range s.agg {
			if now.Sub(h.Time) > dedupeWindow*2 {
				delete(s.agg, k)
				delete(s.aggIDs, k)
			}
		}
	}
}

func (s *Service) maybeNotify(h *Hit) {
	if h.Severity != SevHigh {
		return
	}
	key := h.RuleID + "|" + h.IP
	s.notifyMu.Lock()
	fn := s.notifyFn
	if fn == nil || nowFunc().Sub(s.lastNote[key]) < notifyGap {
		s.notifyMu.Unlock()
		return
	}
	s.lastNote[key] = nowFunc()
	s.notifyMu.Unlock()
	// 内置规则的展示名走 catalog（手动语言偏好/最近访问语言），自定义规则回退落盘名称。
	ruleName := i18n.TOr(i18n.LastSeen(), "waf.rule."+h.RuleID+".name", nil, h.RuleName)
	title := i18n.L("notify.waf.title", map[string]any{"rule": ruleName})
	body := i18n.L("notify.waf.body", map[string]any{
		"ip": h.IP, "rule": ruleName, "site": h.Site, "snippet": clip(h.Snippet, 80),
	})
	go fn(title, body)
}

// persist 写脱敏后的初始命中（8MB 滚动一份）；最终的后续封禁结果以 SQLite 更新为准。
func (s *Service) persist(h *Hit) error {
	b, err := json.Marshal(h)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := filepath.Join(s.cfg.DataDir, "waf")
	path := filepath.Join(dir, "hits.jsonl")
	if s.liveFile != nil && s.liveSize > 8<<20 {
		err = s.liveFile.Close()
		s.liveFile = nil
		if err != nil {
			return err
		}
		if err := os.Rename(path, filepath.Join(dir, "hits.1.jsonl")); err != nil {
			return err
		}
	}
	if s.liveFile == nil {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			return err
		}
		info, err := f.Stat()
		if err != nil {
			_ = f.Close()
			return err
		}
		s.liveFile, s.liveSize = f, info.Size()
	}
	n, err := s.liveFile.Write(append(b, '\n'))
	s.liveSize += int64(n)
	if err != nil {
		_ = s.liveFile.Close()
		s.liveFile = nil
	}
	return err
}

// saveHit 命中事件入库（SQLite）。重启不丢，供攻击日志查询与统计聚合；失败只告警不阻断热路径。
// 返回库行 ID（0=入库失败），供窗口内合并时定位更新行。
func (s *Service) saveHit(h *Hit) uint {
	if s.db == nil {
		return 0
	}
	row := model.WafHit{
		RequestID: h.RequestID, BanSite: h.BanSite, Revision: h.Revision, Detector: h.Detector,
		Confidence: h.Confidence, Location: h.Location, Param: h.Param,
		IP: h.IP, Country: h.Country, Site: h.Site, Method: h.Method, Path: h.Path,
		Snippet: h.Snippet, UA: h.UA, Status: h.Status,
		RuleID: h.RuleID, RuleName: h.RuleName, Category: h.Category,
		Severity: h.Severity, Action: h.Action, Outcome: h.Outcome, Count: h.Count, Time: h.Time,
	}
	if err := s.db.Create(&row).Error; err != nil {
		s.failedSaves.Add(1)
		slog.Warn("waf 命中记录入库失败", "err", err)
		return 0
	}
	return row.ID
}

// toHit 库行 → API 视图。
func toHit(r *model.WafHit) Hit {
	return sanitize(Hit{
		RequestID: r.RequestID, BanSite: r.BanSite, Revision: r.Revision, Detector: r.Detector,
		Confidence: r.Confidence, Location: r.Location, Param: r.Param,
		Time: r.Time, RuleID: r.RuleID, RuleName: r.RuleName, Category: r.Category,
		Severity: r.Severity, Action: r.Action, Outcome: r.Outcome, Site: r.Site, IP: r.IP, Country: r.Country,
		Method: r.Method, Path: r.Path, Snippet: r.Snippet, UA: r.UA, Status: r.Status, Count: r.Count,
	})
}

// HitFilter 命中日志查询条件。
type HitFilter struct {
	RequestID, Path string
	Since           time.Time
	IP              string
	Category        string
	RuleID          string
	Site            string
	Limit           int
}

// Hits 查询命中记录（按时间倒序，SQLite 持久化——重启不丢）。
func (s *Service) Hits(f HitFilter) []Hit {
	if s.db == nil {
		return []Hit{}
	}
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 100
	}
	var rows []model.WafHit
	if err := s.hitQuery(f).Order("time desc").Limit(f.Limit).Find(&rows).Error; err != nil {
		slog.Warn("waf 命中记录查询失败", "err", err)
		return []Hit{}
	}
	out := make([]Hit, 0, len(rows))
	for i := range rows {
		out = append(out, toHit(&rows[i]))
	}
	return out
}

// CountHits 命中记录总数（与 Hits 使用同一组过滤条件，不受单次拉取条数限制）。
func (s *Service) CountHits(f HitFilter) (int64, error) {
	if s.db == nil {
		return 0, nil
	}
	var n int64
	err := s.hitQuery(f).Count(&n).Error
	return n, err
}

func (s *Service) hitQuery(f HitFilter) *gorm.DB {
	q := s.db.Model(&model.WafHit{})
	if f.RequestID != "" {
		q = q.Where("request_id = ?", f.RequestID)
	}
	if f.Path != "" {
		q = q.Where("instr(path, ?) > 0", f.Path)
	}
	if !f.Since.IsZero() {
		q = q.Where("time >= ?", f.Since)
	}
	if f.IP != "" {
		q = q.Where("ip = ?", f.IP)
	}
	if f.Category != "" {
		q = q.Where("category = ?", f.Category)
	}
	if f.RuleID != "" {
		if n, err := strconv.Atoi(f.RuleID); err == nil && n > 0 {
			q = q.Where("(rule_id = ? OR detector = ?)", f.RuleID, n)
		} else {
			q = q.Where("rule_id = ?", f.RuleID)
		}
	}
	if f.Site != "" {
		q = q.Where("site = ?", f.Site)
	}
	return q
}

// aggRow GROUP BY 聚合行（key 由各查询的 Select 别名决定）。
type aggRow struct {
	Key   string
	Total int64
}

// KV 排行项。
type KV struct {
	Name  string `json:"name"`
	Count int64  `json:"count"`
}

// Stats WAF 概况（前端头部卡片）。
type Stats struct {
	Pending     int            `json:"pending"`
	RetryAt     time.Time      `json:"retryAt"`
	StoreErrors uint64         `json:"storeErrors"`
	Backlog     int            `json:"backlog"`
	Enabled     bool           `json:"enabled"`
	BlockMode   string         `json:"blockMode"`
	AutoBan     bool           `json:"autoBan"`
	Rules       int            `json:"rules"`
	Hits        int64          `json:"hits"`
	ByCat       map[string]int `json:"byCat"`
	ByAction    map[string]int `json:"byAction"`
	TopIPs      []KV           `json:"topIps"`
	TopRules    []KV           `json:"topRules"`
	LastHour    int64          `json:"lastHour"`
	UpdatedAt   time.Time      `json:"updatedAt"`
}

// Stat WAF 概况：命中统计从库表聚合（跨重启累计），活跃信息取内存设置。
func (s *Service) Stat() Stats {
	s.mu.Lock()
	st := Stats{Pending: len(s.pend) + len(s.inFlight), RetryAt: s.retryAt, StoreErrors: s.failedSaves.Load(),
		Enabled: s.settings.Enabled, BlockMode: s.settings.BlockMode, AutoBan: s.banPolicy().enabled,
		Rules: len(s.rules), ByCat: map[string]int{}, ByAction: map[string]int{},
		UpdatedAt: s.settings.UpdatedAt,
	}
	s.mu.Unlock()
	if s.lm != nil {
		st.Backlog = s.lm.SecurityBacklog()
	}
	if s.db == nil {
		return st
	}
	cut := nowFunc().Add(-time.Hour)
	var total int64
	s.db.Model(&model.WafHit{}).Count(&total)
	st.Hits = total
	s.db.Model(&model.WafHit{}).Select("COALESCE(SUM(count),0)").Where("time > ?", cut).Scan(&st.LastHour)

	cats := []aggRow{}
	s.db.Model(&model.WafHit{}).Select("category as key, COALESCE(SUM(count),0) as total").
		Where("time > ?", cut).Group("category").Scan(&cats)
	for _, r := range cats {
		st.ByCat[r.Key] = int(r.Total)
	}
	acts := []aggRow{}
	s.db.Model(&model.WafHit{}).Select("action as key, COALESCE(SUM(count),0) as total").
		Where("time > ?", cut).Group("action").Scan(&acts)
	for _, r := range acts {
		if r.Key == ActionBlock {
			st.ByAction["block"] = int(r.Total)
		} else {
			st.ByAction["observe"] = int(r.Total)
		}
	}
	ips := []aggRow{}
	s.db.Model(&model.WafHit{}).Select("ip as key, COALESCE(SUM(count),0) as total").
		Where("time > ?", cut).Group("ip").Order("total desc").Limit(5).Scan(&ips)
	st.TopIPs = toKV(ips)
	rules := []aggRow{}
	s.db.Model(&model.WafHit{}).Select("rule_name as key, COALESCE(SUM(count),0) as total").
		Where("time > ?", cut).Group("rule_name").Order("total desc").Limit(5).Scan(&rules)
	st.TopRules = toKV(rules)
	return st
}

func toKV(rows []aggRow) []KV {
	out := make([]KV, 0, len(rows))
	for _, r := range rows {
		out = append(out, KV{Name: r.Key, Count: r.Total})
	}
	return out
}

// View 当前配置。
func (s *Service) View() View {
	s.mu.Lock()
	defer s.mu.Unlock()
	rules := append([]Rule(nil), s.rules...)
	return View{Settings: s.settings, Rules: rules, ExemptOK: true}
}

// SetSettings 保存设置并热生效。
func (s *Service) SetSettings(st Settings) error {
	normalizeSettings(&st)
	if err := st.validate(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.commit(st, s.rules)
}

// 持锁写入完整副本，持久化失败时检测引擎和当前配置均保持原样。
func (s *Service) commit(st Settings, rules []Rule) error {
	st.UpdatedAt = nowFunc()
	if err := saveConfig(s.cfg.DataDir, st, rules); err != nil {
		return err
	}
	s.settings, s.rules = st, rules
	clear(s.evidence)
	s.setExempt(st.Exempt)
	if warns := s.engine.Rebuild(rules, st.BlockMode); len(warns) > 0 {
		slog.Warn("waf 规则热加载告警", "warns", warns)
	}
	return nil
}

// SetRule 开关内置/自定义规则或切换动作。
func (s *Service) SetRule(id string, enabled bool, action string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := -1
	for i := range s.rules {
		if s.rules[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return fmt.Errorf("规则不存在")
	}
	if action != "" && action != ActionBlock && action != ActionObserve {
		return fmt.Errorf("动作只能是 block/observe")
	}
	rules := append([]Rule(nil), s.rules...)
	rules[idx].Enabled = enabled
	if action != "" {
		rules[idx].Action = action
	}
	return s.commit(s.settings, rules)
}

// AddRule 新增自定义规则。
func (s *Service) AddRule(r Rule) (Rule, error) {
	r.Name = strings.TrimSpace(r.Name)
	if r.Name == "" {
		return r, fmt.Errorf("规则名不能为空")
	}
	if len([]rune(r.Name)) > 40 {
		return r, fmt.Errorf("规则名过长（上限 40 字）")
	}
	r.Pattern = strings.TrimSpace(r.Pattern)
	if _, err := Compile(r.Pattern); err != nil {
		return r, err
	}
	scope := normalizeScope(r.Scope)
	if len(scope) == 0 {
		return r, fmt.Errorf("作用范围至少选一个（url/query/ua/referer）")
	}
	r.Scope = scope
	if r.Action != ActionBlock && r.Action != ActionObserve {
		r.Action = ActionObserve
	}
	switch r.Severity {
	case SevHigh, SevMedium, SevLow:
	default:
		r.Severity = SevMedium
	}
	r.ID = newID()
	r.Category = CatCustom
	r.Builtin = false
	r.Enabled = true

	s.mu.Lock()
	defer s.mu.Unlock()
	return r, s.commit(s.settings, append(append([]Rule(nil), s.rules...), r))
}

// DeleteRule 删除自定义规则（内置规则只能关，不能删）。
func (s *Service) DeleteRule(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := -1
	for i := range s.rules {
		if s.rules[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return fmt.Errorf("规则不存在")
	}
	if s.rules[idx].Builtin {
		return fmt.Errorf("内置规则不能删除，只能关闭")
	}
	rules := append([]Rule(nil), s.rules[:idx]...)
	return s.commit(s.settings, append(rules, s.rules[idx+1:]...))
}

// Test 对一条构造请求跑规则（前端「规则测试」与排障用，不做封禁）。
func (s *Service) Test(req Request) []Hit {
	if req.Time.IsZero() {
		req.Time = nowFunc()
	}
	if req.Site == "" {
		req.Site = "test"
	}
	if req.IP == "" {
		req.IP = "127.0.0.1"
	}
	s.mu.Lock()
	policy := s.policy
	s.mu.Unlock()
	return s.engine.evaluate(req, policy)
}

// importEvidence 首次启用持久化时，把历史证据文件（hits.1.jsonl 滚动归档 + hits.jsonl）
// 一次性导入 SQLite——升级前的命中记录不因重启/升级丢失。仅在库内尚无记录时执行。
func (s *Service) importEvidence() {
	if s.db == nil {
		return
	}
	var n int64
	if err := s.db.Model(&model.WafHit{}).Count(&n).Error; err != nil || n > 0 {
		return
	}
	dir := filepath.Join(s.cfg.DataDir, "waf")
	imported := 0
	for _, name := range []string{"hits.1.jsonl", "hits.jsonl"} { // 时间正序：先旧档再活档
		f, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64*1024), 1<<20)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var h Hit
			if json.Unmarshal([]byte(line), &h) != nil || h.RuleID == "" {
				continue
			}
			h = sanitize(h)
			s.saveHit(&h)
			imported++
			if imported >= maxImport {
				break
			}
		}
		_ = f.Close()
		if imported >= maxImport {
			break
		}
	}
	if imported > 0 {
		slog.Info("waf 历史命中证据已导入数据库", "count", imported)
	}
}

// PurgeLogs 删除超过保留天数的访问日志命中记录。
func (s *Service) PurgeLogs(days int, now time.Time) (int, error) {
	if s.db == nil || !logretention.Valid(days) {
		return 0, nil
	}
	res := s.db.Where("time < ?", now.AddDate(0, 0, -days)).Delete(&model.WafHit{})
	return int(res.RowsAffected), res.Error
}

// HitCleaner 命中记录保留期清理器：注册进全局 cleanup.Manager（boot 装配），
// 每次执行时读取设置页的日志保留天数（默认 7 天）。
func (s *Service) HitCleaner() cleanup.Cleaner { return hitCleaner{s} }

type hitCleaner struct{ s *Service }

func (hitCleaner) Name() string { return "waf.hits" }

func (c hitCleaner) Cleanup(now time.Time) (int, error) {
	return c.s.PurgeLogs(logretention.Days(c.s.db), now)
}

func normalizeScope(in []string) []string {
	valid := map[string]bool{"url": true, "query": true, "ua": true, "referer": true, "any": true}
	seen := map[string]bool{}
	var out []string
	for _, v := range in {
		v = strings.ToLower(strings.TrimSpace(v))
		if !valid[v] || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func newID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return "custom-" + hex.EncodeToString(b)
}
