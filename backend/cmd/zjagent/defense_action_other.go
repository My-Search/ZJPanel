//go:build !linux

package main

func defenseActionCmd(map[string]any) (bool, string) { return false, "unsupported: required=linux" }
