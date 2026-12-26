package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const defaultPayCoreURL = "http://127.0.0.1:8787/v1"

// Keep the write-only key outside database dumps, task payloads and API responses.
type payCoreSettings struct {
	BaseURL        string `json:"base_url"`
	APIKey         string `json:"api_key"`
	DefaultPlan    string `json:"default_plan"`
	DefaultCountry string `json:"default_country"`
	AutoStart      bool   `json:"auto_start"`
}

func payCoreConfigPath() string {
	return fallback(strings.TrimSpace(os.Getenv("PAYCORE_CONFIG_FILE")), filepath.Join("data", "paycore.json"))
}

func payCorePinnedURL() string {
	return strings.TrimRight(strings.TrimSpace(os.Getenv("PAYCORE_BASE_URL")), "/")
}
func payCoreExternalKey() bool {
	return strings.TrimSpace(os.Getenv("PAYCORE_API_KEY")) != "" || strings.TrimSpace(os.Getenv("PAYCORE_API_KEY_FILE")) != ""
}

func (cfg payCoreSettings) public() map[string]any {
	return map[string]any{
		"base_url": cfg.BaseURL, "configured": cfg.APIKey != "", "key_managed": payCoreExternalKey(),
		"url_managed": payCorePinnedURL() != "" || payCoreExternalKey(), "session_enabled": payCorePinnedURL() != "",
		"default_plan": cfg.DefaultPlan, "default_country": cfg.DefaultCountry, "auto_start": cfg.AutoStart,
	}
}

func validPayCoreURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#") || u.RawPath != "" ||
		(u.Scheme != "http" && u.Scheme != "https") || !strings.HasSuffix(u.Path, "/v1") || strings.Contains(u.Path, "..") || len(raw) > 512 {
		return false
	}
	// A panel setting must never redirect a server-managed secret to a different origin.
	if pinned := payCorePinnedURL(); pinned != "" {
		return raw == pinned
	}
	if payCoreExternalKey() {
		return raw == defaultPayCoreURL
	}
	return u.Path == "/v1" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "::1" || u.Hostname() == "localhost" || u.Hostname() == "host.docker.internal")
}

func loadPayCoreSettings() (payCoreSettings, error) {
	cfg := payCoreSettings{BaseURL: defaultPayCoreURL, DefaultPlan: "plus", DefaultCountry: "ph", AutoStart: true}
	data, err := os.ReadFile(payCoreConfigPath())
	if err == nil {
		if json.Unmarshal(data, &cfg) != nil {
			return cfg, errors.New("无法解析 PayCore 配置文件")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return cfg, errors.New("无法读取 PayCore 配置文件")
	}
	if !payCorePlanCountry(cfg.DefaultPlan, cfg.DefaultCountry) {
		cfg.DefaultPlan, cfg.DefaultCountry = "plus", "ph"
	}
	base := payCorePinnedURL()
	if base == "" && payCoreExternalKey() {
		base = defaultPayCoreURL
	}
	if base != "" && base != cfg.BaseURL {
		cfg.BaseURL, cfg.APIKey = base, ""
	}
	if !validPayCoreURL(cfg.BaseURL) {
		return cfg, errors.New("请检查 PAYCORE_BASE_URL，应为以 /v1 结尾的 PayCore 服务地址")
	}
	if payCoreExternalKey() {
		cfg.APIKey = secretValue("PAYCORE_API_KEY", "PAYCORE_API_KEY_FILE")
		if cfg.APIKey == "" {
			return cfg, errors.New("无法读取 PayCore 服务密钥")
		}
	}
	return cfg, nil
}

func savePayCoreSettings(cfg payCoreSettings) error {
	if payCoreExternalKey() {
		cfg.APIKey = ""
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	name := payCoreConfigPath()
	dir := filepath.Dir(name)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".paycore-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), name)
}

func (s *Server) updatePayCoreSettings(w http.ResponseWriter, r *http.Request) {
	var input struct {
		payCoreSettings
		ClearKey bool `json:"clear_key"`
	}
	if !readPayCoreBody(w, r, &input) {
		return
	}
	s.payCoreMu.Lock()
	defer s.payCoreMu.Unlock()
	current, err := loadPayCoreSettings()
	if err != nil {
		writeError(w, 500, err.Error())
		return
	}
	cfg := input.payCoreSettings
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	cfg.APIKey = strings.TrimSpace(cfg.APIKey)
	switch {
	case !validPayCoreURL(cfg.BaseURL):
		writeError(w, 400, "请输入本机 PayCore /v1 地址。其他地址请在服务端设置 PAYCORE_BASE_URL")
		return
	case !payCorePlanCountry(cfg.DefaultPlan, cfg.DefaultCountry):
		writeError(w, 400, "默认套餐或账单国家无效")
		return
	case payCoreExternalKey() && (cfg.APIKey != "" || input.ClearKey):
		writeError(w, 400, "密钥由服务端管理")
		return
	case (cfg.APIKey != "" && input.ClearKey) || len(cfg.APIKey) > 1024 || strings.ContainsAny(cfg.APIKey, "\r\n\x00"):
		writeError(w, 400, "PayCore 密钥无效")
		return
	case !input.ClearKey && cfg.APIKey == "" && current.BaseURL != cfg.BaseURL && current.APIKey != "":
		writeError(w, 400, "更换地址时请重新填写密钥或明确清除旧密钥")
		return
	case cfg.APIKey == "" && !input.ClearKey:
		cfg.APIKey = current.APIKey
	}
	if err := savePayCoreSettings(cfg); err != nil {
		writeError(w, 500, "写入 PayCore 配置失败，请检查数据目录权限")
		return
	}
	writeJSON(w, 200, cfg.public())
}

var payCoreHTTP = &http.Client{
	Timeout:       40 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type payCoreReply struct {
	OK      *bool           `json:"ok"`
	Error   string          `json:"error"`
	Detail  json.RawMessage `json:"detail"`
	RawCode string          `json:"raw_code"`
	Service string          `json:"service"`
	Version string          `json:"version"`
	Domains []struct {
		Domain string `json:"domain"`
	} `json:"domains"`
	Balances []struct {
		Currency string      `json:"currency"`
		Balance  json.Number `json:"balance"`
	} `json:"balances"`
	Accounts []struct {
		ID    uint   `json:"id"`
		Email string `json:"email"`
		Plan  string `json:"plan_type"`
	} `json:"accounts"`
	Proxies []struct {
		ID      uint   `json:"id"`
		Country string `json:"country"`
		Status  string `json:"status"`
		ExitIP  string `json:"exit_ip"`
		Latency int    `json:"latency_ms"`
	} `json:"proxies"`
	Domain      string `json:"domain"`
	Country     string `json:"country"`
	Plan        string `json:"plan"`
	AmountMinor *int64 `json:"amount_minor"`
	Currency    string `json:"currency"`
	Pending     bool   `json:"pending"`
	TaskID      string `json:"task_id"`
	Status      string `json:"status"`
	ErrorCode   string `json:"error_code"`
	CardMasked  string `json:"card_masked"`
	ExitIP      string `json:"proxy_exit_ip"`
}

// Never pass upstream exception text, request URLs or raw responses through to clients.
type payCoreError struct {
	message   string
	uncertain bool
}

func (e *payCoreError) Error() string { return e.message }

func payCoreFailure(status int, reply payCoreReply) *payCoreError {
	raw := reply.Error + " " + reply.RawCode + " " + string(reply.Detail)
	switch {
	case status == 401 || status == 403:
		return &payCoreError{"PayCore 密钥无效或没有访问权限", false}
	case strings.Contains(raw, "CARD_PLATFORM_NOT_CONFIGURED") || strings.Contains(raw, "未对接卡台"):
		return &payCoreError{"CARD_PLATFORM_NOT_CONFIGURED · PayCore 尚未接入卡台", false}
	case strings.Contains(raw, "缺少支付卡"):
		return &payCoreError{"PayCore 缺少支付卡，请填写已保存的卡 ID 或检查卡台配置", false}
	case strings.Contains(raw, "api_v1_keys"):
		return &payCoreError{"PayCore 服务端尚未配置 api_v1_keys", false}
	case status == 409:
		return &payCoreError{"PayCore 拒绝了请求，请检查账户状态及订单是否已更新", false}
	case status == 404:
		return &payCoreError{"PayCore 地址或任务不存在", false}
	case status == 400 || status == 422 || (status >= 200 && status < 300):
		return &payCoreError{"PayCore 未接受请求，请核对套餐、地区、账户和支付配置", false}
	default:
		return &payCoreError{fmt.Sprintf("PayCore 返回异常（HTTP %d）", status), true}
	}
}

func (cfg payCoreSettings) call(ctx context.Context, method, path string, input any) (payCoreReply, error) {
	var reply payCoreReply
	var body io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return reply, &payCoreError{"PayCore 参数无效", false}
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, cfg.BaseURL+path, body)
	if err != nil {
		return reply, &payCoreError{"PayCore 地址无效", false}
	}
	req.Header.Set("X-API-Key", cfg.APIKey)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := payCoreHTTP.Do(req)
	if err != nil {
		return reply, &payCoreError{"无法连接 PayCore，请检查服务地址和网络", true}
	}
	defer resp.Body.Close()
	const limit = 2 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(data) > limit {
		return reply, &payCoreError{"读取 PayCore 响应失败", true}
	}
	parseErr := json.Unmarshal(data, &reply)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return reply, payCoreFailure(resp.StatusCode, reply)
	}
	if parseErr != nil || reply.OK == nil {
		return reply, &payCoreError{"PayCore 响应格式异常，请检查 /v1 地址", true}
	}
	if !*reply.OK {
		return reply, payCoreFailure(resp.StatusCode, reply)
	}
	return reply, nil
}

var payCoreCode = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
