"""分支固定工作区：路径布局、占用统计、预算清理与 latest 报告链接。

分支 = 一个稳定 worktree 路径。工作区固定在该 worktree 下：
  .opencode/uitest/DerivedData         Xcode 构建产物（原地增量复用）
  .opencode/uitest/cache/backend/      单份后端二进制（xhan-helper + xhan-helper.key）
  .opencode/uitest/tmp/                测试 worker 临时根（跑前/跑后清空）
  .opencode/html/uitest-p0b/           测试报告（只留最新一份，latest 指向它）

每分支默认预算 4G；覆盖顺序：环境变量 XHAN_UITEST_BRANCH_BUDGET_GB >
uitest.local.json > uitest.json > 默认 4.0。超限时按
tmp → 旧报告（保留最新 1 份）→ 后端缓存 → DerivedData 清理，仍超则拒绝开跑。
"""

from __future__ import annotations

import argparse
import json
import math
import os
import shutil
import subprocess
import sys
from pathlib import Path

DEFAULT_BRANCH_BUDGET_GB = 4.0
BUDGET_ENV = "XHAN_UITEST_BRANCH_BUDGET_GB"


def _root(root: Path) -> Path:
    return Path(root).resolve()


def uitest_root(root: Path) -> Path:
    return _root(root) / ".opencode/uitest"


def derived_data(root: Path) -> Path:
    return uitest_root(root) / "DerivedData"


def backend_cache_dir(root: Path) -> Path:
    return uitest_root(root) / "cache/backend"


def backend_binary(root: Path) -> Path:
    return backend_cache_dir(root) / "xhan-helper"


def backend_key_file(root: Path) -> Path:
    return backend_cache_dir(root) / "xhan-helper.key"


def tmp_dir(root: Path) -> Path:
    return uitest_root(root) / "tmp"


def instances_dir(root: Path) -> Path:
    return uitest_root(root) / "instances"


def reports_root(root: Path) -> Path:
    return _root(root) / ".opencode/html/uitest-p0b"


def workspace_items(root: Path) -> list[tuple[str, str, Path]]:
    root = _root(root)
    return [
        ("derived_data", "DerivedData", derived_data(root)),
        ("backend", "后端缓存", backend_cache_dir(root)),
        ("reports", "测试报告", reports_root(root)),
        ("tmp", "临时目录", tmp_dir(root)),
    ]


def path_kb(path: Path) -> int:
    """`du -sk` 逻辑大小（KB）；不存在返回 0。"""
    if not path.exists():
        return 0
    try:
        out = subprocess.check_output(["du", "-sk", str(path)], text=True)
        return int(out.split()[0])
    except (OSError, ValueError, subprocess.CalledProcessError) as exc:
        raise RuntimeError(f"统计 {path} 大小失败：{exc}") from exc


def _positive_float(value, label: str) -> float:
    if isinstance(value, bool):
        raise ValueError(f"{label} 必须是正数：{value!r}")
    try:
        number = float(value)
    except (TypeError, ValueError):
        raise ValueError(f"{label} 必须是正数：{value!r}") from None
    if not math.isfinite(number) or number <= 0:
        raise ValueError(f"{label} 必须 > 0：{value!r}")
    return number


def _read_budget_from(path: Path) -> float | None:
    if not path.is_file():
        return None
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        raise ValueError(f"读取 {path} 失败：{exc}") from exc
    if not isinstance(data, dict):
        raise ValueError(f"{path} 必须是 JSON 对象")
    if "branch_budget_gb" not in data:
        return None
    return _positive_float(data["branch_budget_gb"], f"{path}: branch_budget_gb")


def resolve_budget_gb(root: Path, override: float | None = None) -> float:
    if override is not None:
        return _positive_float(override, "branch_budget_gb")
    if BUDGET_ENV in os.environ:
        return _positive_float(os.environ[BUDGET_ENV], BUDGET_ENV)
    script_dir = _root(root) / "client/xHelper/scripts/uitest"
    budget = DEFAULT_BRANCH_BUDGET_GB
    for name in ("uitest.json", "uitest.local.json"):
        value = _read_budget_from(script_dir / name)
        if value is not None:
            budget = value
    return budget


def usage_report(root: Path, budget_gb: float | None = None) -> dict:
    root = _root(root)
    budget = resolve_budget_gb(root, budget_gb)
    items: list[dict] = []
    total_kb = 0
    for key, label, path in workspace_items(root):
        kb = path_kb(path)
        total_kb += kb
        items.append({
            "key": key,
            "label": label,
            "path": str(path),
            "used_bytes": kb * 1024,
            "used_gb": round(kb / 1024 / 1024, 3),
        })
    used_bytes = total_kb * 1024
    budget_bytes = budget * 1024 ** 3
    return {
        "worktree": str(root),
        "budget_gb": budget,
        "used_bytes": used_bytes,
        "used_gb": round(used_bytes / 1024 ** 3, 3),
        "ok": used_bytes <= budget_bytes,
        "over_gb": round(max(0.0, (used_bytes - budget_bytes) / 1024 ** 3), 3),
        "items": items,
    }


def _gb(kb: int) -> str:
    return f"{kb / 1024 / 1024:.2f}G"


def _remove_path(path: Path) -> None:
    if path.is_symlink() or not path.is_dir():
        path.unlink(missing_ok=True)
    else:
        shutil.rmtree(path)


def _reports_dirs(root: Path) -> list[Path]:
    reports = reports_root(root)
    if not reports.is_dir():
        return []
    return sorted(
        (p for p in reports.iterdir() if p.is_dir() and not p.is_symlink()),
        key=lambda p: p.stat().st_mtime,
        reverse=True,
    )


def enforce_budget(root: Path, *, dry_run: bool = False, budget_gb: float | None = None,
                   log=print) -> dict:
    """超预算时按固定顺序清可再生项；返回执行前后的报告与动作。"""
    root = _root(root)
    before = usage_report(root, budget_gb)
    actions: list[dict] = []
    if before["ok"]:
        return {"ok": True, "before": before, "after": before,
                "freed_bytes": 0, "actions": actions}

    budget_bytes = before["budget_gb"] * 1024 ** 3
    freed_bytes = 0

    def over_budget() -> bool:
        if dry_run:
            return before["used_bytes"] - freed_bytes > budget_bytes
        return usage_report(root, before["budget_gb"])["used_bytes"] > budget_bytes

    def remove(label: str, path: Path) -> None:
        nonlocal freed_bytes
        if not (path.exists() or path.is_symlink()):
            return
        kb = path_kb(path)
        log(f"[预算] 清理{label}：{path}（{_gb(kb)}）")
        actions.append({"label": label, "path": str(path), "freed_bytes": kb * 1024})
        freed_bytes += kb * 1024
        if not dry_run:
            _remove_path(path)

    # 固定顺序：临时目录 → 旧报告（保留最新 1 份）→ 后端缓存 → DerivedData。
    if over_budget():
        remove("临时目录", tmp_dir(root))
    if over_budget():
        for old in _reports_dirs(root)[1:]:
            if not over_budget():
                break
            remove("旧报告", old)
    if over_budget():
        remove("后端缓存", backend_cache_dir(root))
    if over_budget():
        remove("DerivedData", derived_data(root))
    after = before if dry_run else usage_report(root, before["budget_gb"])
    projected_ok = before["used_bytes"] - freed_bytes <= budget_bytes
    result = {
        "ok": (projected_ok if dry_run else after["ok"]),
        "before": before,
        "after": after,
        "freed_bytes": freed_bytes if dry_run else max(0, before["used_bytes"] - after["used_bytes"]),
        "actions": actions,
    }
    if not dry_run and actions:
        log(f"[预算] 分支占用 {before['used_gb']:.2f}G → {after['used_gb']:.2f}G / "
            f"预算 {before['budget_gb']:.1f}G")
    return result


def reset_tmp_dir(root: Path) -> Path:
    """清空并建好分支临时目录（worker TMPDIR 指向这里）。"""
    path = tmp_dir(root)
    if path.exists():
        _remove_path(path)
    path.mkdir(parents=True, exist_ok=True)
    return path


def update_latest_link(out_root: Path, target: Path) -> bool:
    """把 <out_root>/latest 原子指向最新报告目录名（相对软链）。"""
    out_root = Path(out_root)
    link = out_root / "latest"
    if link.exists() and not link.is_symlink():
        print(f"warning: {link} 是真实目录，跳过更新 latest 链接", file=sys.stderr)
        return False
    tmp = out_root / f".latest.tmp.{os.getpid()}"
    try:
        tmp.unlink(missing_ok=True)
        tmp.symlink_to(target.name, target_is_directory=True)
        os.replace(tmp, link)
        return True
    except OSError as exc:
        print(f"warning: 更新 latest 链接失败：{exc}", file=sys.stderr)
        try:
            tmp.unlink(missing_ok=True)
        except OSError:
            pass
        return False


def cmd_report(args) -> int:
    try:
        data = usage_report(args.root, args.budget)
    except (OSError, ValueError, RuntimeError) as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 2
    if args.json:
        print(json.dumps(data, ensure_ascii=False, indent=2))
        return 0
    status = "ok" if data["ok"] else f"OVER +{data['over_gb']:.2f}G"
    print(f"{data['worktree']}  {data['used_gb']:.2f}G / {data['budget_gb']:.1f}G  {status}")
    for item in data["items"]:
        print(f"  {item['label']}: {item['used_gb']:.2f}G  ({item['path']})")
    return 0


def cmd_enforce(args) -> int:
    try:
        result = enforce_budget(args.root, dry_run=args.dry_run, budget_gb=args.budget)
    except (OSError, ValueError, RuntimeError) as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 2
    if args.dry_run:
        after = result["before"]
        print(f"[dry-run] 分支占用 {after['used_gb']:.2f}G / 预算 {after['budget_gb']:.1f}G；"
              f"将清理 {len(result['actions'])} 项")
        return 0
    if not result["ok"]:
        print(
            f"error: 分支工作区仍超出预算（{result['after']['used_gb']:.2f}G / "
            f"{result['after']['budget_gb']:.1f}G）；先手工清理后再试"
            "（可调 XHAN_UITEST_BRANCH_BUDGET_GB 或删大报告）",
            file=sys.stderr,
        )
        return 3
    return 0


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="mode", required=True)
    for name in ("report", "enforce"):
        cmd = sub.add_parser(name)
        cmd.add_argument("--root", type=Path, required=True)
        cmd.add_argument("--budget", type=float, default=None)
        if name == "report":
            cmd.add_argument("--json", action="store_true")
        else:
            cmd.add_argument("--dry-run", action="store_true")
    latest = sub.add_parser("latest")
    latest.add_argument("--out-root", type=Path, required=True)
    latest.add_argument("--target", type=Path, required=True)
    args = parser.parse_args(argv)
    if args.mode == "report":
        return cmd_report(args)
    if args.mode == "latest":
        return 0 if update_latest_link(args.out_root, args.target) else 1
    return cmd_enforce(args)


if __name__ == "__main__":
    sys.exit(main())
