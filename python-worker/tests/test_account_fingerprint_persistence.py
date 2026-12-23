from concurrent.futures import ThreadPoolExecutor
from dataclasses import asdict
import json
import sqlite3
from unittest.mock import patch

import pytest

from sunny_core import browser_fingerprint as fp
from sunny_core.db import SunnyDB
from sunny_core.mailbox import account_from_row
from sunny_core.openai_auth import OpenAIEmailRegisterFlow, fetch_session, refresh_openai_access_token
from sunny_core.protocol_auth import ProtocolRegistrationFlow


def connect(path):
    db = SunnyDB.__new__(SunnyDB)
    db.postgres = False
    db.task_id = "test-fingerprint"
    db.conn = sqlite3.connect(path, timeout=30)
    db.conn.row_factory = sqlite3.Row
    return db


@pytest.fixture
def database(tmp_path):
    path = tmp_path / "fingerprints.db"
    db = connect(path)
    db.conn.executescript("""
        CREATE TABLE sunny_mailboxes(id INTEGER PRIMARY KEY,email TEXT,rebind_email TEXT DEFAULT '',
            status TEXT DEFAULT '未注册',registered_at TEXT,openai_rt TEXT DEFAULT '',browser_fingerprint_json TEXT DEFAULT '');
        CREATE TABLE sunny_accounts(id INTEGER PRIMARY KEY,mailbox_id INTEGER,email TEXT,status TEXT DEFAULT 'pending',
            access_token TEXT DEFAULT '',openai_rt TEXT DEFAULT '',browser_fingerprint_json TEXT DEFAULT '');
        INSERT INTO sunny_mailboxes(id,email) VALUES(1,'new@example.com');
        INSERT INTO sunny_accounts(id,mailbox_id,email) VALUES(2,1,'new@example.com');
    """)
    yield db, path
    db.close()


def test_registration_record_survives_new_connections_and_all_login_modes(database):
    db, path = database
    with patch.object(fp.random, "choices", return_value=[154]) as choose:
        registered = db.ensure_browser_fingerprint("new@example.com", mailbox_id=1, registration=True)
        choose.assert_called_once()
    profile = fp.read_account_fingerprint(registered)
    assert profile.chrome_major == 154
    for _ in range(3):
        reopened = connect(path)
        try:
            with patch.object(fp, "generate_register_fingerprint", side_effect=AssertionError("must reuse")):
                assert reopened.ensure_browser_fingerprint("new@example.com", mailbox_id=1) == registered
                row = dict(reopened.conn.execute("SELECT * FROM sunny_mailboxes WHERE id=1").fetchone())
                row.update(password="p", client_id="client", refresh_token="mail-rt")
                for mode in ("protocol", "background", "visible"):
                    account = account_from_row(row)
                    flow = ProtocolRegistrationFlow(account, existing_account=True) if mode == "protocol" else OpenAIEmailRegisterFlow(account, "", mode == "background", None, existing_account=True)
                    assert asdict(flow.fingerprint) == asdict(profile)
        finally:
            reopened.close()
    assert db.conn.execute("SELECT browser_fingerprint_json FROM sunny_accounts WHERE id=2").fetchone()[0] == registered


def test_old_account_uses_fixed_152_without_sampling(database):
    db, _ = database
    db.conn.execute("UPDATE sunny_mailboxes SET status='已注册' WHERE id=1")
    db.conn.commit()
    with patch.object(fp, "generate_register_fingerprint", side_effect=AssertionError("legacy must not draw")):
        saved = db.ensure_browser_fingerprint("new@example.com", mailbox_id=1, registration=True)
    assert fp.read_account_fingerprint(saved) == fp.default_account_fingerprint()
    assert fp.default_account_fingerprint() == fp.default_account_fingerprint()


def test_login_without_history_defaults_to_152_even_for_unclassified_status(database):
    db, _ = database
    with patch.object(fp, "generate_register_fingerprint", side_effect=AssertionError("login must not draw")):
        saved = db.ensure_browser_fingerprint("new@example.com", mailbox_id=1)
    assert fp.read_account_fingerprint(saved).chrome_major == 152


def test_concurrent_first_registration_commits_only_one_profile(database):
    _, path = database
    def claim(_):
        db = connect(path)
        try:
            return db.ensure_browser_fingerprint("new@example.com", mailbox_id=1, registration=True)
        finally:
            db.close()
    with patch.object(fp.random, "choices", return_value=[146]) as choose:
        with ThreadPoolExecutor(max_workers=8) as pool:
            results = list(pool.map(claim, range(16)))
        choose.assert_called_once()
    assert len(set(results)) == 1
    assert fp.read_account_fingerprint(results[0]).chrome_major == 146


def test_alias_rebind_and_failed_retry_keep_profile(database):
    db, _ = database
    with patch.object(fp.random, "choices", return_value=[150]):
        saved = db.ensure_browser_fingerprint("new@example.com", mailbox_id=1, registration=True)
    db.conn.execute("UPDATE sunny_mailboxes SET rebind_email='alias@example.com',status='失败' WHERE id=1")
    db.conn.commit()
    with patch.object(fp, "generate_register_fingerprint", side_effect=AssertionError("retry must not draw")):
        assert db.ensure_browser_fingerprint("ALIAS@example.com", mailbox_id=1) == saved
        assert db.ensure_browser_fingerprint("new@example.com", registration=True) == saved
    with pytest.raises(ValueError, match="owner"):
        db.ensure_browser_fingerprint("different@example.com", mailbox_id=1)


def test_corrupt_record_is_preserved_and_never_silently_replaced(database):
    db, _ = database
    db.conn.execute("UPDATE sunny_mailboxes SET browser_fingerprint_json='broken' WHERE id=1")
    db.conn.commit()
    with pytest.raises(ValueError, match="refusing"):
        db.ensure_browser_fingerprint("new@example.com", mailbox_id=1, registration=True)
    assert db.conn.execute("SELECT browser_fingerprint_json FROM sunny_mailboxes WHERE id=1").fetchone()[0] == "broken"


@pytest.mark.parametrize("major", [154, 152, 150, 146])
def test_rt_refresh_and_session_read_use_the_saved_profile(major):
    with patch.object(fp.random, "choices", return_value=[major]):
        profile = fp.generate_register_fingerprint()
    with patch("sunny_core.openai_auth.curl_requests.Session") as factory:
        session = factory.return_value.__enter__.return_value
        session.post.return_value.ok = True
        session.post.return_value.json.return_value = {"access_token": "new-at"}
        assert refresh_openai_access_token("rt_test", "", fingerprint=profile)["access_token"] == "new-at"
        assert factory.call_args.kwargs["impersonate"] == profile.impersonate
        assert session.post.call_args.kwargs["headers"]["user-agent"] == profile.user_agent
        session.get.return_value.ok = True
        session.get.return_value.json.return_value = {"accessToken": "session-at"}
        assert fetch_session("new-at", fingerprint=profile)["access_token"] == "session-at"
        assert session.get.call_args.kwargs["headers"]["sec-ch-ua"] == profile.headers()["sec-ch-ua"]


def test_default_profile_matches_go_migration():
    from pathlib import Path
    source = (Path(__file__).resolve().parents[2] / "backend/sunny_browser_fingerprint.go").read_text(encoding="utf-8")
    raw = source.split("const sunnyLegacyBrowserFingerprintJSON = " + chr(96), 1)[1].split(chr(96), 1)[0]
    assert json.loads(raw) == asdict(fp.default_account_fingerprint())
