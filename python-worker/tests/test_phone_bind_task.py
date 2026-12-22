from unittest.mock import MagicMock, patch

import pytest

from sunny_core import worker
from sunny_core.mailbox import account_from_row
from sunny_core.openai_auth import DEFAULT_REDIRECT_URI, OpenAIEmailRegisterFlow
from test_stage_status import FakeDB, mailbox


class PhoneDB(FakeDB):
    def fetch_session_by_email(self, email):
        return {"access_token": "saved-at", "session_json": "{}", "storage_state_json": "{}"}


@pytest.mark.parametrize("mode", ["protocol", "background", "visible"])
def test_phone_only_skips_registration_and_token_requirement(mode):
    db = PhoneDB()
    with (
        patch.object(worker, "_prepare_register_proxy", return_value={"register": "", "mode": "direct"}),
        patch.object(worker, "_combined_phone_provider", return_value=None),
        patch.object(worker, "OpenAIEmailRegisterFlow") as flow,
        patch.object(worker, "login_or_register") as register,
        patch.object(worker, "login_or_register_protocol") as protocol,
        patch.object(worker, "_import_sub2api") as reverse,
    ):
        flow.return_value.run_phone_binding.return_value = {"phone_bound": True, "auth_action": "login"}
        ok, result = worker._run_one(db, "sunny_phone_bind", {"registration_stage": worker.CODEX_PHONE_BIND, "execution_mode": mode}, mailbox("已注册"), 1, 1)
    assert ok and result["stage_complete"] and not result["has_refresh_token"]
    assert result["completed_status"] == "已接码"
    assert db.mailbox_updates[-1]["status"] == "已接码"
    assert db.account_updates[-1]["status"] == "phone_bound"
    assert "access_token" not in db.account_updates[-1]
    assert flow.call_args.kwargs["existing_account"] is True
    assert flow.call_args.args[2] is (mode != "visible")
    flow.return_value.run_phone_binding.assert_called_once_with(import_reverse_proxy=False)
    register.assert_not_called()
    protocol.assert_not_called()
    reverse.assert_not_called()


@pytest.mark.parametrize("import_error", [False, True])
def test_phone_bind_import_and_partial_status(import_error):
    db = PhoneDB()
    with (
        patch.object(worker, "_prepare_register_proxy", return_value={"register": "", "mode": "direct"}),
        patch.object(worker, "_combined_phone_provider", return_value=lambda *_: None),
        patch.object(worker, "OpenAIEmailRegisterFlow") as flow,
        patch.object(worker, "_import_sub2api", side_effect=RuntimeError("import unavailable") if import_error else None, return_value={"id": 1}) as reverse,
    ):
        flow.return_value.run_phone_binding.return_value = {"phone_bound": True, "access_token": "new-at", "refresh_token": "new-rt"}
        ok, result = worker._run_one(db, "sunny_phone_bind", {"registration_stage": worker.IMPORT_REVERSE_PROXY, "execution_mode": "background"}, mailbox("已注册"), 1, 1)
    assert ok is (not import_error)
    reverse.assert_called_once()
    assert db.mailbox_updates[-1]["status"] == ("已接码" if import_error else "已反代")
    assert db.account_updates[-1]["status"] == ("phone_bound" if import_error else "reverse_proxied")
    if not import_error:
        assert result["stage_complete"]


def test_phone_checkpoint_survives_token_exchange_failure():
    db = PhoneDB()
    def fail_after_binding(**_kwargs):
        flow.call_args.kwargs["on_progress"]("phone_bound", {"phone_number": "+12025550123"})
        raise RuntimeError("token exchange unavailable")
    with (
        patch.object(worker, "_prepare_register_proxy", return_value={"register": "", "mode": "direct"}),
        patch.object(worker, "_combined_phone_provider", return_value=lambda *_: None),
        patch.object(worker, "OpenAIEmailRegisterFlow") as flow,
    ):
        flow.return_value.run_phone_binding.side_effect = fail_after_binding
        ok, _ = worker._run_one(db, "sunny_phone_bind", {"registration_stage": worker.IMPORT_REVERSE_PROXY}, mailbox("已注册"), 1, 1)
    assert not ok
    assert db.mailbox_updates[-1]["status"] == "已接码"
    assert db.account_updates[-1]["status"] == "phone_bound"


def make_flow():
    return OpenAIEmailRegisterFlow(account_from_row(mailbox("已注册")), "", True, None, existing_account=True)


def test_direct_oauth_does_not_visit_chatgpt_registration():
    flow = make_flow()
    browser = MagicMock()
    browser.backend = "camoufox"
    with (
        patch("sunny_core.openai_auth.open_registration_browser") as launch,
        patch.object(flow, "_authorize_rt_from_browser", return_value={"phone_bound": True}) as authorize,
        patch.object(flow, "_drive_register_or_login") as register,
        patch.object(flow, "_create_openai_signin_url") as signin,
    ):
        launch.return_value.__enter__.return_value = browser
        result = flow.run_phone_binding()
    assert result["phone_bound"]
    authorize.assert_called_once_with(browser.context, browser.context.new_page.return_value, login_existing=True, phone_binding_only=True)
    register.assert_not_called()
    signin.assert_not_called()


@pytest.mark.parametrize("destination", ["phone", "consent", "callback"])
def test_phone_only_oauth_stops_before_token_exchange(destination):
    flow = make_flow()
    page = MagicMock()
    page.url = {"phone": "https://auth.openai.com/add-phone", "consent": "https://auth.openai.com/sign-in-with-chatgpt/codex/consent", "callback": DEFAULT_REDIRECT_URI + "?code=code&state=expected"}[destination]
    def verify(_page):
        flow.phone_verification_completed = True
        return True
    with (
        patch.object(flow, "_prepare_browser_oauth_url", return_value=("https://auth.openai.com/oauth/authorize", "verifier", "expected")),
        patch("sunny_core.openai_auth._goto_auth_page"),
        patch.object(flow, "_has_phone_form", return_value=False),
        patch.object(flow, "_has_totp_challenge", return_value=False),
        patch.object(flow, "_select_codex_account_if_visible", return_value=False),
        patch.object(flow, "_handle_phone_if_possible", side_effect=verify),
        patch.object(flow, "_exchange_browser_code_for_token") as exchange,
        patch.object(flow, "_click_codex_consent_if_visible") as consent,
    ):
        result = flow._authorize_rt_from_browser(MagicMock(), page, login_existing=True, phone_binding_only=True)
    assert result["phone_bound"]
    exchange.assert_not_called()
    consent.assert_not_called()


def test_oauth_login_rejects_registration_page():
    flow = make_flow()
    page = MagicMock()
    page.url = "https://auth.openai.com/create-account/password"
    with patch.object(flow, "_login_secret_rejection", return_value=""), patch.object(flow, "_has_totp_challenge", return_value=False):
        with pytest.raises(RuntimeError, match="仅支持已有账户"):
            flow._drive_register_or_login(page, 0, oauth_login=True)


@pytest.mark.parametrize("phone_only", [True, False])
def test_direct_oauth_logs_in_then_finishes_requested_stage(phone_only):
    flow = make_flow()
    page = MagicMock()
    page.url = "https://auth.openai.com/log-in"
    def login(_page, _timestamp, **kwargs):
        assert kwargs == {"oauth_login": True}
        page.url = "https://auth.openai.com/add-phone"
    def verify(_page):
        flow.phone_verification_completed = True
        page.url = DEFAULT_REDIRECT_URI + "?code=auth-code&state=expected"
        return True
    with (
        patch.object(flow, "_prepare_browser_oauth_url", return_value=("https://auth.openai.com/oauth/authorize", "verifier", "expected")),
        patch("sunny_core.openai_auth._goto_auth_page"),
        patch.object(flow, "_has_phone_form", return_value=False),
        patch.object(flow, "_has_totp_challenge", return_value=False),
        patch.object(flow, "_select_codex_account_if_visible", return_value=False),
        patch.object(flow, "_select_codex_consent_workspace_if_visible", return_value=False),
        patch.object(flow, "_has_workspace_selection", return_value=False),
        patch.object(flow, "_drive_register_or_login", side_effect=login) as signin,
        patch.object(flow, "_handle_phone_if_possible", side_effect=verify),
        patch.object(flow, "_sleep_checked"),
        patch.object(flow, "_exchange_browser_code_for_token", return_value={"refresh_token": "rt"}) as exchange,
    ):
        result = flow._authorize_rt_from_browser(MagicMock(), page, login_existing=True, phone_binding_only=phone_only)
    signin.assert_called_once()
    assert exchange.call_count == (0 if phone_only else 1)
    assert result == ({"phone_bound": True} if phone_only else {"refresh_token": "rt"})
