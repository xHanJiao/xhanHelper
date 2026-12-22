"""故障代理：默认透传、按路径注入 500 / 延迟、SSE 不整包缓冲、规则可清。

纯逻辑用例，不启动 App；不依赖测试实例（安全档可跑）。
"""

from __future__ import annotations

import http.client
import json
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import pytest

from uitest.targets.xhan_helper import fault_proxy


pytestmark = pytest.mark.no_app


class _Upstream(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *args):
        pass

    def do_GET(self):
        if self.path == "/sse":
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Transfer-Encoding", "chunked")
            self.end_headers()
            for i in range(2):
                payload = f"data: {i}\n\n".encode()
                self.wfile.write(f"{len(payload):x}\r\n".encode() + payload + b"\r\n")
                self.wfile.flush()
                time.sleep(0.35)
            self.wfile.write(b"0\r\n\r\n")
            self.wfile.flush()
            return
        body = json.dumps({"path": self.path}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


def _start(server: ThreadingHTTPServer) -> threading.Thread:
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    return thread


@pytest.fixture()
def stack():
    upstream = ThreadingHTTPServer(("127.0.0.1", 0), _Upstream)
    upstream.daemon_threads = True
    _start(upstream)
    proxy = fault_proxy.serve(f"http://127.0.0.1:{upstream.server_address[1]}", 0)
    _start(proxy)
    fault_proxy.clear_rules()
    try:
        yield upstream.server_address[1], proxy.server_address[1]
    finally:
        fault_proxy.clear_rules()
        proxy.shutdown()
        proxy.server_close()
        upstream.shutdown()
        upstream.server_close()


def _request(port: int, method: str, path: str, body: dict | None = None):
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=5)
    payload = json.dumps(body).encode() if body is not None else None
    headers = {"Content-Type": "application/json"} if payload else {}
    conn.request(method, path, body=payload, headers=headers)
    return conn, conn.getresponse()


def test_fault_proxy_passthrough_and_control(stack):
    """默认透传；注入 500 命中后恢复；DELETE 清规则；非法正则 400。"""
    _, proxy_port = stack

    conn, resp = _request(proxy_port, "GET", "/hello")
    assert resp.status == 200
    assert json.loads(resp.read()) == {"path": "/hello"}
    conn.close()

    conn, resp = _request(proxy_port, "POST", "/__fault", {"path": "^/boom", "status": 500})
    assert resp.status == 200
    assert resp.read()
    conn.close()

    conn, resp = _request(proxy_port, "GET", "/boom")
    assert resp.status == 500
    assert "injected fault" in resp.read().decode()
    conn.close()

    conn, resp = _request(proxy_port, "GET", "/hello")
    assert resp.status == 200
    conn.close()

    conn, resp = _request(proxy_port, "POST", "/__fault", {"path": "^(bad"})
    assert resp.status == 400
    conn.close()

    conn, resp = _request(proxy_port, "DELETE", "/__fault")
    assert resp.status == 200
    conn.close()

    conn, resp = _request(proxy_port, "GET", "/boom")
    assert resp.status == 200
    conn.close()


def test_fault_proxy_delay_and_sse_streaming(stack):
    """延迟规则真的拖慢；SSE 首块先到、末块后到（代理没有整包缓冲）。"""
    _, proxy_port = stack

    conn, resp = _request(proxy_port, "POST", "/__fault", {"path": "^/slow", "delay": 0.5})
    resp.read()
    conn.close()

    start = time.monotonic()
    conn, resp = _request(proxy_port, "GET", "/slow")
    assert resp.status == 200
    elapsed = time.monotonic() - start
    resp.read()
    conn.close()
    assert elapsed >= 0.45, f"延迟没有生效：{elapsed:.2f}s"

    conn, resp = _request(proxy_port, "GET", "/sse")
    assert resp.status == 200
    first = time.monotonic()
    first_line = resp.readline()
    assert first_line.startswith(b"data: 0")
    rest = resp.read()
    total = time.monotonic() - first
    conn.close()
    assert b"data: 1" in rest
    assert total >= 0.25, f"SSE 被整包缓冲（首末块只差 {total:.2f}s）"
