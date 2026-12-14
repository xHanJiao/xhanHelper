"""B8 视觉/主题结构底线：浅/深色各页截图留证；窄窗+长标题+大字号不横向溢出。

不存像素 golden：截图只作为失败/人工复核证据，断言仍走桥 appearance、AX 行与布局探针。
"""

from __future__ import annotations

import os
import time
from pathlib import Path

import pytest

from uitest.drivers.bridge_client import wait_for
from uitest.drivers.native import NativeDriver
from uitest.targets.xhan_helper import fixtures

pytestmark = pytest.mark.regress

OUT = Path(os.environ.get("XHAN_UITEST_OUT", ""))


def _appearance(bridge) -> str:
    return str(bridge.state().get("appearance") or "")


def _layout(state: dict, key: str) -> dict:
    value = (state.get("layout") or {}).get(key)
    assert value, f"布局探针缺 {key}：{state.get('layout')}"
    return {k: float(value[k]) for k in ("x", "y", "width", "height")}


def _max_x(rect: dict) -> float:
    return rect["x"] + rect["width"]


def _set_appearance(native: NativeDriver, bridge, target: str) -> None:
    for _ in range(4):
        if _appearance(bridge) == target:
            return
        before = _appearance(bridge)
        native.click_button_retry("topbar.color-scheme")
        wait_for(
            lambda: _appearance(bridge) != before,
            timeout=10,
            message=f"顶栏深浅色没有从 {before} 切走",
        )
    assert _appearance(bridge) == target, f"外观没有切到 {target}：{_appearance(bridge)}"


def _shot(native: NativeDriver, name: str) -> Path:
    path = OUT / "visual" / f"{name}.png"
    path.parent.mkdir(parents=True, exist_ok=True)
    payload = native.agent("screenshot", str(path), "--window-id", native.main_window_id())
    assert payload.get("ok"), f"截图失败：{payload.get('error')}"
    assert path.is_file() and path.stat().st_size > 20_000, f"截图太小：{path}"
    return path


def _seed_doc(auth) -> dict:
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


@pytest.mark.slow
def test_theme_screens_render(native, bridge, auth, open_panel, open_home):
    """浅/深色下首页、聊天、文档列表都能渲染，并各留一张截图证据。"""
    doc = _seed_doc(auth)
    native.resize(1180, 800)
    try:
        for mode in ("light", "dark"):
            _set_appearance(native, bridge, mode)

            open_home()
            native.wait_native("home.card.文档", timeout=20)
            _shot(native, f"{mode}-home")
            bridge.set_pip(False)
            time.sleep(0.3)

            open_panel("文档")
            native.click_radio("列表")
            native.wait_native(f"document.row.{doc['id']}", timeout=30)
            _shot(native, f"{mode}-documents")

            bridge.set_pip(False)
            native.wait_native("chat.input", timeout=10)
            native.find_button("chat.send")
            _shot(native, f"{mode}-chat")
            assert _appearance(bridge) == mode
    finally:
        try:
            bridge.set_pip(False)
            _set_appearance(native, bridge, "light")
        except Exception as exc:  # noqa: BLE001 — 收尾失败不掩盖断言
            print(f"warning: 还原主题失败：{exc}")


@pytest.mark.intrusive("⌘= 调字号；等 set_font_scale 桥命令")
def test_narrow_long_title_large_font_no_overflow(native, bridge, auth, open_panel):
    """窄窗 + 超长标题 + 150% 字号：卡片/顶栏/输入栏都留在窗内，标题不横向溢出。"""
    doc = _seed_doc(auth)
    try:
        conn = fixtures.connect()
    except fixtures.FixtureGuardError as exc:
        pytest.skip(str(exc))
    try:
        long_title = "UITEST-超长标题-" + "很长的文档标题" * 12
        conn.execute("UPDATE documents SET title = ? WHERE id = ?", (long_title, doc["id"]))
        conn.commit()
    finally:
        conn.close()

    def restore_scale() -> None:
        for _ in range(20):
            if abs(float(bridge.state().get("font_scale") or 0) - 1.0) < 0.001:
                return
            native._peek_press("cmd+-")
            time.sleep(0.12)

    native.resize(822, 800)
    try:
        with native.focus():
            native.activate()
            for _ in range(20):
                if abs(float(bridge.state().get("font_scale") or 0) - 1.5) < 0.001:
                    break
                native._peek_press("cmd+=")
                time.sleep(0.12)
            assert abs(float(bridge.state().get("font_scale") or 0) - 1.5) < 0.001

            open_panel("文档")
            native.click_radio("列表")
            native.wait_native(f"document.row.{doc['id']}", timeout=30)

            state = bridge.state()
            window = state["window"]
            content_w = float(window["content_width"])
            sidebar = _layout(state, "right_sidebar")
            middle = _layout(state, "middle_card")
            trailing = _layout(state, "topbar_trailing_buttons")
            composer = _layout(state, "composer.input")
            row = native.bounds(f"document.row.{doc['id']}")

            assert row["width"] > 0 and row["height"] > 0
            assert row["x"] >= sidebar["x"] - 1, f"标题左缘出右栏：{row} vs {sidebar}"
            # AX 的 Text bounds 是未截断的固有宽度；SwiftUI 会按卡片宽换行+省略号，
            # 不能拿它当视觉溢出判据（截图里标题确实在卡内）。容器几何见下面几条。
            assert _max_x(sidebar) <= content_w + 2, f"右栏出窗：{sidebar} vs {content_w}"
            assert _max_x(middle) <= sidebar["x"] + 1, f"中栏压到右栏：{middle} vs {sidebar}"
            margin = float(state["layout_constants"]["degrade_margin"])
            assert trailing["x"] >= _max_x(middle) + margin - 1, (
                f"顶栏按钮压进中栏：{trailing} vs {middle}+{margin}"
            )
            assert _max_x(composer) <= content_w + 2, f"输入栏出窗：{composer} vs {content_w}"
    finally:
        try:
            with native.focus():
                native.activate()
                restore_scale()
        except Exception as exc:  # noqa: BLE001 — 收尾失败不掩盖原断言
            print(f"warning: 收尾恢复字号失败：{exc}")
        try:
            native.resize(1180, 800)
        except Exception as exc:  # noqa: BLE001
            print(f"warning: 收尾恢复窗口失败：{exc}")
