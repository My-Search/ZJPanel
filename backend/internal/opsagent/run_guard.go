package opsagent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"log/slog"
	"strings"
	"time"

	"gorm.io/gorm"

	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/model"
)

// 主会话的止损独立于权限。手动排障允许长跑；后台不因连续调用工具一直占据槽位。
type runGuard struct {
	steps, tokens    int
	duration         time.Duration
	writes           map[[32]byte]int
	last, lastResult [32]byte
	repeats          int
	failures         int
}

func guardFor(sess *model.OpsAgentSession) runGuard {
	g := runGuard{steps: runMaxSteps, tokens: runMaxTokens, duration: runWallClockLimit}
	if isBackgroundSession(sess) {
		if sess.Source == "inspect" {
			g.steps, g.tokens, g.duration = 240, 4000000, 90*time.Minute
		} else {
			g.steps, g.tokens, g.duration = 96, 1600000, 45*time.Minute
		}
	}
	return g
}

// 只在无人值守时阻断重复操作；归一化 JSON，避免键顺序或空格让重复请求看起来不同。
func (g *runGuard) allow(call registeredCall, write bool) bool {
	if call.Name == "await" || call.Name == "subagent_wait" || call.Name == "cancel" {
		return true
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(call.Arguments), &args); err != nil && call.Arguments != "" {
		return false
	}
	if call.Name == "host_exec" {
		// 超时时长只影响前台等待，不应让同一条命令重新获得重试次数。
		delete(args, "timeoutSec")
		if args != nil {
			args["command"] = strings.TrimSpace(strArg(args, "command"))
		}
	}
	key := sha256.Sum256(mustJSON([]any{call.Name, args}))
	if write {
		if g.writes == nil {
			g.writes = make(map[[32]byte]int)
		}
		g.writes[key]++
		if g.writes[key] > 2 {
			return false
		}
	}
	if g.last != key {
		g.last, g.repeats = key, 0
	}
	return g.repeats < 5 && g.failures < 4
}

// 同一查询仍有新输出时允许继续，例如构建任务进度更新。
func (g *runGuard) observe(out toolOutcome) {
	if out.Failed || out.Unknown {
		g.failures++
	} else {
		g.failures = 0
	}
	result := sha256.Sum256([]byte(out.Text))
	if result != g.lastResult {
		g.repeats = 0
	}
	g.lastResult = result
	g.repeats++
}
func (s *Service) stopBudget(id uint) {
	msg := i18n.L("opsagent.ops.limit", nil)
	s.cancelSubAgents(id)
	s.cancelSessionJobs(id, msg)
	s.finish(id, "interrupted", msg)
	s.notifyThrottled("ops-run-limit", i18n.L("opsagent.ops.skipped", nil), msg, time.Minute)
}

func (s *Service) recoverOperations() {
	// 发生进程中断的调用不重放、不猜测结果，也不触发恢复。
	err := s.db.Transaction(func(tx *gorm.DB) error {
		// 已结束的运行也可能正在人工恢复。中断后不能继续显示原来的“检查通过”。
		uncertain := tx.Model(&model.OpsChange{}).Select("run_id").Where("status IN ?", []string{"executing", "restoring"})
		if err := tx.Model(&model.OpsRun{}).Where("id IN (?)", uncertain).Update("status", "unknown").Error; err != nil {
			return err
		}
		if err := tx.Model(&model.OpsChange{}).Where("status IN ?", []string{"executing", "restoring"}).Updates(map[string]any{
			"status": "unknown", "recovery": "none", "snapshot": "",
		}).Error; err != nil {
			return err
		}
		if err := tx.Model(&model.OpsChange{}).Where("status = ?", "planned").Updates(map[string]any{
			"status": "rejected", "approval": "stopped", "recovery": "none", "snapshot": "",
		}).Error; err != nil {
			return err
		}
		return tx.Model(&model.OpsRun{}).Where("status = ?", "running").Update("status", "interrupted").Error
	})
	if err != nil {
		slog.Error("运行与变更台账恢复失败", "err", err)
	}
}

// 工具的验证状态独立于会话是否完成。未知结果永远优先于成功。
func runVerdict(changes []model.OpsChange) string {
	priority := map[string]int{"answered": 0, "verified": 1, "rejected": 2, "unverified": 3, "rolled_back": 4, "failed": 5, "conflict": 6, "unknown": 7}
	verdict := "answered"
	for _, c := range changes {
		if _, ok := priority[c.Status]; !ok {
			return "unknown"
		}
		if priority[c.Status] > priority[verdict] {
			verdict = c.Status
		}
	}
	return verdict
}
func (s *Service) finishRun(ctx context.Context, run *sessionRun, started time.Time, steps, tokens int) {
	rec := &run.record
	if rec.ID == 0 {
		return
	}
	if ctx.Err() == context.DeadlineExceeded {
		s.stopBudget(rec.SessionID)
	}
	var sess model.OpsAgentSession
	rec.Status = "unknown"
	if s.db.Select("status").First(&sess, rec.SessionID).Error == nil {
		if sess.Status == "idle" || sess.Status == "interrupted" {
			var changes []model.OpsChange
			if s.db.Where("run_id = ?", rec.ID).Select("status").Find(&changes).Error == nil {
				rec.Status = runVerdict(changes)
				if sess.Status == "interrupted" && (rec.Status == "answered" || rec.Status == "verified" || rec.Status == "unverified" || rec.Status == "rejected") {
					rec.Status = "interrupted"
				}
			}
		} else if sess.Status == "error" {
			rec.Status = sess.Status
		}
	}
	rec.DurationMs, rec.Steps, rec.Tokens = time.Since(started).Milliseconds(), steps, tokens
	if err := s.db.Save(rec).Error; err != nil {
		slog.Error("运维结果写入失败", "err", err)
		return
	}
	s.broadcast(map[string]any{"type": "run", "sessionId": rec.SessionID, "run": *rec})
	if run.background && rec.Status != "answered" && rec.Status != "verified" {
		s.notifyThrottled("ops-result:"+rec.Source, i18n.L("opsagent.ops.attention", nil), rec.Source+" · "+rec.Status, 5*time.Minute)
	}
}
