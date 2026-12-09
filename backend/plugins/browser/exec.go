package browser

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"zjpanel/backend/internal/i18n"
)

// findExecutable 定位本机可用的 Chromium 系浏览器。
// 顺序：插件设置 → 环境变量 → PATH 常见命令名 → 平台固定安装位置。
// 容器镜像由 Dockerfile 安装 chromium（/usr/bin/chromium），开发机则自动找
// Chrome/Edge，避免"必须再装一个浏览器"。
func findExecutable(custom string) (string, error) {
	custom = strings.TrimSpace(custom)
	if custom == "" {
		custom = strings.TrimSpace(os.Getenv("ZJPANEL_BROWSER_EXECUTABLE"))
	}
	if custom != "" {
		if p, ok := resolveCandidate(custom); ok {
			return p, nil
		}
		return "", i18n.E("plugin.browser.error.executable_not_found", map[string]any{"path": custom})
	}
	for _, c := range executableCandidates() {
		if p, ok := resolveCandidate(c); ok {
			return p, nil
		}
	}
	return "", i18n.E("plugin.browser.error.executable_missing", nil)
}

func resolveCandidate(c string) (string, bool) {
	if strings.ContainsAny(c, `/\`) || filepath.IsAbs(c) {
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() {
			return c, true
		}
		return "", false
	}
	if p, err := exec.LookPath(c); err == nil {
		return p, true
	}
	return "", false
}

func executableCandidates() []string {
	cands := []string{
		"chromium", "chromium-browser", "chromium-freeworld",
		"google-chrome", "google-chrome-stable", "google-chrome-beta",
		"chrome", "chrome.exe", "microsoft-edge", "msedge", "msedge.exe",
	}
	if runtime.GOOS == "windows" {
		programFiles := os.Getenv("ProgramFiles")
		programFilesX86 := os.Getenv("ProgramFiles(x86)")
		localApp := os.Getenv("LOCALAPPDATA")
		for _, base := range []string{programFiles, programFilesX86} {
			if base == "" {
				continue
			}
			cands = append(cands,
				filepath.Join(base, `Google\Chrome\Application\chrome.exe`),
				filepath.Join(base, `Microsoft\Edge\Application\msedge.exe`),
				filepath.Join(base, `Chromium\Application\chrome.exe`),
			)
		}
		if localApp != "" {
			cands = append(cands,
				filepath.Join(localApp, `Google\Chrome\Application\chrome.exe`),
				filepath.Join(localApp, `Microsoft\Edge\Application\msedge.exe`),
				filepath.Join(localApp, `Chromium\Application\chrome.exe`),
			)
		}
	}
	if runtime.GOOS == "darwin" {
		home, _ := os.UserHomeDir()
		cands = append(cands,
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
		)
		if home != "" {
			cands = append(cands,
				filepath.Join(home, "Applications/Chromium.app/Contents/MacOS/Chromium"),
				filepath.Join(home, "Applications/Google Chrome.app/Contents/MacOS/Google Chrome"),
			)
		}
	}
	if runtime.GOOS == "linux" {
		cands = append(cands,
			"/usr/bin/chromium", "/usr/bin/chromium-browser",
			"/usr/bin/google-chrome", "/usr/bin/google-chrome-stable",
			"/snap/bin/chromium", "/usr/local/bin/chrome",
		)
	}
	return cands
}
