package opsagent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zjpanel/backend/internal/model"
)

// 远程主机可能是 Windows：文件工具不能再硬编码「必须以 / 开头」。
func TestResolveFileTargetAcceptsWindowsRemotePath(t *testing.T) {
	db := testDB(t)
	host := model.SshHost{Name: "win-local", AuthType: "none", OS: "windows"}
	if err := db.Create(&host).Error; err != nil {
		t.Fatal(err)
	}
	s := &Service{db: db}

	cases := []string{
		`D:\code\project-添加出库功能\要求.txt`,
		`C:/code/app/要求.txt`,
		`\\server\share\a.txt`,
		`/opt/app/a.txt`,
	}
	for _, p := range cases {
		got, err := s.resolveFileTarget(host.ID, p)
		if err != nil {
			t.Fatalf("resolveFileTarget(%q) 报错: %v", p, err)
		}
		if got != p {
			t.Fatalf("远程路径不应被改写: got=%q want=%q", got, p)
		}
	}
}

func TestResolveFileTargetRejectsRelativeRemotePath(t *testing.T) {
	db := testDB(t)
	host := model.SshHost{Name: "remote", AuthType: "none"}
	if err := db.Create(&host).Error; err != nil {
		t.Fatal(err)
	}
	s := &Service{db: db}
	if _, err := s.resolveFileTarget(host.ID, `relative\a.txt`); err == nil {
		t.Fatal("相对路径应被拒绝")
	}
}

// 内置「本机」伪主机要按面板本机文件系统读写，而不是去拨 SSH。
func TestToolReadFileBuiltinLocalHost(t *testing.T) {
	db := testDB(t)
	host := model.SshHost{Name: "本机", Host: "127.0.0.1", Port: 22, AuthType: "local", Local: true}
	if err := db.Create(&host).Error; err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "app.conf")
	if err := os.WriteFile(p, []byte("listen 80;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := &Service{db: db}
	res, err := s.ToolReadFile(map[string]any{"path": p, "hostId": host.ID})
	if err != nil {
		t.Fatalf("内置本机读取失败: %v", err)
	}
	var out readTextOutput
	if err := json.Unmarshal([]byte(res.Content[0].Text), &out); err != nil {
		t.Fatalf("结果不是结构化 JSON: %v", err)
	}
	if !out.OK || !strings.Contains(out.Content, "listen 80;") {
		t.Fatalf("内置本机读取内容异常: %+v", out)
	}
}

// Agent 托管主机离线且没有 SSH 凭据时，错误必须指向真正原因，
// 而不是把「未知认证类型: none」抛给模型。
func TestToolReadFileAgentOnlyOfflineGivesActionableError(t *testing.T) {
	db := testDB(t)
	host := model.SshHost{Name: "agent-only", AuthType: "none"}
	if err := db.Create(&host).Error; err != nil {
		t.Fatal(err)
	}
	s := &Service{db: db}
	_, err := s.ToolReadFile(map[string]any{"path": `D:\code\a.txt`, "hostId": host.ID})
	if err == nil {
		t.Fatal("离线 agent-only 主机读取应失败")
	}
	if !strings.Contains(err.Error(), "未配置 SSH 凭据") || strings.Contains(err.Error(), "未知认证类型") {
		t.Fatalf("错误信息应可操作且不暴露内部认证类型: %v", err)
	}
}
