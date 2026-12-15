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
SEQ = 0


def chunk(tag: bytes, data: bytes) -> bytes:
    return struct.pack(">I", len(data)) + tag + data + struct.pack(">I", zlib.crc32(tag + data) & 0xFFFFFFFF)


def make_png(width: int, height: int, color: tuple[int, int, int] = (0x2F, 0x7D, 0x63)) -> bytes:
    """纯色 PNG；宽高与请求一致，卡片副标题能读到真实尺寸。"""
    row = b"\x00" + bytes(color) * width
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


def request_summary(payload: dict) -> dict:
    """只记请求形状，不落 prompt / base64 参考图内容。"""
    image = payload.get("image")
    count = len(image) if isinstance(image, list) else (1 if image else 0)
    return {"size": payload.get("size"), "has_image": count > 0, "image_count": count}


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
        summary = request_summary(payload)
        log_path = getattr(self.server, "log_path", None)
        if log_path:
            with LOCK:
                with log_path.open("a", encoding="utf-8") as log:
                    log.write(json.dumps(summary, ensure_ascii=False) + "\n")
        width, height = parse_size(payload.get("size"))
        key = uuid.uuid4().hex
        with LOCK:
            # 每次请求换色：同用户 SHA 去重会把两张逐字节相同的假图合成一个 asset，
            # 生成→编辑的回归就只剩一张卡。真实模型输出本来也不会逐字节相同。
            global SEQ
            SEQ += 1
            color = ((0x2F + SEQ * 53) % 256, (0x7D + SEQ * 29) % 256, (0x63 + SEQ * 17) % 256)
            IMAGES[key] = make_png(width, height, color)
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
    parser.add_argument("--log-file", help="把每次请求的形状追加写入该文件（不含 prompt/base64）")
    parser.add_argument("--selftest", action="store_true")
    args = parser.parse_args()

    if args.selftest:
        data = make_png(*DEFAULT_SIZE)
        width, height = struct.unpack(">II", data[16:24])
        assert (width, height) == DEFAULT_SIZE, (width, height)
        assert parse_size("2816x1584") == (2816, 1584)
        assert parse_size("bad") == DEFAULT_SIZE
        assert request_summary({"size": "1K", "image": ["data:image/png;base64,AAA"]}) == {
            "size": "1K", "has_image": True, "image_count": 1,
        }
        assert request_summary({"size": "1152x864"}) == {
            "size": "1152x864", "has_image": False, "image_count": 0,
        }
        assert request_summary({"image": "data:image/png;base64,AAA"})["image_count"] == 1
        assert make_png(4, 4, (1, 2, 3)) != make_png(4, 4, (4, 5, 6))
        print("fake_ark selftest ok")
        return 0

    server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    port = server.server_address[1]
    if args.log_file:
        log_path = Path(args.log_file)
        log_path.parent.mkdir(parents=True, exist_ok=True)
        log_path.touch()
        server.log_path = log_path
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
