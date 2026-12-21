package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

func TestSunnyMailboxDeleteRemovesAccountManagementRecords(t *testing.T) {
	s := newSunnySessionTestServer(t)
	if err := s.db.AutoMigrate(&SunnyMailboxLease{}); err != nil {
		t.Fatalf("migrate mailbox leases: %v", err)
	}
	var mailbox SunnyMailbox
	if err := s.db.Where("email = ?", "session@example.com").First(&mailbox).Error; err != nil {
		t.Fatalf("load mailbox: %v", err)
	}

	id := strconv.FormatUint(uint64(mailbox.ID), 10)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodDelete, "/api/sunny/mailboxes/"+id, nil)
	s.sunnyMailboxes(recorder, request, []string{id})
	if recorder.Code != http.StatusOK {
		t.Fatalf("delete status = %d, body = %s", recorder.Code, recorder.Body.String())
	}

	var mailboxCount, accountCount, sessionCount int64
	if err := s.db.Model(&SunnyMailbox{}).Where("id = ?", mailbox.ID).Count(&mailboxCount).Error; err != nil {
		t.Fatalf("count mailbox: %v", err)
	}
	if err := s.db.Model(&SunnyAccount{}).Where("mailbox_id = ?", mailbox.ID).Count(&accountCount).Error; err != nil {
		t.Fatalf("count account: %v", err)
	}
	if err := s.db.Model(&SunnySession{}).Where("email = ?", mailbox.Email).Count(&sessionCount).Error; err != nil {
		t.Fatalf("count session: %v", err)
	}
	if mailboxCount != 0 || accountCount != 0 || sessionCount != 0 {
		t.Fatalf("deleted mailbox left records: mailboxes=%d accounts=%d sessions=%d", mailboxCount, accountCount, sessionCount)
	}

	recorder = httptest.NewRecorder()
	s.sunnySessions(recorder, httptest.NewRequest(http.MethodGet, "/api/sunny/sessions?page=1&page_size=10", nil), nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("session list status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if bytes.Contains(recorder.Body.Bytes(), []byte(mailbox.Email)) {
		t.Fatalf("deleted mailbox still appears in account management: %s", recorder.Body.String())
	}
}

func TestSunnySessionBatchDeleteCascadesReboundMailbox(t *testing.T) {
	s := newSunnySessionTestServer(t)
	if err := s.db.AutoMigrate(&SunnyMailboxLease{}); err != nil {
		t.Fatalf("migrate mailbox leases: %v", err)
	}
	var baseSession SunnySession
	if err := s.db.Where("email = ?", "session@example.com").First(&baseSession).Error; err != nil {
		t.Fatalf("load base session: %v", err)
	}
	mailbox := SunnyMailbox{
		Email: "original@example.com", RebindEmail: "rebound@example.com", Status: "已封禁", Enabled: true,
	}
	if err := s.db.Create(&mailbox).Error; err != nil {
		t.Fatalf("create rebound mailbox: %v", err)
	}
	account := SunnyAccount{
		MailboxID: mailbox.ID, Email: mailbox.Email, RebindEmail: mailbox.RebindEmail, Status: "已封禁",
	}
	if err := s.db.Create(&account).Error; err != nil {
		t.Fatalf("create rebound account: %v", err)
	}
	session := SunnySession{AccountID: account.ID, Email: mailbox.Email}
	if err := s.db.Create(&session).Error; err != nil {
		t.Fatalf("create rebound session: %v", err)
	}

	payload := []byte(`{"session_ids":[` + strconv.FormatUint(uint64(baseSession.ID), 10) + `,` + strconv.FormatUint(uint64(session.ID), 10) + `]}`)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/sunny/sessions/batch-delete", bytes.NewReader(payload))
	request.Header.Set("Content-Type", "application/json")
	s.sunnySessions(recorder, request, []string{"batch-delete"})
	if recorder.Code != http.StatusOK {
		t.Fatalf("batch delete status = %d, body = %s", recorder.Code, recorder.Body.String())
	}

	var mailboxCount, accountCount, sessionCount int64
	if err := s.db.Model(&SunnyMailbox{}).Where("email IN ?", []string{"session@example.com", "original@example.com"}).Count(&mailboxCount).Error; err != nil {
		t.Fatalf("count mailboxes: %v", err)
	}
	if err := s.db.Model(&SunnyAccount{}).Where("email IN ?", []string{"session@example.com", "original@example.com"}).Count(&accountCount).Error; err != nil {
		t.Fatalf("count accounts: %v", err)
	}
	if err := s.db.Model(&SunnySession{}).Where("id IN ?", []uint{baseSession.ID, session.ID}).Count(&sessionCount).Error; err != nil {
		t.Fatalf("count sessions: %v", err)
	}
	if mailboxCount != 2 || accountCount != 0 || sessionCount != 0 {
		t.Fatalf("batch delete left records: mailboxes=%d accounts=%d sessions=%d", mailboxCount, accountCount, sessionCount)
	}
}
