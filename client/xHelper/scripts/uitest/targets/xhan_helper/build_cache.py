"""UI 测试构建缓存：后端二进制按源码内容算 key。

- `backend-key`：HEAD + server/front-end 的 tracked diff + untracked 文件内容 + go 版本；
  run_uitest.sh 用它对比 `.opencode/uitest/cache/backend/xhan-helper.key`，只决定是否重编；
  二进制本身固定单份覆盖（不再按 key 堆多份目录）。
- `prune`：保留给旧多份目录清理/单测；`clean.py` 会清掉遗留的 `<key>/` 目录。
"""

from __future__ import annotations

import argparse
import hashlib
import os
import shutil
import subprocess
import sys
from pathlib import Path


def binary_path(directory: Path) -> Path:
    return Path(directory) / "xhan-helper"


def key_path(directory: Path) -> Path:
    return Path(directory) / "xhan-helper.key"


def is_current(directory: Path, key: str) -> bool:
    """固定单份二进制是否已对应当前源码 key。"""
    binary = binary_path(directory)
    if not binary.is_file() or not os.access(binary, os.X_OK):
        return False
    try:
        saved = key_path(directory).read_text(encoding="utf-8").strip()
    except OSError:
        return False
    return saved == key


def mark_built(directory: Path, key: str) -> None:
    path = Path(directory)
    path.mkdir(parents=True, exist_ok=True)
    key_path(path).write_text(f"{key}\n", encoding="utf-8")


def _git(root: Path, *args: str) -> bytes:
    return subprocess.check_output(["git", "-C", str(root), *args])


def backend_key(root: Path) -> str:
    digest = hashlib.sha256()
    digest.update(_git(root, "rev-parse", "HEAD"))
    digest.update(_git(root, "diff", "--binary", "HEAD", "--", "server", "front-end"))
    untracked = _git(
        root, "ls-files", "--others", "--exclude-standard", "--", "server", "front-end"
    ).splitlines()
    for rel in sorted(untracked):
        path = root / rel.decode()
        digest.update(rel)
        if path.is_file():
            digest.update(path.read_bytes())
    try:
        digest.update(subprocess.check_output(["go", "version"]))
    except (OSError, subprocess.CalledProcessError):
        digest.update(b"go-version-unavailable")
    return digest.hexdigest()[:16]


def prune(directory: Path, keep: int) -> None:
    if not directory.is_dir():
        return
    entries = sorted(
        (p for p in directory.iterdir() if p.is_dir()),
        key=lambda p: p.stat().st_mtime,
        reverse=True,
    )
    for path in entries[keep:]:
        shutil.rmtree(path, ignore_errors=True)


def main() -> int:
    parser = argparse.ArgumentParser()
    sub = parser.add_subparsers(dest="mode", required=True)

    key = sub.add_parser("backend-key")
    key.add_argument("--root", type=Path, required=True)

    clean = sub.add_parser("prune")
    clean.add_argument("--dir", type=Path, required=True)
    clean.add_argument("--keep", type=int, default=5)

    current = sub.add_parser("current")
    current.add_argument("--dir", type=Path, required=True)
    current.add_argument("--key", required=True)

    mark = sub.add_parser("mark")
    mark.add_argument("--dir", type=Path, required=True)
    mark.add_argument("--key", required=True)

    args = parser.parse_args()
    if args.mode == "backend-key":
        try:
            print(backend_key(args.root.resolve()))
        except (OSError, subprocess.CalledProcessError) as exc:
            print(f"error: 无法计算后端缓存键：{exc}", file=sys.stderr)
            return 2
        return 0
    if args.mode == "prune":
        prune(args.dir, max(1, args.keep))
        return 0
    if args.mode == "current":
        return 0 if is_current(args.dir, args.key) else 1
    if args.mode == "mark":
        mark_built(args.dir, args.key)
        return 0
    return 2


if __name__ == "__main__":
    sys.exit(main())
