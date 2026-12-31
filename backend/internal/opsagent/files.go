package opsagent

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"zjpanel/backend/internal/fsbrowse"
	"zjpanel/backend/internal/fsrange"
	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/model"
)

// MCP 文件工具：read_file / write_file / edit_file。默认操作面板本机；带 hostId 时
// 优先走该主机在线 Agent 的 fs_read/fs_write（agent-only 主机无需 SSH 凭据），
// Agent 离线或版本过旧再回退该主机的 SFTP。
// 三个工具成功时统一返回紧凑 JSON（路径、范围/替换数、内容或写入字节数），不再拼接说明性长文本。
//
// read_file 的文本通道是「字节窗口」：先 Stat 拿文件大小，再只读需要的片段
// （本机 Seek / SFTP Seek / Agent fs_read 窗口），文件多大都能按需读；
// offsetBytes + nextOffsetBytes 续读、tailLines 看日志末尾、offset 兼容按行定位。
// 结果在 readTextBudgetChars 字符预算内收缩行数，保证模型拿到的是合法 JSON，
// 而不是 8000 字处被截断成半截字符串（旧实现的坑）。
// 图片仍按扩展名/魔数识别，压缩后以 MCP image 内容块返回。

const (
	dirListMaxEntries  = 100     // read_file 读目录时最多返回的条目数
	dirListMaxBytes    = 6000    // 目录清单 JSON 上限：工具结果会按字符预算截断，不能把 JSON 腰斩
	missingPathHintMax = 15      // 路径不存在时提示里最多列出的同级条目
	maxWriteBytes      = 2 << 20 // 单次写入内容上限 2MB
	maxEditBytes       = 4 << 20 // edit_file 可编辑文件上限 4MB（整文件载入内存做精确替换）
	defaultTextLimit   = 2000
	maxTextReadLines   = 5000
	// readTextBudgetChars read_file 单次返回文本的字符预算（runes）：tools.go 对 read_file
	// 放宽到同一上限，readTextData 在预算内收缩行数并保证 JSON 合法。
	readTextBudgetChars = 24000
)

// ReadFileSchema read_file 的 MCP InputSchema。
func ReadFileSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{"type": "string", "description": "文件或目录的绝对路径；本机或 hostId 指定主机上的路径。传目录时返回该目录的条目清单（Windows 没有 ls/glob，用它逐级确认路径）"},
			"url":  map[string]any{"type": "string", "description": "图片 URL（http/https），与 path 二选一"},
			"hostId": map[string]any{"type": "integer",
				"description": "可选：SSH 主机 ID；不填=面板本机（会话已绑定主机时默认该主机）。读取指定机器上的文件时必须带此参数"},
			"offsetBytes": map[string]any{"type": "integer", "minimum": 0,
				"description": "从文件第几个字节开始读（推荐，返回里的 nextOffsetBytes 原样传回即可续读）"},
			"tailLines": map[string]any{"type": "integer", "minimum": 1,
				"description": "读取文件最后 N 行（看日志用，优先于 offset/offsetBytes）；不要再改用 host_exec tail"},
			"offset": map[string]any{"type": "integer", "minimum": 1,
				"description": "从第几行开始（1 基，默认 1）；读源码片段用 offset+limit 一次取行区间，需要行号时同时传 lineNumbers=true；大文件按字节续读用 offsetBytes"},
			"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": maxTextReadLines,
				"description": "最多返回行数，默认 2000；结果还会按约 24000 字自动收缩"},
			"lineNumbers": map[string]any{"type": "boolean",
				"description": "true=content 每行前加「行号<TAB>」方便定位源码片段；仅按行读取（offset/limit 或文件头）时可用，复制片段给 edit_file 时需去掉行号"},
			"maxBytes": map[string]any{"type": "integer", "minimum": 1, "maximum": fsrange.MaxMaxBytes,
				"description": "单次窗口最多读取的字节数，默认 64KB，上限 1MB"},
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
	Total *int `json:"total,omitempty"` // 行号已知且读到文件尾时给出
}

type readTextOutput struct {
	OK              bool           `json:"ok"`
	Path            string         `json:"path"`
	HostID          uint           `json:"hostId,omitempty"`
	Range           *fileLineRange `json:"range,omitempty"`      // 行号已知时（文件头/行游标）
	FileBytes       int64          `json:"fileBytes"`            // 文件总字节数
	StartByte       int64          `json:"startByte"`            // 本次窗口起始字节
	EndByte         int64          `json:"endByte"`              // 本次内容结束字节（下次从这里续读）
	HasEarlier      bool           `json:"hasEarlier,omitempty"` // 窗口之前还有内容（tail/续读）
	Truncated       bool           `json:"truncated"`            // 之后还有未读内容
	NextOffsetBytes int64          `json:"nextOffsetBytes,omitempty"`
	Note            string         `json:"note,omitempty"`
	Content         string         `json:"content"`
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
	OK        bool   `json:"ok"`
	Path      string `json:"path"`
	HostID    uint   `json:"hostId,omitempty"`
	Bytes     int    `json:"bytes"`
	Lines     int    `json:"lines"`
	SHA256    string `json:"sha256"`
	FirstLine string `json:"firstLine,omitempty"`
	LastLine  string `json:"lastLine,omitempty"`
	Append    bool   `json:"append,omitempty"`
	Mode      string `json:"mode,omitempty"`
}

type editFileOutput struct {
	OK           bool   `json:"ok"`
	Path         string `json:"path"`
	HostID       uint   `json:"hostId,omitempty"`
	Replacements int    `json:"replacements"`
	Bytes        int    `json:"bytes"`
	Lines        int    `json:"lines"`
	SHA256       string `json:"sha256"`
	FirstLine    string `json:"firstLine,omitempty"`
	LastLine     string `json:"lastLine,omitempty"`
}

// textDigest 返回文本的行数、sha256 与首尾行摘要，方便调用方一眼确认写入内容完整、
// 没有被传输层截断，无需再 cat -n/tail/wc -l 二次核对。
type textDigest struct {
	Lines     int
	SHA256    string
	FirstLine string
	LastLine  string
}

func digestText(content string) textDigest {
	sum := sha256.Sum256([]byte(content))
	out := textDigest{SHA256: hex.EncodeToString(sum[:])}
	if content == "" {
		return out
	}
	out.Lines = strings.Count(content, "\n")
	if !strings.HasSuffix(content, "\n") {
		out.Lines++
	}
	trimmed := strings.TrimRight(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	if trimmed != "" {
		lines := strings.Split(trimmed, "\n")
		out.FirstLine = truncLine(lines[0], 160)
		out.LastLine = truncLine(lines[len(lines)-1], 160)
	}
	return out
}

func truncLine(s string, max int) string {
	if max <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "…"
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
//
// 文本走「字节窗口」：先 Stat 拿大小，再只读需要的片段（本机 Seek / SFTP Seek /
// Agent fs_read 窗口），文件多大都能按需读；结果在字符预算内收缩行数，
// 保证返回的 JSON 永远完整，nextOffsetBytes 可直接用于续读。
func (s *Service) ToolReadFile(args map[string]any) (*mcp.ToolResult, error) {
	filePath, _ := args["path"].(string)
	rawURL, _ := args["url"].(string)
	hostID := uint(numOf(args["hostId"]))
	lineNumbers, _ := args["lineNumbers"].(bool)

	limit := int(numOf(args["limit"]))
	if limit <= 0 {
		limit = defaultTextLimit
	}
	if limit > maxTextReadLines {
		limit = maxTextReadLines
	}
	req := fsrange.Request{
		StartByte:  int64(numOf(args["offsetBytes"])),
		MaxBytes:   fsrange.NormalizeMaxBytes(int(numOf(args["maxBytes"]))),
		TailLines:  int(numOf(args["tailLines"])),
		LineOffset: int(numOf(args["offset"])),
	}
	if req.StartByte < 0 {
		req.StartByte = 0
	}
	if req.TailLines < 0 {
		req.TailLines = 0
	}

	if strings.TrimSpace(rawURL) != "" {
		return s.readImageURL(rawURL)
	}
	filePath = strings.TrimSpace(filePath)
	if filePath == "" {
		return nil, fmt.Errorf("path 与 url 至少填一个")
	}
	resolved, err := s.resolveFileTarget(hostID, filePath)
	if err != nil {
		return nil, err
	}
	if err := checkForbiddenPath(resolved); err != nil {
		return nil, err
	}

	size, isDir, windowed, err := s.statForRead(hostID, resolved)
	if err != nil {
		// 失败时补充「最近存在的上级目录 + 相近条目」：Windows 的原始错误模型无法据此纠正路径，
		// 只要不是权限问题就能靠这份清单改名再读，避免反复猜同一条路径。
		if shouldSuggestPath(err) {
			if hint := s.missingPathHint(hostID, resolved); hint != "" {
				return nil, fmt.Errorf("%w%s", err, hint)
			}
		}
		return nil, err
	}
	if !windowed {
		// 旧 Agent（无 fsreadwin）不支持起始偏移：退回前缀式读取。
		return s.readFileLegacy(hostID, resolved, req, limit, lineNumbers)
	}
	return s.readFileWindowed(hostID, resolved, size, isDir, req, limit, lineNumbers)
}

// effectiveReadLimit tail/按行读取时行数上限不能小于请求的行数，否则会把用户要的
// 「最后 N 行」截成开头几行。字符预算仍会收缩内容，这里只管行数语义。
func effectiveReadLimit(limit int, req fsrange.Request) int {
	if req.TailLines > limit {
		limit = req.TailLines
	}
	if limit > maxTextReadLines {
		limit = maxTextReadLines
	}
	return limit
}

// statForRead 读取前的元信息：大小 + 是否目录 + 该通道是否支持窗口读取。
// windowed=false 只出现在「在线旧 Agent」：它只能从文件头发 maxBytes，
// 由 readFileLegacy 按旧协议处理。
func (s *Service) statForRead(hostID uint, filePath string) (size int64, isDir, windowed bool, err error) {
	if hostID > 0 {
		host, err := s.refHost(hostID)
		if err != nil {
			return 0, false, false, err
		}
		if !host.Local {
			if s.agent != nil && s.agent.Online(hostID) {
				if s.agent.Supports(hostID, "fsreadwin") {
					res, err := s.agent.FsStat(hostID, filePath, 15*time.Second)
					if err != nil {
						return 0, false, false, fmt.Errorf("读取失败: %w", err)
					}
					return res.Size, res.IsDir, true, nil
				}
				if s.agent.Supports(hostID, "fsread") {
					return 0, false, false, nil // 旧 Agent：交给 readFileLegacy
				}
			}
			if !hostHasSSH(host) {
				return 0, false, false, fmt.Errorf("主机 #%d 未配置 SSH 凭据，且 Agent 不在线或版本过旧，无法读取文件；请确认主机 Agent 在线并升级到最新版本", hostID)
			}
			if s.sftp == nil {
				return 0, false, false, fmt.Errorf("SSH 文件通道未初始化")
			}
			cli, err := s.sftp.Client(host.ID)
			if err != nil {
				return 0, false, false, fmt.Errorf("连接主机 #%d 失败: %w", host.ID, err)
			}
			st, err := cli.Stat(sftpHostPath(host, filePath))
			if err != nil {
				return 0, false, false, fmt.Errorf("读取失败: %w", err)
			}
			return st.Size(), st.IsDir(), true, nil
		}
	}
	st, err := os.Stat(filePath)
	if err != nil {
		return 0, false, false, fmt.Errorf("读取失败: %w", err)
	}
	return st.Size(), st.IsDir(), true, nil
}

// readFileWindowed 支持起始偏移的通道（本机 / SFTP / 新版 Agent）。
func (s *Service) readFileWindowed(hostID uint, filePath string, size int64, isDir bool, req fsrange.Request, limit int, lineNumbers bool) (*mcp.ToolResult, error) {
	if isDir {
		return s.readDirResult(hostID, filePath), nil
	}
	if imageMimeByExt(filePath) != "" {
		return s.readFileImage(hostID, filePath, size)
	}
	win, err := s.readTextWindow(hostID, filePath, req)
	if err != nil {
		return nil, err
	}
	if win.IsDir {
		return s.readDirResult(hostID, filePath), nil
	}
	if req.StartByte <= 0 && req.TailLines <= 0 && req.LineOffset <= 1 {
		// 无扩展名的图片：窗口头部就是文件头，按魔数识别后转图片返回。
		if detectImageMime(win.Data, "") != "" {
			return s.readFileImage(hostID, filePath, win.Size)
		}
	}
	if isBinary(win.Data) {
		return nil, fmt.Errorf("这是二进制文件，read_file 只能读文本或图片；可改用 host_exec 配合对应工具处理")
	}
	return s.readTextData(filePath, hostID, win, lineHint(req, win.Start), effectiveReadLimit(limit, req), req.TailLines > 0, lineNumbers), nil
}

// readFileImage 图片通道需要完整字节（压缩发生在读取之后）。
func (s *Service) readFileImage(hostID uint, filePath string, size int64) (*mcp.ToolResult, error) {
	if size > MaxImageInputBytes {
		return nil, fmt.Errorf("图片超过 %dMB，read_file 不支持；请先压缩或用其它方式查看", MaxImageInputBytes/1024/1024)
	}
	data, _, isDir, err := s.readFilePath(hostID, filePath, MaxImageInputBytes)
	if err != nil {
		return nil, err
	}
	if isDir {
		return s.readDirResult(hostID, filePath), nil
	}
	return s.readImageData(filePath, hostID, data)
}

// readFileLegacy 旧 Agent（无 fsreadwin）：只能从文件头读 maxBytes，且文件本身受 8MB 上限。
// 分页靠逐渐扩大前缀；超出前缀的位置明确报错，引导升级 Agent 而不是给出半截内容。
func (s *Service) readFileLegacy(hostID uint, filePath string, req fsrange.Request, limit int, lineNumbers bool) (*mcp.ToolResult, error) {
	need := fsrange.NormalizeMaxBytes(req.MaxBytes)
	if req.StartByte > 0 {
		need += int(req.StartByte)
	}
	if req.LineOffset > 1 || req.TailLines > 0 {
		need = MaxImageInputBytes
	}
	if need > MaxImageInputBytes {
		need = MaxImageInputBytes
	}
	data, size, isDir, err := s.readFilePath(hostID, filePath, need)
	if err != nil {
		return nil, err
	}
	if isDir {
		return s.readDirResult(hostID, filePath), nil
	}
	if detectImageMime(data, imageMimeByExt(filePath)) != "" {
		return s.readImageData(filePath, hostID, data)
	}
	if isBinary(data) {
		return nil, fmt.Errorf("这是二进制文件，read_file 只能读文本或图片；可改用 host_exec 配合对应工具处理")
	}
	avail := int64(len(data))
	start, err := fsrange.Resolve(bytes.NewReader(data), avail, req)
	if err != nil {
		return nil, fmt.Errorf("主机 Agent 版本过旧：%w", err)
	}
	if req.TailLines > 0 && avail < size {
		return nil, fmt.Errorf("主机 Agent 版本过旧：只能读取文件开头 %d 字节，无法定位文件末尾；请升级主机 Agent 或改用 host_exec", avail)
	}
	if start >= avail && avail < size {
		return nil, fmt.Errorf("主机 Agent 版本过旧：只能读取文件开头 %d 字节，无法定位到该位置；请升级主机 Agent 或改用 host_exec", avail)
	}
	win := &textWindow{Data: data[start:], Start: start, Size: size, LegacyTruncated: avail < size}
	return s.readTextData(filePath, hostID, win, lineHint(req, start), effectiveReadLimit(limit, req), req.TailLines > 0, lineNumbers), nil
}

// lineHint 行号从哪一行开始：行游标已知，或从文件头开始时才知道真实行号。
func lineHint(req fsrange.Request, start int64) int {
	if req.LineOffset > 1 {
		return req.LineOffset
	}
	if start == 0 {
		return 1
	}
	return 0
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
	filePath, err := s.resolveFileTarget(hostID, filePath)
	if err != nil {
		return nil, err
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
	if err := s.writeFilePath(hostID, filePath, content, appendMode, mode); err != nil {
		return nil, err
	}
	s.audit("opsagent.file.write", fmt.Sprintf("host=%d path=%s bytes=%d append=%v", hostID, filePath, len(content), appendMode))
	digest := digestText(content)
	return jsonResult(writeFileOutput{
		OK:        true,
		Path:      filePath,
		HostID:    hostID,
		Bytes:     len(content),
		Lines:     digest.Lines,
		SHA256:    digest.SHA256,
		FirstLine: digest.FirstLine,
		LastLine:  digest.LastLine,
		Append:    appendMode,
		Mode:      modeStr,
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
	filePath, err := s.resolveFileTarget(hostID, filePath)
	if err != nil {
		return nil, err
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
	updated, count, err := editedContent(string(data), oldString, newString, replaceAll)
	if err != nil {
		return nil, err
	}
	if err := s.writeFilePath(hostID, filePath, updated, false, 0); err != nil {
		return nil, err
	}
	s.audit("opsagent.file.edit", fmt.Sprintf("host=%d path=%s replacements=%d old=%d new=%d", hostID, filePath, count, len(oldString), len(newString)))
	digest := digestText(updated)
	return jsonResult(editFileOutput{
		OK:           true,
		Path:         filePath,
		HostID:       hostID,
		Replacements: count,
		Bytes:        len(updated),
		Lines:        digest.Lines,
		SHA256:       digest.SHA256,
		FirstLine:    digest.FirstLine,
		LastLine:     digest.LastLine,
	}), nil
}

// 预览与实际写入共用替换规则（包括换行风格和多处匹配校验）。
func editedContent(content, oldString, newString string, replaceAll bool) (string, int, error) {
	if oldString == "" {
		return "", 0, fmt.Errorf("old_string 不能为空")
	}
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
		return "", 0, editNotFoundError(content, oldString)
	}
	if count > 1 && !replaceAll {
		return "", 0, editMultipleMatchesError(content, pattern, count)
	}
	if !replaceAll {
		count = 1
	}
	updated := strings.ReplaceAll(content, pattern, replacement)
	if len(updated) > maxEditBytes {
		return "", 0, fmt.Errorf("编辑后内容超过 %dKB 上限，请拆分后再改", maxEditBytes/1024)
	}
	return updated, count, nil
}

// ---- 读取实现 ----

// resolveFileTarget 规范化文件工具的目标路径并校验绝对路径：
//   - hostID=0 或主机是内置「本机」：按面板本机路径处理（解析符号链接后再做敏感路径检查）；
//   - 远程主机：接受 Unix 的 / 与 Windows 盘符/UNC 写法，原样交给目标主机按自身平台解析。
//
// 此前远程路径硬编码「必须以 / 开头」，Windows 主机传 D:\... 会被直接拒绝。
func (s *Service) resolveFileTarget(hostID uint, filePath string) (string, error) {
	if hostID > 0 {
		host, err := s.refHost(hostID)
		if err != nil {
			return "", err
		}
		if host.Local {
			if err := validateLocalFilePath(filePath); err != nil {
				return "", err
			}
			return resolveLocalPath(filePath), nil
		}
		if !fsbrowse.IsAbs(filePath) {
			return "", fmt.Errorf("主机 #%d 上的路径必须是绝对路径（Linux/macOS 以 / 开头，Windows 以盘符或 \\\\ 开头）: %s", hostID, filePath)
		}
		return filePath, nil
	}
	if err := validateLocalFilePath(filePath); err != nil {
		return "", err
	}
	return resolveLocalPath(filePath), nil
}

func (s *Service) readFilePath(hostID uint, filePath string, max int) ([]byte, int64, bool, error) {
	if hostID > 0 {
		host, err := s.refHost(hostID)
		if err != nil {
			return nil, 0, false, err
		}
		if !host.Local {
			// Agent 托管主机（authType=none）优先走 Agent：不需要 SSH 凭据，
			// 也不会因为目标机没开 SSH 而失败。旧 Agent 没有 fsread 能力时才回退 SFTP。
			if s.agent != nil && s.agent.Online(hostID) && s.agent.Supports(hostID, "fsread") {
				res, err := s.agent.FsRead(hostID, filePath, max, 30*time.Second)
				if err != nil {
					return nil, 0, false, fmt.Errorf("读取失败: %w", err)
				}
				return res.Data, res.Size, res.IsDir, nil
			}
			if !hostHasSSH(host) {
				return nil, 0, false, fmt.Errorf("主机 #%d 未配置 SSH 凭据，且 Agent 不在线或版本过旧，无法读取文件；请确认主机 Agent 在线并升级到最新版本", hostID)
			}
			return s.readRemoteFile(host, filePath, max)
		}
	}
	return readLocalFile(filePath, max)
}

// readLocalFile 读面板本机（或内置「本机」伪主机）文件。
// 先 Stat 再打开：目录不进入 Open，read_file 传目录时会转成条目清单，
// 而不是在不同平台上得到「打不开/是个目录」两种不一致的错误。
func readLocalFile(filePath string, max int) ([]byte, int64, bool, error) {
	st, err := os.Stat(filePath)
	if err != nil {
		return nil, 0, false, fmt.Errorf("读取失败: %w", err)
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
	f, err := os.Open(filePath)
	if err != nil {
		return nil, 0, false, fmt.Errorf("读取失败: %w", err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if err != nil {
		return nil, 0, false, fmt.Errorf("读取失败: %w", err)
	}
	return data, st.Size(), false, nil
}

// ---- 文本窗口读取（read_file 的主体） ----

// textWindow 一次文本窗口读取的结果：Data 是原始字节（未做行/字符裁剪）。
// LegacyTruncated 表示旧 Agent 只给了文件前缀，之后的字节不可达。
type textWindow struct {
	Data            []byte
	Start           int64
	Size            int64
	IsDir           bool
	LegacyTruncated bool
}

// seekReaderAt 用 Seek+Read 实现 ReadAt：pkg/sftp 的 File 只保证 io.ReadSeeker，
// 包一层就不依赖具体版本的 ReadAt 实现（顺序访问，与窗口读取的用法匹配）。
type seekReaderAt struct{ f io.ReadSeeker }

func (r seekReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if _, err := r.f.Seek(off, io.SeekStart); err != nil {
		return 0, err
	}
	return r.f.Read(p)
}

// readTextWindow 按通道读取字节窗口：本机 os、在线新版 Agent（fs_read mode=window）、SFTP。
func (s *Service) readTextWindow(hostID uint, filePath string, req fsrange.Request) (*textWindow, error) {
	if hostID > 0 {
		host, err := s.refHost(hostID)
		if err != nil {
			return nil, err
		}
		if !host.Local {
			if s.agent != nil && s.agent.Online(hostID) && s.agent.Supports(hostID, "fsreadwin") {
				res, err := s.agent.FsReadWindow(hostID, filePath, req, 30*time.Second)
				if err != nil {
					return nil, fmt.Errorf("读取失败: %w", err)
				}
				return &textWindow{Data: res.Data, Start: res.Offset, Size: res.Size, IsDir: res.IsDir}, nil
			}
			if !hostHasSSH(host) {
				return nil, fmt.Errorf("主机 #%d 未配置 SSH 凭据，且 Agent 不在线或版本过旧，无法读取文件；请确认主机 Agent 在线并升级到最新版本", hostID)
			}
			return s.readRemoteWindow(host, filePath, req)
		}
	}
	return readLocalWindow(filePath, req)
}

func readLocalWindow(filePath string, req fsrange.Request) (*textWindow, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("读取失败: %w", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("读取失败: %w", err)
	}
	if st.IsDir() {
		return &textWindow{IsDir: true, Size: st.Size()}, nil
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("目标不是普通文件")
	}
	start, err := fsrange.Resolve(f, st.Size(), req)
	if err != nil {
		return nil, err
	}
	data, err := fsrange.Read(f, st.Size(), start, fsrange.NormalizeMaxBytes(req.MaxBytes))
	if err != nil {
		return nil, fmt.Errorf("读取失败: %w", err)
	}
	return &textWindow{Data: data, Start: start, Size: st.Size()}, nil
}

func (s *Service) readRemoteWindow(host *model.SshHost, filePath string, req fsrange.Request) (*textWindow, error) {
	if s.sftp == nil {
		return nil, fmt.Errorf("SSH 文件通道未初始化")
	}
	cli, err := s.sftp.Client(host.ID)
	if err != nil {
		return nil, fmt.Errorf("连接主机 #%d 失败: %w", host.ID, err)
	}
	p := sftpHostPath(host, filePath)
	st, err := cli.Stat(p)
	if err != nil {
		return nil, fmt.Errorf("读取失败: %w", err)
	}
	if st.IsDir() {
		return &textWindow{IsDir: true, Size: st.Size()}, nil
	}
	f, err := cli.Open(p)
	if err != nil {
		return nil, fmt.Errorf("读取失败: %w", err)
	}
	defer f.Close()
	r := seekReaderAt{f: f}
	start, err := fsrange.Resolve(r, st.Size(), req)
	if err != nil {
		return nil, err
	}
	data, err := fsrange.Read(r, st.Size(), start, fsrange.NormalizeMaxBytes(req.MaxBytes))
	if err != nil {
		return nil, fmt.Errorf("读取失败: %w", err)
	}
	return &textWindow{Data: data, Start: start, Size: st.Size()}, nil
}

func (s *Service) readRemoteFile(host *model.SshHost, filePath string, max int) ([]byte, int64, bool, error) {
	if s.sftp == nil {
		return nil, 0, false, fmt.Errorf("SSH 文件通道未初始化")
	}
	cli, err := s.sftp.Client(host.ID)
	if err != nil {
		return nil, 0, false, fmt.Errorf("连接主机 #%d 失败: %w", host.ID, err)
	}
	// SFTP 打开目录会直接失败，先 Stat 才能把「目录」作为正常结果回给调用方（转成条目清单）。
	st, err := cli.Stat(sftpHostPath(host, filePath))
	if err != nil {
		return nil, 0, false, fmt.Errorf("读取失败: %w", err)
	}
	if st.IsDir() {
		return nil, 0, true, nil
	}
	if st.Size() > MaxImageInputBytes {
		return nil, 0, false, fmt.Errorf("远端文件超过 %dMB，请先确认是否确需读取", MaxImageInputBytes/1024/1024)
	}
	f, err := cli.Open(sftpHostPath(host, filePath))
	if err != nil {
		return nil, 0, false, fmt.Errorf("读取失败: %w", err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if err != nil {
		return nil, 0, false, fmt.Errorf("读取失败: %w", err)
	}
	return data, st.Size(), false, nil
}

// ---- 目录读取（read_file 传目录时返回条目清单） ----

// dirEntryOut 目录条目：模型的「列目录」入口，带完整路径便于确认后直接再次 read_file。
type dirEntryOut struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	IsDir   bool   `json:"isDir,omitempty"`
	Size    int64  `json:"size,omitempty"`
	ModTime string `json:"modTime,omitempty"`
}

// readDirOutput read_file 读取目录的结果。Windows/macOS 上没有 ls/glob，模型只能靠
// read_file 读目录逐级确认路径，所以 total/truncated 必须明确，否则模型会把截断结果当成全部。
type readDirOutput struct {
	OK        bool          `json:"ok"`
	Path      string        `json:"path"`
	HostID    uint          `json:"hostId,omitempty"`
	IsDir     bool          `json:"isDir"`
	Total     int           `json:"total"`
	Truncated bool          `json:"truncated,omitempty"`
	Entries   []dirEntryOut `json:"entries"`
}

// readDirResult 把目录条目编码为紧凑 JSON。工具结果文本有字符预算硬上限，
// 超长目录若直接序列化会被截成半截 JSON（长路径/中文名尤为明显），
// 这里按字节逐步收缩条目数，宁可少给几条也不能给出无效 JSON。
func (s *Service) readDirResult(hostID uint, dir string) *mcp.ToolResult {
	entries, err := s.listDirEntries(hostID, dir)
	if err != nil {
		return &mcp.ToolResult{
			Content: []mcp.Content{{Type: "text", Text: string(mustJSON(map[string]any{
				"ok": false, "path": dir, "error": "无法读取目录: " + err.Error(),
			}))}},
			IsError: true,
		}
	}
	out := readDirOutput{OK: true, Path: dir, HostID: hostID, IsDir: true, Total: len(entries)}
	keep := len(entries)
	if keep > dirListMaxEntries {
		keep = dirListMaxEntries
	}
	for {
		out.Entries = entries[:keep]
		out.Truncated = keep < len(entries)
		if keep == 0 || len(mustJSON(out)) <= dirListMaxBytes {
			return jsonResult(out)
		}
		next := keep * 3 / 4
		if next >= keep {
			next = keep - 1
		}
		keep = next
	}
}

// listDirEntries 列出目录条目（已按目录优先排序，三条通道语义一致）。
func (s *Service) listDirEntries(hostID uint, dir string) ([]dirEntryOut, error) {
	list, err := s.listDirForTool(hostID, dir)
	if err != nil {
		return nil, err
	}
	// 本机 os.ReadDir 只按名字排序，Agent/SFTP 的返回顺序也各不相同；
	// 这里统一成「目录在前、同类按名称」，三条通道给模型的就是同一种视图。
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].IsDir != list[j].IsDir {
			return list[i].IsDir
		}
		return list[i].Name < list[j].Name
	})
	out := make([]dirEntryOut, 0, len(list))
	for _, e := range list {
		out = append(out, dirEntryOut{Name: e.Name, Path: e.Path, IsDir: e.IsDir, Size: e.Size, ModTime: e.ModTime})
	}
	return out, nil
}

// listDirForTool 按主机类型列目录：面板本机 os.ReadDir、在线 Agent fs_list(browse)、
// 其余回退 SFTP；与资源选择器（ListRefDirs/readHostDir）共用同一套通道，不另起一套路径规则。
func (s *Service) listDirForTool(hostID uint, dir string) ([]refDirEntry, error) {
	if hostID > 0 {
		host, err := s.refHost(hostID)
		if err != nil {
			return nil, err
		}
		if !host.Local {
			return s.readHostDir(host, dir)
		}
	}
	return readLocalRefDir(dir)
}

// missingPathHint 读取失败时的纠错提示：往上找到最近存在的目录并列出条目，
// 让模型能按真实名字改写路径，而不是对一条 Windows 原始错误反复猜同一条路径。
// 权限类错误同样会命中此提示，但列目录成功本身已排除「父目录不存在」。
func (s *Service) missingPathHint(hostID uint, filePath string) string {
	dir := parentHostDir(filePath)
	var entries []dirEntryOut
	var err error
	for i := 0; i < 8 && dir != "" && dir != "."; i++ {
		if entries, err = s.listDirEntries(hostID, dir); err == nil {
			break
		}
		next := parentHostDir(dir)
		if next == dir {
			break
		}
		dir = next
	}
	if err != nil || dir == "" || dir == "." {
		return ""
	}
	missing := strings.Trim(strings.TrimPrefix(filePath, dir), `/\`)
	if missing == "" {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n路径中「%s」在主机上不存在（最近的已存在目录：%s）。该目录下：", missing, dir)
	show := entries
	if len(show) > missingPathHintMax {
		show = show[:missingPathHintMax]
	}
	if len(show) == 0 {
		b.WriteString("（空目录）")
	}
	for _, e := range show {
		b.WriteString("\n  - ")
		b.WriteString(e.Name)
		if e.IsDir {
			b.WriteString("/")
		}
	}
	if len(entries) > len(show) {
		fmt.Fprintf(&b, "\n  …共 %d 个条目", len(entries))
	}
	if sims := similarDirNames(baseNameAny(missing), entries); len(sims) > 0 {
		fmt.Fprintf(&b, "\n相近名称：%s", strings.Join(sims, "、"))
	}
	b.WriteString("\n下一步：把该目录路径传给 read_file 可拿到完整条目清单，确认准确名称后再读取。")
	return b.String()
}

// baseNameAny 取路径最后一段，同时兼容 / 与 \（本机与对端可能不同平台）。
func baseNameAny(p string) string {
	p = strings.TrimRight(p, `/\`)
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		return p[i+1:]
	}
	return p
}

// similarDirNames 前缀/包含匹配（不区分大小写）给出相近条目，最多 5 个。
func similarDirNames(name string, entries []dirEntryOut) []string {
	q := strings.ToLower(strings.TrimSpace(name))
	if q == "" {
		return nil
	}
	out := make([]string, 0, 5)
	for _, e := range entries {
		n := strings.ToLower(e.Name)
		if !strings.HasPrefix(n, q) && !strings.HasPrefix(q, n) && !strings.Contains(n, q) {
			continue
		}
		label := e.Name
		if e.IsDir {
			label += "/"
		}
		out = append(out, label)
		if len(out) >= 5 {
			break
		}
	}
	return out
}

// shouldSuggestPath 通道类失败（无凭据/Agent 离线/通道未初始化）不是路径问题，
// 再列一遍目录只会白白等一次超时，直接不附加提示。
func shouldSuggestPath(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	for _, k := range []string{"未配置 SSH 凭据", "未初始化", "版本过旧", "不在线"} {
		if strings.Contains(msg, k) {
			return false
		}
	}
	return true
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

// rawLine 窗口内的一行：size 含行尾（原始字节），text 是展示文本（去掉 \r）。
type rawLine struct {
	size    int
	text    string
	partial bool // 窗口切断的半行（没有行尾）
}

// splitWindowLines 把窗口字节切成行：bytes 边界保持精确，展示文本去 CR。
func splitWindowLines(data []byte) []rawLine {
	out := make([]rawLine, 0, 64)
	start := 0
	for i := 0; i < len(data); i++ {
		if data[i] != '\n' {
			continue
		}
		end := i
		if end > start && data[end-1] == '\r' {
			end--
		}
		out = append(out, rawLine{size: i - start + 1, text: string(data[start:end])})
		start = i + 1
	}
	if start < len(data) {
		out = append(out, rawLine{size: len(data) - start, text: string(data[start:]), partial: true})
	}
	return out
}

// validUTF8Prefix 按字节上限截断，同时保证不切坏多字节字符。
func validUTF8Prefix(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// readTextData 把字节窗口整形为模型可消费的 JSON：
//   - 丢弃被窗口切断的半行（唯一例外：整窗只有一行超长内容，此时行内分页）；
//   - 按 limit 与 readTextBudgetChars 收缩行数，保证返回的 JSON 永远合法；
//   - tailMode 从窗口末尾往前取行（日志看末尾时预算不够也要保住最新的那几行）；
//   - endByte/nextOffsetBytes 精确落在原始字节边界上，续读不重不漏。
func (s *Service) readTextData(filePath string, hostID uint, win *textWindow, lineStart int, limit int, tailMode, lineNumbers bool) *mcp.ToolResult {
	lines := splitWindowLines(win.Data)
	atEOF := win.Start+int64(len(win.Data)) >= win.Size
	if n := len(lines); n > 0 && lines[n-1].partial && !atEOF && n > 1 {
		lines = lines[:n-1]
	}
	if limit <= 0 {
		limit = defaultTextLimit
	}
	// tail 只保留最新的 limit 行：窗口行数超过行数上限时，删的是靠前的旧行。
	dataStart := 0
	baseDropped := 0
	if tailMode && len(lines) > limit {
		drop := len(lines) - limit
		for i := 0; i < drop; i++ {
			dataStart += lines[i].size
		}
		lines = lines[drop:]
		baseDropped = drop
	}
	maxLines := len(lines)
	if maxLines > limit {
		maxLines = limit
	}

	base := readTextOutput{
		OK:        true,
		Path:      filePath,
		HostID:    hostID,
		FileBytes: win.Size,
		StartByte: win.Start,
	}
	numbered := lineNumbers && lineStart > 0
	baseLine := lineStart + baseDropped
	display := func(from, to int) string {
		if !numbered {
			return strings.Join(lineTexts(lines[from:to]), "\n")
		}
		shown := make([]string, 0, to-from)
		for i := from; i < to; i++ {
			shown = append(shown, fmt.Sprintf("%d\t%s", baseLine+i, lines[i].text))
		}
		return strings.Join(shown, "\n")
	}
	numberedText := func(lineNo int, text string) string {
		return fmt.Sprintf("%d\t%s", lineNo, text)
	}

	// 原始字节偏移前缀和：行尾也算在内，nextOffsetBytes 才能稳稳落在下一行开头。
	prefix := make([]int, maxLines+1)
	prefix[0] = dataStart
	for i := 0; i < maxLines; i++ {
		prefix[i+1] = prefix[i] + lines[i].size
	}

	// render 在给定「原始字节预算」下选出内容；返回原始起点/长度与展示行数。
	render := func(budget int) (text string, rawStart, rawUsed, count, dropped int) {
		if !tailMode {
			for i := 0; i < maxLines; i++ {
				if prefix[i+1] > budget {
					if i == 0 {
						// 首行就超预算：行内截断（不切坏 UTF-8）。
						cut := validUTF8Prefix(lines[0].text, budget)
						text, rawUsed := cut, len(cut)
						if numbered {
							text = numberedText(baseLine, cut)
						}
						return text, 0, rawUsed, 1, 0
					}
					return display(0, i), 0, prefix[i], i, 0
				}
			}
			return display(0, maxLines), 0, prefix[maxLines], maxLines, 0
		}
		// tail：从末尾往前装行，预算不够时牺牲靠前的旧行。
		i := maxLines
		for i > 0 && prefix[maxLines]-prefix[i-1] <= budget {
			i--
		}
		if i == maxLines && maxLines > 0 {
			last := lines[maxLines-1]
			cut := safeTailBytes(last.text, budget)
			start := prefix[maxLines-1] + len(last.text) - len(cut)
			text, rawUsed := cut, len(cut)
			if numbered {
				text = numberedText(baseLine+maxLines-1, cut)
			}
			return text, start, rawUsed, 1, maxLines - 1
		}
		return display(i, maxLines), prefix[i], prefix[maxLines] - prefix[i], maxLines - i, i
	}

	build := func(text string, rawStart, rawUsed, count, dropped int) readTextOutput {
		out := base
		out.Content = text
		out.EndByte = win.Start + int64(rawStart+rawUsed)
		out.HasEarlier = win.Start+int64(rawStart) > 0
		out.Truncated = out.EndByte < win.Size
		if out.Truncated {
			out.NextOffsetBytes = out.EndByte
		}
		if lineStart > 0 {
			startLine := lineStart + baseDropped + dropped
			r := fileLineRange{Start: startLine, End: startLine + count - 1}
			if count == 0 {
				r.End = startLine - 1
			}
			out.Range = &r
		}
		return out
	}

	// 预算留一点余量给旧 Agent 的「版本过旧」说明，避免加完说明后又被外层截断。
	budgetChars := readTextBudgetChars
	if win.LegacyTruncated {
		budgetChars -= 200
	}

	// 二分最大的可行预算：JSON 体积随内容单调不减，多轮逼近即可填满字符预算。
	var bestText string
	var bestRawStart, bestRawUsed, bestCount, bestDropped int
	lo, hi := 0, len(win.Data)
	for lo <= hi {
		mid := lo + (hi-lo)/2
		text, rawStart, rawUsed, count, dropped := render(mid)
		if utf8.RuneCountInString(string(mustJSON(build(text, rawStart, rawUsed, count, dropped)))) <= budgetChars {
			bestText = text
			bestRawStart, bestRawUsed, bestCount, bestDropped = rawStart, rawUsed, count, dropped
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	if bestCount == 0 && len(win.Data) > 0 {
		// 元数据本身占满预算的极端情况：至少给出前/后 512 字节，避免零进度。
		bestText, bestRawStart, bestRawUsed, bestCount, bestDropped = render(smallerInt(len(win.Data), 512))
	}

	final := build(bestText, bestRawStart, bestRawUsed, bestCount, bestDropped)
	if final.Range != nil && final.EndByte >= win.Size && bestCount > 0 {
		total := final.Range.End
		final.Range.Total = &total
	}
	if final.Content == "" && win.Size > 0 && win.Start < win.Size {
		final.Note = "该窗口内没有完整行可展示（可能是一行超长内容）；可增大 maxBytes 或改用 host_exec 处理"
	}
	if win.LegacyTruncated {
		// 旧 Agent 只能从文件头读前缀：nextOffsetBytes 仍然可用于续读
		// （下一次会把前缀扩大再切窗口），但读不到 8MB 以外，必须说明。
		final.Note = fmt.Sprintf("主机 Agent 版本过旧：本次只读取了文件开头的 %d 字节；继续时会重读并扩大前缀（上限 8MB），建议升级主机 Agent", win.Start+int64(len(win.Data)))
	}
	if numbered {
		if final.Note != "" {
			final.Note += "；"
		}
		final.Note += "content 每行前已加「行号<TAB>」；复制片段给 edit_file 时请去掉行号"
	} else if lineNumbers && lineStart == 0 && final.Note == "" {
		final.Note = "当前窗口无法确定起始行号（tailLines/offsetBytes 按字节定位）；需要行号请改用 offset+limit 按行读取"
	}
	return jsonResult(final)
}

// lineTexts 提取展示文本（供 join）。
func lineTexts(lines []rawLine) []string {
	out := make([]string, len(lines))
	for i, ln := range lines {
		out[i] = ln.text
	}
	return out
}

// safeTailBytes 取文本末尾不超过 maxBytes 字节的一段，且不切坏 UTF-8 字符。
func safeTailBytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	start := len(s) - maxBytes
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}

func smallerInt(a, b int) int {
	if a < b {
		return a
	}
	return b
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

func (s *Service) writeRemoteFile(host *model.SshHost, filePath, content string, appendMode bool, mode os.FileMode) error {
	if s.sftp == nil {
		return fmt.Errorf("SSH 文件通道未初始化")
	}
	cli, err := s.sftp.Client(host.ID)
	if err != nil {
		return fmt.Errorf("连接主机 #%d 失败: %w", host.ID, err)
	}
	remotePath := sftpHostPath(host, filePath)
	if !appendMode {
		if dir := parentHostDir(remotePath); dir != "." {
			if err := cli.MkdirAll(dir); err != nil {
				return err
			}
		}
		f, err := cli.Create(remotePath)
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
			_ = cli.Chmod(remotePath, mode)
		}
		return nil
	}
	f, err := cli.OpenFile(remotePath, os.O_WRONLY|os.O_CREATE|os.O_APPEND)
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
		_ = cli.Chmod(remotePath, mode)
	}
	return nil
}

// writeFilePath 按主机类型选择写入通道：本机 os、在线 Agent fs_write、SSH/SFTP 回退。
// 与 readFilePath 对称，agent-only 主机不因为缺少 SSH 凭据而无法写文件。
func (s *Service) writeFilePath(hostID uint, filePath, content string, appendMode bool, mode os.FileMode) error {
	if hostID > 0 {
		host, err := s.refHost(hostID)
		if err != nil {
			return err
		}
		if !host.Local {
			if s.agent != nil && s.agent.Online(hostID) && s.agent.Supports(hostID, "fswrite") {
				if _, err := s.agent.FsWrite(hostID, filePath, []byte(content), appendMode, mode, 30*time.Second); err != nil {
					return fmt.Errorf("写入失败: %w", err)
				}
				return nil
			}
			if !hostHasSSH(host) {
				return fmt.Errorf("主机 #%d 未配置 SSH 凭据，且 Agent 不在线或版本过旧，无法写入文件；请确认主机 Agent 在线并升级到最新版本", hostID)
			}
			return s.writeRemoteFile(host, filePath, content, appendMode, mode)
		}
	}
	return writeLocalFile(filePath, content, appendMode, mode)
}

func hostHasSSH(host *model.SshHost) bool {
	return host != nil && (host.AuthType == "password" || host.AuthType == "key")
}

// sftpHostPath 把主机侧路径统一成 SFTP 服务端更稳妥的 / 分隔形式。
// Windows OpenSSH 的 sftp 子系统接受 /；同时 path.Dir 这类 Unix 语义工具也不会误拆。
func sftpHostPath(host *model.SshHost, filePath string) string {
	if (host != nil && host.OS == "windows") || isWindowsAbsPath(filePath) {
		return strings.ReplaceAll(filePath, `\`, "/")
	}
	return filePath
}

// isWindowsAbsPath 盘符开头的绝对路径（C:\ 或 C:/）。主机 OS 字段可能因
// Agent 从未上线而未知，此时仍能识别 Windows 路径并做 SFTP 分隔符归一。
func isWindowsAbsPath(p string) bool {
	if len(p) < 3 || p[1] != ':' {
		return false
	}
	c := p[0]
	return (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') && (p[2] == '/' || p[2] == '\\')
}

// parentHostDir 跨平台取父目录：兼容 / 与 \，盘符根返回 C:\，其余空路径返回 "."。
func parentHostDir(p string) string {
	trimmed := strings.TrimRight(p, `/\`)
	if trimmed == "" {
		return "."
	}
	if i := strings.LastIndexAny(trimmed, `/\`); i > 0 {
		dir := trimmed[:i]
		if len(dir) == 2 && dir[1] == ':' {
			return dir + "/" // D:\a.txt 的父目录是盘符根 D:/
		}
		return dir
	} else if i == 0 {
		return trimmed[:1]
	}
	if len(trimmed) == 2 && trimmed[1] == ':' {
		return trimmed + "/"
	}
	return "."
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
	// 分隔符归一同时兼容本机与远程 Windows 路径；面板运行在 Linux 时
	// filepath.ToSlash 不会处理反斜杠，这里显式替换。
	clean := strings.ToLower(strings.ReplaceAll(filePath, `\`, "/"))
	clean = path.Clean(clean)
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
