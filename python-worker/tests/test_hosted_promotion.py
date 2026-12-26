from __future__ import annotations

import sys
from pathlib import Path
from unittest.mock import Mock

import pytest


PAY153_DIR = Path(__file__).parents[1] / "tools" / "pay153_checkout"
if str(PAY153_DIR) not in sys.path:
    sys.path.insert(0, str(PAY153_DIR))

import app as checkout_app  # noqa: E402


@pytest.mark.parametrize(
    ("promo_requested", "campaign", "requires_zero"),
    [
        (False, "plus-1-month-free", False),
        (True, "plus-1-month-free", True),
        (True, "plus-1-month-50-pct-off", False),
        (True, "account-specific-discount", False),
    ],
)
def test_hosted_zero_due_is_required_only_for_free_campaign(
    promo_requested: bool, campaign: str, requires_zero: bool
) -> None:
    assert checkout_app.hosted_requires_zero_due(promo_requested, campaign) is requires_zero


def test_hosted_checkout_payload_follows_promotion_toggle() -> None:
    options = {
        "plan": "plus",
        "link_type": "hosted",
        "country": "PH",
        "currency": "PHP",
        "promo_campaign": "plus-1-month-50-pct-off",
        "use_promo": True,
    }

    discounted = checkout_app.checkout_payload(options.copy(), {})
    original_price = checkout_app.checkout_payload({**options, "use_promo": False}, {})

    assert discounted["promo_campaign"]["promo_campaign_id"] == "plus-1-month-50-pct-off"
    assert "promo_campaign" not in original_price


@pytest.mark.parametrize("plan", ["plus", "pro", "team"])
def test_long_mode_preserves_plan_and_team_coupon(plan: str) -> None:
    payload = checkout_app.checkout_payload({
        "plan": plan,
        "link_type": "hosted",
        "hosted_link_mode": "long",
        "country": "US",
        "currency": "USD",
        "promo_code": "team-fixture",
        "seat_quantity": 2,
    }, {})

    assert payload["checkout_ui_mode"] == "custom"
    assert payload["plan_name"] == checkout_app.PLANS[plan]
    if plan == "team":
        assert payload["entry_point"] == "team_workspace_purchase_modal"
        assert payload["team_plan_data"]["seat_quantity"] == 2
        assert payload["promo_code"] == "team-fixture"
    else:
        assert payload["entry_point"] == "settings_upsell"


def test_team_hosted_payload_defaults_to_one_seat() -> None:
    payload = checkout_app.checkout_payload({
        "plan": "team",
        "link_type": "hosted",
        "country": "US",
        "currency": "USD",
    }, {})

    assert payload["team_plan_data"]["seat_quantity"] == 1


@pytest.mark.parametrize(
    ("mode", "session_id", "source_url", "stripe_url", "expected_url"),
    [
        ("short", "oaics_fixture", "", "", "https://chatgpt.com/checkout/openai_llc/oaics_fixture"),
        ("short", "cs_live_fixture", "", "", "https://chatgpt.com/checkout/openai_llc/cs_live_fixture"),
        ("long", "oaics_fixture", "", "", ""),
        (
            "long", "cs_live_fixture", "https://checkout.stripe.com/c/pay/cs_live_fixture#signed%2Fvalue", "",
            "https://pay.openai.com/c/pay/cs_live_fixture#signed%2Fvalue",
        ),
        (
            "long", "cs_live_fixture", "", "https://checkout.stripe.com/c/pay/cs_live_fixture#signed%2Fvalue",
            "https://pay.openai.com/c/pay/cs_live_fixture#signed%2Fvalue",
        ),
        ("long", "cs_live_fixture", "", "https://pay.openai.com/c/pay/cs_live_fixture#", ""),
        ("long", "cs_live_fixture", "", "https://pay.openai.com/c/pay/cs_live_stale#signed", ""),
    ],
)
def test_hosted_job_returns_only_the_selected_link_type(
    monkeypatch, mode, session_id, source_url, stripe_url, expected_url
) -> None:
    checkout_http = Mock()
    checkout_http.get.return_value.text = ""
    create = Mock(return_value={
        "http": checkout_http,
        "data": {
            "checkout_session_id": session_id,
            "processor_entity": "openai_llc",
            "publishable_key": "pk_fixture",
            "openai_checkout_url": source_url,
        },
    })
    init = Mock(return_value=({}, "fixture", {"stripe_hosted_url": stripe_url}))
    monkeypatch.setattr(checkout_app, "extract_access_token", lambda _: ("token", {}))
    monkeypatch.setattr(checkout_app, "create_checkout", create)
    monkeypatch.setattr(checkout_app.sc, "build_http", Mock())
    monkeypatch.setattr(checkout_app.sc, "init_checkout", init)
    monkeypatch.setattr(checkout_app.sc, "fetch_elements_session", Mock(return_value={}))
    monkeypatch.setattr(checkout_app.sc, "update_tax_region", Mock())
    store = Mock()
    store.cancelled.return_value = False

    checkout_app.JobStore._run_single(store, "fixture", {
        "plan": "team",
        "link_type": "hosted",
        "hosted_link_mode": mode,
        "country": "US",
        "currency": "USD",
        "token_raw": "fixture",
        "entry_proxies": ["http://proxy.invalid:8080"],
        "use_promo": False,
    })

    outcome = store.update.call_args.kwargs
    if expected_url:
        assert outcome["status"] == "done"
        assert outcome["result"]["checkout_url"] == expected_url
    else:
        assert outcome["status"] == "error"
        assert "长链" in outcome["error"]
    if session_id.startswith("oaics_") or source_url:
        init.assert_not_called()
