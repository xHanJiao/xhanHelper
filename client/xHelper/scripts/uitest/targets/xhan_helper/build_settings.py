#!/usr/bin/env python3
"""缓存 `xcodebuild -showBuildSettings` 的产物路径。

`-showBuildSettings` 会再启动一次 xcodebuild（约 4s），而 `TARGET_BUILD_DIR` /
`WRAPPER_NAME` 只跟工程路径与 `project.pbxproj` 有关。缓存文件两行：app 目录、app 名。
命中还要确认可执行文件在（清过 DerivedData / 改过产物名时自动失效）。

    build_settings.py get --root <worktree> --cache <dir>
    build_settings.py put --root <worktree> --cache <dir> --app-dir <dir> --app-name <name>
"""

from __future__ import annotations

import argparse
import hashlib
from pathlib import Path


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
    for name in ("get", "put"):
        cmd = sub.add_parser(name)
        cmd.add_argument("--root", type=Path, required=True)
        cmd.add_argument("--cache", type=Path, required=True)
        if name == "put":
            cmd.add_argument("--app-dir", required=True)
            cmd.add_argument("--app-name", required=True)
    args = parser.parse_args()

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
