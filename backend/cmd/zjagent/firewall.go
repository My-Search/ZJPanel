// 主机防火墙托管（zjagent 侧薄封装）：
// 真正的规则生成、原子替换、deadman 确认/回滚、封禁回填与重启恢复
// 都在 backend/internal/firewall/runner 中实现，面板本机模式复用同一套逻辑。
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"zjpanel/backend/internal/firewall/runner"
)

// fwMu 仅用于防御模块的封禁与规则集重建互斥；runner 内部还有自己的锁。
var fwMu sync.Mutex

var (
	fwOnce   sync.Once
	fwRunner *runner.Runner
)

func firewallRunner() *runner.Runner {
	fwOnce.Do(func() {
		fwRunner = runner.New(fwStatePath)
		fwRunner.LegacyLog = logf
		fwRunner.AfterRollback = refreshPortForwardAllows
	})
	return fwRunner
}

func firewallApplyCmd(p map[string]any) (bool, string) {
	var req runner.Request
	raw, _ := json.Marshal(p)
	if err := json.Unmarshal(raw, &req); err != nil {
		return false, "参数格式错误: " + err.Error()
	}
	status, err := firewallRunner().Apply(req)
	if err != nil {
		return false, err.Error()
	}
	// 整表重建会把 pf_allow 清空；应用成功后必须按当前监听状态补回放行规则。
	if pfErr := runner.RefreshForwardChain(status, refreshPortForwardAllows); pfErr != nil {
		status["portForwardError"] = pfErr.Error()
		logf("防火墙应用后刷新 pf_allow 失败: %v", pfErr)
	}
	b, _ := json.Marshal(status)
	return true, string(b)
}

func firewallConfirmCmd(p map[string]any) (bool, string) {
	rev := int64(intOf(p["revision"], 0))
	status, err := firewallRunner().ConfirmHash(rev, str(p["hash"]))
	if err != nil {
		return false, err.Error()
	}
	b, _ := json.Marshal(status)
	return true, string(b)
}

func firewallRollbackCmd(_ map[string]any) (bool, string) {
	status, err := firewallRunner().Rollback()
	if err != nil {
		return false, err.Error()
	}
	if pfErr := runner.RefreshForwardChain(status, refreshPortForwardAllows); pfErr != nil {
		status["portForwardError"] = pfErr.Error()
		logf("防火墙回滚后刷新 pf_allow 失败: %v", pfErr)
	}
	b, _ := json.Marshal(status)
	return true, string(b)
}

// firewallTakeoverCmd 停用 ufw / firewalld 并备份原状态，为前置防火墙清场。
func firewallTakeoverCmd(p map[string]any) (bool, string) {
	fwMu.Lock()
	defer fwMu.Unlock()

	force := fwBool(p["force"])
	var report []string

	if _, err := exec.LookPath("ufw"); err == nil {
		if out, err := exec.Command("ufw", "status").Output(); err == nil && strings.Contains(string(out), "Status: active") {
			_ = os.MkdirAll(stateDir, 0o755)
			_ = os.WriteFile(filepath.Join(stateDir, "firewall.ufw.bak"), out, 0o600)
			cmdOut, err := exec.Command("ufw", "--force", "disable").CombinedOutput()
			if err != nil {
				return false, "停用 ufw 失败: " + strings.TrimSpace(string(cmdOut))
			}
			report = append(report, "已停用 ufw（原状态备份到 "+filepath.Join(stateDir, "firewall.ufw.bak")+"）")
		}
	}
	if out, err := exec.Command("systemctl", "is-active", "firewalld").Output(); err == nil && strings.TrimSpace(string(out)) == "active" {
		snap, _ := exec.Command("firewall-cmd", "--list-all").Output()
		_ = os.MkdirAll(stateDir, 0o755)
		_ = os.WriteFile(filepath.Join(stateDir, "firewall.firewalld.bak"), snap, 0o600)
		if cmdOut, err := exec.Command("systemctl", "stop", "firewalld").CombinedOutput(); err != nil {
			return false, "停止 firewalld 失败: " + strings.TrimSpace(string(cmdOut))
		}
		_ = exec.Command("systemctl", "disable", "firewalld").Run()
		report = append(report, "已停止并禁用 firewalld（原状态备份到 "+filepath.Join(stateDir, "firewall.firewalld.bak")+"）")
	}

	status := firewallRunner().Status(runner.StatusOpts{})
	conflict, _ := status["conflict"].(bool)
	detail, _ := status["conflictDetail"].(string)
	if conflict && !force {
		prefix := ""
		if len(report) > 0 {
			prefix = strings.Join(report, "\n") + "\n"
		}
		return false, prefix + "仍存在冲突：" + detail + "。请手动清理，或勾选「强制接管」继续（放行规则可能被系统规则覆盖）"
	}
	if len(report) == 0 {
		report = append(report, "未发现生效中的 ufw/firewalld，无需接管")
	}
	return true, strings.Join(report, "\n")
}

func firewallPanicCmd(_ map[string]any) (bool, string) {
	fwMu.Lock()
	defer fwMu.Unlock()
	msg, err := firewallRunner().Panic()
	if err != nil {
		return false, msg + err.Error()
	}
	return true, msg
}

// ---- 状态 ----

func firewallStatusJSON() string {
	b, _ := json.Marshal(firewallRunner().Status(runner.StatusOpts{}))
	return string(b)
}

// restoreFirewallOnBoot 在连接面板前恢复本机已确认规则；未确认变更先回滚。
func restoreFirewallOnBoot() {
	// 升级兼容：旧版状态文件为 firewall.json，新文件不存在时直接丢弃旧状态，
	// 由面板侧迁移标记强制重新下发（旧表先保留，避免升级瞬间门户大开）。
	if _, err := os.Stat(fwStatePath); err != nil {
		if _, oldErr := os.Stat(stateDir + "/firewall.json"); oldErr == nil {
			_ = os.Rename(stateDir+"/firewall.json", stateDir+"/firewall.json.bak")
			logf("检测到旧版防火墙状态，已备份为 firewall.json.bak；请到面板重新应用一次规则")
		}
	}
	firewallRunner().RestoreOnBoot()
}

// listBans 当前封禁集合（防御页/状态展示）。
func listBans() []banItem {
	status := firewallRunner().Status(runner.StatusOpts{})
	raw, _ := status["bans"].([]map[string]any)
	out := make([]banItem, 0, len(raw))
	for _, item := range raw {
		out = append(out, banItem{IP: str(item["ip"]), Expires: str(item["expires"])})
	}
	return out
}

func fwBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x == "1" || strings.EqualFold(x, "true")
	case float64:
		return x != 0
	case int:
		return x != 0
	}
	return false
}

// firewallCLI 本机应急入口：zjagent firewall status|panic。
func firewallCLI() {
	if len(os.Args) < 3 {
		fmt.Println("用法: zjagent firewall <status|panic>")
		return
	}
	switch os.Args[2] {
	case "status":
		fmt.Println(firewallStatusJSON())
	case "panic":
		ok, msg := firewallPanicCmd(nil)
		fmt.Println(msg)
		if !ok {
			os.Exit(1)
		}
	default:
		fmt.Println("未知子命令: " + os.Args[2])
		os.Exit(1)
	}
}
