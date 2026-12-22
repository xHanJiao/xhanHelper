"""右栏面板的第二次点击：列表行 → 详情/阅读器，不是只渲染列表。

文档/灵阅没有创建 API，直接写自起测试 SQLite（数据工厂）；只按唯一 id 断言，
不依赖真实 LLM。只在 `--regress`（自起后端）跑。
"""

from __future__ import annotations

import time

import pytest

from uitest.drivers.bridge_client import wait_for
from uitest.drivers.native import NativeDriver
from uitest.targets.xhan_helper import fixtures

pytestmark = pytest.mark.regress


@pytest.fixture(scope="module")
def panel_seed(auth) -> dict:
    """种一篇成品文档 + 一页灵阅；无本地测试库时 skip（复用外部后端）。"""
    try:
        conn = fixtures.connect()
    except fixtures.FixtureGuardError as exc:
        pytest.skip(str(exc))
    try:
        docs = fixtures.seed_documents(conn, auth["user_id"], finished=1, internal=0, trash=0)
        arts = fixtures.seed_artifacts(conn, auth["user_id"], count=1)
    finally:
        conn.close()
    return {"doc": docs[0], "body": docs[0]["body_marker"], "artifact": arts[0]}


@pytest.fixture(autouse=True)
def clean_tabs(bridge):
    yield
    try:
        bridge.call("close_all_tabs")
    except Exception as exc:  # noqa: BLE001 — 收尾失败不掩盖用例断言
        print(f"warning: 收尾关标签失败：{exc}")


def _open_panel(native: NativeDriver, bridge, panel: str) -> None:
    native.click_button_retry(f"topbar.open-{panel}")
    wait_for(
        lambda: (bridge.state().get("sidebar") or {}).get("active_tab_id") == f"panel:{panel}",
        timeout=15,
        message=f"右栏没有切到面板 {panel}",
    )
    # 面板有 30s 内存缓存：夹具刚写库时，打开面板可能命中旧列表。强制回源一次。
    time.sleep(0.4)
    bridge.call("refresh_active_panel")


def _active_tab(bridge) -> str:
    return str((bridge.state().get("sidebar") or {}).get("active_tab_id") or "")


def test_panel_document_row_opens_reader(native, bridge, panel_seed):
    """文档面板：点一行真的进阅读器（正文 AX 文本 + active tab）。"""
    doc = panel_seed["doc"]
    _open_panel(native, bridge, "文档")
    native.wait_native(f"document.row.{doc['id']}", timeout=30)

    native.click_native(f"document.row.{doc['id']}")
    native.wait_native(f"browser.tab.document:{doc['id']}", timeout=30)
    wait_for(lambda: _active_tab(bridge) == f"document:{doc['id']}",
             timeout=15, message="阅读器没有成为右栏 active tab")
    native.wait_text(panel_seed["body"], timeout=30)


def test_panel_artifact_row_opens_reader(native, bridge, panel_seed):
    """灵阅面板：点一条真的打开产物 tab（不是只渲染卡片）。"""
    art = panel_seed["artifact"]
    _open_panel(native, bridge, "灵阅")
    native.wait_native(f"artifact.row.{art['id']}", timeout=30)

    native.click_native(f"artifact.row.{art['id']}")
    native.wait_native(f"browser.tab.artifact:{art['id']}", timeout=30)
    wait_for(lambda: _active_tab(bridge) == f"artifact:{art['id']}",
             timeout=15, message="灵阅详情没有成为右栏 active tab")
