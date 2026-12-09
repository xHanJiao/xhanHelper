"""P0b：Debug 测试桥 + CEF 浏览器用例（pytest）。

前置：`scripts/uitest/build_instance.sh uitest-probe --launch --bridge`
环境：`XHAN_UITEST_SLUG`（默认 uitest-probe）。
"""

from __future__ import annotations

import json
import os
import urllib.error
import urllib.request

import pytest

from bridge_client import BridgeError, info_path, wait_for, wait_tab_loaded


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


def test_01_health_capabilities_state(bridge):
    assert bridge.health()["protocol"] == 1
    caps = bridge.capabilities()
    assert set(caps["commands"]) == {
        "state", "open_url", "open_file", "clear_data", "set_engine",
        "select_tab", "reset_engine_preferences", "close_all_tabs",
        "open_file_panel", "resize_window", "set_sidebar_open", "set_sidebar_width", "set_pip",
        "set_draft_attachments", "set_composer_overlays", "show_launch_tip", "simulate_launch", "logs", "quit",
    }
    state = bridge.state()
    assert state["ui_ready"] is True
    assert state["backend_port"] > 0
    assert state["bundle_id"].startswith("xhanx.cn.xHelperMac.dev.")
    assert state["test_instance"]
    # P1 回归：桥必须只绑回环
    assert state["bridge_bound"].startswith("127.0.0.1:"), state["bridge_bound"]


def test_02_open_url_uses_cef_and_does_not_steal_foreground(bridge, web):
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
    path = web["root"] / "local.html"
    result = bridge.open_file(path)
    assert result["engine"] == "compat"
    tab = wait_for(_tab_for(bridge, "local.html", lambda t: t["title"] == "Local File" and not t["loading"]),
                   timeout=20, message="本地 HTML 没有打开或标题没就绪")
    assert tab["engine"] == "compat"


def test_04_open_file_pdf_uses_compat(bridge, web):
    path = web["root"] / "sample.pdf"
    bridge.open_file(path)
    tab = wait_for(_tab_for(bridge, "sample.pdf", lambda t: not t["loading"]),
                   timeout=20, message="本地 PDF 没有打开或一直 loading")
    assert tab["engine"] == "compat"


def test_05_set_engine_opens_same_url_in_compat(bridge, web):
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
    before = bridge.state()["window"]
    try:
        frame = bridge.resize_window(1100, 760)
        assert abs(frame["content_width"] - 1100) < 4
        assert abs(frame["content_height"] - 760) < 4
    finally:
        bridge.resize_window(int(before["content_width"]), int(before["content_height"]))


def test_08_clear_data_completes(bridge):
    assert bridge.clear_data()["cleared"] is True


def test_09_logs_are_readable(bridge):
    entries = bridge.logs(limit=20)["entries"]
    assert isinstance(entries, list) and entries
    assert {"time", "level", "message"} <= set(entries[-1])


def test_10_rejects_non_http_and_unknown(bridge, web):
    with pytest.raises(BridgeError):
        bridge.open_url((web["root"] / "local.html").as_uri())
    with pytest.raises(BridgeError):
        bridge.call("no_such_command")
    with pytest.raises(BridgeError):
        bridge.open_file(web["root"] / "missing.html")


def test_11_unauthorized_returns_401(bridge):
    with pytest.raises(urllib.error.HTTPError) as exc:
        urllib.request.urlopen(bridge.base + "/command", timeout=10)
    assert exc.value.code == 401


def test_12_token_file_is_private(slug):
    path = info_path(slug)
    assert (os.stat(path).st_mode & 0o777) == 0o600, oct(os.stat(path).st_mode & 0o777)
    data = json.loads(path.read_text())
    assert data["pid"] > 0 and data["token"]
