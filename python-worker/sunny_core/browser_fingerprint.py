"""Weighted Windows Chrome profiles shared by account authentication flows."""
from __future__ import annotations

import json
import random
import re
from dataclasses import dataclass
from typing import Any

CHROME_VERSIONS = (154, 152, 150, 146)
CHROME_WEIGHTS = (35, 35, 10, 20)


@dataclass
class DeviceFingerprint:
    user_agent: str
    locale: str
    languages: list[str]
    timezone: str
    viewport_width: int
    viewport_height: int
    screen_width: int
    screen_height: int
    outer_width: int
    outer_height: int
    device_scale_factor: float
    hardware_concurrency: int
    device_memory: int
    platform: str = "Win32"

    @property
    def chrome_major(self) -> int:
        match = re.search(r"Chrome/([0-9]+)[.]", self.user_agent)
        if not match or int(match[1]) not in CHROME_VERSIONS:
            raise ValueError("Unsupported Windows Chrome fingerprint")
        return int(match[1])

    @property
    def full_version(self) -> str:
        return f"{self.chrome_major}.0.0.0"

    @property
    def impersonate(self) -> str:
        return f"chrome{self.chrome_major}"

    @property
    def accept_language(self) -> str:
        return ",".join([self.languages[0], *[f"{x};q={max(0.1, 1 - i * 0.1):.1f}" for i, x in enumerate(self.languages[1:], start=1)]])

    def headers(self) -> dict[str, str]:
        major = self.chrome_major
        full = self.full_version
        return {
            "user-agent": self.user_agent,
            "accept-language": self.accept_language,
            "sec-ch-ua": f'"Google Chrome";v="{major}", "Chromium";v="{major}", "Not.A/Brand";v="24"',
            "sec-ch-ua-full-version-list": f'"Google Chrome";v="{full}", "Chromium";v="{full}", "Not.A/Brand";v="24.0.0.0"',
            "sec-ch-ua-full-version": f'"{full}"',
            "sec-ch-ua-mobile": "?0",
            "sec-ch-ua-platform": '"Windows"',
            "sec-ch-ua-platform-version": '"19.0.0"',
            "sec-ch-ua-arch": '"x86"',
            "sec-ch-ua-bitness": '"64"',
            "sec-ch-ua-model": '""',
        }

    def camoufox_config(self) -> dict[str, Any]:
        return {
            "navigator.userAgent": self.user_agent,
            "navigator.appVersion": self.user_agent.removeprefix("Mozilla/"),
            "navigator.platform": "Win32",
            "navigator.oscpu": "Windows NT 10.0; Win64; x64",
            "navigator.hardwareConcurrency": self.hardware_concurrency,
            "screen.width": self.screen_width,
            "screen.height": self.screen_height,
            "window.outerWidth": self.outer_width,
            "window.outerHeight": self.outer_height,
        }


def generate_register_fingerprint() -> DeviceFingerprint:
    major = random.choices(CHROME_VERSIONS, weights=CHROME_WEIGHTS, k=1)[0]
    viewport = random.choice([(1280, 720, 1280, 720, 1), (1365, 768, 1366, 768, 1), (1440, 900, 1440, 900, 1), (1536, 864, 1536, 864, 1.25), (1600, 900, 1600, 900, 1)])
    return DeviceFingerprint(
        user_agent=f"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/{major}.0.0.0 Safari/537.36",
        locale="ja-JP", languages=["ja-JP", "ja"], timezone="Asia/Tokyo",
        viewport_width=viewport[0], viewport_height=viewport[1], screen_width=viewport[2], screen_height=viewport[3],
        outer_width=viewport[0] + random.randint(8, 16), outer_height=viewport[1] + random.randint(72, 96),
        device_scale_factor=viewport[4], hardware_concurrency=random.choice([4, 6, 8, 8, 12, 16]),
        device_memory=random.choice([4, 8, 8, 16]),
    )


def account_fingerprint(account: Any) -> DeviceFingerprint:
    """Keep one draw for this account object across login retries and handoffs."""
    fingerprint = getattr(account, "_browser_fingerprint", None)
    if not isinstance(fingerprint, DeviceFingerprint):
        fingerprint = generate_register_fingerprint()
        account._browser_fingerprint = fingerprint
    return fingerprint


def apply_browser_fingerprint(context: Any, fingerprint: DeviceFingerprint) -> None:
    """Apply the declared profile before creating pages in either browser backend."""
    context.set_extra_http_headers(fingerprint.headers())
    profile = {
        "userAgent": fingerprint.user_agent,
        "appVersion": fingerprint.user_agent.removeprefix("Mozilla/"),
        "platform": "Win32", "vendor": "Google Inc.",
        "language": fingerprint.locale, "languages": fingerprint.languages,
        "hardwareConcurrency": fingerprint.hardware_concurrency, "deviceMemory": min(8, fingerprint.device_memory),
        "deviceScaleFactor": fingerprint.device_scale_factor,
        "major": str(fingerprint.chrome_major), "fullVersion": fingerprint.full_version,
    }
    context.add_init_script("""(() => {
        const fp = __SUNNY_PROFILE__;
        const define = (key, value) => {
            try { Object.defineProperty(Navigator.prototype, key, {get: () => value, configurable: true}); } catch (_) {}
        };
        for (const key of ['userAgent', 'appVersion', 'platform', 'vendor', 'language', 'languages', 'hardwareConcurrency', 'deviceMemory']) define(key, fp[key]);
        const brands = [{brand:'Google Chrome', version:fp.major}, {brand:'Chromium', version:fp.major}, {brand:'Not.A/Brand', version:'24'}];
        const uaData = {
            brands, mobile:false, platform:'Windows',
            getHighEntropyValues: async hints => {
                const data = {brands, mobile:false, platform:'Windows'};
                const high = {architecture:'x86', bitness:'64', model:'', platformVersion:'19.0.0', uaFullVersion:fp.fullVersion,
                    fullVersionList:brands.map(item => ({brand:item.brand, version:item.brand === 'Not.A/Brand' ? '24.0.0.0' : fp.fullVersion})), wow64:false};
                for (const hint of hints || []) if (hint in high) data[hint] = high[hint];
                return data;
            },
            toJSON: () => ({brands, mobile:false, platform:'Windows'})
        };
        define('userAgentData', uaData);
        try { Object.defineProperty(window, 'devicePixelRatio', {get: () => fp.deviceScaleFactor, configurable:true}); } catch (_) {}
    })();""".replace("__SUNNY_PROFILE__", json.dumps(profile)))
