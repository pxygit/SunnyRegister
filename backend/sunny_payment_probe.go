package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
)

const sunnyPaymentProbeTaskType = "sunny_account_payment_probe"

type sunnyPaymentPromotionContextKey struct{}

type sunnyPaymentProbeCandidate struct {
	SessionID   uint
	AccountID   uint
	Email       string
	AccessToken string
	DeviceID    string
	SkipReason  string
	Error       string
}

type sunnyPaymentCountryProbe struct {
	sunnyPaymentProbeResponse
	Country  string
	ProxyID  uint
	Attempts int
}

type sunnyPaymentAccountProbe struct {
	Candidate    sunnyPaymentProbeCandidate
	Methods      []string
	Countries    map[string]any
	Errors       []string
	InvalidToken bool
	TrafficBytes int64
}

type sunnyPaymentMethodResult struct {
	Available       *bool    `json:"available"`
	Classification  string   `json:"classification"`
	Conclusive      bool     `json:"conclusive"`
	EvidenceSources []string `json:"evidence_sources"`
	RawMethods      []string `json:"raw_methods,omitempty"`
}

type sunnyPaymentProbeResponse struct {
	Methods         []string                            `json:"payment_methods"`
	MethodResults   map[string]sunnyPaymentMethodResult `json:"method_results"`
	Classification  string                              `json:"classification"`
	Decision        string                              `json:"decision"`
	Conclusive      bool                                `json:"conclusive"`
	CheckoutKind    string                              `json:"checkout_kind"`
	ProcessorEntity string                              `json:"processor_entity"`
	AmountMinor     *int64                              `json:"amount_minor"`
	Currency        string                              `json:"currency"`
	BillingCountry  string                              `json:"billing_country"`
	BillingCurrency string                              `json:"billing_currency"`
	EvidenceSources []string                            `json:"evidence_sources"`
	EgressCountry   string                              `json:"egress_country"`
	EgressVerified  bool                                `json:"egress_verified"`
	EgressSource    string                              `json:"egress_evidence_source"`
	ErrorStage      string                              `json:"error_stage"`
	Retryable       bool                                `json:"retryable"`
	HTTP            int                                 `json:"http"`
	Error           string                              `json:"error"`
	InvalidToken    bool                                `json:"-"`
	TrafficBytes    int64                               `json:"-"`
}

const (
	sunnyPaymentEligible    = "eligible"
	sunnyPaymentUnknown     = "unknown"
	sunnyPaymentAuthInvalid = "auth_invalid"
	sunnyPaymentEgressDeny  = "egress_denied"
	sunnyPaymentProbeFail   = "probe_failed"
)

type sunnyPaymentDeviceContextKey struct{}

var sunnyProbePaymentMethods = probeSunnyPaymentMethods

func sunnyPaymentInstrumentID(value string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	for _, prefix := range []string{"pm_", "src_", "cus_", "cs_", "seti_", "pi_"} {
		if strings.HasPrefix(value, prefix) {
			return true
		}
	}
	return false
}

func normalizeSunnyPaymentMethod(value string) string {
	method := strings.ToLower(strings.TrimSpace(value))
	if len([]rune(method)) > 128 {
		return ""
	}
	// Keep future provider identifiers instead of dropping them just because
	// they use a separator not known by today's alias table.
	method = strings.Map(func(char rune) rune {
		if unicode.IsLetter(char) || unicode.IsDigit(char) || char == '_' {
			return char
		}
		return '_'
	}, method)
	method = strings.Trim(method, "_")
	method = strings.TrimPrefix(method, "cpmt_")
	method = strings.TrimPrefix(method, "payment_method_")
	if method == "" || sunnyPaymentInstrumentID(method) || method == "custom" || method == "wallet" || method == "payment_method" || strings.IndexFunc(method, unicode.IsLetter) == -1 {
		return ""
	}
	aliases := map[string]string{
		"credit_card": "card", "direct_card": "card", "card_payment": "card", "cards": "card",
		"go_pay_wallet": "gopay", "gopay_wallet": "gopay", "paypal_express": "paypal",
		"gcash_wallet": "gcash", "kakao": "kakao_pay", "kakaopay": "kakao_pay",
		"nice_pay": "nicepay", "ideal_bank": "ideal", "momo_wallet": "momo",
		"twint_wallet": "twint", "pix_qr": "pix", "upi_collect": "upi", "go_pay": "gopay",
		"pay_now": "paynow", "grab_pay": "grabpay", "prompt_pay": "promptpay",
		"pay_pay": "paypay", "przelewy24": "p24", "mbway": "mb_way",
	}
	if canonical := aliases[method]; canonical != "" {
		method = canonical
	}
	return method
}

func normalizeSunnyPaymentMethods(values []string) []string {
	seen := map[string]bool{}
	methods := make([]string, 0, len(values))
	for _, value := range values {
		method := normalizeSunnyPaymentMethod(value)
		if method != "" && !seen[method] {
			seen[method] = true
			methods = append(methods, method)
		}
	}
	priority := map[string]int{
		"paypal": 0, "card": 1, "link": 2, "gcash": 3, "gopay": 4,
		"kakao_pay": 5, "nicepay": 6, "ideal": 7, "momo": 8, "twint": 9,
		"pix": 10, "upi": 11, "paynow": 12, "grabpay": 13, "fpx": 14,
		"promptpay": 15, "paypay": 16, "konbini": 17, "boleto": 18,
		"blik": 19, "p24": 20, "mb_way": 21,
	}
	sort.Slice(methods, func(i, j int) bool {
		left, leftKnown := priority[methods[i]]
		right, rightKnown := priority[methods[j]]
		if leftKnown != rightKnown {
			return leftKnown
		}
		if leftKnown {
			return left < right
		}
		return methods[i] < methods[j]
	})
	return methods
}

func sortedPaymentValues(values []string) []string {
	values = compactStrings(values...)
	sort.Strings(values)
	return slices.Compact(values)
}

// The Checkout creation response alone is not a Stripe inventory. Only
// accept sources that correspond to the actual live session type.
func (p *sunnyPaymentProbeResponse) publishedSources(sources []string) []string {
	valid := make([]string, 0, len(sources))
	for _, source := range sources {
		if !slices.Contains(p.EvidenceSources, source) {
			continue
		}
		if (p.CheckoutKind == "oaics" && (source == "custom_checkout" || source == "checkout_response")) ||
			(p.CheckoutKind == "cs_live" && (source == "stripe_init" || source == "stripe_elements")) {
			valid = append(valid, source)
		}
	}
	return sortedPaymentValues(valid)
}

// Never treat HTTP success, a test session or a proxy label as eligibility.
func (p *sunnyPaymentProbeResponse) classify(country string) {
	p.EgressCountry = strings.ToUpper(strings.TrimSpace(p.EgressCountry))
	p.BillingCountry = strings.ToUpper(strings.TrimSpace(p.BillingCountry))
	p.Currency = strings.ToUpper(strings.TrimSpace(p.Currency))
	p.BillingCurrency = strings.ToUpper(strings.TrimSpace(p.BillingCurrency))
	p.CheckoutKind = normalizeSunnyCheckoutKind(p.CheckoutKind)
	p.Error = sanitizePersistedString(strings.TrimSpace(p.Error))
	p.EgressVerified = p.EgressVerified && sunnyProxyCountryCodes[p.EgressCountry]
	p.InvalidToken = p.HTTP == http.StatusUnauthorized && p.ErrorStage == "checkout"
	expectedCurrency := fallback(p.BillingCurrency, checkoutCountryCurrency[country])
	original := p.MethodResults
	published := p.publishedSources(p.EvidenceSources)
	reported := make([]string, 0, len(p.Methods))
	if original == nil {
		original = map[string]sunnyPaymentMethodResult{}
	}
	hasDetails := len(original) > 0
	for _, raw := range p.Methods {
		detail, present := original[raw]
		if !present && !hasDetails {
			detail.EvidenceSources = published
			original[raw] = detail
		}
		if (detail.Available != nil && !*detail.Available) ||
			(detail.Classification != "" && (detail.Classification != sunnyPaymentEligible || !detail.Conclusive)) ||
			len(p.publishedSources(detail.EvidenceSources)) == 0 {
			continue
		}
		reported = append(reported, raw)
	}
	methods := normalizeSunnyPaymentMethods(reported)
	if p.Decision == "payment_method_inventory_available" {
		p.Decision = "" // Recompute after checking each method and the route.
	}
	switch {
	case p.InvalidToken:
		p.Classification, p.Decision, p.Retryable = sunnyPaymentAuthInvalid, "access_token_invalid", false
		p.Error = fallback(p.Error, "Access Token 无效或已过期")
	case p.Classification == sunnyPaymentEgressDeny || (p.EgressVerified && p.EgressCountry != country):
		p.Classification, p.Decision, p.Retryable = sunnyPaymentEgressDeny, fallback(p.Decision, "proxy_country_mismatch"), true
		p.Error = fallback(p.Error, fmt.Sprintf("代理出口 %s 与目标国家 %s 不符", p.EgressCountry, country))
	case p.Classification == sunnyPaymentUnknown && p.Error == "" && p.HTTP == 0 && p.ErrorStage != "":
		p.Decision = fallback(p.Decision, "egress_unverified")
	case p.HTTP < 200 || p.HTTP >= 300 || p.Error != "" || p.Classification == sunnyPaymentProbeFail || p.Classification == sunnyPaymentAuthInvalid:
		if p.Classification == "" {
			p.Retryable = p.HTTP == 0 || p.HTTP == 408 || p.HTTP == 429 || p.HTTP >= 500
		}
		p.Classification, p.Decision = sunnyPaymentProbeFail, fallback(p.Decision, "checkout_failed")
		p.Error = fallback(p.Error, fmt.Sprintf("支付探测失败（HTTP %d）", p.HTTP))
	case !p.EgressVerified:
		p.Classification, p.Decision = sunnyPaymentUnknown, "egress_unverified"
	case p.BillingCountry != "" && p.BillingCountry != country:
		p.Classification, p.Decision = sunnyPaymentUnknown, "billing_country_mismatch"
	case p.Currency != "" && expectedCurrency != "" && p.Currency != expectedCurrency:
		p.Classification, p.Decision = sunnyPaymentUnknown, "billing_currency_mismatch"
	case p.CheckoutKind != "oaics" && p.CheckoutKind != "cs_live":
		p.Classification, p.Decision = sunnyPaymentUnknown, "non_live_checkout"
	case len(published) == 0:
		p.Classification, p.Decision = sunnyPaymentUnknown, fallback(p.Decision, "payment_method_inventory_missing")
	case len(methods) == 0:
		p.Classification, p.Decision = sunnyPaymentUnknown, fallback(p.Decision, "payment_method_inventory_empty")
	case p.Classification != sunnyPaymentEligible || !p.Conclusive || p.Decision != "":
		p.Classification, p.Decision = sunnyPaymentUnknown, fallback(p.Decision, "payment_method_inventory_unconfirmed")
	default:
		p.Decision = "payment_method_inventory_available"
	}
	p.Conclusive = p.Classification == sunnyPaymentEligible
	p.Methods = []string{}
	if p.Conclusive {
		p.Methods = methods
		p.Retryable = false
	}
	// Keep the exact provider names alongside their filter keys. When aliases
	// collapse, withdrawn entries cannot contribute to the current evidence.
	p.MethodResults = make(map[string]sunnyPaymentMethodResult, len(original))
	for raw, evidence := range original {
		name := normalizeSunnyPaymentMethod(raw)
		if name == "" {
			continue
		}
		active := slices.Contains(p.Methods, name)
		if active && !slices.Contains(reported, raw) {
			continue
		}
		row := p.MethodResults[name]
		row.RawMethods = append(row.RawMethods, raw)
		row.EvidenceSources = append(row.EvidenceSources, evidence.EvidenceSources...)
		row.Classification = sunnyPaymentUnknown
		if active {
			available := true
			row.Classification, row.Conclusive, row.Available = sunnyPaymentEligible, true, &available
		}
		p.MethodResults[name] = row
	}
	for name, row := range p.MethodResults {
		row.RawMethods = sortedPaymentValues(row.RawMethods)
		row.EvidenceSources = sortedPaymentValues(row.EvidenceSources)
		p.MethodResults[name] = row
	}
}

func normalizeSunnyPaymentMethodFilter(value string) []string {
	return normalizeSunnyPaymentMethods(strings.FieldsFunc(value, func(char rune) bool {
		return char == ',' || char == ';' || char == '|'
	}))
}

func normalizeSunnyPaymentProbeFilter(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "unknown", "unchecked", "not_checked", "未检测":
		return "unknown"
	default:
		return ""
	}
}

func normalizeSunnyLoginSecretFilter(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "present", "has", "1", "true", "有", "有ls":
		return "present"
	case "missing", "none", "0", "false", "无", "无ls":
		return "missing"
	default:
		return ""
	}
}

func sunnyHasAllPaymentMethods(value any, required []string) bool {
	if len(required) == 0 {
		return true
	}
	available := map[string]bool{}
	if methods, ok := value.([]string); ok {
		for _, method := range normalizeSunnyPaymentMethods(methods) {
			available[method] = true
		}
	} else if methods, ok := value.([]any); ok {
		for _, method := range methods {
			available[normalizeSunnyPaymentMethod(text(method))] = true
		}
	}
	for _, method := range required {
		if !available[method] {
			return false
		}
	}
	return true
}

func probeSunnyPaymentMethods(ctx context.Context, accessToken, country, currency, proxyURL string) sunnyPaymentProbeResponse {
	promotion, _ := ctx.Value(sunnyPaymentPromotionContextKey{}).(bool)
	proxy, err := url.Parse(proxyURL)
	if err != nil || proxy.Hostname() == "" || !containsString([]string{"http", "https", "socks5", "socks5h"}, proxy.Scheme) {
		return sunnyPaymentProbeResponse{Classification: sunnyPaymentProbeFail, Decision: "invalid_proxy", ErrorStage: "configuration", Error: "支付代理地址无效", Retryable: true}
	}
	if result, ok := probeSunnyPaymentMethodsViaWorker(ctx, accessToken, country, currency, proxyURL, promotion); ok {
		return result
	}
	client := sunnyCommerceHTTPClientWithMeter(sunnyTrafficMeterFromContext(ctx), proxyURL)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	defer client.CloseIdleConnections()
	return probeSunnyPaymentNative(ctx, client, accessToken, country, currency, promotion)
}

func probeSunnyPaymentMethodsViaWorker(ctx context.Context, accessToken, country, currency, proxyURL string, useTrialPromotion bool) (sunnyPaymentProbeResponse, bool) {
	result := sunnyPaymentProbeResponse{}
	workerURL := strings.TrimRight(strings.TrimSpace(os.Getenv("PYTHON_WORKER_URL")), "/")
	if workerURL == "" {
		workerURL = "http://127.0.0.1:8765"
	}
	deviceID, _ := ctx.Value(sunnyPaymentDeviceContextKey{}).(string)
	body, _ := json.Marshal(map[string]any{
		"access_token": accessToken, "proxy_url": proxyURL, "country": country, "currency": currency,
		"use_trial_promotion": useTrialPromotion, "device_id": deviceID,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, workerURL+"/probe-payment-methods", bytes.NewReader(body))
	if err != nil {
		return result, false
	}
	req.Header.Set("Content-Type", "application/json")
	if token := secretValue("PYTHON_WORKER_TOKEN", "PYTHON_WORKER_TOKEN_FILE"); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	client := &http.Client{Timeout: 100 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		// Do not create a second Checkout after a worker timeout or cancellation.
		if ctx.Err() != nil || os.IsTimeout(err) {
			return sunnyPaymentProbeResponse{Classification: sunnyPaymentProbeFail, ErrorStage: "worker", Decision: "worker_timeout", Error: "支付探测服务超时或任务已取消"}, true
		}
		// Fall back only when the worker connection was never established.
		// A response cut off after delivery might already have created a session.
		var networkError *net.OpError
		if errors.As(err, &networkError) && networkError.Op == "dial" {
			return result, false
		}
		return sunnyPaymentProbeResponse{Classification: sunnyPaymentProbeFail, Decision: "worker_response_invalid", ErrorStage: "worker", Error: "支付探测服务连接中断"}, true
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return result, false
	}
	var payload struct {
		Checkout *sunnyPaymentProbeResponse `json:"checkout"`
		Traffic  struct {
			TotalBytes int64 `json:"total_bytes"`
		} `json:"traffic"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 256<<10)).Decode(&payload) != nil || payload.Checkout == nil {
		return sunnyPaymentProbeResponse{Classification: sunnyPaymentProbeFail, Decision: "worker_response_invalid", ErrorStage: "worker", Error: fmt.Sprintf("支付探测服务响应异常（HTTP %d）", resp.StatusCode)}, true
	}
	result = *payload.Checkout
	result.TrafficBytes = payload.Traffic.TotalBytes
	return result, true
}

func (s *Server) sunnyPaymentProbeConcurrency() int {
	return s.sunnyConfiguredConcurrency("payment_probe_concurrency", "SUNNY_PAYMENT_PROBE_CONCURRENCY")
}

func (s *Server) sunnyPaymentCountryConcurrency() int {
	return s.sunnyConfiguredConcurrency("payment_country_concurrency", "SUNNY_PAYMENT_PROBE_COUNTRY_CONCURRENCY")
}

func (s *Server) sunnyPaymentProbeCandidates(ids []uint) ([]sunnyPaymentProbeCandidate, error) {
	if len(ids) == 0 {
		return nil, fmt.Errorf("请选择需要探测支付方式的账户")
	}
	var sessions []SunnySession
	if err := s.db.Where("id IN ?", ids).Order("id asc").Find(&sessions).Error; err != nil {
		return nil, err
	}
	accounts, _ := s.sunnySessionSidecars(sessions)
	candidates := make([]sunnyPaymentProbeCandidate, 0, len(sessions))
	for _, session := range sessions {
		account := accounts[sunnyEmailKey(session.Email)]
		candidate := sunnyPaymentProbeCandidate{
			SessionID: session.ID, AccountID: firstUint(session.AccountID, account.ID), Email: session.Email,
			AccessToken: sunnyPreferredAccessToken(session.AccessToken, sunnyAccessTokenFromSessionJSON(session.SessionJSON), account.AccessToken),
			DeviceID:    sunnyPaymentDeviceID(session),
		}
		if strings.TrimSpace(candidate.AccessToken) == "" {
			candidate.Error = "账户缺少 Access Token"
		}
		candidates = append(candidates, candidate)
	}
	return candidates, nil
}

func (s *Server) sunnyPaymentProxyGroups() (map[string][]SunnyProxy, error) {
	var proxies []SunnyProxy
	purposeQuery := "(',' || replace(lower(coalesce(purpose_tags, '')), ' ', '') || ',') LIKE ?"
	if err := s.db.Where("status = ? AND enabled = ?", "enabled", true).
		Where(purposeQuery, "%,"+sunnyProxyPurposePayment+",%").Order("id asc").Find(&proxies).Error; err != nil {
		return nil, err
	}
	groups := map[string][]SunnyProxy{}
	for _, proxy := range proxies {
		country, err := normalizeSunnyProxyCountry(proxy.Country)
		if err == nil {
			groups[country] = append(groups[country], proxy)
		}
	}
	if len(groups) == 0 {
		return nil, fmt.Errorf("请先为支付探测用途配置至少一个已启用且国家代码有效的代理")
	}
	return groups, nil
}

func sunnyPaymentProbeCountryList(groups map[string][]SunnyProxy) []string {
	countries := make([]string, 0, len(groups))
	for country := range groups {
		countries = append(countries, country)
	}
	sort.Strings(countries)
	return countries
}

func selectSunnyPaymentProxyGroups(groups map[string][]SunnyProxy, requested []string) (map[string][]SunnyProxy, []string, error) {
	if requested == nil {
		countries := sunnyPaymentProbeCountryList(groups)
		return groups, countries, nil
	}
	selected := map[string][]SunnyProxy{}
	seen := map[string]bool{}
	for _, value := range requested {
		country, err := normalizeSunnyProxyCountry(value)
		if err != nil {
			return nil, nil, err
		}
		if seen[country] {
			continue
		}
		proxies := groups[country]
		if len(proxies) == 0 {
			return nil, nil, fmt.Errorf("国家 %s 没有已启用的支付探测代理", country)
		}
		seen[country] = true
		selected[country] = proxies
	}
	if len(selected) == 0 {
		return nil, nil, fmt.Errorf("请至少选择一个支付探测国家")
	}
	countries := sunnyPaymentProbeCountryList(selected)
	return selected, countries, nil
}

func (s *Server) activeSunnyPaymentProbeSessionIDs() (map[uint]bool, error) {
	var tasks []Task
	if err := s.db.Where("type = ? AND status NOT IN ?", sunnyPaymentProbeTaskType, []string{TaskSucceeded, TaskFailed, TaskInterrupted, TaskCancelled}).Find(&tasks).Error; err != nil {
		return nil, err
	}
	active := map[uint]bool{}
	for _, task := range tasks {
		payload := jsonMap(task.PayloadJSON)
		skipped := map[uint]bool{}
		for _, id := range uintSlice(payload["skip_session_ids"]) {
			skipped[id] = true
		}
		for _, id := range uintSlice(payload["session_ids"]) {
			if !skipped[id] {
				active[id] = true
			}
		}
	}
	return active, nil
}

func (s *Server) createSunnyPaymentProbeTask(body map[string]any) (Task, error) {
	s.paymentProbeMu.Lock()
	defer s.paymentProbeMu.Unlock()
	ids := uintSlice(body["session_ids"])
	candidates, err := s.sunnyPaymentProbeCandidates(ids)
	if err != nil {
		return Task{}, err
	}
	if len(candidates) == 0 {
		return Task{}, fmt.Errorf("未找到需要探测支付方式的账户")
	}
	groups, err := s.sunnyPaymentProxyGroups()
	if err != nil {
		return Task{}, err
	}
	rawCountries, exists := body["countries"]
	if !exists {
		return Task{}, fmt.Errorf("请至少选择一个支付探测国家")
	}
	requestedCountries := stringSlice(rawCountries)
	_, countries, err := selectSunnyPaymentProxyGroups(groups, requestedCountries)
	if err != nil {
		return Task{}, err
	}
	active, err := s.activeSunnyPaymentProbeSessionIDs()
	if err != nil {
		return Task{}, err
	}
	skipped := make([]uint, 0)
	for _, candidate := range candidates {
		if active[candidate.SessionID] {
			skipped = append(skipped, candidate.SessionID)
		}
	}
	payload := map[string]any{"session_ids": ids, "skip_session_ids": skipped, "countries": countries, "use_trial_promotion": boolValue(body["use_trial_promotion"], false)}
	return s.createTask(sunnyPaymentProbeTaskType, "sunny", payload, len(candidates)), nil
}

func shuffledSunnyProxies(proxies []SunnyProxy) []SunnyProxy {
	shuffled := append([]SunnyProxy(nil), proxies...)
	rand.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
	return shuffled
}

func (s *Server) probeSunnyPaymentCountry(candidate sunnyPaymentProbeCandidate, country string, proxies []SunnyProxy) sunnyPaymentCountryProbe {
	return s.probeSunnyPaymentCountryContext(context.Background(), candidate, country, proxies)
}

func (s *Server) probeSunnyPaymentCountryContext(ctx context.Context, candidate sunnyPaymentProbeCandidate, country string, proxies []SunnyProxy) sunnyPaymentCountryProbe {
	result := sunnyPaymentCountryProbe{Country: country}
	currency := checkoutCountryCurrency[country]
	if currency == "" {
		result.Classification, result.Decision, result.ErrorStage = sunnyPaymentUnknown, "currency_unknown", "configuration"
		return result
	}
	for _, proxy := range shuffledSunnyProxies(proxies) {
		if ctx.Err() != nil {
			break
		}
		result.Attempts++
		probeCtx, cancel := context.WithTimeout(ctx, 105*time.Second)
		meter := &sunnyTrafficMeter{}
		probeCtx = withSunnyTrafficMeter(probeCtx, meter)
		probeCtx = context.WithValue(probeCtx, sunnyPaymentDeviceContextKey{}, candidate.DeviceID)
		probed := sunnyProbePaymentMethods(probeCtx, candidate.AccessToken, country, currency, normalizeSunnyProxyAddress(proxy.Address))
		cancel()
		probed.classify(country)
		probed.TrafficBytes += result.TrafficBytes + meter.totalBytes()
		result.sunnyPaymentProbeResponse, result.ProxyID = probed, proxy.ID
		if !probed.Retryable {
			return result
		}
	}
	if result.Attempts == 0 {
		result.Classification, result.Error = sunnyPaymentProbeFail, "该国家没有可用的支付探测代理"
	}
	return result
}

func (s *Server) probeSunnyPaymentAccount(candidate sunnyPaymentProbeCandidate, groups map[string][]SunnyProxy) sunnyPaymentAccountProbe {
	return s.probeSunnyPaymentAccountContext(context.Background(), candidate, groups)
}

func (s *Server) probeSunnyPaymentAccountContext(ctx context.Context, candidate sunnyPaymentProbeCandidate, groups map[string][]SunnyProxy) sunnyPaymentAccountProbe {
	result := sunnyPaymentAccountProbe{Candidate: candidate, Countries: map[string]any{}}
	if candidate.SkipReason != "" || candidate.Error != "" {
		return result
	}
	countries := make([]string, 0, len(groups))
	for country := range groups {
		countries = append(countries, country)
	}
	sort.Strings(countries)
	probes := streamSunnyWorkerPoolContext(ctx, countries, s.sunnyPaymentCountryConcurrency(), func(country string) sunnyPaymentCountryProbe {
		return s.probeSunnyPaymentCountryContext(ctx, candidate, country, groups[country])
	})
	checkoutAccepted := false
	for probe := range probes {
		result.TrafficBytes += probe.TrafficBytes
		detail := map[string]any{
			"methods": probe.Methods, "method_results": probe.MethodResults,
			"classification": fallback(probe.Classification, sunnyPaymentUnknown),
			"decision":       probe.Decision, "conclusive": probe.Conclusive,
			"checkout_kind":    fallback(probe.CheckoutKind, sunnyCheckoutUnknown),
			"processor_entity": probe.ProcessorEntity, "billing_country": probe.BillingCountry,
			"egress_evidence_source": probe.EgressSource, "checked_at": time.Now().UTC().Format(time.RFC3339),
			"amount_minor": probe.AmountMinor, "currency": probe.Currency, "billing_currency": probe.BillingCurrency,
			"evidence_sources": probe.EvidenceSources, "egress_country": probe.EgressCountry,
			"egress_verified": probe.EgressVerified, "error_stage": probe.ErrorStage,
			"retryable": probe.Retryable, "proxy_id": probe.ProxyID,
			"attempts": probe.Attempts, "http": probe.HTTP,
		}
		if probe.Error != "" {
			detail["error"] = probe.Error
			result.Errors = append(result.Errors, probe.Country+": "+probe.Error)
		}
		checkoutAccepted = checkoutAccepted || (probe.HTTP == http.StatusOK && probe.CheckoutKind != "" && probe.CheckoutKind != sunnyCheckoutUnknown)
		result.InvalidToken = result.InvalidToken || probe.InvalidToken
		result.Countries[probe.Country] = detail
	}
	sort.Strings(result.Errors)
	result.InvalidToken = result.InvalidToken && !checkoutAccepted
	result.Methods = sunnyConfirmedPaymentMethods(result.Countries)
	return result
}

func summarizeSunnyPaymentQualification(countries map[string]any) (string, int, int, int) {
	eligible, unknown, failed := 0, 0, 0
	for _, rawCountry := range countries {
		detail, _ := rawCountry.(map[string]any)
		switch text(detail["classification"]) {
		case sunnyPaymentEligible:
			eligible++
		case sunnyPaymentUnknown:
			unknown++
		default:
			failed++
		}
	}
	switch {
	case eligible > 0 && (unknown > 0 || failed > 0):
		return "partial", eligible, unknown, failed
	case eligible > 0:
		return sunnyPaymentEligible, eligible, unknown, failed
	case unknown > 0:
		return sunnyPaymentUnknown, eligible, unknown, failed
	default:
		return sunnyPaymentProbeFail, eligible, unknown, failed
	}
}

func sunnyPaymentSnapshotConfirmed(country string, detail map[string]any) bool {
	return text(detail["error"]) == "" && text(detail["classification"]) == sunnyPaymentEligible &&
		boolValue(detail["conclusive"], false) && boolValue(detail["egress_verified"], false) &&
		text(detail["egress_country"]) == country && len(stringSlice(detail["methods"])) > 0
}

func sunnyConfirmedPaymentMethods(countries map[string]any) []string {
	methods := []string{}
	for country, value := range countries {
		if detail, ok := value.(map[string]any); ok && sunnyPaymentSnapshotConfirmed(country, detail) {
			methods = append(methods, stringSlice(detail["methods"])...)
		}
	}
	return normalizeSunnyPaymentMethods(methods)
}

func mergeSunnyPaymentProbeResults(existingJSON string, current map[string]any) (map[string]any, []string) {
	merged := jsonMap(existingJSON)
	for country, currentValue := range current {
		detail, _ := currentValue.(map[string]any)
		if detail == nil {
			detail = map[string]any{}
		}
		if !sunnyPaymentSnapshotConfirmed(country, detail) {
			// Legacy rows have no measured exit. Retain their methods for
			// display, without adding them to today's eligible inventory.
			if previous, ok := merged[country].(map[string]any); ok {
				prior := previous["previous_methods"]
				if sunnyPaymentSnapshotConfirmed(country, previous) || (text(previous["classification"]) == "" && len(stringSlice(previous["methods"])) > 0) {
					prior = previous["methods"]
				}
				if len(stringSlice(prior)) > 0 {
					detail["previous_methods"] = prior
				}
			}
		}
		merged[country] = detail
	}
	return merged, sunnyConfirmedPaymentMethods(merged)
}

func (s *Server) persistSunnyPaymentProbe(candidate sunnyPaymentProbeCandidate, countries map[string]any, message string, now time.Time) ([]string, error) {
	if unifiedSunnyIdentities(s.db) {
		var row struct {
			PaymentProbeResultsJSON string `gorm:"column:payment_probe_results_json"`
		}
		if err := s.db.Table("sunny_identities").Select("payment_probe_results_json").Where("session_id = ?", candidate.SessionID).Take(&row).Error; err != nil {
			return nil, err
		}
		mergedCountries, mergedMethods := mergeSunnyPaymentProbeResults(row.PaymentProbeResultsJSON, countries)
		result := s.db.Table("sunny_identities").Where("session_id = ?", candidate.SessionID).Updates(map[string]any{
			"payment_methods_json": dumpJSON(mergedMethods), "payment_probe_methods_json": dumpJSON(mergedMethods),
			"payment_probe_results_json": dumpJSON(mergedCountries), "payment_probe_error": message,
			"payment_probed_at": now, "account_updated_at": now,
		})
		return mergedMethods, result.Error
	}
	var account SunnyAccount
	query := s.db.Model(&SunnyAccount{})
	if candidate.AccountID != 0 {
		query = query.Where("id = ?", candidate.AccountID)
	} else {
		query = query.Where("email = ?", candidate.Email)
	}
	if err := query.First(&account).Error; err != nil {
		return nil, err
	}
	mergedCountries, mergedMethods := mergeSunnyPaymentProbeResults(account.PaymentProbeResultsJSON, countries)
	result := s.db.Model(&SunnyAccount{}).Where("id = ?", account.ID).Updates(map[string]any{
		"payment_methods_json": dumpJSON(mergedMethods), "payment_probe_methods_json": dumpJSON(mergedMethods),
		"payment_probe_results_json": dumpJSON(mergedCountries), "payment_probe_error": message, "payment_probed_at": now,
	})
	return mergedMethods, result.Error
}

func (s *Server) executeSunnyPaymentProbeTask(task *Task, payload map[string]any) {
	task.Status = TaskRunning
	task.StartedAt = sql.NullTime{Time: time.Now(), Valid: true}
	s.db.Save(task)
	ctx, cancel := s.taskCancellationContext(task)
	defer cancel()
	candidates, err := s.sunnyPaymentProbeCandidates(uintSlice(payload["session_ids"]))
	if err != nil {
		s.failSunnyPaymentProbeTask(task, err.Error())
		return
	}
	groups, err := s.sunnyPaymentProxyGroups()
	if err != nil {
		s.failSunnyPaymentProbeTask(task, err.Error())
		return
	}
	rawCountries, exists := payload["countries"]
	if !exists {
		s.failSunnyPaymentProbeTask(task, "请至少选择一个支付探测国家")
		return
	}
	requestedCountries := stringSlice(rawCountries)
	groups, _, err = selectSunnyPaymentProxyGroups(groups, requestedCountries)
	if err != nil {
		s.failSunnyPaymentProbeTask(task, err.Error())
		return
	}
	selectedCountries := sunnyPaymentProbeCountryList(groups)
	useTrialPromotion := boolValue(payload["use_trial_promotion"], false)
	promotionLabel := "不使用0元优惠"
	if useTrialPromotion {
		promotionLabel = "使用0元优惠"
	}
	s.appendTaskEvent(task.ID,
		fmt.Sprintf("账户支付方式探测开始：账户 %d 个，国家 %d 个（%s），%s", len(candidates), len(selectedCountries), strings.Join(selectedCountries, ", "), promotionLabel),
		"log", "info", map[string]any{
			"scope": "global", "progress_type": "payment_probe", "current": 0, "total": len(candidates),
			"countries": selectedCountries, "use_trial_promotion": useTrialPromotion,
		})
	skipped := map[uint]bool{}
	for _, id := range uintSlice(payload["skip_session_ids"]) {
		skipped[id] = true
	}
	for index := range candidates {
		if skipped[candidates[index].SessionID] {
			candidates[index].SkipReason = "已有支付方式探测任务正在执行，已跳过"
		}
	}
	result := map[string]any{"requested": len(candidates), "detected": 0, "unknown": 0, "partial": 0, "skipped": 0, "failed": 0, "items": []any{}, "use_trial_promotion": useTrialPromotion}
	items := make([]any, 0, len(candidates))
	probeCtx := context.WithValue(ctx, sunnyPaymentPromotionContextKey{}, useTrialPromotion)
	outcomes := streamSunnyWorkerPoolContext(probeCtx, candidates, s.sunnyPaymentProbeConcurrency(), func(candidate sunnyPaymentProbeCandidate) sunnyPaymentAccountProbe {
		return s.probeSunnyPaymentAccountContext(probeCtx, candidate, groups)
	})
	for outcome := range outcomes {
		if ctx.Err() != nil {
			break
		}
		now := time.Now()
		qualification, eligible, unknown, failed := summarizeSunnyPaymentQualification(outcome.Countries)
		item := map[string]any{
			"session_id": outcome.Candidate.SessionID, "email": outcome.Candidate.Email,
			"payment_methods": outcome.Methods, "countries": outcome.Countries,
			"payment_qualification": qualification, "proxy_traffic_bytes": outcome.TrafficBytes,
			"eligible_countries": eligible, "unknown_countries": unknown, "failed_countries": failed,
		}
		s.recordSunnyProxyTraffic(outcome.Candidate.SessionID, outcome.Candidate.Email, outcome.TrafficBytes)
		if outcome.Candidate.SkipReason == "" && outcome.Candidate.Error == "" {
			countries := make([]string, 0, len(outcome.Countries))
			for country := range outcome.Countries {
				countries = append(countries, country)
			}
			sort.Strings(countries)
			for _, country := range countries {
				detail, _ := outcome.Countries[country].(map[string]any)
				methods := stringSlice(detail["methods"])
				errorText := text(detail["error"])
				classification := fallback(text(detail["classification"]), sunnyPaymentUnknown)
				level := "info"
				message := fmt.Sprintf("[%s] [支付探测] %s 探测完成：%s（资格 %s，HTTP %d，代理 #%d，尝试 %d 次）", outcome.Candidate.Email, country, fallback(strings.Join(methods, ", "), "未识别支付方式"), classification, intValue(detail["http"], 0), intValue(detail["proxy_id"], 0), intValue(detail["attempts"], 0))
				if classification == sunnyPaymentUnknown {
					level = "warning"
					message = fmt.Sprintf("[%s] [支付探测] %s 未确认（%s，代理 #%d，尝试 %d 次）", outcome.Candidate.Email, country, text(detail["decision"]), intValue(detail["proxy_id"], 0), intValue(detail["attempts"], 0))
				}
				if errorText != "" {
					level = "warning"
					message = fmt.Sprintf("[%s] [支付探测] %s 探测失败：%s（代理 #%d，尝试 %d 次）", outcome.Candidate.Email, country, errorText, intValue(detail["proxy_id"], 0), intValue(detail["attempts"], 0))
				}
				s.appendAccountTaskEvent(task.ID, outcome.Candidate.Email, "payment", "payment_probe.country", message, level, map[string]any{
					"session_id": outcome.Candidate.SessionID, "country": country, "methods": methods,
					"classification": classification, "decision": detail["decision"], "egress_country": detail["egress_country"], "http": detail["http"], "proxy_id": detail["proxy_id"], "attempts": detail["attempts"], "error": errorText,
				})
			}
		}
		status := "failed"
		switch {
		case outcome.Candidate.SkipReason != "":
			status = "skipped"
			item["message"], item["payment_qualification"] = outcome.Candidate.SkipReason, "skipped"
		case outcome.Candidate.Error != "":
			item["error"] = outcome.Candidate.Error
		default:
			switch qualification {
			case sunnyPaymentEligible:
				status = "detected"
			case sunnyPaymentUnknown, "partial":
				status = qualification
			}
			message := strings.Join(outcome.Errors, "; ")
			if message != "" {
				item["error"] = message
			}
			// Task counts and methods describe only this selection, never the
			// union of other countries stored on the account.
			if _, err := s.persistSunnyPaymentProbe(outcome.Candidate, outcome.Countries, message, now); err != nil {
				status = "failed"
				item["error"] = err.Error()
			}
		}
		item["status"] = status
		result[status] = result[status].(int) + 1
		if outcome.InvalidToken {
			errorMessage := fallback(strings.Join(outcome.Errors, "; "), "Access Token 无效或已过期")
			updateSunnyIdentitySessionByID(s.db, outcome.Candidate.SessionID, map[string]any{"access_token_status": "invalid", "access_token_error": errorMessage, "access_token_checked_at": now})
		}
		items = append(items, item)
		task.ProgressCurrent++
		s.persistTaskProgress(task, intValue(result["detected"], 0)+intValue(result["partial"], 0), intValue(result["failed"], 0), now)
		progressMessage := fmt.Sprintf("[%s] [支付探测] 账户任务完成：%d/%d，结果=%s，支付方式=%s", outcome.Candidate.Email, task.ProgressCurrent, task.ProgressTotal, status, fallback(strings.Join(outcome.Methods, ", "), "-"))
		progressLevel := "info"
		if status == "failed" {
			progressLevel = "error"
		} else if status == sunnyPaymentUnknown || status == "partial" {
			progressLevel = "warning"
		}
		s.appendAccountTaskEvent(task.ID, outcome.Candidate.Email, "payment", "payment_probe.completed", progressMessage, progressLevel, map[string]any{
			"session_id": outcome.Candidate.SessionID, "status": status, "current": task.ProgressCurrent, "total": task.ProgressTotal, "methods": outcome.Methods,
		})
	}
	result["items"] = items
	if s.finishCancelledTask(task, result, "用户已停止支付探测任务") {
		return
	}
	task.Status = TaskSucceeded
	task.SuccessCount = intValue(result["detected"], 0) + intValue(result["partial"], 0)
	task.ErrorCount = intValue(result["failed"], 0)
	task.ResultJSON = dumpJSON(result)
	task.FinishedAt = sql.NullTime{Time: time.Now(), Valid: true}
	s.db.Save(task)
	s.appendTaskEvent(task.ID, "账户支付方式探测任务完成", "log", "info", result)
}

func (s *Server) failSunnyPaymentProbeTask(task *Task, message string) {
	task.Status = TaskFailed
	task.Error = message
	task.ErrorCount = task.ProgressTotal
	task.ResultJSON = dumpJSON(map[string]any{"requested": task.ProgressTotal, "detected": 0, "unknown": 0, "partial": 0, "skipped": 0, "failed": task.ProgressTotal})
	task.FinishedAt = sql.NullTime{Time: time.Now(), Valid: true}
	s.db.Save(task)
	s.appendTaskEvent(task.ID, message, "log", "error", nil)
}
