package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"
	"time"
)

const (
	sunnyAccessTokenCheckTaskType = "sunny_access_token_check"
	sunnyCfgMaintenance           = "account_maintenance"
)

const sunnyAccessTokenProbeEndpoint = "https://chatgpt.com/backend-api/wham/usage"

var sunnyProbeAccessTokenEndpoint = sunnyAccessTokenProbeEndpoint

func sunnyGoTaskType(taskType string) bool {
	return taskType == sunnyHealthTaskType || taskType == sunnyAccessTokenCheckTaskType || taskType == sunnySubscriptionTaskType || taskType == sunnyTrialTaskType || taskType == sunnyPaymentProbeTaskType || taskType == sunnyCheckoutTaskType
}

type sunnyAccessTokenCandidate struct {
	MailboxID   uint
	SessionJSON string
	SessionID   uint
	AccountID   uint
	Email       string
	AccessToken string
}

type sunnyAccessTokenResult struct {
	SessionID uint
	AccountID uint
	Email     string
	Status    string
	Error     string
}

func (s *Server) createSunnyAccessTokenRenewalTask(sourceTask *Task, source string, accountIDs []uint) Task {
	accountIDs = s.filterActiveSunnyRenewalAccounts(accountIDs)
	if len(accountIDs) == 0 {
		return Task{}
	}
	concurrency := s.sunnyATConcurrency()
	refreshPayload := s.sunnyTaskProxySnapshot(map[string]any{
		"account_ids": accountIDs, "automatic": true, "source": source, "source_task_id": sourceTask.ID,
		"execution_mode": "protocol", "protocol_challenge_strategy": "sentinel_protocol", "registration_stage": "register_only", "concurrency": concurrency, "probe_concurrency": s.sunnyBatchHealthCheckConcurrency(),
	})
	probeProxies := map[string]string{}
	probeProxyCandidates := map[string][]string{}
	var accounts []SunnyAccount
	s.db.Select("id", "email").Where("id IN ?", accountIDs).Find(&accounts)
	for _, account := range accounts {
		key := fmt.Sprint(account.ID)
		candidates := s.sunnyPurposeProxyURLs(sunnyProxyPurposeCommerce, account.Email, "", 2)
		if len(candidates) > 0 {
			probeProxies[key] = candidates[0]
			probeProxyCandidates[key] = candidates
		}
	}
	refreshPayload["liveness_proxy_by_account"] = probeProxies
	refreshPayload["liveness_proxy_candidates_by_account"] = probeProxyCandidates
	renewalTask := s.createTask("sunny_refresh_session", "sunny", refreshPayload, len(accountIDs))
	s.appendTaskEvent(sourceTask.ID, fmt.Sprintf("检测到 %d 个无效 AT，已创建续期任务", len(accountIDs)), "log", "warning", map[string]any{"renewal_task_id": renewalTask.ID})
	return renewalTask
}

func (s *Server) filterActiveSunnyRenewalAccounts(accountIDs []uint) []uint {
	requested := make(map[uint]bool, len(accountIDs))
	for _, accountID := range accountIDs {
		if accountID != 0 {
			requested[accountID] = true
		}
	}
	if len(requested) == 0 {
		return nil
	}
	var tasks []Task
	if err := s.db.Where("type = ? AND status NOT IN ?", "sunny_refresh_session", []string{TaskSucceeded, TaskFailed, TaskInterrupted, TaskCancelled}).Find(&tasks).Error; err != nil {
		return accountIDs
	}
	active := make(map[uint]bool)
	for _, task := range tasks {
		for _, accountID := range uintSlice(jsonMap(task.PayloadJSON)["account_ids"]) {
			active[accountID] = true
		}
	}
	filtered := make([]uint, 0, len(requested))
	seen := make(map[uint]bool)
	for _, accountID := range accountIDs {
		if accountID != 0 && !active[accountID] && !seen[accountID] {
			filtered = append(filtered, accountID)
			seen[accountID] = true
		}
	}
	return filtered
}

type sunnyConcurrencyConfigSpec struct {
	Key    string
	EnvKey string
}

var sunnyConcurrencyConfigSpecs = []sunnyConcurrencyConfigSpec{
	{Key: "batch_health_concurrency", EnvKey: "SUNNY_BATCH_HEALTHCHECK_CONCURRENCY"},
	{Key: "renewal_concurrency", EnvKey: "SUNNY_AT_RENEWAL_CONCURRENCY"},
	{Key: "rebind_concurrency"},
	{Key: "sub2_import_concurrency"},
	{Key: "trial_concurrency", EnvKey: "SUNNY_TRIAL_CONCURRENCY"},
	{Key: "payment_probe_concurrency", EnvKey: "SUNNY_PAYMENT_PROBE_CONCURRENCY"},
	{Key: "payment_country_concurrency", EnvKey: "SUNNY_PAYMENT_PROBE_COUNTRY_CONCURRENCY"},
	{Key: "add_ls_concurrency"},
	{Key: "at_concurrency", EnvKey: "SUNNY_ATCHECK_CONCURRENCY"},
	{Key: "health_concurrency", EnvKey: "SUNNY_HEALTHCHECK_CONCURRENCY"},
	{Key: "subscription_concurrency", EnvKey: "SUNNY_SUBSCRIPTION_CONCURRENCY"},
}

func sunnyScaledConcurrency(cpu, numerator, denominator int) int {
	if cpu < 1 {
		cpu = 1
	}
	value := (cpu*numerator + denominator - 1) / denominator
	if value < 1 {
		value = 1
	}
	return value
}

func defaultSunnyMaintenanceConfigForCPU(cpu int) map[string]any {
	return map[string]any{
		"health_enabled":              true,
		"health_time":                 "06:00",
		"health_frequency_hours":      24,
		"at_enabled":                  true,
		"at_time":                     "06:30",
		"at_frequency_hours":          24,
		"batch_health_concurrency":    sunnyScaledConcurrency(cpu, 1, 1),
		"renewal_concurrency":         sunnyScaledConcurrency(cpu, 1, 2),
		"rebind_concurrency":          sunnyScaledConcurrency(cpu, 3, 4),
		"sub2_import_concurrency":     sunnyScaledConcurrency(cpu, 1, 1),
		"trial_concurrency":           sunnyScaledConcurrency(cpu, 1, 1),
		"payment_probe_concurrency":   sunnyScaledConcurrency(cpu, 1, 2),
		"payment_country_concurrency": sunnyScaledConcurrency(cpu, 1, 2),
		"add_ls_concurrency":          sunnyScaledConcurrency(cpu, 3, 4),
		"at_concurrency":              sunnyScaledConcurrency(cpu, 1, 2),
		"health_concurrency":          sunnyScaledConcurrency(cpu, 1, 1),
		"subscription_concurrency":    sunnyScaledConcurrency(cpu, 3, 4),
	}
}

func defaultSunnyMaintenanceConfig() map[string]any {
	return defaultSunnyMaintenanceConfigForCPU(runtime.NumCPU())
}

func normalizeSunnyMaintenanceConfig(value map[string]any) (map[string]any, error) {
	config := mergeConfig(defaultSunnyMaintenanceConfig(), value)
	// Preserve the existing limits when splitting old shared settings. Once
	// saved, batch and scheduled limits can be changed independently.
	if _, exists := value["batch_health_concurrency"]; !exists {
		config["batch_health_concurrency"] = config["health_concurrency"]
	}
	if _, exists := value["renewal_concurrency"]; !exists {
		config["renewal_concurrency"] = config["at_concurrency"]
	}
	delete(config, "checkout_probe_concurrency")
	for _, key := range []string{"health_time", "at_time"} {
		textValue := strings.TrimSpace(text(config[key]))
		if _, err := time.Parse("15:04", textValue); err != nil {
			return nil, fmt.Errorf("%s 必须使用 HH:mm 格式", key)
		}
		config[key] = textValue
	}
	for _, key := range []string{"health_frequency_hours", "at_frequency_hours"} {
		value := intValue(config[key], 24)
		if value < 1 || value > 24*30 {
			return nil, fmt.Errorf("%s 必须在 1 到 720 小时之间", key)
		}
		config[key] = value
	}
	config["health_enabled"] = boolValue(config["health_enabled"], true)
	config["at_enabled"] = boolValue(config["at_enabled"], true)
	for _, spec := range sunnyConcurrencyConfigSpecs {
		concurrency := intValue(config[spec.Key], intValue(defaultSunnyMaintenanceConfig()[spec.Key], 1))
		if concurrency < 1 {
			return nil, fmt.Errorf("%s 必须是大于 0 的整数", spec.Key)
		}
		config[spec.Key] = concurrency
	}
	return config, nil
}

func (s *Server) loadSunnyMaintenanceConfig() map[string]any {
	config, err := normalizeSunnyMaintenanceConfig(s.sunnyGetConfig(sunnyCfgMaintenance, map[string]any{}))
	if err != nil {
		log.Printf("invalid account maintenance config, using defaults: %v", err)
		return defaultSunnyMaintenanceConfig()
	}
	return config
}

func (s *Server) sunnyMaintenanceSnapshot() map[string]any {
	s.maintenanceMu.RLock()
	defer s.maintenanceMu.RUnlock()
	return mergeConfig(defaultSunnyMaintenanceConfig(), s.maintenance)
}

func (s *Server) sunnyConfiguredConcurrency(key, envKey string) int {
	s.maintenanceMu.RLock()
	raw, configured := s.maintenance[key]
	s.maintenanceMu.RUnlock()
	if configured {
		return max(1, intValue(raw, 1))
	}
	if envKey != "" {
		if rawEnv := strings.TrimSpace(os.Getenv(envKey)); rawEnv != "" {
			return max(1, intValue(rawEnv, 1))
		}
	}
	return max(1, intValue(defaultSunnyMaintenanceConfig()[key], 1))
}

func (s *Server) sunnyATConcurrency() int {
	return s.sunnyConfiguredConcurrency("renewal_concurrency", "SUNNY_AT_RENEWAL_CONCURRENCY")
}

func (s *Server) sunnyAddLSConcurrency() int {
	return s.sunnyConfiguredConcurrency("add_ls_concurrency", "")
}

func (s *Server) sunnyRebindConcurrency() int {
	return s.sunnyConfiguredConcurrency("rebind_concurrency", "")
}

func (s *Server) sunnySub2ImportConcurrency() int {
	return s.sunnyConfiguredConcurrency("sub2_import_concurrency", "")
}

func (s *Server) sunnyMaintenanceConfigHandler(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		config, err := normalizeSunnyMaintenanceConfig(s.sunnyGetConfig(sunnyCfgMaintenance, map[string]any{}))
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, config)
	case http.MethodPut:
		body, err := parseBody(r)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		config, err := normalizeSunnyMaintenanceConfig(body)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		s.sunnySaveConfig(sunnyCfgMaintenance, config)
		s.maintenanceMu.Lock()
		s.maintenance = mergeConfig(defaultSunnyMaintenanceConfig(), config)
		s.maintenanceMu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"config": config, "restart_required": false, "effective_immediately": true})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func sunnyProbeAccessToken(accessToken, proxyURL string, meters ...*sunnyTrafficMeter) (string, error) {
	return sunnyProbeAccessTokenContext(context.Background(), accessToken, proxyURL, meters...)
}

func sunnyProbeAccessTokenContext(ctx context.Context, accessToken, proxyURL string, meters ...*sunnyTrafficMeter) (string, error) {
	return sunnyProbeAccessTokenUsageContext(ctx, accessToken, sunnyChatGPTAccountID(accessToken, ""), proxyURL, meters...)
}

func (s *Server) sunnyProbeAccessToken(accessToken, proxyURL string, meters ...*sunnyTrafficMeter) (string, error) {
	return s.sunnyProbeAccessTokenContext(context.Background(), accessToken, proxyURL, meters...)
}

func (s *Server) sunnyProbeAccessTokenContext(ctx context.Context, accessToken, proxyURL string, meters ...*sunnyTrafficMeter) (string, error) {
	return s.sunnyProbeAccountLivenessContext(ctx, accessToken, sunnyChatGPTAccountID(accessToken, ""), proxyURL, meters...)
}

func (s *Server) sunnyProbeAccountLivenessContext(ctx context.Context, accessToken, accountID, proxyURL string, meters ...*sunnyTrafficMeter) (string, error) {
	if status, err, handled := s.sunnyProbeAccessTokenViaWorkerContext(ctx, accessToken, accountID, proxyURL, meters...); handled {
		return status, err
	}
	status, err := sunnyProbeAccessTokenUsageContext(ctx, accessToken, accountID, proxyURL, meters...)
	if ctx.Err() != nil || status == "valid" || status == "invalid" || status == "deactivated" || strings.TrimSpace(proxyURL) == "" {
		return status, err
	}
	return sunnyProbeAccessTokenUsageContext(ctx, accessToken, accountID, "", meters...)
}

func sunnyLivenessRetryable(status string) bool {
	return status == "blocked" || status == "probe_failed"
}

// sunnyProbeAccountLivenessForAccountContext retries one inconclusive network/edge
// result through one different commerce proxy. Explicit auth failures are returned
// immediately so they can drive AT renewal without being hidden by proxy rotation.
func (s *Server) sunnyProbeAccountLivenessForAccountContext(ctx context.Context, accessToken, accountID, accountKey, proxyURL string, meters ...*sunnyTrafficMeter) (string, error) {
	proxies := make([]string, 0, 2)
	appendProxy := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" {
			return
		}
		for _, existing := range proxies {
			if existing == value {
				return
			}
		}
		if len(proxies) < 2 {
			proxies = append(proxies, value)
		}
	}
	appendProxy(proxyURL)
	for _, candidate := range s.sunnyPurposeProxyURLs(sunnyProxyPurposeCommerce, accountKey, "", 2) {
		appendProxy(candidate)
	}
	if len(proxies) == 0 {
		return s.sunnyProbeAccountLivenessContext(ctx, accessToken, accountID, "", meters...)
	}
	status, err := s.sunnyProbeAccountLivenessContext(ctx, accessToken, accountID, proxies[0], meters...)
	if ctx.Err() != nil || !sunnyLivenessRetryable(status) || len(proxies) == 1 {
		return status, err
	}
	firstErr := err
	secondStatus, secondErr := s.sunnyProbeAccountLivenessContext(ctx, accessToken, accountID, proxies[1], meters...)
	if secondErr != nil && firstErr != nil {
		return secondStatus, fmt.Errorf("首选代理测活失败：%v；切换备用代理后仍未确认：%v", firstErr, secondErr)
	}
	return secondStatus, secondErr
}

// sunnyProbeAccessTokenUsageContext checks the token against the usage endpoint
// used by the account liveness action.
func sunnyProbeAccessTokenUsageContext(ctx context.Context, accessToken, chatGPTAccountID, proxyURL string, meters ...*sunnyTrafficMeter) (string, error) {
	if strings.TrimSpace(accessToken) == "" {
		return "invalid", fmt.Errorf("账户缺少 Access Token，需要恢复登录凭证")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if strings.TrimSpace(proxyURL) != "" {
		proxy, err := url.Parse(proxyURL)
		if err != nil {
			return "probe_failed", fmt.Errorf("AT 测活代理配置无效: %w", err)
		}
		transport.Proxy = http.ProxyURL(proxy)
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Timeout:       30 * time.Second,
		Transport:     transport,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
	}
	if len(meters) > 0 && meters[0] != nil && strings.TrimSpace(proxyURL) != "" {
		client.Transport = &sunnyTrafficTransport{base: transport, meter: meters[0]}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sunnyProbeAccessTokenEndpoint, nil)
	if err != nil {
		return "probe_failed", err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(accessToken))
	req.Header.Set("Origin", "https://chatgpt.com")
	req.Header.Set("Referer", "https://chatgpt.com/")
	req.Header.Set("User-Agent", "codex_cli_rs/0.76.0")
	if accountID := strings.TrimSpace(chatGPTAccountID); accountID != "" {
		req.Header.Set("Chatgpt-Account-Id", accountID)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "probe_failed", fmt.Errorf("AT 官方接口检测失败: %w", err)
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if readErr != nil {
		return "probe_failed", fmt.Errorf("AT 测活响应读取失败: %w", readErr)
	}
	var payload map[string]any
	_ = json.Unmarshal(body, &payload)
	detail := compactATProbeDetail(resp.StatusCode, payload, body)
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return "valid", nil
	}
	if sunnyATResponseDeactivated(payload) {
		return "deactivated", fmt.Errorf("账户已停用: %s", detail)
	}
	if resp.StatusCode == http.StatusUnauthorized || atProbeAuthenticationError(payload) {
		return "invalid", fmt.Errorf("AT 无效或已过期: %s", detail)
	}
	if resp.StatusCode == http.StatusForbidden {
		return "blocked", fmt.Errorf("AT 测活请求被拒绝，有效性未确认: %s", detail)
	}
	return "probe_failed", fmt.Errorf("AT 测活未确认: %s", detail)
}

func sunnyATResponseDeactivated(payload map[string]any) bool {
	return sunnyATErrorContains(payload, []string{"account_deactivated", "account_disabled", "user_deactivated", "user_disabled", "account_suspended", "account_banned", "account has been deactivated", "account has been disabled", "account is deactivated", "account is disabled"})
}

// Match explicit upstream error fields. Generic words such as token or auth
// also appear in permission and quota errors and cannot establish expiry.
func sunnyATErrorContains(payload map[string]any, markers []string) bool {
	for _, key := range []string{"error", "detail", "code", "type", "message"} {
		switch value := payload[key].(type) {
		case map[string]any:
			if sunnyATErrorContains(value, markers) {
				return true
			}
		case string:
			for _, marker := range markers {
				if strings.Contains(strings.ToLower(value), marker) {
					return true
				}
			}
		}
	}
	return false
}

func (s *Server) sunnyProbeAccessTokenViaWorker(accessToken, proxyURL string, meters ...*sunnyTrafficMeter) (string, error, bool) {
	return s.sunnyProbeAccessTokenViaWorkerContext(context.Background(), accessToken, sunnyChatGPTAccountID(accessToken, ""), proxyURL, meters...)
}

func (s *Server) sunnyProbeAccessTokenViaWorkerContext(ctx context.Context, accessToken, accountID, proxyURL string, meters ...*sunnyTrafficMeter) (string, error, bool) {
	workerURL := strings.TrimRight(strings.TrimSpace(os.Getenv("PYTHON_WORKER_URL")), "/")
	if workerURL == "" {
		workerURL = "http://127.0.0.1:8765"
	}
	body, _ := json.Marshal(map[string]any{"access_token": accessToken, "proxy_url": proxyURL, "chatgpt_account_id": accountID})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, workerURL+"/probe-access-token", bytes.NewReader(body))
	if err != nil {
		return "", nil, false
	}
	req.Header.Set("Content-Type", "application/json")
	if token := secretValue("PYTHON_WORKER_TOKEN", "PYTHON_WORKER_TOKEN_FILE"); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := (&http.Client{Timeout: 65 * time.Second}).Do(req)
	if err != nil {
		return "", nil, false
	}
	defer resp.Body.Close()
	responseBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if readErr != nil || resp.StatusCode == http.StatusNotFound {
		return "", nil, false
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", nil, false
	}
	var payload map[string]any
	if json.Unmarshal(responseBody, &payload) != nil {
		return "", nil, false
	}
	status := strings.TrimSpace(text(payload["status"]))
	if status != "valid" && status != "invalid" && status != "blocked" && status != "probe_failed" && status != "deactivated" {
		return "", nil, false
	}
	if len(meters) > 0 && meters[0] != nil {
		traffic, _ := payload["traffic"].(map[string]any)
		meters[0].addExternal(int64(intValue(traffic["total_bytes"], 0)))
	}
	message := strings.TrimSpace(text(payload["error"]))
	if message != "" {
		return status, fmt.Errorf("%s", message), true
	}
	return status, nil, true
}

func atProbeAuthenticationError(payload map[string]any) bool {
	return sunnyATErrorContains(payload, []string{"token_expired", "expired_token", "token_invalidated", "token_revoked", "invalid_token", "invalid_access_token", "invalid access token", "token has expired", "token is expired", "token has been invalidated", "token has been revoked", "authentication token has been invalidated", "invalid_grant"})
}

func compactATProbeDetail(status int, payload map[string]any, body []byte) string {
	if errorValue, ok := payload["error"].(map[string]any); ok {
		parts := []string{}
		for _, key := range []string{"code", "type", "message"} {
			if value := strings.TrimSpace(text(errorValue[key])); value != "" {
				parts = append(parts, key+"="+value)
			}
		}
		if len(parts) > 0 {
			return fmt.Sprintf("HTTP %d, %s", status, strings.Join(parts, ", "))
		}
	}
	preview := strings.TrimSpace(string(body))
	if len(preview) > 300 {
		preview = preview[:300] + "..."
	}
	if preview == "" {
		preview = "empty response"
	}
	return fmt.Sprintf("HTTP %d, %s", status, preview)
}

func (s *Server) sunnyAccessTokenCheckConcurrency(scheduled bool) int {
	if scheduled {
		return s.sunnyConfiguredConcurrency("at_concurrency", "SUNNY_ATCHECK_CONCURRENCY")
	}
	return s.sunnyBatchHealthCheckConcurrency()
}

func (s *Server) sunnyAccessTokenCandidates(ids []uint, scheduled bool) ([]sunnyAccessTokenCandidate, int, error) {
	rows, skipped, err := s.sunnyHealthCandidates(ids, scheduled)
	if err != nil {
		return nil, skipped, err
	}
	if scheduled {
		eligible := rows[:0]
		for _, row := range rows {
			if strings.TrimSpace(row.HealthCheckStatus) != "alive" {
				skipped++
				continue
			}
			eligible = append(eligible, row)
		}
		rows = eligible
	}
	candidates := make([]sunnyAccessTokenCandidate, 0, len(rows))
	for _, row := range rows {
		candidates = append(candidates, sunnyAccessTokenCandidate{
			SessionID: row.SessionID, AccountID: row.AccountID, MailboxID: row.MailboxID,
			Email: row.Email, AccessToken: row.AccessToken, SessionJSON: row.SessionJSON,
		})
	}
	return candidates, skipped, nil
}

func (s *Server) createSunnyAccessTokenCheckTask(body map[string]any) (Task, error) {
	s.atCheckMu.Lock()
	defer s.atCheckMu.Unlock()

	ids := uintSlice(body["session_ids"])
	scheduled := boolValue(body["scheduled"], false)
	if len(ids) == 0 && !scheduled {
		return Task{}, fmt.Errorf("请选择需要检测 AT 的账户")
	}
	var activeTasks []Task
	s.db.Where("type = ? AND status NOT IN ?", sunnyAccessTokenCheckTaskType, []string{TaskSucceeded, TaskFailed, TaskInterrupted, TaskCancelled}).Find(&activeTasks)
	if scheduled && len(activeTasks) > 0 {
		return Task{}, fmt.Errorf("已有 AT 检测任务正在执行，请稍候")
	}
	activeLimit := intValue(strings.TrimSpace(os.Getenv("SUNNY_ATCHECK_ACTIVE_TASKS")), 4)
	if activeLimit < 1 {
		activeLimit = 1
	}
	if activeLimit > 12 {
		activeLimit = 12
	}
	requested := map[uint]bool{}
	for _, id := range ids {
		requested[id] = true
	}
	for _, activeTask := range activeTasks {
		activePayload := jsonMap(activeTask.PayloadJSON)
		if boolValue(activePayload["scheduled"], false) {
			return Task{}, fmt.Errorf("定时 AT 检测任务正在执行，请稍候")
		}
		for _, activeID := range uintSlice(activePayload["session_ids"]) {
			if requested[activeID] {
				return Task{}, fmt.Errorf("选中的账户已有 AT 检测任务正在执行")
			}
		}
	}
	if len(activeTasks) >= activeLimit {
		return Task{}, fmt.Errorf("AT 检测并发任务已达到上限 %d，请稍候", activeLimit)
	}
	candidates, skipped, err := s.sunnyAccessTokenCandidates(ids, scheduled)
	if err != nil {
		return Task{}, err
	}
	payload := map[string]any{"session_ids": ids, "scheduled": scheduled, "skipped": skipped}
	return s.createTask(sunnyAccessTokenCheckTaskType, "sunny", payload, len(candidates)), nil
}

func (s *Server) executeSunnyAccessTokenCheckTask(task *Task, payload map[string]any) {
	task.Status = TaskRunning
	task.StartedAt = sql.NullTime{Time: time.Now(), Valid: true}
	s.db.Save(task)
	ctx, cancel := s.taskCancellationContext(task)
	defer cancel()
	candidates, skipped, err := s.sunnyAccessTokenCandidates(uintSlice(payload["session_ids"]), boolValue(payload["scheduled"], false))
	if err != nil {
		s.failSunnyAccessTokenCheckTask(task, err.Error())
		return
	}
	result := map[string]any{"requested": len(candidates), "valid": 0, "invalid": 0, "failed": 0, "skipped": skipped, "items": []any{}}
	if len(candidates) == 0 {
		s.completeSunnyAccessTokenCheckTask(task, result)
		return
	}
	invalidAccounts := []uint{}
	invalidSessions := []uint{}
	seenAccounts := map[uint]bool{}
	accountBySession := make(map[uint]uint, len(candidates))
	ownerBySession := make(map[uint]sunnyHealthCandidate, len(candidates))
	for _, candidate := range candidates {
		accountBySession[candidate.SessionID] = candidate.AccountID
		ownerBySession[candidate.SessionID] = sunnyHealthCandidate{SessionID: candidate.SessionID, AccountID: candidate.AccountID, MailboxID: candidate.MailboxID, Email: candidate.Email, AccessToken: candidate.AccessToken, SessionJSON: candidate.SessionJSON}
	}
	items := make([]any, 0, len(candidates))
	concurrency := s.sunnyAccessTokenCheckConcurrency(boolValue(payload["scheduled"], false))
	results := streamSunnyWorkerPoolContext(ctx, candidates, concurrency, func(candidate sunnyAccessTokenCandidate) sunnyAccessTokenResult {
		meter := &sunnyTrafficMeter{}
		status, probeErr := s.sunnyProbeAccountLivenessForAccountContext(ctx, candidate.AccessToken, sunnyChatGPTAccountID(candidate.AccessToken, candidate.SessionJSON), candidate.Email, s.sunnyPurposeProxyURL(sunnyProxyPurposeCommerce, candidate.Email, ""), meter)
		message := ""
		if probeErr != nil {
			message = probeErr.Error()
		}
		s.recordSunnyProxyTraffic(candidate.SessionID, candidate.Email, meter.totalBytes())
		return sunnyAccessTokenResult{SessionID: candidate.SessionID, AccountID: candidate.AccountID, Email: candidate.Email, Status: status, Error: message}
	})
	for outcome := range results {
		if ctx.Err() != nil {
			break
		}
		now := time.Now()
		item := map[string]any{"session_id": outcome.SessionID, "email": outcome.Email, "status": outcome.Status}
		if outcome.Error != "" {
			item["error"] = outcome.Error
		}
		owner := ownerBySession[outcome.SessionID]
		if err := s.persistSunnyHealthCheck(owner, sunnyHealthStatusForProbe(outcome.Status), outcome.Error, sunnyATStatusForProbe(outcome.Status), now); err != nil {
			outcome.Status, outcome.Error = "probe_failed", err.Error()
		}
		item["status"], item["error"] = outcome.Status, outcome.Error
		switch outcome.Status {
		case "deactivated":
			result["failed"] = result["failed"].(int) + 1
			s.appendAccountTaskEvent(task.ID, outcome.Email, "session", "access_token.account_deactivated", fmt.Sprintf("账户 %s：已停用，%s", outcome.Email, outcome.Error), "warning", item)
		case "valid":
			result["valid"] = result["valid"].(int) + 1
			s.appendAccountTaskEvent(task.ID, outcome.Email, "session", "access_token.valid", fmt.Sprintf("账户 %s：Access Token 有效", outcome.Email), "info", item)
		case "invalid":
			result["invalid"] = result["invalid"].(int) + 1
			invalidSessions = append(invalidSessions, outcome.SessionID)
			if outcome.AccountID != 0 && !seenAccounts[outcome.AccountID] {
				seenAccounts[outcome.AccountID] = true
				invalidAccounts = append(invalidAccounts, outcome.AccountID)
			}
			s.appendAccountTaskEvent(task.ID, outcome.Email, "session", "access_token.invalid", fmt.Sprintf("账户 %s：Access Token 无效，%s", outcome.Email, outcome.Error), "warning", item)
		case "blocked":
			result["skipped"] = result["skipped"].(int) + 1
			s.appendAccountTaskEvent(task.ID, outcome.Email, "session", "access_token.probe_blocked", fmt.Sprintf("账户 %s：AT 检测被上游边缘拦截，未确认令牌失效", outcome.Email), "warning", item)
		default:
			result["failed"] = result["failed"].(int) + 1
			s.appendAccountTaskEvent(task.ID, outcome.Email, "session", "access_token.check_failed", fmt.Sprintf("账户 %s：AT 检测失败，%s", outcome.Email, outcome.Error), "warning", item)
		}
		items = append(items, item)
		task.ProgressCurrent++
		s.persistTaskProgress(task, intValue(result["valid"], 0)+intValue(result["invalid"], 0), intValue(result["failed"], 0), now)
	}
	result["items"] = items
	if s.finishCancelledTask(task, result, "用户已停止 AT 检测任务") {
		return
	}
	if len(invalidAccounts) > 0 {
		renewalAccounts := s.filterActiveSunnyRenewalAccounts(invalidAccounts)
		if len(renewalAccounts) > 0 {
			renewalTask := s.createSunnyAccessTokenRenewalTask(task, "access_token_check", renewalAccounts)
			if renewalTask.ID != "" {
				queuedAccounts := make(map[uint]bool, len(renewalAccounts))
				for _, accountID := range renewalAccounts {
					queuedAccounts[accountID] = true
				}
				queuedSessions := make([]uint, 0, len(invalidSessions))
				for _, sessionID := range invalidSessions {
					if queuedAccounts[accountBySession[sessionID]] {
						queuedSessions = append(queuedSessions, sessionID)
					}
				}
				result["renewal_task_id"] = renewalTask.ID
				result["renewal_queued"] = len(renewalAccounts)
				result["invalid_session_ids"] = queuedSessions
			}
		}
	}
	s.completeSunnyAccessTokenCheckTask(task, result)
}

func (s *Server) failSunnyAccessTokenCheckTask(task *Task, message string) {
	task.Status = TaskFailed
	task.Error = message
	task.ErrorCount = task.ProgressTotal
	task.FinishedAt = sql.NullTime{Time: time.Now(), Valid: true}
	task.ResultJSON = dumpJSON(map[string]any{"requested": task.ProgressTotal, "valid": 0, "invalid": 0, "failed": task.ProgressTotal, "skipped": 0})
	s.db.Save(task)
	s.appendTaskEvent(task.ID, message, "log", "error", nil)
}

func (s *Server) completeSunnyAccessTokenCheckTask(task *Task, result map[string]any) {
	task.Status = TaskSucceeded
	task.SuccessCount = intValue(result["valid"], 0) + intValue(result["invalid"], 0)
	task.ErrorCount = intValue(result["failed"], 0)
	task.ResultJSON = dumpJSON(result)
	task.FinishedAt = sql.NullTime{Time: time.Now(), Valid: true}
	s.db.Save(task)
	s.appendTaskEvent(task.ID, "AT 检测任务完成", "log", "info", result)
}

func sunnyScheduledTaskDue(now time.Time, timeText string, frequencyHours int, latest *time.Time) bool {
	location := scheduleLocation()
	now = now.In(location)
	configured, err := time.ParseInLocation("15:04", timeText, location)
	if err != nil {
		return false
	}
	anchor := time.Date(now.Year(), now.Month(), now.Day(), configured.Hour(), configured.Minute(), 0, 0, location)
	if latest == nil {
		return !now.Before(anchor)
	}
	return !now.Before(latest.In(location).Add(time.Duration(frequencyHours) * time.Hour))
}

func (s *Server) latestScheduledTaskTime(taskType string) *time.Time {
	var tasks []Task
	s.db.Where("type = ?", taskType).Order("created_at desc").Limit(30).Find(&tasks)
	for _, task := range tasks {
		if boolValue(jsonMap(task.PayloadJSON)["scheduled"], false) {
			created := task.CreatedAt.In(scheduleLocation())
			return &created
		}
	}
	return nil
}

func (s *Server) sunnyMaybeScheduleAccessTokenCheck() {
	config := s.sunnyMaintenanceSnapshot()
	if !boolValue(config["at_enabled"], true) {
		return
	}
	var healthTasks int64
	s.db.Model(&Task{}).Where("type = ? AND status NOT IN ?", sunnyHealthTaskType, []string{TaskSucceeded, TaskFailed, TaskInterrupted, TaskCancelled}).Count(&healthTasks)
	if healthTasks > 0 {
		return
	}
	now := time.Now().In(scheduleLocation())
	if !sunnyScheduledTaskDue(now, text(config["at_time"]), intValue(config["at_frequency_hours"], 24), s.latestScheduledTaskTime(sunnyAccessTokenCheckTaskType)) {
		return
	}
	if _, err := s.createSunnyAccessTokenCheckTask(map[string]any{"scheduled": true}); err != nil && !strings.Contains(err.Error(), "正在执行") {
		log.Printf("scheduled AT check skipped: %v", err)
	}
}
