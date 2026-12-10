// Package paneltz 管理「面板时区」偏好。
//
// 与时区相关的行为统一在这里取当前值：
//   - 面板时区由前端首次登录时按浏览器时区落种子（Setting ui.timezone），之后保持稳定，
//     设置页可手动改；
//   - 系统定时任务（定时巡检、备份、证书、更新检查、清理、定时任务插件）与页面时间显示
//     统一按此时区解释；
//   - 尚未设置时回退进程本地时区（容器内即 TZ 环境变量，默认 Asia/Shanghai）。
//
// 时区变更会同步通知订阅者（如共享 cron 用新位置重建调度器）。
package paneltz

import (
	"sync"
	"sync/atomic"
	"time"
)

// SettingKey 是 Setting 表中保存面板时区的键，值为 IANA 时区名（如 Asia/Shanghai）。
const SettingKey = "ui.timezone"

// current 当前生效时区；零值未设置时回退 time.Local。
var current atomic.Pointer[time.Location]

var (
	subMu  sync.Mutex
	subSeq uint64
	subs   = map[uint64]func(*time.Location){}
)

func init() {
	current.Store(time.Local)
}

// Current 返回当前生效时区（供 cron/时间格式化使用）。永远非 nil。
func Current() *time.Location {
	if loc := current.Load(); loc != nil {
		return loc
	}
	return time.Local
}

// Now 返回落在面板时区的当前时刻（时刻不变，仅 Location 不同；供拼装展示用时间字符串）。
func Now() time.Time {
	return time.Now().In(Current())
}

// IsKnown 判断名称是否为可解析的 IANA 时区（依赖 tzdata，二进制已内嵌 time/tzdata）。
func IsKnown(tz string) bool {
	if tz == "" {
		return false
	}
	_, err := time.LoadLocation(tz)
	return err == nil
}

// Set 校验并应用时区，成功后通知订阅者。名称非法时返回错误且保持原值。
func Set(tz string) error {
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return err
	}
	SetLocation(loc)
	return nil
}

// SetLocation 直接应用一个已解析的时区（启动时恢复偏好用，可跳过名称校验）。
func SetLocation(loc *time.Location) {
	if loc == nil {
		return
	}
	prev := Current()
	changed := prev.String() != loc.String()
	current.Store(loc)
	if !changed {
		return
	}
	subMu.Lock()
	list := make([]func(*time.Location), 0, len(subs))
	for _, fn := range subs {
		list = append(list, fn)
	}
	subMu.Unlock()
	for _, fn := range list {
		fn(loc)
	}
}

// Subscribe 注册时区变更回调（同步调用），返回取消函数。
func Subscribe(fn func(*time.Location)) func() {
	if fn == nil {
		return func() {}
	}
	subMu.Lock()
	subSeq++
	id := subSeq
	subs[id] = fn
	subMu.Unlock()
	return func() {
		subMu.Lock()
		delete(subs, id)
		subMu.Unlock()
	}
}
