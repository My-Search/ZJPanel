package backup

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"filippo.io/age"
	"gorm.io/gorm"

	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
)

// 备份包加密：上传到云盘前把 tar.gz 流式加密为 age 格式，避免云盘侧泄露明文。
// 密码存 Setting（backup.crypt，SecretBox 加密落库），手动/定时备份自动加密、恢复自动解密；
// age 为公开格式，灾难恢复时可用 age 命令行 + 该密码在无面板环境下离线解包。

const settingCryptKey = "backup.crypt"

// ageHeaderPrefix age 文件格式头，用于按内容嗅探加密包（不依赖文件名后缀）。
const ageHeaderPrefix = "age-encryption.org/v1"

// CryptConfig 备份包加密配置（密码 SecretBox 加密落库）。
type CryptConfig struct {
	Enabled  bool   `json:"enabled"`
	Password string `json:"password"` // 读回脱敏；保存空值 = 沿用旧密码
}

// CryptView 返回前端的脱敏视图。
type CryptView struct {
	Enabled     bool `json:"enabled"`
	PasswordSet bool `json:"passwordSet"`
}

// 未提供开关与明确关闭不是同一件事。持久化配置、HTTP 和 MCP 共用此校验。
func (c *CryptConfig) UnmarshalJSON(data []byte) error {
	var raw struct {
		Enabled  *bool  `json:"enabled"`
		Password string `json:"password"`
	}
	if err := json.Unmarshal(data, &raw); err != nil || raw.Enabled == nil {
		return i18n.E("backup.crypt_invalid", nil)
	}
	*c = CryptConfig{Enabled: *raw.Enabled, Password: raw.Password}
	return nil
}

// 仅未保存过配置时沿用默认策略，读取故障不能降级为明文备份。
func (s *Service) loadCrypt() (CryptConfig, error) {
	if s.db == nil || s.box == nil {
		return CryptConfig{}, i18n.E("backup.crypt_unavailable", nil)
	}
	var v model.Setting
	err := s.db.Where("key = ?", settingCryptKey).First(&v).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return CryptConfig{}, nil
	}
	if err != nil {
		return CryptConfig{}, i18n.E("backup.crypt_unavailable", nil)
	}
	var cc CryptConfig
	if json.Unmarshal([]byte(v.Value), &cc) != nil {
		return CryptConfig{}, i18n.E("backup.crypt_invalid", nil)
	}
	if cc.Password != "" {
		cc.Password, err = s.box.OpenCtx(pkg.CtxBackupCrypt, cc.Password)
		if err != nil {
			return CryptConfig{}, i18n.E("backup.crypt_invalid", nil)
		}
	}
	if cc.Enabled && strings.TrimSpace(cc.Password) == "" {
		return CryptConfig{}, i18n.E("backup.encryption_password_required", nil)
	}
	return cc, nil
}

func (s *Service) CryptView() (CryptView, error) {
	cc, err := s.loadCrypt()
	if err != nil {
		return CryptView{}, err
	}
	return CryptView{Enabled: cc.Enabled, PasswordSet: cc.Password != ""}, nil
}

// 仅在沿用旧密码时需要有效的旧配置；允许显式设置新密码修复损坏的记录。
func (s *Service) SaveCrypt(cc CryptConfig) error {
	if s.db == nil || s.box == nil {
		return i18n.E("backup.crypt_unavailable", nil)
	}
	if cc.Password == "" {
		prev, err := s.loadCrypt()
		if err != nil {
			return err
		}
		cc.Password = prev.Password
	}
	if (cc.Enabled || cc.Password != "") && strings.TrimSpace(cc.Password) == "" {
		return i18n.E("backup.encryption_password_required", nil)
	}
	enc, err := s.seal(pkg.CtxBackupCrypt, cc.Password)
	if err != nil {
		return err
	}
	cc.Password = enc
	b, err := json.Marshal(cc)
	if err != nil {
		return err
	}
	return s.db.Save(&model.Setting{Key: settingCryptKey, Value: string(b)}).Error
}

func encryptionWriter(dest io.Writer, password string) (io.WriteCloser, error) {
	recipient, err := age.NewScryptRecipient(password)
	if err != nil {
		return nil, fmt.Errorf("加密配置无效: %w", err)
	}
	return age.Encrypt(dest, recipient)
}

// isAgeFile 按内容头嗅探是否 age 加密文件。
func isAgeFile(r *bufio.Reader) bool {
	head, _ := r.Peek(len(ageHeaderPrefix))
	return bytes.Equal(head, []byte(ageHeaderPrefix))
}

// decryptReader 若 r 指向 age 文件则返回解密流，否则原样返回（透明兼容旧明文包）。
func (s *Service) decryptReader(r *bufio.Reader) (io.Reader, error) {
	if !isAgeFile(r) {
		return r, nil
	}
	cc, err := s.loadCrypt()
	if err != nil {
		return nil, err
	}
	if cc.Password == "" {
		return nil, errors.New("备份包已加密：请先在备份设置中配置加密密码")
	}
	id, err := age.NewScryptIdentity(cc.Password)
	if err != nil {
		return nil, fmt.Errorf("解密配置无效: %w", err)
	}
	dr, err := age.Decrypt(r, id)
	if err != nil {
		return nil, fmt.Errorf("备份包解密失败（密码错误或文件损坏）: %w", err)
	}
	return dr, nil
}
