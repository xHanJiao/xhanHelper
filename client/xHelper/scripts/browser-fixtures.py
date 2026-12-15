#!/usr/bin/env python3
"""浏览器控制通道本地 fixture 服务（CEF 探针 / UI 测试共用页）。

用法：
  python3 browser-fixtures.py --port 0
启动后第一行打印 `LISTENING http://127.0.0.1:<port>`，路由：
  /health   200 ok
  /csp      严格 CSP 页（页面内 eval 被拦；#btn / #inp 供 CDP 输入探针）
"""
from __future__ import annotations

import argparse
import http.server
import sys
import threading

CSP = "default-src 'self'; script-src 'self' 'nonce-abc123' 'strict-dynamic' 'wasm-unsafe-eval'"

CSP_HTML = """<!doctype html>
<html><head><meta charset="utf-8"><title>Strict CSP Fixture</title>
<script nonce="abc123">
window.__pageScriptRan = true;
window.__pageEvalBlocked = false;
try { (0, eval)('1+1'); } catch (e) { window.__pageEvalBlocked = String(e && e.message || e); }
window.__ev = [];
window.__clicked = 0;
['mousedown','mouseup','click'].forEach(function(t){
  document.addEventListener(t, function(ev){ window.__ev.push({t:t, trusted:ev.isTrusted}); }, true);
});
document.addEventListener('DOMContentLoaded', function(){
  var btn = document.getElementById('btn');
  btn.addEventListener('click', function(ev){
    window.__clicked++;
    var out = document.getElementById('out');
    if (out) out.textContent = 'clicked:' + window.__clicked;
  });
});
</script>
</head>
<body>
  <h1>Strict CSP fixture</h1>
  <button id="btn">click me</button>
  <input id="inp" type="text" value="">
  <p id="out">idle</p>
</body></html>
"""

PLAIN_HTML = """<!doctype html>
<html><head><meta charset="utf-8"><title>Plain Fixture</title></head>
<body><h1>Plain fixture</h1><div id="log"></div></body></html>
"""


class Handler(http.server.BaseHTTPRequestHandler):
    def log_message(self, fmt, *args):  # 静音访问日志，避免污染探针脚本输出
        return

    def do_GET(self):
        path = self.path.split("?", 1)[0]
        if path == "/health":
            self._send(200, "ok", "text/plain; charset=utf-8")
        elif path == "/csp":
            self._send(200, CSP_HTML, "text/html; charset=utf-8",
                       extra={"Content-Security-Policy": CSP})
        elif path in ("/", "/plain"):
            self._send(200, PLAIN_HTML, "text/html; charset=utf-8")
        else:
            self._send(404, "not found", "text/plain; charset=utf-8")

    def _send(self, status: int, body: str, content_type: str, extra: dict | None = None):
        data = body.encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(data)))
        for key, value in (extra or {}).items():
            self.send_header(key, value)
        self.end_headers()
        self.wfile.write(data)


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--port", type=int, default=0)
    args = parser.parse_args()
    server = http.server.ThreadingHTTPServer(("127.0.0.1", args.port), Handler)
    port = server.server_address[1]
    print(f"LISTENING http://127.0.0.1:{port}", flush=True)
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        server.server_close()
    return 0


if __name__ == "__main__":
    sys.exit(main())
