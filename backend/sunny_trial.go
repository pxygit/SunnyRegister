package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	sunnyTrialTaskType   = "sunny_account_trial_check"
	sunnyTrialUnknown    = "unknown"
	sunnyTrialEligible   = "eligible"
	sunnyTrialIneligible = "ineligible"
	sunnyCheckoutUnknown = "unknown"
)

var (
	sunnyTrialCheckEndpoint    = "https://chatgpt.com/backend-api/promo_campaign/check_coupon"
	sunnyTrialAccountsEndpoint = "https://chatgpt.com/backend-api/accounts/check/v4-2023-04-27"
	sunnyCheckoutEndpoint      = "https://chatgpt.com/backend-api/payments/checkout"
	sunnyCheckTrialOnly        = checkSunnyTrialOnly
)

type sunnyTrialProxyContextKey struct{}

type sunnyTrialCandidate struct {
	SessionID   uint
	AccountID   uint
	MailboxID   uint
	Email       string
	AccessToken string
	SkipReason  string
	Error       string
}

type sunnyTrialResult struct {
	SessionID, AccountID                 uint
	Email, TrialError, SkipReason, Error string
	InvalidToken, Retried                bool
	Offers                               trialOffers
	Checks                               []trialCheckRecord
	TrafficBytes                         int64
}

type sunnyTrialProbeResult struct {
	Eligibility  string `json:"eligibility"`
	TrialState   string `json:"state,omitempty"`
	TrialMessage string `json:"-"`
	TrialError   string `json:"error,omitempty"`
	InvalidToken bool   `json:"invalid_token,omitempty"`
	TrafficBytes int64  `json:"-"`
	HTTP         int    `json:"http,omitempty"`
	Reason       string `json:"ineligibility_reason,omitempty"`
	Redeemed     bool   `json:"redeemed,omitempty"`
	RedeemedAt   string `json:"redeemed_at,omitempty"`
	ExpiresAt    string `json:"expires_at,omitempty"`
}

// Both the worker and the native client supply the same coupon evidence.
// Transport errors and unknown states are not negative eligibility decisions.
func (p *sunnyTrialProbeResult) classify() {
	p.Eligibility = sunnyTrialUnknown
	p.TrialState = strings.ToLower(strings.TrimSpace(p.TrialState))
	p.InvalidToken = p.HTTP == http.StatusUnauthorized
	if p.HTTP != http.StatusOK || p.TrialError != "" {
		p.TrialError = fallback(p.TrialError, fmt.Sprintf("试用接口返回 HTTP %d", p.HTTP))
		return
	}
	switch {
	case p.Redeemed || p.TrialState == "redeemed" || p.TrialState == "already_redeemed":
		p.Redeemed = true
		p.Eligibility = sunnyTrialIneligible
		p.TrialMessage = "该优惠已兑换"
	case p.TrialState == "not_eligible" || p.TrialState == sunnyTrialIneligible || p.TrialState == "expired":
		p.Eligibility = sunnyTrialIneligible
		p.TrialMessage = fallback(p.Reason, "该账户没有此优惠资格")
	case p.TrialState == sunnyTrialEligible:
		p.Eligibility = sunnyTrialEligible
		p.TrialMessage = "该账户有此优惠资格"
	default:
		p.TrialError = fmt.Sprintf("试用接口返回未确认状态 %q", fallback(p.TrialState, "empty"))
	}
}

func normalizeSunnyTrialEligibility(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case sunnyTrialEligible, "true", "yes", "有0元试用", "有试用资格":
		return sunnyTrialEligible
	case sunnyTrialIneligible, "false", "no", "无0元试用", "无试用资格":
		return sunnyTrialIneligible
	default:
		return sunnyTrialUnknown
	}
}

func normalizeSunnyTrialFilter(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return ""
	}
	if value == sunnyTrialUnknown {
		return sunnyTrialUnknown
	}
	if value = normalizeSunnyTrialEligibility(value); value == sunnyTrialEligible || value == sunnyTrialIneligible {
		return value
	}
	return ""
}

func sunnyTrialEligibilityFor(accountValue, mailboxValue string) string {
	if value := normalizeSunnyTrialEligibility(accountValue); value != sunnyTrialUnknown {
		return value
	}
	return normalizeSunnyTrialEligibility(mailboxValue)
}

func sunnyManualTrialCheckedAt(eligibility string) *time.Time {
	if normalizeSunnyTrialEligibility(eligibility) == sunnyTrialUnknown {
		return nil
	}
	now := time.Now()
	return &now
}

func sunnyTrialApplies(status, plan string) bool {
	return normalizeSunnyDisplayStatus(status) == "已注册" && normalizeSunnyPlanType(plan) == "free"
}

func sunnyCommerceHTTPClient(proxyURLs ...string) *http.Client {
	return sunnyCommerceHTTPClientWithMeter(nil, proxyURLs...)
}

func sunnyCommerceHTTPClientWithMeter(meter *sunnyTrafficMeter, proxyURLs ...string) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if len(proxyURLs) > 0 {
		proxyText := strings.TrimSpace(proxyURLs[0])
		if proxyText != "" {
			if proxy, parseErr := url.Parse(proxyText); parseErr == nil && proxy.Scheme != "" && proxy.Host != "" {
				transport.Proxy = http.ProxyURL(proxy)
			}
		}
	}
	var roundTripper http.RoundTripper = transport
	if meter != nil {
		roundTripper = &sunnyTrafficTransport{base: transport, meter: meter}
	}
	return &http.Client{Timeout: 45 * time.Second, Transport: roundTripper}
}

func sunnyCommerceHeaders(req *http.Request, accessToken string) {
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(accessToken))
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	req.Header.Set("OAI-Language", "en-US")
	req.Header.Set("Referer", "https://chatgpt.com/")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/136.0.0.0 Safari/537.36")
}

func readSunnyCommerceResponse(resp *http.Response) (map[string]any, []byte, error) {
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return nil, nil, err
	}
	payload := map[string]any{}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &payload); err != nil {
			return nil, raw, fmt.Errorf("响应不是有效 JSON")
		}
	}
	return payload, raw, nil
}

func sunnyCommerceErrorMessage(payload map[string]any, raw []byte) string {
	if message := firstText(text(payload["message"]), text(payload["detail"])); message != "" {
		return message
	}
	if value, ok := payload["error"].(map[string]any); ok {
		if message := firstText(text(value["message"]), text(value["detail"])); message != "" {
			return message
		}
	}
	message := strings.TrimSpace(string(raw))
	if len(message) > 240 {
		message = message[:240]
	}
	return message
}

func trialPersonalID(ctx context.Context, client *http.Client, token string) (string, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sunnyTrialAccountsEndpoint, nil)
	if err != nil {
		return "", false, err
	}
	sunnyCommerceHeaders(req, token)
	resp, err := client.Do(req)
	if err != nil {
		return "", false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", resp.StatusCode == http.StatusUnauthorized, fmt.Errorf("读取个人账户失败 HTTP %d", resp.StatusCode)
	}
	payload, _, err := readSunnyCommerceResponse(resp)
	if err != nil {
		return "", false, err
	}
	accounts, _ := payload["accounts"].(map[string]any)
	for key, raw := range accounts {
		row, _ := raw.(map[string]any)
		if account, ok := row["account"].(map[string]any); ok {
			row = account
		}
		if text(row["structure"]) == "personal" {
			id := firstText(text(row["account_id"]), text(row["id"]), key)
			if id != "" && id != "default" {
				return id, false, nil
			}
		}
	}
	return "", false, fmt.Errorf("未找到个人账户，无法确认 Team 资格")
}

func probeSunnyTrial(ctx context.Context, client *http.Client, accessToken string) sunnyTrialProbeResult {
	result := sunnyTrialProbeResult{Eligibility: sunnyTrialUnknown}
	method := http.MethodGet
	var body io.Reader
	if strings.HasPrefix(strings.TrimSpace(sunnyTrialCheckEndpoint), "http://127.0.0.1:") || strings.HasPrefix(strings.TrimSpace(sunnyTrialCheckEndpoint), "http://localhost:") {
		method = http.MethodPost
		payload, _ := json.Marshal(map[string]string{"access_token": strings.TrimSpace(accessToken)})
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, sunnyTrialCheckEndpoint, body)
	if err != nil {
		result.TrialError = err.Error()
		return result
	}
	sunnyCommerceHeaders(req, accessToken)
	offer := sunnyTrialOffer(ctx)
	query := req.URL.Query()
	query.Set("coupon", offer)
	query.Set("is_coupon_from_query_param", "true")
	req.URL.RawQuery = query.Encode()
	if offer == sunnyFreeTeam {
		id, invalid, err := trialPersonalID(ctx, client, accessToken)
		if err != nil {
			result.InvalidToken = invalid
			result.TrialError = err.Error()
			return result
		}
		req.Header.Set("ChatGPT-Account-ID", id)
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		result.TrialError = fmt.Sprintf("连接 ChatGPT 试用接口失败: %v", err)
		return result
	}
	defer resp.Body.Close()
	result.HTTP = resp.StatusCode
	payload, _, err := readSunnyCommerceResponse(resp)
	if err != nil {
		result.TrialError = err.Error()
	} else if actual := text(payload["coupon"]); result.HTTP == http.StatusOK && actual != offer && (actual != "" || offer == sunnyFreeTeam) {
		result.TrialError = "返回的优惠条目不匹配"
	} else if result.HTTP == http.StatusOK {
		result.TrialState = firstText(payload["state"], payload["status"])
		if eligible, ok := payload["eligible"].(bool); ok && result.TrialState == "" {
			result.TrialState = sunnyTrialIneligible
			if eligible {
				result.TrialState = sunnyTrialEligible
			}
		}
		redemption, _ := payload["redemption"].(map[string]any)
		result.Redeemed, _ = redemption["redeemed"].(bool)
		result.RedeemedAt = firstText(redemption["user_redeemed_at"], redemption["redeemed_at"], redemption["workspace_redeemed_at"])
		result.ExpiresAt = text(redemption["expires_at"])
		result.Reason = text(payload["ineligibility_reason"])
	}
	result.classify()
	return result
}

func sunnyFindStringByKeys(value any, keys map[string]bool) string {
	switch node := value.(type) {
	case map[string]any:
		for key, child := range node {
			if keys[strings.ToLower(strings.TrimSpace(key))] {
				if result := strings.TrimSpace(text(child)); result != "" {
					return result
				}
			}
		}
		for _, child := range node {
			if result := sunnyFindStringByKeys(child, keys); result != "" {
				return result
			}
		}
	case []any:
		for _, child := range node {
			if result := sunnyFindStringByKeys(child, keys); result != "" {
				return result
			}
		}
	}
	return ""
}

func sunnyAppendPaymentMethods(value any, methods *[]string, seen map[string]bool) {
	appendMethod := func(raw string) {
		method := strings.ToLower(strings.TrimSpace(raw))
		if method == "" || seen[method] || len(method) > 64 {
			return
		}
		seen[method] = true
		*methods = append(*methods, method)
	}
	switch node := value.(type) {
	case string:
		appendMethod(node)
	case []any:
		for _, child := range node {
			sunnyAppendPaymentMethods(child, methods, seen)
		}
	case map[string]any:
		appendMethod(firstText(text(node["type"]), text(node["id"]), text(node["name"])))
	}
}

func sunnyPaymentMethods(value any) []string {
	methods := []string{}
	seen := map[string]bool{}
	var walk func(any)
	walk = func(node any) {
		switch current := node.(type) {
		case map[string]any:
			for key, child := range current {
				normalized := strings.ToLower(strings.TrimSpace(key))
				if normalized == "payment_method_types" || normalized == "custom_payment_methods" || normalized == "payment_methods" || normalized == "available_payment_methods" {
					sunnyAppendPaymentMethods(child, &methods, seen)
				}
				walk(child)
			}
		case []any:
			for _, child := range current {
				walk(child)
			}
		}
	}
	walk(value)
	return methods
}

func probeSunnyPaymentMethodsForCountry(ctx context.Context, client *http.Client, accessToken, country, currency string, useTrialPromotion bool) ([]string, bool, error) {
	country = strings.ToUpper(strings.TrimSpace(country))
	currency = strings.ToUpper(strings.TrimSpace(currency))
	payload := map[string]any{
		"entry_point":      "all_plans_pricing_modal",
		"plan_name":        "chatgptplusplan",
		"billing_details":  map[string]string{"country": country, "currency": currency},
		"cancel_url":       "https://chatgpt.com/",
		"checkout_ui_mode": "custom",
		"check_card_proxy": true,
	}
	if useTrialPromotion {
		payload["promo_campaign"] = map[string]any{
			"promo_campaign_id":          "plus-1-month-free",
			"is_coupon_from_query_param": true,
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sunnyCheckoutEndpoint, bytes.NewReader(body))
	if err != nil {
		return nil, false, err
	}
	sunnyCommerceHeaders(req, accessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-OpenAI-Target-Path", "/backend-api/payments/checkout")
	req.Header.Set("X-OpenAI-Target-Route", "/backend-api/payments/checkout")
	resp, err := client.Do(req)
	if err != nil {
		return nil, false, fmt.Errorf("连接 ChatGPT Checkout 接口失败: %w", err)
	}
	defer resp.Body.Close()
	payload, raw, err := readSunnyCommerceResponse(resp)
	if err != nil {
		return nil, false, fmt.Errorf("读取 ChatGPT Checkout 接口失败: %w", err)
	}
	message := sunnyCommerceErrorMessage(payload, raw)
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, true, fmt.Errorf("%s", fallback(message, "Access Token 无效或已过期"))
	}
	if resp.StatusCode != http.StatusOK {
		return nil, false, fmt.Errorf("ChatGPT Checkout 接口返回 HTTP %d: %s", resp.StatusCode, fallback(message, "无法创建 Checkout"))
	}
	return sunnyPaymentMethods(payload), false, nil
}

func probeSunnyTrialViaWorker(ctx context.Context, accessToken, proxyURL string) (sunnyTrialProbeResult, bool) {
	result := sunnyTrialProbeResult{Eligibility: sunnyTrialUnknown}
	workerURL := strings.TrimRight(strings.TrimSpace(os.Getenv("PYTHON_WORKER_URL")), "/")
	if workerURL == "" {
		workerURL = "http://127.0.0.1:8765"
	}
	offer := sunnyTrialOffer(ctx)
	body, _ := json.Marshal(map[string]string{"access_token": accessToken, "proxy_url": proxyURL, "offer": offer})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, workerURL+"/probe-trial", bytes.NewReader(body))
	if err != nil {
		return result, false
	}
	req.Header.Set("Content-Type", "application/json")
	if token := secretValue("PYTHON_WORKER_TOKEN", "PYTHON_WORKER_TOKEN_FILE"); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := (&http.Client{Timeout: 70 * time.Second}).Do(req)
	if err != nil {
		return result, false
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil || resp.StatusCode == http.StatusNotFound || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return result, false
	}
	var payload struct {
		Trial struct {
			Offer string `json:"offer"`
			sunnyTrialProbeResult
		} `json:"trial"`
		Traffic struct {
			TotalBytes int64 `json:"total_bytes"`
		} `json:"traffic"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return result, false
	}
	// An older worker ignores the new argument and would label every offer as free Plus.
	if payload.Trial.Offer != offer && !(payload.Trial.Offer == "" && offer == sunnyFreePlus) {
		return result, false
	}
	result = payload.Trial.sunnyTrialProbeResult
	result.classify()
	result.TrafficBytes = payload.Traffic.TotalBytes
	return result, true
}

func checkSunnyTrialOnly(ctx context.Context, accessToken string) sunnyTrialProbeResult {
	result := sunnyTrialProbeResult{Eligibility: sunnyTrialUnknown}
	token := strings.TrimSpace(accessToken)
	if token == "" {
		result.TrialError = "账户缺少 Access Token"
		return result
	}
	proxyURL, _ := ctx.Value(sunnyTrialProxyContextKey{}).(string)
	if workerResult, ok := probeSunnyTrialViaWorker(ctx, token, proxyURL); ok {
		sunnyTrafficMeterFromContext(ctx).addExternal(workerResult.TrafficBytes)
		return workerResult
	}
	client := sunnyCommerceHTTPClientWithMeter(sunnyTrafficMeterFromContext(ctx), proxyURL)
	return probeSunnyTrial(ctx, client, token)
}

func checkSunnyTrialEligibility(ctx context.Context, accessToken string, proxyURLs ...string) (bool, string, bool, error) {
	client := sunnyCommerceHTTPClientWithMeter(sunnyTrafficMeterFromContext(ctx), proxyURLs...)
	result := probeSunnyTrial(ctx, client, accessToken)
	if result.TrialError != "" {
		return false, result.TrialMessage, result.InvalidToken, fmt.Errorf("%s", result.TrialError)
	}
	return result.Eligibility == sunnyTrialEligible, result.TrialMessage, result.InvalidToken, nil
}

func (s *Server) sunnyTrialConcurrency() int {
	return s.sunnyConfiguredConcurrency("trial_concurrency", "SUNNY_TRIAL_CONCURRENCY")
}

func checkSunnyTrialWithRetry(ctx context.Context, accessToken string) (sunnyTrialProbeResult, bool) {
	initial := sunnyCheckTrialOnly(ctx, accessToken)
	if ctx.Err() != nil || initial.InvalidToken || normalizeSunnyTrialEligibility(initial.Eligibility) != sunnyTrialUnknown {
		return initial, false
	}
	retried := sunnyCheckTrialOnly(ctx, accessToken)
	if normalizeSunnyTrialEligibility(retried.Eligibility) == sunnyTrialUnknown && strings.TrimSpace(retried.TrialError) == "" {
		retried.TrialError = initial.TrialError
	}
	retried.InvalidToken = initial.InvalidToken || retried.InvalidToken
	return retried, true
}

// sunnyCommerceProxyGroups returns the enabled account-detection proxies grouped
// by their validated country code. The country list is intentionally derived
// from the configured pool instead of being hard-coded in the UI or API.
func (s *Server) sunnyCommerceProxyGroups() (map[string][]SunnyProxy, error) {
	var proxies []SunnyProxy
	purposeQuery := "(',' || replace(lower(coalesce(purpose_tags, '')), ' ', '') || ',') LIKE ?"
	if err := s.db.Where("status = ? AND enabled = ?", "enabled", true).
		Where(purposeQuery, "%,"+sunnyProxyPurposeCommerce+",%").Order("id asc").Find(&proxies).Error; err != nil {
		return nil, err
	}
	groups := map[string][]SunnyProxy{}
	for _, proxy := range proxies {
		country, err := normalizeSunnyProxyCountry(proxy.Country)
		if err == nil && normalizeSunnyProxyAddress(proxy.Address) != "" {
			groups[country] = append(groups[country], proxy)
		}
	}
	if len(groups) == 0 {
		return nil, fmt.Errorf("请先为账户检测用途配置至少一个已启用且国家代码有效的代理")
	}
	return groups, nil
}

func sunnyCommerceProxyCountryList(groups map[string][]SunnyProxy) []string {
	countries := make([]string, 0, len(groups))
	for country := range groups {
		countries = append(countries, country)
	}
	sort.Slice(countries, func(i, j int) bool {
		if countries[i] == "JP" {
			return countries[j] != "JP"
		}
		if countries[j] == "JP" {
			return false
		}
		return countries[i] < countries[j]
	})
	return countries
}

func selectSunnyCommerceProxyCountries(groups map[string][]SunnyProxy, requested []string) ([]string, error) {
	if requested == nil {
		return sunnyCommerceProxyCountryList(groups), nil
	}
	seen := map[string]bool{}
	selected := make([]string, 0, len(requested))
	for _, value := range requested {
		country, err := normalizeSunnyProxyCountry(value)
		if err != nil {
			return nil, err
		}
		if seen[country] {
			continue
		}
		if len(groups[country]) == 0 {
			return nil, fmt.Errorf("国家 %s 没有已启用的账户检测代理", country)
		}
		seen[country] = true
		selected = append(selected, country)
	}
	if len(selected) == 0 {
		return nil, fmt.Errorf("请至少选择一个账户检测国家")
	}
	// Keep the same predictable ordering as the country picker, with JP first.
	selectedGroups := map[string][]SunnyProxy{}
	for _, country := range selected {
		selectedGroups[country] = groups[country]
	}
	return sunnyCommerceProxyCountryList(selectedGroups), nil
}

func sunnyProxyURLFromCountryGroup(accountKey string, proxies []SunnyProxy) string {
	if len(proxies) == 0 {
		return ""
	}
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(strings.ToLower(strings.TrimSpace(accountKey))))
	return normalizeSunnyProxyAddress(proxies[int(hash.Sum32())%len(proxies)].Address)
}

func (s *Server) sunnyTrialCandidates(ids []uint) ([]sunnyTrialCandidate, error) {
	if len(ids) == 0 {
		return nil, fmt.Errorf("请选择需要检测试用资格的账户")
	}
	var sessions []SunnySession
	if err := s.db.Where("id IN ?", ids).Order("id asc").Find(&sessions).Error; err != nil {
		return nil, err
	}
	accounts, mailboxes := s.sunnySessionSidecars(sessions)
	candidates := make([]sunnyTrialCandidate, 0, len(sessions))
	for _, session := range sessions {
		account := accounts[sunnyEmailKey(session.Email)]
		item := s.serializeSunnySession(session, accounts, mailboxes)
		candidate := sunnyTrialCandidate{
			SessionID:   session.ID,
			AccountID:   firstUint(session.AccountID, account.ID),
			MailboxID:   account.MailboxID,
			Email:       session.Email,
			AccessToken: sunnyPreferredAccessToken(session.AccessToken, sunnyAccessTokenFromSessionJSON(session.SessionJSON), account.AccessToken),
		}
		if candidate.MailboxID == 0 {
			candidate.MailboxID = mailboxes[sunnyEmailKey(session.Email)].ID
		}
		if !sunnyTrialApplies(text(item["status"]), text(item["plan_type"])) {
			candidate.SkipReason = "仅已注册且套餐为 free 的账户支持试用资格检测"
		} else if strings.TrimSpace(candidate.AccessToken) == "" {
			candidate.Error = "账户缺少 Access Token"
		}
		candidates = append(candidates, candidate)
	}
	return candidates, nil
}

func (s *Server) persistSunnyTrialSidecars(candidate sunnyTrialCandidate, current trialOffers, checksFreePlus bool, checkError string, now time.Time) (trialOffers, string, error) {
	merge := func(legacy string, history trialOffers) (map[string]any, string) {
		history.merge(current)
		updates := map[string]any{"trial_country_results_json": dumpJSON(history), "trial_check_error": checkError, "trial_checked_at": now}
		// Only a free Plus check may change the legacy mailbox/checkout status.
		if checksFreePlus {
			legacy = trialState(history[sunnyFreePlus])
			updates["trial_eligibility"] = legacy
		}
		return updates, history.state(legacy)
	}
	tx := s.db.Begin()
	if tx.Error != nil {
		return nil, sunnyTrialUnknown, tx.Error
	}
	if unifiedSunnyIdentities(tx) {
		var row struct {
			TrialEligibility        string `gorm:"column:trial_eligibility"`
			TrialCountryResultsJSON string `gorm:"column:trial_country_results_json"`
		}
		if err := tx.Table("sunny_identities").Select("trial_eligibility, trial_country_results_json").Where("session_id = ?", candidate.SessionID).Take(&row).Error; err != nil {
			tx.Rollback()
			return nil, sunnyTrialUnknown, fmt.Errorf("账户 %s 不存在，试用资格未保存", candidate.Email)
		}
		history := readTrialOffers(row.TrialCountryResultsJSON)
		updates, eligibility := merge(row.TrialEligibility, history)
		updates["updated_at"], updates["account_updated_at"] = now, now
		result := tx.Table("sunny_identities").Where("session_id = ?", candidate.SessionID).Updates(updates)
		if result.Error != nil {
			tx.Rollback()
			return nil, sunnyTrialUnknown, result.Error
		}
		if result.RowsAffected != 1 {
			tx.Rollback()
			return nil, sunnyTrialUnknown, fmt.Errorf("账户 %s 不存在，试用资格未保存", candidate.Email)
		}
		if err := tx.Commit().Error; err != nil {
			return nil, sunnyTrialUnknown, err
		}
		return history, eligibility, nil
	}
	accountQuery := tx.Model(&SunnyAccount{})
	if candidate.AccountID != 0 {
		accountQuery = accountQuery.Where("id = ?", candidate.AccountID)
	} else {
		accountQuery = accountQuery.Where("lower(trim(email)) = lower(trim(?))", candidate.Email)
	}
	var account SunnyAccount
	if err := accountQuery.First(&account).Error; err != nil {
		tx.Rollback()
		return nil, sunnyTrialUnknown, fmt.Errorf("账户 %s 不存在，试用资格未保存", candidate.Email)
	}
	mailboxQuery := tx.Model(&SunnyMailbox{})
	if candidate.MailboxID != 0 {
		mailboxQuery = mailboxQuery.Where("id = ?", candidate.MailboxID)
	} else {
		mailboxQuery = mailboxQuery.Where("lower(trim(email)) = lower(trim(?))", candidate.Email)
	}
	var mailbox SunnyMailbox
	if err := mailboxQuery.First(&mailbox).Error; err != nil {
		tx.Rollback()
		return nil, sunnyTrialUnknown, fmt.Errorf("邮箱 %s 不存在，试用资格未保存", candidate.Email)
	}
	history := readTrialOffers(mailbox.TrialCountryResultsJSON, account.TrialCountryResultsJSON)
	updates, eligibility := merge(sunnyTrialEligibilityFor(account.TrialEligibility, mailbox.TrialEligibility), history)
	accountResult := tx.Model(&SunnyAccount{}).Where("id = ?", account.ID).Updates(updates)
	if accountResult.Error != nil {
		tx.Rollback()
		return nil, sunnyTrialUnknown, accountResult.Error
	}
	mailboxResult := tx.Model(&SunnyMailbox{}).Where("id = ?", mailbox.ID).Updates(updates)
	if mailboxResult.Error != nil {
		tx.Rollback()
		return nil, sunnyTrialUnknown, mailboxResult.Error
	}
	if err := tx.Commit().Error; err != nil {
		return nil, sunnyTrialUnknown, err
	}
	return history, eligibility, nil
}

func (s *Server) activeSunnyTrialSessionIDs() (map[uint]bool, error) {
	var tasks []Task
	if err := s.db.Where("type = ? AND status NOT IN ?", sunnyTrialTaskType, []string{TaskSucceeded, TaskFailed, TaskInterrupted, TaskCancelled}).Find(&tasks).Error; err != nil {
		return nil, err
	}
	active := make(map[uint]bool)
	for _, task := range tasks {
		payload := jsonMap(task.PayloadJSON)
		skipped := make(map[uint]bool)
		for _, sessionID := range uintSlice(payload["skip_session_ids"]) {
			skipped[sessionID] = true
		}
		for _, sessionID := range uintSlice(payload["session_ids"]) {
			if skipped[sessionID] {
				continue
			}
			active[sessionID] = true
		}
	}
	return active, nil
}

func firstUint(values ...uint) uint {
	for _, value := range values {
		if value != 0 {
			return value
		}
	}
	return 0
}

func (s *Server) createSunnyTrialTask(body map[string]any) (Task, error) {
	s.trialCheckMu.Lock()
	defer s.trialCheckMu.Unlock()

	ids := uintSlice(body["session_ids"])
	if len(ids) == 0 {
		return Task{}, fmt.Errorf("请选择需要检测试用资格的账户")
	}
	candidates, err := s.sunnyTrialCandidates(ids)
	if err != nil {
		return Task{}, err
	}
	if len(candidates) == 0 {
		return Task{}, fmt.Errorf("未找到需要检测试用资格的账户")
	}
	rawCountries, exists := body["countries"]
	offers, err := requestedTrialOffers(body)
	if err != nil {
		return Task{}, err
	}
	if !exists || len(stringSlice(rawCountries)) == 0 {
		return Task{}, fmt.Errorf("请至少选择一个账户检测国家")
	}
	groups, err := s.sunnyCommerceProxyGroups()
	if err != nil {
		return Task{}, err
	}
	requestedCountries, err := selectSunnyCommerceProxyCountries(groups, stringSlice(rawCountries))
	if err != nil {
		return Task{}, err
	}
	active, err := s.activeSunnyTrialSessionIDs()
	if err != nil {
		return Task{}, err
	}
	skipSessionIDs := make([]uint, 0)
	seen := make(map[uint]bool)
	for _, candidate := range candidates {
		if active[candidate.SessionID] && !seen[candidate.SessionID] {
			skipSessionIDs = append(skipSessionIDs, candidate.SessionID)
			seen[candidate.SessionID] = true
		}
	}
	payload := map[string]any{"session_ids": ids, "skip_session_ids": skipSessionIDs, "countries": requestedCountries, "offers": offers}
	return s.createTask(sunnyTrialTaskType, "sunny", payload, len(candidates)), nil
}

func (s *Server) executeSunnyTrialTask(task *Task, payload map[string]any) {
	task.Status = TaskRunning
	task.StartedAt = sql.NullTime{Time: time.Now(), Valid: true}
	s.db.Save(task)
	ctx, cancel := s.taskCancellationContext(task)
	defer cancel()
	candidates, err := s.sunnyTrialCandidates(uintSlice(payload["session_ids"]))
	if err != nil {
		s.failSunnyTrialTask(task, err.Error())
		return
	}
	rawCountries, exists := payload["countries"]
	offers, err := requestedTrialOffers(payload)
	if err != nil {
		s.failSunnyTrialTask(task, err.Error())
		return
	}
	if !exists || len(stringSlice(rawCountries)) == 0 {
		s.failSunnyTrialTask(task, "请至少选择一个账户检测国家")
		return
	}
	trialProxyGroups, err := s.sunnyCommerceProxyGroups()
	if err != nil {
		s.failSunnyTrialTask(task, err.Error())
		return
	}
	trialCountries, err := selectSunnyCommerceProxyCountries(trialProxyGroups, stringSlice(rawCountries))
	if err != nil {
		s.failSunnyTrialTask(task, err.Error())
		return
	}
	skipSessionIDs := make(map[uint]bool)
	for _, sessionID := range uintSlice(payload["skip_session_ids"]) {
		skipSessionIDs[sessionID] = true
	}
	for index := range candidates {
		if skipSessionIDs[candidates[index].SessionID] {
			candidates[index].SkipReason = "已有试用资格检测任务正在执行，已跳过"
		}
	}
	result := map[string]any{"requested": len(candidates), "eligible": 0, "ineligible": 0, "partial": 0, "unconfirmed": 0, "success": 0, "retried": 0, "skipped": 0, "failed": 0, "items": []any{}}
	invalidAccounts := []uint{}
	invalidSessions := []uint{}
	seenAccounts := map[uint]bool{}
	items := make([]any, 0, len(candidates))
	candidateBySession := make(map[uint]sunnyTrialCandidate, len(candidates))
	for _, candidate := range candidates {
		candidateBySession[candidate.SessionID] = candidate
	}
	checksFreePlus := slices.Contains(offers, sunnyFreePlus)
	concurrency := s.sunnyTrialConcurrency()
	results := streamSunnyWorkerPoolContext(ctx, candidates, concurrency, func(candidate sunnyTrialCandidate) sunnyTrialResult {
		return probeTrialOffers(ctx, candidate, trialProxyGroups, trialCountries, offers)
	})
	for outcome := range results {
		if ctx.Err() != nil {
			break
		}
		item := map[string]any{"session_id": outcome.SessionID, "email": outcome.Email}
		s.recordSunnyProxyTraffic(outcome.SessionID, outcome.Email, outcome.TrafficBytes)
		item["proxy_traffic_bytes"] = outcome.TrafficBytes
		if outcome.Retried {
			result["retried"] = result["retried"].(int) + 1
			item["retried"] = true
		}
		now := time.Now()
		switch {
		case outcome.SkipReason != "":
			result["skipped"] = result["skipped"].(int) + 1
			item["status"], item["message"] = "skipped", outcome.SkipReason
		default:
			checkError := firstText(outcome.Error, outcome.TrialError)
			updateFreePlus := checksFreePlus && (trialState(outcome.Offers[sunnyFreePlus]) != sunnyTrialUnknown || outcome.InvalidToken)
			history, historicalState, updateErr := s.persistSunnyTrialSidecars(candidateBySession[outcome.SessionID], outcome.Offers, updateFreePlus, checkError, now)
			// Count only this run. A hit remains conclusive even with failed siblings.
			status := outcome.verdict()
			state := sunnyTrialUnknown
			if status == sunnyTrialEligible || status == sunnyTrialIneligible {
				state = status
			}
			item["trial_state"], item["trial_eligibility"] = state, state
			item["trial_offer_results"], item["trial_checks"] = outcome.Offers, outcome.Checks
			if checkError != "" {
				item["trial_error"] = checkError
			}
			if updateErr != nil {
				status = "failed"
				item["error"] = updateErr.Error()
			} else {
				item["trial_country_results"] = history[sunnyFreePlus]
				item["history_eligibility"] = historicalState
				if status == "failed" {
					item["error"] = fallback(checkError, "无法确认试用资格")
				}
			}
			item["status"] = status
			result[status] = result[status].(int) + 1
			if status == "failed" {
				s.appendAccountTaskEvent(task.ID, outcome.Email, "trial", "trial.check_failed", fmt.Sprintf("账户 %s 试用资格检测失败：%s", outcome.Email, item["error"]), "warning", map[string]any{"error": item["error"]})
			} else {
				result["success"] = result["success"].(int) + 1
				level := "info"
				if checkError != "" {
					level = "warning"
				}
				s.appendAccountTaskEvent(task.ID, outcome.Email, "trial", "trial.checked", fmt.Sprintf("账户 %s 试用检测：%s", outcome.Email, trialCheckSummary(outcome.Checks)), level, map[string]any{"trial_eligibility": state, "status": status})
			}
			for _, check := range outcome.Checks {
				if check.Eligibility == sunnyTrialUnknown {
					result["unconfirmed"] = result["unconfirmed"].(int) + 1
				}
			}
			if outcome.InvalidToken {
				errorMessage := fallback(outcome.TrialError, "Access Token 无效或已过期")
				updateSunnyIdentitySessionByID(s.db, outcome.SessionID, map[string]any{"access_token_status": "invalid", "access_token_error": errorMessage, "access_token_checked_at": now})
				invalidSessions = append(invalidSessions, outcome.SessionID)
				if outcome.AccountID != 0 && !seenAccounts[outcome.AccountID] {
					seenAccounts[outcome.AccountID] = true
					invalidAccounts = append(invalidAccounts, outcome.AccountID)
				}
			}
		}
		items = append(items, item)
		task.ProgressCurrent++
		s.persistTaskProgress(task, intValue(result["success"], 0), intValue(result["failed"], 0), now)
	}
	result["items"] = items
	if s.finishCancelledTask(task, result, "用户已停止试用资格检测任务") {
		return
	}
	if len(invalidAccounts) > 0 {
		renewalAccounts := s.filterActiveSunnyRenewalAccounts(invalidAccounts)
		if len(renewalAccounts) > 0 {
			renewalTask := s.createSunnyAccessTokenRenewalTask(task, "trial_check", renewalAccounts)
			if renewalTask.ID != "" {
				queuedAccounts := make(map[uint]bool, len(renewalAccounts))
				for _, accountID := range renewalAccounts {
					queuedAccounts[accountID] = true
				}
				queuedSessions := make([]uint, 0, len(invalidSessions))
				for _, sessionID := range invalidSessions {
					if queuedAccounts[candidateBySession[sessionID].AccountID] {
						queuedSessions = append(queuedSessions, sessionID)
					}
				}
				result["renewal_task_id"] = renewalTask.ID
				result["renewal_queued"] = len(renewalAccounts)
				result["invalid_session_ids"] = queuedSessions
			}
		}
	}
	s.completeSunnyTrialTask(task, result)
}

func (s *Server) sunnyPurposeProxyURLs(purpose, accountKey, preferredCountry string, limit int) []string {
	var proxies []SunnyProxy
	query := "(',' || replace(lower(coalesce(purpose_tags, '')), ' ', '') || ',') LIKE ?"
	if err := s.db.Where("status = ? AND enabled = ? AND last_check_ok = ?", "enabled", true, true).
		Where(query, "%,"+purpose+",%").
		Order("updated_at desc, id asc").Find(&proxies).Error; err != nil || len(proxies) == 0 {
		return nil
	}
	country := strings.ToUpper(strings.TrimSpace(preferredCountry))
	matched := make([]SunnyProxy, 0, len(proxies))
	if country != "" {
		for _, proxy := range proxies {
			if strings.EqualFold(strings.TrimSpace(proxy.Country), country) {
				matched = append(matched, proxy)
			}
		}
	}
	if len(matched) > 0 {
		proxies = matched
	}
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(strings.ToLower(strings.TrimSpace(accountKey))))
	start := int(hash.Sum32() % uint32(len(proxies)))
	if limit <= 0 || limit > len(proxies) {
		limit = len(proxies)
	}
	urls := make([]string, 0, limit)
	seen := map[string]bool{}
	for offset := 0; offset < len(proxies) && len(urls) < limit; offset++ {
		address := normalizeSunnyProxyAddress(proxies[(start+offset)%len(proxies)].Address)
		if address == "" || seen[address] {
			continue
		}
		seen[address] = true
		urls = append(urls, address)
	}
	return urls
}

func (s *Server) sunnyPurposeProxyURL(purpose, accountKey, preferredCountry string) string {
	urls := s.sunnyPurposeProxyURLs(purpose, accountKey, preferredCountry, 1)
	if len(urls) == 0 {
		return ""
	}
	return urls[0]
}

// Registration/login and account-detection checks use separate proxy purposes.
func (s *Server) sunnyRegisterProxyURL(accountKey string) string {
	return s.sunnyPurposeProxyURL(sunnyProxyPurposeRegister, accountKey, "")
}

func (s *Server) failSunnyTrialTask(task *Task, message string) {
	task.Status = TaskFailed
	task.Error = message
	task.ErrorCount = task.ProgressTotal
	task.FinishedAt = sql.NullTime{Time: time.Now(), Valid: true}
	task.ResultJSON = dumpJSON(map[string]any{"requested": task.ProgressTotal, "eligible": 0, "ineligible": 0, "skipped": 0, "failed": task.ProgressTotal})
	s.db.Save(task)
	s.appendTaskEvent(task.ID, message, "log", "error", nil)
}

func (s *Server) completeSunnyTrialTask(task *Task, result map[string]any) {
	task.Status = TaskSucceeded
	task.SuccessCount = intValue(result["success"], 0)
	task.ErrorCount = intValue(result["failed"], 0)
	message, level := "账户试用资格检测任务完成", "info"
	if task.SuccessCount == 0 && task.ErrorCount > 0 {
		task.Status = TaskFailed
		task.Error = "本轮没有成功记录任何试用资格结果"
		message, level = task.Error, "error"
	}
	task.ResultJSON = dumpJSON(result)
	task.FinishedAt = sql.NullTime{Time: time.Now(), Valid: true}
	s.db.Save(task)
	s.appendTaskEvent(task.ID, message, "log", level, result)
}

func compactStrings(values ...string) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			result = append(result, value)
		}
	}
	return result
}

func normalizeSunnyCheckoutKind(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "oaics":
		return "oaics"
	case "cs_live":
		return "cs_live"
	case "cs_test":
		return "cs_test"
	default:
		return sunnyCheckoutUnknown
	}
}
