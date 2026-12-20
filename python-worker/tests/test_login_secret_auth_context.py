"""Sanitized state transitions from the supplied password/2FA HAR.

All identifiers, credentials and responses here are synthetic. No live calls.
"""
from types import SimpleNamespace
from unittest.mock import Mock
from urllib.parse import parse_qs, urlsplit

import pytest

from sunny_core.login_secret import ProtocolLoginSecretSetupFlow
from sunny_core.mailbox import MailAccount

AUTH = "https://auth.openai.com"
CHAT = "https://chatgpt.com"


class Response:
    def __init__(self, url, data, status=200, headers=None):
        self.url = url
        self.status_code = status
        self.data = data
        self.headers = headers or {}
        self.text = "synthetic response"

    def json(self):
        return self.data


class PasswordSession:
    """Reject auth API calls that use a previous page's transaction context."""
    def __init__(self):
        self.calls = []
        self.page = ""
        self.password_saved = False
        self.mfa_enabled = False
        self.signins = 0

    def request(self, method, url, **kwargs):
        headers = kwargs.get("headers", {})
        self.calls.append((method, url, kwargs))
        path = urlsplit(url).path
        if path == "/api/auth/csrf":
            return Response(url, {"csrfToken": "synthetic-csrf"})
        if path == "/api/auth/signin/openai":
            self.signins += 1
            return Response(url, {"url": AUTH + "/oauth/authorize?reauth=password"})
        if path == "/oauth/authorize":
            self.page = "email-page"
            return Response(AUTH + "/email-verification?auth_page=email-page", {})
        if path == "/reset-password/new-password":
            self.page = "password-page"
            return Response(url, {})
        if path.startswith("/api/accounts/"):
            if headers.get("openai-auth-page") != self.page:
                return Response(url, {"error": {"code": "invalid_state"}}, 409)
            if path.endswith("/client_auth_session_dump"):
                return Response(url, {"client_auth_session": {"reauth": True, "post_login_add_password": True}})
            if path.endswith("/passwordless/send-otp") or path.endswith("/email-otp/send"):
                return Response(url, {})
            if path.endswith("/email-otp/validate"):
                return Response(url, {
                    "page": {"type": "reset_password_new_password"},
                    "continue_url": AUTH + "/reset-password/new-password?auth_page=password-page",
                })
            if path.endswith("/password/add"):
                assert self.page == "password-page"
                self.password_saved = True
                return Response(url, {"continue_url": CHAT + "/api/auth/callback/openai?code=synthetic"})
        if path == "/api/auth/callback/openai":
            return Response(CHAT + "/settings/security", {})
        if path == "/api/auth/session":
            return Response(url, {"accessToken": "updated-token" if self.password_saved else "original-token"})
        if path.endswith("/mfa_info"):
            factors = [{"id": "totp-factor"}] if self.mfa_enabled else []
            return Response(url, {"mfa_enabled": self.mfa_enabled, "factors": {"totp": factors}})
        if path.endswith("/mfa/enroll"):
            return Response(url, {"secret": "JBSWY3DPEHPK3PXP", "session_id": "enrollment", "factor": {"id": "totp-factor"}})
        if path.endswith("/activate_enrollment"):
            self.mfa_enabled = True
            return Response(url, {"success": True})
        raise AssertionError(f"unexpected synthetic request: {method} {path}")


def make_flow(http=None):
    account = MailAccount("test@example.com", "mail-password", "client", "refresh", "raw")
    return ProtocolLoginSecretSetupFlow(account, {"access_token": "original-token"}, http or PasswordSession())


@pytest.mark.parametrize("needs_resend", [False, True])
def test_password_and_2fa_follow_the_current_auth_page(needs_resend):
    http = PasswordSession()
    flow = make_flow(http)
    logs = []
    flow.log = logs.append
    flow.reader = Mock()
    flow._wait_for_reauth_code = Mock(side_effect=[TimeoutError("no mail"), "123456"] if needs_resend else ["123456"])
    flow._access_token_is_valid = Mock(return_value=True)
    flow._sleep = Mock()
    result = flow.run()

    assert result["complete"], result["errors"]
    assert result["password_added"] and result["totp_added"]
    assert http.signins == 1
    assert http.password_saved and http.mfa_enabled
    assert not any("email-page" in message or "password-page" in message for message in logs)
    signin = next(kwargs for _, url, kwargs in http.calls if urlsplit(url).path == "/api/auth/signin/openai")
    assert parse_qs(signin["data"])["callbackUrl"] == [CHAT + "/settings/security"]
    assert flow.account.chatgpt_password and flow.account.totp_secret
    auth_calls = [(urlsplit(url).path, kwargs["headers"]["openai-auth-page"]) for _, url, kwargs in http.calls if urlsplit(url).path.startswith("/api/accounts/")]
    assert ("/api/accounts/email-otp/validate", "email-page") in auth_calls
    assert ("/api/accounts/password/add", "password-page") in auth_calls
    assert ("/api/accounts/client_auth_session_dump", "email-page") in auth_calls
    assert ("/api/accounts/client_auth_session_dump", "password-page") in auth_calls
    if needs_resend:
        assert ("/api/accounts/passwordless/send-otp", "email-page") in auth_calls
    for _, url, kwargs in http.calls:
        if urlsplit(url).hostname != "auth.openai.com":
            assert "openai-auth-page" not in kwargs.get("headers", {})


@pytest.mark.parametrize("target,expected", [
    (AUTH + "/api/accounts/client_auth_session_dump", True),
    (CHAT + "/api/auth/session", False),
    ("https://auth.openai.com.example.test/api/accounts/test", False),
    ("http://auth.openai.com/api/accounts/test", False),
    (AUTH + "/email-verification", False),
])
def test_auth_context_only_attaches_to_auth_api_without_mutating_headers(target, expected):
    http = SimpleNamespace(request=Mock(return_value=Response(target, {})))
    flow = make_flow(http)
    flow._remember_auth_page(AUTH + "/email-verification?auth_page=page-context")
    headers = {"accept": "application/json"}
    flow._request("GET", target, headers=headers)
    sent = http.request.call_args.kwargs["headers"]
    assert (sent.get("openai-auth-page") == "page-context") is expected
    assert headers == {"accept": "application/json"}


def test_untrusted_page_url_cannot_replace_current_context():
    flow = make_flow()
    trusted = AUTH + "/email-verification?auth_page=current-context"
    flow._remember_auth_page(trusted)
    flow._remember_auth_page("https://other.example/?auth_page=foreign-context")
    flow._remember_auth_page("http://auth.openai.com/?auth_page=insecure-context")
    assert flow._auth_page_url == trusted


def test_navigation_without_response_url_keeps_context_from_requested_url():
    http = SimpleNamespace(request=Mock(return_value=SimpleNamespace(status_code=200, text="", json=lambda: {})))
    flow = make_flow(http)
    target = AUTH + "/email-verification?auth_page=request-context"
    flow._request("GET", target)
    assert flow._auth_page_url == target


def test_each_fresh_signin_clears_previous_page_context():
    http = PasswordSession()
    flow = make_flow(http)
    original = http.request
    resets = []
    def request(method, url, **kwargs):
        if urlsplit(url).path == "/api/auth/csrf":
            resets.append(flow._auth_page_url)
        return original(method, url, **kwargs)
    http.request = request
    flow.reader = Mock()
    flow._wait_for_reauth_code = Mock(return_value="123456")
    flow._remember_auth_page(AUTH + "/email-verification?auth_page=stale-page")
    for _ in range(2):
        flow._reauthenticate(CHAT + "/settings/security", post_login_add_password=True)
    assert resets == ["", ""]


@pytest.mark.parametrize("expired_path", ["/api/accounts/client_auth_session_dump", "/api/accounts/email-otp/validate"])
def test_expiration_restarts_at_signin_instead_of_reusing_page(expired_path):
    class ExpiringSession(PasswordSession):
        expired = False
        def request(self, method, url, **kwargs):
            if urlsplit(url).path == expired_path and not self.expired:
                self.expired = True
                self.calls.append((method, url, kwargs))
                return Response(url, {"error": {"code": "invalid_state"}}, 409)
            return super().request(method, url, **kwargs)
    http = ExpiringSession()
    flow = make_flow(http)
    flow.reader = Mock()
    flow._wait_for_reauth_code = Mock(side_effect=["111111", "222222"])
    assert flow._reauthenticate(CHAT + "/settings/security")["accessToken"]
    assert http.signins == 2
    expected_waits = 1 if expired_path.endswith("session_dump") else 2
    assert flow._wait_for_reauth_code.call_count == expected_waits


def test_failed_password_page_navigation_does_not_submit_password_or_start_2fa():
    class FailedNavigation(PasswordSession):
        def request(self, method, url, **kwargs):
            if urlsplit(url).path == "/reset-password/new-password":
                self.calls.append((method, url, kwargs))
                return Response(url, {}, 503)
            return super().request(method, url, **kwargs)
    http = FailedNavigation()
    flow = make_flow(http)
    flow.reader = Mock()
    flow._wait_for_reauth_code = Mock(return_value="123456")
    result = flow.run()
    assert not result["complete"]
    assert "503" in result["errors"][0]
    assert not any(urlsplit(url).path.endswith("/password/add") or "/mfa/" in url for _, url, _ in http.calls)
    assert not flow.account.chatgpt_password and not flow.account.totp_secret


def test_redirect_location_supplies_auth_page_context_when_final_url_is_opaque():
    target = AUTH + "/oauth/authorize"
    redirect = AUTH + "/email-verification?auth_page=redirect-context"
    response = Response(target, {}, headers={"location": redirect})
    http = SimpleNamespace(request=Mock(return_value=response))
    flow = make_flow(http)

    flow._request("GET", target, allow_redirects=True)

    assert flow._auth_page_url == redirect
