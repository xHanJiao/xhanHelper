#!/usr/bin/env python3
"""缓存 `xcodebuild -showBuildSettings` 的产物路径与构建并发上限。

`-showBuildSettings` 会再启动一次 xcodebuild（约 4s），而 `TARGET_BUILD_DIR` /
`WRAPPER_NAME` 只跟工程路径与 `project.pbxproj` 有关。缓存文件两行：app 目录、app 名。
命中还要确认可执行文件在（清过 DerivedData / 改过产物名时自动失效）。

    build_settings.py get --root <worktree> --cache <dir>
    build_settings.py put --root <worktree> --cache <dir> --app-dir <dir> --app-name <name>
    build_settings.py jobs  # xcodebuild -jobs 上限（小内存机器减半；XHAN_UITEST_XCODE_JOBS 可覆盖）
"""

from __future__ import annotations

import argparse
import hashlib
import os
import sys
from pathlib import Path

LOW_MEM_LIMIT_BYTES = 12 * 1024 ** 3


def xcode_jobs(*, mem_bytes: int | None, cores: int, override: str | None = None,
               log=None) -> int:
    """小内存机器（≤12GB）并发减半，其余按核数；显式 override 优先（非法值告警后忽略）。"""
    if override is not None and str(override).strip():
        try:
            value = int(str(override).strip())
        except ValueError:
            value = 0
        if value >= 1:
            return value
        if log is not None:
            log(f"warning: 忽略无效 XHAN_UITEST_XCODE_JOBS={override!r}，按机器规格计算")
    count = max(1, int(cores or 1))
    if mem_bytes and mem_bytes > 0 and mem_bytes <= LOW_MEM_LIMIT_BYTES:
        return max(1, count // 2)
    return count


def cache_key(root: Path, pbxproj: Path) -> str:
    """工程路径 + project.pbxproj 内容；产物名/路径变了就换键。"""
    digest = hashlib.sha256(pbxproj.read_bytes()).hexdigest()
    return hashlib.sha256(f"{root}\n{digest}".encode()).hexdigest()[:16]


def read(cache_dir: Path, key: str) -> tuple[str, str] | None:
    path = cache_dir / key
    if not path.is_file():
        return None
    try:
        app_dir, app_name = path.read_text(encoding="utf-8").splitlines()[:2]
    except (OSError, ValueError):
        return None
    if not app_dir or not app_name:
        return None
    if not (Path(app_dir) / app_name / "Contents/MacOS/xhanHelper").is_file():
        return None
    return app_dir, app_name


def write(cache_dir: Path, key: str, app_dir: str, app_name: str) -> None:
    cache_dir.mkdir(parents=True, exist_ok=True)
    (cache_dir / key).write_text(f"{app_dir}\n{app_name}\n", encoding="utf-8")


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__,
                                     formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = parser.add_subparsers(dest="mode", required=True)
    sub.add_parser("jobs")
    for name in ("get", "put"):
        cmd = sub.add_parser(name)
        cmd.add_argument("--root", type=Path, required=True)
        cmd.add_argument("--cache", type=Path, required=True)
        if name == "put":
            cmd.add_argument("--app-dir", required=True)
            cmd.add_argument("--app-name", required=True)
    args = parser.parse_args()

    if args.mode == "jobs":
        try:
            mem_bytes = os.sysconf("SC_PAGE_SIZE") * os.sysconf("SC_PHYS_PAGES")
        except (AttributeError, OSError, ValueError):
            mem_bytes = None
        print(xcode_jobs(
            mem_bytes=mem_bytes, cores=os.cpu_count() or 1,
            override=os.environ.get("XHAN_UITEST_XCODE_JOBS"),
            log=lambda msg: print(msg, file=sys.stderr),
        ))
        return 0

    pbxproj = args.root / "client/xHelper/xHelper.xcodeproj/project.pbxproj"
    key = cache_key(args.root, pbxproj)
    if args.mode == "get":
        cached = read(args.cache, key)
        if cached is None:
            return 1
        print(cached[0])
        print(cached[1])
        return 0
    write(args.cache, key, args.app_dir, args.app_name)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
