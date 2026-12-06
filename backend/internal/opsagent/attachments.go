package opsagent

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
)

// 会话附件存储：图片统一压缩后落到 dataDir/opsagent/attachments/<session|0>/，
// 前端/模型都通过附件 ID 引用，消息与排队项只保存元数据（见 model.OpsAgentAttachmentRef）。
// 上传时 sessionID 可为 0（新建会话前先选图），发送/建会话时再认领到具体会话。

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
		return nil, fmt.Errorf("单条消息最多 %d 张图片", maxAttachmentsPerMessage)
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
