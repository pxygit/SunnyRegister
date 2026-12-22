package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSunnyPhoneBindValidation(t *testing.T) {
	for _, test := range []struct {
		name, body, status string
		reverse, proxy     bool
		want               int
	}{
		{name: "empty selection", body: `{"mailbox_ids":[]}`, want: 400},
		{name: "missing account", body: `{"mailbox_ids":[999]}`, want: 400},
		{name: "unregistered account", body: `{"mailbox_ids":[1]}`, status: "未注册", want: 400},
		{name: "disabled account", body: `{"mailbox_ids":[1]}`, status: "disabled", want: 400},
		{name: "invalid mode", body: `{"mailbox_ids":[1],"execution_mode":"other"}`, want: 400},
		{name: "disabled reverse", body: `{"mailbox_ids":[1],"import_reverse_proxy":true}`, want: 400},
		{name: "unavailable proxy", body: `{"mailbox_ids":[1],"use_proxy_pool":true}`, proxy: true, want: 400},
		{name: "protocol", body: `{"mailbox_ids":[1,1],"execution_mode":"protocol","concurrency":5,"setup_login_secret":true,"identity":"domain","registration_stage":"register_only","use_proxy_pool":false}`, proxy: true, want: 200},
		{name: "headless", body: `{"mailbox_ids":[1],"execution_mode":"background"}`, want: 200},
		{name: "visible and import", body: `{"mailbox_ids":[1],"execution_mode":"visible","import_reverse_proxy":true}`, reverse: true, want: 200},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := newSunnySessionTestServer(t)
			if test.status != "" {
				s.db.Model(&SunnyMailbox{}).Where("id = ?", 1).Update("status", test.status)
			}
			s.sunnySaveConfig(sunnyCfgProxy, mergeConfig(defaultProxyConfig(), map[string]any{"proxy_enabled": test.proxy}))
			s.sunnySaveConfig(sunnyCfgSub2API, mergeConfig(defaultSub2APIConfig(), map[string]any{"enabled": test.reverse, "base_url": "https://reverse.example", "admin_token": "test-admin", "group_ids": []int{1}}))
			req := httptest.NewRequest(http.MethodPost, "/api/sunny/tasks/phone-bind", strings.NewReader(test.body))
			rec := httptest.NewRecorder()
			s.sunnyTasks(rec, req, []string{"phone-bind"})
			if rec.Code != test.want {
				t.Fatalf("status %d, want %d: %s", rec.Code, test.want, rec.Body.String())
			}
			if test.want != 200 {
				return
			}
			var task Task
			if err := s.db.First(&task).Error; err != nil {
				t.Fatal(err)
			}
			payload := jsonMap(task.PayloadJSON)
			stage := "codex_phone_bind"
			if test.reverse {
				stage = "import_reverse_proxy"
			}
			if task.Type != "sunny_phone_bind" || sunnyRegistrationStage(payload) != stage || len(uintSlice(payload["mailbox_ids"])) != 1 || boolValue(payload["setup_login_secret"], false) || text(payload["identity"]) != "system" || boolValue(payload["proxy_enabled"], false) || intValue(payload["concurrency"], 0) != 1 {
				b, _ := json.Marshal(payload)
				t.Fatalf("unexpected phone bind task %s %s", task.Type, b)
			}
		})
	}
}

func TestSunnyPhoneBindAlwaysDispatchesToWorker(t *testing.T) {
	t.Setenv("PYTHON_TASK_TYPES", "register")
	if !pythonWorkerTypes()["sunny_phone_bind"] {
		t.Fatal("phone bind missing from worker dispatch")
	}
}
