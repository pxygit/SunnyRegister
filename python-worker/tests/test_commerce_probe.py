from contextlib import nullcontext
from types import ModuleType
from unittest.mock import MagicMock, call, patch

import pytest

from sunny_core.commerce_probe import (
    _load_checkout_engine,
    _payment_probe_options,
    _probe_egress_country,
    _payment_methods,
    _task_style_payment_probe,
    probe_payment_methods,
    probe_trial,
)


def response(status: int, payload=None, content_type: str = "application/json"):
    value = MagicMock()
    value.status_code = status
    value.headers = {"content-type": content_type}
    if payload is None:
        value.json.side_effect = ValueError("not json")
    else:
        value.json.return_value = payload
    return value


def test_probe_trial_does_not_run_checkout() -> None:
    session = MagicMock()
    session.get.return_value = response(200, {"state": "eligible"})
    with (
        patch("sunny_core.commerce_probe.curl_requests.Session", return_value=session),
        patch("sunny_core.commerce_probe._task_style_payment_probe") as payment_probe,
    ):
        result = probe_trial("token", "http://register-proxy")

    assert result["trial"] == {"offer": "plus-1-month-free", "state": "eligible", "http": 200, "error": ""}
    assert session.proxies == {
        "http": "http://register-proxy",
        "https": "http://register-proxy",
    }
    payment_probe.assert_not_called()


def test_discount_uses_selected_offer_and_rejects_wrong_coupon() -> None:
    session = MagicMock()
    offer = "plus-2-months-50-pct-off"
    session.get.side_effect = [
        response(200, {"coupon": offer, "state": "eligible"}),
        response(200, {"coupon": "plus-1-month-free", "state": "eligible"}),
    ]
    with patch("sunny_core.commerce_probe.curl_requests.Session", return_value=session):
        result = probe_trial("token", offer=offer)["trial"]
        assert result["offer"] == offer and result["state"] == "eligible"
        assert f"coupon={offer}&" in session.get.call_args.args[0]
        mismatch = probe_trial("token", offer=offer)["trial"]
        assert not mismatch["state"] and mismatch["error"]


def test_trial_retains_only_coupon_evidence_and_prefers_state_over_legacy_flag() -> None:
    session = MagicMock()
    session.get.return_value = response(200, {
        "status": "not_eligible", "eligible": True,
        "ineligibility_reason": "prior_introductory_offer_redeemed",
        "redemption": {"redeemed": True, "workspace_redeemed_at": "2026-01-01", "expires_at": "2026-02-01"},
        "unrelated": "unused",
    })
    with patch("sunny_core.commerce_probe.curl_requests.Session", return_value=session):
        trial = probe_trial("token")["trial"]
    assert trial == {
        "offer": "plus-1-month-free", "state": "not_eligible", "http": 200, "error": "",
        "ineligibility_reason": "prior_introductory_offer_redeemed", "redeemed": True,
        "redeemed_at": "2026-01-01", "expires_at": "2026-02-01",
    }


def test_team_uses_personal_account_and_requires_matching_coupon() -> None:
    session = MagicMock()
    offer = "team-1-month-free"
    accounts = response(200, {"accounts": {
        "biz": {"account": {"structure": "workspace"}},
        "default": {"account": {"structure": "personal", "account_id": "personal-id"}},
    }})
    session.get.side_effect = [
        accounts, response(200, {"coupon": offer, "state": "eligible"}),
        accounts, response(200, {"state": "eligible"}),
        response(401, {}),
    ]
    with patch("sunny_core.commerce_probe.curl_requests.Session", return_value=session):
        assert probe_trial("token", offer=offer)["trial"]["state"] == "eligible"
        assert session.get.call_args.kwargs["headers"]["ChatGPT-Account-ID"] == "personal-id"
        assert not probe_trial("token", offer=offer)["trial"]["state"]
        assert probe_trial("token", offer=offer)["trial"]["http"] == 401
        assert session.get.call_count == 5


def test_probe_payment_methods_only_runs_checkout_for_requested_country() -> None:
    class FakeMeter:
        def __init__(self, **_kwargs):
            pass

        def snapshot(self):
            return {"requests": 2, "total_bytes": 240}

    with (
        patch("sunny_core.commerce_probe.ProxyTrafficMeter", side_effect=FakeMeter),
        patch("sunny_core.commerce_probe.use_traffic_meter", side_effect=lambda meter: nullcontext(meter)),
        patch("sunny_core.commerce_probe._probe_egress_country", return_value=("VN", True, "trace")) as egress,
        patch("sunny_core.commerce_probe._session") as session,
        patch(
            "sunny_core.commerce_probe._task_style_payment_probe",
            return_value={"checkout_kind": "oaics", "payment_methods": ["card", "momo"], "http": 200,
                          "classification": "eligible", "conclusive": True, "error": ""},
        ) as payment_probe,
    ):
        result = probe_payment_methods("token", "http://vn-proxy", "VN", "VND")

    session.assert_called_once_with("http://vn-proxy")
    assert egress.call_args_list == [call(session.return_value), call(session.return_value)]
    payment_probe.assert_called_once_with("token", "VN", "VND", "http://vn-proxy", False,
                                          device_id="", http_session=session.return_value)
    session.return_value.close.assert_called_once()
    assert result["checkout"]["payment_methods"] == ["card", "momo"]
    assert result["checkout"]["classification"] == "eligible"
    assert result["checkout"]["egress_country"] == "VN"
    assert result["traffic"] == {"requests": 2, "total_bytes": 240}


def test_payment_methods_merge_standard_custom_and_future_fields() -> None:
    payload = {
        "payment_method_types": ["card"],
        "custom_payment_methods": [{"id": "cpmt_gopay"}],
        "available_payment_methods": [{"type": "bank_transfer_x"}],
        "payment_method_specs": [{"type": "future_wallet_v2"}],
    }
    assert _payment_methods(payload) == ["card", "cpmt_gopay", "bank_transfer_x", "future_wallet_v2"]


def test_payment_methods_walk_nested_checkout_sections() -> None:
    payload = {"checkout": {"available_payment_methods": [{"id": "nested_wallet"}]}}
    assert _payment_methods(payload) == ["nested_wallet"]


def test_indonesia_payment_probe_matches_gopay_cs_live_mode() -> None:
    options = _payment_probe_options("ID", "IDR")
    assert options["link_type"] == "gopay"
    assert options["checkout_ui_mode"] == "redirect"
    assert options["use_promo"] is False


def test_payment_probe_can_include_free_trial_promotion() -> None:
    options = _payment_probe_options("JP", "JPY", True)
    assert options["use_promo"] is True
    assert options["promo_campaign"] == "plus-1-month-free"
    assert options["promo_on_create"] is True
    assert options["promo_from_query_param"] is True


def test_local_stripe_payment_countries_use_hosted_checkout_mode() -> None:
    countries = {
        "SG": "SGD", "MY": "MYR", "TH": "THB", "IN": "INR", "JP": "JPY",
        "BR": "BRL", "NL": "EUR", "PL": "PLN", "PT": "EUR",
    }
    for country, currency in countries.items():
        options = _payment_probe_options(country, currency)
        assert options["checkout_ui_mode"] == "redirect"
        assert options["checkout_country"] == country
        assert options["checkout_currency"] == currency


def test_task_style_probe_reads_stripe_init_and_elements_payment_methods() -> None:
    http = MagicMock()
    app = ModuleType("app")
    app.checkout_payload = MagicMock(return_value={"billing_details": {"country": "PL", "currency": "PLN"}})
    app.create_checkout = MagicMock(return_value={
        "data": {"checkout_session_id": "cs_live_test", "payment_method_types": ["card"]},
        "http": http,
    })
    app.fetch_custom_checkout_session = MagicMock()

    stripe = ModuleType("stripe_checkout")
    stripe._profile = MagicMock(return_value={"browser_locale": "pl-PL"})
    stripe.verify_pk = MagicMock(return_value="pk_live_test")
    stripe.init_checkout = MagicMock(return_value=(
        {"payment_method_types": ["card", "blik"]},
        "2025-03-31.basil",
        {"payment_method_types": ["card", "blik"], "elements_payment_method_types": ["card", "blik", "p24"]},
    ))
    stripe.fetch_elements_session = MagicMock(return_value={
        "payment_method_specs": [{"type": "card"}, {"type": "blik"}, {"type": "p24"}],
    })

    with patch.dict("sys.modules", {"app": app, "stripe_checkout": stripe}):
        result = _task_style_payment_probe("token", "PL", "PLN", "http://pl-proxy", True)

    assert "kind" not in result
    assert result["payment_methods"] == ["card", "blik", "p24"]
    app.checkout_payload.assert_called_once()
    probe_options = app.checkout_payload.call_args.args[0]
    assert probe_options["use_promo"] is True
    assert probe_options["promo_campaign"] == "plus-1-month-free"
    assert probe_options["promo_on_create"] is True
    assert probe_options["promo_from_query_param"] is True
    stripe.init_checkout.assert_called_once()
    stripe.fetch_elements_session.assert_called_once()
    http.close.assert_called_once()


def test_probe_uses_account_device_and_actual_custom_inventory() -> None:
    _load_checkout_engine()
    import app

    http = MagicMock()
    http.get.side_effect = [
        MagicMock(status_code=200, text="ip=192.0.2.10\nloc=VN\n"), response(200, {}),
        response(200, {"payment_methods": ["momo", {"type": "future.wallet:v2"}],
                       "currency": "vnd", "total_summary": {"due": 490000}}),
        MagicMock(status_code=200, text="loc=VN\n"),
    ]
    http.post.return_value = response(200, {"checkout_session_id": "oaics_1234567890abcdef",
                                            "payment_method_types": ["card", "future.wallet:v2"]})
    http.post.return_value.text = ""
    with (
        patch("sunny_core.commerce_probe._session", return_value=http),
        patch.object(app, "resolve_payment_sentinel_headers", return_value={}),
        patch.object(app.sc, "build_http", side_effect=AssertionError("route must not change")),
    ):
        result = probe_payment_methods("token", "http://vn.example", "VN", "VND", device_id="stored-device")["checkout"]
    assert result["classification"] == "eligible", result
    assert result["payment_methods"] == ["momo", "future.wallet:v2"]
    assert result["method_results"]["card"]["available"] is None
    assert result["method_results"]["momo"]["evidence_sources"] == ["custom_checkout"]
    assert result["method_results"]["future.wallet:v2"]["evidence_sources"] == ["checkout_response", "custom_checkout"]
    assert result["egress_country"] == "VN" and result["egress_evidence_source"] == "checkout_trace"
    assert result["amount_minor"] == 490000 and result["currency"] == "VND"
    assert "headers" not in http.get.call_args_list[0].kwargs
    assert http.post.call_count == 1
    assert http.post.call_args.kwargs["headers"]["OAI-Device-Id"] == "stored-device"
    assert http.post.call_args.kwargs["json"]["billing_details"] == {"country": "VN", "currency": "VND"}
    assert "promo_campaign" not in http.post.call_args.kwargs["json"]
    http.close.assert_called_once()


def test_probe_excludes_saved_history_disabled_and_invalid_entries() -> None:
    assert _payment_methods({"customer": {"payment_methods": [{"type": "card"}]},
                             "previous_checkout": {"payment_method_types": ["paypal"]}}) == []
    assert _payment_methods({"checkoutSession": {
        "customPaymentMethods": [None, 0, False, "pm_private", {"id": "pm_unused"},
                                 {"type": "card", "enabled": False}, {"name": "Disabled wallet"},
                                 {"type": "custom", "provider": {"name": "MoMo"}, "id": "cpmt_opaque"},
                                 {"paymentMethodType": "future_v3", "label": "Not an extra method"}],
        "availablePaymentMethods": {"bank_transfer": True, "pix": {"available": False}},
    }}) == ["MoMo", "future_v3", "bank_transfer"]


@pytest.mark.parametrize(("init", "elements", "expected"), [
    ({}, {}, []),
    ({"payment_method_types": ["card"]}, {"payment_method_specs": []}, []),
    ({"payment_method_types": ["paypal", "blik"]}, {"payment_method_specs": [{"type": "blik"}]}, ["blik"]),
    ({"payment_method_types": ["card"]}, {}, ["card"]),
    ({"payment_method_types": ["card"]}, {"payment_method_specs": [{"type": "card", "disabled": True}]}, []),
])
def test_stripe_ignores_synthetic_defaults_and_honors_current_snapshot(init, elements, expected) -> None:
    http = MagicMock()
    app = ModuleType("app")
    app.checkout_payload = MagicMock(return_value={})
    app.create_checkout = MagicMock(return_value={"data": {"checkout_session_id": "cs_live_test", "publishable_key": "pk"}, "http": http})
    app.fetch_custom_checkout_session = MagicMock()
    stripe = ModuleType("stripe_checkout")
    stripe._profile = MagicMock(return_value={})
    stripe.init_checkout = MagicMock(return_value=(dict(init, invoice={"amount_due": 0}), "v", {"payment_method_types": ["card"]}))
    stripe.fetch_elements_session = MagicMock(return_value=elements)
    with patch.dict("sys.modules", {"app": app, "stripe_checkout": stripe}):
        result = _task_style_payment_probe("token", "JP", "JPY", "http://jp.example")
    assert result["payment_methods"] == expected
    assert result["classification"] == ("eligible" if expected else "unknown")
    assert result["conclusive"] is bool(expected)
    assert result["amount_minor"] == 0
    http.close.assert_called_once()


@pytest.mark.parametrize(("measurement", "classification", "decision"), [
    (("US", True, "trace"), "egress_denied", "proxy_country_mismatch"),
    (("", False, "trace"), "unknown", "egress_unverified"),
])
def test_payment_probe_stops_before_checkout_if_route_is_uncertain(measurement, classification, decision) -> None:
    with (
        patch("sunny_core.commerce_probe._session") as session,
        patch("sunny_core.commerce_probe._probe_egress_country", return_value=measurement),
        patch("sunny_core.commerce_probe._task_style_payment_probe") as payment_probe,
    ):
        result = probe_payment_methods("token", "http://jp-proxy", "JP", "JPY")["checkout"]
    assert result["classification"] == classification and result["decision"] == decision
    assert not result["conclusive"] and result["retryable"]
    payment_probe.assert_not_called()
    session.return_value.close.assert_called_once()


def test_egress_fallback_never_attaches_checkout_credentials() -> None:
    session = MagicMock()
    session.get.side_effect = [MagicMock(status_code=200, text="loc=XX"), TimeoutError(), MagicMock(status_code=200, text="jp\n")]
    assert _probe_egress_country(session) == ("JP", True, "ipinfo")
    for call in session.get.call_args_list:
        assert "headers" not in call.kwargs and call.kwargs["allow_redirects"] is False


@pytest.mark.parametrize(("status", "classification", "retryable"), [(401, "auth_invalid", False), (403, "probe_failed", False), (503, "probe_failed", True)])
def test_payment_probe_respects_checkout_status_and_redacts_errors(status, classification, retryable) -> None:
    with (
        patch("sunny_core.commerce_probe._session") as session,
        patch("sunny_core.commerce_probe._probe_egress_country", return_value=("JP", True, "trace")),
        patch("sunny_core.commerce_probe._task_style_payment_probe", side_effect=RuntimeError(f"OpenAI Checkout HTTP {status}: private")),
    ):
        result = probe_payment_methods("token", "http://jp-proxy", "JP", "JPY")["checkout"]
    assert result["classification"] == classification and result["retryable"] is retryable
    assert "private" not in result["error"] and result["http"] == status
    session.return_value.close.assert_called_once()


def test_probe_does_not_fall_back_to_direct_access() -> None:
    with patch("sunny_core.commerce_probe._session") as session:
        result = probe_payment_methods("token", country="JP", currency="JPY")["checkout"]
    assert result["decision"] == "invalid_proxy"
    session.assert_not_called()


@pytest.mark.parametrize(("after", "state"), [(("US", True, "trace"), "egress_denied"), (("", False, ""), "unknown")])
def test_probe_cannot_confirm_after_egress_changes_or_disappears(after, state) -> None:
    offer = {"payment_methods": ["card"], "classification": "eligible", "conclusive": True, "http": 200,
             "method_results": {"card": {"available": True, "classification": "eligible", "conclusive": True}}}
    with (
        patch("sunny_core.commerce_probe._session") as session,
        patch("sunny_core.commerce_probe._probe_egress_country", side_effect=[("JP", True, "trace"), after]),
        patch("sunny_core.commerce_probe._task_style_payment_probe", return_value=offer) as probe,
    ):
        result = probe_payment_methods("token", "http://proxy", "JP", "JPY")["checkout"]
    assert result["error_stage"] == "egress_postflight" and result["classification"] == state
    assert not result["conclusive"] and not result["payment_methods"] and result["retryable"]
    assert result["method_results"]["card"]["available"] is None
    probe.assert_called_once()
    session.return_value.close.assert_called_once()


def test_probe_status_and_saved_instrument_override_generic_method_types() -> None:
    payload = {
        "payment_method_types": ["card", "disabled_card", "PAYPAL", "future.Wallet-V3"],
        "payment_method_specs": [
            {"type": "card", "unavailable": True}, {"type": "paypal", "status": "pending"},
            {"type": "pix", "provider": "stripe", "availability": "available"},
            {"type": "bank", "id": "pm_private"}, {"id": "src_private", "name": "Saved account"},
        ],
        "available_payment_methods": {"wallet_x": {"eligible": None}, "bank_x": {"enabled": True}},
    }
    assert _payment_methods(payload) == ["future.Wallet-V3", "pix", "bank_x"]


@pytest.mark.parametrize(("message", "classification", "decision"), [
    ("OpenAI Checkout HTTP 400: Billing country must match request country.", "egress_denied", "billing_country_mismatch"),
    ("prerequisite HTTP 401: private", "probe_failed", "checkout_setup_failed"),
])
def test_probe_distinguishes_billing_country_and_setup_failures(message, classification, decision) -> None:
    with (
        patch("sunny_core.commerce_probe._session"),
        patch("sunny_core.commerce_probe._probe_egress_country", return_value=("JP", True, "trace")),
        patch("sunny_core.commerce_probe._task_style_payment_probe", side_effect=RuntimeError(message)),
    ):
        result = probe_payment_methods("token", "http://jp-proxy", "JP", "JPY")["checkout"]
    assert result["classification"] == classification and result["decision"] == decision
    assert not result["conclusive"] and "private" not in result["error"]


@pytest.mark.parametrize(("init", "elements", "decision"), [
    ({}, {}, "payment_method_inventory_missing"),
    ({}, {"payment_method_specs": [{"type": "new.Wallet-X"}]}, "payment_method_inventory_available"),
    ({"currency": "usd"}, {"currency": "jpy", "payment_method_specs": [{"type": "card"}]}, "billing_currency_mismatch"),
    ({"billing_details": {"country": "US"}}, {"payment_method_types": ["card"]}, "billing_country_mismatch"),
])
def test_stripe_wire_excludes_default_card_and_never_confirms_a_payment(init, elements, decision) -> None:
    _load_checkout_engine()
    import app

    http = MagicMock()
    http.post.return_value = response(200, {**init, "total_summary": {"due": 2800}})
    http.get.return_value = response(200, elements)
    created = {"data": {"checkout_session_id": "cs_live_example01234567", "publishable_key": "pk_example",
                        "payment_method_types": ["creation_only"]}, "http": http}
    with patch.object(app, "create_checkout", return_value=created):
        result = _task_style_payment_probe("token", "JP", "JPY", "http://jp.example", True)
    assert result["decision"] == decision, result
    assert result["billing_currency"] == "JPY" and result["amount_minor"] == 2800
    assert result["payment_methods"] == (["new.Wallet-X"] if decision.endswith("_available") else [])
    assert http.post.call_count == http.get.call_count == 1
    assert http.post.call_args.args[0].endswith("/init")
    assert http.get.call_args.args[0].endswith("/elements/sessions")
    params = http.get.call_args.kwargs["params"]
    assert params["currency"] == init.get("currency", "jpy")
    assert all("payment_method_types" not in key for key in params)
    http.close.assert_called_once()


def test_probe_accepts_ordered_types_without_importing_a_saved_or_retired_list() -> None:
    assert _payment_methods({"ordered_payment_method_types": ["direct_card", "Future.Wallet-v3"]}) == [
        "direct_card", "Future.Wallet-v3",
    ]
    assert _payment_methods({"checkoutSession": {"orderedPaymentMethodTypes": ["future+wallet:2"]}}) == ["future+wallet:2"]
    assert _payment_methods({"orderedPaymentMethodTypes": [], "history": {"payment_method_types": ["card"]}}) == []
    assert _payment_methods({"savedPaymentMethods": [{"payment_method_types": ["card"]}]}) == []


@pytest.mark.parametrize(("snapshots", "expected"), [
    ([{"payment_method_types": []}, {}, {}], []),
    ([{}, {"payment_method_types": []}, {"orderedPaymentMethodTypes": ["new_local"]}], ["new_local"]),
    ([{}, {}, {}], ["card"]),
])
def test_custom_checkout_retries_preserve_last_explicit_inventory(snapshots, expected) -> None:
    _load_checkout_engine()
    import app

    created = {"data": {"checkout_session_id": "oaics_1234567890abcdef", "payment_method_types": ["card"]},
               "http": MagicMock()}
    with (
        patch.object(app, "create_checkout", return_value=created) as create,
        patch.object(app, "fetch_custom_checkout_session", side_effect=snapshots) as fetch,
        patch("sunny_core.commerce_probe.time.sleep"),
    ):
        result = _task_style_payment_probe("token", "VN", "VND", "http://vn.example")
    assert result["payment_methods"] == expected and result["conclusive"] is bool(expected)
    assert result["amount_minor"] is None
    assert fetch.call_count == 3
    create.assert_called_once()
    created["http"].close.assert_called_once()


@pytest.mark.parametrize(("totals", "wire"), [
    ({}, None),
    ({"total_summary": {"due": 0}}, "0"),
    ({"amount_minor": 2800}, "2800"),
    ({"invoice": {"amount_due": "2800"}}, "2800"),
])
def test_probe_only_sends_an_actual_stripe_amount(totals, wire) -> None:
    _load_checkout_engine()
    import app

    http = MagicMock()
    http.post.return_value = response(200, {**totals, "orderedPaymentMethodTypes": ["card"]})
    http.get.return_value = response(200, {"payment_method_specs": None, "session_id": "elements_session_1"})
    created = {"data": {"checkout_session_id": "cs_live_example01234567", "publishable_key": "pk_example"}, "http": http}
    with patch.object(app, "create_checkout", return_value=created):
        result = _task_style_payment_probe("token", "JP", "JPY", "http://jp.example")
    params = http.get.call_args.kwargs["params"]
    assert params.get("deferred_intent[amount]") == wire
    assert ("deferred_intent[amount]" in params) == (wire is not None)
    assert params["deferred_intent[payment_method_types][0]"] == "card"
    assert result["amount_minor"] == (int(wire) if wire is not None else None)
    assert result["conclusive"] and result["payment_methods"] == ["card"]


@pytest.mark.parametrize(("detail", "reason"), [
    ({"checkout_session_id": "oaics_elsewhere"}, "checkout_session_mismatch"),
    ({"id": "cs_test_elsewhere"}, "checkout_session_mismatch"),
    ({"livemode": False}, "non_live_checkout"),
    ({"status": "expired"}, "checkout_inactive"),
    ({"billingDetails": {"country": "VN"}, "billingCountry": "PH"}, "billing_country_mismatch"),
    ({"billingDetails": {"currency": "VND"}, "currency": "USD"}, "billing_currency_mismatch"),
])
def test_probe_rejects_a_list_from_an_inconsistent_session(detail, reason) -> None:
    _load_checkout_engine()
    import app

    created = {"data": {"checkout_session_id": "oaics_example01234567", "payment_method_types": ["card"]}, "http": MagicMock()}
    with (
        patch.object(app, "create_checkout", return_value=created),
        patch.object(app, "fetch_custom_checkout_session", return_value={**detail, "payment_methods": ["MoMo"]}),
    ):
        result = _task_style_payment_probe("token", "VN", "VND", "http://vn.example")
    assert result["decision"] == reason and not result["conclusive"]
    assert not result["payment_methods"] and result["classification"] == "unknown"
    assert all(row["available"] is None for row in result["method_results"].values())


def test_probe_never_treats_request_echoes_or_disabled_aliases_as_eligible() -> None:
    assert _payment_methods({"request": {"payment_method_types": ["card"]},
                             "debug": {"payment_method_specs": [{"type": "paypal"}]}}) == []
    assert _payment_methods({
        "payment_method_types": ["direct_card", "cpmt_gopay", "Future.Wallet", "new-wallet"],
        "payment_method_specs": [{"type": "card", "enabled": False}, {"type": "gopay", "eligible": False}],
        "available_payment_methods": {"new_wallet": False},
    }) == ["Future.Wallet"]
