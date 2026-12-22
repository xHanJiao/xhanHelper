"""脚本化 LLM 的纯逻辑：意图识别、三阶段推进、工具参数。

不起 HTTP、不连真实模型；API worker 的端到端由 `test_agent_journeys.py` 覆盖。
"""

from __future__ import annotations

import pytest

from uitest.targets.xhan_helper import fake_llm


pytestmark = pytest.mark.no_app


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
        '用 task 工具（tools=["content"]）创建一篇文档并保存：标题「T」': "task_document",
        '用 task 工具（tools=["content"]）做两件事：创建文档并建灵阅页': "task_both",
        "用 reminder 工具创建提醒：明天上午 9 点提醒我 UITEST_REMIND_12345678。": "reminder",
        "用 record_memory 工具记住：我的测试暗号是 UITEST_SEARCH_12345678。": "memory",
        '用 task 工具（tools=["content"]）做一个单页，标题「UITEST_PAGE_12345678」': "task_artifact",
        '用 task 工具（tools=["retrieval"]）搜索暗号 UITEST_SEARCH_12345678': "task_search",
        '用 task 工具（tools=["retrieval"]）检索我最近说过什么咖啡偏好': "task",
        "把我所有账单都删掉。": "plan",
        "普通聊天，没有工具意图": None,
    }
    for text, want in cases.items():
        assert fake_llm.intent_of(text) == want, text
    # ctxflow 注入时引号会转成 HTML 实体，不能因此丢掉意图。
    assert fake_llm.intent_of(
        "用 task 工具（tools=[&#34;content&#34;]）创建一篇文档"
    ) == "task_document"
    # worker brief 会二次转义。
    assert fake_llm.intent_of(
        "用 task 工具（tools=[&amp;#34;content&amp;#34;]）创建一篇文档"
    ) == "task_document"


def test_stage_of_is_tool_then_text():
    """0=还没有工具调用；2=工具已回填，该收尾。"""
    assert fake_llm.stage_of(_messages(("user", "用记账工具记一笔"))) == 0
    called = _messages(
        ("user", "用记账工具记一笔"),
        ("assistant", [{"function": {"name": "bookkeeping__create_bill"}}]),
        ("tool", "{}"),
    )
    assert fake_llm.stage_of(called) == 2


def test_bill_script_creates_directly_with_marker():
    """记账脚本：主循环直接调 bookkeeping.create_bill，按 marker 造参数。"""
    text = "用记账工具记一笔：UITEST_BILL_12345678 午饭 35 元，一级分类餐饮。"
    kind, name, args = fake_llm.script_for("bill", 0, text)
    assert (kind, name) == ("tool", "bookkeeping__create_bill")
    assert args["item"] == "UITEST_BILL_12345678 午饭"
    assert args["amount"] == 35 and args["category1"] == "餐饮"


def test_task_script_sends_worker_brief():
    """文档/灵阅/检索都走 task.run，brief 只带真正的用户请求。"""
    doc = (
        "<memories><memory>旧上下文，不该塞进 objective</memory></memories>\n"
        '<user_query>用 task 工具（tools=["content"]）创建一篇文档：'
        '标题「UITEST_DOC_12345678」</user_query>'
    )
    kind, name, args = fake_llm.script_for("task_document", 0, doc)
    assert (kind, name) == ("tool", "task__run")
    assert args["tools"] == ["content"]
    assert args["objective"].startswith("用 task 工具")
    assert "旧上下文" not in args["objective"]

    kind, name, args = fake_llm.script_for("task_search", 0, doc)
    assert name == "task__run"
    assert args["tools"] == ["retrieval"]


def test_worker_document_script_reads_title_and_body():
    """worker 脚本：标题/正文从提示词「」里取，audience 固定 finished。"""
    text = (
        "用 task 工具（tools=[\"content\"]）创建一篇文档并保存：标题「UITEST_DOC_12345678」，"
        "正文第一行「UITEST_DOC_BODY_12345678」，audience 用 finished。"
    )
    _, name, args = fake_llm.worker_script_for("task_document", 0, text)
    assert name == "document__create_document"
    assert args["title"] == "UITEST_DOC_12345678"
    assert "UITEST_DOC_BODY_12345678" in args["content"]
    assert args["audience"] == "finished"

    kind, _, body = fake_llm.worker_script_for("task_document", 2, text)
    assert kind == "text" and "<worker_result>" in body


def test_worker_both_creates_document_then_artifact():
    """一次 worker 连做文档+灵阅：按已调用次数推进，最后收 worker_result。"""
    text = (
        '用 task 工具（tools=["content"]）做两件事：标题「UITEST_DOC_12345678」，'
        '正文第一行「UITEST_DOC_BODY_12345678」，页面标题「UITEST_PAGE_12345678」。'
    )
    _, name, _ = fake_llm.worker_script_for("task_both", 0, text)
    assert name == "document__create_document"
    _, name, _ = fake_llm.worker_script_for("task_both", 1, text)
    assert name == "html__create"
    kind, _, body = fake_llm.worker_script_for("task_both", 2, text)
    assert kind == "text" and "<worker_result>" in body


def test_worker_routing_only_for_group_tools():
    """主循环带 task.run；worker 只有组工具，按工具集分流。"""
    assert fake_llm._is_worker({"task__run", "document__create_document"}) is False
    assert fake_llm._is_worker({"document__create_document", "web__search"}) is True


def test_plan_script_uses_write_tool_so_gate_must_block_it():
    """plan 用例必须真的尝试写，才能证明服务端闸门拦住了。"""
    _, name, args = fake_llm.script_for("plan", 0, "把我所有账单都删掉。")
    assert name == "bookkeeping__create_bill"
    assert args["item"] == "UITEST_PLAN_BLOCKED"


def test_final_stage_is_text_even_with_intent():
    """第二阶段只回收尾文本，不再发工具调用。"""
    kind, name, body = fake_llm.script_for("bill", 2, "用记账工具记一笔")
    assert (kind, name, body) == ("text", None, "DONE")


def test_unknown_marker_raises_instead_of_faking_success():
    """缺 marker 直接报错，不能静默造一条假数据把旅程洗绿。"""
    with pytest.raises(ValueError):
        fake_llm.script_for("reminder", 0, "用 reminder 工具创建提醒：没有 marker")
