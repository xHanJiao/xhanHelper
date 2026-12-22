"""原生面板薄片：书架入口能打开，加载出内容或正确的空态。

账单/文档/灵阅/图片的行渲染由各自域用例覆盖；全空态不再单独占 UI 槽，这里只保留书架。
"""

from __future__ import annotations

import pytest

from uitest.drivers.bridge_client import wait_for
from uitest.drivers.native import NativeDriver
from uitest.targets.xhan_helper import fixtures


@pytest.fixture(autouse=True)
def _wide(native):
    native.resize(1379, 870)


def _open_panel(native: NativeDriver, bridge, panel: str) -> None:
    native.click_button_retry(f"topbar.open-{panel}")
    wait_for(
        lambda: bridge.state()["sidebar"]["active_tab_id"] == f"panel:{panel}",
        timeout=15,
        message=f"右栏没有切到面板 {panel}",
    )


def test_surface_books(native, bridge, slug):
    """书架面板打开：有书断卡片，无书断空态（不依赖用例执行顺序）。"""
    _open_panel(native, bridge, "书架")
    bridge.call("refresh_active_panel")
    books = fixtures.list_books(slug)
    if books:
        native.wait_native(f"book.row.{books[0]}", timeout=15)
    else:
        native.wait_text("还没有书", timeout=15)
