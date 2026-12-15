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


def _enabled(native: NativeDriver, native_id: str) -> bool:
    element = native.wait_native(native_id)
    payload = native.agent("is", "--property", "enabled", element["ref_id"])
    data = payload.get("data")
    value = data.get("result", data.get("enabled")) if isinstance(data, dict) else data
    return bool(value)


def _expand_extras(native: NativeDriver) -> None:
    """输入栏默认收起「更多操作」；完全信任 / 无痕 / 附件按钮在展开行里。"""
    try:
        native.find_button("chat.trust")
        return
    except NativeError:
        pass
    native.click_button_retry("chat.expand")
    native.wait_native("chat.trust", timeout=10)


def test_input_trust_confirm(native, bridge):
    """完全信任：取消不改状态；确认后开启；再点一次直接关闭。"""
    native.resize(1379, 870)
    try:
        if _chat(bridge).get("full_trust"):
            _expand_extras(native)
            native.click_button_retry("chat.trust")
            wait_for(lambda: _chat(bridge).get("full_trust") is False,
                     timeout=10, message="收尾没有关掉完全信任")

        # 取消：弹确认框，状态不变
        _expand_extras(native)
        native.click_button_retry("chat.trust")
        native.click_named_button("取消", surface="sheet")
        time.sleep(0.3)
        assert _chat(bridge).get("full_trust") is False, "点取消后完全信任被打开了"

        # 确认：开启
        _expand_extras(native)
        native.click_button_retry("chat.trust")
        native.click_named_button("开启完全信任", surface="sheet")
        wait_for(lambda: _chat(bridge).get("full_trust") is True,
                 timeout=10, message="确认后完全信任没有打开")

        # 开态再点即关（不再弹确认）
        _expand_extras(native)
        native.click_button_retry("chat.trust")
        wait_for(lambda: _chat(bridge).get("full_trust") is False,
                 timeout=10, message="开态再点没有关闭完全信任")
    finally:
        if _chat(bridge).get("full_trust"):
            _expand_extras(native)
            native.click_button_retry("chat.trust")
            wait_for(lambda: _chat(bridge).get("full_trust") is False,
                     timeout=10, message="收尾没有关掉完全信任")


def test_input_ephemeral_toggle(native, bridge):
    """空白会话开无痕 → 待生效 → 再点取消；状态以桥 chat.ephemeral 为准。"""
    native.resize(1379, 870)
    if _chat(bridge).get("conversation_id"):
        native.click_button_retry("conversation.new")
        wait_for(lambda: not _chat(bridge).get("conversation_id"),
                 timeout=10, message="没有切到空白会话")
    if _chat(bridge).get("ephemeral"):
        _expand_extras(native)
        native.click_button_retry("chat.ephemeral")
        wait_for(lambda: _chat(bridge).get("ephemeral") is False,
                 timeout=10, message="收尾没有关掉无痕")

    _expand_extras(native)
    native.click_button_retry("chat.ephemeral")
    wait_for(lambda: _chat(bridge).get("ephemeral") is True,
             timeout=10, message="无痕没有进入待生效")
    _expand_extras(native)
    native.click_button_retry("chat.ephemeral")
    wait_for(lambda: _chat(bridge).get("ephemeral") is False,
             timeout=10, message="再点没有取消无痕")


def test_input_attachments_tray(native, bridge):
    """桥注入两张草稿图：托盘出现、只发图也能发；清空后托盘消失、发送禁用。"""
    native.resize(1379, 870)
    native.clear_native("chat.input")
    try:
        bridge.set_draft_attachments(True)
        wait_for(lambda: _chat(bridge).get("draft_attachments") == 2,
                 timeout=10, message="桥注入后草稿图不是 2 张")
        wait_for(
            lambda: {"attachment.cell.0", "attachment.cell.1"}
            <= set((bridge.state().get("layout") or {}).keys()),
            timeout=10, message="附件托盘没有渲染出两张缩略图",
        )
        wait_for(lambda: _enabled(native, "chat.send") is True,
                 timeout=10, message="只有附件时发送键应可用")

        native.click_button_retry("chat.attachments.clear")
        wait_for(lambda: _chat(bridge).get("draft_attachments") == 0,
                 timeout=10, message="点清空后草稿图没有清掉")
        _wait_gone(native, "chat.attachments.clear")
        wait_for(lambda: _enabled(native, "chat.send") is False,
                 timeout=10, message="既有附件已清空、输入又为空，发送键应禁用")
    finally:
        bridge.set_draft_attachments(False)


def test_input_send_disabled(native, bridge):
    """发送键跟随草稿：空输入禁用、输入后可发、再清空又禁用（不真发送）。"""
    native.resize(1379, 870)
    native.clear_native("chat.input")
    wait_for(lambda: _enabled(native, "chat.send") is False,
             timeout=10, message="空输入时发送键应禁用")

    native.type_native("chat.input", "UITEST_SEND_GATE")
    wait_for(lambda: _enabled(native, "chat.send") is True,
             timeout=10, message="输入文字后发送键应可用")

    native.clear_native("chat.input")
    wait_for(lambda: _enabled(native, "chat.send") is False,
             timeout=10, message="清空输入后发送键应重新禁用")


@pytest.mark.intrusive("Enter vs Shift+Enter（物理键盘）")
@pytest.mark.skipif(not REMOTE, reason="需要真实后端（--ship / --regress）")
def test_input_enter_send_and_newline(native, bridge, api):
    """Shift+Enter 换行不发送；Enter 真正落一条 user 消息（真实键盘，需前台）。"""
    native.resize(1379, 870)
    if _chat(bridge).get("conversation_id"):
        native.click_button_retry("conversation.new")
        wait_for(lambda: not _chat(bridge).get("conversation_id"),
                 timeout=10, message="没有切到空白会话")
    native.clear_native("chat.input")
    native.type_native("chat.input", "UITEST_ENTER")
    element = native.wait_native("chat.input")
    native.agent("focus", element["ref_id"])

    with native.focus():
        native.activate()
        native._peek_press("shift+return")
        wait_for(
            lambda: "\n" in (native.wait_native("chat.input").get("value") or ""),
            timeout=10, message="Shift+Enter 没有在输入框换行",
        )
        assert not _chat(bridge).get("streaming"), "Shift+Enter 不应触发发送"

        native._peek_press("return")
        wait_for(lambda: _chat(bridge).get("conversation_id"),
                 timeout=20, message="Enter 没有发送消息")
        api.wait_text(_chat(bridge)["conversation_id"], "UITEST_ENTER",
                      role="user", timeout=20)
        if _chat(bridge).get("streaming"):
            native.click_button_retry("chat.stop")
        wait_for(
            lambda: not _chat(bridge).get("streaming") and not _chat(bridge).get("turn_active"),
            timeout=30, message="停止后轮次还没结束",
        )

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
