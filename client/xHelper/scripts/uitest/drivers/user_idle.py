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
import threading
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


class UserActivityWatch:
    """侵入用例执行期间的后台探针：硬件输入把 idle 压到阈值以下时记中断。

    只读 HIDIdleTime（见模块 docstring）：测试自己的 AX/桥/CGEvent 操作不会刷新它，
    所以不会把 `native.drag_xy` 误判成用户回来。
    """

    def __init__(self, threshold: float = 1.5, interval: float = 1.0,
                 idle_fn=hid_idle_seconds):
        self.threshold = threshold
        self.interval = interval
        self._idle_fn = idle_fn
        self._stop = threading.Event()
        self._thread: threading.Thread | None = None
        self.interrupted = False
        self.last_idle: float | None = None
        self._ignore_until = 0.0

    def ignore_for(self, seconds: float) -> None:
        """忽略接下来 N 秒的 idle 变化（测试自己的物理注入也会刷新 HIDIdleTime）。"""
        self._ignore_until = max(self._ignore_until, time.monotonic() + seconds)

    def start(self) -> None:
        self.interrupted = False
        self._stop.clear()
        self._thread = threading.Thread(target=self._run, daemon=True)
        self._thread.start()

    def _run(self) -> None:
        while not self._stop.wait(self.interval):
            idle = self._idle_fn()
            self.last_idle = idle
            if time.monotonic() < self._ignore_until:
                continue
            if idle is not None and idle < self.threshold:
                self.interrupted = True
                return

    def stop(self) -> None:
        self._stop.set()
        if self._thread is not None:
            self._thread.join(timeout=2)
            self._thread = None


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

    # watch 自测：idle 掉到阈值以下 = 用户动了；一直增长 = 没动。
    seq = iter([600, 0.2, 700])
    watch = UserActivityWatch(interval=0.01, idle_fn=lambda: next(seq, 700))
    watch.start()
    time.sleep(0.08)
    watch.stop()
    assert watch.interrupted
    seq = iter([600, 700, 800])
    watch = UserActivityWatch(interval=0.01, idle_fn=lambda: next(seq, 800))
    watch.start()
    time.sleep(0.08)
    watch.stop()
    assert not watch.interrupted
    print("user_idle self-test OK")
