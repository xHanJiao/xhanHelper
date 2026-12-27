"""浏览器真实界面：起始页快捷站、地址栏建议、收藏夹、历史清空、下载面板。

网页层（起始页 DOM）走 CEF CDP + Playwright；原生控件走 AX identifier 与桥只读
快照（`browser_data`）。数据只落在测试实例自己的数据根，不访问真实外网、不写 prod 库。
"""

from __future__ import annotations

import json
import subprocess
import time
from urllib.parse import urlsplit

import pytest

from uitest.drivers.bridge_client import wait_for, wait_tab_loaded
from uitest.drivers.native import NativeDriver, NativeError
from uitest.targets.xhan_helper.config import CEF_START_PAGE_SCRIPT


@pytest.fixture(autouse=True)
def _clean_tabs(bridge):
    bridge.call("close_all_tabs")
    yield
    try:
        bridge.call("close_all_tabs")
    except Exception as exc:  # noqa: BLE001 — 收尾失败不掩盖用例断言
        print(f"warning: 收尾关标签失败：{exc}")


@pytest.fixture(autouse=True)
def _layout(native, bridge):
    """固定窗口与右栏宽度。

    右栏太窄时顶栏降级会把浏览器组「部分收」进 ⋯（实测 707 只剩前 6 颗、
    424 整组收起），面板入口就找不到了；840（App 默认）能稳定放下浏览器组 9 颗（750 会把最后的
    历史/无痕收进 ⋯）。
    """
    native.resize(1379, 870)
    bridge.set_sidebar_open(True)
    time.sleep(0.2)
    bridge.set_pip(False)
    bridge.set_sidebar_width(840)
    time.sleep(0.6)


def _sidebar(bridge) -> dict:
    return bridge.state().get("sidebar") or {}


def _enter_browser(native: NativeDriver, bridge) -> None:
    """进浏览器；没有网页 tab 时这里会开一张新标签页（起始页）。"""
    native.click_native("topbar.open-browser")
    wait_for(
        lambda: str(_sidebar(bridge).get("active_tab_id") or "").startswith("browser"),
        timeout=15,
        message="右栏没有切到浏览器",
    )


def _tab_for_url(bridge, url: str) -> dict | None:
    return next((t for t in bridge.state()["browser"]["tabs"] if t.get("url") == url), None)


def _start_page(bridge, *args: str) -> dict:
    """跑起始页探针（Playwright CDP）；最后一行必须是 JSON。"""
    proc = subprocess.run(
        ["node", str(CEF_START_PAGE_SCRIPT), bridge.slug, *args],
        capture_output=True,
        text=True,
        timeout=120,
    )
    assert proc.returncode == 0, f"起始页探针失败：{proc.stderr.strip()}"
    return json.loads(proc.stdout.strip().splitlines()[-1])


def _bookmark_for(bridge, url: str) -> dict | None:
    return next(
        (b for b in bridge.browser_data()["bookmarks"] if b["url"].lower() == url.lower()),
        None,
    )


def _wait_gone(native: NativeDriver, native_id: str, timeout: float = 10) -> None:
    deadline = time.time() + timeout
    while time.time() < deadline:
        try:
            native.find_native(native_id)
        except NativeError:
            return
        time.sleep(0.3)
    raise AssertionError(f"{native_id} 过了 {timeout}s 还在")


def test_new_tab_tile_navigates(native, bridge, web):
    """无 tab 起始页标题 + ≥4 快捷站；访问过的 host 出现在起始页，点 tile 导航到该 host。"""
    _enter_browser(native, bridge)
    wait_for(
        lambda: any(t.get("title") == "新标签页" for t in bridge.state()["browser"]["tabs"]),
        timeout=20,
        message="新标签页没有出现",
    )
    data = _start_page(bridge, "inspect")
    assert data["title"] == "新标签页", data
    assert data["heading"] == "打开网址开始浏览", data
    assert len(data["tiles"]) >= 4, data

    url = web["url"]("index.html?case=b6-tile")
    bridge.open_url(url)
    wait_tab_loaded(bridge, url)
    # 起始页 tile 来自历史 store，导航完成 ≠ 历史已落库；先等落库再关 tab。
    wait_for(
        lambda: any(e.get("url") == url for e in bridge.browser_data()["history"]),
        timeout=10,
        message="访问后历史没有落库",
    )
    bridge.call("close_all_tabs")
    _enter_browser(native, bridge)

    host = urlsplit(url).hostname or ""
    tile_id = f"newtab.tile.{host}"
    # 历史 store 落库 ≠ 已打开的起始页重新算过 tile；轮询页面探针等它刷新。
    last: dict = {}

    def _tiles_ready() -> bool:
        nonlocal last
        last = _start_page(bridge, "inspect")
        return tile_id in {t["id"] for t in last["tiles"]}

    try:
        wait_for(_tiles_ready, timeout=5, message="起始页没有新访问的 host tile")
    except AssertionError:
        # 已打开的起始页可能在历史落库前就生成了；关掉重新开一次再等。
        bridge.call("close_all_tabs")
        _enter_browser(native, bridge)
        wait_for(_tiles_ready, timeout=10, message="起始页没有新访问的 host tile")
    tiles = {t["id"]: t for t in last["tiles"]}
    assert tile_id in tiles, tiles
    assert tiles[tile_id]["href"] == f"https://{host}", tiles[tile_id]

    clicked = _start_page(bridge, "click", host)
    assert clicked["id"] == tile_id and clicked["href"] == f"https://{host}", clicked
    # 测试环境没有 443 的 TLS 服务，导航会落到 CEF 的错误页；标题变成目标 host
    # 就说明点击真的发起了导航（仍停在起始页时标题是「新标签页」）。
    wait_for(
        lambda: any(
            t.get("title") == host and not t.get("loading")
            for t in bridge.state()["browser"]["tabs"]
        ),
        timeout=20,
        message="点快捷站后 tab 没有导航到该 host",
    )


@pytest.mark.intrusive("地址栏键入 + ↓/Enter 选建议")
def test_address_bar_suggestion(native, bridge, web):
    """地址栏输历史 host：建议列表出现；↓ 选中 → Enter 打开历史 URL（真实键盘）。"""
    url = web["url"]("index.html?case=b6-suggest")
    bridge.open_url(url)
    wait_tab_loaded(bridge, url)
    bridge.call("close_all_tabs")
    _enter_browser(native, bridge)

    with native.focus():
        native.activate()
        native.click_native("browser.addressBar")
        native.type_native("browser.addressBar", "127.0.0.1", headed=True)
        native.wait_native("browser.suggestions", timeout=15)
        native._peek_press("down")
        native._peek_press("return")

    tab = wait_for(
        lambda: _tab_for_url(bridge, url),
        timeout=20,
        message="Enter 后没有打开建议里的历史 URL",
    )
    assert tab.get("title") == "UI Test Home", tab


def test_bookmark_bar_and_panel(native, bridge, web):
    """星标收藏 → 收藏栏出现 → 收藏夹面板行出现；面板删除后行与 store 都消失。"""
    url = web["url"]("index.html?case=b6-bookmark")
    bridge.open_url(url)
    wait_tab_loaded(bridge, url)

    if _bookmark_for(bridge, url):
        native.click_button_retry("browser.bookmark")
        wait_for(lambda: not _bookmark_for(bridge, url), timeout=10, message="旧收藏没有清掉")

    if not bridge.browser_data()["bookmarks_bar_visible"]:
        native.click_button_retry("topbar.bookmarks-bar")
    wait_for(
        lambda: bridge.browser_data()["bookmarks_bar_visible"],
        timeout=10,
        message="收藏栏没有显示",
    )
    native.wait_native("browser.bookmarksBar", timeout=10)

    native.click_button_retry("browser.bookmark")
    bookmark = wait_for(
        lambda: _bookmark_for(bridge, url),
        timeout=10,
        message="点星标后收藏没有落库",
    )
    native.wait_native(f"browser.bookmarkBar.item.{bookmark['id']}", timeout=10)

    native.click_button_retry("topbar.bookmark-panel")
    wait_for(
        lambda: _sidebar(bridge).get("active_tab_id") == "bookmarks",
        timeout=15,
        message="收藏夹面板没有打开",
    )
    native.wait_native(f"bookmark.row.{bookmark['id']}", timeout=15)
    native.click_button_retry(f"bookmark.delete.{bookmark['id']}")
    wait_for(
        lambda: not _bookmark_for(bridge, url),
        timeout=10,
        message="删除后收藏还在 store 里",
    )
    _wait_gone(native, f"bookmark.row.{bookmark['id']}")


def test_history_panel_clear(native, bridge, web):
    """访问后历史面板有行；点清空后空态且 store 为空；顺带验证下载面板空态/记录行。"""
    url = web["url"]("index.html?case=b6-history")
    bridge.open_url(url)
    tab = wait_tab_loaded(bridge, url)
    entry = wait_for(
        lambda: next(
            (e for e in bridge.browser_data()["history"] if e["url"] == url),
            None,
        ),
        timeout=10,
        message="历史没有记录刚才的访问",
    )

    native.click_button_retry("topbar.history")
    wait_for(
        lambda: _sidebar(bridge).get("active_tab_id") == "history",
        timeout=15,
        message="历史面板没有打开",
    )
    native.wait_native(f"history.row.{entry['id']}", timeout=15)
    native.click_button_retry("history.clear")
    wait_for(lambda: not bridge.browser_data()["history"], timeout=10, message="清空后历史还在 store 里")
    native.wait_text("暂无历史", timeout=10)

    # 下载面板空态/记录行（原 test_downloads_panel_empty）：先切回浏览器 tab，
    # 顶栏的下载按钮只在浏览器 tab 激活时显示。
    bridge.select_tab(tab["id"])
    wait_for(
        lambda: _sidebar(bridge).get("active_tab_id") == tab["id"],
        timeout=10,
        message="没有切回浏览器 tab",
    )
    native.click_button_retry("topbar.downloads")
    wait_for(
        lambda: _sidebar(bridge).get("active_tab_id") == "downloads",
        timeout=15,
        message="下载面板没有打开",
    )
    records = bridge.browser_data()["downloads"]
    if records:
        native.wait_native(f"downloads.row.{records[0]['id']}", timeout=15)
    else:
        native.wait_text("暂无下载记录", timeout=15)
