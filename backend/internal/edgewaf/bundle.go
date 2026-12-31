package edgewaf

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing/fstest"

	crs "github.com/corazawaf/coraza-coreruleset/v4"
)

var digestOK = regexp.MustCompile(`^[a-f0-9]{64}$`)

// 只允许本机管理员离线安装的、已核对发行方摘要的 CRS 包。面板不能上传 SecLang，
// 也不能指定外部下载地址。zip 不解压到宿主机，规则加载器只看见内存文件系统。
func rulesFS(dir, digest string) (fs.FS, error) {
	if digest == "" {
		return crs.FS, nil
	}
	if !digestOK.MatchString(digest) {
		return nil, ErrBundle
	}
	f, err := os.Open(filepath.Join(dir, "rules", digest+".zip"))
	if err != nil {
		return nil, ErrBundle
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 16<<20+1))
	if err != nil || len(b) > 16<<20 || fmt.Sprintf("%x", sha256.Sum256(b)) != digest {
		return nil, ErrBundle
	}
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil || len(z.File) > 4096 {
		return nil, ErrBundle
	}
	files := fstest.MapFS{}
	base, err := fs.ReadFile(crs.FS, "@coraza.conf-recommended")
	if err != nil {
		return nil, err
	}
	files["@coraza.conf-recommended"] = &fstest.MapFile{Data: base}
	left := 48 << 20
	for _, entry := range z.File {
		if entry.FileInfo().IsDir() {
			continue
		}
		if !entry.Mode().IsRegular() || !fs.ValidPath(entry.Name) {
			return nil, ErrBundle
		}
		name := entry.Name
		if !strings.HasPrefix(name, "rules/") && name != "crs-setup.conf.example" {
			_, name, _ = strings.Cut(name, "/")
		}
		switch {
		case name == "crs-setup.conf.example":
			name = "@" + name
		case strings.HasPrefix(name, "rules/"):
			name = "@owasp_crs/" + strings.TrimPrefix(name, "rules/")
		default:
			continue
		}
		if files[name] != nil || entry.UncompressedSize64 > uint64(left) {
			return nil, ErrBundle
		}
		r, err := entry.Open()
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(r, int64(left)+1))
		r.Close()
		left -= len(data)
		if err != nil || left < 0 {
			return nil, ErrBundle
		}
		files[name] = &fstest.MapFile{Data: data}
	}
	if files["@crs-setup.conf.example"] == nil || files["@owasp_crs/REQUEST-949-BLOCKING-EVALUATION.conf"] == nil {
		return nil, ErrBundle
	}
	return files, nil
}

func bundles(dir string) []string {
	out := []string{}
	entries, _ := os.ReadDir(filepath.Join(dir, "rules"))
	for _, e := range entries {
		if id, ok := strings.CutSuffix(e.Name(), ".zip"); ok && e.Type().IsRegular() && digestOK.MatchString(id) {
			out = append(out, id)
		}
	}
	return out
}
