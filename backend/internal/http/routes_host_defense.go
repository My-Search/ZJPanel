package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"zjpanel/backend/internal/agent"
	"zjpanel/backend/internal/agentproto"
	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/model"
)

func defenseFailure(c *gin.Context, err error) {
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		fail(c, http.StatusNotFound, "defense.missing", nil)
	case errors.Is(err, agent.ErrPolicyConflict):
		fail(c, http.StatusConflict, "defense.conflict", nil)
	default:
		failErr(c, http.StatusBadRequest, "defense.failed", err)
	}
}

// localizedAudit 按查看者语言渲染规则名称与建议；规则 ID 和证据保持不变。
func localizedAudit(loc i18n.Locale, r agentproto.AuditResult) agentproto.AuditResult {
	for i := range r.Findings {
		f := &r.Findings[i]
		if f.ID == "" {
			continue
		}
		f.Name = i18n.TOr(loc, "defense.rule."+f.ID, nil, f.Name)
		f.Advice = i18n.TOr(loc, "defense.guide."+f.ID, nil, f.Advice)
	}
	return r
}
func localizedChecks(loc i18n.Locale, checks map[string]agent.CheckState) map[string]agent.CheckState {
	for kind, c := range checks {
		if c.Result == nil {
			continue
		}
		var r agentproto.AuditResult
		if b, e := json.Marshal(c.Result); e == nil && json.Unmarshal(b, &r) == nil && r.Findings != nil {
			c.Result = localizedAudit(loc, r)
			checks[kind] = c
		}
	}
	return checks
}

func (s *Server) registerDefenseRoutes(parent *gin.RouterGroup) {
	g := parent.Group("/:id/defense", func(c *gin.Context) {
		id := idParam(c)
		var h model.SshHost
		if id == 0 || s.db.Select("id").First(&h, id).Error != nil {
			fail(c, http.StatusNotFound, "hosts.not_found", gin.H{"id": id})
			c.Abort()
			return
		}
		c.Next()
	})
	g.GET("", func(c *gin.Context) {
		id := idParam(c)
		health := s.Agent.DefenseReport(id)
		var counts []struct {
			Severity string `json:"severity"`
			Total    int    `json:"total"`
		}
		if err := s.db.Model(&model.DefenseEvent{}).Select("severity, count(*) AS total").Where("host_id = ? AND state IN ?", id, []string{"open", "verify", "auto", "investigating"}).Group("severity").Scan(&counts).Error; err != nil {
			defenseFailure(c, err)
			return
		}
		// 回执只证明下发时的状态。独立读取期望值，与当前连接的心跳核对。
		out := gin.H{"health": health, "task": s.Agent.AuditProgress(id), "pending": counts}
		out["honeypot"] = s.Agent.HoneypotOverview(id)
		if view, err := s.Agent.DefensePolicy(id, "host", false); err == nil {
			out["desired"] = gin.H{"hash": view.Hash, "revision": view.Effective.Revision, "source": view.Source, "loginAudit": view.Effective.LoginAudit}
		}
		c.JSON(http.StatusOK, out)
	})
	g.GET("/policy", func(c *gin.Context) {
		view, err := s.Agent.DefensePolicy(idParam(c), c.DefaultQuery("scope", "host"), true)
		if err != nil {
			defenseFailure(c, err)
			return
		}
		c.JSON(http.StatusOK, view)
	})
	g.PUT("/policy", func(c *gin.Context) {
		var in agent.PolicyChange
		if c.ShouldBindJSON(&in) != nil || in.Version == nil || in.Scope == "group" && in.ScopeKey == "" || (!in.Inherit && in.Restore == 0 && (in.Policy.SSH.WindowSecs < 60 || in.Policy.SSH.MaxFails < 3 || in.Policy.SSH.BanSeconds < 60)) {
			fail(c, http.StatusBadRequest, "errors.bind_invalid", nil)
			return
		}
		n, err := s.Agent.ChangeDefensePolicy(idParam(c), in)
		if err != nil {
			defenseFailure(c, err)
			return
		}
		s.audit(c, "host.defense-policy", fmt.Sprintf("host=%d scope=%s inherit=%t restore=%d pushed=%d", idParam(c), in.Scope, in.Inherit, in.Restore, n))
		c.JSON(http.StatusOK, gin.H{"pushed": n})
	})
	g.POST("/honeypot/recover", func(c *gin.Context) {
		id := idParam(c)
		if err := s.Agent.RecoverHoneypot(id); err != nil {
			failErr(c, http.StatusBadRequest, "defense.failed", err)
			return
		}
		s.audit(c, "host.honeypot-recover", fmt.Sprintf("host=%d", id))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	g.POST("/sync", func(c *gin.Context) {
		id := idParam(c)
		n := s.Agent.PushDefensePolicy(id)
		s.audit(c, "host.defense-policy", fmt.Sprintf("host=%d pushed=%d", id, n))
		c.JSON(http.StatusOK, gin.H{"pushed": n})
	})
	g.POST("/audit/:kind", func(c *gin.Context) {
		id := idParam(c)
		kind := c.Param("kind")
		if err := s.Agent.StartDefenseAudit(id, kind); err != nil {
			defenseFailure(c, err)
			return
		}
		s.audit(c, "host.check."+kind, c.Param("id"))
		c.JSON(http.StatusAccepted, gin.H{"ok": true})
	})
	g.GET("/history", func(c *gin.Context) {
		var rows []model.DefenseCheck
		if err := s.db.Omit("result").Where("host_id=? AND kind=?", idParam(c), c.Query("kind")).Order("id desc").Limit(100).Find(&rows).Error; err != nil {
			defenseFailure(c, err)
			return
		}
		c.JSON(http.StatusOK, rows)
	})
	g.GET("/history/:run", func(c *gin.Context) {
		var row model.DefenseCheck
		if err := s.db.Where("host_id=? AND id=?", idParam(c), c.Param("run")).First(&row).Error; err != nil {
			defenseFailure(c, err)
			return
		}
		var data agentproto.AuditResult
		if row.Result != "" {
			if err := json.Unmarshal([]byte(row.Result), &data); err != nil {
				defenseFailure(c, err)
				return
			}
		}
		c.JSON(http.StatusOK, gin.H{"run": row, "result": localizedAudit(localeOf(c), data)})
	})
	g.GET("/events", func(c *gin.Context) {
		f := agent.DefenseFilter{Category: c.Query("category"), Kind: c.Query("kind"), State: c.Query("state"), Severity: c.Query("severity"), Q: c.Query("q")}
		f.Page, _ = strconv.Atoi(c.DefaultQuery("page", "1"))
		f.Limit, _ = strconv.Atoi(c.DefaultQuery("limit", "20"))
		if v := c.Query("from"); v != "" {
			f.From, _ = time.Parse(time.RFC3339, v)
		}
		if v := c.Query("to"); v != "" {
			f.To, _ = time.Parse(time.RFC3339, v)
		}
		page, err := s.Agent.DefenseEvents(idParam(c), f)
		if err != nil {
			defenseFailure(c, err)
			return
		}
		c.JSON(http.StatusOK, page)
	})
	g.GET("/events/:event", func(c *gin.Context) {
		key, _ := strconv.ParseUint(c.Param("event"), 10, 64)
		d, err := s.Agent.DefenseDetail(idParam(c), uint(key))
		if err != nil {
			defenseFailure(c, err)
			return
		}
		c.JSON(http.StatusOK, d)
	})
	g.POST("/events/:event/review", func(c *gin.Context) {
		var in struct {
			State string `json:"state"`
			Note  string `json:"note"`
		}
		if c.ShouldBindJSON(&in) != nil {
			fail(c, http.StatusBadRequest, "errors.bind_invalid", nil)
			return
		}
		key, _ := strconv.ParseUint(c.Param("event"), 10, 64)
		id := idParam(c)
		if err := s.Agent.ReviewDefense(id, uint(key), in.State, in.Note); err != nil {
			defenseFailure(c, err)
			return
		}
		s.audit(c, "host.defense.review", fmt.Sprintf("host=%d event=%d state=%s", id, key, in.State))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	g.GET("/recovery", func(c *gin.Context) {
		v, err := s.Agent.DefenseAction(idParam(c), agent.Remediation{Action: "list"})
		if err != nil {
			defenseFailure(c, err)
			return
		}
		c.JSON(http.StatusOK, v)
	})
	g.POST("/action", func(c *gin.Context) {
		var in agent.Remediation
		if c.ShouldBindJSON(&in) != nil || !in.Confirm || in.Action == "list" {
			fail(c, http.StatusBadRequest, "errors.bind_invalid", nil)
			return
		}
		id := idParam(c)
		v, err := s.Agent.DefenseAction(id, in)
		s.audit(c, "host.defense.action", fmt.Sprintf("host=%d action=%s kind=%s index=%d ok=%t", id, in.Action, in.Kind, in.Index, err == nil))
		if err != nil {
			defenseFailure(c, err)
			return
		}
		c.JSON(http.StatusOK, v)
	})
	g.GET("/sessions", func(c *gin.Context) {
		id := idParam(c)
		list, err := s.Agent.LoginSessions(id)
		if err != nil {
			defenseFailure(c, err)
			return
		}
		var panel []gin.H
		if s.Term != nil {
			for _, term := range s.Term.List() {
				if term["hostId"] == id {
					panel = append(panel, gin.H{"kind": term["kind"], "createdAt": term["createdAt"], "clients": term["clients"]})
				}
			}
		}
		c.JSON(http.StatusOK, gin.H{"sessions": list, "panel": panel})
	})
}
