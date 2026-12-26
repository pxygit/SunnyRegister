package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
)

const testPayCoreTask = "TASK-20261226-123456ABCDEF"

func newPayCoreServer(t *testing.T, upstream http.HandlerFunc) *Server {
	t.Helper()
	t.Setenv("PAYCORE_CONFIG_FILE", filepath.Join(t.TempDir(), "paycore.json"))
	t.Setenv("PAYCORE_API_KEY_FILE", "")
	t.Setenv("PAYCORE_API_KEY", "")
	t.Setenv("PAYCORE_BASE_URL", "")
	s := newSunnySessionTestServer(t)
	pool, err := s.db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	if err := s.db.AutoMigrate(&PayCoreOrder{}, &AuditLog{}); err != nil {
		t.Fatal(err)
	}
	if upstream != nil {
		host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-API-Key") != "test-secret" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
				t.Error("unexpected authorization headers")
			}
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/v1/accounts" && r.URL.Query().Get("status") == "" {
				io.WriteString(w, `{"ok":true,"accounts":[{"id":15,"email":"session@example.com","plan_type":"free"}]}`)
				return
			}
			upstream(w, r)
		}))
		t.Cleanup(host.Close)
		t.Setenv("PAYCORE_BASE_URL", host.URL+"/v1")
		t.Setenv("PAYCORE_API_KEY", "test-secret")
	}
	return s
}

func pcRequest(s *Server, path string, input any) *httptest.ResponseRecorder {
	method, body := "GET", ""
	if input != nil {
		method, body = "POST", dumpJSON(input)
	}
	req := httptest.NewRequest(method, "/api/payments/paycore/"+path, strings.NewReader(body))
	req.Header.Set("Cookie", "local-session=private")
	req.Header.Set("Authorization", "Bearer local-secret")
	rr := httptest.NewRecorder()
	s.routeAPI(rr, req)
	return rr
}

func pcExpect(t *testing.T, s *Server, path string, input any, status int) map[string]any {
	t.Helper()
	rr := pcRequest(s, path, input)
	if rr.Code != status {
		t.Fatalf("%s: HTTP %d, want %d: %s", path, rr.Code, status, rr.Body.String())
	}
	for _, secret := range []string{"test-secret", "test-key-123", "upstream-secret", "session-access-token", "never-return-this"} {
		if strings.Contains(rr.Body.String(), secret) {
			t.Fatalf("%s leaked a secret", path)
		}
	}
	return jsonMap(rr.Body.String())
}

func TestPayCoreSettingsAndAudit(t *testing.T) {
	s := newPayCoreServer(t, nil)
	got := pcExpect(t, s, "settings", nil, 200)
	if got["configured"] != false || got["base_url"] != defaultPayCoreURL || got["auto_start"] != true {
		t.Fatalf("unexpected defaults: %v", got)
	}
	cfg := map[string]any{"api_key": "test-key-123", "base_url": defaultPayCoreURL, "default_plan": "pro5", "default_country": "jp", "auto_start": false}
	req := httptest.NewRequest("POST", "/api/payments/paycore/settings", strings.NewReader(dumpJSON(cfg)))
	rr := httptest.NewRecorder()
	s.auditMiddleware(http.HandlerFunc(s.routeAPI)).ServeHTTP(rr, req)
	var audit AuditLog
	if rr.Code != 200 || s.db.Last(&audit).Error != nil || audit.Category != "payment" || strings.Contains(dumpJSON(audit), "test-key-123") || strings.Contains(rr.Body.String(), "test-key-123") {
		t.Fatalf("settings audit not safe, HTTP %d", rr.Code)
	}
	cfg["api_key"] = ""
	pcExpect(t, s, "settings", cfg, 200)
	got = pcExpect(t, s, "settings", nil, 200)
	if got["configured"] != true || got["auto_start"] != false || got["default_country"] != "jp" {
		t.Fatalf("settings not preserved: %v", got)
	}
	for _, base := range []string{"https://example.org/v1", "http://user:secret@localhost/v1", "http://localhost/v1?redirect=test", "http://127.0.0.1:8000/v1"} {
		cfg["base_url"] = base
		pcExpect(t, s, "settings", cfg, 400)
	}
	cfg["base_url"] = defaultPayCoreURL
	cfg["clear_key"] = true
	if pcExpect(t, s, "settings", cfg, 200)["configured"] != false {
		t.Fatal("key not cleared")
	}
	pcExpect(t, s, "ping", nil, 400)
	t.Setenv("PAYCORE_API_KEY", "test-secret")
	pcExpect(t, s, "settings", cfg, 400)
	pcExpect(t, s, "local-accounts", nil, 403)
}

func TestPayCoreCatalogAndRedaction(t *testing.T) {
	s := newPayCoreServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/ping":
			io.WriteString(w, `{"ok":true,"service":"paycore-openapi","version":"1.0"}`)
		case "/v1/plans":
			io.WriteString(w, `{"ok":true,"domains":[{"domain":"subscribe"},{"domain":"register"},{"domain":"upgrade_pro20"}]}`)
		case "/v1/accounts":
			if r.URL.Query().Get("status") != "free" {
				t.Error("missing account filter")
			}
			io.WriteString(w, `{"ok":true,"accounts":[{"id":18,"email":"user@example.com","plan_type":"free","note":"upstream-secret"}]}`)
		case "/v1/proxies":
			io.WriteString(w, `{"ok":true,"proxies":[{"id":9,"country":"JP","status":"healthy","latency_ms":13,"password":"upstream-secret"}]}`)
		case "/v1/balance":
			io.WriteString(w, `{"ok":false,"raw_code":"CARD_PLATFORM_NOT_CONFIGURED","error":"upstream-secret"}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	})
	pcExpect(t, s, "ping", nil, 200)
	pcExpect(t, s, "accounts?status=free", nil, 200)
	pcExpect(t, s, "proxies?country=jp", nil, 200)
	pcExpect(t, s, "local-accounts?search=session", nil, 200)
	if domains := pcExpect(t, s, "plans", nil, 200)["domains"].([]any); len(domains) != 2 {
		t.Errorf("domains = %v", domains)
	}
	if pcExpect(t, s, "balance", nil, 200)["code"] != "CARD_PLATFORM_NOT_CONFIGURED" {
		t.Error("card platform error not reported")
	}
	pcExpect(t, s, "orders/../ping", nil, 404)
	pcExpect(t, s, "accounts", map[string]any{}, 405)
}

func TestPayCoreValidationAndPriceMapping(t *testing.T) {
	for _, p := range []payCoreProduct{
		{Domain: "upgrade_pro5", Country: "jp", Plan: "plus"}, {Domain: "subscribe", Plan: "go", Country: "ph", Standard: 1},
		{Domain: "business", Country: "jp", Standard: 2, Quantity: 250},
		{Domain: "subscribe", Country: "eg", Plan: "plus"}, {Domain: "upgrade_promax", Country: "jp"},
		{Domain: "register", Country: "ph"}, {Domain: "subscribe", Plan: "invalid", Country: "jp"},
		{Domain: "business", Country: "ca", Standard: 2}, {Domain: "business", Country: "jp", Standard: 1},
		{Domain: "business", Country: "jp", Standard: 200, Premium: 1}, {Domain: "business", Country: "jp", Premium: 2},
		{Domain: "codex_credit", Country: "ph", Quantity: 251}, {Domain: "codex_credit", Country: "ph", Quantity: 250250},
	} {
		if _, _, err := p.params(); err == nil {
			t.Errorf("accepted invalid product %+v", p)
		}
	}
	p := payCoreProduct{Domain: "codex_credit", Country: "ph", Quantity: 500}
	query, params, err := p.params()
	if err != nil || query.Get("quantity") != "500" || params["credit_quantity"] != 500 {
		t.Errorf("codex quantity: %v %v", query, params)
	}
	s := newPayCoreServer(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"ok":true,"domain":"upgrade_pro20","country":"gb","currency":"GBP","pending":true,"amount_minor":0}`)
	})
	got := pcExpect(t, s, "price", payCoreProduct{Domain: "upgrade_pro20", Country: "gb"}, 200)
	if mapFromAny(got["price"])["pending"] != true || !payCoreRequestID.MatchString(text(got["request_id"])) {
		t.Fatalf("pending quote: %+v", got)
	}
}

func pcBusinessOrder() payCoreSubmit {
	return payCoreSubmit{Product: payCoreProduct{Domain: "business", Country: "jp", Standard: 4, Premium: 1}, Price: payCorePrice{AmountMinor: 34650, Currency: "JPY"}, BaseURL: payCorePinnedURL(), RequestID: randomID("pc"), AccountID: 15, Email: "session@example.com", CardID: 27, ProxyID: 8, Confirmed: true, AutoStart: true}
}

func pcReplyPrice(w http.ResponseWriter) {
	io.WriteString(w, `{"ok":true,"domain":"business","country":"jp","currency":"JPY","amount_minor":34650,"pending":false}`)
}
func pcReplyOrder(w http.ResponseWriter, status string) {
	writeJSON(w, 200, map[string]any{"ok": true, "task_id": testPayCoreTask, "status": status, "domain": "business", "summary": "upstream-secret", "card_masked": "************4321", "proxy_exit_ip": "192.0.2.1"})
}

func TestPayCorePaymentLifecycle(t *testing.T) {
	var posts atomic.Int32
	var cancelled atomic.Bool
	s := newPayCoreServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/price":
			query := r.URL.Query()
			if query.Get("standard") != "4" || query.Get("premium") != "1" || query.Get("country") != "jp" {
				t.Errorf("bad quote: %s", r.URL)
			}
			pcReplyPrice(w)
		case "/v1/orders":
			posts.Add(1)
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			params := mapFromAny(body["params"])
			if body["domain"] != "business" || body["auto_start"] != true || params["business_standard_seats"] != float64(4) || params["business_premium_seats"] != float64(1) || params["billing_country"] != "jp" || params["card_id"] != float64(27) || params["account_id"] != float64(15) || params["proxy_id"] != float64(8) {
				t.Errorf("wrong order parameters: %v", body)
			}
			pcReplyOrder(w, "queued")
		case "/v1/orders/" + testPayCoreTask + "/cancel":
			cancelled.Store(true)
			pcReplyOrder(w, "cancelled")
		case "/v1/orders/" + testPayCoreTask:
			if cancelled.Load() {
				pcReplyOrder(w, "completed")
			} else {
				pcReplyOrder(w, "running")
			}
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
	})
	input := pcBusinessOrder()
	input.Email = "incorrect@example.com"
	pcExpect(t, s, "orders", input, 400)
	input.Email = "session@example.com"
	input.Price.AmountMinor++
	pcExpect(t, s, "orders", input, 409)
	input.Price.AmountMinor--
	created := pcExpect(t, s, "orders", input, 201)
	if created["task_id"] != testPayCoreTask || created["status"] != "queued" {
		t.Fatalf("unexpected order: %v", created)
	}
	pcExpect(t, s, "orders", input, 200)
	pcExpect(t, s, "orders", pcBusinessOrder(), 409)
	changed := input
	changed.Product.Standard++
	pcExpect(t, s, "orders", changed, 409)
	local := pcBusinessOrder()
	local.AccountID, local.SessionID = 0, 1
	pcExpect(t, s, "orders", local, 409)
	if posts.Load() != 1 {
		t.Fatalf("submitted %d times", posts.Load())
	}
	synced := pcExpect(t, s, "orders/sync-active", map[string]any{}, 200)
	if synced["synced"] != float64(1) {
		t.Fatalf("unexpected sync: %v", synced)
	}
	var stale PayCoreOrder
	if err := s.db.First(&stale).Error; err != nil || stale.Status != "running" {
		t.Fatalf("running state not saved: %+v %v", stale, err)
	}
	result := pcExpect(t, s, "orders/1/cancel", map[string]any{}, 200)
	pcExpect(t, s, "orders/1/other", map[string]any{}, 404)
	if result["status"] != "completed" {
		t.Fatalf("cancel overwrote real payment status: %+v", result)
	}
	if err := s.persistPayCoreUpdate(&stale, nil); err != nil {
		t.Fatal(err)
	}
	list := pcExpect(t, s, "orders?status=completed&search=ABCDEF", nil, 200)
	if list["active"] != float64(0) || list["total"] != float64(1) {
		t.Fatalf("order history: %v", list)
	}
}

func TestPayCoreUncertainOrderAndReconciliation(t *testing.T) {
	var posts atomic.Int32
	s := newPayCoreServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/price":
			pcReplyPrice(w)
		case "/v1/orders":
			posts.Add(1)
			io.WriteString(w, `{"not_a_receipt":"upstream-secret"}`)
		case "/v1/orders/" + testPayCoreTask:
			pcReplyOrder(w, "canceled")
		default:
			t.Errorf("unexpected %s", r.URL)
		}
	})
	input := pcBusinessOrder()
	if pcExpect(t, s, "orders", input, 202)["status"] != "unknown" {
		t.Fatal("unexpected response must be reconciled")
	}
	pcExpect(t, s, "orders", input, 200)
	pcExpect(t, s, "orders", pcBusinessOrder(), 409)
	if posts.Load() != 1 {
		t.Fatal("unconfirmed order replayed")
	}
	pcExpect(t, s, "orders/1/reconcile", map[string]string{"task_id": "../../ping"}, 400)
	if pcExpect(t, s, "orders/1/reconcile", map[string]string{"task_id": testPayCoreTask}, 200)["status"] != "cancelled" {
		t.Fatal("cancelled state not normalized")
	}
	next := pcExpect(t, s, "orders", pcBusinessOrder(), 202)
	if pcExpect(t, s, "orders/"+text(next["id"])+"/reconcile", map[string]bool{"no_order": true}, 200)["status"] != "closed" {
		t.Fatal("manual resolution failed")
	}
}

func TestPayCoreSelectedAccountAndSecrets(t *testing.T) {
	s := newPayCoreServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/price" {
			pcReplyPrice(w)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(raw), "session-access-token") {
			t.Error("selected session not mapped")
		}
		for _, key := range []string{"mailbox-password", "session-refresh-token", "never-return-this", "account_id", "sessionToken"} {
			if strings.Contains(string(raw), key) {
				t.Errorf("unrelated field sent: %s", key)
			}
		}
		w.WriteHeader(400)
		io.WriteString(w, `{"detail":"缺少支付卡 upstream-secret"}`)
	})
	input := pcBusinessOrder()
	input.SessionID = 1
	input.Email = "session@example.com"
	pcExpect(t, s, "orders", input, 400)
	input.AccountID = 0
	input.Email = "different@example.com"
	pcExpect(t, s, "orders", input, 400)
	input.Email = "session@example.com"
	if pcExpect(t, s, "orders", input, 201)["status"] != "failed" {
		t.Fatal("explicit rejection not preserved")
	}
	input.RequestID = randomID("pc")
	input.SessionID = 0
	input.SessionJSON = `{"user":{"email":"session@example.com"},"accessToken":"session-access-token","sessionToken":"never-return-this","password":"never-return-this"}`
	pcExpect(t, s, "orders", input, 201)
	pcExpect(t, s, "orders", nil, 200)
	if pcExpect(t, s, "orders?status=active", nil, 200)["total"] != float64(0) {
		t.Error("failed order still active")
	}
}

func TestPayCoreRedirectAndAuthenticationErrors(t *testing.T) {
	var reached atomic.Bool
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached.Store(true) }))
	defer sink.Close()
	s := newPayCoreServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/balance" {
			w.WriteHeader(401)
			io.WriteString(w, `{"detail":"test-secret"}`)
			return
		}
		http.Redirect(w, r, sink.URL, 307)
	})
	pcExpect(t, s, "ping", nil, 502)
	pcExpect(t, s, "balance", nil, 502)
	if reached.Load() {
		t.Error("followed cross-origin redirect")
	}
}

func TestPayCoreConcurrentRetry(t *testing.T) {
	var posts atomic.Int32
	s := newPayCoreServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/price" {
			pcReplyPrice(w)
			return
		}
		posts.Add(1)
		pcReplyOrder(w, "queued")
	})
	input := pcBusinessOrder()
	replies := make(chan *httptest.ResponseRecorder, 8)
	for range 8 {
		go func() { replies <- pcRequest(s, "orders", input) }()
	}
	for range 8 {
		rr := <-replies
		if rr.Code != 200 && rr.Code != 201 {
			t.Errorf("concurrent request: %d %s", rr.Code, rr.Body.String())
		}
	}
	if posts.Load() != 1 {
		t.Fatalf("%d upstream orders", posts.Load())
	}
	cfg, _ := loadPayCoreSettings()
	cfg.BaseURL = "http://localhost:8787/v1"
	if n, _, err := s.syncPayCoreActive(context.Background(), cfg); err != nil || n != 0 {
		t.Fatalf("wrong endpoint sync: %d %v", n, err)
	}
}

func TestPaymentsRouteReload(t *testing.T) {
	s := &Server{staticFS: http.FS(fstest.MapFS{
		"index.html":    {Data: []byte("spa-entry")},
		"assets/app.js": {Data: []byte("asset")},
	})}
	for path, want := range map[string]string{"/payments": "spa-entry", "/payments/": "spa-entry", "/assets/app.js": "asset"} {
		r := httptest.NewRequest("GET", path+"?view=orders", nil)
		w := httptest.NewRecorder()
		s.serveStatic(w, r)
		if w.Code != http.StatusOK || w.Header().Get("Location") != "" || w.Body.String() != want || r.URL.Path != path {
			t.Errorf("reload %s returned %d %q with path %s", path, w.Code, w.Body.String(), r.URL.Path)
		}
	}
}

func TestPayCorePostgresOrders(t *testing.T) {
	db := newSunnyIdentityTestDB(t)
	if err := migrateSunnyDatabase(db); err != nil {
		t.Fatal(err)
	}
	s := newPayCoreServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/price":
			pcReplyPrice(w)
		case "/v1/orders":
			pcReplyOrder(w, "queued")
		case "/v1/orders/" + testPayCoreTask:
			pcReplyOrder(w, "completed")
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
	})
	s.db = db
	input := pcBusinessOrder()
	order := pcExpect(t, s, "orders", input, 201)
	pcExpect(t, s, "orders", input, 200)
	pcExpect(t, s, "orders", pcBusinessOrder(), 409)
	if err := migrateSunnyDatabase(db); err != nil {
		t.Fatal(err)
	}
	synced := pcExpect(t, s, "orders/"+text(order["id"])+"/sync", map[string]any{}, 200)
	if synced["status"] != "completed" || mapFromAny(synced["product"])["premium"] != float64(1) || mapFromAny(synced["price"])["currency"] != "JPY" {
		t.Fatalf("invalid persisted order: %+v", synced)
	}
	if list := pcExpect(t, s, "orders", nil, 200); list["total"] != float64(1) || list["active"] != float64(0) {
		t.Fatalf("unexpected order history: %+v", list)
	}
}

func TestPayCoreAuthorizationAndRequestGuards(t *testing.T) {
	s := newPayCoreServer(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected PayCore request: %s", r.URL.Path)
	})
	t.Setenv("SUNNY_PUBLIC_ORIGIN", "")
	for _, tc := range []struct {
		method, path, origin string
		status               int
	}{
		{"GET", "settings", "", 401},
		{"GET", "local-accounts", "", 401},
		{"GET", "orders", "", 401},
		{"POST", "orders", "", 401},
		{"POST", "settings", "https://unknown.example", 403},
	} {
		r := httptest.NewRequest(tc.method, "/api/payments/paycore/"+tc.path, nil)
		r.Header.Set("Origin", tc.origin)
		w := httptest.NewRecorder()
		s.serveHTTP(w, r)
		if w.Code != tc.status || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s %s returned %d", tc.method, tc.path, w.Code)
		}
	}
	input := pcBusinessOrder()
	input.Confirmed = false
	pcExpect(t, s, "orders", input, 400)
	input.Confirmed = true
	input.BaseURL = defaultPayCoreURL
	pcExpect(t, s, "orders", input, 400)
	pcExpect(t, s, "orders", map[string]any{"card_number": "unexpected"}, 400)
	pcExpect(t, s, "price", map[string]any{"plan": strings.Repeat("x", 129<<10)}, 400)
	if pcExpect(t, s, "orders", nil, 200)["total"] != float64(0) {
		t.Fatal("invalid request reserved an order")
	}
}

func TestPayCoreFileKeyAndPinnedURL(t *testing.T) {
	s := newPayCoreServer(t, nil)
	file := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(file, []byte("test-secret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PAYCORE_API_KEY_FILE", file)
	t.Setenv("PAYCORE_BASE_URL", "https://paycore.example.test/payment/v1/")
	got := pcExpect(t, s, "settings", nil, 200)
	if got["url_managed"] != true || got["key_managed"] != true || got["session_enabled"] != true || got["base_url"] != "https://paycore.example.test/payment/v1" {
		t.Fatalf("managed settings: %v", got)
	}
	cfg := map[string]any{"base_url": got["base_url"], "default_plan": "go", "default_country": "eg", "auto_start": false}
	pcExpect(t, s, "settings", cfg, 200)
	data, err := os.ReadFile(payCoreConfigPath())
	if err != nil || strings.Contains(string(data), "test-secret") {
		t.Fatal("secret copied to panel config")
	}
	cfg["base_url"] = defaultPayCoreURL
	pcExpect(t, s, "settings", cfg, 400)
	t.Setenv("PAYCORE_API_KEY_FILE", filepath.Join(t.TempDir(), "missing"))
	pcExpect(t, s, "settings", nil, 500)
}

func TestPayCoreOrderAuditAndActiveSyncLock(t *testing.T) {
	s := newPayCoreServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/price":
			pcReplyPrice(w)
		case "/v1/orders":
			w.WriteHeader(503)
			io.WriteString(w, `{"detail":"upstream-secret"}`)
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
	})
	input := pcBusinessOrder()
	input.AccountID = 0
	input.SessionJSON = `{"user":{"email":"session@example.com"},"accessToken":"session-access-token","sessionToken":"never-return-this"}`
	r := httptest.NewRequest("POST", "/api/payments/paycore/orders", strings.NewReader(dumpJSON(input)))
	w := httptest.NewRecorder()
	s.auditMiddleware(http.HandlerFunc(s.routeAPI)).ServeHTTP(w, r)
	var audit AuditLog
	var order PayCoreOrder
	if w.Code != 202 || s.db.Last(&audit).Error != nil || audit.Status != "failed" || s.db.Last(&order).Error != nil || order.Status != "unknown" {
		t.Fatalf("unexpected audit result: %d %s %s", w.Code, audit.Status, order.Status)
	}
	for _, secret := range []string{"session-access-token", "never-return-this", "upstream-secret"} {
		if strings.Contains(dumpJSON(audit)+dumpJSON(order)+w.Body.String(), secret) {
			t.Fatal("sensitive data persisted")
		}
	}
	s.payCoreSyncMu.Lock()
	defer s.payCoreSyncMu.Unlock()
	pcExpect(t, s, "orders/sync-active", map[string]any{}, 409)
}

// Run this opt-in contract check against a trusted, unpacked reference tree.
// Only its pure domain/price functions are loaded. No service or accounts are used.
func TestPayCoreReferenceCatalog(t *testing.T) {
	root := os.Getenv("PAYCORE_REFERENCE_DIR")
	if root == "" {
		t.Skip("set PAYCORE_REFERENCE_DIR to the reference paycore directory")
	}
	python, err := exec.LookPath("python3")
	if err != nil || strings.Contains(strings.ToLower(python), "windowsapps") {
		python, err = exec.LookPath("python")
	}
	if err != nil {
		t.Fatal(err)
	}
	const check = `
import json, sys
sys.path.insert(0, sys.argv[1])
from app import domains
out = []
for item in domains.domain_catalog():
    domain = item['key']
    if item['queue'] == 'register':
        continue
    plans = sorted(domains.SUBSCRIBE_NET_MINOR) if domain == 'subscribe' else ['']
    countries = ['ph'] if domain == 'codex_credit' else sorted(set(domains.SUBSCRIBE_CURRENCY) | set(domains.EXTRA_CURRENCY))
    for plan in plans:
        for country in countries:
            params = dict(billing_country=country)
            if plan:
                params.update(subscribe_plan=plan)
            if domain == 'business':
                params.update(business_standard_seats=4, business_premium_seats=1)
            if domain == 'codex_credit':
                params.update(credit_quantity=500)
            quote = domains.authorize_preview(domain, params)
            out.append(dict(domain=domain, plan=plan, country=country, ok=quote['ok'], params=params))
print(json.dumps(out))
`
	cmd := exec.Command(python, "-I", "-B", "-c", check, root)
	data, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("read reference catalog: %v: %s", err, data)
	}
	var cases []struct {
		Domain, Plan, Country string
		OK                    bool
		Params                map[string]any
	}
	if err := json.Unmarshal(data, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("empty or invalid catalog: %v", err)
	}
	accepted := 0
	for _, tc := range cases {
		p := payCoreProduct{Domain: tc.Domain, Plan: tc.Plan, Country: tc.Country}
		switch tc.Domain {
		case "business":
			p.Standard, p.Premium = 4, 1
		case "codex_credit":
			p.Quantity = 500
		}
		_, params, err := p.params()
		if (err == nil) != tc.OK || (tc.OK && dumpJSON(params) != dumpJSON(tc.Params)) {
			t.Errorf("%+v: got %v (%v), reference accepts=%v params=%v", p, params, err, tc.OK, tc.Params)
		}
		if tc.OK {
			accepted++
		}
	}
	t.Logf("verified %d product and country combinations (%d available)", len(cases), accepted)
}
