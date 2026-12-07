//go:build linux

package main

import (
	"os"
	"strings"
)

func platformOSInfo() (name, version, kernel, device string) {
	for _, p := range []string{"/etc/os-release", "/usr/lib/os-release"} {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		vals := map[string]string{}
		for _, line := range strings.Split(string(b), "\n") {
			k, v, ok := strings.Cut(line, "=")
			if !ok || strings.HasPrefix(line, "#") {
				continue
			}
			vals[k] = strings.Trim(strings.TrimSpace(v), `"'`)
		}
		name = vals["PRETTY_NAME"]
		if name == "" {
			name = strings.TrimSpace(vals["NAME"] + " " + vals["VERSION"])
		}
		if name == "" {
			name = vals["ID"]
		}
		version = vals["VERSION_ID"]
		break
	}
	if b, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil {
		kernel = strings.TrimSpace(string(b))
	}
	if b, err := os.ReadFile("/sys/devices/virtual/dmi/id/sys_vendor"); err == nil {
		device = strings.TrimSpace(string(b))
	}
	if b, err := os.ReadFile("/sys/devices/virtual/dmi/id/product_name"); err == nil {
		if p := strings.TrimSpace(string(b)); p != "" {
			device = strings.TrimSpace(device + " " + p)
		}
	}
	return strings.TrimSpace(name), strings.TrimSpace(version), kernel, strings.TrimSpace(device)
}
