package httpapi

import (
	"zjpanel/backend/internal/agent"
	"zjpanel/backend/internal/i18n"
)

// localizeHostEvents 按请求语言渲染主机事件：Kind 用稳定 code 查展示名，
// DetailCode/Params 有则渲染，否则保留写入时的兜底原文（旧 Agent / 用户输出）。
func localizeHostEvents(events []agent.Event, loc i18n.Locale) []agent.Event {
	out := make([]agent.Event, len(events))
	copy(out, events)
	for i := range out {
		e := &out[i]
		if e.Kind != "" {
			e.Kind = i18n.TOr(loc, "agent.event.kind."+e.Kind, e.KindParams, e.Kind)
		}
		if e.DetailCode != "" {
			e.Detail = i18n.TOr(loc, e.DetailCode, e.DetailParams, e.Detail)
		}
	}
	return out
}
