"""测试用户的后端 API 客户端（标准库）。

契约快照与 API 层工具旅程共用：`get/post` 返回 `data`，`chat` 读 SSE 到 done，
`tool_names` 从落库的 `tool_calls_json` 里取真实工具名（断言效果，不看模型措辞）。
"""

from __future__ import annotations

import json
import time
import urllib.error
import urllib.request


class APIError(RuntimeError):
    pass


class APIClient:
    def __init__(self, base: str, token: str | None):
        self.base = base.rstrip("/")
        self.token = token or ""

    def _request(self, method: str, path: str, body: dict | None = None,
                 timeout: float = 30, raw: bytes | None = None,
                 content_type: str | None = None) -> dict:
        data = None
        headers: dict[str, str] = {}
        if raw is not None:
            data = raw
            headers["Content-Type"] = content_type or "application/octet-stream"
        elif body is not None:
            data = json.dumps(body).encode()
            headers["Content-Type"] = "application/json"
        if self.token:
            headers["Authorization"] = f"Bearer {self.token}"
        request = urllib.request.Request(self.base + path, data=data, headers=headers, method=method)
        try:
            with urllib.request.urlopen(request, timeout=timeout) as response:
                raw = response.read().decode()
        except urllib.error.HTTPError as exc:
            body_text = exc.read().decode(errors="replace")
            raise APIError(f"{method} {path} HTTP {exc.code}: {body_text}") from exc
        except urllib.error.URLError as exc:
            raise APIError(f"{method} {path} 连接失败：{exc.reason}") from exc
        try:
            payload = json.loads(raw)
        except json.JSONDecodeError as exc:
            raise APIError(f"{method} {path} 返回不是 JSON：{raw[:300]}") from exc
        if payload.get("status") == "error":
            raise APIError(f"{method} {path} 失败：{payload.get('errMsg') or payload.get('error')}")
        return payload.get("data")

    def get(self, path: str, timeout: float = 30):
        return self._request("GET", path, timeout=timeout)

    def post(self, path: str, body: dict | None = None, timeout: float = 30):
        return self._request("POST", path, body, timeout=timeout)

    def put(self, path: str, body: dict, timeout: float = 30):
        return self._request("PUT", path, body, timeout=timeout)

    def patch(self, path: str, body: dict, timeout: float = 30):
        return self._request("PATCH", path, body, timeout=timeout)

    def delete(self, path: str, timeout: float = 30):
        return self._request("DELETE", path, timeout=timeout)

    def upload_image(self, data: bytes, mime: str = "image/png") -> str:
        payload = self._request("POST", "/api/images/upload", raw=data, content_type=mime)
        return payload["image_id"]

    def create_conversation(self) -> str:
        data = self.post("/api/conversations", {})
        return data["id"]

    def messages(self, conversation_id: str) -> list[dict]:
        data = self.get(f"/api/conversations/{conversation_id}/messages")
        if not isinstance(data, list):
            raise APIError(f"messages 返回不是列表：{type(data).__name__}")
        return data

    def tool_names(self, conversation_id: str) -> list[str]:
        names: list[str] = []
        for msg in self.messages(conversation_id):
            raw = msg.get("tool_calls_json")
            if not raw:
                continue
            try:
                calls = json.loads(raw)
            except json.JSONDecodeError as exc:
                raise APIError(f"tool_calls_json 不是 JSON（msg={msg.get('id')}）：{exc}") from exc
            for call in calls or []:
                name = (call.get("function") or {}).get("name")
                if name:
                    names.append(name)
        return names

    def wait_tool_names(self, conversation_id: str, wanted: set[str],
                        timeout: float = 20) -> list[str]:
        deadline = time.time() + timeout
        last: list[str] = []
        while time.time() < deadline:
            last = self.tool_names(conversation_id)
            if wanted <= set(last):
                return last
            time.sleep(0.5)
        raise APIError(f"等不到工具调用 {sorted(wanted)}（最后：{last}）")

    def tool_results(self, conversation_id: str) -> list:
        """取 cleanMessages 注入到 assistant.tool_calls_json 的 result（tool 消息不下发）。"""
        results: list = []
        for msg in self.messages(conversation_id):
            raw = msg.get("tool_calls_json")
            if not raw:
                continue
            try:
                calls = json.loads(raw)
            except json.JSONDecodeError as exc:
                raise APIError(f"tool_calls_json 不是 JSON（msg={msg.get('id')}）：{exc}") from exc
            for call in calls or []:
                if "result" in call:
                    results.append(call["result"])
        return results

    def wait_tool_result(self, conversation_id: str, needle: str,
                         timeout: float = 30) -> object:
        deadline = time.time() + timeout
        last = 0
        while time.time() < deadline:
            results = self.tool_results(conversation_id)
            last = len(results)
            for result in results:
                text = result if isinstance(result, str) else json.dumps(result, ensure_ascii=False)
                if needle in text:
                    return result
            time.sleep(0.5)
        raise APIError(f"等不到工具结果 {needle!r}（{timeout}s，结果数 {last}）")

    def wait_text(self, conversation_id: str, needle: str, role: str | None = None,
                  timeout: float = 30) -> dict:
        deadline = time.time() + timeout
        last = 0
        while time.time() < deadline:
            msgs = self.messages(conversation_id)
            last = len(msgs)
            for msg in msgs:
                if role and msg.get("role") != role:
                    continue
                if needle in (msg.get("content") or ""):
                    return msg
            time.sleep(0.5)
        raise APIError(f"等不到消息文本 {needle!r}（{timeout}s，消息数 {last}）")

    def chat(self, message: str, conversation_id: str | None = None,
             timeout: float = 240) -> list[dict]:
        """POST /api/chat，读到 done/error 为止；返回 [(event, data), ...]。"""
        body: dict = {"message": message}
        if conversation_id:
            body["conversation_id"] = conversation_id
        request = urllib.request.Request(
            self.base + "/api/chat",
            data=json.dumps(body).encode(),
            headers={
                "Authorization": f"Bearer {self.token}",
                "Content-Type": "application/json",
            },
            method="POST",
        )
        events: list[dict] = []
        current = "message"
        try:
            with urllib.request.urlopen(request, timeout=timeout) as response:
                for raw in response:
                    line = raw.decode("utf-8", "replace").rstrip("\r\n")
                    if not line:
                        current = "message"
                        continue
                    if line.startswith(":"):
                        continue
                    if line.startswith("event:"):
                        current = line.split(":", 1)[1].strip()
                        continue
                    if not line.startswith("data:"):
                        continue
                    raw_data = line.split(":", 1)[1].lstrip()
                    try:
                        payload = json.loads(raw_data)
                    except json.JSONDecodeError:
                        payload = raw_data
                    events.append({"event": current, "data": payload})
                    if current == "error":
                        raise APIError(f"chat error：{payload}")
                    if current == "done":
                        return events
        except urllib.error.HTTPError as exc:
            body_text = exc.read().decode(errors="replace")
            raise APIError(f"POST /api/chat HTTP {exc.code}: {body_text}") from exc
        except urllib.error.URLError as exc:
            raise APIError(f"POST /api/chat 连接失败：{exc.reason}") from exc
        raise APIError("SSE 提前结束（没有 done/error）")
