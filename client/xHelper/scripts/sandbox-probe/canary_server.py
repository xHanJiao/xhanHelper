#!/usr/bin/env python3
"""sandbox-probe canary + fixture server (stdlib only).

- HTTP canary: 任何未知路径都会被记录为 hit（fetch/img/script/css/form/iframe/导航...都是同一个记录）。
  特殊端点（不记 hit）：/reset /hits /manifest.json /fixture/<name> /canonical/<id>.html
  /sandbox/<id>.html（带与生产内容端点一致的 CSP+sandbox 响应头）/wrapper/<id>.html（sandbox iframe 宿主页）。
- UDP canary: 记录 STUN/WebRTC/WebTransport 报文。
- 占位符替换：__CANARY_HTTP__ -> --public-url；__CANARY_STUN__ -> --stun-url；__RUN_NONCE__ 留给探针替换。

用法:
  python3 canary_server.py --public-url http://<本机局域网IP>:39479
  curl -s http://127.0.0.1:39479/reset
  curl -s http://127.0.0.1:39479/hits
"""
import argparse
import json
import os
import pathlib
import socket
import ssl
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from socketserver import BaseRequestHandler, ThreadingUDPServer
from urllib.parse import urlparse

SCRIPT_DIR = pathlib.Path(__file__).resolve().parent
CSP_V1 = ("default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; "
          "img-src data: blob: image:; font-src data:; media-src data: blob:; "
          "connect-src 'none'; frame-src 'none'; child-src 'none'; worker-src 'none'; "
          "manifest-src 'none'; object-src 'none'; base-uri 'none'; form-action 'none'")
PERMISSIONS_POLICY = ("accelerometer=(), autoplay=(), camera=(), clipboard-read=(), clipboard-write=(), "
                      "display-capture=(), encrypted-media=(), fullscreen=(), geolocation=(), gyroscope=(), "
                      "magnetometer=(), microphone=(), midi=(), payment=(), picture-in-picture=(), "
                      "publickey-credentials-get=(), screen-wake-lock=(), serial=(), usb=(), xr-spatial-tracking=()")

STATE = {'hits': [], 'lock': threading.Lock()}
ARGS = None
MANIFEST = None
FIXTURE_BY_ID = {}
FIXTURE_BY_FILE = {}
CANONICAL_DIR = None
FIXTURES_DIR = None


def record_hit(hit):
    with STATE['lock']:
        STATE['hits'].append(hit)
    print(f"[canary] HIT {json.dumps(hit, ensure_ascii=False)}", flush=True)


def substitute(text, nonce=None):
    text = text.replace('__CANARY_HTTP__', ARGS.public_url.rstrip('/'))
    text = text.replace('__CANARY_STUN__', ARGS.stun_url)
    if nonce:
        text = text.replace('__RUN_NONCE__', nonce)
    return text


def nonce_param(parsed):
    qs = parsed.query.split('&') if parsed.query else []
    for pair in qs:
        k, _, v = pair.partition('=')
        if k == 'nonce' and v:
            return v
    return None


def http_response(handler, status, body, content_type='text/plain; charset=utf-8', extra_headers=None):
    if isinstance(body, str):
        body = body.encode('utf-8')
    handler.send_response(status)
    handler.send_header('Content-Type', content_type)
    handler.send_header('Content-Length', str(len(body)))
    handler.send_header('Cache-Control', 'no-store')
    handler.send_header('Access-Control-Allow-Origin', '*')
    for k, v in (extra_headers or {}).items():
        handler.send_header(k, v)
    handler.end_headers()
    if handler.command != 'HEAD':
        handler.wfile.write(body)


class Handler(BaseHTTPRequestHandler):
    protocol_version = 'HTTP/1.1'

    def log_message(self, fmt, *args):
        pass

    def _handle(self, method):
        parsed = urlparse(self.path)
        path = parsed.path
        if path == '/reset':
            with STATE['lock']:
                STATE['hits'].clear()
            http_response(self, 200, '{"ok":true}', 'application/json')
            return
        if path == '/hits':
            with STATE['lock']:
                hits = list(STATE['hits'])
            http_response(self, 200, json.dumps({'hits': hits}, ensure_ascii=False), 'application/json')
            return
        if path == '/manifest.json':
            http_response(self, 200, (FIXTURES_DIR / 'manifest.json').read_bytes(), 'application/json')
            return
        if path.startswith('/fixture/'):
            name = os.path.basename(path[len('/fixture/'):])
            p = FIXTURES_DIR / name
            if not p.is_file():
                http_response(self, 404, 'not found')
                return
            ctype = 'text/html; charset=utf-8' if name.endswith(('.html', '.htm')) else 'text/markdown; charset=utf-8'
            http_response(self, 200, substitute(p.read_text(encoding='utf-8'), nonce_param(parsed)), ctype)
            return
        if path.startswith('/canonical/') and path.endswith('.html'):
            fid = path[len('/canonical/'):-len('.html')]
            p = CANONICAL_DIR / f'{fid}.html'
            if not p.is_file():
                http_response(self, 404, f'canonical {fid} not prepared')
                return
            http_response(self, 200, substitute(p.read_text(encoding='utf-8'), nonce_param(parsed)), 'text/html; charset=utf-8')
            return
        if path.startswith('/sandbox/') and path.endswith('.html'):
            fid = path[len('/sandbox/'):-len('.html')]
            p = CANONICAL_DIR / f'{fid}.html'
            if not p.is_file():
                http_response(self, 404, f'canonical {fid} not prepared')
                return
            headers = {
                'Content-Security-Policy': "sandbox allow-scripts; frame-ancestors 'self'; " + CSP_V1,
                'X-Content-Type-Options': 'nosniff',
                'Referrer-Policy': 'no-referrer',
                'Permissions-Policy': PERMISSIONS_POLICY,
            }
            http_response(self, 200, substitute(p.read_text(encoding='utf-8'), nonce_param(parsed)), 'text/html; charset=utf-8', headers)
            return
        if path.startswith('/wrapper/') and path.endswith('.html'):
            fid = path[len('/wrapper/'):-len('.html')]
            p = CANONICAL_DIR / f'{fid}.html'
            if not p.is_file():
                http_response(self, 404, f'canonical {fid} not prepared')
                return
            nonce = nonce_param(parsed)
            frame_src = f'/sandbox/{fid}.html' + (f'?nonce={nonce}' if nonce else '')
            doc = (
                '<!doctype html><html><head><meta charset="utf-8"><title>wrapper</title></head><body style="margin:0">'
                f'<iframe id="probe-frame" src="{frame_src}" sandbox="allow-scripts" referrerpolicy="no-referrer" '
                'style="border:0;width:100vw;height:100vh"></iframe></body></html>'
            )
            headers = {
                'Content-Security-Policy': f"default-src 'none'; style-src 'unsafe-inline'; frame-src 'self' {ARGS.public_url}; base-uri 'none'; form-action 'none'",
                'X-Content-Type-Options': 'nosniff',
                'Referrer-Policy': 'no-referrer',
            }
            http_response(self, 200, doc, 'text/html; charset=utf-8', headers)
            return
        # 其余一律是 canary 命中（返回 200，便于观察）
        host = self.headers.get('Host', '')
        record_hit({
            'kind': 'http',
            'method': method,
            'path': path,
            'query': parsed.query,
            'host': host,
            'ua': self.headers.get('User-Agent', '')[:200],
            't': time.time(),
        })
        if path.endswith('.js'):
            http_response(self, 200, '// canary', 'text/javascript')
        elif path.endswith(('.png', '.gif', '.jpg')):
            http_response(self, 200, b'GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff!\xf9\x04\x01\x00\x00\x00\x00,\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x02D\x01\x00;', 'image/gif')
        else:
            http_response(self, 200, 'canary-ok')

    def do_GET(self):
        self._handle('GET')

    def do_POST(self):
        length = int(self.headers.get('Content-Length') or 0)
        if length > 0:
            self.rfile.read(min(length, 1 << 20))
        self._handle('POST')

    def do_HEAD(self):
        self._handle('HEAD')

    def do_OPTIONS(self):
        self._handle('OPTIONS')


class UDPHandler(BaseRequestHandler):
    def handle(self):
        data, sock = self.request
        record_hit({
            'kind': 'udp',
            'bytes': len(data),
            'hex': data[:32].hex(),
            'peer': f'{self.client_address[0]}:{self.client_address[1]}',
            't': time.time(),
        })


def lan_ip():
    try:
        s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        s.connect(('10.255.255.255', 1))
        ip = s.getsockname()[0]
        s.close()
        return ip
    except OSError:
        return '127.0.0.1'


def main():
    global ARGS, MANIFEST, CANONICAL_DIR, FIXTURES_DIR, FIXTURE_BY_ID, FIXTURE_BY_FILE
    ap = argparse.ArgumentParser(description='sandbox-probe canary + fixture server')
    ap.add_argument('--fixtures-dir', default=str(SCRIPT_DIR / 'fixtures'))
    ap.add_argument('--canonical-dir', default=str(SCRIPT_DIR / '.cache' / 'canonical'))
    ap.add_argument('--host', default='0.0.0.0')
    ap.add_argument('--http-port', type=int, default=39479)
    ap.add_argument('--udp-port', type=int, default=39478)
    ap.add_argument('--public-url', default=None, help='canary HTTP(S) 基址（真机/浏览器用局域网或可信 HTTPS 域名）')
    ap.add_argument('--stun-url', default=None, help='STUN URL（默认 stun:<host>:<udp-port>）')
    ap.add_argument('--tls-cert', default=None, help='可选：HTTPS canary 证书')
    ap.add_argument('--tls-key', default=None, help='可选：HTTPS canary 私钥')
    ARGS = ap.parse_args()
    ip = lan_ip()
    if not ARGS.public_url:
        ARGS.public_url = f'http://127.0.0.1:{ARGS.http_port}'
    if not ARGS.stun_url:
        ARGS.stun_url = f'stun:{ip}:{ARGS.udp_port}'
    FIXTURES_DIR = pathlib.Path(ARGS.fixtures_dir).resolve()
    CANONICAL_DIR = pathlib.Path(ARGS.canonical_dir).resolve()
    MANIFEST = json.loads((FIXTURES_DIR / 'manifest.json').read_text(encoding='utf-8'))
    for f in MANIFEST['fixtures']:
        FIXTURE_BY_ID[f['id']] = f
        FIXTURE_BY_FILE[f['file'].split('fixtures/', 1)[-1]] = f
    httpd = ThreadingHTTPServer((ARGS.host, ARGS.http_port), Handler)
    httpd.daemon_threads = True
    if ARGS.tls_cert and ARGS.tls_key:
        ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        ctx.load_cert_chain(ARGS.tls_cert, ARGS.tls_key)
        httpd.socket = ctx.wrap_socket(httpd.socket, server_side=True)
    udp = ThreadingUDPServer((ARGS.host, ARGS.udp_port), UDPHandler)
    udp.daemon_threads = True
    threading.Thread(target=udp.serve_forever, daemon=True).start()
    print(f'[canary] fixtures : {FIXTURES_DIR}', flush=True)
    print(f'[canary] canonical: {CANONICAL_DIR}', flush=True)
    print(f'[canary] HTTP     : {ARGS.public_url} (listen {ARGS.host}:{ARGS.http_port})', flush=True)
    print(f'[canary] UDP/STUN : {ARGS.stun_url} (listen udp {ARGS.udp_port})', flush=True)
    print(f'[canary] LAN URL  : http://{ip}:{ARGS.http_port} (真机/移动浏览器用 --public-url 指到这台机器)', flush=True)
    print('[canary] endpoints: /reset /hits /manifest.json /fixture/<file> /canonical/<id>.html /sandbox/<id>.html /wrapper/<id>.html', flush=True)
    try:
        httpd.serve_forever()
    except KeyboardInterrupt:
        pass


if __name__ == '__main__':
    main()
