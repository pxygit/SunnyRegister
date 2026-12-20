from __future__ import annotations

import time
from typing import Any
from urllib.parse import urlsplit, urlunsplit

import requests

from .smsbower import SMSBowerClient, _as_float


HEROSMS_DEFAULT_BASE_URL = "https://hero-sms.com/stubs/handler_api.php"


class HeroSMSClient(SMSBowerClient):
    """HeroSMS activation protocol with the current REST offer catalog."""

    provider = "herosms"
    provider_name = "HeroSMS"
    default_base_url = HEROSMS_DEFAULT_BASE_URL

    def _available_prices(self) -> list[float]:
        parts = urlsplit(self.base_url)
        prefix = parts.path.removesuffix("/stubs/handler_api.php")
        endpoint = urlunsplit((parts.scheme, parts.netloc, prefix + "/api/v1/activations/offers/sms", "", ""))
        response = requests.get(
            endpoint,
            params={"services": self.service, "countries": self.country},
            headers={"Accept": "application/json", "Authorization": f"ApiKey {self.api_key}"},
            timeout=30,
            proxies=self.proxies,
        )
        if response.status_code >= 400:
            raise RuntimeError(f"HeroSMS 报价请求失败：HTTP {response.status_code}")
        payload: dict[str, Any] = response.json()
        offer = payload.get("data", {}).get(self.service, {}).get(self.country, {})
        price_map = offer.get("map", {})
        return [
            _as_float(price)
            for price, count in price_map.items()
            if int(count or 0) > 0 and _as_float(price) >= 0
        ]

    def cancel(self, activation_id: str) -> None:
        try:
            super().cancel(activation_id)
        except RuntimeError as error:
            if "EARLY_CANCEL_DENIED" not in str(error):
                raise
            # HeroSMS only accepts cancellation after the initial two minutes.
            time.sleep(120)
            super().cancel(activation_id)
