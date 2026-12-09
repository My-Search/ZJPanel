package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"zjpanel/backend/internal/mesh"
	"zjpanel/backend/internal/meshtun"
	"zjpanel/backend/internal/relay"
)

// registerAgentRelayRoutes Agent 中继数据面：两端 Agent 出站连这里，
// 用 X-Agent-Token（长期 host token）鉴权，不走 session/cookie。
//
// 首帧 JSON 区分角色：
//   - role=entry  入口主机 Agent 为某条客户端连接开的中继连接；
//   - role=target 目标主机 Agent 收到 relay_accept 后回连的连接。
func (s *Server) registerAgentRelayRoutes() {
	s.r.GET("/api/agent/relay", func(c *gin.Context) {
		tok := strings.TrimSpace(c.GetHeader("X-Agent-Token"))
		if tok == "" {
			tok = strings.TrimSpace(c.Query("token")) // 兼容不便加头的客户端
		}
		hostID, bootstrap, ok := s.Agent.ResolveToken(tok)
		if !ok {
			c.String(http.StatusForbidden, "invalid token")
			return
		}
		// 引导 token 只用于安装/首次领长期 token，不能直接拿来开数据面。
		// 它出现在安装 URL、脚本和终端历史里，泄漏概率远高于长期 token；
		// 正常 Agent 完成首次 hello 后拿到的都是长期 token，不会被这条拦住。
		if bootstrap {
			c.String(http.StatusForbidden, "bootstrap token not allowed on data plane")
			return
		}
		conn, err := wsAccept(c.Writer, c.Request)
		if err != nil {
			return
		}
		defer conn.Close(4000, "")
		if s.Mesh == nil || s.Mesh.Relay() == nil {
			_ = conn.Close(4001, "relay disabled")
			return
		}
		svc := s.Mesh.Relay()
		h, err := relay.ReadHello(c.Request.Context(), conn)
		if err != nil {
			_ = conn.Close(4002, err.Error())
			return
		}
		switch h.Role {
		case "entry":
			// entry 声明的 hostId 必须与 token 对应主机一致，防止冒用他机身份。
			if h.HostID != 0 && h.HostID != hostID {
				_ = conn.Close(4003, "host mismatch")
				return
			}
			h.HostID = hostID
			_ = svc.AcceptEntry(c.Request.Context(), conn, h, c.ClientIP())
		case "target":
			_ = svc.AcceptTarget(c.Request.Context(), conn, h, hostID, c.ClientIP())
		case "tunnel":
			// 三层隧道：hostId 一律以 token 为准，Agent 自报值不参与准入。
			if s.MeshTunnel == nil {
				_ = meshtun.WriteReady(c.Request.Context(), conn, fmt.Errorf("面板未启用隧道"))
				return
			}
			// 先做准入再回执：未开隧道的主机连上来要立刻被拒，而不是先收包再丢。
			if _, err := s.Mesh.AuthorizeTunnel(hostID); err != nil {
				_ = meshtun.WriteReady(c.Request.Context(), conn, err)
				return
			}
			if err := meshtun.WriteReady(c.Request.Context(), conn, nil); err != nil {
				return
			}
			_ = s.MeshTunnel.Accept(c.Request.Context(), hostID, conn)
		default:
			_ = conn.Close(4004, "bad role")
		}
	})
}

// registerMeshRoutes 组网控制面 API（登录保护）。
func (s *Server) registerMeshRoutes() {
	g := s.r.Group("/api/mesh", s.auth.Require())

	g.GET("", func(c *gin.Context) {
		view, err := s.Mesh.Overview(c.Request.Context(), s.PortForward)
		if err != nil {
			failErr(c, http.StatusInternalServerError, "network.mesh_overview_failed", err)
			return
		}
		c.JSON(http.StatusOK, view)
	})

	g.POST("/sync", func(c *gin.Context) {
		if err := s.Mesh.ResyncAll(c.Request.Context()); err != nil {
			failErr(c, http.StatusInternalServerError, "network.mesh_sync_failed", err)
			return
		}
		s.audit(c, "mesh.sync", "all")
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	// 三层隧道开关：按主机启用/关闭，期望状态下发 Agent 后由 Agent 建/拆 TUN。
	g.POST("/tunnel/:id/:action", func(c *gin.Context) {
		hostID := idParam(c)
		action := c.Param("action")
		if action != "enable" && action != "disable" {
			fail(c, http.StatusBadRequest, "network.unknown_action", gin.H{"action": action})
			return
		}
		if err := s.Mesh.SetTunnelEnabled(hostID, action == "enable"); err != nil {
			failErr(c, http.StatusBadRequest, "network.tunnel_toggle_failed", err)
			return
		}
		s.audit(c, "mesh.tunnel."+action, strconv.Itoa(int(hostID)))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	// 跨主机转发规则的增删改查直接复用端口转发控制面（同一张表），
	// 这里只做「入口主机 + 目标主机」的薄封装。
	g.POST("/rules", func(c *gin.Context) {
		var req struct {
			SrcHostID   uint     `json:"srcHostId"`
			DstHostID   uint     `json:"dstHostId"`
			Name        string   `json:"name"`
			ListenAddr  string   `json:"listenAddr"`
			ListenPort  int      `json:"listenPort"`
			DstAddr     string   `json:"dstAddr"`
			DstPort     int      `json:"dstPort"`
			Protocol    string   `json:"protocol"`
			SourceCIDRs []string `json:"sourceCidrs"`
			RiskAck     bool     `json:"riskAck"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, "errors.bind_invalid", nil)
			return
		}
		item, err := s.Mesh.CreateRule(c.Request.Context(), req.SrcHostID, req.DstHostID, mesh.RuleInput{
			Name: req.Name, ListenAddr: req.ListenAddr, ListenPort: req.ListenPort,
			DstAddr: req.DstAddr, DstPort: req.DstPort, Protocol: req.Protocol,
			SourceCIDRs: req.SourceCIDRs, RiskAck: req.RiskAck,
		})
		if err != nil {
			writeMeshError(c, err)
			return
		}
		s.audit(c, "mesh.rule.create", "src="+strconv.Itoa(int(req.SrcHostID))+" dst="+strconv.Itoa(int(req.DstHostID)))
		c.JSON(http.StatusOK, gin.H{"ok": true, "item": item})
	})

	g.PUT("/rules/:id", func(c *gin.Context) {
		id := idParam(c)
		var req struct {
			SrcHostID   uint     `json:"srcHostId"`
			DstHostID   uint     `json:"dstHostId"`
			Name        string   `json:"name"`
			ListenAddr  string   `json:"listenAddr"`
			ListenPort  int      `json:"listenPort"`
			DstAddr     string   `json:"dstAddr"`
			DstPort     int      `json:"dstPort"`
			Protocol    string   `json:"protocol"`
			SourceCIDRs []string `json:"sourceCidrs"`
			RiskAck     bool     `json:"riskAck"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			fail(c, http.StatusBadRequest, "errors.bind_invalid", nil)
			return
		}
		item, err := s.Mesh.UpdateRule(c.Request.Context(), id, req.SrcHostID, req.DstHostID, mesh.RuleInput{
			Name: req.Name, ListenAddr: req.ListenAddr, ListenPort: req.ListenPort,
			DstAddr: req.DstAddr, DstPort: req.DstPort, Protocol: req.Protocol,
			SourceCIDRs: req.SourceCIDRs, RiskAck: req.RiskAck,
		})
		if err != nil {
			writeMeshError(c, err)
			return
		}
		s.audit(c, "mesh.rule.update", strconv.Itoa(int(id)))
		c.JSON(http.StatusOK, gin.H{"ok": true, "item": item})
	})

	g.POST("/rules/:id/toggle", func(c *gin.Context) {
		id := idParam(c)
		hostID := queryUint(c, "srcHostId")
		item, err := s.Mesh.ToggleRule(c.Request.Context(), hostID, id)
		if err != nil {
			writeMeshError(c, err)
			return
		}
		s.audit(c, "mesh.rule.toggle", strconv.Itoa(int(id)))
		c.JSON(http.StatusOK, gin.H{"ok": true, "item": item})
	})

	g.DELETE("/rules/:id", func(c *gin.Context) {
		id := idParam(c)
		hostID := queryUint(c, "srcHostId")
		if err := s.Mesh.DeleteRule(c.Request.Context(), hostID, id); err != nil {
			writeMeshError(c, err)
			return
		}
		s.audit(c, "mesh.rule.delete", strconv.Itoa(int(id)))
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
}

func queryUint(c *gin.Context, key string) uint {
	n, _ := strconv.Atoi(c.Query(key))
	if n < 0 {
		return 0
	}
	return uint(n)
}

func writeMeshError(c *gin.Context, err error) {
	status := http.StatusBadRequest
	code := "network.mesh_operation_failed"
	if errors.Is(err, mesh.ErrHostOffline) || strings.Contains(err.Error(), "relay") {
		status = http.StatusConflict
		code = "network.mesh_offline"
	}
	failErr(c, status, code, err)
}
