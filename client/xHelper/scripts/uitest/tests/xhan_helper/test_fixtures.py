"""数据工厂守卫：只允许写自起测试库 / 测试实例书架，别处一律拒绝。"""

from __future__ import annotations

from pathlib import Path

import pytest

from uitest.targets.xhan_helper import fixtures


pytestmark = pytest.mark.no_app


def test_db_guard_rejects_non_uitest_paths():
    """路径里没有 uitest / 文件名或父目录不对，都拒绝。"""
    fixtures._guard_db(Path("/tmp/uitest-run/backend-data/xhan_helper.db"))

    for path in (
        Path("/tmp/backend-data/xhan_helper.db"),
        Path("/tmp/uitest-run/xhan_helper.db"),
        Path("/tmp/uitest-run/backend-data/other.db"),
        Path("/tmp/uitest-run/other/xhan_helper.db"),
    ):
        with pytest.raises(fixtures.FixtureGuardError):
            fixtures._guard_db(path)


def test_books_dir_rejects_non_uitest_slug():
    """书架只写 xhanHelper-dev-uitest-*；prod/dev slug 直接拒绝。"""
    good = fixtures.books_dir("uitest-probe")
    assert "xhanHelper-dev-uitest-probe/Books" in str(good)

    for slug in ("prod", "local.dev", ""):
        with pytest.raises(fixtures.FixtureGuardError):
            fixtures.books_dir(slug)
