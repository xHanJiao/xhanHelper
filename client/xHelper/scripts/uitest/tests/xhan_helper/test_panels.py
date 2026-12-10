"""右栏面板的第二次点击：列表行 → 详情/阅读器，不是只渲染列表。

数据用 API 旅程种（文档/灵阅没有创建 API），都按唯一标记查，避免共用测试
用户时认错行；只在 `--regress`（真实后端）跑。
"""

from __future__ import annotations

import time
import uuid

import pytest

from uitest.drivers.bridge_client import wait_for
from uitest.drivers.native import NativeDriver

pytestmark = pytest.mark.regress

TURN_TIMEOUT = 180


def _wait_items(api, path: str, key: str, predicate, timeout: float = TURN_TIMEOUT):
    deadline = time.time() + timeout
    last = ""
    while time.time() < deadline:
        items = (api.get(path) or {}).get(key) or []
        last = f"{key} {len(items)} 条"
        for item in items:
            if predicate(item):
                return item
        time.sleep(1)
    raise AssertionError(f"等不到目标数据（{timeout}s，最后：{last}）")


@pytest.fixture(scope="module")
def panel_seed(api) -> dict:
    """种齐文档 / 灵阅两条数据（缺什么才调 LLM）。"""
    stamp = time.strftime("%H%M%S") + uuid.uuid4().hex[:4]
    title = f"UI 面板文档 {stamp}"
    body = f"PANEL_DOC_BODY_{stamp}"
    page = f"UI 面板页面 {stamp}"

    docs = (api.get("/api/documents?limit=50") or {}).get("documents") or []
    doc = next((item for item in docs if item.get("title") == title), None)
    if doc is None:
        cid = api.create_conversation()
        api.chat(
            f"用 document 工具创建一篇文档并保存：标题是「{title}」，"
            f"正文第一行写「{body}」，audience 用 finished。建好后只回复 DONE。",
            cid,
        )
        doc = _wait_items(api, "/api/documents?limit=50", "documents",
                          lambda item: item.get("title") == title)

    artifacts = (api.get("/api/artifacts?limit=50") or {}).get("items") or []
    art = next((item for item in artifacts if item.get("title") == page), None)
    if art is None:
        cid = api.create_conversation()
        api.chat(
            f"用 html 工具创建一个单页，标题「{page}」：内容是一页三步旅行计划，"
            "带 2 个标签。创建好后只回复 DONE。",
            cid,
        )
        art = _wait_items(api, "/api/artifacts?limit=50", "items",
                          lambda item: item.get("title") == page)

    return {"doc": doc, "body": body, "artifact": art}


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


def _active_tab(bridge) -> str:
    return str((bridge.state().get("sidebar") or {}).get("active_tab_id") or "")


def _find_button(native: NativeDriver, name: str) -> bool:
    payload = native.agent(
        "find", "--app", native.app_name, "--window-id", native.main_window_id(),
        "--role", "button", "--name", name, "--limit", "0",
    )
    return bool((payload.get("data") or {}).get("matches"))


def _wait_button(native: NativeDriver, name: str, timeout: float = 10) -> None:
    deadline = time.time() + timeout
    while time.time() < deadline:
        if _find_button(native, name):
            return
        time.sleep(0.3)
    raise AssertionError(f"按钮 {name!r} 过了 {timeout}s 还没出现")


def _wait_button_gone(native: NativeDriver, name: str, timeout: float = 10) -> None:
    deadline = time.time() + timeout
    while time.time() < deadline:
        if not _find_button(native, name):
            return
        time.sleep(0.3)
    raise AssertionError(f"按钮 {name!r} 过了 {timeout}s 还在")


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


def test_panel_bill_filter_opens_and_closes(native, bridge):
    """账单面板：表头筛选按钮打开筛选层，再点一次收起（第二次点击真的生效）。"""
    _open_panel(native, bridge, "账单")
    native.click_button_retry("bill.filter.date")
    _wait_button(native, "应用")

    native.click_button_retry("bill.filter.date")
    _wait_button_gone(native, "应用")
