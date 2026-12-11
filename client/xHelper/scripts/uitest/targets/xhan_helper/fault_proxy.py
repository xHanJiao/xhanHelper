#!/usr/bin/env python3
"""UI 测试用 HTTP 故障代理：默认透传，控制口按路径注入 500 / 延迟 / 401。

只给 `run_uitest.sh --regress` 的测试实例用，不碰产品代码：

    python3 fault_proxy.py --target http://localhost:8083 --port-file <file>

控制口与业务请求同一个端口：

    POST   /__fault  {"path": "regex", "status": 500, "delay": 1.5, "times": 1}
    GET    /__fault  当前规则
    DELETE /__fault  清空

`times` 缺省 = 不限次数；每次命中递减。SSE / 大文件走流式透传（不整包缓冲），
上游 chunked 时用 connection-close 分帧。
"""

from __future__ import annotations

import argparse
import http.client
import json
import re
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import urlparse

HOP_BY_HOP = {
    "connection",
    "keep-alive",
    "proxy-authenticate",
    "proxy-authorization",
    "te",
    "trailers",
    "transfer-encoding",
    "upgrade",
}
LOCK = threading.Lock()
RULES: list[dict] = []


def inject_rule(rule: dict) -> dict:
    pattern = str(rule.get("path") or "")
    re.compile(pattern)  # 非法正则直接 400，不要静默当成不匹配
    item = {
        "path": pattern,
        "status": int(rule["status"]) if rule.get("status") is not None else None,
        "delay": float(rule.get("delay") or 0),
        "times": int(rule["times"]) if rule.get("times") is not None else None,
    }
    with LOCK:
        RULES.append(item)
    return item


def clear_rules() -> None:
    with LOCK:
        RULES.clear()


def take_rule(path: str) -> dict | None:
    """返回命中的规则；有次数限制的规则命中后递减。"""
    with LOCK:
        for rule in RULES:
            if not re.search(rule["path"], path):
                continue
            if rule["times"] is not None:
                if rule["times"] <= 0:
                    continue
                rule["times"] -= 1
            return dict(rule)
    return None


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    server_version = "xhanuitest-fault-proxy"

    target: str = ""
    log_file: str = ""

    def do_GET(self) -> None:
        self._handle()

    def do_HEAD(self) -> None:
        self._handle()

    def do_POST(self) -> None:
        self._handle()

    def do_PUT(self) -> None:
        self._handle()

    def do_PATCH(self) -> None:
        self._handle()

    def do_DELETE(self) -> None:
        self._handle()

    def log_message(self, fmt: str, *args) -> None:
        pass

    def _log(self, record: dict) -> None:
        if not self.log_file:
            return
        try:
            with open(self.log_file, "a", encoding="utf-8") as fh:
                fh.write(json.dumps(record, ensure_ascii=False) + "\n")
        except OSError as exc:
            print(f"warning: fault-proxy 日志写入失败：{exc}", file=sys.stderr)

    def _handle(self) -> None:
        if self.path.startswith("/__fault"):
            self._control()
            return
        rule = take_rule(self.path)
        start = time.monotonic()
        if rule and rule["delay"] > 0:
            time.sleep(rule["delay"])
        if rule and rule["status"]:
            body = json.dumps(
                {"error": f"injected fault {rule['status']}", "path": self.path},
                ensure_ascii=False,
            ).encode()
            self.send_response(rule["status"])
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            if self.command != "HEAD":
                self.wfile.write(body)
            self._log({
                "method": self.command, "path": self.path,
                "status": rule["status"], "injected": True,
                "ms": round((time.monotonic() - start) * 1000),
            })
            return
        self._forward(rule, start)

    def _control(self) -> None:
        length = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(length) if length else b""
        if self.command == "GET":
            with LOCK:
                payload = {"rules": [dict(rule) for rule in RULES]}
            status = 200
        elif self.command == "DELETE":
            clear_rules()
            payload = {"rules": []}
            status = 200
        elif self.command == "POST":
            try:
                payload = inject_rule(json.loads(raw or b"{}"))
                status = 200
            except (ValueError, KeyError, TypeError, re.error) as exc:
                payload = {"error": f"bad rule: {exc}"}
                status = 400
        else:
            payload = {"error": "method not allowed"}
            status = 405
        body = json.dumps(payload, ensure_ascii=False).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def _forward(self, rule: dict | None, start: float) -> None:
        length = int(self.headers.get("Content-Length") or 0)
        body = self.rfile.read(length) if length else None
        upstream = urlparse(self.target)
        headers = {
            key: value for key, value in self.headers.items()
            if key.lower() not in HOP_BY_HOP
        }
        conn = http.client.HTTPConnection(
            upstream.hostname or "127.0.0.1", upstream.port or 80, timeout=600,
        )
        try:
            conn.request(self.command, self.path, body=body, headers=headers)
            response = conn.getresponse()
            chunked = (response.getheader("Transfer-Encoding") or "").lower() == "chunked"
            self.send_response_only(response.status, response.reason)
            for key, value in response.getheaders():
                if key.lower() not in HOP_BY_HOP and key.lower() != "content-length":
                    self.send_header(key, value)
            if not chunked:
                encoded = response.getheader("Content-Length")
                if encoded is not None:
                    self.send_header("Content-Length", encoded)
                else:
                    self.close_connection = True
                    self.send_header("Connection", "close")
            else:
                self.close_connection = True
                self.send_header("Connection", "close")
            self.end_headers()
            written = 0
            while True:
                chunk = response.read1(65536)
                if not chunk:
                    break
                if self.command != "HEAD":
                    self.wfile.write(chunk)
                    self.wfile.flush()
                    written += len(chunk)
            self._log({
                "method": self.command, "path": self.path,
                "status": response.status, "injected": False,
                "bytes": written, "ms": round((time.monotonic() - start) * 1000),
            })
        except (BrokenPipeError, ConnectionResetError) as exc:
            # 客户端主动断开（关面板 / 取消 SSE）是预期路径，不是代理故障。
            self._log({
                "method": self.command, "path": self.path,
                "status": 0, "injected": False, "error": type(exc).__name__,
                "ms": round((time.monotonic() - start) * 1000),
            })
        finally:
            conn.close()


def serve(target: str, port: int = 0, log_file: str = "") -> ThreadingHTTPServer:
    handler = type("BoundHandler", (Handler,), {"target": target, "log_file": log_file})
    server = ThreadingHTTPServer(("127.0.0.1", port), handler)
    server.daemon_threads = True
    return server


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--target", required=True)
    parser.add_argument("--port", type=int, default=0)
    parser.add_argument("--port-file", required=True)
    parser.add_argument("--log-file", default="")
    args = parser.parse_args()

    server = serve(args.target, args.port, args.log_file)
    Path(args.port_file).write_text(str(server.server_address[1]), encoding="utf-8")
    print(f"==> fault proxy {server.server_address[1]} -> {args.target}", file=sys.stderr)
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        server.server_close()
    return 0


if __name__ == "__main__":
    sys.exit(main())
