"""判断用户是否正在操作电脑：读 IOHIDSystem 的 HIDIdleTime。

只认硬件输入（鼠标/键盘/触控板）；AX 点击、桥注入、CGEvent 合成都不会刷新它，
所以能区分「测试在动」和「人在动」。

CLI：`user_idle.py --now [--min 秒]`；`--wait [--timeout 秒]` 等到空闲达标再返回。
exit 0=离场/等到 / 1=在场/超时 / 2=读不到。
"""

from __future__ import annotations

import os
import re
import subprocess
import sys
import time

_IDLE_RE = re.compile(r'"HIDIdleTime"\s*=\s*(\d+)')  # 纳秒
DEFAULT_PRESENCE_IDLE = 600.0  # 秒；10 分钟没有硬件输入算离场


def classify(idle: float | None, min_seconds: float = DEFAULT_PRESENCE_IDLE) -> str:
    if idle is None:
        return "unknown"
    return "away" if idle >= min_seconds else "present"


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


def _default_threshold() -> float:
    raw = os.environ.get("XHAN_UITEST_PRESENCE_IDLE")
    if not raw:
        return DEFAULT_PRESENCE_IDLE
    try:
        return float(raw)
    except ValueError:
        print(f"warning: 忽略无效的 XHAN_UITEST_PRESENCE_IDLE={raw!r}", file=sys.stderr)
        return DEFAULT_PRESENCE_IDLE


def _cli(argv: list[str]) -> int:
    min_seconds = _default_threshold()
    timeout = 1800.0
    if "--min" in argv:
        try:
            min_seconds = float(argv[argv.index("--min") + 1])
        except (IndexError, ValueError):
            print("用法：user_idle.py --now [--min 秒] | --wait [--timeout 秒]", file=sys.stderr)
            return 2
    if "--timeout" in argv:
        try:
            timeout = float(argv[argv.index("--timeout") + 1])
        except (IndexError, ValueError):
            print("用法：user_idle.py --now [--min 秒] | --wait [--timeout 秒]", file=sys.stderr)
            return 2
    if "--wait" in argv:
        idle = wait_until_idle(min_seconds, timeout)
        if idle is None:
            print(f"idle wait timeout（{timeout:.0f}s，min={min_seconds:.0f}s）", file=sys.stderr)
            return 1
        print(f"idle={idle:.1f}s away (min={min_seconds:.0f}s)")
        return 0
    idle = hid_idle_seconds()
    if idle is None:
        print("idle=unknown (按在场处理)")
        return 2
    verdict = classify(idle, min_seconds)
    print(f"idle={idle:.1f}s {verdict} (min={min_seconds:.0f}s)")
    return 0 if verdict == "away" else 1


if __name__ == "__main__":
    if "--now" in sys.argv[1:] or "--wait" in sys.argv[1:]:
        sys.exit(_cli(sys.argv[1:]))
    assert parse_idle_seconds('    | | |   "HIDIdleTime" = 34747327541') == 34.747327541
    assert parse_idle_seconds("no idle here") is None
    assert classify(None) == "unknown"
    assert classify(599) == "present"
    assert classify(600) == "away"
    print("user_idle self-test OK")
