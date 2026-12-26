package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/mail"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm/clause"
)

// PayCore v1 has no list or idempotency endpoint. Reserve a local row before
// submitting, even if the browser disconnects, and never replay an ambiguous POST.
type PayCoreOrder struct {
	ID         uint           `gorm:"primaryKey" json:"id"`
	RequestID  string         `gorm:"uniqueIndex;size:40" json:"request_id"`
	BaseURL    string         `gorm:"uniqueIndex:idx_pc_remote,where:task_id <> '';size:512" json:"base_url"`
	TaskID     string         `gorm:"uniqueIndex:idx_pc_remote,where:task_id <> '';size:80" json:"task_id"`
	Product    payCoreProduct `gorm:"embedded" json:"product"`
	Price      payCorePrice   `gorm:"embedded" json:"price"`
	Account    string         `json:"account"`
	PoolID     uint           `json:"pool_id,omitempty"`
	ActiveKey  *string        `gorm:"uniqueIndex" json:"-"`
	AutoStart  bool           `json:"auto_start"`
	Status     string         `gorm:"index" json:"status"`
	CardMasked string         `json:"card_masked"`
	ExitIP     string         `json:"exit_ip"`
	ErrorCode  string         `json:"error_code"`
	LastError  string         `json:"last_error"`
	CreatedAt  time.Time      `json:"created_at"`
	UpdatedAt  time.Time      `json:"updated_at"`
}

func (PayCoreOrder) TableName() string { return "sunny_paycore_orders" }

var (
	payCoreRequestID = regexp.MustCompile(`^pc_[a-zA-Z0-9_-]{32}$`)
	payCoreTaskID    = regexp.MustCompile(`^TASK-[0-9]{8}-[A-F0-9]{12}$`)
	payCoreCard      = regexp.MustCompile(`^\*{3,}[0-9]{0,4}$`)
)

type payCoreSubmit struct {
	Product     payCoreProduct `json:"product"`
	Price       payCorePrice   `json:"price"`
	RequestID   string         `json:"request_id"`
	BaseURL     string         `json:"base_url"`
	AutoStart   bool           `json:"auto_start"`
	AccountID   uint           `json:"account_id"`
	PoolStatus  string         `json:"pool_status"`
	SessionID   uint           `json:"session_id"`
	SessionJSON string         `json:"session_json"`
	Email       string         `json:"email"`
	CardID      uint           `json:"card_id"`
	ProxyID     uint           `json:"proxy_id"`
	BillName    string         `json:"bill_name"`
	Confirmed   bool           `json:"confirmed"`
}

func (s *Server) payCoreAccount(ctx context.Context, cfg payCoreSettings, input payCoreSubmit, params map[string]any) (string, error) {
	address, err := mail.ParseAddress(input.Email)
	if err != nil || address.Address != input.Email || len(input.Email) > 254 {
		return "", errors.New("支付账户邮箱无效")
	}
	if input.AccountID != 0 && input.SessionID == 0 && input.SessionJSON == "" {
		// Re-read the selected pool entry before submitting. The same email
		// is used for duplicate protection across all three account sources.
		pool, err := cfg.accounts(ctx, input.PoolStatus)
		if err != nil {
			return "", err
		}
		for _, account := range pool.Accounts {
			if account.ID == input.AccountID && strings.EqualFold(account.Email, input.Email) {
				params["account_id"] = input.AccountID
				return strings.ToLower(input.Email), nil
			}
		}
		return "", errors.New("PayCore 账户已变更，请刷新并重新选择账户")
	}
	if input.AccountID != 0 || input.PoolStatus != "" || (input.SessionID == 0) == (input.SessionJSON == "") {
		return "", errors.New("请选择一个账户来源")
	}
	if payCorePinnedURL() == "" || input.BaseURL != payCorePinnedURL() {
		return "", errors.New("传递会话前需在服务端指定可信的 PAYCORE_BASE_URL")
	}
	// Only the explicitly selected session is read. Never attach mailbox
	// credentials, other stored tokens, cookies or arbitrary pasted fields.
	sess := SunnySession{SessionJSON: input.SessionJSON}
	if input.SessionID != 0 {
		if err := s.db.Select("email, session_json, access_token").First(&sess, input.SessionID).Error; err != nil {
			return "", errors.New("未找到本地账户会话")
		}
	}
	source := jsonMap(sess.SessionJSON)
	user := mapFromAny(source["user"])
	email := firstText(user["email"], sess.Email)
	if !strings.EqualFold(email, input.Email) || (sess.Email != "" && !strings.EqualFold(email, sess.Email)) {
		return "", errors.New("会话邮箱与确认的账户不一致，请重新选择账户")
	}
	token := sunnyPreferredAccessToken(sess.AccessToken, sunnyAccessTokenFromSessionJSON(sess.SessionJSON))
	if token == "" {
		return "", errors.New("该会话缺少有效的 accessToken")
	}
	userID, _ := user["id"].(string)
	session := map[string]any{"user": map[string]string{"email": email, "id": userID}, "accessToken": token}
	if id, _ := mapFromAny(source["account"])["id"].(string); id != "" {
		session["account"] = map[string]string{"id": id}
	}
	params["session_json"] = session
	return strings.ToLower(email), nil
}

func (input payCoreSubmit) returnPrevious(w http.ResponseWriter, order PayCoreOrder) {
	if input.Product != order.Product || input.Price != order.Price || input.AutoStart != order.AutoStart ||
		input.BaseURL != order.BaseURL || input.AccountID != order.PoolID || !strings.EqualFold(input.Email, order.Account) {
		writeError(w, 409, "该请求号已用于其他订单，请重新询价")
		return
	}
	writeJSON(w, 200, order)
}

func (s *Server) createPayCoreOrder(w http.ResponseWriter, r *http.Request, cfg payCoreSettings) {
	var input payCoreSubmit
	if !readPayCoreBody(w, r, &input) {
		return
	}
	if !input.Confirmed || !payCoreRequestID.MatchString(input.RequestID) || input.BaseURL != cfg.BaseURL {
		writeError(w, 400, "请重新获取报价并确认支付信息")
		return
	}
	_, params, err := input.Product.params()
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	var previous PayCoreOrder
	lookup := s.db.Where("request_id = ?", input.RequestID).Limit(1).Find(&previous)
	if lookup.Error != nil {
		writeError(w, 500, "查询支付记录失败")
		return
	}
	if previous.ID != 0 {
		input.returnPrevious(w, previous)
		return
	}
	account, err := s.payCoreAccount(r.Context(), cfg, input, params)
	if err != nil {
		writeError(w, 400, err.Error())
		return
	}
	if input.CardID > 0 {
		params["card_id"] = input.CardID
	}
	if input.ProxyID > 0 {
		params["proxy_id"] = input.ProxyID
	}
	if name := strings.TrimSpace(input.BillName); name != "" {
		if len(name) > 120 || strings.ContainsAny(name, "\r\n") {
			writeError(w, 400, "账单姓名无效")
			return
		}
		params["bill_name"] = name
	}
	price, err := cfg.price(r.Context(), input.Product)
	if err != nil {
		// This is a pre-submission failure. No order has been reserved or sent.
		writeError(w, 422, err.Error())
		return
	}
	if price != input.Price {
		writeError(w, 409, "报价已变动，请重新询价并确认")
		return
	}
	activeKey := cfg.BaseURL + "|" + account
	order := PayCoreOrder{
		RequestID: input.RequestID, BaseURL: cfg.BaseURL, Product: input.Product, Price: price,
		Account: account, PoolID: input.AccountID, ActiveKey: &activeKey,
		Status: "submitting", AutoStart: input.AutoStart,
	}
	result := s.db.Clauses(clause.OnConflict{DoNothing: true}).Create(&order)
	if result.Error != nil {
		writeError(w, 500, "无法保存支付订单，本次未提交")
		return
	}
	if result.RowsAffected == 0 {
		if s.db.Where("request_id = ?", input.RequestID).Limit(1).Find(&previous).RowsAffected == 1 {
			input.returnPrevious(w, previous)
			return
		}
		writeError(w, 409, "该账户已有未结束或待核对的订单，请先检查订单记录")
		return
	}
	payload := map[string]any{"domain": input.Product.Domain, "params": params, "auto_start": input.AutoStart}
	reply, err := cfg.call(context.WithoutCancel(r.Context()), "POST", "/orders", payload)
	if err == nil {
		err = order.apply(reply)
	}
	if err != nil {
		order.Status, order.LastError = "unknown", err.Error()
		var failure *payCoreError
		if errors.As(err, &failure) && !failure.uncertain {
			order.Status, order.ActiveKey = "failed", nil
		}
	}
	if err := s.db.Save(&order).Error; err != nil {
		writeError(w, 500, "PayCore 已接收请求但本地结果未保存，请核对后再操作 "+order.TaskID)
		return
	}
	status := http.StatusCreated
	if order.Status == "unknown" {
		status = http.StatusAccepted
	}
	writeJSON(w, status, order)
}

func (order *PayCoreOrder) apply(reply payCoreReply) error {
	if !payCoreTaskID.MatchString(reply.TaskID) || (order.TaskID != "" && reply.TaskID != order.TaskID) || reply.Domain != order.Product.Domain {
		return errors.New("PayCore 返回的订单号或业务不匹配")
	}
	status := strings.ToLower(reply.Status)
	if status == "canceled" {
		status = "cancelled"
	}
	switch status {
	case "completed", "failed", "cancelled":
		order.ActiveKey = nil
	case "running", "queued", "manual_review":
	default:
		return errors.New("PayCore 返回未知订单状态，请到通道核对")
	}
	order.TaskID, order.Status, order.ErrorCode, order.LastError = reply.TaskID, status, "", ""
	if payCoreCode.MatchString(reply.ErrorCode) {
		order.ErrorCode = reply.ErrorCode
	}
	if payCoreCard.MatchString(reply.CardMasked) {
		order.CardMasked = reply.CardMasked
	}
	if net.ParseIP(reply.ExitIP) != nil {
		order.ExitIP = reply.ExitIP
	}
	return nil
}

func (s *Server) listPayCoreOrders(w http.ResponseWriter, r *http.Request) {
	values := r.URL.Query()
	limit := min(100, max(1, intValue(values.Get("limit"), 25)))
	offset := max(0, intValue(values.Get("offset"), 0))
	q := s.db.Model(&PayCoreOrder{})
	if status := values.Get("status"); status == "active" {
		q = q.Where("active_key IS NOT NULL")
	} else if status != "" {
		q = q.Where("status = ?", status)
	}
	if value := strings.ToLower(strings.TrimSpace(values.Get("search"))); value != "" {
		q = q.Where("LOWER(account) LIKE ? OR LOWER(task_id) LIKE ?", "%"+value+"%", "%"+value+"%")
	}
	var rows []PayCoreOrder
	var total, active int64
	if q.Count(&total).Error != nil || q.Order("id desc").Limit(limit).Offset(offset).Find(&rows).Error != nil ||
		s.db.Model(&PayCoreOrder{}).Where("active_key IS NOT NULL").Count(&active).Error != nil {
		writeError(w, 500, "读取支付订单失败")
		return
	}
	writeJSON(w, 200, map[string]any{"orders": rows, "total": total, "active": active})
}

// Optimistic updates keep an older poll from undoing a cancellation or a final result.
func (s *Server) refreshPayCoreOrder(ctx context.Context, cfg payCoreSettings, order *PayCoreOrder, taskID string) error {
	reply, err := cfg.call(ctx, "GET", "/orders/"+taskID, nil)
	if err == nil && reply.TaskID != taskID {
		err = errors.New("PayCore 订单号不匹配")
	}
	if err == nil {
		err = order.apply(reply)
	}
	if err != nil {
		order.LastError = err.Error()
	}
	return s.persistPayCoreUpdate(order, err)
}

func (s *Server) persistPayCoreUpdate(order *PayCoreOrder, actionErr error) error {
	q := s.db.Model(&PayCoreOrder{}).Where("id = ? AND active_key IS NOT NULL", order.ID)
	if order.ActiveKey == nil && order.TaskID != "" {
		// A verified terminal status for the same task wins over a simultaneous
		// running poll. Newly linked tasks still require an unchanged local row.
		q = q.Where("task_id = ? OR updated_at = ?", order.TaskID, order.UpdatedAt)
	} else {
		q = q.Where("updated_at = ?", order.UpdatedAt)
	}
	result := q.Select("task_id", "status", "active_key", "card_masked", "exit_ip", "error_code", "last_error", "updated_at").Updates(order)
	if result.Error != nil {
		return errors.New("订单更新失败，请核对任务编号")
	}
	if result.RowsAffected == 0 && s.db.First(order, order.ID).Error != nil {
		return errors.New("重新加载订单失败")
	}
	return actionErr
}

func (s *Server) payCoreOrderAction(w http.ResponseWriter, r *http.Request, cfg payCoreSettings, path string) {
	parts := strings.Split(path, "/")
	if len(parts) != 3 || (parts[2] != "sync" && parts[2] != "cancel" && parts[2] != "reconcile") {
		writeError(w, 404, "not found")
		return
	}
	id, err := strconv.ParseUint(parts[1], 10, 64)
	var order PayCoreOrder
	if err != nil || id == 0 || s.db.First(&order, id).Error != nil {
		writeError(w, 404, "订单不存在")
		return
	}
	if order.BaseURL != cfg.BaseURL {
		writeError(w, 409, "请切换回下单时的 PayCore 服务")
		return
	}
	if order.ActiveKey == nil {
		writeJSON(w, 200, order)
		return
	}
	if parts[2] == "reconcile" {
		var input struct {
			TaskID  string `json:"task_id"`
			NoOrder bool   `json:"no_order"`
		}
		if !readPayCoreBody(w, r, &input) {
			return
		}
		if order.Status != "unknown" || order.TaskID != "" {
			writeError(w, 409, "当前订单无需人工关联")
			return
		}
		if input.NoOrder && input.TaskID == "" {
			order.Status, order.ActiveKey, order.LastError = "closed", nil, "已人工核对，通道未建单"
			err = s.persistPayCoreUpdate(&order, nil)
		} else if !input.NoOrder && payCoreTaskID.MatchString(input.TaskID) {
			err = s.refreshPayCoreOrder(r.Context(), cfg, &order, input.TaskID)
		} else {
			writeError(w, 400, "请输入正确的 PayCore 任务编号")
			return
		}
	} else {
		if !payCoreTaskID.MatchString(order.TaskID) {
			writeError(w, 409, "暂无可同步的 PayCore 任务编号")
			return
		}
		switch parts[2] {
		case "sync":
			err = s.refreshPayCoreOrder(r.Context(), cfg, &order, order.TaskID)
		case "cancel":
			_, cancelErr := cfg.call(r.Context(), "POST", "/orders/"+order.TaskID+"/cancel", nil)
			// The cancel endpoint acknowledges the request even when the task
			// has raced to completion. Only a fresh GET determines the outcome.
			err = s.refreshPayCoreOrder(r.Context(), cfg, &order, order.TaskID)
			if err == nil && order.ActiveKey != nil {
				err = cancelErr
			}
		}
	}
	if err != nil {
		writeError(w, 502, err.Error())
		return
	}
	writeJSON(w, 200, order)
}

var errPayCoreSyncBusy = errors.New("已有同步任务正在执行，请稍后刷新订单记录")

func (s *Server) syncPayCoreActive(ctx context.Context, cfg payCoreSettings) (int, int, error) {
	if !s.payCoreSyncMu.TryLock() {
		return 0, 0, errPayCoreSyncBusy
	}
	defer s.payCoreSyncMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var rows []PayCoreOrder
	if err := s.db.WithContext(ctx).Where("base_url = ? AND active_key IS NOT NULL AND task_id <> ''", cfg.BaseURL).Order("updated_at, id").Limit(100).Find(&rows).Error; err != nil {
		return 0, 0, err
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	successes := make(chan struct{}, len(rows))
schedule:
	for i := range rows {
		select {
		case <-ctx.Done():
			break schedule
		case slots <- struct{}{}:
		}
		wg.Add(1)
		go func(order *PayCoreOrder) {
			defer wg.Done()
			defer func() { <-slots }()
			if s.refreshPayCoreOrder(ctx, cfg, order, order.TaskID) == nil {
				successes <- struct{}{}
			}
		}(&rows[i])
	}
	wg.Wait()
	return len(successes), len(rows) - len(successes), nil
}

func (s *Server) payCoreSyncLoop() {
	tick := time.NewTicker(12 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-tick.C:
			cfg, err := loadPayCoreSettings()
			if err != nil || cfg.APIKey == "" {
				continue
			}
			// A process crash can interrupt the interval between submission and saving its task id.
			s.db.Model(&PayCoreOrder{}).Where("status = ? AND created_at < ?", "submitting", time.Now().Add(-2*time.Minute)).Updates(map[string]any{"status": "unknown", "last_error": "提交中断，请先在 PayCore 核对"})
			_, _, _ = s.syncPayCoreActive(context.Background(), cfg)
		}
	}
}
