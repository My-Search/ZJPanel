package model

import "time"

// PortForward 主机端口映射的期望配置（控制面）。
// 真实 listener 由 zjagent 或面板本机进程持有；本表只存用户意图。
type PortForward struct {
	ID         uint   `gorm:"primaryKey" json:"id"`
	HostID     uint   `gorm:"index;not null" json:"hostId"`
	Name       string `gorm:"size:64" json:"name"`
	Enabled    bool   `gorm:"not null;default:true" json:"enabled"`
	ListenAddr string `gorm:"size:45;not null" json:"listenAddr"`
	ListenPort int    `gorm:"not null" json:"listenPort"`
	Protocol   string `gorm:"size:8;not null" json:"protocol"`
	TargetAddr string `gorm:"size:45;not null" json:"targetAddr"`
	TargetPort int    `gorm:"not null" json:"targetPort"`
	// SourceCIDRs 逗号/空格分隔；空表示不限制来源。
	SourceCIDRs                string    `gorm:"type:text" json:"sourceCidrs"`
	MaxConns                   int       `gorm:"not null;default:0" json:"maxConns"`
	ProxyProtocol              string    `gorm:"size:8;not null;default:none" json:"proxyProtocol"`
	DropExistingOnTargetChange bool      `gorm:"not null;default:false" json:"dropExistingOnTargetChange"`
	CreatedAt                  time.Time `json:"createdAt"`
	UpdatedAt                  time.Time `json:"updatedAt"`
}

func (PortForward) TableName() string { return "port_forwards" }
