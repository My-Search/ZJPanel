package model

import "time"

// SiteCheckConfig 站点探测配置：每站一行，缺失时按全局默认解释。
// 零值有明确含义（例如 IntervalSec=0 表示跟随全局），因此保存时不要用
// GORM 的 Update 跳过零值，见 sitecheck.NormalizeConfig 与 upsert 调用。
type SiteCheckConfig struct {
	SiteID uint `gorm:"primaryKey" json:"siteId"`

	Enabled     bool `json:"enabled"`
	IntervalSec int  `json:"intervalSec"` // 0=跟随全局；否则 30-3600
	TimeoutSec  int  `json:"timeoutSec"`  // 0=默认 10；否则 1-60

	Method    string `gorm:"size:8" json:"method"` // GET | HEAD
	Path      string `gorm:"size:255" json:"path"`
	TargetURL string `gorm:"size:512" json:"targetUrl"` // 空=本机回环；绝对 URL=自定义/公网拨测
	UserAgent string `gorm:"size:255" json:"userAgent"`

	FollowRedirects bool `json:"followRedirects"`
	MaxRedirects    int  `json:"maxRedirects"`

	ExpectedStatus  []int             `gorm:"serializer:json" json:"expectedStatus"`
	ExpectedText    string            `gorm:"size:512" json:"expectedText"`
	NotExpectedText string            `gorm:"size:512" json:"notExpectedText"`
	ValidateSSL     bool              `json:"validateSsl"`
	Headers         map[string]string `gorm:"serializer:json" json:"headers"`

	AlertEnabled          bool  `json:"alertEnabled"`
	AlertStatusCodes      []int `gorm:"serializer:json" json:"alertStatusCodes"`
	AlertNetworkErrors    bool  `json:"alertNetworkErrors"`
	AlertFailureThreshold int   `json:"alertFailureThreshold"` // 0=默认 2
	AlertRecoveryEnabled  bool  `json:"alertRecoveryEnabled"`
	AlertCooldownSec      int   `json:"alertCooldownSec"` // 0=默认 900

	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// SiteCheckState 站点探测的告警/冷却状态，随探测轮次持久化，重启不重复告警。
type SiteCheckState struct {
	SiteID uint `gorm:"primaryKey" json:"siteId"`

	LastStatus          string     `gorm:"size:16" json:"lastStatus"`
	ConsecutiveFailures int        `json:"consecutiveFailures"`
	FailureNotified     bool       `json:"failureNotified"`
	LastNotifiedAt      *time.Time `json:"lastNotifiedAt"`
	LastCheckedAt       *time.Time `json:"lastCheckedAt"`
	// CertAlertBucket 最近一次已提醒的证书到期档位（30/15/7/3/1），
	// 0 表示尚未提醒或证书已续期到 30 天以外。
	CertAlertBucket int `json:"certAlertBucket"`

	UpdatedAt time.Time `json:"updatedAt"`
}

// SiteCheckSample 一次探测结果样本，用于最近 30 天的可用率与延迟走势。
type SiteCheckSample struct {
	ID     uint      `gorm:"primaryKey" json:"id"`
	SiteID uint      `gorm:"index:idx_site_check_sample,priority:1" json:"siteId"`
	At     time.Time `gorm:"index:idx_site_check_sample,priority:2;index:idx_site_check_sample_at" json:"at"`

	Status    string `gorm:"size:16" json:"status"`
	Code      int    `json:"code"`
	LatencyMs int64  `json:"latencyMs"`
	CertDays  int    `json:"certDays"` // -1=未取到证书
	ErrorType string `gorm:"size:32" json:"errorType"`
}
