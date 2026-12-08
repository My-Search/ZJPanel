package terminal

import (
	"strings"
	"testing"

	"zjpanel/backend/internal/model"
)

// agent-only 主机（authType=none）不能报「未知认证类型」，那会误导运维 Agent。
func TestDialSSHNoneAuthExplainsAgentOnlyHost(t *testing.T) {
	_, err := dialSSH(model.SshHost{Name: "agent-only", AuthType: "none"}, nil)
	if err == nil {
		t.Fatal("authType=none 不应建立 SSH 连接")
	}
	if strings.Contains(err.Error(), "未知认证类型") || !strings.Contains(err.Error(), "Agent 托管主机") {
		t.Fatalf("错误信息不符: %v", err)
	}
}
