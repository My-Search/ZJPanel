package opsagent

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
)

// 会话附件存储：图片统一压缩后落盘，其它文件原样保存，统一落到
// dataDir/opsagent/attachments/<session|0>/；前端/模型都通过附件 ID 引用，
// 消息与排队项只保存元数据（见 model.OpsAgentAttachmentRef）。
// 上传时 sessionID 可为 0（新建会话前先选附件），发送/建会话时再认领到具体会话。

func (s *Service) attachmentRoot() string {
	if strings.TrimSpace(s.dataDir) == "" {
		return ""
	}
	return filepath.Join(s.dataDir, "opsagent", "attachments")
}

func attachmentExt(mime string) string {
	switch mime {
	case "image/png":
		return ".png"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	default:
		return ".jpg"
	}
}

const maxAttachmentsPerMessage = 8

// MaxAttachmentInputBytes 单个上传附件（图片或普通文件）的原始字节上限。
const MaxAttachmentInputBytes = MaxImageInputBytes

// MaxTextAttachmentBytes 单个文本附件内联进模型上下文的上限；超出截断并注明。
const MaxTextAttachmentBytes = 256 * 1024

// MaxTotalTextAttachmentBytes 一条消息里全部文本附件的内联总上限，避免长日志撑爆请求。
const MaxTotalTextAttachmentBytes = 512 * 1024

// SaveAttachment 保存用户上传的任意附件：图片走高清压缩，其它文件原样落盘。
func (s *Service) SaveAttachment(sessionID uint, kind, name, mime string, data []byte) (*model.OpsAgentAttachment, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("附件内容为空")
	}
	if len(data) > MaxAttachmentInputBytes {
		return nil, fmt.Errorf("附件超过 %dMB，请先压缩或裁剪", MaxAttachmentInputBytes/1024/1024)
	}
	// 只有可解码压缩的栅格图走图片通道；SVG/BMP/TIFF 等转普通文件保存，
	// 避免「支持任意文件」后反而被图片解码器拒收。
	if isRasterImageMime(mime) || isRasterImageMime(detectContentMime(data)) {
		return s.SaveImageAttachment(sessionID, kind, name, mime, data)
	}
	return s.saveFileAttachment(sessionID, kind, name, mime, data)
}

// isRasterImageMime 可交给 PrepareImage 解码压缩的图片类型（与 imaging.go 的支持面一致）。
func isRasterImageMime(mime string) bool {
	switch strings.ToLower(strings.TrimSpace(mime)) {
	case "image/png", "image/jpeg", "image/jpg", "image/gif", "image/webp":
		return true
	}
	return false
}

func (s *Service) saveFileAttachment(sessionID uint, kind, name, declaredMime string, data []byte) (*model.OpsAgentAttachment, error) {
	if s.attachmentRoot() == "" {
		return nil, fmt.Errorf("附件存储目录未配置")
	}
	mime := detectFileMime(data, name, declaredMime)
	if name = strings.TrimSpace(name); name == "" || name == "blob" {
		name = fmt.Sprintf("粘贴文件-%s%s", time.Now().Format("0102-150405"), attachmentFileExt(name, mime))
	}
	dir := filepath.Join(s.attachmentRoot(), fmt.Sprintf("%d", sessionID))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("创建附件目录失败: %w", err)
	}
	base := fmt.Sprintf("%d-%s", time.Now().UnixNano(), pkg.RandomHex(8))
	path := filepath.Join(dir, base+attachmentFileExt(name, mime))
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return nil, fmt.Errorf("写入附件失败: %w", err)
	}
	rec := &model.OpsAgentAttachment{
		SessionID: sessionID, Kind: kind, Name: trunc(name, 200),
		MimeType: mime, Size: int64(len(data)), Path: path,
	}
	if err := s.db.Create(rec).Error; err != nil {
		_ = os.Remove(path)
		return nil, fmt.Errorf("保存附件记录失败: %w", err)
	}
	slog.Info("智能体文件附件已保存", "session", sessionID, "kind", kind, "mime", rec.MimeType,
		"size", rec.Size, "name", rec.Name)
	return rec, nil
}

// detectContentMime 按内容嗅探 MIME（去参数）。
func detectContentMime(data []byte) string {
	ct := http.DetectContentType(data)
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = ct[:i]
	}
	return strings.TrimSpace(ct)
}

var fileMimeByExt = map[string]string{
	".txt": "text/plain", ".log": "text/plain", ".conf": "text/plain", ".ini": "text/plain",
	".md": "text/markdown", ".csv": "text/csv", ".json": "application/json",
	".yaml": "application/yaml", ".yml": "application/yaml", ".xml": "application/xml",
	".html": "text/html", ".htm": "text/html", ".css": "text/css", ".js": "text/javascript",
	".ts": "text/typescript", ".vue": "text/plain", ".sh": "application/x-sh", ".bash": "application/x-sh",
	".py": "text/x-python", ".go": "text/x-go", ".sql": "text/plain", ".toml": "text/plain",
	".env": "text/plain", ".service": "text/plain",
	".pdf": "application/pdf", ".doc": "application/msword",
	".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".xls":  "application/vnd.ms-excel",
	".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	".ppt":  "application/vnd.ms-powerpoint",
	".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	".zip":  "application/zip", ".gz": "application/gzip", ".tar": "application/x-tar",
	".7z": "application/x-7z-compressed", ".rar": "application/vnd.rar",
}

// detectFileMime 普通文件的 MIME：声明头 → 内容嗅探 → 扩展名兜底。
// 内容嗅探常把配置/代码误判成 text/plain 或 application/octet-stream，扩展名只在
// 嗅探结果不具名（octet-stream / 空）或同属文本类时才覆盖，避免把二进制误标成文本。
func detectFileMime(data []byte, name, declared string) string {
	ct := strings.ToLower(strings.TrimSpace(declared))
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = strings.TrimSpace(ct[:i])
	}
	if ct == "" || ct == "application/octet-stream" {
		ct = detectContentMime(data)
	}
	ext := strings.ToLower(filepath.Ext(name))
	if known := fileMimeByExt[ext]; known != "" {
		if ct == "" || ct == "application/octet-stream" || strings.HasPrefix(ct, "text/plain") {
			ct = known
		}
	}
	if ct == "" {
		ct = "application/octet-stream"
	}
	return ct
}

// attachmentFileExt 普通附件的落盘扩展名：优先保留原文件扩展名（只允许字母数字），
// 不可用时按 MIME 兜底，最后退回 .bin。
func attachmentFileExt(name, mime string) string {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(name)))
	if len(ext) >= 2 && len(ext) <= 12 {
		ok := true
		for _, r := range ext[1:] {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9') {
				ok = false
				break
			}
		}
		if ok {
			return ext
		}
	}
	for e, m := range fileMimeByExt {
		if m == mime {
			return e
		}
	}
	if strings.HasPrefix(mime, "text/") {
		return ".txt"
	}
	return ".bin"
}

// SaveImageAttachment 压缩并保存一张图片，返回可直接挂到消息/排队的元数据。
// kind: user（用户上传）| tool（read_file 工具读到的图片）。
func (s *Service) SaveImageAttachment(sessionID uint, kind, name, mime string, data []byte) (*model.OpsAgentAttachment, error) {
	if s.attachmentRoot() == "" {
		return nil, fmt.Errorf("附件存储目录未配置")
	}
	prepared, err := PrepareImage(data, mime)
	if err != nil {
		return nil, err
	}
	if name = strings.TrimSpace(name); name == "" || name == "blob" {
		name = fmt.Sprintf("粘贴图片-%s%s", time.Now().Format("0102-150405"), attachmentExt(prepared.MimeType))
	}
	dir := filepath.Join(s.attachmentRoot(), fmt.Sprintf("%d", sessionID))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("创建附件目录失败: %w", err)
	}
	token := pkg.RandomHex(8)
	base := fmt.Sprintf("%d-%s", time.Now().UnixNano(), token)
	path := filepath.Join(dir, base+attachmentExt(prepared.MimeType))
	if err := os.WriteFile(path, prepared.Data, 0o644); err != nil {
		return nil, fmt.Errorf("写入附件失败: %w", err)
	}
	thumbPath := ""
	if thumb, terr := PrepThumb(prepared.Data); terr == nil {
		thumbPath = filepath.Join(dir, base+"-thumb.jpg")
		if err := os.WriteFile(thumbPath, thumb, 0o644); err != nil {
			thumbPath = ""
		}
	}
	rec := &model.OpsAgentAttachment{
		SessionID: sessionID, Kind: kind, Name: trunc(name, 200),
		MimeType: prepared.MimeType, Size: prepared.TransformedSize,
		Width: prepared.Width, Height: prepared.Height,
		Path: path, ThumbPath: thumbPath,
	}
	if err := s.db.Create(rec).Error; err != nil {
		_ = os.Remove(path)
		if thumbPath != "" {
			_ = os.Remove(thumbPath)
		}
		return nil, fmt.Errorf("保存附件记录失败: %w", err)
	}
	slog.Info("智能体附件已保存", "session", sessionID, "kind", kind, "mime", rec.MimeType,
		"size", rec.Size, "from", len(data), "wh", fmt.Sprintf("%dx%d", rec.Width, rec.Height))
	return rec, nil
}

// AttachmentRef 附件实体转消息引用（不含磁盘路径）。
func AttachmentRef(a *model.OpsAgentAttachment) model.OpsAgentAttachmentRef {
	if a == nil {
		return model.OpsAgentAttachmentRef{}
	}
	return model.OpsAgentAttachmentRef{
		ID: a.ID, Name: a.Name, MimeType: a.MimeType, Size: a.Size, Width: a.Width, Height: a.Height,
	}
}

func attachmentRefs(list []model.OpsAgentAttachment) []model.OpsAgentAttachmentRef {
	if len(list) == 0 {
		return nil
	}
	out := make([]model.OpsAgentAttachmentRef, 0, len(list))
	for i := range list {
		out = append(out, AttachmentRef(&list[i]))
	}
	return out
}

// ValidateAttachments 校验并认领附件：附件必须存在；已属于其他会话的拒绝；session=0 的认领到当前会话。
func (s *Service) ValidateAttachments(sessionID uint, ids []uint) ([]model.OpsAgentAttachment, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	ids = uniqueIDs(ids)
	if len(ids) == 0 {
		return nil, nil
	}
	if len(ids) > maxAttachmentsPerMessage {
		return nil, fmt.Errorf("单条消息最多 %d 个附件", maxAttachmentsPerMessage)
	}
	var list []model.OpsAgentAttachment
	if err := s.db.Where("id IN ?", ids).Find(&list).Error; err != nil {
		return nil, err
	}
	if len(list) != len(ids) {
		return nil, fmt.Errorf("部分附件不存在或已失效，请重新上传")
	}
	for i := range list {
		a := &list[i]
		if a.SessionID != 0 && a.SessionID != sessionID {
			return nil, fmt.Errorf("附件 #%d 不属于当前会话", a.ID)
		}
	}
	for i := range list {
		a := &list[i]
		if a.SessionID == 0 {
			if err := s.db.Model(a).Update("session_id", sessionID).Error; err != nil {
				return nil, err
			}
			a.SessionID = sessionID
		}
	}
	return list, nil
}

func (s *Service) refsOf(ids []uint) []model.OpsAgentAttachmentRef {
	if len(ids) == 0 {
		return nil
	}
	var list []model.OpsAgentAttachment
	s.db.Where("id IN ?", ids).Find(&list)
	out := make([]model.OpsAgentAttachmentRef, 0, len(list))
	for i := range list {
		out = append(out, AttachmentRef(&list[i]))
	}
	return out
}

// GetAttachment 按 ID 取附件实体（HTTP 下载/详情用）。
func (s *Service) GetAttachment(id uint) (*model.OpsAgentAttachment, error) {
	var a model.OpsAgentAttachment
	if err := s.db.First(&a, id).Error; err != nil {
		return nil, fmt.Errorf("附件不存在")
	}
	return &a, nil
}

// copyAttachmentFiles 把一张附件的原图与缩略图复制到目标会话目录，返回新路径。
// 分叉会话需要独立的文件实体：附件按 session_id 分目录，共享同一份文件时
// 任一会话被删除都会把另一边的图片一起删掉。
func (s *Service) copyAttachmentFiles(src *model.OpsAgentAttachment, toSession uint) (string, string, error) {
	if s.attachmentRoot() == "" {
		return "", "", fmt.Errorf("附件存储目录未配置")
	}
	dir := filepath.Join(s.attachmentRoot(), fmt.Sprintf("%d", toSession))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", fmt.Errorf("创建附件目录失败: %w", err)
	}
	base := fmt.Sprintf("%d-%s", time.Now().UnixNano(), pkg.RandomHex(8))
	copyOne := func(from, to string) error {
		data, err := os.ReadFile(from)
		if err != nil {
			return err
		}
		return os.WriteFile(to, data, 0o644)
	}
	ext := filepath.Ext(src.Path)
	if ext == "" {
		ext = attachmentExt(src.MimeType)
	}
	dstPath := filepath.Join(dir, base+ext)
	if src.Path == "" {
		return "", "", fmt.Errorf("附件文件缺失")
	}
	if err := copyOne(src.Path, dstPath); err != nil {
		return "", "", fmt.Errorf("复制附件失败: %w", err)
	}
	dstThumb := ""
	if src.ThumbPath != "" {
		candidate := filepath.Join(dir, base+"-thumb.jpg")
		if err := copyOne(src.ThumbPath, candidate); err == nil {
			dstThumb = candidate
		}
	}
	return dstPath, dstThumb, nil
}

// DeleteSessionAttachments 删除会话附件（含磁盘文件）；DeleteSession/过期清理共用。
func (s *Service) DeleteSessionAttachments(sessionID uint) {
	var list []model.OpsAgentAttachment
	s.db.Where("session_id = ?", sessionID).Find(&list)
	for i := range list {
		if list[i].Path != "" {
			_ = os.Remove(list[i].Path)
		}
		if list[i].ThumbPath != "" {
			_ = os.Remove(list[i].ThumbPath)
		}
	}
	s.db.Where("session_id = ?", sessionID).Delete(&model.OpsAgentAttachment{})
}

// CleanupOrphanAttachments 清理上传后 24h 未发送、且尚未认领到会话的附件（含磁盘文件）。
func (s *Service) CleanupOrphanAttachments(now time.Time) int {
	var list []model.OpsAgentAttachment
	cutoff := now.Add(-24 * time.Hour)
	s.db.Where("session_id = 0 AND created_at < ?", cutoff).Limit(500).Find(&list)
	for i := range list {
		if list[i].Path != "" {
			_ = os.Remove(list[i].Path)
		}
		if list[i].ThumbPath != "" {
			_ = os.Remove(list[i].ThumbPath)
		}
		s.db.Delete(&model.OpsAgentAttachment{}, list[i].ID)
	}
	return len(list)
}

// looksLikeText 内容嗅探：无 NUL 字节且前 8KB 是合法 UTF-8 即视为文本。
// 扩展名/MIME 可能不可靠（配置、日志、代码常被标成 octet-stream），这里再做一道兜底。
func looksLikeText(data []byte) bool {
	probe := data
	if len(probe) > 8192 {
		probe = probe[:8192]
	}
	if bytes.IndexByte(probe, 0) >= 0 {
		return false
	}
	return utf8.Valid(probe)
}

// truncateUTF8 按字节上限截断，同时保证不切断多字节字符。
func truncateUTF8(data []byte, limit int) []byte {
	if len(data) <= limit {
		return data
	}
	cut := data[:limit]
	for len(cut) > 0 && !utf8.Valid(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut
}

// attachmentTexts 把文本附件内容内联进用户消息（模型上下文）。
// 图片不在此处理（走多模态 Parts）；二进制文件只给出文件名/类型/大小，
// 明确告知模型无法直接读取，避免它臆测内容。
func (s *Service) attachmentTexts(refs []model.OpsAgentAttachmentRef) string {
	if len(refs) == 0 {
		return ""
	}
	var b strings.Builder
	total := 0
	for _, ref := range refs {
		// 栅格图走多模态 Parts；SVG 等 image/* 文本格式仍可按文本内联。
		if isRasterImageMime(ref.MimeType) {
			continue
		}
		var a model.OpsAgentAttachment
		if err := s.db.First(&a, ref.ID).Error; err != nil || a.Path == "" {
			continue
		}
		// 只读需要内联的头部：二进制大文件不能被整个读进内存，文本也只取到截断上限。
		f, err := os.Open(a.Path)
		if err != nil {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(f, int64(MaxTextAttachmentBytes)+1))
		_ = f.Close()
		if err != nil || len(data) == 0 {
			continue
		}
		if !looksLikeText(data) {
			fmt.Fprintf(&b, "\n<attached_file name=%q type=%q size=%d>\n（二进制文件，内容未内联；如需处理请让用户提供文本内容或解压后的文件。）\n</attached_file>\n",
				a.Name, a.MimeType, a.Size)
			continue
		}
		remaining := MaxTotalTextAttachmentBytes - total
		if remaining <= 0 {
			fmt.Fprintf(&b, "\n<attached_file name=%q type=%q size=%d>\n（本条消息的文本附件总量已达上限，未内联。）\n</attached_file>\n",
				a.Name, a.MimeType, a.Size)
			continue
		}
		limit := MaxTextAttachmentBytes
		if limit > remaining {
			limit = remaining
		}
		truncated := len(data) > limit
		if truncated {
			data = truncateUTF8(data, limit)
		}
		fmt.Fprintf(&b, "\n<attached_file name=%q type=%q size=%d>\n", a.Name, a.MimeType, a.Size)
		b.Write(data)
		if truncated {
			fmt.Fprintf(&b, "\n…（已截断：仅包含前 %d 字节，原文件 %d 字节；需要完整内容请让用户分段粘贴）", len(data), a.Size)
		}
		b.WriteString("\n</attached_file>\n")
		total += len(data)
	}
	return b.String()
}

func uniqueIDs(ids []uint) []uint {
	m := make(map[uint]struct{}, len(ids))
	out := make([]uint, 0, len(ids))
	for _, id := range ids {
		if id == 0 {
			continue
		}
		if _, ok := m[id]; ok {
			continue
		}
		m[id] = struct{}{}
		out = append(out, id)
	}
	return out
}
