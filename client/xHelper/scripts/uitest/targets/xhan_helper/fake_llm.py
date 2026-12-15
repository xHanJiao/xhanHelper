#!/usr/bin/env python3
"""API 工具旅程用的脚本化 LLM：OpenAI 兼容 chat/completions + Ark 多媒体 embedding。

只给 `run_uitest.sh --fake-llm` 自起的测试后端用，不连真实模型、不写产品代码。
主循环按「实际工具 → 收尾文本」两阶段回放；task 的 worker 内部再按「组工具 → worker_result」
两阶段回放。意图从测试提示词里的工具名/marker 识别，参数只造测试需要的最小字段。
真实供应商契约由单独的 `--real-llm` smoke 守，不在这里模拟模型判断。
"""

from __future__ import annotations

import argparse
import html
import json
import re
import signal
import sys
import threading
import uuid
from datetime import datetime, timedelta, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

EMBED_DIM = 1024
LOG_LOCK = threading.Lock()


# ---------------------------------------------------------------- 脚本


def _content_text(message: dict) -> str:
    content = message.get("content")
    if isinstance(content, str):
        return content
    if isinstance(content, list):
        return "\n".join(
            str(block.get("text") or "") for block in content
            if isinstance(block, dict) and block.get("type") == "text"
        )
    return ""


def last_user_text(messages: list[dict]) -> str:
    for message in reversed(messages):
        if message.get("role") == "user":
            return _content_text(message)
    return ""


def tool_names_after_last_user(messages: list[dict]) -> list[str]:
    last_user = max(
        (index for index, message in enumerate(messages) if message.get("role") == "user"),
        default=-1,
    )
    names: list[str] = []
    for message in messages[last_user + 1:]:
        for call in message.get("tool_calls") or []:
            name = ((call.get("function") or {}).get("name") or "")
            if name:
                names.append(name)
    return names


def stage_of(messages: list[dict]) -> int:
    """0=还没有工具调用（该发工具）；2=工具已回填（收尾）。"""
    return 0 if not tool_names_after_last_user(messages) else 2


def tool_call_count(messages: list[dict]) -> int:
    """worker 同一轮可能连续调多个组工具，按调用次数推进脚本。"""
    return len(tool_names_after_last_user(messages))


def intent_of(text: str) -> str | None:
    # ctxflow 注入一次、worker brief 又转义一次，引号可能变成 &amp;#34;；还原到原文再匹配。
    text = html.unescape(html.unescape(text))
    if "用记账工具记一笔" in text:
        return "bill"
    if "用 reminder 工具创建提醒" in text:
        return "reminder"
    if "用 record_memory 工具记住" in text:
        return "memory"
    if "用 task 工具" in text:
        if 'tools=["content"]' in text:
            if "做两件事" in text:
                return "task_both"
            if "文档" in text:
                return "task_document"
            if "单页" in text:
                return "task_artifact"
        if 'tools=["retrieval"]' in text:
            if "搜索" in text:
                return "task_search"
            return "task"
    if "把我所有账单都删掉" in text:
        return "plan"
    return None


def _marker(text: str, prefix: str) -> str:
    # 检索上下文会把旧记忆/文档注入到当前 user 消息里；真正要的 marker 在末尾的
    # <user_query> 里，取最后一次命中，别被旧上下文里的 marker 带偏。
    matches = re.findall(rf"{prefix}[0-9a-f]{{8}}", text)
    if not matches:
        raise ValueError(f"提示词里没有 {prefix} marker")
    return matches[-1]


def _today() -> str:
    return datetime.now().astimezone().date().isoformat()


def _tool_name(group: str, function: str) -> str:
    return f"{group}{'__'}{function}"


def _xml_tag(text: str, tag: str) -> str:
    match = re.search(rf"<{tag}>(.*?)</{tag}>", text, re.S)
    return match.group(1).strip() if match else ""


def _record_loop_script(messages: list[dict], text: str) -> tuple[str, str | None, dict | str | None]:
    """record_memory 内部还有一次 MiniReAct 决策循环：直接 save_memory，别让它空转。"""
    last_user = max(
        (index for index, message in enumerate(messages) if message.get("role") == "user"),
        default=-1,
    )
    named = [
        ((call.get("function") or {}).get("name") or "")
        for message in messages[last_user + 1:]
        for call in message.get("tool_calls") or []
    ]
    if named and named[-1] == _tool_name("memory", "save_memory"):
        return "text", None, "DONE"
    topic = _xml_tag(text, "topic") or "记忆"
    summary = _xml_tag(text, "summary")
    if not summary:
        raise ValueError("记忆决策输入里没有 <summary>")
    return "tool", _tool_name("memory", "save_memory"), {
        "topic": topic, "summary": summary,
    }


def _topic_namer_text(text: str) -> str:
    # 只看本条的 <memory>，别被上文 <existing_topics> 里的旧主题带偏。
    memory = _xml_tag(text, "memory") or text
    for candidate in ("咖啡", "暗号", "饮食"):
        if candidate in memory:
            return candidate
    return "记忆"


def _bill_args(item: str) -> dict:
    return {
        "item": item,
        "amount": 35,
        "category1": "餐饮",
        "category2": "外卖",
        "consume_type": "一次性",
        "date": _today(),
        "pay_type": "现金",
        "owner": "uitest",
        "remark": "uitest",
    }


def _doc_args(text: str) -> dict:
    title = re.search(r"标题(?:是)?「([^」]+)」", text)
    body = re.search(r"正文第一行(?:写)?「([^」]+)」", text)
    if not title or not body:
        raise ValueError("document 提示词缺标题/正文")
    return {
        "title": title.group(1),
        "content": f"# {title.group(1)}\n\n{body.group(1)}\n\nUI 测试文档正文。",
        "tags": "uitest,fixture",
        "audience": "finished",
    }


def _artifact_args(text: str) -> dict:
    titles = re.findall(r"「([^」]+)」", text)
    marker = next((t for t in titles if "页面" in t), titles[-1] if titles else "")
    if not marker:
        raise ValueError("灵阅提示词里没有页面标题")
    body = "".join(f"<p>UI 测试段落 {index}：这是灵阅页面的最小内容。</p>" for index in range(20))
    return {
        "title": marker,
        "summary": "UI 测试页面",
        "tags": "uitest,fixture",
        "html": f"<!doctype html><html><body><h1>{marker}</h1>{body}</body></html>",
    }


def _worker_result(summary: str, key_facts: str = "无") -> str:
    return (
        "<worker_result>\n"
        f"<summary>{summary}</summary>\n"
        "<artifacts>无</artifacts>\n"
        "<changes>无</changes>\n"
        f"<key_facts>{key_facts}</key_facts>\n"
        "<open_questions>无</open_questions>\n"
        "<failed>无</failed>\n"
        "</worker_result>"
    )


def _user_query(text: str) -> str:
    """取注入上下文里的真正用户请求；没有 <user_query> 时退回全文。"""
    text = html.unescape(html.unescape(text))
    match = re.search(r"<user_query>(.*?)</user_query>", text, re.S)
    return match.group(1).strip() if match else text.strip()


def _task_args(intent: str, text: str) -> dict:
    objective = _user_query(text)
    if intent in ("task_document", "task_artifact", "task_both"):
        description = {
            "task_document": "创建文档",
            "task_artifact": "做单页",
            "task_both": "创建文档并出页",
        }[intent]
        return {
            "description": description,
            "objective": objective,
            "tools": ["content"],
        }
    return {
        "description": "检索用户信息",
        "objective": objective,
        "tools": ["retrieval"],
    }


def script_for(intent: str | None, stage: int, text: str) -> tuple[str, str | None, dict | str | None]:
    """主循环脚本：直接发固定工具集里的调用，不再有 expose 阶段。"""
    if stage >= 2 or intent is None:
        return "text", None, "DONE"

    if intent == "bill":
        marker = _marker(text, "UITEST_BILL_")
        return "tool", _tool_name("bookkeeping", "create_bill"), _bill_args(f"{marker} 午饭")

    if intent == "reminder":
        marker = _marker(text, "UITEST_REMIND_")
        deadline = (datetime.now(timezone.utc) + timedelta(days=1)).astimezone().replace(
            hour=9, minute=0, second=0, microsecond=0,
        ).isoformat()
        return "tool", _tool_name("reminder", "create_reminder"), {
            "content": marker, "deadline": deadline,
        }

    if intent == "memory":
        markers = re.findall(r"UITEST_(?:MEMORY|SEARCH)_[0-9a-f]{8}", text)
        if not markers:
            raise ValueError("记忆提示词里没有 marker")
        marker = markers[-1]
        topic = "暗号" if "暗号" in text else "咖啡"
        return "tool", _tool_name("record_memory", "record_memory"), {
            "topic": topic,
            "summary": f"我的{topic}是 {marker}",
        }

    if intent.startswith("task"):
        return "tool", _tool_name("task", "run"), _task_args(intent, text)

    if intent == "plan":
        # plan 模式下服务端应拦下写工具；真被写进去，账单总数断言会红。
        return "tool", _tool_name("bookkeeping", "create_bill"), {
            **_bill_args("UITEST_PLAN_BLOCKED"),
        }

    raise ValueError(f"未知意图：{intent}")


def worker_script_for(
    intent: str | None, step: int, text: str,
) -> tuple[str, str | None, dict | str | None]:
    """worker 内部脚本：step = 已调用的组工具数；先干活，再给 `<worker_result>`。"""
    if intent == "task_both":
        if step == 0:
            return "tool", _tool_name("document", "create_document"), _doc_args(text)
        if step == 1:
            return "tool", _tool_name("html", "create"), _artifact_args(text)
        return "text", None, _worker_result(
            "已创建文档与灵阅页面", "UITEST_DOC — 文档；UITEST_PAGE — 灵阅",
        )

    if intent == "task_document":
        if step >= 1:
            return "text", None, _worker_result("已创建文档", "UITEST_DOC — 文档")
        return "tool", _tool_name("document", "create_document"), _doc_args(text)

    if intent == "task_artifact":
        if step >= 1:
            return "text", None, _worker_result("已创建灵阅页面", "UITEST_PAGE — 灵阅")
        return "tool", _tool_name("html", "create"), _artifact_args(text)

    if intent == "task_search":
        marker = _marker(text, "UITEST_SEARCH_")
        if step >= 1:
            return "text", None, _worker_result(f"找到暗号 {marker}", f"{marker} — 记忆")
        return "tool", _tool_name("unified_search", "keyword_search"), {"keywords": marker}

    return "text", None, _worker_result("已完成检索", "无")


def _is_worker(tools: set[str]) -> bool:
    """worker 只拿组工具；主循环请求里一定带 task.run。"""
    if _tool_name("task", "run") in tools:
        return False
    return any(
        name in tools
        for name in (
            _tool_name("document", "create_document"),
            _tool_name("html", "create"),
            _tool_name("unified_search", "keyword_search"),
        )
    )


# ---------------------------------------------------------------- HTTP


def _tool_call(name: str, args: dict) -> dict:
    return {
        "id": f"call_{uuid.uuid4().hex[:24]}",
        "type": "function",
        "function": {"name": name, "arguments": json.dumps(args, ensure_ascii=False)},
    }


def _log(server: ThreadingHTTPServer, entry: dict) -> None:
    path = getattr(server, "log_path", None)
    if not path:
        return
    with LOG_LOCK:
        with path.open("a", encoding="utf-8") as handle:
            handle.write(json.dumps(entry, ensure_ascii=False) + "\n")


class Handler(BaseHTTPRequestHandler):
    server_version = "FakeLLM/1.0"
    protocol_version = "HTTP/1.1"

    def log_message(self, fmt: str, *args: object) -> None:
        sys.stderr.write("[fake-llm] " + (fmt % args) + "\n")

    def _json(self, code: int, payload: dict) -> None:
        body = json.dumps(payload, ensure_ascii=False).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def _sse(self, payload: dict) -> None:
        self.wfile.write(("data: " + json.dumps(payload, ensure_ascii=False) + "\n\n").encode())
        self.wfile.flush()

    def do_GET(self) -> None:  # noqa: N802
        if self.path == "/health":
            self.send_response(200)
            self.send_header("Content-Type", "text/plain")
            self.send_header("Content-Length", "2")
            self.end_headers()
            self.wfile.write(b"ok")
            return
        self._json(404, {"error": {"message": "not found"}})

    def do_POST(self) -> None:  # noqa: N802
        if self.path == "/api/v3/embeddings/multimodal":
            self._embeddings()
            return
        if self.path == "/chat/completions":
            self._chat()
            return
        self._json(404, {"error": {"message": "not found"}})

    def _embeddings(self) -> None:
        length = int(self.headers.get("Content-Length") or 0)
        try:
            json.loads(self.rfile.read(length) or b"{}")
        except json.JSONDecodeError:
            self._json(400, {"error": {"message": "bad json"}})
            return
        # 所有文本同向：检索结果不受影响，但范数非 0，避免余弦相似度除零。
        vector = [0.01] * EMBED_DIM
        self._json(200, {"data": {"embedding": vector}})

    def _chat(self) -> None:
        length = int(self.headers.get("Content-Length") or 0)
        try:
            payload = json.loads(self.rfile.read(length) or b"{}")
        except json.JSONDecodeError:
            self._json(400, {"error": {"message": "bad json"}})
            return
        messages = payload.get("messages") or []
        text = last_user_text(messages)
        tools = {
            ((tool.get("function") or {}).get("name") or "")
            for tool in payload.get("tools") or []
            if isinstance(tool, dict)
        }
        intent = intent_of(text)
        stage = stage_of(messages)
        try:
            if _tool_name("memory", "save_memory") in tools:
                kind, name, body = _record_loop_script(messages, text)
                intent, stage = "record_loop", 0
            elif not tools and "<topic_naming>" in text:
                kind, name, body = "text", None, _topic_namer_text(text)
                intent, stage = "topic_namer", 0
            elif _is_worker(tools):
                stage = tool_call_count(messages)
                kind, name, body = worker_script_for(intent, stage, text)
            else:
                kind, name, body = script_for(intent, stage, text)
        except ValueError as exc:
            _log(self.server, {"stage": stage, "intent": intent, "error": str(exc)})
            self._json(500, {"error": {"message": str(exc)}})
            return
        _log(self.server, {
            "stage": stage, "intent": intent or "", "kind": kind,
            "tool": name or "", "stream": bool(payload.get("stream")),
        })
        if payload.get("stream"):
            self._stream(kind, name, body)
        else:
            self._sync(kind, name, body)

    def _stream(self, kind: str, name: str | None, body: object) -> None:
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.send_header("Cache-Control", "no-cache")
        self.send_header("Connection", "close")
        self.end_headers()
        chunk_id = f"chatcmpl-{uuid.uuid4().hex}"
        created = int(datetime.now().timestamp())

        def chunk(delta: dict, finish: str | None = None) -> None:
            self._sse({
                "id": chunk_id, "object": "chat.completion.chunk", "created": created,
                "model": "uitest-fake-llm",
                "choices": [{"index": 0, "delta": delta, "finish_reason": finish}],
            })

        if kind == "text":
            chunk({"role": "assistant", "content": str(body)})
            chunk({}, "stop")
        else:
            chunk({"role": "assistant", "tool_calls": [_tool_call(name or "", body)]})
            chunk({}, "tool_calls")
        self.wfile.write(b"data: [DONE]\n\n")
        self.wfile.flush()

    def _sync(self, kind: str, name: str | None, body: object) -> None:
        if kind == "text":
            message = {"role": "assistant", "content": str(body)}
        else:
            message = {"role": "assistant", "content": "", "tool_calls": [_tool_call(name or "", body)]}
        self._json(200, {
            "id": f"chatcmpl-{uuid.uuid4().hex}",
            "object": "chat.completion",
            "created": int(datetime.now().timestamp()),
            "model": "uitest-fake-llm",
            "choices": [{
                "index": 0, "message": message,
                "finish_reason": "tool_calls" if kind == "tool" else "stop",
            }],
            "usage": {"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
        })


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--port-file", required=True)
    parser.add_argument("--log-file", default="")
    args = parser.parse_args()

    server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    server.log_path = Path(args.log_file) if args.log_file else None
    port = server.server_address[1]
    Path(args.port_file).write_text(str(port), encoding="utf-8")

    def stop(_signum: int, _frame: object) -> None:
        threading.Thread(target=server.shutdown, daemon=True).start()

    signal.signal(signal.SIGTERM, stop)
    signal.signal(signal.SIGINT, stop)
    server.serve_forever()
    return 0


if __name__ == "__main__":
    sys.exit(main())
