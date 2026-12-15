"""dev 服务器测试账号：预检 / 注册独立测试用户 / 注入测试实例 UserDefaults。

远程测试模式（`run_uitest.sh --ship|--dev-server`）用：测试实例连 dev 服务器
（`--ship` 从当前 worktree 自起；也可显式复用），每次运行注册独立的
`uitest-<slug>-<时间戳>` 用户，token 只写进测试实例自己的 bundle id 域，
不碰本机正常 dev/prod App 的登录态。

退出码：0 成功；3 dev 服务器不可用（不是测试失败，是「未验」）。
"""

from __future__ import annotations

import argparse
import json
import os
import re
import secrets
import socket
import subprocess
import sys
import time
import urllib.error
import urllib.request
import uuid
from urllib.parse import urlparse

DEFAULT_SERVER = os.environ.get("XHAN_UITEST_DEV_SERVER", "http://localhost:8080")
PASSWORD_PREFIX = "uitest-pass-"


class DevServerDown(RuntimeError):
    """连不上 dev 服务器：调用方可重试（wait_ready）或按「UI 未验」退出 3。"""
# 测试实例与 DeviceManager 的键；`xhan_server_url` 是 LocalPaths.scoped 的 dev 后缀。
AUTH_KEYS = (
    "xhan_user_token",
    "xhan_user_id",
    "xhan_username",
    "xhan_device_id",
    "xhan_known_usernames",
    "xhan_default_conversation_id",
    "xhan_server_url_dev",
)


def bundle_id(slug: str) -> str:
    return f"xhanx.cn.xHelperMac.dev.{slug}"


def _request(method: str, url: str, body: dict | None = None, timeout: float = 20):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(url, data=data, method=method)
    if data is not None:
        req.add_header("Content-Type", "application/json")
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            return resp.status, json.loads(resp.read().decode() or "{}")
    except urllib.error.HTTPError as exc:
        raw = exc.read().decode(errors="replace")
        try:
            return exc.code, json.loads(raw or "{}")
        except json.JSONDecodeError:
            return exc.code, {"raw": raw}
    except (urllib.error.URLError, TimeoutError, OSError) as exc:
        raise DevServerDown(f"dev 服务器不可用（{url}）：{exc}") from exc


def health(server: str) -> str:
    """返回 /api/health 的 status；连不上抛 DevServerDown，非 200 当作未 ready。"""
    status, payload = _request("GET", f"{server}/api/health")
    if status != 200:
        return f"http-{status}"
    return str((payload.get("data") or payload).get("status") or "ready")


def wait_ready(server: str, timeout: float = 60) -> str:
    """等 dev 服务器 ready：刚 `make dev`（go run 编译中）也给它最多 timeout 秒。"""
    deadline = time.time() + timeout
    last = "unreachable"
    while time.time() < deadline:
        try:
            last = health(server)
        except DevServerDown as exc:
            last = str(exc)
        if last == "ready":
            return last
        time.sleep(1)
    print(f"error: dev 服务器 {timeout:.0f}s 内未 ready（最后状态 {last}）", file=sys.stderr)
    raise SystemExit(3)


def _defaults(*args: str) -> None:
    proc = subprocess.run(["defaults", *args], capture_output=True, text=True)
    if proc.returncode != 0:
        raise SystemExit(f"error: defaults {' '.join(args)} 失败：{proc.stderr.strip()}")


def inject(slug: str, server: str, auth: dict) -> None:
    domain = bundle_id(slug)
    pairs = {
        "xhan_user_token": auth["token"],
        "xhan_user_id": auth["user_id"],
        "xhan_username": auth["username"],
        "xhan_device_id": auth["device_id"],
        "xhan_server_url_dev": server.rstrip("/"),
    }
    for key, value in pairs.items():
        _defaults("write", domain, key, value)
    # 测试实例域是一次性的：known_usernames 直接覆盖，不合并（别把测试用户混进正常账号列表）。
    _defaults("write", domain, "xhan_known_usernames", "-array", auth["username"])
    # 新用户没有默认会话：清掉上一轮残留，免得启动时去加载别人的会话。
    subprocess.run(
        ["defaults", "delete", domain, "xhan_default_conversation_id"],
        capture_output=True, text=True,
    )


def clear(slug: str) -> None:
    domain = bundle_id(slug)
    for key in AUTH_KEYS:
        subprocess.run(["defaults", "delete", domain, key], capture_output=True, text=True)


def register(server: str, slug: str) -> dict:
    stamp = time.strftime("%Y%m%d%H%M%S")
    device_id = str(uuid.uuid4())
    last_error = ""
    for attempt in range(3):
        base = f"uitest-{slug}-{stamp}"
        username = base if attempt == 0 else f"{base}-{attempt}"
        password = PASSWORD_PREFIX + secrets.token_urlsafe(12)
        status, payload = _request(
            "POST",
            f"{server}/api/auth/register",
            {"username": username, "password": password, "device_id": device_id},
        )
        if status == 200:
            data = payload.get("data") or {}
            if not data.get("token") or not data.get("user_id"):
                raise SystemExit(f"error: 注册响应缺 token/user_id：{payload}")
            print(f"==> 测试用户：{username}", file=sys.stderr)
            return {
                "username": username,
                "token": data["token"],
                "user_id": data["user_id"],
                "device_id": device_id,
                "server": server.rstrip("/"),
                "created_at": time.strftime("%Y-%m-%dT%H:%M:%S%z"),
            }
        last_error = f"{status} {payload.get('error') or payload.get('msg') or payload}"
        print(f"warning: 注册 {username} 失败（{last_error}），重试", file=sys.stderr)
        time.sleep(1)
    raise SystemExit(f"error: 注册测试用户失败：{last_error}")


def write_auth_file(path: str, auth: dict) -> None:
    target = os.path.abspath(path)
    os.makedirs(os.path.dirname(target), exist_ok=True)
    with open(target, "w", encoding="utf-8") as fh:
        json.dump(auth, fh, ensure_ascii=False, indent=2)
    os.chmod(target, 0o600)


def listener_cwd(server: str) -> str | None:
    """返回本机端口监听进程的 cwd；远程地址/找不到返回 None。"""
    parsed = urlparse(server)
    host = parsed.hostname or "localhost"
    port = parsed.port or (443 if parsed.scheme == "https" else 80)
    if host not in ("localhost", "127.0.0.1", "::1"):
        return None
    try:
        proc = subprocess.run(
            ["lsof", "-nP", f"-iTCP:{port}", "-sTCP:LISTEN", "-t"],
            capture_output=True, text=True, timeout=10,
        )
        pids = [p for p in proc.stdout.split() if p.isdigit()]
    except Exception:
        return None
    for pid in pids:
        try:
            cwd_run = subprocess.run(
                ["lsof", "-a", "-p", pid, "-d", "cwd", "-Fn"],
                capture_output=True, text=True, timeout=10,
            )
        except Exception:
            continue
        cwd = next(
            (line[1:] for line in cwd_run.stdout.splitlines() if line.startswith("n")),
            "",
        )
        if cwd:
            return cwd
    return None


def server_log(server: str) -> str | None:
    """best-effort 找服务器日志：监听进程的 cwd + logs/dev-*.log。

    返回日志路径（供 artifacts 复制），找不到返回 None。
    """
    cwd = listener_cwd(server)
    if not cwd:
        return None
    log_dir = os.path.join(cwd, "logs")
    if not os.path.isdir(log_dir):
        return None
    logs = [
        os.path.join(log_dir, name)
        for name in os.listdir(log_dir)
        if re.fullmatch(r"dev-\d{4}-\d{2}-\d{2}\.log", name)
    ]
    return max(logs, key=os.path.getmtime) if logs else None


def env_file(root: str) -> tuple[str, bool] | None:
    """找启动后端用的 .env：当前 worktree 优先，否则只读借用主 worktree 的。

    返回 (路径, 是否借用)；都没有返回 None。不复制、不新建文件。
    """
    local = os.path.join(root, "server", ".env")
    if os.path.isfile(local):
        return local, False
    try:
        proc = subprocess.run(
            ["git", "-C", root, "worktree", "list", "--porcelain"],
            capture_output=True, text=True, timeout=10,
        )
    except Exception:
        return None
    if proc.returncode != 0:
        return None
    main = next(
        (line[len("worktree "):] for line in proc.stdout.splitlines() if line.startswith("worktree ")),
        "",
    )
    borrowed = os.path.join(main, "server", ".env")
    if main and os.path.isfile(borrowed):
        return borrowed, True
    return None


def _port_in_use(port: int) -> bool:
    """任意地址族上有监听就算占用：IPv4 bind 探测抓不到只监听 :: 的进程（实测）。"""
    try:
        proc = subprocess.run(
            ["lsof", "-nP", f"-iTCP:{port}", "-sTCP:LISTEN", "-t"],
            capture_output=True, text=True, timeout=10,
        )
        if proc.stdout.strip():
            return True
        if proc.returncode not in (0, 1):
            print(f"warning: lsof 探测端口 {port} 失败（rc={proc.returncode}），退回 bind 探测",
                  file=sys.stderr)
    except Exception as exc:
        print(f"warning: lsof 探测端口 {port} 失败（{exc}），退回 bind 探测", file=sys.stderr)
    try:
        with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as sock:
            sock.bind(("127.0.0.1", port))
        return False
    except OSError:
        return True


def free_port(start: int = 8080, count: int = 10) -> int:
    """优先 start..start+count（coordinator 给每个 job 分不重叠的段），全占再让内核分配。

    内核分配的端口仍避开测试实例的 backend/CDP 槽位（见 TestInstance.swift）。
    """
    for port in range(start, start + count):
        if not _port_in_use(port):
            return port
    reserved = ((18924, 18973), (19024, 19073))
    while True:
        with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as sock:
            sock.bind(("127.0.0.1", 0))
            port = int(sock.getsockname()[1])
        if not any(lo <= port <= hi for lo, hi in reserved):
            return port


def main() -> int:
    parser = argparse.ArgumentParser()
    sub = parser.add_subparsers(dest="command", required=True)

    p_health = sub.add_parser("preflight")
    p_health.add_argument("--server", default=DEFAULT_SERVER)

    p_prepare = sub.add_parser("prepare")
    p_prepare.add_argument("--slug", required=True)
    p_prepare.add_argument("--server", default=DEFAULT_SERVER)
    p_prepare.add_argument("--app-server", help="App 实际连接的地址（默认=--server，regress 走故障代理）")
    p_prepare.add_argument("--out", help="auth.json 路径（0600）")

    p_clear = sub.add_parser("clear")
    p_clear.add_argument("--slug", required=True)

    p_log = sub.add_parser("server-log")
    p_log.add_argument("--server", default=DEFAULT_SERVER)

    p_cwd = sub.add_parser("server-cwd")
    p_cwd.add_argument("--server", default=DEFAULT_SERVER)

    p_env = sub.add_parser("env-file")
    p_env.add_argument("--root", required=True)

    p_free = sub.add_parser("free-port")
    p_free.add_argument("--start", type=int, default=8080)
    p_free.add_argument("--count", type=int, default=10)

    args = parser.parse_args()

    if args.command == "preflight":
        wait_ready(args.server)
        print(args.server)
        return 0
    if args.command == "prepare":
        try:
            wait_ready(args.server)
            auth = register(args.server, args.slug)
        except DevServerDown as exc:
            print(f"error: {exc}", file=sys.stderr)
            return 3
        inject(args.slug, args.app_server or args.server, auth)
        if args.out:
            write_auth_file(args.out, auth)
        print(auth["username"])
        return 0
    if args.command == "clear":
        clear(args.slug)
        return 0
    if args.command == "server-log":
        path = server_log(args.server)
        if path:
            print(path)
            return 0
        return 1
    if args.command == "server-cwd":
        cwd = listener_cwd(args.server)
        if cwd:
            print(cwd)
            return 0
        return 1
    if args.command == "env-file":
        found = env_file(args.root)
        if not found:
            return 1
        path, borrowed = found
        print(f"{path}\t{1 if borrowed else 0}")
        return 0
    if args.command == "free-port":
        print(free_port(args.start, args.count))
        return 0
    return 2


if __name__ == "__main__":
    sys.exit(main())
