package main

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var errSunnyExistingMailbox = errors.New("该主邮箱已有配置，请编辑原记录")

func sunnyInputGroup(db *gorm.DB, body map[string]any) (SunnyMailboxGroup, error) {
	if value := text(body["group_id"]); value != "" && value != "0" {
		return sunnyGroupForWrite(db, intValue(value, 0))
	}
	return ensureSunnyGroup(db, fallback(text(body["group_name"]), defaultGroupName))
}

func (s *Server) sunnyMailboxFromBody(body map[string]any) (SunnyMailbox, error) {
	m := SunnyMailbox{MailboxType: normalizeSunnyMailboxType(text(body["mailbox_type"])), AccountType: "free", Status: "未注册", Enabled: true, LatestMailJSON: "{}"}
	m.MailboxChannel = normalizeSunnyMailboxChannel(m.MailboxType, text(body["mailbox_channel"]))
	if err := applySunnyMailboxEdit(&m, body); err != nil {
		return SunnyMailbox{}, err
	}
	if m.Email == "" || (m.MailboxType == "microsoft" && (m.ClientID == "" || m.RefreshToken == "")) {
		return SunnyMailbox{}, errors.New(sunnyMailboxFormatHint(m.MailboxType, m.MailboxChannel))
	}
	if m.OpenAIRT != "" && m.Status == "未注册" {
		m.Status = "已注册"
	}
	group, err := sunnyInputGroup(s.db, body)
	m.GroupID = group.ID
	return m, err
}

func (s *Server) createSunnyMailbox(w http.ResponseWriter, r *http.Request) {
	body, err := parseSunnyMailboxForm(r)
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	m, err := s.sunnyMailboxFromBody(body)
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	if err := s.saveSunnyMailboxSource(&m, false, body); err != nil {
		if errors.Is(err, errSunnyExistingMailbox) || sunnyUniqueConflict(err) {
			writeError(w, 409, errSunnyExistingMailbox.Error())
			return
		}
		if errors.Is(err, errSunnyMissingGroup) {
			writeError(w, 400, err.Error())
			return
		}
		writeError(w, 500, err.Error())
		return
	}
	s.writeSunnyMailbox(w, m)
}

// A row from a legacy account/session import may not have a mailbox ID yet.
// Attach only on an exact normalized PRIMARY address. An alias is never a key.
func (s *Server) saveSunnyMailboxSource(m *SunnyMailbox, replace bool, body map[string]any) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		group, err := sunnyGroupForWrite(tx, int(m.GroupID))
		if err != nil {
			return err
		}
		var owner struct {
			IdentityID       uint
			SessionID        uint
			MailboxID        uint
			Email            string
			RebindEmail      string
			RebindMailboxAPI string
			AccountStatus    string
		}
		query := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("lower(trim(email)) = ?", sunnyEmailKey(m.Email))
		if unifiedSunnyIdentities(tx) {
			query = query.Table("sunny_identities").Select("identity_id,session_id,mailbox_id,email,rebind_email,rebind_mailbox_api,account_status")
		} else {
			query = query.Table("sunny_mailboxes").Select("id AS mailbox_id,email,rebind_email,rebind_mailbox_api")
		}
		if err := query.Limit(1).Find(&owner).Error; err != nil {
			return err
		}
		if owner.MailboxID != 0 && !replace {
			return errSunnyExistingMailbox
		}
		if owner.IdentityID == 0 && owner.MailboxID == 0 {
			// GORM treats false as missing for fields tagged default:true.
			enabled := m.Enabled
			if err := tx.Create(m).Error; err != nil {
				return err
			}
			if !enabled {
				m.Enabled = false
				return tx.Model(m).UpdateColumn("enabled", false).Error
			}
			return nil
		}
		m.Email = owner.Email
		if replace || body["rebind_email"] == nil {
			m.RebindEmail = owner.RebindEmail
		}
		if replace || body["rebind_mailbox_api"] == nil {
			m.RebindMailboxAPI = owner.RebindMailboxAPI
		}
		m.Raw = sunnyMailboxRawForEmail(*m, m.Email)
		now := time.Now()
		fields := map[string]any{
			"mailbox_type": m.MailboxType, "mailbox_channel": m.MailboxChannel, "access_key": m.AccessKey,
			"password": m.Password, "client_id": m.ClientID, "refresh_token": m.RefreshToken, "raw": m.Raw,
			"pickup_token_hash": sunnyMailboxPickupHash(*m), "updated_at": now,
		}
		if owner.MailboxID == 0 || intValue(body["group_id"], 0) > 0 || text(body["group_name"]) != "" {
			fields["group_id"] = group.ID
			if unifiedSunnyIdentities(tx) {
				fields["group_name"] = group.Name
			}
		}
		// A mailbox-only file carries no account secrets or lifecycle metadata.
		if m.ChatGPTPassword != "" {
			fields["chat_gpt_password"] = m.ChatGPTPassword
		}
		if m.TOTPSecret != "" {
			fields["totp_secret"] = m.TOTPSecret
		}
		if !unifiedSunnyIdentities(tx) {
			if m.OpenAIRT != "" {
				fields["openai_rt"] = m.OpenAIRT
			}
			return tx.Model(&SunnyMailbox{}).Where("id = ?", owner.MailboxID).Updates(fields).Error
		}
		if m.OpenAIRT != "" {
			fields["mailbox_openai_rt"] = m.OpenAIRT
		}
		if owner.MailboxID == 0 {
			fields["mailbox_id"] = gorm.Expr("nextval('sunny_identity_mailbox_seq')")
			fields["created_at"], fields["enabled"] = now, m.Enabled
			fields["rebind_email"], fields["rebind_mailbox_api"] = m.RebindEmail, m.RebindMailboxAPI
			if text(body["status"]) == "" {
				if owner.SessionID != 0 {
					m.Status = sunnySessionStatus(0, "", owner.AccountStatus)
				} else if owner.AccountStatus != "" {
					m.Status = normalizeSunnyMailboxCountStatus(owner.AccountStatus)
				}
			}
			fields["status"] = m.Status
			if !replace && body["plan_type"] != nil {
				fields["account_type"] = m.AccountType
			}
			if !replace && body["trial_eligibility"] != nil {
				fields["trial_eligibility"], fields["trial_check_error"], fields["trial_checked_at"] = m.TrialEligibility, "", m.TrialCheckedAt
			}
		}
		fields["raw_mailbox_line"] = gorm.Expr("CASE WHEN session_id IS NOT NULL THEN ? ELSE raw_mailbox_line END", sunnyMailboxCredentialLine(*m))
		result := tx.Table("sunny_identities").Where("identity_id = ?", owner.IdentityID).Updates(fields)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return errSunnyStaleSelection
		}
		if replace {
			return nil
		}
		return tx.Where("email = ?", owner.Email).First(m).Error
	})
}

func (s *Server) sunnyImportMailboxes(w http.ResponseWriter, r *http.Request) {
	body := s.sunnyReadImportBody(r)
	if text(body["lines"]) == "" {
		writeError(w, 400, "请提供待导入的邮箱")
		return
	}
	group, err := sunnyInputGroup(s.db, body)
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	provider := normalizeSunnyMailboxType(text(body["mailbox_type"]))
	channel := normalizeSunnyMailboxChannel(provider, text(body["mailbox_channel"]))
	parsed := map[string]SunnyMailbox{}
	var order []string
	bad := []string{}
	for i, line := range strings.Split(text(body["lines"]), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields, err := parseSunnyMailboxLineForProvider(line, provider, channel)
		if err != nil {
			bad = append(bad, fmt.Sprintf("第 %d 行：%s", i+1, err))
			continue
		}
		m := SunnyMailbox{Email: fields["email"], GroupID: group.ID, MailboxType: provider, MailboxChannel: channel,
			AccessKey: fields["access_key"], Password: fields["password"], ClientID: fields["client_id"], RefreshToken: fields["refresh_token"],
			OpenAIRT: fields["openai_rt"], AccountType: "free", Status: "未注册", Enabled: true, LatestMailJSON: "{}"}
		if m.OpenAIRT != "" {
			m.Status = "已注册"
		}
		m.Raw = sunnyMailboxRawForEmail(m, m.Email)
		m.PickupTokenHash = sunnyMailboxPickupHash(m)
		key := sunnyEmailKey(m.Email)
		if _, exists := parsed[key]; !exists {
			order = append(order, key)
		}
		parsed[key] = m
	}
	imported := 0
	for _, key := range order {
		m := parsed[key]
		if err := s.saveSunnyMailboxSource(&m, true, body); err != nil {
			bad = append(bad, m.Email+" => "+err.Error())
			continue
		}
		imported++
	}
	writeJSON(w, 200, map[string]any{"ok": len(bad) == 0, "imported": imported, "failed": len(bad), "errors": bad})
}
