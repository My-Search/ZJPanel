package httpapi

import (
	"github.com/gin-gonic/gin"

	"zjpanel/backend/internal/i18n"
)

const ctxLocaleKey = "zjp.locale"

// localeMiddleware 在鉴权之前解析语言：登录页、插件页、公开回调都能命中。
// 前端显式 X-ZJPanel-Locale 优先；WS 用 ?locale=；最后按浏览器 Accept-Language。
func localeMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		explicit := c.GetHeader("X-ZJPanel-Locale")
		if explicit == "" {
			explicit = c.Query("locale")
		}
		loc := i18n.Negotiate(explicit, c.GetHeader("Accept-Language"))
		c.Set(ctxLocaleKey, loc)
		// 只有显式语言（面板前端 header / WS query）才刷新后台任务语言；
		// 纯 Accept-Language（HTML 导航、外部调用）只决定本次回应，不污染偏好。
		if explicit != "" {
			i18n.SetLastSeen(loc)
		}
		c.Next()
	}
}

func localeOf(c *gin.Context) i18n.Locale {
	if v, ok := c.Get(ctxLocaleKey); ok {
		if loc, ok := v.(i18n.Locale); ok {
			return loc
		}
	}
	return i18n.Fallback
}

// fail 返回本地化错误。保留 error 字段兼容旧前端/外部客户端，新增 code/params 供测试与审计。
func fail(c *gin.Context, status int, code string, params gin.H) {
	loc := localeOf(c)
	resp := gin.H{"error": i18n.T(loc, code, map[string]any(params)), "code": code}
	if len(params) > 0 {
		resp["params"] = params
	}
	c.JSON(status, resp)
}

// failErr 用语义码包装底层错误：英文界面只展示英文摘要（含中文的技术细节会被隐藏），
// 中文界面保留原始细节，便于排障。
func failErr(c *gin.Context, status int, code string, err error) {
	failErrParams(c, status, code, nil, err)
}

func failErrParams(c *gin.Context, status int, code string, params gin.H, err error) {
	loc := localeOf(c)
	wrapped := i18n.Wrap(err, code, map[string]any(params))
	resp := gin.H{"error": i18n.LocalizeDetail(loc, wrapped), "code": code}
	if len(params) > 0 {
		resp["params"] = params
	}
	c.JSON(status, resp)
}

// failWith 在标准错误体外合并业务字段（如 ok:false / riskAckRequired）。
func failWith(c *gin.Context, status int, code string, params, extra gin.H) {
	loc := localeOf(c)
	resp := gin.H{"error": i18n.T(loc, code, map[string]any(params)), "code": code}
	if len(params) > 0 {
		resp["params"] = params
	}
	for k, v := range extra {
		resp[k] = v
	}
	c.JSON(status, resp)
}

// failErrWith 同 failWith，但用语义码包装底层错误并保留技术细节策略。
func failErrWith(c *gin.Context, status int, code string, params, extra gin.H, err error) {
	loc := localeOf(c)
	wrapped := i18n.Wrap(err, code, map[string]any(params))
	resp := gin.H{"error": i18n.LocalizeDetail(loc, wrapped), "code": code}
	if len(params) > 0 {
		resp["params"] = params
	}
	for k, v := range extra {
		resp[k] = v
	}
	c.JSON(status, resp)
}
