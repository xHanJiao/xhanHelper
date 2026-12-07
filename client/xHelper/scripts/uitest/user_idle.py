"""判断用户是否正在操作电脑：读 IOHIDSystem 的 HIDIdleTime。

只认硬件输入（鼠标/键盘/触控板）；AX 点击、桥注入、CGEvent 合成都不会刷新它，
所以能区分「测试在动」和「人在动」。
"""

from __future__ import annotations

import re
import subprocess
import time

_IDLE_RE = re.compile(r'"HIDIdleTime"\s*=\s*(\d+)')  # 纳秒


def parse_idle_seconds(text: str) -> float | None:
    match = _IDLE_RE.search(text)
    return int(match.group(1)) / 1_000_000_000 if match else None


def hid_idle_seconds() -> float | None:
    """秒；读不到（无 ioreg / 无该键）返回 None。"""
    try:
        out = subprocess.run(
            ["ioreg", "-c", "IOHIDSystem"],
            capture_output=True,
            text=True,
            timeout=10,
        ).stdout
    except (OSError, subprocess.SubprocessError):
        return None
    return parse_idle_seconds(out)


def wait_until_idle(min_seconds: float, timeout: float, poll: float = 1.0) -> float | None:
    """等硬件空闲达到 min_seconds；超时或读不到都返回 None。"""
    deadline = time.time() + timeout
    while True:
        idle = hid_idle_seconds()
        if idle is None:
            return None
        if idle >= min_seconds:
            return idle
        if time.time() >= deadline:
            return None
        time.sleep(poll)


if __name__ == "__main__":
    assert parse_idle_seconds('    | | |   "HIDIdleTime" = 34747327541') == 34.747327541
    assert parse_idle_seconds("no idle here") is None
    print("user_idle self-test OK")
