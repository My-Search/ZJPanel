//go:build windows

package main

import (
	"bytes"
	"compress/gzip"
	"embed"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
)

// Wintun 驱动 DLL 随 Agent 二进制内嵌，运行前释放到 exe 同目录。
//
// 为什么内嵌：单文件分发。否则用户装完 Agent 还要手工把 wintun.dll 放到
// 安装目录，漏了就会在开隧道时报「加载 wintun.dll 失败」。
//
// 许可：Wintun 预编译 DLL 采用 WireGuard LLC 的 Prebuilt Binaries License，
// 允许随调用其 API 的软件分发（§3d），要求保留许可文本。LICENSE.txt 一并内嵌，
// 释放时同目录落盘。
//
//go:embed wintun/wintun-amd64.dll.gz wintun/wintun-arm64.dll.gz wintun/LICENSE.txt
var wintunFS embed.FS

// ensureWintunDLL 把当前架构的 wintun.dll 释放到 exe 同目录（已存在且大小一致则跳过）。
func ensureWintunDLL() error {
	arch := runtime.GOARCH
	if arch != "amd64" && arch != "arm64" {
		return fmt.Errorf("Wintun 不支持当前架构: %s", arch)
	}

	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("定位 Agent 可执行文件失败: %w", err)
	}
	dir := filepath.Dir(exe)
	target := filepath.Join(dir, "wintun.dll")

	gz, err := wintunFS.ReadFile("wintun/wintun-" + arch + ".dll.gz")
	if err != nil {
		return fmt.Errorf("内置 Wintun DLL 缺失（%s）: %w", arch, err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return fmt.Errorf("解压 Wintun DLL 失败: %w", err)
	}
	defer zr.Close()
	want, err := io.ReadAll(zr)
	if err != nil {
		return fmt.Errorf("读取 Wintun DLL 失败: %w", err)
	}

	// 已存在且大小一致：视为同一版本，不重复写（避免覆盖正在被加载的 DLL）。
	if st, err := os.Stat(target); err == nil && st.Size() == int64(len(want)) {
		return nil
	}

	// 先写临时文件再 rename：直接覆盖可能因 DLL 被加载而 access denied。
	tmp := target + ".new"
	if err := os.WriteFile(tmp, want, 0o644); err != nil {
		return fmt.Errorf("写入 Wintun DLL 失败（需要管理员权限）: %w", err)
	}
	// 旧文件可能正在使用：先删再改名，失败则保留临时文件并提示重启后生效。
	_ = os.Remove(target)
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("安装 Wintun DLL 失败（可能被占用，重启 Agent 后重试）: %w", err)
	}

	// 许可文本一并落盘（分发合规要求）。
	if lic, err := wintunFS.ReadFile("wintun/LICENSE.txt"); err == nil {
		_ = os.WriteFile(filepath.Join(dir, "wintun-LICENSE.txt"), lic, 0o644)
	}
	logf("已释放 Wintun 驱动: %s", target)
	return nil
}
