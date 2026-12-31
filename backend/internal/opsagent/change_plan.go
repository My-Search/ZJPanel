package opsagent

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"

	"gorm.io/gorm"
	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/site"
	"zjpanel/backend/internal/sitecheck"
)

type siteControl interface {
	ConfRevision(uint) (site.ConfRevision, error)
	PrepareConf(string) string
	ReplaceConf(uint, string, string, bool) (site.ConfRevision, error)
}
type siteProbe interface {
	ConfigFor(model.Site) sitecheck.ConfigView
	Test(model.Site, model.SiteCheckConfig) sitecheck.Result
}

func (s *Service) SetSiteServices(sites siteControl, checks siteProbe) {
	s.sites = sites
	s.checks = checks
}

// ChangePlan 的原文和运行期基线仅在进程内使用；台账中的差异和恢复点分开加密。
type ChangePlan struct {
	model.OpsChange
	app           *deploymentCheck
	invalidTarget bool
	requestedPath string
	point         restorePoint
	revision      site.ConfRevision
	next          string
	missing       bool
}
type restorePoint struct {
	Content  string
	Advanced bool
	Binding  string
}

func diffContext(id uint) string { return fmt.Sprintf("ops_changes.diff:%d", id) }

func changeContext(c *model.OpsChange) string {
	return fmt.Sprintf("ops_changes.snapshot:%d:%d:%d:%s:%s:%s", c.ID, c.HostID, c.SiteID, c.Target, c.Before, c.After)
}
func (s *Service) resourceLock(c *model.OpsChange) *sync.Mutex {
	key := fmt.Sprintf("%d:%s", c.HostID, c.Target)
	if c.SiteID != 0 {
		key = fmt.Sprintf("site:%d", c.SiteID)
	}
	return &s.changeLocks[int(sha256.Sum256([]byte(key))[0])%len(s.changeLocks)]
}
func (s *Service) hostIdentity(id uint) (binding, name string) {
	if id == 0 {
		return "local", ""
	}
	var h model.SshHost
	if s.db.Select("id", "name", "host", "port", "username", "agent_id", "local", "created_at").First(&h, id).Error != nil {
		return "", ""
	}
	name, h.Name = h.Name, ""
	return fmt.Sprintf("%x", sha256.Sum256(mustJSON(h))), name
}

func (s *Service) hostBinding(id uint) string {
	binding, _ := s.hostIdentity(id)
	return binding
}

var secretLine = regexp.MustCompile(`(?i)(passwd|password|passphrase|token|secret|authorization|api[_-]?key|private[ _-]?key|cookie|://[^\s/]+@)`)

func displayLines(text string) string {
	if strings.Contains(text, "PRIVATE KEY-----") {
		return "***"
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if secretLine.MatchString(line) {
			lines[i] = "***"
		}
	}
	return strings.Join(lines, "\n")
}

// 去掉公共前后缀，保留真实行号。较大的替换区按上下界显示，完整参数可单独查看。
func previewDiff(before, after string) string {
	if before == after {
		return ""
	}
	left, right := strings.Split(before, "\n"), strings.Split(after, "\n")
	line := 1
	for len(left) > 0 && len(right) > 0 && left[0] == right[0] {
		left = left[1:]
		right = right[1:]
		line++
	}
	for len(left) > 0 && len(right) > 0 && left[len(left)-1] == right[len(right)-1] {
		left = left[:len(left)-1]
		right = right[:len(right)-1]
	}
	var b strings.Builder
	fmt.Fprintf(&b, "@@ -%d,%d +%d,%d @@\n", line, len(left), line, len(right))
	write := func(prefix string, lines []string) {
		for i, line := range lines {
			if len(lines) > 60 && i >= 30 && i < len(lines)-30 {
				if i == 30 {
					b.WriteString("…\n")
				}
				continue
			}
			fmt.Fprintln(&b, prefix, truncLine(line, 300))
		}
	}
	write("-", left)
	write("+", right)
	if strings.Contains(before+after, "PRIVATE KEY-----") {
		return "***"
	}
	return displayLines(b.String())
}
func (s *Service) readSnapshot(host uint, path string) (string, error) {
	data, size, dir, err := s.readFilePath(host, path, maxEditBytes)
	if err != nil {
		return "", err
	}
	if dir || size != int64(len(data)) || len(data) > maxEditBytes || isBinary(data) || !utf8.Valid(data) {
		return "", gorm.ErrInvalidData
	}
	return string(data), nil
}
func strArg(args map[string]any, key string) string { v, _ := args[key].(string); return v }
func (s *Service) planFile(p *ChangePlan, args map[string]any) {
	p.requestedPath = strings.TrimSpace(strArg(args, "path"))
	p.Target = p.requestedPath
	path, err := s.resolveFileTarget(p.HostID, p.requestedPath)
	if err != nil || checkForbiddenPath(path) != nil || path == "" {
		return
	}
	p.Target = path
	old, err := s.readSnapshot(p.HostID, path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			// 远端无法可靠区分不存在与禁止读取。可以验证整文件写入，但不能把它当作新建并删除。
			if p.Tool == "write_file" && args["append"] != true {
				p.Check = "file"
				p.After = digestText(strArg(args, "content")).SHA256
			}
			return
		}
		p.missing = true
	}
	next := strArg(args, "content")
	if p.Tool == "edit_file" {
		next, _, err = editedContent(old, strArg(args, "old_string"), strArg(args, "new_string"), args["replace_all"] == true)
		if err != nil {
			return
		}
	} else if args["append"] == true {
		next = old + next
	}
	if len(next) > maxEditBytes {
		return
	}
	p.Check = "file"
	p.After = digestText(next).SHA256
	p.Diff = previewDiff(old, next)
	if !p.missing {
		p.Before = digestText(old).SHA256
		if strArg(args, "mode") == "" && p.Before != p.After && s.box != nil && p.point.Binding != "" {
			p.point.Content = old
			p.Recovery = "manual"
		}
	}
}
func (s *Service) planSite(p *ChangePlan, args map[string]any) {
	if p.SiteID == 0 {
		return
	}
	var st model.Site
	if s.db.First(&st, p.SiteID).Error != nil {
		return
	}
	p.Target = st.Domain
	switch p.Action {
	case "update", "create", "set_advanced":
		p.Check = "site"
	case "set_state":
		if strArg(args, "state") == "enable" {
			p.Check = "site"
		}
	case "conf_save":
		p.Check = "site"
		if s.sites == nil || strings.TrimSpace(strArg(args, "conf")) == "" {
			return
		}
		r, err := s.sites.ConfRevision(st.ID)
		if err != nil {
			return
		}
		p.revision = r
		p.next = s.sites.PrepareConf(strArg(args, "conf"))
		p.Before = digestText(r.Content).SHA256
		p.After = digestText(p.next).SHA256
		p.Diff = previewDiff(r.Content, p.next)
		if s.box != nil && r.Restorable && utf8.ValidString(r.Content) && p.Before != p.After {
			p.point = restorePoint{Content: r.Content, Advanced: r.Advanced}
			p.Recovery = "manual"
			if r.Enabled && !st.Maintenance && s.checks != nil && s.checks.ConfigFor(st).Config.Enabled {
				p.Recovery = "guarded"
			}
		}
	}
}

func (s *Service) planChange(sess *model.OpsAgentSession, run *sessionRun, call registeredCall, tool agentTool, action string, spec mcp.ActionSpec, args map[string]any) (*ChangePlan, error) {
	p := &ChangePlan{OpsChange: model.OpsChange{SessionID: sess.ID, RunID: run.record.ID, MessageID: call.RowID, Tool: tool.Name, Action: action, Risk: "write", Approval: "auto", Status: "planned", Check: "manual", Recovery: "none"}}
	if spec.Destructive || p.Tool == "host_exec" || tool.Source == "ext" {
		p.Risk = "high"
	}
	if sess.DefenseMode == ModeConfirm {
		p.Approval = "pending"
	}
	var assistant model.OpsAgentMessage
	if err := s.db.Select("content").Where("session_id = ? AND id = ?", sess.ID, call.BatchID).First(&assistant).Error; err != nil {
		return nil, err
	}
	p.Reason = trunc(displayLines(strings.TrimSpace(assistant.Content)), 500)
	if p.Reason == "" {
		p.Reason = trunc(displayLines(sess.Title), 160)
	}
	p.HostID = resourceID(args["hostId"])
	if _, has := args["hostId"]; sess.HostID != nil && (p.Tool == "host_exec" && p.HostID == 0 || isFileMutatingTool(p.Tool) && !has) {
		p.HostID = *sess.HostID
	}
	p.point.Binding, p.HostName = s.hostIdentity(p.HostID)
	if raw, ok := args["hostId"]; ok && (p.Tool == "host_exec" || isFileMutatingTool(p.Tool)) {
		// 只有明确的 0 表示本机/默认目标。非法 ID 不可被工具参数转换截断为另一台主机。
		p.invalidTarget = resourceID(raw) == 0 && raw != float64(0) && raw != "0"
	}
	p.Target = p.Tool
	for _, key := range []string{"domain", "containerId", "projectId", "taskId", "ruleId", "name", "id", "ip", "hostId"} {
		if v, ok := args[key]; ok {
			p.Target = key + ":" + trunc(fmt.Sprint(v), 160)
			break
		}
	}
	switch {
	case p.invalidTarget:
		p.Target = p.Tool
	case isFileMutatingTool(p.Tool):
		s.planFile(p, args)
	case p.Tool == "site_admin":
		p.SiteID = resourceID(args["siteId"])
		if p.Action == "create" {
			p.SiteID, p.Check = 0, "site"
		} else {
			s.planSite(p, args)
		}
		// 无法预检时绝不退回不带版本条件的 SaveConf。
		p.invalidTarget = p.Action == "conf_save" && p.revision.Version == ""
	case p.Tool == "host_exec":
		p.Target = fmt.Sprintf("host:%d", p.HostID)
		p.Check = "exit"
	case p.Tool == "app_admin":
		s.planApplication(p, args)
	}
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&p.OpsChange).Error; err != nil {
			return err
		}
		fields := map[string]any{}
		if p.Diff != "" && s.box != nil {
			enc, err := s.box.SealECtx(diffContext(p.ID), p.Diff)
			if err != nil {
				return err
			}
			fields["diff_enc"] = enc
		}
		if p.Recovery != "none" {
			enc, err := s.box.SealECtx(changeContext(&p.OpsChange), string(mustJSON(p.point)))
			if err != nil {
				return err
			}
			fields["snapshot"] = enc
		}
		if len(fields) == 0 {
			return nil
		}
		return updatedOne(tx.Model(&p.OpsChange).Updates(fields))
	})
	return p, err
}

func (s *Service) transition(p *ChangePlan, state string) error {
	prev := p.Status
	p.Status = state
	if state == "executing" && p.Approval == "pending" {
		p.Approval = "approved"
	}
	if state == "rejected" || state == "unknown" || state == "conflict" {
		p.Recovery = "none"
	}
	fields := map[string]any{
		"status": state, "approval": p.Approval, "recovery": p.Recovery, "evidence": p.Evidence,
		"site_id": p.SiteID, "target": p.Target, "check": p.Check, "revision": p.Revision,
	}
	if p.Recovery == "none" {
		fields["snapshot"] = ""
	}
	return updatedOne(s.db.Model(&model.OpsChange{}).Where("id = ? AND status = ?", p.ID, prev).Updates(fields))
}

// 恢复点始终使用原批准目标，绝不使用客户端提交的路径、内容、主机或哈希。
func (s *Service) openPoint(c *model.OpsChange) (restorePoint, error) {
	var point restorePoint
	if s.box == nil || c.Snapshot == "" {
		return point, gorm.ErrInvalidData
	}
	data, err := s.box.OpenCtx(changeContext(c), c.Snapshot)
	if err != nil || json.Unmarshal([]byte(data), &point) != nil || digestText(point.Content).SHA256 != c.Before {
		return point, gorm.ErrInvalidData
	}
	return point, nil
}
