package wafdetect

import "regexp"

// Evidence 是两条检测链路可持久化的最小证据。Value 只存在于本次检测的 Match 中。
type Evidence struct {
	Rule     int    `json:"rule"`
	Location string `json:"location"`
	Param    string `json:"param,omitempty"`
	Weak        bool   `json:"weak,omitempty"`
	RequestOnly bool   `json:"requestOnly,omitempty"`
	Observe     bool   `json:"observe,omitempty"`
}

// 同类命中按证据强度取舍；规则本身的处置开关不能改变证据强度。
type Strength uint8

const (
	noMatch Strength = iota
	Weak
	RequestOnly
	Strong
)

func (m Match) Strength() Strength {
	if m.Weak {
		return Weak
	}
	if m.RequestOnly {
		return RequestOnly
	}
	return Strong
}

var fieldName = regexp.MustCompile(`^[a-zA-Z0-9_$.:/\[\]-]{0,80}$`)

func ValidFieldName(name string) bool { return fieldName.MatchString(name) }

// 处置可以降级，不能让策略或高严重程度把弱信号提升为拦截证据。
func (m Match) Evidence(observe bool) Evidence {
	e := Evidence{Rule: m.Rule, Location: m.Location, Weak: m.Weak, RequestOnly: m.RequestOnly, Observe: m.Weak || observe}
	if ValidFieldName(m.Param) {
		e.Param = m.Param
	}
	return e
}

func (e Evidence) Strength() Strength {
	return Match{Weak: e.Weak, RequestOnly: e.RequestOnly}.Strength()
}

func (e Evidence) Confidence() string {
	if e.Rule == 0 {
		return "policy"
	}
	switch e.Strength() {
	case Weak:
		return "low"
	case RequestOnly:
		return "medium"
	default:
		return "high"
	}
}
