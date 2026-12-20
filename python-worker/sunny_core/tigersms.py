from __future__ import annotations

import json
import math
import time
from typing import Any

from .smsbower import SMSBowerClient, _as_float


TIGERSMS_DEFAULT_BASE_URL = "https://api.tiger-sms.com/stubs/handler_api.php"


class TigerSMSClient(SMSBowerClient):
    """Tiger SMS activation API with stocked price tiers and actual-price settlement."""

    provider = "tigersms"
    provider_name = "Tiger SMS"
    default_base_url = TIGERSMS_DEFAULT_BASE_URL

    def _request(self, action: str, timeout: int = 30, **params: Any) -> str:
        raw = super()._request(action, timeout=timeout, **params)
        if action == "getStatus":
            if raw == "ACCESS_CANCEL":
                return "STATUS_CANCEL"
            if raw == "BAD_ACTION":
                raise RuntimeError(raw)
        return raw

    def _price_offer(self, action: str) -> dict[str, Any]:
        raw = self._request(action, service=self.service, country=self.country)
        try:
            data = json.loads(raw)
        except ValueError:
            raise RuntimeError(f"Tiger SMS 报价查询失败：{raw}") from None
        if not isinstance(data, dict):
            raise RuntimeError("Tiger SMS 报价格式无效")
        if data.get("title") or data.get("error") or data.get("status") == "error":
            raise RuntimeError(f"Tiger SMS 报价查询失败：{data}")
        countries = data.get(self.country, {})
        if not isinstance(countries, dict):
            raise RuntimeError("Tiger SMS 报价格式无效")
        offer = countries.get(self.service, {})
        if not isinstance(offer, dict):
            raise RuntimeError("Tiger SMS 报价格式无效")
        return offer

    def _price_parameters(self) -> dict[str, Any]:
        if self.max_price == -1:
            return {}
        offer = self._price_offer("getFreePrices")
        buckets = offer.get("prices", {})
        if not isinstance(buckets, dict):
            raise RuntimeError("Tiger SMS 价格档位格式无效")
        if buckets:
            prices = []
            for price_text, count in buckets.items():
                price = _as_float(price_text)
                if _as_float(count, 0) <= 0 or not math.isfinite(price) or price <= 0:
                    continue
                if self.max_price == 0 or price <= self.max_price:
                    prices.append(price)
            if not prices:
                raise RuntimeError("Tiger SMS 所选国家和服务暂无符合价格限制的号码")
            ceiling = min(prices)
        else:
            # Accounts without price buckets expose a recommended ceiling only.
            # Tiger settles below this ceiling when cheaper stock is allocated.
            offer = self._price_offer("getPrices")
            ceiling = _as_float(offer.get("cost"))
            if _as_float(offer.get("count"), 0) <= 0 or not math.isfinite(ceiling) or ceiling <= 0:
                raise RuntimeError("Tiger SMS 所选国家和服务暂无可用号码")
            if self.max_price > 0:
                ceiling = min(ceiling, self.max_price)
        return {"maxPrice": ceiling, "fixedPrice": "false"}

    def cancel(self, activation_id: str) -> None:
        if not activation_id:
            return
        try:
            result = self.set_status(activation_id, 8)
        except RuntimeError as error:
            if "EARLY_CANCEL_DENIED" not in str(error):
                raise
            time.sleep(120)
            result = self.set_status(activation_id, 8)
        if result != "ACCESS_CANCEL":
            raise RuntimeError(f"Tiger SMS 取消激活失败：{result}")
