#!/usr/bin/env python3
"""跨 worktree 的资源锁（stdlib fcntl，无第三方依赖）。

锁目录：~/Library/Caches/xhanHelper-uitest/locks（可用 XHAN_UITEST_LOCK_DIR 覆盖）。

    python3 locks.py run build -- xcodebuild ...
    python3 locks.py run focus -- python3 some_ui_test.py
    python3 locks.py sem 2 -- pytest -n 2        # 最多 2 个并发（计数信号量）
    python3 locks.py self-test

命名约定（见 design.md 第 4.3 节）：
    build             全局串行（xcodebuild）
    instance:<slug>   一个 App 同时只跑一套用例
    focus             菜单/对话框/文件面板/--foreground 串行
    mouse             拖拽/hover；Peekaboo 与 agent-desktop 混用时必须持有
"""

from __future__ import annotations

import argparse
import fcntl
import os
import subprocess
import sys
import time
from pathlib import Path

LOCK_DIR = Path(
    os.environ.get(
        "XHAN_UITEST_LOCK_DIR",
        str(Path.home() / "Library/Caches/xhanHelper-uitest/locks"),
    )
)

DEFAULT_TIMEOUT = 3600.0


def _open(name: str) -> int:
    LOCK_DIR.mkdir(parents=True, exist_ok=True)
    safe = name.replace("/", "-").replace(":", "_")
    return os.open(LOCK_DIR / f"{safe}.lock", os.O_CREAT | os.O_RDWR, 0o644)


def _try_lock(fd: int) -> bool:
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        return True
    except BlockingIOError:
        return False


def acquire(name: str, timeout: float = DEFAULT_TIMEOUT) -> int:
    fd = _open(name)
    deadline = time.monotonic() + timeout
    warned = False
    while True:
        if _try_lock(fd):
            return fd
        if time.monotonic() >= deadline:
            os.close(fd)
            raise SystemExit(f"[locks] 等锁超时：{name}（>{timeout:.0f}s）")
        if not warned:
            print(f"[locks] 等待 {name} ...", file=sys.stderr)
            warned = True
        time.sleep(0.5)


def acquire_slot(count: int, timeout: float = DEFAULT_TIMEOUT) -> int:
    if count < 1:
        raise SystemExit("[locks] sem 的槽位数必须 >= 1")
    deadline = time.monotonic() + timeout
    warned = False
    while True:
        for i in range(count):
            fd = _open(f"sem-{count}-{i}")
            if _try_lock(fd):
                return fd
            os.close(fd)
        if time.monotonic() >= deadline:
            raise SystemExit(f"[locks] 等并发槽位超时：{count} 个（>{timeout:.0f}s）")
        if not warned:
            print(f"[locks] 等待并发槽位（{count} 个都忙）...", file=sys.stderr)
            warned = True
        time.sleep(0.5)


def run_locked(cmd: list[str], name: str | None, slots: int | None, timeout: float) -> int:
    fd = acquire_slot(slots, timeout) if slots else acquire(name, timeout)
    try:
        return subprocess.run(cmd).returncode
    finally:
        os.close(fd)  # 关闭即释放


def self_test() -> int:
    name = f"selftest-{os.getpid()}"
    fd1 = acquire(name, timeout=0.1)
    fd2 = _open(name)
    if _try_lock(fd2):
        os.close(fd2)
        os.close(fd1)
        print("[locks] self-test FAIL: 同名锁被重复获取", file=sys.stderr)
        return 1
    os.close(fd2)
    os.close(fd1)

    slot1 = acquire_slot(1, timeout=0.1)
    slot2 = _open("sem-1-0")
    if _try_lock(slot2):
        os.close(slot2)
        os.close(slot1)
        print("[locks] self-test FAIL: 单槽信号量被重复获取", file=sys.stderr)
        return 1
    os.close(slot2)
    os.close(slot1)
    print("[locks] self-test PASS")
    return 0


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = parser.add_subparsers(dest="mode", required=True)

    p_run = sub.add_parser("run", help="持有命名锁执行命令")
    p_run.add_argument("name")
    p_run.add_argument("--timeout", type=float, default=DEFAULT_TIMEOUT)
    p_run.add_argument("cmd", nargs=argparse.REMAINDER)

    p_sem = sub.add_parser("sem", help="持有计数信号量执行命令")
    p_sem.add_argument("slots", type=int)
    p_sem.add_argument("--timeout", type=float, default=DEFAULT_TIMEOUT)
    p_sem.add_argument("cmd", nargs=argparse.REMAINDER)

    sub.add_parser("self-test")

    args = parser.parse_args()
    if args.mode == "self-test":
        return self_test()

    cmd = args.cmd
    if cmd and cmd[0] == "--":
        cmd = cmd[1:]
    if not cmd:
        parser.error("需要在 -- 之后提供命令")
    if args.mode == "run":
        return run_locked(cmd, name=args.name, slots=None, timeout=args.timeout)
    return run_locked(cmd, name=None, slots=args.slots, timeout=args.timeout)


if __name__ == "__main__":
    sys.exit(main())
