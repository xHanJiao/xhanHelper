"""原生面板薄片：每个首页入口都能打开、加载出内容或正确的空态。

不依赖测试执行顺序：有数据的面板用 API 查当前第一条再断言对应行；没有就断言空态。
账单面板固定有 seed.py 写的一条，用来证明「真实数据能渲染」。
"""

from __future__ import annotations

import pytest

from uitest.drivers.bridge_client import wait_for
from uitest.drivers.native import NativeDriver
from uitest.targets.xhan_helper import fixtures
from uitest.targets.xhan_helper.seed import BILL_ITEM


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
    """账单面板打开，种子账单那一行能渲染。"""
    _open_panel(native, bridge, "账单")
    native.wait_text(BILL_ITEM, timeout=15)


def test_surface_books(native, bridge, api, slug):
    """书架面板打开：有书断卡片，无书断空态（不依赖用例执行顺序）。"""
    _open_panel(native, bridge, "书架")
    bridge.call("refresh_active_panel")
    books = fixtures.list_books(slug)
    if books:
        native.wait_native(f"book.row.{books[0]}", timeout=15)
    else:
        native.wait_text("还没有书", timeout=15)


def test_surface_artifacts(native, bridge, api):
    """灵阅面板打开：有产物断标题，无产物断空态。"""
    _open_panel(native, bridge, "灵阅")
    items = (api.get("/api/artifacts?limit=1") or {}).get("items") or []
    if items:
        # 卡片标题在 Button 里，AX 不一定拆成独立 statictext；按稳定 identifier 认。
        native.wait_native(f"artifact.row.{items[0]['id']}", timeout=15)
    else:
        native.wait_text("暂无内容。可在对话中生成页面后回到此处查看。", timeout=15)


def test_surface_documents(native, bridge, api):
    """文档面板打开：有文档断行，无文档断空态。"""
    _open_panel(native, bridge, "文档")
    docs = (api.get("/api/documents?limit=1") or {}).get("documents") or []
    if docs:
        native.wait_native(f"document.row.{docs[0]['id']}", timeout=15)
    else:
        native.wait_text("还没有文档", timeout=15)


def test_surface_images(native, bridge, api):
    """图片面板打开：有图断来源/描述，无图断空态。"""
    _open_panel(native, bridge, "图片")
    items = (api.get("/api/images?limit=1") or {}).get("items") or []
    if items:
        item = items[0]
        label = {
            "chat": "聊天", "doc": "文档", "local": "本地",
            "web": "网页", "generated": "生成",
        }.get(item.get("source"))
        if label is None:
            # 未知来源不能用「图片」兜底：它和面板标题同名，会在行没渲染时假绿。
            desc = (item.get("description") or "").strip()
            assert desc, f"未知来源且没有描述，无法稳定断言图片行：{item}"
            native.wait_text(desc, timeout=15)
        else:
            native.wait_text(label, timeout=15)
    else:
        native.wait_text("暂无图片。上传的图片，以及在对话中发送的图片，都会显示在这里。", timeout=15)
