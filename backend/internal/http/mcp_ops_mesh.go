package httpapi

import (
	"context"
	"fmt"
	"time"

	"zjpanel/backend/internal/mesh"
)

// ---------------- mesh_admin：虚拟组网（拓扑 / 隧道 / 跨主机规则） ----------------
//
// 组网此前只有 HTTP 接口，AI 运维只能从主机列表里间接看到 meshIp/tunnelEnabled，
// 既不能开关隧道也不能建跨主机转发。这里把 /api/mesh 那套能力收进一个域工具，
// 与 portforward_admin 同构：入口主机 + 目标主机 + 端口。
func (s *Server) regMeshAdmin() {
	props := map[string]any{
		"hostId":      map[string]any{"type": "integer", "description": "主机 ID（规则里是入口主机；tunnel 里是目标主机）"},
		"id":          map[string]any{"type": "integer", "description": "组网规则 ID（update_rule/toggle_rule/delete_rule）"},
		"dstHostId":   map[string]any{"type": "integer", "description": "目标主机 ID（跨主机转发的落点）"},
		"enabled":     map[string]any{"type": "boolean", "description": "tunnel：true 开启三层隧道 / false 关闭"},
		"name":        map[string]any{"type": "string", "description": "规则名"},
		"listenAddr":  map[string]any{"type": "string", "description": "入口主机监听地址，默认 0.0.0.0"},
		"listenPort":  map[string]any{"type": "integer", "description": "入口主机监听端口"},
		"dstAddr":     map[string]any{"type": "string", "description": "目标主机本地拨号地址，默认 127.0.0.1"},
		"dstPort":     map[string]any{"type": "integer", "description": "目标主机本地端口"},
		"protocol":    map[string]any{"type": "string", "enum": []string{"tcp", "udp", "both"}, "description": "协议，默认 tcp"},
		"sourceCidrs": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "允许来源 CIDR/IP（不填=不限）"},
		"riskAck":     map[string]any{"type": "boolean", "description": "高危暴露确认（公网监听需要）"},
	}
	s.regDomainTool("mesh_admin",
		"mesh",
		"虚拟组网运维：查看拓扑/隧道状态，开关三层隧道，增删改跨主机端口转发规则（复用端口转发表：入口主机监听 → 面板中继 → 目标主机），全量对账",
		props, []mcpDomainAction{
			{Name: "overview", Desc: "组网拓扑：节点组网 IP / 隧道状态 / 规则 / 统计"},
			{Name: "tunnel", Desc: "开关某台主机的三层隧道（开启后可 ping 组网 IP）", Mut: true},
			{Name: "create_rule", Desc: "创建跨主机转发：入口 hostId 监听 listenPort → 目标 dstHostId:dstPort", Mut: true},
			{Name: "update_rule", Desc: "修改跨主机转发规则", Mut: true},
			{Name: "toggle_rule", Desc: "启用/停用跨主机转发规则", Mut: true},
			{Name: "delete_rule", Desc: "删除跨主机转发规则并关闭监听", Dest: true},
			{Name: "sync", Desc: "与所有 Agent 强制全量对账", Mut: true},
		}, func(action string, args map[string]any) (string, error) {
			if s.Mesh == nil {
				return "", fmt.Errorf("组网服务未装配")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			switch action {
			case "overview":
				view, err := s.Mesh.Overview(ctx, s.PortForward)
				if err != nil {
					return "", err
				}
				return mcpJSON(view)
			case "tunnel":
				hostID := mcpUint(args, "hostId")
				if hostID == 0 {
					return "", fmt.Errorf("tunnel 需要 hostId")
				}
				enabled := boolArg(args, "enabled")
				if err := s.Mesh.SetTunnelEnabled(hostID, enabled); err != nil {
					return "", err
				}
				return mcpJSON(map[string]any{"ok": true, "hostId": hostID, "enabled": enabled})
			case "create_rule":
				srcID, dstID := mcpUint(args, "hostId"), mcpUint(args, "dstHostId")
				if srcID == 0 || dstID == 0 {
					return "", fmt.Errorf("create_rule 需要 hostId（入口）与 dstHostId（目标）")
				}
				if mcpInt(args, "listenPort") <= 0 || mcpInt(args, "dstPort") <= 0 {
					return "", fmt.Errorf("create_rule 需要 listenPort 与 dstPort")
				}
				item, err := s.Mesh.CreateRule(ctx, srcID, dstID, mesh.RuleInput{
					Name:        mcpStr(args, "name"),
					ListenAddr:  mcpStr(args, "listenAddr"),
					ListenPort:  mcpInt(args, "listenPort"),
					DstAddr:     mcpStr(args, "dstAddr"),
					DstPort:     mcpInt(args, "dstPort"),
					Protocol:    mcpStr(args, "protocol"),
					SourceCIDRs: mcpStrings(args, "sourceCidrs"),
					RiskAck:     boolArg(args, "riskAck"),
				})
				if err != nil {
					return "", err
				}
				return mcpJSON(item)
			case "update_rule":
				id := mcpUint(args, "id")
				if id == 0 {
					return "", fmt.Errorf("update_rule 需要 id")
				}
				item, err := s.Mesh.UpdateRule(ctx, id, mcpUint(args, "hostId"), mcpUint(args, "dstHostId"), mesh.RuleInput{
					Name:        mcpStr(args, "name"),
					ListenAddr:  mcpStr(args, "listenAddr"),
					ListenPort:  mcpInt(args, "listenPort"),
					DstAddr:     mcpStr(args, "dstAddr"),
					DstPort:     mcpInt(args, "dstPort"),
					Protocol:    mcpStr(args, "protocol"),
					SourceCIDRs: mcpStrings(args, "sourceCidrs"),
					RiskAck:     boolArg(args, "riskAck"),
				})
				if err != nil {
					return "", err
				}
				return mcpJSON(item)
			case "toggle_rule":
				id := mcpUint(args, "id")
				if id == 0 {
					return "", fmt.Errorf("toggle_rule 需要 id")
				}
				item, err := s.Mesh.ToggleRule(ctx, mcpUint(args, "hostId"), id)
				if err != nil {
					return "", err
				}
				return mcpJSON(item)
			case "delete_rule":
				id := mcpUint(args, "id")
				if id == 0 {
					return "", fmt.Errorf("delete_rule 需要 id")
				}
				if err := s.Mesh.DeleteRule(ctx, mcpUint(args, "hostId"), id); err != nil {
					return "", err
				}
				return mcpJSON(map[string]any{"ok": true})
			case "sync":
				if err := s.Mesh.ResyncAll(ctx); err != nil {
					return "", err
				}
				return mcpJSON(map[string]any{"ok": true})
			default:
				return "", fmt.Errorf("未知 action: %s", action)
			}
		})
}

// boolArg 读取布尔参数（兼容 "true"/1 之类模型常见的弱类型写法）。
func boolArg(args map[string]any, key string) bool {
	switch v := args[key].(type) {
	case bool:
		return v
	case string:
		switch v {
		case "true", "1", "yes", "on":
			return true
		}
	case float64:
		return v != 0
	case int:
		return v != 0
	}
	return false
}
