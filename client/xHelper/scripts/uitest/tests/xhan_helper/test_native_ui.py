"""macOS 原生 UI 用例（agent-desktop 主、Peekaboo 兜底）。

后台点击用例断言前台 App / 鼠标不变；菜单、确认框、文件面板在 focus 锁下串行，
结束后把前台还给原 App。只在测试实例上跑（bundle id / 数据根都带 slug）。
"""

import json
import shutil
import subprocess
import sys
import time
import uuid
from pathlib import Path

import pytest

from uitest.drivers.bridge_client import browser_tab_by_url, wait_for, wait_tab_loaded
from uitest.drivers.native import NativeDriver, NativeError
from uitest.targets.xhan_helper.config import CEF_FULLSCREEN_SCRIPT


@pytest.fixture(autouse=True)
def clean_tabs(bridge):
    yield
    try:
        bridge.call("close_all_tabs")
        bridge.call("reset_engine_preferences")
    except Exception:
        pass


def _open_tab(bridge, web, case: str, engine: str = "cef") -> dict:
    url = web["url"](f"index.html?native={case}")
    bridge.open_url(url, engine=engine)
    return wait_tab_loaded(bridge, url)


def _prepare_parking_window(native: NativeDriver, bridge, web, case: str) -> None:
    """开两个 CEF tab，让后台 tab 进 1×1 停车窗（docs/bugs/092 的复现前提）。"""
    native.resize(1379, 870)
    _open_tab(bridge, web, f"{case}a")
    _open_tab(bridge, web, f"{case}b")
    wait_for(
        native.parking_window_visible,
        timeout=15,
        message="CEF 停车窗没有出现（复现 092 的前提不存在）",
    )


def _main_window_minimized(native: NativeDriver) -> bool:
    """最小化窗口可能被 list-windows 直接略过（只列可见窗口），两种都算最小化。"""
    state = native.main_window_state()
    return state is None or not state["visible"] or state["minimized"]


def _main_window_closed(native: NativeDriver) -> bool:
    """关闭的窗口可能仍留在 list-windows 里（visible=false），不能只等它消失。"""
    state = native.main_window_state()
    return state is None or not state["visible"]


def _assert_unchanged(before: dict, after: dict) -> None:
    assert after["frontmost"] == before["frontmost"], (
        f"前台被抢：{before['frontmost']} -> {after['frontmost']}"
    )
    assert abs(after["mouse"]["x"] - before["mouse"]["x"]) <= 1, "鼠标被移动"
    assert abs(after["mouse"]["y"] - before["mouse"]["y"]) <= 1, "鼠标被移动"


def _assert_front_restored(before: dict, after: dict) -> None:
    # focus 用例允许短暂抢前台（键盘/AX 交互），只要求把前台还给原 App。
    assert after["frontmost"] == before["frontmost"], (
        f"前台未恢复：{before['frontmost']} -> {after['frontmost']}"
    )


def _require_background(native: NativeDriver) -> dict:
    state = native.ensure_user_front()
    if state.get("frontmost") == native.bundle_id:
        pytest.fail("测试实例在前台且没有可恢复的原始前台 App，无法验证后台行为")
    return state


def test_native_00_topbar_identifiers(native, bridge, web):
    """关键顶栏控件必须通过 accessibilityIdentifier 找到（不靠坐标/位置）。"""
    native.resize(1379, 870)
    _open_tab(bridge, web, "00")
    for identifier in (
        "topbar.open-browser",
        "topbar.open-文档",
        "topbar.sidebar",
        "topbar.settings",
        "chat.mode",
        "chat.fullscreen",
    ):
        native.find_native(identifier)

    # 浏览器操作组在窄窗会整体收进「更多」；它必须也有稳定标识。
    native.resize(900, 800)
    native.find_native("topbar.overflow")


def test_native_01_engine_is_cef_only(native, bridge, web):
    """2026-12-06 起不再给用户切内核：不传 engine 也默认 CEF，地址栏没有 engineSwitch。"""
    native.resize(1379, 870)
    url = web["url"]("index.html?native=01")
    bridge.open_url(url)  # 不指定 engine，走默认解析（不是测试显式传 cef）
    tab = wait_tab_loaded(bridge, url)
    assert tab.get("engine") == "cef", tab

    with pytest.raises(NativeError):
        native.find_native("browser.engineSwitch")


@pytest.mark.intrusive
def test_native_02_close_tab_in_background(native, bridge, web):
    """后台点 tab 的 × 关闭标签页：不抢前台、不动鼠标。"""
    native.resize(1379, 870)
    # 桥的 close_all_tabs 只关浏览器/工具页，面板 tab 会留在条上把新 tab 的 × 挤出可视区；
    # 面板 tab 走 UI 的「全部关闭」，保证新 tab 是唯一一枚、× 在首屏。
    bridge.call("close_all_tabs")
    if any(t["id"] != "home" for t in bridge.state()["sidebar"]["tabs"]):
        bridge.set_sidebar_open(True)
        native.click_button_retry("browser.closeAll")
        wait_for(
            lambda: [t["id"] for t in bridge.state()["sidebar"]["tabs"]] == ["home"],
            timeout=10,
            message="全部关闭后侧栏没有回到首页",
        )
        time.sleep(0.3)
    tab = _open_tab(bridge, web, "02")

    before = _require_background(native)
    native.click_native(f"browser.tab.close.{tab['id']}")

    wait_for(
        lambda: not any(t["id"] == tab["id"] for t in bridge.state()["browser"]["tabs"]),
        timeout=10,
        message="tab 没有关闭",
    )
    _assert_unchanged(before, native.state())


@pytest.mark.intrusive
def test_native_03_overflow_menu(native, bridge, web):
    """窄窗「更多」菜单能打开（含打开文件/清除数据），关闭后前台不变。"""
    native.resize(900, 800)
    _open_tab(bridge, web, "03")

    before = _require_background(native)
    # 菜单用 Peekaboo 后台打开，不需要 focus 锁；这样前台断言才不是空断言。
    native.open_overflow_menu()
    labels = native.menu_labels()
    assert "打开本地 HTML / PDF 文件" in labels, labels
    assert "清除浏览数据" in labels, labels

    native.close_menu()
    wait_for(
        lambda: "清除浏览数据" not in native.menu_labels(),
        timeout=10,
        message="菜单没有关闭",
    )
    _assert_unchanged(before, native.state())


@pytest.mark.intrusive
def test_native_04_clear_data_alert(native, bridge, web):
    """清除浏览数据确认框：文案正确，点取消关闭，前台复原。"""
    native.resize(900, 800)
    _open_tab(bridge, web, "04")

    before = _require_background(native)
    with native.focus():
        try:
            native.open_overflow_menu()
            native.activate_menu_item(2)  # 第 2 项：清除浏览数据
            wait_for(
                lambda: native.peek_has_button("取消"),
                timeout=15,
                message="清数据确认框没有出现",
            )
            assert "清除浏览数据" in native.menu_labels(), "确认框文案不对"

            assert native.peek_click_button("取消")
            wait_for(
                lambda: not native.peek_has_button("取消"),
                timeout=10,
                message="确认框没有关闭",
            )
            assert "清除浏览数据" not in native.menu_labels()
        finally:
            native.close_panels()
    _assert_front_restored(before, native.state())


@pytest.mark.intrusive
def test_native_05_open_file_panel(native, bridge, web):
    """文件面板选本地 HTML：打开为兼容引擎 tab，前台复原。"""
    native.resize(900, 800)
    _open_tab(bridge, web, "05")
    open_dir = Path(native.instance["data_root"]) / "uitest-open"
    open_dir.mkdir(parents=True, exist_ok=True)
    target = open_dir / "local.html"
    shutil.copy(web["root"] / "local.html", target)

    before = _require_background(native)
    with native.focus():
        try:
            native.open_file_panel()
            native.choose_file_in_panel(target.name)
            tab = wait_for(
                lambda: next(
                    (t for t in bridge.state()["browser"]["tabs"]
                     if t["url"].startswith("file://")
                     and t["url"].endswith(target.name)
                     and not t["loading"]),
                    None,
                ),
                timeout=30,
                message="文件面板没有打开本地文件",
            )
            assert tab["engine"] == "compat"
        finally:
            native.close_panels()
    _assert_front_restored(before, native.state())


@pytest.mark.intrusive
@pytest.mark.regress
def test_native_06_page_fullscreen(native, bridge, web):
    """页面 HTML5 全屏：进原生全屏 Space，真实 Esc 退出并回原尺寸（087/088 回归）。

    全屏触发走 CDP（Playwright 点击带 user gesture，不动真实鼠标）；退出必须用真实
    Esc —— 键盘由 CEF 的 OnPreKeyEvent 消费，CDP 合成键进不到那一层。全屏后窗口在 AX
    里不可见（窗口 id 还会变），agent-desktop / Peekaboo 的按窗口 press 都会被拒，只能
    用 Peekaboo `--foreground` 给最前台 App 发全局按键。
    """
    native.resize(1379, 870)
    url = web["url"]("fullscreen.html")
    bridge.open_url(url, engine="cef")
    tab = wait_tab_loaded(bridge, url, timeout=30)
    assert tab["engine"] == "cef", tab
    before = bridge.state()["window"]

    script = CEF_FULLSCREEN_SCRIPT
    trigger = subprocess.run(
        ["node", str(script), bridge.slug, url],
        capture_output=True, text=True, timeout=90,
    )
    assert trigger.returncode == 0, f"页面全屏触发失败：{trigger.stderr.strip()}"
    result = json.loads(trigger.stdout.strip().splitlines()[-1])
    assert result["fs"] is True, result
    assert result["title"] == "FS ON", result

    def fullscreen_window() -> bool:
        state = bridge.state()
        window = state.get("window") or {}
        return (
            abs(float(window.get("content_width", 0)) - float(state["screen_width"])) <= 2
            and abs(float(window.get("content_height", 0)) - float(state["screen_height"])) <= 2
        )

    wait_for(fullscreen_window, timeout=20, message="窗口没有进入全屏 Space")
    try:
        wait_for(
            lambda: bridge.state().get("frontmost") == native.bundle_id,
            timeout=10,
            message="全屏后测试实例不在前台，无法发全局 Esc",
        )
        native.press_foreground("escape")
        wait_for(
            lambda: (
                abs(float(bridge.state()["window"]["content_width"])
                    - float(before["content_width"])) <= 2
                and abs(float(bridge.state()["window"]["content_height"])
                        - float(before["content_height"])) <= 2
            ),
            timeout=20,
            message="Esc 没有退出全屏 Space",
        )
        wait_for(
            lambda: (browser_tab_by_url(bridge.state(), url) or {}).get("title") == "FS OFF",
            timeout=10,
            message="页面仍停在 fullscreenElement（Esc 没到可见页）",
        )
    finally:
        # 失败也把实例带回普通 Space：关页路径会显式退出整页全屏。
        if fullscreen_window():
            try:
                bridge.call("close_all_tabs")
                wait_for(lambda: not fullscreen_window(), timeout=20,
                         message="清理后仍在全屏 Space")
            except Exception as exc:  # noqa: BLE001
                print(f"warning: 全屏清理失败（实例可能留在全屏 Space）：{exc}", file=sys.stderr)


@pytest.mark.intrusive
def test_native_07_prompt_history(native, bridge):
    """输入框 ↑ 召回刚发出的那条；↓ 回到空草稿（键盘投递需要前台）。"""
    native.resize(1379, 870)
    bridge.call("close_all_tabs")
    time.sleep(0.6)

    # 复用真实旅程的发送动作：草稿在 sendDraft 里同步落历史，不等后端回复。
    from test_journeys import _send

    marker = f"UITEST_HISTORY_{uuid.uuid4().hex[:8]}"
    _send(native, marker)

    def input_value() -> str:
        return native.wait_native("chat.input").get("value") or ""

    # 等 sendDraft 真的跑完（草稿清空 = 历史已落盘），再清一次兜住失败恢复。
    wait_for(lambda: not input_value(), timeout=10, message="发送后草稿没有清空")
    native.clear_native("chat.input")
    element = native.wait_native("chat.input")
    native.agent("focus", element["ref_id"])

    with native.focus():
        native.activate()

        native._peek_press("up")
        recalled = wait_for(input_value, timeout=10, message="↑ 没有召回发送历史")
        assert recalled == marker, f"↑ 召回的不是刚发的文字：{recalled!r}"

        native._peek_press("down")
        wait_for(lambda: not input_value(), timeout=10, message="↓ 没有回到空草稿")

    native.clear_native("chat.input")


@pytest.mark.intrusive
def test_native_08_close_reopen(native, bridge, web):
    """红 X 关窗后点 Dock 唤回主窗口（092）：有 CEF 停车窗也不丢，且不双开。"""
    _prepare_parking_window(native, bridge, web, "08")

    with native.focus():
        native.activate()
        for round_index in range(2):
            native.click_traffic_light("Close")
            wait_for(
                lambda: _main_window_closed(native),
                timeout=10,
                message=f"第 {round_index + 1} 轮：红 X 没有关闭主窗口",
            )
            native.click_dock_icon()
            state = wait_for(
                lambda: (s := native.main_window_state()) and s["visible"] and not s["minimized"] and s,
                timeout=10,
                message=f"第 {round_index + 1} 轮：reopen 没有唤回主窗口",
            )
            assert state["visible"] and not state["minimized"], state

            # 窗口已可见时再发一次：SwiftUI 与 delegate 各拉一只手的旧病不能回来（038）
            native.click_dock_icon()
            time.sleep(0.8)
            assert len(native.main_windows()) == 1, f"出现多个主窗口：{native.main_windows()}"

        # 唤回后的窗口红绿灯仍然可用：黄灯能最小化、reopen 能恢复、红灯还能关
        native.click_traffic_light("Minimize")
        wait_for(
            lambda: _main_window_minimized(native),
            timeout=10,
            message="唤回后黄灯不能最小化",
        )
        native.click_dock_icon()
        state = wait_for(
            native.main_window_state,
            timeout=10,
            message="唤回后最小化再 reopen 不恢复",
        )
        assert state["visible"] and not state["minimized"], state

        native.click_traffic_light("Close")
        wait_for(
            lambda: _main_window_closed(native),
            timeout=10,
            message="唤回后红灯不能关闭",
        )
        # 收尾把窗口叫回来，别把关闭状态留给下一条用例
        native.click_dock_icon()
        wait_for(native.main_window_state, timeout=10, message="收尾 reopen 没有唤回主窗口")


@pytest.mark.intrusive
def test_native_09_minimize_reopen(native, bridge, web):
    """黄灯最小化后点 Dock 唤回（092）：1×1 停车窗不挡住 deminiaturize。"""
    _prepare_parking_window(native, bridge, web, "09")

    with native.focus():
        native.activate()
        native.click_traffic_light("Minimize")
        wait_for(
            lambda: _main_window_minimized(native),
            timeout=10,
            message="黄灯没有最小化主窗口",
        )
        native.click_dock_icon()
        state = wait_for(
            native.main_window_state,
            timeout=10,
            message="最小化后 reopen 没有唤回主窗口",
        )
        assert state["visible"] and not state["minimized"], state
        assert len(native.main_windows()) == 1, f"出现多个主窗口：{native.main_windows()}"


@pytest.mark.intrusive
@pytest.mark.regress
def test_native_10_native_fullscreen_roundtrip(native, bridge, web):
    """绿钮进原生全屏，菜单退出回原尺寸；全程有 CEF 停车窗（092 现场）。"""
    _prepare_parking_window(native, bridge, web, "10")

    def fullscreen() -> bool:
        state = bridge.state()
        window = state.get("window") or {}
        return (
            abs(float(window.get("content_width", 0)) - float(state["screen_width"])) <= 2
            and abs(float(window.get("content_height", 0)) - float(state["screen_height"])) <= 2
        )

    def restored(before: dict) -> bool:
        window = bridge.state().get("window") or {}
        return (
            abs(float(window.get("content_width", 0)) - float(before["content_width"])) <= 2
            and abs(float(window.get("content_height", 0)) - float(before["content_height"])) <= 2
        )

    with native.focus():
        native.activate()
        before = bridge.state()["window"]
        native.click_traffic_light("Full Screen")
        try:
            wait_for(fullscreen, timeout=20, message="绿钮没有进入原生全屏")
            # Esc / ctrl+cmd+f 会被 CEF 吃掉；退出全屏只能走菜单「显示 > 退出全屏幕」
            wait_for(
                lambda: bridge.state().get("frontmost") == native.bundle_id,
                timeout=10,
                message="全屏后测试实例不在前台，无法点菜单",
            )
            native.exit_native_fullscreen()
            wait_for(lambda: restored(before), timeout=20, message="菜单没有退出原生全屏")
        finally:
            if fullscreen():
                try:
                    native.exit_native_fullscreen()
                    wait_for(
                        lambda: not fullscreen(),
                        timeout=10,
                        message="清理后仍在原生全屏",
                    )
                except Exception as exc:  # noqa: BLE001
                    print(
                        f"warning: 原生全屏清理失败（实例可能留在全屏 Space）：{exc}",
                        file=sys.stderr,
                    )

        assert len(native.main_windows()) == 1, f"出现多个主窗口：{native.main_windows()}"
        wait_for(
            lambda: len(native.main_windows()) == 1,
            timeout=10,
            message="原生全屏往返后主窗数量不对",
        )
        assert native.parking_window_visible(), "原生全屏往返后 CEF 停车窗不见了"
