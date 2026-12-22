package main

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
)

func newIdentityCRUDServer(t *testing.T) *Server {
	t.Helper()
	db := newSunnyIdentityTestDB(t)
	if err := migrateSunnyDatabase(db); err != nil {
		t.Fatal(err)
	}
	return &Server{db: db}
}

func identityCRUD(t *testing.T, s *Server, method, target, body string, want int) map[string]any {
	t.Helper()
	req := httptest.NewRequest(method, "/api/sunny/"+target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.handleSunny(rec, req, strings.SplitN(target, "?", 2)[0])
	if rec.Code != want {
		t.Fatalf("%s %s: got %d, want %d: %s", method, target, rec.Code, want, rec.Body.String())
	}
	var result map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func assertIdentityCount(t *testing.T, s *Server, want int64, condition string, args ...any) {
	t.Helper()
	var count int64
	if err := s.db.Table("sunny_identities").Where(condition, args...).Count(&count).Error; err != nil || count != want {
		t.Errorf("%s: got %d rows, want %d, err=%v", condition, count, want, err)
	}
}

func TestSunnyIdentityManualRebindKeepsOriginalMailboxAndFindsItsNewPage(t *testing.T) {
	s := newIdentityCRUDServer(t)
	if err := s.db.Exec(`INSERT INTO sunny_identities(mailbox_id,account_id,session_id,email,group_id,status,mailbox_type,mailbox_channel,
        password,client_id,refresh_token,raw,updated_at) VALUES
        (11,21,31,'old_name@example.org',7,'已注册','microsoft','outlook','pass','client','refresh','original raw','2000-01-01'),
        (12,22,32,'oldXname@example.org',7,'已注册','microsoft','outlook','','','','','2000-01-02'),
        (13,23,33,'other@example.org',8,'已注册','apple','url_api','','','','','2000-01-03')`).Error; err != nil {
		t.Fatal(err)
	}
	const view = "mailboxes?summary=true&sort_by=updated_at&sort_order=desc&group_id=7&page_size=1&page=2"
	first := func(target string, want int) {
		t.Helper()
		result := identityRequest(t, s, "GET", target, "")
		items := result["items"].([]any)
		if len(items) != 1 || intValue(items[0].(map[string]any)["id"], 0) != want {
			t.Errorf("%s: expected only id %d, page=%v items=%v", target, want, result["page"], items)
		}
	}
	first(view, 11)
	identityRequest(t, s, "PUT", "mailboxes/11", `{"rebind_email":"new_alias@example.org","rebind_mailbox_api":"  manual text  "}`)
	assertIdentityCount(t, s, 1, `mailbox_id=11 AND account_id=21 AND session_id=31 AND group_id=7 AND status='已注册' AND email='old_name@example.org'
        AND rebind_email='new_alias@example.org' AND rebind_mailbox_api='  manual text  '`)
	assertIdentityCount(t, s, 1, `mailbox_id=11 AND mailbox_type='microsoft' AND mailbox_channel='outlook' AND access_key=''
        AND password='pass' AND client_id='client' AND refresh_token='refresh' AND raw='original raw'`)
	first(view, 12) // Normal pagination follows the updated_at sort.
	first(view+"&focus_id=11", 11)
	first(view+"&focus_id=11&plan_type=free", 11)
	first("mailboxes?summary=true&sort_by=updated_at&sort_order=asc&page_size=1&focus_id=11", 11)
	for _, endpoint := range []string{"mailboxes", "sessions"} {
		want := 11
		if endpoint == "sessions" {
			want = 31
		}
		for _, q := range []string{"q=OLD_name", "q=NEW_alias", "rebind_email=present&group_id=7"} {
			target := endpoint + "?summary=true&" + q
			first(target, want)
			ids := identityRequest(t, s, "GET", target+"&selection=all", "")["ids"]
			if dumpJSON(ids) != fmt.Sprintf("[%d]", want) {
				t.Errorf("%s selected %v", target, ids)
			}
		}
		first(endpoint+"?summary=true&rebind_email=missing&group_id=7&focus_id=11", want+1)
	}
	identityRequest(t, s, "PUT", "sessions/31", `{"rebind_mailbox_api":"  new API  "}`)
	identityRequest(t, s, "PUT", "mailboxes/11", `{"enabled":false}`)
	assertIdentityCount(t, s, 1, `mailbox_id=11 AND mailbox_type='microsoft' AND rebind_mailbox_api='  new API  '
        AND raw='original raw' AND raw_mailbox_line='new_alias@example.org----new API' AND NOT enabled`)
	identityRequest(t, s, "PUT", "sessions/31", `{"rebind_email":"","rebind_mailbox_api":""}`)
	assertIdentityCount(t, s, 1, `mailbox_id=11 AND rebind_email='' AND rebind_mailbox_api='' AND access_key='' AND pickup_token_hash=''
        AND raw='original raw' AND raw_mailbox_line='old_name@example.org----pass----client----refresh'`)
}

func TestSunnyIdentityManualEditPreservesUnrelatedFieldsAcrossProviders(t *testing.T) {
	s := newIdentityCRUDServer(t)
	for i, provider := range []string{"microsoft", "apple", "remail", "domain"} {
		id := i + 1
		if err := s.db.Exec(`INSERT INTO sunny_identities(mailbox_id,account_id,session_id,email,mailbox_type,mailbox_channel,raw,access_key,password,client_id,refresh_token,pickup_token_hash)
            VALUES (?,?,?,?,?,'legacy','keep raw','  original pickup  ','p','c','r','keep hash')`, id, id+10, id+20, provider+"@example.org", provider).Error; err != nil {
			t.Fatal(err)
		}
		mb, session := fmt.Sprintf("mailboxes/%d", id), fmt.Sprintf("sessions/%d", id+20)
		identityRequest(t, s, "PUT", mb, `{"status":"已接码"}`)
		assertIdentityCount(t, s, 1, `mailbox_id=? AND pickup_token_hash='keep hash' AND raw='keep raw' AND access_key='  original pickup  '`, id)
		identityRequest(t, s, "PUT", session, `{"rebind_email":"alias@example.org"}`)
		identityRequest(t, s, "PUT", session, `{"rebind_mailbox_api":" opaque "}`)
		identityRequest(t, s, "PUT", mb, `{"enabled":false}`)
		assertIdentityCount(t, s, 1, `mailbox_id=? AND mailbox_type=? AND mailbox_channel='legacy' AND raw='keep raw' AND access_key='  original pickup  '
            AND password='p' AND client_id='c' AND refresh_token='r' AND rebind_email='alias@example.org' AND rebind_mailbox_api=' opaque '`, id, provider)
		identityRequest(t, s, "PUT", mb, `{"access_key":"  different  "}`)
		assertIdentityCount(t, s, 1, `mailbox_id=? AND access_key='  different  ' AND rebind_mailbox_api=' opaque '`, id)
		identityRequest(t, s, "PUT", mb, `{"access_key":"","rebind_mailbox_api":""}`)
		assertIdentityCount(t, s, 1, `mailbox_id=? AND access_key='' AND rebind_mailbox_api='' AND pickup_token_hash=''`, id)
	}
}

func TestSunnyIdentityBatchChangesAreAtomicAndScopedByPublicID(t *testing.T) {
	s := newIdentityCRUDServer(t)
	if err := s.db.Exec(`INSERT INTO sunny_mailbox_groups(id,name) VALUES (7,'A'),(8,'B');
        INSERT INTO sunny_identities(mailbox_id,account_id,session_id,email,rebind_email,group_id,group_name,account_type,status,enabled,raw) VALUES
        (11,22,33,'one@example.org','two@example.org',7,'A','plus','已接码',false,'keep'),
        (22,33,11,'two@example.org','',7,'A','free','未注册',true,'two'),
        (33,11,22,'three@example.org','',8,'B','pro','已注册',true,'three');
        INSERT INTO sunny_mailbox_leases(mailbox_id,owner,expires_at) VALUES (11,'test',now()),(22,'test2',now())`).Error; err != nil {
		t.Fatal(err)
	}
	const update = "mailboxes/batch-update"
	const remove = "mailboxes/batch-delete"
	for _, body := range []string{`{"mailbox_ids":[11],"changes":{}}`, `{"mailbox_ids":[11],"changes":{"email":"other@example.org"}}`, `{"mailbox_ids":[11],"changes":{"group_id":9}}`, `{"mailbox_ids":[11],"changes":{"enabled":"bad"}}`, `{"mailbox_ids":[11,0],"changes":{"enabled":true}}`} {
		identityCRUD(t, s, "POST", update, body, 400)
	}
	identityCRUD(t, s, "POST", update, `{"mailbox_ids":[11,999],"changes":{"enabled":true}}`, 409)
	identityCRUD(t, s, "POST", remove, `{"mailbox_ids":[11,999]}`, 409)
	assertIdentityCount(t, s, 1, "mailbox_id=11 AND NOT enabled AND group_id=7")
	result := identityCRUD(t, s, "POST", update, `{"mailbox_ids":[11,33,11],"changes":{"group_id":8}}`, 200)
	if intValue(result["updated"], 0) != 2 {
		t.Errorf("batch count: %v", result)
	}
	assertIdentityCount(t, s, 1, "mailbox_id=11 AND NOT enabled AND group_id=8 AND group_name='B' AND account_type='plus' AND status='已接码' AND raw='keep'")
	assertIdentityCount(t, s, 1, "mailbox_id=33 AND enabled AND group_id=8 AND account_type='pro' AND status='已注册'")
	identityCRUD(t, s, "POST", update, `{"mailbox_ids":[33],"changes":{"enabled":false,"plan_type":"team","status":"已接码"}}`, 200)
	assertIdentityCount(t, s, 1, "mailbox_id=33 AND NOT enabled AND group_id=8 AND account_type='team' AND status='已接码'")
	identityCRUD(t, s, "POST", remove, `{"mailbox_ids":[11]}`, 200)
	assertIdentityCount(t, s, 0, "mailbox_id=11 OR account_id=22 OR session_id=33")
	assertIdentityCount(t, s, 1, "mailbox_id=22 AND account_id=33 AND session_id=11 AND raw='two'")
	var leases []SunnyMailboxLease
	if err := s.db.Find(&leases).Error; err != nil || len(leases) != 1 || leases[0].MailboxID != 22 {
		t.Fatalf("wrong leases: %v %v", leases, err)
	}
	identityCRUD(t, s, "POST", "sessions/batch-delete", `{"session_ids":[11,999]}`, 409)
	assertIdentityCount(t, s, 1, "mailbox_id=22 AND account_id=33 AND session_id=11")
	identityCRUD(t, s, "POST", "sessions/batch-delete", `{"session_ids":[11,11]}`, 200)
	assertIdentityCount(t, s, 1, "mailbox_id=22 AND account_id IS NULL AND session_id IS NULL AND raw='two'")
	assertIdentityCount(t, s, 1, "mailbox_id=33 AND account_id=11 AND session_id=22")
}

func TestSunnyIdentityGroupAndFormValidation(t *testing.T) {
	s := newIdentityCRUDServer(t)
	if err := s.db.Exec(`INSERT INTO sunny_mailbox_groups(id,name) VALUES (7,'A'),(8,'B'),(9,'默认分组');
        INSERT INTO sunny_identities(mailbox_id,account_id,session_id,email,group_id,group_name,updated_at) VALUES
        (11,21,31,'one@example.org',7,'A','2000-01-01'),(12,22,32,'two@example.org',8,'B','2000-01-01')`).Error; err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"mailboxes/11", "sessions/31"} {
		identityCRUD(t, s, "PUT", target, `{"group_id":404,"status":"失败"}`, 400)
		identityCRUD(t, s, "PUT", target, `{"email":`, 400)
		identityCRUD(t, s, "PUT", target, `{"email":" TWO@example.org "}`, 409)
	}
	assertIdentityCount(t, s, 1, "mailbox_id=11 AND group_id=7 AND updated_at='2000-01-01'")
	identityCRUD(t, s, "PUT", "mailbox-groups/9", `{"name":"Not default"}`, 409)
	identityCRUD(t, s, "PUT", "mailbox-groups/7", `{"name":"Renamed"}`, 200)
	assertIdentityCount(t, s, 1, "mailbox_id=11 AND group_id=7 AND group_name='Renamed' AND updated_at='2000-01-01'")
	identityCRUD(t, s, "DELETE", "mailbox-groups/7", "", 409)
	identityCRUD(t, s, "PUT", "mailboxes/11", `{"group_id":8}`, 200)
	assertIdentityCount(t, s, 2, "group_id=8 AND group_name='B'")
	identityCRUD(t, s, "DELETE", "mailbox-groups/7", "", 200)
	identityCRUD(t, s, "PUT", "mailboxes/11", `{"group_id":7}`, 400)
	identityCRUD(t, s, "POST", "mailboxes", `{"email":"new@example.org","client_id":"c","refresh_token":"r","group_id":7}`, 400)
	identityCRUD(t, s, "POST", "mailboxes/import", `{"group_id":7,"lines":"new@example.org----p----c----r"}`, 400)
	assertIdentityCount(t, s, 0, "group_id=7")
}

func TestSunnyIdentityMailboxCreateAndReimportDoNotOverwriteAccount(t *testing.T) {
	s := newIdentityCRUDServer(t)
	if err := s.db.Exec(`INSERT INTO sunny_mailbox_groups(id,name) VALUES (7,'A'),(8,'B');
        INSERT INTO sunny_identities(account_id,session_id,email,account_type,account_status,access_token,rebind_email,rebind_mailbox_api) VALUES
        (21,31,'Existing@example.org','plus','registered','keep','other@example.org','own api'),
        (22,32,'Other@example.org','pro','registered','other','','')`).Error; err != nil {
		t.Fatal(err)
	}
	body := `{"email":"existing@example.org","client_id":"c","refresh_token":"r","group_id":7,"enabled":false}`
	result := identityCRUD(t, s, "POST", "mailboxes", body, 200)
	id := intValue(result["id"], 0)
	if id == 0 || result["enabled"] != false || result["email"] != "Existing@example.org" {
		t.Fatalf("create: %v", result)
	}
	identityCRUD(t, s, "POST", "mailboxes", body, 409)
	assertIdentityCount(t, s, 1, "mailbox_id=? AND account_id=21 AND session_id=31 AND group_id=7 AND group_name='A' AND account_type='plus' AND status='已注册' AND access_token='keep' AND NOT enabled", id)
	if err := s.db.Exec(`UPDATE sunny_identities SET chat_gpt_password='keep password',totp_secret='keep second',trial_eligibility='eligible' WHERE mailbox_id=?`, id).Error; err != nil {
		t.Fatal(err)
	}
	res := identityCRUD(t, s, "POST", "mailboxes/import", `{"group_id":8,"lines":"EXISTING@example.org----p----c----r\nexisting@example.org----p2----c2----r2\nother@example.org----p3----c3----r3"}`, 200)
	if intValue(res["imported"], 0) != 2 || intValue(res["failed"], -1) != 0 {
		t.Errorf("import %v", res)
	}
	assertIdentityCount(t, s, 1, `mailbox_id=? AND account_id=21 AND session_id=31 AND group_id=8 AND group_name='B' AND account_type='plus' AND NOT enabled
        AND password='p2' AND chat_gpt_password='keep password' AND totp_secret='keep second' AND trial_eligibility='eligible' AND access_token='keep'
        AND rebind_email='other@example.org' AND rebind_mailbox_api='own api' AND raw_mailbox_line='other@example.org----own api'`, id)
	assertIdentityCount(t, s, 1, `mailbox_id IS NOT NULL AND account_id=22 AND session_id=32 AND email='Other@example.org' AND group_id=8 AND group_name='B'
        AND password='p3' AND access_token='other' AND account_type='pro' AND raw_mailbox_line='Other@example.org----p3----c3----r3'`)
	assertIdentityCount(t, s, 2, "true")
	added := identityCRUD(t, s, "POST", "mailboxes", `{"email":"new@example.org","client_id":"c","refresh_token":"r","enabled":false}`, 200)
	if added["enabled"] != false {
		t.Error("explicit disabled flag lost on insert")
	}
}

func TestSunnyIdentitySharedFormFields(t *testing.T) {
	s := newIdentityCRUDServer(t)
	if err := s.db.Exec(`INSERT INTO sunny_identities(mailbox_id,account_id,session_id,email,account_type,status,enabled,session_json,updated_at) VALUES
        (1,11,21,'alpha@example.org','plus','REGISTERED',true,'{"account":{"planType":"plus"}}','2000-01-01'),
        (2,12,22,'beta@example.org','free','unused',true,'{}','2000-01-02'),
        (3,13,23,'gamma@example.org','free','PLUS试用中',true,'{}','2000-01-03')`).Error; err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"mailboxes/1", "sessions/21"} {
		for _, body := range []string{`{"status":"invalid"}`, `{"plan_type":"invalid"}`, `{"trial_eligibility":"invalid"}`} {
			identityCRUD(t, s, "PUT", target, body, 400)
		}
	}
	identityCRUD(t, s, "PUT", "mailboxes/1", `{"enabled":"bad"}`, 400)
	identityCRUD(t, s, "PUT", "mailboxes/1", `{"enabled":false} garbage`, 400)
	assertIdentityCount(t, s, 1, "mailbox_id=1 AND enabled AND account_type='plus' AND status='REGISTERED' AND updated_at='2000-01-01'")
	for _, endpoint := range []string{"mailboxes", "sessions"} {
		for _, status := range []string{"已注册", "未注册", "已接码"} {
			got := identityRequest(t, s, "GET", endpoint+"?status="+status+"&summary=true", "")
			if intValue(got["total"], 0) != 1 || got["items"].([]any)[0].(map[string]any)["status"] != status {
				t.Errorf("%s status %s: %v", endpoint, status, got)
			}
		}
	}
	for _, endpoint := range []string{"mailboxes/1", "sessions/21", "mailboxes/batch-update"} {
		identityRequest(t, s, "PUT", "mailboxes/1", `{"plan_type":"team"}`)
		if endpoint == "mailboxes/batch-update" {
			identityCRUD(t, s, "POST", endpoint, `{"mailbox_ids":[1],"changes":{"plan_type":"free"}}`, 200)
		} else {
			identityRequest(t, s, "PUT", endpoint, `{"plan_type":"free"}`)
		}
		for _, detail := range []string{"mailboxes/1", "sessions/21"} {
			if got := identityRequest(t, s, "GET", detail, "")["plan_type"]; got != "free" {
				t.Errorf("%s -> %s: explicit free became %v", endpoint, detail, got)
			}
		}
		for _, list := range []string{"mailboxes", "sessions"} {
			if got := identityRequest(t, s, "GET", list+"?q=alpha&plan_type=free&selection=all", "")["total"]; intValue(got, 0) != 1 {
				t.Errorf("%s -> %s: free selection count = %v", endpoint, list, got)
			}
		}
	}
	assertIdentityCount(t, s, 1, `mailbox_id=1 AND session_json='{"account":{"planType":"plus"}}'`)
}

func TestSunnyIdentityImportReportsFailedLinesWithoutExposingContents(t *testing.T) {
	s := newIdentityCRUDServer(t)
	result := identityCRUD(t, s, "POST", "mailboxes/import", `{"lines":"good@example.org----p----c----r\nbad-secret-value"}`, 200)
	if result["ok"] != false || intValue(result["failed"], 0) != 1 || intValue(result["imported"], 0) != 1 || !strings.Contains(dumpJSON(result), "第 2 行") || strings.Contains(dumpJSON(result), "bad-secret-value") {
		t.Errorf("partial import: %v", result)
	}
	assertIdentityCount(t, s, 1, "email='good@example.org'")
	for _, provider := range []string{"apple", "remail", "domain"} {
		body := fmt.Sprintf(`{"mailbox_type":"%s","email":"%s@example.org","access_key":"  free text  ","rebind_mailbox_api":"  independent  "}`, provider, provider)
		row := identityCRUD(t, s, "POST", "mailboxes", body, 200)
		if row["access_key"] != "  free text  " || row["rebind_mailbox_api"] != "  independent  " {
			t.Errorf("%s custom values: %v", provider, row)
		}
		identityRequest(t, s, "PUT", fmt.Sprint("mailboxes/", row["id"]), `{"access_key":"","rebind_mailbox_api":""}`)
		assertIdentityCount(t, s, 1, "email=? AND access_key='' AND rebind_mailbox_api='' AND raw=''", provider+"@example.org")
	}
}

func TestSunnyIdentitySessionOnlyFormSurvivesMailboxAttachment(t *testing.T) {
	s := newIdentityCRUDServer(t)
	if err := s.db.Exec(`INSERT INTO sunny_identities(session_id,email,session_created_at) VALUES (41,'legacy@example.org',now())`).Error; err != nil {
		t.Fatal(err)
	}
	identityRequest(t, s, "PUT", "sessions/41", `{"rebind_email":"replacement@example.org","rebind_mailbox_api":"  custom text  ","status":"已注册","plan_type":"team","trial_eligibility":"eligible"}`)
	check := func() {
		t.Helper()
		row := identityRequest(t, s, "GET", "sessions/41", "")
		if row["rebind_email"] != "replacement@example.org" || row["rebind_mailbox_api"] != "  custom text  " || row["plan_type"] != "team" || row["status"] != "已注册" || row["trial_eligibility"] != "eligible" {
			t.Errorf("session metadata missing: %v", row)
		}
	}
	check()
	identityRequest(t, s, "POST", "mailboxes", `{"email":"LEGACY@example.org","mailbox_type":"domain","access_key":"opaque"}`)
	check()
	assertIdentityCount(t, s, 1, "session_id=41 AND mailbox_id IS NOT NULL AND account_id IS NULL AND email='legacy@example.org' AND account_type='team'")
	assertIdentityCount(t, s, 1, "true")
}

func TestSunnyIdentityConcurrentFormEdits(t *testing.T) {
	s := newIdentityCRUDServer(t)
	if err := s.db.Exec(`INSERT INTO sunny_identities(mailbox_id,account_id,session_id,email,raw) VALUES (2,4,6,'owner@example.org','original')`).Error; err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	responses := make(chan *httptest.ResponseRecorder, 2)
	for route, body := range map[string]string{"mailboxes/2": `{"rebind_email":"new@example.org"}`, "sessions/6": `{"rebind_mailbox_api":"manual entry"}`} {
		go func() {
			req := httptest.NewRequest("PUT", "/api/sunny/"+route, strings.NewReader(body))
			res := httptest.NewRecorder()
			<-start
			s.handleSunny(res, req, route)
			responses <- res
		}()
	}
	close(start)
	for range 2 {
		if res := <-responses; res.Code != 200 {
			t.Errorf("concurrent edit: %d %s", res.Code, res.Body.String())
		}
	}
	assertIdentityCount(t, s, 1, `mailbox_id=2 AND session_id=6 AND account_id=4 AND raw='original' AND rebind_email='new@example.org'
        AND rebind_mailbox_api='manual entry' AND raw_mailbox_line='new@example.org----manual entry'`)
}

func TestSunnyIdentityLargeBatchRollback(t *testing.T) {
	s := newIdentityCRUDServer(t)
	if err := s.db.Exec(`INSERT INTO sunny_identities(mailbox_id,email,enabled) SELECT n, 'batch_'||n||'@example.org', true FROM generate_series(1,1001) n`).Error; err != nil {
		t.Fatal(err)
	}
	ids := make([]int, 1002)
	for i := range ids {
		ids[i] = i + 1
	}
	patch := map[string]any{"mailbox_ids": ids, "changes": map[string]any{"enabled": false}}
	identityCRUD(t, s, "POST", "mailboxes/batch-update", dumpJSON(patch), 409)
	assertIdentityCount(t, s, 1001, "enabled")
	identityCRUD(t, s, "POST", "mailboxes/batch-delete", dumpJSON(map[string]any{"mailbox_ids": ids}), 409)
	assertIdentityCount(t, s, 1001, "true")
	patch["mailbox_ids"] = ids[:1001]
	identityCRUD(t, s, "POST", "mailboxes/batch-update", dumpJSON(patch), 200)
	assertIdentityCount(t, s, 1001, "NOT enabled")
}

func TestSunnyIdentityStableSessionPaginationAndSelection(t *testing.T) {
	s := newIdentityCRUDServer(t)
	if err := s.db.Exec(`INSERT INTO sunny_identities(mailbox_id,session_id,email,status,account_type,last_health_checked_at,session_updated_at)
		VALUES (1,11,'first@example.org','已注册','free','2024-01-01','2024-02-02'),
		       (2,12,'second@example.org','已注册','free',NULL,'2024-02-02'),
		       (3,13,'third@example.org','已注册','free','2024-01-01','2024-02-02'),
		       (4,14,'fourth@example.org','已注册','free','2024-03-01','2024-02-02')`).Error; err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		sort string
		want []int
	}{
		{"last_health_checked_at&sort_order=desc", []int{14, 13, 11, 12}},
		{"last_health_checked_at&sort_order=asc", []int{12, 13, 11, 14}},
		{"updated_at&sort_order=asc", []int{14, 13, 12, 11}},
		{"updated_at&sort_order=desc", []int{14, 13, 12, 11}},
	} {
		for _, filter := range []string{"", "&status=已注册&plan_type=free"} {
			path := "sessions?sort_by=" + test.sort + filter + "&page_size=2"
			ids := identityRequest(t, s, "GET", path+"&selection=all", "")["ids"]
			if dumpJSON(ids) != dumpJSON(test.want) {
				t.Errorf("%s selected %v, want %v", path, ids, test.want)
			}
			var actual []int
			for i, page := range []string{"1", "999"} {
				list := identityRequest(t, s, "GET", path+"&page="+page, "")
				if intValue(list["page"], 0) != i+1 {
					t.Errorf("%s page %s: got %v", path, page, list["page"])
				}
				for _, item := range list["items"].([]any) {
					actual = append(actual, intValue(item.(map[string]any)["id"], 0))
				}
			}
			if dumpJSON(actual) != dumpJSON(test.want) {
				t.Errorf("%s pages %v, want %v", path, actual, test.want)
			}
		}
	}
}

func TestSunnyIdentityWorkbenchReadsCurrentProfile(t *testing.T) {
	s := newIdentityCRUDServer(t)
	if err := s.db.Exec(`INSERT INTO sunny_mailbox_groups(id,name) VALUES (7,'Current');
		INSERT INTO sunny_identities(mailbox_id,account_id,session_id,email,group_id,group_name,status,account_status,account_type,session_json)
		VALUES(1,11,21,'owner@example.org',7,'Stale','已注册','pending','plus','{"account":{"planType":"plus"}}')`).Error; err != nil {
		t.Fatal(err)
	}
	identityRequest(t, s, "PUT", "mailboxes/1", `{"plan_type":"free","status":"已接码"}`)
	row := identityRequest(t, s, "GET", "workbench/accounts", "")["items"].([]any)[0].(map[string]any)
	if row["plan_type"] != "free" || row["status"] != "已接码" || row["group_name"] != "Current" || intValue(row["id"], 0) != 11 || intValue(row["mailbox_id"], 0) != 1 {
		t.Errorf("inconsistent workbench profile: %v", row)
	}
}

func TestSunnyIdentityInvalidSelectionCannotExportAll(t *testing.T) {
	s := newIdentityCRUDServer(t)
	for _, body := range []string{"", `null`, `{}`, `{"session_ids":[]}`, `{"account_ids":[0]}`, `{"emails":[]}`, `{"session_ids":[1,0]}`, `{"session_ids":[1]} {}`} {
		identityCRUD(t, s, "POST", "sessions/export", body, 400)
	}
}

func TestSunnyIdentitySelectionRevalidatesOnlyMatchingPublicIDs(t *testing.T) {
	s := newIdentityCRUDServer(t)
	if err := s.db.Exec(`INSERT INTO sunny_identities(mailbox_id,account_id,session_id,email,rebind_email,status,account_type,trial_eligibility)
		VALUES (1,2,3,'a@example.org','b@example.org','已注册','free','eligible'),
		       (2,3,1,'b@example.org','','已注册','free','eligible'),
		       (3,1,2,'c@example.org','b@example.org','已注册','free','ineligible')`).Error; err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ path, ids string }{
		{"mailboxes?selection=all&selection_ids=1,3,999&trial_eligibility=eligible", "[1]"},
		{"sessions?selection=all&selection_ids=1,2,999&rebind_email=present", "[2]"},
		{"sessions?selection=all&selection_ids=2,3,999&trial_eligibility=eligible", "[3]"},
		{"mailboxes?selection=all&selection_ids=3,3,999&q=b%40example", "[3]"},
		{"sessions?selection=all&selection_ids=1,0", "[]"},
		{"mailboxes?selection=all&selection_ids=", "[]"},
		{"mailboxes?selection=all&selection_ids=" + strings.Repeat("1,", 200) + "2", "[]"},
	} {
		if got := dumpJSON(identityRequest(t, s, "GET", test.path, "")["ids"]); got != test.ids {
			t.Errorf("%s: got %s, want %s", test.path, got, test.ids)
		}
	}
}

func TestSunnyIdentityAttachingMailboxKeepsSessionDisplay(t *testing.T) {
	s := newIdentityCRUDServer(t)
	if err := s.db.Exec(`INSERT INTO sunny_identities(session_id,email,account_type,session_json) VALUES(11,'prior@example.org','unknown','{"account":{"planType":"team"}}')`).Error; err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"sessions/11", "sessions/11", "mailboxes/1"} {
		row := identityRequest(t, s, "GET", path, "")
		if row["status"] != "已注册" || row["plan_type"] != "team" {
			t.Fatalf("%s: status=%v, plan=%v", path, row["status"], row["plan_type"])
		}
		if path == "sessions/11" && intValue(row["mailbox_id"], 0) == 0 {
			identityRequest(t, s, "POST", "mailboxes/import", `{"lines":"prior@example.org----p----c----r"}`)
		}
	}
}
