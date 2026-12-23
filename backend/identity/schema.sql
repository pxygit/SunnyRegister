-- One live row per identity. The three public IDs are deliberately independent:
-- old task references must not change, and a mailbox need not have an account.
CREATE SEQUENCE sunny_identity_mailbox_seq;
CREATE SEQUENCE sunny_identity_account_seq;
CREATE SEQUENCE sunny_identity_session_seq;
CREATE TABLE sunny_identities (
    identity_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    mailbox_id bigint UNIQUE CHECK (mailbox_id > 0),
    account_id bigint UNIQUE CHECK (account_id > 0),
    session_id bigint UNIQUE CHECK (session_id > 0),
    CHECK (num_nonnulls(mailbox_id, account_id, session_id) > 0),
    email text NOT NULL CHECK (btrim(email) <> ''),
    rebind_email text DEFAULT '',
    rebind_mailbox_api text DEFAULT '',
    account_type text DEFAULT 'free',
    trial_eligibility text DEFAULT 'unknown',
    trial_check_error text DEFAULT '',
    trial_country_results_json text DEFAULT '{}',
    trial_checked_at timestamptz,
    last_health_checked_at timestamptz,

    group_id bigint,
    mailbox_type text DEFAULT 'microsoft',
    mailbox_channel text DEFAULT 'outlook',
    access_key text DEFAULT '',
    pickup_token_hash text DEFAULT '',
    password text DEFAULT '',
    chat_gpt_password text DEFAULT '',
    totp_secret text DEFAULT '',
    client_id text DEFAULT '',
    refresh_token text DEFAULT '',
    mailbox_openai_rt text DEFAULT '',
    raw text DEFAULT '',
    status text DEFAULT 'unused',
    enabled boolean DEFAULT true,
    last_error text DEFAULT '',
    latest_mail_json text DEFAULT '{}',
    last_mail_at timestamptz,
    status_changed_at timestamptz,
    registered_at timestamptz,
    chatgpt_register_traffic_bytes bigint DEFAULT 0,
    proxy_traffic_bytes bigint DEFAULT 0,
    registration_traffic_finalized_at timestamptz,
    created_at timestamptz,
    updated_at timestamptz,

    -- The worker's progress state and the mailbox's display status have
    -- different vocabularies. The account and session share their AT and RT.
    group_name text DEFAULT '',
    account_status text DEFAULT 'pending',
    checkout_kind text DEFAULT 'unknown',
    checkout_result_json text DEFAULT '{}',
    payment_methods_json text DEFAULT '[]',
    payment_probe_methods_json text DEFAULT '[]',
    payment_probe_results_json text DEFAULT '{}',
    payment_probe_error text DEFAULT '',
    payment_probed_at timestamptz,
    openai_rt text DEFAULT '',
    access_token text DEFAULT '',
    phone_number text DEFAULT '',
    sub2api_status text DEFAULT '',
    sub2api_id text DEFAULT '',
    account_error text DEFAULT '',
    metadata_json text DEFAULT '{}',
    account_status_changed_at timestamptz,
    account_created_at timestamptz,
    account_updated_at timestamptz,

    id_token text DEFAULT '',
    session_json text DEFAULT '{}',
    storage_state_json text DEFAULT '{}',
    raw_mailbox_line text DEFAULT '',
    access_token_status text DEFAULT 'unknown',
    access_token_error text DEFAULT '',
    access_token_checked_at timestamptz,
    health_check_status text DEFAULT 'unknown',
    health_check_error text DEFAULT '',
    expires_at timestamptz,
    last_refresh_at timestamptz,
    session_created_at timestamptz,
    session_updated_at timestamptz
);
ALTER SEQUENCE sunny_identity_mailbox_seq OWNED BY sunny_identities.mailbox_id;
ALTER SEQUENCE sunny_identity_account_seq OWNED BY sunny_identities.account_id;
ALTER SEQUENCE sunny_identity_session_seq OWNED BY sunny_identities.session_id;
CREATE UNIQUE INDEX ux_sunny_identity_email ON sunny_identities (lower(btrim(email)));
CREATE INDEX ix_sunny_identity_lookup ON sunny_identities (email);
CREATE INDEX ix_sunny_identity_rebind ON sunny_identities (lower(btrim(rebind_email)));
CREATE INDEX ix_sunny_identity_group ON sunny_identities (group_id, status, enabled) WHERE mailbox_id IS NOT NULL;
CREATE INDEX ix_sunny_identity_mail_updated ON sunny_identities (enabled, updated_at DESC) WHERE mailbox_id IS NOT NULL;
CREATE INDEX ix_sunny_identity_mail_status ON sunny_identities (status_changed_at DESC) WHERE mailbox_id IS NOT NULL;
CREATE INDEX ix_sunny_identity_pickup ON sunny_identities (pickup_token_hash) WHERE mailbox_id IS NOT NULL;
CREATE INDEX ix_sunny_identity_session_updated ON sunny_identities (session_updated_at DESC, session_id DESC) WHERE session_id IS NOT NULL;
CREATE INDEX ix_sunny_identity_session_health ON sunny_identities (last_health_checked_at DESC, session_id DESC) WHERE session_id IS NOT NULL;
CREATE INDEX ix_sunny_identity_session_expiry ON sunny_identities (expires_at, session_id) WHERE session_id IS NOT NULL;

-- Guard both write paths against reviving an old AT from a JSON snapshot.
-- Keep unrelated profile, subscription and session metadata intact.
CREATE FUNCTION sunny_identity_token_state() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    snapshot jsonb;
BEGIN
    IF TG_OP = 'UPDATE' AND NEW.access_token IS DISTINCT FROM OLD.access_token THEN
        IF NEW.access_token_checked_at IS NOT DISTINCT FROM OLD.access_token_checked_at
           AND NEW.access_token_status IS NOT DISTINCT FROM OLD.access_token_status THEN
            NEW.access_token_status := 'unknown';
            NEW.access_token_error := '';
            NEW.access_token_checked_at := NULL;
            NEW.health_check_status := 'unknown';
            NEW.health_check_error := '';
        END IF;
        IF NEW.expires_at IS NOT DISTINCT FROM OLD.expires_at THEN NEW.expires_at := NULL; END IF;
    END IF;
    IF coalesce(NEW.session_json, '') IN ('', '{}') THEN RETURN NEW; END IF;
    BEGIN
        snapshot := NEW.session_json::jsonb;
    EXCEPTION WHEN invalid_text_representation OR untranslatable_character THEN
        -- Preserve opaque legacy data; consumers cannot parse it as a session.
        RETURN NEW;
    END;
    IF jsonb_typeof(snapshot) = 'object' AND EXISTS (
        SELECT 1 FROM unnest(ARRAY[snapshot->>'accessToken', snapshot->>'access_token', snapshot->>'token',
                                   snapshot#>>'{auth,accessToken}', snapshot#>>'{auth,access_token}']) AS t(val)
        WHERE nullif(val,'') IS NOT NULL AND val IS DISTINCT FROM NEW.access_token
    ) THEN
        NEW.session_json := (snapshot - 'accessToken' - 'access_token' - 'token'
                             #- '{auth,accessToken}' #- '{auth,access_token}')::text;
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER sunny_identity_token_state BEFORE INSERT OR UPDATE OF access_token, session_json
    ON sunny_identities FOR EACH ROW EXECUTE FUNCTION sunny_identity_token_state();

-- Simple updatable projections keep GORM and the worker on the same row.
-- No SELECT * here: a mailbox query must never expose the session payload.
CREATE VIEW sunny_mailboxes AS SELECT
    mailbox_id AS id, group_id, email, rebind_email, rebind_mailbox_api, mailbox_type, mailbox_channel,
    access_key, pickup_token_hash, password, chat_gpt_password, totp_secret, client_id, refresh_token,
    mailbox_openai_rt AS openai_rt, raw, account_type, trial_eligibility, trial_check_error,
    trial_country_results_json, trial_checked_at, status, enabled, last_error, latest_mail_json,
    last_mail_at, last_health_checked_at, status_changed_at, registered_at, chatgpt_register_traffic_bytes,
    proxy_traffic_bytes, registration_traffic_finalized_at, created_at, updated_at
FROM sunny_identities WHERE mailbox_id IS NOT NULL;
ALTER VIEW sunny_mailboxes ALTER COLUMN id SET DEFAULT nextval('sunny_identity_mailbox_seq');

CREATE VIEW sunny_accounts AS SELECT
    account_id AS id, mailbox_id, email, group_name, account_status AS status, account_type,
    trial_eligibility, trial_check_error, trial_country_results_json, trial_checked_at, checkout_kind,
    checkout_result_json, payment_methods_json, payment_probe_methods_json, payment_probe_results_json,
    payment_probe_error, payment_probed_at, openai_rt, access_token, phone_number, sub2api_status,
    sub2api_id, account_error AS last_error, metadata_json, rebind_email, rebind_mailbox_api,
    last_health_checked_at, account_status_changed_at AS status_changed_at,
    account_created_at AS created_at, account_updated_at AS updated_at
FROM sunny_identities WHERE account_id IS NOT NULL;
ALTER VIEW sunny_accounts ALTER COLUMN id SET DEFAULT nextval('sunny_identity_account_seq');

CREATE VIEW sunny_sessions AS SELECT
    session_id AS id, account_id, email, access_token, openai_rt AS refresh_token, id_token,
    session_json, storage_state_json, raw_mailbox_line, access_token_status, access_token_error,
    access_token_checked_at, health_check_status, health_check_error, expires_at, last_refresh_at,
    session_created_at AS created_at, session_updated_at AS updated_at
FROM sunny_identities WHERE session_id IS NOT NULL;
ALTER VIEW sunny_sessions ALTER COLUMN id SET DEFAULT nextval('sunny_identity_session_seq');
-- Account removal keeps the mailbox configuration. Dropping the mailbox itself
-- uses the ordinary DELETE on its view, which removes the whole identity.
CREATE OR REPLACE FUNCTION sunny_remove_account() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    owner_id bigint;
    keep_mailbox boolean;
BEGIN
    IF TG_TABLE_NAME = 'sunny_sessions' THEN
        SELECT identity_id, mailbox_id IS NOT NULL INTO owner_id, keep_mailbox
        FROM sunny_identities WHERE session_id = OLD.id FOR UPDATE;
    ELSE
        SELECT identity_id, mailbox_id IS NOT NULL INTO owner_id, keep_mailbox
        FROM sunny_identities WHERE account_id = OLD.id FOR UPDATE;
    END IF;
    IF NOT FOUND THEN RETURN NULL; END IF;
    IF NOT keep_mailbox THEN
        DELETE FROM sunny_identities WHERE identity_id = owner_id;
    ELSE
        UPDATE sunny_identities SET
            account_id = NULL, session_id = NULL, group_name = DEFAULT, account_status = DEFAULT,
            checkout_kind = DEFAULT, checkout_result_json = DEFAULT, payment_methods_json = DEFAULT,
            payment_probe_methods_json = DEFAULT, payment_probe_results_json = DEFAULT,
            payment_probe_error = DEFAULT, payment_probed_at = NULL, openai_rt = DEFAULT,
            access_token = DEFAULT, phone_number = DEFAULT, sub2api_status = DEFAULT, sub2api_id = DEFAULT,
            account_error = DEFAULT, metadata_json = DEFAULT, account_status_changed_at = NULL,
            account_created_at = NULL, account_updated_at = NULL, id_token = DEFAULT, session_json = DEFAULT,
            storage_state_json = DEFAULT, raw_mailbox_line = DEFAULT, access_token_status = DEFAULT,
            access_token_error = DEFAULT, access_token_checked_at = NULL, health_check_status = DEFAULT,
            health_check_error = DEFAULT, expires_at = NULL, last_refresh_at = NULL,
            session_created_at = NULL, session_updated_at = NULL
        WHERE identity_id = owner_id;
    END IF;
    RETURN OLD;
END;
$$;
CREATE TRIGGER sunny_remove_session INSTEAD OF DELETE ON sunny_sessions
    FOR EACH ROW EXECUTE FUNCTION sunny_remove_account();
CREATE TRIGGER sunny_remove_account INSTEAD OF DELETE ON sunny_accounts
    FOR EACH ROW EXECUTE FUNCTION sunny_remove_account();

CREATE OR REPLACE FUNCTION sunny_identity_status_time() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.mailbox_id IS NOT NULL THEN
        IF TG_OP = 'INSERT' OR OLD.mailbox_id IS NULL THEN
            NEW.status_changed_at := coalesce(NEW.status_changed_at, NEW.created_at, NEW.updated_at, CURRENT_TIMESTAMP);
        ELSIF NEW.status IS DISTINCT FROM OLD.status THEN
            NEW.status_changed_at := CASE WHEN NEW.updated_at IS DISTINCT FROM OLD.updated_at
                THEN NEW.updated_at ELSE CURRENT_TIMESTAMP END;
        END IF;
    END IF;
    IF NEW.account_id IS NOT NULL THEN
        IF TG_OP = 'INSERT' OR OLD.account_id IS NULL THEN
            NEW.account_status_changed_at := coalesce(NEW.account_status_changed_at, NEW.account_created_at, NEW.account_updated_at, CURRENT_TIMESTAMP);
        ELSIF NEW.account_status IS DISTINCT FROM OLD.account_status THEN
            NEW.account_status_changed_at := CASE WHEN NEW.account_updated_at IS DISTINCT FROM OLD.account_updated_at
                THEN NEW.account_updated_at ELSE CURRENT_TIMESTAMP END;
        END IF;
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER sunny_identity_status_time BEFORE INSERT OR UPDATE OF mailbox_id, account_id, status, account_status
    ON sunny_identities FOR EACH ROW EXECUTE FUNCTION sunny_identity_status_time();
