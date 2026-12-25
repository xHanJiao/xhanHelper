"""本地命令授权：首页「更多」→ 工具 → sheet 增删改/更新授权；shell 确认条高危提示。"""

from __future__ import annotations

import hashlib
import json
import os
import shutil
import tempfile
import time
import uuid
from pathlib import Path

import pytest

from uitest.drivers.native import NativeDriver, NativeError


@pytest.fixture(autouse=True)
def _reset_pip(bridge):
    """首页用例靠 PiP 铺满右栏；结束后还原，别把布局泄漏给后面的套件。"""
    yield
    try:
        bridge.set_pip(False)
    except Exception as exc:  # noqa: BLE001 — 收尾失败不掩盖用例断言
        print(f"warning: 还原 PiP 失败：{exc}")


@pytest.fixture(autouse=True)
def _clean_authorization_file(native):
    """测试实例的授权表从空态开始；失败也删掉，避免下轮空态断言被残留条目打破。"""
    root = Path(native.instance["data_root"]) / "shell"
    shutil.rmtree(root, ignore_errors=True)
    yield
    shutil.rmtree(root, ignore_errors=True)


@pytest.fixture(autouse=True)
def _cleanup_modal(native):
    """失败也关掉编辑 / 授权 sheet、确认条与菜单，不把 app-modal 留给下一条。"""
    yield
    try:
        native.click_button("shellConfirm.reject")
    except NativeError:
        pass
    for name in ("取消", "关闭"):
        if not _sheet_has_button(native, name):
            continue
        try:
            native.click_named_button(name, surface="sheet", timeout=2)
        except NativeError as exc:
            print(f"warning: 关闭 sheet 按钮 {name!r} 失败：{exc}")
    try:
        native.close_menu()
    except NativeError as exc:
        print(f"warning: 关闭菜单失败：{exc}")


def _sheet_matches(native: NativeDriver, *args: str) -> list[dict]:
    payload = native.agent(
        "find", "--surface", "sheet", "--window-id", native.main_window_id(),
        "--limit", "0", *args,
    )
    return (payload.get("data") or {}).get("matches") or []


def _sheet_has_text(native: NativeDriver, text: str) -> bool:
    return any(
        text in str(match.get("name") or match.get("value") or "")
        for match in _sheet_matches(native, "--role", "statictext", "--text", text)
    )


def _wait_sheet_text(native: NativeDriver, text: str, timeout: float = 10) -> None:
    deadline = time.time() + timeout
    while time.time() < deadline:
        if _sheet_has_text(native, text):
            return
        time.sleep(0.3)
    raise AssertionError(f"sheet 里等不到文本 {text!r}（{timeout}s）")


def _wait_sheet_text_gone(native: NativeDriver, text: str, timeout: float = 10) -> None:
    deadline = time.time() + timeout
    while time.time() < deadline:
        if not _sheet_has_text(native, text):
            return
        time.sleep(0.3)
    raise AssertionError(f"sheet 里 {text!r} 过了 {timeout}s 还在")


def _sheet_has_button(native: NativeDriver, name: str) -> bool:
    return any(
        (match.get("name") or match.get("title")) == name
        for match in _sheet_matches(
            native, "--role", "button", "--name", name, "--exact"
        )
    )


def _sheet_type_field(native: NativeDriver, native_id: str, text: str) -> None:
    field = native.find_native(native_id, surface="sheet")
    ref = native.require_ref(field, f"字段 {native_id}")
    payload = native.agent("type", ref, text, "--headed")
    if not payload.get("ok"):
        raise AssertionError(f"输入到 {native_id} 失败：{payload.get('error')}")


def _open_auth_sheet(native: NativeDriver) -> None:
    more = native.find_native("home.more")
    native.click_ref(native.require_ref(more, "首页「更多」"), headed=True)
    match, snapshot = native.wait_menu_item("本地命令授权")
    native.peek_click(snapshot, match["id"])


def _wait_window_text_contains(native: NativeDriver, needle: str, timeout: float = 15) -> None:
    deadline = time.time() + timeout
    while time.time() < deadline:
        payload = native.agent(
            "find", "--window-id", native.main_window_id(),
            "--text", needle, "--limit", "0",
        )
        matches = (payload.get("data") or {}).get("matches") or []
        if any(needle in str(m.get("name") or m.get("value") or "") for m in matches):
            return
        time.sleep(0.3)
    raise AssertionError(f"主窗里等不到包含 {needle!r} 的文本（{timeout}s）")


@pytest.mark.intrusive("首页「更多」NSMenu + 系统文件输入（物理键入）")
def test_command_authorization_sheet(native, bridge, open_home):
    """「更多」→ 本地命令授权：空态 → 添加（真实键入路径/说明）→ 改文件失效 → 更新授权 → 移除 → 关闭。"""
    native.resize(1180, 800)
    open_home()
    workdir = Path(tempfile.mkdtemp(prefix="xhan-auth-uitest-"))
    tool = workdir / f"xhan-auth-{uuid.uuid4().hex[:8]}"
    tool.write_text("#!/bin/sh\necho v1\n", encoding="utf-8")
    os.chmod(tool, 0o755)
    resolved = str(tool.resolve())

    try:
        with native.focus():
            native.activate()
            _open_auth_sheet(native)

            _wait_sheet_text(native, "还没有授权任何本地命令", timeout=15)
            assert _sheet_has_text(native, "已授权命令会免确认执行"), "授权页说明没有显示"
            assert _sheet_has_button(native, "添加命令"), "空态缺少「添加命令」按钮"
            assert _sheet_has_button(native, "关闭"), "sheet 缺少关闭按钮"

            native.click_named_button("添加命令", surface="sheet")
            _wait_sheet_text(native, "添加本地命令", timeout=10)
            for button in ("选择文件…", "取消", "添加"):
                assert _sheet_has_button(native, button), f"添加命令 sheet 缺少按钮 {button!r}"

            _sheet_type_field(native, "commandAuth.path", resolved)
            _sheet_type_field(native, "commandAuth.usage", "uitest usage")
            native.click_named_button("添加", surface="sheet")
            _wait_sheet_text_gone(native, "添加本地命令")
            _wait_sheet_text(native, tool.name, timeout=10)
            _wait_sheet_text(native, "有效", timeout=10)
            config = Path(native.instance["data_root"]) / "shell" / "commands.json"
            saved = json.loads(config.read_text(encoding="utf-8"))
            assert saved["commands"][0]["path"] == resolved
            assert saved["commands"][0]["name"] == tool.name
            assert saved["commands"][0]["sha256"] == hashlib.sha256(tool.read_bytes()).hexdigest()

            # 改文件内容 → 重新打开 sheet 显示失效；点「更新授权」重算 hash 恢复有效
            tool.write_text("#!/bin/sh\necho v2\n", encoding="utf-8")
            os.chmod(tool, 0o755)
            native.click_named_button("关闭", surface="sheet")
            _wait_sheet_text_gone(native, "还没有授权任何本地命令")
            _wait_sheet_text_gone(native, "有效")
            _open_auth_sheet(native)
            _wait_sheet_text(native, tool.name, timeout=15)
            _wait_sheet_text(native, "文件已变更", timeout=10)
            native.click_named_button("更新授权", surface="sheet")
            _wait_sheet_text(native, "有效", timeout=10)
            _wait_sheet_text_gone(native, "文件已变更")
            updated = json.loads(config.read_text(encoding="utf-8"))
            assert updated["commands"][0]["sha256"] == hashlib.sha256(tool.read_bytes()).hexdigest()

            # 移除：确认框取消保留，确认后回空态
            native.click_named_button("移除", surface="sheet")
            _wait_sheet_text(native, "移除命令授权", timeout=10)
            native.click_named_button("取消", surface="sheet")
            _wait_sheet_text_gone(native, "移除命令授权")
            _wait_sheet_text(native, tool.name)
            native.click_named_button("移除", surface="sheet")
            _wait_sheet_text(native, "移除命令授权", timeout=10)
            native.click_named_button("确认移除", surface="sheet")
            _wait_sheet_text(native, "还没有授权任何本地命令", timeout=10)
            _wait_sheet_text_gone(native, tool.name)

            native.click_named_button("关闭", surface="sheet")
            _wait_sheet_text_gone(native, "还没有授权任何本地命令")
    finally:
        shutil.rmtree(workdir, ignore_errors=True)


@pytest.mark.intrusive("物理点击确认条按钮；测试桥注入 client_tool_call 驱动确认条")
def test_shell_confirmation_bar(native, bridge, open_home):
    """高危命令确认条：完整命令、可执行路径、workdir、未分析脚本提示、超时提示、允许/拒绝可用。"""
    native.resize(1379, 870)
    open_home()
    call_id = f"uitest-shell-{uuid.uuid4().hex}"
    bridge.call(
        "simulate_client_tool_call",
        call_id=call_id,
        tool_name="shell__run",
        arguments={"command": "sh missing.sh"},
        timeout_secs=30,
    )

    _wait_window_text_contains(native, "请求执行高危操作：「执行命令」", timeout=20)
    _wait_window_text_contains(native, "sh missing.sh")
    _wait_window_text_contains(native, "可执行文件：/bin/sh")
    _wait_window_text_contains(native, "工作目录：")
    _wait_window_text_contains(native, "另有 1 个脚本未纳入分析")
    _wait_window_text_contains(native, "180s 未处理自动拒绝")
    native.wait_native("shellConfirm.allow", timeout=10)
    native.wait_native("shellConfirm.reject", timeout=10)

    native.click_button_retry("shellConfirm.reject")
    deadline = time.time() + 10
    while time.time() < deadline:
        try:
            native.find_native("shellConfirm.reject")
        except NativeError:
            break
        time.sleep(0.3)
    else:
        raise AssertionError("点拒绝后确认条没有消失")
