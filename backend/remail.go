package main

import (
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
)

const sunnyCfgRemail = "remail"

var remailOTPPattern = regexp.MustCompile(`(?:^|\D)(\d{6})(?:\D|$)`)

func defaultRemailConfig() map[string]any {
	return map[string]any{
		"enabled":               false,
		"base_url":              "https://remail.best",
		"api_key":               "",
		"project_id":            0,
		"email_suffix":          "",
		"service_mode":          "purchase",
		"service_mode_explicit": false,
		"supply":                "private_first",
	}
}

type remailAPIError struct {
	StatusCode int
	Message    string
}

func (e *remailAPIError) Error() string {
	return fmt.Sprintf("Remail HTTP %d：%s", e.StatusCode, e.Message)
}

type remailClient struct {
	baseURL string
	apiKey  string
	client  *http.Client
}

type remailOrder struct {
	ID               any    `json:"id"`
	OrderNo          string `json:"orderNo"`
	ProjectID        any    `json:"projectId"`
	ProductType      string `json:"productType"`
	ServiceMode      string `json:"serviceMode"`
	Status           string `json:"status"`
	DeliveryEmail    string `json:"deliveryEmail"`
	ReceiveStartedAt string `json:"receiveStartedAt"`
	ReceiveUntil     string `json:"receiveUntil"`
	ServiceToken     string `json:"serviceToken"`
	VerificationCode string `json:"verificationCode"`
	LastMailReceived string `json:"lastMailReceivedAt"`
	CreatedAt        string `json:"createdAt"`
	UpdatedAt        string `json:"updatedAt"`
}

func newRemailClient(cfg map[string]any) (*remailClient, error) {
	base := strings.TrimRight(strings.TrimSpace(text(cfg["base_url"])), "/")
	key := strings.TrimSpace(text(cfg["api_key"]))
	if base == "" || key == "" {
		return nil, fmt.Errorf("Remail 配置不完整：请填写接口地址和 API Key")
	}
	if parsed, err := url.Parse(base); err != nil || parsed.Scheme != "http" && parsed.Scheme != "https" || parsed.Host == "" {
		return nil, fmt.Errorf("Remail 接口地址无效")
	}
	return &remailClient{baseURL: base, apiKey: key, client: &http.Client{Timeout: 30 * time.Second}}, nil
}

func (c *remailClient) request(ctx context.Context, method, path string, query url.Values, body any) (map[string]any, error) {
	endpoint := c.baseURL + path
	idempotencyKey := ""
	if query != nil {
		idempotencyKey = query.Get("Idempotency-Key")
		query.Del("Idempotency-Key")
	}
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = strings.NewReader(string(encoded))
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "SunnyRegister/1.0")
	req.Header.Set("X-API-Key", c.apiKey)
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Remail 请求失败：%w", err)
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if readErr != nil {
		return nil, readErr
	}
	var payload map[string]any
	if len(strings.TrimSpace(string(raw))) > 0 {
		decoder := json.NewDecoder(strings.NewReader(string(raw)))
		decoder.UseNumber()
		if err := decoder.Decode(&payload); err != nil {
			return nil, fmt.Errorf("Remail 返回格式错误：%w", err)
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		detail := strings.TrimSpace(string(raw))
		if payload != nil {
			detail = fallback(firstText(payload["message"], payload["error"], payload["detail"]), detail)
			if detail != strings.TrimSpace(string(raw)) && strings.Contains(strings.ToLower(string(raw)), "insufficient") {
				detail += "；" + strings.TrimSpace(string(raw))
			}
		}
		return nil, &remailAPIError{StatusCode: resp.StatusCode, Message: detail}
	}
	if payload == nil {
		payload = map[string]any{}
	}
	return payload, nil
}

func (c *remailClient) profile(ctx context.Context) (map[string]any, error) {
	return c.request(ctx, http.MethodGet, "/v1/open/apikey/profile", nil, nil)
}

type remailProject struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (c *remailClient) projects(ctx context.Context) (map[string]any, error) {
	const pageSize = 100
	projects := []remailProject{}
	seen := make(map[string]struct{})
	for offset := 0; ; {
		query := url.Values{"offset": {strconv.Itoa(offset)}, "limit": {strconv.Itoa(pageSize)}, "scope": {"visible"}}
		page, err := c.request(ctx, http.MethodGet, "/v1/open/projects", query, nil)
		if err != nil {
			return nil, err
		}
		total := intValue(page["total"], -1)
		items, ok := page["items"].([]any)
		if !ok || total < 0 || intValue(page["offset"], -1) != offset {
			return nil, fmt.Errorf("Remail 项目分页响应无效（offset=%d）", offset)
		}
		for _, value := range items {
			item, _ := value.(map[string]any)
			id, err := strconv.ParseInt(text(item["id"]), 10, 64)
			name := text(item["name"])
			if err != nil || id <= 0 || name == "" {
				return nil, fmt.Errorf("Remail 返回了缺少有效 ID 或名称的项目")
			}
			// Keep int64 project IDs exact when sending them to the browser.
			idText := strconv.FormatInt(id, 10)
			if _, exists := seen[idText]; !exists {
				seen[idText] = struct{}{}
				projects = append(projects, remailProject{ID: idText, Name: name})
			}
		}
		offset += len(items)
		if offset >= total {
			return map[string]any{"items": projects, "total": len(projects)}, nil
		}
		if len(items) == 0 {
			return nil, fmt.Errorf("Remail 项目目录尚未取完，但分页返回了空列表（offset=%d）", offset)
		}
	}
}

func (c *remailClient) wallet(ctx context.Context) (map[string]any, error) {
	return c.request(ctx, http.MethodGet, "/v1/open/wallet", nil, nil)
}

func (c *remailClient) createOrder(ctx context.Context, cfg map[string]any) (remailOrder, map[string]any, error) {
	projectID := intValue(cfg["project_id"], 0)
	if projectID <= 0 {
		return remailOrder{}, nil, fmt.Errorf("Remail 未配置项目 ID")
	}
	query := url.Values{}
	serviceMode := fallback(text(cfg["service_mode"]), "purchase")
	if serviceMode == "code" && !boolValue(cfg["service_mode_explicit"], false) {
		serviceMode = "purchase"
	}
	supply := fallback(text(cfg["supply"]), "private_first")
	query.Set("serviceMode", serviceMode)
	query.Set("supply", supply)
	body := map[string]any{"projectId": projectID}
	if suffix := strings.TrimSpace(text(cfg["email_suffix"])); suffix != "" {
		body["emailSuffix"] = suffix
	}
	query.Set("Idempotency-Key", randomID("remail"))
	payload, err := c.request(ctx, http.MethodPost, "/v1/open/orders", query, body)
	if err != nil {
		return remailOrder{}, nil, err
	}
	orderPayload := payload
	for _, key := range []string{"data", "order", "result"} {
		if nested, ok := payload[key].(map[string]any); ok {
			orderPayload = nested
			break
		}
	}
	encoded, _ := json.Marshal(orderPayload)
	var order remailOrder
	if err := json.Unmarshal(encoded, &order); err != nil {
		return remailOrder{}, nil, err
	}
	if (order.DeliveryEmail == "" || order.ServiceToken == "") && order.OrderNo != "" {
		for attempt := 0; attempt < 20; attempt++ {
			if ctx.Err() != nil {
				return order, payload, ctx.Err()
			}
			time.Sleep(2 * time.Second)
			latest, latestPayload, latestErr := c.order(ctx, order.OrderNo)
			if latestErr == nil {
				order = latest
				payload = latestPayload
				if order.DeliveryEmail != "" && order.ServiceToken != "" {
					break
				}
			}
		}
	}
	if order.DeliveryEmail == "" || order.ServiceToken == "" {
		return order, payload, fmt.Errorf("Remail 下单成功但未返回邮箱或 serviceToken")
	}
	return order, payload, nil
}

func (c *remailClient) order(ctx context.Context, orderNo string) (remailOrder, map[string]any, error) {
	payload, err := c.request(ctx, http.MethodGet, "/v1/open/orders/"+url.PathEscape(orderNo), nil, nil)
	if err != nil {
		return remailOrder{}, nil, err
	}
	orderPayload := payload
	for _, key := range []string{"data", "order", "result"} {
		if nested, ok := payload[key].(map[string]any); ok {
			orderPayload = nested
			break
		}
	}
	encoded, _ := json.Marshal(orderPayload)
	var order remailOrder
	if err := json.Unmarshal(encoded, &order); err != nil {
		return remailOrder{}, payload, err
	}
	return order, payload, nil
}

func (s *Server) remailConfigHandler(w http.ResponseWriter, r *http.Request, parts []string) {
	if len(parts) == 1 && parts[0] == "config" && r.Method == http.MethodGet {
		cfg := s.sunnyGetConfig(sunnyCfgRemail, defaultRemailConfig())
		if text(cfg["service_mode"]) == "code" && !boolValue(cfg["service_mode_explicit"], false) {
			cfg["service_mode"] = "purchase"
			s.sunnySaveConfig(sunnyCfgRemail, cfg)
		}
		cfg["api_key_configured"] = strings.TrimSpace(text(cfg["api_key"])) != ""
		cfg["api_key"] = ""
		writeJSON(w, http.StatusOK, cfg)
		return
	}
	if len(parts) == 1 && parts[0] == "config" && r.Method == http.MethodPut {
		body, _ := parseBody(r)
		if strings.TrimSpace(text(body["api_key"])) == "" {
			current := s.sunnyGetConfig(sunnyCfgRemail, defaultRemailConfig())
			if key := strings.TrimSpace(text(current["api_key"])); key != "" {
				body["api_key"] = key
			}
		}
		cfg := mergeConfig(defaultRemailConfig(), body)
		cfg["service_mode_explicit"] = true
		s.sunnySaveConfig(sunnyCfgRemail, cfg)
		cfg["api_key_configured"] = strings.TrimSpace(text(cfg["api_key"])) != ""
		cfg["api_key"] = ""
		writeJSON(w, http.StatusOK, cfg)
		return
	}
	if len(parts) != 1 || r.Method != http.MethodPost {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	cfg := s.sunnyGetConfig(sunnyCfgRemail, defaultRemailConfig())
	if body, _ := parseBody(r); body != nil {
		if strings.TrimSpace(text(body["api_key"])) == "" {
			body["api_key"] = text(cfg["api_key"])
		}
		cfg = mergeConfig(cfg, body)
	}
	client, err := newRemailClient(cfg)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var payload map[string]any
	switch parts[0] {
	case "profile":
		payload, err = client.profile(ctx)
	case "projects":
		payload, err = client.projects(ctx)
	case "check":
		payload, err = client.wallet(ctx)
		if err == nil {
			payload["ok"] = true
		}
	case "wallet":
		payload, err = client.wallet(ctx)
	default:
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

func remailPickupURL(baseURL, email, serviceToken string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	// Keep the mailbox address readable while escaping all other query data.
	encodedEmail := strings.ReplaceAll(url.QueryEscape(strings.TrimSpace(email)), "%40", "@")
	return base + "/v1/pickup?email=" + encodedEmail + "&token=" + url.QueryEscape(strings.TrimSpace(serviceToken))
}

// remailTokenPayload is retained for reading legacy mailbox records created
// before pickup URLs became the persisted credential format.
func remailTokenPayload(baseURL, apiKey string, order remailOrder) string {
	value := map[string]any{"base_url": baseURL, "api_key": apiKey, "order_no": order.OrderNo, "service_token": order.ServiceToken, "receive_until": order.ReceiveUntil}
	b, _ := json.Marshal(value)
	return string(b)
}

func remailOrderNoFromAccessKey(accessKey string) string {
	var payload map[string]any
	if json.Unmarshal([]byte(accessKey), &payload) == nil {
		return strings.TrimSpace(text(payload["order_no"]))
	}
	return ""
}

func remailServiceTokenFromAccessKey(accessKey string) string {
	var payload map[string]any
	if json.Unmarshal([]byte(accessKey), &payload) == nil {
		return strings.TrimSpace(text(payload["service_token"]))
	}
	return strings.TrimSpace(accessKey)
}

func remailBaseURLFromAccessKey(accessKey string) string {
	var payload map[string]any
	if json.Unmarshal([]byte(accessKey), &payload) == nil {
		return strings.TrimRight(strings.TrimSpace(text(payload["base_url"])), "/")
	}
	return ""
}

func remailClientFromAccessKey(accessKey string) (*remailClient, string, error) {
	accessKey = strings.TrimSpace(accessKey)
	if parsed, err := url.Parse(accessKey); err == nil && parsed.Scheme != "" && parsed.Host != "" {
		if !strings.EqualFold(parsed.Path, "/v1/pickup") {
			return nil, "", fmt.Errorf("Remail 查询 Key 必须是 /v1/pickup 地址")
		}
		if strings.TrimSpace(parsed.Query().Get("token")) == "" || strings.TrimSpace(parsed.Query().Get("email")) == "" {
			return nil, "", fmt.Errorf("Remail 查询 Key 缺少 email 或 token")
		}
		return &remailClient{baseURL: parsed.Scheme + "://" + parsed.Host, client: &http.Client{Timeout: 30 * time.Second}}, "", nil
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(accessKey), &payload); err != nil {
		return nil, "", fmt.Errorf("Remail 凭证格式无效")
	}
	baseURL := strings.TrimRight(strings.TrimSpace(text(payload["base_url"])), "/")
	apiKey := strings.TrimSpace(text(payload["api_key"]))
	orderNo := strings.TrimSpace(text(payload["order_no"]))
	if baseURL == "" || apiKey == "" || orderNo == "" {
		return nil, "", fmt.Errorf("Remail 凭证缺少 base_url、api_key 或 order_no")
	}
	return &remailClient{baseURL: baseURL, apiKey: apiKey, client: &http.Client{Timeout: 30 * time.Second}}, orderNo, nil
}

func remailMailItems(payload map[string]any, fallbackEmail string) []map[string]any {
	raw, _ := payload["items"].([]any)
	items := make([]map[string]any, 0, len(raw))
	for _, value := range raw {
		message, ok := value.(map[string]any)
		if !ok {
			continue
		}
		bodyPreview := firstText(message["bodyPreview"], message["body_preview"], message["body"], message["content"], message["html"])
		body := firstText(message["body"], message["text"], bodyPreview)
		otp := remailCodeFromPayload(message)
		item := map[string]any{
			"id": text(message["id"]), "email": firstText(message["recipient"], message["to"], fallbackEmail), "folder": "Remail",
			"subject": text(message["subject"]), "from": firstText(message["sender"], message["from"]), "to": firstText(message["recipient"], message["to"], fallbackEmail),
			"date": firstText(message["receivedAt"], message["received_at"], message["date"]), "body": body, "body_preview": bodyPreview,
			"raw_html": bodyPreview, "otp": otp, "source": "remail_api",
		}
		items = append(items, item)
	}
	return items
}

func remailLatestMail(accessKey, email string, limit int) (map[string]any, error) {
	accessKey = strings.TrimSpace(accessKey)
	if parsed, parseErr := url.Parse(accessKey); parseErr == nil && parsed.Scheme != "" && parsed.Host != "" && strings.EqualFold(parsed.Path, "/v1/pickup") {
		client := &http.Client{Timeout: 30 * time.Second}
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, parsed.String(), nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "SunnyRegister/1.0")
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("Remail 取件请求失败：%w", err)
		}
		defer resp.Body.Close()
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		if readErr != nil {
			return nil, readErr
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("Remail 取件请求失败：HTTP %d", resp.StatusCode)
		}
		var payload map[string]any
		if err := json.Unmarshal(raw, &payload); err != nil {
			return nil, fmt.Errorf("Remail 取件返回格式错误：%w", err)
		}
		items := remailMailItems(payload, firstText(parsed.Query().Get("email"), email))
		if limit < 1 || limit > 50 {
			limit = 5
		}
		if len(items) > limit {
			items = items[:limit]
		}
		return map[string]any{"email": firstText(parsed.Query().Get("email"), email), "mailbox_type": "remail", "mailbox_channel": "remail_api", "mail_protocol": "remail_api", "items": items, "count": len(items), "limit": limit}, nil
	}
	client, orderNo, err := remailClientFromAccessKey(accessKey)
	if err != nil {
		return nil, err
	}
	order, orderPayload, orderErr := client.order(context.Background(), orderNo)
	if orderErr != nil {
		return nil, orderErr
	}
	payload := orderPayload
	if order.VerificationCode == "" {
		query := url.Values{}
		query.Set("orderNo", orderNo)
		query.Set("serviceToken", order.ServiceToken)
		if pickup, err := client.request(context.Background(), http.MethodGet, "/v1/pickup", query, nil); err == nil {
			payload = pickup
			order.VerificationCode = remailCodeFromPayload(pickup)
		}
	}
	if items := remailMailItems(payload, email); len(items) > 0 {
		return map[string]any{"email": email, "mailbox_type": "remail", "mailbox_channel": "remail_api", "mail_protocol": "remail_api", "items": items, "count": len(items), "limit": limit}, nil
	}
	return map[string]any{"email": email, "mailbox_type": "remail", "mailbox_channel": "remail_api", "mail_protocol": "remail_api", "items": []map[string]any{{"id": orderNo, "email": email, "folder": "Remail", "subject": "Remail verification", "body": dumpJSON(payload), "body_preview": dumpJSON(payload), "raw_html": "", "otp": order.VerificationCode, "source": "remail_api", "date": order.LastMailReceived}}, "count": 1, "limit": limit}, nil
}

func remailCodeFromPayload(value any) string {
	if obj, ok := value.(map[string]any); ok {
		for _, key := range []string{"verificationCode", "verification_code", "otp", "code"} {
			candidate := strings.TrimSpace(text(obj[key]))
			if len(candidate) == 6 {
				valid := true
				for _, runeValue := range candidate {
					if runeValue < '0' || runeValue > '9' {
						valid = false
						break
					}
				}
				if valid {
					return candidate
				}
			}
		}
		for _, key := range []string{"bodyPreview", "body_preview", "body", "content", "html", "text"} {
			candidate := text(obj[key])
			if match := remailOTPPattern.FindStringSubmatch(candidate); len(match) > 1 {
				return match[1]
			}
		}
		for _, nested := range obj {
			if code := remailCodeFromPayload(nested); code != "" {
				return code
			}
		}
	} else if list, ok := value.([]any); ok {
		for _, nested := range list {
			if code := remailCodeFromPayload(nested); code != "" {
				return code
			}
		}
	}
	return ""
}

func (s *Server) validateRemailRegistration(body map[string]any) error {
	cfg := s.sunnyGetConfig(sunnyCfgRemail, defaultRemailConfig())
	if !boolValue(cfg["enabled"], false) {
		return fmt.Errorf("Remail 未启用，请先在邮箱配置中启用并保存")
	}
	if _, err := newRemailClient(cfg); err != nil {
		return err
	}
	if intValue(cfg["project_id"], 0) <= 0 {
		return fmt.Errorf("Remail 未配置项目 ID")
	}
	count := intValue(body["count"], 1)
	if count < 1 || count > 200 {
		return fmt.Errorf("Remail 获取邮箱数量必须在 1 到 200 之间")
	}
	return nil
}
