package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type payCoreProduct struct {
	Domain   string `json:"domain"`
	Plan     string `json:"plan"`
	Country  string `json:"country"`
	Standard int    `json:"standard"`
	Premium  int    `json:"premium"`
	Quantity int    `json:"quantity"`
}

type payCorePrice struct {
	AmountMinor int64  `json:"amount_minor"`
	Currency    string `json:"currency"`
	Pending     bool   `json:"pending"`
}

// Match the reference domain guards. Some countries accept a pending quote,
// so country eligibility and a fixed amount are deliberately independent.
var payCorePlans = []string{"plus", "go", "pro5", "pro20", "promax"}
var payCorePlanCountries = map[string][]string{
	"plus":   {"ph", "jp", "ca", "us", "gb", "au", "sg", "mx", "br"},
	"go":     {"ph", "eg", "jp", "ca", "us", "gb", "au", "sg", "mx", "br"},
	"pro5":   {"jp", "ca", "us", "gb", "au", "sg", "mx", "br"},
	"pro20":  {"ph", "jp", "ca", "us", "gb", "au", "sg", "mx", "br"},
	"promax": {"jp", "ca", "us", "gb", "au", "sg", "mx", "br"},
}
var payCoreCountries = map[string][]string{
	"subscribe":      payCorePlanCountries["go"], // Superset of the subscription regions.
	"business":       {"ph", "eg", "cl", "jp"},
	"codex_credit":   {"ph"},
	"upgrade_pro5":   {"ph", "eg", "cl", "us", "gb", "au", "sg", "mx", "br"},
	"upgrade_pro20":  {"ph", "jp", "ca", "us", "gb", "au", "sg", "mx", "br"},
	"upgrade_promax": {"ph", "cl", "us", "gb", "au", "sg", "mx", "br"},
}

func payCorePlanCountry(plan, country string) bool {
	return slices.Contains(payCorePlanCountries[plan], country)
}

func payCoreCountry(domain, country string) bool {
	return slices.Contains(payCoreCountries[domain], country)
}

// PayCore's quote endpoint and its order builder use different field names.
// Build both from a single validated product so seat counts and quantities agree.
func (product payCoreProduct) params() (url.Values, map[string]any, error) {
	if !payCoreCountry(product.Domain, product.Country) {
		return nil, nil, errors.New("不支持的支付业务或账单国家")
	}
	if (product.Domain != "subscribe" && product.Plan != "") ||
		(product.Domain != "business" && (product.Standard != 0 || product.Premium != 0)) ||
		(product.Domain != "codex_credit" && product.Quantity != 0) {
		return nil, nil, errors.New("请移除当前业务不使用的套餐、席位或额度参数")
	}
	query := url.Values{"domain": {product.Domain}, "country": {product.Country}}
	params := map[string]any{"billing_country": product.Country}
	switch product.Domain {
	case "subscribe":
		if !payCorePlanCountry(product.Plan, product.Country) {
			return nil, nil, errors.New("不支持的订阅套餐")
		}
		query.Set("plan", product.Plan)
		params["subscribe_plan"] = product.Plan
	case "business":
		if product.Standard < 1 || product.Standard > 200 || product.Premium < 0 || product.Premium > 199 || product.Standard+product.Premium < 2 || product.Standard+product.Premium > 200 {
			return nil, nil, errors.New("Business 需要 2–200 个席位，至少包含一个标准席位")
		}
		query.Set("standard", strconv.Itoa(product.Standard))
		query.Set("premium", strconv.Itoa(product.Premium))
		params["business_standard_seats"], params["business_premium_seats"] = product.Standard, product.Premium
	case "codex_credit":
		if product.Quantity < 250 || product.Quantity > 250000 || product.Quantity%250 != 0 {
			return nil, nil, errors.New("Codex 额度须为 250–250000 之间的 250 的倍数")
		}
		query.Set("quantity", strconv.Itoa(product.Quantity))
		params["credit_quantity"] = product.Quantity
	}
	return query, params, nil
}

var payCoreCurrency = regexp.MustCompile(`^[A-Z]{3}$`)

func (cfg payCoreSettings) price(ctx context.Context, product payCoreProduct) (payCorePrice, error) {
	query, _, err := product.params()
	if err != nil {
		return payCorePrice{}, err
	}
	reply, err := cfg.call(ctx, "GET", "/price?"+query.Encode(), nil)
	if err != nil {
		return payCorePrice{}, err
	}
	if reply.Domain != product.Domain || reply.Country != product.Country || (product.Domain == "subscribe" && reply.Plan != product.Plan) ||
		reply.AmountMinor == nil || *reply.AmountMinor < 0 || !payCoreCurrency.MatchString(reply.Currency) {
		return payCorePrice{}, errors.New("PayCore 报价与所选业务、地区或币种不符")
	}
	return payCorePrice{*reply.AmountMinor, reply.Currency, reply.Pending}, nil
}

func readPayCoreBody(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil || dec.Decode(new(json.RawMessage)) != io.EOF {
		writeError(w, 400, "请求参数无效，请检查字段与数据格式")
		return false
	}
	return true
}

func (cfg payCoreSettings) accounts(ctx context.Context, status string) (payCoreReply, error) {
	if status != "" && !payCoreCode.MatchString(status) {
		return payCoreReply{}, errors.New("无效的账户筛选条件")
	}
	return cfg.call(ctx, "GET", "/accounts?limit=500&status="+url.QueryEscape(status), nil)
}

func (s *Server) handlePayCore(w http.ResponseWriter, r *http.Request, path string) {
	if path == "settings" && r.Method == "POST" {
		s.updatePayCoreSettings(w, r)
		return
	}
	if path == "orders" && r.Method == "GET" {
		s.listPayCoreOrders(w, r)
		return
	}
	cfg, err := loadPayCoreSettings()
	if err != nil {
		writeError(w, 500, err.Error())
		return
	}
	if path == "settings" && r.Method == "GET" {
		info := cfg.public()
		info["plans"] = payCorePlans
		info["plan_countries"] = payCorePlanCountries
		info["countries"] = payCoreCountries
		writeJSON(w, 200, info)
		return
	}
	if cfg.APIKey == "" {
		writeError(w, 400, "请先配置 PayCore API Key")
		return
	}
	if r.Method == "POST" {
		switch path {
		case "price":
			var product payCoreProduct
			if !readPayCoreBody(w, r, &product) {
				return
			}
			price, err := cfg.price(r.Context(), product)
			if err != nil {
				writeError(w, 422, err.Error())
				return
			}
			writeJSON(w, 200, map[string]any{"price": price, "request_id": randomID("pc"), "base_url": cfg.BaseURL})
			return
		case "orders":
			s.createPayCoreOrder(w, r, cfg)
			return
		case "orders/sync-active":
			count, failures, err := s.syncPayCoreActive(r.Context(), cfg)
			if errors.Is(err, errPayCoreSyncBusy) {
				writeError(w, 409, err.Error())
				return
			}
			if err != nil {
				writeError(w, 500, "读取活动订单失败")
				return
			}
			writeJSON(w, 200, map[string]int{"synced": count, "failed": failures})
			return
		}
		if strings.HasPrefix(path, "orders/") {
			s.payCoreOrderAction(w, r, cfg, path)
			return
		}
	}
	if r.Method != "GET" {
		writeError(w, 405, "method not allowed")
		return
	}
	if path == "local-accounts" {
		if payCorePinnedURL() == "" {
			writeError(w, 403, "请先在服务端指定可信的 PAYCORE_BASE_URL")
			return
		}
		var rows []struct {
			ID    uint   `json:"id"`
			Email string `json:"email"`
		}
		query := sunnyUniqueSessionIdentityScope(s.db.Model(&SunnySession{})).Select("id,email").Where("COALESCE(access_token,'') <> '' OR COALESCE(session_json,'') NOT IN ('','{}')")
		if search := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("search"))); search != "" {
			query = query.Where("LOWER(email) LIKE ?", "%"+search+"%")
		}
		if query.Order("updated_at desc, id desc").Limit(300).Find(&rows).Error != nil {
			writeError(w, 500, "读取本地账户失败")
			return
		}
		writeJSON(w, 200, map[string]any{"accounts": rows})
		return
	}
	var reply payCoreReply
	switch path {
	case "ping", "plans", "balance":
		reply, err = cfg.call(r.Context(), "GET", "/"+path, nil)
	case "accounts":
		reply, err = cfg.accounts(r.Context(), r.URL.Query().Get("status"))
	case "proxies":
		country := r.URL.Query().Get("country")
		if country != "" && !payCoreCountry("subscribe", country) && !payCoreCountry("business", country) {
			writeError(w, 400, "无效的地区")
			return
		}
		reply, err = cfg.call(r.Context(), "GET", "/proxies?country="+url.QueryEscape(country), nil)
	default:
		writeError(w, 404, "not found")
		return
	}
	// The public reference release includes a card-provider placeholder.
	// This is a capability report, not a failure of the PayCore connection.
	if path == "balance" && reply.RawCode == "CARD_PLATFORM_NOT_CONFIGURED" {
		writeJSON(w, 200, map[string]any{"code": reply.RawCode, "balances": []any{}})
		return
	}
	if err != nil {
		writeError(w, 502, err.Error())
		return
	}
	switch path {
	case "ping":
		if reply.Service != "paycore-openapi" || !payCoreCode.MatchString(reply.Version) {
			writeError(w, 502, "该服务不是 PayCore OpenAPI")
			return
		}
		writeJSON(w, 200, map[string]string{"service": reply.Service, "version": reply.Version})
	case "plans":
		domains := []string{}
		for _, item := range reply.Domains {
			if _, ok := payCoreCountries[item.Domain]; ok {
				domains = append(domains, item.Domain)
			}
		}
		writeJSON(w, 200, map[string]any{"domains": domains})
	case "balance":
		writeJSON(w, 200, map[string]any{"balances": reply.Balances})
	case "accounts":
		writeJSON(w, 200, map[string]any{"accounts": reply.Accounts})
	case "proxies":
		writeJSON(w, 200, map[string]any{"proxies": reply.Proxies})
	}
}
