//go:build !linux && !windows && !darwin

package tun

import "net/netip"

// Open 在不支持 TUN 的平台上直接报错，让上层给出明确提示而不是静默失败。
func Open(cfg Config) (Device, error) { return nil, ErrUnsupported }

// Configure 同上。
func Configure(name string, prefix netip.Prefix, mtu int) error { return ErrUnsupported }

// Cleanup 无操作。
func Cleanup(name string) {}
