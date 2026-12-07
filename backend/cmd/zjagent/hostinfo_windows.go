//go:build windows

package main

import (
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/sys/windows/registry"
)

func platformOSInfo() (name, version, kernel, device string) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows NT\CurrentVersion`, registry.QUERY_VALUE)
	if err == nil {
		defer k.Close()
		product, _, _ := k.GetStringValue("ProductName")
		display, _, _ := k.GetStringValue("DisplayVersion")
		build, _, _ := k.GetStringValue("CurrentBuildNumber")
		ubr, _, _ := k.GetIntegerValue("UBR")

		// Windows 11 的注册表 ProductName 长期仍写 "Windows 10"，按 build 22000 校正。
		if buildNo, _ := strconv.Atoi(build); buildNo >= 22000 {
			product = strings.ReplaceAll(product, "Windows 10", "Windows 11")
		}
		name = strings.TrimSpace(product)
		version = strings.TrimSpace(display)
		if build != "" {
			v := build
			if ubr > 0 {
				v += fmt.Sprintf(".%d", ubr)
			}
			if version == "" {
				version = v
			} else {
				version += " (" + v + ")"
			}
		}
		kernel = build
	}

	if b, err := registry.OpenKey(registry.LOCAL_MACHINE, `HARDWARE\DESCRIPTION\System\BIOS`, registry.QUERY_VALUE); err == nil {
		defer b.Close()
		maker, _, _ := b.GetStringValue("SystemManufacturer")
		model, _, _ := b.GetStringValue("SystemProductName")
		device = strings.TrimSpace(strings.TrimSpace(maker) + " " + strings.TrimSpace(model))
	}
	return name, version, kernel, device
}
