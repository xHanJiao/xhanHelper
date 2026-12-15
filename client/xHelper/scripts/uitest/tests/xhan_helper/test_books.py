"""书架：有书网格（标题/作者/进度）+ 打开阅读器；书是测试实例本地夹具。"""

from __future__ import annotations

import pytest

from uitest.drivers.bridge_client import wait_for
from uitest.targets.xhan_helper import fixtures


@pytest.fixture(scope="module")
def books(slug):
    items = fixtures.seed_books(slug)
    yield items
    fixtures.cleanup_books(slug)


@pytest.fixture(autouse=True)
def _wide(native):
    native.resize(1379, 870)


def test_bookshelf_renders_books(native, open_panel, books):
    """两本书都渲染：书名/作者/进度文本（未读 + 百分比）。"""
    open_panel("书架")
    for book in books:
        native.wait_native(f"book.row.{book['id']}", timeout=20)
        native.wait_text(book["title"], timeout=15)
    native.wait_text("UI 测试", timeout=15)
    native.wait_text("未读", timeout=15)
    native.wait_text(f"{books[1]['percent']}%", timeout=15)


def test_book_opens_reader(native, bridge, open_panel, books):
    """点书卡 → 书 tab → 正文标记可见。"""
    open_panel("书架")
    book = books[0]
    native.wait_native(f"book.row.{book['id']}", timeout=20)
    native.click_native(f"book.row.{book['id']}")

    wait_for(
        lambda: (bridge.state().get("sidebar") or {}).get("active_tab_id") == f"book:{book['id']}",
        timeout=20,
        message="书阅读器没有成为 active tab",
    )
    native.wait_text(book["body_marker"], timeout=20)
