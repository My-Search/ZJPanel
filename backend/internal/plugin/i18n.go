package plugin

import (
	"zjpanel/backend/internal/i18n"
	sdk "zjpanel/backend/sdk/plugin"
)

// localizeMeta 返回指定语言的插件元数据。
// 内置插件的翻译集中放在 backend/internal/i18n/catalog/<locale>/plugins.json（按稳定 key），
// 外部插件可在 Meta.I18n（或 plugin.yaml 的 i18n 块）里自带覆盖；显式覆盖优先。
func localizeMeta(meta sdk.Meta, loc i18n.Locale) sdk.Meta {
	overlayFromCatalog(&meta, loc)

	ov, ok := meta.I18n[string(loc)]
	if !ok {
		return meta
	}
	if ov.Name != "" {
		meta.Name = ov.Name
	}
	if ov.Description != "" {
		meta.Description = ov.Description
	}
	if ov.MCPToolsSummary != "" {
		meta.MCPToolsSummary = ov.MCPToolsSummary
	}
	if len(ov.Menu) > 0 {
		menu := append([]sdk.Menu(nil), meta.Menu...)
		for i := range menu {
			if v, ok := ov.Menu[menu[i].Path]; ok && v != "" {
				menu[i].Title = v
			}
		}
		meta.Menu = menu
	}
	if len(ov.NotifyTypes) > 0 && len(meta.NotifyTypes) > 0 {
		types := append([]sdk.NotifyType(nil), meta.NotifyTypes...)
		for i := range types {
			if v, ok := ov.NotifyTypes[types[i].Key]; ok {
				if v.Title != "" {
					types[i].Title = v.Title
				}
				if v.Description != "" {
					types[i].Description = v.Description
				}
			}
		}
		meta.NotifyTypes = types
	}
	if len(ov.Settings) > 0 {
		defs := append([]sdk.SettingDef(nil), meta.Settings...)
		for i := range defs {
			st, ok := ov.Settings[defs[i].Key]
			if !ok {
				continue
			}
			if st.Title != "" {
				defs[i].Title = st.Title
			}
			if st.Help != "" {
				defs[i].Help = st.Help
			}
			if len(st.OptionLabels) > 0 {
				labels := map[string]string{}
				for k, v := range defs[i].OptionLabels {
					labels[k] = v
				}
				for k, v := range st.OptionLabels {
					labels[k] = v
				}
				defs[i].OptionLabels = labels
			}
		}
		meta.Settings = defs
	}
	return meta
}

func overlayFromCatalog(meta *sdk.Meta, loc i18n.Locale) {
	base := "plugin." + meta.ID
	if v, ok := i18n.Lookup(loc, base+".name"); ok {
		meta.Name = v
	}
	if v, ok := i18n.Lookup(loc, base+".description"); ok {
		meta.Description = v
	}
	if v, ok := i18n.Lookup(loc, base+".mcpToolsSummary"); ok {
		meta.MCPToolsSummary = v
	}
	if len(meta.Menu) > 0 {
		menu := append([]sdk.Menu(nil), meta.Menu...)
		for i := range menu {
			if v, ok := i18n.Lookup(loc, base+".menu."+menu[i].Path); ok {
				menu[i].Title = v
			}
		}
		meta.Menu = menu
	}
	if len(meta.NotifyTypes) > 0 {
		types := append([]sdk.NotifyType(nil), meta.NotifyTypes...)
		for i := range types {
			key := base + ".notifyTypes." + types[i].Key
			if v, ok := i18n.Lookup(loc, key+".title"); ok {
				types[i].Title = v
			}
			if v, ok := i18n.Lookup(loc, key+".description"); ok {
				types[i].Description = v
			}
		}
		meta.NotifyTypes = types
	}
	if len(meta.Settings) > 0 {
		defs := append([]sdk.SettingDef(nil), meta.Settings...)
		for i := range defs {
			key := base + ".settings." + defs[i].Key
			if v, ok := i18n.Lookup(loc, key+".title"); ok {
				defs[i].Title = v
			}
			if v, ok := i18n.Lookup(loc, key+".help"); ok {
				defs[i].Help = v
			}
			if len(defs[i].Options) > 0 {
				labels := map[string]string{}
				for _, opt := range defs[i].Options {
					if v, ok := i18n.Lookup(loc, key+".optionLabels."+opt); ok {
						labels[opt] = v
					}
				}
				if len(labels) > 0 {
					defs[i].OptionLabels = labels
				}
			}
		}
		meta.Settings = defs
	}
}

// localizeMenuTitle 菜单标题的单点覆盖（manifest 走 YAML 时使用）。
func localizeMenuTitle(id, title, path string, i18nMap map[string]sdk.MetaI18n, loc i18n.Locale) string {
	if v, ok := i18n.Lookup(loc, "plugin."+id+".menu."+path); ok {
		title = v
	}
	if ov, ok := i18nMap[string(loc)]; ok {
		if v, ok := ov.Menu[path]; ok && v != "" {
			return v
		}
	}
	return title
}
