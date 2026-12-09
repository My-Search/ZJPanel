// 主机间文件传输控制面。
//
// 数据面不经过控制 WS：源 Agent POST 到面板 /api/agent/transfer/source，
// 目标 Agent GET /api/agent/transfer/sink；面板用 io.Pipe 把两个 HTTP 流对接，
// 不落盘、不开入站端口。控制 WS 只传 transfer 完成/校验消息与 commit 指令。
//
// 安全边界：
//   - ticket 一次性、10 分钟过期、绑定 transferId/hostId/role，放 X-Transfer-Ticket 头；
//   - 源/目标 Agent 计算 SHA256，面板比对后才下发 commit，目标原子 rename；
//   - 单文件上限由 ZJPANEL_TRANSFER_MAX_MB 控制（默认 10GB）。
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/model"
)

const (
	transferTicketHeader        = "X-Transfer-Ticket"
	transferTicketTTL           = 10 * time.Minute
	transferOverallTimeout      = 24 * time.Hour
	transferNoProgressTimeout   = 10 * time.Minute
	transferMaxConcurrent       = 8
	transferProgressDBEvery     = time.Second
	transferDefaultMaxFileBytes = int64(10) << 30
)

type transferTicket struct {
	transferID uint
	role       string
	expires    time.Time
}

type transferAgentMsg struct {
	ID     string `json:"id"`
	Role   string `json:"role"`
	Phase  string `json:"phase"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
	Error  string `json:"error"`
}

type transferSession struct {
	id uint

	sourceHost uint
	targetHost uint
	sourceName string
	targetName string
	fileName   string
	sourcePath string
	targetPath string
	mode       int64
	size       int64
	overwrite  bool
	maxBytes   int64
	isDir      bool

	ctx    context.Context
	cancel context.CancelFunc
	pr     *io.PipeReader
	pw     *io.PipeWriter

	sourceTicket string
	sinkTicket   string

	sourceBytes  atomic.Int64
	sinkBytes    atomic.Int64
	lastDB       atomic.Int64
	lastProgress atomic.Int64

	sourceDone chan transferAgentMsg
	sinkStaged chan transferAgentMsg

	done       chan struct{}
	closeOnce  sync.Once
	failOnce   sync.Once
	finishOnce sync.Once
	errMu      sync.Mutex
	lastErr    string
}

func (t *transferSession) closeDone() { t.closeOnce.Do(func() { close(t.done) }) }

func (t *transferSession) isDone() bool {
	select {
	case <-t.done:
		return true
	default:
		return false
	}
}

func (t *transferSession) fail(msg string) {
	t.failOnce.Do(func() {
		t.errMu.Lock()
		t.lastErr = msg
		t.errMu.Unlock()
		err := errors.New(msg)
		_ = t.pw.CloseWithError(err)
		_ = t.pr.CloseWithError(err)
		t.cancel()
		t.closeDone()
	})
}

func (t *transferSession) errMsg() string {
	t.errMu.Lock()
	defer t.errMu.Unlock()
	return t.lastErr
}

// failStaleTransfers 面板重启后把未完成任务标记失败，避免页面一直显示「传输中」。
func (s *Service) failStaleTransfers() {
	if s.db == nil || !s.db.Migrator().HasTable(&model.HostTransfer{}) {
		return
	}
	now := time.Now()
	if err := s.db.Model(&model.HostTransfer{}).
		Where("status IN ?", []string{"queued", "running", "verifying"}).
		Updates(map[string]any{"status": "failed", "error": "面板重启，传输中断", "finished_at": &now}).Error; err != nil {
		slog.Warn("清理重启前的传输任务失败", "err", err)
	}
}

// StartTransfer 创建传输任务并异步编排。文件内容由 Agent 通过面板 HTTP 流传输。
// srcIsDir 只是前端选择器的提示：真正的目录判定以源 Agent 的 stat 结果为准，
// 这里提前用它拦掉「旧 Agent 不支持目录传输」，避免大目录白跑一趟。
func (s *Service) StartTransfer(srcID, dstID uint, srcPath, dstPath string, overwrite, srcIsDir bool) (*model.HostTransfer, error) {
	if srcID == 0 || dstID == 0 {
		return nil, fmt.Errorf("源/目标主机不能为空")
	}
	if srcID == dstID {
		return nil, fmt.Errorf("源和目标不能是同一台主机")
	}
	srcPath, dstPath = strings.TrimSpace(srcPath), strings.TrimSpace(dstPath)
	if srcPath == "" || dstPath == "" {
		return nil, fmt.Errorf("源/目标路径不能为空")
	}
	var src, dst model.SshHost
	if err := s.db.First(&src, srcID).Error; err != nil {
		return nil, fmt.Errorf("源主机不存在")
	}
	if err := s.db.First(&dst, dstID).Error; err != nil {
		return nil, fmt.Errorf("目标主机不存在")
	}
	if src.Local || dst.Local {
		return nil, fmt.Errorf("内置本机不运行 Agent，请选择已装 Agent 的主机")
	}
	if !s.Online(srcID) || !s.Online(dstID) {
		return nil, fmt.Errorf("源和目标 Agent 必须同时在线")
	}
	if !s.Supports(srcID, "transfer") || !s.Supports(dstID, "transfer") {
		return nil, fmt.Errorf("主机 Agent 不支持文件传输或版本过旧，请先升级 Agent")
	}
	if srcIsDir {
		if !s.Supports(srcID, "transferdir") || !s.Supports(dstID, "transferdir") {
			return nil, fmt.Errorf("目录传输需要源和目标 Agent 均升级到支持 transferdir 的版本")
		}
	}
	maxBytes := s.cfg.TransferMaxBytes
	if maxBytes <= 0 {
		maxBytes = transferDefaultMaxFileBytes
	}

	now := time.Now()
	job := model.HostTransfer{
		SourceHostID: srcID, TargetHostID: dstID,
		SourceName: src.Name, TargetName: dst.Name,
		SourcePath: srcPath, TargetPath: dstPath, IsDir: srcIsDir,
		Status: "queued", CreatedAt: now,
	}
	ctx, cancel := context.WithCancel(context.Background())
	pr, pw := io.Pipe()
	t := &transferSession{
		sourceHost: srcID, targetHost: dstID,
		sourceName: src.Name, targetName: dst.Name,
		sourcePath: srcPath, targetPath: dstPath,
		overwrite: overwrite, maxBytes: maxBytes,
		ctx: ctx, cancel: cancel, pr: pr, pw: pw,
		sourceDone: make(chan transferAgentMsg, 1),
		sinkStaged: make(chan transferAgentMsg, 1),
		done:       make(chan struct{}),
	}
	t.lastProgress.Store(now.UnixNano())
	t.lastDB.Store(-1)

	s.transferMu.Lock()
	if len(s.transfers) >= transferMaxConcurrent {
		s.transferMu.Unlock()
		cancel()
		_ = pr.Close()
		_ = pw.Close()
		return nil, fmt.Errorf("并发传输过多（上限 %d），请稍后重试", transferMaxConcurrent)
	}
	for k, v := range s.tickets {
		if now.After(v.expires) {
			delete(s.tickets, k)
		}
	}
	if err := s.db.Create(&job).Error; err != nil {
		s.transferMu.Unlock()
		cancel()
		_ = pr.Close()
		_ = pw.Close()
		return nil, err
	}
	t.id = job.ID
	t.sourceTicket = randomHex(24)
	t.sinkTicket = randomHex(24)
	s.transfers[job.ID] = t
	s.tickets[t.sourceTicket] = transferTicket{transferID: job.ID, role: "source", expires: now.Add(transferTicketTTL)}
	s.tickets[t.sinkTicket] = transferTicket{transferID: job.ID, role: "sink", expires: now.Add(transferTicketTTL)}
	s.transferMu.Unlock()

	go s.runTransfer(t)
	return &job, nil
}

func (s *Service) runTransfer(t *transferSession) {
	defer s.cleanupTransfer(t)
	go s.transferProgressLoop(t)
	idStr := strconv.FormatUint(uint64(t.id), 10)

	res, err := s.Exec(t.sourceHost, "transfer_source", map[string]any{
		"id": idStr, "path": t.sourcePath, "url": "/api/agent/transfer/source",
		"ticket": t.sourceTicket, "maxBytes": t.maxBytes,
	}, 30*time.Second)
	if t.isDone() {
		return
	}
	if err != nil {
		s.failTransfer(t, i18n.L("agent.transfer.error.source_cmd_failed", map[string]any{"error": err.Error()}))
		return
	}
	if !res.OK {
		s.failTransfer(t, i18n.L("agent.transfer.error.source_rejected", map[string]any{"output": firstLine(res.Output)}))
		return
	}
	var info struct {
		Size  int64  `json:"size"`
		Mode  int64  `json:"mode"`
		Name  string `json:"name"`
		IsDir bool   `json:"isDir"`
	}
	if err := json.Unmarshal([]byte(res.Output), &info); err != nil || info.Size < 0 {
		s.failTransfer(t, i18n.L("agent.transfer.error.source_info_invalid", nil))
		return
	}
	t.size = info.Size
	t.mode = info.Mode
	t.isDir = info.IsDir
	// 前端可能把目录当普通路径手填进来：以源 Agent 的实际判定为准，
	// 目标端不具备目录能力时尽早失败，而不是把帧流写成一个坏文件。
	if t.isDir && !s.Supports(t.targetHost, "transferdir") {
		s.failTransfer(t, i18n.L("agent.transfer.error.target_agent_old", nil))
		return
	}
	t.fileName = strings.TrimSpace(info.Name)
	started := time.Now()
	s.transferDB(t.id, map[string]any{
		"size": info.Size, "status": "running", "is_dir": info.IsDir, "started_at": &started,
	})
	s.broadcastTransferByID(t.id)

	res, err = s.Exec(t.targetHost, "transfer_sink", map[string]any{
		"id": idStr, "path": t.targetPath, "name": t.fileName, "mode": t.mode,
		"url": "/api/agent/transfer/sink", "ticket": t.sinkTicket,
		"overwrite": t.overwrite, "maxBytes": t.maxBytes, "isDir": t.isDir,
	}, 30*time.Second)
	if t.isDone() {
		return
	}
	if err != nil {
		s.abortHost(t.sourceHost, idStr)
		s.failTransfer(t, i18n.L("agent.transfer.error.target_cmd_failed", map[string]any{"error": err.Error()}))
		return
	}
	if !res.OK {
		s.abortHost(t.sourceHost, idStr)
		s.failTransfer(t, i18n.L("agent.transfer.error.target_rejected", map[string]any{"output": firstLine(res.Output)}))
		return
	}
	var sinkInfo struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal([]byte(res.Output), &sinkInfo); err == nil && strings.TrimSpace(sinkInfo.Path) != "" {
		t.targetPath = sinkInfo.Path
		s.transferDB(t.id, map[string]any{"target_path": sinkInfo.Path})
		s.broadcastTransferByID(t.id)
	}

	deadline := time.NewTimer(transferOverallTimeout)
	defer deadline.Stop()
	var srcDone, sinkDone transferAgentMsg
	for srcDone.SHA256 == "" || sinkDone.SHA256 == "" {
		select {
		case m := <-t.sourceDone:
			if m.Error != "" {
				s.failTransfer(t, i18n.L("agent.transfer.error.source_stream_failed", map[string]any{"error": m.Error}))
				return
			}
			srcDone = m
		case m := <-t.sinkStaged:
			if m.Error != "" {
				s.abortHost(t.sourceHost, idStr)
				s.failTransfer(t, i18n.L("agent.transfer.error.target_stream_failed", map[string]any{"error": m.Error}))
				return
			}
			sinkDone = m
		case <-t.done:
			return
		case <-deadline.C:
			s.abortHost(t.targetHost, idStr)
			s.failTransfer(t, i18n.L("agent.transfer.error.timeout", nil))
			return
		}
	}
	if srcDone.Bytes != t.size || sinkDone.Bytes != t.size {
		s.abortHost(t.targetHost, idStr)
		s.failTransfer(t, fmt.Sprintf("传输字节数不一致（源 %d / 目标 %d / 预期 %d）", srcDone.Bytes, sinkDone.Bytes, t.size))
		return
	}
	if !strings.EqualFold(srcDone.SHA256, sinkDone.SHA256) {
		s.abortHost(t.targetHost, idStr)
		s.failTransfer(t, i18n.L("agent.transfer.error.sha_mismatch", nil))
		return
	}
	s.transferDB(t.id, map[string]any{"status": "verifying", "sha256": srcDone.SHA256, "transferred": t.size})
	s.broadcastTransferByID(t.id)

	if t.isDone() {
		return
	}
	res, err = s.Exec(t.targetHost, "transfer_commit", map[string]any{"id": idStr}, 30*time.Second)
	if err != nil {
		s.failTransfer(t, i18n.L("agent.transfer.error.commit_failed", map[string]any{"error": err.Error()}))
		return
	}
	if !res.OK {
		s.failTransfer(t, i18n.L("agent.transfer.error.commit_rejected", map[string]any{"output": firstLine(res.Output)}))
		return
	}
	s.finishTransfer(t, "success", "", srcDone.SHA256)
	s.emitSystemEvent(t.sourceHost, Event{
		Kind: "transfer_done", Severity: "info",
		DetailCode:   "agent.event.detail.transfer_sent",
		DetailParams: map[string]any{"sourceName": t.sourceName, "sourcePath": t.sourcePath, "targetName": t.targetName, "targetPath": t.targetPath},
		Detail:       i18n.L("agent.event.detail.transfer_sent", map[string]any{"sourceName": t.sourceName, "sourcePath": t.sourcePath, "targetName": t.targetName, "targetPath": t.targetPath}),
	})
	s.emitSystemEvent(t.targetHost, Event{
		Kind: "transfer_done", Severity: "info",
		DetailCode:   "agent.event.detail.transfer_received",
		DetailParams: map[string]any{"targetName": t.targetName, "targetPath": t.targetPath, "sourceName": t.sourceName},
		Detail:       i18n.L("agent.event.detail.transfer_received", map[string]any{"targetName": t.targetName, "targetPath": t.targetPath, "sourceName": t.sourceName}),
	})
}

func (s *Service) transferProgressLoop(t *transferSession) {
	ticker := time.NewTicker(transferProgressDBEvery)
	defer ticker.Stop()
	for {
		select {
		case <-t.done:
			return
		case <-ticker.C:
			if t.isDone() {
				return
			}
			n := t.sourceBytes.Load()
			if v := t.sinkBytes.Load(); v > n {
				n = v
			}
			if n != t.lastDB.Load() {
				t.lastDB.Store(n)
				s.transferDB(t.id, map[string]any{"transferred": n})
				s.broadcastTransferByID(t.id)
			}
			last := time.Unix(0, t.lastProgress.Load())
			if time.Since(last) > transferNoProgressTimeout {
				s.abortHost(t.sourceHost, strconv.FormatUint(uint64(t.id), 10))
				s.abortHost(t.targetHost, strconv.FormatUint(uint64(t.id), 10))
				s.failTransfer(t, i18n.L("agent.transfer.error.stalled", nil))
				return
			}
		}
	}
}

func (s *Service) finishTransfer(t *transferSession, status, errMsg, sha string) {
	t.finishOnce.Do(func() {
		now := time.Now()
		upd := map[string]any{"status": status, "error": errMsg, "finished_at": &now}
		if sha != "" {
			upd["sha256"] = sha
			upd["transferred"] = t.size
		}
		s.transferDB(t.id, upd)
		s.broadcastTransferByID(t.id)
		t.closeDone()
	})
}

func (s *Service) failTransfer(t *transferSession, msg string) {
	t.fail(msg)
	s.finishTransfer(t, "failed", msg, "")
}

func (s *Service) cleanupTransfer(t *transferSession) {
	t.closeDone()
	t.cancel()
	_ = t.pw.CloseWithError(context.Canceled)
	_ = t.pr.CloseWithError(context.Canceled)
	s.transferMu.Lock()
	if s.transfers[t.id] == t {
		delete(s.transfers, t.id)
	}
	for k, v := range s.tickets {
		if v.transferID == t.id {
			delete(s.tickets, k)
		}
	}
	s.transferMu.Unlock()
}

// TransferSource 面板接收源 Agent 的 POST 文件流。
func (s *Service) TransferSource(w http.ResponseWriter, r *http.Request) {
	t := s.consumeTransferTicket(r.Header.Get(transferTicketHeader), "source")
	if t == nil {
		http.Error(w, "invalid transfer ticket", http.StatusForbidden)
		return
	}
	cl := r.ContentLength
	if cl > t.maxBytes || (t.size > 0 && cl >= 0 && cl != t.size) {
		s.failTransfer(t, i18n.L("agent.transfer.error.size_mismatch", nil))
		http.Error(w, "bad content length", http.StatusBadRequest)
		return
	}
	w.Header().Set("X-Accel-Buffering", "no")
	n, err := io.Copy(t.pw, &transferCountReader{r: r.Body, t: t, sink: false})
	if err != nil {
		s.failTransfer(t, i18n.L("agent.transfer.error.source_upload_failed", map[string]any{"error": err.Error()}))
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if t.size > 0 && n != t.size {
		s.failTransfer(t, fmt.Sprintf("源端字节数不一致（%d/%d）", n, t.size))
		http.Error(w, "size mismatch", http.StatusBadRequest)
		return
	}
	_ = t.pw.Close()
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}

// TransferSink 面板向目标 Agent 输出文件流。
func (s *Service) TransferSink(w http.ResponseWriter, r *http.Request) {
	t := s.consumeTransferTicket(r.Header.Get(transferTicketHeader), "sink")
	if t == nil {
		http.Error(w, "invalid transfer ticket", http.StatusForbidden)
		return
	}
	if t.size > 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(t.size, 10))
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	// 客户端断开时 io.Pipe 的 Read 不会自己醒来，主动关闭 reader。
	stop := make(chan struct{})
	go func() {
		select {
		case <-r.Context().Done():
			_ = t.pr.CloseWithError(r.Context().Err())
		case <-stop:
		}
	}()
	defer close(stop)

	n, err := io.Copy(w, &transferCountReader{r: t.pr, t: t, sink: true})
	if err != nil {
		s.failTransfer(t, i18n.L("agent.transfer.error.target_download_failed", map[string]any{"error": err.Error()}))
		return
	}
	if t.size > 0 && n != t.size {
		s.failTransfer(t, fmt.Sprintf("目标端字节数不一致（%d/%d）", n, t.size))
	}
}

func (s *Service) consumeTransferTicket(ticket, role string) *transferSession {
	if ticket == "" {
		return nil
	}
	s.transferMu.Lock()
	e, ok := s.tickets[ticket]
	if !ok {
		s.transferMu.Unlock()
		return nil
	}
	delete(s.tickets, ticket)
	if time.Now().After(e.expires) || e.role != role {
		s.transferMu.Unlock()
		return nil
	}
	t := s.transfers[e.transferID]
	s.transferMu.Unlock()
	return t
}

// onTransfer 处理 Agent 上报的 type=transfer 完成/校验消息。
func (s *Service) onTransfer(hostID uint, msg map[string]any) {
	raw, _ := json.Marshal(msg["transfer"])
	var m transferAgentMsg
	if json.Unmarshal(raw, &m) != nil {
		return
	}
	id, err := strconv.ParseUint(m.ID, 10, 64)
	if err != nil {
		return
	}
	s.transferMu.Lock()
	t := s.transfers[uint(id)]
	s.transferMu.Unlock()
	if t == nil {
		return
	}
	if (m.Role == "source" && hostID != t.sourceHost) || (m.Role == "sink" && hostID != t.targetHost) {
		return
	}
	if m.Error != "" {
		s.failTransfer(t, m.Error)
		return
	}
	switch m.Phase {
	case "done":
		select {
		case t.sourceDone <- m:
		default:
		}
	case "staged":
		select {
		case t.sinkStaged <- m:
		default:
		}
	}
}

// ActiveForHost 该主机是否有进行中的传输（升级/卸载/删除前拦截）。
func (s *Service) ActiveForHost(hostID uint) bool {
	s.transferMu.Lock()
	defer s.transferMu.Unlock()
	for _, t := range s.transfers {
		if t.sourceHost == hostID || t.targetHost == hostID {
			return true
		}
	}
	return false
}

// CancelTransfer 取消传输并尽量通知两端 Agent 清理临时文件。
func (s *Service) CancelTransfer(id uint) error {
	s.transferMu.Lock()
	t := s.transfers[id]
	s.transferMu.Unlock()
	if t == nil {
		now := time.Now()
		res := s.db.Model(&model.HostTransfer{}).
			Where("id = ? AND status IN ?", id, []string{"queued", "running", "verifying"}).
			Updates(map[string]any{"status": "canceled", "error": "已取消", "finished_at": &now})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return fmt.Errorf("传输不存在或已结束")
		}
		s.broadcastTransferByID(id)
		return nil
	}
	idStr := strconv.FormatUint(uint64(t.id), 10)
	s.finishTransfer(t, "canceled", "已取消", "")
	t.fail("已取消")
	s.abortHost(t.sourceHost, idStr)
	s.abortHost(t.targetHost, idStr)
	return nil
}

func (s *Service) abortHost(hostID uint, id string) {
	go func() {
		_, _ = s.Exec(hostID, "transfer_abort", map[string]any{"id": id}, 10*time.Second)
	}()
}

func (s *Service) transferDB(id uint, upd map[string]any) {
	if err := s.db.Model(&model.HostTransfer{}).Where("id = ?", id).Updates(upd).Error; err != nil {
		slog.Warn("更新文件传输任务失败", "id", id, "err", err)
	}
}

func (s *Service) broadcastTransferByID(id uint) {
	var job model.HostTransfer
	if err := s.db.First(&job, id).Error; err != nil {
		return
	}
	if s.hub != nil {
		if b, err := json.Marshal(map[string]any{"type": "progress", "transfer": job}); err == nil {
			s.hub.Broadcast("host-transfer", b)
		}
	}
}

// ListTransfers 最近传输任务。
func (s *Service) ListTransfers(limit int) []model.HostTransfer {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var rows []model.HostTransfer
	s.db.Order("id desc").Limit(limit).Find(&rows)
	return rows
}

// GetTransfer 单个任务。
func (s *Service) GetTransfer(id uint) (*model.HostTransfer, error) {
	var row model.HostTransfer
	if err := s.db.First(&row, id).Error; err != nil {
		return nil, err
	}
	return &row, nil
}

type transferCountReader struct {
	r    io.Reader
	t    *transferSession
	sink bool
}

func (c *transferCountReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		if c.sink {
			c.t.sinkBytes.Add(int64(n))
		} else {
			c.t.sourceBytes.Add(int64(n))
		}
		c.t.lastProgress.Store(time.Now().UnixNano())
	}
	return n, err
}
