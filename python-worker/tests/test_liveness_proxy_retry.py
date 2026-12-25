from __future__ import annotations

from unittest.mock import patch

from sunny_core.access_token_probe import probe_access_token
from sunny_core.worker import _liveness_proxy_candidates


def test_probe_retries_once_with_a_different_proxy_for_inconclusive_result() -> None:
    primary = "http://proxy-primary:8080"
    backup = "http://proxy-backup:8080"
    with patch(
        "sunny_core.access_token_probe._request",
        side_effect=[
            {"status": "probe_failed", "error": "proxy timeout"},
            {"status": "valid", "http_status": 200},
        ],
    ) as request:
        result = probe_access_token(
            "access-token",
            primary,
            proxy_candidates=[primary, backup],
        )

    assert result["status"] == "valid"
    assert result["source"] == "备用代理1"
    assert [call.args[1] for call in request.call_args_list] == [primary, backup]


def test_probe_does_not_switch_proxy_after_explicit_auth_failure() -> None:
    primary = "http://proxy-primary:8080"
    backup = "http://proxy-backup:8080"
    with patch(
        "sunny_core.access_token_probe._request",
        return_value={"status": "invalid", "error": "AT expired", "http_status": 401},
    ) as request:
        result = probe_access_token(
            "access-token",
            primary,
            proxy_candidates=[primary, backup],
        )

    assert result["status"] == "invalid"
    request.assert_called_once()


def test_liveness_proxy_candidates_use_backend_snapshot_before_task_pool() -> None:
    payload = {
        "liveness_proxy_candidates_by_account": {"7": ["http://commerce-a:8080", "http://commerce-b:8080"]},
        "proxy_pool": ["http://register-a:8080", "http://register-b:8080"],
    }

    assert _liveness_proxy_candidates(payload, 7, 0) == [
        "http://commerce-a:8080",
        "http://commerce-b:8080",
    ]
