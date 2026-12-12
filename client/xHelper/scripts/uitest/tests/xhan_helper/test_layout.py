"""布局类几何回归（docs/bugs/033/014/034/025 + 右栏分隔线）。

这些用例不存 golden 坐标：期望值要么来自 bridge 暴露的 Layout 常量，要么来自同一次
运行里量到的相邻 rect（包含 / 不重叠 / 宽度跟随）。先在真实窗口里量，再做关系断言。

拖拽用例会移动真实鼠标，只在 --regress 跑。
"""

from __future__ import annotations

import time

import pytest

from uitest.drivers.bridge_client import wait_for

EPS = 1.0


def _state(bridge):
    return bridge.state()


def _sidebar(bridge):
    return _state(bridge).get("sidebar") or {}


def _layout(state, key):
    value = (state.get("layout") or {}).get(key)
    assert value, f"layout 探针缺 {key}：{state.get('layout')}"
    return {
        "x": float(value["x"]),
        "y": float(value["y"]),
        "width": float(value["width"]),
        "height": float(value["height"]),
    }


def _max_x(rect):
    return rect["x"] + rect["width"]


def _screen_point(state, rect):
    """根视图坐标（左上）→ 屏幕坐标（左上，agent-desktop 的 --from-xy 用这个）。"""
    content = state["window"]["content_rect"]
    screen_h = float(state.get("screen_height") or 0)
    assert screen_h > 0, "state 缺 screen_height"
    x = float(content["x"]) + rect["x"] + rect["width"] / 2
    y = screen_h - (float(content["y"]) + float(content["height"])) + rect["y"] + rect["height"] / 2
    return x, y


def _wait_geometry(bridge, keys, timeout=10):
    """等探针 frame 落定；返回最新 state。"""

    def check():
        st = _state(bridge)
        layout = st.get("layout") or {}
        if not all(key in layout for key in keys):
            return None
        return st

    return wait_for(check, timeout=timeout, message=f"等 layout {keys} 超时")


def _layout_signature(state, keys):
    """窗口内容尺寸 + 指定探针的矩形；探针没落时返回 None。"""
    layout = state.get("layout") or {}
    if not all(key in layout for key in keys):
        return None
    window = state.get("window") or {}
    rects = tuple(
        (
            key,
            round(float(layout[key]["x"]), 2),
            round(float(layout[key]["y"]), 2),
            round(float(layout[key]["width"]), 2),
            round(float(layout[key]["height"]), 2),
        )
        for key in keys
    )
    return (
        round(float(window.get("content_width") or 0), 2),
        round(float(window.get("content_height") or 0), 2),
        rects,
    )


def _wait_layout_stable(bridge, keys, timeout=10, interval=0.2, samples=3):
    """等窗口尺寸和探针连续 N 次读数一致。

    不能用“断言成立”当等待条件：那会把真实回归等成超时；这里只等稳定，
    稳定后再断言，回归仍然会带着具体数值失败。
    """
    deadline = time.time() + timeout
    last = None
    streak = 0
    while True:
        st = _state(bridge)
        signature = _layout_signature(st, keys)
        if signature is None:
            last, streak = None, 0
        elif signature == last:
            streak += 1
        else:
            last, streak = signature, 1
        if streak >= samples:
            return st
        if time.time() >= deadline:
            raise AssertionError(
                f"等 layout {keys} 连续 {samples} 次读数稳定超时（最后 {last}）"
            )
        time.sleep(interval)


def _wait_window_at_most(bridge, max_width, timeout=10):
    def check():
        st = _state(bridge)
        if float(st["window"]["content_width"]) > max_width:
            return None
        return st

    return wait_for(check, timeout=timeout, message=f"窗口没缩到 <= {max_width}")


def _ensure_sidebar_open(bridge):
    sidebar = _sidebar(bridge)
    if sidebar.get("pip"):
        bridge.set_pip(False)
        wait_for(lambda: not _sidebar(bridge).get("pip"), timeout=10, message="退出 PiP 超时")
    if not sidebar.get("open"):
        bridge.set_sidebar_open(True)
    wait_for(
        lambda: _sidebar(bridge).get("open") and "right_sidebar" in (_state(bridge).get("layout") or {}),
        timeout=10,
        message="右栏没有打开 / 探针没落",
    )


def _restore(bridge, before):
    """把窗口 / 侧栏 / PiP 还给上一条用例。"""
    try:
        if _sidebar(bridge).get("pip"):
            bridge.set_pip(False)
            wait_for(lambda: not _sidebar(bridge).get("pip"), timeout=10, message="收尾退出 PiP 超时")
        if _sidebar(bridge).get("open"):
            bridge.set_sidebar_open(False)
            wait_for(lambda: not _sidebar(bridge).get("open"), timeout=10, message="收尾关右栏超时")
    except Exception as exc:  # noqa: BLE001 — 收尾失败不能掩盖用例本身的断言
        print(f"warning: 收尾侧栏失败：{exc}")
    window = before.get("window") or {}
    width = int(window.get("content_width") or 0)
    height = int(window.get("content_height") or 0)
    if width >= 400 and height >= 300:
        bridge.resize_window(width, height)
    try:
        bridge.call("close_all_tabs")
    except Exception as exc:  # noqa: BLE001
        print(f"warning: 收尾关标签失败：{exc}")


def test_bug_033_window_min_width(native, bridge):
    """窗口底线来自 WindowMinWidthStore，且必须落到 AppKit 的 contentMinSize。"""
    before = _state(bridge)
    try:
        if _sidebar(bridge).get("open"):
            bridge.set_sidebar_open(False)
            wait_for(lambda: not _sidebar(bridge).get("open"), timeout=10, message="关右栏超时")
            # 关栏有 0.2s 过渡；过渡没完时 setContentSize 会被旧布局吞掉。
            time.sleep(0.4)
        bridge.resize_window(430, 800)
        _wait_window_at_most(bridge, 800)
        st = _wait_layout_stable(bridge, ["middle_card"])
        window = st["window"]
        floor = st["layout_constants"]["single_column_floor"]

        assert window["min_width"] >= floor - EPS, f"store 底线 {window['min_width']} < {floor}"
        assert window["content_min_width"] >= floor - EPS, (
            f"AppKit contentMinSize {window['content_min_width']} 没有跟上 store {window['min_width']}"
        )
        assert window["content_width"] >= window["min_width"] - 2, (
            f"窗口被缩到 {window['content_width']}，低于守卫 {window['min_width']}"
        )

        card = _layout(st, "middle_card")
        assert card["x"] >= -EPS, f"卡片左缘出窗：{card}"
        assert _max_x(card) <= window["content_width"] + 2, (
            f"卡片右缘 {_max_x(card)} 超出内容宽 {window['content_width']}"
        )
    finally:
        _restore(bridge, before)


@pytest.mark.intrusive
@pytest.mark.regress
@pytest.mark.parametrize("sidebar_open", [False, True])
def test_bug_033_window_min_width_by_drag(native, bridge, sidebar_open):
    """拖窗口右边缘缩到最小：只对用户拖拽生效的 windowWillResize 也要守住底线。"""
    before = _state(bridge)
    try:
        if sidebar_open:
            _ensure_sidebar_open(bridge)
            bridge.set_sidebar_width(424)
        else:
            if _sidebar(bridge).get("open"):
                bridge.set_sidebar_open(False)
            wait_for(lambda: not _sidebar(bridge).get("open"), timeout=10, message="关右栏超时")

        bridge.resize_window(1200, 870)

        def sized_to_1200():
            current = _state(bridge)
            if abs(float(current["window"]["content_width"]) - 1200) > 2:
                return None
            return current

        st = wait_for(sized_to_1200, timeout=10, message="窗口没设到 1200")
        min_width = float(st["window"]["min_width"])
        frame = st["window"]
        screen_h = float(st.get("screen_height") or 0)
        assert screen_h > 0, "state 缺 screen_height"
        chrome = float(frame["width"]) - float(frame["content_width"])

        # 右边缘中点 → 往左拖过头；windowWillResize 应把宽度停在 store 的底线上。
        # 窗口边框拖拽走 Peekaboo：agent-desktop 的 drag 在窗口 chrome 上不触发缩放。
        x1 = float(frame["x"]) + float(frame["width"]) - 1
        y1 = screen_h - (float(frame["y"]) + float(frame["height"]) / 2)
        target_x = max(5.0, float(frame["x"]) + 40)
        with native.focus():
            native.activate()
            native.peek(
                "drag",
                "--from", f"{x1},{y1}",
                "--to", f"{target_x},{y1}",
                "--duration", "500",
                "--foreground",
                "--window-id", str(native.peek_window_id()),
                "--json",
            )

        def stopped_at_min():
            current = _state(bridge)
            window_now = current["window"]
            if abs(float(window_now["content_width"]) - float(window_now["min_width"])) > 2:
                return None
            return current

        st = wait_for(stopped_at_min, timeout=10, message="拖拽后窗口没有停在 min_width")
        window = st["window"]
        assert float(window["content_width"]) >= min_width - 2
        assert abs(float(window["width"]) - float(window["content_width"]) - chrome) <= 1, (
            f"窗口 chrome 宽度变了：{float(window['width']) - float(window['content_width'])}"
            f" != {chrome}"
        )
        assert float(window["content_min_width"]) >= float(window["min_width"]) - EPS, (
            f"AppKit contentMinSize {window['content_min_width']} < store {window['min_width']}"
        )
    finally:
        _restore(bridge, before)


def test_bug_014_pip_floor(bridge):
    """PiP 下窗口底线仍然成立，右栏卡片不能出窗。

    底线取「PiP 底线 / 顶栏安全网」的较大者：顶栏内容宽时 min 会高于 PiP 下限，
    所以不要求一定能缩到 430（014 历史修复就是把窗口停在顶栏驱动的底线），
    只验证落位后右栏不出窗。
    """
    before = _state(bridge)
    try:
        _ensure_sidebar_open(bridge)
        bridge.set_pip(True)
        st = wait_for(
            lambda: (_state(bridge)
                     if _sidebar(bridge).get("pip") and (_state(bridge).get("layout") or {}).get("right_sidebar")
                     else None),
            timeout=10,
            message="进入 PiP / 右栏探针超时",
        )
        floor = st["layout_constants"]["single_column_floor"]
        assert st["window"]["min_width"] >= floor - EPS, st["window"]
        assert st["sidebar"]["width"] >= st["layout_constants"]["right_sidebar_min_width"] - EPS

        bridge.resize_window(430, 800)
        # 缩窗后 layout 探针会晚一拍；等 sidebar 真正落进窗内再断言，避免读到旧宽度。
        st = wait_for(
            lambda: (_state(bridge)
                     if "right_sidebar" in (_state(bridge).get("layout") or {})
                     and _max_x(_layout(_state(bridge), "right_sidebar"))
                     <= float(_state(bridge)["window"]["content_width"]) + 2
                     else None),
            timeout=5,
            message="缩窗后右栏布局没有落进窗内",
        )
        window = st["window"]
        assert window["content_width"] >= window["min_width"] - 2, (
            f"窗口被缩到 {window['content_width']}，低于底线 {window['min_width']}"
        )
        sidebar = _layout(st, "right_sidebar")
        assert sidebar["x"] >= -EPS, f"PiP 右栏左缘出窗：{sidebar}"
        assert _max_x(sidebar) <= window["content_width"] + 2, (
            f"PiP 右栏右缘 {_max_x(sidebar)} 超出 {window['content_width']}"
        )
    finally:
        _restore(bridge, before)


@pytest.mark.parametrize(
    "width,sidebar_width",
    [
        (822, 424),
        (995, 424),
        (995, 600),
        (1036, 600),
        (1200, 424),
        (1379, 424),
    ],
)
def test_bug_034_topbar_clears_card(native, bridge, width, sidebar_width):
    """034：功能按钮簇左缘必须落在中栏卡片右缘的右侧（DEV 徽标不参与）。"""
    before = _state(bridge)
    try:
        _ensure_sidebar_open(bridge)
        bridge.resize_window(width, 870)
        bridge.set_sidebar_width(sidebar_width)
        time.sleep(0.5)  # 顶栏降级计划/布局比 sidebar.width 晚一拍
        st = _wait_geometry(bridge, ["topbar_trailing_buttons", "middle_card"])
        card = _layout(st, "middle_card")
        trailing = _layout(st, "topbar_trailing_buttons")
        margin = st["layout_constants"]["degrade_margin"]

        assert trailing["x"] >= _max_x(card) + margin - EPS, (
            f"{width}px / 侧栏 {sidebar_width}：右簇左缘 {trailing['x']:.1f} "
            f"压进卡片（卡片右缘 {_max_x(card):.1f}，要求 +{margin}）"
        )
    finally:
        _restore(bridge, before)


def test_bug_025_tab_switch_keeps_sidebar_width(native, bridge):
    """025：切右栏功能（浏览器 ⇄ 文档）不能改宽度。"""
    before = _state(bridge)
    try:
        _ensure_sidebar_open(bridge)
        bridge.resize_window(1379, 870)
        bridge.set_sidebar_width(500)
        time.sleep(0.4)
        wait_for(
            lambda: abs(float(_sidebar(bridge).get("width") or 0) - 500) < EPS,
            timeout=10,
            message="右栏宽度没有设到 500",
        )
        width_before = float(_sidebar(bridge)["width"])

        # 进浏览器（025 的原触发路径）→ 切文档 → 再切回来，宽度都不许动。
        native.click_native("topbar.open-browser")
        wait_for(
            lambda: str(_sidebar(bridge).get("active_tab_id") or "").startswith("browser"),
            timeout=10,
            message="没有切到浏览器",
        )
        assert abs(float(_sidebar(bridge)["width"]) - width_before) <= EPS, "进入浏览器时右栏宽度变了"

        native.click_native("topbar.open-文档")
        wait_for(
            lambda: str(_sidebar(bridge).get("active_tab_id") or "").startswith("panel"),
            timeout=10,
            message="没有切到文档面板",
        )
        assert abs(float(_sidebar(bridge)["width"]) - width_before) <= EPS, "切到文档后右栏宽度变了"

        native.click_native("topbar.open-browser")
        wait_for(
            lambda: str(_sidebar(bridge).get("active_tab_id") or "").startswith("browser"),
            timeout=10,
            message="没有切回浏览器",
        )
        assert abs(float(_sidebar(bridge)["width"]) - width_before) <= EPS, "切回浏览器后右栏宽度变了"
    finally:
        _restore(bridge, before)


def test_bug_032_composer_stack(bridge):
    """032：计划便签在子任务面板上方，展开面板不压输入栏、不超封顶。"""
    try:
        bridge.set_composer_overlays(True, expanded=True)
        st = wait_for(
            lambda: (_state(bridge)
                     if all(key in (_state(bridge).get("layout") or {})
                            for key in ("composer.plan", "composer.subagent", "composer.input"))
                     else None),
            timeout=10,
            message="底部浮层探针超时（当前 tab 可能不在聊天页）",
        )
        plan = _layout(st, "composer.plan")
        subagent = _layout(st, "composer.subagent")
        input_bar = _layout(st, "composer.input")
        window = st["window"]

        assert plan["y"] + plan["height"] <= subagent["y"] + EPS, (
            f"计划便签不在子任务上方：plan={plan} subagent={subagent}"
        )
        assert subagent["y"] + subagent["height"] <= input_bar["y"] + EPS, (
            f"子任务面板压到输入栏：subagent={subagent} input={input_bar}"
        )
        assert plan["width"] <= 301, f"计划便签宽 {plan['width']}，超过 300 封顶"
        assert subagent["height"] <= float(window["content_height"]) * 0.6 + 10, (
            f"子任务面板高 {subagent['height']}，超过内容高 60% 封顶"
        )
        assert subagent["x"] >= -EPS
        assert _max_x(subagent) <= window["content_width"] + 2
    finally:
        try:
            bridge.set_composer_overlays(False)
        except Exception as exc:  # noqa: BLE001
            print(f"warning: 清理底部浮层失败：{exc}")


def test_bug_085_tray_cells(bridge):
    """085：上传态角标不能把格子撑宽，角标必须落在缩略图里。"""
    try:
        bridge.set_draft_attachments(True)
        st = wait_for(
            lambda: (_state(bridge)
                     if all(key in (_state(bridge).get("layout") or {})
                            for key in ("attachment.cell.0", "attachment.cell.1",
                                        "attachment.image.1", "attachment.badge.1"))
                     else None),
            timeout=10,
            message="草稿托盘探针超时（当前 tab 可能不在聊天页）",
        )
        cell0 = _layout(st, "attachment.cell.0")
        cell1 = _layout(st, "attachment.cell.1")
        image = _layout(st, "attachment.image.1")
        badge = _layout(st, "attachment.badge.1")

        assert abs(cell0["width"] - 56) <= 0.5, f"已传格宽 {cell0['width']}"
        assert abs(cell1["width"] - 56) <= 0.5, f"上传中格宽 {cell1['width']}"
        assert abs(image["width"] - 56) <= 0.5, f"上传中图片宽 {image['width']}"
        assert badge["x"] >= image["x"] - EPS, f"角标左缘出图：{badge} vs {image}"
        assert _max_x(badge) <= _max_x(image) + EPS, f"角标右缘出图：{badge} vs {image}"
        assert badge["y"] >= image["y"] - EPS, f"角标上缘出图：{badge} vs {image}"
        assert badge["y"] + badge["height"] <= image["y"] + image["height"] + EPS, (
            f"角标下缘出图：{badge} vs {image}"
        )
    finally:
        try:
            bridge.set_draft_attachments(False)
        except Exception as exc:  # noqa: BLE001
            print(f"warning: 清理草稿托盘失败：{exc}")


@pytest.mark.intrusive
@pytest.mark.regress
def test_bug_resize_seam_drag(native, bridge):
    """右栏分隔线：拖 120pt，卡片宽反向变化 ≈120，且两张卡片不重叠。"""
    before = _state(bridge)
    try:
        _ensure_sidebar_open(bridge)
        bridge.resize_window(1200, 870)
        bridge.set_sidebar_width(424)
        time.sleep(0.4)
        st = _wait_geometry(bridge, ["right_seam", "middle_card", "right_sidebar"])
        # 手柄的可调 AX 元素在 agent-desktop 里没有合法 role（find 会拒），
        # 用 LayoutProbe 的 root frame + screen_height 换算成屏幕坐标。
        x0, y0 = _screen_point(st, _layout(st, "right_seam"))
        width_before = float(st["sidebar"]["width"])
        card_before = _layout(st, "middle_card")

        with native.focus():
            native.activate()
            native.drag_xy(x0, y0, x0 - 120, y0)
        st = _wait_geometry(bridge, ["right_seam", "middle_card", "right_sidebar"])
        width_after = float(st["sidebar"]["width"])
        card_after = _layout(st, "middle_card")
        delta_sidebar = width_after - width_before
        delta_card = card_after["width"] - card_before["width"]

        assert delta_sidebar > 100, f"分隔线没有跟手：{width_before} → {width_after}"
        assert abs(delta_card + delta_sidebar) <= 4, (
            f"卡片没有反向跟随：Δ侧栏 {delta_sidebar:.1f} / Δ卡片 {delta_card:.1f}"
        )
        sidebar = _layout(st, "right_sidebar")
        assert _max_x(card_after) <= sidebar["x"] + EPS, "中栏卡片与右栏重叠"

        # 拖回去，别把实例留给下一条
        x1, y1 = _screen_point(st, _layout(st, "right_seam"))
        with native.focus():
            native.activate()
            native.drag_xy(x1, y1, x1 + 120, y1)
        wait_for(
            lambda: abs(float(_sidebar(bridge).get("width") or 0) - width_before) <= 4,
            timeout=10,
            message="分隔线没有拖回原宽",
        )
    finally:
        _restore(bridge, before)


@pytest.mark.intrusive
@pytest.mark.regress
def test_bug_resize_seam_drag_limits(native, bridge):
    """右栏分隔线拖到极限：右拖停在 424，左拖停在上限且继续拖不再增长。"""
    before = _state(bridge)
    try:
        _ensure_sidebar_open(bridge)
        bridge.resize_window(1200, 870)
        bridge.set_sidebar_width(700)
        wait_for(
            lambda: abs(float(_sidebar(bridge).get("width") or 0) - 700) <= EPS,
            timeout=10,
            message="右栏宽度没有设到 700",
        )
        st = _wait_geometry(bridge, ["right_seam", "middle_card", "right_sidebar"])

        # 右拖超限 → 侧栏停在 424 下限，中栏不塌、两栏不重叠。
        x0, y0 = _screen_point(st, _layout(st, "right_seam"))
        with native.focus():
            native.activate()
            native.drag_xy(x0, y0, x0 + 500, y0)

        def stopped_at_floor():
            width_now = float(_sidebar(bridge).get("width") or 0)
            return _state(bridge) if abs(width_now - 424) <= 2 else None

        st = wait_for(stopped_at_floor, timeout=10, message="分隔线没有停在 424 下限")
        time.sleep(0.2)
        st = _wait_geometry(bridge, ["middle_card", "right_sidebar"])
        card = _layout(st, "middle_card")
        sidebar = _layout(st, "right_sidebar")
        assert card["width"] >= 300, f"424 下限时中栏塌了：{card}"
        assert _max_x(card) <= sidebar["x"] + EPS, "中栏卡片与右栏重叠"

        # 左拖超限 → 停在上限；再左拖一段，宽度不得继续增长。
        x1, y1 = _screen_point(st, _layout(st, "right_seam"))
        with native.focus():
            native.activate()
            native.drag_xy(x1, y1, x1 - 500, y1)

        def widened():
            width_now = float(_sidebar(bridge).get("width") or 0)
            return _state(bridge) if width_now > 430 else None

        st = wait_for(widened, timeout=10, message="分隔线没有向左把侧栏拉宽")
        width_max = float(st["sidebar"]["width"])
        assert width_max <= 1200 + 2, f"侧栏超过 1200 上限：{width_max}"

        x2, y2 = _screen_point(st, _layout(st, "right_seam"))
        with native.focus():
            native.activate()
            native.drag_xy(x2, y2, x2 - 200, y2)
        time.sleep(0.3)
        st = _state(bridge)
        assert abs(float(st["sidebar"]["width"]) - width_max) <= 2, (
            f"到上限后继续拖仍在变宽：{width_max} → {st['sidebar']['width']}"
        )
        assert float(st["sidebar"]["width"]) <= 1200 + 2
        sidebar = _layout(st, "right_sidebar")
        assert _max_x(sidebar) <= float(st["window"]["content_width"]) + 2, "侧栏右缘出窗"
        assert _layout(st, "middle_card")["width"] >= 300, "上限时中栏塌了"
    finally:
        _restore(bridge, before)


@pytest.mark.parametrize("width", [822, 995, 1036, 1200, 1379])
def test_layout_width_matrix(native, bridge, width):
    """宽度矩阵：各档开右栏（最小宽 424）时中栏和右栏都在窗内、互不重叠。"""
    before = _state(bridge)
    try:
        _ensure_sidebar_open(bridge)
        bridge.resize_window(width, 870)
        bridge.set_sidebar_width(424)
        st = _wait_geometry(bridge, ["middle_card", "right_sidebar"])
        window = st["window"]
        card = _layout(st, "middle_card")
        sidebar = _layout(st, "right_sidebar")

        assert card["x"] >= -EPS, f"{width}px：中栏卡片左缘出窗 {card}"
        assert _max_x(card) <= sidebar["x"] + EPS, (
            f"{width}px：中栏卡片压到右栏（卡片右缘 {_max_x(card):.1f}，右栏起点 {sidebar['x']:.1f}）"
        )
        assert sidebar["x"] >= -EPS, f"{width}px：右栏左缘出窗 {sidebar}"
        assert _max_x(sidebar) <= window["content_width"] + 2, (
            f"{width}px：右栏右缘 {_max_x(sidebar):.1f} 超出 {window['content_width']}"
        )
    finally:
        _restore(bridge, before)


def test_layout_pip_roundtrip(bridge):
    """PiP 进出：进 PiP 右栏占满、中栏让位；退出后宽度恢复且中栏回来。"""
    before = _state(bridge)
    try:
        _ensure_sidebar_open(bridge)
        bridge.resize_window(1379, 870)
        bridge.set_sidebar_width(500)
        wait_for(lambda: abs(float(_sidebar(bridge).get("width") or 0) - 500) <= EPS,
                 timeout=10, message="右栏宽度没设到 500")

        bridge.set_pip(True)
        st = wait_for(
            lambda: (_state(bridge)
                     if _sidebar(bridge).get("pip") and (_state(bridge).get("layout") or {}).get("right_sidebar")
                     else None),
            timeout=10,
            message="进入 PiP / 右栏探针超时",
        )
        sidebar = _layout(st, "right_sidebar")
        window = st["window"]
        assert _max_x(sidebar) <= window["content_width"] + 2, "PiP 右栏出窗"

        bridge.set_pip(False)
        # 退出 PiP 的宽度恢复延后一拍（避免布局回调里同步改状态，docs/bugs/093），
        # 所以等到宽度也回来再断言，不能拿探针出现当「恢复完成」。
        st = wait_for(
            lambda: (_state(bridge)
                     if not _sidebar(bridge).get("pip")
                     and all(key in (_state(bridge).get("layout") or {})
                             for key in ("middle_card", "right_sidebar"))
                     and abs(float(_state(bridge)["sidebar"].get("width") or 0) - 500) <= 2
                     else None),
            timeout=10,
            message="退出 PiP 后中栏/右栏探针或右栏宽度没回来",
        )
        assert abs(float(st["sidebar"]["width"]) - 500) <= 2, "退出 PiP 后右栏宽度没有恢复"
        card = _layout(st, "middle_card")
        assert _max_x(card) <= _layout(st, "right_sidebar")["x"] + EPS, "退出 PiP 后中栏压到右栏"
    finally:
        _restore(bridge, before)


def test_layout_sidebar_width_limits(bridge):
    """分隔线上下限：424 以下 / 1200 以上由桥拒绝，边界值可用。"""
    from uitest.drivers.bridge_client import BridgeError

    before = _state(bridge)
    try:
        _ensure_sidebar_open(bridge)
        with pytest.raises(BridgeError):
            bridge.set_sidebar_width(423)
        with pytest.raises(BridgeError):
            bridge.set_sidebar_width(1201)

        bridge.set_sidebar_width(424)
        wait_for(lambda: abs(float(_sidebar(bridge).get("width") or 0) - 424) <= EPS,
                 timeout=10, message="右栏宽度没设到下限 424")
        bridge.set_sidebar_width(1200)
        wait_for(lambda: abs(float(_sidebar(bridge).get("width") or 0) - 1200) <= EPS,
                 timeout=10, message="右栏宽度没设到上限 1200")
    finally:
        try:
            bridge.set_sidebar_width(424)
        except Exception as exc:  # noqa: BLE001
            print(f"warning: 恢复右栏宽度失败：{exc}")
        _restore(bridge, before)
