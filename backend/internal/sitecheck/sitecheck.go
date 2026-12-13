package sitecheck

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"zjpanel/backend/internal/bus"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/ws"
)

// 站点探测（nginx-ui sitecheck 模式）：按站点配置周期探测，测量延迟、状态码与
// 证书剩余天数；失败达到阈值才告警，记录最近一次结果与最近 30 天样本。
//
// 默认探测走本机回环：URL 的 Host 仍是站点域名（HTTPS 因此有正确 SNI），
// 但 TCP 拨号固定打到 127.0.0.1:80/443，不依赖外部 DNS，也不把探测流量
// 算到真实客户端。站点可配置 TargetURL 改走公网域名，用于验证 DNS/防火墙/
// 公网入口。
const (
	StatusOnline  = "online"
	StatusOffline = "offline"
	StatusError   = "error"

	listenHost         = "127.0.0.1"
	defaultUserAgent   = "ZJPanel-SiteCheck/2.0"
	defaultTimeout     = 10 * time.Second
	defaultInterval    = 60 * time.Second
	defaultMaxRedirect = 3
	maxBodyRead        = 1 << 20
	tickInterval       = 15 * time.Second
	sampleRetention    = 30 * 24 * time.Hour
	settingsKey        = "sitecheck.settings"
)

const (
	ErrorTypeTLS               = "tls"
	ErrorTypeDNS               = "dns"
	ErrorTypeConnectionRefused = "connection_refused"
	ErrorTypeTimeout           = "timeout"
	ErrorTypeNetwork           = "network"
	ErrorTypeStatusCode        = "status_code"
	ErrorTypeContent           = "content"
	ErrorTypeRequest           = "request"
)

// Settings 全局站点探测设置，存 Setting 表 sitecheck.settings。
type Settings struct {
	Enabled     bool `json:"enabled"`
	Concurrency int  `json:"concurrency"`
	IntervalSec int  `json:"intervalSec"`
}

func DefaultSettings() Settings {
	return Settings{Enabled: true, Concurrency: 5, IntervalSec: int(defaultInterval / time.Second)}
}

func (s Settings) normalized() Settings {
	if s.Concurrency < 1 {
		s.Concurrency = 5
	}
	if s.Concurrency > 20 {
		s.Concurrency = 20
	}
	if s.IntervalSec < 30 {
		s.IntervalSec = int(defaultInterval / time.Second)
	}
	if s.IntervalSec > 3600 {
		s.IntervalSec = 3600
	}
	return s
}

// SiteState 由 nginx 站点文件推出来的可探测状态；停用/维护站点不探测、不告警。
type SiteState struct {
	Enabled     bool
	Maintenance bool
}

// EffectiveConfig 把站点配置与全局默认合并后的实际口径，供接口/前端展示。
type EffectiveConfig struct {
	Enabled               bool              `json:"enabled"`
	IntervalSec           int               `json:"intervalSec"`
	TimeoutSec            int               `json:"timeoutSec"`
	Method                string            `json:"method"`
	Path                  string            `json:"path"`
	TargetURL             string            `json:"targetUrl"`
	UserAgent             string            `json:"userAgent"`
	FollowRedirects       bool              `json:"followRedirects"`
	MaxRedirects          int               `json:"maxRedirects"`
	ExpectedStatus        []int             `json:"expectedStatus"`
	ExpectedText          string            `json:"expectedText"`
	NotExpectedText       string            `json:"notExpectedText"`
	ValidateSSL           bool              `json:"validateSsl"`
	Headers               map[string]string `json:"headers,omitempty"`
	AlertEnabled          bool              `json:"alertEnabled"`
	AlertStatusCodes      []int             `json:"alertStatusCodes"`
	AlertNetworkErrors    bool              `json:"alertNetworkErrors"`
	AlertFailureThreshold int               `json:"alertFailureThreshold"`
	AlertRecoveryEnabled  bool              `json:"alertRecoveryEnabled"`
	AlertCooldownSec      int               `json:"alertCooldownSec"`
}

// ConfigView 单站探测配置接口的返回：原始配置 + 实际生效口径 + 告警状态。
type ConfigView struct {
	Config    model.SiteCheckConfig `json:"config"`
	Effective EffectiveConfig       `json:"effective"`
	State     model.SiteCheckState  `json:"state"`
}

// CheckPoint 历史曲线点：原始样本直接返回时 Total=1/Online=0|1；
// 长区间按桶聚合后 Total>1，Online 用于计算真实可用率。
type CheckPoint struct {
	At        time.Time `json:"at"`
	Status    string    `json:"status"`
	Code      int       `json:"code"`
	LatencyMs int64     `json:"latencyMs"`
	CertDays  int       `json:"certDays"`
	ErrorType string    `json:"errorType,omitempty"`
	Total     int       `json:"total"`
	Online    int       `json:"online"`
}

// Summary 列表页需要的轻量探测口径。
type Summary struct {
	Enabled     bool `json:"enabled"`
	IntervalSec int  `json:"intervalSec"`
}

// Result 一次探测的原始结果。
type Result struct {
	Domain    string    `json:"-"`
	Status    string    `json:"status"`
	Code      int       `json:"code"`
	LatencyMs int64     `json:"latencyMs"`
	CertDays  int       `json:"certDays"` // -1=未取到证书
	CheckedAt time.Time `json:"checkedAt"`
	Error     string    `json:"error,omitempty"`
	ErrorType string    `json:"errorType,omitempty"`
}

// Info 站点列表/WS 推送使用的探测摘要。
type Info struct {
	Domain       string    `json:"domain"`
	Status       string    `json:"status"`
	Code         int       `json:"code"`
	LatencyMs    int64     `json:"latencyMs"`
	CertDaysLeft int       `json:"certDaysLeft"` // -1=无证书
	CheckedAt    time.Time `json:"checkedAt"`
	Error        string    `json:"error,omitempty"`
	ErrorType    string    `json:"errorType,omitempty"`
	Enabled      bool      `json:"enabled"`
}

type checkConfig struct {
	Enabled               bool
	Interval              time.Duration
	Timeout               time.Duration
	Method                string
	Path                  string
	TargetURL             string
	UserAgent             string
	FollowRedirects       bool
	MaxRedirects          int
	ExpectedStatus        []int
	ExpectedText          string
	NotExpectedText       string
	ValidateSSL           bool
	Headers               map[string]string
	AlertEnabled          bool
	AlertStatusCodes      []int
	AlertNetworkErrors    bool
	AlertFailureThreshold int
	AlertRecoveryEnabled  bool
	AlertCooldown         time.Duration
}

type alertAction struct {
	topic   string
	payload map[string]any
}

type Service struct {
	db  *gorm.DB
	bus *bus.Bus
	hub *ws.Hub

	probeMu sync.Mutex

	mu       sync.RWMutex
	results  map[string]*Info
	settings Settings

	cfgMu   sync.RWMutex
	configs map[uint]model.SiteCheckConfig

	stateMu sync.Mutex
	states  map[uint]model.SiteCheckState

	stateProvider func() map[string]SiteState

	// prober 测试注入点；生产固定为 probe。
	prober func(model.Site, checkConfig) Result

	transports sync.Map // key -> *http.Transport

	stop      chan struct{}
	wake      chan struct{}
	once      sync.Once
	startOnce sync.Once
}

func New(db *gorm.DB, b *bus.Bus, hub *ws.Hub) *Service {
	s := &Service{
		db: db, bus: b, hub: hub,
		results:  map[string]*Info{},
		settings: DefaultSettings(),
		configs:  map[uint]model.SiteCheckConfig{},
		states:   map[uint]model.SiteCheckState{},
		stop:     make(chan struct{}),
		wake:     make(chan struct{}, 1),
	}
	s.prober = s.probe
	return s
}

// SetSiteStateProvider 注入 nginx 站点文件状态；nil 视为全部可探测。
func (s *Service) SetSiteStateProvider(f func() map[string]SiteState) { s.stateProvider = f }

// Start 启动周期探测：启动即全量探测一次，此后每 15s 检查到期站点。
func (s *Service) Start() {
	s.startOnce.Do(func() {
		s.reloadCaches()
		s.loadStates()
		go s.loop()
	})
}

func (s *Service) Close() { s.once.Do(func() { close(s.stop) }) }

func (s *Service) loop() {
	s.runDue(true)
	ticker := time.NewTicker(tickInterval)
	defer ticker.Stop()
	cleanupTicker := time.NewTicker(time.Hour)
	defer cleanupTicker.Stop()
	s.cleanup()
	for {
		select {
		case <-s.stop:
			return
		case <-s.wake:
			s.runDue(false)
		case <-ticker.C:
			s.runDue(false)
		case <-cleanupTicker.C:
			s.cleanup()
		}
	}
}

// Reload 配置保存后立即生效：重读设置/配置并唤醒调度循环。
func (s *Service) Reload() {
	s.reloadCaches()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) reloadCaches() {
	st := s.loadSettings()
	s.mu.Lock()
	s.settings = st
	s.mu.Unlock()

	cfgs := map[uint]model.SiteCheckConfig{}
	if s.db != nil {
		var rows []model.SiteCheckConfig
		if err := s.db.Find(&rows).Error; err != nil {
			slog.Warn("读取站点探测配置失败", "err", err)
		}
		for _, row := range rows {
			cfgs[row.SiteID] = row
		}
	}
	s.cfgMu.Lock()
	s.configs = cfgs
	s.cfgMu.Unlock()
}

func (s *Service) loadStates() {
	states := map[uint]model.SiteCheckState{}
	if s.db != nil {
		var rows []model.SiteCheckState
		if err := s.db.Find(&rows).Error; err != nil {
			slog.Warn("读取站点探测状态失败", "err", err)
		}
		for _, row := range rows {
			states[row.SiteID] = row
		}
	}
	s.stateMu.Lock()
	s.states = states
	s.stateMu.Unlock()
}

func (s *Service) loadSettings() Settings {
	st := DefaultSettings()
	if s.db == nil {
		return st
	}
	var rec model.Setting
	if err := s.db.Where("key = ?", settingsKey).First(&rec).Error; err != nil {
		return st.normalized()
	}
	if err := json.Unmarshal([]byte(rec.Value), &st); err != nil {
		slog.Warn("站点探测全局设置解析失败，使用默认值", "err", err)
		return DefaultSettings().normalized()
	}
	return st.normalized()
}

func (s *Service) settingsSnapshot() Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.settings.normalized()
}

func (s *Service) configsSnapshot() map[uint]model.SiteCheckConfig {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	out := make(map[uint]model.SiteCheckConfig, len(s.configs))
	for k, v := range s.configs {
		out[k] = v
	}
	return out
}

func (s *Service) statesSnapshot() map[uint]model.SiteCheckState {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	out := make(map[uint]model.SiteCheckState, len(s.states))
	for k, v := range s.states {
		out[k] = v
	}
	return out
}

func (s *Service) state(siteID uint) model.SiteCheckState {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	st := s.states[siteID]
	if st.SiteID == 0 {
		st.SiteID = siteID
	}
	return st
}

func (s *Service) listSites() ([]model.Site, error) {
	var sites []model.Site
	if err := s.db.Find(&sites).Error; err != nil {
		slog.Warn("站点探测读取站点失败", "err", err)
		return nil, err
	}
	return sites, nil
}

// disabledProjects 停用应用的项目 ID 集合（每轮探测取一次，避免逐站点查库）。
func (s *Service) disabledProjects() map[uint]bool {
	out := map[uint]bool{}
	if s.db == nil {
		return out
	}
	var ids []uint
	if err := s.db.Model(&model.ComposeProject{}).Where("disabled = ?", true).Pluck("id", &ids).Error; err != nil {
		slog.Warn("站点探测读取停用应用失败", "err", err)
		return out
	}
	for _, id := range ids {
		out[id] = true
	}
	return out
}

func siteDisabled(site model.Site, disabled map[uint]bool) bool {
	return site.ComposeProjectID != nil && disabled[*site.ComposeProjectID]
}

type probeJob struct {
	index int
	site  model.Site
	cfg   checkConfig
}

// runDue 探测本轮到期的站点；force=true 时忽略单站间隔（启动/手动）。
func (s *Service) runDue(force bool) {
	settings := s.settingsSnapshot()
	if !settings.Enabled {
		return
	}
	s.probeMu.Lock()
	defer s.probeMu.Unlock()

	sites, err := s.listSites()
	if err != nil || len(sites) == 0 {
		return
	}
	configs := s.configsSnapshot()
	states := s.statesSnapshot()
	siteStates := map[string]SiteState{}
	if s.stateProvider != nil {
		siteStates = s.stateProvider()
	}
	now := time.Now()
	jobs := make([]probeJob, 0, len(sites))
	for i := range sites {
		site := sites[i]
		if s.stateProvider != nil {
			st, ok := siteStates[site.Domain]
			if !ok || !st.Enabled || st.Maintenance {
				continue
			}
		}
		cfg := effectiveConfig(site, configs[site.ID], settings)
		if !cfg.Enabled {
			continue
		}
		if !force {
			if last := states[site.ID].LastCheckedAt; last != nil && now.Sub(*last) < cfg.Interval {
				continue
			}
		}
		jobs = append(jobs, probeJob{index: i, site: site, cfg: cfg})
	}
	results := s.probeJobs(jobs, settings.Concurrency)
	if len(jobs) > 0 {
		disabled := s.disabledProjects()
		s.persistJobs(jobs, results, siteStates, disabled, true)
		s.broadcast()
	}
}

func (s *Service) probeJobs(jobs []probeJob, concurrency int) []Result {
	results := make([]Result, len(jobs))
	if len(jobs) == 0 {
		return results
	}
	if concurrency < 1 {
		concurrency = 1
	}
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup
	for i := range jobs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if s.prober != nil {
				results[i] = s.prober(jobs[i].site, jobs[i].cfg)
			}
			results[i].Domain = jobs[i].site.Domain
		}(i)
	}
	wg.Wait()
	return results
}

// probeAll 兼容旧调用：全量探测一轮并发事件。
func (s *Service) probeAll() { s.runDue(true) }

// ProbeAllNow 同步全量探测一轮并返回各站点结果（「一切安好？」按钮用）：
// 用户主动触发的复检不带告警，结果先落库，再由调用方决定应用停用/正常。
func (s *Service) ProbeAllNow() (map[string]*Info, error) {
	settings := s.settingsSnapshot()
	if !settings.Enabled {
		return map[string]*Info{}, nil
	}
	s.probeMu.Lock()
	defer s.probeMu.Unlock()

	sites, err := s.listSites()
	if err != nil {
		return nil, err
	}
	if len(sites) == 0 {
		return map[string]*Info{}, nil
	}
	configs := s.configsSnapshot()
	siteStates := map[string]SiteState{}
	if s.stateProvider != nil {
		siteStates = s.stateProvider()
	}
	jobs := make([]probeJob, 0, len(sites))
	for i := range sites {
		site := sites[i]
		if s.stateProvider != nil {
			st, ok := siteStates[site.Domain]
			if !ok || !st.Enabled || st.Maintenance {
				continue
			}
		}
		cfg := effectiveConfig(site, configs[site.ID], settings)
		if !cfg.Enabled {
			continue
		}
		jobs = append(jobs, probeJob{index: i, site: site, cfg: cfg})
	}
	results := s.probeJobs(jobs, settings.Concurrency)
	if len(jobs) > 0 {
		disabled := s.disabledProjects()
		s.persistJobs(jobs, results, siteStates, disabled, false)
		s.broadcast()
	}

	out := make(map[string]*Info, len(jobs))
	for i := range jobs {
		out[jobs[i].site.Domain] = infoFromResult(jobs[i].site.Domain, results[i])
	}
	return out, nil
}

// persistJobs 串行落库（SQLite 单写）：站点摘要 + 样本 + 告警状态，
// 事件在事务提交成功后再发布，避免“告警了但状态没落库”导致重启重复告警。
func (s *Service) persistJobs(jobs []probeJob, results []Result, siteStates map[string]SiteState, disabled map[uint]bool, emitEvents bool) {
	if s.db == nil {
		for i := range jobs {
			s.cacheResult(jobs[i].site.Domain, results[i])
		}
		return
	}
	tx := s.db.Begin()
	if tx.Error != nil {
		slog.Warn("站点探测落库事务开启失败", "err", tx.Error)
		for i := range jobs {
			s.cacheResult(jobs[i].site.Domain, results[i])
		}
		return
	}
	states := s.statesSnapshot()
	actions := make([]alertAction, 0, len(jobs))
	now := time.Now()
	for i := range jobs {
		job := jobs[i]
		res := results[i]
		if res.CheckedAt.IsZero() {
			res.CheckedAt = now
			results[i] = res
		}
		updates := map[string]any{
			"check_status":     res.Status,
			"check_code":       res.Code,
			"check_latency_ms": res.LatencyMs,
			"check_cert_days":  res.CertDays,
			"check_error_type": res.ErrorType,
			"check_error":      res.Error,
			"checked_at":       res.CheckedAt,
		}
		if err := tx.Model(&model.Site{}).Where("id = ?", job.site.ID).UpdateColumns(updates).Error; err != nil {
			tx.Rollback()
			slog.Warn("站点探测结果落库失败", "domain", job.site.Domain, "err", err)
			return
		}
		if err := tx.Create(&model.SiteCheckSample{
			SiteID: job.site.ID, At: res.CheckedAt, Status: res.Status, Code: res.Code,
			LatencyMs: res.LatencyMs, CertDays: res.CertDays, ErrorType: res.ErrorType,
		}).Error; err != nil {
			tx.Rollback()
			slog.Warn("站点探测样本落库失败", "domain", job.site.Domain, "err", err)
			return
		}
		ignored := siteDisabled(job.site, disabled)
		if st, ok := siteStates[job.site.Domain]; ok && (!st.Enabled || st.Maintenance) {
			ignored = true
		}
		next, acts := evaluateState(states[job.site.ID], job.cfg, res, ignored, emitEvents, now)
		next.SiteID = job.site.ID
		states[job.site.ID] = next
		actions = append(actions, acts...)
		if err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "site_id"}},
			DoUpdates: clause.AssignmentColumns([]string{"last_status", "consecutive_failures", "failure_notified", "last_notified_at", "last_checked_at", "cert_alert_bucket", "updated_at"}),
		}).Create(&next).Error; err != nil {
			tx.Rollback()
			slog.Warn("站点探测状态落库失败", "domain", job.site.Domain, "err", err)
			return
		}
	}
	if err := tx.Commit().Error; err != nil {
		slog.Warn("站点探测落库事务提交失败", "err", err)
		return
	}
	for i := range jobs {
		s.cacheResult(jobs[i].site.Domain, results[i])
	}
	s.stateMu.Lock()
	for k, v := range states {
		s.states[k] = v
	}
	s.stateMu.Unlock()
	if s.bus != nil {
		for _, action := range actions {
			s.bus.Publish(action.topic, action.payload)
		}
	}
}

func (s *Service) cacheResult(domain string, res Result) {
	info := infoFromResult(domain, res)
	s.mu.Lock()
	s.results[domain] = info
	s.mu.Unlock()
}

func infoFromResult(domain string, res Result) *Info {
	return &Info{
		Domain: domain, Status: res.Status, Code: res.Code, LatencyMs: res.LatencyMs,
		CertDaysLeft: res.CertDays, CheckedAt: res.CheckedAt, Error: res.Error,
		ErrorType: res.ErrorType, Enabled: true,
	}
}

// evaluateState 计算新的告警状态与需要发布的事件。
func evaluateState(old model.SiteCheckState, cfg checkConfig, res Result, ignored, emitEvents bool, now time.Time) (model.SiteCheckState, []alertAction) {
	st := old
	st.LastStatus = res.Status
	st.LastCheckedAt = &now
	// 手动测试/「一切安好」只更新摘要，不推进失败计数与已通知标记，
	// 否则一次手动复检会把待确认的失败吞掉，导致正式轮次不再告警。
	if !emitEvents {
		return st, nil
	}
	actions := make([]alertAction, 0, 2)

	if ignored || !cfg.AlertEnabled {
		st.ConsecutiveFailures = 0
		st.FailureNotified = false
		st.LastNotifiedAt = nil
		return st, nil
	}

	if isAlertFailure(cfg, res) {
		st.ConsecutiveFailures++
		threshold := cfg.AlertFailureThreshold
		if threshold < 1 {
			threshold = 1
		}
		should := st.ConsecutiveFailures >= threshold && !st.FailureNotified
		if st.FailureNotified && cfg.AlertCooldown > 0 && st.LastNotifiedAt != nil &&
			now.Sub(*st.LastNotifiedAt) >= cfg.AlertCooldown {
			should = true
		}
		if should {
			if emitEvents {
				actions = append(actions, alertAction{topic: "sitecheck.down", payload: map[string]any{
					"domain": res.Domain, "code": res.Code, "error": res.Error,
					"errorType": res.ErrorType, "failureCount": st.ConsecutiveFailures,
				}})
			}
			st.FailureNotified = true
			st.LastNotifiedAt = &now
		}
	} else if res.Status == StatusOnline {
		if st.FailureNotified && cfg.AlertRecoveryEnabled && emitEvents {
			actions = append(actions, alertAction{topic: "sitecheck.up", payload: map[string]any{
				"domain": res.Domain, "code": res.Code, "notifyRecovery": true,
			}})
		}
		st.ConsecutiveFailures = 0
		st.FailureNotified = false
		st.LastNotifiedAt = nil
	} else {
		// 不在告警策略内的失败（例如 404 但只告警 5xx）：只清待确认计数，
		// 已通知的故障保留到真正恢复，避免状态被“非告警失败”洗掉。
		st.ConsecutiveFailures = 0
	}

	if res.CertDays >= 0 {
		bucket := certBucket(res.CertDays)
		if bucket > 0 && (st.CertAlertBucket == 0 || bucket < st.CertAlertBucket) {
			if emitEvents {
				actions = append(actions, alertAction{topic: "sitecheck.cert_expiring", payload: map[string]any{
					"domain": res.Domain, "daysLeft": res.CertDays, "bucket": bucket,
				}})
			}
			st.CertAlertBucket = bucket
		} else if bucket == 0 {
			st.CertAlertBucket = 0
		} else if bucket > st.CertAlertBucket {
			st.CertAlertBucket = bucket
		}
	}
	return st, actions
}

func certBucket(days int) int {
	switch {
	case days <= 1:
		return 1
	case days <= 3:
		return 3
	case days <= 7:
		return 7
	case days <= 15:
		return 15
	case days <= 30:
		return 30
	default:
		return 0
	}
}

func isAlertFailure(cfg checkConfig, res Result) bool {
	if !cfg.AlertEnabled || res.Status == StatusOnline {
		return false
	}
	// 内容断言不依赖告警状态码：否则一个返回 200 的错误页永远不会告警，断言就失去意义；
	// 请求构造失败（目标 URL 非法等）属于配置错误，同样直接告警。
	if res.ErrorType == ErrorTypeContent || res.ErrorType == ErrorTypeRequest {
		return true
	}
	if res.Code > 0 && containsInt(cfg.AlertStatusCodes, res.Code) {
		return true
	}
	if res.Code == 0 && cfg.AlertNetworkErrors &&
		(res.Status == StatusOffline || res.Status == StatusError) {
		return true
	}
	return false
}

// probe 单站探测。loopback=true 时 URL 仍用域名（保证 SNI/Host），
// 只把 TCP 拨号改到 127.0.0.1；TargetURL 非空则完全按公网目标访问。
func (s *Service) probe(site model.Site, cfg checkConfig) Result {
	res := Result{Status: StatusError, CertDays: -1, CheckedAt: time.Now(), Domain: site.Domain}
	target, loopback, port, err := buildTarget(site, cfg)
	if err != nil {
		res.Error, res.ErrorType = err.Error(), ErrorTypeRequest
		return res
	}
	method := cfg.Method
	if method == "" {
		method = http.MethodGet
	}
	req, err := http.NewRequestWithContext(context.Background(), method, target, nil)
	if err != nil {
		res.Error, res.ErrorType = err.Error(), ErrorTypeRequest
		return res
	}
	if cfg.UserAgent != "" {
		req.Header.Set("User-Agent", cfg.UserAgent)
	}
	for k, v := range cfg.Headers {
		req.Header.Set(k, v)
	}
	client := s.clientFor(site, cfg, loopback, port)
	start := time.Now()
	resp, err := client.Do(req)
	res.LatencyMs = time.Since(start).Milliseconds()
	if err != nil {
		res.Status = StatusError
		res.Error = err.Error()
		res.ErrorType = classifyError(err)
		return res
	}
	defer resp.Body.Close()
	res.Code = resp.StatusCode
	res.CertDays = certDays(resp)
	if !containsInt(cfg.ExpectedStatus, resp.StatusCode) {
		res.Status = StatusOffline
		res.Error = fmt.Sprintf("HTTP %d", resp.StatusCode)
		res.ErrorType = ErrorTypeStatusCode
		return res
	}
	if cfg.ExpectedText != "" || cfg.NotExpectedText != "" {
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxBodyRead))
		if readErr != nil {
			res.Status = StatusError
			res.Error = readErr.Error()
			res.ErrorType = ErrorTypeNetwork
			return res
		}
		text := string(body)
		if cfg.ExpectedText != "" && !strings.Contains(text, cfg.ExpectedText) {
			res.Status = StatusOffline
			res.Error = "响应内容缺少期望文本"
			res.ErrorType = ErrorTypeContent
			return res
		}
		if cfg.NotExpectedText != "" && strings.Contains(text, cfg.NotExpectedText) {
			res.Status = StatusOffline
			res.Error = "响应内容命中排除文本"
			res.ErrorType = ErrorTypeContent
			return res
		}
	}
	res.Status = StatusOnline
	return res
}

func certDays(resp *http.Response) int {
	if resp == nil || resp.TLS == nil || len(resp.TLS.PeerCertificates) == 0 {
		return -1
	}
	return int(time.Until(resp.TLS.PeerCertificates[0].NotAfter).Hours() / 24)
}

func buildTarget(site model.Site, cfg checkConfig) (string, bool, string, error) {
	path := cfg.Path
	if path == "" {
		path = "/"
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	if cfg.TargetURL != "" {
		u, err := url.Parse(cfg.TargetURL)
		if err != nil || u.Host == "" {
			return "", false, "", fmt.Errorf("探测目标 URL 无效: %s", cfg.TargetURL)
		}
		if path != "/" {
			u.Path = strings.TrimRight(u.Path, "/") + path
		}
		return u.String(), false, "", nil
	}
	scheme, port := "http", "80"
	if site.SSL {
		scheme, port = "https", "443"
	}
	return fmt.Sprintf("%s://%s%s", scheme, site.Domain, path), true, port, nil
}

func (s *Service) clientFor(site model.Site, cfg checkConfig, loopback bool, port string) *http.Client {
	tlsCfg := &tls.Config{InsecureSkipVerify: !cfg.ValidateSSL}
	key := fmt.Sprintf("%t|%s|%t|%s", loopback, port, cfg.ValidateSSL, site.Domain)
	trAny, _ := s.transports.LoadOrStore(key, newTransport(tlsCfg, loopback, site.Domain))
	tr := trAny.(*http.Transport)
	client := &http.Client{Transport: tr}
	if cfg.Timeout > 0 {
		client.Timeout = cfg.Timeout
	} else {
		client.Timeout = defaultTimeout
	}
	if !cfg.FollowRedirects {
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	} else {
		max := cfg.MaxRedirects
		if max < 1 {
			max = defaultMaxRedirect
		}
		client.CheckRedirect = func(_ *http.Request, via []*http.Request) error {
			if len(via) >= max {
				return fmt.Errorf("stopped after %d redirects", max)
			}
			return nil
		}
	}
	return client
}

func newTransport(tlsCfg *tls.Config, loopback bool, siteDomain string) *http.Transport {
	dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		DialContext:         dialer.DialContext,
		TLSClientConfig:     tlsCfg,
		TLSHandshakeTimeout: 10 * time.Second,
		IdleConnTimeout:     30 * time.Second,
		MaxIdleConns:        20,
		MaxIdleConnsPerHost: 4,
		ForceAttemptHTTP2:   true,
	}
	if loopback {
		siteHost := strings.ToLower(siteDomain)
		tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, p, err := net.SplitHostPort(addr)
			if err == nil && strings.EqualFold(host, siteHost) && (p == "80" || p == "443") {
				// 同一站点的 http→https 重定向也留在回环，避免依赖公网 DNS；
				// 跨域名重定向仍按目标真实地址访问，行为与浏览器一致。
				return dialer.DialContext(ctx, network, net.JoinHostPort(listenHost, p))
			}
			return dialer.DialContext(ctx, network, addr)
		}
	}
	return tr
}

func classifyError(err error) string {
	if err == nil {
		return ""
	}
	if isTLSError(err) {
		return ErrorTypeTLS
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return ErrorTypeDNS
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return ErrorTypeConnectionRefused
	}
	if isTimeoutError(err) {
		return ErrorTypeTimeout
	}
	return ErrorTypeNetwork
}

func isTLSError(err error) bool {
	var verificationErr *tls.CertificateVerificationError
	if errors.As(err, &verificationErr) {
		return true
	}
	var unknownAuthorityErr x509.UnknownAuthorityError
	if errors.As(err, &unknownAuthorityErr) {
		return true
	}
	var hostnameErr x509.HostnameError
	if errors.As(err, &hostnameErr) {
		return true
	}
	var invalidCertErr x509.CertificateInvalidError
	if errors.As(err, &invalidCertErr) {
		return true
	}
	var recordHeaderErr tls.RecordHeaderError
	if errors.As(err, &recordHeaderErr) {
		return true
	}
	var alertErr tls.AlertError
	return errors.As(err, &alertErr)
}

func isTimeoutError(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func containsInt(list []int, v int) bool {
	for _, item := range list {
		if item == v {
			return true
		}
	}
	return false
}

// Get 返回某域名最近一次探测结果。
func (s *Service) Get(domain string) *Info {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.results[domain]
}

// All 返回全部站点最近一次探测结果。
func (s *Service) All() map[string]*Info {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]*Info, len(s.results))
	for k, v := range s.results {
		cp := *v
		out[k] = &cp
	}
	return out
}

func (s *Service) broadcast() {
	if s.hub == nil {
		return
	}
	payload, err := json.Marshal(map[string]any{"type": "update", "sites": s.All()})
	if err != nil {
		return
	}
	s.hub.Broadcast("sitecheck", payload)
}

func (s *Service) cleanup() {
	if s.db == nil {
		return
	}
	if err := s.db.Where("at < ?", time.Now().Add(-sampleRetention)).Delete(&model.SiteCheckSample{}).Error; err != nil {
		slog.Warn("站点探测样本清理失败", "err", err)
		return
	}
	// 站点删除后遗留的配置/状态一并回收（正常删除路径已清理，这里兜底）。
	if err := s.db.Exec("DELETE FROM site_check_configs WHERE site_id NOT IN (SELECT id FROM sites)").Error; err != nil {
		slog.Warn("站点探测配置清理失败", "err", err)
	}
	if err := s.db.Exec("DELETE FROM site_check_states WHERE site_id NOT IN (SELECT id FROM sites)").Error; err != nil {
		slog.Warn("站点探测状态清理失败", "err", err)
	}
}

// effectiveConfig 合并全局默认与单站配置。
func effectiveConfig(site model.Site, cfg model.SiteCheckConfig, settings Settings) checkConfig {
	c := checkConfig{
		Enabled:               true,
		Interval:              time.Duration(settings.IntervalSec) * time.Second,
		Timeout:               defaultTimeout,
		Method:                http.MethodGet,
		Path:                  "/",
		UserAgent:             defaultUserAgent,
		FollowRedirects:       true,
		MaxRedirects:          defaultMaxRedirect,
		ExpectedStatus:        []int{http.StatusOK},
		AlertEnabled:          true,
		AlertStatusCodes:      []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout},
		AlertNetworkErrors:    true,
		AlertFailureThreshold: 2,
		AlertRecoveryEnabled:  true,
		AlertCooldown:         900 * time.Second,
	}
	if cfg.SiteID == 0 {
		return c
	}
	c.Enabled = cfg.Enabled
	if cfg.IntervalSec > 0 {
		c.Interval = time.Duration(cfg.IntervalSec) * time.Second
	}
	if cfg.TimeoutSec > 0 {
		c.Timeout = time.Duration(cfg.TimeoutSec) * time.Second
	}
	if cfg.Method != "" {
		c.Method = cfg.Method
	}
	if cfg.Path != "" {
		c.Path = cfg.Path
	}
	c.TargetURL = strings.TrimSpace(cfg.TargetURL)
	if cfg.UserAgent != "" {
		c.UserAgent = cfg.UserAgent
	}
	c.FollowRedirects = cfg.FollowRedirects
	if cfg.MaxRedirects > 0 {
		c.MaxRedirects = cfg.MaxRedirects
	}
	if len(cfg.ExpectedStatus) > 0 {
		c.ExpectedStatus = append([]int(nil), cfg.ExpectedStatus...)
	}
	c.ExpectedText = cfg.ExpectedText
	c.NotExpectedText = cfg.NotExpectedText
	c.ValidateSSL = cfg.ValidateSSL
	if len(cfg.Headers) > 0 {
		c.Headers = make(map[string]string, len(cfg.Headers))
		for k, v := range cfg.Headers {
			c.Headers[k] = v
		}
	}
	c.AlertEnabled = cfg.AlertEnabled
	if len(cfg.AlertStatusCodes) > 0 {
		c.AlertStatusCodes = append([]int(nil), cfg.AlertStatusCodes...)
	}
	c.AlertNetworkErrors = cfg.AlertNetworkErrors
	if cfg.AlertFailureThreshold > 0 {
		c.AlertFailureThreshold = cfg.AlertFailureThreshold
	}
	c.AlertRecoveryEnabled = cfg.AlertRecoveryEnabled
	if cfg.AlertCooldownSec >= 0 {
		c.AlertCooldown = time.Duration(cfg.AlertCooldownSec) * time.Second
	}
	return c
}

func (c checkConfig) view() EffectiveConfig {
	return EffectiveConfig{
		Enabled: c.Enabled, IntervalSec: int(c.Interval / time.Second), TimeoutSec: int(c.Timeout / time.Second),
		Method: c.Method, Path: c.Path, TargetURL: c.TargetURL, UserAgent: c.UserAgent,
		FollowRedirects: c.FollowRedirects, MaxRedirects: c.MaxRedirects,
		ExpectedStatus: append([]int(nil), c.ExpectedStatus...),
		ExpectedText:   c.ExpectedText, NotExpectedText: c.NotExpectedText, ValidateSSL: c.ValidateSSL,
		Headers:               cloneMap(c.Headers),
		AlertEnabled:          c.AlertEnabled,
		AlertStatusCodes:      append([]int(nil), c.AlertStatusCodes...),
		AlertNetworkErrors:    c.AlertNetworkErrors,
		AlertFailureThreshold: c.AlertFailureThreshold,
		AlertRecoveryEnabled:  c.AlertRecoveryEnabled,
		AlertCooldownSec:      int(c.AlertCooldown / time.Second),
	}
}

func cloneMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// NormalizeConfig 校验并规范化单站配置；零值按默认口径解释。
func NormalizeConfig(c *model.SiteCheckConfig) error {
	c.Method = strings.ToUpper(strings.TrimSpace(c.Method))
	if c.Method == "" {
		c.Method = http.MethodGet
	}
	if c.Method != http.MethodGet && c.Method != http.MethodHead {
		return fmt.Errorf("探测方法只支持 GET/HEAD")
	}
	c.Path = strings.TrimSpace(c.Path)
	if c.Path == "" {
		c.Path = "/"
	}
	if !strings.HasPrefix(c.Path, "/") {
		c.Path = "/" + c.Path
	}
	if len(c.Path) > 255 {
		return fmt.Errorf("探测路径过长")
	}
	if strings.ContainsAny(c.Path, "\r\n") {
		return fmt.Errorf("探测路径不能包含换行")
	}
	if c.UserAgent = strings.TrimSpace(c.UserAgent); c.UserAgent == "" {
		c.UserAgent = defaultUserAgent
	}
	if strings.ContainsAny(c.UserAgent, "\r\n") {
		return fmt.Errorf("User-Agent 不能包含换行")
	}
	if len(c.TargetURL) > 0 {
		c.TargetURL = strings.TrimSpace(c.TargetURL)
		u, err := url.Parse(c.TargetURL)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Fragment != "" {
			return fmt.Errorf("探测目标必须是 http/https 绝对 URL，且不能带用户信息或片段")
		}
		c.TargetURL = strings.TrimSpace(c.TargetURL)
	}
	if c.IntervalSec != 0 && (c.IntervalSec < 30 || c.IntervalSec > 3600) {
		return fmt.Errorf("探测间隔必须在 30-3600 秒之间")
	}
	if c.TimeoutSec != 0 && (c.TimeoutSec < 1 || c.TimeoutSec > 60) {
		return fmt.Errorf("探测超时必须在 1-60 秒之间")
	}
	if c.FollowRedirects {
		if c.MaxRedirects == 0 {
			c.MaxRedirects = defaultMaxRedirect
		}
		if c.MaxRedirects < 1 || c.MaxRedirects > 10 {
			return fmt.Errorf("最大重定向次数必须在 1-10 之间")
		}
	} else {
		c.MaxRedirects = 0
	}
	if len(c.ExpectedStatus) == 0 {
		c.ExpectedStatus = []int{http.StatusOK}
	}
	for _, code := range c.ExpectedStatus {
		if code < 100 || code > 599 {
			return fmt.Errorf("期望状态码必须在 100-599 之间")
		}
	}
	c.ExpectedStatus = uniqueSortedInts(c.ExpectedStatus)
	if len(c.Headers) > 20 {
		return fmt.Errorf("自定义 Header 最多 20 个")
	}
	canonical := make(map[string]string, len(c.Headers))
	for key, value := range c.Headers {
		k := http.CanonicalHeaderKey(strings.TrimSpace(key))
		if k == "" || k == "Host" || k == "Content-Length" || k == "Transfer-Encoding" || k == "Connection" {
			return fmt.Errorf("不允许自定义 Header: %s", key)
		}
		if strings.ContainsAny(value, "\r\n") {
			return fmt.Errorf("Header %s 的值不能包含换行", key)
		}
		if len(value) > 2048 {
			return fmt.Errorf("Header %s 的值过长", key)
		}
		canonical[k] = value
	}
	c.Headers = canonical
	if len(c.AlertStatusCodes) == 0 {
		c.AlertStatusCodes = []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout}
	}
	for _, code := range c.AlertStatusCodes {
		if code < 100 || code > 599 {
			return fmt.Errorf("告警状态码必须在 100-599 之间")
		}
	}
	c.AlertStatusCodes = uniqueSortedInts(c.AlertStatusCodes)
	if c.AlertFailureThreshold == 0 {
		c.AlertFailureThreshold = 2
	}
	if c.AlertFailureThreshold < 1 || c.AlertFailureThreshold > 10 {
		return fmt.Errorf("失败阈值必须在 1-10 次之间")
	}
	if c.AlertCooldownSec < 0 || c.AlertCooldownSec > 86400 {
		return fmt.Errorf("重复告警冷却必须在 0-86400 秒之间")
	}
	return nil
}

func uniqueSortedInts(in []int) []int {
	seen := map[int]bool{}
	out := make([]int, 0, len(in))
	for _, v := range in {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	sort.Ints(out)
	return out
}

// ConfigFor 返回单站配置视图；没有配置行时给出默认值，不落库。
func (s *Service) ConfigFor(site model.Site) ConfigView {
	var cfg model.SiteCheckConfig
	s.cfgMu.RLock()
	cfg, ok := s.configs[site.ID]
	s.cfgMu.RUnlock()
	if !ok {
		cfg = model.SiteCheckConfig{
			SiteID: site.ID, Enabled: true, FollowRedirects: true, MaxRedirects: defaultMaxRedirect,
			ExpectedStatus: []int{http.StatusOK},
			AlertEnabled:   true, AlertStatusCodes: []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout},
			AlertNetworkErrors: true, AlertFailureThreshold: 2, AlertRecoveryEnabled: true,
			AlertCooldownSec: 900,
		}
	}
	eff := effectiveConfig(site, cfg, s.settingsSnapshot())
	return ConfigView{Config: cfg, Effective: eff.view(), State: s.state(site.ID)}
}

// SaveConfig 保存单站配置并清空旧告警状态（配置变了，旧故障确认不再适用）。
func (s *Service) SaveConfig(siteID uint, cfg model.SiteCheckConfig) error {
	s.probeMu.Lock()
	defer s.probeMu.Unlock()
	cfg.SiteID = siteID
	if err := NormalizeConfig(&cfg); err != nil {
		return err
	}
	if s.db != nil {
		// Create + OnConflict 走 GORM 字段序列化：expected_status / headers /
		// alert_status_codes 是 JSON 列，用 map 更新会绕过 serializer 把切片直接交给
		// SQLite。这里用整行 upsert，并在冲突时只更新业务列。
		if err := s.db.Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "site_id"}},
			DoUpdates: clause.AssignmentColumns([]string{
				"enabled", "interval_sec", "timeout_sec", "method", "path", "target_url", "user_agent",
				"follow_redirects", "max_redirects", "expected_status", "expected_text", "not_expected_text",
				"validate_ssl", "headers", "alert_enabled", "alert_status_codes", "alert_network_errors",
				"alert_failure_threshold", "alert_recovery_enabled", "alert_cooldown_sec", "updated_at",
			}),
		}).Create(&cfg).Error; err != nil {
			return err
		}
		if err := s.db.Where("site_id = ?", siteID).Delete(&model.SiteCheckState{}).Error; err != nil {
			return err
		}
	}
	s.cfgMu.Lock()
	s.configs[siteID] = cfg
	s.cfgMu.Unlock()
	s.stateMu.Lock()
	delete(s.states, siteID)
	s.stateMu.Unlock()
	s.Reload()
	return nil
}

// Test 用未保存的配置试跑一次，不写库、不发事件。
func (s *Service) Test(site model.Site, cfg model.SiteCheckConfig) Result {
	cfg.SiteID = site.ID
	if err := NormalizeConfig(&cfg); err != nil {
		return Result{Domain: site.Domain, Status: StatusError, CertDays: -1, CheckedAt: time.Now(), Error: err.Error(), ErrorType: ErrorTypeRequest}
	}
	cfg.Enabled = true
	eff := effectiveConfig(site, cfg, s.settingsSnapshot())
	return s.probe(site, eff)
}

// ProbeNow 立即按已保存配置探测一次并落库，但不发告警。
func (s *Service) ProbeNow(site model.Site) (*Info, error) {
	s.probeMu.Lock()
	defer s.probeMu.Unlock()
	s.cfgMu.RLock()
	cfg, ok := s.configs[site.ID]
	s.cfgMu.RUnlock()
	if !ok {
		cfg = model.SiteCheckConfig{SiteID: site.ID, Enabled: true, FollowRedirects: true, MaxRedirects: defaultMaxRedirect,
			ExpectedStatus: []int{http.StatusOK}, AlertEnabled: true,
			AlertStatusCodes:   []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout},
			AlertNetworkErrors: true, AlertFailureThreshold: 2, AlertRecoveryEnabled: true, AlertCooldownSec: 900}
	}
	eff := effectiveConfig(site, cfg, s.settingsSnapshot())
	eff.Enabled = true
	res := s.probe(site, eff)
	job := probeJob{site: site, cfg: eff}
	s.persistJobs([]probeJob{job}, []Result{res}, map[string]SiteState{}, map[uint]bool{}, false)
	return infoFromResult(site.Domain, res), nil
}

// Samples 返回指定时间之后的历史点。长区间按桶聚合到 maxPoints 个点，
// 同时保留 Total/Online 以便前端计算真实可用率，而不是只看最后一个状态。
func (s *Service) Samples(siteID uint, since time.Time, maxPoints int) ([]CheckPoint, error) {
	if maxPoints <= 0 {
		maxPoints = 720
	}
	if s.db == nil {
		return nil, nil
	}
	var rows []model.SiteCheckSample
	if err := s.db.Where("site_id = ? AND at >= ?", siteID, since).Order("at ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	bucket := (len(rows) + maxPoints - 1) / maxPoints
	points := make([]CheckPoint, 0, maxPoints)
	for start := 0; start < len(rows); start += bucket {
		end := start + bucket
		if end > len(rows) {
			end = len(rows)
		}
		p := CheckPoint{At: rows[end-1].At, CertDays: -1}
		hasError, hasOffline := false, false
		var latSum int64
		var latN int
		for _, r := range rows[start:end] {
			p.Total++
			if r.Status == StatusOnline {
				p.Online++
			} else if r.Status == StatusError {
				hasError = true
			} else {
				hasOffline = true
			}
			if r.Code != 0 {
				p.Code = r.Code
			}
			if r.LatencyMs >= 0 {
				latSum += r.LatencyMs
				latN++
			}
			if r.CertDays >= 0 {
				p.CertDays = r.CertDays
			}
			if r.ErrorType != "" {
				p.ErrorType = r.ErrorType
			}
		}
		switch {
		case hasError:
			p.Status = StatusError
		case hasOffline:
			p.Status = StatusOffline
		default:
			p.Status = StatusOnline
		}
		if latN > 0 {
			p.LatencyMs = latSum / int64(latN)
		}
		points = append(points, p)
	}
	return points, nil
}

// Settings 返回全局设置副本。
func (s *Service) Settings() Settings { return s.settingsSnapshot() }

// SaveSettings 保存全局设置并立即生效。
func (s *Service) SaveSettings(st Settings) error {
	st = st.normalized()
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if s.db != nil {
		if err := s.db.Save(&model.Setting{Key: settingsKey, Value: string(b)}).Error; err != nil {
			return err
		}
	}
	s.mu.Lock()
	s.settings = st
	s.mu.Unlock()
	s.Reload()
	return nil
}

// DefaultSummary 没有单站配置时列表页使用的口径。
func (s *Service) DefaultSummary() Summary {
	st := s.settingsSnapshot()
	return Summary{Enabled: st.Enabled, IntervalSec: st.IntervalSec}
}

// Summaries 返回已有单站配置的轻量口径。
func (s *Service) Summaries() map[uint]Summary {
	st := s.settingsSnapshot()
	out := map[uint]Summary{}
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	for id, cfg := range s.configs {
		interval := st.IntervalSec
		if cfg.IntervalSec > 0 {
			interval = cfg.IntervalSec
		}
		out[id] = Summary{Enabled: cfg.Enabled && st.Enabled, IntervalSec: interval}
	}
	return out
}
