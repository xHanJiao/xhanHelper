#!/usr/bin/env python3
"""xhanHelper 的 target adapter：只放与 App 强相关的并行准备动作。

协调器只认 `uitest.job` / claims；bundle id、签名、数据根这些差异全部封在这里。
v1 只做「基准 app → slot 副本」：构建一次，`cp -Rc` 克隆，改 CFBundleIdentifier，重签。

    python3 -m uitest.targets.xhan_helper.adapter clone \
        --base <基准 app> --slug par-0 --dest <slot 目录>
"""

from __future__ import annotations

import argparse
import re
import shutil
import subprocess
import sys
import time
from pathlib import Path

from . import config

APP_NAME = "xhanHelper"
BUNDLE_PREFIX = "xhanx.cn.xHelperMac.dev."
SLUG_RE = re.compile(r"^[a-z0-9][a-z0-9-]{0,19}$")

# 不碰 App、只打后端的回归用例；协调器把它们放进 api worker，不占 App slot。
API_FILES = {"test_agent_journeys.py"}
# 需要「本次 pytest 收集到的全集」的清单用例；协调器开跑前已预检，分片时标记 skip。
META_NODEIDS = {
    "tests/xhan_helper/test_manifest.py::test_suite_inventory",
    "tests/xhan_helper/test_layout_manifest.py::test_layout_bug_samples",
}


def _run(cmd: list[str], timeout: float = 300) -> str:
    proc = subprocess.run(cmd, capture_output=True, text=True, timeout=timeout)
    if proc.returncode != 0:
        raise RuntimeError(
            f"{cmd[0]} 失败（rc={proc.returncode}）：{' '.join(cmd)}\n{proc.stderr[-800:]}"
        )
    return proc.stdout


def signing_identity() -> str:
    out = _run(["security", "find-identity", "-v", "-p", "codesigning"])
    for line in out.splitlines():
        if "Apple Development" in line and '"' in line:
            return line.split('"')[1]
    return "-"


def clone_app(base_app: Path, slug: str, dest_dir: Path) -> Path:
    """把基准 app 复制成一个独立 bundle id 的 slot app（APFS clone，几乎不占盘）。"""
    if not SLUG_RE.match(slug):
        raise ValueError(f"非法 slug：{slug}")
    base_app = base_app.resolve()
    if not (base_app / "Contents/MacOS" / APP_NAME).is_file():
        raise FileNotFoundError(f"基准 app 不可用：{base_app}")
    dest_dir = dest_dir.resolve()
    if dest_dir.exists():
        _run(["rm", "-rf", str(dest_dir)])
    dest_dir.mkdir(parents=True)
    dest = dest_dir / f"{APP_NAME}.app"

    try:
        _run(["cp", "-Rc", str(base_app), str(dest)])
    except RuntimeError as exc:
        # 非 APFS / 远端卷不支持 clonefile：退化成普通复制，慢但不改变语义。
        print(f"warning: clonefile 不可用，改用普通复制：{exc}", file=sys.stderr)
        _run(["cp", "-R", str(base_app), str(dest)])

    bundle_id = BUNDLE_PREFIX + slug
    _run([
        "plutil", "-replace", "CFBundleIdentifier",
        "-string", bundle_id, str(dest / "Contents/Info.plist"),
    ])

    entitlements = subprocess.run(
        ["codesign", "-d", "--entitlements", ":-", str(base_app)],
        capture_output=True, text=True,
    )
    ent_path = dest_dir / "entitlements.plist"
    identity = signing_identity()
    sign = ["codesign", "--force", "--sign", identity]
    # 基准 app 没有 entitlement 时 codesign 只输出一行 Executable=...，不能当真 plist。
    if entitlements.returncode == 0 and "<plist" in entitlements.stdout:
        ent_path.write_text(entitlements.stdout, encoding="utf-8")
        sign += ["--entitlements", str(ent_path)]
    _run([*sign, str(dest)])
    _run(["codesign", "--verify", "--strict", str(dest)])

    got = _run(["plutil", "-extract", "CFBundleIdentifier", "raw", str(dest / "Contents/Info.plist")]).strip()
    if got != bundle_id:
        raise RuntimeError(f"bundle id 改写失败：{got} != {bundle_id}")
    return dest


def pkill_cmd(pattern: str) -> list[str]:
    """pattern 可能以 `-` 开头（--test-instance …），必须用 `--` 标记选项结束。"""
    return ["pkill", "-f", "--", pattern]


def _best_effort_pkill(pattern: str) -> None:
    result = subprocess.run(pkill_cmd(pattern), capture_output=True, text=True)
    # 1 = 没有匹配，属于正常；其它返回码才说明 pkill 本身出了问题。
    if result.returncode not in (0, 1):
        print(f"warning: pkill 清理失败（rc={result.returncode}）：{result.stderr.strip()}", file=sys.stderr)


def slug_has_live_process(slug: str) -> bool:
    """还有该测试实例的主进程 / CEF helper 在跑？

    pgrep 异常按“仍存活”处理（fail-closed）：宁可少删一次，也不动运行中实例的克隆。
    """
    if not SLUG_RE.match(slug):
        raise ValueError(f"非法 slug：{slug}")
    for pattern in (f"--test-instance {slug}( |$)", f"{config.APP_NAME}-dev-{slug}/CEF"):
        result = subprocess.run(
            ["pgrep", "-f", "--", pattern], capture_output=True, text=True
        )
        if result.returncode == 0:
            return True
        if result.returncode != 1:
            print(
                f"warning: pgrep 查询失败（rc={result.returncode}），按实例仍存活处理："
                f"{result.stderr.strip()}",
                file=sys.stderr,
            )
            return True
    return False


def _wait_slug_gone(slug: str, timeout: float = 2.0) -> bool:
    """pkill 后等实例真正退出；返回是否已无活跃进程。"""
    deadline = time.monotonic() + timeout
    while slug_has_live_process(slug):
        if time.monotonic() >= deadline:
            return False
        time.sleep(0.1)
    return True


def iter_test_sign_clone_dirs() -> list[tuple[str, Path]]:
    """扫描 $TMPDIR/../X 下属于本工具测试实例前缀的 code_sign_clone 目录。"""
    base = config.sign_clone_base()
    if not base.is_dir():
        return []
    prefix = config.test_sign_clone_prefix()
    suffix = ".code_sign_clone"
    found: list[tuple[str, Path]] = []
    for path in sorted(base.iterdir()):
        if path.is_symlink() or not path.is_dir():
            continue
        name = path.name
        if not name.startswith(prefix) or not name.endswith(suffix):
            continue
        slug = name[len(prefix):-len(suffix)]
        if SLUG_RE.match(slug):
            found.append((slug, path))
    return found


def cleanup_slug(slug: str) -> None:
    """收尾一次测试实例：数据根 / 日志根 / CEF 启动克隆 / url_fetcher 临时目录。

    只认 uitest 生成的 slug。先收残留进程并等退出；实例仍活着时保留其克隆/临时目录，
    避免删除运行中进程的代码签名快照或正在使用的临时文件。
    """
    if not SLUG_RE.match(slug):
        raise ValueError(f"非法 slug：{slug}")
    # 协调器异常退出时 run_uitest 的 trap 可能没跑到：按 slug 收掉残留 App / CEF Helper。
    _best_effort_pkill(f"--test-instance {slug}( |$)")
    _best_effort_pkill(f"{config.APP_NAME}-dev-{slug}/CEF")
    gone = _wait_slug_gone(slug)
    paths = [config.data_root(slug), config.log_root(slug)]
    if gone:
        paths.append(config.sign_clone_root(slug))
        paths.extend(config.chromium_url_fetcher_roots(slug))
    else:
        print(
            f"warning: 测试实例 {slug} 仍在运行，保留 CEF 克隆/临时目录等待下次清理",
            file=sys.stderr,
        )
    for path in paths:
        try:
            if path.is_symlink():
                path.unlink(missing_ok=True)
            else:
                shutil.rmtree(path)
        except FileNotFoundError:
            continue
        except OSError as exc:
            print(f"warning: 清理 {path} 失败：{exc}", file=sys.stderr)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = parser.add_subparsers(dest="mode", required=True)
    p = sub.add_parser("clone")
    p.add_argument("--base", type=Path, required=True)
    p.add_argument("--slug", required=True)
    p.add_argument("--dest", type=Path, required=True)
    c = sub.add_parser("cleanup")
    c.add_argument("--slug", required=True)
    args = parser.parse_args()
    try:
        if args.mode == "cleanup":
            cleanup_slug(args.slug)
            return 0
        print(clone_app(args.base, args.slug, args.dest))
    except (OSError, RuntimeError, ValueError) as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
