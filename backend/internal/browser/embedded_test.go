package browser

import (
	"archive/zip"
	"bytes"
	"io"
	"testing"
)

func TestExtensionZip(t *testing.T) {
	data, err := ExtensionZip()
	if err != nil {
		t.Fatalf("ExtensionZip: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("zip.NewReader: %v", err)
	}
	want := map[string]bool{"manifest.json": false, "background.js": false, "popup.html": false}
	for _, f := range zr.File {
		if _, ok := want[f.Name]; ok {
			want[f.Name] = true
		}
		if f.Name == "manifest.json" {
			rc, err := f.Open()
			if err != nil {
				t.Fatalf("open manifest: %v", err)
			}
			b, _ := io.ReadAll(rc)
			_ = rc.Close()
			if !bytes.Contains(b, []byte(`"manifest_version": 3`)) {
				t.Fatalf("manifest 不是 MV3: %s", b)
			}
		}
	}
	for name, found := range want {
		if !found {
			t.Fatalf("zip 缺少 %s", name)
		}
	}
}
