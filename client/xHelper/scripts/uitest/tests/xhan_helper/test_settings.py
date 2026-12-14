"""B7：设置项实际生效（顶栏深浅色、设置页外观持久化、Cmd+= / Cmd+- 字号）。

外观/字号都读桥 `state.appearance` / `state.font_scale`；字号再看 `layout.composer.input`
高度，确认输入栏跟着变、不裁切。
"""

from __future__ import annotations

import time

import pytest

from uitest.drivers.bridge_client import wait_for
from uitest.drivers.native import NativeDriver, NativeError


def _state(bridge) -> dict:
    return bridge.state()


def _appearance(bridge) -> str:
    return str(_state(bridge).get("appearance") or "")


def _font_scale(bridge) -> float:
    return float(_state(bridge).get("font_scale") or 0)


def _composer_height(bridge) -> float:
    layout = _state(bridge).get("layout") or {}
    return float((layout.get("composer.input") or {}).get("height") or 0)


def _settings_window(native: NativeDriver) -> dict:
    native.click_button_retry("topbar.settings")
    return wait_for(
        lambda: next(
            (w for w in native.windows()
             if str(w.get("title", "")).endswith("设置")
             and w.get("id") != native.main_window_id()
             and w.get("visible", True)),
            None,
        ),
        timeout=15,
        message="设置窗没有出现",
    )


def _find_in_window(native: NativeDriver, window_id: str, role: str, name: str) -> dict:
    payload = native.agent(
        "find", "--window-id", window_id, "--role", role, "--name", name,
        "--exact", "--limit", "0",
    )
    matches = (payload.get("data") or {}).get("matches") or []
    if not payload.get("ok") or not matches:
        raise NativeError(f"设置窗里找不到 {role} {name!r}：{payload.get('error')}")
    return matches[0]


def _close_settings(native: NativeDriver, window_id: str) -> None:
    close = _find_in_window(native, window_id, "button", "Close")
    native.click_ref(close["ref_id"])
    # 关闭只是隐藏：窗口仍留在 list-windows 里（visible=false），不能等它消失。
    wait_for(
        lambda: not any(
            w.get("id") == window_id and w.get("visible", True)
            for w in native.windows()
        ),
        timeout=10,
        message="设置窗没有关闭",
    )


@pytest.fixture(autouse=True)
def _cleanup_settings(native, bridge):
    """失败也关设置窗、把外观还给「跟随系统」，别把主题/窗口泄漏给下一条。"""
    yield
    try:
        for window in native.windows():
            if (str(window.get("title") or "").endswith("设置")
                    and window.get("visible", True)):
                try:
                    _close_settings(native, window["id"])
                except NativeError as exc:
                    print(f"warning: 收尾关闭设置窗失败：{exc}")
        if _appearance(bridge) != "system":
            try:
                settings = _settings_window(native)
                native.click_radio("跟随系统", window_id=settings["id"])
                wait_for(
                    lambda: _appearance(bridge) == "system",
                    timeout=10,
                    message="收尾没有恢复跟随系统",
                )
                _close_settings(native, settings["id"])
            except NativeError as exc:
                print(f"warning: 收尾恢复跟随系统失败：{exc}")
    except Exception as exc:  # noqa: BLE001 — 收尾失败不掩盖原失败
        print(f"warning: 设置收尾失败：{exc}")


@pytest.mark.intrusive("设置窗需要 key window（观察：试去掉 focus）")
def test_settings_appearance_persists(native, bridge):
    """设置页切「深色」→ 关闭重开仍是深色；最后恢复「跟随系统」。"""
    native.resize(1180, 800)
    with native.focus():
        native.activate()
        settings = _settings_window(native)
        native.click_radio("深色", window_id=settings["id"])
        wait_for(lambda: _appearance(bridge) == "dark", timeout=10, message="外观没有切到深色")
        _close_settings(native, settings["id"])

    with native.focus():
        native.activate()
        settings = _settings_window(native)
        wait_for(lambda: _appearance(bridge) == "dark", timeout=10, message="重开设置后深色没有保留")
        native.click_radio("跟随系统", window_id=settings["id"])
        wait_for(lambda: _appearance(bridge) == "system", timeout=10, message="没有恢复跟随系统")
        _close_settings(native, settings["id"])


def test_topbar_color_scheme_toggle(native, bridge):
    """顶栏深浅色按钮：每点一次在 light/dark 之间切换，两次回到起点。"""
    native.resize(1180, 800)
    before = _appearance(bridge)
    if before == "system":
        native.click_button_retry("topbar.color-scheme")
        base = wait_for(
            lambda: _appearance(bridge) if _appearance(bridge) != "system" else None,
            timeout=10,
            message="顶栏深浅色没有从跟随系统切到显式模式",
        )
    else:
        base = before

    native.click_button_retry("topbar.color-scheme")
    wait_for(lambda: _appearance(bridge) != base, timeout=10, message="第一次点击没有切换外观")
    native.click_button_retry("topbar.color-scheme")
    wait_for(lambda: _appearance(bridge) == base, timeout=10, message="第二次点击没有回到原外观")


def _set_scale(native: NativeDriver, bridge, target: float) -> None:
    for _ in range(12):
        scale = _font_scale(bridge)
        if abs(scale - target) < 0.001:
            return
        native._peek_press("cmd+=" if scale < target else "cmd+-")
        time.sleep(0.15)
    raise AssertionError(f"字号没有调到 {target}（当前 {_font_scale(bridge)}）")


@pytest.mark.intrusive("⌘=/⌘- 全局快捷键调字号")
def test_font_scale_shortcuts(native, bridge):
    """Cmd+= / Cmd+-：桥 font_scale 变、输入栏高度跟着变，回到原字号后高度复原。"""
    native.resize(1180, 800)
    with native.focus():
        native.activate()
        try:
            # 字号快捷键由 App 的 sendEvent 直接拦截，不需要输入框聚焦。
            _set_scale(native, bridge, 1.0)
            before = _font_scale(bridge)
            height_before = _composer_height(bridge)
            assert height_before > 0, "布局探针没有 composer.input"

            for _ in range(3):
                native._peek_press("cmd+=")
                time.sleep(0.2)
            wait_for(lambda: _font_scale(bridge) >= before + 0.14, timeout=10, message="Cmd+= 没有放大字号")
            height_after = _composer_height(bridge)
            assert height_after > height_before + 0.5, (
                f"字号变大后输入栏没有跟着变高：{height_before} -> {height_after}"
            )

            for _ in range(3):
                native._peek_press("cmd+-")
                time.sleep(0.2)
            wait_for(lambda: abs(_font_scale(bridge) - before) < 0.001, timeout=10, message="Cmd+- 没有回到原字号")
            height_back = _composer_height(bridge)
            assert abs(height_back - height_before) <= 1.0, (
                f"字号复原后输入栏高度没有复原：{height_before} -> {height_back}"
            )
        finally:
            try:
                _set_scale(native, bridge, 1.0)
            except Exception as exc:  # noqa: BLE001 — 收尾失败不掩盖原断言
                print(f"warning: 收尾恢复字号失败：{exc}")
