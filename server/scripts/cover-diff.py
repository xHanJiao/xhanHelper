#!/usr/bin/env python3
"""改动块覆盖率：go coverprofile 与 git diff -U0 <base> 的新增/改动行相交统计。

用法（server/ 下）：
    TZ=UTC go test ./... -count=1 -coverprofile=data/coverage.out
    python3 scripts/cover-diff.py data/coverage.out [base=main] [--scope internal/]

口径：cover block 的行区间与改动文件中新增/修改行区间有交集即计入该 block 的语句数；
count > 0 视为已覆盖；输出语句加权百分比与未覆盖改动块示例。
"""

import argparse
import re
import subprocess
import sys
from collections import defaultdict

MODULE = "xhan-helper/"
SERVER_PREFIX = "server/"
HUNK_RE = re.compile(r"^@@ -\d+(?:,\d+)? \+(\d+)(?:,(\d+))? @@")


def git_changed_lines(base, scope):
    """返回 {repo_path: set(changed_line)}（仅限 *.go 且在 scope 内）。"""
    cmd = ["git", "diff", "-U0", base, "--", "*.go"]
    out = subprocess.run(cmd, cwd="..", capture_output=True, text=True, check=False)
    if out.returncode != 0:
        raise SystemExit(f"git diff 失败：{out.stderr.strip()}")
    changed = defaultdict(set)
    cur = None
    for line in out.stdout.splitlines():
        if line.startswith("+++ b/"):
            cur = line[len("+++ b/"):]
            if scope and scope not in cur:
                cur = None
            continue
        if cur is None or not line.startswith("@@"):
            continue
        m = HUNK_RE.match(line)
        if not m:
            continue
        start = int(m.group(1))
        count = int(m.group(2)) if m.group(2) is not None else 1
        if count <= 0:
            continue
        changed[cur].update(range(start, start + count))
    return changed


def profile_repo_path(profile_path):
    p = profile_path.split(":", 1)[0]
    if p.startswith(MODULE):
        return SERVER_PREFIX + p[len(MODULE):]
    return p


def load_blocks(profile_path, changed):
    covered = 0
    total = 0
    missed = []
    with open(profile_path, encoding="utf-8") as f:
        for line in f:
            line = line.strip()
            if not line or line.startswith("mode:"):
                continue
            loc, num, cnt = line.rsplit(" ", 2)
            file_part, range_part = loc.rsplit(":", 1)
            repo_path = profile_repo_path(file_part)
            lines = changed.get(repo_path)
            if not lines:
                continue
            start_s, end_s = range_part.split(",")
            start_line = int(start_s.split(".")[0])
            end_line = int(end_s.split(".")[0])
            if not any(ln in lines for ln in range(start_line, end_line + 1)):
                continue
            stmts = int(num)
            hit = int(cnt) > 0
            total += stmts
            if hit:
                covered += stmts
            else:
                missed.append((repo_path, start_line, end_line, stmts))
    return covered, total, missed


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("profile", nargs="?", default="data/coverage.out")
    parser.add_argument("base", nargs="?", default="main")
    parser.add_argument("--scope", default="internal/")
    args = parser.parse_args()
    changed = git_changed_lines(args.base, args.scope)
    if not changed:
        print(f"没有改动文件（base={args.base} scope={args.scope}）")
        return 1
    covered, total, missed = load_blocks(args.profile, changed)
    if total == 0:
        print("改动文件与 coverprofile 无相交 block（检查 base/路径）")
        return 1
    pct = 100.0 * covered / total
    print(f"改动块覆盖率：{pct:.2f}%  ({covered}/{total} 语句)")
    if missed:
        print("未覆盖改动块：")
        for repo_path, a, b, stmts in sorted(missed, key=lambda x: -x[3])[:20]:
            print(f"  {repo_path}:{a}-{b}  ({stmts} stmts)")
    return 0 if pct >= 90.0 else 1


if __name__ == "__main__":
    sys.exit(main())
