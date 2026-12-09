package browser

import (
	"archive/zip"
	"bytes"
	"embed"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"sync"
)

// 浏览器扩展源码随面板二进制分发：面板「浏览器」页直接下载 zip 解压安装。
// 不引入前端构建链，扩展是纯 MV3 静态文件（manifest + ES module service worker）。
//
//go:embed all:extension
var extensionFS embed.FS

var (
	extZipOnce sync.Once
	extZipData []byte
	extZipErr  error
)

// ExtensionZip 生成并缓存扩展 zip（根目录即 manifest.json，解压后可直接“加载已解压的扩展程序”）。
func ExtensionZip() ([]byte, error) {
	extZipOnce.Do(func() {
		extZipData, extZipErr = buildExtensionZip()
	})
	if extZipErr != nil {
		return nil, extZipErr
	}
	return extZipData, nil
}

func buildExtensionZip() ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	err := fs.WalkDir(extensionFS, "extension", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		name := strings.TrimPrefix(p, "extension/")
		if name == "" || strings.HasPrefix(name, ".") {
			return nil
		}
		f, err := extensionFS.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		if _, err := io.Copy(w, f); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		_ = zw.Close()
		return nil, fmt.Errorf("打包浏览器扩展失败: %w", err)
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	if buf.Len() == 0 {
		return nil, fmt.Errorf("浏览器扩展资源为空")
	}
	return buf.Bytes(), nil
}
