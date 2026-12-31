package opsagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"gorm.io/gorm"
	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/site"
	"zjpanel/backend/internal/sitecheck"
)

var errStateChanged = errors.New("change precondition mismatch")

// 与站点监控共用探测口径。使用 Test，避免手动验证推进告警计数或复用上一次的缓存。
type siteCheck struct {
	site   model.Site
	config model.SiteCheckConfig
}

func (s *Service) probeTarget(id uint) *siteCheck {
	if s.checks == nil || id == 0 {
		return nil
	}
	var st model.Site
	if s.db.First(&st, id).Error != nil || st.Maintenance {
		return nil
	}
	cfg := s.checks.ConfigFor(st).Config
	if !cfg.Enabled {
		return nil
	}
	return &siteCheck{st, cfg}
}
func (s *Service) probe(ctx context.Context, t *siteCheck) sitecheck.Result {
	if t == nil || ctx.Err() != nil {
		return sitecheck.Result{}
	}
	return s.checks.Test(t.site, t.config)
}
func (t *siteCheck) scope() string {
	if t.config.TargetURL == "" {
		return "loopback"
	}
	return fmt.Sprintf("custom · TLS validate=%t", t.config.ValidateSSL)
}

func probeEvidence(r sitecheck.Result) string {
	return fmt.Sprintf("HTTP %d · %s %s · %dms", r.Code, r.Status, r.ErrorType, r.LatencyMs)
}
func definiteFailure(r sitecheck.Result) bool {
	return r.Status != sitecheck.StatusOnline && r.Code > 0 && (r.ErrorType == sitecheck.ErrorTypeStatusCode || r.ErrorType == sitecheck.ErrorTypeContent)
}

func (p *ChangePlan) haltsRun() bool {
	switch p.Status {
	case "unknown", "conflict", "rolled_back":
		return true
	case "failed":
		return p.Check != "manual" && p.Evidence != ""
	}
	return false
}

func (s *Service) haltChange(id uint) {
	msg := i18n.L("opsagent.ops.halted", nil)
	s.cancelSubAgents(id)
	s.cancelSessionJobs(id, msg)
	s.finish(id, "interrupted", msg)
}

// phase=executing 已经落库才会来到这里。只在直接受控的站点写入上使用比较并交换，
// 其余调用仍按原注册表执行。不能将 Shell 的退出码、异步任务的受理或模型陈述当成验收证据。
func (s *Service) executeChange(ctx context.Context, sess *model.OpsAgentSession, call registeredCall, p *ChangePlan) (toolOutcome, error) {
	var out toolOutcome
	if p == nil {
		return s.dispatchRich(ctx, sess, call.ToolCall), nil
	}
	lock := s.resourceLock(&p.OpsChange)
	lock.Lock()
	defer lock.Unlock()
	finish := func(state string) (toolOutcome, error) {
		// 处理器受理成功与验收失败可能同时发生。此时不能给后续历史留下单独的 ok:true。
		if !out.Unknown && !out.Failed && (state == "unknown" || state == "failed" || state == "conflict" || state == "rolled_back") {
			out.Text = string(mustJSON(map[string]any{"ok": false, "changeId": p.ID, "status": state, "evidence": p.Evidence}))
			out.Failed = true
			out.Unknown = state == "unknown"
		}
		return out, s.transition(p, state)
	}
	if !s.stillCurrent(p) || ctx.Err() != nil {
		out = toolOutcome{Failed: true, Text: i18n.L("opsagent.ops.conflict", nil)}
		return finish("conflict")
	}
	var target *siteCheck
	var healthy bool
	if p.Recovery == "guarded" {
		target = s.probeTarget(p.SiteID)
		result := s.probe(ctx, target)
		healthy = result.Status == sitecheck.StatusOnline
		if target != nil {
			p.Evidence = target.scope() + " · " + probeEvidence(result) + " → "
		}
	}
	if ctx.Err() != nil {
		return finish("unknown")
	}
	if p.revision.Version != "" {
		after, err := s.sites.ReplaceConf(p.SiteID, p.revision.Version, p.next, true)
		s.audit("opsagent.tool.call", fmt.Sprintf("session=%d tool=site_admin action=conf_save site=%d change=%d isError=%t", sess.ID, p.SiteID, p.ID, err != nil))
		if err != nil {
			out = toolOutcome{Failed: true, Text: i18n.L("opsagent.ops.conflict", nil)}
			if errors.Is(err, site.ErrConfChanged) {
				return finish("conflict")
			}
			out.Text = i18n.L("opsagent.ops.apply_failed", map[string]any{"detail": err.Error()})
			p.Recovery = "none"
			return finish("unknown")
		}
		p.Revision = after.Version
		if after.Content != p.next || after.Enabled != p.revision.Enabled || !after.Advanced {
			out = toolOutcome{Failed: true, Text: i18n.L("opsagent.ops.conflict", nil)}
			return finish("conflict")
		}
		out.Text = `{"ok":true}`
	} else {
		out = s.dispatchRich(ctx, sess, call.ToolCall)
	}
	if out.Unknown || ctx.Err() != nil {
		return finish("unknown")
	}
	var res struct {
		OK   *bool `json:"ok"`
		Site struct {
			ID uint `json:"id"`
		} `json:"site"`
		JobID string `json:"jobId"`
	}
	_ = json.Unmarshal([]byte(out.Text), &res)
	if out.Failed || res.OK != nil && !*res.OK {
		p.Recovery = "none"
		out.Failed = true
		return finish("failed")
	}
	if (p.Tool == "site_admin" || p.Tool == "app_admin") && res.Site.ID != 0 && p.revision.Version == "" {
		p.SiteID = res.Site.ID
		p.Check = "site"
	}
	if res.JobID != "" && p.Tool == "app_admin" && p.Action == "action" {
		p.Evidence = "job:" + trunc(res.JobID, 100)
		if p.app != nil {
			p.app.jobID = res.JobID
		}
	}
	switch p.Check {
	case "deployment":
		return finish(s.checkDeployment(ctx, p))
	case "file":
		content, err := s.readSnapshot(p.HostID, p.Target)
		if err != nil {
			return finish("unknown")
		}
		actual := digestText(content).SHA256
		p.Evidence = "SHA256 " + actual
		if p.After != actual {
			p.Recovery = "none"
			return finish("failed")
		}
		return finish("verified")
	case "site":
		if p.revision.Version != "" && !p.revision.Enabled {
			p.Evidence = "disabled"
			return finish("unverified")
		}
		if target == nil {
			target = s.probeTarget(p.SiteID)
		}
		if target == nil {
			return finish("unverified")
		}
		if p.revision.Version != "" && p.Target != target.site.Domain {
			return finish("conflict")
		}
		p.Target = target.site.Domain
		if p.Evidence == "" {
			p.Evidence = target.scope() + " · "
		}
		r := s.probe(ctx, target)
		p.Evidence += probeEvidence(r)
		if ctx.Err() != nil {
			return finish("unknown")
		}
		if !s.sameSiteVersion(p, target) {
			return finish("conflict")
		}
		if r.Status == sitecheck.StatusOnline {
			return finish("verified")
		}
		if !definiteFailure(r) {
			return finish("unverified")
		}
		if healthy && p.Recovery == "guarded" {
			// 一次异常可能只是 reload 窗口；复测不一致、超时或探测规则变化都不能自动恢复。
			timer := time.NewTimer(time.Second)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return finish("unknown")
			case <-timer.C:
			}
			repeat := s.probe(ctx, target)
			p.Evidence += " → " + probeEvidence(repeat)
			if ctx.Err() != nil {
				return finish("unknown")
			}
			if !s.sameSiteVersion(p, target) {
				return finish("conflict")
			}
			if repeat.Status == sitecheck.StatusOnline {
				return finish("verified")
			}
			if !definiteFailure(repeat) || repeat.Code != r.Code || repeat.ErrorType != r.ErrorType || ctx.Err() != nil {
				return finish("unverified")
			}
			if err := s.transition(p, "restoring"); err != nil {
				return out, err
			}
			status := s.restoreCurrent(ctx, &p.OpsChange, p.point)
			return finish(status)
		}
		return finish("failed")
	default:
		return finish("unverified")
	}
}

// 探测期间有人改动配置或探测规则时，不能把新版本的结果算给原变更。
func (s *Service) sameSiteVersion(p *ChangePlan, target *siteCheck) bool {
	now := s.probeTarget(p.SiteID)
	if now == nil || now.site.Domain != target.site.Domain || string(mustJSON(now.config)) != string(mustJSON(target.config)) {
		return false
	}
	if p.Revision == "" {
		return true
	}
	current, err := s.sites.ConfRevision(p.SiteID)
	return err == nil && current.Version == p.Revision
}

func (s *Service) stillCurrent(p *ChangePlan) bool {
	if p.invalidTarget || p.app != nil && !s.sameProject(p.app) {
		return false
	}
	if p.HostID > 0 {
		if p.point.Binding == "" && (isFileMutatingTool(p.Tool) || p.Tool == "host_exec") {
			return false
		}
		if p.point.Binding != s.hostBinding(p.HostID) {
			return false
		}
	}
	if p.requestedPath != "" {
		// 审批期间即使原文件内容没变，用户指定的链接也可能已经指向其他文件。
		now, err := s.resolveFileTarget(p.HostID, p.requestedPath)
		if err != nil || now != p.Target {
			return false
		}
	}
	if p.Check != "file" || p.Before == "" && !p.missing {
		return true
	}
	content, err := s.readSnapshot(p.HostID, p.Target)
	if p.missing {
		return errors.Is(err, os.ErrNotExist)
	}
	return err == nil && digestText(content).SHA256 == p.Before
}

// 恢复只允许覆盖已知后像；绝不删除新文件，也不运行模型生成的补偿命令。
func (s *Service) restoreCurrent(ctx context.Context, c *model.OpsChange, point restorePoint) string {
	if ctx.Err() != nil {
		return "unknown"
	}
	c.Recovery = "none"
	switch c.Check {
	case "site":
		if s.sites == nil || c.Revision == "" {
			return "conflict"
		}
		rev, err := s.sites.ReplaceConf(c.SiteID, c.Revision, point.Content, point.Advanced)
		if errors.Is(err, site.ErrConfChanged) {
			return "conflict"
		}
		if err != nil || rev.Content != point.Content || rev.Advanced != point.Advanced {
			return "unknown"
		}
		if t := s.probeTarget(c.SiteID); t != nil {
			c.Evidence += " → " + probeEvidence(s.probe(ctx, t))
		}
	case "file":
		path, err := s.resolveFileTarget(c.HostID, c.Target)
		if err != nil || path != c.Target || checkForbiddenPath(path) != nil || point.Binding == "" || point.Binding != s.hostBinding(c.HostID) {
			return "conflict"
		}
		now, err := s.readSnapshot(c.HostID, path)
		if err != nil || digestText(now).SHA256 != c.After {
			return "conflict"
		}
		if ctx.Err() != nil || s.writeFilePath(c.HostID, path, point.Content, false, 0) != nil {
			return "unknown"
		}
		after, err := s.readSnapshot(c.HostID, path)
		if err != nil || after != point.Content {
			return "unknown"
		}
		c.Evidence += " → SHA256 " + c.Before
	default:
		return "conflict"
	}
	return "rolled_back"
}

func (s *Service) RestoreChange(ctx context.Context, id uint) error {
	var c model.OpsChange
	if id == 0 || s.db.First(&c, id).Error != nil {
		return gorm.ErrRecordNotFound
	}
	lock := s.resourceLock(&c)
	lock.Lock()
	defer lock.Unlock()
	if c.Recovery == "none" || (c.Status != "verified" && c.Status != "failed" && c.Status != "unverified") {
		return errStateChanged
	}
	point, err := s.openPoint(&c)
	if err != nil {
		return err
	}
	// 尚在执行的批次不能被人工回滚，否则后续调用会在错误的基线上继续。
	active := s.db.Model(&model.OpsRun{}).Select("1").Where("id = ? AND status = ?", c.RunID, "running")
	if err := updatedOne(s.db.Model(&c).Where("status = ? AND recovery <> ? AND NOT EXISTS (?)", c.Status, "none", active).Update("status", "restoring")); err != nil {
		return err
	}
	status := s.restoreCurrent(ctx, &c, point)
	var run model.OpsRun
	err = s.db.Transaction(func(tx *gorm.DB) error {
		if err := updatedOne(tx.Model(&c).Where("status = ?", "restoring").Updates(map[string]any{
			"status": status, "recovery": "none", "snapshot": "", "evidence": c.Evidence,
		})); err != nil || c.RunID == 0 {
			return err
		}
		if err := tx.First(&run, c.RunID).Error; err != nil {
			return err
		}
		if run.Status == "interrupted" || run.Status == "error" {
			return nil
		}
		var changes []model.OpsChange
		if err := tx.Select("status").Where("run_id = ?", run.ID).Find(&changes).Error; err != nil {
			return err
		}
		return updatedOne(tx.Model(&run).Update("status", runVerdict(changes)))
	})
	if err != nil {
		return err
	}
	if run.ID != 0 {
		s.broadcast(map[string]any{"type": "run", "sessionId": run.SessionID, "run": run})
	}
	if status != "rolled_back" {
		return errStateChanged
	}
	return nil
}

// host_exec 可在 runner 离开本次工具调用后才结束，必须在真实任务结束时结算台账。
func (s *Service) recordCommand(call registeredCall, status string, code int) {
	state := "unknown"
	switch status {
	case "completed":
		if code == 0 {
			state = "unverified"
		} else {
			state = "failed"
		}
	case "failed":
		state = "failed"
	}
	if err := s.db.Model(&model.OpsChange{}).Where("message_id = ? AND status = ? AND tool = ?", call.RowID, "executing", "host_exec").Updates(map[string]any{"status": state, "evidence": fmt.Sprintf("%s · exit=%d", status, code)}).Error; err != nil {
		slog.Error("命令台账结算失败", "err", err)
	}
}

func (s *Service) verificationContext(id uint) string {
	var rows []model.OpsChange
	if err := s.db.Select("id,tool,action,status,`check`,evidence").Where("session_id = ?", id).Order("id desc").Limit(8).Find(&rows).Error; err != nil || len(rows) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n# 后端验收记录（最近 8 项，每项仅证明列出的检查；不能把命令成功或配置回滚当作业务恢复）\n")
	for _, r := range rows {
		fmt.Fprintf(&b, "#%d %s %s: %s [%s] %s\n", r.ID, r.Tool, r.Action, r.Status, r.Check, trunc(r.Evidence, 320))
	}
	return b.String()
}
