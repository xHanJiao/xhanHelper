"""夜间门的选档：白天 `--fast` 绿了且源码没再改，晚上只补 `--deep`（侵入 + slow）。

标记由 coordinator 在每次 `--fast` 结束时写（成功/失败都写，供“fast 红则跳过”）。
这里只读标记 + 源码 mtime，不做任何测试调度：

- 没有标记 / 标记早于源码最后修改 → `regress`（完整回归）
- 标记 rc != 0 且源码未变 → `skip`（先修）
- 标记 rc == 0 且源码未变 → `deep`（侵入 + slow，fast 没覆盖的差集）
"""

from __future__ import annotations

import argparse
import json
import os
import sys
import time
from pathlib import Path

UITEST_DIR = Path(__file__).resolve().parents[1]
ROOT = UITEST_DIR.parents[3]
FAST_MARKER = ROOT / ".opencode/uitest/last-fast.json"
SOURCE_ROOTS = (ROOT / "client/xHelper", ROOT / "server", ROOT / "front-end")

# 生成物/依赖目录不参与“源码是否变了”的判断。
SKIP_DIRS = {
    ".build", ".cef", ".git", ".opencode", ".pytest_cache", ".swiftpm",
    "__pycache__", "bin", "build", "data", "DerivedData", "dist", "logs",
    "node_modules", "tmp", "xcuserdata",
}


def newest_source_mtime(roots=SOURCE_ROOTS, skip_dirs: set[str] = SKIP_DIRS) -> float:
    """返回源码树里最新的文件修改时间；没有可读文件返回 0。"""
    newest = 0.0
    for root in roots:
        root = Path(root)
        if not root.is_dir():
            continue
        for dirpath, dirnames, filenames in os.walk(root):
            dirnames[:] = [name for name in dirnames if name not in skip_dirs]
            for name in filenames:
                if name.endswith(".md"):
                    continue  # 文档改动不影响测试行为，别让 README/CASES 把 fast 标记判旧
                try:
                    mtime = (Path(dirpath) / name).stat().st_mtime
                except OSError:
                    continue
                if mtime > newest:
                    newest = mtime
    return newest


def decide(marker: dict | None, newest: float) -> tuple[str, str]:
    """纯函数：返回 (mode, reason)，mode 为 intrusive / regress / skip。"""
    if not marker:
        return "regress", "没有 --fast 记录"
    try:
        finished = float(marker.get("finished_at") or 0)
    except (TypeError, ValueError):
        return "regress", "fast 记录损坏"
    if finished < newest:
        return "regress", "--fast 之后源码有改动"
    if marker.get("rc") != 0:
        return "skip", "--fast 是红的，先修"
    return "deep", "--fast 在当前源码上全绿，补侵入 + slow"


def load_marker(path: Path = FAST_MARKER) -> dict | None:
    if not path.is_file():
        return None
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        print(f"warning: 读不了 fast 标记 {path}：{exc}", file=sys.stderr)
        return None
    return data if isinstance(data, dict) else None


def write_fast_marker(rc: int, run_dir: Path, report: Path, base_meta: dict,
                      path: Path = FAST_MARKER) -> None:
    """写 fast 结果；失败不拖垮门（只是夜间退化成完整回归）。"""
    payload = {
        "mode": "fast",
        "rc": rc,
        "finished_at": time.time(),
        "commit": base_meta.get("commit"),
        "run_dir": str(run_dir),
        "report": str(report),
    }
    try:
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(json.dumps(payload, ensure_ascii=False, indent=2) + "\n",
                        encoding="utf-8")
    except OSError as exc:
        print(f"warning: 写 fast 标记失败：{exc}", file=sys.stderr)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=("decide",))
    parser.add_argument("--marker", type=Path, default=FAST_MARKER)
    parser.add_argument("--json", action="store_true")
    args = parser.parse_args(argv)

    marker = load_marker(args.marker)
    newest = newest_source_mtime()
    mode, reason = decide(marker, newest)
    if args.json:
        print(json.dumps({"mode": mode, "reason": reason, "newest": newest},
                         ensure_ascii=False))
    else:
        print(mode)
        print(reason, file=sys.stderr)
    return 0


if __name__ == "__main__":
    sys.exit(main())
