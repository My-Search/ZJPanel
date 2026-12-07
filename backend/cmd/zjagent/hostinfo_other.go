//go:build !linux && !darwin && !windows

package main

func platformOSInfo() (name, version, kernel, device string) { return "", "", "", "" }
