from __future__ import annotations

import sys
from pathlib import Path
from unittest.mock import Mock
from urllib.parse import parse_qs, urlsplit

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
        "seat_quantity": 2,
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


@pytest.fixture
def team_job(monkeypatch):
    sid = "oaics_fixture"
    http = Mock()
    http.get.return_value.status_code = 200
    http.get.return_value.json.return_value = {
        "checkout_session_id": sid, "business_seat_offer": {"minimum_seats": 1},
    }
    http.post.return_value.status_code = 200
    http.post.return_value.json.return_value = {
        "success": True, "checkout_session": {
            "checkout_session_id": sid, "seat_quantity": 1, "premium_seat_quantity": 0,
            "amount_due": 12500, "currency": "php",
        },
    }
    create = Mock(return_value={"http": http, "data": {
        "checkout_session_id": sid, "processor_entity": "openai_llc", "checkout_url": "draft",
    }})
    monkeypatch.setattr(checkout_app, "extract_access_token", lambda _: ("token", {}))
    monkeypatch.setattr(checkout_app, "create_checkout", create)
    monkeypatch.setattr(checkout_app.sc, "build_http", Mock(side_effect=AssertionError("unexpected HTTP")))
    monkeypatch.setattr(checkout_app.time, "sleep", Mock(side_effect=AssertionError("unexpected retry")))
    state = {}
    store = Mock()
    store.cancelled.return_value = False
    store.get.return_value = state
    store.update.side_effect = lambda job, **fields: state.update(fields)
    store._run_single.side_effect = lambda *args: checkout_app.JobStore._run_single(store, *args)

    def run(**kwargs):
        checkout_app.JobStore._run_locked(store, "job", {
            "plan": "team", "link_type": "hosted", "hosted_link_mode": "short",
            "country": "PH", "currency": "PHP", "token_raw": "fixture", "retry_count": 5,
            "entry_proxies": ["http://proxy.invalid:8080"], "workspace_name": "Team Test", **kwargs,
        })
        create.assert_called_once()
        http.close.assert_called_once()
        if state["status"] != "done":
            assert not state.get("result")
            store._record_success.assert_not_called()
        return state

    return run, http, create


@pytest.mark.parametrize("coupon,interval,amount", [("abc&+ 123", "month", 0), ("", "year", 12500)])
def test_team_single_seat_verified_short_link(team_job, coupon, interval, amount):
    run, http, create = team_job
    http.post.return_value.json.return_value["checkout_session"]["amount_due"] = amount
    state = run(promo_code=coupon, price_interval=interval)
    assert state["status"] == "done", state
    draft = create.call_args.args[1]
    assert draft["entry_point"] == "team_direct_signup"
    assert draft["checkout_ui_mode"] == "custom"
    assert draft["team_plan_data"] == {"seat_quantity": 2, "price_interval": interval, "workspace_name": "Team Test"}
    assert draft["billing_details"] == {"country": "PH", "currency": "PHP"}
    http.get.assert_called_once()
    assert http.get.call_args.args[0].endswith("/openai_llc/oaics_fixture?supports_business_seat_offer=true")
    http.post.assert_called_once()
    assert http.post.call_args.args[0].endswith("/checkout/update")
    body = http.post.call_args.kwargs["json"]
    assert body["seat_quantity"] == 1 and body["premium_seat_quantity"] == 0
    assert body["price_interval"] == interval and body["checkout_session_id"] == "oaics_fixture"
    result = state["result"]
    assert result["checkout_amount"] == amount and result["max_attempts"] == 1
    url = urlsplit(result["checkout_url"])
    assert url.path == "/checkout/openai_llc/oaics_fixture"
    query = parse_qs(url.query)
    assert query["standardSeats"] == ["1"] and query["premiumSeats"] == ["0"]
    assert query["price_interval"] == query["selectedPlan"] == [interval]
    if coupon:
        assert draft["promo_code"] == body["promo_code"] == coupon
        assert query["promoCode"] == [coupon]
        assert parse_qs(urlsplit(query["offer_return_path"][0]).query)["promoCode"] == [coupon]
    else:
        assert "promo_code" not in draft and "promo_code" not in body
        assert "promoCode" not in query and "offer_return_path" not in query


@pytest.mark.parametrize("offer", [{}, {"minimum_seats": 2}, {"single_seat_eligible": "false"},
                                   {"single_seat_eligible": False, "minimum_seats": 1}])
def test_team_single_seat_requires_positive_eligibility(team_job, offer):
    run, http, _ = team_job
    http.get.return_value.json.return_value["business_seat_offer"] = offer
    state = run(seat_quantity=1)
    assert state["status"] == "error" and "未明确允许" in state["error"]
    http.post.assert_not_called()


@pytest.mark.parametrize("changes", [
    {"seat_quantity": 2}, {"premium_seat_quantity": 1}, {"premium_seat_quantity": None},
    {"amount_due": None}, {"amount_due": -1}, {"amount_due": True}, {"currency": "USD"},
    {"checkout_session_id": "oaics_other"}, {"price_interval": "year"},
    {"amount_due": {"amount": 12500, "currency": "USD"}}, {"invoice": {"amount_due": 15000}},
    {"promo_applied": False}, {"promo_code": "different"},
])
def test_team_single_seat_rejects_unverified_result(team_job, changes):
    run, http, _ = team_job
    http.post.return_value.json.return_value["checkout_session"].update(changes)
    state = run(promo_code="fixture")
    assert state["status"] == "error" and state["payment_error"]["retryable"] is False
    http.post.assert_called_once()


def test_team_single_seat_never_returns_stripe_draft(team_job):
    run, http, create = team_job
    create.return_value["data"]["checkout_session_id"] = "cs_live_fixture"
    assert run()["status"] == "error"
    http.get.assert_not_called()
    http.post.assert_not_called()


@pytest.mark.parametrize("status", [200, 400, 503])
def test_team_single_seat_update_rejected(team_job, status):
    run, http, _ = team_job
    http.post.return_value.status_code = status
    http.post.return_value.json.return_value["success"] = False
    state = run()
    assert state["status"] == "error" and "更新单席位" in state["error"]
    http.post.assert_called_once()


def test_team_single_seat_cancel_after_eligibility(team_job):
    run, http, _ = team_job
    http.get.side_effect = InterruptedError("任务已停止")
    assert run()["status"] == "cancelled"
    http.post.assert_not_called()


@pytest.mark.parametrize("overrides", [{"workspace_id": "existing"}, {"hosted_link_mode": "long"}])
def test_team_single_seat_existing_workspace_and_long_mode_keep_original_flow(overrides):
    payload = checkout_app.checkout_payload({
        "plan": "team", "link_type": "hosted", "hosted_link_mode": "short",
        "country": "PH", "currency": "PHP", "seat_quantity": 1, **overrides,
    }, {})
    assert payload["entry_point"] == "team_workspace_purchase_modal"
    assert payload["team_plan_data"]["seat_quantity"] == 1
    assert payload["team_plan_data"].get("existing_workspace_id") == overrides.get("workspace_id")


def test_team_minimum_seats_is_not_a_proxy_error(monkeypatch):
    http = Mock()
    http.post.return_value.status_code = 400
    http.post.return_value.text = '{"detail":"must purchase a minimum of 2 seats"}'
    monkeypatch.setattr(checkout_app, "resolve_payment_sentinel_headers", Mock(return_value={}))
    with pytest.raises(checkout_app.PaymentFlowError) as error:
        checkout_app.create_checkout("token", {"plan_name": "chatgptteamplan"}, "", "device", "did", Mock(), http_session=http)
    assert error.value.code == "TEAM_MINIMUM_SEATS" and not error.value.retryable
