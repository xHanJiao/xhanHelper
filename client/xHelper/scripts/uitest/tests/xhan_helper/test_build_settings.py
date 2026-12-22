"""build_settings 缓存：命中 / 产物消失自动失效 / 工程改动换键 / 构建并发上限。"""

from __future__ import annotations

import pytest
from pathlib import Path

from uitest.targets.xhan_helper import build_settings


pytestmark = pytest.mark.no_app


def _root(tmp_path: Path) -> Path:
    root = tmp_path / "wt"
    pbxproj = root / "client/xHelper/xHelper.xcodeproj/project.pbxproj"
    pbxproj.parent.mkdir(parents=True)
    pbxproj.write_text("v1")
    app = root / "DD/Build/Products/Debug/xhanHelper.app/Contents/MacOS"
    app.mkdir(parents=True)
    (app / "xhanHelper").write_text("")
    return root


def test_roundtrip_and_missing_app(tmp_path):
    """缓存可读回；清过 DerivedData（app 不在）时不能返回旧路径。"""
    root = _root(tmp_path)
    pbxproj = root / "client/xHelper/xHelper.xcodeproj/project.pbxproj"
    cache = tmp_path / "cache"
    key = build_settings.cache_key(root, pbxproj)
    assert build_settings.read(cache, key) is None

    app_dir = str(root / "DD/Build/Products/Debug")
    build_settings.write(cache, key, app_dir, "xhanHelper.app")
    assert build_settings.read(cache, key) == (app_dir, "xhanHelper.app")

    # 清过 DerivedData：路径失效，不能返回旧值
    (root / "DD/Build/Products/Debug/xhanHelper.app").rename(root / "gone.app")
    assert build_settings.read(cache, key) is None


def test_key_changes_with_project(tmp_path):
    """project.pbxproj 或工程路径变了就换键，防止拿到别的工程/产物名。"""
    root = _root(tmp_path)
    pbxproj = root / "client/xHelper/xHelper.xcodeproj/project.pbxproj"
    key = build_settings.cache_key(root, pbxproj)
    pbxproj.write_text("v2")
    assert build_settings.cache_key(root, pbxproj) != key
    assert build_settings.cache_key(Path("/other/wt"), pbxproj) != key


def test_xcode_jobs_caps_low_memory_and_honors_override():
    """≤12GB 并发减半；≥16GB 按核数；override 优先；非法 override 告警后忽略。"""
    assert build_settings.xcode_jobs(mem_bytes=8 * 1024 ** 3, cores=8) == 4
    assert build_settings.xcode_jobs(mem_bytes=12 * 1024 ** 3, cores=8) == 4
    assert build_settings.xcode_jobs(mem_bytes=8 * 1024 ** 3, cores=2) == 1
    assert build_settings.xcode_jobs(mem_bytes=16 * 1024 ** 3, cores=8) == 8
    assert build_settings.xcode_jobs(mem_bytes=0, cores=8) == 8
    assert build_settings.xcode_jobs(mem_bytes=8 * 1024 ** 3, cores=8, override="6") == 6
    warnings: list[str] = []
    assert build_settings.xcode_jobs(mem_bytes=8 * 1024 ** 3, cores=8, override="abc",
                                     log=warnings.append) == 4
    assert warnings and "XHAN_UITEST_XCODE_JOBS" in warnings[0]
    warnings.clear()
    assert build_settings.xcode_jobs(mem_bytes=8 * 1024 ** 3, cores=8, override="0",
                                     log=warnings.append) == 4
    assert warnings
