// Package fsops 在文件所在主机本机执行的文件管理操作（供 Agent 的 fs_manage 指令调用）。
//
// 与 internal/sftp（远端 SFTP 协议客户端）不同，这里直接使用 os/filepath 操作本机文件系统，
// 因此天然不依赖 SSH 密码/密钥，且 Windows 盘符、权限、分隔符都由目标机自身语义处理。
// JSON 返回结构对齐 internal/sftp，使前端文件面板在两种通道下无需区分字段。
package fsops

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"zjpanel/backend/internal/fsbrowse"
)

// 文本编辑单文件上限与 internal/sftp 读取上限保持一致：读/写均为 2MB，确保控制 WS 内安全传输。
const (
	maxReadBytes   = 2 << 20
	maxWriteBytes  = 2 << 20
	binaryProbe    = 8 << 10
	maxListEntries = 2000
)

// Entry 文件/目录元信息（字段与 sftp.Entry 一致）。
type Entry struct {
	Name    string    `json:"name"`
	Size    int64     `json:"size"`
	Perm    string    `json:"perm"`
	Mode    string    `json:"mode"`
	ModTime time.Time `json:"modTime"`
	IsDir   bool      `json:"isDir"`
}

// ListResult 目录列表结果（额外携带 path/parent/roots/sep 供跨平台前端导航）。
type ListResult struct {
	Path      string   `json:"path"`
	Parent    string   `json:"parent"`
	Roots     []string `json:"roots"`
	Sep       string   `json:"sep"`
	Entries   []Entry  `json:"entries"`
	Truncated bool     `json:"truncated,omitempty"`
}

// ReadResult 文本读取结果（字段与 sftp.ReadResult 一致）。
type ReadResult struct {
	Binary    bool   `json:"binary"`
	Content   string `json:"content"`
	Size      int64  `json:"size"`
	Truncated bool   `json:"truncated"`
}

func rootsList(roots []string) []string {
	if len(roots) > 0 {
		out := make([]string, 0, len(roots))
		for _, r := range roots {
			if r = strings.TrimSpace(r); r != "" {
				out = append(out, filepath.Clean(r))
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return fsbrowse.Roots()
}

// cleanAbs 清洗本机绝对路径并校验非空。
func cleanAbs(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", errors.New("路径不能为空")
	}
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("必须使用绝对路径: %s", p)
	}
	return filepath.Clean(p), nil
}

// withinRoots 校验路径（解析已存在的符号链接）是否落在允许的 fileRoots 内。
func withinRoots(p string, roots []string) bool {
	check := evalExisting(p)
	for _, root := range roots {
		root = evalExisting(filepath.Clean(strings.TrimSpace(root)))
		if root == "." || root == "" {
			continue
		}
		rel, err := filepath.Rel(root, check)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func evalExisting(p string) string {
	if v, err := filepath.EvalSymlinks(p); err == nil {
		return v
	}
	// 路径本身尚不存在（新建文件/目录/重命名目标）：尽量解析父目录再拼回基名
	parent := filepath.Dir(p)
	if parent != p {
		if pe, err := filepath.EvalSymlinks(parent); err == nil {
			return filepath.Join(pe, filepath.Base(p))
		}
	}
	return p
}

// guard 校验绝对路径与 fileRoots 约束；forWrite 额外要求父目录也在允许范围内。
// 注意：只有调用方配置了非空 roots（Agent 的 fileRoots）才限制路径范围；
// 未配置 roots 表示不限制可访问目录（rootsList 的盘符列表只用于前端起点展示）。
func guard(p string, forWrite bool, roots []string) (string, error) {
	clean, err := cleanAbs(p)
	if err != nil {
		return "", err
	}
	if len(roots) > 0 {
		check := clean
		if forWrite {
			check = filepath.Dir(clean)
		}
		if !withinRoots(check, roots) {
			return "", errors.New("路径不在允许的文件根目录内")
		}
	}
	return clean, nil
}

// guardRemove 删除专用：除 fileRoots 外，禁止删除文件系统根目录或允许根本身。
func guardRemove(p string, roots []string) (string, error) {
	clean, err := guard(p, false, roots)
	if err != nil {
		return "", err
	}
	parent := filepath.Dir(clean)
	if parent == clean {
		return "", errors.New("拒绝删除根目录")
	}
	for _, r := range roots {
		r = strings.TrimSpace(r)
		if r != "" && clean == filepath.Clean(r) {
			return "", fmt.Errorf("拒绝删除文件根目录本身: %s", r)
		}
	}
	return clean, nil
}

func toEntry(fi os.FileInfo) Entry {
	return Entry{
		Name:    fi.Name(),
		Size:    fi.Size(),
		Perm:    fmt.Sprintf("%04o", uint32(fi.Mode().Perm())),
		Mode:    fi.Mode().String(),
		ModTime: fi.ModTime(),
		IsDir:   fi.IsDir(),
	}
}

// ListRoots 返回起点（盘符或配置的 fileRoots）列表，Path 为空表示处于起点选择视图。
func ListRoots(roots []string) (*ListResult, error) {
	starts := rootsList(roots)
	entries := make([]Entry, 0, len(starts))
	for _, r := range starts {
		st, err := os.Stat(r)
		if err != nil || !st.IsDir() {
			continue
		}
		e := toEntry(st)
		e.Name = r
		entries = append(entries, e)
	}
	return &ListResult{Path: "", Parent: "", Roots: starts, Sep: string(os.PathSeparator), Entries: entries}, nil
}

// List 列出目录内容。dir 为空时展开第一个默认起点（Unix 为 "/"，Windows 为首个盘符或 fileRoots[0]）。
func List(dir string, roots []string) (*ListResult, error) {
	starts := rootsList(roots)
	if strings.TrimSpace(dir) == "" {
		dir = starts[0]
	}
	clean, err := guard(dir, false, starts)
	if err != nil {
		return nil, err
	}
	fis, err := os.ReadDir(clean)
	if err != nil {
		return nil, fmt.Errorf("无法读取目录: %w", err)
	}
	out := make([]Entry, 0, len(fis))
	truncated := false
	for _, de := range fis {
		if len(out) >= maxListEntries {
			truncated = true
			break
		}
		// 用 Lstat 与目录列表惯例一致：符号链接显示为链接自身而非误标目录大小
		fi, err := os.Lstat(filepath.Join(clean, de.Name()))
		if err != nil {
			continue
		}
		out = append(out, toEntry(fi))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return out[i].Name < out[j].Name
	})
	parent := filepath.Dir(clean)
	if parent == clean {
		parent = ""
	} else if len(starts) > 1 && !withinRoots(parent, starts) {
		parent = ""
	}
	return &ListResult{
		Path: clean, Parent: parent, Roots: starts,
		Sep: string(os.PathSeparator), Entries: out, Truncated: truncated,
	}, nil
}

// Stat 查询单个路径元信息（跟随符号链接，与 sftp.Stat 一致）。
func Stat(p string, roots []string) (*Entry, error) {
	clean, err := guard(p, false, roots)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(clean)
	if err != nil {
		return nil, err
	}
	e := toEntry(st)
	return &e, nil
}

// Read 读取文本文件：上限 2MB（超出截断），前 8KB 含 NUL 判定为二进制不返回正文。
func Read(p string, roots []string) (*ReadResult, error) {
	clean, err := guard(p, false, roots)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(clean)
	if err != nil {
		return nil, err
	}
	if st.IsDir() {
		return nil, errors.New("目标是目录")
	}
	f, err := os.Open(clean)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxReadBytes+1))
	if err != nil {
		return nil, err
	}
	probe := data
	if len(probe) > binaryProbe {
		probe = probe[:binaryProbe]
	}
	if bytes.IndexByte(probe, 0) >= 0 {
		return &ReadResult{Binary: true, Size: st.Size()}, nil
	}
	if len(data) > maxReadBytes {
		data = data[:maxReadBytes]
	}
	return &ReadResult{Content: string(data), Size: st.Size(), Truncated: st.Size() > int64(len(data))}, nil
}

// Write 覆盖写入文本内容：拒绝通过符号链接写入，保留已有权限，先写临时文件再原子替换。
func Write(p, content string, roots []string) error {
	if len(content) > maxWriteBytes {
		return fmt.Errorf("内容超过 %dMB 写入上限", maxWriteBytes>>20)
	}
	clean, err := guard(p, true, roots)
	if err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	if fi, err := os.Lstat(clean); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return errors.New("拒绝通过符号链接写入文件")
		}
		if fi.IsDir() {
			return errors.New("目标是目录")
		}
		mode = fi.Mode().Perm()
	}
	dir := filepath.Dir(clean)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".zjfs-write-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := io.WriteString(tmp, content); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, clean)
}

// Mkdir 递归创建目录。
func Mkdir(p string, roots []string) error {
	clean, err := guard(p, true, roots)
	if err != nil {
		return err
	}
	return os.MkdirAll(clean, 0o755)
}

// Touch 新建空文件；若文件已存在仅刷新修改时间，绝不截断已有内容。
func Touch(p string, roots []string) error {
	clean, err := guard(p, true, roots)
	if err != nil {
		return err
	}
	if fi, err := os.Lstat(clean); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return errors.New("拒绝操作符号链接")
		}
		if fi.IsDir() {
			return errors.New("目标是目录")
		}
		now := time.Now()
		return os.Chtimes(clean, now, now)
	}
	if err := os.MkdirAll(filepath.Dir(clean), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(clean, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	return f.Close()
}

// Rename 重命名/移动路径（from/to 都须在允许范围内）。
func Rename(from, to string, roots []string) error {
	src, err := guard(from, false, roots)
	if err != nil {
		return err
	}
	dst, err := guard(to, true, roots)
	if err != nil {
		return err
	}
	if src == dst {
		return nil
	}
	if st, err := os.Stat(dst); err == nil && st.IsDir() {
		return errors.New("目标已存在同名目录")
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.Rename(src, dst)
}

// Chmod 按八进制字符串设置权限（如 "0644"、"755"）。
func Chmod(p, mode string, roots []string) error {
	clean, err := guard(p, true, roots)
	if err != nil {
		return err
	}
	v, err := strconv.ParseUint(strings.TrimPrefix(strings.TrimSpace(mode), "0o"), 8, 32)
	if err != nil || v > 0o7777 {
		return fmt.Errorf("无效的权限: %s", mode)
	}
	return os.Chmod(clean, os.FileMode(uint32(v)))
}

// Delete 删除文件或目录（目录递归删除）。Lstat 判断类型，符号链接只删链接本身；
// 拒绝删除文件系统根目录与 fileRoots 根目录本身。
func Delete(paths []string, roots []string) error {
	if len(paths) == 0 {
		return errors.New("未指定要删除的路径")
	}
	cleans := make([]string, 0, len(paths))
	for _, p := range paths {
		c, err := guardRemove(p, roots)
		if err != nil {
			return err
		}
		cleans = append(cleans, c)
	}
	for _, c := range cleans {
		if err := os.RemoveAll(c); err != nil {
			return err
		}
	}
	return nil
}
