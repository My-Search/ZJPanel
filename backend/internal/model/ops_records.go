package model

import "time"

// 运维台账不随会话删除、分叉或回退。只保存 ID 引用，不使用级联关系。
type OpsRun struct {
	ID         uint      `gorm:"primaryKey" json:"id"`
	SessionID  uint      `gorm:"index" json:"sessionId"`
	Source     string    `json:"source"`
	Mode       string    `json:"mode"`
	Status     string    `json:"status"`
	Steps      int       `json:"steps"`
	Tokens     int       `json:"tokens"`
	DurationMs int64     `json:"durationMs"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// OpsChange 独立变更凭据。快照绑定记录 ID 加密，API 不返回原文。
type OpsChange struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	SessionID uint      `gorm:"index" json:"sessionId"`
	RunID     uint      `gorm:"index" json:"runId"`
	MessageID uint      `gorm:"uniqueIndex" json:"messageId"`
	Tool      string    `json:"tool"`
	Action    string    `json:"action"`
	Operation string    `json:"operation,omitempty"`
	HostID    uint      `json:"hostId"`
	HostName  string    `json:"hostName,omitempty"`
	SiteID    uint      `json:"siteId"`
	SiteNames []string  `gorm:"serializer:json" json:"siteNames,omitempty"`
	Diff      string    `gorm:"-" json:"diff,omitempty"`
	DiffEnc   string    `gorm:"type:text" json:"-"`
	Target    string    `json:"target"`
	Reason    string    `json:"reason"`
	Risk      string    `json:"risk"`
	Approval  string    `json:"approval"`
	Status    string    `gorm:"index" json:"status"`
	Check     string    `json:"check"`
	Evidence  string    `json:"evidence"`
	Before    string    `json:"before"`
	After     string    `json:"after"`
	Recovery  string    `json:"recovery"`
	Revision  string    `json:"-"`
	Snapshot  string    `gorm:"type:text" json:"-"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// OpsIncident 以资源而非告警类型关联；复发单开一条，保留前次结论。
type OpsIncident struct {
	ID          uint       `gorm:"primaryKey" json:"id"`
	Resource    string     `gorm:"index" json:"resource"`
	HostID      uint       `json:"hostId"`
	PreviousID  uint       `json:"previousId"`
	Latest      string     `json:"latest"`
	Severity    int        `json:"severity"`
	Count       int        `json:"count"`
	Status      string     `json:"status"`
	Review      string     `json:"review"`
	ReviewUntil *time.Time `json:"reviewUntil"`
	CreatedAt   time.Time  `json:"createdAt"`
	UpdatedAt   time.Time  `json:"updatedAt"`
}

// OpsSignal 记录一次独立分析机会及其去重计数，不保存事件原始载荷或凭据。
type OpsSignal struct {
	ID         uint      `gorm:"primaryKey" json:"id"`
	IncidentID uint      `gorm:"index" json:"incidentId"`
	SessionID  uint      `gorm:"index" json:"sessionId"`
	Event      string    `json:"event"`
	Severity   int       `json:"severity"`
	Count      int       `json:"count"`
	Status     string    `json:"status"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}
