//go:build !windows

package worker

func guardProcess(int) (func(), error) { return func() {}, nil }
