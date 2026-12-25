from __future__ import annotations

import base64
import json
from typing import Any

from curl_cffi import requests as curl_requests

from .browser_traffic import ProxyTrafficMeter, use_traffic_meter


USAGE_URL = "https://chatgpt.com/backend-api/wham/usage"
AT_ERROR_MARKERS = (
    "token_expired", "expired_token", "token_invalidated", "token_revoked",
    "invalid_token", "invalid_access_token", "invalid access token", "token has expired",
    "token is expired", "token has been invalidated", "token has been revoked", "invalid_grant",
)
ACCOUNT_ERROR_MARKERS = (
    "account_deactivated", "account_disabled", "user_deactivated", "user_disabled",
    "account_suspended", "account_banned", "account has been deactivated",
    "account has been disabled", "account is deactivated", "account is disabled",
)


def _error_text(payload: Any) -> str:
    if not isinstance(payload, dict):
        return ""
    parts = []
    for key in ("error", "detail", "code", "type", "message"):
        value = payload.get(key)
        if isinstance(value, dict):
            parts.append(_error_text(value))
        elif isinstance(value, str):
            parts.append(value)
    return " ".join(parts).strip()


def _preview(response) -> str:
    text = " ".join(str(getattr(response, "text", "") or "").split())
    return f"HTTP {response.status_code}, {text[:300] or 'empty response'}"


def _classify(response) -> dict[str, Any]:
    try:
        payload = response.json()
    except Exception:
        payload = None
    status = response.status_code
    if 200 <= status < 300:
        return {"status": "valid", "http_status": status}
    error = _error_text(payload).lower()
    if any(marker in error for marker in ACCOUNT_ERROR_MARKERS):
        return {"status": "deactivated", "error": f"账户已停用: {_preview(response)}", "http_status": status}
    if "token_revoked" in error:
        return {"status": "invalid", "error": f"AT 已被服务端撤销 (HTTP {status}, token_revoked)",
                "http_status": status, "error_code": "token_revoked"}
    if status == 401 or any(marker in error for marker in AT_ERROR_MARKERS):
        return {"status": "invalid", "error": f"AT 无效或已过期: {_preview(response)}", "http_status": status}
    if status == 403:
        return {"status": "blocked", "error": f"AT 测活请求被拒绝，有效性未确认: {_preview(response)}", "http_status": status}
    return {"status": "probe_failed", "error": f"AT 测活未确认: {_preview(response)}", "http_status": status}


def _account_id(access_token: str) -> str:
    try:
        segment = access_token.split(".")[1]
        payload = json.loads(base64.urlsafe_b64decode(segment + "=" * (-len(segment) % 4)))
    except (ValueError, IndexError, UnicodeError):
        return ""
    if not isinstance(payload, dict):
        return ""
    auth = payload.get("https://api.openai.com/auth")
    auth = auth if isinstance(auth, dict) else {}
    return str(auth.get("chatgpt_account_id") or auth.get("account_id") or payload.get("chatgpt_account_id") or payload.get("account_id") or "").strip()


def _request(access_token: str, proxy_url: str, chatgpt_account_id: str = "") -> dict[str, Any]:
    proxies = {"http": proxy_url, "https": proxy_url} if proxy_url else None
    session = curl_requests.Session(impersonate="chrome110", proxies=proxies, timeout=30)
    headers = {
        "Accept": "application/json",
        "Content-Type": "application/json",
        "Authorization": f"Bearer {access_token}",
        "User-Agent": "codex_cli_rs/0.76.0",
        "Origin": "https://chatgpt.com",
        "Referer": "https://chatgpt.com/",
    }
    account_id = _account_id(access_token) or str(chatgpt_account_id or "").strip()
    if account_id:
        headers["Chatgpt-Account-Id"] = account_id
    try:
        response = session.get(USAGE_URL, headers=headers, allow_redirects=False)
        return _classify(response)
    finally:
        session.close()


def probe_access_token(
    access_token: str,
    proxy_url: str = "",
    chatgpt_account_id: str = "",
    proxy_candidates: list[str] | None = None,
) -> dict[str, Any]:
    token = str(access_token or "").strip()
    if not token:
        return {"status": "invalid", "error": "账户缺少 Access Token，需要恢复登录凭证"}

    configured_proxy = str(proxy_url or "").strip()
    if proxy_candidates is not None:
        attempts: list[tuple[str, str]] = []
        seen: set[str] = set()
        for index, candidate in enumerate([configured_proxy, *proxy_candidates]):
            candidate = str(candidate or "").strip()
            if not candidate or candidate in seen:
                continue
            seen.add(candidate)
            attempts.append(("配置代理" if index == 0 else f"备用代理{len(attempts)}", candidate))
            if len(attempts) >= 2:
                break
        if not attempts:
            attempts = [("服务器直连", "")]
    else:
        attempts = [("配置代理", configured_proxy), ("服务器直连", "")] if configured_proxy else [("服务器直连", "")]
    meter = ProxyTrafficMeter(proxy_url=configured_proxy, tracked_proxy=bool(configured_proxy), operation="access_token_probe")
    errors: list[str] = []
    all_blocked = True
    for source, proxy in attempts:
        try:
            with use_traffic_meter(meter):
                result = _request(token, proxy, chatgpt_account_id)
        except Exception as exc:
            all_blocked = False
            errors.append(f"{source}={exc}")
            continue
        result["source"] = source
        if result.get("status") in {"valid", "invalid", "deactivated"}:
            result["traffic"] = meter.snapshot()
            return result
        if result.get("status") != "blocked":
            all_blocked = False
        errors.append(f"{source}={result.get('error') or '未得到可判定响应'}")
    return {
        "status": "blocked" if all_blocked else "probe_failed",
        "error": "AT 测活未得到可判定响应，未判定令牌失效；" + "; ".join(errors),
        "traffic": meter.snapshot(),
    }
