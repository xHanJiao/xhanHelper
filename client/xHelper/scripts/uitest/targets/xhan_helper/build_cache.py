"""UI 测试构建产物缓存：后端二进制按源码内容寻址。

只做两件事：
- `backend-key`：HEAD + server/front-end 的 tracked diff + untracked 文件内容 + go 版本；
- `prune`：只保留最近 N 个缓存目录。

run_uitest.sh 用它决定 `go build` 是否可跳过。
"""

from __future__ import annotations

import argparse
import hashlib
import shutil
import subprocess
import sys
from pathlib import Path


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
    return 2


if __name__ == "__main__":
    sys.exit(main())
