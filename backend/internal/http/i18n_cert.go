package httpapi

import (
	"zjpanel/backend/internal/cert/dns"
	"zjpanel/backend/internal/cert/targets"
	"zjpanel/backend/internal/i18n"
)

// localizeTargets 返回部署目标定义的本地化副本（类型/字段标题与帮助），不改变注册表本体。
func localizeTargets(defs []*targets.TargetDef, loc i18n.Locale) []*targets.TargetDef {
	out := make([]*targets.TargetDef, 0, len(defs))
	for _, d := range defs {
		cp := *d
		cp.Title = localizedOr(loc, "cert.target."+d.Type+".title", d.Title)
		if len(d.Fields) > 0 {
			fields := append([]certdns.FieldDef(nil), d.Fields...)
			for j := range fields {
				base := "cert.target." + d.Type + ".field." + fields[j].Key
				fields[j].Title = localizedOr(loc, base+".title", fields[j].Title)
				if fields[j].Help != "" {
					fields[j].Help = localizedOr(loc, base+".help", fields[j].Help)
				}
			}
			cp.Fields = fields
		}
		out = append(out, &cp)
	}
	return out
}

// localizeDNSProviders 返回 DNS 提供商定义的本地化副本。
func localizeDNSProviders(defs []*certdns.ProviderDef, loc i18n.Locale) []*certdns.ProviderDef {
	out := make([]*certdns.ProviderDef, 0, len(defs))
	for _, d := range defs {
		cp := *d
		cp.Title = localizedOr(loc, "cert.dns."+d.Name+".title", d.Title)
		if len(d.Fields) > 0 {
			fields := append([]certdns.FieldDef(nil), d.Fields...)
			for j := range fields {
				base := "cert.dns." + d.Name + ".field." + fields[j].Key
				fields[j].Title = localizedOr(loc, base+".title", fields[j].Title)
				if fields[j].Help != "" {
					fields[j].Help = localizedOr(loc, base+".help", fields[j].Help)
				}
			}
			cp.Fields = fields
		}
		out = append(out, &cp)
	}
	return out
}

func localizedOr(loc i18n.Locale, key, fallback string) string {
	if v, ok := i18n.Lookup(loc, key); ok {
		return v
	}
	return fallback
}
