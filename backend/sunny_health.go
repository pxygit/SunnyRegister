package main

import (
	"bufio"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"net/mail"
	"net/textproto"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
)

const sunnyHealthTaskType = "sunny_account_health_check"

var sunnyFetchOutlookMailSubjects = fetchOutlookMailSubjects
var sunnyFetchMailSubjectsViaGraph = fetchMailSubjectsViaGraph
var sunnyFetchMailHeadersViaIMAP = fetchMailHeadersViaIMAP

type sunnyHealthMailHeader struct {
	Subject string
	Date    time.Time
}

type sunnyHealthCandidate struct {
	SessionID         uint
	AccountID         uint
	MailboxID         uint
	Email             string
	AccessToken       string
	SessionJSON       string
	Status            string
	AccountStatus     string
	HealthCheckStatus string
}

func (s *Server) sunnyBatchHealthCheckConcurrency() int {
	return s.sunnyConfiguredConcurrency("batch_health_concurrency", "SUNNY_BATCH_HEALTHCHECK_CONCURRENCY")
}

func (s *Server) sunnyHealthCheckConcurrency() int {
	return s.sunnyConfiguredConcurrency("health_concurrency", "SUNNY_HEALTHCHECK_CONCURRENCY")
}

func sunnyHealthStatus(status string) string {
	return normalizeSunnyDisplayStatus(strings.TrimSpace(status))
}

func sunnyHealthRegisteredStatus(status string) bool {
	if strings.TrimSpace(status) == "" {
		return false
	}
	switch sunnyHealthStatus(status) {
	case "已注册", "已接码", "已反代", "PLUS试用中", "需二验", "registered", "phone_bound", "reverse_proxied":
		return true
	default:
		return false
	}
}

func sunnyHealthBannedStatus(status string) bool {
	return sunnyHealthStatus(status) == "已封禁"
}

func (s *Server) sunnyHealthCandidates(ids []uint, scheduled bool) ([]sunnyHealthCandidate, int, error) {
	if len(ids) == 0 && !scheduled {
		return nil, 0, fmt.Errorf("请选择需要测活的账户")
	}
	query := s.sunnySessionListSource()
	if unifiedSunnyIdentities(s.db) {
		query = query.Where("session_id IS NOT NULL")
	} else {
		query = query.Where("session_missing = 0")
	}
	query = query.Select("session_id, account_id, mailbox_id, email, access_token, session_json, status, account_status, health_check_status")
	if len(ids) > 0 {
		query = query.Where("session_id IN ?", ids)
	}
	var rows []sunnyHealthCandidate
	if err := query.Order("session_id asc").Scan(&rows).Error; err != nil {
		return nil, 0, err
	}
	candidates := make([]sunnyHealthCandidate, 0, len(rows))
	skipped := 0
	for _, row := range rows {
		if sunnyHealthBannedStatus(row.Status) || sunnyHealthBannedStatus(row.AccountStatus) ||
			(!sunnyHealthRegisteredStatus(row.Status) && !sunnyHealthRegisteredStatus(row.AccountStatus)) {
			skipped++
			continue
		}
		row.AccessToken = firstText(row.AccessToken, sunnyAccessTokenFromSessionJSON(row.SessionJSON))
		candidates = append(candidates, row)
	}
	return candidates, skipped, nil
}

func (s *Server) createSunnyHealthTask(body map[string]any) (Task, error) {
	var ids []uint
	if raw := uintSlice(body["session_ids"]); len(raw) > 0 {
		ids = raw
	}
	all := boolValue(body["scheduled"], false)
	if len(ids) == 0 && !all {
		return Task{}, fmt.Errorf("请选择需要测活的账户")
	}
	var active int64
	s.db.Model(&Task{}).Where("type = ? AND status NOT IN ?", sunnyHealthTaskType, []string{TaskSucceeded, TaskFailed, TaskInterrupted, TaskCancelled}).Count(&active)
	if active > 0 {
		return Task{}, fmt.Errorf("已有账户测活任务正在执行，请稍候")
	}
	candidates, skipped, err := s.sunnyHealthCandidates(ids, all)
	if err != nil {
		return Task{}, err
	}
	payload := map[string]any{"session_ids": ids, "scheduled": all, "skipped": skipped}
	total := len(candidates)
	task := s.createTask(sunnyHealthTaskType, "sunny", payload, total)
	return task, nil
}

func (s *Server) executeSunnyAccountHealthCheckTask(task *Task, payload map[string]any) {
	task.Status = TaskRunning
	task.StartedAt = sql.NullTime{Time: time.Now(), Valid: true}
	s.db.Save(task)
	ctx, cancel := s.taskCancellationContext(task)
	defer cancel()
	candidates, skipped, err := s.sunnyHealthCandidates(uintSlice(payload["session_ids"]), boolValue(payload["scheduled"], false))
	if err != nil {
		task.Status = TaskFailed
		task.Error = err.Error()
		task.ErrorCount = task.ProgressTotal
		task.FinishedAt = sql.NullTime{Time: time.Now(), Valid: true}
		s.db.Save(task)
		s.appendTaskEvent(task.ID, err.Error(), "log", "error", nil)
		return
	}
	type healthOutcome struct {
		Candidate sunnyHealthCandidate
		Status    string
		Message   string
		Detail    string
		CheckedAt time.Time
	}
	concurrency := s.sunnyBatchHealthCheckConcurrency()
	if boolValue(payload["scheduled"], false) {
		concurrency = s.sunnyHealthCheckConcurrency()
	}
	results := streamSunnyWorkerPoolContext(ctx, candidates, concurrency, func(candidate sunnyHealthCandidate) healthOutcome {
		now := time.Now()
		token := firstText(candidate.AccessToken, sunnyAccessTokenFromSessionJSON(candidate.SessionJSON))
		outcome := healthOutcome{Candidate: candidate, CheckedAt: now}
		meter := &sunnyTrafficMeter{}
		outcome.Candidate.AccessToken = token
		status, probeErr := s.sunnyProbeAccountLivenessForAccountContext(ctx, token, sunnyChatGPTAccountID(token, candidate.SessionJSON), candidate.Email, s.sunnyPurposeProxyURL(sunnyProxyPurposeCommerce, candidate.Email, ""), meter)
		if probeErr != nil {
			outcome.Detail = probeErr.Error()
		}
		s.recordSunnyProxyTraffic(candidate.SessionID, candidate.Email, meter.totalBytes())
		switch status {
		case "valid":
			outcome.Status, outcome.Message = "not_expired", "账户存活（AT有效）"
		case "deactivated":
			outcome.Status, outcome.Message = "deactivated", "账户已停用"
		case "invalid":
			outcome.Status, outcome.Message = "expired", "AT无效或已过期"
		default:
			outcome.Status = "failed"
			if probeErr != nil {
				outcome.Message = probeErr.Error()
			} else {
				outcome.Message = "AT 测活失败，未确认当前状态"
			}
		}
		return outcome
	})
	items := make([]any, 0, len(candidates))
	counts := map[string]int{"not_expired": 0, "expired": 0, "deactivated": 0, "failed": 0}
	for outcome := range results {
		if ctx.Err() != nil {
			break
		}
		candidate := outcome.Candidate
		status, message := outcome.Status, outcome.Message
		if err := s.persistSunnyHealthCheck(candidate, sunnyHealthStatusForProbe(status), outcome.Detail, sunnyATStatusForProbe(status), outcome.CheckedAt); err != nil {
			status, message = "failed", fmt.Sprintf("保存测活结果失败：%v", err)
		}
		counts[status]++
		item := map[string]any{"session_id": candidate.SessionID, "email": candidate.Email, "status": status}
		level := "info"
		if status != "not_expired" {
			level = "warning"
		}
		if outcome.Detail != "" {
			item["error"] = outcome.Detail
		}
		if status == "failed" {
			item["error"] = message
		}
		s.appendAccountTaskEvent(task.ID, candidate.Email, "health", "health."+status, fmt.Sprintf("账户 %s：%s", candidate.Email, message), level, item)
		items = append(items, item)
		task.ProgressCurrent++
		s.persistTaskProgress(task, counts["not_expired"]+counts["expired"]+counts["deactivated"], counts["failed"], outcome.CheckedAt)
	}
	checked := counts["not_expired"] + counts["expired"] + counts["deactivated"]
	result := map[string]any{
		"requested": len(candidates), "checked": checked, "not_expired": counts["not_expired"],
		"expired": counts["expired"], "deactivated": counts["deactivated"], "failed": counts["failed"], "skipped": skipped, "items": items,
	}
	if s.finishCancelledTask(task, result, "用户已停止账户测活任务") {
		return
	}
	task.Status = TaskSucceeded
	task.SuccessCount = checked
	task.ErrorCount = counts["failed"]
	task.ResultJSON = dumpJSON(result)
	task.FinishedAt = sql.NullTime{Time: time.Now(), Valid: true}
	s.db.Save(task)
	s.appendTaskEvent(task.ID, "账户测活任务完成", "log", "info", result)
}

// Both entry points save the same result. The token comparison prevents an
// in-flight request from overwriting a newly renewed or manually replaced AT.
func (s *Server) persistSunnyHealthCheck(candidate sunnyHealthCandidate, status, detail, accessTokenStatus string, checkedAt time.Time) error {
	updates := map[string]any{
		"health_check_status": status, "health_check_error": detail,
		"access_token_status": accessTokenStatus, "access_token_error": detail, "access_token_checked_at": checkedAt,
	}
	return s.db.Transaction(func(tx *gorm.DB) error {
		var result *gorm.DB
		if unifiedSunnyIdentities(tx) {
			updates["last_health_checked_at"] = checkedAt
			result = tx.Table("sunny_identities").Where("session_id = ? AND (coalesce(access_token,'') = ? OR (coalesce(access_token,'') = '' AND session_json = ?))", candidate.SessionID, candidate.AccessToken, candidate.SessionJSON).UpdateColumns(updates)
		} else {
			// Old session snapshots can hold the AT when the column is empty.
			condition := "id = ? AND (coalesce(access_token,'') = ? OR (coalesce(access_token,'') = '' AND session_json = ?))"
			result = tx.Model(&SunnySession{}).Where(condition, candidate.SessionID, candidate.AccessToken, candidate.SessionJSON).UpdateColumns(updates)
		}
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return fmt.Errorf("测活期间账户或 AT 已更新，本次结果已忽略")
		}
		if unifiedSunnyIdentities(tx) {
			return nil
		}
		if candidate.MailboxID != 0 {
			if err := tx.Model(&SunnyMailbox{}).Where("id = ?", candidate.MailboxID).UpdateColumn("last_health_checked_at", checkedAt).Error; err != nil {
				return err
			}
		}
		return tx.Model(&SunnyAccount{}).Where("id = ?", candidate.AccountID).UpdateColumn("last_health_checked_at", checkedAt).Error
	})
}

func sunnyHealthStatusForProbe(status string) string {
	switch status {
	case "valid", "not_expired":
		return "alive"
	case "invalid", "expired":
		return "expired"
	case "deactivated":
		return "deactivated"
	default:
		return "failed"
	}
}

func sunnyATStatusForProbe(status string) string {
	switch status {
	case "not_expired":
		return "valid"
	case "expired":
		return "invalid"
	case "blocked":
		return "probe_blocked"
	case "failed":
		return "probe_failed"
	default:
		return status
	}
}

func sunnyChatGPTAccountID(accessToken, sessionJSON string) string {
	claims := decodeJWTPayload(strings.TrimSpace(accessToken))
	authClaims, _ := claims["https://api.openai.com/auth"].(map[string]any)
	profileClaims, _ := claims["https://api.openai.com/profile"].(map[string]any)
	session := jsonMap(sessionJSON)
	sessionAuth, _ := session["auth"].(map[string]any)
	sessionAccount, _ := session["account"].(map[string]any)
	return firstText(
		authClaims["chatgpt_account_id"], authClaims["account_id"], claims["chatgpt_account_id"], claims["account_id"],
		session["chatgpt_account_id"], session["account_id"], sessionAccount["chatgpt_account_id"], sessionAccount["account_id"], sessionAccount["id"],
		sessionAuth["chatgpt_account_id"], sessionAuth["account_id"],
		profileClaims["account_id"],
	)
}
func fetchOutlookMailSubjects(emailAddr, clientID, refreshToken string, limit int, proxyURL string) ([]string, error) {
	errors := []string{}
	for _, endpoint := range hotmailGraphTokenEndpoints {
		token, err := refreshHotmailAccessTokenFromEndpoint(clientID, refreshToken, endpoint, proxyURL)
		if err != nil {
			if isTerminalOutlookMailError(err) {
				return nil, err
			}
			errors = append(errors, endpoint.Name+" token: "+err.Error())
			continue
		}
		subjects, err := sunnyFetchMailSubjectsViaGraph(token, limit, proxyURL)
		if err == nil {
			return subjects, nil
		}
		errors = append(errors, endpoint.Name+" Graph: "+err.Error())
	}
	for _, endpoint := range hotmailTokenEndpoints {
		token, err := refreshHotmailAccessTokenFromEndpoint(clientID, refreshToken, endpoint, proxyURL)
		if err != nil {
			if isTerminalOutlookMailError(err) {
				return nil, err
			}
			errors = append(errors, endpoint.Name+" token: "+err.Error())
			continue
		}
		headers, err := sunnyFetchMailHeadersViaIMAP(emailAddr, token, limit, proxyURL)
		if err == nil {
			return headers, nil
		}
		errors = append(errors, endpoint.Name+" IMAP: "+err.Error())
	}
	return nil, newOutlookMailAggregateError(errors)
}

func fetchMailSubjectsViaGraph(accessToken string, limit int, proxyURL string) ([]string, error) {
	return fetchMailSubjectsViaGraphWithMeter(accessToken, limit, proxyURL, nil)
}

func fetchMailSubjectsViaGraphWithMeter(accessToken string, limit int, proxyURL string, meter *sunnyTrafficMeter) ([]string, error) {
	if limit < 1 {
		limit = 5
	}
	if limit > 20 {
		limit = 20
	}
	endpoint, err := url.Parse(outlookGraphMessagesURL)
	if err != nil {
		return nil, fmt.Errorf("invalid Graph messages URL: %w", err)
	}
	query := endpoint.Query()
	query.Set("$top", strconv.Itoa(limit))
	query.Set("$orderby", "receivedDateTime desc")
	query.Set("$select", "subject,bodyPreview")
	endpoint.RawQuery = query.Encode()

	client := &http.Client{Timeout: 15 * time.Second}
	if strings.TrimSpace(proxyURL) != "" {
		proxy, parseErr := url.Parse(proxyURL)
		if parseErr != nil {
			return nil, fmt.Errorf("invalid Graph proxy URL: %w", parseErr)
		}
		transport := &http.Transport{Proxy: http.ProxyURL(proxy)}
		if meter != nil {
			client.Transport = &sunnyTrafficTransport{base: transport, meter: meter}
		} else {
			client.Transport = transport
		}
	}
	req, err := http.NewRequest(http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+accessToken)
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Graph request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("Graph response read failed: %w", err)
	}
	var payload struct {
		Value []struct {
			Subject     string `json:"subject"`
			BodyPreview string `json:"bodyPreview"`
		} `json:"value"`
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("Graph returned invalid JSON (HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		detail := strings.TrimSpace(strings.Join([]string{payload.Error.Code, payload.Error.Message}, ": "))
		return nil, fmt.Errorf("Graph HTTP %d: %s", resp.StatusCode, fallback(detail, string(raw[:min(len(raw), 300)])))
	}
	subjects := make([]string, 0, len(payload.Value))
	for _, message := range payload.Value {
		if evidence := strings.TrimSpace(message.Subject + "\n" + message.BodyPreview); evidence != "" {
			subjects = append(subjects, evidence)
		}
	}
	return subjects, nil
}

func fetchMailHeadersViaIMAP(emailAddr, accessToken string, limit int, proxyURL string) ([]string, error) {
	if limit < 1 {
		limit = 5
	}
	if limit > 5 {
		limit = 5
	}
	conn, err := dialOutlookIMAPS(proxyURL)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	reader := bufio.NewReader(conn)
	if _, err := reader.ReadString('\n'); err != nil {
		return nil, fmt.Errorf("IMAP greeting failed: %w", err)
	}
	write := func(format string, args ...any) error {
		_, err := fmt.Fprintf(conn, format+"\r\n", args...)
		return err
	}
	readUntil := func(tag string) (string, error) {
		var b strings.Builder
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return b.String(), err
			}
			b.WriteString(line)
			if strings.HasPrefix(line, tag+" ") {
				return b.String(), nil
			}
		}
	}
	auth := base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf("user=%s\x01auth=Bearer %s\x01\x01", emailAddr, accessToken)))
	if err := write("A1 AUTHENTICATE XOAUTH2 %s", auth); err != nil {
		return nil, err
	}
	var authOut strings.Builder
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return nil, fmt.Errorf("IMAP XOAUTH2 response failed: %w", err)
		}
		authOut.WriteString(line)
		if strings.HasPrefix(line, "+") {
			if err := write(""); err != nil {
				return nil, err
			}
			continue
		}
		if strings.HasPrefix(line, "A1 ") {
			break
		}
	}
	if !strings.Contains(authOut.String(), "A1 OK") {
		return nil, fmt.Errorf("IMAP XOAUTH2 authentication failed: %s", strings.TrimSpace(authOut.String()))
	}
	allHeaders := make([]sunnyHealthMailHeader, 0, limit*2)
	for index, folder := range []string{"INBOX", "Junk", "Junk Email"} {
		selectTag := fmt.Sprintf("S%d", index+1)
		quotedFolder := folder
		if folder != "INBOX" {
			quotedFolder = `"` + folder + `"`
		}
		if err := write("%s SELECT %s", selectTag, quotedFolder); err != nil {
			return nil, err
		}
		selectOut, err := readUntil(selectTag)
		if err != nil || !strings.Contains(selectOut, selectTag+" OK") {
			continue
		}
		total := 0
		for _, line := range strings.Split(selectOut, "\n") {
			fields := strings.Fields(strings.TrimSpace(line))
			if len(fields) >= 3 && fields[0] == "*" && fields[2] == "EXISTS" {
				total, _ = strconv.Atoi(fields[1])
				break
			}
		}
		if total <= 0 {
			continue
		}
		start := total - limit + 1
		if start < 1 {
			start = 1
		}
		fetchTag := fmt.Sprintf("F%d", index+1)
		if err := write("%s FETCH %d:%d BODY.PEEK[HEADER.FIELDS (SUBJECT DATE)]", fetchTag, start, total); err != nil {
			return nil, err
		}
		raw, err := readUntil(fetchTag)
		if err != nil {
			return nil, err
		}
		for sequence := start; sequence <= total; sequence++ {
			if header, ok := extractSunnyHeader(raw, sequence, fetchTag); ok {
				allHeaders = append(allHeaders, header)
			}
		}
	}
	if err := write("ZZ LOGOUT"); err == nil {
		_, _ = readUntil("ZZ")
	}
	sort.SliceStable(allHeaders, func(i, j int) bool { return allHeaders[i].Date.After(allHeaders[j].Date) })
	if len(allHeaders) > limit {
		allHeaders = allHeaders[:limit]
	}
	result := make([]string, 0, len(allHeaders))
	for _, header := range allHeaders {
		result = append(result, header.Subject)
	}
	return result, nil
}

func extractSunnyHeader(raw string, sequence int, _ string) (sunnyHealthMailHeader, bool) {
	marker := fmt.Sprintf("* %d FETCH", sequence)
	start := strings.Index(raw, marker)
	if start < 0 {
		return sunnyHealthMailHeader{}, false
	}
	literalMarker := strings.Index(raw[start:], "}\r\n")
	if literalMarker < 0 {
		return sunnyHealthMailHeader{}, false
	}
	literalMarker += start
	openBrace := strings.LastIndex(raw[start:literalMarker], "{")
	if openBrace < 0 {
		return sunnyHealthMailHeader{}, false
	}
	openBrace += start
	literalLength, err := strconv.Atoi(strings.TrimSpace(raw[openBrace+1 : literalMarker]))
	literalStart := literalMarker + 3
	if err != nil || literalLength < 1 || literalStart+literalLength > len(raw) {
		return sunnyHealthMailHeader{}, false
	}
	headerRaw := raw[literalStart : literalStart+literalLength]
	mimeHeader, err := textproto.NewReader(bufio.NewReader(strings.NewReader(headerRaw))).ReadMIMEHeader()
	if err != nil {
		return sunnyHealthMailHeader{}, false
	}
	subject := mimeHeader.Get("Subject")
	if decoded, decodeErr := (&mime.WordDecoder{CharsetReader: mailCharsetReader}).DecodeHeader(subject); decodeErr == nil {
		subject = decoded
	}
	date, _ := mail.ParseDate(mimeHeader.Get("Date"))
	return sunnyHealthMailHeader{Subject: subject, Date: date}, true
}

func (s *Server) sunnyAccountHealthScheduleLoop() {
	interval := time.Minute
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		s.sunnyMaybeScheduleHealthCheck()
		s.sunnyMaybeScheduleAccessTokenCheck()
		select {
		case <-s.stop:
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) sunnyMaybeScheduleHealthCheck() {
	config := s.sunnyMaintenanceSnapshot()
	if raw := strings.TrimSpace(os.Getenv("SUNNY_HEALTHCHECK_ENABLED")); raw != "" {
		config["health_enabled"] = boolValue(raw, true)
	}
	if !boolValue(config["health_enabled"], true) {
		return
	}
	timeText := text(config["health_time"])
	if raw := strings.TrimSpace(os.Getenv("SUNNY_HEALTHCHECK_TIME")); raw != "" {
		timeText = raw
	}
	now := time.Now().In(scheduleLocation())
	if !sunnyScheduledTaskDue(now, timeText, intValue(config["health_frequency_hours"], 24), s.latestScheduledTaskTime(sunnyHealthTaskType)) {
		return
	}
	if _, err := s.createSunnyHealthTask(map[string]any{"scheduled": true}); err != nil {
		if !strings.Contains(err.Error(), "正在执行") {
			log.Printf("scheduled account health check skipped: %v", err)
		}
	}
}
