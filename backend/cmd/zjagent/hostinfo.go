package main

import (
	"os"
	"runtime"
	"strings"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/host"
)

// hostInfo 是 hello 上报给面板的系统信息快照。面板只做展示与能力判断，
// 不依赖这里的任何平台细节。
type hostInfo struct {
	OS          string
	Arch        string
	OSName      string
	OSVersion   string
	Kernel      string
	DeviceModel string
	CPUModel    string
	Cores       int
	Hostname    string
}

func collectHostInfo() hostInfo {
	h := hostInfo{OS: runtime.GOOS, Arch: runtime.GOARCH, Cores: runtime.NumCPU()}
	h.Hostname, _ = os.Hostname()

	name, ver, kernel, device := platformOSInfo()
	h.OSName, h.OSVersion, h.Kernel, h.DeviceModel = name, ver, kernel, device

	// 平台实现缺失的字段用 gopsutil 兜底（Linux/macOS/Windows 均可用）。
	if info, err := host.Info(); err == nil {
		if h.Kernel == "" {
			h.Kernel = info.KernelVersion
		}
		if h.OSName == "" {
			h.OSName = info.Platform
		}
		if h.OSVersion == "" {
			h.OSVersion = info.PlatformVersion
		}
		if h.OSName == "" {
			h.OSName = info.OS
		}
		if h.Hostname == "" {
			h.Hostname = info.Hostname
		}
	}
	if cpus, err := cpu.Info(); err == nil && len(cpus) > 0 {
		h.CPUModel = strings.TrimSpace(cpus[0].ModelName)
	}
	if n, err := cpu.Counts(true); err == nil && n > 0 {
		h.Cores = n
	}
	return h
}
