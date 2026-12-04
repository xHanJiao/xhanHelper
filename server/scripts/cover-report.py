#!/usr/bin/env python3
"""覆盖率闸门：读 go cover profile，排除 internal/eval，卡 COVER_MIN。

用法：
    python3 scripts/cover-report.py data/coverage.out --min 57
    python3 scripts/cover-report.py --selftest
"""

import argparse
import os
import sys
import tempfile
from collections import defaultdict

# 离线检索评测工具，久未使用，拍定不计入产品覆盖率。实现仍参与 build/vet。
EXCLUDE = ("internal/eval/",)
SCOPE = "/internal/"


def load(profile_path):
    """返回 ({pkg: [stmts, covered]}, [stmts, covered])，只统计 internal/ 且排除 eval。"""
    pkgs = defaultdict(lambda: [0, 0])
    total = [0, 0]
    with open(profile_path, encoding="utf-8") as f:
        for line in f:
            line = line.strip()
            if not line or line.startswith("mode:"):
                continue
            loc, num, cnt = line.rsplit(" ", 2)
            path = loc.split(":", 1)[0]
            if SCOPE not in path or any(x in path for x in EXCLUDE):
                continue
            pkg = path.rsplit("/", 1)[0]
            stmts = int(num)
            pkgs[pkg][0] += stmts
            total[0] += stmts
            if int(cnt) > 0:
                pkgs[pkg][1] += stmts
                total[1] += stmts
    return pkgs, total


def report(pkgs, total, minimum, top=8):
    if total[0] == 0:
        print("错误：profile 里没有 internal/ 语句", file=sys.stderr)
        return 1
    pct = 100.0 * total[1] / total[0]
    print(f"覆盖率（不含 internal/eval）：{pct:.2f}%  ({total[1]}/{total[0]})")
    print("未覆盖最多的包：")
    rows = sorted(pkgs.items(), key=lambda kv: -(kv[1][0] - kv[1][1]))
    for pkg, (stmts, covered) in rows[:top]:
        if stmts == covered:
            continue
        name = pkg.split("xhan-helper/", 1)[-1]
        print(f"  {name:<34}{100.0 * covered / stmts:>6.1f}%  "
              f"未覆盖 {stmts - covered}/{stmts}")
    if pct < minimum:
        print(f"❌ 覆盖率 {pct:.2f}% 低于阈值 {minimum:.2f}%", file=sys.stderr)
        return 1
    print(f"✅ 覆盖率 {pct:.2f}% ≥ 阈值 {minimum:.2f}%")
    return 0


def selftest():
    profile = """mode: set
xhan-helper/internal/service/a.go:1.1,2.1 3 1
xhan-helper/internal/service/a.go:3.1,4.1 2 0
xhan-helper/internal/eval/repo.go:1.1,2.1 10 0
xhan-helper/cmd/tool/main.go:1.1,2.1 5 0
"""
    fd, path = tempfile.mkstemp(suffix=".out")
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as f:
            f.write(profile)
        pkgs, total = load(path)
        assert len(pkgs) == 1, pkgs
        assert total == [5, 3], total
        assert report(pkgs, total, 60.0) == 0
        assert report(pkgs, total, 61.0) == 1
    finally:
        os.unlink(path)
    print("selftest ok")
    return 0


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("profile", nargs="?", default="data/coverage.out")
    parser.add_argument("--min", type=float, default=0.0)
    parser.add_argument("--selftest", action="store_true")
    args = parser.parse_args()
    if args.selftest:
        return selftest()
    pkgs, total = load(args.profile)
    return report(pkgs, total, args.min)


if __name__ == "__main__":
    sys.exit(main())
