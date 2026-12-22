package main

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// The original mailbox and its replacement are independent. Only a change to
// the original address or its provider fields may regenerate the original raw line.
func sunnyMailboxRawForEmail(m SunnyMailbox, email string) string {
	if normalizeSunnyMailboxType(m.MailboxType) != "microsoft" {
		if strings.TrimSpace(m.AccessKey) == "" {
			return ""
		}
		return sunnyURLAPIRaw(email, m.AccessKey)
	}
	if m.Password != "" || m.ClientID != "" || m.RefreshToken != "" {
		return sunnyMicrosoftRaw(email, m.Password, m.ClientID, m.RefreshToken)
	}
	if _, tail, ok := strings.Cut(m.Raw, "----"); ok {
		return email + "----" + tail
	}
	return email
}

func sunnyMailboxPickupHash(m SunnyMailbox) string {
	if strings.TrimSpace(m.RebindEmail) != "" {
		return domainMailboxTokenHashFromCredential(m.RebindMailboxAPI, m.RebindEmail)
	}
	if normalizeSunnyMailboxType(m.MailboxType) == "domain" {
		return domainMailboxTokenHashFromCredential(m.AccessKey, m.Email)
	}
	return ""
}

func sunnyMailboxLineChanged(before, m SunnyMailbox) bool {
	return before.Raw != m.Raw || before.Email != m.Email || before.AccessKey != m.AccessKey ||
		before.RebindEmail != m.RebindEmail || before.RebindMailboxAPI != m.RebindMailboxAPI ||
		before.MailboxType != m.MailboxType || before.MailboxChannel != m.MailboxChannel ||
		before.Password != m.Password || before.ClientID != m.ClientID || before.RefreshToken != m.RefreshToken
}

// Keep the display fields accepted by the two editors and batch actions in
// sync. Do not normalize the opaque pickup and replacement API fields here.
func normalizeSunnyIdentityForm(body map[string]any) error {
	if raw, ok := body["status"]; ok {
		status := normalizeSunnyMailboxCountStatus(text(raw))
		if text(raw) == "" || !slices.Contains(sunnyMailboxStatuses, status) {
			return errors.New("邮箱状态无效")
		}
		body["status"] = status
	}
	if raw, ok := body["plan_type"]; ok {
		plan := normalizeSunnyPlanType(text(raw))
		if !sunnyEditablePlan(plan) {
			return errors.New("套餐类型无效")
		}
		body["plan_type"] = plan
	}
	if raw, ok := body["enabled"]; ok {
		if _, valid := raw.(bool); !valid {
			return errors.New("启用状态无效")
		}
	}
	if raw, ok := body["trial_eligibility"]; ok && normalizeSunnyTrialFilter(text(raw)) == "" {
		return errors.New("试用资格无效")
	}
	return nil
}

func parseSunnyMailboxForm(r *http.Request) (map[string]any, error) {
	body, err := parseIdentityBody(r)
	if err != nil {
		return nil, err
	}
	if _, explicit := body["plan_type"]; !explicit && body["account_type"] != nil {
		body["plan_type"] = body["account_type"]
	}
	return body, normalizeSunnyIdentityForm(body)
}

func applySunnyMailboxEdit(m *SunnyMailbox, body map[string]any) error {
	before := *m
	if body["mailbox_type"] != nil || body["mailbox_channel"] != nil {
		m.MailboxType = normalizeSunnyMailboxType(fallback(text(body["mailbox_type"]), m.MailboxType))
		m.MailboxChannel = normalizeSunnyMailboxChannel(m.MailboxType, text(body["mailbox_channel"]))
	}
	if raw := text(body["raw"]); raw != "" && raw != strings.TrimSpace(m.Raw) {
		fields, err := parseSunnyMailboxLineForProvider(raw, m.MailboxType, m.MailboxChannel)
		if err != nil {
			return err
		}
		m.Email, m.AccessKey = fields["email"], fields["access_key"]
		m.Password, m.ClientID, m.RefreshToken = fields["password"], fields["client_id"], fields["refresh_token"]
		if fields["openai_rt"] != "" {
			m.OpenAIRT = fields["openai_rt"]
		}
		m.Raw = raw
	}
	if value, ok := body["email"]; ok {
		m.Email = text(value)
	}
	if before.Email != m.Email {
		email, err := normalizeSunnyEditableEmail(m.Email)
		if err != nil {
			return err
		}
		m.Email = email
	}
	if value, ok := body["rebind_email"]; ok {
		m.RebindEmail = text(value)
		if m.RebindEmail != "" {
			if _, err := normalizeSunnyEditableEmail(m.RebindEmail); err != nil {
				return err
			}
		}
	}
	if value, ok := body["rebind_mailbox_api"]; ok {
		m.RebindMailboxAPI = sunnyMailboxInputText(value)
	}
	if value, ok := body["access_key"]; ok {
		m.AccessKey = sunnyMailboxInputText(value)
	}
	if value := text(body["chatgpt_password"]); value != "" {
		m.ChatGPTPassword = value
	}
	if boolValue(body["clear_chatgpt_password"], false) {
		m.ChatGPTPassword = ""
	}
	if value := text(body["totp_secret"]); value != "" {
		secret, err := normalizeSunnyTOTPSecret(value)
		if err != nil {
			return err
		}
		m.TOTPSecret = secret
	}
	if boolValue(body["clear_totp_secret"], false) {
		m.TOTPSecret = ""
	}
	if value := text(body["password"]); value != "" {
		m.Password = value
	}
	if value := text(body["client_id"]); value != "" {
		m.ClientID = value
	}
	if value := text(body["refresh_token"]); value != "" {
		m.RefreshToken = value
	}
	if value := text(body["openai_rt"]); value != "" {
		m.OpenAIRT = value
	}
	if before.Email != m.Email || before.Raw != m.Raw || before.MailboxType != m.MailboxType ||
		before.MailboxChannel != m.MailboxChannel || before.Password != m.Password ||
		before.ClientID != m.ClientID || before.RefreshToken != m.RefreshToken ||
		(body["access_key"] != nil && normalizeSunnyMailboxType(m.MailboxType) != "microsoft") {
		m.Raw = sunnyMailboxRawForEmail(*m, m.Email)
	}
	if sunnyMailboxLineChanged(before, *m) {
		m.PickupTokenHash = sunnyMailboxPickupHash(*m)
	}
	if value := text(body["status"]); value != "" {
		m.Status = value
	}
	if value := text(body["plan_type"]); value != "" {
		m.AccountType = value
	}
	if value, ok := body["enabled"].(bool); ok {
		m.Enabled = value
	}
	if value, ok := body["last_error"]; ok {
		m.LastError = text(value)
	}
	if value, ok := body["trial_eligibility"]; ok {
		m.TrialEligibility = normalizeSunnyTrialEligibility(text(value))
		m.TrialCheckError = ""
		m.TrialCheckedAt = sunnyManualTrialCheckedAt(m.TrialEligibility)
	}
	return nil
}

var errSunnyMissingGroup = errors.New("邮箱分组不存在，请刷新后重试")

// Group edits take the corresponding exclusive lock before renaming or deleting.
func sunnyGroupForWrite(tx *gorm.DB, id int) (SunnyMailboxGroup, error) {
	var group SunnyMailboxGroup
	if id <= 0 {
		return group, errSunnyMissingGroup
	}
	err := tx.Clauses(clause.Locking{Strength: "SHARE"}).First(&group, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return group, errSunnyMissingGroup
	}
	return group, err
}

func (s *Server) editSunnyMailbox(w http.ResponseWriter, r *http.Request, id uint) {
	body, err := parseSunnyMailboxForm(r)
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	var m SunnyMailbox
	status := http.StatusInternalServerError
	err = s.db.Transaction(func(tx *gorm.DB) error {
		var group SunnyMailboxGroup
		if value, ok := body["group_id"]; ok {
			var err error
			group, err = sunnyGroupForWrite(tx, intValue(value, 0))
			if err != nil {
				return err
			}
		}
		// Compose partial changes against the locked row. Concurrent edits of
		// different fields must derive the same session snapshot in either order.
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&m, id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				status = 404
			}
			return err
		}
		before := m
		if err := applySunnyMailboxEdit(&m, body); err != nil {
			status = 422
			return err
		}
		if sunnyEmailKey(before.Email) != sunnyEmailKey(m.Email) {
			if err := sunnyEmailRenameConflict(tx, m.Email, before.Email); err != nil {
				if strings.Contains(err.Error(), "已被其他") {
					status = 409
				}
				return err
			}
		}
		if group.ID != 0 {
			m.GroupID = group.ID
		} else if m.GroupID != 0 && body["access_token"] != nil {
			if err := tx.Where("id = ?", m.GroupID).Find(&group).Error; err != nil {
				return err
			}
		}
		if unifiedSunnyIdentities(tx) {
			if err := updateSunnyIdentityMailbox(tx, before, m, group.Name, body); err != nil {
				return err
			}
			return tx.First(&m, m.ID).Error
		}
		return updateLegacySunnyMailbox(tx, before, m, group.Name, body)
	})
	if err != nil {
		if errors.Is(err, errSunnyMissingGroup) {
			status = 400
		} else if sunnyUniqueConflict(err) {
			status, err = 409, errSunnyExistingMailbox
		}
		writeError(w, status, err.Error())
		return
	}
	s.writeSunnyMailbox(w, m)
}

func updateLegacySunnyMailbox(tx *gorm.DB, before, m SunnyMailbox, groupName string, body map[string]any) error {
	if err := tx.Save(&m).Error; err != nil {
		return err
	}
	if before.Email != m.Email {
		if err := tx.Model(&SunnyAccount{}).Where("LOWER(email) = ?", sunnyEmailKey(before.Email)).Update("email", m.Email).Error; err != nil {
			return err
		}
		if err := tx.Model(&SunnySession{}).Where("LOWER(email) = ?", sunnyEmailKey(before.Email)).Updates(map[string]any{
			"email": m.Email, "raw_mailbox_line": sunnyMailboxCredentialLine(m),
		}).Error; err != nil {
			return err
		}
	}
	if before.RebindEmail != m.RebindEmail || before.RebindMailboxAPI != m.RebindMailboxAPI {
		if err := tx.Model(&SunnyAccount{}).Where("mailbox_id = ?", m.ID).Updates(map[string]any{
			"rebind_email": m.RebindEmail, "rebind_mailbox_api": m.RebindMailboxAPI,
		}).Error; err != nil {
			return err
		}
	}
	if sunnyMailboxLineChanged(before, m) {
		var linkedAccounts []SunnyAccount
		if err := tx.Select("id").Where("mailbox_id = ?", m.ID).Find(&linkedAccounts).Error; err != nil {
			return err
		}
		accountIDs := make([]uint, 0, len(linkedAccounts))
		for _, account := range linkedAccounts {
			accountIDs = append(accountIDs, account.ID)
		}
		if len(accountIDs) > 0 {
			if err := tx.Model(&SunnySession{}).Where("account_id IN ?", accountIDs).Update("raw_mailbox_line", sunnyMailboxCredentialLine(m)).Error; err != nil {
				return err
			}
		}
	}
	if v, ok := body["access_token"]; ok {
		if err := sunnySaveMailboxAccessToken(tx, m, groupName, text(v)); err != nil {
			return err
		}
	}
	if m.AccountType != before.AccountType {
		if err := tx.Model(&SunnyAccount{}).Where("email = ?", m.Email).Update("account_type", m.AccountType).Error; err != nil {
			return err
		}
	}
	if _, ok := body["trial_eligibility"]; ok {
		if err := tx.Model(&SunnyAccount{}).Where("email = ?", m.Email).Updates(map[string]any{
			"trial_eligibility": m.TrialEligibility, "trial_check_error": "", "trial_checked_at": m.TrialCheckedAt,
		}).Error; err != nil {
			return err
		}
	}
	return nil
}
