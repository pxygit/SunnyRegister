-- Append the profile to the updatable projections without changing existing columns or IDs.
ALTER TABLE sunny_identities ADD COLUMN IF NOT EXISTS browser_fingerprint_json text NOT NULL DEFAULT '';

CREATE OR REPLACE VIEW sunny_mailboxes AS SELECT
    mailbox_id AS id, group_id, email, rebind_email, rebind_mailbox_api, mailbox_type, mailbox_channel,
    access_key, pickup_token_hash, password, chat_gpt_password, totp_secret, client_id, refresh_token,
    mailbox_openai_rt AS openai_rt, raw, account_type, trial_eligibility, trial_check_error,
    trial_country_results_json, trial_checked_at, status, enabled, last_error, latest_mail_json,
    last_mail_at, last_health_checked_at, status_changed_at, registered_at, chatgpt_register_traffic_bytes,
    proxy_traffic_bytes, registration_traffic_finalized_at, created_at, updated_at, browser_fingerprint_json
FROM sunny_identities WHERE mailbox_id IS NOT NULL;
ALTER VIEW sunny_mailboxes ALTER COLUMN id SET DEFAULT nextval('sunny_identity_mailbox_seq');

CREATE OR REPLACE VIEW sunny_accounts AS SELECT
    account_id AS id, mailbox_id, email, group_name, account_status AS status, account_type,
    trial_eligibility, trial_check_error, trial_country_results_json, trial_checked_at, checkout_kind,
    checkout_result_json, payment_methods_json, payment_probe_methods_json, payment_probe_results_json,
    payment_probe_error, payment_probed_at, openai_rt, access_token, phone_number, sub2api_status,
    sub2api_id, account_error AS last_error, metadata_json, rebind_email, rebind_mailbox_api,
    last_health_checked_at, account_status_changed_at AS status_changed_at,
    account_created_at AS created_at, account_updated_at AS updated_at, browser_fingerprint_json
FROM sunny_identities WHERE account_id IS NOT NULL;
ALTER VIEW sunny_accounts ALTER COLUMN id SET DEFAULT nextval('sunny_identity_account_seq');
