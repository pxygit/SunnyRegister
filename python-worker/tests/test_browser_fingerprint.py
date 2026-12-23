from collections import Counter
from contextlib import closing
from dataclasses import replace
import random
from unittest.mock import MagicMock, patch

import pytest

from sunny_core import browser_fingerprint as fp
from sunny_core.browser_backend import open_registration_browser
from sunny_core.mailbox import MailAccount
from sunny_core.openai_auth import OpenAIEmailRegisterFlow, openai_browser_headers
from sunny_core.protocol_auth import ProtocolRegistrationFlow
from sunny_core.sentinel import SentinelNodeRuntime


def make_account():
    return MailAccount("user@example.com", "password", "client", "mail-rt", "")


@pytest.mark.parametrize("major", [154, 152, 150, 146])
def test_selected_version_matches_http_hints_and_native_tls(major):
    from curl_cffi import Curl
    with patch.object(fp.random, "choices", return_value=[major]):
        profile = fp.generate_register_fingerprint()
    headers = profile.headers()
    assert f"Chrome/{major}.0.0.0" in headers["user-agent"]
    assert f'"Google Chrome";v="{major}"' in headers["sec-ch-ua"]
    assert f'"Google Chrome";v="{major}.0.0.0"' in headers["sec-ch-ua-full-version-list"]
    assert headers["sec-ch-ua-platform"] == '"Windows"'
    assert profile.platform == "Win32"
    assert profile.camoufox_config()["navigator.userAgent"] == headers["user-agent"]
    assert openai_browser_headers(fingerprint=profile)["sec-ch-ua"] == headers["sec-ch-ua"]
    with closing(Curl()) as curl:
        assert curl.impersonate(profile.impersonate) == 0
    flow = ProtocolRegistrationFlow(make_account())
    flow.fingerprint = profile
    with patch("curl_cffi.requests.Session") as session:
        flow._new_session()
    assert session.call_args.kwargs["impersonate"] == f"chrome{major}"
    assert session.return_value.headers.update.call_args.args[0]["user-agent"] == headers["user-agent"]


def test_sampling_matches_requested_distribution(monkeypatch):
    monkeypatch.setattr(fp, "random", random.Random(20261223))
    counts = Counter(fp.generate_register_fingerprint().chrome_major for _ in range(20000))
    assert set(counts) == {154, 152, 150, 146}
    for major, fraction in {154: .35, 152: .35, 150: .10, 146: .20}.items():
        assert abs(counts[major] / 20000 - fraction) < .015


def test_login_and_protocol_handoff_keep_one_draw():
    account = make_account()
    with patch.object(fp.random, "choices", return_value=[152]) as choose:
        protocol = ProtocolRegistrationFlow(account, existing_account=True)
        browser = OpenAIEmailRegisterFlow(account, "", True, None, existing_account=True)
        retry = OpenAIEmailRegisterFlow(account, "", True, None, existing_account=True)
        copy = replace(account, email="rebound@example.com", chatgpt_password="")
        rebound = ProtocolRegistrationFlow(copy, existing_account=True)
    assert protocol.fingerprint is browser.fingerprint is retry.fingerprint is rebound.fingerprint
    assert protocol.fingerprint.chrome_major == 152
    choose.assert_called_once()


def test_separate_accounts_get_independent_draws():
    with patch.object(fp.random, "choices", side_effect=[[154], [146]]):
        first = ProtocolRegistrationFlow(make_account()).fingerprint
        second = ProtocolRegistrationFlow(make_account()).fingerprint
    assert first.chrome_major == 154
    assert second.chrome_major == 146


@pytest.mark.parametrize("headless", [True, False])
def test_browser_backend_applies_profile_before_page_creation(headless):
    profile = fp.generate_register_fingerprint()
    browser = MagicMock()
    context = browser.new_context.return_value
    with patch("camoufox.sync_api.Camoufox") as camoufox, patch("playwright.sync_api.sync_playwright") as playwright:
        camoufox.return_value.__enter__.return_value = browser
        playwright.return_value.__enter__.return_value.chromium.launch.return_value = browser
        with open_registration_browser(headless=headless, proxy_url="", fingerprint=profile, log=lambda _: None):
            context.set_extra_http_headers.assert_called_with(profile.headers())
            assert profile.user_agent in context.add_init_script.call_args.args[0]
            browser.new_context.return_value.new_page.assert_not_called()
    if headless:
        assert camoufox.call_args.kwargs["os"] == "windows"
        assert camoufox.call_args.kwargs["config"]["navigator.userAgent"] == profile.user_agent
    else:
        assert browser.new_context.call_args.kwargs["user_agent"] == profile.user_agent


def test_runtime_uses_the_account_profile_for_each_step():
    profile = fp.generate_register_fingerprint()
    with patch("sunny_core.sentinel.shutil.which", return_value="node"):
        runtime = SentinelNodeRuntime(object(), fingerprint=profile)
    with patch.object(runtime, "_run", return_value={"request_p": "proof"}) as run, patch.object(runtime, "_v8_request", return_value={"p": "proof", "t": "", "so": ""}) as request:
        runtime.requirements_token()
        runtime.build_headers(challenge_payload={"token": "test"}, cached_proof="proof", enforcement="", device_id="id", flow="authorize_continue")
    assert run.call_args.args[0]["userAgent"] == profile.user_agent
    payload = request.call_args.args[0]
    assert payload["user_agent"] == profile.user_agent
    assert payload["width"] == profile.screen_width
    assert payload["cores"] == profile.hardware_concurrency
    assert payload["languages"] == ",".join(profile.languages)
