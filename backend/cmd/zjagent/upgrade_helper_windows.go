//go:build windows

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"zjpanel/backend/internal/pkg"
)

// 升级链路：面板下发 upgrade → Agent 把新二进制落到暂存目录 → 派生本文件的
// 辅助进程（新二进制自己的 upgrade-helper 子命令）→ 辅助进程等父进程退出、
// 停服务、替换 exe、改 binPath、启动服务，最后把结果写成 JSON。
//
// 为什么不用 PowerShell：旧实现 `exec.Command("powershell.exe", ...)` 后
// `_ = cmd.Start()` 把启动失败吞掉了，辅助脚本没跑起来也会回「即将重启」，
// 面板只看到 Agent 还是旧版本、没有任何原因。换成自己的子进程后，
// 每一步失败都能落盘并随下次 hello 上报，面板能直接告诉用户失败在哪一环。

const upgradeResultFile = "upgrade-result.json"

// upgradeResult 升级结果，由辅助进程写盘，Agent 下次 hello 时一次性上报。
type upgradeResult struct {
	OK     bool   `json:"ok"`
	Target string `json:"target"`
	Error  string `json:"error,omitempty"`
	Time   string `json:"time"`
}

func writeUpgradeResult(res upgradeResult) {
	b, err := json.Marshal(res)
	if err != nil {
		return
	}
	_ = os.MkdirAll(stateDir, 0o755)
	_ = os.WriteFile(filepath.Join(stateDir, upgradeResultFile), b, 0o600)
}

// takeUpgradeResult 读取并删除上次升级结果（一次性上报，避免每次重连都发）。
func takeUpgradeResult() map[string]any {
	p := filepath.Join(stateDir, upgradeResultFile)
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	_ = os.Remove(p)
	var res upgradeResult
	if json.Unmarshal(b, &res) != nil {
		return nil
	}
	return map[string]any{"ok": res.OK, "target": res.Target, "error": res.Error, "time": res.Time}
}

// startUpgradeHelper 用暂存的新二进制自身派生辅助进程。
//
// DETACHED_PROCESS + 新进程组：父进程（服务）被停掉时不会连带杀掉它。
func startUpgradeHelper(staged, dst, conf, service string) error {
	// 统一走 pkg.Command（Windows 下已隐藏控制台窗口），再叠加脱离父进程的启动标志。
	cmd := pkg.Command(staged, "upgrade-helper",
		"--src", staged, "--dst", dst, "--config", conf, "--service", service,
		"--state-dir", stateDir)
	cmd.SysProcAttr.CreationFlags |= windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP
	cmd.Stdout, cmd.Stderr = nil, nil
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// cleanupUpgradeStage 清掉上次升级遗留的暂存文件（辅助进程跑完后自己删不掉
// 正在运行的 exe，只能等新版 Agent 起来再清）。
func cleanupUpgradeStage() {
	dir := filepath.Join(stateDir, "upgrade")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		_ = os.Remove(filepath.Join(dir, e.Name()))
	}
	_ = os.Remove(dir)
}

// runUpgradeHelper 辅助进程入口（由 Agent 的 upgrade 指令派生）。
func runUpgradeHelper(args []string) {
	src := flagValue(args, "--src")
	dst := flagValue(args, "--dst")
	conf := flagValue(args, "--config")
	service := flagValue(args, "--service")
	if service == "" {
		service = "zjagent"
	}
	if sd := flagValue(args, "--state-dir"); sd != "" {
		stateDir = sd // 结果文件必须写回 Agent 真正的状态目录
	}
	if conf == "" {
		conf = confPath
	}
	if src == "" || dst == "" {
		fmt.Println("缺少 --src/--dst")
		os.Exit(2)
	}

	report := func(stage string, err error) {
		msg := stage
		if err != nil {
			msg += ": " + err.Error()
		}
		writeUpgradeResult(upgradeResult{OK: false, Target: dst, Error: msg, Time: time.Now().Format(time.RFC3339)})
		fmt.Println(msg)
		os.Exit(1)
	}

	// 先等两秒让面板收到指令回执，再停服务（停服务会终止回执所在的父进程）。
	time.Sleep(2 * time.Second)

	m, err := mgr.Connect()
	if err != nil {
		report("连接服务管理器失败", err)
	}
	defer m.Disconnect()

	s, err := m.OpenService(service)
	if err != nil {
		report("打开服务失败", err)
	}
	defer s.Close()

	// 记录旧 binPath，启动新二进制失败时回滚到它。
	before, err := s.Config()
	if err != nil {
		report("读取服务配置失败", err)
	}
	oldBin := before.BinaryPathName

	if _, err := s.Control(svc.Stop); err != nil && !errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
		report("停止服务失败", err)
	}
	if err := waitServiceState(s, svc.Stopped, 60*time.Second); err != nil {
		report("等待服务停止超时", err)
	}

	// 旧进程已退出，文件锁应已释放；仍给足重试，防杀毒软件/索引服务短暂占用。
	if err := replaceWithRetry(src, dst, 30); err != nil {
		startOld(s, oldBin)
		report("替换二进制失败", err)
	}

	cfg := before
	cfg.BinaryPathName = fmt.Sprintf(`"%s" run --service --config "%s"`, dst, conf)
	cfg.StartType = mgr.StartAutomatic
	if err := s.UpdateConfig(cfg); err != nil {
		startOld(s, oldBin)
		report("更新服务 binPath 失败", err)
	}
	// 回读校验：sc 的引号解析在 PowerShell 下曾把路径截断成 C:\Program，
	// 这里直接比对，避免「配置成功但实际启动的是别的路径」。
	if got, err := s.Config(); err != nil || !strings.Contains(got.BinaryPathName, dst) {
		_ = s.UpdateConfig(before)
		startOld(s, oldBin)
		report("服务 binPath 校验失败", fmt.Errorf("实际为 %q", got.BinaryPathName))
	}

	if err := s.Start(); err != nil {
		_ = s.UpdateConfig(before)
		startOld(s, oldBin)
		report("启动新版本失败（已回滚旧版本）", err)
	}
	if err := waitServiceState(s, svc.Running, 30*time.Second); err != nil {
		_ = s.UpdateConfig(before)
		startOld(s, oldBin)
		report("等待服务启动超时（已回滚旧版本）", err)
	}

	_ = os.Remove(src)
	writeUpgradeResult(upgradeResult{OK: true, Target: dst, Time: time.Now().Format(time.RFC3339)})
}

// waitServiceState 轮询服务状态直到达到期望值或超时。
func waitServiceState(s *mgr.Service, want svc.State, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var last svc.State
	for {
		st, err := s.Query()
		if err == nil {
			last = st.State
			if st.State == want {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("当前状态 %d", last)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// startOld 尽力把旧版本拉起来，避免升级失败把主机留在离线状态。
func startOld(s *mgr.Service, oldBin string) {
	if strings.TrimSpace(oldBin) == "" {
		return
	}
	_ = s.Start()
}

// replaceWithRetry 复制 src 到 dst：先写临时文件再改名，避免半截文件覆盖可用版本。
func replaceWithRetry(src, dst string, tries int) error {
	tmp := dst + ".upgrading"
	var last error
	for i := 0; i < tries; i++ {
		last = func() error {
			if err := copyFile(src, tmp); err != nil {
				return err
			}
			if err := os.Rename(tmp, dst); err != nil {
				return err
			}
			return nil
		}()
		if last == nil {
			return nil
		}
		_ = os.Remove(tmp)
		time.Sleep(2 * time.Second)
	}
	return last
}
