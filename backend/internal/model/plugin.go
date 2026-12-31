package model

import "time"

// PluginRevision 每次切换都保留独立的设置快照。包按摘要复用，不保存或回放资源授权策略。
type PluginRevision struct {
	ID          uint      `gorm:"primaryKey" json:"id"`
	PluginID    string    `gorm:"size:64;index" json:"-"`
	Version     string    `json:"version"`
	Digest      string    `gorm:"size:64" json:"digest"`
	Source      string    `json:"source"`
	Verified    bool      `json:"verified"`
	Approved    bool      `json:"-"`
	Unavailable bool      `json:"unavailable,omitempty"` // 原文件损坏时只保留切换记录，不把损坏包作为恢复点
	CreatedAt   time.Time `json:"createdAt"`
	Permissions []string  `gorm:"serializer:json" json:"permissions"`
	Settings    []byte    `json:"-"`
	Action      string    `json:"action"` // upgrade / rollback / auto_rollback
	ReplacedBy  string    `json:"replacedBy"`
}

// PluginDiagnostic 只持久化宿主生成的诊断，不落库 RPC 入参、返回值或插件自由文本。
type PluginDiagnostic struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	PluginID  string    `gorm:"size:64;index" json:"-"`
	CreatedAt time.Time `json:"createdAt"`
	Kind      string    `json:"kind"`
	Reason    string    `json:"reason"`
}
