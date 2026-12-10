"""失败现场落盘：截图 / AX 树 / bridge 状态 / 后端日志（best-effort）。

只在用例失败时由 `tests/conftest.py` 调用；不改变断言结果。只截测试实例自己的窗口，
不截全屏，也不碰用户正常的 dev/prod 实例。
"""

from __future__ import annotations

import argparse
import json
import os
import re
import subprocess
import sys
import time
from pathlib import Path

from .bridge_client import Bridge

LOG_TAIL = 200_000


def safe_name(name: str) -> str:
    """报告/目录共用：保证 JUnit 用例名和 artifacts 子目录能对上。"""
    return re.sub(r"[^A-Za-z0-9_.-]+", "_", name)[:120].strip("_") or "test"


def _run(cmd: list[str], timeout: float = 30):
    try:
        return subprocess.run(cmd, capture_output=True, text=True, timeout=timeout)
    except Exception:
        return None


def _save_json(path: Path, payload) -> None:
    path.write_text(json.dumps(payload, ensure_ascii=False, indent=2), encoding="utf-8")


def _instance(path: Path) -> dict:
    try:
        return json.loads(path.read_text())
    except Exception:
        return {}


def _agent_windows(pid: int, app: str) -> list[dict]:
    if not app:
        raise RuntimeError("实例清单没有 app 名，无法列窗口")
    proc = _run(["agent-desktop", "list-windows", "--app", app], timeout=20)
    if not proc or proc.returncode != 0:
        raise RuntimeError((proc.stderr if proc else "agent-desktop 不可用")[-400:])
    payload = json.loads(proc.stdout)
    if not payload.get("ok"):
        raise RuntimeError(str(payload.get("error")))
    data = payload.get("data") or []
    if isinstance(data, dict):
        data = data.get("windows") or []
    return [w for w in data if w.get("pid") == pid]


def _area(window: dict) -> float:
    bounds = window.get("bounds") or {}
    return float(bounds.get("width") or 0) * float(bounds.get("height") or 0)


def _screenshot(window_id, path: Path) -> bool:
    # 不能带 --app：同机跑着用户自己的同名 App 时会 AMBIGUOUS_TARGET；
    # window-id 本身已经唯一定位到测试实例。
    proc = _run(
        ["agent-desktop", "screenshot", "--window-id", str(window_id), str(path)],
        timeout=30,
    )
    if proc and proc.returncode == 0 and path.is_file() and path.stat().st_size > 0:
        return True
    # 老版本 / 面板窗口的兜底；仍然只截这个窗口。
    proc = _run(["screencapture", "-x", "-l", str(window_id), str(path)], timeout=30)
    return bool(proc and proc.returncode == 0 and path.is_file() and path.stat().st_size > 0)


def _snapshot(window_id, path: Path) -> bool:
    proc = _run(
        [
            "agent-desktop", "snapshot", "--window-id", str(window_id),
            "--compact", "--max-depth", "12",
        ],
        timeout=30,
    )
    if proc and proc.returncode == 0 and proc.stdout.strip():
        path.write_text(proc.stdout, encoding="utf-8")
        return True
    return False


def capture(slug: str, name: str, out_dir: str | Path, bridge=None, *,
            instance_file: str | Path, app: str = "") -> Path:
    """抓一份现场；任何单项失败只记进 summary，不向外抛。"""
    out = Path(out_dir) / "artifacts" / safe_name(name)
    out.mkdir(parents=True, exist_ok=True)
    captured: list[str] = []
    errors: list[str] = []

    instance = _instance(Path(instance_file))
    app = app or str(instance.get("app") or "")
    if instance:
        _save_json(out / "instance.json", instance)
        captured.append("instance.json")
    else:
        errors.append(f"缺实例清单：{instance_file}")
    pid = int(instance.get("pid") or 0)
    if not pid:
        errors.append("实例清单没有 pid：现场不完整（截图/AX/peekaboo 都不会有）")

    windows: list[dict] = []
    if pid:
        try:
            windows = [w for w in _agent_windows(pid, app) if _area(w) > 10_000]
            _save_json(out / "windows.json", windows)
            captured.append("windows.json")
        except Exception as exc:
            errors.append(f"list-windows：{exc}")
    windows.sort(key=_area, reverse=True)

    # 只取前两个大窗口（主窗口 + 可能的文件面板），别扫整机。
    for index, window in enumerate(windows[:2], start=1):
        wid = window.get("id")
        title = str(window.get("title") or "")
        if wid is None:
            continue
        shot = out / f"window-{index}.png"
        if _screenshot(wid, shot):
            captured.append(shot.name)
        else:
            errors.append(f"截图失败：window-{index}（title={title}）")
        tree = out / f"ax-{index}.json"
        if _snapshot(wid, tree):
            captured.append(tree.name)
        else:
            errors.append(f"AX 失败：window-{index}（title={title}）")

    # Peekaboo 的树作为兜底：agent-desktop 读不到的 popup/面板它偶尔能看到。
    if pid:
        proc = _run(
            ["peekaboo", "see", "--pid", str(pid), "--tree", "--no-screenshot", "--json"],
            timeout=20,
        )
        if proc and proc.returncode == 0 and proc.stdout.strip():
            (out / "ax-peekaboo.json").write_text(proc.stdout, encoding="utf-8")
            captured.append("ax-peekaboo.json")
        else:
            errors.append("peekaboo see 失败")

    # bridge 可能被 app-modal 阻塞：3s 超时，抓不到就写错误，不拖住 teardown。
    if bridge is None and instance.get("bridge_info"):
        try:
            bridge = Bridge.from_info_file(instance["bridge_info"])
        except Exception as exc:
            errors.append(f"bridge 不可用：{exc}")
    if bridge is not None:
        try:
            _save_json(out / "bridge-state.json", bridge.state(timeout=3))
            captured.append("bridge-state.json")
        except Exception as exc:
            errors.append(f"bridge state：{exc}")
            (out / "bridge-error.txt").write_text(f"{exc}\n", encoding="utf-8")
        try:
            _save_json(out / "bridge-logs.json", bridge.logs(limit=200, timeout=3))
            captured.append("bridge-logs.json")
        except Exception as exc:
            errors.append(f"bridge logs：{exc}")

    # 只读测试实例自己的日志；用户 dev/prod 的数据根不碰。
    backend_log = instance.get("backend_log")
    log_path = Path(str(backend_log)).expanduser() if backend_log else None
    if log_path and log_path.is_file():
        try:
            (out / "backend.log").write_bytes(log_path.read_bytes()[-LOG_TAIL:])
            captured.append("backend.log")
        except Exception as exc:
            errors.append(f"backend.log：{exc}")
    elif os.environ.get("XHAN_UITEST_REMOTE_SERVER") == "1":
        captured.append("backend.log（远程模式：测试实例没有自己的后端，见 dev-server.log）")
    else:
        errors.append(f"缺后端日志：{log_path or '实例清单没有 backend_log'}")

    # 后端日志（自起或 make dev）：远程模式的现场主要靠它；找不到不致命。
    server = os.environ.get("XHAN_UITEST_DEV_SERVER", "")
    if server:
        try:
            # 自起后端由 runner 显式给日志路径；复用外部服务器时同样走这个变量。
            explicit = os.environ.get("XHAN_UITEST_DEV_LOG", "")
            if explicit and Path(explicit).is_file():
                (out / "dev-server.log").write_bytes(Path(explicit).read_bytes()[-LOG_TAIL:])
                captured.append(f"dev-server.log（{explicit}）")
            else:
                errors.append(f"找不到 dev 服务器日志：{server}")
        except Exception as exc:
            errors.append(f"dev 服务器日志：{exc}")

    auth_file = Path(os.environ.get("XHAN_UITEST_AUTH_FILE", ""))
    if auth_file.is_file():
        try:
            (out / "dev-user.txt").write_text(
                f"username: {json.loads(auth_file.read_text()).get('username', '')}\n",
                encoding="utf-8",
            )
            captured.append("dev-user.txt")
        except Exception as exc:
            errors.append(f"dev-user：{exc}")

    summary = [
        f"test: {name}",
        f"slug: {slug}",
        f"time: {time.strftime('%Y-%m-%d %H:%M:%S')}",
        f"app: {app}",
        f"pid: {pid or '?'}",
        "",
        "captured:",
        *[f"  - {item}" for item in captured],
        "",
        "errors:",
        *[f"  - {item}" for item in errors],
        "",
    ]
    (out / "summary.txt").write_text("\n".join(summary), encoding="utf-8")
    return out


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--slug", default="uitest-probe")
    parser.add_argument("--instance", required=True)
    parser.add_argument("--app", default="")
    parser.add_argument("--out", required=True)
    parser.add_argument("--name", required=True)
    args = parser.parse_args()
    try:
        path = capture(
            args.slug, args.name, args.out,
            instance_file=args.instance, app=args.app,
        )
    except Exception as exc:
        print(f"error: 失败现场落盘失败：{exc}", file=sys.stderr)
        return 1
    print(path)
    return 0


if __name__ == "__main__":
    sys.exit(main())
