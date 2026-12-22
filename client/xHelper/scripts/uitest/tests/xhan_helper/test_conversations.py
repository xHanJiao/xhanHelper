"""会话：顶栏下拉切换、新建、改名刷新、悬停归档与 ⌘N。

下拉数据来自测试库：切换用例直接落两条带消息的会话（数据工厂只写自起测试
SQLite）；改名走 API，再用桥 `refresh_conversations` 让下拉回源。
"""

from __future__ import annotations

import time
import uuid

import pytest

from uitest.drivers.bridge_client import wait_for
from uitest.drivers.native import NativeDriver, NativeError
from uitest.targets.xhan_helper import fixtures


def _chat(bridge) -> dict:
    return bridge.state().get("chat") or {}


def _seed(auth, bridge, count: int = 2) -> list[dict]:
    try:
        conn = fixtures.connect()
    except fixtures.FixtureGuardError as exc:
        pytest.skip(str(exc))
    try:
        rows = fixtures.seed_conversations(conn, auth["user_id"], count=count)
    finally:
        conn.close()
    bridge.refresh_conversations()
    return rows


def _message(rows: list[dict], index: int) -> str:
    stamp = rows[index]["title"].rsplit("-", 1)[-1]
    return f"{fixtures.MARKER} 会话 {index + 1} 用户消息 {stamp}"


def _find_row(native: NativeDriver, cid: str,
              timeout: float = 15) -> tuple[dict, str | None]:
    """在会话下拉里找一行；popover 可能更新到独立 surface，也可能留在窗口树里。"""
    deadline = time.time() + timeout
    last = ""
    while time.time() < deadline:
        for surface in ("popover", None):
            try:
                return native.find_native(f"conversation.row.{cid}", surface=surface), surface
            except NativeError as exc:
                last = str(exc)
        time.sleep(0.3)
    raise AssertionError(f"会话下拉里等不到 {cid}（{timeout}s）：{last}")


def _popover_open(native: NativeDriver) -> bool:
    payload = native.agent(
        "snapshot", "--window-id", native.main_window_id(), "--surface", "popover",
    )
    return bool(payload.get("ok"))


def _open_menu(native: NativeDriver) -> None:
    if _popover_open(native):
        return
    for _ in range(2):
        native.click_button_retry("conversation.switcher")
        deadline = time.time() + 5
        while time.time() < deadline:
            if _popover_open(native):
                return
            time.sleep(0.3)
    raise AssertionError("点会话胶囊后下拉没有打开")


def _switch_to(native: NativeDriver, bridge, cid: str) -> None:
    _open_menu(native)
    row, _ = _find_row(native, cid)
    # 点 popover 行会关弹层/抢焦点：agent-desktop 的交互策略只允许 headed。
    with native.focus():
        native.activate()
        native.click_ref(row["ref_id"], headed=True)
    wait_for(
        lambda: _chat(bridge).get("conversation_id") == cid,
        timeout=20,
        message=f"没有切到会话 {cid}（当前 {_chat(bridge).get('conversation_id')!r}）",
    )


def _wait_row_title(native: NativeDriver, cid: str, title: str, timeout: float = 10) -> None:
    """下拉行按钮的可访问名就是标题；等刷新后的名字换过来。"""
    deadline = time.time() + timeout
    last = ""
    while time.time() < deadline:
        try:
            row, _ = _find_row(native, cid, timeout=2)
        except AssertionError as exc:
            last = str(exc)
            continue
        last = row.get("name") or ""
        if last == title:
            return
        time.sleep(0.3)
    raise AssertionError(f"下拉行标题没有更新成 {title!r}（当前 {last!r}）")


@pytest.fixture(autouse=True)
def clean_tabs(bridge):
    yield
    try:
        bridge.call("close_all_tabs")
    except Exception as exc:  # noqa: BLE001 — 收尾失败不掩盖用例断言
        print(f"warning: 收尾关标签失败：{exc}")


@pytest.mark.intrusive("popover 行点击必须 headed（否则关弹层）")
def test_conversation_dropdown_switches(native, bridge, auth):
    """点顶栏会话胶囊选另一个会话；⌘⇧↑/↓ 也能切回且消息不串台。"""
    native.resize(1379, 870)
    rows = _seed(auth, bridge, count=2)

    _switch_to(native, bridge, rows[0]["id"])
    native.wait_text(_message(rows, 0), timeout=15)

    _switch_to(native, bridge, rows[1]["id"])
    native.wait_text(_message(rows, 1), timeout=15)

    # 键盘快捷键（原 deep_03）：上下方向键切会话，用种子会话替代真实 LLM 两轮对话。
    with native.focus():
        native.activate()
        native._peek_press("cmd+shift+up")
    wait_for(
        lambda: _chat(bridge).get("conversation_id") == rows[0]["id"],
        timeout=20,
        message="⌘⇧↑ 没有切到较新会话",
    )
    native.wait_text(_message(rows, 0), timeout=15)
    stale = native.agent(
        "find", "--window-id", native.main_window_id(),
        "--role", "statictext", "--text", _message(rows, 1),
    )
    assert not ((stale.get("data") or {}).get("matches") or []), "切回旧会话后仍显示新会话的消息"

    with native.focus():
        native.activate()
        native._peek_press("cmd+shift+down")
    wait_for(
        lambda: _chat(bridge).get("conversation_id") == rows[1]["id"],
        timeout=20,
        message="⌘⇧↓ 没有切到较旧会话",
    )
    native.wait_text(_message(rows, 1), timeout=15)
    stale = native.agent(
        "find", "--window-id", native.main_window_id(),
        "--role", "statictext", "--text", _message(rows, 0),
    )
    assert not ((stale.get("data") or {}).get("matches") or []), "切到旧会话后仍显示新会话的消息"


def test_conversation_new_chat(native, bridge, auth):
    """从已有会话点 +：新空白 tab、tab 数 +1；空白态再点 + 复用空 tab 不叠加。"""
    native.resize(1379, 870)
    rows = _seed(auth, bridge, count=1)
    _switch_to(native, bridge, rows[0]["id"])

    before = int(_chat(bridge).get("tab_count") or 0)
    native.click_button_retry("conversation.new")
    wait_for(lambda: int(_chat(bridge).get("tab_count") or 0) == before + 1,
             timeout=15, message="点 + 后 tab 数没有增加")
    wait_for(lambda: not _chat(bridge).get("conversation_id"),
             timeout=10, message="新 tab 不是空白会话")

    native.click_button_retry("conversation.new")
    time.sleep(0.8)
    assert int(_chat(bridge).get("tab_count") or 0) == before + 1, "空白 tab 再点 + 不应再叠一个"


def test_conversation_rename_refreshes(native, bridge, api):
    """API 改名 + 桥刷新后，下拉里显示新标题。"""
    native.resize(1379, 870)
    cid = api.create_conversation()
    title = f"UITEST-改名-{uuid.uuid4().hex[:6]}"
    try:
        api.patch(f"/api/conversations/{cid}", {"title": title})
        bridge.refresh_conversations()
        _open_menu(native)
        _find_row(native, cid)
        _wait_row_title(native, cid, title)
    finally:
        api.delete(f"/api/conversations/{cid}")


@pytest.mark.intrusive("真实 hover 才出现归档键")
def test_conversation_archive_on_hover(native, bridge, auth, api):
    """hover 会话行出现归档键：点掉后行消失、API 列表也不再返回（真实指针，需前台）。"""
    native.resize(1379, 870)
    rows = _seed(auth, bridge, count=1)
    cid = rows[0]["id"]
    _open_menu(native)
    _, surface = _find_row(native, cid)

    with native.focus():
        native.activate()
        native.hover_native(f"conversation.row.{cid}", surface=surface)
        native.wait_native(f"conversation.archive.{cid}", surface=surface, timeout=10)
        native.click_button_retry(f"conversation.archive.{cid}", surface=surface, headed=True)

    deadline = time.time() + 15
    while time.time() < deadline:
        try:
            native.find_native(f"conversation.row.{cid}", surface=surface)
        except NativeError:
            break
        time.sleep(0.3)
    else:
        raise AssertionError("归档后会话行还留在下拉里")

    data = api.get("/api/conversations?limit=100") or {}
    ids = [conv.get("id") for conv in data.get("conversations") or []]
    assert cid not in ids, "归档后 API 列表仍返回该会话"


@pytest.mark.intrusive("⌘N 全局快捷键")
def test_conversation_new_chat_shortcut(native, bridge, auth):
    """⌘N 从已有会话新建空白 tab（真实键盘，需前台）。"""
    native.resize(1379, 870)
    rows = _seed(auth, bridge, count=1)
    _switch_to(native, bridge, rows[0]["id"])

    before = int(_chat(bridge).get("tab_count") or 0)
    with native.focus():
        native.activate()
        native._peek_press("cmd+n")
    wait_for(lambda: int(_chat(bridge).get("tab_count") or 0) == before + 1,
             timeout=15, message="⌘N 后 tab 数没有增加")
    wait_for(lambda: not _chat(bridge).get("conversation_id"),
             timeout=10, message="⌘N 新 tab 不是空白会话")
