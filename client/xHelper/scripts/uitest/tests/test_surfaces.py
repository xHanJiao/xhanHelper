"""原生面板薄片：每个首页入口都能打开、加载出内容或正确的空态。

不依赖测试执行顺序：有数据的面板用 API 查当前第一条再断言对应行；没有就断言空态。
账单面板固定有 seed.py 写的一条，用来证明「真实数据能渲染」。
"""

from __future__ import annotations

import pytest

from bridge_client import wait_for
from native import NativeDriver
from seed import BILL_ITEM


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


def test_surface_bills(native, bridge, api):
    _open_panel(native, bridge, "账单")
    native.wait_text(BILL_ITEM, timeout=15)


def test_surface_books(native, bridge, api):
    _open_panel(native, bridge, "书架")
    native.wait_text("还没有书", timeout=15)


def test_surface_artifacts(native, bridge, api):
    _open_panel(native, bridge, "灵阅")
    items = (api.get("/api/artifacts?limit=1") or {}).get("items") or []
    if items:
        native.wait_text(items[0]["title"], timeout=15)
    else:
        native.wait_text("暂无内容。可在对话中生成页面后回到此处查看。", timeout=15)


def test_surface_documents(native, bridge, api):
    _open_panel(native, bridge, "文档")
    docs = (api.get("/api/documents?limit=1") or {}).get("documents") or []
    if docs:
        native.wait_native(f"document.row.{docs[0]['id']}", timeout=15)
    else:
        native.wait_text("还没有文档", timeout=15)


def test_surface_events(native, bridge, api):
    _open_panel(native, bridge, "事件")
    items = (api.get("/api/event-threads?limit=1") or {}).get("items") or []
    if items:
        native.wait_text(items[0]["name"], timeout=15)
    else:
        native.wait_text("还没有事件", timeout=15)
