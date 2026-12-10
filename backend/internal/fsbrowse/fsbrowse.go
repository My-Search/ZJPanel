// Package fsbrowse 只读目录浏览：面板本机路径选择与 Agent 主机路径选择共用一份实现。
//
// 只列目录与文件元信息，不读取文件内容；restrictRoots 非空时限制可浏览范围
// （Agent 配置 fileRoots 的场景，与文件传输的路径校验保持同一约束）。
package fsbrowse

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"zjpanel/backend/internal/paneltz"
)

// maxEntries 单次返回条目上限：超大目录（如 Windows 系统目录、容器 root）不应
// 把整个列表塞进一次 WS/HTTP 响应，超出部分标记 truncated 由前端提示。
const maxEntries = 2000

// Entry 目录条目元信息。Path 是完整路径（由所在主机按自身平台分隔符拼好），
// 前端跨平台选择器直接引用，不再自己拼接盘符/分隔符。
type Entry struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	IsDir   bool   `json:"isDir"`
	Size    int64  `json:"size"`
	ModTime string `json:"modTime"`
}

// Result 目录浏览结果。Parent 为空表示已到根；Roots 是可选起点
// （Windows 盘符或 Agent 配置的文件根目录），Sep 供前端拼接子路径。
// Exact 表示 Path 本身是已展开的目录；IsFile 表示 Path 是文件（此时 Entries 为空）；
// 两者都 false 时是「父目录 + Prefix 补全」。
type Result struct {
	Path      string   `json:"path"`
	Parent    string   `json:"parent"`
	Roots     []string `json:"roots"`
	Sep       string   `json:"sep"`
	Entries   []Entry  `json:"entries"`
	Truncated bool     `json:"truncated,omitempty"`
	Exact     bool     `json:"exact,omitempty"`
	IsFile    bool     `json:"isFile,omitempty"`
	FileSize  int64    `json:"fileSize,omitempty"`
	Prefix    string   `json:"prefix,omitempty"`
}

// Browse 列出 dir 下的条目。dir 为空时从第一个可选起点开始。
// 这是「直接进入目录」的语义：点文件夹后传完整目录路径即可展开，不做补全。
// restrictRoots 非空时（Agent 的 fileRoots）只允许浏览根目录内的路径。
func Browse(dir string, restrictRoots []string) (*Result, error) {
	roots := rootsOf(restrictRoots)
	p := strings.TrimSpace(dir)
	if p == "" {
		p = roots[0]
	}
	p = filepath.Clean(p)
	if !IsAbs(p) {
		return nil, fmt.Errorf("必须使用绝对路径")
	}
	if len(restrictRoots) > 0 && !withinRoots(p, restrictRoots) {
		return nil, fmt.Errorf("目录不在允许的文件根目录内")
	}
	entries, truncated, err := readDir(p)
	if err != nil {
		return nil, fmt.Errorf("无法读取目录 %s: %w", p, err)
	}
	return newResult(p, Parent(p), roots, "", entries, truncated, true, false, 0), nil
}

// Resolve 解析路径补全请求：
//   - 以分隔符结尾（或就是盘符根 C:\）的路径：直接列出该目录，Exact=true；
//   - 不带分隔符的路径：先 Stat 判断已存在的目录/文件；目录展开、文件回传自身；
//   - 不存在时退回「父目录 + 名称前缀」补全，文件和目录都会返回。
//
// 语义与前端路径输入框一致，并且始终在拥有该路径的主机上执行（Agent 侧），
// 因此 Windows 盘符、反斜杠、Linux/ macOS 的 / 都由本机 filepath 正确处理。
func Resolve(dir string, restrictRoots []string) (*Result, error) {
	roots := rootsOf(restrictRoots)
	raw := strings.TrimSpace(dir)
	if raw == "" {
		raw = roots[0]
	}
	browse := hasDirEnd(raw)
	if len(raw) == 2 && raw[1] == ':' {
		raw += string(filepath.Separator) // 盘符根 C: 补成 C:\
	}
	p := filepath.Clean(raw)
	if !IsAbs(p) {
		return nil, fmt.Errorf("必须使用绝对路径（/ 或盘符开头）")
	}
	if len(restrictRoots) > 0 && !withinRoots(p, restrictRoots) {
		return nil, fmt.Errorf("目录不在允许的文件根目录内")
	}
	if browse {
		entries, truncated, err := readDir(p)
		if err != nil {
			return nil, fmt.Errorf("无法读取目录 %s: %w", p, err)
		}
		return newResult(p, Parent(p), roots, "", entries, truncated, true, false, 0), nil
	}
	if info, err := os.Stat(p); err == nil {
		if !info.IsDir() {
			return newResult(p, Parent(p), roots, "", nil, false, false, true, info.Size()), nil
		}
		entries, truncated, err := readDir(p)
		if err != nil {
			return nil, fmt.Errorf("无法读取目录 %s: %w", p, err)
		}
		return newResult(p, Parent(p), roots, "", entries, truncated, true, false, 0), nil
	}
	// 路径还不存在：按父目录 + 名称前缀补全，用户可继续逐段输入。
	parent, prefix := filepath.Dir(p), filepath.Base(p)
	entries, truncated, err := readDir(parent)
	if err != nil {
		return nil, fmt.Errorf("无法读取目录 %s: %w", parent, err)
	}
	matched := make([]Entry, 0, len(entries))
	for _, e := range entries {
		if prefix != "" && !strings.HasPrefix(strings.ToLower(e.Name), strings.ToLower(prefix)) {
			continue
		}
		matched = append(matched, e)
	}
	return newResult(p, parent, roots, prefix, matched, truncated, false, false, 0), nil
}

// IsAbs 判断路径是否可作为浏览起点：Unix 的 /，Windows 盘符 C:\ 或 UNC。
// 面板与 Agent 可能不是同一平台（Linux 面板浏览 Windows 主机），所以这里只做
// 通用语法判断，真正解析路径由拥有该路径的主机完成。
func IsAbs(p string) bool {
	if p == "" {
		return false
	}
	if p[0] == '/' || p[0] == '\\' {
		return true
	}
	return len(p) >= 3 && isDriveLetter(p[0]) && p[1] == ':' && (p[2] == '/' || p[2] == '\\')
}

// Parent 上级目录；根目录返回空串（前端据此隐藏「..」）。
func Parent(p string) string {
	parent := filepath.Dir(p)
	if parent == p {
		return ""
	}
	return parent
}

// rootsOf 可浏览起点：Agent 配置 fileRoots 时以它为准，否则返回本机全部盘符/根。
func rootsOf(restrictRoots []string) []string {
	if len(restrictRoots) > 0 {
		out := make([]string, 0, len(restrictRoots))
		for _, r := range restrictRoots {
			if r = strings.TrimSpace(r); r != "" {
				out = append(out, r)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return Roots()
}

func newResult(p, parent string, roots []string, prefix string, entries []Entry, truncated, exact, isFile bool, fileSize int64) *Result {
	// 目录在前，按名称排序
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
	return &Result{
		Path: p, Parent: parent, Roots: roots, Sep: string(os.PathSeparator),
		Entries: entries, Truncated: truncated,
		Exact: exact, IsFile: isFile, FileSize: fileSize, Prefix: prefix,
	}
}

func readDir(dir string) ([]Entry, bool, error) {
	des, err := os.ReadDir(dir)
	if err != nil {
		return nil, false, err
	}
	out := make([]Entry, 0, len(des))
	truncated := false
	for _, de := range des {
		if len(out) >= maxEntries {
			truncated = true
			break
		}
		info, err := de.Info()
		if err != nil {
			continue // 竞态删除等场景直接跳过
		}
		out = append(out, Entry{
			Name:    de.Name(),
			Path:    filepath.Join(dir, de.Name()),
			IsDir:   de.IsDir(),
			Size:    info.Size(),
			ModTime: info.ModTime().In(paneltz.Current()).Format("2006-01-02 15:04"),
		})
	}
	return out, truncated, nil
}

func hasDirEnd(p string) bool {
	if p == "" {
		return true
	}
	if strings.HasSuffix(p, "/") || strings.HasSuffix(p, `\`) {
		return true
	}
	return len(p) == 2 && p[1] == ':'
}

func isDriveLetter(b byte) bool {
	return b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z'
}

// withinRoots 与 Agent 文件传输的根目录约束保持一致（尽量解析符号链接）。
func withinRoots(p string, roots []string) bool {
	check := evalExisting(filepath.Clean(p))
	for _, root := range roots {
		root = evalExisting(filepath.Clean(root))
		rel, err := filepath.Rel(root, check)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			return true
		}
	}
	return false
}

func evalExisting(p string) string {
	if v, err := filepath.EvalSymlinks(p); err == nil {
		return v
	}
	return p
}
