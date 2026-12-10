"""`Local.override.xcconfig` 的自愈式备份/还原。

`build_instance.sh` 会临时把测试实例的 bundle id 后缀写进 xcconfig。SIGKILL / 超时
杀进程不会触发 trap，残留文件会被下一次运行误当成「用户原文件」备份并还原，于是
测试 bundle id 永久泄漏（见 design.md §12）。这里把状态转换独立出来：

- 只有**非脚本管理**的文件才进备份；脚本自己的文件永远不当用户文件；
- 备份放在固定路径（`.opencode/uitest/override-backup.xcconfig`），被杀后下一次运行
  还能把用户原文件还回去；
- 启动时发现上一次的残留会打印警告，但不会阻止本次构建。
"""

from __future__ import annotations

import argparse
import re
import subprocess
import sys
from pathlib import Path

MARKER = "// UITEST-MANAGED: build_instance.sh"
SLUG_RE = re.compile(r"slug=([a-z0-9-]+)")


def is_managed(text: str) -> bool:
    """第一行带脚本标记即视为脚本写的（用户手写文件不该有这一行）。"""
    lines = text.splitlines()
    return bool(lines) and MARKER in lines[0]


def managed_slug(text: str) -> str | None:
    match = SLUG_RE.search(text.splitlines()[0] if text.splitlines() else "")
    return match.group(1) if match else None


def managed_text(slug: str) -> str:
    return (
        f"{MARKER} slug={slug}\n"
        "// 本文件由脚本临时生成，退出时会还原/删除；不要手改。\n"
        f"XHAN_BUNDLE_SUFFIX = .{slug}\n"
    )


def _read(path: Path) -> str | None:
    try:
        return path.read_text(encoding="utf-8")
    except FileNotFoundError:
        return None


def begin(override: Path, backup: Path, slug: str, live_slugs: set[str] | None = None) -> list[str]:
    """写入本次实例的 override；返回需要打印的警告。"""
    live_slugs = live_slugs or set()
    warnings: list[str] = []
    current = _read(override)

    if current is not None and is_managed(current):
        old_slug = managed_slug(current)
        if old_slug and old_slug not in live_slugs:
            warnings.append(
                f"清理上次构建中断残留的测试实例 xcconfig（slug={old_slug}）；"
                "否则用户自己的 Debug 构建会继续带测试 bundle id"
            )
        if backup.is_file():
            warnings.append(f"发现被覆盖的本机 override 备份，退出时会还原：{backup}")
    elif current is not None:
        if backup.is_file():
            warnings.append("已有 override 备份，但当前文件不是脚本管理：以当前文件为准，覆盖旧备份")
        backup.parent.mkdir(parents=True, exist_ok=True)
        backup.write_text(current, encoding="utf-8")
    elif backup.is_file():
        warnings.append(f"发现上次构建留下的 override 备份，退出时会还原：{backup}")

    override.parent.mkdir(parents=True, exist_ok=True)
    override.write_text(managed_text(slug), encoding="utf-8")
    return warnings


def end(override: Path, backup: Path) -> None:
    """还原用户原文件；没有备份就删掉脚本文件（幂等）。"""
    if backup.is_file():
        override.write_text(backup.read_text(encoding="utf-8"), encoding="utf-8")
        backup.unlink()
    else:
        try:
            override.unlink()
        except FileNotFoundError:
            pass


def live_slugs() -> set[str]:
    """本机正在跑的测试实例 slug（`--test-instance <slug>`）。"""
    try:
        out = subprocess.run(
            ["ps", "-axo", "command="], capture_output=True, text=True, timeout=10
        ).stdout
    except (OSError, subprocess.SubprocessError):
        return set()
    return set(re.findall(r"--test-instance[ =]([a-z0-9-]+)", out))


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("action", choices=["begin", "end"])
    parser.add_argument("--override", required=True)
    parser.add_argument("--backup", required=True)
    parser.add_argument("--slug")
    args = parser.parse_args(argv)
    override = Path(args.override)
    backup = Path(args.backup)

    if args.action == "begin":
        if not args.slug:
            parser.error("begin 需要 --slug")
        for warning in begin(override, backup, args.slug, live_slugs()):
            print(f"warning: {warning}", file=sys.stderr)
    else:
        end(override, backup)
    return 0


if __name__ == "__main__":
    sys.exit(main())
