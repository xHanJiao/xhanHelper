"""P0b：Debug 测试桥 + CEF 浏览器用例（pytest）。

前置：`scripts/uitest/targets/xhan_helper/build_instance.sh uitest-probe --launch --bridge`
环境：`XHAN_UITEST_SLUG`（默认 uitest-probe）。
"""

from __future__ import annotations

import json
import os
import urllib.error
import urllib.request

import pytest

from uitest.drivers.bridge_client import BridgeError, wait_for, wait_tab_loaded
from uitest.targets.xhan_helper.config import BUNDLE_ID_PREFIX, bridge_info_path


def _tab_for(bridge, suffix: str, ready=None):
    def check():
        for tab in bridge.state().get("browser", {}).get("tabs", []):
            url = str(tab.get("url", ""))
            if url.startswith("file://") and url.endswith(suffix):
                if ready is None or ready(tab):
                    return tab
        return None

    return check


def _cdp_pages(bridge) -> list[dict]:
    """CDP 现存 target 列表；按 URL 过滤才能避开关 tab 后的短暂残留。"""
    state = bridge.state()
    port = state.get("cdp_port") or 0
    assert state.get("cdp_enabled") and port, (
        "实例没开 CEF CDP（build_instance.sh --bridge 应带 --test-cdp）"
    )
    with urllib.request.urlopen(f"http://127.0.0.1:{port}/json", timeout=10) as response:
        return json.load(response)


def _assert_background_unchanged(bridge, action):
    before = bridge.state()
    action()
    after = bridge.state()
    assert after["frontmost"] == before["frontmost"], "命令把别的 App 抢到前台了"
    # 桥不发任何鼠标事件；鼠标坐标可能被用户/别的 App 移动，P0a 用 CGEvent tap 验证过
    # 「后台点击不动鼠标」，这里不把外部移动误判成测试失败。


def test_01_health_capabilities_state(bridge, web):
    """测试桥：/health、/capabilities、state 与回环绑定，以及 logs/拒绝/401/clear_data smoke。"""
    assert bridge.health()["protocol"] == 1
    caps = bridge.capabilities()
    assert set(caps["commands"]) == {
        "state", "browser_data", "open_url", "open_file", "clear_data", "set_engine",
        "browser_tool", "select_tab", "reset_engine_preferences", "close_all_tabs", "refresh_active_panel",
        "refresh_home", "refresh_conversations", "reload_conversation", "open_file_panel", "resize_window",
        "set_sidebar_open", "set_sidebar_width", "set_pip",
        "set_draft_attachments", "set_composer_overlays", "show_launch_tip", "simulate_launch",
        "set_panel_search", "set_font_scale", "set_draft_text",
        "simulate_client_tool_call", "simulate_tool_confirm", "logs", "quit",
        "artifact_identity",
    }
    state = bridge.state()
    assert state["ui_ready"] is True
    assert state["backend_port"] > 0
    assert state["bundle_id"].startswith(BUNDLE_ID_PREFIX + ".")
    assert state["test_instance"]
    # P1 回归：桥必须只绑回环
    assert state["bridge_bound"].startswith("127.0.0.1:"), state["bridge_bound"]

    def panels_ready():
        current = bridge.state()
        return current if "panels" in current else None

    current = wait_for(panels_ready, timeout=10, message="桥没有 panels 字段（ContentView 未 attach registry）")
    assert "draft_text" in current["chat"]
    assert "plan" in current["chat"]
    assert "split" in current["sidebar"]
    for panel in ("documents", "bills", "artifacts", "images", "memories"):
        assert panel in current["panels"], current["panels"]
    assert "keyword" in current["panels"]["documents"]

    entries = bridge.logs(limit=20)["entries"]
    assert isinstance(entries, list) and entries
    assert {"time", "level", "message"} <= set(entries[-1])

    with pytest.raises(BridgeError):
        bridge.open_url((web["root"] / "local.html").as_uri())
    with pytest.raises(BridgeError):
        bridge.call("no_such_command")
    with pytest.raises(BridgeError):
        bridge.open_file(web["root"] / "missing.html")

    with pytest.raises(urllib.error.HTTPError) as exc:
        urllib.request.urlopen(bridge.base + "/command", timeout=10)
    assert exc.value.code == 401

    assert bridge.clear_data()["cleared"] is True


def test_02_open_url_uses_cef_and_does_not_steal_foreground(bridge, web):
    """打开 http URL 走 CEF、不抢前台，且一个 tab 只建一个 CDP page。"""
    url = web["url"]("index.html?case=02")
    _assert_background_unchanged(bridge, lambda: bridge.open_url(url))
    tab = wait_tab_loaded(bridge, url)
    assert bridge.state()["default_engine"] == "cef"
    assert tab["engine"] == "cef", tab
    assert tab["title"] == "UI Test Home"

    # 088：一个 tab 只能建一个 browser。重复创建时同一 URL 会出现两个 CDP page，
    # 键盘焦点留在隐藏那个 —— 全屏里 Esc / 空格到不了可见页。
    pages = wait_for(
        lambda: [p for p in _cdp_pages(bridge)
                 if p.get("type") == "page" and p.get("url") == url],
        timeout=10,
        message=f"CDP 里等不到目标页：{url}",
    )
    assert len(pages) == 1, f"一个 tab 建了 {len(pages)} 个 browser：{pages}"


def test_03_open_file_html_uses_compat(bridge, web):
    """本地 HTML / PDF 文件都走兼容引擎；HTML 标题/加载就绪，PDF 不卡 loading。"""
    html = web["root"] / "local.html"
    result = bridge.open_file(html)
    assert result["engine"] == "compat"
    tab = wait_for(_tab_for(bridge, "local.html", lambda t: t["title"] == "Local File" and not t["loading"]),
                   timeout=20, message="本地 HTML 没有打开或标题没就绪")
    assert tab["engine"] == "compat"

    pdf = web["root"] / "sample.pdf"
    bridge.open_file(pdf)
    pdf_tab = wait_for(_tab_for(bridge, "sample.pdf", lambda t: not t["loading"]),
                       timeout=20, message="本地 PDF 没有打开或一直 loading")
    assert pdf_tab["engine"] == "compat"


def test_05_set_engine_opens_same_url_in_compat(bridge, web):
    """set_engine("compat") 用兼容引擎重开同一 URL；失败也复原站点偏好。"""
    url = web["url"]("index.html?case=05")
    bridge.open_url(url)
    wait_tab_loaded(bridge, url)
    try:
        result = bridge.set_engine("compat")
        assert result["engine"] == "compat"
        assert result["url"] == url

        def check():
            matches = [t for t in bridge.state()["browser"]["tabs"]
                       if t["url"] == url and t["engine"] == "compat" and not t["loading"]]
            return matches[0] if matches else None

        tab = wait_for(check, timeout=20, message="没有切到兼容引擎的新 tab")
        assert tab["engine"] == "compat"
    finally:
        # 站点偏好跨轮次留存（同一 127.0.0.1 host）：失败也复原，别污染后面的 CEF 用例。
        bridge.call("reset_engine_preferences")


def test_06_select_tab(bridge, web):
    """select_tab 切换活动 tab，浏览器与右栏状态同步。"""
    first = web["url"]("index.html?case=06a")
    second = web["url"]("index.html?case=06b")
    bridge.open_url(first)
    bridge.open_url(second)
    first_tab = wait_tab_loaded(bridge, first)
    wait_tab_loaded(bridge, second)
    bridge.select_tab(first_tab["id"])
    assert wait_for(lambda: bridge.state()["browser"]["active_tab_id"] == first_tab["id"],
                    timeout=10, message="select_tab 没有切过去")
    assert bridge.state()["sidebar"]["active_tab_id"] == first_tab["id"]


def test_07_resize_window(bridge):
    """resize_window 改窗口内容尺寸（误差 <4pt），结束后还原。"""
    before = bridge.state()["window"]
    try:
        frame = bridge.resize_window(1100, 760)
        assert abs(frame["content_width"] - 1100) < 4
        assert abs(frame["content_height"] - 760) < 4
    finally:
        bridge.resize_window(int(before["content_width"]), int(before["content_height"]))


@pytest.mark.slow
@pytest.mark.regress
def test_07b_resize_across_topbar_threshold(bridge, web):
    """跨顶栏降级阈值反复缩放：锁住 AppKit 约束更新重入崩溃（docs/bugs/093）。"""
    url = web["url"]("index.html?case=07b")
    bridge.open_url(url)
    wait_tab_loaded(bridge, url)
    before = bridge.state()["window"]
    wide_width, narrow_width = 1377, 1100

    def settle(width):
        bridge.resize_window(width, 760)
        return wait_for(
            lambda: (lambda w: w if abs(w["content_min_width"] - w["min_width"]) <= 2 else None)(
                bridge.state()["window"]),
            timeout=10,
            message=f"{width} 的 min_width 没有收敛",
        )

    try:
        wide = settle(wide_width)
        # 顶栏降级阈值随会话标题/按钮组变化，1100 不一定跨过；向下扫到右栏底线之上。
        narrow = settle(narrow_width)
        if abs(wide["min_width"] - narrow["min_width"]) <= 0.5:
            for width in range(wide_width - 50, 949, -50):
                narrow = settle(width)
                if abs(wide["min_width"] - narrow["min_width"]) > 0.5:
                    narrow_width = int(round(float(narrow["content_width"])))
                    break
        # 必须真的跨过顶栏降级阈值，否则这个用例锁不住 093 的最小宽翻转路径
        assert abs(wide["min_width"] - narrow["min_width"]) > 0.5, (wide, narrow)
        for _ in range(100):
            bridge.resize_window(wide_width, 760)
            bridge.resize_window(narrow_width, 760)
    finally:
        bridge.resize_window(int(before["content_width"]), int(before["content_height"]))
    after = wait_for(
        lambda: (lambda w: w if abs(w["content_min_width"] - w["min_width"]) <= 2 else None)(
            bridge.state()["window"]),
        timeout=10,
        message="收尾后 min_width 没有收敛",
    )
    assert abs(after["content_width"] - before["content_width"]) < 4, after
    assert after["content_min_width"] >= after["min_width"] - 2, after


def test_12_token_file_is_private(slug):
    """test-bridge.json 权限 0600，且带 pid/token。"""
    path = bridge_info_path(slug)
    assert (os.stat(path).st_mode & 0o777) == 0o600, oct(os.stat(path).st_mode & 0o777)
    data = json.loads(path.read_text())
    assert data["pid"] > 0 and data["token"]
