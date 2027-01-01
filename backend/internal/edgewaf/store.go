package edgewaf

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
	"zjpanel/backend/internal/wafdetect"
)

// 独立 WAL 库：worker 不打开面板主库，面板维护/恢复/退出不影响判定或取证。
type Store struct {
	dir string
	db  *gorm.DB
}

type Event struct {
	Phase       string     `json:"phase,omitempty"`
	Pack        string     `json:"pack,omitempty"`
	PackVersion int        `json:"packVersion,omitempty"`
	Risk        int        `json:"risk,omitempty"`
	Bot         string     `json:"bot,omitempty"`
	Signals     []string   `gorm:"serializer:json" json:"signals,omitempty"`
	RequestID   string     `json:"requestId,omitempty" gorm:"index"`
	Location    string     `json:"location,omitempty"`
	Mode        string     `json:"mode,omitempty"`
	Action      string     `json:"action,omitempty"`
	Confidence  string     `json:"confidence,omitempty"`
	Severity    string     `json:"severity,omitempty"`
	LatencyUS   int64      `json:"latencyUS"`
	Partial     bool       `json:"partial,omitempty"`
	Evidence    []Evidence `gorm:"serializer:json" json:"evidence,omitempty"`
	ID          string     `gorm:"primaryKey" json:"id"`
	Time        time.Time  `gorm:"index" json:"time"`
	Revision    uint       `json:"revision"`
	Site        string     `gorm:"index" json:"site"`
	Profile     string     `json:"profile"`
	IP          string     `gorm:"index" json:"ip"`
	Method      string     `json:"method"`
	Path        string     `json:"path"`
	Status      int        `json:"status"`
	Outcome     string     `gorm:"index:idx_pending_receipts,where:outcome = 'requested'" json:"outcome"`
	Reason      string     `json:"reason"`
	RuleIDs     string     `json:"ruleIds"`
	Custom      string     `json:"custom"`
	Rule        int        `json:"rule"`
	Param       string     `json:"param"`
	BanUntil    time.Time  `json:"banUntil"`
	Review      string     `json:"review"`
}

type minute struct {
	Site   string `gorm:"primaryKey"`
	At     int64  `gorm:"primaryKey;autoIncrement:false"`
	Checks int64
}

type Revision struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	CreatedAt time.Time `json:"createdAt"`
	Published bool      `json:"-"`
	Data      []byte    `json:"-"`
}

type schemaMeta struct {
	Key   string `gorm:"primaryKey"`
	Value string
}

const policyConfigVersion = "4"

// 启动时一次性把旧快照改写为当前配置模型；运行时只读取已经过当前校验的配置，不再做兼容兜底。
func migratePolicySnapshots(tx *gorm.DB) error {
	var meta schemaMeta
	err := tx.First(&meta, "key = ?", "policy_config").Error
	if err == nil && meta.Value == policyConfigVersion {
		return nil
	}
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	var revisions []Revision
	if err := tx.Order("id").Find(&revisions).Error; err != nil {
		return err
	}
	migrated, dropped := 0, 0
	for _, r := range revisions {
		var c Config
		if err := json.Unmarshal(r.Data, &c); err != nil {
			return fmt.Errorf("migrate policy revision %d: %w", r.ID, err)
		}
		changed, removed := normalizeLegacyPolicy(&c)
		dropped += removed
		if !changed {
			continue
		}
		data, err := json.Marshal(c)
		if err != nil {
			return err
		}
		if err := tx.Model(&Revision{}).Where("id = ?", r.ID).Update("data", data).Error; err != nil {
			return err
		}
		migrated++
	}
	if err := tx.Save(&schemaMeta{Key: "policy_config", Value: policyConfigVersion}).Error; err != nil {
		return err
	}
	if migrated > 0 {
		slog.Info("WAF 策略快照已迁移", "revisions", migrated, "droppedExceptions", dropped)
	}
	return nil
}

var previousBroadDefaultRules = []int{
	RuleDangerousMethod, wafdetect.RFI, wafdetect.SSRF, wafdetect.XXE, wafdetect.SSTI, wafdetect.LDAP, wafdetect.XPath,
}

func normalizeLegacyPolicy(c *Config) (bool, int) {
	changed := false
	defaults := defaultRuleModes()
	for name, p := range c.Profiles {
		if p.ParseMode == "" {
			p.ParseMode = "observe"
			changed = true
		}
		if p.Inspection == "" {
			p.Inspection = "off"
			changed = true
		}
		if p.BodyLimitMode == "" {
			p.BodyLimitMode = "off"
			changed = true
		}
		if p.TimeoutMode == "" {
			p.TimeoutMode = "off"
			changed = true
		}
		if p.FailOpen != (p.TimeoutMode != "block") {
			p.FailOpen = p.TimeoutMode != "block"
			changed = true
		}
		if p.RuleModes == nil {
			p.RuleModes = map[int]string{}
		}
		for id, mode := range defaults {
			if _, ok := p.RuleModes[id]; !ok {
				p.RuleModes[id] = mode
				changed = true
			}
		}
		for _, id := range previousBroadDefaultRules {
			if p.RuleModes[id] != "observe" {
				p.RuleModes[id] = "observe"
				changed = true
			}
		}
		c.Profiles[name] = p
	}
	kept := make([]Exception, 0, len(c.Exceptions))
	dropped := 0
	for _, x := range c.Exceptions {
		if !knownRule(x.Rule) || x.Arg == "" || !wafdetect.ValidFieldName(x.Arg) {
			dropped++
			continue
		}
		switch x.Location {
		case "":
			x.Location = "query"
			kept = append(kept, x)
			x.Location = "form"
			kept = append(kept, x)
		default:
			kept = append(kept, x)
		}
	}
	if dropped > 0 || len(kept) != len(c.Exceptions) {
		c.Exceptions = kept
		changed = true
	}
	return changed, dropped
}

func Open(data string) (*Store, error) {
	dir := filepath.Join(data, "waf")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "edge.db")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	_ = f.Close()
	// 面板和 worker 可能在第一次启动时同时迁移空库；读取表结构前先取得写事务。
	db, err := gorm.Open(sqlite.Open(path+"?_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		return nil, err
	}
	s := &Store{dir: dir, db: db}
	pool, err := db.DB()
	if err != nil {
		return nil, err
	}
	pool.SetMaxOpenConns(2)
	// SQLite 首次切换 WAL 时需要升级文件锁，两个进程同时升级可能直接返回 BUSY，
	// 不走 busy_timeout。只在启动时切换并有限重试，不在每个新连接上重复切换。
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(25 * time.Millisecond) {
		var mode string
		err = pool.QueryRow("PRAGMA journal_mode=WAL").Scan(&mode)
		if err == nil && mode == "wal" {
			break
		}
		var code interface{ Code() int }
		if !errors.As(err, &code) || code.Code()&255 != 5 || time.Now().After(deadline) {
			s.Close()
			if err == nil {
				err = errors.New("WAF SQLite WAL unavailable")
			}
			return nil, err
		}
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.AutoMigrate(&Event{}, &minute{}, &Revision{}, &packRelease{}, &schemaMeta{}); err != nil {
			return err
		}
		return migratePolicySnapshots(tx)
	}); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}
func (s *Store) Close() {
	if pool, err := s.db.DB(); err == nil {
		_ = pool.Close()
	}
}

type EventFilter struct {
	Site, IP, Path, Rule, Outcome, RequestID string
	Review                                   bool
	Days                                     int
}

func (s *Store) Events(site string, review bool, days int) ([]Event, error) {
	return s.SearchEvents(EventFilter{Site: site, Review: review, Days: days})
}
func (s *Store) eventQuery(filter EventFilter) (*gorm.DB, error) {
	site, review, days := filter.Site, filter.Review, filter.Days
	if days != 1 && days != 7 && days != 30 {
		return nil, ErrInvalid
	}
	q := s.db.Model(&Event{}).Where("time >= ?", time.Now().AddDate(0, 0, -days).Truncate(time.Minute))
	if site != "" {
		q = q.Where("site = ?", site)
	}
	if review {
		q = q.Where("review <> ''")
	}
	if filter.RequestID != "" {
		q = q.Where("request_id = ?", filter.RequestID)
	}
	if filter.IP != "" {
		q = q.Where("ip = ?", filter.IP)
	}
	if filter.Outcome != "" {
		q = q.Where("outcome = ?", filter.Outcome)
	}
	if filter.Path != "" {
		q = q.Where("instr(path, ?) > 0", filter.Path)
	}
	if filter.Rule != "" {
		q = q.Where(`(instr(',' || rule_ids || ',', ',' || ? || ',') > 0 OR custom = ? OR reason = ?
			OR (pack <> '' AND pack || '@' || pack_version || '/' || custom = ?))`, filter.Rule, filter.Rule, filter.Rule, filter.Rule)
	}
	return q, nil
}
func (s *Store) SearchEvents(filter EventFilter) ([]Event, error) {
	q, err := s.eventQuery(filter)
	if err != nil {
		return nil, err
	}
	var events []Event
	err = q.Order("time desc").Limit(300).Find(&events).Error
	return events, err
}
func (s *Store) CountEvents(filter EventFilter) (int64, error) {
	q, err := s.eventQuery(filter)
	if err != nil {
		return 0, err
	}
	var n int64
	err = q.Count(&n).Error
	return n, err
}
func (s *Store) Review(id, reason string) error {
	if id == "" || len(reason) > 512 {
		return ErrInvalid
	}
	res := s.db.Model(&Event{}).Where("id = ?", id).Update("review", reason)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return ErrInvalid
	}
	return nil
}

type Report struct {
	Checks      int64            `json:"checks"`
	Matches     int64            `json:"matches"`
	Blocked     int64            `json:"blocked"`
	Unconfirmed int64            `json:"unconfirmed"`
	Bans        int64            `json:"bans"`
	Reviews     int64            `json:"reviews"`
	ByReason    map[string]int64 `json:"byReason"`
}

func (s *Store) Report(site string, days int) (Report, error) {
	r := Report{ByReason: map[string]int64{}}
	if days != 1 && days != 7 && days != 30 {
		return r, ErrInvalid
	}
	from := time.Now().AddDate(0, 0, -days).Truncate(time.Minute)
	checks := s.db.Model(&minute{}).Where("at >= ?", from.Unix())
	events := s.db.Model(&Event{}).Where("time >= ?", from)
	if site != "" {
		checks = checks.Where("site = ?", site)
		events = events.Where("site = ?", site)
	}
	if err := checks.Select("COALESCE(SUM(checks),0)").Scan(&r.Checks).Error; err != nil {
		return r, err
	}
	var rows []struct {
		Reason, Outcome  string
		N, Bans, Reviews int64
	}
	err := events.Select("reason,outcome,count(*) AS n,sum(CASE WHEN ban_until > time AND reason <> 'temporary_ban' THEN 1 ELSE 0 END) AS bans,sum(CASE WHEN review <> '' THEN 1 ELSE 0 END) AS reviews").Group("reason,outcome").Scan(&rows).Error
	for _, v := range rows {
		r.Matches += v.N
		r.ByReason[v.Reason] += v.N
		r.Reviews += v.Reviews
		r.Bans += v.Bans
		if v.Outcome == "blocked" {
			r.Blocked += v.N
		}
		if v.Outcome == "requested" {
			r.Unconfirmed += v.N
		}
	}
	return r, err
}

// 指令发出≠已拦截。只有收到对应 Nginx log phase 的实际状态回执才算拦截。
type receipt struct {
	ID     string
	Status int
}
type stream struct {
	store       *Store
	queue       chan Event
	acks        chan receipt
	failures    atomic.Uint64
	writeFailed atomic.Bool  // 只表示当前写入故障；累计异常不能用于判断恢复。
	pending     atomic.Int64 // 已取出、等待事务提交或重试的记录数
}

func newStream(s *Store) *stream {
	return &stream{store: s, queue: make(chan Event, 4096), acks: make(chan receipt, 4096)}
}
func (b *stream) flush(events []Event, acks []receipt) error {
	counts := map[minute]int64{}
	var hits []Event
	for _, ev := range events {
		if ev.Phase != "response" {
			counts[minute{Site: ev.Site, At: ev.Time.Truncate(time.Minute).Unix()}]++
		}
		if ev.Outcome != "allow" {
			hits = append(hits, ev)
		}
	}
	return b.store.db.Transaction(func(tx *gorm.DB) error {
		for key, total := range counts {
			key.Checks = total
			if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "site"}, {Name: "at"}}, DoUpdates: clause.Assignments(map[string]any{"checks": gorm.Expr("checks + ?", total)})}).Create(&key).Error; err != nil {
				return err
			}
		}
		if len(hits) > 0 {
			if err := tx.CreateInBatches(hits, 40).Error; err != nil {
				return err
			}
		}
		for _, ack := range acks {
			res := tx.Model(&Event{}).Where("id = ? AND status = ? AND outcome = ?", ack.ID, ack.Status, "requested").Update("outcome", "blocked")
			if res.Error != nil {
				return res.Error
			}
		}
		return nil
	})
}
func (b *stream) run(done <-chan struct{}) {
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	var events []Event
	var acks []receipt
	for {
		stop := false
		select {
		case <-done:
			stop = true
		case <-tick.C:
		case ev := <-b.queue:
			events = append(events, ev)
			if len(events) < 256 {
				continue
			}
		}
		// 回执入队一定晚于对应的事件。先截取回执，再消费已经入队的事件。
		for n := len(b.acks); n > 0; n-- {
			acks = append(acks, <-b.acks)
		}
		for n := len(b.queue); n > 0; n-- {
			events = append(events, <-b.queue)
		}
		if count := len(events) + len(acks); count > 0 {
			b.pending.Store(int64(count))
			for {
				err := b.flush(events, acks)
				b.writeFailed.Store(err != nil)
				if err == nil {
					b.pending.Store(0)
					break
				}
				b.failures.Add(1)
				select {
				case <-done:
					return
				case <-time.After(time.Second):
				}
			}
			events = nil
			acks = nil
		}
		if stop {
			return
		}
	}
}
