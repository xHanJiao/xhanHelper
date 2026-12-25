"""本地命令授权：首页「更多」→ 工具 → sheet 入口、空态、添加编辑 sheet 开关。"""

from __future__ import annotations

import time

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
def _cleanup_modal(native):
    """失败也关掉编辑 / 授权 sheet 与菜单，不把 app-modal 留给下一条。"""
    yield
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


@pytest.mark.intrusive("首页「更多」NSMenu（物理点击菜单项）")
def test_command_authorization_sheet(native, bridge, open_home):
    """「更多」→ 本地命令授权：空态 → 打开添加编辑 sheet 再取消 → 关闭返回首页。"""
    native.resize(1180, 800)
    open_home()

    with native.focus():
        native.activate()
        more = native.find_native("home.more")
        native.click_ref(native.require_ref(more, "首页「更多」"), headed=True)
        match, snapshot = native.wait_menu_item("本地命令授权")
        native.peek_click(snapshot, match["id"])

    _wait_sheet_text(native, "还没有授权任何本地命令", timeout=15)
    assert _sheet_has_text(native, "已授权命令会免确认执行"), "授权页说明没有显示"
    assert _sheet_has_button(native, "添加命令"), "空态缺少「添加命令」按钮"
    assert _sheet_has_button(native, "关闭"), "sheet 缺少关闭按钮"

    native.click_named_button("添加命令", surface="sheet")
    _wait_sheet_text(native, "添加本地命令", timeout=10)
    for button in ("选择文件…", "取消", "添加"):
        assert _sheet_has_button(native, button), f"添加命令 sheet 缺少按钮 {button!r}"
    assert not _sheet_has_button(native, "移除"), "添加态不应出现移除按钮"

    native.click_named_button("取消", surface="sheet")
    _wait_sheet_text_gone(native, "添加本地命令")
    _wait_sheet_text(native, "还没有授权任何本地命令")

    native.click_named_button("关闭", surface="sheet")
    _wait_sheet_text_gone(native, "还没有授权任何本地命令")
