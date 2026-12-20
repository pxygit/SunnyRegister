package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func newSunnySMSOptionsTestServer(t *testing.T) *Server {
	t.Helper()
	db, err := gorm.Open(sqlite.Open("file:"+filepath.ToSlash(filepath.Join(t.TempDir(), "sms-options.db"))+"?cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sms options database: %v", err)
	}
	if err := db.AutoMigrate(&SunnyKVConfig{}, &SunnySMSProviderOption{}); err != nil {
		t.Fatalf("migrate sms options database: %v", err)
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
		t.Cleanup(func() { _ = sqlDB.Close() })
	}
	return &Server{db: db}
}

func TestSunnySMSProviderOptionsFetchesOnceAndThenUsesDatabaseCache(t *testing.T) {
	s := newSunnySMSOptionsTestServer(t)
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		time.Sleep(40 * time.Millisecond)
		writeJSON(w, http.StatusOK, []map[string]any{{"id": "187", "eng": "Japan"}})
	}))
	t.Cleanup(provider.Close)
	s.sunnySaveConfig(sunnyCfgPhone, mergeConfig(defaultPhoneConfig(), map[string]any{
		"smsbower_api_key": "test-key", "smsbower_base_url": provider.URL,
	}))

	const concurrentRequests = 8
	var workers sync.WaitGroup
	workers.Add(concurrentRequests)
	errors := make(chan string, concurrentRequests)
	for i := 0; i < concurrentRequests; i++ {
		go func() {
			defer workers.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/sunny/phones/provider-options?provider=smsbower&kind=countries", nil)
			rec := httptest.NewRecorder()
			s.sunnySMSProviderOptions(rec, req)
			if rec.Code != http.StatusOK {
				errors <- rec.Body.String()
			}
		}()
	}
	workers.Wait()
	close(errors)
	for message := range errors {
		t.Fatalf("provider options request failed: %s", message)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("provider was called %d times, want 1", got)
	}
	var cachedRows int64
	if err := s.db.Model(&SunnySMSProviderOption{}).Count(&cachedRows).Error; err != nil || cachedRows != 1 {
		t.Fatalf("cached option rows = %d, err = %v", cachedRows, err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/sunny/phones/provider-options?provider=smsbower&kind=countries", nil)
	rec := httptest.NewRecorder()
	s.sunnySMSProviderOptions(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("cached provider options status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var response map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || response["cached"] != true {
		t.Fatalf("expected database cached response, got %s, err = %v", rec.Body.String(), err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("cached request called provider again: %d", got)
	}
}

func TestHeroSMSCatalogFiltersAvailableCountriesByService(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/stubs/handler_api.php":
			if r.URL.Query().Get("api_key") != "key" {
				t.Errorf("missing API key")
			}
			switch r.URL.Query().Get("action") {
			case "getCountries":
				writeJSON(w, 200, map[string]any{"187": map[string]any{"id": 187, "eng": "USA"}, "6": map[string]any{"id": 6, "eng": "Indonesia"}})
			case "getServicesList":
				writeJSON(w, 200, map[string]any{"status": "success", "services": []map[string]any{{"code": "dr", "name": "OpenAI"}, {"code": "tg", "name": "Telegram"}}})
			default:
				t.Errorf("unexpected catalog action")
				w.WriteHeader(400)
			}
		case "/api/v1/activations/offers/sms":
			if r.Header.Get("Authorization") != "ApiKey key" || r.URL.Query().Get("services") != "dr" {
				t.Errorf("wrong offer request")
			}
			writeJSON(w, 200, map[string]any{"data": map[string]any{"dr": map[string]any{
				"187": map[string]any{"counts": map[string]any{"total": 2}, "map": map[string]any{"0.5": 2}},
				"6":   map[string]any{"counts": map[string]any{"total": 0}},
			}}})
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer provider.Close()
	cfg := mergeConfig(defaultPhoneConfig(), map[string]any{"herosms_api_key": "key", "herosms_base_url": provider.URL})
	services, err := fetchHeroSMSOptions(t.Context(), "service", "", cfg)
	if err != nil || len(services) != 2 {
		t.Fatalf("services=%#v, err=%v", services, err)
	}
	countries, err := fetchHeroSMSOptions(t.Context(), "country", "dr", cfg)
	if err != nil || len(countries) != 1 || countries[0]["value"] != "187" {
		t.Fatalf("countries=%#v,err=%v", countries, err)
	}
}

func TestHeroSMSBalanceUsesConfiguredEndpointAndKey(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("action") != "getBalance" || r.URL.Query().Get("api_key") != "key" {
			t.Errorf("wrong balance request")
		}
		_, _ = w.Write([]byte("ACCESS_BALANCE:12.34"))
	}))
	defer provider.Close()
	s := newSunnySMSOptionsTestServer(t)
	body, _ := json.Marshal(map[string]any{"herosms_base_url": provider.URL, "herosms_api_key": "key"})
	rec := httptest.NewRecorder()
	s.sunnyPhones(rec, httptest.NewRequest(http.MethodPost, "/api/sunny/phones/herosms/check", bytes.NewReader(body)), []string{"herosms", "check"})
	if rec.Code != 200 || !bytes.Contains(rec.Body.Bytes(), []byte("12.34")) {
		t.Fatalf("balance response %d %s", rec.Code, rec.Body.String())
	}
}

func TestPhoneConfigRemovesRetiredProviderAndValidatesPrices(t *testing.T) {
	cfg := mergeConfig(defaultPhoneConfig(), map[string]any{"firefox_enabled": true, "firefox_api_token": "old-key"})
	removeRetiredSMSConfig(cfg)
	if _, ok := cfg["firefox_enabled"]; ok {
		t.Fatal("retired configuration remains")
	}
	if _, ok := cfg["firefox_api_token"]; ok {
		t.Fatal("retired credential remains")
	}
	for _, price := range []any{-1, 0, 0.5} {
		cfg["herosms_max_price"] = price
		if err := validateSMSPrices(cfg); err != nil {
			t.Fatal(err)
		}
	}
	for _, price := range []any{-2, -0.5, "invalid", "NaN"} {
		cfg["herosms_max_price"] = price
		if err := validateSMSPrices(cfg); err == nil {
			t.Fatalf("accepted invalid price %v", price)
		}
	}
}

func TestServiceCountryCacheIsSeparated(t *testing.T) {
	s := newSunnySMSOptionsTestServer(t)
	s.sunnySaveSMSProviderOptions("herosms", "country", "dr", []map[string]any{{"value": "187", "label": "USA"}})
	s.sunnySaveSMSProviderOptions("herosms", "country", "tg", []map[string]any{{"value": "6", "label": "Indonesia"}})
	countries := s.sunnyCachedSMSProviderOptions("herosms", "country", "dr")
	if len(countries) != 1 || countries[0]["value"] != "187" {
		t.Fatalf("mixed service countries: %#v", countries)
	}
}

func TestLubanCatalogPaginatesAndUsesServiceCountries(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("apikey") != "key" {
			t.Errorf("missing Luban API key")
		}
		switch r.URL.Path {
		case "/List":
			if r.URL.Query().Get("service") == "" {
				switch r.URL.Query().Get("page") {
				case "1":
					writeJSON(w, 200, map[string]any{"code": 0, "msg": []map[string]any{{"service_id": "1", "service_name": "OpenAI", "country_name_en": "USA"}}})
				case "2":
					writeJSON(w, 200, map[string]any{"code": 0, "msg": []map[string]any{{"service_id": "2", "service_name": "Telegram", "country_name_en": "Indonesia"}}})
				default:
					writeJSON(w, 200, map[string]any{"code": 0, "msg": []any{}})
				}
			} else if r.URL.Query().Get("page") == "1" {
				if r.URL.Query().Get("service") != "OpenAI" {
					t.Errorf("country list did not filter service")
				}
				writeJSON(w, 200, map[string]any{"code": 0, "msg": []map[string]any{{"service_id": "1", "service_name": "OpenAI", "country_name_en": "USA"}}})
			} else {
				writeJSON(w, 200, map[string]any{"code": 0, "msg": []any{}})
			}
		case "/countries":
			writeJSON(w, 200, map[string]any{"code": 0, "msg": []map[string]any{{"id": "1", "name_en": "USA", "name_cn": "美国"}, {"id": "6", "name_en": "Indonesia", "name_cn": "印尼"}}})
		case "/getBalance":
			writeJSON(w, 200, map[string]any{"code": 0, "balance": "9.99"})
		default:
			t.Errorf("unexpected Luban path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer provider.Close()
	cfg := mergeConfig(defaultPhoneConfig(), map[string]any{"luban_base_url": provider.URL, "luban_api_key": "key"})
	services, err := fetchLubanSMSOptions(t.Context(), "service", "", cfg)
	if err != nil || len(services) != 2 {
		t.Fatalf("Luban services=%#v,err=%v", services, err)
	}
	countries, err := fetchLubanSMSOptions(t.Context(), "country", "OpenAI", cfg)
	if err != nil || len(countries) != 1 || countries[0]["value"] != "USA" {
		t.Fatalf("Luban countries=%#v,err=%v", countries, err)
	}
	s := newSunnySMSOptionsTestServer(t)
	body, _ := json.Marshal(cfg)
	rec := httptest.NewRecorder()
	s.sunnyCheckLubanSMS(rec, httptest.NewRequest(http.MethodPost, "/api/sunny/phones/luban/check", bytes.NewReader(body)))
	if rec.Code != 200 || !bytes.Contains(rec.Body.Bytes(), []byte("9.99")) {
		t.Fatalf("Luban balance response %d %s", rec.Code, rec.Body.String())
	}
}

func TestSMSPoolAndSMSBowerCountriesFollowSelectedService(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/country/retrieve_all":
			writeJSON(w, 200, []map[string]any{{"ID": 1, "name": "USA"}, {"ID": 6, "name": "Indonesia"}})
		case "/request/pricing":
			if r.URL.Query().Get("service") != "671" {
				t.Errorf("missing service filter")
			}
			writeJSON(w, 200, []map[string]any{{"service": 671, "country": 6, "pool": 1, "price": "0.2"}})
		case "/stubs/handler_api.php":
			if r.URL.Query().Get("action") == "getCountries" {
				writeJSON(w, 200, map[string]any{"187": map[string]any{"id": 187, "eng": "USA"}, "6": map[string]any{"id": 6, "eng": "Indonesia"}})
			} else {
				if r.URL.Query().Get("service") != "dr" {
					t.Errorf("missing SMSBower service filter")
				}
				writeJSON(w, 200, map[string]any{"6": map[string]any{"dr": map[string]any{"cost": 0.2, "count": 2}}, "187": map[string]any{"dr": map[string]any{"cost": 0.5, "count": 0}}})
			}
		default:
			w.WriteHeader(404)
		}
	}))
	defer provider.Close()
	cfg := mergeConfig(defaultPhoneConfig(), map[string]any{"smspool_base_url": provider.URL, "smsbower_base_url": provider.URL, "smsbower_api_key": "key"})
	countries, err := fetchSMSPoolOptions(t.Context(), "country", "671", cfg)
	if err != nil || len(countries) != 1 || countries[0]["value"] != "6" {
		t.Fatalf("SMSPool countries=%#v,err=%v", countries, err)
	}
	countries, err = fetchSMSBowerOptions(t.Context(), "country", "dr", cfg)
	if err != nil || len(countries) != 1 || countries[0]["value"] != "6" {
		t.Fatalf("SMSBower countries=%#v,err=%v", countries, err)
	}
}

func TestTigerSMSCatalogAndBalanceUseConfiguredEndpoint(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/custom/handler_api.php" || r.URL.Query().Get("api_key") != "test-key" || r.URL.Query().Get("tenant") != "custom" {
			t.Errorf("wrong Tiger endpoint or credentials: %s", r.URL)
		}
		switch r.URL.Query().Get("action") {
		case "getServicesList":
			writeJSON(w, 200, map[string]any{"status": "success", "services": []map[string]any{{"code": "dr", "name": "ChatGPT"}, {"code": "tg", "name": "Telegram"}}})
		case "getCountries":
			writeJSON(w, 200, []map[string]any{{"id": 187, "eng": "United States"}, {"id": 6, "eng": "Indonesia"}, {"id": 12, "eng": "United States virt"}})
		case "getPrices":
			if r.URL.Query().Get("service") != "dr" {
				t.Error("missing selected service")
			}
			writeJSON(w, 200, map[string]any{
				"187": map[string]any{"dr": map[string]any{"cost": "0.4", "count": 2}},
				"6":   map[string]any{"dr": map[string]any{"cost": "0.1", "count": 0}},
				"12":  map[string]any{"tg": map[string]any{"cost": "0.1", "count": 3}},
			})
		case "getBalance":
			_, _ = w.Write([]byte("ACCESS_BALANCE:12.34"))
		default:
			t.Errorf("unexpected Tiger action")
			w.WriteHeader(400)
		}
	}))
	defer provider.Close()
	s := newSunnySMSOptionsTestServer(t)
	cfg := map[string]any{"tigersms_api_key": "test-key", "tigersms_base_url": provider.URL + "/custom/handler_api.php?tenant=custom"}
	for _, kind := range []string{"services", "countries"} {
		body, _ := json.Marshal(mergeConfig(cfg, map[string]any{"provider": "tigersms", "kind": kind, "service": "dr", "refresh": true}))
		rec := httptest.NewRecorder()
		s.sunnyPhones(rec, httptest.NewRequest(http.MethodPost, "/api/sunny/phones/provider-options", bytes.NewReader(body)), []string{"provider-options"})
		var result struct {
			Items []map[string]any `json:"items"`
		}
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &result) != nil {
			t.Fatalf("Tiger %s response %d %s", kind, rec.Code, rec.Body.String())
		}
		if kind == "services" && len(result.Items) != 2 {
			t.Fatalf("services=%#v", result.Items)
		}
		if kind == "countries" && (len(result.Items) != 1 || result.Items[0]["value"] != "187") {
			t.Fatalf("countries=%#v", result.Items)
		}
	}
	body, _ := json.Marshal(cfg)
	rec := httptest.NewRecorder()
	s.sunnyPhones(rec, httptest.NewRequest(http.MethodPost, "/api/sunny/phones/tigersms/check", bytes.NewReader(body)), []string{"tigersms", "check"})
	if rec.Code != 200 || !bytes.Contains(rec.Body.Bytes(), []byte("12.34")) {
		t.Fatalf("balance %d %s", rec.Code, rec.Body.String())
	}
}

func TestTigerSMSDefaultsPersistenceAndReadiness(t *testing.T) {
	s := newSunnySMSOptionsTestServer(t)
	if err := s.db.AutoMigrate(&SunnyPhone{}); err != nil {
		t.Fatal(err)
	}
	cfg := defaultPhoneConfig()
	if cfg["tigersms_base_url"] != tigerSMSAPIURL || cfg["tigersms_default_service"] != "dr" || cfg["tigersms_default_country"] != "187" || cfg["tigersms_max_price"] != 0 || cfg["tigersms_enabled"] != false {
		t.Fatalf("invalid Tiger defaults %#v", cfg)
	}
	if s.sunnyHasUsableSMSConfig() {
		t.Fatal("empty config considered usable")
	}
	for _, price := range []any{-1, 0, 0.5} {
		body, _ := json.Marshal(map[string]any{"tigersms_enabled": true, "tigersms_api_key": "key", "tigersms_max_price": price})
		rec := httptest.NewRecorder()
		s.sunnyPhones(rec, httptest.NewRequest(http.MethodPut, "/api/sunny/phones/config", bytes.NewReader(body)), []string{"config"})
		if rec.Code != 200 {
			t.Fatalf("save config %d %s", rec.Code, rec.Body.String())
		}
		saved := s.sunnyGetConfig(sunnyCfgPhone, defaultPhoneConfig())
		if text(saved["tigersms_max_price"]) != text(price) {
			t.Fatalf("price not saved: %#v", saved)
		}
		if !s.sunnyHasUsableSMSConfig() {
			t.Fatal("Tiger config not considered usable")
		}
	}
	for _, price := range []any{-2, "NaN", "invalid"} {
		cfg["tigersms_max_price"] = price
		if validateSMSPrices(cfg) == nil {
			t.Fatalf("accepted Tiger price %v", price)
		}
	}
}

func TestTigerSMSUpstreamErrorsFailOptionsAndBalance(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("BAD_KEY")) }))
	defer provider.Close()
	cfg := map[string]any{"tigersms_base_url": provider.URL, "tigersms_api_key": "key"}
	if _, err := fetchSMSActivateOptions(t.Context(), "tigersms", "service", "", cfg); err == nil {
		t.Fatal("accepted upstream catalog error")
	}
	s := newSunnySMSOptionsTestServer(t)
	body, _ := json.Marshal(cfg)
	rec := httptest.NewRecorder()
	s.sunnyPhones(rec, httptest.NewRequest(http.MethodPost, "/api/sunny/phones/tigersms/check", bytes.NewReader(body)), []string{"tigersms", "check"})
	if rec.Code != 400 {
		t.Fatalf("accepted invalid balance %d %s", rec.Code, rec.Body.String())
	}
}

func TestTigerSMSJSONErrorDoesNotBecomeCatalogOptions(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"title": "BAD_SERVICE", "details": "invalid service"})
	}))
	defer provider.Close()
	cfg := map[string]any{"tigersms_base_url": provider.URL, "tigersms_api_key": "key"}
	for _, kind := range []string{"service", "country"} {
		if _, err := fetchSMSActivateOptions(t.Context(), "tigersms", kind, "dr", cfg); err == nil {
			t.Fatal("accepted Tiger JSON error")
		}
	}
}
