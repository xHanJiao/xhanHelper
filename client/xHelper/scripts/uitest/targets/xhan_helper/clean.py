"""清理 UI 测试的可再生产物。

默认清：
- 旧 run 目录（保留最近 N 份；保留的也删 slots/backend-data）；
- 旧后端二进制缓存（保留最近 N 个 key）；
- 测试数据根 / 日志根（xhanHelper-dev-*，prod 的 xhanHelper 和 dev 的 xhanHelper-dev 不动）；
- ~/Library/Caches/xhanHelper-uitest。

`--all` 额外清 CEF 缓存和本 worktree 的 uitest DerivedData。
`--runs-only` 只清 run 目录 + 后端缓存（run_parallel 每次结束后调用）。
"""

from __future__ import annotations

import argparse
import shutil
import subprocess
import sys
from pathlib import Path

DEFAULT_KEEP_RUNS = 5
DEFAULT_KEEP_BACKEND = 3


def _active() -> bool:
    result = subprocess.run(
        ["pgrep", "-f", "run_uitest.sh|run_parallel.sh"],
        capture_output=True, text=True,
    )
    return result.returncode == 0


def _size(path: Path) -> str:
    try:
        out = subprocess.check_output(["du", "-sk", str(path)], text=True)
        kb = int(out.split()[0])
    except (OSError, ValueError, subprocess.CalledProcessError):
        return "?"
    if kb >= 1024 * 1024:
        return f"{kb / 1024 / 1024:.1f}G"
    if kb >= 1024:
        return f"{kb / 1024:.0f}M"
    return f"{kb}K"


def _remove(path: Path, dry_run: bool) -> None:
    if not path.exists():
        return
    print(f"{'[dry-run] ' if dry_run else ''}rm -rf {path}  ({_size(path)})")
    if not dry_run:
        if path.is_dir():
            shutil.rmtree(path, ignore_errors=True)
        else:
            path.unlink(missing_ok=True)


def _prune_dirs(directory: Path, keep: int, dry_run: bool) -> None:
    if not directory.is_dir():
        return
    entries = sorted(
        (p for p in directory.iterdir() if p.is_dir()),
        key=lambda p: p.stat().st_mtime,
        reverse=True,
    )
    for path in entries[max(1, keep):]:
        _remove(path, dry_run)


def _prune_runs(run_root: Path, keep: int, dry_run: bool) -> None:
    if not run_root.is_dir():
        return
    runs = sorted(
        (p for p in run_root.iterdir() if p.is_dir()),
        key=lambda p: p.stat().st_mtime,
        reverse=True,
    )
    for path in runs[max(1, keep):]:
        _remove(path, dry_run)
    for path in runs[:max(1, keep)]:
        for sub in ("slots", "backend-data"):
            _remove(path / sub, dry_run)


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--root", type=Path, default=Path(__file__).resolve().parents[6])
    parser.add_argument("--keep-runs", type=int, default=DEFAULT_KEEP_RUNS)
    parser.add_argument("--keep-backend", type=int, default=DEFAULT_KEEP_BACKEND)
    parser.add_argument("--runs-only", action="store_true")
    parser.add_argument("--all", action="store_true")
    parser.add_argument("--dry-run", action="store_true")
    parser.add_argument("--force", action="store_true")
    args = parser.parse_args()

    # run_parallel 结束后会调用 --runs-only；此时 wrapper 自己还在，不能因此拒绝。
    if _active() and not args.force and not args.runs_only:
        print("error: 有 UI 测试正在跑；先停掉，或加 --force", file=sys.stderr)
        return 2

    root = args.root.resolve()
    home = Path.home()
    _prune_runs(root / ".opencode/html/uitest-p0b", args.keep_runs, args.dry_run)
    _prune_dirs(root / ".opencode/uitest/cache/backend", args.keep_backend, args.dry_run)

    if args.runs_only:
        return 0

    for pattern, parent in (
        ("xhanHelper-dev-*", home / "Library/Application Support"),
        ("xhanHelper-dev-*", home / "Library/Logs"),
    ):
        for path in sorted(parent.glob(pattern)):
            _remove(path, args.dry_run)

    _remove(home / "Library/Caches/xhanHelper-uitest", args.dry_run)
    if args.all:
        _remove(home / "Library/Caches/xhanHelper-cef", args.dry_run)
        _remove(root / ".opencode/uitest/DerivedData", args.dry_run)
    return 0


if __name__ == "__main__":
    sys.exit(main())
