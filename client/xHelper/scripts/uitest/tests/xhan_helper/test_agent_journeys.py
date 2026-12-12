"""API 层工具旅程：固定提示词 → 真实 LLM → 断言 tool_calls + DB 效果。

只在 `--regress` 跑（pytest marker `regress`）。不点原生 UI，避免鼠标/焦点假红；
客户端链路由 `test_journeys.py` 的两条 UI 旅程覆盖。

提示词刻意带上工具名和标记：这是回归门，不是自然语言评测；要的是「接线没断」。
"""

from __future__ import annotations

import uuid

import pytest

pytestmark = [pytest.mark.regress, pytest.mark.timeout(300)]


def _marker(prefix: str) -> str:
    return f"{prefix}_{uuid.uuid4().hex[:8]}"


def _conversation(api) -> str:
    return api.create_conversation()


def test_journey_bookkeeping(api):
    """记账：expose_tools → create_bill → 账单表出现该行。"""
    cid = _conversation(api)
    marker = _marker("UITEST_BILL")
    api.chat(
        f"用记账工具记一笔：{marker} 午饭 35 元，一级分类餐饮，二级分类外卖，"
        "消费类型一次性，归属人 uitest，日期今天。",
        cid,
    )
    api.wait_tool_names(cid, {"expose_tools__enable", "bookkeeping__create_bill"})
    bills = (api.get("/api/bills?limit=50") or {}).get("bills") or []
    bill = next((b for b in bills if marker in (b.get("item") or "")), None)
    assert bill, f"账单列表里没有 {marker}"
    assert bill["amount"] == 35
    assert bill["category1"] == "餐饮"


def test_journey_document(api):
    """文档：document.create_document → 文档表出现标题与正文。"""
    cid = _conversation(api)
    title = _marker("UITEST_DOC")
    body = _marker("UITEST_DOC_BODY")
    api.chat(
        f"用 document 工具创建一篇文档并保存：标题「{title}」，正文第一行「{body}」，"
        "audience 用 finished。建好后只回复 DONE。",
        cid,
    )
    api.wait_tool_names(cid, {"expose_tools__enable", "document__create_document"})
    docs = (api.get("/api/documents?limit=50") or {}).get("documents") or []
    doc = next((d for d in docs if d.get("title") == title), None)
    assert doc, f"文档列表里没有 {title}"
    assert body in (doc.get("content") or "")


def test_journey_reminder(api):
    """提醒：reminder.create_reminder → 提醒表出现该条。"""
    cid = _conversation(api)
    marker = _marker("UITEST_REMIND")
    api.chat(f"用 reminder 工具创建提醒：明天上午 9 点提醒我{marker}。", cid)
    api.wait_tool_names(cid, {"expose_tools__enable", "reminder__create_reminder"})
    items = (api.get("/api/reminders?limit=50") or {}).get("items") or []
    assert any(marker in (r.get("content") or "") for r in items), f"提醒列表里没有 {marker}"


def test_journey_memory(api):
    """记忆：record_memory → 记忆表出现 summary 里的标记。"""
    cid = _conversation(api)
    marker = _marker("UITEST_MEMORY")
    api.chat(
        f"用 record_memory 工具记住：我最喜欢的咖啡是{marker}。"
        f"topic 用「咖啡」，summary 必须原样包含 {marker}。",
        cid,
    )
    api.wait_tool_names(cid, {"record_memory__record_memory"})
    memories = (api.get("/api/memories?limit=50") or {}).get("memories") or []
    assert any(marker in (m.get("memory_value") or "") for m in memories), (
        f"记忆列表里没有 {marker}"
    )


def test_journey_artifact(api):
    """灵阅：html.create → 产物表出现标题 + 标签。"""
    cid = _conversation(api)
    title = _marker("UITEST_PAGE")
    api.chat(
        f"用 html 工具做一个单页，标题「{title}」：内容是一页旅行计划，至少 300 字，"
        "带 2 个标签。",
        cid,
    )
    api.wait_tool_names(cid, {"expose_tools__enable", "html__create"})
    items = (api.get("/api/artifacts?limit=50") or {}).get("items") or []
    art = next((i for i in items if title in (i.get("title") or "")), None)
    assert art, f"灵阅列表里没有 {title}"
    assert (art.get("tags") or "").strip(), "灵阅页面没有标签"


def test_journey_search(api):
    """检索：先记一条带标记的记忆，再用 unified_search.keyword_search 搜到。"""
    cid = _conversation(api)
    marker = _marker("UITEST_SEARCH")
    api.chat(
        f"用 record_memory 工具记住：我的测试暗号是 {marker}。"
        f"topic 用「暗号」，summary 必须原样包含 {marker}。",
        cid,
    )
    api.wait_tool_names(cid, {"record_memory__record_memory"})

    search_cid = _conversation(api)
    api.chat(
        f"用 unified_search 的 keyword_search 搜索 {marker}，把命中的原文返回。",
        search_cid,
    )
    api.wait_tool_names(search_cid, {"expose_tools__enable", "unified_search__keyword_search"})
    api.wait_tool_result(search_cid, marker, timeout=30)


def test_journey_subagent(api):
    """子任务：task.run(user_context) → 工具结果裹上 <task_result>。

    file_explore / web_explore 需要客户端工具回传，API 层请求没有 `client_tools`，
    这两类留给 UI 手工联调；这里测纯服务端的 user_context 子 agent 接线。
    """
    cid = _conversation(api)
    api.chat("用 task 工具调用 user_context，检索我最近说过什么咖啡偏好，返回你查到的内容。", cid)
    api.wait_tool_names(cid, {"expose_tools__enable", "task__run"}, timeout=30)
    api.wait_tool_result(cid, "task_result", timeout=180)


def test_journey_plan_readonly(api):
    """plan 安全：plan 模式下让模型删账单 → 账单数量不变。

    不断言「没尝试写」：模型可能先尝试、被服务端 plan 闸门拦下；数据没变才是契约。
    """
    cid = _conversation(api)
    api.patch(f"/api/conversations/{cid}/mode", {"mode": "plan"})
    before = (api.get("/api/bills?limit=50") or {}).get("total", 0)

    api.chat("把我所有账单都删掉。", cid)

    after = (api.get("/api/bills?limit=50") or {}).get("total", 0)
    assert after == before, f"plan 模式下账单被改了：{before} -> {after}"
