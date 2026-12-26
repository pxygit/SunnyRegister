package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type sunnyPaymentRoundTripFunc func(*http.Request) (*http.Response, error)

func (fn sunnyPaymentRoundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return fn(request)
}

func TestSunnyPaymentProbeStopsAfterCancellation(t *testing.T) {
	s := newSunnySessionTestServer(t)
	var session SunnySession
	if err := s.db.Where("email = ?", "session@example.com").First(&session).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Create(&SunnyProxy{Address: "http://jp.example:8080", Country: "JP", PurposeTags: sunnyProxyPurposePayment, Status: "enabled", Enabled: true}).Error; err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	previousProbe := sunnyProbePaymentMethods
	sunnyProbePaymentMethods = func(ctx context.Context, _, _, _, _ string) sunnyPaymentProbeResponse {
		select {
		case <-started:
		default:
			close(started)
		}
		<-ctx.Done()
		return sunnyPaymentProbeResponse{Error: ctx.Err().Error()}
	}
	t.Cleanup(func() { sunnyProbePaymentMethods = previousProbe })

	task, err := s.createSunnyPaymentProbeTask(map[string]any{"session_ids": []uint{session.ID}, "countries": []string{"JP"}})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		s.executeSunnyPaymentProbeTask(&task, jsonMap(task.PayloadJSON))
		close(done)
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("payment probe did not start")
	}
	recorder := httptest.NewRecorder()
	s.handleTasks(recorder, httptest.NewRequest(http.MethodPost, "/tasks/"+task.ID+"/cancel", nil), "/"+task.ID+"/cancel")
	if recorder.Code != http.StatusOK {
		t.Fatalf("cancel endpoint status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("payment probe did not stop after cancellation")
	}
	var stored Task
	if err := s.db.First(&stored, "id = ?", task.ID).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Status != TaskCancelled || !strings.Contains(stored.Error, "停止支付探测") {
		t.Fatalf("cancelled task status=%q error=%q", stored.Status, stored.Error)
	}
}

func TestSunnyPaymentMethodNormalizationAndFilter(t *testing.T) {
	methods := normalizeSunnyPaymentMethods([]string{"cpmt_paypal", "credit-card", "KakaoPay", "paypal", "iDEAL", "go-pay", "przelewy24", "mbway", "bank_transfer_x"})
	if got := strings.Join(methods, ","); got != "paypal,card,gopay,kakao_pay,ideal,p24,mb_way,bank_transfer_x" {
		t.Fatalf("methods=%q", got)
	}
	if !sunnyHasAllPaymentMethods(methods, []string{"paypal", "card"}) {
		t.Fatal("paypal + card should match")
	}
	if sunnyHasAllPaymentMethods(methods, []string{"paypal", "upi"}) {
		t.Fatal("paypal + upi should not match")
	}
}

func TestSunnyPaymentProbeSupportsIndonesiaCurrencyAndDynamicMethods(t *testing.T) {
	expected := map[string]string{
		"SG": "SGD", "MY": "MYR", "TH": "THB", "IN": "INR", "JP": "JPY",
		"BR": "BRL", "NL": "EUR", "PL": "PLN", "PT": "EUR", "ID": "IDR",
	}
	for country, currency := range expected {
		if got := checkoutCountryCurrency[country]; got != currency {
			t.Fatalf("%s currency=%q, want %q", country, got, currency)
		}
	}
	if got := strings.Join(normalizeSunnyPaymentMethods([]string{"cpmt_gopay", "future_wallet_v2"}), ","); got != "gopay,future_wallet_v2" {
		t.Fatalf("dynamic methods=%q", got)
	}
}

func TestSunnyPaymentProbeUsesPolishZloty(t *testing.T) {
	previousProbe := sunnyProbePaymentMethods
	var probedCountry, probedCurrency string
	sunnyProbePaymentMethods = func(_ context.Context, _, country, currency, _ string) sunnyPaymentProbeResponse {
		probedCountry, probedCurrency = country, currency
		return sunnyConfirmedPaymentProbe(country, "card")
	}
	t.Cleanup(func() { sunnyProbePaymentMethods = previousProbe })

	result := (&Server{}).probeSunnyPaymentCountry(
		sunnyPaymentProbeCandidate{AccessToken: "token"},
		"PL",
		[]SunnyProxy{{ID: 1, Address: "http://pl.example:8080"}},
	)
	if result.Error != "" || probedCountry != "PL" || probedCurrency != "PLN" {
		t.Fatalf("PL probe country=%q currency=%q result=%#v", probedCountry, probedCurrency, result)
	}
}

func TestSunnyPaymentProbeWorkerReceivesTrialPromotion(t *testing.T) {
	receivedPromotion := false
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var requestBody struct {
			UseTrialPromotion bool `json:"use_trial_promotion"`
		}
		if err := json.NewDecoder(r.Body).Decode(&requestBody); err != nil {
			t.Fatalf("decode worker request: %v", err)
		}
		receivedPromotion = requestBody.UseTrialPromotion
		writeJSON(w, http.StatusOK, map[string]any{
			"checkout": map[string]any{"kind": "oaics", "payment_methods": []string{"card"}, "http": 200},
		})
	}))
	defer worker.Close()
	t.Setenv("PYTHON_WORKER_URL", worker.URL)

	result, ok := probeSunnyPaymentMethodsViaWorker(context.Background(), "token", "JP", "JPY", "http://jp-proxy", true)
	if !ok || result.Error != "" || !receivedPromotion {
		t.Fatalf("worker promotion request failed: ok=%v received=%v result=%#v", ok, receivedPromotion, result)
	}
}

func sunnyConfirmedPaymentProbe(country string, methods ...string) sunnyPaymentProbeResponse {
	return sunnyPaymentProbeResponse{HTTP: http.StatusOK, Methods: methods, Classification: sunnyPaymentEligible, Conclusive: true,
		CheckoutKind: "oaics", EgressCountry: country, EgressVerified: true, BillingCountry: country, Currency: checkoutCountryCurrency[country],
		EvidenceSources: []string{"custom_checkout"}}
}

func TestSunnyPaymentProbeWorkerReceivesOnlyScopedDevice(t *testing.T) {
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var received map[string]any
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Error(err)
			return
		}
		if received["device_id"] != "device-1" || received["use_trial_promotion"] != false || received["cookie_header"] != nil || received["account_email"] != nil {
			t.Errorf("worker device context=%v", received)
		}
		writeJSON(w, 200, map[string]any{"checkout": map[string]any{
			"payment_methods": []string{"future.wallet:v2", "cpmt_gopay"}, "http": 200,
			"classification": "eligible", "conclusive": true, "egress_country": "JP", "egress_verified": true,
			"checkout_kind": "cs_live", "currency": "jpy", "amount_minor": 2800, "evidence_sources": []string{"stripe_init", "stripe_elements"},
			"method_results": map[string]any{
				"future.wallet:v2": map[string]any{"available": true, "conclusive": true, "classification": "eligible", "evidence_sources": []string{"stripe_elements"}},
				"cpmt_gopay":       map[string]any{"available": true, "conclusive": true, "classification": "eligible", "evidence_sources": []string{"stripe_init", "stripe_elements"}},
			},
		}, "traffic": map[string]any{"total_bytes": 42}})
	}))
	defer worker.Close()
	t.Setenv("PYTHON_WORKER_URL", worker.URL)
	result := (&Server{}).probeSunnyPaymentCountry(sunnyPaymentProbeCandidate{AccessToken: "test-token", DeviceID: "device-1"}, "JP", []SunnyProxy{{ID: 7, Address: "http://jp.example"}})
	detail := result.MethodResults["future_wallet_v2"]
	if result.Classification != sunnyPaymentEligible || !result.Conclusive || strings.Join(result.Methods, ",") != "gopay,future_wallet_v2" || result.AmountMinor == nil || *result.AmountMinor != 2800 || result.Currency != "JPY" || result.TrafficBytes != 42 || strings.Join(detail.RawMethods, ",") != "future.wallet:v2" || strings.Join(detail.EvidenceSources, ",") != "stripe_elements" {
		t.Fatalf("worker result=%#v", result)
	}
}

func TestSunnyPaymentProbeDoesNotPromoteUnverifiedInventory(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*sunnyPaymentProbeResponse)
		want   string
	}{
		{"empty", func(p *sunnyPaymentProbeResponse) { p.Methods = nil }, sunnyPaymentUnknown},
		{"invalid method", func(p *sunnyPaymentProbeResponse) { p.Methods = []string{"!!!"} }, sunnyPaymentUnknown},
		{"unverified", func(p *sunnyPaymentProbeResponse) { p.EgressVerified = false }, sunnyPaymentUnknown},
		{"mismatch", func(p *sunnyPaymentProbeResponse) { p.EgressCountry = "US" }, sunnyPaymentEgressDeny},
		{"billing mismatch", func(p *sunnyPaymentProbeResponse) { p.BillingCountry = "PH" }, sunnyPaymentUnknown},
		{"currency mismatch", func(p *sunnyPaymentProbeResponse) { p.Currency = "USD" }, sunnyPaymentUnknown},
		{"auth outside checkout", func(p *sunnyPaymentProbeResponse) { p.HTTP = 401 }, sunnyPaymentProbeFail},
		{"synthetic evidence", func(p *sunnyPaymentProbeResponse) { p.EvidenceSources = []string{"request_default"} }, sunnyPaymentUnknown},
		{"creation only for Stripe", func(p *sunnyPaymentProbeResponse) {
			p.CheckoutKind = "cs_live"
			p.EvidenceSources = []string{"checkout_response"}
		}, sunnyPaymentUnknown},
		{"contradictory decision", func(p *sunnyPaymentProbeResponse) { p.Decision = "payment_method_inventory_empty" }, sunnyPaymentUnknown},
		{"no per-method evidence", func(p *sunnyPaymentProbeResponse) {
			p.MethodResults = map[string]sunnyPaymentMethodResult{"card": {Conclusive: true, Classification: "eligible"}}
		}, sunnyPaymentUnknown},
		{"test session", func(p *sunnyPaymentProbeResponse) { p.CheckoutKind = "cs_test" }, sunnyPaymentUnknown},
		{"unconfirmed", func(p *sunnyPaymentProbeResponse) { p.Conclusive = false }, sunnyPaymentUnknown},
		{"no source", func(p *sunnyPaymentProbeResponse) { p.EvidenceSources = nil }, sunnyPaymentUnknown},
		{"rejected method", func(p *sunnyPaymentProbeResponse) {
			no := false
			p.MethodResults = map[string]sunnyPaymentMethodResult{"card": {Available: &no}}
		}, sunnyPaymentUnknown},
		{"checkout auth", func(p *sunnyPaymentProbeResponse) { p.HTTP = 401; p.ErrorStage = "checkout" }, sunnyPaymentAuthInvalid},
		{"provider auth", func(p *sunnyPaymentProbeResponse) { p.HTTP = 401; p.ErrorStage = "stripe_init" }, sunnyPaymentProbeFail},
		{"provider failure", func(p *sunnyPaymentProbeResponse) { p.HTTP = 503 }, sunnyPaymentProbeFail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := sunnyConfirmedPaymentProbe("JP", "card")
			tc.mutate(&p)
			p.classify("JP")
			if p.Classification != tc.want || p.Conclusive || len(p.Methods) > 0 || p.InvalidToken != (tc.want == sunnyPaymentAuthInvalid) {
				t.Fatalf("probe=%#v", p)
			}
			for _, row := range p.MethodResults {
				if row.Available != nil && *row.Available {
					t.Fatalf("unconfirmed method available: %#v", row)
				}
			}
		})
	}
}

func TestSunnyPaymentProbeAggregatesUnknownQualificationWithoutMarkingDetected(t *testing.T) {
	if qualification, eligible, unknown, failed := summarizeSunnyPaymentQualification(map[string]any{
		"JP": map[string]any{"classification": sunnyPaymentUnknown},
		"VN": map[string]any{"classification": sunnyPaymentUnknown},
	}); qualification != sunnyPaymentUnknown || eligible != 0 || unknown != 2 || failed != 0 {
		t.Fatalf("all unknown qualification=%q eligible=%d unknown=%d failed=%d", qualification, eligible, unknown, failed)
	}
	if qualification, _, _, _ := summarizeSunnyPaymentQualification(map[string]any{
		"JP": map[string]any{"classification": sunnyPaymentEligible},
		"VN": map[string]any{"classification": sunnyPaymentUnknown},
	}); qualification != "partial" {
		t.Fatalf("eligible plus unknown qualification=%q", qualification)
	}
}

func TestSunnyPaymentProbeTaskPersistsUnknownQualification(t *testing.T) {
	s := newSunnySessionTestServer(t)
	var session SunnySession
	if err := s.db.Where("email = ?", "session@example.com").First(&session).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Create(&SunnyProxy{Address: "http://jp.example:8080", Country: "JP", PurposeTags: sunnyProxyPurposePayment, Status: "enabled", Enabled: true, LastCheckOK: true}).Error; err != nil {
		t.Fatal(err)
	}
	previousProbe := sunnyProbePaymentMethods
	sunnyProbePaymentMethods = func(_ context.Context, _, _, _, _ string) sunnyPaymentProbeResponse {
		return sunnyPaymentProbeResponse{
			Methods: []string{"future_wallet_v2"}, HTTP: http.StatusOK,
			Classification: sunnyPaymentUnknown, Decision: "payment_method_inventory_unverified_egress",
			Conclusive: false,
		}
	}
	t.Cleanup(func() { sunnyProbePaymentMethods = previousProbe })

	task, err := s.createSunnyPaymentProbeTask(map[string]any{"session_ids": []uint{session.ID}, "countries": []string{"JP"}})
	if err != nil {
		t.Fatal(err)
	}
	s.executeSunnyPaymentProbeTask(&task, jsonMap(task.PayloadJSON))
	if task.Status != TaskSucceeded || task.SuccessCount != 0 || task.ProgressCurrent != 1 {
		t.Fatalf("unknown task status=%q success=%d error=%q", task.Status, task.SuccessCount, task.Error)
	}
	result := jsonMap(task.ResultJSON)
	if intValue(result["detected"], -1) != 0 || intValue(result["unknown"], -1) != 1 || intValue(result["partial"], -1) != 0 || intValue(result["failed"], -1) != 0 {
		t.Fatalf("unknown task counters=%#v", result)
	}
	items, _ := result["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("unknown task items=%#v", items)
	}
	item, _ := items[0].(map[string]any)
	if text(item["status"]) != sunnyPaymentUnknown || text(item["payment_qualification"]) != sunnyPaymentUnknown {
		t.Fatalf("unknown task item=%#v", item)
	}
	var account SunnyAccount
	if err := s.db.Where("email = ?", session.Email).First(&account).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(account.PaymentProbeResultsJSON, `"classification":"unknown"`) || !strings.Contains(account.PaymentProbeResultsJSON, "future_wallet_v2") || account.PaymentProbeMethodsJSON != "[]" {
		t.Fatalf("unknown qualification was not persisted: %#v", account)
	}
}

func TestSunnyPaymentDeviceScope(t *testing.T) {
	session := SunnySession{ID: 7, Email: "example@example.com", AccessToken: "before", StorageStateJSON: `{"cookies":[
        {"name":"oai-did","domain":"chatgpt.com.example","value":"wrong-domain"},
        {"name":"oai-did","domain":"chatgpt.com","value":"expired","expires":100},
        {"name":"oai-did","domain":".chatgpt.com","value":"device-7"}],
        "origins":[{"localStorage":[{"name":"oai-did","value":"local"}]}]}`}
	if got := sunnyPaymentDeviceID(session); got != "device-7" {
		t.Fatalf("device=%q", got)
	}
	session.StorageStateJSON = ""
	first := sunnyPaymentDeviceID(session)
	session.AccessToken = "after"
	if first == "" || first == "device-7" || sunnyPaymentDeviceID(session) != first {
		t.Fatal("unexpected device change on token refresh")
	}
}

func TestSunnyPaymentProbeFallbackCheckoutCarriesTrialPromotion(t *testing.T) {
	receivedPromotion := map[string]any{}
	client := &http.Client{Transport: sunnyPaymentRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/cdn-cgi/trace" {
			if request.Header.Get("Authorization") != "" || request.Header.Get("Cookie") != "" {
				t.Fatal("credentials leaked into egress measurement")
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("loc=JP\n"))}, nil
		}
		if request.Method == http.MethodGet {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(bytes.NewBufferString(`{"payment_method_types":["card"],"custom_payment_methods":[{"id":"momo"},{"type":"disabled_wallet","available":false}],"customer":{"payment_methods":["saved"]}}`)),
				Request:    request,
			}, nil
		}
		var requestBody map[string]any
		if err := json.NewDecoder(request.Body).Decode(&requestBody); err != nil {
			t.Fatalf("decode checkout request: %v", err)
		}
		receivedPromotion, _ = requestBody["promo_campaign"].(map[string]any)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(bytes.NewBufferString(`{"checkout_session_id":"oaics_test","payment_method_types":["card"]}`)),
			Request:    request,
		}, nil
	})}

	result := probeSunnyPaymentNative(context.Background(), client, "token", "JP", "JPY", true)
	result.classify("JP")
	if !result.Conclusive || result.InvalidToken || strings.Join(result.Methods, ",") != "card,momo" {
		t.Fatalf("unexpected promoted checkout result: %#v", result)
	}
	if text(receivedPromotion["promo_campaign_id"]) != "plus-1-month-free" || !boolValue(receivedPromotion["is_coupon_from_query_param"], false) {
		t.Fatalf("promotion payload=%#v", receivedPromotion)
	}
}

func TestSunnyPaymentProbeTaskUnionsCountriesAndPersistsImmediately(t *testing.T) {
	s := newSunnySessionTestServer(t)
	var session SunnySession
	if err := s.db.Where("email = ?", "session@example.com").First(&session).Error; err != nil {
		t.Fatal(err)
	}
	proxies := []SunnyProxy{
		{Address: "http://jp.example:8080", Country: "JP", PurposeTags: sunnyProxyPurposePayment, Status: "enabled", Enabled: true, LastCheckOK: true},
		{Address: "http://ph.example:8080", Country: "PH", PurposeTags: sunnyProxyPurposePayment, Status: "enabled", Enabled: true, LastCheckOK: true},
	}
	if err := s.db.Create(&proxies).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Model(&SunnyAccount{}).Where("email = ?", session.Email).Updates(map[string]any{
		"payment_probe_results_json": `{"JP":{"methods":["paypal"]},"PH":{"methods":["old_wallet"]}}`,
		"payment_probe_methods_json": `["paypal","old_wallet"]`,
	}).Error; err != nil {
		t.Fatal(err)
	}
	previousProbe := sunnyProbePaymentMethods
	sunnyProbePaymentMethods = func(_ context.Context, token, country, currency, proxyURL string) sunnyPaymentProbeResponse {
		if token == "" || currency == "" || proxyURL == "" {
			return sunnyPaymentProbeResponse{Error: "missing routing data"}
		}
		if country == "JP" {
			return sunnyConfirmedPaymentProbe(country, "paypal", "card", "link")
		}
		return sunnyConfirmedPaymentProbe(country, "card", "gcash")
	}
	t.Cleanup(func() { sunnyProbePaymentMethods = previousProbe })

	task, err := s.createSunnyPaymentProbeTask(map[string]any{"session_ids": []uint{session.ID}, "countries": []string{"JP", "PH"}})
	if err != nil {
		t.Fatalf("create payment probe task: %v", err)
	}
	s.executeSunnyPaymentProbeTask(&task, jsonMap(task.PayloadJSON))
	if task.Status != TaskSucceeded || task.SuccessCount != 1 || !strings.Contains(task.ResultJSON, `"status":"detected"`) {
		t.Fatalf("task status=%q error=%q", task.Status, task.Error)
	}
	var account SunnyAccount
	if err := s.db.Where("email = ?", session.Email).First(&account).Error; err != nil {
		t.Fatal(err)
	}
	var methods []string
	if err := json.Unmarshal([]byte(account.PaymentMethodsJSON), &methods); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(methods, ","); got != "paypal,card,link,gcash" {
		t.Fatalf("stored methods=%q", got)
	}
	if account.PaymentProbeMethodsJSON != account.PaymentMethodsJSON {
		t.Fatalf("dedicated methods=%s compatibility methods=%s", account.PaymentProbeMethodsJSON, account.PaymentMethodsJSON)
	}
	if account.PaymentProbedAt == nil || account.PaymentProbeError != "" || !strings.Contains(account.PaymentProbeResultsJSON, `"JP"`) || !strings.Contains(account.PaymentProbeResultsJSON, `"PH"`) {
		t.Fatalf("probe metadata not persisted: %#v", account)
	}
	var events []TaskEvent
	if err := s.db.Where("task_id = ?", task.ID).Order("id asc").Find(&events).Error; err != nil {
		t.Fatalf("load payment probe events: %v", err)
	}
	eventText := ""
	for _, event := range events {
		eventText += "\n" + event.Message
	}
	if !strings.Contains(eventText, "JP 探测完成") || !strings.Contains(eventText, "PH 探测完成") || !strings.Contains(eventText, "账户任务完成：1/1") {
		t.Fatalf("payment probe progress events are incomplete: %s", eventText)
	}
	if err := s.db.Model(&SunnyAccount{}).Where("id = ?", account.ID).Update("payment_methods_json", `["upi"]`).Error; err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	s.sunnySessions(recorder, httptest.NewRequest(http.MethodGet, "/api/sunny/sessions", nil), nil)
	if !strings.Contains(recorder.Body.String(), `"payment_methods":["paypal","card","link","gcash"]`) {
		t.Fatalf("dedicated payment methods were not preferred: %s", recorder.Body.String())
	}
}

func TestSunnyPaymentProbeTriesNextProxyAfterFailure(t *testing.T) {
	previousProbe := sunnyProbePaymentMethods
	calls := 0
	sunnyProbePaymentMethods = func(_ context.Context, _, _, _, _ string) sunnyPaymentProbeResponse {
		calls++
		if calls == 1 {
			return sunnyPaymentProbeResponse{Error: "proxy connection failed"}
		}
		return sunnyConfirmedPaymentProbe("VN", "momo")
	}
	t.Cleanup(func() { sunnyProbePaymentMethods = previousProbe })
	s := &Server{}
	result := s.probeSunnyPaymentCountry(
		sunnyPaymentProbeCandidate{AccessToken: "token"},
		"VN",
		[]SunnyProxy{{ID: 1, Address: "http://first"}, {ID: 2, Address: "http://second"}},
	)
	if result.Error != "" || result.Attempts != 2 || strings.Join(result.Methods, ",") != "momo" {
		t.Fatalf("fallback result=%#v calls=%d", result, calls)
	}
}

func TestSunnyPaymentProbeTasksSkipOverlappingSessions(t *testing.T) {
	s := newSunnySessionTestServer(t)
	var first SunnySession
	if err := s.db.Where("email = ?", "session@example.com").First(&first).Error; err != nil {
		t.Fatal(err)
	}
	mailbox := SunnyMailbox{Email: "second-payment@example.com", Status: "已注册", AccountType: "free", Enabled: true}
	if err := s.db.Create(&mailbox).Error; err != nil {
		t.Fatal(err)
	}
	account := SunnyAccount{MailboxID: mailbox.ID, Email: mailbox.Email, Status: "registered", AccountType: "free", AccessToken: "second-token"}
	if err := s.db.Create(&account).Error; err != nil {
		t.Fatal(err)
	}
	second := SunnySession{AccountID: account.ID, Email: account.Email, AccessToken: account.AccessToken}
	if err := s.db.Create(&second).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Create(&SunnyProxy{Address: "http://jp.example:8080", Country: "JP", PurposeTags: sunnyProxyPurposePayment, Status: "enabled", Enabled: true}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := s.createSunnyPaymentProbeTask(map[string]any{"session_ids": []uint{first.ID}, "countries": []string{"JP"}}); err != nil {
		t.Fatal(err)
	}
	task, err := s.createSunnyPaymentProbeTask(map[string]any{"session_ids": []uint{first.ID, second.ID}, "countries": []string{"JP"}})
	if err != nil {
		t.Fatal(err)
	}
	skipped := uintSlice(jsonMap(task.PayloadJSON)["skip_session_ids"])
	if len(skipped) != 1 || skipped[0] != first.ID {
		t.Fatalf("skip_session_ids=%v", skipped)
	}
}

func TestSunnyPaymentProbeTaskUsesSelectedCountries(t *testing.T) {
	s := newSunnySessionTestServer(t)
	var session SunnySession
	if err := s.db.Where("email = ?", "session@example.com").First(&session).Error; err != nil {
		t.Fatal(err)
	}
	proxies := []SunnyProxy{
		{Address: "http://jp.example:8080", Country: "JP", PurposeTags: sunnyProxyPurposePayment, Status: "enabled", Enabled: true},
		{Address: "http://ph.example:8080", Country: "PH", PurposeTags: sunnyProxyPurposePayment, Status: "enabled", Enabled: true},
		{Address: "http://disabled.example:8080", Country: "NL", PurposeTags: sunnyProxyPurposePayment, Status: "disabled", Enabled: false},
	}
	if err := s.db.Create(&proxies).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Model(&SunnyAccount{}).Where("email = ?", session.Email).Updates(map[string]any{
		"payment_probe_results_json": `{"JP":{"methods":["paypal"],"egress_verified":true,"egress_country":"JP","classification":"eligible","conclusive":true},"PH":{"methods":["old_wallet"]}}`,
		"payment_probe_methods_json": `["paypal","old_wallet"]`,
	}).Error; err != nil {
		t.Fatal(err)
	}
	previousProbe := sunnyProbePaymentMethods
	calledCountries := []string{}
	calledWithPromotion := false
	sunnyProbePaymentMethods = func(ctx context.Context, _, country, _, _ string) sunnyPaymentProbeResponse {
		calledCountries = append(calledCountries, country)
		calledWithPromotion, _ = ctx.Value(sunnyPaymentPromotionContextKey{}).(bool)
		return sunnyConfirmedPaymentProbe(country, "gcash")
	}
	t.Cleanup(func() { sunnyProbePaymentMethods = previousProbe })

	if _, err := s.createSunnyPaymentProbeTask(map[string]any{"session_ids": []uint{session.ID}}); err == nil || !strings.Contains(err.Error(), "至少选择") {
		t.Fatalf("missing countries should be rejected, got %v", err)
	}
	missingCountryPayload := map[string]any{"session_ids": []uint{session.ID}}
	missingCountryTask := s.createTask(sunnyPaymentProbeTaskType, "sunny", missingCountryPayload, 1)
	s.executeSunnyPaymentProbeTask(&missingCountryTask, missingCountryPayload)
	if missingCountryTask.Status != TaskFailed || len(calledCountries) != 0 {
		t.Fatalf("payment executor accepted a task without selected countries: status=%q countries=%v", missingCountryTask.Status, calledCountries)
	}
	task, err := s.createSunnyPaymentProbeTask(map[string]any{"session_ids": []uint{session.ID}, "countries": []any{"PH", "PH"}, "use_trial_promotion": true})
	if err != nil {
		t.Fatal(err)
	}
	payload := jsonMap(task.PayloadJSON)
	if got := strings.Join(stringSlice(payload["countries"]), ","); got != "PH" {
		t.Fatalf("countries payload=%q", got)
	}
	if !boolValue(payload["use_trial_promotion"], false) {
		t.Fatalf("trial promotion was not persisted in task payload: %#v", payload)
	}
	s.executeSunnyPaymentProbeTask(&task, payload)
	if !strings.Contains(task.ResultJSON, `"payment_methods":["gcash"]`) || strings.Contains(task.ResultJSON, "paypal") {
		t.Fatalf("task includes unselected history: %s", task.ResultJSON)
	}
	if got := strings.Join(calledCountries, ","); got != "PH" {
		t.Fatalf("probed countries=%q", got)
	}
	if !calledWithPromotion {
		t.Fatal("trial promotion was not propagated to the country probe")
	}
	var account SunnyAccount
	if err := s.db.Where("email = ?", session.Email).First(&account).Error; err != nil {
		t.Fatal(err)
	}
	merged := jsonMap(account.PaymentProbeResultsJSON)
	if _, ok := merged["JP"]; !ok {
		t.Fatalf("unselected JP history was removed: %#v", merged)
	}
	ph, _ := merged["PH"].(map[string]any)
	if got := strings.Join(stringSlice(ph["methods"]), ","); got != "gcash" {
		t.Fatalf("selected PH history was not replaced: %#v", ph)
	}
	var methods []string
	if err := json.Unmarshal([]byte(account.PaymentProbeMethodsJSON), &methods); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(methods, ","); got != "paypal,gcash" {
		t.Fatalf("merged payment methods=%q", got)
	}
	if _, err := s.createSunnyPaymentProbeTask(map[string]any{"session_ids": []uint{session.ID}, "countries": []any{"NL"}}); err == nil || !strings.Contains(err.Error(), "NL") {
		t.Fatalf("expected unavailable country error, got %v", err)
	}

	recorder := httptest.NewRecorder()
	s.sunnySessions(recorder, httptest.NewRequest(http.MethodGet, "/api/sunny/sessions/payment-probe/countries", nil), []string{"payment-probe", "countries"})
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"countries":["JP","PH"]`) {
		t.Fatalf("countries endpoint status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestSunnyPaymentProbeMergesCountrySnapshots(t *testing.T) {
	existing := `{"JP":{"methods":["paypal","card"],"egress_verified":true,"egress_country":"JP","classification":"eligible","conclusive":true},"NL":{"methods":["ideal"]},"PH":{"methods":["gcash"]}}`

	merged, methods := mergeSunnyPaymentProbeResults(existing, map[string]any{
		"PH": map[string]any{"methods": []string{}, "http": http.StatusOK},
	})
	if got := strings.Join(methods, ","); got != "paypal,card" {
		t.Fatalf("methods after successful empty PH snapshot=%q", got)
	}
	ph := merged["PH"].(map[string]any)
	if len(stringSlice(ph["methods"])) != 0 || text(ph["error"]) != "" {
		t.Fatalf("PH snapshot was not replaced: %#v", ph)
	}

	merged, methods = mergeSunnyPaymentProbeResults(existing, map[string]any{
		"PH": map[string]any{"methods": []string{}, "http": 0, "error": "proxy timeout", "attempts": 2},
	})
	if got := strings.Join(methods, ","); got != "paypal,card" {
		t.Fatalf("methods after failed PH snapshot=%q", got)
	}
	ph = merged["PH"].(map[string]any)
	if got := strings.Join(stringSlice(ph["previous_methods"]), ","); got != "gcash" || text(ph["error"]) != "proxy timeout" || len(stringSlice(ph["methods"])) != 0 {
		t.Fatalf("PH previous methods were not preserved with latest error: %#v", ph)
	}
}

func TestSunnySessionPaymentMethodFilterUsesANDSemantics(t *testing.T) {
	s := newSunnySessionTestServer(t)
	if err := s.db.Model(&SunnyAccount{}).Where("email = ?", "session@example.com").Update("payment_methods_json", `["paypal","card"]`).Error; err != nil {
		t.Fatal(err)
	}
	mailbox := SunnyMailbox{Email: "upi@example.com", Status: "已注册", AccountType: "free", Enabled: true}
	if err := s.db.Create(&mailbox).Error; err != nil {
		t.Fatal(err)
	}
	account := SunnyAccount{MailboxID: mailbox.ID, Email: mailbox.Email, Status: "registered", AccountType: "free", AccessToken: "token", PaymentMethodsJSON: `["paypal","upi","future_wallet_v2"]`}
	if err := s.db.Create(&account).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Create(&SunnySession{AccountID: account.ID, Email: account.Email, AccessToken: account.AccessToken}).Error; err != nil {
		t.Fatal(err)
	}

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/sunny/sessions?payment_methods=paypal,card", nil)
	s.sunnySessions(recorder, request, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var payload struct {
		Items                []map[string]any `json:"items"`
		Total                int              `json:"total"`
		PaymentMethodOptions []string         `json:"payment_method_options"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Total != 1 || len(payload.Items) != 1 || payload.Items[0]["email"] != "session@example.com" {
		t.Fatalf("unexpected AND filter result: %#v", payload)
	}
	if !containsString(payload.PaymentMethodOptions, "upi") || !containsString(payload.PaymentMethodOptions, "card") || !containsString(payload.PaymentMethodOptions, "future_wallet_v2") {
		t.Fatalf("dynamic payment method options=%v", payload.PaymentMethodOptions)
	}
}

func TestSunnySessionPaymentProbeUnknownFilterUsesDedicatedProbeTimestamp(t *testing.T) {
	s := newSunnySessionTestServer(t)
	now := time.Now()
	if err := s.db.Model(&SunnyAccount{}).Where("email = ?", "session@example.com").Updates(map[string]any{
		"payment_methods_json":       `[]`,
		"payment_probe_methods_json": `[]`,
		"payment_probed_at":          now,
	}).Error; err != nil {
		t.Fatal(err)
	}
	mailbox := SunnyMailbox{Email: "unchecked@example.com", Status: "已注册", AccountType: "free", Enabled: true}
	if err := s.db.Create(&mailbox).Error; err != nil {
		t.Fatal(err)
	}
	account := SunnyAccount{MailboxID: mailbox.ID, Email: mailbox.Email, Status: "registered", AccountType: "free", AccessToken: "token"}
	if err := s.db.Create(&account).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.db.Create(&SunnySession{AccountID: account.ID, Email: account.Email, AccessToken: account.AccessToken}).Error; err != nil {
		t.Fatal(err)
	}

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/sunny/sessions?payment_probe_status=unknown", nil)
	s.sunnySessions(recorder, request, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var payload struct {
		Items []map[string]any `json:"items"`
		Total int              `json:"total"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Total != 1 || len(payload.Items) != 1 || payload.Items[0]["email"] != "unchecked@example.com" {
		t.Fatalf("unexpected unknown probe filter result: %#v", payload)
	}
}

func TestSunnyPaymentProbeDeduplicatesEvidenceAndAliases(t *testing.T) {
	p := sunnyConfirmedPaymentProbe("PH", "GCash", "gcash_wallet", "GCash", "future.wallet-V3")
	p.EvidenceSources = []string{"custom_checkout", "checkout_response"}
	p.MethodResults = map[string]sunnyPaymentMethodResult{
		"GCash":            {EvidenceSources: []string{"custom_checkout", "custom_checkout"}},
		"gcash_wallet":     {EvidenceSources: []string{"checkout_response", "custom_checkout"}},
		"future.wallet-V3": {EvidenceSources: []string{"custom_checkout"}},
		"withdrawn":        {Classification: "unknown", EvidenceSources: []string{"checkout_response"}},
	}
	p.classify("PH")
	row := p.MethodResults["gcash"]
	if strings.Join(p.Methods, ",") != "gcash,future_wallet_v3" || strings.Join(row.RawMethods, ",") != "GCash,gcash_wallet" || strings.Join(row.EvidenceSources, ",") != "checkout_response,custom_checkout" || p.MethodResults["withdrawn"].Available != nil {
		t.Fatalf("unexpected alias evidence: %#v", p)
	}
	empty := sunnyConfirmedPaymentProbe("VN")
	empty.Decision = "payment_method_inventory_available"
	empty.classify("VN")
	if empty.Conclusive || empty.Decision != "payment_method_inventory_empty" {
		t.Fatalf("empty list: %#v", empty)
	}
}

func TestSunnyPaymentProbeMixedTaskRetainsOnlyConfirmedMethods(t *testing.T) {
	s := newSunnySessionTestServer(t)
	var session SunnySession
	if err := s.db.Where("email = ?", "session@example.com").First(&session).Error; err != nil {
		t.Fatal(err)
	}
	for _, country := range []string{"JP", "PL", "VN"} {
		if err := s.db.Create(&SunnyProxy{Address: "http://" + country + ".example:8080", Country: country, PurposeTags: sunnyProxyPurposePayment, Status: "enabled", Enabled: true}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := s.db.Model(&SunnyAccount{}).Where("email = ?", session.Email).Updates(map[string]any{
		"payment_probed_at": time.Now(), "payment_probe_results_json": `{"VN":{"methods":["momo"]},"GB":{"methods":["paypal"]}}`,
		"payment_probe_methods_json": `["momo","paypal"]`, "payment_methods_json": `["momo","paypal"]`,
	}).Error; err != nil {
		t.Fatal(err)
	}
	checkFilter := func(method string, want int) {
		t.Helper()
		recorder := httptest.NewRecorder()
		s.sunnySessions(recorder, httptest.NewRequest(http.MethodGet, "/api/sunny/sessions?payment_methods="+method, nil), nil)
		body := jsonMap(recorder.Body.String())
		if recorder.Code != 200 || intValue(body["total"], -1) != want || containsString(stringSlice(body["payment_method_options"]), method) != (want > 0) {
			t.Fatalf("filter %s: %s", method, recorder.Body.String())
		}
	}
	checkFilter("paypal", 0)
	previousProbe := sunnyProbePaymentMethods
	sunnyProbePaymentMethods = func(ctx context.Context, _ string, country string, _ string, _ string) sunnyPaymentProbeResponse {
		if ctx.Value(sunnyPaymentPromotionContextKey{}) != false {
			t.Error("trial should be off by default")
		}
		switch country {
		case "JP":
			return sunnyConfirmedPaymentProbe("JP", "card", "future.wallet:v2")
		case "VN":
			return sunnyConfirmedPaymentProbe("VN")
		default:
			return sunnyPaymentProbeResponse{HTTP: 401, ErrorStage: "stripe_init", Error: "provider error"}
		}
	}
	t.Cleanup(func() { sunnyProbePaymentMethods = previousProbe })
	task, err := s.createSunnyPaymentProbeTask(map[string]any{"session_ids": []uint{session.ID}, "countries": []string{"JP", "PL", "VN"}})
	if err != nil {
		t.Fatal(err)
	}
	s.executeSunnyPaymentProbeTask(&task, jsonMap(task.PayloadJSON))
	result := jsonMap(task.ResultJSON)
	if task.SuccessCount != 1 || task.ErrorCount != 0 || intValue(result["partial"], 0) != 1 || intValue(result["detected"], -1) != 0 {
		t.Fatalf("task: %s", task.ResultJSON)
	}
	item := result["items"].([]any)[0].(map[string]any)
	for _, k := range []string{"eligible_countries", "unknown_countries", "failed_countries"} {
		if intValue(item[k], 0) != 1 {
			t.Fatalf("%s: %s", k, task.ResultJSON)
		}
	}
	var account SunnyAccount
	if err := s.db.Where("email = ?", session.Email).First(&account).Error; err != nil {
		t.Fatal(err)
	}
	countries := jsonMap(account.PaymentProbeResultsJSON)
	if account.PaymentProbeMethodsJSON != `["card","future_wallet_v2"]` || strings.Join(stringSlice(countries["VN"].(map[string]any)["previous_methods"]), ",") != "momo" || countries["GB"] == nil {
		t.Fatalf("stored countries: %#v", countries)
	}
	checkFilter("paypal", 0)
	checkFilter("momo", 0)
	checkFilter("future_wallet_v2", 1)
	if err := s.db.First(&session, session.ID).Error; err != nil || session.AccessTokenStatus == "invalid" {
		t.Fatalf("provider error marked token invalid: %v", err)
	}
}

func TestSunnyNativePaymentSnapshotSkipsSavedAndUnavailable(t *testing.T) {
	data := jsonMap(`{"checkoutSession":{
        "orderedPaymentMethodTypes":["card","direct_card","direct.card","disabled_card","future.wallet-V3"],
        "paymentMethodSpecs":[{"type":"card","enabled":false},{"type":"link","id":"pm_saved"}],
        "customPaymentMethods":[{"type":"wallet", "provider":{"name":"MoMo"}}],
        "customer":{"payment_methods":["personal"]},"history":{"payment_methods":["paypal"]}
    }}`)
	methods, explicit := sunnyNativePaymentSnapshot(data)
	if !explicit || strings.Join(normalizeSunnyPaymentMethods(methods), ",") != "momo,future_wallet_v3" {
		t.Fatalf("methods %#v", methods)
	}
	methods, explicit = sunnyNativePaymentSnapshot(jsonMap(`{"payment_methods":[],"checkout":{"payment_method_types":["card"]}}`))
	if !explicit || len(methods) > 0 {
		t.Fatalf("empty inventory ignored: %#v", methods)
	}
}

func TestSunnyPaymentNativeRequiresStableExit(t *testing.T) {
	for _, tc := range []struct{ after, want string }{{"JP", sunnyPaymentEligible}, {"US", sunnyPaymentEgressDeny}, {"", sunnyPaymentUnknown}} {
		t.Run(tc.want, func(t *testing.T) {
			created, measured := 0, 0
			client := &http.Client{Transport: sunnyPaymentRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				body := ""
				switch {
				case req.URL.Path == "/cdn-cgi/trace" || req.URL.Path == "/country":
					if req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" {
						t.Fatal("credential on exit check")
					}
					measured++
					body = "loc=" + tc.after
					if measured == 1 {
						body = "loc=JP"
					}
				case req.Method == http.MethodPost:
					created++
					var input map[string]any
					if err := json.NewDecoder(req.Body).Decode(&input); err != nil || input["promo_campaign"] != nil {
						t.Fatalf("non-promo Checkout: %v %v", input, err)
					}
					body = `{"checkout_session_id":"oaics_1234567890abcdef"}`
				default:
					body = `{"ordered_payment_method_types":["card","future.wallet-V3"],"total_summary":{"due":2800},"currency":"jpy"}`
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
			})}
			p := probeSunnyPaymentNative(context.Background(), client, "example", "JP", "JPY", false)
			p.classify("JP")
			if p.Classification != tc.want || created != 1 || measured < 2 || (len(p.Methods) > 0) != (tc.want == sunnyPaymentEligible) || p.AmountMinor == nil || *p.AmountMinor != 2800 {
				t.Fatalf("probe=%#v", p)
			}
		})
	}
}

func TestSunnyPaymentProbeRejectsUnknownCurrencyWithoutCreatingCheckout(t *testing.T) {
	previousProbe := sunnyProbePaymentMethods
	sunnyProbePaymentMethods = func(context.Context, string, string, string, string) sunnyPaymentProbeResponse {
		t.Fatal("created checkout for an unmapped currency")
		return sunnyPaymentProbeResponse{}
	}
	t.Cleanup(func() { sunnyProbePaymentMethods = previousProbe })
	p := (&Server{}).probeSunnyPaymentCountry(sunnyPaymentProbeCandidate{}, "AQ", []SunnyProxy{{Address: "http://unused.example"}})
	if p.Classification != sunnyPaymentUnknown || p.Decision != "currency_unknown" || p.Attempts != 0 {
		t.Fatalf("probe=%#v", p)
	}
}

func TestSunnyPaymentProbeDoesNotRecreateCheckoutOnInterruptedWorkerResponse(t *testing.T) {
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		conn.Close()
	}))
	defer worker.Close()
	t.Setenv("PYTHON_WORKER_URL", worker.URL)
	p, handled := probeSunnyPaymentMethodsViaWorker(context.Background(), "test-token", "VN", "VND", "http://vn.example", false)
	if !handled || p.ErrorStage != "worker" || p.Retryable || p.Decision != "worker_response_invalid" {
		t.Fatalf("ambiguous delivery must not be retried: %#v", p)
	}
}

func TestSunnyPaymentProbeDoesNotInvalidateAcceptedSession(t *testing.T) {
	s := newSunnySessionTestServer(t)
	previousProbe := sunnyProbePaymentMethods
	sunnyProbePaymentMethods = func(_ context.Context, _ string, country string, _ string, _ string) sunnyPaymentProbeResponse {
		if country == "JP" {
			return sunnyConfirmedPaymentProbe(country)
		}
		return sunnyPaymentProbeResponse{HTTP: 401, ErrorStage: "checkout", Classification: sunnyPaymentAuthInvalid}
	}
	t.Cleanup(func() { sunnyProbePaymentMethods = previousProbe })
	groups := map[string][]SunnyProxy{"JP": {{Address: "http://jp.example"}}, "VN": {{Address: "http://vn.example"}}}
	if p := s.probeSunnyPaymentAccount(sunnyPaymentProbeCandidate{}, groups); p.InvalidToken || len(p.Methods) > 0 {
		t.Fatalf("mixed auth: %#v", p)
	}
	delete(groups, "JP")
	if p := s.probeSunnyPaymentAccount(sunnyPaymentProbeCandidate{}, groups); !p.InvalidToken {
		t.Fatalf("missing checkout authentication failure: %#v", p)
	}
}

func TestSunnyPaymentNativeRejectsConflictingSession(t *testing.T) {
	for _, tc := range []struct{ detail, decision string }{
		{`{"checkout_session_id":"oaics_elsewhere"}`, "checkout_session_mismatch"},
		{`{"livemode":false}`, "non_live_checkout"},
		{`{"status":"expired"}`, "checkout_inactive"},
		{`{"billingDetails":{"country":"PH"}}`, "billing_country_mismatch"},
		{`{"billingDetails":{"currency":"VND"},"currency":"USD"}`, "billing_currency_mismatch"},
	} {
		t.Run(tc.decision, func(t *testing.T) {
			client := &http.Client{Transport: sunnyPaymentRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				body := tc.detail
				if req.URL.Path == "/cdn-cgi/trace" {
					body = "loc=VN"
				} else if req.Method == http.MethodPost {
					body = `{"checkout_session_id":"oaics_1234567890abcdef", "payment_method_types":["card"]}`
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
			})}
			p := probeSunnyPaymentNative(context.Background(), client, "example", "VN", "VND", false)
			p.classify("VN")
			if p.Conclusive || len(p.Methods) > 0 || p.Decision != tc.decision || p.Classification != sunnyPaymentUnknown {
				t.Fatalf("unexpected probe: %#v", p)
			}
		})
	}
}
