"""浏览器无痕模式（macOS）：按钮/图标、新标签页文案、传播继承、历史/恢复栈、清数据、agent 隔离。

界面断言走 AX identifier + 桥只读快照（`state`/`browser_data`）；无痕页内读写走 CEF CDP
（`cef_incognito.cjs`，只认现存页面，不新建上下文）。不访问真实外网、不写 prod 库。
"""

from __future__ import annotations

import json
import subprocess
import time

import pytest

from uitest.drivers.bridge_client import wait_for, wait_tab_loaded
from uitest.drivers.native import NativeError
from uitest.targets.xhan_helper.config import CEF_INCOGNITO_SCRIPT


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
    native.resize(1379, 870)
    bridge.set_sidebar_open(True)
    time.sleep(0.2)
    bridge.set_pip(False)
    bridge.set_sidebar_width(840)
    time.sleep(0.6)


def _sidebar(bridge) -> dict:
    return bridge.state().get("sidebar") or {}


def _tabs(bridge) -> list[dict]:
    return bridge.state().get("browser", {}).get("tabs", [])


def _incognito_tabs(bridge) -> list[dict]:
    return [t for t in _tabs(bridge) if t.get("incognito")]


def _active_id(bridge) -> str:
    return str(_sidebar(bridge).get("active_tab_id") or "")


def _enter_browser(native, bridge) -> None:
    native.click_button_retry("topbar.open-browser")
    wait_for(
        lambda: _active_id(bridge).startswith("browser"),
        timeout=15,
        message="右栏没有切到浏览器",
    )


def _open_incognito(native, bridge) -> dict:
    """点顶栏无痕按钮开新无痕 tab 并等它激活；返回新 tab。"""
    before = {t["id"] for t in _incognito_tabs(bridge)}
    native.click_button_retry("topbar.incognito")
    tab = wait_for(
        lambda: next(
            (t for t in _incognito_tabs(bridge) if t["id"] not in before and _active_id(bridge) == t["id"]),
            None,
        ),
        timeout=20,
        message="点无痕按钮后没有新建并激活无痕 tab",
    )
    return tab


def _close_tab(native, bridge, tab_id: str, split: bool = False) -> None:
    native.click_button(f"browser.split.close.{tab_id}" if split else f"browser.tab.close.{tab_id}")
    wait_for(
        lambda: not any(t["id"] == tab_id for t in _tabs(bridge)),
        timeout=15,
        message=f"tab {tab_id} 没有关掉",
    )


def _peek_click(native, identifier: str) -> None:
    """按 identifier 用 Peekaboo 点非交互行（如 bookmark.row 内层 VStack 无 ref_id）。"""
    data = native.peek_see_window().get("data") or {}
    match = next(
        (e for e in data.get("ui_elements") or [] if e.get("identifier") == identifier),
        None,
    )
    if not match:
        raise NativeError(f"Peekaboo 找不到 identifier={identifier}")
    native.peek_click(data.get("snapshot_id", ""), match["id"], native.peek_window_id())


def _choose_menu_item(native, label: str) -> None:
    match, snapshot = native.wait_menu_item(label)
    native.peek_click(snapshot, match["id"])


def _wait_gone(native, native_id: str, timeout: float = 8) -> None:
    deadline = time.time() + timeout
    while time.time() < deadline:
        try:
            native.find_native(native_id)
        except NativeError:
            return
        time.sleep(0.3)
    raise AssertionError(f"{native_id} 过了 {timeout}s 还在")


def _backing_cdp(bridge, *args: str):
    proc = subprocess.run(
        ["node", str(CEF_INCOGNITO_SCRIPT), bridge.slug, *args],
        capture_output=True,
        text=True,
        timeout=60,
    )
    assert proc.returncode == 0, f"无痕页探针失败：{proc.stderr.strip()}"
    lines = [line for line in proc.stdout.strip().splitlines() if line.strip()]
    return json.loads(lines[-1]) if lines else None


def _goto_newtab(bridge, url: str) -> dict:
    _backing_cdp(bridge, "goto-newtab", url)
    return wait_tab_loaded(bridge, url, timeout=20)


def _eval(bridge, url_part: str, expr: str):
    return _backing_cdp(bridge, "eval", url_part, expr)


def _call(bridge, tool: str, **arguments) -> dict:
    return bridge.call("browser_tool", tool=tool, arguments=arguments)


def _ok(bridge, tool: str, **arguments) -> dict:
    res = _call(bridge, tool, **arguments)
    assert res.get("serverError") in (None, ""), f"{tool} 失败：{res}"
    return res.get("serverResult") or {}


def _app_texts(native) -> list[str]:
    payload = native.peek_see_app()
    data = payload.get("data") or {}
    out: list[str] = []
    for element in data.get("ui_elements") or []:
        for key in ("label", "title", "value"):
            value = element.get(key)
            if isinstance(value, str) and value:
                out.append(value)
    return out


def _bookmark_for(bridge, url: str) -> dict | None:
    return next(
        (b for b in bridge.browser_data()["bookmarks"] if b["url"].lower() == url.lower()),
        None,
    )


def test_01_button_opens_incognito_new_tab(native, bridge):
    """T1/T2：浏览器 tab 显示无痕按钮；点击新建无痕 tab、地址栏眼镜、说明页文案；面板 tab 隐藏按钮。"""
    _enter_browser(native, bridge)
    native.wait_native("topbar.incognito", timeout=15)

    tab = _open_incognito(native, bridge)
    assert tab["incognito"] is True
    sidebar_tab = next(t for t in _sidebar(bridge)["tabs"] if t["id"] == tab["id"])
    assert sidebar_tab.get("incognito") is True, sidebar_tab
    assert bridge.state()["browser"]["incognito_wk_store"] is True
    native.wait_native("browser.incognitoIndicator", timeout=15)

    page = _backing_cdp(bridge, "inspect-newtab")
    assert page["title"] == "无痕模式", page
    assert page["heading"] == "您已进入无痕模式", page
    assert len(page["items"]) == 3 and any("不会保存您的浏览记录" in x for x in page["items"]), page
    assert "关闭所有无痕标签页后" in page["foot"], page

    # 工具页面板激活后浏览器组隐藏（无痕按钮不出现）
    native.click_button_retry("topbar.history")
    wait_for(lambda: _active_id(bridge) == "history", timeout=15, message="历史面板没有打开")
    _wait_gone(native, "topbar.incognito")


def test_02_plus_and_bookmark_panel_inherit_incognito(native, bridge, web):
    """T8/T9/T20：无痕上下文里点 + / 收藏面板条目 → 无痕；普通上下文 → 普通；关完无痕后默认归普通。"""
    url = web["url"]("index.html?case=incog-inherit")
    bridge.open_url(url)
    normal = wait_tab_loaded(bridge, url)
    wait_for(lambda: _active_id(bridge) == normal["id"], timeout=10, message="普通 tab 没有激活")

    # 收藏一个条目（收藏面板点击入口）
    if not _bookmark_for(bridge, url):
        native.click_button_retry("browser.bookmark")
    bookmark = wait_for(
        lambda: _bookmark_for(bridge, url),
        timeout=10,
        message="收藏没有落库",
    )

    first = _open_incognito(native, bridge)
    native.click_button_retry("topbar.new-tab")
    second = wait_for(
        lambda: next(
            (t for t in _incognito_tabs(bridge) if t["id"] != first["id"] and _active_id(bridge) == t["id"]),
            None,
        ),
        timeout=20,
        message="无痕上下文点 + 没有继承无痕",
    )
    assert second["incognito"] is True

    # 无痕上下文里从收藏面板打开：新 tab 仍无痕
    native.click_button_retry("topbar.bookmark-panel")
    wait_for(lambda: _active_id(bridge) == "bookmarks", timeout=15, message="收藏面板没有打开")
    native.wait_native(f"bookmark.row.{bookmark['id']}", timeout=15)
    _peek_click(native, f"bookmark.row.{bookmark['id']}")
    opened = wait_for(
        lambda: next(
            (t for t in _tabs(bridge)
             if t.get("incognito") and t.get("url") == url and t["id"] not in {first["id"], second["id"]}),
            None,
        ),
        timeout=20,
        message="收藏面板条目没有开成无痕 tab",
    )
    assert opened["url"] == url

    # 关掉所有无痕 tab → 默认回到普通上下文
    for tab in list(_incognito_tabs(bridge)):
        _close_tab(native, bridge, tab["id"])
    wait_for(
        lambda: not _incognito_tabs(bridge) and bridge.state()["browser"]["incognito_wk_store"] is False,
        timeout=15,
        message="关完无痕 tab 后会话/默认态没有收回",
    )
    bridge.select_tab(normal["id"])
    wait_for(lambda: _active_id(bridge) == normal["id"], timeout=10, message="没有切回普通 tab")
    native.click_button_retry("topbar.new-tab")
    plain = wait_for(
        lambda: next(
            (t for t in _tabs(bridge) if t["id"] not in {normal["id"], opened["id"]} and _active_id(bridge) == t["id"]),
            None,
        ),
        timeout=20,
        message="普通上下文点 + 没有新建普通 tab",
    )
    assert plain.get("incognito") is False

    # 清掉本用例收藏
    bridge.select_tab(normal["id"])
    wait_for(lambda: _active_id(bridge) == normal["id"], timeout=10, message="没有切回普通 tab")
    native.click_button_retry("browser.bookmark")
    wait_for(lambda: not _bookmark_for(bridge, url), timeout=10, message="收藏没有删掉")


def test_03_isolation_shared_clear_and_teardown(native, bridge, web):
    """T4/T5/T11/T16：普通/无痕双向隔离；两张无痕共享；清数据只清无痕；关完最后一个重开即清。"""
    normal_url = web["url"]("index.html?case=incog-normal")
    incog_url = web["url"]("index.html?case=incog-tab")
    incog_url2 = web["url"]("index.html?case=incog-tab2")

    bridge.open_url(normal_url)
    wait_tab_loaded(bridge, normal_url)
    _eval(bridge, "case=incog-normal",
          "document.cookie='xh_norm=normval; path=/'; localStorage.setItem('xh_norm','normval'); "
          "JSON.stringify({cookie: document.cookie, ls: localStorage.getItem('xh_norm')})")

    _open_incognito(native, bridge)
    _goto_newtab(bridge, incog_url)
    initial = json.loads(_eval(bridge, "case=incog-tab",
                               "JSON.stringify({cookie: document.cookie, ls: localStorage.getItem('xh_norm')})"))
    assert "xh_norm" not in initial["cookie"], initial
    assert not initial["ls"], initial

    _eval(bridge, "case=incog-tab",
          "document.cookie='xh_inc=incval; path=/'; localStorage.setItem('xh_inc','incval'); 'ok'")
    normal_read = json.loads(_eval(bridge, "case=incog-normal",
                                   "JSON.stringify({cookie: document.cookie, ls: localStorage.getItem('xh_inc')})"))
    assert "xh_inc" not in normal_read["cookie"], normal_read
    assert not normal_read["ls"], normal_read
    assert "xh_norm=normval" in normal_read["cookie"], normal_read

    _open_incognito(native, bridge)
    _goto_newtab(bridge, incog_url2)
    shared = json.loads(_eval(bridge, "case=incog-tab2",
                              "JSON.stringify({cookie: document.cookie, ls: localStorage.getItem('xh_inc')})"))
    assert "xh_inc=incval" in shared["cookie"], shared
    assert shared["ls"] == "incval", shared

    # 无痕 tab 下清数据：只清无痕 cookie，普通 cookie 保留
    bridge.clear_data()
    after_clear = json.loads(_eval(bridge, "case=incog-tab2", "JSON.stringify({cookie: document.cookie})"))
    assert "xh_inc" not in after_clear["cookie"], after_clear
    normal_after_clear = json.loads(_eval(bridge, "case=incog-normal", "JSON.stringify({cookie: document.cookie})"))
    assert "xh_norm=normval" in normal_after_clear["cookie"], normal_after_clear

    # 关掉最后一个无痕 tab：会话销毁、WK store 置空
    for tab in list(_incognito_tabs(bridge)):
        _close_tab(native, bridge, tab["id"])
    wait_for(
        lambda: not _incognito_tabs(bridge) and bridge.state()["browser"]["incognito_wk_store"] is False,
        timeout=15,
        message="关完无痕 tab 后会话没有销毁",
    )
    assert _active_id(bridge).startswith("browser")

    # 重新开无痕：旧 localStorage 读不到（新会话）
    _open_incognito(native, bridge)
    _goto_newtab(bridge, incog_url)
    fresh = json.loads(_eval(bridge, "case=incog-tab",
                             "JSON.stringify({cookie: document.cookie, ls: localStorage.getItem('xh_inc')})"))
    assert "xh_inc" not in fresh["cookie"], fresh
    assert not fresh["ls"], fresh
    normal_still = json.loads(_eval(bridge, "case=incog-normal",
                                    "JSON.stringify({cookie: document.cookie, ls: localStorage.getItem('xh_norm')})"))
    assert "xh_norm=normval" in normal_still["cookie"], normal_still
    assert normal_still["ls"] == "normval", normal_still


def test_04_history_and_restore_stack(native, bridge, web):
    """T12/T14：无痕浏览不写历史、不进 Cmd+Shift+T 恢复栈；普通 tab 记录照常。"""
    normal_url = web["url"]("index.html?case=incog-hist-normal")
    incog_url = web["url"]("index.html?case=incog-hist-tab")

    bridge.open_url(normal_url)
    normal = wait_tab_loaded(bridge, normal_url)
    wait_for(
        lambda: any(e.get("url") == normal_url for e in bridge.browser_data()["history"]),
        timeout=10,
        message="普通访问没有写历史",
    )

    _open_incognito(native, bridge)
    _goto_newtab(bridge, incog_url)
    time.sleep(1.0)
    history = bridge.browser_data()["history"]
    assert not any(e.get("url") == incog_url for e in history), "无痕访问写进了历史"
    assert any(e.get("url") == normal_url for e in history), "普通历史意外丢失"

    assert bridge.state()["browser"]["can_restore_tab"] is False
    incog = _incognito_tabs(bridge)[0]
    _close_tab(native, bridge, incog["id"])
    assert bridge.state()["browser"]["can_restore_tab"] is False, "无痕 tab 进了恢复栈"

    _close_tab(native, bridge, normal["id"])
    assert bridge.state()["browser"]["can_restore_tab"] is True, "普通 tab 没有进恢复栈"


def test_05_agent_isolation(native, bridge, web):
    """T17/T22：agent list_tabs 看不到无痕、activeTabId 为空；读/切换/关闭/下载无痕均被拒；agent close 不清无痕；owner=nil 的 close 只关普通 tab 并保持无痕激活态一致。"""
    normal_url = web["url"]("index.html?case=incog-agent-normal")
    bridge.open_url(normal_url)
    normal = wait_tab_loaded(bridge, normal_url)
    incog = _open_incognito(native, bridge)

    listed = _ok(bridge, "agent_browser_list_tabs")
    listed_ids = {t.get("id") for t in listed.get("tabs", [])}
    assert incog["id"] not in listed_ids, listed
    assert listed.get("activeTabId") == "", listed

    for tool, extra in [
        ("agent_browser_read", {"mode": "full"}),
        ("agent_browser_snapshot", {}),
        ("agent_browser_switch_tab", {}),
        ("agent_browser_close_tab", {}),
        ("agent_browser_download", {"url": "https://example.com/video.mp4"}),
    ]:
        res = _call(bridge, tool, tabId=incog["id"], **extra)
        assert res.get("serverError"), f"{tool} 居然允许操作无痕 tab：{res}"
        assert "无痕" in str(res.get("serverError")), res

    assert any(t["id"] == incog["id"] for t in _tabs(bridge)), "无痕 tab 被 agent 关掉了"

    closed = _ok(bridge, "agent_browser_close")
    assert int(closed.get("count") or 0) == 0, closed
    assert any(t["id"] == incog["id"] for t in _tabs(bridge)), "agent close 关掉了无痕 tab"
    assert any(t["id"] == normal["id"] for t in _tabs(bridge)), "agent close 关掉了用户普通 tab"

    bridge.select_tab(normal["id"])
    wait_for(lambda: _active_id(bridge) == normal["id"], timeout=10, message="没有切回普通 tab")
    listed_again = _ok(bridge, "agent_browser_list_tabs")
    assert listed_again.get("activeTabId") == normal["id"], listed_again
    assert incog["id"] not in {t.get("id") for t in listed_again.get("tabs", [])}, listed_again

    # owner == nil 的 close：关掉普通 tab，保留无痕 tab 并把 provider/侧栏激活态调回无痕页
    bridge.select_tab(incog["id"])
    wait_for(lambda: _active_id(bridge) == incog["id"], timeout=10, message="没有切到无痕 tab")
    ownerless = bridge.call("browser_tool", tool="agent_browser_close", arguments={}, owner=None)
    assert ownerless.get("serverError") in (None, ""), ownerless
    result = ownerless.get("serverResult") or {}
    assert result.get("closed") is True and int(result.get("count") or 0) == 1, ownerless
    wait_for(
        lambda: not any(t["id"] == normal["id"] for t in _tabs(bridge)),
        timeout=15,
        message="owner=nil close 没有关掉普通 tab",
    )
    assert any(t["id"] == incog["id"] for t in _tabs(bridge)), "owner=nil close 误关了无痕 tab"
    assert bridge.state()["browser"]["incognito_wk_store"] is True
    wait_for(
        lambda: _sidebar(bridge).get("active_tab_id") == incog["id"]
        and bridge.state()["browser"].get("active_tab_id") == incog["id"],
        timeout=10,
        message="owner=nil close 后侧栏与 provider 的激活态不一致",
    )


@pytest.mark.intrusive("清数据确认框（NSAlert）")
def test_06_clear_data_alert_copy(native, bridge):
    """T16：无痕 tab 下清数据确认框换成无痕文案；普通 tab 下仍是原文案；取消不改数据。"""
    _enter_browser(native, bridge)
    with native.focus():
        try:
            native.click_button_retry("topbar.clear-data")
            wait_for(
                lambda: native.peek_has_button("取消"),
                timeout=15,
                message="清数据确认框没有出现",
            )
            texts = "\n".join(_app_texts(native))
            assert "将删除两个内核中所有网站的 Cookie 与网页缓存" in texts, texts
            assert native.peek_click_button("取消")
            wait_for(
                lambda: not native.peek_has_button("取消"),
                timeout=10,
                message="确认框没有关闭",
            )
        finally:
            native.close_panels()

    _open_incognito(native, bridge)
    with native.focus():
        try:
            native.click_button_retry("topbar.clear-data")
            wait_for(
                lambda: native.peek_has_button("取消"),
                timeout=15,
                message="无痕清数据确认框没有出现",
            )
            texts = "\n".join(_app_texts(native))
            assert "将清除无痕会话中的 Cookie 与网页缓存，不影响普通标签页。关闭所有无痕标签页也会自动清除。" in texts, texts
            assert native.peek_click_button("取消")
            wait_for(
                lambda: not native.peek_has_button("取消"),
                timeout=10,
                message="确认框没有关闭",
            )
        finally:
            native.close_panels()


@pytest.mark.intrusive("tab 右键菜单")
def test_07_user_exit_browser_closes_incognito(native, bridge, web):
    """T22：用户「退出浏览器」关掉含无痕的全部 tab 并结束无痕会话。"""
    url = web["url"]("index.html?case=incog-exit")
    bridge.open_url(url)
    normal = wait_tab_loaded(bridge, url)
    incog = _open_incognito(native, bridge)

    with native.focus():
        try:
            native.right_click_native(f"browser.tab.{incog['id']}")
            _choose_menu_item(native, "退出浏览器（关闭全部标签）")
        finally:
            native.close_panels()

    wait_for(
        lambda: not any(t["id"] in {normal["id"], incog["id"]} for t in _tabs(bridge)),
        timeout=15,
        message="退出浏览器没有关掉全部 tab",
    )
    assert bridge.state()["browser"]["incognito_wk_store"] is False
    assert not _active_id(bridge).startswith("browser")


@pytest.mark.intrusive("tab 右键菜单 + 分屏")
def test_08_split_pane_inherits_incognito_and_last_close_resets(native, bridge, web):
    """T23/T20：无痕 tab 移到分屏右窗格后显示可关；右窗格 + 继承无痕；关闭最后一个无痕会话结束。"""
    url = web["url"]("index.html?case=incog-split")
    bridge.open_url(url)
    normal = wait_tab_loaded(bridge, url)
    incog = _open_incognito(native, bridge)

    with native.focus():
        try:
            native.right_click_native(f"browser.tab.{incog['id']}")
            _choose_menu_item(native, "移到右窗格")
        finally:
            native.close_panels()
    wait_for(
        lambda: incog["id"] in (_sidebar(bridge).get("split") or {}).get("ids", []),
        timeout=15,
        message="无痕 tab 没有移到右窗格",
    )
    native.wait_native(f"browser.split.tab.{incog['id']}", timeout=10)

    native.click_button_retry("browser.split.addRight")
    added = wait_for(
        lambda: next(
            (t for t in _incognito_tabs(bridge) if t["id"] != incog["id"]),
            None,
        ),
        timeout=20,
        message="分屏右窗格 + 没有继承无痕",
    )
    assert added["incognito"] is True
    wait_for(
        lambda: added["id"] in (_sidebar(bridge).get("split") or {}).get("ids", []),
        timeout=10,
        message="分屏新 tab 没有落在右窗格",
    )

    _close_tab(native, bridge, added["id"], split=True)
    _close_tab(native, bridge, incog["id"], split=True)
    wait_for(
        lambda: not _incognito_tabs(bridge) and bridge.state()["browser"]["incognito_wk_store"] is False,
        timeout=15,
        message="分屏里关完无痕 tab 后会话没有结束",
    )
    assert any(t["id"] == normal["id"] for t in _tabs(bridge)), "普通 tab 被误关"
