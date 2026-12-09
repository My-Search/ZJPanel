// Package i18n 提供面板的用户可见文案国际化：locale 协商、消息目录、结构化错误。
//
// 语言策略：跟随浏览器。中文（zh*）→ 简体中文，其余（含英文与未支持语言）→ 英文。
// 前端由 navigator.languages 协商，后端由 X-ZJPanel-Locale / Accept-Language 协商；
// 两边规则一致，新增语言只需在 supported 里加一项并补 catalog/<code> 目录。
package i18n

import (
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
)

// Locale 是 BCP-47 语言的受支持子集。
type Locale string

const (
	ZH Locale = "zh-CN"
	EN Locale = "en-US"
	// Fallback 非中文浏览器/无语言信息时的兜底语言。
	Fallback = EN
)

var supported = []Locale{ZH, EN}

// lastSeen 记录最近一次浏览器协商结果：后台任务（通知、备份/证书日志、邮件）
// 没有请求上下文，用这份快照决定生成语言；进程重启后未收到请求前回落英文。
var lastSeen atomic.Value

func init() { lastSeen.Store(string(Fallback)) }

// Supported 返回受支持的语言列表（测试/调试用）。
func Supported() []Locale { return append([]Locale(nil), supported...) }

// Normalize 把 zh / zh-TW / en-GB 等浏览器标签归一到受支持 locale；未命中返回空。
func Normalize(tag string) Locale {
	tag = strings.ToLower(strings.TrimSpace(tag))
	if tag == "" {
		return ""
	}
	switch {
	case tag == "zh" || strings.HasPrefix(tag, "zh-"):
		return ZH
	case tag == "en" || strings.HasPrefix(tag, "en-"):
		return EN
	}
	return ""
}

type langQ struct {
	tag string
	q   float64
	idx int
}

// Negotiate 协商语言：显式头（前端 X-ZJPanel-Locale / WS query locale）优先，
// 否则按 Accept-Language 的 q 值顺序匹配；都不命中回落英文。
func Negotiate(explicit, acceptLanguage string) Locale {
	if loc := Normalize(explicit); loc != "" {
		return loc
	}
	parts := strings.Split(acceptLanguage, ",")
	cands := make([]langQ, 0, len(parts))
	for i, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		q := 1.0
		if semi := strings.IndexByte(p, ';'); semi >= 0 {
			params := p[semi+1:]
			p = strings.TrimSpace(p[:semi])
			for _, kv := range strings.Split(params, ";") {
				kv = strings.TrimSpace(kv)
				if strings.HasPrefix(kv, "q=") {
					if v, err := strconv.ParseFloat(strings.TrimPrefix(kv, "q="), 64); err == nil {
						q = v
					}
				}
			}
		}
		cands = append(cands, langQ{tag: p, q: q, idx: i})
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].q == cands[j].q {
			return cands[i].idx < cands[j].idx
		}
		return cands[i].q > cands[j].q
	})
	for _, c := range cands {
		if loc := Normalize(c.tag); loc != "" {
			return loc
		}
	}
	return Fallback
}

// SetLastSeen 记录最近一次浏览器语言（由 HTTP 中间件调用）。
func SetLastSeen(loc Locale) {
	if _, ok := catalog[loc]; ok {
		lastSeen.Store(string(loc))
	}
}

// LastSeen 取后台任务使用的语言快照。
func LastSeen() Locale {
	v, _ := lastSeen.Load().(string)
	if v == "" {
		return Fallback
	}
	return Locale(v)
}
