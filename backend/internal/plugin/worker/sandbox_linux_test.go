//go:build linux && (amd64 || arm64)

package worker

import (
	"errors"
	"os"
	"os/exec"
	"testing"

	"golang.org/x/sys/unix"
)

func TestWorkerKernelLimits(t *testing.T) {
	if os.Getenv("ZJP_TEST_SANDBOX") == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestWorkerKernelLimits$")
		cmd.Env = []string{"ZJP_TEST_SANDBOX=1"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return
	}
	if err := confine(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Open("/dev/null"); !errors.Is(err, unix.EPERM) {
		t.Fatalf("open: %v", err)
	}
	if _, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM, 0); !errors.Is(err, unix.EPERM) {
		t.Fatalf("socket: %v", err)
	}
	os.Exit(0)
}
