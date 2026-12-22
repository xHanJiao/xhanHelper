"""并行门配置：App slot 数按机器可调（CLI > 环境变量 > uitest.local.json > uitest.json）。

8GB M1 实测 2 个 App slot；换更好的机器时不必改代码：
    XHAN_UITEST_APP_SLOTS=3 run_uitest.sh --parallel --ship
    python3 -m uitest.drivers.coordinator --ship --slots 2
"""

from __future__ import annotations

import json
import os
from dataclasses import dataclass
from pathlib import Path

UITEST_DIR = Path(__file__).resolve().parents[1]
DEFAULT_FILE = UITEST_DIR / "uitest.json"
LOCAL_FILE = UITEST_DIR / "uitest.local.json"
DEFAULT_SLOTS = 2
DEFAULT_RETRY = 1


@dataclass(frozen=True)
class Settings:
    app_slots: int
    fast_app_slots: int
    retry_failed: int


def _positive(value, label: str) -> int:
    try:
        number = int(value)
    except (TypeError, ValueError):
        raise ValueError(f"{label} 必须是正整数：{value!r}") from None
    if number < 1:
        raise ValueError(f"{label} 必须 >= 1：{number}")
    return number


def _non_negative(value, label: str) -> int:
    try:
        number = int(value)
    except (TypeError, ValueError):
        raise ValueError(f"{label} 必须是整数：{value!r}") from None
    if number < 0:
        raise ValueError(f"{label} 必须 >= 0：{number}")
    return number


def _read(path: Path) -> dict:
    if not path.is_file():
        return {}
    data = json.loads(path.read_text(encoding="utf-8"))
    if not isinstance(data, dict):
        raise ValueError(f"{path} 必须是 JSON 对象")
    return data


def env_overrides(environ=None) -> dict:
    """环境变量 → 配置键（CLI > env > local > base）。"""
    source = os.environ if environ is None else environ
    mapping = {
        "XHAN_UITEST_APP_SLOTS": "app_slots",
        "XHAN_UITEST_FAST_APP_SLOTS": "fast_app_slots",
        "XHAN_UITEST_RETRY_FAILED": "retry_failed",
    }
    return {mapping[key]: source[key] for key in mapping if key in source}


def resolve(base: dict, local: dict, env: dict, cli_slots: int | None = None,
            cli_retry: int | None = None, mode: str | None = None) -> Settings:
    """纯函数：四层覆盖顺序，便于单测。

    retry_failed：CLI > 环境变量 > uitest.local.json > 模式默认（targeted=0，其它=uitest.json/1）。
    targeted 不吃 uitest.json 的全局 retry_failed（那是正式档位挡 flaky 的默认值）。
    """
    merged = {**base, **local}
    if "app_slots" in env:
        merged["app_slots"] = env["app_slots"]
    if "fast_app_slots" in env:
        merged["fast_app_slots"] = env["fast_app_slots"]
    if "retry_failed" in env:
        merged["retry_failed"] = env["retry_failed"]
    if mode == "targeted" and "retry_failed" not in local and "retry_failed" not in env:
        merged["retry_failed"] = 0
    if cli_slots is not None:
        merged["app_slots"] = cli_slots
        merged["fast_app_slots"] = cli_slots
    if cli_retry is not None:
        merged["retry_failed"] = cli_retry
    app_slots = _positive(merged.get("app_slots", DEFAULT_SLOTS), "app_slots")
    return Settings(
        app_slots=app_slots,
        fast_app_slots=_positive(merged.get("fast_app_slots", app_slots), "fast_app_slots"),
        retry_failed=_non_negative(merged.get("retry_failed", DEFAULT_RETRY), "retry_failed"),
    )


def load(cli_slots: int | None = None, cli_retry: int | None = None,
         base_file: Path = DEFAULT_FILE, local_file: Path = LOCAL_FILE,
         mode: str | None = None) -> Settings:
    return resolve(_read(base_file), _read(local_file), env_overrides(),
                   cli_slots, cli_retry, mode=mode)
