#!/usr/bin/env python3
"""UI 回归基线用的本地假方舟：按请求 size 返回同尺寸 PNG，不调真实 Seedream。

只在 `run_uitest.sh` 自起测试后端时启动（`XHAN_IMAGE_GEN_BASE_URL` 指向这里）；
端口由内核分配，通过 `--port-file` 回写给父进程。零第三方依赖。
"""

from __future__ import annotations

import argparse
import json
import signal
import struct
import sys
import threading
import uuid
import zlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

DEFAULT_SIZE = (1152, 864)
MAX_SIDE = 2816
IMAGES: dict[str, bytes] = {}
LOCK = threading.Lock()


def chunk(tag: bytes, data: bytes) -> bytes:
    return struct.pack(">I", len(data)) + tag + data + struct.pack(">I", zlib.crc32(tag + data) & 0xFFFFFFFF)


def make_png(width: int, height: int) -> bytes:
    """纯色 PNG；宽高与请求一致，卡片副标题能读到真实尺寸。"""
    row = b"\x00" + bytes((0x2F, 0x7D, 0x63)) * width  # appAccent 绿
    return (
        b"\x89PNG\r\n\x1a\n"
        + chunk(b"IHDR", struct.pack(">IIBBBBB", width, height, 8, 2, 0, 0, 0))
        + chunk(b"IDAT", zlib.compress(row * height, 6))
        + chunk(b"IEND", b"")
    )


def parse_size(raw: object) -> tuple[int, int]:
    if isinstance(raw, str) and "x" in raw:
        width, _, height = raw.partition("x")
        try:
            w, h = int(width), int(height)
            if 1 <= w <= MAX_SIDE and 1 <= h <= MAX_SIDE:
                return w, h
        except ValueError:
            pass
    return DEFAULT_SIZE


class Handler(BaseHTTPRequestHandler):
    server_version = "FakeArk/1.0"

    def log_message(self, fmt: str, *args: object) -> None:
        sys.stderr.write("[fake-ark] " + (fmt % args) + "\n")

    def _json(self, code: int, payload: dict) -> None:
        body = json.dumps(payload).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_POST(self) -> None:  # noqa: N802 — BaseHTTPRequestHandler 约定
        if self.path != "/images/generations":
            self._json(404, {"error": {"message": "not found"}})
            return
        length = int(self.headers.get("Content-Length") or 0)
        try:
            payload = json.loads(self.rfile.read(length) or b"{}")
        except json.JSONDecodeError:
            self._json(400, {"error": {"message": "bad json"}})
            return
        width, height = parse_size(payload.get("size"))
        key = uuid.uuid4().hex
        with LOCK:
            IMAGES[key] = make_png(width, height)
        port = self.server.server_address[1]
        self._json(200, {"data": [{"url": f"http://127.0.0.1:{port}/img/{key}.png"}]})

    def do_GET(self) -> None:  # noqa: N802
        if self.path == "/health":
            self.send_response(200)
            self.send_header("Content-Type", "text/plain")
            self.end_headers()
            self.wfile.write(b"ok")
            return
        if self.path.startswith("/img/") and self.path.endswith(".png"):
            key = self.path[len("/img/") : -len(".png")]
            with LOCK:
                data = IMAGES.get(key)
            if data is None:
                self._json(404, {"error": {"message": "unknown image"}})
                return
            self.send_response(200)
            self.send_header("Content-Type", "image/png")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)
            return
        self._json(404, {"error": {"message": "not found"}})


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--port-file", help="启动后把监听端口写进该文件")
    parser.add_argument("--selftest", action="store_true")
    args = parser.parse_args()

    if args.selftest:
        data = make_png(*DEFAULT_SIZE)
        width, height = struct.unpack(">II", data[16:24])
        assert (width, height) == DEFAULT_SIZE, (width, height)
        assert parse_size("2816x1584") == (2816, 1584)
        assert parse_size("bad") == DEFAULT_SIZE
        print("fake_ark selftest ok")
        return 0

    server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    port = server.server_address[1]
    if args.port_file:
        path = Path(args.port_file)
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(f"{port}\n")
    print(f"[fake-ark] listening on http://127.0.0.1:{port}", flush=True)

    def stop(*_args: object) -> None:
        threading.Thread(target=server.shutdown, daemon=True).start()

    signal.signal(signal.SIGTERM, stop)
    signal.signal(signal.SIGINT, stop)
    try:
        server.serve_forever()
    finally:
        server.server_close()
    return 0


if __name__ == "__main__":
    sys.exit(main())
