package compose

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"sync"
	"time"

	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
)

// ===================== Compose 操作后台任务 =====================
// up/down/restart 的异步执行：逐行广播到 WS 主题 compose-act-<projectId>-<file>（前端实时滚动显示），
// 行缓冲保留在内存，供快照接口补齐（WS 断连丢帧、页面刷新后恢复实时视图）。
// 每个项目的每个文件仅保留最新一个任务，新任务自动覆盖旧任务；一级与二级互不影响。

const maxJobLines = 4000

// actionIdleTimeout 任务空闲上限：连续这么久没有任何输出才判定卡死并终止。
// compose 单步本身可能很慢（构建、导出镜像层、拉镜像），但它们都会持续刷进度；
// 用「无输出时长」而不是「总时长」做上限，才不会把正常的长构建误杀。
// 变量而非常量：测试需要缩短它。
var actionIdleTimeout = 8 * time.Minute

// ActionJob 一次 compose 生命周期操作。元信息（ID/Project 等）发布前写定免锁，
// status/输出行等可变部分由 mu 保护，统一经 View() 对外读取。
type ActionJob struct {
	ID        string
	ProjectID uint
	Project   string
	File      string // 空 = 一级；二级存文件名
	Action    string
	StartedAt time.Time

	mu       sync.Mutex
	status   string // running | success | error
	errStr   string
	endedAt  time.Time
	lines    []string
	trimmed  int                // 因超上限被丢弃的行数（lines[0] 的全局行号 = trimmed）
	cancel   context.CancelFunc // 运行期装入，供 StopAction 中断进程；结束时清空
	stopped  bool               // 用户手动停止（收尾文案与空闲超时区分）
	timedOut bool               // 空闲看门狗触发的终止
}

// JobView 任务快照：元信息 + 自全局行号 Start 起的输出行
type JobView struct {
	ID        string    `json:"id"`
	ProjectID uint      `json:"projectId"`
	Project   string    `json:"project"`
	File      string    `json:"file"`
	Action    string    `json:"action"`
	Status    string    `json:"status"`
	Error     string    `json:"error,omitempty"`
	StartedAt time.Time `json:"startedAt"`
	EndedAt   time.Time `json:"endedAt,omitempty"`
	Total     int       `json:"total"` // 当前全局总行数（= 下一行行号）
	Start     int       `json:"start"` // Lines[0] 的全局行号
	Since     int       `json:"since"` // 请求的起点
	Lines     []string  `json:"lines"`
}

// View 生成快照。since 为调用方已持有的全局行号；若落在被丢弃区段则返回现存全部行。
func (j *ActionJob) View(since int) *JobView {
	j.mu.Lock()
	defer j.mu.Unlock()
	v := &JobView{
		ID: j.ID, ProjectID: j.ProjectID, Project: j.Project, File: j.File, Action: j.Action,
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

// push 追加一行输出并实时广播。idx 为全局行号，供前端按序去重、跳号时定向补拉。
func (j *ActionJob) push(s *Service, line string) {
	j.mu.Lock()
	idx := j.trimmed + len(j.lines)
	j.lines = append(j.lines, line)
	if len(j.lines) > maxJobLines {
		drop := len(j.lines) - maxJobLines
		j.lines = j.lines[drop:]
		j.trimmed += drop
	}
	j.mu.Unlock()
	b, _ := json.Marshal(map[string]any{"type": "log", "idx": idx, "line": line})
	s.hub.Broadcast(s.actionTopic(j.ProjectID, j.File), b)
}

// finish 置终态（幂等：仅 running 可转移）
func (j *ActionJob) finish(err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.status != "running" {
		return
	}
	if err != nil {
		j.status = "error"
		j.errStr = err.Error()
	} else {
		j.status = "success"
	}
	j.endedAt = time.Now()
}

func (j *ActionJob) running() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.status == "running"
}

// attachCancel 登记取消函数；任务已结束时立即丢弃（避免对已结束任务再发 cancel）。
func (j *ActionJob) attachCancel(cancel context.CancelFunc) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.status != "running" {
		return
	}
	j.cancel = cancel
}

// requestStop 手动终止运行中的任务；没有运行中任务时返回 false。
func (j *ActionJob) requestStop() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.status != "running" || j.cancel == nil {
		return false
	}
	j.stopped = true
	j.cancel()
	return true
}

// markTimedOut 空闲看门狗收敛：结束后由 runAction 读回状态决定收尾文案。
func (j *ActionJob) markTimedOut() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.timedOut = true
}

func (j *ActionJob) stopRequested() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.stopped
}

func (j *ActionJob) idleTimedOut() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.timedOut
}

// actionTopic 该项目某个文件操作任务的 WS 主题。
// 主题带文件名：一级与二级可并发执行，输出不能串线；文件名为空（一级）时退回旧主题名。
func (s *Service) actionTopic(projectID uint, file string) string {
	if file == "" {
		return fmt.Sprintf("compose-act-%d", projectID)
	}
	return fmt.Sprintf("compose-act-%d-%s", projectID, file)
}

// jobKey 任务表键：项目 + 文件（一级用空串）。
func jobKey(id uint, file string) string {
	return fmt.Sprintf("%d|%s", id, file)
}

// StartAction 异步执行 compose 生命周期操作，立即返回任务；同一项目的同一文件已有执行中任务时拒绝。
// file 为空表示一级文件。实时输出经 WS 主题推送，最终结果以 done 帧与快照接口为准。
func (s *Service) StartAction(id uint, file, action string) (*ActionJob, error) {
	var rec model.ComposeProject
	if err := s.db.First(&rec, id).Error; err != nil {
		return nil, fmt.Errorf("项目不存在")
	}
	args, err := s.actionArgs(&rec, file, action)
	if err != nil {
		return nil, err
	}
	// 任务归属按「规整后的实际文件」记，一级统一为空串，避免调用方传与不传产生两份任务。
	name, err := resolveComposeFile(rec.Dir, file)
	if err != nil {
		return nil, err
	}
	primary, _ := primaryComposeFile(rec.Dir)
	key := jobKey(id, composeFileValue(name, primary))
	s.jobsMu.Lock()
	if cur := s.jobs[key]; cur != nil && cur.running() {
		s.jobsMu.Unlock()
		return nil, fmt.Errorf("该文件已有任务在执行（%s），请等待完成后再操作", cur.Action)
	}
	project := rec.Name
	if project == "" {
		project = filepath.Base(rec.Dir)
	}
	job := &ActionJob{
		ID:        fmt.Sprintf("%d-%d", id, time.Now().UnixMilli()),
		ProjectID: id,
		Project:   project,
		File:      composeFileValue(name, primary),
		Action:    action,
		StartedAt: time.Now(),
		status:    "running",
	}
	s.jobs[key] = job
	s.jobsMu.Unlock()
	go s.runAction(&rec, job, args)
	return job, nil
}

// LatestJob 项目某个文件最近一次操作任务（file 空=一级；无任务返回 nil）
func (s *Service) LatestJob(id uint, file string) *ActionJob {
	var rec model.ComposeProject
	if err := s.db.First(&rec, id).Error; err != nil {
		return nil
	}
	name, err := resolveComposeFile(rec.Dir, file)
	if err != nil {
		return nil
	}
	primary, _ := primaryComposeFile(rec.Dir)
	s.jobsMu.Lock()
	defer s.jobsMu.Unlock()
	return s.jobs[jobKey(id, composeFileValue(name, primary))]
}

// StopAction 手动终止该项目某个文件正在执行的任务（进程被终止，任务以 error 收尾）。
func (s *Service) StopAction(id uint, file string) error {
	var rec model.ComposeProject
	if err := s.db.First(&rec, id).Error; err != nil {
		return fmt.Errorf("项目不存在")
	}
	name, err := resolveComposeFile(rec.Dir, file)
	if err != nil {
		return err
	}
	primary, _ := primaryComposeFile(rec.Dir)
	s.jobsMu.Lock()
	job := s.jobs[jobKey(id, composeFileValue(name, primary))]
	s.jobsMu.Unlock()
	if job == nil || !job.requestStop() {
		return fmt.Errorf("当前没有正在执行的任务")
	}
	return nil
}

// runAction 执行 docker compose 命令并逐行推送输出；结束时广播 done 帧。
// 超时策略：连续 actionIdleTimeout 无输出才终止（并非总时长上限），
// 因为构建/导层/拉镜像这类步骤单步耗时可远超几分钟，但会持续输出进度。
func (s *Service) runAction(rec *model.ComposeProject, job *ActionJob, args []string) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := pkg.CommandContext(ctx, "docker", args...)
	cmd.Dir = rec.Dir
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		job.finish(err)
		s.broadcastDone(job)
		return
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		job.finish(err)
		s.broadcastDone(job)
		return
	}
	if err := cmd.Start(); err != nil {
		job.finish(fmt.Errorf("启动 docker 失败: %w", err))
		s.broadcastDone(job)
		return
	}
	job.attachCancel(cancel)
	// progress 为线输出信号（容量 1，只表示「有输出」不排队）；watchDone 关闭看门狗。
	progress := make(chan struct{}, 1)
	watchDone := make(chan struct{})
	go watchIdle(cancel, job, progress, watchDone)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); s.scanJobOutput(job, stdout, progress) }()
	go func() { defer wg.Done(); s.scanJobOutput(job, stderr, progress) }()
	wg.Wait()
	close(watchDone)
	waitErr := cmd.Wait()
	// 收尾文案必须排在被杀进程的原始退出错误（Windows 上是 "signal: killed"）前面，
	// 否则用户只看得到一句无意义的死亡信号，不知道是超时还是自己点了停止。
	switch {
	case waitErr == nil:
		// 进程正常退出。看门狗可能在收尾瞬间刚好火，这里以退出码为准，忽略该竞态。
	case job.stopRequested():
		waitErr = fmt.Errorf("已手动停止（进程已终止）")
	case job.idleTimedOut():
		waitErr = fmt.Errorf("执行超时：连续 %d 分钟无输出，已终止", int(actionIdleTimeout/time.Minute))
	}
	job.finish(waitErr)
	s.broadcastDone(job)
}

// watchIdle 空闲看门狗：每收到一次输出就重置计时，连续 actionIdleTimeout 无输出则终止进程。
func watchIdle(cancel context.CancelFunc, job *ActionJob, progress <-chan struct{}, done <-chan struct{}) {
	timer := time.NewTimer(actionIdleTimeout)
	defer timer.Stop()
	for {
		select {
		case <-progress:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(actionIdleTimeout)
		case <-timer.C:
			job.markTimedOut()
			cancel()
			return
		case <-done:
			return
		}
	}
}

// scanJobOutput 逐行消费命令输出。按 \r 或 \n 切分——compose 非终端下拉镜像进度
// 用 \r 原地刷新，逐帧可见才能实时显示下载百分比。
func (s *Service) scanJobOutput(job *ActionJob, r io.Reader, progress chan<- struct{}) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	sc.Split(splitCRLF)
	for sc.Scan() {
		job.push(s, sc.Text())
		select {
		case progress <- struct{}{}:
		default: // 看门狗只需知道「有动静」，堆积无意义
		}
	}
}

// splitCRLF bufio.Scanner 切分函数：\r / \n 均为行界（push 会跳过 \r\n 相邻产生的空行）
func splitCRLF(data []byte, atEOF bool) (advance int, token []byte, err error) {
	for i, b := range data {
		if b == '\r' || b == '\n' {
			return i + 1, data[:i], nil
		}
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

// broadcastDone 任务终帧：前端以本帧触发最终快照定稿与界面刷新
func (s *Service) broadcastDone(job *ActionJob) {
	v := job.View(0)
	b, _ := json.Marshal(map[string]any{"type": "done", "ok": v.Status == "success", "error": v.Error})
	s.hub.Broadcast(s.actionTopic(job.ProjectID, job.File), b)
}
