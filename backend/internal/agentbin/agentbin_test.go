package agentbin

import (
	"os"
	"path/filepath"
	"testing"

	"zjpanel/backend/internal/pkg"
)

func TestFileNameAndValidTarget(t *testing.T) {
	if got := FileName("windows", "amd64"); got != "zjagent-windows-amd64.exe" {
		t.Fatalf("FileName=%q", got)
	}
	if got := FileName("darwin", "arm64"); got != "zjagent-darwin-arm64" {
		t.Fatalf("FileName=%q", got)
	}
	for _, c := range [][2]string{{"linux", "amd64"}, {"darwin", "arm64"}, {"windows", "amd64"}} {
		if !ValidTarget(c[0], c[1]) {
			t.Fatalf("ValidTarget(%s,%s) 应为 true", c[0], c[1])
		}
	}
	if ValidTarget("plan9", "amd64") || ValidTarget("linux", "386") {
		t.Fatal("非法平台不应通过")
	}
}

func TestExternalFallback(t *testing.T) {
	cfg := &pkg.Config{AppDir: t.TempDir(), DataDir: t.TempDir()}
	name := FileName("windows", "arm64")
	p := filepath.Join(cfg.DataDir, "agent", name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	want := []byte("fake-agent-binary")
	if err := os.WriteFile(p, want, 0o644); err != nil {
		t.Fatal(err)
	}
	bin, err := Get(cfg, "windows", "arm64")
	if err != nil {
		t.Fatal(err)
	}
	if string(bin.Data) != string(want) || bin.Name != name || len(bin.SHA256) != 64 {
		t.Fatalf("外部回退结果异常: %+v", bin)
	}
	sha, size, ok := SHA(cfg, "windows", "arm64")
	if !ok || sha != bin.SHA256 || size != int64(len(want)) {
		t.Fatalf("SHA 元数据异常: sha=%s size=%d ok=%v", sha, size, ok)
	}
}
