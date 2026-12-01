package opsagent

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"zjpanel/backend/internal/mcp"
)

// MCP 文件工具：read_file / write_file / edit_file。默认操作面板本机；带 hostId 时走该主机的 SFTP。
// 三个工具成功时统一返回紧凑 JSON（路径、范围/替换数、内容或写入字节数），不再拼接说明性长文本。
// read_file 自动识别图片（常见图片扩展名或魔数），压缩后以 MCP image 内容块返回；
// 文本读取有字节/行数上限并支持 offset/limit，避免把超大日志一次性灌给模型。

const (
	maxTextReadBytes = 1 << 20 // 文本单次最多读 1MB
	defaultTextBytes = 256 << 10
	maxWriteBytes    = 2 << 20 // 单次写入内容上限 2MB
	maxEditBytes     = 4 << 20 // edit_file 可编辑文件上限 4MB（整文件载入内存做精确替换）
	defaultTextLimit = 2000
	maxTextReadLines = 5000
)

// ReadFileSchema read_file 的 MCP InputSchema。
func ReadFileSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{"type": "string", "description": "文件绝对路径；本机或 hostId 指定主机上的路径"},
			"url":  map[string]any{"type": "string", "description": "图片 URL（http/https），与 path 二选一"},
			"hostId": map[string]any{"type": "integer",
				"description": "可选：SSH 主机 ID；不填=面板本机（会话已绑定主机时默认该主机）。读取指定机器上的文件时必须带此参数"},
			"offset": map[string]any{"type": "integer", "minimum": 1,
				"description": "文本起始行（1 基，默认 1）"},
			"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": maxTextReadLines,
				"description": "最多读取行数，默认 2000"},
			"maxBytes": map[string]any{"type": "integer", "minimum": 1, "maximum": maxTextReadBytes,
				"description": "文本最多读取字节数，默认 256KB，上限 1MB"},
		},
	}
}

// WriteFileSchema write_file 的 MCP InputSchema。
func WriteFileSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path":    map[string]any{"type": "string", "description": "文件绝对路径；本机或 hostId 指定主机上的路径"},
			"content": map[string]any{"type": "string", "description": "写入内容（默认整体覆盖）"},
			"hostId": map[string]any{"type": "integer",
				"description": "可选：SSH 主机 ID；不填=面板本机（会话已绑定主机时默认该主机）。写指定机器上的文件时必须带此参数"},
			"append": map[string]any{"type": "boolean", "description": "true=追加到文件末尾，默认 false=覆盖"},
			"mode": map[string]any{"type": "string",
				"description": "可选：八进制权限（如 0644/0755）；不填则保留原权限或使用 0644"},
		},
		"required": []string{"path", "content"},
	}
}

// EditFileSchema edit_file 的 MCP InputSchema：按精确文本片段替换，避免整文件重写。
func EditFileSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{"type": "string", "description": "文件绝对路径；本机或 hostId 指定主机上的路径"},
			"old_string": map[string]any{"type": "string",
				"description": "要替换的原文本，必须与文件内容逐字符一致（含缩进/换行）；默认要求全文唯一匹配"},
			"new_string": map[string]any{"type": "string",
				"description": "替换后的文本；空字符串表示删除匹配片段"},
			"replace_all": map[string]any{"type": "boolean",
				"description": "true=替换所有匹配处，默认 false（多处匹配会报错，需补充上下文或显式开启）"},
			"hostId": map[string]any{"type": "integer",
				"description": "可选：SSH 主机 ID；不填=面板本机（会话已绑定主机时默认该主机）。编辑指定机器上的文件时必须带此参数"},
		},
		"required": []string{"path", "old_string", "new_string"},
	}
}

// ---- 结构化返回值 ----

type fileLineRange struct {
	Start int  `json:"start"`
	End   int  `json:"end"`
	Total *int `json:"total,omitempty"` // 完整载入文件时的总行数；字节截断时无法确定则省略
}

type readTextOutput struct {
	OK         bool          `json:"ok"`
	Path       string        `json:"path"`
	HostID     uint          `json:"hostId,omitempty"`
	Range      fileLineRange `json:"range"`
	Truncated  bool          `json:"truncated"`
	NextOffset int           `json:"nextOffset,omitempty"` // 还有未读内容时的下一次 offset
	Content    string        `json:"content"`
}

type readImageOutput struct {
	OK     bool   `json:"ok"`
	Type   string `json:"type"`
	Path   string `json:"path,omitempty"`
	URL    string `json:"url,omitempty"`
	HostID uint   `json:"hostId,omitempty"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

type writeFileOutput struct {
	OK     bool   `json:"ok"`
	Path   string `json:"path"`
	HostID uint   `json:"hostId,omitempty"`
	Bytes  int    `json:"bytes"`
	Append bool   `json:"append,omitempty"`
	Mode   string `json:"mode,omitempty"`
}

type editFileOutput struct {
	OK           bool   `json:"ok"`
	Path         string `json:"path"`
	HostID       uint   `json:"hostId,omitempty"`
	Replacements int    `json:"replacements"`
	Bytes        int    `json:"bytes"`
}

// jsonResult 把成功结果统一编码为紧凑 JSON，避免自然语言说明里夹杂重复元数据。
func jsonResult(v any) *mcp.ToolResult {
	data, err := json.Marshal(v)
	if err != nil {
		return &mcp.ToolResult{Content: []mcp.Content{{Type: "text", Text: `{"ok":false}`}}, IsError: true}
	}
	return &mcp.ToolResult{Content: []mcp.Content{{Type: "text", Text: string(data)}}}
}

func mustJSON(v any) []byte {
	data, err := json.Marshal(v)
	if err != nil {
		return []byte(`{"ok":false}`)
	}
	return data
}

// ToolReadFile MCP read_file 处理器。
func (s *Service) ToolReadFile(args map[string]any) (*mcp.ToolResult, error) {
	filePath, _ := args["path"].(string)
	rawURL, _ := args["url"].(string)
	hostID := uint(numOf(args["hostId"]))
	offset := int(numOf(args["offset"]))
	if offset <= 0 {
		offset = 1
	}
	limit := int(numOf(args["limit"]))
	if limit <= 0 {
		limit = defaultTextLimit
	}
	if limit > maxTextReadLines {
		limit = maxTextReadLines
	}
	maxBytes := int(numOf(args["maxBytes"]))
	if maxBytes <= 0 {
		maxBytes = defaultTextBytes
	}
	if maxBytes > maxTextReadBytes {
		maxBytes = maxTextReadBytes
	}

	if strings.TrimSpace(rawURL) != "" {
		return s.readImageURL(rawURL)
	}
	filePath = strings.TrimSpace(filePath)
	if filePath == "" {
		return nil, fmt.Errorf("path 与 url 至少填一个")
	}
	if hostID > 0 {
		if !strings.HasPrefix(filePath, "/") {
			return nil, fmt.Errorf("指定主机上的路径必须是绝对路径（以 / 开头）")
		}
	} else {
		if err := validateLocalFilePath(filePath); err != nil {
			return nil, err
		}
		filePath = resolveLocalPath(filePath)
	}
	if err := checkForbiddenPath(filePath); err != nil {
		return nil, err
	}

	data, size, isDir, err := s.readFilePath(hostID, filePath, MaxImageInputBytes)
	if err != nil {
		return nil, err
	}
	if isDir {
		return nil, fmt.Errorf("目标是一个目录，不是文件: %s", filePath)
	}
	if im := detectImageMime(data, imageMimeByExt(filePath)); im != "" {
		return s.readImageData(filePath, hostID, data)
	}
	if isBinary(data) {
		return nil, fmt.Errorf("这是二进制文件，read_file 只能读文本或图片；可改用 host_exec 配合对应工具处理")
	}
	return s.readTextData(filePath, hostID, data, size, offset, limit, maxBytes), nil
}

// ToolWriteFile MCP write_file 处理器（处置类，由 MCP Mutating 标记触发确认门控）。
func (s *Service) ToolWriteFile(args map[string]any) (*mcp.ToolResult, error) {
	filePath, _ := args["path"].(string)
	rawContent, hasContent := args["content"]
	content, contentOK := rawContent.(string)
	if !hasContent || !contentOK {
		return nil, fmt.Errorf("content 必填且必须是字符串")
	}
	hostID := uint(numOf(args["hostId"]))
	appendMode, _ := args["append"].(bool)
	modeStr, _ := args["mode"].(string)
	filePath = strings.TrimSpace(filePath)
	if filePath == "" {
		return nil, fmt.Errorf("path 必填")
	}
	if len(content) > maxWriteBytes {
		return nil, fmt.Errorf("写入内容超过 %dKB 上限，请拆分后再写", maxWriteBytes/1024)
	}
	if hostID > 0 {
		if !strings.HasPrefix(filePath, "/") {
			return nil, fmt.Errorf("指定主机上的路径必须是绝对路径（以 / 开头）")
		}
	} else {
		if err := validateLocalFilePath(filePath); err != nil {
			return nil, err
		}
		filePath = resolveLocalPath(filePath)
	}
	if err := checkForbiddenPath(filePath); err != nil {
		return nil, err
	}
	var mode os.FileMode
	if modeStr != "" {
		v, err := strconv.ParseUint(strings.TrimPrefix(modeStr, "0o"), 8, 32)
		if err != nil || v > 0o7777 {
			return nil, fmt.Errorf("无效权限: %s", modeStr)
		}
		mode = os.FileMode(v)
	}
	if hostID > 0 {
		if err := s.writeRemoteFile(hostID, filePath, content, appendMode, mode); err != nil {
			return nil, err
		}
	} else {
		if err := writeLocalFile(filePath, content, appendMode, mode); err != nil {
			return nil, err
		}
	}
	s.audit("opsagent.file.write", fmt.Sprintf("host=%d path=%s bytes=%d append=%v", hostID, filePath, len(content), appendMode))
	return jsonResult(writeFileOutput{
		OK:     true,
		Path:   filePath,
		HostID: hostID,
		Bytes:  len(content),
		Append: appendMode,
		Mode:   modeStr,
	}), nil
}

// ToolEditFile MCP edit_file 处理器（处置类，由 MCP Mutating 标记触发确认门控）。
// 读取整文件后按 old_string 精确替换；多处匹配默认拒绝，replace_all=true 才全部替换。
func (s *Service) ToolEditFile(args map[string]any) (*mcp.ToolResult, error) {
	filePath, _ := args["path"].(string)
	rawOld, hasOld := args["old_string"]
	oldString, oldOK := rawOld.(string)
	rawNew, hasNew := args["new_string"]
	newString, newOK := rawNew.(string)
	replaceAll, _ := args["replace_all"].(bool)
	hostID := uint(numOf(args["hostId"]))

	filePath = strings.TrimSpace(filePath)
	if filePath == "" {
		return nil, fmt.Errorf("path 必填")
	}
	if !hasOld || !oldOK {
		return nil, fmt.Errorf("old_string 必填且必须是字符串")
	}
	if !hasNew || !newOK {
		return nil, fmt.Errorf("new_string 必填且必须是字符串（删除片段请传空字符串）")
	}
	if oldString == "" {
		return nil, fmt.Errorf("old_string 不能为空；删除整段内容请提供至少一行原文作为锚点")
	}
	if hostID > 0 {
		if !strings.HasPrefix(filePath, "/") {
			return nil, fmt.Errorf("指定主机上的路径必须是绝对路径（以 / 开头）")
		}
	} else {
		if err := validateLocalFilePath(filePath); err != nil {
			return nil, err
		}
		filePath = resolveLocalPath(filePath)
	}
	if err := checkForbiddenPath(filePath); err != nil {
		return nil, err
	}

	data, size, isDir, err := s.readFilePath(hostID, filePath, maxEditBytes)
	if err != nil {
		return nil, err
	}
	if isDir {
		return nil, fmt.Errorf("目标是一个目录，不是文件: %s", filePath)
	}
	if size > maxEditBytes || len(data) > maxEditBytes {
		return nil, fmt.Errorf("文件超过 %dKB，edit_file 不支持；请先 read_file 分页确认，再用 write_file 或 host_exec 处理", maxEditBytes/1024)
	}
	if isBinary(data) {
		return nil, fmt.Errorf("这是二进制文件，edit_file 只能编辑文本；请改用 host_exec 配合对应工具处理")
	}
	content := string(data)
	pattern, replacement := oldString, newString
	count := strings.Count(content, pattern)
	if count == 0 {
		// read_file 展示时会把 CRLF 归一为 LF；这里做一次换行风格对齐，避免模型按展示内容复述的片段匹配不上。
		switch {
		case strings.Contains(content, "\r\n") && !strings.Contains(pattern, "\r") && strings.Contains(pattern, "\n"):
			pattern = strings.ReplaceAll(pattern, "\n", "\r\n")
			replacement = strings.ReplaceAll(replacement, "\n", "\r\n")
		case !strings.Contains(content, "\r\n") && strings.Contains(pattern, "\r\n"):
			pattern = strings.ReplaceAll(pattern, "\r\n", "\n")
			replacement = strings.ReplaceAll(replacement, "\r\n", "\n")
		}
		count = strings.Count(content, pattern)
	}
	if count == 0 {
		return nil, fmt.Errorf("old_string 未在文件中找到；请先 read_file 确认精确原文（含缩进与换行）")
	}
	if count > 1 && !replaceAll {
		return nil, fmt.Errorf("old_string 匹配到 %d 处；请补充上下文保证唯一，或设置 replace_all=true", count)
	}
	if !replaceAll {
		count = 1
	}
	updated := strings.ReplaceAll(content, pattern, replacement)
	if len(updated) > maxEditBytes {
		return nil, fmt.Errorf("编辑后内容超过 %dKB 上限，请拆分后再改", maxEditBytes/1024)
	}
	if hostID > 0 {
		if err := s.writeRemoteFile(hostID, filePath, updated, false, 0); err != nil {
			return nil, err
		}
	} else {
		if err := writeLocalFile(filePath, updated, false, 0); err != nil {
			return nil, err
		}
	}
	s.audit("opsagent.file.edit", fmt.Sprintf("host=%d path=%s replacements=%d old=%d new=%d", hostID, filePath, count, len(oldString), len(newString)))
	return jsonResult(editFileOutput{
		OK:           true,
		Path:         filePath,
		HostID:       hostID,
		Replacements: count,
		Bytes:        len(updated),
	}), nil
}

// ---- 读取实现 ----

func (s *Service) readFilePath(hostID uint, filePath string, max int) ([]byte, int64, bool, error) {
	if hostID > 0 {
		return s.readRemoteFile(hostID, filePath, max)
	}
	f, err := os.Open(filePath)
	if err != nil {
		return nil, 0, false, fmt.Errorf("读取失败: %w", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, 0, false, err
	}
	if st.IsDir() {
		return nil, 0, true, nil
	}
	if !st.Mode().IsRegular() {
		return nil, 0, false, fmt.Errorf("目标不是普通文件")
	}
	if st.Size() > MaxImageInputBytes {
		return nil, 0, false, fmt.Errorf("文件超过 %dMB，请先确认是否确需读取", MaxImageInputBytes/1024/1024)
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if err != nil {
		return nil, 0, false, fmt.Errorf("读取失败: %w", err)
	}
	return data, st.Size(), false, nil
}

func (s *Service) readRemoteFile(hostID uint, filePath string, max int) ([]byte, int64, bool, error) {
	if s.sftp == nil {
		return nil, 0, false, fmt.Errorf("SSH 文件通道未初始化")
	}
	cli, err := s.sftp.Client(hostID)
	if err != nil {
		return nil, 0, false, fmt.Errorf("连接主机 #%d 失败: %w", hostID, err)
	}
	f, err := cli.Open(filePath)
	if err != nil {
		return nil, 0, false, fmt.Errorf("读取失败: %w", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, 0, false, err
	}
	if st.IsDir() {
		return nil, 0, true, nil
	}
	if st.Size() > MaxImageInputBytes {
		return nil, 0, false, fmt.Errorf("远端文件超过 %dMB，请先确认是否确需读取", MaxImageInputBytes/1024/1024)
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if err != nil {
		return nil, 0, false, fmt.Errorf("读取失败: %w", err)
	}
	return data, st.Size(), false, nil
}

func (s *Service) readImageData(filePath string, hostID uint, data []byte) (*mcp.ToolResult, error) {
	prepared, err := PrepareImage(data, imageMimeByExt(filePath))
	if err != nil {
		return nil, err
	}
	return &mcp.ToolResult{Content: []mcp.Content{
		{Type: "text", Text: string(mustJSON(readImageOutput{
			OK:     true,
			Type:   "image",
			Path:   filePath,
			HostID: hostID,
			Width:  prepared.Width,
			Height: prepared.Height,
		}))},
		{Type: "image", Data: base64.StdEncoding.EncodeToString(prepared.Data), MimeType: prepared.MimeType},
	}}, nil
}

func (s *Service) readTextData(filePath string, hostID uint, data []byte, size int64, offset, limit, maxBytes int) *mcp.ToolResult {
	truncatedByBytes := int64(len(data)) > int64(maxBytes) || size > int64(len(data))
	content := string(data)
	if int64(len(data)) > int64(maxBytes) {
		content = string(data[:maxBytes])
		content = strings.ToValidUTF8(content, "")
		truncatedByBytes = true
	}
	// 文本按行切片：offset 1 基；limit 仅截取展示行，不改变文件内容。
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	totalLines := len(lines)
	start := offset - 1
	if start < 0 {
		start = 0
	}
	if start > totalLines {
		start = totalLines
	}
	end := start + limit
	if end > totalLines {
		end = totalLines
	}
	startLine := start + 1
	if totalLines == 0 {
		startLine = 0
	}
	hasMore := end < totalLines || truncatedByBytes
	nextOffset := 0
	if hasMore {
		nextOffset = end + 1
	}
	out := readTextOutput{
		OK:         true,
		Path:       filePath,
		HostID:     hostID,
		Range:      fileLineRange{Start: startLine, End: end},
		Truncated:  hasMore,
		NextOffset: nextOffset,
	}
	if !truncatedByBytes {
		total := totalLines
		out.Range.Total = &total
	}
	if end > start {
		out.Content = strings.Join(lines[start:end], "\n")
	}
	return jsonResult(out)
}

func (s *Service) readImageURL(raw string) (*mcp.ToolResult, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" {
		return nil, fmt.Errorf("URL 非法")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("仅支持 http/https 图片 URL")
	}
	if err := validateRemoteURL(u); err != nil {
		return nil, err
	}
	client := &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("重定向次数过多")
			}
			return validateRemoteURL(req.URL)
		},
	}
	req, _ := http.NewRequest(http.MethodGet, u.String(), nil)
	req.Header.Set("User-Agent", "ZJPanel-OpsAgent/1.0")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("下载图片失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("下载图片失败: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxImageInputBytes+1))
	if err != nil {
		return nil, fmt.Errorf("下载图片失败: %w", err)
	}
	if len(data) > MaxImageInputBytes {
		return nil, fmt.Errorf("URL 图片超过 %dMB 上限", MaxImageInputBytes/1024/1024)
	}
	declared := resp.Header.Get("Content-Type")
	if im := detectImageMime(data, declared); im == "" {
		return nil, fmt.Errorf("URL 内容不是受支持的图片（Content-Type: %s）", declared)
	}
	prepared, err := PrepareImage(data, declared)
	if err != nil {
		return nil, err
	}
	return &mcp.ToolResult{Content: []mcp.Content{
		{Type: "text", Text: string(mustJSON(readImageOutput{
			OK:     true,
			Type:   "image",
			URL:    u.String(),
			Width:  prepared.Width,
			Height: prepared.Height,
		}))},
		{Type: "image", Data: base64.StdEncoding.EncodeToString(prepared.Data), MimeType: prepared.MimeType},
	}}, nil
}

func (s *Service) writeRemoteFile(hostID uint, filePath, content string, appendMode bool, mode os.FileMode) error {
	if s.sftp == nil {
		return fmt.Errorf("SSH 文件通道未初始化")
	}
	cli, err := s.sftp.Client(hostID)
	if err != nil {
		return fmt.Errorf("连接主机 #%d 失败: %w", hostID, err)
	}
	if !appendMode {
		if err := cli.MkdirAll(path.Dir(filePath)); err != nil {
			return err
		}
		f, err := cli.Create(filePath)
		if err != nil {
			return err
		}
		_, werr := io.WriteString(f, content)
		cerr := f.Close()
		if werr != nil {
			return werr
		}
		if cerr != nil {
			return cerr
		}
		if mode != 0 {
			_ = cli.Chmod(filePath, mode)
		}
		return nil
	}
	f, err := cli.OpenFile(filePath, os.O_WRONLY|os.O_CREATE|os.O_APPEND)
	if err != nil {
		return err
	}
	_, werr := io.WriteString(f, content)
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	if cerr != nil {
		return cerr
	}
	if mode != 0 {
		_ = cli.Chmod(filePath, mode)
	}
	return nil
}

func writeLocalFile(filePath, content string, appendMode bool, mode os.FileMode) error {
	if !appendMode {
		if err := os.MkdirAll(filepath.Dir(filePath), 0o755); err != nil {
			return err
		}
		if fi, err := os.Lstat(filePath); err == nil {
			if fi.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("拒绝通过符号链接写入: %s", filePath)
			}
			if fi.IsDir() {
				return fmt.Errorf("目标是目录: %s", filePath)
			}
			if mode == 0 {
				mode = fi.Mode().Perm()
			}
		}
		if mode == 0 {
			mode = 0o644
		}
		return os.WriteFile(filePath, []byte(content), mode)
	}
	if mode == 0 {
		mode = 0o644
	}
	f, err := os.OpenFile(filePath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, mode)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.WriteString(f, content)
	return err
}

// ---- 校验/工具 ----

func validateLocalFilePath(filePath string) error {
	if !filepath.IsAbs(filePath) {
		return fmt.Errorf("本机路径必须是绝对路径: %s", filePath)
	}
	return nil
}

// resolveLocalPath 尽量解开符号链接后再做敏感路径检查；目标不存在时解析父目录，
// 防止通过 symlink 绕过 shadow/私钥等禁读规则。
func resolveLocalPath(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	if dir, err := filepath.EvalSymlinks(filepath.Dir(p)); err == nil {
		return filepath.Join(dir, filepath.Base(p))
	}
	return p
}

func checkForbiddenPath(filePath string) error {
	clean := strings.ToLower(filepath.ToSlash(filepath.Clean(filePath)))
	base := path.Base(clean)
	switch {
	case base == "shadow", base == "gshadow", base == "secret.key", strings.HasPrefix(base, "zjpanel.db"):
		return fmt.Errorf("出于安全考虑，文件工具不允许访问 %s；请使用面板对应功能或 host_exec", filePath)
	}
	if strings.Contains(clean, "/.ssh/") || strings.HasSuffix(clean, "/id_rsa") || strings.HasSuffix(clean, "/id_ed25519") {
		return fmt.Errorf("出于安全考虑，不允许读取/写入 SSH 私钥")
	}
	if strings.HasPrefix(clean, "/proc/") || strings.HasPrefix(clean, "/sys/") || strings.HasPrefix(clean, "/dev/") {
		return fmt.Errorf("不允许访问系统运行时目录: %s", filePath)
	}
	return nil
}

func isBinary(data []byte) bool {
	probe := data
	if len(probe) > 8<<10 {
		probe = probe[:8<<10]
	}
	return bytes.IndexByte(probe, 0) >= 0
}

func imageMimeByExt(filePath string) string {
	switch strings.ToLower(filepath.Ext(filePath)) {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".png":
		return "image/png"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	}
	return ""
}

func validateRemoteURL(u *url.URL) error {
	host := strings.ToLower(u.Hostname())
	if host == "169.254.169.254" || host == "metadata.google.internal" {
		return fmt.Errorf("禁止读取云元数据地址")
	}
	ips, err := net.LookupIP(host)
	if err != nil {
		return nil // 交给实际请求报错；解析失败不在这里误判
	}
	for _, ip := range ips {
		if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
			return fmt.Errorf("禁止读取链路本地地址")
		}
		if v4 := ip.To4(); v4 != nil && v4[0] == 169 && v4[1] == 254 {
			return fmt.Errorf("禁止读取链路本地地址")
		}
	}
	return nil
}
