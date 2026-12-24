"""Fork & Rewind：macOS 用户消息右键菜单、确认框与 rewind 落库/界面刷新基线。

数据工厂直写自起测试 SQLite（两轮 + 内部 tool 轮）；交互走真实右键菜单与
确认 dialog（intrusive，会抢焦点）；只断言菜单/确认/结果，不依赖真实 LLM。
"""

from __future__ import annotations

import time

import pytest

from uitest.drivers.bridge_client import wait_for
from uitest.drivers.native import NativeDriver, NativeError
from uitest.targets.xhan_helper import fixtures


def _chat(bridge) -> dict:
    return bridge.state().get("chat") or {}


def _seed(auth, bridge) -> dict:
    try:
        conn = fixtures.connect()
    except fixtures.FixtureGuardError as exc:
        pytest.skip(str(exc))
    try:
        fixture = fixtures.seed_fork_rewind_conversation(conn, auth["user_id"])
    finally:
        conn.close()
    bridge.refresh_conversations()
    return fixture


def _cleanup(conv_id: str) -> None:
    try:
        conn = fixtures.connect()
    except fixtures.FixtureGuardError:
        return
    try:
        conn.execute("DELETE FROM postprocess_states WHERE scope_type = 'conversation' AND scope_id = ?", (conv_id,))
        conn.execute("DELETE FROM messages WHERE conversation_id = ?", (conv_id,))
        conn.execute("DELETE FROM conversations WHERE id = ?", (conv_id,))
        conn.commit()
    finally:
        conn.close()


@pytest.fixture(autouse=True)
def _cleanup_modal(native):
    """失败也关掉确认框 / 菜单，别把 app-modal 留给下一条。"""
    yield
    try:
        native.dismiss_sheets()
        native.close_menu()
    except Exception as exc:  # noqa: BLE001 — 收尾失败不掩盖原失败
        print(f"warning: 清理确认框/菜单失败：{exc}")


def _wait_gone(native: NativeDriver, native_id: str, timeout: float = 15) -> None:
    deadline = time.time() + timeout
    while time.time() < deadline:
        try:
            native.find_native(native_id)
        except NativeError:
            return
        time.sleep(0.3)
    raise AssertionError(f"{native_id} 过了 {timeout}s 还在")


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


def _find_row(native: NativeDriver, cid: str,
              timeout: float = 15) -> tuple[dict, str | None]:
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


def _wait_user_menu(native: NativeDriver) -> list[str]:
    def labels() -> list[str] | None:
        got = native.menu_label_list()
        return got if "从此消息分叉" in got and "回退到此消息" in got else None

    return wait_for(labels, timeout=10, message="user 消息右键菜单没有出现两项")


def _choose_menu_item(native: NativeDriver, item: str) -> None:
    match, snapshot = native.wait_menu_item(item)
    native.peek_click(snapshot, match["id"])


@pytest.mark.intrusive("右键菜单 + 确认框")
def test_fork_rewind_message_menu(native, bridge, auth, api):
    """用户消息右键有分叉/回退且顺序正确；非 user 无两项；回退确认取消不变、
    确认后隐藏目标 user 消息本身及之后尾部（保留更早历史）；
    fork 到 user 消息后新 tab 打开且历史不含目标 user 消息、输入框预填目标文字。"""
    native.resize(1379, 870)
    fixture = _seed(auth, bridge)
    cid = fixture["id"]
    ids = fixture["message_ids"]
    fork_cid = None
    try:
        _switch_to(native, bridge, cid)
        native.wait_native(f"message.row.{ids['user1']}", timeout=20)
        native.wait_native(f"message.row.{ids['assistant2']}", timeout=20)

        # 1) 用户消息菜单：文案/顺序（复制、调试、分叉、回退），关闭菜单。
        with native.focus():
            native.activate()
            native.right_click_native(f"message.row.{ids['user1']}")
            labels = _wait_user_menu(native)
            for wanted in ("复制内容", "调试此消息", "从此消息分叉", "回退到此消息"):
                assert wanted in labels, f"菜单缺少 {wanted!r}：{labels}"
            order = [labels.index(x) for x in
                     ("复制内容", "调试此消息", "从此消息分叉", "回退到此消息")]
            assert order == sorted(order), f"菜单顺序不对：{labels}"
            native.close_menu()
            wait_for(
                lambda: "从此消息分叉" not in native.menu_labels(),
                timeout=8,
                message="右键菜单没有关闭",
            )

        # 2) 非 user 消息行右键不出现分叉/回退（assistant1 位于 user1 之后）。
        with native.focus():
            native.activate()
            try:
                native.right_click_native(f"message.row.{ids['assistant1']}")
            except NativeError as exc:
                # 没有 contextMenu 的行可能无法 AXShowMenu：只要没弹出我们的菜单即可。
                print(f"info: assistant 行右键未弹出菜单：{exc}")
            time.sleep(0.4)
            labels = native.menu_label_list()
            assert "从此消息分叉" not in labels and "回退到此消息" not in labels, labels
            try:
                native.close_menu()
            except NativeError as exc:
                print(f"info: 关闭 assistant 菜单失败：{exc}")
            wait_for(
                lambda: "从此消息分叉" not in native.menu_labels(),
                timeout=5,
                message="assistant 行菜单残留",
            )

        # 3) 回退 → 确认框取消：消息与库不变。
        with native.focus():
            native.activate()
            native.right_click_native(f"message.row.{ids['user1']}")
            _wait_user_menu(native)
            _choose_menu_item(native, "回退到此消息")
            wait_for(
                lambda: native.peek_has_button("取消") and native.peek_has_button("回退"),
                timeout=12,
                message="回退确认框没有出现",
            )
            assert "回退到此消息？" in native.menu_labels(), native.menu_labels()
            native.click_named_button("取消", surface="sheet")
            wait_for(
                lambda: not native.peek_has_button("取消"),
                timeout=10,
                message="确认框没有关闭",
            )
        for key in ("user1", "assistant1", "user2", "assistant2"):
            native.wait_native(f"message.row.{ids[key]}", timeout=5)
        assert [m["id"] for m in api.messages(cid)] == [
            ids["user1"], ids["assistant1"], ids["user2"], ids["assistant2"]
        ], "取消回退后消息不应变化"

        # 4) 回退 → 确认：目标 user2 自身与其后 assistant2 隐藏，更早的 user1/assistant1 保留。
        with native.focus():
            native.activate()
            native.right_click_native(f"message.row.{ids['user2']}")
            _wait_user_menu(native)
            _choose_menu_item(native, "回退到此消息")
            wait_for(lambda: native.peek_has_button("回退"), timeout=12, message="回退确认框没有出现")
            native.click_named_button("回退", surface="sheet")
            wait_for(
                lambda: not native.peek_has_button("回退"),
                timeout=12,
                message="确认回退后确认框没有关闭",
            )
        wait_for(
            lambda: [m["id"] for m in api.messages(cid)] == [ids["user1"], ids["assistant1"]],
            timeout=15,
            message="回退后后端消息没有只剩更早的 user1+assistant1（目标 user2 自身隐藏）",
        )
        for key in ("user2", "assistant2"):
            _wait_gone(native, f"message.row.{ids[key]}")
        native.wait_native(f"message.row.{ids['user1']}", timeout=5)
        native.wait_native(f"message.row.{ids['assistant1']}", timeout=5)
        for key in ("user2", "assistant2"):
            stale = native.agent(
                "find", "--window-id", native.main_window_id(),
                "--role", "statictext", "--text", fixture["texts"][key],
            )
            assert not ((stale.get("data") or {}).get("matches") or []), f"回退后目标/旧尾部仍显示：{key}"
        # 底层更早的 tool 行仍在目标 user2 之前，应保持可见（status=1；前端分页不展示 tool 行）。
        conn = fixtures.connect()
        try:
            row = conn.execute(
                "SELECT status FROM messages WHERE id = ?", (ids["tool1"],)
            ).fetchone()
            assert row and int(row[0]) == 1, f"更早的 tool 行不应被隐藏：{dict(row) if row else None}"
        finally:
            conn.close()

        # 5) fork 到 user1（rewind 后仍在的 user 消息）：新 tab 打开、历史不含目标 user 消息、
        #    输入框预填目标文字（目标消息 exclusive；异步图片字节构造不在 UI 队列断言范围）。
        with native.focus():
            native.activate()
            native.right_click_native(f"message.row.{ids['user1']}")
            _wait_user_menu(native)
            _choose_menu_item(native, "从此消息分叉")
        wait_for(
            lambda: _chat(bridge).get("conversation_id") not in ("", cid),
            timeout=20,
            message="fork 后没有切到新会话 tab",
        )
        fork_cid = _chat(bridge).get("conversation_id")
        assert fork_cid and fork_cid != cid, f"fork 新会话 id 异常：{fork_cid!r}"
        wait_for(
            lambda: _chat(bridge).get("draft_text") == fixture["texts"]["user1"],
            timeout=15,
            message=f"fork 新会话输入框未预填目标 user1 文本（实际 {_chat(bridge).get('draft_text')!r}）",
        )
        assert api.messages(fork_cid) == [], f"fork 新会话历史不应包含目标 user 消息：{api.messages(fork_cid)}"
        _wait_gone(native, f"message.row.{ids['user1']}")
        # 源会话在另一个 tab 保留此前的可见历史（user1+assistant1），fork 不应修改源会话。
        assert [m["id"] for m in api.messages(cid)] == [ids["user1"], ids["assistant1"]], "fork 不应修改源会话"
        _switch_to(native, bridge, cid)
    finally:
        if fork_cid:
            _cleanup(fork_cid)
        _cleanup(cid)
        try:
            bridge.refresh_conversations()
        except Exception as exc:  # noqa: BLE001 — 清理后的刷新失败不掩盖原失败
            print(f"warning: 清理后刷新会话列表失败：{exc}")
