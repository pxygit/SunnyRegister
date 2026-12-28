package main

import (
	"database/sql"
	"database/sql/driver"
	_ "embed"
	"fmt"
	"log"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

//go:embed identity/schema.sql
var sunnyIdentitySchema string

//go:embed identity/import.sql
var sunnyIdentityImport string

//go:embed identity/browser_fingerprints.sql
var sunnyBrowserFingerprintSchema string

// PostgreSQL is the runtime database. SQLite fixtures model the pre-upgrade
// layout for compatibility with the offline importer and older unit tests.
func unifiedSunnyIdentities(db *gorm.DB) bool {
	return db.Dialector.Name() == "postgres"
}

// Serialise concurrent starts, including the initial CREATE TABLE. A failed
// import rolls back the renames, views and rows together. The old relations
// remain as a one-time snapshot and are never consulted by normal requests.
func migrateSunnyDatabase(db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtext('sunnyregister.schema'))`).Error; err != nil {
			return err
		}
		if err := tx.AutoMigrate(databaseModels()...); err != nil {
			return err
		}
		if err := migrateSunnyIdentities(tx); err != nil {
			return err
		}
		return migrateSunnyBrowserFingerprints(tx)
	})
}

func migrateSunnyIdentities(tx *gorm.DB) error {
	var installed bool
	if err := tx.Raw(`SELECT to_regclass('sunny_identities') IS NOT NULL`).Scan(&installed).Error; err != nil {
		return err
	}
	if installed {
		var views int64
		if err := tx.Raw(`SELECT count(*) FROM pg_class WHERE relnamespace = current_schema()::regnamespace AND relkind = 'v'
            AND relname IN ('sunny_mailboxes','sunny_accounts','sunny_sessions')`).Scan(&views).Error; err != nil {
			return err
		}
		if views != 3 {
			return fmt.Errorf("incomplete sunny_identities schema: expected three projections, found %d", views)
		}
		// Keep the offline importer's routines current without replaying a
		// legacy snapshot over any subsequent user edits.
		return tx.Exec(sunnyIdentityImport).Error
	}
	var old []string
	for _, name := range []string{"mailboxes", "accounts", "sessions"} {
		table := "sunny_" + name
		if !tx.Migrator().HasTable(table) {
			continue
		}
		if err := tx.Exec("ALTER TABLE " + table + " RENAME TO " + table + "_legacy_v1").Error; err != nil {
			return err
		}
		old = append(old, name)
	}
	for _, ddl := range []string{sunnyIdentitySchema, sunnyIdentityImport} {
		if err := tx.Exec(ddl).Error; err != nil {
			return err
		}
	}
	if len(old) == 0 {
		return nil
	}
	if err := tx.Exec("SELECT sunny_stage_identities()").Error; err != nil {
		return err
	}
	for _, name := range old {
		// Read only columns in the new projection. Older databases can lack
		// optional columns or use open_airt, the original GORM spelling.
		src := "sunny_" + name + "_legacy_v1"
		kind := strings.TrimSuffix(strings.TrimSuffix(name, "es"), "s")
		if err := tx.Exec(`INSERT INTO pg_temp.sunny_old_sequences(kind, high_water)
			VALUES (?, pg_sequence_last_value(pg_get_serial_sequence(?, 'id')::regclass))`, kind, src).Error; err != nil {
			return err
		}
		row := "to_jsonb(src)"
		if name != "sessions" && tx.Migrator().HasColumn(src, "open_airt") {
			row += ` || jsonb_build_object('openai_rt', coalesce(nullif(to_jsonb(src)->>'openai_rt',''),src.open_airt))`
		}
		statement := fmt.Sprintf(`INSERT INTO pg_temp.sunny_old_%s SELECT mapped.* FROM %s AS src
            CROSS JOIN LATERAL jsonb_populate_record(NULL::sunny_%s, %s) AS mapped`, name, src, name, row)
		if err := tx.Exec(statement).Error; err != nil {
			return fmt.Errorf("stage %s: %w", src, err)
		}
	}
	var count int64
	if err := tx.Raw(`SELECT sunny_import_identities()`).Scan(&count).Error; err != nil {
		return fmt.Errorf("merge legacy Sunny identities: %w", err)
	}
	// Restore the historical plan inference only for a merged alias pair.
	var resolved []SunnyAccount
	if err := tx.Raw(`SELECT account_id AS id, access_token FROM sunny_identities i
        JOIN (SELECT owner_key FROM pg_temp.sunny_account_keys GROUP BY owner_key HAVING count(*) > 1) d
        ON d.owner_key = lower(btrim(i.email)) WHERE i.account_type = 'free' AND i.access_token <> ''`).Scan(&resolved).Error; err != nil {
		return err
	}
	for _, row := range resolved {
		if plan := sunnySubscriptionPlanTypeFromAccessToken(row.AccessToken); plan != "" && plan != "free" {
			if err := tx.Model(&SunnyAccount{}).Where("id = ?", row.ID).UpdateColumn("account_type", plan).Error; err != nil {
				return err
			}
		}
	}
	log.Printf("migrated %d Sunny identities; previous tables retained with suffix _legacy_v1", count)
	return nil
}

const sunnyFallbackPlanColumn = `CASE WHEN lower(trim(coalesce(account_type,''))) IN ('','unknown','null','none') THEN session_json END AS session_json`

// Mailbox ownership is always an ID lookup. An email alias is display data,
// and can coincide with the primary address of a different mailbox.
func (s *Server) sunnyMailboxAccounts(mailboxes []SunnyMailbox, summary bool) (map[uint]sunnyMailboxAccount, error) {
	out := make(map[uint]sunnyMailboxAccount, len(mailboxes))
	if len(mailboxes) == 0 {
		return out, nil
	}
	if !unifiedSunnyIdentities(s.db) {
		return s.legacyMailboxAccounts(mailboxes)
	}
	fields := `mailbox_id, account_id, session_id, trial_eligibility, coalesce(openai_rt,'') <> '' AS has_rt, ` + sunnyFallbackPlanColumn + ", "
	if summary {
		fields += `CASE WHEN coalesce(access_token,'') <> '' THEN 'present' ELSE '' END AS access_token`
	} else {
		fields += `access_token`
	}
	for len(mailboxes) > 0 {
		n := min(1000, len(mailboxes))
		ids := make([]uint, n)
		for i, mailbox := range mailboxes[:n] {
			ids[i] = mailbox.ID
		}
		var rows []sunnyMailboxAccount
		if err := s.db.Table("sunny_identities").Select(fields).Where("mailbox_id IN ?", ids).Scan(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			out[row.MailboxID] = row
		}
		mailboxes = mailboxes[n:]
	}
	return out, nil
}

// The PostgreSQL projections intentionally use the legacy field names exposed
// by the API. These helpers translate those names back to the owning columns
// before updating the single physical identity row.
func updateSunnyIdentityMailboxByID(tx *gorm.DB, mailboxID uint, updates map[string]any) *gorm.DB {
	if !unifiedSunnyIdentities(tx) {
		return tx.Model(&SunnyMailbox{}).Where("id = ?", mailboxID).Updates(updates)
	}
	mapped := make(map[string]any, len(updates))
	for key, value := range updates {
		if key == "openai_rt" {
			key = "mailbox_openai_rt"
		}
		mapped[key] = value
	}
	return tx.Table("sunny_identities").Where("mailbox_id = ?", mailboxID).Updates(mapped)
}

func updateSunnyIdentityAccountByID(tx *gorm.DB, accountID uint, updates map[string]any) *gorm.DB {
	if !unifiedSunnyIdentities(tx) {
		return tx.Model(&SunnyAccount{}).Where("id = ?", accountID).Updates(updates)
	}
	mapped := make(map[string]any, len(updates))
	for key, value := range updates {
		switch key {
		case "status":
			key = "account_status"
		case "last_error":
			key = "account_error"
		case "status_changed_at":
			key = "account_status_changed_at"
		case "created_at":
			key = "account_created_at"
		case "updated_at":
			key = "account_updated_at"
		}
		mapped[key] = value
	}
	return tx.Table("sunny_identities").Where("account_id = ?", accountID).Updates(mapped)
}

func updateSunnyIdentitySessionByID(tx *gorm.DB, sessionID uint, updates map[string]any) *gorm.DB {
	if !unifiedSunnyIdentities(tx) {
		return tx.Model(&SunnySession{}).Where("id = ?", sessionID).Updates(updates)
	}
	mapped := make(map[string]any, len(updates))
	for key, value := range updates {
		switch key {
		case "refresh_token":
			key = "openai_rt"
		case "created_at":
			key = "session_created_at"
		case "updated_at":
			key = "session_updated_at"
		}
		mapped[key] = value
	}
	return tx.Table("sunny_identities").Where("session_id = ?", sessionID).Updates(mapped)
}

// SQLite fixtures predate the identity table. Keep their address fallback
// isolated from production reads.
func (s *Server) legacyMailboxAccounts(mailboxes []SunnyMailbox) (map[uint]sunnyMailboxAccount, error) {
	ids := make([]uint, 0, len(mailboxes))
	emails := make([]string, 0, len(mailboxes))
	owners := map[string]uint{}
	for _, mailbox := range mailboxes {
		ids = append(ids, mailbox.ID)
		for _, email := range sunnyMailboxCredentialEmails(mailbox) {
			owners[sunnyEmailKey(email)] = mailbox.ID
			emails = append(emails, email)
		}
	}
	out := map[uint]sunnyMailboxAccount{}
	var accounts []SunnyAccount
	if err := s.db.Where("mailbox_id IN ? OR email IN ?", ids, emails).Order("updated_at, id").Find(&accounts).Error; err != nil {
		return nil, err
	}
	byAccount := map[uint]uint{}
	for _, a := range accounts {
		id := a.MailboxID
		if id == 0 {
			id = owners[sunnyEmailKey(a.Email)]
		}
		byAccount[a.ID] = id
		out[id] = sunnyMailboxAccount{MailboxID: id, AccountID: a.ID, AccessToken: a.AccessToken, HasRT: a.OpenAIRT != "", TrialEligibility: a.TrialEligibility}
	}
	var sessions []SunnySession
	if err := s.db.Where("email IN ?", emails).Order("updated_at, id").Find(&sessions).Error; err != nil {
		return nil, err
	}
	for _, sess := range sessions {
		id := byAccount[sess.AccountID]
		if id == 0 {
			id = owners[sunnyEmailKey(sess.Email)]
		}
		item := out[id]
		item.SessionID, item.SessionJSON = sess.ID, sess.SessionJSON
		item.AccessToken = sunnyPreferredAccessToken(sess.AccessToken, sunnyAccessTokenFromSessionJSON(sess.SessionJSON), item.AccessToken)
		out[id] = item
	}
	return out, nil
}

// sunnySessionListSource exposes only one owner per session to all list,
// selection, count and filter paths. Runtime reads never join by email.
const sunnySyntheticSessionIDBase uint64 = 8000000000000000

func sunnySyntheticSessionID(accountID uint) uint {
	return uint(sunnySyntheticSessionIDBase + uint64(accountID))
}

func sunnySyntheticSessionAccountID(sessionID uint) (uint, bool) {
	value := uint64(sessionID)
	if value <= sunnySyntheticSessionIDBase {
		return 0, false
	}
	accountID := value - sunnySyntheticSessionIDBase
	if accountID == 0 {
		return 0, false
	}
	return uint(accountID), true
}

// sunnySessionListSource returns registered account identities, including an
// account that has no Session yet. Such rows receive a synthetic public ID so
// the account list can select them without colliding with real session IDs.
func (s *Server) sunnySessionListSource() *gorm.DB {
	if unifiedSunnyIdentities(s.db) {
		return s.db.Table("sunny_identities").Where("account_id IS NOT NULL")
	}
	// SQLite fixtures predate the identity table. Build the list from account
	// ownership so an account without a Session still has a visible row.
	return s.db.Table(`(
        SELECT * FROM (
            SELECT CASE WHEN s.id IS NULL THEN 8000000000000000 + a.id ELSE s.id END AS session_id,
                a.id AS account_id, m.id AS mailbox_id,
                coalesce(m.email,a.email,s.email) AS email, coalesce(nullif(m.rebind_email,''),a.rebind_email) AS rebind_email,
                m.group_id, m.status, a.status AS account_status, a.phone_number,
                coalesce(nullif(m.account_type,'free'),a.account_type,m.account_type) AS account_type,
                coalesce(nullif(a.trial_eligibility,'unknown'),m.trial_eligibility) AS trial_eligibility,
                coalesce(nullif(a.trial_country_results_json,'{}'),m.trial_country_results_json) AS trial_country_results_json,
                coalesce(nullif(a.browser_fingerprint_json,''),m.browser_fingerprint_json) AS browser_fingerprint_json,
                a.trial_checked_at, m.trial_checked_at AS mailbox_trial_checked_at,
                m.last_health_checked_at, a.last_health_checked_at AS account_health_checked_at,
                a.checkout_result_json,a.payment_methods_json,a.payment_probe_methods_json,a.payment_probe_results_json,
                a.payment_probe_error,a.payment_probed_at,coalesce(nullif(s.access_token,''),a.access_token) AS access_token,
                coalesce(nullif(s.refresh_token,''),a.openai_rt) AS openai_rt,
                m.raw,m.rebind_mailbox_api,m.mailbox_type,m.mailbox_channel,m.access_key,m.password,m.client_id,
                m.refresh_token,m.chat_gpt_password,m.totp_secret,s.raw_mailbox_line,s.session_json,
                s.access_token_status,s.access_token_error,s.access_token_checked_at,s.health_check_status,s.health_check_error,
                s.expires_at,s.updated_at AS session_updated_at,
                s.created_at AS session_created_at,s.last_refresh_at,
                CASE WHEN s.id IS NULL THEN 1 ELSE 0 END AS session_missing,
                row_number() OVER (PARTITION BY lower(trim(coalesce(m.email,a.email,s.email)))
                    ORDER BY (s.access_token_status='valid' AND coalesce(s.access_token,'')<>'') DESC,
                             CASE WHEN s.id IS NULL THEN 1 ELSE 0 END ASC,
                             s.updated_at DESC,s.id DESC) AS rank
            FROM sunny_accounts a
            LEFT JOIN sunny_sessions s ON s.account_id=a.id OR (coalesce(s.account_id,0)=0 AND lower(trim(s.email))=lower(trim(a.email)))
            LEFT JOIN sunny_mailboxes m ON m.id=a.mailbox_id OR (coalesce(a.mailbox_id,0)=0 AND lower(trim(m.email))=lower(trim(a.email)))
            UNION ALL
            SELECT s.id AS session_id, 0 AS account_id, m.id AS mailbox_id,
                coalesce(m.email,s.email) AS email, coalesce(m.rebind_email,'') AS rebind_email,
                m.group_id, m.status, '' AS account_status, '' AS phone_number,
                coalesce(m.account_type,'free') AS account_type,
                coalesce(m.trial_eligibility,'unknown') AS trial_eligibility,
                coalesce(m.trial_country_results_json,'{}') AS trial_country_results_json,
                m.browser_fingerprint_json,
                NULL AS trial_checked_at, m.trial_checked_at AS mailbox_trial_checked_at,
                m.last_health_checked_at, NULL AS account_health_checked_at,
                '{}' AS checkout_result_json,'[]' AS payment_methods_json,'[]' AS payment_probe_methods_json,'{}' AS payment_probe_results_json,
                '' AS payment_probe_error,NULL AS payment_probed_at,s.access_token AS access_token,
                s.refresh_token AS openai_rt,
                m.raw,m.rebind_mailbox_api,m.mailbox_type,m.mailbox_channel,m.access_key,m.password,m.client_id,
                m.refresh_token,m.chat_gpt_password,m.totp_secret,s.raw_mailbox_line,s.session_json,
                s.access_token_status,s.access_token_error,s.access_token_checked_at,s.health_check_status,s.health_check_error,
                s.expires_at,s.updated_at AS session_updated_at,s.created_at AS session_created_at,s.last_refresh_at,
                0 AS session_missing,1 AS rank
            FROM sunny_sessions s
            LEFT JOIN sunny_mailboxes m ON lower(trim(m.email))=lower(trim(s.email))
            WHERE NOT EXISTS (SELECT 1 FROM sunny_accounts a2 WHERE a2.id=s.account_id OR lower(trim(a2.email))=lower(trim(s.email)))
        ) ranked WHERE rank=1
    ) sunny_identities`)

}

type sunnyListTimestamp struct {
	time.Time
	Valid bool
}

func (t *sunnyListTimestamp) Scan(value any) error {
	if value == nil {
		t.Time, t.Valid = time.Time{}, false
		return nil
	}
	if parsed, ok := value.(time.Time); ok {
		t.Time, t.Valid = parsed, true
		return nil
	}
	textValue := strings.TrimSpace(fmt.Sprint(value))
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999-07:00", "2006-01-02 15:04:05.999999999", "2006-01-02 15:04:05"} {
		if parsed, err := time.Parse(layout, textValue); err == nil {
			t.Time, t.Valid = parsed, true
			return nil
		}
	}
	return fmt.Errorf("invalid Sunny timestamp %q", textValue)
}

func (t sunnyListTimestamp) Value() (driver.Value, error) {
	if !t.Valid {
		return nil, nil
	}
	return t.Time, nil
}

func (t sunnyListTimestamp) nullTime() sql.NullTime {
	return sql.NullTime{Time: t.Time, Valid: t.Valid}
}

type sunnySessionListRow struct {
	BrowserFingerprintJSON  string
	ID                      uint
	AccountID               uint
	MailboxID               uint
	Email                   string
	RebindEmail             string
	GroupID                 uint
	Status                  string
	AccountStatus           string
	AccountType             string
	PhoneNumber             string
	TrialEligibility        string
	TrialCountryResultsJSON string
	TrialCheckedAt          sunnyListTimestamp
	MailboxTrialCheckedAt   sunnyListTimestamp
	AccountHealthCheckedAt  sunnyListTimestamp
	LastHealthCheckedAt     sunnyListTimestamp
	CheckoutResultJSON      string
	PaymentMethodsJSON      string
	PaymentProbeMethodsJSON string
	PaymentProbeResultsJSON string
	PaymentProbeError       string
	PaymentProbedAt         sunnyListTimestamp
	AccessToken             string
	SessionJSON             string
	SessionMissing          int
	AccessTokenStatus       string
	AccessTokenError        string
	AccessTokenCheckedAt    sunnyListTimestamp
	HealthCheckStatus       string
	HealthCheckError        string
	ExpiresAt               sunnyListTimestamp
	HasRefreshToken         int
	HasSecretKey            int
	HasChatGPTPassword      int `gorm:"column:has_chatgpt_password"`
	HasTOTPSecret           int
	UpdatedAt               sunnyListTimestamp
}

const sunnySessionListColumns = `session_id AS id, account_id, mailbox_id, email, rebind_email, group_id, status, account_status,
    account_type, phone_number, browser_fingerprint_json, trial_eligibility, trial_country_results_json, trial_checked_at, last_health_checked_at,
    checkout_result_json, payment_methods_json, payment_probe_methods_json, payment_probe_results_json, payment_probe_error,
    payment_probed_at, access_token, session_json, access_token_status, access_token_error, access_token_checked_at,
    health_check_status, health_check_error, expires_at, session_updated_at AS updated_at,
    CASE WHEN coalesce(openai_rt,'')<>'' THEN 1 ELSE 0 END AS has_refresh_token,
    CASE WHEN mailbox_id IS NULL THEN CASE WHEN coalesce(raw_mailbox_line,'')<>'' THEN 1 ELSE 0 END
        WHEN trim(coalesce(rebind_email,''))<>'' THEN CASE WHEN trim(coalesce(rebind_mailbox_api,''))<>'' THEN 1 ELSE 0 END
        WHEN trim(coalesce(raw,''))<>'' THEN 1
        WHEN lower(mailbox_type) IN ('apple','icloud','domain','remail') AND trim(coalesce(access_key,''))<>'' THEN 1
        WHEN password<>'' AND client_id<>'' AND refresh_token<>'' THEN 1 ELSE 0 END AS has_secret_key,
    CASE WHEN trim(coalesce(chat_gpt_password,''))<>'' THEN 1 ELSE 0 END AS has_chatgpt_password,
    CASE WHEN trim(coalesce(totp_secret,''))<>'' THEN 1 ELSE 0 END AS has_totp_secret`

func (s *Server) sunnySessionListFields() string {
	publicID := "session_id"
	sessionMissing := "session_missing"
	if unifiedSunnyIdentities(s.db) {
		publicID = "CASE WHEN session_id IS NULL THEN 8000000000000000 + account_id ELSE session_id END"
		sessionMissing = "CASE WHEN session_id IS NULL THEN 1 ELSE 0 END AS session_missing"
	}
	fields := strings.Replace(sunnySessionListColumns, "session_id AS id", publicID+" AS id", 1)
	fields += ", " + sessionMissing
	if !unifiedSunnyIdentities(s.db) {
		// COALESCE drops SQLite datetime type information; scan each source as a timestamp.
		fields += ", mailbox_trial_checked_at, account_health_checked_at"
	}
	return fields
}

// The identity's explicit plan (including free) wins over a historical session
// snapshot. Only use the legacy snapshot when the plan has never been set.
func sunnySessionDisplayPlan(accountType, snapshot string) string {
	if plan := normalizeSunnyPlanType(accountType); plan != "" {
		return plan
	}
	return fallback(sunnyPlanTypeFromSessionJSON(snapshot), "free")
}

func serializeSunnySessionList(row sunnySessionListRow, groups map[uint]string) map[string]any {
	if !row.TrialCheckedAt.Valid {
		row.TrialCheckedAt = row.MailboxTrialCheckedAt
	}
	if !row.LastHealthCheckedAt.Valid {
		row.LastHealthCheckedAt = row.AccountHealthCheckedAt
	}
	status := sunnySessionStatus(row.MailboxID, row.Status, row.AccountStatus)
	accessToken := firstText(row.AccessToken, sunnyAccessTokenFromSessionJSON(row.SessionJSON))
	expiresAt := sunnyAccessTokenExpiry(accessToken, row.ExpiresAt.nullTime())
	accessTokenExpired := accessToken != "" && row.AccessTokenStatus == "invalid" && row.AccessTokenCheckedAt.Valid
	plan := sunnySessionDisplayPlan(row.AccountType, row.SessionJSON)
	offers := readTrialOffers(row.TrialCountryResultsJSON)
	probes := jsonMap(row.PaymentProbeResultsJSON)
	methods := sunnySessionPaymentMethods(row.PaymentMethodsJSON)
	if row.PaymentProbedAt.Valid {
		methods = sunnyConfirmedPaymentMethods(probes)
	}
	lastCheck := ""
	if row.LastHealthCheckedAt.Valid {
		lastCheck = formatTime(row.LastHealthCheckedAt.Time)
	}
	return map[string]any{
		"id": row.ID, "account_id": row.AccountID, "mailbox_id": row.MailboxID, "email": strings.TrimSpace(row.Email),
		"status": status, "plan_type": plan, "browser_fingerprint": jsonMap(row.BrowserFingerprintJSON),
		"trial_eligibility": normalizeSunnyTrialEligibility(row.TrialEligibility), "group_id": row.GroupID, "group_name": groups[row.GroupID],
		"trial_country_results": offers[sunnyFreePlus],
		"trial_offer_results":   offers,
		"checkout_result":       sunnyCheckoutResultJSON(row.CheckoutResultJSON), "payment_methods": methods, "payment_probe_results": probes,
		"payment_probe_error": row.PaymentProbeError, "payment_probed_at": nullableTime(row.PaymentProbedAt.Valid, row.PaymentProbedAt.Time),
		"phone_bound":  sunnyPhoneBindingCompleted(row.PhoneNumber, row.AccountStatus, row.Status),
		"rebind_email": strings.TrimSpace(row.RebindEmail), "has_access_token": row.AccessToken != "", "has_refresh_token": row.HasRefreshToken != 0,
		"has_secret_key": row.HasSecretKey != 0, "has_chatgpt_password": row.HasChatGPTPassword != 0, "has_totp_secret": row.HasTOTPSecret != 0,
		"has_login_secret": row.HasChatGPTPassword != 0 && row.HasTOTPSecret != 0,
		"updated_at":       formatTime(row.UpdatedAt.Time), "access_token_expires_at": nullableTime(expiresAt.Valid, expiresAt.Time), "last_health_checked_at": lastCheck,
		"access_token_expired": accessTokenExpired, "session_missing": row.SessionMissing != 0,
		"access_token_status": fallback(row.AccessTokenStatus, "unknown"), "access_token_error": row.AccessTokenError,
		"access_token_checked_at": nullableTime(row.AccessTokenCheckedAt.Valid, row.AccessTokenCheckedAt.Time),
		"health_check_status":     fallback(row.HealthCheckStatus, "unknown"), "health_check_error": row.HealthCheckError,
		"trial_checked_at": nullableTime(row.TrialCheckedAt.Valid, row.TrialCheckedAt.Time),
	}
}

// Update only the edited mailbox fields. A form opened before a background
// task finished must not write its old session, plan or traffic counters back.
func updateSunnyIdentityMailbox(tx *gorm.DB, before, m SunnyMailbox, groupName string, body map[string]any) error {
	now := time.Now()
	updates := map[string]any{"updated_at": now}
	changed := func(key string, old, next any) {
		if old != next {
			updates[key] = next
		}
	}
	changed("email", before.Email, m.Email)
	changed("rebind_email", before.RebindEmail, m.RebindEmail)
	changed("rebind_mailbox_api", before.RebindMailboxAPI, m.RebindMailboxAPI)
	changed("mailbox_type", before.MailboxType, m.MailboxType)
	changed("mailbox_channel", before.MailboxChannel, m.MailboxChannel)
	changed("access_key", before.AccessKey, m.AccessKey)
	changed("pickup_token_hash", before.PickupTokenHash, m.PickupTokenHash)
	changed("password", before.Password, m.Password)
	changed("chat_gpt_password", before.ChatGPTPassword, m.ChatGPTPassword)
	changed("totp_secret", before.TOTPSecret, m.TOTPSecret)
	changed("client_id", before.ClientID, m.ClientID)
	changed("refresh_token", before.RefreshToken, m.RefreshToken)
	changed("mailbox_openai_rt", before.OpenAIRT, m.OpenAIRT)
	changed("raw", before.Raw, m.Raw)
	changed("enabled", before.Enabled, m.Enabled)
	changed("status", before.Status, m.Status)
	changed("last_error", before.LastError, m.LastError)
	changed("account_type", before.AccountType, m.AccountType)
	if before.GroupID != m.GroupID {
		updates["group_id"], updates["group_name"] = m.GroupID, groupName
	}
	if _, ok := body["trial_eligibility"]; ok {
		updates["trial_eligibility"], updates["trial_check_error"], updates["trial_checked_at"] = m.TrialEligibility, "", m.TrialCheckedAt
	}
	if sunnyMailboxLineChanged(before, m) {
		updates["raw_mailbox_line"] = gorm.Expr("CASE WHEN session_id IS NOT NULL THEN ? ELSE raw_mailbox_line END", sunnyMailboxCredentialLine(m))
	}
	if v, ok := body["access_token"]; ok {
		// Some clients post every field. Echoing the same value must not
		// reset the last check, its error or the session modification time.
		token := text(v)
		var state struct{ Changed bool }
		if err := tx.Table("sunny_identities").Clauses(clause.Locking{Strength: "UPDATE"}).
			Select("coalesce(access_token, '') <> ? AS changed", token).
			Where("mailbox_id = ?", m.ID).Take(&state).Error; err != nil {
			return err
		}
		if state.Changed && token != "" {
			updates["account_id"] = gorm.Expr("coalesce(account_id,nextval('sunny_identity_account_seq'))")
			updates["session_id"] = gorm.Expr("coalesce(session_id,nextval('sunny_identity_session_seq'))")
			updates["account_created_at"] = gorm.Expr("coalesce(account_created_at,?)", now)
			updates["session_created_at"] = gorm.Expr("coalesce(session_created_at,?)", now)
			updates["account_status"] = gorm.Expr("CASE WHEN account_id IS NULL THEN ? ELSE account_status END", m.Status)
			updates["group_name"] = groupName
			updates["openai_rt"] = gorm.Expr("coalesce(nullif(openai_rt,''),?)", m.OpenAIRT)
			updates["raw_mailbox_line"] = sunnyMailboxCredentialLine(m)
		}
		if state.Changed {
			// A new AT must be measured again before the previous liveness result is shown.
			updates["access_token"] = token
			updates["access_token_status"] = "unknown"
			updates["access_token_error"] = ""
			updates["access_token_checked_at"] = nil
			updates["health_check_status"] = "unknown"
			updates["health_check_error"] = ""
			updates["account_updated_at"], updates["session_updated_at"] = now, now
		}
	}
	if len(updates) == 1 {
		return nil
	}
	result := tx.Table("sunny_identities").Where("mailbox_id = ? AND email = ?", m.ID, before.Email).Updates(updates)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return fmt.Errorf("邮箱已删除或改名，请刷新后重新修改")
	}
	return nil
}

func updateSunnyIdentitySession(tx *gorm.DB, sess *SunnySession, originalEmail string, body map[string]any, group *SunnyMailboxGroup, plan, status string) error {
	now := time.Now()
	updates := map[string]any{"session_updated_at": now, "account_updated_at": now, "updated_at": now}
	if group != nil {
		updates["group_id"], updates["group_name"] = group.ID, group.Name
	}
	if status != "" {
		updates["status"], updates["account_status"] = status, status
	}
	if plan != "" {
		updates["account_type"] = plan
	}
	if raw, ok := body["trial_eligibility"]; ok {
		eligibility := normalizeSunnyTrialEligibility(text(raw))
		updates["trial_eligibility"], updates["trial_check_error"], updates["trial_checked_at"] = eligibility, "", sunnyManualTrialCheckedAt(eligibility)
	}
	if token, ok := body["access_token"]; ok {
		value := text(token)
		updates["access_token"] = value
		if strings.TrimSpace(value) != strings.TrimSpace(sess.AccessToken) {
			updates["access_token_status"] = "unknown"
			updates["access_token_error"] = ""
			updates["access_token_checked_at"] = nil
			updates["health_check_status"] = "unknown"
			updates["health_check_error"] = ""
		}
	}
	if token, ok := body["refresh_token"]; ok {
		updates["openai_rt"], updates["mailbox_openai_rt"] = text(token), text(token)
	}
	if data := text(body["session_json"]); data != "" {
		updates["session_json"] = data
	}
	_, editEmail := body["rebind_email"]
	_, editAPI := body["rebind_mailbox_api"]
	if sess.Email != originalEmail || editEmail || editAPI {
		var m SunnyMailbox
		// Read through the row ID; an alias may belong to a different primary mailbox.
		if err := tx.Table("sunny_identities").Clauses(clause.Locking{Strength: "UPDATE"}).Select("mailbox_id AS id, email, raw, rebind_email, rebind_mailbox_api, mailbox_type, mailbox_channel, access_key, password, client_id, refresh_token").Where("session_id = ?", sess.ID).Take(&m).Error; err != nil {
			return err
		}
		if sess.Email != originalEmail {
			m.Email = sess.Email
			updates["email"] = m.Email
			if m.ID != 0 {
				m.Raw = sunnyMailboxRawForEmail(m, m.Email)
				updates["raw"] = m.Raw
			}
		}
		if editEmail {
			m.RebindEmail = text(body["rebind_email"])
			updates["rebind_email"] = m.RebindEmail
		}
		if editAPI {
			m.RebindMailboxAPI = sunnyMailboxInputText(body["rebind_mailbox_api"])
			updates["rebind_mailbox_api"] = m.RebindMailboxAPI
		}
		if m.ID != 0 {
			updates["pickup_token_hash"] = sunnyMailboxPickupHash(m)
			updates["raw_mailbox_line"] = sunnyMailboxCredentialLine(m)
		}
	}
	query := tx.Table("sunny_identities").Where("session_id = ? AND email = ?", sess.ID, originalEmail)
	if group != nil {
		query = query.Where("mailbox_id IS NOT NULL")
	}
	result := query.Updates(updates)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return fmt.Errorf("未找到对应邮箱，或账号已更新，请刷新后重试")
	}
	return tx.First(sess, sess.ID).Error
}
