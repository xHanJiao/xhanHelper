"""真实功能旅程（仅远程模式：连 `make dev` 的 dev 服务器）。

与底座用例不同，这里走真实链路：输入栏 → SSE → LLM → 工具 → MySQL → UI 回显。
每次运行用独立测试用户（`dev_auth.py` 注册并注入），不碰正常 dev/prod 账号。

普通 `run_uitest.sh` 是本地隔离后端 + 假 key，没有 dev 服务器，整套跳过并写明原因；
验收门 `--ship` / 调试 `--dev-server` 才会真正执行。
"""

from __future__ import annotations

import json
import os
import time
import urllib.request
import uuid
from pathlib import Path

import pytest

from native import NativeDriver, tools_available

REMOTE = os.environ.get("XHAN_UITEST_REMOTE_SERVER") == "1"
SERVER = os.environ.get("XHAN_UITEST_DEV_SERVER", "http://localhost:8080")
AUTH_FILE = os.environ.get("XHAN_UITEST_AUTH_FILE", "")
SLUG = os.environ.get("XHAN_UITEST_SLUG", "uitest-probe")
ROOT = Path(__file__).resolve().parents[5]
INSTANCE = ROOT / ".opencode/uitest/instances" / f"{SLUG}.json"

pytestmark = pytest.mark.skipif(
    not REMOTE, reason="真实旅程需要 make dev（:8080）；普通 run_uitest.sh 用本地假后端，不做假绿"
)

TURN_TIMEOUT = 150


@pytest.fixture(scope="module")
def auth() -> dict:
    path = Path(AUTH_FILE)
    if not REMOTE or not path.is_file():
        pytest.fail(f"缺测试用户凭据（{AUTH_FILE}）；应由 run_uitest.sh --ship/--dev-server 生成")
    return json.loads(path.read_text())


@pytest.fixture(scope="module")
def native(bridge) -> NativeDriver:
    if not tools_available():
        pytest.fail("缺 agent-desktop / peekaboo；原生旅程不能静默跳过")
    if not INSTANCE.is_file():
        pytest.fail(f"缺实例清单：{INSTANCE}")
    instance = json.loads(INSTANCE.read_text())
    if not instance.get("remote_server"):
        pytest.fail("实例不是远程测试模式（build_instance.sh 少了 --remote-server）")
    if not instance.get("pid"):
        pytest.fail("实例清单没有 pid")
    return NativeDriver(instance, bridge)


def _api(auth: dict, method: str, path: str, body: dict | None = None, timeout: float = 30):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(SERVER + path, data=data, method=method)
    req.add_header("Authorization", f"Bearer {auth['token']}")
    if data is not None:
        req.add_header("Content-Type", "application/json")
    with urllib.request.urlopen(req, timeout=timeout) as resp:
        payload = json.loads(resp.read().decode())
    if payload.get("status") == "error":
        raise AssertionError(f"{method} {path} 失败：{payload.get('errMsg') or payload.get('error')}")
    return payload.get("data")


def _conversations(auth: dict) -> list[dict]:
    data = _api(auth, "GET", "/api/conversations?limit=10") or {}
    return data.get("conversations") or []


def _wait_message(auth: dict, needle: str, role: str, timeout: float = TURN_TIMEOUT):
    """轮询会话消息，等落库的目标文本；返回 (conversation, message)。"""
    deadline = time.time() + timeout
    last = "还没有会话"
    while time.time() < deadline:
        convs = _conversations(auth)
        last = f"会话数 {len(convs)}"
        for conv in convs:
            msgs = _api(auth, "GET", f"/api/conversations/{conv['id']}/messages") or []
            for msg in msgs:
                if msg.get("role") == role and needle in (msg.get("content") or ""):
                    return conv, msg
        time.sleep(1)
    pytest.fail(f"{role} 消息里等不到 {needle!r}（{timeout}s，最后：{last}）")


def _wait_document(auth: dict, title: str, timeout: float = TURN_TIMEOUT) -> dict:
    deadline = time.time() + timeout
    last = ""
    while time.time() < deadline:
        data = _api(auth, "GET", "/api/documents?limit=20") or {}
        docs = data.get("documents") or []
        last = f"文档数 {len(docs)}"
        for doc in docs:
            if doc.get("title") == title:
                return doc
        time.sleep(1)
    pytest.fail(f"文档列表里等不到「{title}」（{timeout}s，最后：{last}）")


def _wait_sidebar_active(bridge, tab_id: str, timeout: float = 20) -> None:
    """右侧栏必须真的切到目标 tab：证明阅读器在前台，而不是列表卡片文本碰巧命中。"""
    deadline = time.time() + timeout
    last = ""
    while time.time() < deadline:
        state = bridge.state()
        last = str((state.get("sidebar") or {}).get("active_tab_id") or "")
        if last == tab_id:
            return
        time.sleep(0.3)
    pytest.fail(f"右栏没有切到 {tab_id}（当前：{last or '无'}）")


def _send(native: NativeDriver, text: str) -> None:
    native.clear_native("chat.input")
    native.type_native("chat.input", text)
    # 发送键要等 SwiftUI 把绑定刷新成非空才可用。
    send = native.wait_native("chat.send", timeout=15)
    deadline = time.time() + 15
    while time.time() < deadline:
        state = native.agent("is", "--property", "enabled", send["ref_id"])
        data = state.get("data")
        enabled = data.get("result", data.get("enabled")) if isinstance(data, dict) else data
        if enabled:
            break
        time.sleep(0.3)
    else:
        pytest.fail("发送按钮一直不可用：文字没有进入输入框绑定")
    native.click_native("chat.send")


def test_journey_01_chat_stream_and_persist(native, bridge, auth):
    """聊天：输入 → 真实 SSE 流式 → 气泡回显 → 消息落 MySQL。"""
    needle = f"UI_TEST_OK_{uuid.uuid4().hex[:8]}"
    text = f"只回复 {needle} 这一串，不要加别的。"

    _send(native, text)

    # UI 首证：助手气泡出现标记（流式结束后仍是同一段文本）。
    native.wait_text(needle, timeout=TURN_TIMEOUT)

    # 落库二证：同一标记出现在该测试用户的 MySQL 消息里。
    conv, msg = _wait_message(auth, needle, role="assistant")
    assert conv["id"], "会话 id 为空"
    assert msg.get("status") == 1, f"消息状态不是正常：{msg.get('status')}"


def test_journey_02_document_create_and_open(native, bridge, auth):
    """文档：聊天触发 document 工具 → 真写 MySQL → 右栏列表 → 打开阅读器。"""
    stamp = time.strftime("%H%M%S")
    title = f"UI 测试文档 {stamp}"
    body = f"UI_TEST_DOC_BODY_{stamp}"

    _send(
        native,
        f"用 document 工具创建一篇文档并保存：标题是「{title}」，"
        f"正文第一行写「{body}」，audience 用 finished。建好后只回复 DONE。",
    )

    doc = _wait_document(auth, title)
    assert body in (doc.get("content") or ""), "文档正文没有写进 MySQL"

    # 右栏文档列表：真实渲染这条 DB 记录。
    native.click_native("topbar.open-文档")
    native.wait_native(f"document.row.{doc['id']}", timeout=30)

    # 点开卡片 → 阅读器 tab；右栏 active tab 与正文 AX 文本一起证明阅读器真的加载了这篇文档。
    native.click_native(f"document.row.{doc['id']}")
    native.wait_native(f"browser.tab.document:{doc['id']}", timeout=30)
    _wait_sidebar_active(bridge, f"document:{doc['id']}")
    native.wait_text(body, timeout=30)
