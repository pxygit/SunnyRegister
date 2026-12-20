from types import SimpleNamespace
from unittest.mock import Mock

import pytest

from sunny_core.login_secret import ProtocolLoginSecretSetupFlow, _ProtocolAuthSessionExpired
from sunny_core.mailbox import MailAccount
from sunny_core.openai_auth import TaskCancelledError
from sunny_core.protocol_auth import ProtocolRegistrationFlow
from sunny_core.task_wait import sleep_with_cancel, wait_for_result


@pytest.fixture
def clock(monkeypatch):
    value = SimpleNamespace(now=1000.0, sleeps=[])
    def sleep(seconds):
        value.sleeps.append(seconds)
        value.now += seconds
    monkeypatch.setattr("sunny_core.task_wait.time.monotonic", lambda: value.now)
    monkeypatch.setattr("sunny_core.task_wait.time.sleep", sleep)
    return value


def account():
    return MailAccount("example@example.com", "mail-password", "client", "refresh", "raw")


def test_polling_does_not_extend_deadline(clock):
    budgets = []
    def poll(budget):
        budgets.append(budget)
        clock.now += budget
        raise TimeoutError("mailbox timeout")
    with pytest.raises(TimeoutError, match="email OTP"):
        wait_for_result(poll, timeout=12, check_cancelled=lambda: None, timeout_message="email OTP timeout")
    assert budgets == [10, 1.75]
    assert clock.now == 1012


def test_immediate_reader_timeouts_do_not_spin(clock):
    poll = Mock(side_effect=TimeoutError("not ready"))
    with pytest.raises(TimeoutError):
        wait_for_result(poll, timeout=1, check_cancelled=lambda: None, timeout_message="email OTP timeout")
    assert poll.call_count == 4
    assert clock.now == 1001


def test_zero_wait_does_not_start_reader(clock):
    poll = Mock()
    with pytest.raises(TimeoutError):
        wait_for_result(poll, timeout=0, check_cancelled=lambda: None, timeout_message="timeout")
    poll.assert_not_called()


def test_already_received_code_is_kept_after_slow_network_call(clock):
    def poll(_budget):
        clock.now += 11
        return "123456"
    assert wait_for_result(poll, timeout=10, check_cancelled=lambda: None, timeout_message="timeout") == "123456"


@pytest.mark.parametrize("distinct", [False, True])
def test_mailbox_result_does_not_hide_cancellation(clock, distinct):
    cancelled = False
    def read(_timestamp, budget):
        nonlocal cancelled
        assert budget == 10
        cancelled = True
        return "123456"
    flow = ProtocolLoginSecretSetupFlow(account(), {}, object(), should_cancel=lambda: cancelled)
    reader = SimpleNamespace(wait_for_code=read)
    with pytest.raises(TaskCancelledError):
        if distinct:
            flow._wait_for_distinct_code(reader, 42, {"654321"}, 60)
        else:
            flow._wait_for_code(reader, 42, 60)


def test_registration_wait_honors_short_budget(clock):
    flow = ProtocolRegistrationFlow(account())
    flow.reader = Mock()
    flow.reader.wait_for_code.return_value = "123456"
    assert flow._wait_for_email_code(42, timeout=2.5) == "123456"
    flow.reader.wait_for_code.assert_called_once_with(42, timeout=2.5)


def test_sleep_observes_cancellation(clock):
    def check_cancelled():
        if clock.now >= 1000.5:
            raise TaskCancelledError("cancelled")
    with pytest.raises(TaskCancelledError):
        sleep_with_cancel(30, check_cancelled)
    assert clock.now == 1000.5


@pytest.mark.parametrize("stage", ["password", "totp", "refresh"])
def test_security_setup_propagates_cancellation_and_closes_reader(stage):
    item = account()
    if stage != "password":
        item.chatgpt_password = "saved-password"
    flow = ProtocolLoginSecretSetupFlow(item, {"access_token": "saved-token"}, object())
    flow.reader = Mock()
    flow._session_json = Mock(return_value={"accessToken": "saved-token"})
    flow._add_password = Mock(side_effect=TaskCancelledError("cancelled"))
    flow._setup_2fa = Mock(side_effect=TaskCancelledError("cancelled"))
    if stage == "refresh":
        flow._setup_2fa = Mock(return_value=("saved-secret", {"accessToken": "new-token"}))
        flow._access_token_is_valid = Mock(side_effect=TaskCancelledError("cancelled"))
    with pytest.raises(TaskCancelledError):
        flow.run()
    flow.reader.close.assert_called_once()
    if stage == "password":
        flow._setup_2fa.assert_not_called()
    else:
        assert item.chatgpt_password == "saved-password"


def reauth_flow(send_status=409, error_code="invalid_state"):
    flow = ProtocolLoginSecretSetupFlow(account(), {}, object())
    flow.reader = Mock()
    requests = []
    def request(method, url, **kwargs):
        requests.append((method, url, kwargs))
        if url.endswith("/api/auth/csrf"):
            return 200, {"csrfToken": f"csrf-{len(requests)}"}, ""
        if "/api/auth/signin/openai?" in url:
            return 200, {"url": f"https://auth.openai.com/authorize?transaction={len(requests)}"}, ""
        if url.endswith("/api/accounts/passwordless/send-otp"):
            return send_status, {"error": {"code": error_code}}, error_code
        if url.endswith("/api/accounts/email-otp/validate"):
            return 200, {"continue_url": "https://chatgpt.com/api/auth/callback/openai"}, ""
        if url.endswith("/api/auth/session"):
            return 200, {"accessToken": "new-token"}, ""
        return 200, {}, ""
    flow._request = Mock(side_effect=request)
    return flow, requests


def test_expired_session_starts_fresh_signin_once():
    flow, requests = reauth_flow()
    flow._wait_for_reauth_code = Mock(side_effect=[TimeoutError("OTP timeout"), "654321"])
    result = flow._reauthenticate("https://chatgpt.com/?action=add_password", post_login_add_password=True)
    assert result["accessToken"] == "new-token"
    signins = [url for _, url, _ in requests if "/api/auth/signin/openai?" in url]
    assert len(signins) == 2
    assert all("post_login_add_password=true" in url for url in signins)
    assert len([url for _, url, _ in requests if url.endswith("/api/auth/csrf")]) == 2
    pages = [url for method, url, _ in requests if method == "GET" and "/authorize?" in url]
    assert len(set(pages)) == 2


@pytest.mark.parametrize("status,code", [(409, "invalid_state"), (409, "conflict"), (429, "rate_limit_exceeded")])
def test_reauth_recovery_is_bounded_and_only_for_expiration(status, code):
    flow, requests = reauth_flow(status, code)
    flow._wait_for_reauth_code = Mock(side_effect=TimeoutError("OTP timeout"))
    with pytest.raises(RuntimeError):
        flow._reauthenticate("https://chatgpt.com/?action=add_password")
    signins = [url for _, url, _ in requests if "/api/auth/signin/openai?" in url]
    assert len(signins) == (2 if code == "invalid_state" else 1)


def test_recovery_does_not_reuse_recent_code():
    flow = ProtocolLoginSecretSetupFlow(account(), {}, object())
    flow._reauthenticate_once = Mock(side_effect=[_ProtocolAuthSessionExpired("expired"), {"accessToken": "new"}])
    flow._reauthenticate("https://chatgpt.com/", prefer_recent_email_code=True)
    assert [item.kwargs["prefer_recent_email_code"] for item in flow._reauthenticate_once.call_args_list] == [True, False]


def callback_flow(callback):
    item = account()
    item.chatgpt_password = "saved-password"
    http = SimpleNamespace(cookies=SimpleNamespace(jar=[]), close=Mock())
    flow = ProtocolRegistrationFlow(item, existing_account=True, session=http, post_registration_callback=callback)
    flow.auth_page_url = "https://auth.openai.com/log-in/password"
    flow._start_next_auth = Mock()
    flow._authorize_email = Mock(return_value={"page": {"type": "login_password"}})
    flow._verify_login_password = Mock(return_value={"page": {"type": "login_success"}})
    flow._finish_session = Mock(return_value={"access_token": "saved-token", "protocol_traffic": flow.traffic.snapshot()})
    return flow


def test_final_traffic_includes_callback_requests():
    flow = callback_flow(None)
    def callback(_http, _result):
        flow.traffic.requests += 3
        return {"complete": True}
    flow.post_registration_callback = callback
    result = flow.run()
    assert result["protocol_traffic"]["requests"] == 3
    flow.session.close.assert_called_once()


def test_callback_cancellation_is_not_converted_to_success():
    flow = callback_flow(Mock(side_effect=TaskCancelledError("cancelled")))
    with pytest.raises(TaskCancelledError):
        flow.run()
    flow.session.close.assert_called_once()


def test_protocol_request_observes_cancellation_after_network_return():
    cancelled = False
    response = Mock(status_code=200)
    def request(*_args, **_kwargs):
        nonlocal cancelled
        cancelled = True
        return response
    flow = ProtocolLoginSecretSetupFlow(account(), {}, SimpleNamespace(request=request), should_cancel=lambda: cancelled)
    with pytest.raises(TaskCancelledError):
        flow._request("GET", "https://chatgpt.com/api/auth/session")
    response.json.assert_not_called()


def test_rejected_code_after_explicit_send_keeps_sixty_second_budget():
    flow, requests = reauth_flow(send_status=200)
    flow._wait_for_reauth_code = Mock(side_effect=[TimeoutError("OTP timeout"), "111111", "222222"])
    original = flow._request.side_effect
    codes = []
    def request(method, url, **kwargs):
        if url.endswith("/api/accounts/email-otp/validate"):
            codes.append(kwargs["json"]["code"])
            if len(codes) == 1:
                return 401, {"code": "wrong_email_otp_code"}, "Wrong code"
        return original(method, url, **kwargs)
    flow._request.side_effect = request
    assert flow._reauthenticate("https://chatgpt.com/?action=add_password")["accessToken"] == "new-token"
    assert [item.args[3] for item in flow._wait_for_reauth_code.call_args_list] == [30, 60, 60]
    assert codes == ["111111", "222222"]
