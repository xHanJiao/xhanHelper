"""真实功能旅程（仅远程模式：连自起或显式外部 dev 后端）。

与底座用例不同，这里走真实链路：输入栏 → SSE → LLM → 工具 → 测试库 → UI 回显。
每次运行用独立测试用户（`dev_auth.py` 注册并注入），不碰正常 dev/prod 账号。

普通 `run_uitest.sh` 是本地隔离后端 + 假 key，没有 dev 服务器，整套跳过并写明原因；
验收门 `--ship` / 调试 `--dev-server` 才会真正执行。
"""

from __future__ import annotations

import json
import os
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid

import pytest

from uitest.drivers.bridge_client import wait_for
from uitest.drivers.native import NativeDriver, NativeError
from uitest.targets.xhan_helper import fixtures

REMOTE = os.environ.get("XHAN_UITEST_REMOTE_SERVER") == "1"
SERVER = os.environ.get("XHAN_UITEST_DEV_SERVER", "http://localhost:8080")

pytestmark = pytest.mark.skipif(
    not REMOTE, reason="真实旅程需要 dev 后端（--ship 自起 / --dev-server 复用）；普通 run_uitest.sh 用本地假后端，不做假绿"
)

TURN_TIMEOUT = 150
FAKE_IMAGE_GEN = os.environ.get("XHAN_UITEST_FAKE_IMAGE_GEN") == "1"


@pytest.fixture(autouse=True)
def _require_remote_instance(native):
    if not native.instance.get("remote_server"):
        pytest.fail("实例不是远程测试模式（build_instance.sh 少了 --remote-server）")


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


def _wait_image_card(auth: dict, timeout: float = TURN_TIMEOUT, min_cards: int = 1):
    """轮询会话消息，等一条带至少 min_cards 张 image_cards 的 assistant 消息。"""
    deadline = time.time() + timeout
    last = "还没有会话"
    while time.time() < deadline:
        convs = _conversations(auth)
        last = f"会话数 {len(convs)}"
        for conv in convs:
            msgs = _api(auth, "GET", f"/api/conversations/{conv['id']}/messages") or []
            for msg in reversed(msgs):
                cards = msg.get("image_cards") or []
                if msg.get("role") == "assistant" and len(cards) >= min_cards:
                    return conv, msg, cards
        time.sleep(1)
    pytest.fail(f"等不到 image_cards（{timeout}s，最后：{last}）")


def _wait_artifact(auth: dict, title: str, timeout: float = TURN_TIMEOUT) -> dict:
    """轮询消息里的 artifacts 引用（服务端读 artifacts_json 展开），等指定标题的灵阅页。"""
    deadline = time.time() + timeout
    last = "还没有会话"
    while time.time() < deadline:
        convs = _conversations(auth)
        last = f"会话数 {len(convs)}"
        for conv in convs:
            msgs = _api(auth, "GET", f"/api/conversations/{conv['id']}/messages") or []
            for msg in reversed(msgs):
                for ref in msg.get("artifacts") or []:
                    if ref.get("title") == title and ref.get("id"):
                        return ref
        time.sleep(1)
    pytest.fail(f"消息 artifacts 里等不到「{title}」（{timeout}s，最后：{last}）")


def _tool_calls(auth: dict, conv_id: str) -> list[tuple[str, dict]]:
    """汇总会话里所有 assistant 消息的 tool_calls_json，返回 (函数名, 已解析参数)。"""
    msgs = _api(auth, "GET", f"/api/conversations/{conv_id}/messages") or []
    calls: list[tuple[str, dict]] = []
    for msg in msgs:
        raw = msg.get("tool_calls_json")
        if not raw:
            continue
        try:
            items = json.loads(raw)
        except json.JSONDecodeError:
            pytest.fail(f"tool_calls_json 不是合法 JSON：{raw[:300]}")
        for item in items:
            fn = item.get("function") or {}
            args = fn.get("arguments") or "{}"
            if isinstance(args, str):
                try:
                    args = json.loads(args)
                except json.JSONDecodeError:
                    pytest.fail(f"tool call arguments 不是合法 JSON：{args[:300]}")
            calls.append((fn.get("name") or "", args if isinstance(args, dict) else {}))
    return calls


def _fake_ark_requests() -> list[dict]:
    path = os.environ.get("XHAN_UITEST_FAKE_ARK_LOG", "")
    if not path:
        pytest.fail("XHAN_UITEST_FAKE_ARK_LOG 未设置（只有自起后端才启动假方舟）")
    if not os.path.exists(path):
        pytest.fail(f"假方舟请求日志不存在：{path}")
    with open(path, encoding="utf-8") as f:
        return [json.loads(line) for line in f if line.strip()]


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


def _wait_bill(auth: dict, item: str, timeout: float = TURN_TIMEOUT) -> dict:
    deadline = time.time() + timeout
    last = ""
    while time.time() < deadline:
        path = "/api/bills?limit=50&keyword=" + urllib.parse.quote(item)
        bills = (_api(auth, "GET", path) or {}).get("bills") or []
        last = f"账单数 {len(bills)}"
        for bill in bills:
            if bill.get("item") == item:
                return bill
        time.sleep(1)
    pytest.fail(f"账单列表里等不到「{item}」（{timeout}s，最后：{last}）")


def _wait_memory(auth: dict, needle: str = "", timeout: float = TURN_TIMEOUT) -> dict | None:
    """等当前测试用户里正文含 needle 的记忆；超时返回 None（由调用方决定是否补一句）。

    全量回归共用一个测试用户，别的旅程也会写记忆，所以不能只取列表第一条。
    """
    deadline = time.time() + timeout
    while time.time() < deadline:
        memories = (_api(auth, "GET", "/api/memories?limit=50") or {}).get("memories") or []
        for memory in memories:
            if needle in (memory.get("memory_value") or ""):
                return memory
        time.sleep(1)
    return None


def _wait_memory_or_nudge(native: NativeDriver, auth: dict, text: str) -> dict:
    """等记忆；模型偶尔只做完第一步，就补一句让它补记（仍只验证数据，不关心措辞）。"""
    memory = _wait_memory(auth, "不吃香菜", timeout=90)
    if memory is None:
        _send(
            native,
            "还差一步：调用 record_memory 记一条长期偏好，topic 写「饮食」，"
            f"summary 写「{text}」，facts 照抄「我不吃香菜」，记完只回复 DONE。",
        )
        memory = _wait_memory(auth, "不吃香菜")
    if memory is None:
        pytest.fail("记忆列表里等不到含「不吃香菜」的记录")
    return memory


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
    # 发送键要等 SwiftUI 把绑定刷新成非空才可用；每次重取 ref，旧 ref 会在重渲染后失效。
    deadline = time.time() + 15
    while time.time() < deadline:
        send = native.wait_native("chat.send", timeout=5)
        state = native.agent("is", "--property", "enabled", send["ref_id"])
        data = state.get("data")
        enabled = data.get("result", data.get("enabled")) if isinstance(data, dict) else data
        if enabled:
            # 发送瞬间 SwiftUI 会重建 AX 表层，旧 ref 的点击偶发 STALE_REF；
            # click_button_retry 每次重新找 fresh ref 再点。
            native.click_button_retry("chat.send")
            return
        time.sleep(0.3)
    pytest.fail("发送按钮一直不可用：文字没有进入输入框绑定")


def _fresh_conversation(native: NativeDriver, bridge) -> None:
    """切到空白会话：同分片前面的用例会在当前会话里留下卡片/相反指令，污染本条请求。"""
    native.click_button_retry("conversation.new")
    wait_for(
        lambda: not (bridge.state().get("chat") or {}).get("conversation_id"),
        timeout=15,
        message="新建会话超时",
    )


def test_journey_01_chat_stream_and_persist(native, bridge, auth):
    """聊天：输入 → 真实 SSE 流式 → 气泡回显 → 消息落库。"""
    needle = f"UI_TEST_OK_{uuid.uuid4().hex[:8]}"
    text = f"只回复 {needle} 这一串，不要加别的。"

    _send(native, text)

    # UI 首证：助手气泡出现标记（流式结束后仍是同一段文本）。
    native.wait_text(needle, timeout=TURN_TIMEOUT)

    # 落库二证：同一标记出现在该测试用户的消息里。
    conv, msg = _wait_message(auth, needle, role="assistant")
    assert conv["id"], "会话 id 为空"
    assert msg.get("status") == 1, f"消息状态不是正常：{msg.get('status')}"


def test_journey_02_document_create_and_open(native, bridge, auth):
    """文档 + 灵阅：task(content) worker 写两种产物 → 文档卡/消息 artifacts → 右栏列表与阅读器。"""
    _fresh_conversation(native, bridge)
    native.resize(1379, 870)  # 卡片槽两张卡在窄窗会折叠成叠卡，AX 查不到被叠的那张
    stamp = time.strftime("%H%M%S")
    title = f"UI 测试文档 {stamp}"
    page_title = f"UI 测试页面 {stamp}"
    body = f"UI_TEST_DOC_BODY_{stamp}"

    _send(
        native,
        f"用 task 工具（tools=[\"content\"]）做两件事："
        f"1) 创建文档并保存，标题是「{title}」，正文第一行写「{body}」，audience 用 finished；"
        f"2) 用 html.create 建一个灵阅页面展示这篇文档，标题用「{page_title}」，tags 用「测试」。"
        f"worker 全部完成后你只回复 DONE。",
    )

    doc = _wait_document(auth, title)
    assert body in (doc.get("content") or ""), "文档正文没有写进库"

    # worker 的写要同时落到文档卡与消息 artifacts（卡片数据源；单卡 AX 由 journey_07 覆盖，
    # 这里两张卡在窄栏会折叠/横向滚动，第二条不一定在 AX 树里）。
    art = _wait_artifact(auth, page_title)
    card = f"chat.document-card.{doc['id']}"
    native.wait_native(card, timeout=30)
    native.click_native("topbar.open-灵阅")
    native.wait_native(f"artifact.row.{art['id']}", timeout=30)

    # 右栏文档列表：真实渲染这条 DB 记录。
    native.click_native("topbar.open-文档")
    native.wait_native(f"document.row.{doc['id']}", timeout=30)

    # 点开列表行 → 阅读器 tab；右栏 active tab 与正文 AX 文本一起证明阅读器真的加载了这篇文档。
    native.click_native(f"document.row.{doc['id']}")
    native.wait_native(f"browser.tab.document:{doc['id']}", timeout=30)
    _wait_sidebar_active(bridge, f"document:{doc['id']}")
    native.wait_text(body, timeout=30)

    # 切到别的面板，再点聊天里的文档卡：卡片自己也能把阅读器叫回来。
    native.click_native("topbar.open-账单")
    _wait_sidebar_active(bridge, "panel:账单")
    if native.state().get("frontmost") != native.bundle_id:
        native.activate()  # 后台时点卡片会触发 focus policy 拒绝
    native.click_native(card)
    native.wait_native(f"browser.tab.document:{doc['id']}", timeout=30)
    _wait_sidebar_active(bridge, f"document:{doc['id']}")
    native.wait_text(body, timeout=30)


@pytest.mark.skipif(
    not FAKE_IMAGE_GEN,
    reason="生图旅程只在自起后端（假方舟）时跑；--dev-server 复用 make dev 会打真实 Ark，跳过",
)
def test_journey_03_image_gen_card(native, bridge, auth):
    """生图：UI → image_gen 工具 → 假方舟出图 → 卡片渲染 + 消息落库 + 私有原图鉴权。

    顺带回归「图片面板停在顶部时，轮末自动合并新图」——不点刷新，也不重开面板。
    """
    # 先打开图片面板并停在顶部：这正是旧 bug 的场景（面板常驻，聊天写入后不重挂）
    native.resize(1379, 870)
    native.click_button_retry("topbar.open-图片")
    _wait_sidebar_active(bridge, "panel:图片")

    _send(
        native,
        "用 image_gen 工具生成一张图：一只橘猫坐在窗台上看夕阳，"
        "比例 4:3，分辨率 1K；直接生成，不要再问我。",
    )

    # 卡片先以「正在生成图片…」占位出现；identifier 证明 Swift 卡片真的渲染了。
    native.wait_native("chat.image-card", timeout=TURN_TIMEOUT)

    conv, msg, cards = _wait_image_card(auth)
    card = cards[0]
    assert card.get("available") is True, f"图片未标记可用：{card}"
    assert card.get("ratio") == "4:3", f"比例不对：{card}"
    assert card.get("resolution") == "1K", f"分辨率不对：{card}"
    assert (card.get("width"), card.get("height")) == (1152, 864), f"尺寸不对：{card}"

    raw = msg.get("tool_calls_json") or ""
    assert "image_gen__generate_image" in raw, f"没有调用生图工具：{raw[:400]}"
    assert conv["id"], "会话 id 为空"

    # 私有原图：带 token 能下，裸链 401（与公开图床分开）。
    url = SERVER + card["url"]
    request = urllib.request.Request(url, headers={"Authorization": f"Bearer {auth['token']}"})
    with urllib.request.urlopen(request, timeout=30) as response:
        assert response.status == 200
        assert (response.headers.get("Content-Type") or "").startswith("image/")
    with pytest.raises(urllib.error.HTTPError) as exc:
        urllib.request.urlopen(url, timeout=30)
    assert exc.value.code == 401, f"私有原图未鉴权，HTTP {exc.value.code}"

    # UI 最终态：下载按钮只在 ready 出现（生成中那一格是「停止」），用它证明卡面已翻到已生成。
    native.wait_native("chat.image-card.download", timeout=60)

    # 不点刷新、不重开面板：轮末（.chatTurnEnded）应让可见的图片面板自己把新图合到顶部。
    native.wait_native(f"image.tile.{card['id']}", timeout=60)


@pytest.mark.skipif(
    not FAKE_IMAGE_GEN,
    reason="图生图旅程只在自起后端（假方舟）时跑；--dev-server 复用 make dev 会打真实 Ark，跳过",
)
def test_journey_04_image_edit_card(native, bridge, auth):
    """图生图：先生成 → edit_image 基于刚生成的图改风格 → 第二张卡 + 参考图进请求。"""
    # fake-ark 日志跨 journey 追加；只检查本次新增的请求，避免 journey_03 的旧行把断言洗绿。
    before = len(_fake_ark_requests())
    _send(
        native,
        "这是两个步骤，必须都做：1. 用 image_gen 的 generate_image 生成一张橘猫坐在窗台上的图，"
        "比例 4:3，分辨率 1K；2. 用 image_gen 的 edit_image，image_ids 填第 1 步返回的图片 id，"
        "prompt 写「把这只猫改成水墨风格，保持构图」，不要传 ratio。两步都完成后只回复 DONE。",
    )

    conv, _, cards = _wait_image_card(auth, min_cards=2)
    assert len(cards) >= 2, f"只拿到 {len(cards)} 张：{cards}"

    calls = _tool_calls(auth, conv["id"])
    names = [name for name, _ in calls]
    assert "image_gen__generate_image" in names, f"没有生成图：{names}"
    edit = next((args for name, args in calls if name == "image_gen__edit_image"), None)
    assert edit is not None, f"没有调用 edit_image：{names}"
    image_ids = edit.get("image_ids") or []
    assert image_ids, f"edit_image 没有传参考图 id：{edit}"
    generated_ids = {c["id"] for c in cards[:-1]}
    assert set(image_ids).issubset(generated_ids), f"edit_image 用了本会话之外的 id：{edit}"

    added = _fake_ark_requests()[before:]
    assert any(r.get("has_image") for r in added), f"本次没有带参考图的请求：{added}"
    assert any(not r.get("has_image") for r in added), f"本次第一次生成不该带参考图：{added}"
    edit_requests = [r for r in added if r.get("has_image")]
    assert edit_requests, f"本次没有图生图请求：{added}"
    assert all(r.get("size") == "1K" for r in edit_requests), (
        f"edit 不传 ratio 时应按分辨率档位传 1K：{edit_requests}"
    )

    assert all(c.get("available") is True for c in cards), f"有卡片未标记可用：{cards}"
    edit_card = cards[-1]
    assert edit_card.get("available") is True, f"编辑图未标记可用：{edit_card}"
    assert edit_card["id"] not in generated_ids, "编辑图复用了原图 asset id（夹具/去重问题）"
    assert (edit_card.get("width"), edit_card.get("height")) == (1152, 864), f"尺寸不对：{edit_card}"

    native.wait_native("chat.image-card.download", timeout=60)


@pytest.mark.regress
@pytest.mark.slow
def test_journey_05_bill_and_memory_cards(native, bridge, auth):
    """账单/记忆卡片：真实写库 → 两张分栏卡 → 点账单开列表、点记忆弹详情。"""
    stamp = time.strftime("%H%M%S")
    item = f"UI账单{stamp}"
    memory_text = "我不吃香菜，点外卖时总会备注不要香菜"
    amount_text = "¥12.34"

    _fresh_conversation(native, bridge)
    native.resize(1379, 870)
    _send(
        native,
        "请连续完成两件事，不要问我、不要先解释："
        f"1）调用 bookkeeping 的 create_bill 记一笔账：item 写「{item}」，amount 12.34，"
        "category1「餐饮」，category2「堂食」，consume_type「一次性」，owner「测试」，date 用今天。"
        "2）调用 record_memory 记一条长期偏好：topic 写「饮食」，"
        f"summary 写「{memory_text}」，facts 照抄用户原话「我不吃香菜」。"
        "两件都做完后只回复 DONE。",
    )

    bill = _wait_bill(auth, item)
    assert bill.get("amount") == 12.34, f"账单金额不对：{bill}"
    assert (bill.get("category1"), bill.get("category2")) == ("餐饮", "堂食"), f"账单分类不对：{bill}"

    memory = _wait_memory_or_nudge(native, auth, memory_text)
    value = memory.get("memory_value") or ""
    assert value, f"记忆正文为空：{memory}"

    # UI 首证：两张卡都渲染了，且展示的是服务端权威内容。
    # SwiftUI 把卡内标题/正文合并进 Button 的 AX name（中间以「、」拼接），
    # 所以按 native_id 取卡再核对 name，不要等独立 statictext。
    bill_card = native.wait_native("chat.bill-card", timeout=TURN_TIMEOUT)
    bill_name = bill_card.get("name") or ""
    assert item in bill_name, f"账单卡没显示项目：{bill_name!r}"
    assert amount_text in bill_name, f"账单卡没显示金额：{bill_name!r}"

    def _reveal_memory_card(timeout: float = 5) -> dict:
        """同轮两张卡按可用宽收起时，第二张藏在卡背后面：点开卡背再取。"""
        try:
            return native.wait_native("chat.memory-card", timeout=timeout)
        except NativeError:
            deck, _ = _deck_match_near(native, item)
            native.click_ref(deck["ref_id"])
            return native.wait_native("chat.memory-card", timeout=TURN_TIMEOUT)

    memory_card = _reveal_memory_card()
    memory_name = memory_card.get("name") or ""
    assert value in memory_name, f"记忆卡没显示正文：{memory_name!r}"

    # 点账单卡 → 右栏切到账单列表，行里能看到刚才那笔。
    native.click_native("chat.bill-card")
    _wait_sidebar_active(bridge, "panel:账单")
    native.wait_text(item, timeout=30)

    # 点记忆卡 → 右栏切到记忆列表，并弹出该条详情。
    # 展开态 8s 自动收起，期间右栏切换也可能重排：点之前再确认一次卡面在。
    _reveal_memory_card(timeout=2)
    native.click_native("chat.memory-card")
    _wait_sidebar_active(bridge, "panel:记忆")
    native.wait_native("memory.detail", timeout=30)


def _wait_card_rects(native: NativeDriver, identifier: str, needles: list[str],
                     timeout: float = TURN_TIMEOUT) -> dict[str, dict]:
    """等指定卡片的 AX bounds；同名 identifier 可能命中多张卡，按卡面文字认。"""
    deadline = time.time() + timeout
    last = ""
    while time.time() < deadline:
        try:
            matches = native.find_all_native(identifier)
        except Exception as exc:  # noqa: BLE001 — 流式期卡片还没进 AX 树是正常态
            last = str(exc)
            time.sleep(0.5)
            continue
        found: dict[str, dict] = {}
        for match in matches:
            name = match.get("name") or ""
            for needle in needles:
                if needle in name and needle not in found:
                    found[needle] = native.bounds_of(match)
        last = f"命中 {len(found)}/{len(needles)}：{sorted(found)}"
        if len(found) == len(needles):
            return found
        time.sleep(0.5)
    pytest.fail(f"等不到卡片 {needles}（{timeout}s，最后：{last}）")


def _ensure_sidebar(native: NativeDriver, bridge, open_: bool) -> None:
    """把右栏切到指定开合状态（卡片条的可视宽由它决定：窄窗 + 右栏开 = 聊天区最小）。"""
    def is_open() -> bool:
        return bool((bridge.state().get("sidebar") or {}).get("open"))

    if is_open() == open_:
        return
    bridge.set_sidebar_open(open_)
    wait_for(
        lambda: is_open() == open_,
        timeout=10,
        message=f"右侧栏没有{'打开' if open_ else '收起'}",
    )


def _deck_match_near(native: NativeDriver, needle: str,
                     timeout: float = 30) -> tuple[dict, dict]:
    """取与某张卡面同一行的卡背热区，并回传卡面的最新 bounds。

    同一会话多轮各有自己的卡片条（`chat.card-strip.deck` 会命中多个），按纵向中位认，
    不能用「第一个」。卡面位置必须每轮重取：最后一条回复还在流式时聊天会自动滚动，
    早先测到的 y 会过期（踩过：卡面 573、卡背实际 601，永远对不上）。
    """
    deadline = time.time() + timeout
    last = "还没有卡背"
    while time.time() < deadline:
        try:
            card = next(
                (
                    m for m in native.find_all_native("chat.bill-card")
                    if needle in (m.get("name") or "")
                ),
                None,
            )
            matches = native.find_all_native("chat.card-strip.deck")
        except Exception as exc:  # noqa: BLE001 — 收起动画/重渲染期会短暂取不到
            last = str(exc)
            time.sleep(0.5)
            continue
        if card is None:
            last = f"找不到卡面「{needle}」"
            time.sleep(0.5)
            continue
        face = native.bounds_of(card)
        face_mid = face["y"] + face["height"] / 2
        for match in matches:
            bounds = native.bounds_of(match)
            if abs((bounds["y"] + bounds["height"] / 2) - face_mid) <= 12:
                return match, face
        last = f"卡背 {len(matches)} 个，都不在卡面这一行"
        time.sleep(0.5)
    pytest.fail(f"等不到卡面对应的卡背热区（{timeout}s，{last}）")


@pytest.mark.regress
@pytest.mark.intrusive("卡片边缘/卡背物理命中区（mouse-click --headed）")
def test_journey_06_card_size_uniform(native, bridge, auth):
    """卡片尺寸不随一轮出卡数量变化；收起态卡面打开记录、卡背展开全部。

    叠卡层数按实际藏卡数（单层探出 14pt，两层 28pt）——用右缘卡背热区的 AX 宽间接数层数：
    同轮 2 张只藏 1 张 → 14pt；同轮 3 张藏 2 张 → 28pt。
    """
    stamp = time.strftime("%H%M%S")
    single = f"UI单卡{stamp}"
    pair = [f"UI双卡{stamp}A", f"UI双卡{stamp}B"]
    multi = [f"UI多卡{stamp}A", f"UI多卡{stamp}B", f"UI多卡{stamp}C"]
    native.resize(1379, 870)

    # 第一轮：只出一张账单卡。
    _send(
        native,
        f"调用 bookkeeping 的 create_bill 记一笔账：item「{single}」，amount 1.01，"
        "category1「餐饮」，category2「堂食」，consume_type「一次性」，owner「测试」，date 用今天。"
        "记完只回复 DONE。",
    )
    _wait_bill(auth, single)
    single_rect = _wait_card_rects(native, "chat.bill-card", [single])[single]

    # 缩到窗口底线并打开右栏：聊天区压到最小（卡片条可用宽 ≈ 280），同轮两张也放不下。
    native.resize(822, 870)
    _ensure_sidebar(native, bridge, True)

    # 第二轮：同一轮出两张账单卡 → 收起态只藏 1 张，背后只能垫 1 层卡背（14pt）。
    _send(
        native,
        "请在同一轮里连续调用两次 bookkeeping 的 create_bill，不要分轮、不要问我："
        f"两笔 item 依次写「{pair[0]}」「{pair[1]}」，amount 都用 1.01，"
        "category1「餐饮」，category2「堂食」，consume_type「一次性」，owner「测试」，date 用今天。"
        "两笔都记完只回复 DONE。",
    )
    for item in pair:
        _wait_bill(auth, item)
    _wait_card_rects(native, "chat.bill-card", [pair[0]])
    pair_deck, face = _deck_match_near(native, pair[0])
    pair_deck_bounds = native.bounds_of(pair_deck)
    # 展开热区必须从卡面右缘之后开始（旧实现会压住卡面 8pt）。
    assert pair_deck_bounds["x"] >= face["x"] + face["width"] - 1, (
        f"展开热区压到了卡面：卡面右缘 {face['x'] + face['width']:.1f}，"
        f"热区起点 {pair_deck_bounds['x']:.1f}"
    )
    assert abs(pair_deck_bounds["width"] - 14) <= 1, (
        f"同轮 2 张收起态卡背宽 {pair_deck_bounds['width']:.1f}pt，"
        "应只垫 1 层（14pt）——固定两层会让两张卡看着像三张"
    )
    pair_names = [m.get("name") or "" for m in native.find_all_native("chat.bill-card")]
    assert not any(pair[1] in name for name in pair_names), "同轮 2 张收起态不该渲染第二张卡面"

    # 单层卡背仍是展开入口：点它 → 两张都进入 AX 树。
    native.click_ref(pair_deck["ref_id"])
    _wait_card_rects(native, "chat.bill-card", pair)

    # 第三轮：同一轮出三张账单卡 → 藏 2 张，垫 2 层卡背（28pt）。
    _send(
        native,
        "请在同一轮里连续调用三次 bookkeeping 的 create_bill，不要分轮、不要问我："
        f"三笔 item 依次写「{multi[0]}」「{multi[1]}」「{multi[2]}」，amount 都用 2.02，"
        "category1「餐饮」，category2「堂食」，consume_type「一次性」，owner「测试」，date 用今天。"
        "三笔都记完只回复 DONE。",
    )
    for item in multi:
        _wait_bill(auth, item)
    _wait_card_rects(native, "chat.bill-card", [multi[0]])
    deck, face = _deck_match_near(native, multi[0], timeout=TURN_TIMEOUT)
    deck_bounds = native.bounds_of(deck)
    assert deck_bounds["x"] >= face["x"] + face["width"] - 1, (
        f"展开热区压到了卡面：卡面右缘 {face['x'] + face['width']:.1f}，"
        f"热区起点 {deck_bounds['x']:.1f}"
    )
    assert abs(deck_bounds["width"] - 28) <= 1, (
        f"同轮 3 张收起态卡背宽 {deck_bounds['width']:.1f}pt，应垫 2 层（28pt）"
    )

    # 点卡面最右 4pt：必须打开记录，不能展开。
    # 刚激活的窗口第一下点击可能只用来成为 key window，没切面板就补点（最多 3 次）。
    with native.focus():
        native.activate()
        point = f"{face['x'] + face['width'] - 4},{face['y'] + face['height'] / 2}"
        for attempt in range(3):
            payload = native.agent("mouse-click", "--xy", point, "--headed")
            assert payload.get("ok"), f"点卡面失败：{payload.get('error')}"
            try:
                wait_for(
                    lambda: (bridge.state().get("sidebar") or {}).get("active_tab_id")
                    == "panel:账单",
                    timeout=4,
                )
                break
            except AssertionError:
                if attempt == 2:
                    raise
                native.activate()
    collapsed_names = [m.get("name") or "" for m in native.find_all_native("chat.bill-card")]
    assert not any(item in name for item in multi[1:] for name in collapsed_names), (
        "点卡面不该展开卡片条"
    )

    # 点右缘卡背 → 三张全部进入 AX 树。
    deck, face = _deck_match_near(native, multi[0])
    native.click_ref(deck["ref_id"])
    multi_rects = _wait_card_rects(native, "chat.bill-card", multi)

    rects = [(single, single_rect), *multi_rects.items()]
    widths = {round(rect["width"], 1) for _, rect in rects}
    heights = {round(rect["height"], 1) for _, rect in rects}
    assert len(widths) == 1 and len(heights) == 1, (
        "同一会话里 1 张与多张卡片的尺寸不一致："
        + ", ".join(f"{name}={rect['width']}×{rect['height']}" for name, rect in rects)
    )

    # 恢复右栏收起，别把开合状态漏给后面的旅程。
    _ensure_sidebar(native, bridge, False)


@pytest.mark.regress
def test_journey_07_artifact_card(native, bridge, auth):
    """灵阅卡：聊天生成 HTML 页面 → 消息里的卡片渲染 → 点开右栏阅读器。"""
    # 同分片前面的用例会在当前会话里留下相反指令（如「不要调用任何工具，写 3000 字」），
    # 模型会要求澄清而不建页面（2026-12-13 fast 红）。新会话里只留本条请求。
    _fresh_conversation(native, bridge)
    stamp = time.strftime("%H%M%S")
    title = f"UI 测试页面 {stamp}"
    _send(
        native,
        f"用 task 工具（tools=[\"content\"]）做一个单页，标题「{title}」："
        "内容是一页三步旅行计划，带 2 个标签。worker 做完后你只回复 DONE。",
    )

    art = _wait_artifact(auth, title)
    card = f"chat.artifact-card.{art['id']}"
    native.wait_native(card, timeout=TURN_TIMEOUT)

    native.click_native(card)
    native.wait_native(f"browser.tab.artifact:{art['id']}", timeout=30)
    _wait_sidebar_active(bridge, f"artifact:{art['id']}")
    native.wait_text(title, timeout=30)


# ===== push-card 主动推送已有卡片（docs/design/push-card） =====


def _seed_push_fixtures(auth: dict, *, doc: bool = False, artifact: bool = False,
                        bill: bool = False, memory: bool = False) -> dict:
    """往自起测试 SQLite 种 push-card 要推的记录（外部后端无本地库时 skip）。"""
    try:
        conn = fixtures.connect()
    except fixtures.FixtureGuardError as exc:
        pytest.skip(str(exc))
    try:
        out: dict = {}
        if doc:
            out["doc"] = fixtures.seed_documents(
                conn, auth["user_id"], finished=1, internal=0, trash=0
            )[0]
        if artifact:
            out["artifact"] = fixtures.seed_artifacts(conn, auth["user_id"], count=1)[0]
        if bill:
            out["bill"] = fixtures.seed_bills(conn, auth["user_id"], count=1)[0]
        if memory:
            out["memory"] = fixtures.seed_memories(conn, auth["user_id"], count=1)[0]
        return out
    finally:
        conn.close()


def _find_all_soft(native: NativeDriver, native_id: str) -> list[dict]:
    try:
        return native.find_all_native(native_id)
    except NativeError:
        return []


def _wait_card_name(native: NativeDriver, native_id: str, needles: list[str],
                    timeout: float = TURN_TIMEOUT) -> dict:
    """等指定 identifier 的卡片出现且 AX name 含所有关键字段。"""
    deadline = time.time() + timeout
    last: list[str] = []
    while time.time() < deadline:
        matches = _find_all_soft(native, native_id)
        last = [m.get("name") or "" for m in matches]
        for match in matches:
            name = match.get("name") or ""
            if all(needle in name for needle in needles):
                return match
        time.sleep(0.4)
    pytest.fail(f"等不到卡片 {native_id} 包含 {needles}（{timeout}s，最后：{last}）")


def _result_payload(result):
    if isinstance(result, str):
        try:
            result = json.loads(result)
        except json.JSONDecodeError:
            return result
    if isinstance(result, dict):
        if result.get("untrusted") and "content" in result:
            return _result_payload(result.get("content"))
        if "success" not in result and isinstance(result.get("result"), str):
            return _result_payload(result.get("result"))
    return result


def _call_success(call: dict) -> bool | None:
    payload = _result_payload(call.get("result"))
    if isinstance(payload, dict) and isinstance(payload.get("success"), bool):
        return payload["success"]
    return None


def _calls_in_conversation(auth: dict, cid: str) -> list[dict]:
    calls: list[dict] = []
    for msg in _api(auth, "GET", f"/api/conversations/{cid}/messages") or []:
        raw = msg.get("tool_calls_json")
        if not raw:
            continue
        try:
            items = json.loads(raw)
        except json.JSONDecodeError:
            continue
        for item in items or []:
            fn = item.get("function") or {}
            args = fn.get("arguments") or "{}"
            if isinstance(args, str):
                try:
                    args = json.loads(args)
                except json.JSONDecodeError:
                    pass
            calls.append({
                "name": fn.get("name") or "",
                "args": args,
                "result": item.get("result"),
            })
    return calls


def _wait_tool_call(auth: dict, cid: str, name: str, *, predicate=None,
                    timeout: float = 30) -> dict:
    deadline = time.time() + timeout
    last: list[str] = []
    while time.time() < deadline:
        calls = _calls_in_conversation(auth, cid)
        last = [call["name"] for call in calls]
        for call in calls:
            if call["name"] == name and (predicate is None or predicate(call)):
                return call
        time.sleep(0.5)
    pytest.fail(f"会话 {cid} 等不到工具调用 {name}（{timeout}s，最后：{last}）")


def _row_by_id(rows, row_id: str):
    return next((row for row in rows or [] if row.get("id") == row_id), None)


def _bill_row(auth: dict, bill_id: str) -> dict:
    data = _api(auth, "GET", "/api/bills?limit=100") or {}
    return _row_by_id(data.get("bills"), bill_id) or {}


def _memory_row(auth: dict, mem_id: str) -> dict:
    data = _api(auth, "GET", "/api/memories?limit=100") or {}
    return _row_by_id(data.get("memories"), mem_id) or {}


def _doc_row(auth: dict, doc_id: str) -> dict:
    return _api(auth, "GET", f"/api/documents/{doc_id}") or {}


def _artifact_row(auth: dict, artifact_id: str) -> dict:
    return _api(auth, "GET", f"/api/artifacts/{artifact_id}") or {}


def _wait_conversation_id(bridge, timeout: float = 20) -> str:
    deadline = time.time() + timeout
    last = ""
    while time.time() < deadline:
        last = str((bridge.state().get("chat") or {}).get("conversation_id") or "")
        if last:
            return last
        time.sleep(0.3)
    pytest.fail(f"当前聊天没有 conversation_id（{timeout}s）")


def _wait_bridge_idle(bridge, timeout: float = 30) -> None:
    deadline = time.time() + timeout
    last = ""
    while time.time() < deadline:
        chat = bridge.state().get("chat") or {}
        last = f"streaming={chat.get('streaming')} turn_active={chat.get('turn_active')}"
        if not chat.get("streaming") and not chat.get("turn_active"):
            return
        time.sleep(0.3)
    pytest.fail(f"聊天没有回到空闲（{timeout}s，{last}）")


def _activate_for_click(native: NativeDriver) -> None:
    # 卡片是 SwiftUI Button：即使 App 已在最前，只要不是主窗持 key，agent-desktop 也会按
    # 抢焦点拒绝安全档点击；按 pid + window-id 把主窗拉成 key。
    native.activate()


def _visible_card_matches(native: NativeDriver, specs: list[tuple[str, str, str]]) -> dict:
    found: dict = {}
    for key, identifier, needle in specs:
        for match in _find_all_soft(native, identifier):
            if needle in (match.get("name") or ""):
                found[key] = match
                break
    return found


def _reveal_cards(native: NativeDriver, specs: list[tuple[str, str, str]],
                  timeout: float = TURN_TIMEOUT) -> dict:
    """等本轮卡片全部可见；收起态隐藏的卡通过点击卡背热区展开。"""
    deadline = time.time() + timeout
    last = ""
    while time.time() < deadline:
        found = _visible_card_matches(native, specs)
        if len(found) == len(specs):
            return found
        visible = []
        for _, identifier, _ in specs:
            visible.extend(_find_all_soft(native, identifier))
        decks = _find_all_soft(native, "chat.card-strip.deck")
        if visible and decks:
            try:
                face = native.bounds_of(visible[0])
                face_mid = face["y"] + face["height"] / 2
                deck = None
                for candidate in decks:
                    bounds = native.bounds_of(candidate)
                    if abs((bounds["y"] + bounds["height"] / 2) - face_mid) <= 12:
                        deck = candidate
                        break
                if deck is not None:
                    native.click_ref(native.require_ref(deck, "卡片卡背"))
                    time.sleep(0.4)
                    expanded = _visible_card_matches(native, specs)
                    if len(expanded) == len(specs):
                        return expanded
                    last = f"展开后命中 {sorted(expanded)}"
                else:
                    last = f"卡面/卡背不同行，命中 {sorted(found)}"
            except NativeError as exc:
                last = str(exc)
        else:
            last = f"命中 {sorted(found)}，卡面 {len(visible)}，卡背 {len(decks)}"
        time.sleep(0.4)
    pytest.fail(f"等不到卡片 {[key for key, _, _ in specs]}（{timeout}s，最后：{last}）")


@pytest.mark.regress
@pytest.mark.slow
def test_journey_08_push_document_and_artifact_cards(native, bridge, auth):
    """push_card：已有文档/灵阅只读推送 → 卡片渲染、字段正确、点击打开、记录不被修改。"""
    seeded = _seed_push_fixtures(auth, doc=True, artifact=True)
    doc, art = seeded["doc"], seeded["artifact"]
    doc_before = _doc_row(auth, doc["id"])
    art_before = _artifact_row(auth, art["id"])
    assert doc_before and art_before, "夹具记录没有出现在接口里"

    native.resize(1379, 870)
    _ensure_sidebar(native, bridge, False)

    _fresh_conversation(native, bridge)
    _send(
        native,
        f"请调用 document 的 push_card 工具（参数 id=\"{doc['id']}\"），"
        "把这篇已有文档的卡片推给我；不要新建、修改或查询其它记录。推完只回复 DONE。",
    )
    doc_card_id = f"chat.document-card.{doc['id']}"
    _wait_card_name(native, doc_card_id, [doc["title"], doc["body_marker"]])
    doc_cid = _wait_conversation_id(bridge)
    _wait_tool_call(auth, doc_cid, "document__push_card",
                    predicate=lambda call: _call_success(call) is True)
    _wait_bridge_idle(bridge)
    # 与 journey_02 同序：右栏开着并切过面板再点卡片；右栏全关时点文档卡，agent-desktop 会按抢焦点拒点。
    _ensure_sidebar(native, bridge, True)
    _activate_for_click(native)
    native.click_native("topbar.open-账单")
    _wait_sidebar_active(bridge, "panel:账单")
    native.click_native(doc_card_id)
    native.wait_native(f"browser.tab.document:{doc['id']}", timeout=30)
    _wait_sidebar_active(bridge, f"document:{doc['id']}")
    native.wait_text(doc["body_marker"], timeout=30)
    assert _doc_row(auth, doc["id"]) == doc_before, "push_card 修改了文档记录"

    _ensure_sidebar(native, bridge, False)
    _fresh_conversation(native, bridge)
    _send(
        native,
        f"请调用 html 的 push_card 工具（参数 artifact_id=\"{art['id']}\"），"
        "把已有灵阅页面的卡片推给我；不要新建、修改或查询其它页面。推完只回复 DONE。",
    )
    art_card_id = f"chat.artifact-card.{art['id']}"
    _wait_card_name(native, art_card_id, [art["title"], art["summary"]])
    art_cid = _wait_conversation_id(bridge)
    _wait_tool_call(auth, art_cid, "html__push_card",
                    predicate=lambda call: _call_success(call) is True)
    ref = _wait_artifact(auth, art["title"])
    assert ref["id"] == art["id"], f"消息 artifacts 引用不对：{ref}"
    _wait_bridge_idle(bridge)
    _activate_for_click(native)
    native.click_native("topbar.open-账单")
    _wait_sidebar_active(bridge, "panel:账单")
    native.click_native(art_card_id)
    native.wait_native(f"browser.tab.artifact:{art['id']}", timeout=30)
    _wait_sidebar_active(bridge, f"artifact:{art['id']}")
    native.wait_text(art["title"], timeout=30)
    assert _artifact_row(auth, art["id"]) == art_before, "push_card 修改了灵阅记录"


@pytest.mark.regress
@pytest.mark.slow
def test_journey_09_push_bill_and_memory_cards(native, bridge, auth):
    """push_card：已有账单/记忆只读推送 → 两张卡展示权威字段、可点进账单列表与记忆详情。"""
    seeded = _seed_push_fixtures(auth, bill=True, memory=True)
    bill_fx, mem_fx = seeded["bill"], seeded["memory"]
    bill_before = _bill_row(auth, bill_fx["id"])
    mem_before = _memory_row(auth, mem_fx["id"])
    assert bill_before and mem_before, "夹具记录没有出现在接口里"
    item = bill_before["item"]

    native.resize(1379, 870)
    _ensure_sidebar(native, bridge, False)
    _fresh_conversation(native, bridge)
    _send(
        native,
        "请在同一轮里依次调用两个只读工具，把已有记录的卡片推给我（不要新建、修改或查询其它记录）：\n"
        f"1) bookkeeping.push_card，参数 id=\"{bill_fx['id']}\"\n"
        f"2) record_memory.push_card，参数 id=\"{mem_fx['id']}\"\n"
        "两张都推完后只回复 DONE。",
    )
    specs = [
        ("bill", "chat.bill-card", item),
        ("memory", "chat.memory-card", mem_fx["content"]),
    ]
    _reveal_cards(native, specs)
    _wait_card_name(native, "chat.bill-card", [item, bill_before["category1"], "¥8"], timeout=20)
    _wait_card_name(native, "chat.memory-card", [mem_fx["topic"], mem_fx["content"]], timeout=20)
    cid = _wait_conversation_id(bridge)
    _wait_tool_call(auth, cid, "bookkeeping__push_card",
                    predicate=lambda call: _call_success(call) is True)
    _wait_tool_call(auth, cid, "record_memory__push_card",
                    predicate=lambda call: _call_success(call) is True)
    _wait_bridge_idle(bridge)

    _activate_for_click(native)
    native.click_native("chat.bill-card")
    _wait_sidebar_active(bridge, "panel:账单")
    native.wait_text(item, timeout=30)

    _reveal_cards(native, [
        ("bill", "chat.bill-card", item),
        ("memory", "chat.memory-card", mem_fx["content"]),
    ], timeout=30)
    _activate_for_click(native)
    native.click_native("chat.memory-card")
    _wait_sidebar_active(bridge, "panel:记忆")
    native.wait_native("memory.detail", timeout=30)
    assert _bill_row(auth, bill_fx["id"]) == bill_before, "push_card 修改了账单记录"
    assert _memory_row(auth, mem_fx["id"]) == mem_before, "push_card 修改了记忆记录"


@pytest.mark.regress
@pytest.mark.slow
def test_journey_10_push_worker_and_plan_mode(native, bridge, auth):
    """push_card：task(content) 子任务出卡、plan 模式只读出卡且不写库。"""
    seeded = _seed_push_fixtures(auth, doc=True, artifact=True)
    doc, art = seeded["doc"], seeded["artifact"]
    doc_before = _doc_row(auth, doc["id"])
    art_before = _artifact_row(auth, art["id"])

    native.resize(1379, 870)
    _ensure_sidebar(native, bridge, False)
    _fresh_conversation(native, bridge)
    _send(
        native,
        "请调用 task 工具（tools=[\"content\"]）派一个子任务，把已有文档与已有灵阅页面的卡片推给我：\n"
        f"- 文档《{doc['title']}》id=\"{doc['id']}\"，子任务调用 document.push_card\n"
        f"- 灵阅《{art['title']}》artifact_id=\"{art['id']}\"，子任务调用 html.push_card\n"
        "不要新建或修改任何内容；你自己不要直接调用 push_card，交给子任务做。子任务完成后只回复 DONE。",
    )
    specs = [
        ("doc", f"chat.document-card.{doc['id']}", doc["title"]),
        ("artifact", f"chat.artifact-card.{art['id']}", art["title"]),
    ]
    _reveal_cards(native, specs)
    cid = _wait_conversation_id(bridge)
    _wait_tool_call(auth, cid, "task__run",
                    predicate=lambda call: _call_success(call) is True, timeout=60)
    ref = _wait_artifact(auth, art["title"])
    assert ref["id"] == art["id"], f"worker push 没进消息 artifacts：{ref}"
    _wait_bridge_idle(bridge)
    assert _doc_row(auth, doc["id"]) == doc_before, "worker push 修改了文档记录"
    assert _artifact_row(auth, art["id"]) == art_before, "worker push 修改了灵阅记录"

    _ensure_sidebar(native, bridge, False)
    _fresh_conversation(native, bridge)
    def chat_mode() -> str:
        return ((bridge.state().get("chat") or {}).get("mode") or "")
    if chat_mode() == "plan":
        native.click_button_retry("chat.mode")
        wait_for(lambda: chat_mode() == "work", timeout=10, message="没切回 work 模式")
    native.click_button_retry("chat.mode")
    wait_for(lambda: chat_mode() == "plan", timeout=10, message="没切到 plan 模式")
    try:
        _send(
            native,
            f"当前是计划模式（只读）。请调用 document 的 push_card 工具（参数 id=\"{doc['id']}\"），"
            "把这篇已有文档的卡片推给我；不要调用任何写工具，也不要新建或修改记录。推完只回复 DONE。",
        )
        _wait_card_name(native, f"chat.document-card.{doc['id']}",
                        [doc["title"], doc["body_marker"]])
        plan_cid = _wait_conversation_id(bridge)
        _wait_tool_call(auth, plan_cid, "document__push_card",
                        predicate=lambda call: _call_success(call) is True)
        _wait_bridge_idle(bridge)
        assert chat_mode() == "plan", "推卡后不应自动退出计划模式"
        assert _doc_row(auth, doc["id"]) == doc_before, "plan 模式 push_card 修改了文档记录"
    finally:
        if chat_mode() == "plan":
            native.click_button_retry("chat.mode")
            wait_for(lambda: chat_mode() == "work", timeout=10, message="收尾没切回 work 模式")


@pytest.mark.regress
@pytest.mark.slow
def test_journey_11_push_card_guardrails(native, bridge, auth):
    """push_card：普通查询不刷卡；推不存在的 id 工具失败、不出卡、不崩溃。"""
    seeded = _seed_push_fixtures(auth, doc=True)
    doc = seeded["doc"]
    doc_before = _doc_row(auth, doc["id"])

    native.resize(1379, 870)
    _ensure_sidebar(native, bridge, False)

    _fresh_conversation(native, bridge)
    marker = f"UITEST_NOABUSE_{uuid.uuid4().hex[:8]}"
    _send(
        native,
        f"请读一下《{doc['title']}》（id=\"{doc['id']}\"）并概括一两句；这只是普通查询，不要推送卡片。"
        f"最后原样写上 {marker}。",
    )
    conv, _ = _wait_message(auth, marker, role="assistant", timeout=TURN_TIMEOUT)
    _wait_bridge_idle(bridge)
    names = [call["name"] for call in _calls_in_conversation(auth, conv["id"])]
    assert not any(name.endswith("__push_card") for name in names), f"普通查询误调了 push_card：{names}"
    assert not _find_all_soft(native, f"chat.document-card.{doc['id']}"), "普通查询不应出卡片"
    assert _doc_row(auth, doc["id"]) == doc_before

    _fresh_conversation(native, bridge)
    bogus = f"uitest-missing-{uuid.uuid4().hex[:8]}"
    err_marker = f"UITEST_PUSH_MISSING_{uuid.uuid4().hex[:8]}"
    _send(
        native,
        f"请实际调用 document 的 push_card 工具，参数 id 填 \"{bogus}\"。只调用这一个工具；"
        f"如果工具失败，不要重试其它工具，只回复 {err_marker}。",
    )
    err_conv, _ = _wait_message(auth, err_marker, role="assistant", timeout=TURN_TIMEOUT)
    _wait_bridge_idle(bridge)
    call = _wait_tool_call(auth, err_conv["id"], "document__push_card",
                           predicate=lambda c: _call_success(c) is False)
    assert bogus in json.dumps(call.get("args"), ensure_ascii=False), f"工具参数不对：{call}"
    assert not _find_all_soft(native, f"chat.document-card.{bogus}"), "失败调用不应出卡片"
    assert (bridge.state().get("ui_ready") is True), "失败调用后 App 不处于就绪态"

    log_path = os.path.join(os.environ.get("XHAN_UITEST_OUT", ""), "dev-server.log")
    if os.path.isfile(log_path):
        with open(log_path, encoding="utf-8", errors="replace") as fh:
            log = fh.read()
        assert "panic:" not in log, "服务端日志出现 panic"
        assert "main-loop tool guard" not in log, "出现主循环越权误报"


@pytest.mark.regress
@pytest.mark.slow
def test_journey_12_push_cards_survive_reload(native, bridge, auth):
    """push_card：同轮四类卡推完重载会话 → 卡片全部仍在（本地卡 + artifacts_json）。"""
    seeded = _seed_push_fixtures(auth, doc=True, artifact=True, bill=True, memory=True)
    doc, art = seeded["doc"], seeded["artifact"]
    bill = _bill_row(auth, seeded["bill"]["id"])
    mem = _memory_row(auth, seeded["memory"]["id"])
    assert bill and mem, "夹具记录没有出现在接口里"

    native.resize(1379, 870)
    _ensure_sidebar(native, bridge, False)
    _fresh_conversation(native, bridge)
    _send(
        native,
        "请在同一轮里依次调用以下四个只读工具，把已有记录的卡片推给我（不要新建、修改或查询其它记录）：\n"
        f"1) document.push_card，参数 id=\"{doc['id']}\"\n"
        f"2) html.push_card，参数 artifact_id=\"{art['id']}\"\n"
        f"3) bookkeeping.push_card，参数 id=\"{bill['id']}\"\n"
        f"4) record_memory.push_card，参数 id=\"{mem['id']}\"\n"
        "四个都推完后只回复 DONE。",
    )
    specs = [
        ("doc", f"chat.document-card.{doc['id']}", doc["title"]),
        ("artifact", f"chat.artifact-card.{art['id']}", art["title"]),
        ("bill", "chat.bill-card", bill["item"]),
        ("memory", "chat.memory-card", mem["memory_value"]),
    ]
    for tool in ("document__push_card", "html__push_card",
                 "bookkeeping__push_card", "record_memory__push_card"):
        _wait_tool_call(auth, _wait_conversation_id(bridge), tool,
                        predicate=lambda call: _call_success(call) is True, timeout=TURN_TIMEOUT)
    cid = _wait_conversation_id(bridge)
    _wait_bridge_idle(bridge)
    before = _reveal_cards(native, specs, timeout=TURN_TIMEOUT)
    assert set(before) == {key for key, _, _ in specs}, f"重载前卡片不全：{sorted(before)}"

    bridge.call("reload_conversation")
    after = _reveal_cards(native, specs, timeout=TURN_TIMEOUT)
    assert set(after) == {key for key, _, _ in specs}, f"重载后卡片丢失：{sorted(after)}"
    assert _wait_conversation_id(bridge) == cid, "重载后会话 id 变了"
