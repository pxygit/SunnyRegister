"""Team single-seat checkout. Never publish the initial two-seat draft."""

from __future__ import annotations

import re
from urllib.parse import urlencode

from payment_proof_contracts import PaymentFlowError
from ph_short_extractor import checkout_currency, money_minor_units


def single_seat_signup(options: dict) -> bool:
    return (
        options.get("plan") == "team"
        and options.get("link_type") == "hosted"
        and options.get("hosted_link_mode") == "short"
        and not options.get("workspace_id")
        and int(options.get("seat_quantity") or 1) == 1
    )


def _error(message: str, status: int | None = None) -> PaymentFlowError:
    return PaymentFlowError("TEAM_SEAT_OFFER_FAILED", message, phase="checkout", http_status=status)


def _read_response(resp, stage: str, sid: str, entity: str, plan: str) -> dict:
    if resp.status_code != 200:
        raise _error(f"Team {stage}失败：HTTP {resp.status_code}", resp.status_code)
    try:
        data = resp.json()
    except ValueError:
        raise _error(f"Team {stage}未返回有效 JSON") from None
    if not isinstance(data, dict) or data.get("success", True) is not True:
        raise _error(f"Team {stage}未成功")
    session = data.get("checkout_session", data)
    if (not isinstance(session, dict) or session.get("checkout_session_id", session.get("id")) != sid
            or data.get("checkout_session_id", sid) != sid):
        raise _error(f"Team {stage}未确认当前会话")
    if session.get("processor_entity", entity) != entity or session.get("plan_name", plan) != plan:
        raise _error(f"Team {stage}返回的结账主体或套餐不一致")
    return session


def _eligible(session: dict) -> bool:
    # The client capability flag and the draft's seat count are not eligibility.
    offer = session.get("business_seat_offer")
    if not isinstance(offer, dict):
        offer = {}
    flags = [
        obj[key] for obj in (session, offer)
        for key in ("single_seat_eligible", "is_single_seat_eligible") if key in obj
    ]
    minimums = [
        offer[key] for key in ("minimum_seats", "minimum_seat_quantity", "min_seats") if key in offer
    ]
    return (
        bool(flags or minimums)
        and all(flag is True for flag in flags)
        and all(type(n) is int and n == 1 for n in minimums)
        and offer.get("eligible", True) is True
        and offer.get("is_eligible", True) is True
    )


def _verify_final(session: dict, interval: str, currency: str) -> int:
    seats = session.get("team_plan_data", {})
    if not isinstance(seats, dict):
        raise _error("Team 单席位数据格式异常")
    counts = (
        (("standard_seats", "standard_seat_quantity", "seat_quantity"), 1),
        (("premium_seats", "premium_seat_quantity"), 0),
    )
    for names, expected in counts:
        values = [obj[key] for obj in (session, seats) for key in names if key in obj]
        if not values or any(type(value) is not int or value != expected for value in values):
            raise _error("Team 更新后未确认普通 1 席、高级 0 席，已停止返回链接")
    if any(obj.get("price_interval", interval) != interval for obj in (session, seats)):
        raise _error("Team 更新后的计费周期不一致")
    # Do not substitute a line-item subtotal or the draft amount for today's due.
    amounts = []
    for obj, key in (
        (session, "amount_due"), (session, "checkout_amount_minor"),
        (session.get("total_summary"), "due"), (session.get("invoice"), "amount_due"),
        (session.get("total"), "due"),
    ):
        if isinstance(obj, dict) and key in obj:
            for source in (obj, obj[key]):
                if checkout_currency(source) not in ("", currency):
                    raise _error("Team 更新后的应付币种与账单不一致")
            amounts.append(money_minor_units(obj[key]))
    if not amounts or None in amounts or len(set(amounts)) != 1 or amounts[0] < 0:
        raise _error("Team 更新后的应付金额缺失或异常")
    if checkout_currency(session) != currency:
        raise _error("Team 更新后的应付币种缺失或与账单不一致")
    return amounts[0]


def single_seat_link(http, headers: dict, draft: dict, payload: dict, log, check_cancelled) -> tuple[str, int]:
    sid = str(draft.get("checkout_session_id") or "")
    entity = str(draft.get("processor_entity") or "")
    if not re.fullmatch(r"oaics_[A-Za-z0-9_-]+", sid) or not re.fullmatch(r"[A-Za-z0-9_-]+", entity):
        raise _error("Team 单席位需要有效的自定义结账会话，未返回草稿链接")
    plan = payload["plan_name"]
    interval = payload["team_plan_data"]["price_interval"]
    coupon = payload.get("promo_code")
    url = f"https://chatgpt.com/checkout/{entity}/{sid}"
    api = "https://chatgpt.com/backend-api/payments/checkout"
    headers = {**headers, "Referer": url, "Origin": "https://chatgpt.com", "Accept": "application/json"}
    check_cancelled()
    log("正在读取 Team 单席位资格")
    response = http.get(f"{api}/{entity}/{sid}?supports_business_seat_offer=true", headers=headers, timeout=45)
    session = _read_response(response, "读取单席位资格", sid, entity, plan)
    if not _eligible(session):
        raise _error("当前结账会话未明确允许单席位，未更新或返回 2 席草稿")
    check_cancelled()
    log("已确认 Team 单席位资格，正在更新为普通 1 席、高级 0 席")
    body = {
        "checkout_session_id": sid, "processor_entity": entity, "plan_name": plan,
        "price_interval": interval, "seat_quantity": 1, "premium_seat_quantity": 0,
    }
    if coupon:
        body["promo_code"] = coupon
    response = http.post(f"{api}/update", json=body, headers=headers, timeout=45)
    updated = _read_response(response, "更新单席位", sid, entity, plan)
    check_cancelled()
    if coupon and (updated.get("promo_code", coupon) != coupon or updated.get("promo_applied") is False):
        raise _error("Team 更新后优惠码不一致或未生效")
    amount = _verify_final(updated, interval, payload["billing_details"]["currency"])
    params = {"price_interval": interval, "selectedPlan": interval}
    if coupon:
        params = {"promoCode": coupon, **params}
        params["offer_return_path"] = "/pricing/offers?" + urlencode(params)
    params.update(standardSeats="1", premiumSeats="0")
    return url + "?" + urlencode(params), amount
