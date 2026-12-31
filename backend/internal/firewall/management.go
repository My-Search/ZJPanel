package firewall

import (
	"fmt"
	"strings"
)

// Access 仅约束公网新连接。Mode 为空表示默认自动放行（内网可达、公网按普通规则），
// explicit 的 sources / internal 只能进一步收紧，不能被普通白名单扩大。
type Access struct {
	Mode    string `json:"mode"`
	Sources string `json:"sources"`
}

const (
	AccessAuto     = ""
	AccessSources  = "sources"
	AccessInternal = "internal"
)

type Settings struct {
	SSH           Access `json:"ssh"`
	Panel         Access `json:"panel"`
	ManualConfirm bool   `json:"manualConfirm"`
	CheckSiteID   uint   `json:"checkSiteId"`
}

func (s Settings) Custom() bool { return s.SSH.Mode != AccessAuto || s.Panel.Mode != AccessAuto }

func (s Settings) Normalize() (Settings, error) {
	for _, a := range []*Access{&s.SSH, &s.Panel} {
		switch a.Mode {
		case AccessAuto, AccessInternal:
			a.Sources = ""
		case AccessSources:
			list, err := SplitSources(a.Sources)
			if err != nil || len(list) == 0 {
				return Settings{}, fmt.Errorf("invalid management sources")
			}
			for _, source := range list {
				if strings.HasSuffix(source, "/0") {
					return Settings{}, fmt.Errorf("unrestricted management source")
				}
			}
			a.Sources = strings.Join(list, ", ")
		default:
			return Settings{}, fmt.Errorf("invalid management mode")
		}
	}
	return s, nil
}

func managementPorts(opt Options, settings Settings) ([]int, error) {
	var ports []int
	for _, p := range ProtectedTCPPorts(0, false, opt.SSHPorts) {
		if opt.IncludePanelPort && p == opt.PanelPort && settings.SSH != settings.Panel {
			return nil, fmt.Errorf("conflicting management policies on TCP %d", p)
		}
		if settings.SSH.Mode == AccessAuto {
			ports = append(ports, p)
		}
	}
	if opt.IncludePanelPort && settings.Panel.Mode == AccessAuto {
		ports = append(ports, opt.PanelPort)
	}
	return uniqueInts(ports), nil
}

// 在内网基线之后、普通白名单之前结束管理端口的判定，FORWARD 仍匹配发布端口。
func writeManagement(b *strings.Builder, opt Options, settings Settings, forward bool) {
	write := func(port int, a Access) {
		if a.Mode == AccessAuto {
			return
		}
		spec := FormatPortSpec(port, port)
		if a.Mode == AccessSources {
			writeSourceRules(b, "\t\t", []Rule{{Proto: ProtoTCP, PortSpec: spec, SourceCIDR: a.Sources}}, forward)
		}
		fmt.Fprintf(b, "\t\t%s drop\n", portMatch(ProtoTCP, spec, forward))
	}
	for _, p := range ProtectedTCPPorts(0, false, opt.SSHPorts) {
		if !opt.IncludePanelPort || p != opt.PanelPort {
			write(p, settings.SSH)
		}
	}
	if opt.IncludePanelPort {
		write(opt.PanelPort, settings.Panel)
	}
}

func portMatch(proto, port string, forward bool) string {
	if forward {
		return dnatMatch(proto, port)
	}
	if port == "" {
		return "meta l4proto " + proto
	}
	return proto + " dport " + port
}

// 只计数，不改变判决。计数按已启用快照的顺序关联（数据库行 ID 在每次保存时重建）。
// 重叠白名单分别计数，不把数字误当连接数。放在有状态回包、内网与独立转发之后。
func writeRuleCounters(b *strings.Builder, rules []Rule, forward bool) {
	for i, r := range rules {
		matches := sourceRuleLines(r, forward)
		if r.SourceCIDR == "" {
			for _, proto := range []string{ProtoTCP, ProtoUDP} {
				if r.Proto == proto || r.Proto == ProtoBoth {
					matches = append(matches, portMatch(proto, r.PortSpec, forward))
				}
			}
		}
		for _, match := range matches {
			fmt.Fprintf(b, "\t\t%s counter comment \"zjp:rule:%d\"\n", match, i)
		}
	}
}
