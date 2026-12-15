"""构建缓存：后端 key 随源码内容变化，prune 只留最新。"""

from __future__ import annotations

import os
import subprocess
import time
from pathlib import Path

from uitest.targets.xhan_helper import build_cache


def _repo(tmp_path: Path) -> Path:
    subprocess.run(["git", "init", "-q"], cwd=tmp_path, check=True)
    (tmp_path / "server").mkdir()
    (tmp_path / "server" / "main.go").write_text("package main\n", encoding="utf-8")
    subprocess.run(["git", "add", "server"], cwd=tmp_path, check=True)
    subprocess.run(
        ["git", "-c", "user.email=uitest@example.com", "-c", "user.name=uitest",
         "commit", "-qm", "init"],
        cwd=tmp_path, check=True,
    )
    return tmp_path


def test_backend_key_changes_with_source(tmp_path):
    """HEAD、tracked diff、untracked 文件都应改变缓存 key。"""
    root = _repo(tmp_path)
    first = build_cache.backend_key(root)

    (root / "server" / "main.go").write_text("package main\n// changed\n", encoding="utf-8")
    second = build_cache.backend_key(root)
    assert second != first

    (root / "server" / "new.go").write_text("package main\n", encoding="utf-8")
    third = build_cache.backend_key(root)
    assert third not in {first, second}


def test_prune_keeps_newest(tmp_path):
    """只保留 mtime 最新的 N 个目录。"""
    for index in range(4):
        path = tmp_path / f"k{index}"
        path.mkdir()
        # 拉开 mtime，避免同秒排序不稳定
        stamp = time.time() - (4 - index) * 10
        path.touch()
        os.utime(path, (stamp, stamp))

    build_cache.prune(tmp_path, 2)
    assert sorted(p.name for p in tmp_path.iterdir()) == ["k2", "k3"]
