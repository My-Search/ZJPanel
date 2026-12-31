package model

import "time"

// DefenseRevision 每次保存、恢复继承、回滚都新增一版。分组与单主机优先级按完整策略解析。
type DefenseRevision struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	Scope     string    `gorm:"index;size:128" json:"scope"`
	Inherit   bool      `json:"inherit"`
	Policy    string    `gorm:"type:text" json:"-"`
	CreatedAt time.Time `json:"createdAt"`
}

// DefenseEvent 与普通控制面日志分开，按 (host_id,uid) 对离线重传做幂等。
type DefenseEvent struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	HostID    uint      `gorm:"uniqueIndex:idx_def_uid;index:idx_def_time;index:idx_def_state" json:"hostId"`
	UID       string    `gorm:"size:64;uniqueIndex:idx_def_uid" json:"-"`
	AgentID   string    `gorm:"size:64" json:"agentId"`
	Kind      string    `gorm:"index;size:48" json:"kind"`
	Category  string    `gorm:"size:24;index" json:"category"`
	Severity  string    `gorm:"size:16" json:"severity"`
	IP        string    `gorm:"index;size:45" json:"ip"`
	User      string    `gorm:"size:128" json:"user"`
	Country   string    `gorm:"size:8" json:"country"`
	Path      string    `json:"path"`
	Process   string    `json:"process"`
	Method    string    `json:"method"`
	Action    string    `json:"action"`
	Count     int       `json:"count"`
	State     string    `gorm:"size:24;index:idx_def_state" json:"state"`
	Evidence  string    `gorm:"type:text" json:"evidence"`
	Time      time.Time `gorm:"index:idx_def_time" json:"time"`
	CreatedAt time.Time `gorm:"index" json:"receivedAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// DefenseAction 记录事件流转及人工处置，不覆盖原始证据。
type DefenseAction struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	HostID    uint      `gorm:"index" json:"hostId"`
	EventID   uint      `gorm:"index" json:"eventId"`
	Action    string    `json:"action"`
	Note      string    `json:"note"`
	CreatedAt time.Time `json:"createdAt"`
}

// DefenseCheck 只追加历史，每个 kind 的最新记录即当前检查结果。
type DefenseCheck struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	HostID    uint      `gorm:"index:idx_def_check" json:"hostId"`
	Kind      string    `gorm:"index:idx_def_check" json:"kind"`
	State     string    `json:"state"`
	Result    string    `gorm:"type:text" json:"-"`
	Error     string    `json:"error,omitempty"`
	CreatedAt time.Time `gorm:"index" json:"checkedAt"`
}
