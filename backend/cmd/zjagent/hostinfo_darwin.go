//go:build darwin

package main

import (
	"strings"

	"zjpanel/backend/internal/pkg"
)

func platformOSInfo() (name, version, kernel, device string) {
	name = shOut("sw_vers", "-productName")
	if name == "" {
		name = "macOS"
	}
	version = shOut("sw_vers", "-productVersion")
	if build := shOut("sw_vers", "-buildVersion"); build != "" {
		version = strings.TrimSpace(version + " (" + build + ")")
	}
	kernel = shOut("sysctl", "-n", "kern.osrelease")
	device = shOut("sysctl", "-n", "hw.model")
	return name, version, kernel, device
}

func shOut(name string, args ...string) string {
	b, err := pkg.Command(name, args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
