from __future__ import annotations

from unittest.mock import MagicMock, patch

import pytest

from sunny_core import worker
from sunny_core.herosms import HeroSMSClient
from sunny_core.luban_sms import LubanSMSClient
from sunny_core.smsbower import SMSBowerActivation, SMSBowerClient
from sunny_core.smspool import SMSPoolClient


@pytest.mark.parametrize("client_type,prefix", [(HeroSMSClient, "herosms"), (SMSBowerClient, "smsbower")])
@pytest.mark.parametrize("cap", [0, 0.5])
def test_activation_purchases_lowest_available_price_under_cap(client_type, prefix, cap):
    client = client_type({f"{prefix}_api_key": "secret", f"{prefix}_max_price": cap})
    client._available_prices = MagicMock(return_value=[1.2, 0.4, 0.6])
    client._request = MagicMock(return_value="ACCESS_NUMBER:A1:12025550123")
    assert client.get_number() == SMSBowerActivation("A1", "+12025550123")
    client._request.assert_called_once_with("getNumber", timeout=45, service="dr", country="187", maxPrice=0.4, fixedPrice="true")


@pytest.mark.parametrize("client_type,prefix", [(HeroSMSClient, "herosms"), (SMSBowerClient, "smsbower")])
def test_unlimited_activation_omits_max_price(client_type, prefix):
    client = client_type({f"{prefix}_api_key": "secret", f"{prefix}_max_price": -1})
    client._available_prices = MagicMock()
    client._request = MagicMock(return_value="ACCESS_NUMBER:A1:12025550123")
    client.get_number()
    client._available_prices.assert_not_called()
    client._request.assert_called_once_with("getNumber", timeout=45, service="dr", country="187")


def test_price_limit_prevents_allocation_above_cap():
    client = HeroSMSClient({"herosms_api_key": "secret", "herosms_max_price": 0.2})
    client._available_prices = MagicMock(return_value=[0.3, 0.5])
    client._request = MagicMock()
    with pytest.raises(RuntimeError, match="价格"):
        client.get_number()
    client._request.assert_not_called()


def test_hero_offers_use_configured_host_and_exclude_empty_stock():
    client = HeroSMSClient({"herosms_api_key": "secret", "herosms_base_url": "https://custom.example/stubs/handler_api.php"})
    response = MagicMock(status_code=200)
    response.json.return_value = {"data": {"dr": {"187": {"map": {"0.1": 0, "0.4": 2, "0.5": 3}}}}}
    with patch("sunny_core.herosms.requests.get", return_value=response) as request:
        assert client._available_prices() == [0.4, 0.5]
    assert request.call_args.args[0] == "https://custom.example/api/v1/activations/offers/sms"
    assert request.call_args.kwargs["headers"]["Authorization"] == "ApiKey secret"
    assert request.call_args.kwargs["params"] == {"services": "dr", "countries": "187"}


def test_hero_balance_code_finish_and_cancel_protocol():
    client = HeroSMSClient({"herosms_api_key": "secret"})
    client._request = MagicMock(side_effect=["ACCESS_BALANCE:1.25", "STATUS_WAIT_CODE", "STATUS_OK:123456", "ACCESS_ACTIVATION", "ACCESS_CANCEL"])
    assert client.balance() == "1.25"
    with patch("sunny_core.smsbower.time.sleep"):
        assert client.wait_code("A1", timeout=10) == "123456"
    client.finish("A1")
    client.cancel("A1")
    client._request.assert_any_call("setStatus", id="A1", status=6)
    client._request.assert_any_call("setStatus", id="A1", status=8)


def test_hero_retries_cancellation_after_provider_lock_period():
    client = HeroSMSClient({"herosms_api_key": "secret"})
    client._request = MagicMock(side_effect=[RuntimeError("EARLY_CANCEL_DENIED"), "ACCESS_CANCEL"])
    with patch("sunny_core.herosms.time.sleep") as sleep:
        client.cancel("A1")
    sleep.assert_called_once_with(120)
    assert client._request.call_count == 2


def test_worker_includes_herosms_activation_lifecycle():
    db = MagicMock()
    db.get_config.return_value = {"herosms_api_key": "secret"}
    db.resolve_sms_provider_option.return_value = None
    db.sms_provider_option_extra.return_value = {}
    client = MagicMock()
    client.get_number.return_value = SMSBowerActivation("A1", "+12025550123")
    client.wait_code.return_value = "123456"
    with patch.object(worker, "HeroSMSClient", return_value=client):
        provider = worker._herosms_provider(db, "test@example.com")
        number = provider("next", "test@example.com")
        assert number["provider"] == "herosms"
        assert provider("code", "test@example.com", number) == "123456"
        provider("success", "test@example.com", number)
        provider("bad", "test@example.com", number)
    client.finish.assert_called_once_with("A1")
    client.cancel.assert_called_once_with("A1")


@pytest.mark.parametrize("cap", [0, -1, 0.5])
def test_smspool_selects_cheapest_pool_and_respects_unlimited(cap):
    client = SMSPoolClient({"smspool_api_key": "secret", "smspool_max_price": cap})
    response = MagicMock(status_code=200)
    response.json.return_value = [
        {"service": 671, "country": 1, "pool": 3, "price": "0.8"},
        {"service": 671, "country": 1, "pool": 7, "price": "0.3"},
        {"service": 671, "country": 6, "pool": 2, "price": "0.1"},
    ]
    client._post = MagicMock(return_value={"success": 1, "order_id": "A1", "phonenumber": "12025550123"})
    with patch("sunny_core.smspool.requests.get", return_value=response):
        client.get_number()
    params = client._post.call_args.args[1]
    assert params["pool"] == "7"
    if cap == -1:
        assert "max_price" not in params
    else:
        assert params["max_price"] == "0.3000"


def test_luban_selects_cheapest_quote_across_pages():
    client = LubanSMSClient({"luban_api_key": "secret"})
    client._request = MagicMock(side_effect=[
        {"code": 0, "msg": [{"service_id": "expensive", "cost": 0.8}]},
        {"code": 0, "msg": [{"service_id": "cheap", "cost": 0.2}]},
        {"code": 0, "msg": []},
        {"code": 0, "number": "12025550123", "request_id": "A1"},
    ])
    assert client.get_number().request_id == "A1"
    client._request.assert_any_call("List", country="USA", service="OpenAI", language="en", page=2)
    client._request.assert_called_with("getNumber", service_id="cheap")
