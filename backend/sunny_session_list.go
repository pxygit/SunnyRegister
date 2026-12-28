package main

import (
	"encoding/json"
	"net/url"
	"strings"

	"gorm.io/gorm"
)

// These fields determine which rows match. Loading the entire session snapshot,
// payment history and other large columns is only necessary for the visible page.
type sunnySessionFilters struct {
	status, plan, trial, offer string
	countries, methods         []string
}

func sunnySessionStatus(mailboxID uint, mailboxStatus, accountStatus string) string {
	if mailboxID != 0 {
		return normalizeSunnyMailboxCountStatus(mailboxStatus)
	}
	return normalizeSunnyMailboxCountStatus(normalizeSunnyDisplayStatus(accountStatus))
}

func sunnySessionPaymentMethods(raw string) []string {
	methods := []string{}
	if err := json.Unmarshal([]byte(fallback(raw, "[]")), &methods); err != nil {
		return []string{}
	}
	return methods
}

// The old probe also persisted a flat list, but it had no exit evidence.
// Keep that data in the country details. Use the materialized union only
// after a measured probe has recomputed it, for both options and matches.
const sunnyPaymentMethodsColumn = `CASE
    WHEN payment_probed_at IS NULL THEN payment_methods_json
    WHEN payment_probe_methods_json <> '[]' AND payment_probe_results_json LIKE '%"egress_verified"%' THEN payment_probe_methods_json
    ELSE '[]' END`

func (f sunnySessionFilters) active() bool {
	return f.status != "" || f.plan != "" || f.trial != "" || f.offer != "" || len(f.countries) != 0 || len(f.methods) != 0
}

func (f sunnySessionFilters) matchingIDs(query *gorm.DB, order string) ([]uint, error) {
	publicID := sunnySessionPublicIDExpression(unifiedSunnyIdentities(query))
	fields := publicID + " AS session_id, mailbox_id, status, account_status"
	if f.trial != "" || f.plan != "" || f.offer != "" {
		fields += ", account_type, trial_eligibility, " + sunnyFallbackPlanColumn
	}
	if len(f.countries) > 0 || f.offer != "" {
		fields += ", trial_country_results_json"
	}
	if len(f.methods) > 0 {
		fields += ", " + sunnyPaymentMethodsColumn + " AS methods"
	}
	var candidates []struct {
		SessionID, MailboxID                                              uint
		Status, AccountStatus, AccountType, TrialEligibility, SessionJSON string
		TrialCountryResultsJSON, Methods                                  string
	}
	if err := query.Session(&gorm.Session{}).Select(fields).Order(order).Scan(&candidates).Error; err != nil {
		return nil, err
	}
	ids := make([]uint, 0, len(candidates))
	for _, row := range candidates {
		status := sunnySessionStatus(row.MailboxID, row.Status, row.AccountStatus)
		if f.status != "" && status != f.status {
			continue
		}
		if f.plan != "" || f.trial != "" || f.offer != "" {
			plan := sunnySessionDisplayPlan(row.AccountType, row.SessionJSON)
			if f.plan != "" && plan != f.plan {
				continue
			}
			if (f.trial != "" || f.offer != "") && !sunnyTrialApplies(status, plan) {
				continue
			}
			if f.trial != "" && normalizeSunnyTrialEligibility(row.TrialEligibility) != f.trial {
				continue
			}
		}
		if f.offer != "" || len(f.countries) > 0 {
			// Existing country-only queries (checkout) refer to free Plus.
			if !readTrialOffers(row.TrialCountryResultsJSON).matches(fallback(f.offer, sunnyFreePlus), row.TrialEligibility, f.countries) {
				continue
			}
		}
		if len(f.methods) > 0 && !sunnyHasAllPaymentMethods(sunnySessionPaymentMethods(row.Methods), f.methods) {
			continue
		}
		ids = append(ids, row.SessionID)
	}
	return ids, nil
}

func sunnySessionPublicIDExpression(unified bool) string {
	if unified {
		return "CASE WHEN session_id IS NULL THEN 8000000000000000 + account_id ELSE session_id END"
	}
	return "session_id"
}

func sunnySessionSelectionScope(query *gorm.DB, q url.Values, unified bool) *gorm.DB {
	if !q.Has("selection_ids") {
		return query
	}
	values := strings.Split(q.Get("selection_ids"), ",")
	if len(values) > 200 {
		return query.Where("1=0")
	}
	ids := make([]int, 0, len(values))
	for _, value := range values {
		id := intValue(value, 0)
		if id <= 0 {
			return query.Where("1=0")
		}
		ids = append(ids, id)
	}
	if unified {
		return query.Where("session_id IN ? OR (session_id IS NULL AND (8000000000000000 + account_id) IN ?)", ids, ids)
	}
	return query.Where("session_id IN ?", ids)
}

func (s *Server) sunnySessionList(q url.Values) (map[string]any, error) {
	page, size := sunnyListPagination(q)
	filters := sunnySessionFilters{
		plan: normalizeSunnyPlanType(q.Get("plan_type")), trial: normalizeSunnyTrialFilter(q.Get("trial_eligibility")),
		countries: normalizeSunnyTrialCountryFilter(q.Get("trial_countries")), methods: normalizeSunnyPaymentMethodFilter(q.Get("payment_methods")),
	}
	if offer := strings.TrimSpace(q.Get("trial_offer")); offer != "all" || len(filters.countries) > 0 {
		filters.offer = offer
	}
	if status := strings.TrimSpace(q.Get("status")); status != "" {
		filters.status = normalizeSunnyMailboxCountStatus(status)
	}
	order := sunnySessionListSortClause(q.Get("sort_by"), q.Get("sort_order"))
	query := sunnyIdentitySearch(s.sunnySessionListSource(), q.Get("q"))
	query = sunnyPresenceFilter(query, "rebind_email", normalizeSunnyRebindEmailFilter(q.Get("rebind_email")))
	// Keep unusable AT states separate from inconclusive network probes.
	// A blocked or failed probe does not establish that the AT is invalid.
	switch strings.ToLower(strings.TrimSpace(q.Get("access_token_status"))) {
	case "valid":
		query = query.Where("access_token_status = ?", "valid")
	case "invalid":
		query = query.Where("access_token_status IN ?", []string{"invalid", "deactivated", "renewal_failed", "verification_required"})
	}
	if group := intValue(q.Get("group_id"), 0); group > 0 {
		query = query.Where("group_id = ?", group)
	}
	if filter := normalizeSunnyLoginSecretFilter(q.Get("login_secret")); filter != "" {
		query = query.Where("(trim(coalesce(chat_gpt_password,'')) <> '' AND trim(coalesce(totp_secret,'')) <> '') = ?", filter == "present")
	}
	if normalizeSunnyPaymentProbeFilter(q.Get("payment_probe_status")) == "unknown" {
		query = query.Where("payment_probed_at IS NULL")
	}
	selection := strings.EqualFold(strings.TrimSpace(q.Get("selection")), "all")
	publicID := sunnySessionPublicIDExpression(unifiedSunnyIdentities(s.db))
	if selection {
		query = sunnySessionSelectionScope(query, q, unifiedSunnyIdentities(s.db))
	}
	var ids []uint
	var total int64
	if filters.active() {
		var err error
		ids, err = filters.matchingIDs(query, order)
		if err != nil {
			return nil, err
		}
		total = int64(len(ids))
	} else if selection {
		if err := query.Order(order).Pluck(publicID, &ids).Error; err != nil {
			return nil, err
		}
		total = int64(len(ids))
	} else if err := query.Session(&gorm.Session{}).Count(&total).Error; err != nil {
		return nil, err
	}
	result := map[string]any{"total": total}
	if !selection || !q.Has("selection_ids") {
		result["payment_method_options"] = s.sunnyPaymentMethodOptions()
		result["trial_country_options"] = s.sunnyTrialCountryOptions()
	}
	if selection {
		result["ids"] = ids
		return result, nil
	}
	page = min(page, max(1, (int(total)+size-1)/size))
	start := (page - 1) * size
	if filters.active() {
		query = query.Where(publicID+" IN ?", ids[start:min(start+size, len(ids))])
	} else {
		query = query.Offset(start).Limit(size)
	}
	var rows []sunnySessionListRow
	if err := query.Select(s.sunnySessionListFields()).Order(order).Scan(&rows).Error; err != nil {
		return nil, err
	}
	groups := s.sunnyGroupMap()
	items := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		items = append(items, serializeSunnySessionList(row, groups))
	}
	result["items"], result["page"], result["page_size"] = items, page, size
	return result, nil
}
