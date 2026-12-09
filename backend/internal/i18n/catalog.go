package i18n

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"strings"
)

// catalog/<locale>/*.json 为扁平 key（点分命名，如 errors.not_found）。
// 按文件拆分避免多人同时改一个巨型 JSON；新增领域直接加文件即可。
//
//go:embed catalog
var catalogFS embed.FS

var catalog = map[Locale]map[string]string{}

func init() {
	for _, loc := range supported {
		m := map[string]string{}
		dir := "catalog/" + string(loc)
		entries, err := fs.ReadDir(catalogFS, dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			b, err := catalogFS.ReadFile(dir + "/" + e.Name())
			if err != nil {
				continue
			}
			var one map[string]string
			if err := json.Unmarshal(b, &one); err != nil {
				panic(fmt.Sprintf("i18n catalog %s/%s 解析失败: %v", loc, e.Name(), err))
			}
			for k, v := range one {
				m[k] = v
			}
		}
		catalog[loc] = m
	}
}

// Lookup 取原始文案（不做占位符替换），第二个返回值表示是否命中。
func Lookup(loc Locale, key string) (string, bool) {
	if loc != ZH {
		if v, ok := catalog[loc][key]; ok {
			return v, true
		}
	}
	if v, ok := catalog[ZH][key]; ok {
		return v, true
	}
	return "", false
}

// T 取指定语言的文案并替换 {name} 占位符。
// 找不到英文时回落中文；两边都没有返回 key，便于测试和日志定位。
func T(loc Locale, key string, params map[string]any) string {
	if v, ok := Lookup(loc, key); ok {
		return render(v, params)
	}
	return key
}

// TOr 同 T，但 key 缺失时返回 fallback。用于动态 key（规则名、事件码等）：
// 新增规则/旧数据没有词条时保留原文，而不是把 key 暴露给用户。
func TOr(loc Locale, key string, params map[string]any, fallback string) string {
	if v, ok := Lookup(loc, key); ok {
		return render(v, params)
	}
	return fallback
}

// L 用后台任务语言（手动偏好优先，否则最近一次浏览器协商结果）生成文案。
func L(key string, params map[string]any) string {
	return T(LastSeen(), key, params)
}

func render(tpl string, params map[string]any) string {
	if len(params) == 0 || !strings.ContainsRune(tpl, '{') {
		return tpl
	}
	pairs := make([]string, 0, len(params)*2)
	for k, v := range params {
		pairs = append(pairs, "{"+k+"}", fmt.Sprint(v))
	}
	return strings.NewReplacer(pairs...).Replace(tpl)
}

// HasCJK 判断一段文本是否含中日韩字符；英文界面里用来决定是否隐藏中文技术细节。
func HasCJK(s string) bool {
	for _, r := range s {
		switch {
		case r >= 0x4e00 && r <= 0x9fff,
			r >= 0x3400 && r <= 0x4dbf,
			r >= 0x3040 && r <= 0x30ff,
			r >= 0xac00 && r <= 0xd7af:
			return true
		}
	}
	return false
}
