from __future__ import annotations

import re
import sys
import time
import uuid
from contextlib import closing
from pathlib import Path
from typing import Any
from urllib.parse import urlsplit

from curl_cffi import requests as curl_requests

from .browser_traffic import ProxyTrafficMeter, use_traffic_meter

TRIAL_URL = (
    "https://chatgpt.com/backend-api/promo_campaign/check_coupon"
    "?coupon={offer}&is_coupon_from_query_param=true"
)
USER_AGENT = "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:144.0) Gecko/20100101 Firefox/144.0"
STRIPE_HOSTED_PAYMENT_COUNTRIES = {"SG", "MY", "TH", "IN", "JP", "BR", "NL", "PL", "PT"}


def _headers(token: str) -> dict[str, str]:
    return {
        "authorization": f"Bearer {token}",
        "referer": "https://chatgpt.com/",
        "user-agent": USER_AGENT,
        "accept": "application/json",
        "accept-language": "en-US,en;q=0.9",
        "oai-language": "en-US",
    }


def _safe_json(response: Any) -> tuple[dict[str, Any], str]:
    try:
        payload = response.json() or {}
        if isinstance(payload, dict):
            return payload, ""
    except Exception:
        pass
    content_type = str(response.headers.get("content-type") or "").split(";", 1)[0]
    return {}, f"HTTP {response.status_code} returned {content_type or 'non-JSON'} content"


def _probe_egress_country(session: Any) -> tuple[str, bool, str]:
    """Measure the current exit, preferring the Checkout origin. Never pass auth headers."""
    attempts = (
        ("https://chatgpt.com/cdn-cgi/trace", "checkout_trace"),
        ("https://www.cloudflare.com/cdn-cgi/trace", "trace"),
        ("https://ipinfo.io/country", "ipinfo"),
    )
    last_error = ""
    for endpoint, source in attempts:
        try:
            response = session.get(endpoint, timeout=6, allow_redirects=False)
            if int(getattr(response, "status_code", 0)) != 200:
                last_error = f"{source}: HTTP {getattr(response, 'status_code', 0)}"
                continue
            body = str(getattr(response, "text", "") or "").strip()
            if source != "ipinfo":
                match = re.search(r"(?m)^loc=([A-Za-z]{2})\s*$", body)
                country = match.group(1).upper() if match else ""
            else:
                country = body.splitlines()[0].strip().upper() if body else ""
            if re.fullmatch(r"[A-Z]{2}", country) and country != "XX":
                return country, True, source
            last_error = f"{source}: country missing"
        except Exception as exc:
            last_error = f"{source}: {type(exc).__name__}"
    return "", False, last_error


def _checkout_kind(session_id: str) -> str:
    value = str(session_id or "").strip().lower()
    if value.startswith("oaics_"):
        return "oaics"
    if value.startswith("cs_live_"):
        return "cs_live"
    if value.startswith("cs_test_"):
        return "cs_test"
    return "unknown"


def _load_checkout_engine() -> None:
    engine_dir = str(Path(__file__).resolve().parents[1] / "tools" / "pay153_checkout")
    if engine_dir not in sys.path:
        sys.path.insert(0, engine_dir)


def _payment_snapshot(payload: dict[str, Any]) -> tuple[list[str], bool]:
    _load_checkout_engine()
    from provider_checkout import published_payment_method_snapshot

    return published_payment_method_snapshot(payload, for_probe=True)


def _payment_methods(payload: dict[str, Any]) -> list[str]:
    return _payment_snapshot(payload)[0]


def _request_with_retry(request: Any) -> Any:
    last_error: Exception | None = None
    for attempt in range(2):
        try:
            return request()
        except Exception as exc:
            last_error = exc
            if attempt == 0:
                time.sleep(0.4)
    assert last_error is not None
    raise last_error


def _session(proxy_url: str) -> Any:
    session = curl_requests.Session(impersonate="firefox144")
    try:
        session.trust_env = False
    except Exception:
        pass
    if proxy_url:
        session.proxies = {"http": proxy_url, "https": proxy_url}
    return session


def _payment_probe_options(country: str, currency: str, use_trial_promotion: bool = False) -> dict[str, Any]:
    indonesia_gopay_probe = country.upper() == "ID" and currency.upper() == "IDR"
    hosted_payment_probe = country.upper() in STRIPE_HOSTED_PAYMENT_COUNTRIES
    return {
        "plan": "plus",
        "country": country,
        "currency": currency,
        "checkout_country": country,
        "checkout_currency": currency,
        "link_type": "gopay" if indonesia_gopay_probe else "paypal",
        "checkout_ui_mode": "redirect" if indonesia_gopay_probe or hosted_payment_probe else "custom",
        "use_promo": bool(use_trial_promotion),
        "promo_campaign": "plus-1-month-free" if use_trial_promotion else "",
        "promo_on_create": bool(use_trial_promotion),
        "promo_from_query_param": bool(use_trial_promotion),
    }


def _probe_failure(exc: Exception, stage: str) -> dict[str, Any]:
    # The adapter can include response bodies or proxy credentials in errors.
    # Only the operation, HTTP code and exception class may leave the worker.
    message = str(exc)
    match = re.search(r"\bHTTP\s+(\d{3})\b|^init 失败 \[(\d{3})\]", message, re.I)
    status = int(getattr(exc, "http_status", 0) or ((match[1] or match[2]) if match else 0))
    if stage == "checkout" and status == 400 and "billing country must match" in message.lower():
        return {
            "http": status, "error_stage": stage, "error": "Checkout rejected the billing country",
            "classification": "egress_denied", "decision": "billing_country_mismatch",
            "conclusive": False, "retryable": True,
        }
    invalid = status == 401 and stage == "checkout" and (
        message.lower().startswith("openai checkout http 401") or getattr(exc, "phase", "") == "checkout"
    )
    if status == 401 and stage == "checkout" and not invalid:
        stage = "checkout_setup"
    retryable = status in {0, 408, 425, 429} or status >= 500
    return {
        "http": status, "error_stage": stage,
        "error": f"{stage}: HTTP {status}" if status else f"{stage}: {type(exc).__name__}",
        "classification": "auth_invalid" if invalid else "probe_failed",
        "decision": "access_token_invalid" if invalid else f"{stage}_failed",
        "conclusive": False, "retryable": retryable and not invalid,
    }


def _probe_amount(snapshot: dict[str, Any]) -> int | None:
    from ph_short_extractor import checkout_amount_minor, money_minor_units

    due = checkout_amount_minor(snapshot)
    return due if due is not None else money_minor_units(snapshot.get("amount_minor"))


def _probe_session_issue(snapshot: dict[str, Any], session_id: str) -> str:
    # Elements can have its own unrelated session_id. Only compare Checkout
    # identifiers, never Elements session IDs or arbitrary provider object IDs.
    for key in ("checkout_session_id", "checkoutSessionId", "session_id", "id"):
        value = str(snapshot.get(key) or "").strip()
        if _checkout_kind(value) != "unknown" and value != session_id:
            return "checkout_session_mismatch"
    if any(snapshot.get(key) is False for key in ("livemode", "live_mode", "liveMode")):
        return "non_live_checkout"
    for key in ("checkout_status", "checkoutStatus", "status"):
        if str(snapshot.get(key) or "").strip().lower() in {"expired", "canceled", "cancelled", "complete", "completed"}:
            return "checkout_inactive"
    return ""


def _task_style_payment_probe(
    access_token: str,
    country: str,
    currency: str,
    checkout_proxy_url: str,
    use_trial_promotion: bool = False,
    *,
    device_id: str = "",
    http_session: Any = None,
) -> dict[str, Any]:
    """Read the current checkout's published methods without confirming a payment."""
    _load_checkout_engine()
    from app import checkout_payload, create_checkout, fetch_custom_checkout_session
    from ph_short_extractor import checkout_currency

    options = _payment_probe_options(country, currency, use_trial_promotion)
    payload = checkout_payload(options, {})
    billing = payload.get("billing_details") or {}
    device_id = device_id.strip() or str(uuid.uuid4())
    created = create_checkout(
        access_token, payload, checkout_proxy_url, device_id, device_id, lambda _message: None,
        use_sen=True, use_so=True, allow_sentinel_fallback=True, http_session=http_session,
    )
    http = created["http"]
    stage = "checkout"
    try:
        data = created.get("data") or {}
        session_id = str(data.get("checkout_session_id") or "").strip()
        kind = _checkout_kind(session_id)
        processor = str(data.get("processor_entity") or "").strip()
        snapshots = [("checkout_response", data)]
        if kind == "oaics":
            stage = "custom_checkout"
            processor = processor or "openai_ie"
            # OAICS sometimes publishes the inventory asynchronously. Record
            # each read so an explicit [] survives a subsequent missing field.
            for attempt in range(3):
                if attempt:
                    time.sleep(0.5 * attempt)
                detail = fetch_custom_checkout_session(http, access_token, session_id, processor, device_id)
                snapshots.append((stage, detail))
                if _payment_methods(detail):
                    break
        elif kind == "cs_live":
            import stripe_checkout as stripe

            stage = "stripe_init"
            profile = stripe._profile(country)
            publishable_key = data.get("publishable_key") or stripe.verify_pk(http, session_id, lambda _message: None)
            init_data, version, context = stripe.init_checkout(
                http, session_id, publishable_key, profile, lambda _message: None,
            )
            snapshots.append((stage, init_data))
            stage = "stripe_elements"
            # The payment transport defaults to card and USD. Do not let a
            # synthetic request value become evidence in an Elements response.
            published_types = _payment_methods({
                key: init_data[key] for key in (
                    "payment_method_types", "paymentMethodTypes", "payment_method_specs", "paymentMethodSpecs",
                    "ordered_payment_method_types", "orderedPaymentMethodTypes",
                ) if key in init_data
            })
            amount = _probe_amount(init_data)
            context["checkout_amount"] = amount if amount is not None else _probe_amount(data)
            context["currency"] = (checkout_currency(init_data) or billing.get("currency") or currency).lower()
            elements_data = stripe.fetch_elements_session(
                http, publishable_key, session_id, context, version, profile, lambda _message: None,
                published_types=published_types,
            )
            snapshots.append((stage, elements_data))

        methods: list[str] = []
        sources: list[str] = []
        seen: dict[str, list[str]] = {}
        amount = None
        actual_currency = ""
        billing_country = ""
        session_issue = ""
        expected_currency = str(billing.get("currency") or currency).upper()
        for source, snapshot in snapshots:
            if not isinstance(snapshot, dict):
                continue
            session_issue = session_issue or _probe_session_issue(snapshot, session_id)
            current, explicit = _payment_snapshot(snapshot)
            if explicit and (kind != "cs_live" or source != "checkout_response"):
                # A later explicit list (even []) supersedes a stale one.
                # Missing fields allow the last published inventory to stand.
                methods = current
                if source not in sources:
                    sources.append(source)
                for method in methods:
                    if source not in seen.setdefault(method, []):
                        seen[method].append(source)
            due = _probe_amount(snapshot)
            if due is not None:
                amount = due
            details = snapshot.get("billing_details") or snapshot.get("billingDetails")
            details = details if isinstance(details, dict) else {}
            # A conflicting Checkout region cannot be repaired by a later
            # Elements response echoing the requested values.
            for value in (details.get("country"), snapshot.get("billing_country"), snapshot.get("billingCountry")):
                if value and (not billing_country or billing_country == country):
                    billing_country = str(value).strip().upper()
            for value in (checkout_currency(details), checkout_currency(snapshot)):
                if value and (not actual_currency or actual_currency == expected_currency):
                    actual_currency = value

        decision = "payment_method_inventory_available"
        if kind not in {"oaics", "cs_live"}:
            decision = "non_live_checkout"
        elif session_issue:
            decision = session_issue
        elif billing_country and billing_country != country:
            decision = "billing_country_mismatch"
        elif actual_currency and actual_currency != expected_currency:
            decision = "billing_currency_mismatch"
        elif not methods:
            decision = "payment_method_inventory_empty" if sources else "payment_method_inventory_missing"
        confirmed = decision == "payment_method_inventory_available"
        results = {}
        for method, evidence in seen.items():
            available = confirmed and method in methods
            results[method] = {
                "available": True if available else None,
                "conclusive": available, "classification": "eligible" if available else "unknown",
                "evidence_sources": evidence,
            }
        return {
            "payment_methods": methods if confirmed else [], "method_results": results,
            "classification": "eligible" if confirmed else "unknown", "conclusive": confirmed,
            "decision": decision, "http": 200, "error": "", "retryable": False,
            "checkout_kind": kind, "processor_entity": processor, "amount_minor": amount,
            "currency": actual_currency or expected_currency, "billing_currency": expected_currency,
            "billing_country": billing_country or country,
            "evidence_sources": sources,
        }
    except Exception as exc:
        return {"payment_methods": [], **_probe_failure(exc, stage)}
    finally:
        if http_session is None:
            http.close()


def _trial_personal_id(payload: dict[str, Any]) -> str:
    accounts = payload.get("accounts")
    if not isinstance(accounts, dict):
        return ""
    for key, row in accounts.items():
        account = row.get("account", row) if isinstance(row, dict) else None
        if isinstance(account, dict) and account.get("structure") == "personal":
            identifier = str(account.get("account_id") or account.get("id") or key).strip()
            if identifier and identifier != "default":
                return identifier
    return ""


def _trial_response(session: Any, token: str, offer: str) -> dict[str, Any]:
    headers = _headers(token)
    if offer == "team-1-month-free":
        response = _request_with_retry(lambda: session.get(
            "https://chatgpt.com/backend-api/accounts/check/v4-2023-04-27", headers=headers.copy(), timeout=30,
        ))
        payload, error = _safe_json(response)
        personal_id = _trial_personal_id(payload)
        if response.status_code != 200 or not personal_id:
            return {"state": "", "http": response.status_code, "error": error or "Personal account unavailable"}
        headers["ChatGPT-Account-ID"] = personal_id
    response = _request_with_retry(lambda: session.get(TRIAL_URL.format(offer=offer), headers=headers, timeout=30))
    payload, error = _safe_json(response)
    actual = str(payload.get("coupon") or "").strip()
    if response.status_code == 200 and actual != offer and (actual or offer == "team-1-month-free"):
        error = error or "Coupon mismatch"
    state = str(payload.get("state") or payload.get("status") or "").strip().lower()
    if not state and isinstance(payload.get("eligible"), bool):
        state = "eligible" if payload["eligible"] else "ineligible"
    if response.status_code != 200 or error:
        return {"state": "", "http": response.status_code, "error": error}
    redemption = payload.get("redemption")
    if not isinstance(redemption, dict):
        redemption = {}
    evidence = {
        "ineligibility_reason": payload.get("ineligibility_reason"),
        "redeemed": redemption.get("redeemed") is True,
        "redeemed_at": (redemption.get("user_redeemed_at") or redemption.get("redeemed_at")
                        or redemption.get("workspace_redeemed_at")),
        "expires_at": redemption.get("expires_at"),
    }
    return {
        "state": state, "http": response.status_code, "error": "",
        **{key: value for key, value in evidence.items() if value and isinstance(value, (str, bool))},
    }


def probe_trial(access_token: str, proxy_url: str = "", offer: str = "plus-1-month-free") -> dict[str, Any]:
    token = str(access_token or "").strip()
    if not token:
        return {
            "trial": {"offer": offer, "state": "", "http": 0, "error": "missing access token"},
            "traffic": {"requests": 0, "total_bytes": 0},
        }
    selected_proxy = str(proxy_url or "").strip()
    session = _session(selected_proxy)
    meter = ProxyTrafficMeter(
        proxy_url=selected_proxy,
        tracked_proxy=bool(selected_proxy),
        operation="commerce_trial",
    )
    result: dict[str, Any] = {
        "trial": {"offer": offer, "state": "", "http": 0, "error": ""},
        "traffic": {"requests": 0, "total_bytes": 0},
    }
    try:
        try:
            with use_traffic_meter(meter):
                result["trial"].update(_trial_response(session, token, offer))
        except Exception as exc:
            result["trial"]["error"] = f"{type(exc).__name__}: {str(exc)[:240]}"
        result["traffic"] = meter.snapshot()
        return result
    finally:
        session.close()


def _verify_payment_route(session: Any, checkout: dict[str, Any], country: str, stage: str) -> bool:
    measured, verified, source = _probe_egress_country(session)
    checkout.update(egress_country=measured, egress_verified=verified, egress_evidence_source=source)
    if verified and measured == country:
        return True
    # A rotating proxy can change countries between preflight and Checkout.
    # Keep the underlying evidence for diagnosis, never as current methods.
    checkout.update(payment_methods=[], classification="unknown", conclusive=False, decision="egress_unverified",
                    error_stage=stage, retryable=True)
    for row in checkout["method_results"].values():
        row.update(available=None, conclusive=False, classification="unknown")
    if verified and measured:
        checkout.update(classification="egress_denied", decision="proxy_country_mismatch",
                        error=f"proxy egress {measured} does not match {country}")
    return False


def probe_payment_methods(
    access_token: str,
    proxy_url: str = "",
    country: str = "US",
    currency: str = "USD",
    use_trial_promotion: bool = False,
    *,
    device_id: str = "",
) -> dict[str, Any]:
    token = str(access_token or "").strip()
    country = str(country or "").strip().upper()
    currency = str(currency or "").strip().upper()
    proxy = str(proxy_url or "").strip()
    checkout: dict[str, Any] = {
        "payment_methods": [], "method_results": {}, "evidence_sources": [], "http": 0, "error": "",
        "classification": "unknown", "conclusive": False, "retryable": False, "decision": "egress_unverified",
        "egress_country": "", "egress_verified": False, "billing_country": country, "currency": currency,
    }
    meter = ProxyTrafficMeter(proxy_url=proxy, tracked_proxy=bool(proxy), operation="payment_method_probe")
    stage = "configuration"
    try:
        route = urlsplit(proxy)
        if not token:
            checkout.update(classification="auth_invalid", decision="missing_access_token",
                            error="missing access token", error_stage=stage)
        elif not route.hostname or route.scheme not in {"http", "https", "socks5", "socks5h"}:
            checkout.update(classification="probe_failed", decision="invalid_proxy",
                            error="invalid payment proxy", error_stage=stage)
        elif not re.fullmatch(r"[A-Z]{2}", country) or not re.fullmatch(r"[A-Z]{3}", currency):
            checkout.update(decision="invalid_billing_region", error_stage=stage)
        else:
            stage = "egress_preflight"
            with use_traffic_meter(meter), closing(_session(proxy)) as http:
                if _verify_payment_route(http, checkout, country, stage):
                    stage = "checkout"
                    checkout.update(_task_style_payment_probe(
                        token, country, currency, proxy, use_trial_promotion,
                        device_id=device_id, http_session=http,
                    ))
                    if checkout["conclusive"]:
                        stage = "egress_postflight"
                        _verify_payment_route(http, checkout, country, stage)
    except Exception as exc:
        checkout.update(payment_methods=[], method_results={}, **_probe_failure(exc, stage))
    return {"checkout": checkout, "traffic": meter.snapshot()}
