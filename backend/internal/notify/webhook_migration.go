package notify

import (
	"encoding/json"
	"errors"
	"log/slog"
	"strings"

	"gorm.io/gorm"

	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/pkg"
)

const legacyNotifyWebhookPluginID = "notify-webhook"

func (s *Service) migrateLegacyWebhookPlugin() {
	if err := s.doMigrateLegacyWebhookPlugin(); err != nil {
		slog.Error("迁移 Webhook 通知插件配置失败", "err", err)
	}
}

func (s *Service) doMigrateLegacyWebhookPlugin() error {
	if !s.db.Migrator().HasTable(&model.PluginSetting{}) {
		return nil
	}
	var rows []model.PluginSetting
	if err := s.db.Where("plugin_id = ?", legacyNotifyWebhookPluginID).Find(&rows).Error; err != nil {
		return err
	}
	enabled := true
	hasRecord := false
	if s.db.Migrator().HasTable(&model.PluginRecord{}) {
		var rec model.PluginRecord
		if err := s.db.Where("plugin_id = ?", legacyNotifyWebhookPluginID).First(&rec).Error; err == nil {
			hasRecord = true
			enabled = rec.Enabled
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
	}
	if len(rows) == 0 && !hasRecord {
		return nil
	}

	legacy := make(map[string]model.PluginSetting, len(rows))
	for _, row := range rows {
		legacy[row.Key] = row
	}
	if s.getSetting(keyWebhookTargets) == "" {
		if hookRow, ok := legacy["hook_url"]; ok {
			hookURL, err := s.openLegacyPluginValue(hookRow)
			if err != nil {
				return err
			}
			if hookURL = strings.TrimSpace(hookURL); hookURL != "" && validateWebhookURL(hookURL) == nil {
				secret := ""
				if secretRow, ok := legacy["secret"]; ok {
					secret, err = s.openLegacyPluginValue(secretRow)
					if err != nil {
						return err
					}
				}
				targets := []webhookTarget{{
					ID: newWebhookTargetID(), Name: webhookURLHost(hookURL), URL: hookURL, Secret: secret, Enabled: enabled,
				}}
				if err := s.storeWebhookTargets(targets); err != nil {
					return err
				}
				if err := s.migrateLegacyWebhookSubs(legacy["events"].Value); err != nil {
					return err
				}
			}
		}
	}

	return s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("plugin_id = ?", legacyNotifyWebhookPluginID).Delete(&model.PluginSetting{}).Error; err != nil {
			return err
		}
		for _, modelValue := range []any{&model.PluginRecord{}, &model.PluginRevision{}, &model.PluginDiagnostic{}} {
			if !tx.Migrator().HasTable(modelValue) {
				continue
			}
			if err := tx.Where("plugin_id = ?", legacyNotifyWebhookPluginID).Delete(modelValue).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Service) openLegacyPluginValue(row model.PluginSetting) (string, error) {
	if row.Value == "" || (!row.Encrypted && !strings.HasPrefix(row.Value, "v2:")) {
		return row.Value, nil
	}
	return s.box.OpenCtx(pkg.CtxPluginSetting(row.PluginID, row.Key), row.Value)
}

func (s *Service) migrateLegacyWebhookSubs(rawEvents string) error {
	subs := s.loadSubs()
	if subs[ChannelWebhook] != nil {
		return nil
	}
	selected := map[string]bool{}
	for _, item := range strings.Split(rawEvents, ",") {
		if item = strings.TrimSpace(item); item != "" {
			selected[item] = true
		}
	}
	if len(selected) == 0 {
		for _, key := range []string{"sitecheck.down", "cert.issued", "cert.expiring", "cert.failed"} {
			selected[key] = true
		}
	}
	mapped := make(map[string]bool, len(selected)+len(s.TypeDefs("")))
	for _, def := range s.TypeDefs("") {
		mapped[def.Key] = selected[def.Key]
	}
	for key := range selected {
		mapped[key] = true
	}
	subs[ChannelWebhook] = mapped
	b, err := json.Marshal(subs)
	if err != nil {
		return err
	}
	return s.setSetting(keySubs, string(b))
}
