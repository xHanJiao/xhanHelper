"""P2 深度探针：底座 20 条之外的产品面（侧栏 / 设置 / 会话切换 / 浏览器历史）。

这些用例比底座更依赖真实布局与动画，失败先看 artifacts/ 里的截图与 AX；
原生点击仍要求跑的时候没人动鼠标/切前台（环境假红重跑即可）。
"""

from __future__ import annotations

import json
import os
import subprocess
import time
import uuid
from pathlib import Path

import pytest

from bridge_client import wait_for, wait_tab_loaded
from native import NativeDriver, tools_available

SLUG = os.environ.get("XHAN_UITEST_SLUG", "uitest-probe")
ROOT = Path(__file__).resolve().parents[5]
INSTANCE = ROOT / ".opencode/uitest/instances" / f"{SLUG}.json"
REMOTE = os.environ.get("XHAN_UITEST_REMOTE_SERVER") == "1"
AUTH_FILE = os.environ.get("XHAN_UITEST_AUTH_FILE", "")

RELOAD_HTML = """<!doctype html><html><head><meta charset="utf-8"><title>Reload 0</title></head>
<body><script>
const n = (+sessionStorage.reloadCount || 0) + 1;
sessionStorage.reloadCount = n;
document.title = "Reload " + n;
</script></body></html>
"""


@pytest.fixture(scope="module")
def native(bridge) -> NativeDriver:
    if not tools_available():
        pytest.fail("缺 agent-desktop / peekaboo；深度探针不能静默跳过")
    if not INSTANCE.is_file():
        pytest.fail(f"缺实例清单：{INSTANCE}")
    instance = json.loads(INSTANCE.read_text())
    if not instance.get("pid"):
        pytest.fail("实例清单没有 pid")
    return NativeDriver(instance, bridge)


def _find_button(native: NativeDriver, identifier: str) -> dict:
    """顶栏有一份隐藏的宽度探针副本（同 identifier，但只是 Image）。

    必须按 role=button 过滤，否则可能点到探针：AXPress 无效果或直接 kAXErrorFailure。
    """
    payload = native.agent(
        "find", "--app", "xhanHelper", "--window-id", native.main_window_id(),
        "--native-id", identifier, "--role", "button",
    )
    matches = (payload.get("data") or {}).get("matches") or []
    if not payload.get("ok") or not matches:
        raise AssertionError(f"找不到按钮 {identifier}")
    return matches[0]


def _find_button_named(native: NativeDriver, name: str) -> dict | None:
    payload = native.agent(
        "find", "--app", "xhanHelper", "--window-id", native.main_window_id(),
        "--role", "button", "--name", name, "--limit", "0",
    )
    matches = (payload.get("data") or {}).get("matches") or []
    return matches[0] if matches else None


def _click(native: NativeDriver, identifier: str, retries: int = 2) -> None:
    """侧栏开合有动画，AXPress 偶尔在过渡帧返回 kAXErrorFailure（结果不确定）。"""
    for attempt in range(retries):
        try:
            native.click_ref(_find_button(native, identifier)["ref_id"])
            return
        except Exception:
            if attempt == retries - 1:
                raise
            time.sleep(0.6)


def _navigate(native: NativeDriver, url: str) -> None:
    """地址栏导航：AX set-value 不会更新 SwiftUI 绑定，必须走真实键盘（粘贴 + 回车）。

    键盘投递要求窗口在前台，借 focus 锁短暂激活并在 finally 还原；剪贴板原样还回去。
    """
    element = native.wait_native("browser.addressBar")
    native.agent("focus", element["ref_id"])
    saved = subprocess.run(["pbpaste"], capture_output=True).stdout
    try:
        subprocess.run(["pbcopy"], input=url.encode(), check=True)
        with native.focus():
            for combo in ("cmd+a", "cmd+v", "return"):
                native.agent(
                    "press", combo, "--app", "xhanHelper",
                    "--window-id", native.main_window_id(), "--headed",
                )
                time.sleep(0.2)
    finally:
        subprocess.run(["pbcopy"], input=saved)


def _switch_conversation(native: NativeDriver, chord: str) -> None:
    """Cmd+Shift+↑/↓ 是产品现成的会话切换快捷键；键盘投递需要窗口在前台。"""
    with native.focus():
        subprocess.run(["open", "-b", native.bundle_id], check=False)
        if not native.wait_front(native.bundle_id):
            raise AssertionError(f"无法把测试实例拉到前台（{chord} 需要键盘焦点）")
        native._peek_press(chord)


def _set_sidebar(native: NativeDriver, bridge, want_open: bool) -> None:
    """点顶栏侧栏键并等状态到位；启动初期偶发第一下被吞，重试由状态判定。"""
    for _ in range(4):
        if bridge.state()["sidebar"]["open"] == want_open:
            return
        _click(native, "topbar.sidebar")
        deadline = time.time() + 2.5
        while time.time() < deadline:
            if bridge.state()["sidebar"]["open"] == want_open:
                return
            time.sleep(0.2)
    raise AssertionError(f"侧栏没有切到 {'开' if want_open else '关'}")


def test_deep_01_sidebar_tabs_and_close_all(native, bridge):
    """顶栏 5 个首页入口各自开 tab；全部关闭回首页。"""
    native.resize(1379, 870)
    bridge.call("close_all_tabs")
    time.sleep(0.6)  # 关 tab 后 SwiftUI 还在重排，立刻点顶栏按钮会撞过渡帧

    _set_sidebar(native, bridge, True)

    for panel in ("账单", "书架", "灵阅", "文档", "事件"):
        _click(native, f"topbar.open-{panel}")
        wait_for(
            lambda p=panel: any(t["id"] == f"panel:{p}" for t in bridge.state()["sidebar"]["tabs"]),
            timeout=10,
            message=f"侧栏没有出现「{panel}」tab",
        )

    # 桥的 close_all_tabs 只关浏览器/工具页；列表面板要按 UI 上的「全部关闭」。
    _click(native, "browser.closeAll")
    wait_for(
        lambda: [t["id"] for t in bridge.state()["sidebar"]["tabs"]] == ["home"]
        and bridge.state()["sidebar"]["active_tab_id"] == "home",
        timeout=10,
        message="全部关闭后侧栏没有回到首页",
    )

    _set_sidebar(native, bridge, False)


def test_deep_02_settings_window(native, bridge):
    """设置窗能打开、加载内容、关闭；全程不抢前台。"""
    before = native.ensure_user_front()
    assert before["frontmost"] != native.bundle_id, "测试实例在前台，无法验证后台打开设置"
    front_before = before["frontmost"]

    _click(native, "topbar.settings")
    # 设置场景的窗口标题是「<App 名>设置」。
    settings = wait_for(
        lambda: next(
            (w for w in native.windows()
             if str(w.get("title", "")).endswith("设置")
             and w.get("id") != native.main_window_id()),
            None,
        ),
        timeout=15,
        message="设置窗没有出现",
    )

    wait_for(
        lambda: native.agent(
            "find", "--app", "xhanHelper", "--window-id", settings["id"],
            "--role", "statictext", "--name", "提示音",
        )["ok"],
        timeout=15,
        message="设置窗没有加载出内容",
    )

    assert native.state()["frontmost"] == front_before, "打开设置抢了前台"

    close = native.agent(
        "find", "--app", "xhanHelper", "--window-id", settings["id"],
        "--role", "button", "--name", "Close",
    )["data"]["matches"]
    assert close, "设置窗没有关闭按钮"
    native.click_ref(close[0]["ref_id"])
    wait_for(
        lambda: not any(w.get("id") == settings["id"] for w in native.windows()),
        timeout=10,
        message="设置窗没有关闭",
    )
    assert native.state()["frontmost"] == front_before, "关闭设置抢了前台"


def test_deep_03_conversation_switch(native, bridge):
    """新会话 → 两轮真实对话 → 切回旧会话 → 消息不串台。"""
    if not REMOTE or not AUTH_FILE:
        pytest.skip("会话切换需要真实 LLM（--ship / --dev-server）")

    from test_journeys import _send, _wait_message

    auth = json.loads(Path(AUTH_FILE).read_text())
    marker_a = f"DEEP_A_{uuid.uuid4().hex[:8]}"
    _send(native, f"只回复 {marker_a} 这一串，不要加别的。")
    native.wait_text(marker_a, timeout=150)
    conv_a, _ = _wait_message(auth, marker_a, role="assistant")

    # 顶栏 plus 的 AX 名称是「添加」（.help("新会话") 不进 AX name）。
    new_btn = _find_button_named(native, "添加")
    assert new_btn, "找不到「新建会话」按钮"
    native.click_ref(new_btn["ref_id"])
    time.sleep(1)

    marker_b = f"DEEP_B_{uuid.uuid4().hex[:8]}"
    _send(native, f"只回复 {marker_b} 这一串，不要加别的。")
    native.wait_text(marker_b, timeout=150)
    conv_b, _ = _wait_message(auth, marker_b, role="assistant")
    assert conv_a["id"] != conv_b["id"], "两轮对话落进了同一个会话"

    # 列表按 updatedAt 倒序：当前 B 在第一位，向下一格就是 A。
    _switch_conversation(native, "cmd+shift+down")
    native.wait_text(marker_a, timeout=30)
    stale = native.agent(
        "find", "--app", "xhanHelper", "--window-id", native.main_window_id(),
        "--role", "statictext", "--text", marker_b,
    )
    assert not ((stale.get("data") or {}).get("matches") or []), "切回旧会话后仍显示新会话的消息"

    _switch_conversation(native, "cmd+shift+up")
    native.wait_text(marker_b, timeout=30)


def test_deep_04_browser_history_and_reload(native, bridge, web):
    """地址栏导航 → 后退/前进 → 刷新；URL 与页面状态一起变。"""
    native.resize(1379, 870)
    bridge.call("close_all_tabs")
    time.sleep(0.6)

    (web["root"] / "reload.html").write_text(RELOAD_HTML)
    url_index = web["url"]("index.html")
    url_next = web["url"]("page2.html")
    url_reload = web["url"]("reload.html")

    res = bridge.open_url(url_index, engine="cef")
    bridge.select_tab(res["tab_id"])
    tab = wait_tab_loaded(bridge, url_index, timeout=20)

    def tab_now():
        return next(t for t in bridge.state()["browser"]["tabs"] if t["id"] == tab["id"])

    _navigate(native, url_next)
    wait_for(
        lambda: tab_now()["url"] == url_next and not tab_now()["loading"],
        timeout=20,
        message="地址栏导航没有加载 page2",
    )

    _click(native, "browser.back")
    wait_for(lambda: tab_now()["url"] == url_index, timeout=20, message="后退没回上一页")

    _click(native, "browser.forward")
    wait_for(lambda: tab_now()["url"] == url_next, timeout=20, message="前进没回下一页")

    _navigate(native, url_reload)
    wait_for(lambda: tab_now()["title"] == "Reload 1", timeout=20, message="刷新页没有加载")

    _click(native, "browser.reload")
    wait_for(lambda: tab_now()["title"] == "Reload 2", timeout=20, message="刷新没有重新加载页面")
