package main

import (
	"net/url"
	"strings"

	"gorm.io/gorm"
)

// Search and select-all share literal substring semantics. In particular an
// underscore in an email must never broaden a destructive batch selection.
func sunnyIdentitySearch(query *gorm.DB, value string) *gorm.DB {
	kw := strings.TrimSpace(value)
	if kw == "" {
		return query
	}
	pattern := "%" + strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(kw) + "%"
	return query.Where("lower(email) LIKE lower(?) ESCAPE '!' OR lower(rebind_email) LIKE lower(?) ESCAPE '!'", pattern, pattern)
}

// Column names come from the fixed call sites below, never from the request.
func sunnyPresenceFilter(query *gorm.DB, column, filter string) *gorm.DB {
	if filter == "" {
		return query
	}
	return query.Where("(TRIM(COALESCE("+column+", '')) <> '') = ?", filter == "present")
}

func (s *Server) sunnyMailboxQuery(q url.Values) *gorm.DB {
	query := sunnyIdentitySearch(s.db.Model(&SunnyMailbox{}), q.Get("q"))
	if gid := intValue(q.Get("group_id"), 0); gid > 0 {
		query = query.Where("group_id = ?", gid)
	}
	if status := strings.TrimSpace(q.Get("status")); status != "" {
		query = query.Where("lower(trim(coalesce(status,''))) IN ?", sunnyMailboxStatusFilterValues(status))
	}
	if enabled := strings.TrimSpace(q.Get("enabled")); enabled != "" {
		query = query.Where("enabled = ?", boolValue(enabled, true))
	}
	query = sunnyPresenceFilter(query, "rebind_email", normalizeSunnyRebindEmailFilter(q.Get("rebind_email")))
	query = sunnyPresenceFilter(query, "chat_gpt_password", normalizeSunnyLoginSecretFilter(q.Get("password")))
	return sunnyPresenceFilter(query, "totp_secret", normalizeSunnyLoginSecretFilter(q.Get("totp")))
}

func sunnyMailboxSelection(rows []SunnyMailbox) map[string]any {
	ids := make([]uint, 0, len(rows))
	items := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
		items = append(items, map[string]any{"id": row.ID, "email": row.Email})
	}
	return map[string]any{"ids": ids, "items": items, "total": len(ids)}
}

// An edit changes updated_at and may move a row to another page. Only the
// post-save request needs a rank. It uses exactly the displayed filters/order.
func sunnyMailboxPage(query *gorm.DB, order string, focusID, page, size int) (int64, int, error) {
	var total int64
	if focusID <= 0 {
		err := query.Session(&gorm.Session{}).Count(&total).Error
		return total, page, err
	}
	ranked := query.Session(&gorm.Session{}).Select("id, row_number() OVER (ORDER BY " + order + ") AS row_num")
	var position struct {
		Total int64
		Rank  int
	}
	err := query.Session(&gorm.Session{NewDB: true}).Table("(?) AS ranked", ranked).
		Select("count(*) AS total, coalesce(max(CASE WHEN id = ? THEN row_num END),0) AS rank", focusID).Scan(&position).Error
	if position.Rank > 0 {
		page = (position.Rank-1)/size + 1
	}
	return position.Total, page, err
}

func sunnyListPagination(q url.Values) (int, int) {
	page := max(1, intValue(q.Get("page"), 1))
	size := min(100, intValue(q.Get("page_size"), 10))
	if size < 1 {
		size = 10
	}
	return page, size
}

// When revisiting a cached list, only reconcile its selected public IDs.
// Never broaden an invalid subset into a select-all operation.
func sunnySelectionScope(query *gorm.DB, q url.Values, column string) *gorm.DB {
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
	return query.Where(column+" IN ?", ids)
}

func (s *Server) sunnyMailboxList(q url.Values) (map[string]any, error) {
	selection := strings.EqualFold(strings.TrimSpace(q.Get("selection")), "all")
	summary := boolValue(q.Get("summary"), false)
	page, size := sunnyListPagination(q)
	focusID := intValue(q.Get("focus_id"), 0)
	order := sunnyMailboxListSortClause(q.Get("sort_by"), q.Get("sort_order"))
	query := s.sunnyMailboxQuery(q)
	if selection {
		query = sunnySelectionScope(query, q, "id")
	}
	planFilter := normalizeSunnyPlanType(q.Get("plan_type"))
	trialFilter := normalizeSunnyTrialFilter(q.Get("trial_eligibility"))
	var total int64
	if planFilter != "" || trialFilter != "" {
		// These two display values can depend on legacy session metadata. Read
		// just the filter columns, not every mailbox's credentials and mail.
		var candidates []SunnyMailbox
		if err := query.Session(&gorm.Session{}).Select(`id, email, rebind_email, status, account_type, trial_eligibility,
            CASE WHEN trim(coalesce(openai_rt,'')) <> '' THEN 'present' ELSE '' END AS openai_rt`).Order(order).Find(&candidates).Error; err != nil {
			return nil, err
		}
		accounts, err := s.sunnyMailboxAccounts(candidates, true)
		if err != nil {
			return nil, err
		}
		filtered := candidates[:0]
		for _, m := range candidates {
			a := accounts[m.ID]
			plan := a.plan(m)
			if planFilter != "" && normalizeSunnyPlanType(plan) != planFilter {
				continue
			}
			trial := fallback(a.TrialEligibility, m.TrialEligibility)
			if trialFilter != "" && (!sunnyTrialApplies(normalizeSunnyMailboxCountStatus(m.Status), plan) || normalizeSunnyTrialEligibility(trial) != trialFilter) {
				continue
			}
			if int(m.ID) == focusID {
				page = len(filtered)/size + 1
			}
			filtered = append(filtered, m)
		}
		if selection {
			return sunnyMailboxSelection(filtered), nil
		}
		total = int64(len(filtered))
		page = min(page, max(1, (len(filtered)+size-1)/size))
		start := (page - 1) * size
		ids := make([]uint, 0, size)
		for _, m := range filtered[start:min(start+size, len(filtered))] {
			ids = append(ids, m.ID)
		}
		query = query.Where("id IN ?", ids)
	} else {
		if selection {
			var rows []SunnyMailbox
			if err := query.Select("id", "email").Order(order).Find(&rows).Error; err != nil {
				return nil, err
			}
			return sunnyMailboxSelection(rows), nil
		}
		var err error
		total, page, err = sunnyMailboxPage(query, order, focusID, page, size)
		if err != nil {
			return nil, err
		}
		page = min(page, max(1, (int(total)+size-1)/size))
		query = query.Offset((page - 1) * size).Limit(size)
	}
	if summary {
		query = query.Select("id", "group_id", "email", "rebind_email", "rebind_mailbox_api", "mailbox_type", "mailbox_channel", "access_key", "password", "client_id", "refresh_token", "raw", "openai_rt", "account_type", "status", "enabled", "registered_at", "chat_gpt_password", "totp_secret", "trial_eligibility", "trial_checked_at", "chatgpt_register_traffic_bytes", "proxy_traffic_bytes", "status_changed_at", "created_at", "updated_at")
	}
	var rows []SunnyMailbox
	if err := query.Order(order).Find(&rows).Error; err != nil {
		return nil, err
	}
	accounts, err := s.sunnyMailboxAccounts(rows, summary)
	if err != nil {
		return nil, err
	}
	groups := s.sunnyGroupMap()
	items := make([]map[string]any, 0, len(rows))
	for _, m := range rows {
		items = append(items, accounts[m.ID].serialize(m, groups, summary))
	}
	return s.sunnyMailboxListResponse(items, total, page, size, summary)
}
