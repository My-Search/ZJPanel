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
)

// maxEntries 单次返回条目上限：超大目录（如 Windows 系统目录、容器 root）不应
// 把整个列表塞进一次 WS/HTTP 响应，超出部分标记 truncated 由前端提示。
const maxEntries = 2000

// Entry 目录条目元信息。
type Entry struct {
	Name    string `json:"name"`
	IsDir   bool   `json:"isDir"`
	Size    int64  `json:"size"`
	ModTime string `json:"modTime"`
}

// Result 目录浏览结果。Parent 为空表示已到根；Roots 是可选起点
// （Windows 盘符或 Agent 配置的文件根目录），Sep 供前端拼接子路径。
type Result struct {
	Path      string   `json:"path"`
	Parent    string   `json:"parent"`
	Roots     []string `json:"roots"`
	Sep       string   `json:"sep"`
	Entries   []Entry  `json:"entries"`
	Truncated bool     `json:"truncated,omitempty"`
}

// Browse 列出 dir 下的条目。dir 为空时从第一个可选起点开始。
// restrictRoots 非空时（Agent 的 fileRoots）只允许浏览根目录内的路径。
func Browse(dir string, restrictRoots []string) (*Result, error) {
	roots := restrictRoots
	if len(roots) == 0 {
		roots = Roots()
	}
	p := strings.TrimSpace(dir)
	if p == "" {
		p = roots[0]
	}
	p = filepath.Clean(p)
	if !filepath.IsAbs(p) {
		return nil, fmt.Errorf("必须使用绝对路径")
	}
	if len(restrictRoots) > 0 && !withinRoots(p, restrictRoots) {
		return nil, fmt.Errorf("目录不在允许的文件根目录内")
	}
	des, err := os.ReadDir(p)
	if err != nil {
		return nil, fmt.Errorf("无法读取目录: %w", err)
	}
	res := &Result{
		Path: p, Parent: Parent(p), Roots: roots,
		Sep: string(os.PathSeparator), Entries: make([]Entry, 0, len(des)),
	}
	for _, de := range des {
		if len(res.Entries) >= maxEntries {
			res.Truncated = true
			break
		}
		info, err := de.Info()
		if err != nil {
			continue // 竞态删除等场景直接跳过
		}
		res.Entries = append(res.Entries, Entry{
			Name:    de.Name(),
			IsDir:   de.IsDir(),
			Size:    info.Size(),
			ModTime: info.ModTime().Format("2006-01-02 15:04"),
		})
	}
	// 目录在前，按名称排序
	sort.Slice(res.Entries, func(i, j int) bool {
		if res.Entries[i].IsDir != res.Entries[j].IsDir {
			return res.Entries[i].IsDir
		}
		return strings.ToLower(res.Entries[i].Name) < strings.ToLower(res.Entries[j].Name)
	})
	return res, nil
}

// Parent 上级目录；根目录返回空串（前端据此隐藏「..」）。
func Parent(p string) string {
	parent := filepath.Dir(p)
	if parent == p {
		return ""
	}
	return parent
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
