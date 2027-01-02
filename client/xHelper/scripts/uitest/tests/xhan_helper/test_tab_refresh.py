"""右栏详情 tab 激活回源：切走期间被改，切回原地刷新（不关重开）。

文档 / 灵阅没有创建 API，直接写自起测试 SQLite（数据工厂）；只按唯一 id 断言，
不依赖真实 LLM。只在 `--regress`（自起后端）跑。
"""

from __future__ import annotations

import time

import pytest

from uitest.drivers.bridge_client import BridgeError, wait_for
from uitest.drivers.native import NativeDriver
from uitest.targets.xhan_helper import fixtures

pytestmark = pytest.mark.regress


@pytest.fixture(autouse=True)
def clean_tabs(bridge):
    yield
    try:
        bridge.call("close_all_tabs")
    except Exception as exc:  # noqa: BLE001 — 收尾失败不掩盖用例断言
        print(f"warning: 收尾关标签失败：{exc}")


def _active_tab(bridge) -> str:
    return str((bridge.state().get("sidebar") or {}).get("active_tab_id") or "")


def _tab_ids(bridge) -> list[str]:
    sidebar = bridge.state().get("sidebar") or {}
    return [str(tab.get("id")) for tab in sidebar.get("tabs", [])]


def _open_panel(native: NativeDriver, bridge, panel: str) -> None:
    native.click_button_retry(f"topbar.open-{panel}")
    wait_for(
        lambda: _active_tab(bridge) == f"panel:{panel}",
        timeout=15,
        message=f"右栏没有切到面板 {panel}",
    )
    # 面板有 30s 内存缓存：夹具刚写库时，打开面板可能命中旧列表。强制回源一次。
    time.sleep(0.4)
    bridge.call("refresh_active_panel")


def _evidence_marker(prefix: str) -> str:
    return f"UITEST_REFRESH_{prefix}_{time.time_ns()}"


def _update_document(conn, doc_id: str, content: str) -> None:
    conn.execute(
        "UPDATE documents SET content = ?, updated_at = ? WHERE id = ?",
        (content, fixtures._now_iso(), doc_id),
    )
    conn.commit()


def _artifact_html(title: str, marker: str) -> str:
    return (
        f"<!doctype html><html><head><meta charset='utf-8'><title>{title}</title></head>"
        f"<body><h1>{marker}</h1><p data-testid='uitest-artifact'>{title}</p></body></html>"
    )


def _update_artifact(conn, artifact_id: str, title: str, marker: str) -> None:
    html = _artifact_html(title, marker)
    conn.execute(
        "UPDATE artifacts SET title = ?, html = ?, source_html = ? WHERE id = ?",
        (title, html, html, artifact_id),
    )
    conn.commit()


def _artifact_identity(bridge, artifact_id: str):
    try:
        return bridge.call("artifact_identity", artifact_id=artifact_id).get("identity")
    except BridgeError:
        return None


def test_document_tab_refreshes_after_inactive_edit(native, bridge, auth):
    """文档 tab 切走期间改库，切回原地刷新出新正文；轮末刷新不退化。"""
    try:
        conn = fixtures.connect()
    except fixtures.FixtureGuardError as exc:
        pytest.skip(str(exc))
    try:
        doc = fixtures.seed_documents(conn, auth["user_id"], finished=1, internal=0, trash=0)[0]
        doc_id = doc["id"]
        old_marker = doc["body_marker"]

        _open_panel(native, bridge, "文档")
        native.wait_native(f"document.row.{doc_id}", timeout=30)
        native.click_native(f"document.row.{doc_id}")
        native.wait_native(f"browser.tab.document:{doc_id}", timeout=30)
        wait_for(lambda: _active_tab(bridge) == f"document:{doc_id}",
                 timeout=15, message="阅读器没有成为右栏 active tab")
        native.wait_text(old_marker, timeout=30)
        tabs_before = _tab_ids(bridge)

        # 切走（回文档面板），期间改库
        native.click_button_retry("topbar.open-文档")
        wait_for(lambda: _active_tab(bridge) == "panel:文档",
                 timeout=15, message="没有切回文档面板")
        new_marker = _evidence_marker("DOC_INACTIVE")
        _update_document(conn, doc_id, f"# {doc['title']}\n\n{new_marker}\n\n第 1 行：UI 测试正文。")

        # 切回原 tab（不关重开）：点同一篇文档行 -> 激活已有 tab -> 激活回源
        native.wait_native(f"document.row.{doc_id}", timeout=30)
        native.click_native(f"document.row.{doc_id}")
        wait_for(lambda: _active_tab(bridge) == f"document:{doc_id}",
                 timeout=15, message="切回后文档 tab 没有重新激活")
        native.wait_text(new_marker, timeout=30)
        assert set(_tab_ids(bridge)) == set(tabs_before), "激活回源应原地刷新，不新建 tab"

        # 激活态回归：前台时改库 + 轮末通知，现有 reloadOpenDocument 路径仍生效
        turn_marker = _evidence_marker("DOC_TURN")
        _update_document(conn, doc_id, f"# {doc['title']}\n\n{turn_marker}\n\n第 1 行：UI 测试正文。")
        bridge.call("refresh_home")
        native.wait_text(turn_marker, timeout=30)

        # 存活检查：再切走切回不崩、正文仍在
        native.click_button_retry("topbar.open-文档")
        wait_for(lambda: _active_tab(bridge) == "panel:文档",
                 timeout=15, message="没有切回文档面板")
        native.wait_native(f"document.row.{doc_id}", timeout=30)
        native.click_native(f"document.row.{doc_id}")
        wait_for(lambda: _active_tab(bridge) == f"document:{doc_id}",
                 timeout=15, message="存活检查切回失败")
        native.wait_text(turn_marker, timeout=30)
    finally:
        conn.close()


def test_document_tab_refreshes_after_remount(native, bridge, auth):
    """详情视图被最近 tab 淘汰后重挂（initial: true），激活回源仍刷新正文。"""
    try:
        conn = fixtures.connect()
    except fixtures.FixtureGuardError as exc:
        pytest.skip(str(exc))
    try:
        docs = fixtures.seed_documents(conn, auth["user_id"], finished=4, internal=0, trash=0)
        for doc in docs:
            _open_panel(native, bridge, "文档")
            native.wait_native(f"document.row.{doc['id']}", timeout=30)
            native.click_native(f"document.row.{doc['id']}")
            wait_for(lambda expected=f"document:{doc['id']}": _active_tab(bridge) == expected,
                     timeout=15, message=f"文档 {doc['id']} 没有打开")
            native.wait_native(f"browser.tab.document:{doc['id']}", timeout=30)

        first = docs[0]
        native.click_button_retry("topbar.open-文档")
        wait_for(lambda: _active_tab(bridge) == "panel:文档",
                 timeout=15, message="没有切回文档面板")
        new_marker = _evidence_marker("DOC_REMOUNT")
        _update_document(conn, first["id"],
                         f"# {first['title']}\n\n{new_marker}\n\n第 1 行：UI 测试正文。")
        native.wait_native(f"document.row.{first['id']}", timeout=30)
        native.click_native(f"document.row.{first['id']}")
        wait_for(lambda: _active_tab(bridge) == f"document:{first['id']}",
                 timeout=15, message="第 1 篇文档 tab 没有重新激活")
        native.wait_text(new_marker, timeout=30)
    finally:
        conn.close()


def test_artifact_tab_refreshes_after_inactive_edit(native, bridge, auth):
    """灵阅 tab 切走期间改库，切回原地刷新（spec identity 变化）；未改再切回走 304 不重建。"""
    try:
        conn = fixtures.connect()
    except fixtures.FixtureGuardError as exc:
        pytest.skip(str(exc))
    try:
        art = fixtures.seed_artifacts(conn, auth["user_id"], count=1)[0]
        art_id = art["id"]

        _open_panel(native, bridge, "灵阅")
        native.wait_native(f"artifact.row.{art_id}", timeout=30)
        native.click_native(f"artifact.row.{art_id}")
        native.wait_native(f"browser.tab.artifact:{art_id}", timeout=30)
        wait_for(lambda: _active_tab(bridge) == f"artifact:{art_id}",
                 timeout=15, message="灵阅详情没有成为右栏 active tab")
        initial_identity = wait_for(
            lambda: _artifact_identity(bridge, art_id),
            timeout=30,
            message="等不到灵阅初始 viewIdentity",
        )
        tabs_before = _tab_ids(bridge)

        # 切走，期间改 html 和标题（服务端 ETag 是正文哈希，必变 200）
        native.click_button_retry("topbar.open-灵阅")
        wait_for(lambda: _active_tab(bridge) == "panel:灵阅",
                 timeout=15, message="没有切回灵阅面板")
        new_marker = _evidence_marker("ART_INACTIVE")
        new_title = f"刷新后-{new_marker}"
        _update_artifact(conn, art_id, new_title, new_marker)

        # 切回原 tab（点面板同一行 -> open 已存在分支只激活）-> 激活回源
        native.wait_native(f"artifact.row.{art_id}", timeout=30)
        native.click_native(f"artifact.row.{art_id}")
        wait_for(lambda: _active_tab(bridge) == f"artifact:{art_id}",
                 timeout=15, message="切回后灵阅 tab 没有重新激活")
        new_identity = wait_for(
            lambda: (lambda ident: ident if ident and ident != initial_identity else None)(
                _artifact_identity(bridge, art_id)
            ),
            timeout=30,
            message="激活回源后 viewIdentity 没有变化",
        )
        assert new_identity != initial_identity
        assert set(_tab_ids(bridge)) == set(tabs_before), "激活回源应原地刷新，不新建 tab"

        # 未改内容再切走切回：304 路径，identity 不变、tab 仍在
        native.click_button_retry("topbar.open-灵阅")
        wait_for(lambda: _active_tab(bridge) == "panel:灵阅",
                 timeout=15, message="没有切回灵阅面板")
        native.wait_native(f"artifact.row.{art_id}", timeout=30)
        native.click_native(f"artifact.row.{art_id}")
        wait_for(lambda: _active_tab(bridge) == f"artifact:{art_id}",
                 timeout=15, message="未改内容切回失败")
        time.sleep(1.0)
        assert _artifact_identity(bridge, art_id) == new_identity
        assert f"artifact:{art_id}" in _tab_ids(bridge)
    finally:
        conn.close()
