"""列出本机所有 xhanHelper 进程的归属：prod / dev / uitest:<slug> / 归属不明。

同机常驻 prod、偶尔有 dev，测试实例与它们同名，人和 agent 都可能认错（design.md §12）。
本命令只读：不启动、不杀进程、不改偏好。

    python3 client/xHelper/scripts/uitest/targets/xhan_helper/doctor.py
    python3 client/xHelper/scripts/uitest/targets/xhan_helper/doctor.py --json
    python3 client/xHelper/scripts/uitest/targets/xhan_helper/doctor.py --check   # 有问题 exit 1
"""

from __future__ import annotations

import argparse
import json
import os
import plistlib
import re
import subprocess
import sys
from dataclasses import asdict, dataclass
from pathlib import Path

try:
    from .override_state import is_managed, managed_slug
except ImportError:  # 直接 `python3 doctor.py` 时
    from override_state import is_managed, managed_slug

APP_BUNDLE = "xhanx.cn.xHelperMac"
DEV_BUNDLE = APP_BUNDLE + ".dev"
APP_NAME = "xhanHelper"
DATA_DIR = Path.home() / "Library/Application Support"
PROC_RE = re.compile(r"^(?P<pid>\d+)\s+(?P<app>.+?\.app)/Contents/MacOS/xhanHelper(?P<args>(?:\s.*)?)$")


@dataclass
class Entry:
    pid: int
    app: str
    bundle_id: str
    role: str
    slug: str
    data_root: str
    bridge_port: int | None
    frontmost: bool
    args_slug: str
    problem: str


def parse_processes(ps_text: str) -> list[dict]:
    """从 `ps -axo pid=,command=` 里挑出主 App 进程（CEF Helper 不算）。"""
    found: list[dict] = []
    for line in ps_text.splitlines():
        match = PROC_RE.match(line.strip())
        if not match:
            continue
        app = match.group("app")
        # Helper 的路径是 .../xhanHelper Helper.app/...；它的可执行名不是 xhanHelper。
        if app.endswith("/xhanHelper Helper.app"):
            continue
        found.append({
            "pid": int(match.group("pid")),
            "app": app,
            "args": (match.group("args") or "").strip(),
        })
    return found


def classify_bundle(bundle_id: str) -> tuple[str, str]:
    """bundle id → (role, slug)；role 是 prod / dev / uitest / other。"""
    if bundle_id == APP_BUNDLE:
        return "prod", ""
    if bundle_id == DEV_BUNDLE:
        return "dev", ""
    if bundle_id.startswith(DEV_BUNDLE + "."):
        return "uitest", bundle_id[len(DEV_BUNDLE) + 1:]
    return "other", ""


def arg_slug(args: str) -> str:
    match = re.search(r"--test-instance(?:=|\s+)([a-z0-9-]+)", args)
    return match.group(1) if match else ""


def data_root(role: str, slug: str) -> str:
    if role == "prod":
        return str(DATA_DIR / APP_NAME)
    if role == "dev":
        return str(DATA_DIR / f"{APP_NAME}-dev")
    if role == "uitest":
        return str(DATA_DIR / f"{APP_NAME}-dev-{slug}")
    return ""


def read_bundle_id(app: str) -> str:
    plist = Path(app) / "Contents/Info.plist"
    try:
        with plist.open("rb") as fh:
            return str(plistlib.load(fh).get("CFBundleIdentifier") or "")
    except (OSError, plistlib.InvalidFileException):
        return ""


def bridge_port(root: str, pid: int) -> int | None:
    if not root:
        return None
    info = Path(root) / "test-bridge.json"
    try:
        payload = json.loads(info.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError):
        return None
    if int(payload.get("pid") or 0) != pid:
        return None
    port = payload.get("port")
    return int(port) if isinstance(port, int) else None


def front_bundle() -> str:
    try:
        out = subprocess.run(
            ["lsappinfo", "info", "-only", "bundleID", subprocess.run(
                ["lsappinfo", "front"], capture_output=True, text=True, timeout=5
            ).stdout.strip()],
            capture_output=True, text=True, timeout=5,
        ).stdout
    except (OSError, subprocess.SubprocessError):
        return ""
    match = re.search(r'bundleID="([^"]+)"', out)
    return match.group(1) if match else ""


def entry_problem(role: str, slug: str, args_slug_value: str) -> str:
    if role == "uitest":
        if not args_slug_value:
            return "测试实例缺 --test-instance（脚本清理不到它）"
        if args_slug_value != slug:
            return f"--test-instance={args_slug_value} 与 bundle 后缀 {slug} 不一致"
    elif args_slug_value:
        return f"非测试 bundle id 却带 --test-instance={args_slug_value}"
    return ""


def review(entries: list[Entry], override_text: str | None, live_slugs: set[str],
           instance_files: list[dict]) -> list[str]:
    problems: list[str] = []
    seen: dict[str, int] = {}
    for entry in entries:
        if entry.problem:
            problems.append(f"pid {entry.pid}：{entry.problem}")
        if entry.bundle_id:
            seen[entry.bundle_id] = seen.get(entry.bundle_id, 0) + 1
    for bundle, count in seen.items():
        if count > 1:
            problems.append(f"{bundle} 有 {count} 个实例在跑（双开）")

    if override_text and is_managed(override_text):
        slug = managed_slug(override_text)
        if slug and slug not in live_slugs:
            problems.append(
                f"Local.override.xcconfig 残留测试实例 slug={slug}（没有该实例在跑）："
                "用户自己的 Debug 构建会带测试 bundle id"
            )

    # 历史实例清单不是问题（每次运行都会换 pid）；只核对「清单与该 pid 实际身份不符」，
    # 以及 override 残留 slug 对应的那份清单。
    for meta in instance_files:
        pid = int(meta.get("pid") or 0)
        slug = str(meta.get("slug") or "")
        alive = next((entry for entry in entries if entry.pid == pid), None)
        if alive is not None and alive.slug != slug:
            problems.append(f"实例清单 {slug}.json 的 pid {pid} 实际是 {alive.role}:{alive.slug}")
    return problems


def collect(root: Path) -> tuple[list[Entry], list[str]]:
    ps = subprocess.run(["ps", "-axo", "pid=,command="], capture_output=True, text=True, timeout=10)
    front = front_bundle()
    entries: list[Entry] = []
    for item in parse_processes(ps.stdout):
        bundle = read_bundle_id(item["app"])
        role, slug = classify_bundle(bundle)
        if role == "other":
            continue
        args_slug_value = arg_slug(item["args"])
        root_dir = data_root(role, slug)
        entries.append(Entry(
            pid=item["pid"],
            app=item["app"],
            bundle_id=bundle,
            role=role,
            slug=slug,
            data_root=root_dir,
            bridge_port=bridge_port(root_dir, item["pid"]),
            frontmost=bundle == front,
            args_slug=args_slug_value,
            problem=entry_problem(role, slug, args_slug_value),
        ))
    entries.sort(key=lambda entry: (entry.role != "uitest", entry.pid))

    override = root / "client/xHelper/Local.override.xcconfig"
    override_text = override.read_text(encoding="utf-8") if override.is_file() else None
    live = {entry.slug for entry in entries if entry.role == "uitest"}
    instances: list[dict] = []
    for path in sorted((root / ".opencode/uitest/instances").glob("*.json")):
        try:
            instances.append(json.loads(path.read_text(encoding="utf-8")))
        except (OSError, json.JSONDecodeError) as exc:
            print(f"warning: 读实例清单失败（{path}）：{exc}", file=sys.stderr)
    return entries, review(entries, override_text, live, instances)


def print_table(entries: list[Entry]) -> None:
    if not entries:
        print("没有找到运行中的 xhanHelper 主进程。")
        return
    headers = ["", "PID", "归属", "bundle id", "数据根", "桥端口", "App"]
    rows = [[
        "*" if entry.frontmost else "",
        str(entry.pid),
        f"{entry.role}:{entry.slug}" if entry.slug else entry.role,
        entry.bundle_id,
        entry.data_root,
        str(entry.bridge_port) if entry.bridge_port else "-",
        entry.app,
    ] for entry in entries]
    widths = [max(len(str(row[i])) for row in [headers, *rows]) for i in range(len(headers))]
    for row in [headers, *rows]:
        print("  ".join(str(cell).ljust(widths[i]) for i, cell in enumerate(row)).rstrip())


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--json", action="store_true", help="输出 JSON（给 agent 读）")
    parser.add_argument("--check", action="store_true", help="有问题时 exit 1")
    args = parser.parse_args(argv)

    root = Path(__file__).resolve().parents[6]
    entries, problems = collect(root)
    if args.json:
        print(json.dumps(
            {"entries": [asdict(entry) for entry in entries], "problems": problems},
            ensure_ascii=False, indent=2,
        ))
    else:
        print_table(entries)
        if problems:
            print("\n问题：", file=sys.stderr)
            for problem in problems:
                print(f"  - {problem}", file=sys.stderr)
    if args.check and problems:
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
