-- Both the in-place upgrade and the offline SQLite importer fill the same
-- transaction-local staging tables. No caller supplies table names or SQL.
CREATE OR REPLACE FUNCTION sunny_stage_identities() RETURNS void LANGUAGE plpgsql AS $$
BEGIN
    CREATE TEMP TABLE sunny_old_sequences (kind text PRIMARY KEY, high_water bigint) ON COMMIT DROP;
    CREATE TEMP TABLE sunny_old_mailboxes ON COMMIT DROP AS TABLE sunny_mailboxes WITH NO DATA;
    CREATE TEMP TABLE sunny_old_accounts ON COMMIT DROP AS TABLE sunny_accounts WITH NO DATA;
    CREATE TEMP TABLE sunny_old_sessions ON COMMIT DROP AS TABLE sunny_sessions WITH NO DATA;
END;
$$;

CREATE OR REPLACE FUNCTION sunny_import_identities(allow_non_empty boolean DEFAULT false) RETURNS bigint LANGUAGE plpgsql AS $$
DECLARE
    inserted bigint;
    conflict_id bigint;
    next_id bigint;
    kind_name text;
    seq_name text;
BEGIN
    LOCK TABLE sunny_identities IN SHARE ROW EXCLUSIVE MODE;
    IF NOT allow_non_empty AND EXISTS (SELECT FROM sunny_identities) THEN
        RAISE EXCEPTION 'sunny_identities already contains data';
    END IF;
    -- A primary mailbox is an ownership boundary. Never join two mailboxes
    -- just because one address also occurs as somebody else's alias.
    IF EXISTS (SELECT 1 FROM pg_temp.sunny_old_mailboxes GROUP BY lower(btrim(email)) HAVING count(*) > 1) THEN
        RAISE EXCEPTION 'multiple mailbox IDs share one normalized primary address; resolve the mailbox conflict before upgrading';
    END IF;
    IF EXISTS (SELECT 1 FROM pg_temp.sunny_old_mailboxes WHERE nullif(btrim(email),'') IS NULL OR id IS NULL)
       OR EXISTS (SELECT 1 FROM pg_temp.sunny_old_accounts WHERE nullif(btrim(email),'') IS NULL OR id IS NULL)
       OR EXISTS (SELECT 1 FROM pg_temp.sunny_old_sessions WHERE nullif(btrim(email),'') IS NULL OR id IS NULL) THEN
        RAISE EXCEPTION 'cannot resolve an identity with a missing ID or email';
    END IF;
    CREATE UNIQUE INDEX ON pg_temp.sunny_old_mailboxes (id);
    CREATE UNIQUE INDEX ON pg_temp.sunny_old_mailboxes (lower(btrim(email)));
    ANALYZE pg_temp.sunny_old_mailboxes;
    CREATE TEMP TABLE sunny_mail_keys ON COMMIT DROP AS
        SELECT lower(btrim(email)) AS address, id, lower(btrim(email)) AS owner_key
        FROM pg_temp.sunny_old_mailboxes
        UNION ALL
        SELECT lower(btrim(m.rebind_email)), min(m.id), min(lower(btrim(m.email)))
        FROM pg_temp.sunny_old_mailboxes m
        WHERE nullif(btrim(m.rebind_email),'') IS NOT NULL
          AND NOT EXISTS (SELECT 1 FROM pg_temp.sunny_old_mailboxes d WHERE lower(btrim(d.email)) = lower(btrim(m.rebind_email)))
        GROUP BY lower(btrim(m.rebind_email)) HAVING count(*) = 1;
    CREATE UNIQUE INDEX ON sunny_mail_keys (address);
    -- An alias with multiple owners is usable only with an explicit owner ID.
    IF EXISTS (
        SELECT 1 FROM pg_temp.sunny_old_accounts a
        WHERE NOT EXISTS (SELECT FROM pg_temp.sunny_old_mailboxes m WHERE m.id=a.mailbox_id)
          AND NOT EXISTS (SELECT FROM sunny_mail_keys k WHERE k.address=lower(btrim(a.email)))
          AND EXISTS (SELECT FROM pg_temp.sunny_old_mailboxes m WHERE lower(btrim(m.rebind_email))=lower(btrim(a.email)))
    ) THEN RAISE EXCEPTION 'ambiguous mailbox alias for an unlinked account'; END IF;

    SELECT a.id INTO conflict_id FROM pg_temp.sunny_old_accounts a
    JOIN pg_temp.sunny_old_mailboxes m ON m.id = a.mailbox_id
    JOIN sunny_mail_keys k ON k.address = lower(btrim(a.email))
    WHERE m.id <> k.id LIMIT 1;
    IF FOUND THEN RAISE EXCEPTION 'conflicting mailbox references for account %', conflict_id; END IF;

    CREATE TEMP TABLE sunny_account_keys ON COMMIT DROP AS
        SELECT a.*, coalesce(lower(btrim(m.email)), k.owner_key, lower(btrim(a.email))) AS owner_key
        FROM pg_temp.sunny_old_accounts a
        LEFT JOIN pg_temp.sunny_old_mailboxes m ON m.id = a.mailbox_id
        LEFT JOIN sunny_mail_keys k ON k.address = lower(btrim(a.email));
    CREATE UNIQUE INDEX ON sunny_account_keys (id);
    CREATE INDEX ON sunny_account_keys (owner_key);
    -- Attach sessions without account_id by an unambiguous address only.
    CREATE TEMP TABLE sunny_session_keys ON COMMIT DROP AS
        WITH account_addresses AS (
            SELECT lower(btrim(a.email)) AS address, a.owner_key FROM sunny_account_keys a
            UNION SELECT lower(btrim(a.rebind_email)), a.owner_key FROM sunny_account_keys a
            WHERE nullif(btrim(a.rebind_email), '') IS NOT NULL
            UNION SELECT lower(btrim(m.rebind_email)), lower(btrim(m.email)) FROM pg_temp.sunny_old_mailboxes m
            WHERE nullif(btrim(m.rebind_email), '') IS NOT NULL
        ), address_owners AS (
            SELECT address, min(owner_key) AS owner_key, count(*) > 1 AS ambiguous
            FROM account_addresses GROUP BY address
        )
        SELECT s.*, coalesce(a.owner_key, k.owner_key, x.owner_key, lower(btrim(s.email))) AS owner_key,
               a.owner_key AS account_key, k.owner_key AS mailbox_key,
               a.id IS NULL AND k.id IS NULL AND x.ambiguous AS ambiguous_owner
        FROM pg_temp.sunny_old_sessions s
        LEFT JOIN sunny_account_keys a ON a.id = s.account_id
        LEFT JOIN sunny_mail_keys k ON k.address = lower(btrim(s.email))
        LEFT JOIN address_owners x ON x.address = lower(btrim(s.email));
    SELECT id INTO conflict_id FROM sunny_session_keys WHERE ambiguous_owner LIMIT 1;
    IF FOUND THEN RAISE EXCEPTION 'ambiguous mailbox alias for unlinked session %', conflict_id; END IF;
    SELECT id INTO conflict_id FROM sunny_session_keys WHERE account_key <> mailbox_key LIMIT 1;
    IF FOUND THEN RAISE EXCEPTION 'conflicting mailbox references for session %', conflict_id; END IF;
    CREATE UNIQUE INDEX ON sunny_session_keys (id);
    CREATE INDEX ON sunny_session_keys (owner_key);
    ANALYZE sunny_account_keys;
    ANALYZE sunny_session_keys;

    -- Retain the original public IDs independently of which session has the
    -- current result. Never mix an old failure with a successful snapshot.
    WITH owner_keys AS (
        SELECT lower(btrim(email)) AS owner_key FROM pg_temp.sunny_old_mailboxes
        UNION SELECT owner_key FROM sunny_account_keys
        UNION SELECT owner_key FROM sunny_session_keys
    ), account_ids AS (
        -- Updates change independently of identity. Prefer the first primary
        -- record even when a later case or whitespace variant was edited last.
        SELECT DISTINCT ON (owner_key) owner_key, id, created_at FROM sunny_account_keys
        ORDER BY owner_key, (lower(btrim(email)) = owner_key) DESC, id
    ), accounts AS (
        SELECT DISTINCT ON (owner_key) * FROM sunny_account_keys
        ORDER BY owner_key, (lower(btrim(email)) = owner_key) DESC, updated_at DESC NULLS LAST, id DESC
    ), session_ids AS (
        SELECT DISTINCT ON (s.owner_key) s.owner_key, s.id, s.created_at FROM sunny_session_keys s
        LEFT JOIN account_ids a ON a.owner_key = s.owner_key
        ORDER BY s.owner_key, (lower(btrim(s.email)) = s.owner_key) DESC,
                 (s.account_id = a.id) DESC NULLS LAST, s.id
    ), sessions AS (
        SELECT DISTINCT ON (owner_key) * FROM sunny_session_keys
        ORDER BY owner_key,
            CASE WHEN (expires_at IS NULL OR expires_at > CURRENT_TIMESTAMP)
                       AND nullif(btrim(access_token),'') IS NOT NULL THEN
                CASE WHEN access_token_status = 'valid' THEN 0
                     WHEN coalesce(access_token_status, '') NOT IN ('invalid','renewal_failed') THEN 1 ELSE 2 END
                ELSE 2 END,
            coalesce(access_token_checked_at, last_refresh_at, updated_at) DESC NULLS LAST,
            updated_at DESC NULLS LAST, id DESC
    ), probes AS (
        SELECT DISTINCT ON (owner_key) * FROM sunny_account_keys
        ORDER BY owner_key, payment_probed_at DESC NULLS LAST,
                 (coalesce(payment_methods_json,'[]') NOT IN ('','[]')) DESC,
                 updated_at DESC NULLS LAST, id DESC
    )
    INSERT INTO sunny_identities (
        email, mailbox_id, account_id, session_id, rebind_email, rebind_mailbox_api, account_type,
        trial_eligibility, trial_check_error, trial_country_results_json, trial_checked_at, last_health_checked_at,
        group_id, mailbox_type, mailbox_channel, access_key, pickup_token_hash, password, chat_gpt_password,
        totp_secret, client_id, refresh_token, mailbox_openai_rt, raw, status, enabled, last_error, latest_mail_json,
        last_mail_at, status_changed_at, registered_at, chatgpt_register_traffic_bytes, proxy_traffic_bytes,
        registration_traffic_finalized_at, created_at, updated_at,
        group_name, account_status, checkout_kind, checkout_result_json, payment_methods_json, payment_probe_methods_json,
        payment_probe_results_json, payment_probe_error, payment_probed_at, openai_rt, access_token, phone_number,
        sub2api_status, sub2api_id, account_error, metadata_json, account_status_changed_at, account_created_at, account_updated_at,
        id_token, session_json, storage_state_json, raw_mailbox_line, access_token_status, access_token_error,
        access_token_checked_at, health_check_status, health_check_error, expires_at, last_refresh_at, session_created_at, session_updated_at
    ) SELECT
        btrim(coalesce(m.email, a.email, s.email)), m.id, aid.id, sid.id,
        coalesce(nullif(m.rebind_email,''), a.rebind_email, ''), coalesce(nullif(m.rebind_mailbox_api,''), a.rebind_mailbox_api, ''),
        coalesce(nullif(nullif(m.account_type,''),'free'), nullif(a.account_type,''), 'free'),
        coalesce(nullif(a.trial_eligibility,'unknown'), m.trial_eligibility, 'unknown'),
        coalesce(nullif(a.trial_check_error,''), m.trial_check_error, ''),
        coalesce(nullif(a.trial_country_results_json,'{}'), m.trial_country_results_json, '{}'),
        coalesce(a.trial_checked_at, m.trial_checked_at), greatest(a.last_health_checked_at, m.last_health_checked_at),
        m.group_id, coalesce(m.mailbox_type,'microsoft'), coalesce(m.mailbox_channel,'outlook'), m.access_key,
        m.pickup_token_hash, m.password, m.chat_gpt_password, m.totp_secret, m.client_id, m.refresh_token, m.openai_rt, m.raw,
        CASE WHEN m.status = 'PLUS试用中' THEN '已接码' ELSE coalesce(m.status,'unused') END, coalesce(m.enabled,true),
        CASE WHEN s.access_token_status='valid' AND m.last_error LIKE '%二次验活%' THEN '' ELSE m.last_error END, m.latest_mail_json,
        m.last_mail_at, coalesce(m.status_changed_at,m.updated_at), m.registered_at, coalesce(m.chatgpt_register_traffic_bytes,0),
        coalesce(m.proxy_traffic_bytes,0), m.registration_traffic_finalized_at, m.created_at, m.updated_at,
        a.group_name, CASE WHEN a.status = 'PLUS试用中' THEN 'phone_bound' ELSE coalesce(a.status,'pending') END,
        a.checkout_kind, a.checkout_result_json, p.payment_methods_json, p.payment_probe_methods_json,
        p.payment_probe_results_json, p.payment_probe_error, p.payment_probed_at,
        coalesce(nullif(s.refresh_token,''), nullif(sa.openai_rt,''), a.openai_rt, ''),
        CASE WHEN s.id IS NOT NULL AND s.access_token_status IN ('invalid','renewal_failed')
             THEN coalesce(s.access_token,'')
             ELSE coalesce(nullif(s.access_token,''), nullif(sa.access_token,''), a.access_token, '') END,
        a.phone_number, a.sub2api_status, a.sub2api_id,
        CASE WHEN s.access_token_status='valid' AND a.last_error LIKE '%二次验活%' THEN '' ELSE a.last_error END, a.metadata_json,
        coalesce(a.status_changed_at,a.updated_at), aid.created_at, a.updated_at,
        s.id_token, s.session_json, s.storage_state_json, s.raw_mailbox_line, coalesce(s.access_token_status,'unknown'),
        CASE WHEN s.access_token_status = 'valid' THEN '' ELSE s.access_token_error END,
        s.access_token_checked_at, s.health_check_status, s.health_check_error, s.expires_at, s.last_refresh_at, sid.created_at, s.updated_at
    FROM owner_keys k
    LEFT JOIN pg_temp.sunny_old_mailboxes m ON lower(btrim(m.email)) = k.owner_key
    LEFT JOIN account_ids aid ON aid.owner_key = k.owner_key
    LEFT JOIN accounts a ON a.owner_key = k.owner_key
    LEFT JOIN session_ids sid ON sid.owner_key = k.owner_key
    LEFT JOIN sessions s ON s.owner_key = k.owner_key
    LEFT JOIN sunny_account_keys sa ON sa.id = s.account_id
    LEFT JOIN probes p ON p.owner_key = k.owner_key
    ON CONFLICT DO NOTHING;
    GET DIAGNOSTICS inserted = ROW_COUNT;

    IF NOT allow_non_empty AND inserted <> (
        SELECT count(*) FROM (
            SELECT lower(btrim(email)) FROM pg_temp.sunny_old_mailboxes
            UNION SELECT owner_key FROM sunny_account_keys
            UNION SELECT owner_key FROM sunny_session_keys
        ) AS expected
    ) THEN RAISE EXCEPTION 'one or more Sunny identity records could not be migrated'; END IF;

    -- Preserve the high-water mark even if the most recent public ID belonged
    -- to a deleted record or a discarded alias. RESTART is transactional.
    FOREACH kind_name IN ARRAY ARRAY['mailbox','account','session'] LOOP
        seq_name := 'sunny_identity_' || kind_name || '_seq';
        EXECUTE format('SELECT greatest(max(id), (SELECT max(%I) FROM sunny_identities),
            (SELECT high_water FROM pg_temp.sunny_old_sequences WHERE kind = $1),
            (SELECT CASE WHEN is_called THEN last_value ELSE last_value - 1 END FROM %I)) + 1
            FROM pg_temp.%I', kind_name || '_id', seq_name,
            CASE kind_name WHEN 'mailbox' THEN 'sunny_old_mailboxes' ELSE 'sunny_old_' || kind_name || 's' END)
        INTO next_id USING kind_name;
        EXECUTE format('ALTER SEQUENCE %I RESTART WITH %s', seq_name, next_id);
    END LOOP;
    RETURN inserted;
END;
$$;
