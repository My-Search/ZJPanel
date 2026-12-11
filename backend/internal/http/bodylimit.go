package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// 未鉴权入口的请求体上限。
//
// 只对「不需要登录就能打」的端点设限：登录 / 首次初始化 / 公网插件回调。
// 刻意不做全局 MaxBytesReader —— 备份恢复、插件 zip、SFTP 上传、AI 附件等已鉴权
// 且合法体积很大的路由保持原行为，升级后旧客户端不会因为新上限而失败。
const (
	// 凭据类请求只需要几百字节；64KB 已经足够容纳任何合法表单。
	maxAuthBody = 64 << 10
	// 公网 webhook 允许 10MB 原始体（GitHub push 事件上限），留 2MB 余量。
	maxPubBody = 12 << 20
)

// limitBody 用 MaxBytesReader 包住请求体：超限时读取直接报错，
// 避免未登录请求把整个 body 读进内存。对 nil body（GET）无副作用。
func limitBody(c *gin.Context, n int64) {
	if c.Request == nil || c.Request.Body == nil {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, n)
}
