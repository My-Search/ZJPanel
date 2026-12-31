package backup

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"zjpanel/backend/internal/i18n"
)

// 备份任务：把创建/上传/下载/恢复等分钟级操作移出 HTTP 请求生命周期，
// 前端经 WS 主题 backup-job 实时看进度、快照接口断线补帧（参照 compose/jobs.go 模式）。
// 全局同一时刻只允许一个任务：打包与恢复会写同一批目录，互斥最简单也最安全。

const (
	jobTopic        = "backup-job"
	maxJobLines     = 4000 // 单任务日志行缓冲上限
	keepJobs        = 20   // 保留的历史任务数（内存与落盘一致）
	jobsFile        = "backup-jobs.json"
	TriggerManual   = "manual"
	TriggerSchedule = "schedule"
)

// 任务类型。
const (
	JobCreate   = "create"
	JobUpload   = "upload"
	JobDownload = "download"
	JobRestore  = "restore"
)

// BackupJob 一次备份/恢复任务。元信息（ID/Kind 等）发布前写定免锁，
// status/输出行等可变部分由 mu 保护，统一经 View() 对外读取。
type BackupJob struct {
	ID        string
	Kind      string // create | upload | download | restore
	Target    string // 备份包名（上传/下载）或勾选项摘要（创建/恢复）
	Trigger   string // manual | schedule
	StartedAt time.Time

	mu      sync.Mutex
	status  string // running | success | error
	errStr  string
	endedAt time.Time
	lines   []string
	trimmed int           // 因超上限被丢弃的行数（lines[0] 的全局行号 = trimmed）
	done    chan struct{} // 任务 goroutine 完全收尾（含落盘/广播）时关闭
}

// JobView 任务快照：元信息 + 自全局行号 Since 起的输出行。
type JobView struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	Target    string    `json:"target"`
	Trigger   string    `json:"trigger"`
	Status    string    `json:"status"`
	Error     string    `json:"error,omitempty"`
	StartedAt time.Time `json:"startedAt"`
	EndedAt   time.Time `json:"endedAt,omitempty"`
	Total     int       `json:"total"` // 当前全局总行数（= 下一行行号）
	Start     int       `json:"start"` // Lines[0] 的全局行号
	Since     int       `json:"since"` // 请求的起点
	Lines     []string  `json:"lines"`
}

// jobRecord 持久化的任务摘要（不含日志行）：重启后仍可查询最近任务状态，
// 与 schedule.lastRun 保持一致；运行中的任务重启后结算为中断。
type jobRecord struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	Target    string    `json:"target"`
	Trigger   string    `json:"trigger"`
	Status    string    `json:"status"`
	Error     string    `json:"error,omitempty"`
	StartedAt time.Time `json:"startedAt"`
	EndedAt   time.Time `json:"endedAt,omitempty"`
}

// jobStore 任务历史文件结构（版本化，损坏可丢弃重建）。
type jobStore struct {
	Version int         `json:"version"`
	Jobs    []jobRecord `json:"jobs"`
}

// record 生成当前任务的持久化摘要（加锁读取可变字段）。
func (j *BackupJob) record() jobRecord {
	j.mu.Lock()
	defer j.mu.Unlock()
	return jobRecord{
		ID: j.ID, Kind: j.Kind, Target: j.Target, Trigger: j.Trigger,
		Status: j.status, Error: j.errStr, StartedAt: j.StartedAt, EndedAt: j.endedAt,
	}
}

// View 生成快照。since 为调用方已持有的全局行号；若落在被丢弃区段则返回现存全部行。
func (j *BackupJob) View(since int) *JobView {
	j.mu.Lock()
	defer j.mu.Unlock()
	v := &JobView{
		ID: j.ID, Kind: j.Kind, Target: j.Target, Trigger: j.Trigger,
		Status: j.status, Error: j.errStr, StartedAt: j.StartedAt, EndedAt: j.endedAt,
		Total: j.trimmed + len(j.lines), Since: since, Lines: []string{},
	}
	start := since - j.trimmed
	if start < 0 {
		start = 0
	}
	if start > len(j.lines) {
		start = len(j.lines)
	}
	v.Start = j.trimmed + start
	v.Lines = append(v.Lines, j.lines[start:]...)
	return v
}

func (j *BackupJob) errText() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.errStr
}

func (j *BackupJob) running() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.status == "running"
}

// finish 置终态（幂等：仅 running 可转移）。
func (j *BackupJob) finish(err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.status != "running" {
		return
	}
	if err != nil {
		j.status = "error"
		loc := i18n.LastSeen()
		if _, ok := i18n.Coded(err); ok {
			j.errStr = i18n.LocalizeDetail(loc, err)
		} else {
			j.errStr = i18n.LocalizeDetail(loc, i18n.Wrap(err, "job.backup.failed", nil))
		}
	} else {
		j.status = "success"
	}
	j.endedAt = time.Now()
}

// push 追加一行输出并实时广播。idx 为全局行号，供前端按序去重、跳号时定向补拉。
func (j *BackupJob) push(s *Service, line string) {
	j.mu.Lock()
	idx := j.trimmed + len(j.lines)
	j.lines = append(j.lines, line)
	if len(j.lines) > maxJobLines {
		drop := len(j.lines) - maxJobLines
		j.lines = j.lines[drop:]
		j.trimmed += drop
	}
	j.mu.Unlock()
	if s.hub != nil {
		b, _ := json.Marshal(map[string]any{"type": "log", "idx": idx, "line": line})
		s.hub.Broadcast(jobTopic, b)
	}
}

// step 返回给打包/上传等长流程的进度回调：每条进度进入任务日志。
func (j *BackupJob) step(s *Service) func(string) {
	return func(line string) { j.push(s, line) }
}

// LatestJob 最近一个任务（无则 nil）。
func (s *Service) LatestJob() *BackupJob {
	s.jobsMu.Lock()
	defer s.jobsMu.Unlock()
	if len(s.jobs) == 0 {
		return nil
	}
	return s.jobs[0]
}

// JobSummaries 历史任务列表（新→旧，不含日志行）。
func (s *Service) JobSummaries() []JobView {
	s.jobsMu.Lock()
	defer s.jobsMu.Unlock()
	out := make([]JobView, 0, len(s.jobs))
	for _, j := range s.jobs {
		out = append(out, *j.View(0))
	}
	return out
}

// loadJobs 启动时加载最近任务摘要；运行中的任务（上次进程退出/重启遗留）
// 标为 error 并注明「面板重启中断」，避免与 schedule.lastRun 矛盾。
// 首次升级且尚无历史文件时，把旧的 schedule.lastRun 迁移为一条摘要，保证立刻一致。
func (s *Service) loadJobs() {
	if s.jobsPath == "" {
		return
	}
	var store jobStore
	data, err := os.ReadFile(s.jobsPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("读取备份任务历史失败", "path", s.jobsPath, "err", err)
			return
		}
	} else if err := json.Unmarshal(data, &store); err != nil {
		slog.Warn("备份任务历史损坏，已按空历史处理", "path", s.jobsPath, "err", err)
		store = jobStore{}
	}
	changed := false
	if len(store.Jobs) == 0 {
		if rec, ok := s.legacyLastRunRecord(); ok {
			store.Jobs = append(store.Jobs, rec)
			changed = true
		}
	}
	if len(store.Jobs) > keepJobs {
		changed = true
	}
	jobs := make([]*BackupJob, 0, len(store.Jobs))
	for _, rec := range store.Jobs {
		if rec.ID == "" || len(jobs) >= keepJobs {
			continue
		}
		status := rec.Status
		switch status {
		case "running":
			status = "error"
			rec.Error = i18n.L("job.backup.interrupted", nil)
			changed = true
		case "success", "error":
		default:
			status = "error"
			changed = true
		}
		jobs = append(jobs, &BackupJob{
			ID: rec.ID, Kind: rec.Kind, Target: rec.Target, Trigger: rec.Trigger,
			StartedAt: rec.StartedAt, status: status, errStr: rec.Error, endedAt: rec.EndedAt,
		})
	}
	sort.SliceStable(jobs, func(i, j int) bool {
		return jobs[i].StartedAt.After(jobs[j].StartedAt)
	})
	s.jobsMu.Lock()
	s.jobs = jobs
	s.jobsMu.Unlock()
	if changed {
		s.persistJobs()
	}
}

// legacyLastRunRecord 把旧版本仅存的 schedule.lastRun 转成一条任务摘要（一次性迁移）。
func (s *Service) legacyLastRunRecord() (jobRecord, bool) {
	lr := s.loadSchedule().LastRun
	if lr == nil || lr.Time.IsZero() {
		return jobRecord{}, false
	}
	status := "success"
	errStr := ""
	if !lr.OK {
		status = "error"
		errStr = lr.Error
		if errStr == "" {
			errStr = i18n.L("job.backup.failed", nil)
		}
	}
	return jobRecord{
		ID: fmt.Sprintf("schedule-%d", lr.Time.UnixMilli()), Kind: JobCreate,
		Target: lr.Name, Trigger: TriggerSchedule, Status: status, Error: errStr,
		StartedAt: lr.Time, EndedAt: lr.Time,
	}, true
}

// persistJobs 原子写回任务摘要（只存摘要不存日志行；写前快照串行化，
// 防止并发 start/finish 互相覆盖同一临时文件）。
func (s *Service) persistJobs() {
	if s.jobsPath == "" {
		return
	}
	s.jobsFileMu.Lock()
	defer s.jobsFileMu.Unlock()
	s.jobsMu.Lock()
	records := make([]jobRecord, 0, len(s.jobs))
	for _, j := range s.jobs {
		records = append(records, j.record())
	}
	s.jobsMu.Unlock()
	data, err := json.MarshalIndent(jobStore{Version: 1, Jobs: records}, "", "  ")
	if err != nil {
		slog.Warn("序列化备份任务历史失败", "err", err)
		return
	}
	if err := os.MkdirAll(filepath.Dir(s.jobsPath), 0o755); err != nil {
		slog.Warn("创建备份任务历史目录失败", "path", s.jobsPath, "err", err)
		return
	}
	tmp := s.jobsPath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		slog.Warn("写入备份任务历史失败", "path", tmp, "err", err)
		return
	}
	if err := os.Rename(tmp, s.jobsPath); err != nil {
		slog.Warn("替换备份任务历史文件失败", "path", s.jobsPath, "err", err)
	}
}

// startJob 注册并异步执行任务；已有任务运行中时拒绝。fn 返回 error 即任务失败。
func (s *Service) startJob(kind, target, trigger string, fn func(j *BackupJob) error) (*BackupJob, error) {
	s.activeMu.Lock()
	if s.active {
		s.activeMu.Unlock()
		return nil, errors.New(i18n.L("job.backup.busy", nil))
	}
	s.active = true
	s.activeMu.Unlock()

	job := &BackupJob{
		ID:        fmt.Sprintf("%s-%d", kind, time.Now().UnixMilli()),
		Kind:      kind,
		Target:    target,
		Trigger:   trigger,
		StartedAt: time.Now(),
		status:    "running",
		done:      make(chan struct{}),
	}
	s.jobsMu.Lock()
	s.jobs = append([]*BackupJob{job}, s.jobs...)
	if len(s.jobs) > keepJobs {
		s.jobs = s.jobs[:keepJobs]
	}
	s.jobsMu.Unlock()
	s.persistJobs()

	go func() {
		defer func() {
			if r := recover(); r != nil {
				job.finish(i18n.E("job.backup.internal", map[string]any{"error": fmt.Sprint(r)}))
			}
			s.persistJobs()
			s.jobDone(job)
			s.activeMu.Lock()
			s.active = false
			s.activeMu.Unlock()
			close(job.done)
		}()
		err := fn(job)
		job.finish(err)
		if err != nil {
			job.push(s, job.errText())
		}
	}()
	return job, nil
}

// jobDone 广播终帧并发布面板事件（notify 订阅后站内信/webhook 联动；
// 手动任务成功不打扰——操作者正在看进度页，只有定时成功与一切失败才进通知）。
func (s *Service) jobDone(j *BackupJob) {
	if s.hub != nil {
		v := j.View(0)
		b, _ := json.Marshal(map[string]any{
			"type": "done", "ok": v.Status == "success", "error": v.Error, "kind": j.Kind, "id": j.ID,
		})
		s.hub.Broadcast(jobTopic, b)
	}
	if s.bus == nil {
		return
	}
	v := j.View(0)
	s.bus.Publish("backup.done", map[string]any{
		"ok": v.Status == "success", "kind": j.Kind, "name": j.Target,
		"trigger": j.Trigger, "error": v.Error,
	})
}

// StartBuild 异步创建备份包；打包完成后统一走 afterBuild（自动上传 + 双保留清理）。
func (s *Service) StartBuild(items []string, trigger string) (*BackupJob, error) {
	items = NormalizeItems(items)
	return s.startJob(JobCreate, strings.Join(items, ","), trigger, func(j *BackupJob) error {
		rec, err := s.Build(items, j.step(s))
		if err != nil {
			// 未生成归档时不能执行上传和清理，但仍要更新最近一次定时结果。
			if trigger == TriggerSchedule {
				s.saveLastRun("", err)
			}
			return err
		}
		j.push(s, i18n.L("job.backup.finished", map[string]any{"name": rec.Name, "size": humanBytes(rec.Size)}))
		return s.afterBuild(j, rec, trigger)
	})
}

// StartUpload 异步上传备份包到远程存储；上传成功后严格按远程配置的保留份数收敛云端旧备份。
func (s *Service) StartUpload(name string, trigger string) (*BackupJob, error) {
	if _, err := s.OpenPath(name); err != nil {
		return nil, err
	}
	return s.startJob(JobUpload, name, trigger, func(j *BackupJob) error {
		if err := s.UploadToRemote(name, j.step(s)); err != nil {
			return err
		}
		j.push(s, i18n.L("job.backup.uploaded", nil))
		if n, err := s.pruneRemoteDetailed(); err != nil {
			j.push(s, i18n.LocalizeDetail(i18n.LastSeen(), i18n.Wrap(err, "job.backup.remote_prune_failed", nil)))
		} else if n > 0 {
			j.push(s, i18n.L("job.backup.remote_pruned", map[string]any{"keep": s.RemoteKeep(), "n": n}))
		}
		return nil
	})
}

// StartDownload 异步从远程存储拉取备份包到本地。
func (s *Service) StartDownload(name string) (*BackupJob, error) {
	if !isSafeName(name) {
		return nil, os.ErrInvalid
	}
	return s.startJob(JobDownload, name, TriggerManual, func(j *BackupJob) error {
		return s.DownloadFromRemote(name, j.step(s))
	})
}

// StartRestore 异步执行恢复（临时包用完即删）。数据库暂存待重启，其他项原位写入。
// 部分写入失败时仍输出统计，但必须将错误传给任务状态、历史和通知。
func (s *Service) StartRestore(tempPath string, items []string) (*BackupJob, error) {
	items = NormalizeItems(items)
	return s.startJob(JobRestore, strings.Join(items, ","), TriggerManual, func(j *BackupJob) error {
		defer s.RemoveTemp(tempPath)
		j.push(s, i18n.L("job.backup.restore_start", nil))
		res, err := s.Restore(tempPath, items, j.step(s))
		if res == nil {
			return err
		}
		for _, e := range res.Errors {
			j.push(s, i18n.L("job.backup.restore_error", map[string]any{"error": e}))
		}
		j.push(s, i18n.L("job.backup.restore_done", map[string]any{
			"restored": len(res.Restored), "skipped": len(res.Skipped), "errors": len(res.Errors),
		}))
		if err != nil {
			return err
		}
		if res.RestartRequired {
			j.push(s, i18n.L("job.backup.restore_restart", nil))
		}
		if s.onRestoreComplete != nil {
			s.onRestoreComplete()
		}
		return nil
	})
}

// humanBytes 人类可读的字节数（日志展示用）。
func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.2fGB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1fMB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1fKB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%dB", n)
	}
}
