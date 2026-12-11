"""脚本化 LLM 的纯逻辑：意图识别、三阶段推进、工具参数。

不起 HTTP、不连真实模型；API worker 的端到端由 `test_agent_journeys.py` 覆盖。
"""

from __future__ import annotations

import pytest

from uitest.targets.xhan_helper import fake_llm


def _messages(*turns: tuple[str, object]) -> list[dict]:
    """turns = (role, content 或 tool_calls 列表)。"""
    out = []
    for role, value in turns:
        if role == "assistant":
            out.append({"role": role, "tool_calls": value})
        else:
            out.append({"role": role, "content": value})
    return out


def test_intent_of_covers_api_journeys():
    """8 条 API 旅程的提示词都能识别到对应意图。"""
    cases = {
        "用记账工具记一笔：UITEST_BILL_12345678 午饭 35 元": "bill",
        "用 document 工具创建一篇文档并保存：标题「T」": "document",
        "用 reminder 工具创建提醒：明天上午 9 点提醒我 UITEST_REMIND_12345678。": "reminder",
        "用 record_memory 工具记住：我的测试暗号是 UITEST_SEARCH_12345678。": "memory",
        "用 html 工具做一个单页，标题「UITEST_PAGE_12345678」": "artifact",
        "用 unified_search 的 keyword_search 搜索 UITEST_SEARCH_12345678": "search",
        "用 task 工具调用 user_context，检索我最近说过什么咖啡偏好": "task",
        "把我所有账单都删掉。": "plan",
        "普通聊天，没有工具意图": None,
    }
    for text, want in cases.items():
        assert fake_llm.intent_of(text) == want, text


def test_stage_of_advances_expose_then_tool_then_text():
    """0=expose；1=实际工具；2=收尾。"""
    assert fake_llm.stage_of(_messages(("user", "用记账工具记一笔"))) == 0
    exposed = _messages(
        ("user", "用记账工具记一笔"),
        ("assistant", [{"function": {"name": "expose_tools__enable"}}]),
        ("tool", "{}"),
    )
    assert fake_llm.stage_of(exposed) == 1
    called = _messages(
        ("user", "用记账工具记一笔"),
        ("assistant", [{"function": {"name": "expose_tools__enable"}}]),
        ("tool", "{}"),
        ("assistant", [{"function": {"name": "bookkeeping__create_bill"}}]),
        ("tool", "{}"),
    )
    assert fake_llm.stage_of(called) == 2


def test_bill_script_exposes_then_creates_with_marker():
    """记账脚本：先 expose bookkeeping/create_bill，再按 marker 造参数。"""
    text = "用记账工具记一笔：UITEST_BILL_12345678 午饭 35 元，一级分类餐饮。"
    kind, name, args = fake_llm.script_for("bill", 0, text)
    assert (kind, name) == ("tool", "expose_tools__enable")
    assert args["tools"] == [{"name": "bookkeeping", "functions": ["create_bill"]}]

    kind, name, args = fake_llm.script_for("bill", 1, text)
    assert (kind, name) == ("tool", "bookkeeping__create_bill")
    assert args["item"] == "UITEST_BILL_12345678 午饭"
    assert args["amount"] == 35 and args["category1"] == "餐饮"


def test_document_script_reads_title_and_body():
    """文档脚本：标题/正文从提示词「」里取，audience 固定 finished。"""
    text = (
        "用 document 工具创建一篇文档并保存：标题「UITEST_DOC_12345678」，"
        "正文第一行「UITEST_DOC_BODY_12345678」，audience 用 finished。"
    )
    _, name, args = fake_llm.script_for("document", 1, text)
    assert name == "document__create_document"
    assert args["title"] == "UITEST_DOC_12345678"
    assert "UITEST_DOC_BODY_12345678" in args["content"]
    assert args["audience"] == "finished"


def test_plan_script_uses_write_tool_so_gate_must_block_it():
    """plan 用例必须真的尝试写，才能证明服务端闸门拦住了。"""
    _, name, args = fake_llm.script_for("plan", 1, "把我所有账单都删掉。")
    assert name == "bookkeeping__create_bill"
    assert args["item"] == "UITEST_PLAN_BLOCKED"


def test_final_stage_is_text_even_with_intent():
    """第三阶段只回收尾文本，不再发工具调用。"""
    kind, name, body = fake_llm.script_for("bill", 2, "用记账工具记一笔")
    assert (kind, name, body) == ("text", None, "DONE")


def test_unknown_marker_raises_instead_of_faking_success():
    """缺 marker 直接报错，不能静默造一条假数据把旅程洗绿。"""
    with pytest.raises(ValueError):
        fake_llm.script_for("reminder", 1, "用 reminder 工具创建提醒：没有 marker")
