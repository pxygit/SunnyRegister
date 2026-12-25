package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSunnyLivenessRetriesOnceThroughDifferentCommerceProxy(t *testing.T) {
	s := newSunnySessionTestServer(t)
	proxies := []SunnyProxy{
		{Address: "http://proxy-primary:8080", PurposeTags: sunnyProxyPurposeCommerce, Status: "enabled", Enabled: true, LastCheckOK: true},
		{Address: "http://proxy-backup:8080", PurposeTags: sunnyProxyPurposeCommerce, Status: "enabled", Enabled: true, LastCheckOK: true},
	}
	if err := s.db.Create(&proxies).Error; err != nil {
		t.Fatalf("create commerce proxies: %v", err)
	}

	calls := []string{}
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatalf("decode worker payload: %v", err)
		}
		proxy := text(payload["proxy_url"])
		calls = append(calls, proxy)
		if len(calls) == 1 {
			writeJSON(w, http.StatusOK, map[string]any{"status": "probe_failed", "error": "proxy timeout"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "valid", "traffic": map[string]any{"total_bytes": 1}})
	}))
	defer worker.Close()
	t.Setenv("PYTHON_WORKER_URL", worker.URL)

	status, err := s.sunnyProbeAccountLivenessForAccountContext(
		context.Background(), "access-token", "account-id", "session@example.com", "http://proxy-primary:8080",
	)
	if status != "valid" || err != nil {
		t.Fatalf("status=%q err=%v", status, err)
	}
	if len(calls) != 2 || calls[0] == calls[1] {
		t.Fatalf("expected one proxy switch, calls=%#v", calls)
	}
}

func TestSunnyLivenessDoesNotSwitchProxyAfterAuthFailure(t *testing.T) {
	s := newSunnySessionTestServer(t)
	if err := s.db.Create(&[]SunnyProxy{
		{Address: "http://proxy-primary:8080", PurposeTags: sunnyProxyPurposeCommerce, Status: "enabled", Enabled: true, LastCheckOK: true},
		{Address: "http://proxy-backup:8080", PurposeTags: sunnyProxyPurposeCommerce, Status: "enabled", Enabled: true, LastCheckOK: true},
	}).Error; err != nil {
		t.Fatalf("create commerce proxies: %v", err)
	}

	calls := 0
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		writeJSON(w, http.StatusOK, map[string]any{"status": "invalid", "error": "AT expired", "http_status": 401})
	}))
	defer worker.Close()
	t.Setenv("PYTHON_WORKER_URL", worker.URL)

	status, err := s.sunnyProbeAccountLivenessForAccountContext(
		context.Background(), "access-token", "account-id", "session@example.com", "http://proxy-primary:8080",
	)
	if status != "invalid" || err == nil {
		t.Fatalf("status=%q err=%v", status, err)
	}
	if calls != 1 {
		t.Fatalf("auth failure switched proxy %d times", calls-1)
	}
}
