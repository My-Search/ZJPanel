//go:build !linux

package main

import (
	"context"
	"os"
	"time"
)

func markOwner(st os.FileInfo) string { u, g := fileOwnerGroup(st); return u + ":" + g }

type fileWatch struct{}

func newFileWatch() *fileWatch         { return &fileWatch{} }
func (*fileWatch) close()              {}
func (*fileWatch) reset([]string) bool { return false }
func (*fileWatch) wait(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}
