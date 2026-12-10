"""输入栏：计划模式、全屏输入草稿同步、流式中停止。"""

from __future__ import annotations

import os
import time

import pytest

from uitest.drivers.bridge_client import wait_for
from uitest.drivers.native import NativeDriver, NativeError

REMOTE = os.environ.get("XHAN_UITEST_REMOTE_SERVER") == "1"


def _chat(bridge) -> dict:
    return bridge.state().get("chat") or {}


def _wait_mode(bridge, mode: str, timeout: float = 10) -> None:
    wait_for(
        lambda: _chat(bridge).get("mode") == mode,
        timeout=timeout,
        message=f"聊天模式没有切到 {mode}（当前 {_chat(bridge).get('mode')!r}）",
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


def test_input_mode_toggle(native, bridge):
    """计划模式胶囊：点一下切 plan、再点回 work，状态以桥为准。"""
    native.resize(1379, 870)
    if _chat(bridge).get("mode") == "plan":
        native.click_button_retry("chat.mode")
        _wait_mode(bridge, "work")

    native.click_button_retry("chat.mode")
    _wait_mode(bridge, "plan")
    native.click_button_retry("chat.mode")
    _wait_mode(bridge, "work")


def test_input_expanded_composer(native, bridge):
    """全屏输入：打开、写草稿、收起后草稿留在普通输入框。"""
    native.resize(1379, 870)
    native.clear_native("chat.input")
    native.click_button_retry("chat.fullscreen")
    native.wait_native("chat.composer.expanded", timeout=10)

    native.type_native("chat.composer.expanded", "UITEST_DRAFT")
    native.click_native("chat.composer.close")
    _wait_gone(native, "chat.composer.expanded")

    value = native.wait_native("chat.input").get("value") or ""
    assert value == "UITEST_DRAFT", f"全屏输入草稿没有同步回输入框：{value!r}"
    native.clear_native("chat.input")


@pytest.mark.regress
@pytest.mark.skipif(not REMOTE, reason="停止生成需要真实后端/LLM（--ship / --regress）")
def test_input_stop_generation(native, bridge):
    """流式中点停止键：后端还在生成时 UI 能立刻停下（流式状态转 false）。"""
    from test_journeys import _send

    native.resize(1379, 870)
    if _chat(bridge).get("mode") == "plan":
        native.click_button_retry("chat.mode")
        _wait_mode(bridge, "work")

    _send(native, "不要调用任何工具，直接写一篇 3000 字的长文，主题是「春天的雨」，现在开始。")
    wait_for(
        lambda: _chat(bridge).get("streaming") is True,
        timeout=30,
        message="没有进入流式状态，无法验证停止键",
    )
    native.click_button_retry("chat.stop")
    wait_for(
        lambda: _chat(bridge).get("streaming") is False,
        timeout=30,
        message="点停止后仍在流式",
    )
    time.sleep(0.5)
    native.clear_native("chat.input")
