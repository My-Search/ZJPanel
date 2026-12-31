// 主机防火墙 API：一键应用（保存+下发）、自动探活确认、回滚、接管与应急停用。
//
// 面板只持久化期望配置；真正落盘 nftables 的是执行器（远程 zjagent / 本机 runner）。
// 所有写操作进审计。v1.0.65 起不再有独立的「保存策略」与「规则 CRUD」：
// 前端每次增删改直接整包 POST /firewall/apply。
package httpapi

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"zjpanel/backend/internal/agent"
	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/model"
)

func (s *Server) registerHostFirewallRoutes(g *gin.RouterGroup) {
	failFirewall := func(c *gin.Context, code string, err error) {
		if e, ok := i18n.Coded(err); ok {
			fail(c, http.StatusBadRequest, e.Code, e.Params)
			return
		}
		failErr(c, http.StatusBadRequest, code, err)
	}
	hostID := func(c *gin.Context) (uint, bool) {
		id := idParam(c)
		if id == 0 {
			fail(c, http.StatusBadRequest, "hosts.invalid_id", nil)
			return 0, false
		}
		var h model.SshHost
		if err := s.db.First(&h, id).Error; err != nil {
			fail(c, http.StatusNotFound, "hosts.not_found", gin.H{"id": id})
			return 0, false
		}
		return id, true
	}

	g.GET("/:id/firewall/config", func(c *gin.Context) {
		id, ok := hostID(c)
		if !ok {
			return
		}
		cfg, err := s.Agent.GetFirewallConfig(id)
		if err != nil {
			failErr(c, http.StatusInternalServerError, "network.firewall_config_failed", err)
			return
		}
		c.JSON(http.StatusOK, cfg)
	})

	g.GET("/:id/firewall/state", func(c *gin.Context) {
		id, ok := hostID(c)
		if !ok {
			return
		}
		st, err := s.Agent.FirewallState(id)
		if err != nil {
			failErr(c, http.StatusInternalServerError, "network.firewall_state_failed", err)
			return
		}
		c.JSON(http.StatusOK, st)
	})

	g.GET("/:id/firewall/check-sites", func(c *gin.Context) {
		if _, ok := hostID(c); !ok {
			return
		}
		sites, err := s.Agent.FirewallSites()
		if err != nil {
			failFirewall(c, "network.firewall_config_failed", err)
			return
		}
		c.JSON(http.StatusOK, sites)
	})

	g.GET("/:id/firewall/revisions/:revision", func(c *gin.Context) {
		id, ok := hostID(c)
		if !ok {
			return
		}
		rev, _ := strconv.ParseInt(c.Param("revision"), 10, 64)
		v, err := s.Agent.FirewallVersion(id, rev)
		if err != nil {
			failFirewall(c, "network.firewall_revisions_failed", err)
			return
		}
		c.JSON(http.StatusOK, v)
	})

	// 一键应用：校验端口合法性 → 数据库事务保存规则并 revision++ → 执行器 apply。
	g.POST("/:id/firewall/apply", func(c *gin.Context) {
		id, ok := hostID(c)
		if !ok {
			return
		}
		var req agent.FirewallApplyRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, "errors.bind_invalid", nil)
			return
		}
		out, err := s.Agent.ApplyFirewall(id, req)
		if err != nil {
			failFirewall(c, "network.firewall_apply_failed", err)
			return
		}
		revision, _ := out["revision"].(int64)
		detail := "host=" + strconv.Itoa(int(id)) + " rev=" + strconv.FormatInt(revision, 10)
		if req.RestoreRevision > 0 {
			detail += " restoredFrom=" + strconv.FormatInt(req.RestoreRevision, 10)
		} else {
			detail += " enabled=" + strconv.FormatBool(req.Enabled)
		}
		s.audit(c, "host.firewall.apply", detail)
		c.JSON(http.StatusOK, out)
	})

	// 自动与手动确认共用入口；控制面检查版本的确认要求，业务核验通过后才通知执行器。
	g.POST("/:id/firewall/confirm", func(c *gin.Context) {
		id, ok := hostID(c)
		if !ok {
			return
		}
		var req struct {
			Revision int64 `json:"revision"`
			Manual   bool  `json:"manual"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || req.Revision < 0 {
			fail(c, http.StatusBadRequest, "errors.bind_invalid", nil)
			return
		}
		out, err := s.Agent.ConfirmFirewallChange(id, req.Revision, req.Manual)
		if err != nil {
			failFirewall(c, "network.firewall_confirm_failed", err)
			return
		}
		s.audit(c, "host.firewall.confirm", "host="+strconv.Itoa(int(id))+" rev="+strconv.FormatInt(req.Revision, 10))
		c.JSON(http.StatusOK, out)
	})

	g.POST("/:id/firewall/rollback", func(c *gin.Context) {
		id, ok := hostID(c)
		if !ok {
			return
		}
		out, err := s.Agent.RollbackFirewall(id)
		if err != nil {
			failErr(c, http.StatusBadRequest, "network.firewall_rollback_failed", err)
			return
		}
		s.audit(c, "host.firewall.rollback", "host="+strconv.Itoa(int(id)))
		c.JSON(http.StatusOK, out)
	})

	g.POST("/:id/firewall/takeover", func(c *gin.Context) {
		id, ok := hostID(c)
		if !ok {
			return
		}
		var req struct {
			Force bool `json:"force"`
		}
		_ = c.ShouldBindJSON(&req)
		output, st, err := s.Agent.TakeoverFirewall(id, req.Force)
		if err != nil {
			failErrWith(c, http.StatusBadRequest, "network.firewall_takeover_failed", nil, gin.H{"output": output}, err)
			return
		}
		s.audit(c, "host.firewall.takeover", "host="+strconv.Itoa(int(id))+" force="+strconv.FormatBool(req.Force))
		c.JSON(http.StatusOK, gin.H{"ok": true, "output": output, "state": st})
	})

	g.POST("/:id/firewall/panic", func(c *gin.Context) {
		id, ok := hostID(c)
		if !ok {
			return
		}
		output, err := s.Agent.PanicFirewall(id)
		if err != nil {
			failErrWith(c, http.StatusBadRequest, "network.firewall_panic_failed", nil, gin.H{"output": output}, err)
			return
		}
		s.audit(c, "host.firewall.panic", "host="+strconv.Itoa(int(id)))
		c.JSON(http.StatusOK, gin.H{"ok": true, "output": output})
	})

	g.GET("/:id/firewall/revisions", func(c *gin.Context) {
		id, ok := hostID(c)
		if !ok {
			return
		}
		limit, _ := strconv.Atoi(c.DefaultQuery("limit", "30"))
		list, err := s.Agent.FirewallRevisions(id, limit)
		if err != nil {
			failErr(c, http.StatusInternalServerError, "network.firewall_revisions_failed", err)
			return
		}
		c.JSON(http.StatusOK, list)
	})

	// Nginx 反代端口占用检查：添加端口时提示「无需对外暴露」。
	g.GET("/:id/firewall/proxy-ports", func(c *gin.Context) {
		id, ok := hostID(c)
		if !ok {
			return
		}
		ports, err := s.Agent.ProxyPorts(id)
		if err != nil {
			failErr(c, http.StatusInternalServerError, "network.proxy_ports_failed", err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"proxiedPorts": ports})
	})
}
