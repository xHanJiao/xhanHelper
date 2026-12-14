"""B8 可访问性底线：图标控件有 label/role、Esc 能关浮层、极端字号不裁切。

不做完整 VoiceOver 朗读，也不按坐标点：所有断言只认 identifier / AX role+label /
桥布局几何。
"""

from __future__ import annotations

import time

import pytest

from uitest.drivers.bridge_client import wait_for
from uitest.drivers.native import NativeDriver, NativeError
from uitest.targets.xhan_helper import fixtures
from uitest.targets.xhan_helper.fake_ark import make_png

pytestmark = pytest.mark.regress

TOPBAR = [
    "topbar.sidebar",
    "topbar.open-browser",
    "topbar.open-账单",
    "topbar.open-书架",
    "topbar.open-灵阅",
    "topbar.open-文档",
    "topbar.open-图片",
    "topbar.settings",
    "topbar.color-scheme",
]


def _label(match: dict) -> str:
    return str(match.get("name") or match.get("value") or match.get("title") or "")


def _layout(state: dict, key: str) -> dict:
    value = (state.get("layout") or {}).get(key)
    assert value, f"布局探针缺 {key}：{state.get('layout')}"
    return {k: float(value[k]) for k in ("x", "y", "width", "height")}


def _max_x(rect: dict) -> float:
    return rect["x"] + rect["width"]


def _document(auth) -> dict:
    try:
        conn = fixtures.connect()
    except fixtures.FixtureGuardError as exc:
        pytest.skip(str(exc))
    try:
        return fixtures.seed_documents(
            conn, auth["user_id"], finished=1, internal=0, trash=0
        )[0]
    finally:
        conn.close()


def _open_list(native: NativeDriver, open_panel, panel: str) -> None:
    open_panel(panel)
    native.click_radio("列表")


def test_icon_controls_have_labels(native, bridge, api, auth, open_panel, slug):
    """关键图标控件都必须有 role + 非空 label（顶栏 / 图片删除 / 卡片更多 / 书架卡）。"""
    for native_id in TOPBAR:
        button = native.find_button(native_id)
        assert _label(button), f"{native_id} 没有 label：{button}"

    image_id = api.upload_image(make_png(333, 251))
    open_panel("图片")
    native.wait_native(f"image.tile.{image_id}", timeout=20)
    delete = native.find_button(f"image.delete.{image_id}")
    assert _label(delete), f"图片删除按钮没有 label：{delete}"

    doc = _document(auth)
    _open_list(native, open_panel, "文档")
    native.wait_native(f"document.row.{doc['id']}", timeout=30)
    payload = native.agent(
        "find", "--window-id", native.main_window_id(),
        "--role", "menubutton", "--name", "更多操作", "--limit", "0",
    )
    menus = (payload.get("data") or {}).get("matches") or []
    assert menus, "文档卡片没有「更多操作」menubutton"
    assert _label(menus[0]) == "更多操作"

    books = fixtures.seed_books(slug)
    try:
        open_panel("书架")
        row = native.wait_native(f"book.row.{books[0]['id']}", timeout=30)
        assert _label(row), f"书架卡没有 label：{row}"
    finally:
        fixtures.cleanup_books(slug)


@pytest.mark.intrusive("真实 Esc 关闭灯箱（浮层焦点在 WebView）")
def test_image_lightbox_escape_closes(native, bridge, api, open_panel):
    """灯箱打开后 Esc 必须能关（纯键盘退出浮层）。"""
    image_id = api.upload_image(make_png(301, 221))
    open_panel("图片")
    native.wait_native(f"image.tile.{image_id}", timeout=20)

    try:
        with native.focus():
            native.activate()
            native.click_native(f"image.open.{image_id}")
            native.wait_native("image.lightbox.close", timeout=20)
            native._peek_press("escape")
            deadline = time.time() + 10
            while time.time() < deadline:
                try:
                    native.find_native("image.lightbox.close")
                except NativeError:
                    return
                time.sleep(0.3)
            raise AssertionError("Esc 没有关闭图片灯箱")
    finally:
        try:
            native.click_button("image.lightbox.close")
        except NativeError:
            pass


@pytest.mark.intrusive("真实 Esc/Return 驱动确认框")
def test_confirm_sheet_buttons_and_escape(native, bridge, api, open_panel):
    """被引用图的删除确认：两个按钮都有 label，Esc 取消且图保留。"""
    image_id = api.upload_image(make_png(311, 231))
    try:
        conn = fixtures.connect()
    except fixtures.FixtureGuardError as exc:
        pytest.skip(str(exc))
    try:
        conn.execute("UPDATE image_assets SET referenced = 1 WHERE id = ?", (image_id,))
        conn.commit()
    finally:
        conn.close()

    open_panel("图片")
    native.wait_native(f"image.tile.{image_id}", timeout=20)

    try:
        with native.focus():
            native.activate()
            native.click_button_retry(f"image.delete.{image_id}")

            for name in ("取消", "删除"):
                payload = native.agent(
                    "find", "--window-id", native.main_window_id(), "--role", "button",
                    "--name", name, "--exact", "--surface", "sheet", "--limit", "0",
                )
                matches = (payload.get("data") or {}).get("matches") or []
                assert matches, f"确认框里没有 {name} 按钮"
                assert _label(matches[0]), f"确认框 {name} 按钮没有 label"

            native.press_escape_foreground()
            deadline = time.time() + 10
            while time.time() < deadline:
                payload = native.agent(
                    "find", "--window-id", native.main_window_id(), "--role", "button",
                    "--name", "取消", "--exact", "--surface", "sheet", "--limit", "0",
                )
                if not ((payload.get("data") or {}).get("matches") or []):
                    break
                time.sleep(0.3)
            else:
                raise AssertionError("Esc 没有关闭删除确认框")
            native.wait_native(f"image.tile.{image_id}", timeout=10)
    finally:
        try:
            native.click_named_button("取消", surface="sheet", timeout=2)
        except NativeError:
            pass


def _set_scale(native: NativeDriver, bridge, target: float) -> None:
    for _ in range(20):
        scale = float(bridge.state().get("font_scale") or 0)
        if abs(scale - target) < 0.001:
            return
        native._peek_press("cmd+=" if scale < target else "cmd+-")
        time.sleep(0.12)
    raise AssertionError(f"字号没有调到 {target}（当前 {bridge.state().get('font_scale')}）")


def _composer_height(bridge) -> float:
    layout = bridge.state().get("layout") or {}
    return float((layout.get("composer.input") or {}).get("height") or 0)


@pytest.mark.intrusive("⌘=/⌘- 调字号；等 set_font_scale 桥命令后移 safe")
def test_font_scale_extremes_do_not_clip(native, bridge):
    """70% / 150% 档：输入栏高度随字号变化，且仍在窗内、发送键还在。"""
    native.resize(1180, 800)
    with native.focus():
        native.activate()
        try:
            _set_scale(native, bridge, 0.7)
            small = _composer_height(bridge)
            assert small > 0, "布局探针没有 composer.input"

            _set_scale(native, bridge, 1.5)
            wait_for(
                lambda: _composer_height(bridge) > small + 8,
                timeout=10,
                message="150% 字号下输入栏没有变高",
            )
            state = bridge.state()
            window = state["window"]
            composer = _layout(state, "composer.input")
            assert composer["x"] >= -1
            assert _max_x(composer) <= float(window["content_width"]) + 2
            assert composer["y"] + composer["height"] <= float(window["content_height"]) + 2
            native.find_button("chat.send")
        finally:
            try:
                _set_scale(native, bridge, 1.0)
            except Exception as exc:  # noqa: BLE001 — 收尾失败不掩盖原断言
                print(f"warning: 收尾恢复字号失败：{exc}")
