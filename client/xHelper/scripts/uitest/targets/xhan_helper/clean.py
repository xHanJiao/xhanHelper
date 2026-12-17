"""清理 UI 测试的可再生产物。

默认清：
- 旧 run 目录（只保留最新 1 份；保留的也删 slots/backend-data）；
- 旧的多份后端缓存目录（<key>/；现固定为单份 xhan-helper + xhan-helper.key，不删单份）；
- 测试数据根 / 日志根（xhanHelper-dev-*，prod 的 xhanHelper 和旧的 xhanHelper-dev 不动）；
- 测试实例前缀的 CEF 启动克隆（$TMPDIR/../X/xhanx.cn.xHelperMac.dev.*.code_sign_clone，
  跳过仍有活跃 --test-instance 进程的目录）；
- TMPDIR 测试残留（peekaboo-see、xh-cef-*-probe、测试前缀 chromium_chrome_url_fetcher_*）；
- 分支临时目录 .opencode/uitest/tmp。

默认不删共享缓存：~/Library/Caches/xhanHelper-uitest（SourcePackages/settings/locks）、
~/Library/Caches/xhanHelper-cef。`--all` 额外清 CEF 缓存和本 worktree 的 DerivedData。
`--runs-only` 只裁 run 目录 + 旧后端多份缓存（run_parallel 每次结束后调用），不碰
TMPDIR 残留 / 克隆 / 数据根 / tmp。
"""

from __future__ import annotations

import argparse
import os
import shutil
import subprocess
import sys
from pathlib import Path

from . import adapter, config, workspace

DEFAULT_KEEP_RUNS = 1


def _active() -> bool:
    result = subprocess.run(
        ["pgrep", "-f", "run_uitest.sh|run_parallel.sh"],
        capture_output=True, text=True,
    )
    return result.returncode == 0


def _run_uitest_pids() -> set[int] | None:
    """当前存活的 run_uitest.sh 进程（查询失败返回 None，由调用方保守跳过）。"""
    result = subprocess.run(
        ["pgrep", "-f", "run_uitest.sh"], capture_output=True, text=True,
    )
    if result.returncode == 1:
        return set()
    if result.returncode != 0:
        print(f"warning: 查询 run_uitest.sh 进程失败：{result.stderr.strip()}", file=sys.stderr)
        return None
    pids: set[int] = set()
    for token in result.stdout.split():
        try:
            pids.add(int(token))
        except ValueError:
            print(f"warning: 忽略无法解析的 pgrep 输出：{token!r}", file=sys.stderr)
    return pids


def _ancestor_pids() -> set[int] | None:
    """当前进程的全部祖先 PID（含外层 locks.py run_uitest.sh 包装进程）。

    `ps` 查询失败返回 None，由调用方保守跳过裁剪。
    """
    ancestors: set[int] = set()
    pid = os.getpid()
    for _ in range(64):
        result = subprocess.run(
            ["ps", "-o", "ppid=", "-p", str(pid)], capture_output=True, text=True,
        )
        if result.returncode != 0:
            print(
                f"warning: 查询祖先进程失败（pid={pid}）：{result.stderr.strip()}",
                file=sys.stderr,
            )
            return None
        raw = result.stdout.strip()
        if not raw.isdigit():
            print(f"warning: ps 输出无法解析：{raw!r}", file=sys.stderr)
            return None
        ppid = int(raw)
        if ppid <= 1 or ppid == pid or ppid in ancestors:
            break
        ancestors.add(ppid)
        pid = ppid
    return ancestors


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
    if not (path.exists() or path.is_symlink()):
        return
    print(f"{'[dry-run] ' if dry_run else ''}rm -rf {path}  ({_size(path)})")
    if dry_run:
        return
    try:
        if path.is_symlink() or not path.is_dir():
            path.unlink(missing_ok=True)
        else:
            shutil.rmtree(path)
    except OSError as exc:
        print(f"warning: 清理 {path} 失败：{exc}", file=sys.stderr)


def _prune_runs(run_root: Path, keep: int, dry_run: bool) -> None:
    if not run_root.is_dir():
        return
    runs = sorted(
        (p for p in run_root.iterdir() if p.is_dir() and not p.is_symlink()),
        key=lambda p: p.stat().st_mtime,
        reverse=True,
    )
    for path in runs[max(1, keep):]:
        _remove(path, dry_run)
    for path in runs[:max(1, keep)]:
        for sub in ("slots", "backend-data"):
            _remove(path / sub, dry_run)


def _prune_legacy_backend_dirs(directory: Path, dry_run: bool) -> None:
    """旧方案按 key 存多份目录；现固定单份文件，旧目录是纯可再生残留。"""
    if not directory.is_dir():
        return
    for path in sorted(p for p in directory.iterdir() if p.is_dir() and not p.is_symlink()):
        _remove(path, dry_run)


def _slug_active(slug: str) -> bool:
    return adapter.slug_has_live_process(slug)


def _clean_test_sign_clones(dry_run: bool) -> None:
    for slug, path in adapter.iter_test_sign_clone_dirs():
        if _slug_active(slug):
            print(f"skip active test instance {slug}: {path}")
            continue
        _remove(path, dry_run)


def _url_fetcher_slug(name: str) -> str:
    prefix = config.test_sign_clone_prefix()
    if not name.startswith(prefix):
        return ""
    rest = name[len(prefix):]
    if ".chromium_chrome_url_fetcher_" not in rest:
        return ""
    slug = rest.split(".", 1)[0]
    return slug if adapter.SLUG_RE.match(slug) else ""


def _clean_tmp_residues(dry_run: bool) -> None:
    for path in config.chromium_url_fetcher_roots():
        slug = _url_fetcher_slug(path.name)
        if slug and _slug_active(slug):
            print(f"skip active test instance {slug}: {path}")
            continue
        _remove(path, dry_run)
    for path in (config.peekaboo_snapshot_root(), *config.cef_probe_temp_roots()):
        _remove(path, dry_run)


def run_clean(root: Path, *, keep_runs: int = DEFAULT_KEEP_RUNS, runs_only: bool = False,
              all_flag: bool = False, dry_run: bool = False) -> None:
    root = Path(root).resolve()
    home = Path.home()
    _prune_runs(workspace.reports_root(root), keep_runs, dry_run)
    _prune_legacy_backend_dirs(workspace.backend_cache_dir(root), dry_run)

    if runs_only:
        return

    prefix = f"{config.APP_NAME}-dev-"
    for pattern, parent in (
        (f"{prefix}*", home / "Library/Application Support"),
        (f"{prefix}*", home / "Library/Logs"),
    ):
        for path in sorted(parent.glob(pattern)):
            slug = path.name[len(prefix):]
            if adapter.SLUG_RE.match(slug) and _slug_active(slug):
                print(f"skip active test instance {slug}: {path}")
                continue
            _remove(path, dry_run)

    _clean_test_sign_clones(dry_run)
    _clean_tmp_residues(dry_run)
    _remove(workspace.tmp_dir(root), dry_run)

    # 默认不再删共享 SourcePackages / settings / locks（用唯一一份共享缓存）。
    if all_flag:
        _remove(home / "Library/Caches/xhanHelper-cef", dry_run)
        _remove(workspace.derived_data(root), dry_run)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--root", type=Path, default=Path(__file__).resolve().parents[6])
    parser.add_argument("--keep-runs", type=int, default=DEFAULT_KEEP_RUNS)
    parser.add_argument("--runs-only", action="store_true")
    parser.add_argument("--all", action="store_true")
    parser.add_argument("--dry-run", action="store_true")
    parser.add_argument("--force", action="store_true")
    parser.add_argument("--skip-if-other-run", action="store_true",
                        help="还有其它 run_uitest.sh 在运行时跳过裁剪（直接跑收尾用）")
    args = parser.parse_args(argv)

    # run_parallel 结束后会调用 --runs-only；此时 wrapper 自己还在，不能因此拒绝。
    if _active() and not args.force and not args.runs_only:
        print("error: 有 UI 测试正在跑；先停掉，或加 --force", file=sys.stderr)
        return 2
    if args.skip_if_other_run:
        pids = _run_uitest_pids()
        ancestors = _ancestor_pids() if pids is not None else None
        if pids is None or ancestors is None:
            print("warning: 无法确认是否还有其它 run_uitest.sh，跳过旧报告裁剪", file=sys.stderr)
            return 0
        pids -= ancestors | {os.getpid()}
        if pids:
            print(
                f"warning: 还有其它 run_uitest.sh 在运行（pid={sorted(pids)}），"
                "跳过旧报告裁剪（下次再清）",
                file=sys.stderr,
            )
            return 0

    run_clean(
        args.root,
        keep_runs=args.keep_runs,
        runs_only=args.runs_only,
        all_flag=args.all,
        dry_run=args.dry_run,
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
