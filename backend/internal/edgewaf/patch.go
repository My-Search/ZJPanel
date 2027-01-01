package edgewaf

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

var regexpNonAlnum = regexp.MustCompile(`[^a-z0-9]+`)

func firstRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

type ProfileTarget struct {
	Site    string
	Profile string
}

func CloneConfig(c Config) Config {
	b, _ := json.Marshal(c)
	var out Config
	_ = json.Unmarshal(b, &out)
	return out
}

func cloneProfile(p Profile) Profile {
	b, _ := json.Marshal(p)
	var out Profile
	_ = json.Unmarshal(b, &out)
	return out
}

func (c Config) Validate() error { return c.validate() }

func (c Config) ResolveRequest(site, path, method string) (string, string) {
	method = strings.ToUpper(strings.TrimSpace(method))
	return c.resolve(NormalizeSite(site), path, method)
}

func ValidSiteDomain(s string) bool {
	return siteOK.MatchString(s) && s == strings.ToLower(s) && s != "default" && s != "hostnames" && s != "include" && s != "volatile"
}

func NormalizeSite(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

func ProfileReferenced(c Config, profile, exceptSite string) bool {
	if profile == "" {
		return false
	}
	if profile == c.Default {
		return true
	}
	for site, name := range c.Sites {
		if site != exceptSite && name == profile {
			return true
		}
	}
	for _, r := range c.Routes {
		if r.Profile == profile {
			return true
		}
	}
	return false
}

func EffectiveSiteProfile(c Config, site string) (string, Profile) {
	name := c.Sites[NormalizeSite(site)]
	if name == "" {
		name = c.Default
	}
	p, ok := c.Profiles[name]
	if !ok {
		name = c.Default
		p = c.Profiles[name]
	}
	return name, p
}

func EnsureSiteCustomProfile(c *Config, site string) (string, error) {
	site = NormalizeSite(site)
	if !ValidSiteDomain(site) {
		return "", fmt.Errorf("无效网站域名: %s", site)
	}
	if c.Profiles == nil {
		c.Profiles = map[string]Profile{}
	}
	if c.Sites == nil {
		c.Sites = map[string]string{}
	}
	current := c.Sites[site]
	if current != "" && current != c.Default && !ProfileReferenced(*c, current, site) {
		return current, nil
	}
	if current == "" {
		current = c.Default
	}
	source, ok := c.Profiles[current]
	if !ok {
		return "", fmt.Errorf("网站引用的策略 %s 不存在", current)
	}
	stem := regexpNonAlnum.ReplaceAllString(strings.ToLower(site), "_")
	stem = strings.Trim(stem, "_")
	runes := []rune(stem)
	if len(runes) > 32 {
		runes = runes[:32]
	}
	stem = string(runes)
	if stem == "" {
		stem = "site"
	}
	prefixName := "site_" + stem
	if len(prefixName) > 44 {
		prefixName = prefixName[:44]
	}
	name := prefixName
	for n := 2; ; n++ {
		if _, exists := c.Profiles[name]; !exists {
			break
		}
		candidate := fmt.Sprintf("site_%s_%d", firstRunes(stem, 38), n)
		name = candidate
		if len(name) > 48 {
			name = name[:48]
		}
	}
	c.Profiles[name] = cloneProfile(source)
	c.Sites[site] = name
	return name, nil
}

func SetSiteInherit(c *Config, site string) error {
	site = NormalizeSite(site)
	if !ValidSiteDomain(site) {
		return fmt.Errorf("无效网站域名: %s", site)
	}
	current := c.Sites[site]
	delete(c.Sites, site)
	if strings.HasPrefix(current, "site_") && !ProfileReferenced(*c, current, "") {
		delete(c.Profiles, current)
	}
	return nil
}

func resolveTarget(c *Config, target ProfileTarget, autoCustom bool) (string, error) {
	if target.Site != "" {
		site := NormalizeSite(target.Site)
		if !ValidSiteDomain(site) {
			return "", fmt.Errorf("无效网站域名: %s", site)
		}
		if autoCustom {
			return EnsureSiteCustomProfile(c, site)
		}
		cur := c.Sites[site]
		if cur == "" || cur == c.Default {
			return "", fmt.Errorf("网站 %s 当前跟随全局，尚未单独配置", site)
		}
		return cur, nil
	}
	if target.Profile != "" {
		if _, ok := c.Profiles[target.Profile]; !ok {
			return "", fmt.Errorf("策略模板 %s 不存在", target.Profile)
		}
		return target.Profile, nil
	}
	return c.Default, nil
}

var profilePatchFields = map[string]bool{
	"mode": true, "parseMode": true, "inspection": true, "bodyLimitMode": true, "timeoutMode": true,
	"bodyKB": true, "files": true, "fileKB": true, "extensions": true, "mimeTypes": true,
	"rate": true, "burst": true, "onLimit": true, "adaptive": true, "banSeconds": true,
	"scopeRate": true, "maxPerIP": true, "maxConcurrent": true, "budgetMS": true,
	"riskThreshold": true, "riskAction": true, "botAction": true, "trustedCrawlers": true,
	"reputation": true, "sessionCookie": true, "botMinSignals": true, "botWindow": true,
	"botVelocity": true, "botProbes": true, "botSessions": true, "userRate": true,
	"userHeader": true, "identityPeers": true, "responseHeaders": true, "responseKB": true,
	"responseMIME": true, "ruleModes": true,
}

func PatchProfile(c *Config, target ProfileTarget, patch map[string]any) (string, error) {
	if len(patch) == 0 {
		return "", fmt.Errorf("patch 不能为空")
	}
	for key := range patch {
		if !profilePatchFields[key] {
			return "", fmt.Errorf("不支持的策略字段: %s", key)
		}
	}
	name, err := resolveTarget(c, target, true)
	if err != nil {
		return "", err
	}
	base, ok := c.Profiles[name]
	if !ok {
		return "", fmt.Errorf("策略 %s 不存在", name)
	}
	raw, err := json.Marshal(base)
	if err != nil {
		return "", err
	}
	merged := map[string]any{}
	_ = json.Unmarshal(raw, &merged)
	for k, v := range patch {
		if k == "ruleModes" {
			sub, ok := v.(map[string]any)
			if !ok {
				return "", fmt.Errorf("ruleModes 必须是对象（如 {\"910200\":\"block\"}）")
			}
			cur, _ := merged["ruleModes"].(map[string]any)
			if cur == nil {
				cur = map[string]any{}
			}
			for id, mode := range sub {
				cur[id] = mode
			}
			merged["ruleModes"] = cur
			continue
		}
		merged[k] = v
	}
	outBytes, err := json.Marshal(merged)
	if err != nil {
		return "", err
	}
	var p Profile
	if err := json.Unmarshal(outBytes, &p); err != nil {
		return "", fmt.Errorf("策略字段类型不正确: %w", err)
	}
	p.FailOpen = p.TimeoutMode != "block"
	if p.RiskThreshold > 0 && p.RiskAction == "" {
		p.RiskAction = "log"
	}
	if p.BotMinSignals > 0 && p.BotAction == "" {
		p.BotAction = "log"
	}
	c.Profiles[name] = p
	return name, nil
}

func SetRuleModes(c *Config, target ProfileTarget, modes map[int]string) (string, error) {
	if len(modes) == 0 {
		return "", fmt.Errorf("modes 不能为空")
	}
	for id, mode := range modes {
		if !knownRule(id) {
			return "", fmt.Errorf("未知内置规则编号: %d", id)
		}
		if mode != "block" && mode != "observe" && mode != "off" {
			return "", fmt.Errorf("规则 %d 的动作必须是 block、observe 或 off", id)
		}
	}
	name, err := resolveTarget(c, target, true)
	if err != nil {
		return "", err
	}
	p := c.Profiles[name]
	rules := make(map[int]string, len(p.RuleModes)+len(modes))
	for k, v := range p.RuleModes {
		rules[k] = v
	}
	for k, v := range modes {
		rules[k] = v
	}
	p.RuleModes = rules
	c.Profiles[name] = p
	return name, nil
}

func CreateProfile(c *Config, name, from string, setDefault bool) error {
	if !nameOK.MatchString(name) {
		return fmt.Errorf("策略名必须匹配 ^[a-zA-Z0-9_-]{1,48}$")
	}
	if _, exists := c.Profiles[name]; exists {
		return fmt.Errorf("策略 %s 已存在", name)
	}
	if from == "" {
		from = c.Default
	}
	source, ok := c.Profiles[from]
	if !ok {
		return fmt.Errorf("源策略 %s 不存在", from)
	}
	c.Profiles[name] = cloneProfile(source)
	if setDefault {
		c.Default = name
	}
	return nil
}

func DeleteProfile(c *Config, name string) error {
	if name == "" || name == c.Default {
		return fmt.Errorf("不能删除全局默认策略 %s", name)
	}
	if _, ok := c.Profiles[name]; !ok {
		return fmt.Errorf("策略 %s 不存在", name)
	}
	usedBy := []string{}
	for site, ref := range c.Sites {
		if ref == name {
			usedBy = append(usedBy, "网站 "+site)
		}
	}
	for _, r := range c.Routes {
		if r.Profile == name {
			usedBy = append(usedBy, "路径 "+r.Site+r.Prefix)
		}
	}
	if len(usedBy) > 0 {
		return fmt.Errorf("策略 %s 仍被引用（%s），请先解除引用", name, strings.Join(usedBy, "、"))
	}
	delete(c.Profiles, name)
	return nil
}

func SetDefaultProfile(c *Config, name string) error {
	if _, ok := c.Profiles[name]; !ok {
		return fmt.Errorf("策略 %s 不存在", name)
	}
	c.Default = name
	return nil
}

func sameExceptionTuple(a, b Exception) bool {
	return a.Site == b.Site && a.Method == b.Method && a.Path == b.Path && a.Rule == b.Rule && a.Arg == b.Arg && a.Location == b.Location
}

func UpsertException(c *Config, ex Exception) error {
	ex.Site = NormalizeSite(ex.Site)
	ex.Method = strings.ToUpper(strings.TrimSpace(ex.Method))
	kept := make([]Exception, 0, len(c.Exceptions)+1)
	for _, cur := range c.Exceptions {
		if !sameExceptionTuple(cur, ex) {
			kept = append(kept, cur)
		}
	}
	c.Exceptions = append(kept, ex)
	return nil
}

func DeleteExceptions(c *Config, filter Exception) []Exception {
	removed := []Exception{}
	kept := make([]Exception, 0, len(c.Exceptions))
	site := NormalizeSite(filter.Site)
	method := strings.ToUpper(strings.TrimSpace(filter.Method))
	for _, cur := range c.Exceptions {
		match := (site == "" || cur.Site == site) &&
			(method == "" || cur.Method == method) &&
			(filter.Path == "" || cur.Path == filter.Path) &&
			(filter.Rule == 0 || cur.Rule == filter.Rule) &&
			(filter.Arg == "" || cur.Arg == filter.Arg) &&
			(filter.Location == "" || cur.Location == filter.Location)
		if match {
			removed = append(removed, cur)
		} else {
			kept = append(kept, cur)
		}
	}
	c.Exceptions = kept
	return removed
}

func UpsertAccessRule(c *Config, r Rule, index int) (int, error) {
	r.Site = NormalizeSite(r.Site)
	r.Method = strings.ToUpper(strings.TrimSpace(r.Method))
	r.Country = strings.ToUpper(strings.TrimSpace(r.Country))
	r.Action = strings.ToLower(strings.TrimSpace(r.Action))
	if r.Action == "" {
		r.Action = "log"
	}
	if r.Priority == 0 {
		r.Priority = 100
	}
	r.Conditions = append([]Condition(nil), r.Conditions...)
	r.Hours = append([]int(nil), r.Hours...)
	if index < 0 {
		index = -1
		if r.Name != "" {
			for i, cur := range c.Rules {
				if cur.Name == r.Name {
					index = i
					break
				}
			}
		}
		if index < 0 {
			c.Rules = append(c.Rules, r)
			return len(c.Rules) - 1, nil
		}
	}
	if index >= len(c.Rules) {
		return 0, fmt.Errorf("规则索引 %d 超出范围（当前共 %d 条规则）", index, len(c.Rules))
	}
	c.Rules[index] = r
	return index, nil
}

func DeleteAccessRules(c *Config, index int, name string) ([]Rule, error) {
	if index < 0 && name == "" {
		return nil, fmt.Errorf("index 和 name 至少提供一个")
	}
	if index >= len(c.Rules) {
		return nil, fmt.Errorf("规则索引 %d 超出范围（当前共 %d 条规则）", index, len(c.Rules))
	}
	removed := []Rule{}
	kept := make([]Rule, 0, len(c.Rules))
	for i, cur := range c.Rules {
		if (index >= 0 && i == index) || (index < 0 && cur.Name == name) {
			removed = append(removed, cur)
		} else {
			kept = append(kept, cur)
		}
	}
	c.Rules = kept
	return removed, nil
}

func SetIPGroup(c *Config, name string, ips []string, remove bool) error {
	if !nameOK.MatchString(name) {
		return fmt.Errorf("IP 组名必须匹配 ^[a-zA-Z0-9_-]{1,48}$")
	}
	if c.Groups == nil {
		c.Groups = map[string][]string{}
	}
	if remove {
		delete(c.Groups, name)
		return nil
	}
	seen := map[string]bool{}
	clean := []string{}
	for _, raw := range ips {
		ip := strings.TrimSpace(raw)
		if ip == "" || seen[ip] {
			continue
		}
		seen[ip] = true
		clean = append(clean, ip)
	}
	if len(clean) == 0 {
		return fmt.Errorf("IP 组不能为空；如需删除请使用 remove=true")
	}
	c.Groups[name] = clean
	return nil
}

func UpsertRoute(c *Config, r Route) error {
	r.Site = NormalizeSite(r.Site)
	r.Method = strings.ToUpper(strings.TrimSpace(r.Method))
	kept := make([]Route, 0, len(c.Routes)+1)
	for _, cur := range c.Routes {
		if !(cur.Site == r.Site && cur.Method == r.Method && cur.Prefix == r.Prefix) {
			kept = append(kept, cur)
		}
	}
	c.Routes = append(kept, r)
	return nil
}

func DeleteRoute(c *Config, site, prefix, method string) int {
	site = NormalizeSite(site)
	method = strings.ToUpper(strings.TrimSpace(method))
	kept := make([]Route, 0, len(c.Routes))
	removed := 0
	for _, cur := range c.Routes {
		if cur.Site == site && cur.Prefix == prefix && cur.Method == method {
			removed++
		} else {
			kept = append(kept, cur)
		}
	}
	c.Routes = kept
	return removed
}

func BindPack(c *Config, saved RulePack) error {
	entry := RulePack{Name: saved.Name, Version: saved.Version, Disabled: saved.Disabled, Rules: append([]Rule(nil), saved.Rules...)}
	for i, cur := range c.Packs {
		if cur.Name == saved.Name {
			entry.Disabled = cur.Disabled
			c.Packs[i] = entry
			return nil
		}
	}
	c.Packs = append(c.Packs, entry)
	return nil
}

func UnbindPack(c *Config, name string) (bool, error) {
	kept := make([]RulePack, 0, len(c.Packs))
	removed := false
	for _, cur := range c.Packs {
		if cur.Name == name {
			removed = true
		} else {
			kept = append(kept, cur)
		}
	}
	c.Packs = kept
	return removed, nil
}

func DefaultRuleModeFor(id int) string { return defaultRuleModes()[id] }

func RuleKnown(id int) bool { return knownRule(id) }
