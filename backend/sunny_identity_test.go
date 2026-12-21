package main

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// Each test gets an isolated search_path. Never use the application DATABASE_URL.
func newSunnyIdentityTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("SUNNY_TEST_POSTGRES_URL")
	if dsn == "" {
		t.Skip("set SUNNY_TEST_POSTGRES_URL to run PostgreSQL identity integration tests")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		t.Fatal("SUNNY_TEST_POSTGRES_URL must be a PostgreSQL URL")
	}
	schema := fmt.Sprintf("sunny_test_%d_%d", os.Getpid(), time.Now().UnixNano())
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	db, err := gorm.Open(postgres.Open(u.String()), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	if err := db.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Exec("DROP SCHEMA " + schema + " CASCADE").Error; err != nil {
			t.Error(err)
		}
	})
	return db
}

func TestSunnyIdentitySchemaFreshAndRepeated(t *testing.T) {
	db := newSunnyIdentityTestDB(t)
	if err := migrateSunnyDatabase(db); err != nil {
		t.Fatal(err)
	}
	m := SunnyMailbox{Email: "Only@example.com", Status: "未注册", Enabled: true}
	if err := db.Create(&m).Error; err != nil || m.ID == 0 {
		t.Fatalf("create mailbox: id=%d err=%v", m.ID, err)
	}
	if err := migrateSunnyDatabase(db); err != nil {
		t.Fatal(err)
	}
	var count int64
	for table, want := range map[string]int64{"sunny_identities": 1, "sunny_mailboxes": 1, "sunny_accounts": 0, "sunny_sessions": 0} {
		if err := db.Table(table).Count(&count).Error; err != nil || count != want {
			t.Fatalf("%s: count=%d, want %d, err=%v", table, count, want, err)
		}
	}
	if err := db.Exec(`INSERT INTO sunny_mailboxes(email) VALUES ('  only@EXAMPLE.com  ') ON CONFLICT DO NOTHING`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Table("sunny_identities").Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("normalized duplicate count=%d err=%v", count, err)
	}
}

func identityRequest(t *testing.T, s *Server, method, target, body string) map[string]any {
	t.Helper()
	req := httptest.NewRequest(method, "/api/sunny/"+target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	parts := strings.Split(strings.TrimPrefix(req.URL.Path, "/api/sunny/"), "/")
	if parts[0] == "mailboxes" {
		s.sunnyMailboxes(rec, req, parts[1:])
	} else {
		s.sunnySessions(rec, req, parts[1:])
	}
	if rec.Code != 200 {
		t.Fatalf("%s %s: status=%d, %s", method, target, rec.Code, rec.Body.String())
	}
	var result map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestSunnyIdentityMailboxAndSessionEditsShareOneRow(t *testing.T) {
	db := newSunnyIdentityTestDB(t)
	if err := migrateSunnyDatabase(db); err != nil {
		t.Fatal(err)
	}
	s := &Server{db: db}
	group := SunnyMailboxGroup{Name: "Other"}
	if err := db.Create(&group).Error; err != nil {
		t.Fatal(err)
	}
	m := SunnyMailbox{Email: "alpha@example.com", Status: "已注册", MailboxType: "apple", MailboxChannel: "url_api", AccessKey: "  custom pickup  ", Enabled: true}
	if err := db.Create(&m).Error; err != nil {
		t.Fatal(err)
	}
	mb := fmt.Sprintf("mailboxes/%d", m.ID)
	result := identityRequest(t, s, "PUT", mb, `{"access_token":"first","rebind_email":"alias@example.com","rebind_mailbox_api":"  free form  "}`)
	if result["access_token"] != "first" || result["access_key"] != "  custom pickup  " || result["rebind_mailbox_api"] != "  free form  " {
		t.Fatalf("custom fields changed: %v", result)
	}
	var sess SunnySession
	if err := db.First(&sess).Error; err != nil || sess.AccountID == 0 {
		t.Fatalf("missing session or owner: %v", err)
	}
	path := fmt.Sprintf("sessions/%d", sess.ID)
	identityRequest(t, s, "PUT", path, fmt.Sprintf(`{"email":"edited@example.com","status":"已接码","group_id":%d,"plan_type":"team","access_token":"second","session_json":"{\"accessToken\":\"second\",\"other\":1,\"auth\":{\"access_token\":\"second\"}}"}`, group.ID))
	updated := identityRequest(t, s, "GET", mb, "")
	if updated["email"] != "edited@example.com" || updated["access_token"] != "second" || updated["status"] != "已接码" || updated["plan_type"] != "team" || updated["group_name"] != group.Name || intValue(updated["account_id"], 0) != int(sess.AccountID) {
		t.Fatalf("mailbox differs: %v", updated)
	}
	identityRequest(t, s, "PUT", mb, `{"email":"renamed@example.com"}`)
	for _, target := range []string{"sessions?q=alias", "sessions?plan_type=team&rebind_email=present", "mailboxes?plan_type=team&summary=true"} {
		res := identityRequest(t, s, "GET", target, "")
		if intValue(res["total"], 0) != 1 {
			t.Fatalf("%s result=%v", target, res)
		}
		row := res["items"].([]any)[0].(map[string]any)
		if row["email"] != "renamed@example.com" || intValue(row["account_id"], 0) != int(sess.AccountID) || row["has_access_token"] != true || strings.Contains(dumpJSON(row), "second") {
			t.Fatalf("%s mismatch: %v", target, row)
		}
		sel := identityRequest(t, s, "GET", target+"&selection=all", "")
		if intValue(sel["total"], 0) != 1 {
			t.Fatalf("selection differs: %v", sel)
		}
	}
	if err := db.Model(&sess).Updates(map[string]any{"access_token_status": "valid", "expires_at": time.Now().Add(time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	identityRequest(t, s, "PUT", mb, `{"access_token":""}`)
	var saved SunnySession
	if err := db.First(&saved, sess.ID).Error; err != nil {
		t.Fatal(err)
	}
	if saved.AccessToken != "" || sunnyAccessTokenFromSessionJSON(saved.SessionJSON) != "" || saved.ExpiresAt.Valid || saved.AccessTokenStatus != "unknown" || intValue(jsonMap(saved.SessionJSON)["other"], 0) != 1 {
		t.Fatalf("stale AT or lost metadata: %v", saved)
	}
	if value, err := s.sunnySessionFieldValue(sess.ID, "access_token"); err != nil || value != "" {
		t.Fatalf("field restored stale AT: %q %v", value, err)
	}
	identityRequest(t, s, "POST", "sessions/batch-delete", fmt.Sprintf(`{"session_ids":[%d]}`, sess.ID))
	res := identityRequest(t, s, "GET", mb, "")
	if intValue(res["account_id"], -1) != 0 || res["access_key"] != "  custom pickup  " {
		t.Fatalf("mailbox lost after deletion: %v", res)
	}
	identityRequest(t, s, "PUT", mb, `{"access_token":"recreated"}`)
	var next SunnySession
	if err := db.First(&next).Error; err != nil || next.ID <= sess.ID || next.AccountID <= sess.AccountID {
		t.Fatalf("reused deleted IDs: %v %v", next, err)
	}
	identityRequest(t, s, "DELETE", mb, "")
	var count int64
	if err := db.Table("sunny_identities").Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("orphaned identity: count %d, %v", count, err)
	}
}

func TestSunnyIdentityUpgradeRejectsConflictingOwnershipAtomically(t *testing.T) {
	db := newSunnyIdentityTestDB(t)
	if err := db.Exec(`CREATE TABLE sunny_mailboxes(id bigint PRIMARY KEY, email text);
        CREATE TABLE sunny_accounts(id bigint PRIMARY KEY, email text, mailbox_id bigint);
        INSERT INTO sunny_mailboxes VALUES (1,'a@example.com'),(2,'b@example.com');
        INSERT INTO sunny_accounts VALUES (3,'b@example.com',1)`).Error; err != nil {
		t.Fatal(err)
	}
	if err := migrateSunnyDatabase(db); err == nil || !strings.Contains(err.Error(), "conflicting mailbox references") {
		t.Fatalf("expected conflict: %v", err)
	}
	var count int64
	if err := db.Table("sunny_mailboxes").Count(&count).Error; err != nil || count != 2 || db.Migrator().HasTable("sunny_mailboxes_legacy_v1") || db.Migrator().HasTable("sunny_identities") {
		t.Fatalf("migration was not rolled back: %v count=%d", err, count)
	}
}

func TestSunnyIdentityUpgradeKeepsDistinctPrimaryOwnersAndSequence(t *testing.T) {
	db := newSunnyIdentityTestDB(t)
	if err := db.Exec(`CREATE TABLE sunny_mailboxes(id bigserial PRIMARY KEY, email text, rebind_email text,open_airt text);
        CREATE TABLE sunny_accounts(id bigserial PRIMARY KEY, email text, mailbox_id bigint);
        CREATE TABLE sunny_sessions(id bigserial PRIMARY KEY, email text, account_id bigint,access_token text);
        INSERT INTO sunny_mailboxes(email,rebind_email,open_airt) VALUES ('one@example.com','two@example.com','historical'), ('two@example.com','','');
        INSERT INTO sunny_accounts(email,mailbox_id) VALUES ('two@example.com',2);
        INSERT INTO sunny_sessions(email,account_id,access_token) VALUES ('two@example.com',1,'two-only');
        SELECT setval('sunny_mailboxes_id_seq',500)`).Error; err != nil {
		t.Fatal(err)
	}
	if err := migrateSunnyDatabase(db); err != nil {
		t.Fatal(err)
	}
	s := &Server{db: db}
	first := identityRequest(t, s, "GET", "mailboxes/1", "")
	if first["access_token"] != "" || first["openai_rt"] != "historical" || intValue(first["account_id"], -1) != 0 {
		t.Fatalf("alias crossed owner: %v", first)
	}
	if row := identityRequest(t, s, "GET", "mailboxes/2", ""); row["access_token"] != "two-only" {
		t.Fatalf("second mailbox: %v", row)
	}
	identityRequest(t, s, "DELETE", "mailboxes/1", "")
	if row := identityRequest(t, s, "GET", "sessions", ""); intValue(row["total"], 0) != 1 {
		t.Fatalf("unrelated session removed: %v", row)
	}
	m := SunnyMailbox{Email: "new@example.com"}
	if err := db.Create(&m).Error; err != nil || m.ID != 501 {
		t.Fatalf("high water mark: id=%d err=%v", m.ID, err)
	}
}
