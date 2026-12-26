"""主动任务 UI：服务端工具确认条（tool_confirm）展示与拒绝。"""

from __future__ import annotations

import time
import uuid

import pytest

from uitest.drivers.native import NativeError

pytestmark = pytest.mark.intrusive("物理点击服务端确认条；测试桥注入 tool_confirm")


def _wait_gone(native, identifier: str, timeout: float = 10) -> None:
    deadline = time.time() + timeout
    while time.time() < deadline:
        try:
            native.find_native(identifier)
        except NativeError:
            return
        time.sleep(0.3)
    raise AssertionError(f"确认条 {identifier} 点击后没有消失")


def test_server_tool_confirm_bar_renders_and_rejects(native, bridge):
    """服务端 tool_confirm 确认条：展示标题与权限段，点拒绝后消失。"""
    native.resize(1379, 870)
    # 确认条在聊天输入栏上方：必须退出 PiP（否则右栏首页铺满窗口，聊天列不可见）
    bridge.set_pip(False)
    native.wait_native("chat.input", timeout=15)
    cid = f"uitest-confirm-{uuid.uuid4().hex}"
    bridge.call(
        "simulate_tool_confirm",
        confirm_id=cid,
        title="创建主动任务「测试提醒」",
        sections=[{"heading": "何时运行", "lines": ["每天 09:00（Asia/Shanghai）"]}],
    )
    try:
        native.wait_native("proactiveConfirm.reject", timeout=15)
        native.wait_native("proactiveConfirm.accept", timeout=10)
        native.wait_text("创建主动任务「测试提醒」", timeout=10)
        native.wait_text("何时运行", timeout=10)
        native.wait_text("每天 09:00（Asia/Shanghai）", timeout=10)
        native.click_button_retry("proactiveConfirm.reject")
        _wait_gone(native, "proactiveConfirm.reject")
    finally:
        # 失败时清理残留确认条，避免影响后续用例
        if native.peek_has_identifier("proactiveConfirm.reject", timeout=1):
            try:
                native.click_button_retry("proactiveConfirm.reject")
            except Exception:
                pass
        try:
            bridge.set_pip(False)
        except Exception:
            pass
