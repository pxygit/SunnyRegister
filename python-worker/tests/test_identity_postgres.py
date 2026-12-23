"""Exercise the production schema in a unique, disposable PostgreSQL schema."""
from __future__ import annotations

from concurrent.futures import ThreadPoolExecutor
import json
import os
from pathlib import Path
import sqlite3
import threading
from urllib.parse import parse_qsl, urlencode, urlsplit
from uuid import uuid4

import pytest

from sunny_core.db import SunnyDB


@pytest.fixture()
def identity_db(monkeypatch):
    dsn = os.getenv("SUNNY_TEST_POSTGRES_URL")
    if not dsn:
        pytest.skip("set SUNNY_TEST_POSTGRES_URL to run PostgreSQL integration tests")
    import psycopg
    from psycopg import sql

    schema = "sunny_test_" + uuid4().hex
    parts = urlsplit(dsn)
    query = dict(parse_qsl(parts.query))
    query["options"] = "-csearch_path=" + schema
    url = parts._replace(query=urlencode(query)).geturl()
    monkeypatch.delenv("DATABASE_URL_FILE", raising=False)
    monkeypatch.setenv("DATABASE_URL", url)
    schema_dir = Path(__file__).resolve().parents[2] / "backend" / "identity"
    with psycopg.connect(url, autocommit=True) as conn:
        conn.execute(sql.SQL("CREATE SCHEMA {}").format(sql.Identifier(schema)))
        try:
            for name in ("schema.sql", "import.sql", "browser_fingerprints.sql"):
                conn.execute((schema_dir / name).read_text(encoding="utf-8"))
            db = SunnyDB("test", ensure_schema=False)
            try:
                yield db, conn
            finally:
                db.close()
        finally:
            conn.execute(sql.SQL("DROP SCHEMA {} CASCADE").format(sql.Identifier(schema)))


def test_simultaneous_saves_keep_one_owner_and_stable_public_ids(identity_db):
    db, conn = identity_db
    primary = "main@example.org"
    alias = "alias@example.org"
    mid = conn.execute("INSERT INTO sunny_mailboxes(email, rebind_email) VALUES (%s,%s) RETURNING id", (primary,alias)).fetchone()[0]
    barrier = threading.Barrier(4, timeout=10)

    def write(index):
        worker = SunnyDB("test", ensure_schema=False)
        try:
            barrier.wait()
            email = primary.upper() if index % 2 else alias
            account_id = worker.upsert_account(email, mailbox_id=mid, status="registered")
            worker.upsert_session(email, account_id, {"access_token": f"sample-{index}"})
            return account_id, worker.fetch_session_by_account_id(account_id)["id"]
        finally:
            worker.close()

    with ThreadPoolExecutor(max_workers=4) as pool:
        public_ids = set(pool.map(write, range(4)))
    assert len(public_ids) == 1
    account_id, session_id = public_ids.pop()
    assert conn.execute("SELECT mailbox_id,account_id,session_id,email FROM sunny_identities").fetchall() == [
        (mid, account_id, session_id, primary),
    ]
    mailbox = db.fetch_mailbox_by_email(primary)
    assert mailbox["_original_email_for_auth"] == primary
    assert db.upsert_account(alias) == account_id
    assert db.fetch_session_by_account_id(account_id)["access_token_status"] == "unknown"
    with pytest.raises(ValueError, match="owner"):
        db.upsert_session("other@example.org", account_id, {"access_token": "wrong"})
    assert conn.execute("SELECT count(*) FROM sunny_identities").fetchone() == (1,)


def test_stale_probe_cannot_erase_new_session_or_restore_a_revoked_token(identity_db):
    db, conn = identity_db
    email = "example@example.org"
    mid = conn.execute("INSERT INTO sunny_mailboxes(email) VALUES (%s) RETURNING id", (email,)).fetchone()[0]
    account_id = db.persist_authenticated_session(email, mid, {"access_token": "old"})
    session_id = db.fetch_session_by_account_id(account_id)["id"]
    snapshot = {"accessToken": "current", "auth": {"access_token": "current"}, "other": 1}
    assert db.persist_authenticated_session(email, mid, {"session_json": snapshot}) == account_id
    assert not db.mark_access_token_probe(email, "invalid", "old error", expected_token="old", account_id=account_id)
    assert not db.discard_unverified_access_token(email, "old", "old failure", account_id=account_id)
    assert not db.mark_access_token_probe(email, "valid", expected_token="current", account_id=account_id + 1)
    assert db.mark_access_token_probe(email, "blocked", "network", expected_token="current", account_id=account_id)
    session = db.fetch_session_by_account_id(account_id)
    assert session["id"] == session_id
    assert session["access_token"] == "current"
    assert session["access_token_status"] == "probe_blocked"
    assert db.discard_unverified_access_token(email, "current", "token_revoked", account_id=account_id)
    session = db.fetch_session_by_email(email)
    assert session["access_token"] == db.fetch_accounts([account_id])[0]["access_token"] == ""
    assert session["access_token_status"] == "invalid"
    assert session["access_token_error"] == "token_revoked"
    assert json.loads(session["session_json"]) == {"other": 1, "auth": {}}
    assert not db.mark_access_token_probe(email, "valid", expected_token="current", account_id=account_id)


def test_sqlite_import_merges_alias_preserves_original_ids_and_unrelated_fields(identity_db):
    from tools.migrate_sqlite_to_postgres import migrate_database
    _, target = identity_db
    source = sqlite3.connect(":memory:")
    try:
        source.executescript("""
            CREATE TABLE sunny_mailboxes(id INTEGER PRIMARY KEY AUTOINCREMENT,email,rebind_email,open_airt,enabled,access_key,rebind_mailbox_api);
            CREATE TABLE sunny_accounts(id INTEGER PRIMARY KEY,mailbox_id,email,payment_methods_json);
            CREATE TABLE sunny_sessions(id INTEGER PRIMARY KEY,account_id,email,access_token,access_token_status,access_token_error,updated_at);
            INSERT INTO sunny_mailboxes VALUES (5,'main@example.org','alias@example.org','rt',0,'pickup','custom');
            INSERT INTO sunny_mailboxes(id,email) VALUES(100,'gone@example.org');
            DELETE FROM sunny_mailboxes WHERE id=100;
            INSERT INTO sunny_accounts VALUES (15,5,'main@example.org','["test"]'),(16,5,'alias@example.org','[]');
            INSERT INTO sunny_sessions VALUES (35,15,'main@example.org','old','renewal_failed','token_revoked','2026-12-21 20:19:59'),
                (36,16,'alias@example.org','latest','valid','','2026-12-21 20:19:58');
        """)
        assert migrate_database(source, target, 1, False) == {"sunny_identities": 1}
        row = target.execute("""SELECT mailbox_id,account_id,session_id,email,access_token,access_token_status,
            access_token_error,mailbox_openai_rt,enabled,access_key,rebind_mailbox_api,payment_methods_json FROM sunny_identities""").fetchall()
        assert row == [(5,15,35,"main@example.org","latest","valid","","rt",False,"pickup","custom",'["test"]')]
        with pytest.raises(SystemExit, match="not empty"):
            migrate_database(source, target, 1, False)
        assert migrate_database(source, target, 2, True) == {"sunny_identities": 0}
        assert target.execute("INSERT INTO sunny_mailboxes(email) VALUES ('new@example.org') RETURNING id").fetchone() == (101,)
    finally:
        source.close()


def test_login_checkpoint_reuses_existing_identity_row_and_clears_old_probe_state(identity_db):
    db, conn = identity_db
    email = "renewal@example.org"
    mailbox_id = conn.execute(
        "INSERT INTO sunny_mailboxes(email, status) VALUES (%s,%s) RETURNING id",
        (email, "已注册"),
    ).fetchone()[0]

    account_id = db.persist_authenticated_session(
        email, mailbox_id, {"access_token": "old-at", "refresh_token": "old-rt"}
    )
    session_before = db.fetch_session_by_account_id(account_id)
    assert session_before is not None
    session_id = int(session_before["id"])
    assert db.mark_access_token_probe(email, "invalid", "old secondary probe", account_id=account_id)

    # This models a successful login returning the authoritative /api/auth/session
    # snapshot. It must update the existing owner row even when an earlier probe
    # has already marked that same session as failed.
    saved_account_id = db.persist_authenticated_session(
        email,
        mailbox_id,
        {
            "access_token": "stale-carried-token",
            "refresh_token": "new-rt",
            "session_json": {"accessToken": "new-at", "profile": {"email": email}},
        },
    )

    assert saved_account_id == account_id
    assert conn.execute("SELECT count(*) FROM sunny_identities").fetchone()[0] == 1
    account = db.fetch_accounts([account_id])[0]
    session_after = db.fetch_session_by_account_id(account_id)
    assert int(session_after["id"]) == session_id
    assert account["access_token"] == "new-at"
    assert session_after["access_token"] == "new-at"
    assert session_after["refresh_token"] == "new-rt"
    assert session_after["access_token_status"] == "unknown"
    assert db.mark_access_token_probe(
        email, "valid", expected_token="new-at", account_id=account_id
    )
    assert db.fetch_session_by_account_id(account_id)["access_token_status"] == "valid"
    assert conn.execute(
        "SELECT count(*) FROM sunny_accounts WHERE id=%s", (account_id,)
    ).fetchone()[0] == 1


def test_account_fingerprint_is_atomic_and_survives_alias_logins(identity_db, monkeypatch):
    from sunny_core import browser_fingerprint as fp
    from dataclasses import asdict
    db, conn = identity_db
    mid = conn.execute("INSERT INTO sunny_mailboxes(email) VALUES ('fingerprint@example.org') RETURNING id").fetchone()[0]
    monkeypatch.setattr(fp.random, "choices", lambda *args, **kwargs: [154])
    barrier = threading.Barrier(4, timeout=10)
    def claim(_):
        worker = SunnyDB("test", ensure_schema=False)
        try:
            barrier.wait()
            return worker.ensure_browser_fingerprint("fingerprint@example.org", mailbox_id=mid, registration=True)
        finally:
            worker.close()
    with ThreadPoolExecutor(max_workers=4) as pool:
        values = list(pool.map(claim, range(4)))
    assert len(set(values)) == 1
    saved = fp.read_account_fingerprint(values[0])
    assert saved.chrome_major == 154
    conn.execute("UPDATE sunny_mailboxes SET rebind_email='replacement@example.org',status='已注册' WHERE id=%s", (mid,))
    account_id = db.upsert_account("fingerprint@example.org", mailbox_id=mid, status="registered", metadata_json='{"other":1}')
    db.upsert_session("fingerprint@example.org", account_id, {"access_token": "new-at"})
    assert asdict(fp.read_account_fingerprint(db.ensure_browser_fingerprint("replacement@example.org", mailbox_id=mid))) == asdict(saved)
    assert db.fetch_mailbox_by_id(mid)["browser_fingerprint_json"] == db.fetch_accounts([account_id])[0]["browser_fingerprint_json"]
    assert json.loads(db.fetch_accounts([account_id])[0]["metadata_json"]) == {"other": 1}


def test_legacy_fingerprint_defaults_to_chrome_152_and_does_not_change_tokens(identity_db):
    from sunny_core import browser_fingerprint as fp
    db, conn = identity_db
    mid = conn.execute("INSERT INTO sunny_mailboxes(email,status) VALUES ('legacy-fp@example.org','已注册') RETURNING id").fetchone()[0]
    aid = db.persist_authenticated_session("legacy-fp@example.org", mid, {"access_token": "keep-at", "refresh_token": "rt_keep"})
    session = db.fetch_session_by_account_id(aid)
    saved = db.ensure_browser_fingerprint("legacy-fp@example.org", mailbox_id=mid, registration=True)
    assert fp.read_account_fingerprint(saved) == fp.default_account_fingerprint()
    assert db.fetch_session_by_account_id(aid) == session
