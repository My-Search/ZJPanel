package edgewaf

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"
)

// 规则包是数据，不包含脚本、外部 URL 或文件路径。启停是部署状态，不改变发布内容。
type RulePack struct {
	Name     string `json:"name"`
	Version  int    `json:"version"`
	Disabled bool   `json:"disabled,omitempty"`
	Rules    []Rule `json:"rules"`
}

type packRelease struct {
	Name    string `gorm:"primaryKey"`
	Version int    `gorm:"primaryKey;autoIncrement:false"`
	Data    []byte
}

type ruleEntry struct {
	Rule
	pack    string
	version int
}

func ruleLabel(pack string, version int, name string) string {
	if pack == "" {
		return name
	}
	return fmt.Sprintf("%s@%d/%s", pack, version, name)
}

func (r ruleEntry) label() string {
	return ruleLabel(r.pack, r.version, r.Name)
}

func (e Event) CustomLabel() string {
	return ruleLabel(e.Pack, e.PackVersion, e.Custom)
}

func (c Config) ruleEntries(includeDisabled bool) []ruleEntry {
	var out []ruleEntry
	add := func(rules []Rule, pack string, version int) {
		for _, r := range rules {
			if includeDisabled || !r.Disabled {
				out = append(out, ruleEntry{r, pack, version})
			}
		}
	}
	add(c.Rules, "", 0)
	for _, pack := range c.Packs {
		if includeDisabled || !pack.Disabled {
			add(pack.Rules, pack.Name, pack.Version)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Priority < out[j].Priority })
	return out
}

func (c Config) validPacks() bool {
	if len(c.Packs) > 32 {
		return false
	}
	seen := map[string]bool{}
	n := len(c.Rules)
	for _, p := range c.Packs {
		n += len(p.Rules)
		if !nameOK.MatchString(p.Name) || seen[p.Name] || p.Version < 1 || p.Version > 2147483647 || len(p.Rules) == 0 || n > 256 {
			return false
		}
		seen[p.Name] = true
		names := map[string]bool{}
		for _, r := range p.Rules {
			if names[r.Name] || strings.TrimSpace(r.Name) == "" {
				return false
			}
			names[r.Name] = true
		}
	}
	return true
}

func (c Config) validProtection(p Profile) bool {
	if !slices.Contains([]string{"off", "observe", "block"}, p.ParseMode) || p.Inspection != "off" && p.Inspection != "observe" && p.Inspection != "block" || p.RiskThreshold < 0 || p.RiskThreshold == 1 || p.RiskThreshold > 64 {
		return false
	}
	if p.BotMinSignals < 0 || p.BotMinSignals > 6 || p.BotWindow < 0 || p.BotWindow > 300 || p.BotVelocity < 0 || p.BotVelocity > 100000 || p.BotProbes < 0 || p.BotProbes > 256 || p.BotSessions < 0 || p.BotSessions > 256 ||
		p.BotMinSignals > 0 && p.BotAction == "" || p.BotWindow > 0 && p.BotWindow < 5 {
		return false
	}
	if p.RiskThreshold > 0 && p.RiskAction == "" {
		return false
	}
	for _, a := range []string{p.RiskAction, p.BotAction} {
		if !slices.Contains([]string{"", "log", "deny", "challenge", "captcha"}, a) {
			return false
		}
	}
	for _, group := range []string{p.IdentityPeers, p.TrustedCrawlers, p.Reputation} {
		if group != "" && len(c.Groups[group]) == 0 {
			return false
		}
	}
	if p.SessionCookie != "" && !nameOK.MatchString(p.SessionCookie) || p.UserRate < 0 || p.UserRate > 100000 || p.UserRate > 0 && (p.IdentityPeers == "" || p.UserHeader == "") {
		return false
	}
	if p.UserHeader != "" {
		h := http.CanonicalHeaderKey(p.UserHeader)
		if !nameOK.MatchString(h) || !strings.HasPrefix(h, "X-") || strings.Contains(h, "_") || strings.HasPrefix(h, "X-Forwarded-") || h == "X-Real-Ip" {
			return false
		}
	}
	if p.ResponseKB < 0 || p.ResponseKB > 64 || len(p.ResponseMIME) > 16 {
		return false
	}
	for _, m := range p.ResponseMIME {
		if len(m) > 96 || !mimeOK.MatchString(m) {
			return false
		}
	}
	return true
}

// 检查在预热前执行一次，并在提交策略的同一事务内保存，失败的候选不占用版本号。
func checkPacks(db *gorm.DB, packs []RulePack, commit bool) error {
	for _, p := range packs {
		data, err := json.Marshal(p.Rules)
		if err != nil {
			return err
		}
		var saved packRelease
		err = db.Where("name = ? AND version = ?", p.Name, p.Version).First(&saved).Error
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			if commit {
				if err := db.Create(&packRelease{p.Name, p.Version, data}).Error; err != nil {
					return err
				}
			}
		case err != nil:
			return err
		case !bytes.Equal(saved.Data, data):
			return ErrPackVersion
		}
	}
	return nil
}

var ErrPackVersion = errors.New("rule pack version already published with different content")

func (s *Store) PackVersions(name string) ([]int, error) {
	if !nameOK.MatchString(name) {
		return nil, ErrInvalid
	}
	out := []int{}
	err := s.db.Model(&packRelease{}).Where("name = ?", name).Order("version desc").Pluck("version", &out).Error
	return out, err
}
func (s *Store) Pack(name string, version int) (RulePack, error) {
	var row packRelease
	if !nameOK.MatchString(name) || version < 1 {
		return RulePack{}, ErrInvalid
	}
	if err := s.db.Where("name = ? AND version = ?", name, version).First(&row).Error; err != nil {
		return RulePack{}, ErrInvalid
	}
	out := RulePack{Name: name, Version: version}
	err := json.Unmarshal(row.Data, &out.Rules)
	return out, err
}

type PackInfo struct {
	Name     string `json:"name"`
	Versions []int  `json:"versions"`
	Latest   int    `json:"latest"`
}

// 规则集库独立于策略草稿：导入和新增版本立即落库且不可修改，策略发布只引用版本号。
func (s *Store) PackList() ([]PackInfo, error) {
	type row struct {
		Name    string
		Version int
	}
	var rows []row
	if err := s.db.Model(&packRelease{}).Select("name, version").Order("name, version desc").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := []PackInfo{}
	for _, r := range rows {
		if len(out) == 0 || out[len(out)-1].Name != r.Name {
			out = append(out, PackInfo{Name: r.Name, Latest: r.Version})
		}
		item := &out[len(out)-1]
		item.Versions = append(item.Versions, r.Version)
	}
	return out, nil
}

// 验证完整规则语法与限额；IP 组只在策略发布时绑定，因此库校验用占位组检查字段格式。
func validateLibraryPack(p RulePack) error {
	if !nameOK.MatchString(p.Name) || p.Version < 1 || p.Version > 2147483647 || len(p.Rules) == 0 || len(p.Rules) > 256 {
		return ErrInvalid
	}
	c := Defaults()
	c.Groups = map[string][]string{}
	for _, r := range p.Rules {
		if r.IPGroup != "" {
			c.Groups[r.IPGroup] = []string{"192.0.2.1"}
		}
	}
	c.Packs = []RulePack{p}
	return c.validate()
}

// ImportPack 导入指定版本；同版本同内容幂等，内容不同拒绝覆盖。
func (s *Store) ImportPack(p RulePack) (RulePack, error) {
	p.Disabled = false
	if err := validateLibraryPack(p); err != nil {
		return RulePack{}, err
	}
	data, err := json.Marshal(p.Rules)
	if err != nil {
		return RulePack{}, err
	}
	err = s.db.Transaction(func(tx *gorm.DB) error {
		var saved packRelease
		err := tx.Where("name = ? AND version = ?", p.Name, p.Version).First(&saved).Error
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			return tx.Create(&packRelease{Name: p.Name, Version: p.Version, Data: data}).Error
		case err != nil:
			return err
		case !bytes.Equal(saved.Data, data):
			return ErrPackVersion
		default:
			return nil
		}
	})
	if err != nil {
		return RulePack{}, err
	}
	return p, nil
}

// NewPackVersion 保存规则集的下一个不可变版本，供界面更新与回滚使用。
func (s *Store) NewPackVersion(name string, rules []Rule) (RulePack, error) {
	if !nameOK.MatchString(name) {
		return RulePack{}, ErrInvalid
	}
	data, err := json.Marshal(rules)
	if err != nil {
		return RulePack{}, err
	}
	for range 3 {
		var next int
		if err = s.db.Model(&packRelease{}).Where("name = ?", name).Select("COALESCE(MAX(version), 0)").Scan(&next).Error; err != nil {
			return RulePack{}, err
		}
		p := RulePack{Name: name, Version: next + 1, Rules: rules}
		if err = validateLibraryPack(p); err != nil {
			return RulePack{}, err
		}
		err = s.db.Create(&packRelease{Name: p.Name, Version: p.Version, Data: data}).Error
		if err == nil {
			return p, nil
		}
		// 并发分配同一版本号时主键冲突，重新取号；其他错误直接返回。
		if !strings.Contains(strings.ToLower(err.Error()), "unique") && !strings.Contains(strings.ToLower(err.Error()), "constraint") {
			return RulePack{}, err
		}
	}
	return RulePack{}, ErrStale
}

type Conflict struct {
	First        string `json:"first"`
	Second       string `json:"second"`
	SamePriority bool   `json:"samePriority"`
}

// 只报告可证明的遮蔽关系，不猜测两个正则的包含关系。告警不更改历史策略的优先级语义。
func covers(a, b Rule) bool {
	if a.Site != "" && a.Site != b.Site || a.Method != "" && a.Method != b.Method || !strings.HasPrefix(b.Prefix, a.Prefix) || a.Country != "" && a.Country != b.Country || a.ASN != 0 && a.ASN != b.ASN || a.Agent != "" && a.Agent != b.Agent || a.Client != "" && a.Client != b.Client || a.IPGroup != "" && a.IPGroup != b.IPGroup || len(a.Hours) > 0 && !slices.Equal(a.Hours, b.Hours) {
		return false
	}
	for _, cond := range a.Conditions {
		if !slices.Contains(b.Conditions, cond) {
			return false
		}
	}
	return true
}
func (s *Store) Analyze(c Config) ([]Conflict, error) {
	if err := c.validate(); err != nil {
		return nil, err
	}
	if err := checkPacks(s.db, c.Packs, false); err != nil {
		return nil, err
	}
	entries := c.ruleEntries(false)
	out := []Conflict{}
	now := time.Now().Unix()
	for j, b := range entries {
		if b.Expires != 0 && b.Expires <= now {
			continue
		}
		for _, a := range entries[:j] {
			if a.Action == "log" || a.Expires != 0 && a.Expires <= now || !covers(a.Rule, b.Rule) {
				continue
			}
			out = append(out, Conflict{a.label(), b.label(), a.Priority == b.Priority})
			break
		}
	}
	return out, nil
}
