// 主机防火墙托管 API：策略/规则 CRUD、应用/确认/回滚、接管与应急停用。
//
// 面板只持久化期望配置；真正落盘 nftables 的是 Agent。所有写操作进审计。
package httpapi

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"zjpanel/backend/internal/firewall"
	"zjpanel/backend/internal/model"
)

func (s *Server) registerHostFirewallRoutes(g *gin.RouterGroup) {
	hostID := func(c *gin.Context) (uint, bool) {
		id := idParam(c)
		if id == 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "主机 ID 不合法"})
			return 0, false
		}
		var h model.SshHost
		if err := s.db.First(&h, id).Error; err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "主机不存在"})
			return 0, false
		}
		if h.Local {
			c.JSON(http.StatusBadRequest, gin.H{"error": "内置主机不运行 Agent，不支持防火墙托管"})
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
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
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
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, st)
	})

	g.PUT("/:id/firewall/policy", func(c *gin.Context) {
		id, ok := hostID(c)
		if !ok {
			return
		}
		var req firewall.Policy
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "参数错误"})
			return
		}
		cfg, err := s.Agent.SaveFirewallPolicy(id, req)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		s.audit(c, "host.firewall.policy", "host="+strconv.Itoa(int(id))+" mode="+cfg.Policy.Mode)
		c.JSON(http.StatusOK, cfg)
	})

	// 云防火墙预设：托管 + 公网默认拒绝 + 内网放行 + 自动开放 80/443；
	// 22 与面板端口由 Agent 不可变规则始终放行。
	g.POST("/:id/firewall/preset/cloud", func(c *gin.Context) {
		id, ok := hostID(c)
		if !ok {
			return
		}
		cfg, err := s.Agent.ApplyCloudPreset(id)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		s.audit(c, "host.firewall.preset.cloud", "host="+strconv.Itoa(int(id)))
		c.JSON(http.StatusOK, cfg)
	})

	g.POST("/:id/firewall/rules", func(c *gin.Context) {
		id, ok := hostID(c)
		if !ok {
			return
		}
		var req firewall.Rule
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "参数错误"})
			return
		}
		row, err := s.Agent.CreateFirewallRule(id, req)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		s.audit(c, "host.firewall.rule.add", "host="+strconv.Itoa(int(id))+" rule="+strconv.Itoa(int(row.ID)))
		c.JSON(http.StatusOK, row)
	})

	g.PUT("/:id/firewall/rules/:rid", func(c *gin.Context) {
		id, ok := hostID(c)
		if !ok {
			return
		}
		rid, _ := strconv.Atoi(c.Param("rid"))
		if rid <= 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "规则 ID 不合法"})
			return
		}
		var req firewall.Rule
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "参数错误"})
			return
		}
		row, err := s.Agent.UpdateFirewallRule(id, uint(rid), req)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		s.audit(c, "host.firewall.rule.update", "host="+strconv.Itoa(int(id))+" rule="+strconv.Itoa(rid))
		c.JSON(http.StatusOK, row)
	})

	g.DELETE("/:id/firewall/rules/:rid", func(c *gin.Context) {
		id, ok := hostID(c)
		if !ok {
			return
		}
		rid, _ := strconv.Atoi(c.Param("rid"))
		if rid <= 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "规则 ID 不合法"})
			return
		}
		if err := s.Agent.DeleteFirewallRule(id, uint(rid)); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		s.audit(c, "host.firewall.rule.delete", "host="+strconv.Itoa(int(id))+" rule="+strconv.Itoa(rid))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	g.POST("/:id/firewall/apply", func(c *gin.Context) {
		id, ok := hostID(c)
		if !ok {
			return
		}
		var req struct {
			AllowConflict bool `json:"allowConflict"`
		}
		_ = c.ShouldBindJSON(&req)
		out, err := s.Agent.ApplyFirewall(id, req.AllowConflict)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		s.audit(c, "host.firewall.apply", "host="+strconv.Itoa(int(id)))
		c.JSON(http.StatusOK, out)
	})

	g.POST("/:id/firewall/confirm", func(c *gin.Context) {
		id, ok := hostID(c)
		if !ok {
			return
		}
		var req struct {
			Revision int64 `json:"revision"`
		}
		_ = c.ShouldBindJSON(&req)
		out, err := s.Agent.ConfirmFirewall(id, req.Revision)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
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
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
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
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "output": output})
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
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "output": output})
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
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, list)
	})
}
