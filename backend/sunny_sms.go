package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const heroSMSAPIURL = "https://hero-sms.com/stubs/handler_api.php"
const tigerSMSAPIURL = "https://api.tiger-sms.com/stubs/handler_api.php"

func removeRetiredSMSConfig(cfg map[string]any) {
	for key := range cfg {
		if strings.HasPrefix(key, "firefox_") {
			delete(cfg, key)
		}
	}
}

func validateSMSPrices(cfg map[string]any) error {
	for _, provider := range []string{"herosms", "smsbower", "tigersms", "smspool"} {
		price, err := strconv.ParseFloat(text(cfg[provider+"_max_price"]), 64)
		if err != nil || math.IsNaN(price) || math.IsInf(price, 0) || (price < 0 && price != -1) {
			return fmt.Errorf("%s 最大价格必须为 -1、0 或正数", provider)
		}
	}
	return nil
}

func smsProviderJSON(ctx context.Context, endpoint, authorization string) (any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("接码供应商 HTTP %d：%s", resp.StatusCode, string(raw[:min(len(raw), 500)]))
	}
	var data any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, fmt.Errorf("接码供应商返回了无效 JSON：%w", err)
	}
	if obj, ok := data.(map[string]any); ok {
		status := strings.ToLower(text(obj["status"]))
		success, hasSuccess := obj["success"]
		if text(obj["title"]) != "" || status == "error" || status == "false" || (hasSuccess && (text(success) == "false" || text(success) == "0")) {
			return nil, fmt.Errorf("接码供应商请求失败：%s", firstText(obj["message"], obj["error"], obj["msg"], obj["details"], obj["title"]))
		}
	}
	return data, nil
}

func smsActivateURL(cfg map[string]any, provider string, params url.Values) (string, error) {
	base := fallback(text(cfg[provider+"_base_url"]), text(defaultPhoneConfig()[provider+"_base_url"]))
	target, err := url.Parse(base)
	if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Host == "" {
		return "", fmt.Errorf("%s 接口地址无效", provider)
	}
	if target.Path == "" || target.Path == "/" {
		target.Path = "/stubs/handler_api.php"
	}
	query := target.Query()
	query.Set("api_key", text(cfg[provider+"_api_key"]))
	for key, values := range params {
		query[key] = values
	}
	target.RawQuery = query.Encode()
	target.Fragment = ""
	return target.String(), nil
}

func smsActivateJSON(ctx context.Context, cfg map[string]any, provider string, params url.Values) (any, error) {
	endpoint, err := smsActivateURL(cfg, provider, params)
	if err != nil {
		return nil, err
	}
	return smsProviderJSON(ctx, endpoint, "")
}

func (s *Server) sunnyCheckHeroSMS(w http.ResponseWriter, r *http.Request) {
	s.sunnyCheckSMSActivate(w, r, "herosms", "HeroSMS")
}

func (s *Server) sunnyCheckSMSActivate(w http.ResponseWriter, r *http.Request, provider, name string) {
	body, err := parseBody(r)
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	cfg := mergeConfig(s.sunnyGetConfig(sunnyCfgPhone, defaultPhoneConfig()), body)
	if text(cfg[provider+"_api_key"]) == "" {
		writeError(w, 400, name+" API Key is required")
		return
	}
	endpoint, err := smsActivateURL(cfg, provider, url.Values{"action": {"getBalance"}})
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, endpoint, nil)
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	value := strings.TrimSpace(string(raw))
	if err != nil || resp.StatusCode != http.StatusOK || !strings.HasPrefix(value, "ACCESS_BALANCE:") {
		writeError(w, 400, fmt.Sprintf("%s 余额查询失败（HTTP %d）：%s", name, resp.StatusCode, value))
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "balance": strings.TrimPrefix(value, "ACCESS_BALANCE:")})
}

func heroSMSOffers(ctx context.Context, cfg map[string]any, service string) (map[string]any, error) {
	if text(cfg["herosms_api_key"]) == "" {
		return nil, fmt.Errorf("HeroSMS API Key is required")
	}
	endpoint, err := smsActivateURL(cfg, "herosms", nil)
	if err != nil {
		return nil, err
	}
	target, _ := url.Parse(endpoint)
	target.Path = strings.TrimSuffix(target.Path, "/stubs/handler_api.php") + "/api/v1/activations/offers/sms"
	target.RawQuery = url.Values{"services": {service}}.Encode()
	payload, err := smsProviderJSON(ctx, target.String(), "ApiKey "+text(cfg["herosms_api_key"]))
	if err != nil {
		return nil, err
	}
	obj, _ := payload.(map[string]any)
	data, _ := obj["data"].(map[string]any)
	countries, ok := data[service].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("HeroSMS 报价缺少所选服务 %s", service)
	}
	return countries, nil
}

func fetchHeroSMSOptions(ctx context.Context, kind, service string, cfg map[string]any) ([]map[string]any, error) {
	if kind == "service" {
		data, err := smsActivateJSON(ctx, cfg, "herosms", url.Values{"action": {"getServicesList"}, "lang": {"en"}})
		if err != nil {
			return nil, err
		}
		return normalizeSMSProviderOptions(data, []string{"code", "id"}, []string{"name", "label"}, kind), nil
	}
	data, err := smsActivateJSON(ctx, cfg, "herosms", url.Values{"action": {"getCountries"}})
	if err != nil {
		return nil, err
	}
	countries := normalizeSMSProviderOptions(data, []string{"id", "value"}, []string{"chn", "eng", "name"}, kind)
	if service == "" {
		return countries, nil
	}
	offers, err := heroSMSOffers(ctx, cfg, service)
	if err != nil {
		return nil, err
	}
	available := []map[string]any{}
	for _, country := range countries {
		offer, _ := offers[text(country["value"])].(map[string]any)
		counts, _ := offer["counts"].(map[string]any)
		if intValue(counts["total"], 0) > 0 {
			extra := country["extra"].(map[string]any)
			extra["offer"] = offer
			available = append(available, country)
		}
	}
	return available, nil
}

func fetchSMSBowerOptions(ctx context.Context, kind, service string, cfg map[string]any) ([]map[string]any, error) {
	return fetchSMSActivateOptions(ctx, "smsbower", kind, service, cfg)
}

func fetchSMSActivateOptions(ctx context.Context, provider, kind, service string, cfg map[string]any) ([]map[string]any, error) {
	if text(cfg[provider+"_api_key"]) == "" {
		return nil, fmt.Errorf("%s API Key is required", provider)
	}
	if kind == "service" {
		data, err := smsActivateJSON(ctx, cfg, provider, url.Values{"action": {"getServicesList"}, "lang": {"en"}})
		if err != nil {
			return nil, err
		}
		return normalizeSMSProviderOptions(data, []string{"code", "id", "service"}, []string{"name", "label"}, kind), nil
	}
	data, err := smsActivateJSON(ctx, cfg, provider, url.Values{"action": {"getCountries"}})
	if err != nil {
		return nil, err
	}
	countries := normalizeSMSProviderOptions(data, []string{"id", "country", "value"}, []string{"chn", "eng", "name"}, kind)
	if service == "" {
		return countries, nil
	}
	data, err = smsActivateJSON(ctx, cfg, provider, url.Values{"action": {"getPrices"}, "service": {service}})
	if err != nil {
		return nil, err
	}
	prices, ok := data.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s 报价格式无效", provider)
	}
	available := []map[string]any{}
	for _, country := range countries {
		services, _ := prices[text(country["value"])].(map[string]any)
		price, _ := services[service].(map[string]any)
		if intValue(price["count"], 0) > 0 {
			country["extra"].(map[string]any)["offer"] = price
			available = append(available, country)
		}
	}
	return available, nil
}

func fetchSMSPoolOptions(ctx context.Context, kind, service string, cfg map[string]any) ([]map[string]any, error) {
	base := strings.TrimRight(fallback(text(cfg["smspool_base_url"]), "https://api.smspool.net"), "/")
	authorization := ""
	if key := text(cfg["smspool_api_key"]); key != "" {
		authorization = "Bearer " + key
	}
	if kind == "service" {
		data, err := smsProviderJSON(ctx, base+"/service/retrieve_all", authorization)
		if err != nil {
			return nil, err
		}
		return normalizeSMSProviderOptions(data, []string{"ID", "id", "code"}, []string{"name", "code"}, kind), nil
	}
	data, err := smsProviderJSON(ctx, base+"/country/retrieve_all", authorization)
	if err != nil {
		return nil, err
	}
	countries := normalizeSMSProviderOptions(data, []string{"ID", "id", "country_id"}, []string{"name", "short_name"}, kind)
	if service == "" {
		return countries, nil
	}
	data, err = smsProviderJSON(ctx, base+"/request/pricing?service="+url.QueryEscape(service), authorization)
	if err != nil {
		return nil, err
	}
	rows, ok := data.([]any)
	if !ok {
		return nil, fmt.Errorf("SMSPool 报价格式无效")
	}
	available := map[string]bool{}
	for _, raw := range rows {
		row, _ := raw.(map[string]any)
		if text(row["service"]) == service {
			available[text(row["country"])] = true
		}
	}
	filtered := []map[string]any{}
	for _, country := range countries {
		if available[text(country["value"])] {
			filtered = append(filtered, country)
		}
	}
	return filtered, nil
}

func lubanSMSRequest(ctx context.Context, cfg map[string]any, action string, params url.Values) (map[string]any, error) {
	if text(cfg["luban_api_key"]) == "" {
		return nil, fmt.Errorf("LubanSMS API Key is required")
	}
	base := strings.TrimRight(fallback(text(cfg["luban_base_url"]), "https://lubansms.com/v2/api/"), "/")
	if params == nil {
		params = url.Values{}
	}
	params.Set("apikey", text(cfg["luban_api_key"]))
	raw, err := smsProviderJSON(ctx, base+"/"+action+"?"+params.Encode(), "")
	if err != nil {
		return nil, err
	}
	data, ok := raw.(map[string]any)
	if !ok || intValue(data["code"], -1) != 0 {
		return nil, fmt.Errorf("LubanSMS 请求失败：%s", text(data["msg"]))
	}
	return data, nil
}

func lubanSMSCatalog(ctx context.Context, cfg map[string]any, service string) ([]map[string]any, error) {
	items := []map[string]any{}
	seen := map[string]bool{}
	for page := 1; ; page++ {
		params := url.Values{"language": {"en"}, "page": {strconv.Itoa(page)}}
		if service != "" {
			params.Set("service", service)
		}
		data, err := lubanSMSRequest(ctx, cfg, "List", params)
		if err != nil {
			return nil, err
		}
		rows, ok := data["msg"].([]any)
		if !ok {
			return nil, fmt.Errorf("LubanSMS 服务列表格式无效")
		}
		if len(rows) == 0 {
			return items, nil
		}
		added := 0
		for _, raw := range rows {
			row, _ := raw.(map[string]any)
			id := text(row["service_id"])
			if id != "" && !seen[id] {
				seen[id] = true
				items = append(items, row)
				added++
			}
		}
		if added == 0 {
			return nil, fmt.Errorf("LubanSMS 分页未前进（page=%d）", page)
		}
	}
}

func fetchLubanSMSOptions(ctx context.Context, kind, service string, cfg map[string]any) ([]map[string]any, error) {
	filter := ""
	if kind == "country" {
		filter = service
	}
	rows, err := lubanSMSCatalog(ctx, cfg, filter)
	if err != nil {
		return nil, err
	}
	if kind == "service" {
		return normalizeSMSProviderOptions(rows, []string{"service_name"}, []string{"service_name"}, kind), nil
	}
	available := map[string]bool{}
	for _, row := range rows {
		available[strings.ToLower(text(row["country_name_en"]))] = true
	}
	data, err := lubanSMSRequest(ctx, cfg, "countries", nil)
	if err != nil {
		return nil, err
	}
	countries := normalizeSMSProviderOptions(data["msg"], []string{"name_en"}, []string{"name_cn", "name_en"}, kind)
	filtered := []map[string]any{}
	for _, country := range countries {
		if available[strings.ToLower(text(country["value"]))] {
			filtered = append(filtered, country)
		}
	}
	return filtered, nil
}
