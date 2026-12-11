#!/usr/bin/env python3
"""用例清单预检：suite.json 对账 + 布局样例对账。

为什么单独一层：门启动到 UI 要 7–15 分钟，清单漂移应在 1 秒内失败。
pytest 用例与 `run_uitest.sh --build-only` 共用这里的实现，规则只写一份。

    python3 -m uitest.drivers.inventory check --regress
    python3 -m uitest.drivers.inventory update          # 确认变更后更新 suite.json
"""

from __future__ import annotations

import argparse
import json
import subprocess
import sys
from pathlib import Path

UITEST_DIR = Path(__file__).resolve().parents[1]
DEFAULT_TESTS = UITEST_DIR / "tests/xhan_helper"
DEFAULT_BASELINE = UITEST_DIR / "targets/xhan_helper/baseline/suite.json"
DEFAULT_REGISTRY = UITEST_DIR / "targets/xhan_helper/baseline/layout-bugs.json"
DEFAULT_REPO = UITEST_DIR.parents[3]
DIFF_LINES = 40


def collected_nodeids(stdout: str) -> list[str]:
    """从 `pytest --collect-only -q` 输出里取 nodeid，保留收集顺序。"""
    out: list[str] = []
    for raw in stdout.splitlines():
        line = raw.strip()
        if line.startswith("tests/xhan_helper/") and "::" in line:
            out.append(line)
    return out


def collect(tests_dir: Path = DEFAULT_TESTS, markexpr: str | None = None) -> list[str]:
    """跑一次 collect-only；不执行用例、不启动 App。"""
    cmd = [sys.executable, "-m", "pytest", str(tests_dir), "--collect-only", "-q", "-p", "no:cacheprovider"]
    if markexpr:
        cmd += ["-m", markexpr]
    proc = subprocess.run(cmd, cwd=UITEST_DIR, capture_output=True, text=True)
    if proc.returncode != 0:
        detail = (proc.stderr or proc.stdout).strip().splitlines()
        raise SystemExit("清单预检失败：pytest 收集失败\n" + "\n".join(detail[-15:]))
    return collected_nodeids(proc.stdout)


def diff(got: list[str], expected: list[str]) -> tuple[list[str], list[str]]:
    got_set, expected_set = set(got), set(expected)
    return sorted(expected_set - got_set), sorted(got_set - expected_set)


def diff_report(missing: list[str], extra: list[str], limit: int = DIFF_LINES) -> str:
    lines: list[str] = []
    shown = 0
    for label, items, sign in (("少了", missing, "-"), ("多了", extra, "+")):
        if not items:
            continue
        take = min(len(items), max(0, limit - shown))
        lines.append(f"{label} {len(items)} 条：")
        lines += [f"  {sign} {nodeid}" for nodeid in items[:take]]
        if take < len(items):
            lines.append(f"  …还有 {len(items) - take} 条")
        shown += take
    total = len(missing) + len(extra)
    if shown < total:
        lines.append(f"（共 {total} 处差异，只显示前 {shown} 条）")
    return "\n".join(lines) or "（无差异）"


def suite_problems(got: list[str], expected: list[str]) -> str | None:
    missing, extra = diff(got, expected)
    if not missing and not extra:
        return None
    return (
        "用例清单变了：\n"
        + diff_report(missing, extra)
        + "\n确认是预期变更后更新 targets/xhan_helper/baseline/suite.json"
        "（python3 -m uitest.drivers.inventory update）"
    )


def _nodeid_matches(sample: str, nodeids: set[str]) -> bool:
    return sample in nodeids or any(node.startswith(sample + "[") for node in nodeids)


def layout_problems(repo: Path, nodeids: list[str], registry_path: Path = DEFAULT_REGISTRY) -> str | None:
    """布局 bug 样例清单：automated 样例必须被收集，标记文档必须登记。"""
    registry = json.loads(registry_path.read_text(encoding="utf-8"))
    tag = "<!-- layout -->"
    errors: list[str] = []
    tagged: set[str] = set()
    nodeid_set = set(nodeids)

    for doc in (repo / "docs/bugs").rglob("*.md"):
        try:
            if tag in doc.read_text(encoding="utf-8"):
                tagged.add(str(doc.relative_to(repo)))
        except OSError as exc:
            errors.append(f"读不了文档 {doc}：{exc}")

    for doc, entry in sorted(registry.items()):
        doc_path = repo / doc
        status = entry.get("status", "")
        sample = entry.get("sample", "")
        note = entry.get("note", "")
        if not doc_path.is_file():
            errors.append(f"{doc}：文档不存在")
            continue
        if not status:
            errors.append(f"{doc}：缺 status")
            continue
        if status == "automated":
            if not sample:
                errors.append(f"{doc}：automated 缺 sample")
            elif not _nodeid_matches(sample, nodeid_set):
                errors.append(f"{doc}：样例没被收集：{sample}")
        elif status == "script":
            if not sample:
                errors.append(f"{doc}：script 缺 sample")
            elif not (repo / sample).is_file():
                errors.append(f"{doc}：脚本不存在：{sample}")
        elif not note:
            errors.append(f"{doc}：{status} 必须写 note（为什么不用自动化 / 归哪条 track）")
        if doc in tagged and "回归样例" not in doc_path.read_text(encoding="utf-8"):
            errors.append(f"{doc}：打了 layout 标记但没写「回归样例：」行")

    for doc in sorted(tagged - set(registry)):
        errors.append(f"{doc}：打了 layout 标记但没进 targets/xhan_helper/baseline/layout-bugs.json")

    if not errors:
        return None
    return "布局 bug 样例清单有问题：\n" + "\n".join(f"- {e}" for e in errors[:DIFF_LINES])


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = parser.add_subparsers(dest="mode", required=True)
    for name in ("check", "update"):
        p = sub.add_parser(name)
        p.add_argument("--tests", type=Path, default=DEFAULT_TESTS)
        p.add_argument("--baseline", type=Path, default=DEFAULT_BASELINE)
        p.add_argument("--repo", type=Path, default=DEFAULT_REPO)
        p.add_argument("--registry", type=Path, default=DEFAULT_REGISTRY)
        p.add_argument("--regress", action="store_true", help="同时检查布局样例清单")
    args = parser.parse_args()

    if args.mode == "update":
        got = collect(args.tests)
        args.baseline.write_text(json.dumps(got, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
        print(f"已写入 {args.baseline}（{len(got)} 条）")
        return 0

    got = collect(args.tests)
    problem = suite_problems(got, json.loads(args.baseline.read_text(encoding="utf-8")))
    if not problem and args.regress:
        problem = layout_problems(args.repo, got, args.registry)
    if problem:
        print(f"error: {problem}", file=sys.stderr)
        return 1
    print(f"清单预检通过（{len(got)} 条）")
    return 0


if __name__ == "__main__":
    sys.exit(main())
