package backup

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
	"gorm.io/gorm"

	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/model"
)

// 备份收尾策略：打包成功后（可选）自动上传远程，最后统一把本地与远程收敛到各自
// 配置的保留份数（本地 keep 0..999，0=全部删除；云端 remoteKeep 1..999，1=仅保留最新）。
// 手动触发与定时触发走同一套 afterBuild 流程。配置存 Setting 表（backup.schedule /
// backup.remote），调度走 boot 注入的共享 cron；结果经 bus.Publish("backup.done") 通知
// （notify 订阅后站内信/webhook 联动）。

const (
	settingScheduleKey  = "backup.schedule"
	defaultScheduleCron = "0 3 * * *" // 每天 03:00
	defaultScheduleKeep = 10          // 默认本地保留最近 10 份
)

// ScheduleLastRun 最近一次定时备份的结果（设置页展示）。
type ScheduleLastRun struct {
	Time  time.Time `json:"time"`
	OK    bool      `json:"ok"`
	Name  string    `json:"name"`
	Error string    `json:"error,omitempty"`
}

// ScheduleConfig 备份策略配置（定时触发 + 手动/定时共用的收尾策略，持久化为 Setting 行）。
// 云端保留份数跟远程存储通道走（见 RemoteConfig.RemoteKeep）。
type ScheduleConfig struct {
	Enabled      bool             `json:"enabled"`
	Cron         string           `json:"cron"`
	Items        []string         `json:"items"`
	UploadRemote bool             `json:"uploadRemote"` // 打包成功后自动上传到已授权的远程存储（手动/定时均生效）
	Keep         int              `json:"keep"`         // 本地保留份数：0 = 全部删除（需开启上传），1 = 仅保留最新一份
	LastRun      *ScheduleLastRun `json:"lastRun,omitempty"`
}

// ScheduleView 返回给前端的配置 + 下次执行时间。
type ScheduleView struct {
	ScheduleConfig
	NextRun time.Time `json:"nextRun"`
}

// Scheduler 面板共享 cron 的最小接口（boot 注入 cronWrap，见 boot/run.go）。
type Scheduler interface {
	AddFunc(spec string, fn func()) any
	RemoveByID(id any)
	NextByID(id any) time.Time
}

// loadSchedule 读取定时配置并归一（缺失/损坏时回退默认值；db 未注入的单测场景回默认）。
func (s *Service) loadSchedule() ScheduleConfig {
	sc := ScheduleConfig{Cron: defaultScheduleCron, Items: append([]string(nil), AllItems...), Keep: defaultScheduleKeep}
	if s.db == nil {
		return sc
	}
	var v model.Setting
	if err := s.db.Where("key = ?", settingScheduleKey).First(&v).Error; err != nil {
		return sc
	}
	if json.Unmarshal([]byte(v.Value), &sc) != nil {
		sc = ScheduleConfig{Cron: defaultScheduleCron, Items: append([]string(nil), AllItems...), Keep: defaultScheduleKeep}
	}
	sc.Cron = strings.TrimSpace(sc.Cron)
	sc.Items = NormalizeItems(sc.Items)
	sc.Keep = clampKeep(sc.Keep)
	return sc
}

func clampKeep(n int) int {
	if n < 0 {
		return 0
	}
	if n > 999 {
		return 999
	}
	return n
}

// persistSchedule 原样落库（调用方负责 LastRun 保留）。
func (s *Service) persistSchedule(sc ScheduleConfig) error {
	b, err := json.Marshal(sc)
	if err != nil {
		return err
	}
	return s.db.Save(&model.Setting{Key: settingScheduleKey, Value: string(b)}).Error
}

// ScheduleView 当前配置 + 下次执行时间。
func (s *Service) ScheduleView() *ScheduleView {
	s.schedMu.Lock()
	sched, id := s.sched, s.schedID
	s.schedMu.Unlock()
	v := &ScheduleView{ScheduleConfig: s.loadSchedule()}
	if sched != nil && id != nil && v.Enabled {
		v.NextRun = sched.NextByID(id)
	}
	return v
}

// SaveSchedule 校验并保存定时配置；调度器可用时立即重排（cert scheduleTask 同款模式）。
func (s *Service) SaveSchedule(sc ScheduleConfig) (*ScheduleView, error) {
	sc.Cron = strings.TrimSpace(sc.Cron)
	if sc.Cron == "" {
		sc.Cron = defaultScheduleCron
	}
	if _, err := cron.ParseStandard(sc.Cron); err != nil {
		return nil, fmt.Errorf("cron 表达式无效: %v", err)
	}
	sc.Items = NormalizeItems(sc.Items)
	sc.Keep = clampKeep(sc.Keep)
	// 本地保留 0 份 = 同步完立即删本地，必须配合自动上传，否则面板将没有任何副本。
	if sc.Keep == 0 && !sc.UploadRemote {
		return nil, errors.New("本地保留 0 份必须开启「自动上传到远程存储」，否则面板将没有任何本地备份")
	}
	// LastRun 属于运行状态，不随前端回传覆盖。
	sc.LastRun = s.loadSchedule().LastRun
	if err := s.persistSchedule(sc); err != nil {
		return nil, err
	}
	s.reschedule(sc)
	slog.Info("备份收尾策略已保存", "enabled", sc.Enabled, "cron", sc.Cron,
		"keep", sc.Keep, "uploadRemote", sc.UploadRemote)
	return s.ScheduleView(), nil
}

// StartScheduler 注入共享 cron 并按已存配置注册任务（boot 启动时调用一次）。
func (s *Service) StartScheduler(sched Scheduler) {
	s.schedMu.Lock()
	s.sched = sched
	s.schedMu.Unlock()
	s.reschedule(s.loadSchedule())
}

// reschedule 按 cfg 重排定时任务（加锁；sched 未注入时仅跳过）。
func (s *Service) reschedule(sc ScheduleConfig) {
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	if s.sched == nil {
		return
	}
	if s.schedID != nil {
		s.sched.RemoveByID(s.schedID)
		s.schedID = nil
	}
	if !sc.Enabled {
		return
	}
	s.schedID = s.sched.AddFunc(sc.Cron, s.runScheduled)
}

// runScheduled cron 触发入口：已有任务执行中则本次跳过（不排队，下个周期再试）。
func (s *Service) runScheduled() {
	cfg := s.loadSchedule()
	if !cfg.Enabled {
		return
	}
	if _, err := s.StartBuild(cfg.Items, TriggerSchedule); err != nil {
		slog.Info("定时备份本轮跳过", "reason", err)
	}
}

// afterBuild 打包收尾（手动与定时统一流程）：自动上传 → 最后一步把本地与远程
// 严格收敛到各自配置的保留份数（0 份=清空，1 份=仅最新）。打包本身已成功；上传失败时
// 本轮跳过清理（本地新包兜底保留），仅作为任务错误上报。上传未开启或上传成功时，
// 即使远程未自动上传，也会按远程保留份数把云端已有旧包收敛到配置数量。
func (s *Service) afterBuild(j *BackupJob, rec *BackupRecord, trigger string) error {
	cfg := s.loadSchedule()
	var uploadErr error
	if cfg.UploadRemote {
		j.push(s, i18n.L("job.backup.schedule_upload", nil))
		if err := s.UploadToRemote(rec.Name, j.step(s)); err != nil {
			uploadErr = err
			j.push(s, i18n.LocalizeDetail(i18n.LastSeen(), i18n.Wrap(err, "job.backup.schedule_upload_failed", nil)))
		} else {
			j.push(s, i18n.L("job.backup.schedule_upload_done", nil))
		}
	}
	if uploadErr == nil {
		// 收尾第 1 步：本地保留份数（0 = 全部删除，含刚生成的这份）。
		if n := s.pruneKeep(cfg.Keep); n > 0 || cfg.Keep == 0 {
			if cfg.Keep == 0 {
				j.push(s, i18n.L("job.backup.schedule_local_keep0", nil))
			} else {
				j.push(s, i18n.L("job.backup.schedule_local_pruned", map[string]any{"keep": cfg.Keep, "n": n}))
			}
		}
		// 收尾第 2 步：远程保留份数（至少 1 份；按文件名时间戳保留最新）。
		if n, err := s.pruneRemoteDetailed(); err != nil {
			j.push(s, i18n.LocalizeDetail(i18n.LastSeen(), i18n.Wrap(err, "job.backup.remote_prune_failed", nil)))
		} else if n > 0 {
			j.push(s, i18n.L("job.backup.schedule_remote_pruned", map[string]any{"keep": s.RemoteKeep(), "n": n}))
		}
	}
	if trigger == TriggerSchedule {
		s.saveLastRun(rec.Name, uploadErr)
	}
	return uploadErr
}

// saveLastRun 更新最近一次定时备份结果（尽力而为，失败只影响设置页展示）。
func (s *Service) saveLastRun(name string, jobErr error) {
	if s.db == nil {
		return
	}
	last := ScheduleLastRun{Time: time.Now(), OK: jobErr == nil, Name: name}
	if jobErr != nil {
		last.Error = jobErr.Error()
	}
	// 只更新已有策略的运行结果。读取设置失败时不能把默认策略写回数据库，
	// 也不能用打包前的旧值覆盖管理员刚保存的保留份数或调度时间。
	b, err := json.Marshal(last)
	if err == nil {
		err = s.db.Model(&model.Setting{}).Where("key = ?", settingScheduleKey).
			UpdateColumn("value", gorm.Expr("json_set(value, '$.lastRun', json(?))", string(b))).Error
	}
	if err != nil {
		slog.Warn("定时备份结果记录失败", "err", err)
	}
}

// pruneKeep 按本地保留份数清理旧备份，使本地恰好收敛到 keep 份（keep=0 清空）。
// 「最新」按文件名内时间戳判定而非 mtime；只动 zjpanel-backup-* 前缀产物，
// restore-*.tar.gz 临时包与外来文件不碰。返回成功清理数量。
func (s *Service) pruneKeep(keep int) int {
	if keep < 0 {
		keep = 0
	}
	list, err := s.List()
	if err != nil {
		slog.Warn("本地备份保留清理失败：列举异常", "err", err)
		return 0
	}
	var names []string
	for _, rec := range list {
		if isBackupObjectName(rec.Name) {
			names = append(names, rec.Name)
		}
	}
	sortBackupNamesNewestFirst(names)
	removed := 0
	for i, name := range names {
		if i < keep {
			continue
		}
		if err := s.Delete(name); err == nil {
			removed++
		} else {
			slog.Warn("清理本地备份失败", "name", name, "err", err)
		}
	}
	return removed
}

// pruneRemoteDetailed 按云端保留份数清理远程备份并返回错误（任务日志要展示失败原因）。
// 未配置/未启用远程存储时返回 (0, nil)；keep 语义与本地一致：1 = 仅保留最新一份。
func (s *Service) pruneRemoteDetailed() (int, error) {
	rc := s.loadRemote()
	if !rc.Enabled || rc.Kind == StorageLocal || rc.Kind == "" {
		return 0, nil
	}
	prov, err := s.remoteProvider(rc)
	if err != nil || prov == nil {
		return 0, err
	}
	names, err := prov.List()
	if err != nil {
		slog.Warn("清理云端备份失败：列举异常", "err", err)
		return 0, fmt.Errorf("列举远程备份失败: %w", err)
	}
	keep := s.effectiveRemoteKeep(rc)
	return pruneRemoteNames(prov.Delete, names, keep), nil
}

// pruneRemote 按远程配置中的云端保留份数清理旧远程备份（最小 1 份）。
func (s *Service) pruneRemote() int {
	n, err := s.pruneRemoteDetailed()
	if err != nil {
		slog.Warn("清理云端备份失败", "err", err)
	}
	return n
}

// pruneRemoteNames 从远程对象名清单中删除 keep 之外的 zjpanel-backup-*（含 .tar.gz.enc）。
// 对象名带时间戳（zjpanel-backup-<ts>[.tar.gz][.enc]），按基础名倒序即时间倒序；
// keep=0 清空全部备份对象（正常配置的最小值为 1）。
func pruneRemoteNames(del func(string) error, names []string, keep int) int {
	if keep < 0 {
		keep = 0
	}
	var olds []string
	for _, n := range names {
		if isBackupObjectName(n) {
			olds = append(olds, n)
		}
	}
	sortBackupNamesNewestFirst(olds)
	removed := 0
	for i, n := range olds {
		if i < keep {
			continue
		}
		if err := del(n); err == nil {
			removed++
		} else {
			slog.Warn("清理云端备份失败", "name", n, "err", err)
		}
	}
	return removed
}
