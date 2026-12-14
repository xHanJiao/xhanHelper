"""窗口 chrome：全局快捷键（侧栏开合 / ⌘W 关当前 tab）。

真键盘投递要求测试实例在前台（focus 锁内），属于侵入档；只在 `--regress` 跑。
"""

from __future__ import annotations

import pytest

from uitest.drivers.bridge_client import wait_for, wait_tab_loaded
from uitest.drivers.native import NativeDriver

pytestmark = [pytest.mark.intrusive("窗口 chrome 快捷键（⌘W / ⌘\\）"), pytest.mark.regress]


def _sidebar_open(bridge) -> bool:
    return bool((bridge.state().get("sidebar") or {}).get("open"))


def test_chrome_sidebar_shortcut(native, bridge):
    """⌘⇧B：真实键盘开合右侧栏，再按一次回原状态。"""
    native.resize(1379, 870)
    before = _sidebar_open(bridge)

    with native.focus():
        native.activate()
        # agent-desktop 的 press 要求窗口已持有键盘焦点；Peekaboo 按 pid 前台投递更稳。
        native._peek_press("cmd+shift+b")
        wait_for(lambda: _sidebar_open(bridge) != before, timeout=10,
                 message="⌘⇧B 没有切换右侧栏")
        native._peek_press("cmd+shift+b")
        wait_for(lambda: _sidebar_open(bridge) == before, timeout=10,
                 message="再按 ⌘⇧B 没有回到原状态")


def test_chrome_close_tab_shortcut(native, bridge, web):
    """⌘W：关闭右栏当前 tab（只关眼前这个，不影响别的）。"""
    native.resize(1379, 870)
    if not _sidebar_open(bridge):
        bridge.set_sidebar_open(True)
        wait_for(lambda: _sidebar_open(bridge), timeout=10, message="右栏没有打开")

    url = web["url"]("index.html?chrome=cmd-w")
    bridge.open_url(url)
    tab = wait_tab_loaded(bridge, url)
    wait_for(
        lambda: (bridge.state().get("sidebar") or {}).get("active_tab_id") == tab["id"],
        timeout=10,
        message="新 tab 没有成为右栏 active tab",
    )

    with native.focus():
        native.activate()
        native._peek_press("cmd+w")
    wait_for(
        lambda: not any(item["id"] == tab["id"] for item in bridge.state()["browser"]["tabs"]),
        timeout=10,
        message="⌘W 没有关掉当前 tab",
    )
