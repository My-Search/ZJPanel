package fsops

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// Compress 把 paths 打包为 zip 或 targz 写入 dest（纯 Go 跨平台，不依赖外部 tar/zip 命令）。
func Compress(paths []string, format, dest string, roots []string) error {
	if len(paths) == 0 {
		return errors.New("未指定要压缩的路径")
	}
	srcs := make([]string, 0, len(paths))
	for _, p := range paths {
		c, err := guard(p, false, roots)
		if err != nil {
			return err
		}
		srcs = append(srcs, c)
	}
	dst, err := guard(dest, true, roots)
	if err != nil {
		return err
	}
	// 防止压缩包把自身包含进去导致无限增长/报错
	filtered := srcs[:0]
	for _, s := range srcs {
		if filepath.Clean(s) != dst {
			filtered = append(filtered, s)
		}
	}
	if len(filtered) == 0 {
		return errors.New("压缩源不能只有压缩包自身")
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".zjfs-arc-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	switch strings.ToLower(format) {
	case "zip":
		err = writeZip(tmp, filtered)
	case "targz":
		var gz *gzip.Writer
		gz = gzip.NewWriter(tmp)
		err = writeTar(gz, filtered)
		if cerr := gz.Close(); err == nil {
			err = cerr
		}
	default:
		tmp.Close()
		return fmt.Errorf("不支持的压缩格式: %s", format)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmpName, dst)
}

// archiveName 把本机相对路径转为压缩包内的正斜杠路径。
func archiveName(rel string) string {
	return strings.ReplaceAll(rel, `\`, "/")
}

func writeZip(w io.Writer, srcs []string) error {
	zw := zip.NewWriter(w)
	for _, src := range srcs {
		rel := filepath.Base(src)
		if err := addToZip(zw, src, archiveName(rel)); err != nil {
			_ = zw.Close()
			return err
		}
	}
	return zw.Close()
}

func addToZip(zw *zip.Writer, src, rel string) error {
	st, err := os.Lstat(src)
	if err != nil {
		return err
	}
	// 跳过符号链接等特殊文件，避免把压缩包做成指向系统任意路径的陷阱
	if !st.IsDir() && !st.Mode().IsRegular() {
		return nil
	}
	if st.IsDir() {
		des, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		if len(des) == 0 {
			_, err = zw.Create(rel + "/")
			return err
		}
		for _, de := range des {
			childRel := path.Join(rel, de.Name())
			if err := addToZip(zw, filepath.Join(src, de.Name()), childRel); err != nil {
				return err
			}
		}
		return nil
	}
	hdr := &zip.FileHeader{Name: rel, Modified: st.ModTime()}
	hdr.SetMode(st.Mode().Perm())
	zf, err := zw.CreateHeader(hdr)
	if err != nil {
		return err
	}
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(zf, f)
	return err
}

func writeTar(w io.Writer, srcs []string) error {
	tw := tar.NewWriter(w)
	for _, src := range srcs {
		rel := archiveName(filepath.Base(src))
		if err := addToTar(tw, src, rel); err != nil {
			_ = tw.Close()
			return err
		}
	}
	return tw.Close()
}

func addToTar(tw *tar.Writer, src, rel string) error {
	st, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if !st.IsDir() && !st.Mode().IsRegular() {
		return nil
	}
	hdr := &tar.Header{Name: rel, ModTime: st.ModTime(), Mode: int64(st.Mode().Perm())}
	if st.IsDir() {
		hdr.Typeflag = tar.TypeDir
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		des, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, de := range des {
			if err := addToTar(tw, filepath.Join(src, de.Name()), path.Join(rel, de.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	hdr.Typeflag = tar.TypeReg
	hdr.Size = st.Size()
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(tw, f)
	return err
}

// Decompress 解压 .zip / .tar.gz / .tgz 到 destDir（防路径穿越与特殊文件）。
func Decompress(src, destDir string, roots []string) error {
	s, err := guard(src, false, roots)
	if err != nil {
		return err
	}
	dst, err := guard(destDir, true, roots)
	if err != nil {
		return err
	}
	name := strings.ToLower(filepath.Base(s))
	switch {
	case strings.HasSuffix(name, ".zip"):
		return unzipFile(s, dst)
	case strings.HasSuffix(name, ".tar.gz"), strings.HasSuffix(name, ".tgz"):
		return untargzFile(s, dst)
	default:
		return fmt.Errorf("不支持的解压格式: %s（支持 .zip / .tar.gz / .tgz）", name)
	}
}

// safeJoin 校验解压目标必须仍在 destDir 内（同时拦截绝对路径与盘符逃逸）。
func safeJoin(destDir, name string) (string, error) {
	// 压缩包内统一正斜杠；同时替换反斜杠防 Windows 下反斜杠路径穿越
	n := strings.ReplaceAll(name, `\`, "/")
	if path.IsAbs(n) || strings.HasPrefix(n, "/") {
		return "", fmt.Errorf("解压条目路径越界: %s", name)
	}
	target := filepath.Join(destDir, filepath.FromSlash(n))
	if !pathWithin(destDir, target) {
		return "", fmt.Errorf("解压条目路径越界: %s", name)
	}
	// 防已存在的符号链接目录把后续文件写穿到目标目录之外
	realBase, err := filepath.EvalSymlinks(destDir)
	if err == nil {
		probe := target
		for {
			if realP, e := filepath.EvalSymlinks(probe); e == nil {
				if !pathWithin(realBase, realP) {
					return "", fmt.Errorf("解压条目经符号链接越界: %s", name)
				}
				break
			}
			next := filepath.Dir(probe)
			if next == probe {
				break
			}
			probe = next
		}
	}
	return target, nil
}

func pathWithin(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func unzipFile(src, destDir string) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	zr, err := zip.NewReader(f, st.Size())
	if err != nil {
		return fmt.Errorf("打开 zip 失败: %w", err)
	}
	for _, zf := range zr.File {
		target, err := safeJoin(destDir, zf.Name)
		if err != nil {
			return err
		}
		mode := zf.Mode()
		if mode&os.ModeSymlink != 0 {
			continue // 不解压符号链接
		}
		if zf.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		mtime := zf.ModTime()
		if mtime.IsZero() {
			mtime = time.Now()
		}
		if err := writeExtracted(target, mtime, mode.Perm(), func(w io.Writer) error {
			rc, e := zf.Open()
			if e != nil {
				return e
			}
			defer rc.Close()
			_, e = io.Copy(w, rc)
			return e
		}); err != nil {
			return err
		}
	}
	return nil
}

func untargzFile(src, destDir string) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("打开 tar.gz 失败: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, rerr := tr.Next()
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return nil
			}
			return fmt.Errorf("读取 tar 失败: %w", rerr)
		}
		target, err := safeJoin(destDir, hdr.Name)
		if err != nil {
			return err
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			mtime := hdr.ModTime
			if mtime.IsZero() {
				mtime = time.Now()
			}
			if err := writeExtracted(target, mtime, os.FileMode(hdr.Mode), func(w io.Writer) error {
				_, e := io.Copy(w, tr)
				return e
			}); err != nil {
				return err
			}
		}
	}
}

func writeExtracted(target string, mtime time.Time, mode os.FileMode, fill func(io.Writer) error) error {
	if fi, err := os.Lstat(target); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return errors.New("拒绝覆盖符号链接")
	}
	wf, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if err := fill(wf); err != nil {
		wf.Close()
		return err
	}
	if err := wf.Close(); err != nil {
		return err
	}
	_ = os.Chtimes(target, mtime, mtime)
	if mode != 0 {
		_ = os.Chmod(target, mode.Perm())
	}
	return nil
}
