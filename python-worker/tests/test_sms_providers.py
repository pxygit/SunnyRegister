from __future__ import annotations

from unittest.mock import MagicMock, patch

import pytest

from sunny_core import worker
from sunny_core.db import SunnyDB
from sunny_core.herosms import HeroSMSClient
from sunny_core.luban_sms import LubanSMSClient
from sunny_core.smsbower import SMSBowerActivation, SMSBowerClient
from sunny_core.smspool import SMSPoolClient
from sunny_core.tigersms import TigerSMSClient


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


@pytest.mark.parametrize("cap", [0, 0.5])
def test_tiger_selects_lowest_stocked_tier_with_actual_price_settlement(cap):
    client = TigerSMSClient({"tigersms_api_key": "secret", "tigersms_max_price": cap})
    client._request = MagicMock(side_effect=[
        '{"187":{"dr":{"prices":{"0.1":0,"0.4":2,"0.6":5,"NaN":2}}}}',
        "ACCESS_NUMBER:A1:12025550123",
    ])
    assert client.get_number() == SMSBowerActivation("A1", "+12025550123")
    client._request.assert_any_call("getFreePrices", service="dr", country="187")
    client._request.assert_called_with("getNumber", timeout=45, service="dr", country="187", maxPrice=0.4, fixedPrice="false")


@pytest.mark.parametrize("cap,ceiling", [(0, 0.8), (0.5, 0.5)])
def test_tiger_falls_back_to_recommended_ceiling_without_exceeding_user_cap(cap, ceiling):
    client = TigerSMSClient({"tigersms_api_key": "secret", "tigersms_max_price": cap})
    client._request = MagicMock(side_effect=[
        '{}', '{"187":{"dr":{"cost":"0.8","count":12}}}', "ACCESS_NUMBER:A1:12025550123",
    ])
    client.get_number()
    client._request.assert_called_with("getNumber", timeout=45, service="dr", country="187", maxPrice=ceiling, fixedPrice="false")


def test_tiger_unlimited_omits_pricing_parameters_and_quotes():
    client = TigerSMSClient({"tigersms_api_key": "secret", "tigersms_max_price": -1})
    client._request = MagicMock(return_value="ACCESS_NUMBER:A1:12025550123")
    client.get_number()
    client._request.assert_called_once_with("getNumber", timeout=45, service="dr", country="187")


@pytest.mark.parametrize("raw", [
    '{"187":{"dr":{"prices":{"0.8":1}}}}',
    '{"187":{"dr":{"prices":{"0.1":0}}}}',
    'BAD_SERVICE', '{"title":"BAD_SERVICE"}',
    '[]', '{"187":[]}', '{"187":{"dr":null}}', '{"187":{"dr":{"prices":[]}}}',
])
def test_tiger_rejects_empty_or_over_cap_stock_and_quote_errors(raw):
    client = TigerSMSClient({"tigersms_api_key": "secret", "tigersms_max_price": 0.5})
    client._request = MagicMock(return_value=raw)
    with pytest.raises(RuntimeError):
        client.get_number()
    assert all(call.args[0] != "getNumber" for call in client._request.call_args_list)


def test_tiger_real_request_uses_custom_endpoint_credentials_and_proxy():
    client = TigerSMSClient({"tigersms_api_key": "secret", "tigersms_base_url": "https://custom.example/"}, proxies={"https": "http://proxy"})
    response = MagicMock(status_code=200, text="ACCESS_BALANCE:12.34")
    with patch("sunny_core.smsbower.requests.get", return_value=response) as request:
        assert client.balance() == "12.34"
    assert request.call_args.args[0] == "https://custom.example/stubs/handler_api.php"
    assert request.call_args.kwargs["params"] == {"api_key": "secret", "action": "getBalance"}
    assert request.call_args.kwargs["proxies"] == {"https": "http://proxy"}


@pytest.mark.parametrize("raw", ["ACCESS_CANCEL", "BAD_ACTION", "NO_ACTIVATION"])
def test_tiger_terminal_status_stops_polling(raw):
    client = TigerSMSClient({"tigersms_api_key": "secret"})
    response = MagicMock(status_code=200, text=raw)
    with patch("sunny_core.smsbower.requests.get", return_value=response) as request:
        with pytest.raises(RuntimeError):
            client.wait_code("A1")
    assert request.call_count == 1


def test_tiger_wait_retry_does_not_return_old_code():
    client = TigerSMSClient({"tigersms_api_key": "secret"})
    client._request = MagicMock(side_effect=["STATUS_WAIT_RETRY:8522", "STATUS_OK:123456"])
    with patch("sunny_core.smsbower.time.sleep"):
        assert client.wait_code("A1") == "123456"


def test_tiger_cancel_retries_early_denial_and_verifies_cancellation():
    client = TigerSMSClient({"tigersms_api_key": "secret"})
    client._request = MagicMock(side_effect=["EARLY_CANCEL_DENIED", "ACCESS_CANCEL"])
    with patch("sunny_core.tigersms.time.sleep") as sleep:
        client.cancel("A1")
    sleep.assert_called_once_with(120)
    client._request.assert_called_with("setStatus", id="A1", status=8)
    client._request = MagicMock(return_value="STATUS_OK:123456")
    with pytest.raises(RuntimeError):
        client.cancel("A1")


def test_worker_tiger_lifecycle_uses_resolved_service_and_country():
    db = MagicMock()
    db.get_config.return_value = {"tigersms_api_key": "secret", "tigersms_default_service": "ChatGPT", "tigersms_default_country": "United States"}
    db.resolve_sms_provider_option.side_effect = [{"value": "187"}, {"value": "dr"}]
    db.sms_provider_option_extra.return_value = {}
    client = MagicMock()
    client.get_number.return_value = SMSBowerActivation("A1", "+12025550123")
    client.wait_code.return_value = "123456"
    with patch.object(worker, "TigerSMSClient", return_value=client) as factory:
        provider = worker._tigersms_provider(db, "test@example.com")
        number = provider("next", "test@example.com")
        assert number["provider"] == "tigersms"
        assert provider("code", "test@example.com", number) == "123456"
        provider("success", "test@example.com", number)
        provider("bad", "test@example.com", number)
    assert factory.call_args.args[0]["tigersms_default_country"] == "187"
    assert factory.call_args.args[0]["tigersms_default_service"] == "dr"
    client.finish.assert_called_once_with("A1")
    client.cancel.assert_called_once_with("A1")


@pytest.mark.parametrize("mode,country", [("protocol", ""), ("background", "187")])
def test_combined_provider_includes_tiger(mode, country):
    db = MagicMock()
    db.usable_phone_count.return_value = 0
    with patch.object(worker, "_provider_is_available", side_effect=lambda db, name: name == "tigersms"), patch.object(worker, "_tigersms_provider") as factory:
        provider = worker._combined_phone_provider(db, "test@example.com", execution_mode=mode)
        provider("next", "test@example.com")
    factory.assert_called_once_with(db, "test@example.com", "", country)


@pytest.mark.parametrize("enabled,key,available", [(True,"key",True), (False,"key",False), (True," ",False)])
def test_tiger_availability_requires_enabled_and_key(enabled, key, available):
    db = MagicMock()
    db.get_config.return_value = {"tigersms_enabled": enabled, "tigersms_api_key": key}
    assert SunnyDB.tigersms_available(db) is available
