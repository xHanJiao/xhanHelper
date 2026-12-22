"""P2 深度探针：浏览器历史/刷新与帮助/重看引导（产品面回归）。

这些用例比底座更依赖真实布局与动画，失败先看 artifacts/ 里的截图与 AX；
deep_04 走测试桥/CDP 导航（safe）；deep_05 的真实键盘仍要求跑的时候没人动鼠标/切前台。
"""

from __future__ import annotations

import subprocess
import time

import pytest

from uitest.drivers.bridge_client import wait_for
from uitest.drivers.native import NativeDriver, NativeError


RELOAD_HTML = """<!doctype html><html><head><meta charset="utf-8"><title>Reload 0</title></head>
<body><script>
const n = (+sessionStorage.reloadCount || 0) + 1;
sessionStorage.reloadCount = n;
document.title = "Reload " + n;
</script></body></html>
"""


def _native_exists(native: NativeDriver, identifier: str) -> bool:
    try:
        native.find_native(identifier)
        return True
    except NativeError:
        return False


def _wait_sheet_text(native: NativeDriver, text: str, timeout: float = 10) -> None:
    deadline = time.time() + timeout
    while time.time() < deadline:
        payload = native.agent(
            "find", "--surface", "sheet",
            "--window-id", native.main_window_id(),
            "--role", "statictext", "--text", text, "--limit", "0",
        )
        matches = (payload.get("data") or {}).get("matches") or []
        if any(text in (m.get("name"), m.get("value")) for m in matches):
            return
        time.sleep(0.3)
    raise AssertionError(f"帮助 sheet 里等不到文本 {text!r}")


def _window_has_text(native: NativeDriver, text: str) -> bool:
    payload = native.agent(
        "find", "--window-id", native.main_window_id(),
        "--role", "statictext", "--text", text, "--limit", "0",
    )
    matches = (payload.get("data") or {}).get("matches") or []
    return any(text in (m.get("name"), m.get("value")) for m in matches)


def _sheet_has_text(native: NativeDriver, text: str) -> bool:
    payload = native.agent(
        "find", "--surface", "sheet",
        "--window-id", native.main_window_id(),
        "--role", "statictext", "--text", text, "--limit", "0",
    )
    matches = (payload.get("data") or {}).get("matches") or []
    return any(text in (m.get("name"), m.get("value")) for m in matches)


COACH_SEEN_KEY = "xhan_onboarding_coach_seen_dev"


def _coach_seen(native: NativeDriver) -> bool:
    proc = subprocess.run(
        ["defaults", "read", native.bundle_id, COACH_SEEN_KEY],
        capture_output=True,
        text=True,
    )
    return proc.returncode == 0 and proc.stdout.strip() in ("1", "true", "YES")


def _reset_coach_seen(native: NativeDriver) -> None:
    subprocess.run(
        ["defaults", "write", native.bundle_id, COACH_SEEN_KEY, "-bool", "NO"],
        check=True,
    )
    wait_for(
        lambda: not _coach_seen(native),
        timeout=5,
        message="coachSeen 没重置成 false",
    )


def _wait_coach_state(bridge) -> dict:
    def check():
        state = bridge.state()
        layout = state.get("layout") or {}
        window = state.get("window") or {}
        keys = (
            "coach_card", "middle_card", "composer.input",
            "topbar_conversation", "topbar_trailing_buttons",
        )
        if all(key in layout for key in keys) and window.get("content_height"):
            return state
        return None

    return wait_for(check, timeout=10, message="引导布局探针没有上报")


def _wait_tip_state(bridge) -> dict:
    def check():
        state = bridge.state()
        layout = state.get("layout") or {}
        window = state.get("window") or {}
        if "launch_tip_card" in layout and window.get("content_height"):
            return state
        return None

    return wait_for(check, timeout=10, message="小贴士布局探针没有上报")


def _assert_tip_centered(state: dict) -> None:
    card = state["layout"]["launch_tip_card"]
    window = state["window"]
    content_w = float(window["content_width"])
    content_h = float(window["content_height"])
    center_x = float(card["x"]) + float(card["width"]) / 2
    center_y = float(card["y"]) + float(card["height"]) / 2
    assert card["width"] > 0 and card["height"] > 0, card
    assert abs(center_x - content_w / 2) <= 2, (card, content_w)
    assert abs(center_y - content_h / 2) <= 2, (card, content_h)


def _press_escape(native: NativeDriver, activate: bool = True) -> None:
    """按 Esc；帮助 sheet 开着时不要 activate（主窗被 sheet 压住，Peekaboo 聚焦会验不过）。"""
    with native.focus():
        if activate:
            native.activate()
        native._peek_press("escape")



def _click_outside_overlay(native: NativeDriver, identifier: str) -> None:
    """点浮层外的压暗区 / 透明区（窗口左上角）退出。

    刚激活的窗口第一下点击可能只用来成为 key window，SwiftUI 收不到；
    点完确认浮层消失，没消失再补一下（确认过已消失就不再点，避免点到下面）。
    """
    native.activate()  # 物理点击要求测试窗在前台且是 key window
    win = next(w for w in native.windows() if w.get("id") == native.main_window_id())
    bounds = win["bounds"]
    x = bounds["x"] + 40
    y = bounds["y"] + 120
    for _ in range(3):
        payload = native.agent("mouse-click", "--xy", f"{x},{y}", "--headed")
        if not payload.get("ok"):
            raise NativeError(f"点击卡片外部失败：{payload.get('error')}")
        time.sleep(0.6)
        if not _native_exists(native, identifier):
            return
    raise NativeError(f"点击卡片外部没有关闭 {identifier}")


def _click_outside_coach(native: NativeDriver) -> None:
    _click_outside_overlay(native, "onboarding.coach")


def _assert_tour_geometry(state: dict) -> None:
    layout = state["layout"]
    window = state["window"]
    card = layout["coach_card"]
    middle = layout["middle_card"]
    composer = layout["composer.input"]
    conversation = layout["topbar_conversation"]
    topbar = layout["topbar_trailing_buttons"]
    content_w = float(window["content_width"])
    content_h = float(window["content_height"])
    assert card["width"] > 0 and card["height"] > 0, card
    assert conversation["width"] > 0 and conversation["height"] > 0, conversation
    assert topbar["width"] > 0 and topbar["height"] > 0, topbar
    assert conversation["y"] < middle["y"], (conversation, middle)
    assert topbar["y"] < middle["y"], (topbar, middle)
    # 中栏与输入栏必须铺满窗口：空态塌成一条会把两者都拽到窗口顶（本轮真机回归）。
    # 窗口底部留 `Layout.cardBottomGap`（6pt），所以允许 12pt 余量。
    assert middle["y"] + middle["height"] >= content_h - 12, (middle, content_h)
    assert middle["height"] >= content_h - 70, (middle, content_h)
    assert composer["y"] + composer["height"] >= content_h - 12, (composer, content_h)
    assert composer["y"] + composer["height"] <= content_h + 1, (composer, content_h)
    # 浮层卡片：横向不溢出；高度不能是塌掉的一条；竖直方向允许在短窗里被裁（内部滚动）。
    assert card["width"] <= content_w - 32, (card, content_w)
    assert card["x"] >= -1 and card["x"] + card["width"] <= content_w + 1, (card, content_w)
    assert card["height"] >= 240, (card, content_h)


def _browser_tool(bridge, tool: str, **arguments) -> dict:
    res = bridge.call("browser_tool", tool=tool, arguments=arguments)
    assert res.get("serverError") in (None, ""), f"{tool} 失败：{res}"
    return res.get("serverResult") or {}


def test_deep_04_browser_history_and_reload(native, bridge, web):
    """桥/CDP 点链接导航 → 后退/前进 → 重载；URL 与页面状态一起变。"""
    native.resize(1379, 870)
    bridge.call("close_all_tabs")
    time.sleep(0.6)

    (web["root"] / "reload.html").write_text(RELOAD_HTML)
    url_index = web["url"]("index.html")
    url_next = web["url"]("page2.html")

    opened = _browser_tool(bridge, "agent_browser_open", url=url_index, background=False)
    tab_id = opened.get("tabId")
    assert tab_id, f"open 没有返回 tabId：{opened}"
    bridge.select_tab(tab_id)
    bridge.set_sidebar_open(True)

    def tab_now():
        return next(t for t in bridge.state()["browser"]["tabs"] if t["id"] == tab_id)

    def tab_ready_for_topbar():
        state = bridge.state()
        sidebar = state.get("sidebar") or {}
        tab = next((t for t in state["browser"]["tabs"] if t["id"] == tab_id), None)
        return bool(
            tab and not tab["loading"]
            and state["browser"]["active_tab_id"] == tab_id
            and sidebar.get("open")
            and sidebar.get("active_tab_id") == tab_id
        )

    wait_for(tab_ready_for_topbar, timeout=20, message="tab 没有成为可操作的当前用户 tab")

    _browser_tool(bridge, "agent_browser_click", tabId=tab_id, selector="#next")
    wait_for(
        lambda: tab_now()["url"] == url_next and not tab_now()["loading"],
        timeout=20,
        message="点击 #next 没有加载 page2",
    )

    native.click_button_retry("browser.back")
    wait_for(lambda: tab_now()["url"] == url_index, timeout=20, message="后退没回上一页")

    native.click_button_retry("browser.forward")
    wait_for(lambda: tab_now()["url"] == url_next, timeout=20, message="前进没回下一页")

    _browser_tool(bridge, "agent_browser_click", tabId=tab_id, selector="#reload")
    wait_for(lambda: tab_now()["title"] == "Reload 1", timeout=20, message="刷新页没有加载")

    native.click_button_retry("browser.reload")
    wait_for(lambda: tab_now()["title"] == "Reload 2", timeout=20, message="刷新没有重新加载页面")


@pytest.mark.intrusive("⇧⌘/ 帮助 + 方向键")
def test_deep_05_help_and_replay(native, bridge):
    """⇧⌘/ 帮助：7 步轮播（箭头/方向键/跳步）→ 更多 7 项 → 重看浮层（自动前进/点外部退出/seen）。"""
    native.resize(1379, 870)
    _reset_coach_seen(native)
    with native.focus():
        native.activate()
        native._peek_press("cmd+n")
        native.wait_text("暂无消息", timeout=10)
        native._peek_press("cmd+shift+/")

    native.wait_native("help.tab.start", timeout=15, surface="sheet")
    native.wait_native("help.tour", surface="sheet")
    _wait_sheet_text(native, "01 · 首页 / 标签栏")
    native.wait_native("tour.progress.7", surface="sheet")
    assert not _sheet_has_text(native, "xhanHelper 使用指南"), "帮助标题旁不应再有使用指南副标题"
    assert not _sheet_has_text(native, "⇧⌘/"), "帮助标题旁不应再有快捷键角标"
    assert not _sheet_has_text(
        native, "说「午饭 35，记餐饮」，账单自动记好；右栏能看到明细。"
    ), "步骤说明应已删除"

    native.click_button_retry("tour.next", surface="sheet")
    _wait_sheet_text(native, "02 · 浏览器")
    native.click_button_retry("tour.prev", surface="sheet")
    _wait_sheet_text(native, "01 · 首页 / 标签栏")

    # 左右方向键同样切图
    native._peek_press("right")
    _wait_sheet_text(native, "02 · 浏览器")
    native._peek_press("left")
    _wait_sheet_text(native, "01 · 首页 / 标签栏")

    native.click_button_retry("tour.progress.5", surface="sheet")
    _wait_sheet_text(native, "05 · 记账")

    native.click_button_retry("tour.progress.7", surface="sheet")
    _wait_sheet_text(native, "07 · 书架")
    assert not _sheet_has_text(native, "最后一步"), "最后一步提示应已删除"
    assert not _sheet_has_text(native, "秒后下一步"), "倒计时提示应已删除"

    native.click_button_retry("help.tab.more", surface="sheet")
    for text in (
        "内容", "查看", "工具",
        "记忆", "事件", "智能体", "备忘", "已归档会话", "我的画像",
        "把相关记忆归到一起的事件线；agent 通过它了解一件事的来龙去脉。",
        "agent 在聊天过程中形成的用户画像；可以在这里查看和修正。",
        "打开快捷键表；同帮助里的快捷键。",
    ):
        _wait_sheet_text(native, text, timeout=5)
    assert not _sheet_has_text(native, "监控看板"), "帮助的更多页不应出现监控看板"
    assert not _sheet_has_text(native, "诊断日志"), "帮助的更多页不应出现诊断日志"

    native.click_button_retry("help.tab.keys", surface="sheet")
    _wait_sheet_text(native, "通用")
    native.click_button_retry("help.tab.start", surface="sheet")
    native.click_button_retry("tour.progress.1", surface="sheet")
    _wait_sheet_text(native, "01 · 首页 / 标签栏")

    # 重看浮层：点卡片外任意区域退出 → seen 落盘 + 提示；空态恢复
    _reset_coach_seen(native)
    native.click_button_retry("help.replay", surface="sheet")
    native.wait_native("onboarding.coach", timeout=15)
    native.wait_text("01 · 首页 / 标签栏")
    assert not _window_has_text(native, "暂无消息"), "引导期间不应显示空态"
    # 自动前进：20 秒后应进入第 2 步
    native.wait_text("02 · 浏览器", timeout=25)
    native.click_button_retry("tour.prev")
    native.wait_text("01 · 首页 / 标签栏")

    time.sleep(0.4)
    _assert_tour_geometry(_wait_coach_state(bridge))
    native.resize(1180, 800)
    time.sleep(0.6)
    _assert_tour_geometry(_wait_coach_state(bridge))
    native.resize(900, 400)
    time.sleep(0.6)
    _assert_tour_geometry(_wait_coach_state(bridge))
    native.resize(1379, 870)
    time.sleep(0.6)

    native.click_button_retry("tour.progress.1")
    native.wait_text("01 · 首页 / 标签栏")
    native.click_button_retry("tour.next")
    native.wait_text("02 · 浏览器")
    native.click_button_retry("tour.prev")
    native.wait_text("01 · 首页 / 标签栏")
    native.click_button_retry("tour.progress.7")
    native.wait_text("07 · 书架")
    assert not _native_exists(native, "tour.finish"), "首启浮层不应再有「开始使用」"
    assert not _native_exists(native, "tour.skip"), "首启浮层不应再有「跳过」"
    _click_outside_coach(native)

    wait_for(
        lambda: not _native_exists(native, "onboarding.coach"),
        timeout=10,
        message="点击卡片外部没有关闭引导浮层",
    )
    wait_for(lambda: _coach_seen(native), timeout=5, message="点外部退出没有写 seen")
    native.wait_text("暂无消息", timeout=10)

    # 再重看一次，点外部退出同样写 seen
    _reset_coach_seen(native)
    with native.focus():
        native._peek_press("cmd+shift+/")
    native.wait_native("help.tab.start", timeout=15, surface="sheet")
    native.click_button_retry("help.replay", surface="sheet")
    native.wait_native("onboarding.coach", timeout=15)
    native.wait_text("01 · 首页 / 标签栏")
    _click_outside_coach(native)
    wait_for(
        lambda: not _native_exists(native, "onboarding.coach"),
        timeout=10,
        message="点击卡片外部没有关闭引导浮层",
    )
    wait_for(lambda: _coach_seen(native), timeout=5, message="点外部退出没有写 seen")

    # 帮助 → 小贴士：启动开关 + 三组文案；本轮删掉的两行说明不应再出现
    with native.focus():
        native._peek_press("cmd+shift+/")
    native.wait_native("help.tab.tips", timeout=15, surface="sheet")
    native.click_button_retry("help.tab.tips", surface="sheet")
    _wait_sheet_text(native, "启动时显示小贴士")
    _wait_sheet_text(native, "语音")
    _wait_sheet_text(native, "界面")
    _wait_sheet_text(native, "内容")
    for text in ("随时语音", "语音时新建会话", "收起右侧栏", "聊天悬浮球", "书籍导入", "划线批注"):
        _wait_sheet_text(native, text, timeout=5)
    assert not _sheet_has_text(native, "每次启动在新对话的空白页展示一条"), "小贴士标题说明应已删除"
    assert not _sheet_has_text(native, "下次启动时展示一条没出过的"), "小贴士开关副标题应已删除"

    # Esc 关帮助（sheet 开着时不能去聚焦主窗）
    _press_escape(native, activate=False)
    wait_for(
        lambda: not _sheet_has_text(native, "启动时显示小贴士"),
        timeout=10,
        message="Esc 没有关闭帮助 sheet",
    )

    # 小贴士卡：实例不自动弹，桥按需唤起；单条静态展示，无切条控件、整窗居中
    state = bridge.call("show_launch_tip", index=0, enabled=True)
    assert state["presented"] is True and state["index"] == 0
    native.wait_native("tips.card", timeout=10)
    native.wait_text("随时语音", timeout=10)
    for identifier in ("tips.prev", "tips.next", "tips.dot.1"):
        assert not _native_exists(native, identifier), f"小贴士卡不应再有 {identifier}"
    assert not _window_has_text(native, "1 / 7"), "小贴士卡不应再显示 n / 7"
    _assert_tip_centered(_wait_tip_state(bridge))

    # Esc：只关这次，启动开关不动
    _press_escape(native)
    wait_for(
        lambda: not _native_exists(native, "tips.card"),
        timeout=10,
        message="Esc 没有收起小贴士卡",
    )
    tips = bridge.state()["launch_tips"]
    assert tips["presented"] is False and tips["enabled"] is True, "Esc 不应改启动开关"

    # 点卡片外：只关这次，启动开关不动
    bridge.call("show_launch_tip", index=0, enabled=True)
    native.wait_native("tips.card", timeout=10)
    _click_outside_overlay(native, "tips.card")
    wait_for(
        lambda: not _native_exists(native, "tips.card"),
        timeout=10,
        message="点击小贴士卡外部没有关闭卡片",
    )
    tips = bridge.state()["launch_tips"]
    assert tips["presented"] is False and tips["enabled"] is True, (
        "点卡片外部只应关这次，不应改启动开关"
    )

    # ✕ 直接收起：不再弹确认框，启动开关不动
    bridge.call("show_launch_tip", index=0, enabled=True)
    native.wait_native("tips.card", timeout=10)
    native.click_button_retry("tips.close")
    wait_for(
        lambda: not _native_exists(native, "tips.card"),
        timeout=10,
        message="「✕」没有收起小贴士卡",
    )
    assert not native.peek_has_button("是"), "关闭小贴士不应再弹确认框"
    tips = bridge.state()["launch_tips"]
    assert tips["presented"] is False and tips["enabled"] is True, "「✕」不应改启动开关"

    # 与新手引导互斥：本轮没看过引导时，模拟启动只弹引导，不弹小贴士
    bridge.call("simulate_launch", reset_coach_seen=True)
    native.wait_native("onboarding.coach", timeout=10)
    time.sleep(0.3)
    assert not _native_exists(native, "tips.card"), "引导期间不应再弹小贴士"
    assert bridge.state()["launch_tips"]["presented"] is False

    # Esc 关引导：写 seen + 提示
    _press_escape(native)
    wait_for(
        lambda: not _native_exists(native, "onboarding.coach"),
        timeout=10,
        message="Esc 没有关闭引导浮层",
    )
    wait_for(lambda: _coach_seen(native), timeout=5, message="Esc 退出没有写 seen")

    # 自动弹出：模拟启动（走真实时序，不用桥强行唤起），每条不重复、出满即止
    total = bridge.state()["launch_tips"]["total"]
    assert isinstance(total, int) and total > 0, f"目录条数异常：{total}"
    seen: set[str] = set()
    for round_index in range(total):
        # 已展示条目跨启动落盘；全量回归重跑时先清空，才能重新出满。
        bridge.call("simulate_launch", reset_shown=round_index == 0)
        wait_for(
            lambda: bridge.state()["launch_tips"]["presented"] is True,
            timeout=10,
            message=f"第 {round_index + 1} 次模拟启动没有自动弹出小贴士",
        )
        native.wait_native("tips.card", timeout=10)
        tips = bridge.state()["launch_tips"]
        assert tips["tip_id"] not in seen, f"重复出过 {tips['tip_id']}：{tips}"
        seen.add(tips["tip_id"])
        assert set(tips["shown"]) == seen, f"shown 集合没有落盘：{tips}"
        if round_index == 0:
            _assert_tip_centered(_wait_tip_state(bridge))
        _press_escape(native)
        wait_for(
            lambda: not _native_exists(native, "tips.card"),
            timeout=10,
            message=f"第 {round_index + 1} 次模拟启动的小贴士没有收起",
        )
    assert len(seen) == total, f"{total} 次启动没有出满 {total} 条：{seen}"

    # 出满后下一次不再出现
    bridge.call("simulate_launch")
    time.sleep(2.2)
    assert not _native_exists(native, "tips.card"), f"{total} 条出满后不应再弹小贴士"
    assert bridge.state()["launch_tips"]["presented"] is False

    # 帮助里重新打开开关，收尾保持默认开启
    with native.focus():
        native._peek_press("cmd+shift+/")
    native.wait_native("help.tab.tips", timeout=15, surface="sheet")
    native.click_button_retry("help.tab.tips", surface="sheet")
    _wait_sheet_text(native, "启动时显示小贴士")
    toggle = native.find_native("help.tips.toggle", surface="sheet")
    assert toggle.get("ref_id"), f"小贴士开关不可点击：{toggle}"
    assert native.agent("click", toggle["ref_id"]).get("ok"), "点小贴士开关失败"
    wait_for(
        lambda: bridge.state().get("launch_tips", {}).get("enabled") is False,
        timeout=10,
        message="帮助里没有关闭启动小贴士",
    )
    toggle = native.find_native("help.tips.toggle", surface="sheet")
    assert native.agent("click", toggle["ref_id"]).get("ok"), "再次点小贴士开关失败"
    wait_for(
        lambda: bridge.state().get("launch_tips", {}).get("enabled") is True,
        timeout=10,
        message="帮助里没有重新打开启动小贴士",
    )
    native.click_button_retry("help.close", surface="sheet")
