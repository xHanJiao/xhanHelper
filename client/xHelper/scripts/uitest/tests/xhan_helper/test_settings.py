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


def test_settings_appearance_persists(native, bridge):
    """后台打开设置窗（加载/关闭不抢前台）→ 深色持久化；顶栏深浅色按钮切换往返；恢复跟随系统。"""
    native.resize(1180, 800)
    front_before = native.ensure_user_front()["frontmost"]
    assert front_before != native.bundle_id, "测试实例在前台，无法验证后台打开设置"

    settings = _settings_window(native)
    wait_for(
        lambda: native.agent(
            "find", "--window-id", settings["id"],
            "--role", "statictext", "--name", "提示音",
        )["ok"],
        timeout=15,
        message="设置窗没有加载出内容",
    )
    assert native.state()["frontmost"] == front_before, "打开设置抢了前台"

    native.click_radio("深色", window_id=settings["id"])
    wait_for(lambda: _appearance(bridge) == "dark", timeout=10, message="外观没有切到深色")
    _close_settings(native, settings["id"])
    assert native.state()["frontmost"] == front_before, "关闭设置抢了前台"

    settings = _settings_window(native)
    wait_for(lambda: _appearance(bridge) == "dark", timeout=10, message="重开设置后深色没有保留")
    _close_settings(native, settings["id"])

    # 顶栏深浅色按钮（原 test_topbar_color_scheme_toggle）：两次点击回到深色。
    native.click_button_retry("topbar.color-scheme")
    wait_for(lambda: _appearance(bridge) != "dark", timeout=10, message="第一次点击没有切换外观")
    native.click_button_retry("topbar.color-scheme")
    wait_for(lambda: _appearance(bridge) == "dark", timeout=10, message="第二次点击没有回到原外观")

    settings = _settings_window(native)
    native.click_radio("跟随系统", window_id=settings["id"])
    wait_for(lambda: _appearance(bridge) == "system", timeout=10, message="没有恢复跟随系统")
    _close_settings(native, settings["id"])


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


def test_reflection_setting_toggle_persists(native, bridge, api):
    """设置页「主动发现」开关：可见、可切换并即时持久化到服务端，关闭恢复默认。"""
    native.resize(1180, 800)
    api.put("/api/proactive/reflection", {"enabled": False})
    try:
        settings = _settings_window(native)
        wait_for(
            lambda: native.agent(
                "find", "--window-id", settings["id"],
                "--role", "statictext", "--name", "主动发现",
            )["ok"],
            timeout=15,
            message="设置窗没有加载出主动发现分区",
        )

        def find_toggle() -> dict:
            for args in (
                ["find", "--window-id", settings["id"], "--native-id", "settings.reflection.toggle", "--limit", "0"],
                ["find", "--window-id", settings["id"], "--role", "checkbox", "--name", "主动发现", "--exact", "--limit", "0"],
                ["find", "--window-id", settings["id"], "--role", "switch", "--name", "主动发现", "--exact", "--limit", "0"],
            ):
                payload = native.agent(*args)
                matches = (payload.get("data") or {}).get("matches") or []
                for match in matches:
                    if match.get("ref_id"):
                        return match
            raise NativeError("设置窗里找不到「主动发现」开关")

        wait_for(
            lambda: api.get("/api/proactive/reflection")["enabled"] is False,
            timeout=10,
            message="主动发现默认状态不是关闭",
        )
        toggle = find_toggle()
        assert native.agent("click", toggle["ref_id"]).get("ok"), "点击「主动发现」开关失败"
        wait_for(
            lambda: api.get("/api/proactive/reflection")["enabled"] is True,
            timeout=10,
            message="打开主动发现后服务端未持久化为开启",
        )
        time.sleep(0.4)
        toggle = find_toggle()
        assert native.agent("click", toggle["ref_id"]).get("ok"), "再次点击「主动发现」开关失败"
        wait_for(
            lambda: api.get("/api/proactive/reflection")["enabled"] is False,
            timeout=10,
            message="关闭主动发现后服务端未持久化为关闭",
        )
        _close_settings(native, settings["id"])
    finally:
        try:
            api.put("/api/proactive/reflection", {"enabled": False})
        except Exception as exc:  # noqa: BLE001 — 收尾失败不掩盖原失败
            print(f"warning: 收尾关闭主动发现失败：{exc}")
