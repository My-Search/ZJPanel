// Package agentbin 解析面板内置/外置的 zjagent 二进制。
//
// 查找顺序：嵌入的 gzip（构建期 scripts/build-agents.sh 生成）→ AppDir/agent
// → DataDir/agent → 旧版 zjagent-linux-<arch>。嵌入优先，避免挂载的 /data 旧文件
// 遮蔽面板升级后自带的新 Agent。运行时绝不从 GitHub 下载 Agent。
package agentbin

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"zjpanel/backend/internal/buildinfo"
	"zjpanel/backend/internal/pkg"
)

// Binary 一份可直接下发的 Agent 二进制。
type Binary struct {
	Name    string
	GOOS    string
	GOARCH  string
	Version string
	Data    []byte
	SHA256  string
}

type meta struct {
	size int64
	sha  string
}

var metaCache sync.Map // "goos/arch" -> meta

// FileName 统一命名：Windows 带 .exe。
func FileName(goos, arch string) string {
	n := "zjagent-" + goos + "-" + arch
	if goos == "windows" {
		n += ".exe"
	}
	return n
}

func ValidTarget(goos, arch string) bool {
	switch goos {
	case "linux", "darwin", "windows":
	default:
		return false
	}
	switch arch {
	case "amd64", "arm64":
		return true
	}
	return false
}

// Get 读取指定平台 Agent。嵌入不存在时回退到磁盘目录（开发/运维手工放置）。
func Get(cfg *pkg.Config, goos, arch string) (*Binary, error) {
	if !ValidTarget(goos, arch) {
		return nil, fmt.Errorf("不支持的平台: %s/%s", goos, arch)
	}
	name := FileName(goos, arch)
	// 1) 嵌入 gzip
	if gz, err := distFS.ReadFile("bin/" + name + ".gz"); err == nil {
		data, derr := gunzip(gz)
		if derr != nil {
			return nil, fmt.Errorf("解压内置 Agent %s 失败: %w", name, derr)
		}
		sum := sha256.Sum256(data)
		return &Binary{
			Name: name, GOOS: goos, GOARCH: arch, Version: buildinfo.Version,
			Data: data, SHA256: hex.EncodeToString(sum[:]),
		}, nil
	}
	// 2) 外部目录
	if p := externalPath(cfg, goos, arch); p != "" {
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		return &Binary{
			Name: name, GOOS: goos, GOARCH: arch, Version: buildinfo.Version,
			Data: data, SHA256: hex.EncodeToString(sum[:]),
		}, nil
	}
	return nil, fmt.Errorf("该平台 Agent 未内置（%s），请在构建时运行 scripts/build-agents.sh，或把 %s 放到 AppDir/agent 或 DataDir/agent", name, name)
}

// SHA 只计算摘要/大小（用于升级指令与安装脚本），嵌入文件首次解压后缓存元数据。
func SHA(cfg *pkg.Config, goos, arch string) (string, int64, bool) {
	if !ValidTarget(goos, arch) {
		return "", 0, false
	}
	key := goos + "/" + arch
	if v, ok := metaCache.Load(key); ok {
		m := v.(meta)
		return m.sha, m.size, true
	}
	name := FileName(goos, arch)
	if gz, err := distFS.ReadFile("bin/" + name + ".gz"); err == nil {
		data, derr := gunzip(gz)
		if derr == nil {
			sum := sha256.Sum256(data)
			m := meta{size: int64(len(data)), sha: hex.EncodeToString(sum[:])}
			metaCache.Store(key, m)
			return m.sha, m.size, true
		}
	}
	if p := externalPath(cfg, goos, arch); p != "" {
		data, err := os.ReadFile(p)
		if err == nil {
			sum := sha256.Sum256(data)
			m := meta{size: int64(len(data)), sha: hex.EncodeToString(sum[:])}
			return m.sha, m.size, true
		}
	}
	return "", 0, false
}

// List 当前可下发的平台（嵌入 + 外部）。
func List(cfg *pkg.Config) []string {
	seen := map[string]bool{}
	out := []string{}
	entries, _ := distFS.ReadDir("bin")
	for _, e := range entries {
		n := e.Name()
		if !strings.HasSuffix(n, ".gz") {
			continue
		}
		base := strings.TrimSuffix(n, ".gz")
		base = strings.TrimSuffix(base, ".exe")
		parts := strings.Split(base, "-")
		if len(parts) != 3 || parts[0] != "zjagent" {
			continue
		}
		key := parts[1] + "/" + parts[2]
		if !seen[key] {
			seen[key] = true
			out = append(out, key)
		}
	}
	for _, t := range []string{"linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64", "windows/amd64", "windows/arm64"} {
		if seen[t] {
			continue
		}
		goos, arch, _ := strings.Cut(t, "/")
		if p := externalPath(cfg, goos, arch); p != "" {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

func externalPath(cfg *pkg.Config, goos, arch string) string {
	if cfg == nil {
		return ""
	}
	name := FileName(goos, arch)
	dirs := []string{filepath.Join(cfg.AppDir, "agent"), filepath.Join(cfg.DataDir, "agent")}
	for _, d := range dirs {
		p := filepath.Join(d, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	// 兼容旧版固定命名（只可能是 Linux）。
	if goos == "linux" {
		for _, d := range dirs {
			p := filepath.Join(d, "zjagent-linux-"+arch)
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p
			}
		}
	}
	return ""
}

func gunzip(b []byte) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, zr); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
