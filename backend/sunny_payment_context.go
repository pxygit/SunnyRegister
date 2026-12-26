package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

var sunnyPaymentDeniedLabel = regexp.MustCompile(`(^|_)(blocked|deprecated|disabled|hidden|inactive|ineligible|not_available|not_eligible|not_enabled|not_supported|removed|unavailable|unsupported)(_|$)`)
var sunnyPaymentDevicePattern = regexp.MustCompile(`^[a-zA-Z0-9._:-]{1,128}$`)

// Only carry the first-party device identifier. Browser storage may contain
// cookies from other origins, saved secrets and unrelated localStorage rows.
func sunnyPaymentDeviceID(session SunnySession) string {
	for _, raw := range []string{session.StorageStateJSON, session.SessionJSON} {
		var state struct {
			Cookies []struct {
				Name, Value, Domain, Path string
				Expires                   float64
			} `json:"cookies"`
		}
		if json.Unmarshal([]byte(raw), &state) != nil {
			continue
		}
		for _, c := range state.Cookies {
			if c.Name != "oai-did" || !strings.EqualFold(strings.TrimPrefix(c.Domain, "."), "chatgpt.com") || (c.Path != "" && c.Path != "/") {
				continue
			}
			if c.Expires > 0 && c.Expires <= float64(time.Now().Unix()) {
				continue
			}
			if sunnyPaymentDevicePattern.MatchString(c.Value) {
				return c.Value
			}
		}
	}
	// A single fallback per account, independent of access token rotation.
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte(fmt.Sprintf("sunny-payment:%d:%s", session.ID, sunnyEmailKey(session.Email)))).String()
}

func sunnyPaymentEgress(ctx context.Context, client *http.Client) (string, string) {
	for _, target := range []struct{ endpoint, source string }{
		{"https://chatgpt.com/cdn-cgi/trace", "checkout_trace"},
		{"https://www.cloudflare.com/cdn-cgi/trace", "trace"},
		{"https://ipinfo.io/country", "ipinfo"},
	} {
		if ctx.Err() != nil {
			break
		}
		check, cancel := context.WithTimeout(ctx, 6*time.Second)
		req, _ := http.NewRequestWithContext(check, http.MethodGet, target.endpoint, nil)
		resp, err := client.Do(req)
		if err != nil {
			cancel()
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		cancel()
		if err != nil || resp.StatusCode != http.StatusOK {
			continue
		}
		for _, line := range strings.Split(string(body), "\n") {
			if target.source != "ipinfo" && !strings.HasPrefix(line, "loc=") {
				continue
			}
			country := strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(line, "loc=")))
			if sunnyProxyCountryCodes[country] {
				return country, target.source
			}
		}
	}
	return "", ""
}

func (p *sunnyPaymentProbeResponse) verifyRoute(ctx context.Context, client *http.Client, country, stage string) bool {
	p.EgressCountry, p.EgressSource = sunnyPaymentEgress(ctx, client)
	p.EgressVerified = p.EgressCountry != ""
	if p.EgressVerified && p.EgressCountry == country {
		return true
	}
	p.Classification, p.Decision, p.ErrorStage, p.Retryable = sunnyPaymentUnknown, "egress_unverified", stage, true
	if p.EgressVerified {
		p.Classification, p.Decision = sunnyPaymentEgressDeny, "proxy_country_mismatch"
	}
	return false
}

// The native fallback only reads explicit Checkout fields. Never scan arbitrary
// child objects such as customer.payment_methods or previous checkout sessions.
func sunnyNativePaymentSnapshot(data map[string]any) ([]string, bool) {
	var methods []string
	blocked := map[string]bool{}
	explicit := false
	record := func(method string, allowed bool) {
		method = strings.TrimSpace(method)
		key := normalizeSunnyPaymentMethod(method)
		if key == "" || sunnyPaymentDeniedLabel.MatchString(key) {
			return
		}
		if !allowed {
			blocked[key] = true
			return
		}
		methods = append(methods, method)
	}
	for _, key := range []string{
		"payment_method_types", "paymentMethodTypes", "ordered_payment_method_types", "orderedPaymentMethodTypes",
		"payment_methods", "paymentMethods", "available_payment_methods", "availablePaymentMethods",
		"custom_payment_methods", "customPaymentMethods", "payment_method_specs", "paymentMethodSpecs",
	} {
		switch entries := data[key].(type) {
		case []any:
			explicit = true
			for _, entry := range entries {
				if method, ok := entry.(string); ok {
					record(method, true)
					continue
				}
				fields, ok := entry.(map[string]any)
				if !ok || sunnyPaymentInstrumentID(text(fields["id"])) {
					continue
				}
				for _, field := range []string{
					"payment_method_type", "paymentMethodType", "custom_payment_method_type", "customPaymentMethodType",
					"method_type", "methodType", "type", "method", "provider", "name", "display_name", "displayName", "label", "id",
				} {
					candidate, _ := fields[field].(string)
					if field == "provider" {
						if provider, ok := fields[field].(map[string]any); ok {
							candidate = firstText(provider["type"], provider["name"], provider["id"])
						}
					}
					if normalizeSunnyPaymentMethod(candidate) != "" {
						record(candidate, sunnyNativeMethodEnabled(fields))
						break
					}
				}
			}
		case map[string]any:
			explicit = true
			for method, value := range entries {
				switch flags := value.(type) {
				case map[string]any:
					if !sunnyNativeMethodEnabled(flags) {
						record(method, false)
						continue
					}
					if boolValue(flags["available"], false) || boolValue(flags["enabled"], false) || boolValue(flags["eligible"], false) || flags["status"] != nil {
						record(method, true)
					}
				case bool:
					record(method, flags)
				}
			}
		}
	}
	if !explicit {
		for _, key := range []string{"checkout_session", "checkoutSession", "checkout", "data"} {
			if node, ok := data[key].(map[string]any); ok {
				if values, declared := sunnyNativePaymentSnapshot(node); declared {
					return values, true
				}
			}
		}
	}
	available := make([]string, 0, len(methods))
	for _, method := range methods {
		if !blocked[normalizeSunnyPaymentMethod(method)] {
			available = append(available, method)
		}
	}
	return available, explicit
}

func sunnyNativeMethodEnabled(fields map[string]any) bool {
	for k, value := range fields {
		key := strings.ReplaceAll(strings.ToLower(k), "_", "")
		key = strings.TrimPrefix(key, "is")
		switch key {
		case "available", "enabled", "eligible", "supported", "visible", "active":
			if !boolValue(value, false) {
				return false
			}
		case "disabled", "hidden", "excluded", "blocked", "ineligible", "removed", "unsupported", "unavailable", "inactive", "deprecated":
			if boolValue(value, false) {
				return false
			}
		case "status", "state", "availability", "eligibility":
			switch strings.ToLower(text(value)) {
			case "active", "enabled", "available", "eligible", "supported", "visible":
			default:
				return false
			}
		}
	}
	return true
}

func sunnyNativePaymentSessionIssue(data map[string]any, sessionID string) string {
	for _, key := range []string{"checkout_session_id", "checkoutSessionId", "session_id", "id"} {
		id := text(data[key])
		if id != sessionID && (strings.HasPrefix(id, "oaics_") || strings.HasPrefix(id, "cs_live_") || strings.HasPrefix(id, "cs_test_")) {
			return "checkout_session_mismatch"
		}
	}
	for _, key := range []string{"livemode", "live_mode", "liveMode"} {
		if data[key] == false {
			return "non_live_checkout"
		}
	}
	for _, key := range []string{"status", "checkout_status", "checkoutStatus"} {
		switch strings.ToLower(text(data[key])) {
		case "expired", "canceled", "cancelled", "complete", "completed":
			return "checkout_inactive"
		}
	}
	return ""
}

func probeSunnyPaymentNative(ctx context.Context, client *http.Client, accessToken, country, currency string, useTrialPromotion bool) sunnyPaymentProbeResponse {
	p := sunnyPaymentProbeResponse{BillingCountry: country, BillingCurrency: currency, Currency: currency, Classification: sunnyPaymentUnknown}
	if !p.verifyRoute(ctx, client, country, "egress_preflight") {
		return p
	}
	mode := "custom"
	switch country {
	case "ID", "SG", "MY", "TH", "IN", "JP", "BR", "NL", "PL", "PT":
		mode = "redirect"
	}
	payload := map[string]any{
		"entry_point": "all_plans_pricing_modal", "plan_name": "chatgptplusplan",
		"billing_details": map[string]string{"country": country, "currency": currency},
		"cancel_url":      "https://chatgpt.com/", "checkout_ui_mode": mode, "check_card_proxy": true,
	}
	if useTrialPromotion {
		payload["promo_campaign"] = map[string]any{"promo_campaign_id": "plus-1-month-free", "is_coupon_from_query_param": true}
	}
	// Never echo upstream bodies, account credentials or proxy URLs into logs.
	request := func(stage, method, endpoint string, body io.Reader) map[string]any {
		p.HTTP, p.ErrorStage, p.Classification = 0, stage, sunnyPaymentProbeFail
		req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
		if err != nil {
			p.Error = "Checkout 请求地址无效"
			return nil
		}
		sunnyCommerceHeaders(req, accessToken)
		if deviceID, _ := ctx.Value(sunnyPaymentDeviceContextKey{}).(string); deviceID != "" {
			req.Header.Set("OAI-Device-Id", deviceID)
			req.AddCookie(&http.Cookie{Name: "oai-did", Value: deviceID})
		}
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-OpenAI-Target-Path", "/backend-api/payments/checkout")
			req.Header.Set("X-OpenAI-Target-Route", "/backend-api/payments/checkout")
		}
		resp, err := client.Do(req)
		if err != nil {
			p.Error, p.Retryable = "连接 Checkout 失败", true
			return nil
		}
		defer resp.Body.Close()
		p.HTTP = resp.StatusCode
		if p.HTTP != http.StatusOK {
			p.Error = fmt.Sprintf("%s 返回 HTTP %d", stage, p.HTTP)
			p.Retryable = p.HTTP == 408 || p.HTTP == 429 || p.HTTP >= 500
			return nil
		}
		data, _, err := readSunnyCommerceResponse(resp)
		if err != nil || data == nil {
			p.Error = "无法解析 Checkout 返回的清单"
			return nil
		}
		p.ErrorStage, p.Classification = "", sunnyPaymentUnknown
		return data
	}
	body, _ := json.Marshal(payload)
	data := request("checkout", http.MethodPost, sunnyCheckoutEndpoint, bytes.NewReader(body))
	if data == nil {
		return p
	}
	sessionID := firstText(data["checkout_session_id"], data["checkoutSessionId"], data["session_id"])
	p.ProcessorEntity = text(data["processor_entity"])
	record := func(source string, data map[string]any) {
		if issue := sunnyNativePaymentSessionIssue(data, sessionID); issue != "" {
			p.Decision = issue
			return
		}
		for _, key := range []string{"billing_details", "billingDetails"} {
			billing, _ := data[key].(map[string]any)
			if strings.EqualFold(p.BillingCountry, country) {
				p.BillingCountry = firstText(billing["country"], p.BillingCountry)
			}
			if strings.EqualFold(p.Currency, currency) {
				p.Currency = firstText(billing["currency"], p.Currency)
			}
		}
		if strings.EqualFold(p.Currency, currency) {
			p.Currency = firstText(data["currency"], data["currency_code"], data["currencyCode"], p.Currency)
		}
		if strings.EqualFold(p.BillingCountry, country) {
			p.BillingCountry = firstText(data["billing_country"], data["billingCountry"], p.BillingCountry)
		}
		total, _ := data["total_summary"].(map[string]any)
		invoice, _ := data["invoice"].(map[string]any)
		if amount, err := strconv.ParseInt(firstText(total["due"], invoice["amount_due"], data["amount_minor"], data["amount_due"], data["amount_total"]), 10, 64); err == nil {
			p.AmountMinor = &amount
		}
		if methods, declared := sunnyNativePaymentSnapshot(data); declared {
			p.Methods = methods
			p.EvidenceSources = append(p.EvidenceSources, source)
			if p.MethodResults == nil {
				p.MethodResults = map[string]sunnyPaymentMethodResult{}
			}
			for _, method := range methods {
				row := p.MethodResults[method]
				row.EvidenceSources = append(row.EvidenceSources, source)
				p.MethodResults[method] = row
			}
		}
	}
	record("checkout_response", data)
	if p.Decision != "" {
		return p
	}
	switch {
	case strings.HasPrefix(sessionID, "oaics_"):
		p.CheckoutKind = "oaics"
		p.ProcessorEntity = fallback(p.ProcessorEntity, "openai_ie")
		detail := request("custom_checkout", http.MethodGet, sunnyCheckoutEndpoint+"/"+url.PathEscape(p.ProcessorEntity)+"/"+url.PathEscape(sessionID), nil)
		if detail == nil {
			return p
		}
		record("custom_checkout", detail)
		if p.Decision != "" {
			return p
		}
	case strings.HasPrefix(sessionID, "cs_live_"):
		p.CheckoutKind = "cs_live"
		// The native transport cannot read Stripe Elements. Never infer a
		// live inventory from a hosted creation response alone.
		p.Decision = "stripe_inventory_unavailable"
		return p
	case strings.HasPrefix(sessionID, "cs_test_"):
		p.CheckoutKind = "cs_test"
		return p
	default:
		return p
	}
	if !strings.EqualFold(p.Currency, currency) {
		p.Decision = "billing_currency_mismatch"
		return p
	}
	if len(p.Methods) > 0 && p.verifyRoute(ctx, client, country, "egress_postflight") {
		p.Classification, p.Conclusive = sunnyPaymentEligible, true
	}
	return p
}
