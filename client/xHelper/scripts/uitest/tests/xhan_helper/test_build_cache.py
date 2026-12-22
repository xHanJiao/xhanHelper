"""构建缓存：后端 key 随源码内容变化，prune 只留最新。"""

from __future__ import annotations

import pytest
import os
import subprocess
import time
from pathlib import Path

from uitest.targets.xhan_helper import build_cache


pytestmark = pytest.mark.no_app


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


def test_single_latest_binary_current_and_mark(tmp_path):
    """固定单份二进制用 key 文件判断是否最新：无文件/无执行位/key 变都算过期。"""
    cache = tmp_path / "cache"
    assert not build_cache.is_current(cache, "k1")
    (cache).mkdir()
    binary = build_cache.binary_path(cache)
    binary.write_text("bin", encoding="utf-8")
    assert not build_cache.is_current(cache, "k1")  # 有二进制没有 key
    binary.chmod(0o755)
    build_cache.mark_built(cache, "k1")
    assert build_cache.is_current(cache, "k1")
    assert build_cache.key_path(cache).read_text(encoding="utf-8").strip() == "k1"
    assert not build_cache.is_current(cache, "k2")  # 源码变了
    binary.chmod(0o644)
    assert not build_cache.is_current(cache, "k1")  # 丢了执行位
    build_cache.mark_built(cache, "k2")
    assert build_cache.is_current(cache, "k2") is False
