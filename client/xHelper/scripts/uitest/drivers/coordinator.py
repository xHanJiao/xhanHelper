#!/usr/bin/env python3
"""一次性并行门：构建一次 → 克隆 slot → 按资源类发作业包 → 汇总报告。

    python3 -m uitest.drivers.coordinator            # 安全档（2 个 App slot）
    python3 -m uitest.drivers.coordinator --fast     # 日常快档（非侵入、非大数据）
    python3 -m uitest.drivers.coordinator --ship     # 验收门（safe 并行 + exclusive drain）
    python3 -m uitest.drivers.coordinator --intrusive # 只跑侵入档
    python3 -m uitest.drivers.coordinator --deep      # 夜间补差集：侵入 + slow
    python3 -m uitest.drivers.coordinator --regress  # 完整回归（再加 API worker）

不是 daemon：收一次请求、跑完、退出。跨进程只靠文件 + flock。
"""

from __future__ import annotations

import argparse
import hashlib
import importlib
import json
import math
import os
import plistlib
import shutil
import signal
import subprocess
import sys
import time
import xml.etree.ElementTree as ET
import xml.parsers.expat
from dataclasses import dataclass, field, replace
from pathlib import Path

from . import inventory, locks, nightly, settings as settings_mod
from .catalog import problems as catalog_problems
from .report import parse_junit

UITEST_DIR = Path(__file__).resolve().parents[1]
ROOT = UITEST_DIR.parents[3]
RUN_UITEST = UITEST_DIR / "run_uitest.sh"
TESTS_DIR = UITEST_DIR / "tests/xhan_helper"
OUT_ROOT = ROOT / ".opencode/html/uitest-p0b"
MODES = ("safe", "fast", "ship", "intrusive", "deep", "regress")
DEFAULT_JOB_TIMEOUT = 1800.0  # 单个作业的硬上限；超时杀进程组，门按红算。


def apply_test_timeout(env: dict, mode_name: str) -> None:
    """按档位给 XHAN_UITEST_TEST_TIMEOUT 默认值；显式环境变量优先。"""
    env.setdefault(
        "XHAN_UITEST_TEST_TIMEOUT",
        "300" if mode_name in ("regress", "deep", "targeted", "ship", "intrusive")
        else "180",
    )


def _target_config():
    return importlib.import_module("uitest.targets.xhan_helper.config")


def _target_workspace():
    return importlib.import_module(str(_target_config().WORKSPACE_MODULE))


@dataclass(frozen=True)
class Job:
    id: str
    kind: str          # ui | api
    slug: str
    nodeids: tuple[str, ...]
    out: Path
    regress: bool = False
    exclusive: bool = False
    port_start: int = 0


@dataclass
class JobResult:
    job: Job
    rc: int
    seconds: float
    cases: list[dict] = field(default_factory=list)
    log: Path | None = None
    retried: int = 0
    retry_log: Path | None = None
    timed_out: bool = False

    @property
    def failed(self) -> int:
        return sum(1 for case in self.cases if case["status"] == "failed")

    @property
    def flaky(self) -> int:
        """首跑失败、重跑通过：仍按失败算（门保持红）。"""
        return sum(1 for case in self.cases if case.get("flaky"))


# ---------- 纯逻辑（单测直接打这些） ----------


def base_slug_for(root: Path) -> str:
    """并行门的基准 app 用稳定 slug（按 worktree 区分）。

    基准 app 只被构建、从不启动；slug 进了 bundle id，每次换新 slug 都会让
    xcodebuild 重写 Info.plist 并重签整个 app。固定下来后，同一份代码的第二次
    构建是真正的 no-op。slot 仍是每次运行独立 slug，隔离不受影响。
    """
    digest = hashlib.sha256(str(root).encode()).hexdigest()[:8]
    return f"uitest-base-{digest}"


def split_by_file(nodeids: list[str], slots: int,
                  weights: dict[str, float] | None = None) -> list[list[str]]:
    """按文件整组切 shard：保住模块内顺序，再按历史耗时（无历史时按条数）配平。

    不把同一文件的用例拆到两个 slot：test_browser_bridge 这类 01→12 的用例
    依赖模块内顺序与共享夹具，拆开会让顺序变成命令行顺序。
    """
    if slots < 1:
        raise ValueError("slots 必须 >= 1")
    order = {nodeid: index for index, nodeid in enumerate(nodeids)}
    groups: dict[str, list[str]] = {}
    for nodeid in nodeids:
        groups.setdefault(nodeid.split("::", 1)[0], []).append(nodeid)
    known = sorted(weight for weight in (weights or {}).values() if weight > 0)
    fallback = known[len(known) // 2] if known else 1.0

    def group_weight(nodes: list[str]) -> float:
        if not weights:
            return float(len(nodes))
        total = 0.0
        for nodeid in nodes:
            total += weights.get(nodeid, fallback)
        return total or 1.0

    loads = [0.0] * slots
    shards: list[list[str]] = [[] for _ in range(slots)]
    for nodes in sorted(groups.values(), key=group_weight, reverse=True):
        target = min(range(slots), key=lambda index: loads[index])
        shards[target].extend(nodes)
        loads[target] += group_weight(nodes)
    return [sorted(shard, key=order.get) for shard in shards if shard]


def load_weights(out_root: Path) -> dict[str, float]:
    """从最近一份 ≥50 条的 pytest.xml 取每条用例历史耗时；没有就返回空（按条数配平）。"""
    files = sorted(out_root.glob("*/pytest.xml"), key=lambda path: path.stat().st_mtime, reverse=True)
    for path in files[:20]:
        cases = parse_junit(path)
        if len(cases) >= 50:
            return {case_nodeid(case): case["time"] for case in cases if case["time"] > 0}
    return {}


def make_plan(mode: str, safe: list[str], intrusive: list[str], regress_ui: list[str],
              api: list[str], meta: list[str], slots: int, all_nodeids: list[str],
              weights: dict[str, float] | None = None,
              slow: list[str] | None = None, *,
              no_app_all: list[str] = (),
              no_app_safe: list[str] = ()) -> dict:
    """按档位把用例分成作业包；覆盖不全直接报错，不跑到一半才发现漏测。"""
    if mode not in MODES:
        raise ValueError(f"未知档位：{mode}")
    slow = list(slow or [])
    no_app_all = list(no_app_all)
    no_app_safe = list(no_app_safe)
    if mode == "intrusive":
        plan = {"app_shards": [], "exclusive": list(intrusive), "api": [], "meta": []}
        expected = set(intrusive)
    elif mode == "deep":
        # 夜间补差集：fast 不跑的侵入 + slow，一次独占跑完；两条都标了要去重。
        exclusive = list(dict.fromkeys(list(intrusive) + slow))
        plan = {"app_shards": [], "exclusive": exclusive, "api": [], "meta": []}
        expected = set(intrusive) | set(slow)
    else:
        if mode == "fast":
            slow_set = set(slow)
            safe = [nodeid for nodeid in safe if nodeid not in slow_set]
            regress_ui = [nodeid for nodeid in regress_ui if nodeid not in slow_set]
            api = [nodeid for nodeid in api if nodeid not in slow_set]
            meta = [nodeid for nodeid in meta if nodeid not in slow_set]
            no_app_all = [nodeid for nodeid in no_app_all if nodeid not in slow_set]
            no_app_safe = [nodeid for nodeid in no_app_safe if nodeid not in slow_set]
        app = list(safe) + (list(regress_ui) if mode in ("regress", "fast") else [])
        if mode in ("regress", "fast"):
            api_plan = list(api) + no_app_all
        elif mode in ("safe", "ship"):
            api_plan = no_app_safe
        else:
            api_plan = []
        plan = {
            "app_shards": split_by_file(app, slots, weights),
            "exclusive": list(intrusive) if mode in ("ship", "regress") else [],
            "api": api_plan,
            "meta": list(meta) if mode in ("regress", "fast") else [],
        }
        if mode == "fast":
            # fast 覆盖所有非侵入、非慢用例；slow 与 intrusive 留给夜间/完整回归。
            expected = (
                set(safe) | set(regress_ui) | set(api) | set(meta) | set(no_app_all)
            )
        elif mode == "regress":
            expected = (
                set(safe) | set(intrusive) | set(regress_ui) | set(api)
                | set(meta) | set(no_app_all)
            )
        elif mode == "ship":
            expected = set(safe) | set(intrusive) | set(no_app_safe)
        else:
            expected = set(safe) | set(no_app_safe)
    got = set(plan["exclusive"]) | set(plan["api"]) | set(plan["meta"])
    for shard in plan["app_shards"]:
        got |= set(shard)
    if got != expected:
        missing = sorted(expected - got)
        extra = sorted(got - expected)
        raise ValueError(
            "作业包没有覆盖全集："
            f"缺 {inventory.diff_report(missing, [])}；多 {inventory.diff_report([], extra)}"
        )
    if mode == "fast":
        all_fast = set(all_nodeids) - set(intrusive) - set(slow)
        if expected != all_fast:
            missing = sorted(all_fast - got)
            extra = sorted(got - all_fast)
            raise ValueError(
                "作业包没有覆盖全集："
                f"缺 {inventory.diff_report(missing, [])}；多 {inventory.diff_report([], extra)}"
            )
    if mode == "regress" and expected != set(all_nodeids):
        raise ValueError("regress 作业包与 pytest 全量收集不一致，检查 marks / API_FILES")
    return plan


def make_target_plan(nodeids: list[str], *, api_files: set[str],
                     meta_ids: set[str], no_app_ids: set[str] = frozenset()) -> dict:
    """子集门：选中的用例只排一个 UI shard（或 API/meta worker），不做全档覆盖断言。"""
    ui: list[str] = []
    api: list[str] = []
    meta: list[str] = []
    for nodeid in nodeids:
        if nodeid in meta_ids:
            meta.append(nodeid)
        elif Path(nodeid.split("::", 1)[0]).name in api_files:
            api.append(nodeid)
        elif nodeid in no_app_ids:
            api.append(nodeid)
        else:
            ui.append(nodeid)
    return {
        "app_shards": [ui] if ui else [],
        "exclusive": [],
        "api": api,
        "meta": meta,
    }


def write_json_atomic(path: Path, payload: dict) -> None:
    """原子写小 JSON（daemon 会读 slugs.json / plan.json；不能读到半截文件）。"""
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp = path.with_name(path.name + f".tmp.{os.getpid()}")
    tmp.write_text(json.dumps(payload, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    os.replace(tmp, path)


def queue_job_id(env: dict | None = None) -> str:
    return str((os.environ if env is None else env).get("XHAN_UITEST_QUEUE_JOB") or "")


def should_acquire_gate(env: dict | None = None) -> bool:
    """队列子进程（daemon 持有 gate）：不再抢 gate 锁。"""
    return not queue_job_id(env)


def install_sigterm_handler() -> None:
    """daemon cancel/timeout 发 SIGTERM：SystemExit 让现有 finally 清理跑完。"""
    signal.signal(signal.SIGTERM, lambda *_: sys.exit(143))


def write_run_manifests(run_dir: Path, base_slug: str, all_jobs: list, plan: dict,
                        *, mode_name: str, slots: int, all_nodeids: list[str],
                        selection: dict | None = None) -> None:
    """提前写 <run_dir>/slugs.json 与 plan.json（daemon 清理/指标读）。"""
    write_json_atomic(run_dir / "slugs.json", {
        "base": [base_slug],
        "slots": [job.slug for job in all_jobs],
    })
    payload = {
        "mode": mode_name,
        "slots": slots,
        "safe_shards": len(plan["app_shards"]),
        "safe_cases": sum(len(shard) for shard in plan["app_shards"]),
        "exclusive_cases": len(plan["exclusive"]),
        "api_cases": len(plan["api"]),
        "meta_cases": len(plan["meta"]),
        "nodeids": len(all_nodeids),
    }
    if selection is not None:
        payload["select"] = selection
    write_json_atomic(run_dir / "plan.json", payload)


def case_nodeid(case: dict) -> str:
    # shortcut: 当前套件全是模块级函数；出现 class-based 测试时，classname 里的类名
    # 需要按文件系统拆分后再还原 nodeid（重跑选择会受影响）。
    return case["classname"].replace(".", "/") + ".py::" + case["name"]


def failed_nodeids(result: JobResult) -> list[str]:
    """可重跑的失败项：timeout 不重跑，否则只会把同一段超时再等一遍。"""
    return [
        case_nodeid(case)
        for case in result.cases
        if case["status"] == "failed" and not case.get("timeout")
    ]


def merge_retry(first: list[dict], retry: list[dict]) -> list[dict]:
    """保留第一次失败作为主结果；重跑只作附注，不把失败洗成通过。

    首跑失败 + 重跑通过 → 仍保留 failed，标 flaky=True（按失败算，门保持红）。
    首跑失败 + 重跑仍失败 → 保留首跑失败，附重跑失败详情。
    首跑通过 → 不用重跑结果覆盖。
    """
    retried = {(case["classname"], case["name"]): case for case in retry}
    merged = []
    for case in first:
        retry_case = retried.get((case["classname"], case["name"]))
        if case["status"] != "failed" or retry_case is None:
            merged.append(case)
            continue
        annotated = dict(case)
        annotated["retry_status"] = retry_case["status"]
        annotated["retry_detail"] = retry_case.get("detail", "")
        annotated["retry_time"] = retry_case.get("time", 0.0)
        annotated["flaky"] = retry_case["status"] == "passed"
        merged.append(annotated)
    return merged


def write_junit(cases: list[dict], path: Path) -> None:
    failures = sum(1 for case in cases if case["status"] == "failed")
    skipped = sum(1 for case in cases if case["status"] == "skipped")
    flaky = sum(1 for case in cases if case.get("flaky"))
    suite = ET.Element(
        "testsuite", name="pytest (parallel)", tests=str(len(cases)),
        failures=str(failures), errors="0", skipped=str(skipped), flaky=str(flaky),
        time=f"{sum(case['time'] for case in cases):.3f}",
    )
    for case in cases:
        attrs = {
            "classname": case["classname"],
            "name": case["name"],
            "time": f"{case['time']:.3f}",
        }
        if case.get("flaky"):
            attrs["flaky"] = "1"
        if case.get("retry_status"):
            attrs["retry_status"] = case["retry_status"]
        node = ET.SubElement(suite, "testcase", **attrs)
        if case["status"] == "failed":
            failure = ET.SubElement(node, "failure", message=case["detail"].split("\n", 1)[0][:200])
            failure.text = case["detail"]
            if case.get("retry_status"):
                retry = {
                    "status": case["retry_status"],
                    "time": case.get("retry_time", 0.0),
                    "detail": case.get("retry_detail", ""),
                }
                ET.SubElement(node, "system-out").text = json.dumps(retry, ensure_ascii=False)
        elif case["status"] == "skipped":
            ET.SubElement(node, "skipped", message=case["detail"])
    root = ET.Element("testsuites", name="pytest tests")
    root.append(suite)
    ET.indent(root, space="  ")
    path.write_text(ET.tostring(root, encoding="unicode"), encoding="utf-8")


def _print_phase_marker(message: str) -> None:
    """阶段标记（daemon 实时读 job 日志判定构建/测试期）：非 TTY 块缓冲，必须 flush。"""
    print(message, flush=True)


def _retry_note(result: JobResult) -> str:
    """门/日志里的重跑附注：flaky 明确写“算失败”，不能看起来像修好了。"""
    if result.timed_out:
        return "（作业超时，已终止进程组）"
    if not result.retried:
        return ""
    if result.flaky:
        return f"（重跑 {result.retried} 条，flaky {result.flaky} 条算失败）"
    return f"（重跑 {result.retried} 条，仍失败）"


def job_command(job: Job, app: Path | None) -> list[str]:
    cmd = [str(RUN_UITEST)]
    if job.regress:
        cmd.append("--regress")
    cmd += ["--dev-server", "--own-server", "--skip-gate", "--out", str(job.out), job.slug]
    if job.port_start:
        cmd += ["--port-start", str(job.port_start)]
    if job.kind == "ui":
        if app is None:
            raise ValueError(f"UI 作业缺 app：{job.id}")
        cmd += ["--app", str(app)]
    else:
        # API worker 只验工具接线/落库，不走真实模型；真实供应商契约由 --real-llm smoke 守。
        cmd += ["--no-app", "--fake-llm"]
    cmd += ["--", *job.nodeids]
    return cmd


# ---------- 运行 ----------


def _env(job: Job, base: dict | None = None) -> dict:
    """作业环境：在协调器已有环境上补分片标记（不能整个替换，会丢 gate 锁/PYTHONPATH）。

    worker 的 TMPDIR 指向分支工作区 tmp（跑前/跑后清空）；系统临时根放进
    XHAN_UITEST_SYSTEM_TMPDIR，供 CEF 克隆/残留清理定位真实 X 目录。
    """
    env = dict(os.environ if base is None else base)
    env["XHAN_UITEST_GATE_LOCKED"] = "1"
    env["PYTHONPATH"] = str(UITEST_DIR.parent) + (
        ":" + env["PYTHONPATH"] if env.get("PYTHONPATH") else ""
    )
    if job.regress:
        env["XHAN_UITEST_SHARDED"] = "1"
    try:
        tmp_dir = _target_workspace().tmp_dir(ROOT)
    except Exception as exc:  # noqa: BLE001 - 目标 workspace 配置缺失时退回系统 TMPDIR
        print(f"warning: 读取分支临时目录失败，沿用系统 TMPDIR：{exc}", file=sys.stderr)
    else:
        if tmp_dir.is_dir():
            host_tmp = env.get("TMPDIR")
            if not host_tmp or host_tmp.rstrip("/") == "/tmp":
                try:
                    host_tmp = str(_target_config().system_temp_dir())
                except Exception as exc:  # noqa: BLE001 - 解析失败时保留原样并告警
                    print(f"warning: 解析系统临时根失败：{exc}", file=sys.stderr)
                    host_tmp = host_tmp or ""
            if host_tmp:
                env.setdefault("XHAN_UITEST_SYSTEM_TMPDIR", host_tmp)
            env["TMPDIR"] = str(tmp_dir)
    return env


def _read_gates(path: Path) -> list[dict]:
    if not path.is_file():
        return []
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        print(f"warning: 读不了 {path}：{exc}", file=sys.stderr)
        return []
    return data if isinstance(data, list) else []


def _relative(path: Path, root: Path) -> str:
    try:
        return str(path.relative_to(root))
    except ValueError:
        return str(path)


def run_job(job: Job, app: Path | None, env: dict,
            timeout: float = DEFAULT_JOB_TIMEOUT) -> JobResult:
    job.out.mkdir(parents=True, exist_ok=True)
    env = _env(job, env)
    log = job.out / "pytest.log"
    start = time.time()
    with log.open("w", encoding="utf-8") as fh:
        proc = subprocess.Popen(job_command(job, app), cwd=UITEST_DIR, env=env,
                                stdout=fh, stderr=subprocess.STDOUT,
                                start_new_session=True)
        timed_out = _wait_proc(proc, timeout)
    seconds = time.time() - start
    if timed_out:
        print(f"warning: [{job.id}] 作业超时（{timeout:.0f}s），已终止进程组", file=sys.stderr)
        _cleanup_after_timeout(job.slug)
    junit = job.out / "pytest.xml"
    cases = parse_junit(junit)
    return JobResult(job=job, rc=1 if timed_out else proc.returncode, seconds=seconds,
                     cases=cases, log=log, timed_out=timed_out)


def cef_ok(out: Path) -> bool:
    """worker 自己的 CEF 结果：最后一行含 `PASS cef_check` 才算过。

    UI worker 失败时 cef_check.cjs 只写 `FAIL: <message>`（不含 cef_check），
    缺文件/空文件也按红算，重跑不能把 CEF 失败洗绿。
    """
    path = out / "cef.log"
    if not path.is_file():
        return False
    lines = [line for line in path.read_text(encoding="utf-8").splitlines() if line.strip()]
    return bool(lines) and "PASS cef_check" in lines[-1]


def run_with_retry(job: Job, app: Path | None, retry_failed: int, env: dict,
                   job_timeout: float = DEFAULT_JOB_TIMEOUT) -> JobResult:
    result = run_job(job, app, env, timeout=job_timeout)
    if result.timed_out:
        return result
    failed = failed_nodeids(result)
    if retry_failed < 1 or result.rc == 0 or not failed:
        return result
    print(f"==> [{job.id}] {len(failed)} 条失败，重跑一次")
    # 旧实例可能还在退出（同 bundle id / 数据根 / 端口），重跑会连不上桥直接 setup 失败。
    # 先按 slug 收掉残留 App/CEF 和数据根，再给 OS 一点时间释放端口。
    target = importlib.import_module("uitest.targets.xhan_helper.adapter")
    try:
        target.cleanup_slug(job.slug)
    except (OSError, ValueError) as exc:
        print(f"warning: 重跑前清理 {job.slug} 失败：{exc}", file=sys.stderr)
    time.sleep(1.0)
    retry_job = replace(job, id=f"{job.id}-retry", nodeids=tuple(failed), out=job.out / "retry")
    retry = run_job(retry_job, app, env, timeout=job_timeout)
    result.cases = merge_retry(result.cases, retry.cases)
    result.retried = len(failed)
    result.retry_log = retry.log
    if result.flaky:
        print(f"==> [{job.id}] 重跑通过 {result.flaky} 条；按 flaky 算失败（门保持红）")
    else:
        print(f"==> [{job.id}] 重跑后仍有失败")
    return result


def _wait_any(running: list[tuple], job_timeout: float | None = None) -> tuple:
    """等任一作业结束；返回 (index, 5 元组, 是否超时)。"""
    while True:
        now = time.time()
        for index, item in enumerate(running):
            if item[1].poll() is not None:
                return index, item, False
            if job_timeout and now - item[2] >= job_timeout:
                return index, item, True
        time.sleep(0.5)


def _spawn(job: Job, app: Path | None, env: dict) -> tuple:
    job.out.mkdir(parents=True, exist_ok=True)
    log = job.out / "pytest.log"
    fh = log.open("w", encoding="utf-8")
    proc = subprocess.Popen(job_command(job, app), cwd=UITEST_DIR, env=_env(job, env),
                            stdout=fh, stderr=subprocess.STDOUT,
                            start_new_session=True)
    return job, proc, time.time(), log, fh


def overall_rc(rcs: list[int]) -> int:
    """门级退出码：任一无失败用例的 rc=1（CEF/报告失败）也是红；环境失败归 3。"""
    if any(rc == 1 for rc in rcs):
        return 1
    if any(rc not in (0, 1) for rc in rcs):
        return 3
    return 0


def _cleanup_after_timeout(slug: str) -> None:
    """超时后收掉残留 App / 数据根；失败只警告，不掩盖超时本身。"""
    target = importlib.import_module("uitest.targets.xhan_helper.adapter")
    try:
        target.cleanup_slug(slug)
    except (OSError, ValueError) as exc:
        print(f"warning: 超时后清理 {slug} 失败：{exc}", file=sys.stderr)


def _kill_group(proc: subprocess.Popen) -> None:
    """SIGTERM → 5s → 对仍存活的进程组 SIGKILL；worker 是 start_new_session 起的。

    不能只看直接子进程：bash 收到 SIGTERM 会退出，但 pytest / 后端 / CEF 可能还活着；
    按进程组探活再补刀。
    """
    pgid = proc.pid
    try:
        os.killpg(pgid, signal.SIGTERM)
    except ProcessLookupError:
        pass
    try:
        proc.wait(timeout=5)
    except subprocess.TimeoutExpired:
        pass
    try:
        os.killpg(pgid, 0)
    except ProcessLookupError:
        return
    try:
        os.killpg(pgid, signal.SIGKILL)
    except ProcessLookupError:
        return
    proc.wait()


def _wait_proc(proc: subprocess.Popen, timeout: float | None) -> bool:
    """等进程结束；超过 timeout 就终止进程组。返回是否超时。"""
    try:
        proc.wait(timeout=timeout)
        return False
    except subprocess.TimeoutExpired:
        if proc.poll() is not None:  # 刚好在超时边界自己退出
            return False
        _kill_group(proc)
        return True


def _stop(item: tuple) -> None:
    job, proc, start, log, fh = item
    if proc.poll() is None:
        _kill_group(proc)
    fh.close()


def run_pool(jobs: list[Job], apps: dict[str, Path], slots: int, retry_failed: int,
             env: dict, job_timeout: float = DEFAULT_JOB_TIMEOUT) -> list[JobResult]:
    pending = list(jobs)
    running: list[tuple] = []
    results: list[JobResult] = []
    try:
        while pending or running:
            while pending and len(running) < slots:
                job = pending.pop(0)
                _print_phase_marker(f"==> [{job.id}] 开跑（{len(job.nodeids)} 条，slug={job.slug}）")
                running.append(_spawn(job, apps.get(job.id), env))
            if not running:
                break
            index, (job, proc, start, log, fh), timed_out = _wait_any(running, job_timeout)
            if timed_out and proc.poll() is not None:  # 刚好在 deadline 自己退出
                timed_out = False
            if timed_out:
                print(f"warning: [{job.id}] 作业超时（{job_timeout:.0f}s），终止进程组", file=sys.stderr)
                _stop((job, proc, start, log, fh))
            else:
                fh.close()
            seconds = time.time() - start
            cases = parse_junit(job.out / "pytest.xml")
            result = JobResult(job=job, rc=1 if timed_out else proc.returncode,
                               seconds=seconds, cases=cases, log=log, timed_out=timed_out)
            running.pop(index)
            if timed_out:
                _cleanup_after_timeout(job.slug)
            failed = failed_nodeids(result)
            if not timed_out and retry_failed >= 1 and result.rc != 0 and failed:
                print(f"==> [{job.id}] {len(failed)} 条失败，重跑一次")
                retry_job = replace(job, id=f"{job.id}-retry", nodeids=tuple(failed),
                                    out=job.out / "retry")
                retry = run_job(retry_job, apps.get(job.id), env, timeout=job_timeout)
                result.cases = merge_retry(result.cases, retry.cases)
                result.retried = len(failed)
                result.retry_log = retry.log
                if result.flaky:
                    print(f"==> [{job.id}] 重跑通过 {result.flaky} 条；按 flaky 算失败（门保持红）")
                else:
                    print(f"==> [{job.id}] 重跑后仍有失败")
            print(f"==> [{job.id}] {'✓' if result.rc == 0 else '✕'} {seconds:.0f}s")
            results.append(result)
    finally:
        for item in running:
            _stop(item)
    return results


def collect_all() -> list[str]:
    return inventory.collect(TESTS_DIR)


def collect_classes(mode: str) -> tuple[
    list[str], list[str], list[str], list[str], list[str], list[str], list[str]
]:
    if mode in ("intrusive", "deep"):
        return [], inventory.collect(TESTS_DIR, "intrusive"), [], [], [], [], []
    safe_expr = "not regress and not intrusive and not no_app"
    if mode == "fast":
        safe_expr += " and not slow"
    safe = inventory.collect(TESTS_DIR, safe_expr)
    if mode in ("regress", "fast"):
        intrusive = inventory.collect(TESTS_DIR, "intrusive")
    else:
        intrusive = inventory.collect(TESTS_DIR, "intrusive and not regress")
    expr = "regress and not intrusive"
    if mode == "fast":
        expr += " and not slow"
    regress_plain = inventory.collect(TESTS_DIR, expr)
    target = importlib.import_module("uitest.targets.xhan_helper.adapter")
    api_files = set(target.API_FILES)
    meta_ids = set(target.META_NODEIDS)
    api_set = {
        nodeid for nodeid in regress_plain
        if Path(nodeid.split("::")[0]).name in api_files
    }
    api = [nodeid for nodeid in regress_plain if nodeid in api_set]
    meta = [nodeid for nodeid in regress_plain if nodeid in meta_ids]
    no_app_all = [
        nodeid for nodeid in inventory.collect(TESTS_DIR, "no_app")
        if nodeid not in meta_ids and nodeid not in api_set
    ]
    no_app_safe = [
        nodeid for nodeid in inventory.collect(TESTS_DIR, "no_app and not regress")
        if nodeid not in meta_ids and nodeid not in api_set
    ]
    no_app_set = set(no_app_all)
    regress_ui = [
        nodeid for nodeid in regress_plain
        if nodeid not in api_set and nodeid not in meta_ids and nodeid not in no_app_set
    ]
    return safe, intrusive, regress_ui, api, meta, no_app_all, no_app_safe


# 基准 app 构建缓存（输入清单在 targets/xhan_helper/config.py::APP_BUILD_INPUTS）。
BASE_BUILD_CACHE = Path(".opencode/uitest/cache/base-build.json")
GATE_MODES = ("ship", "regress")  # 这两个档位每次都跑代码门 + 构建，不能只凭旧 app 跳过


def _toolchain_signature() -> str:
    """Xcode/SDK 工具链版本；读不到只警告（指纹缺这一项，不挡构建）。"""
    parts = [os.environ.get("DEVELOPER_DIR", "")]
    try:
        parts.append(subprocess.check_output(
            ["xcodebuild", "-version"], text=True, stderr=subprocess.DEVNULL, timeout=10).strip())
    except (OSError, subprocess.SubprocessError) as exc:
        print(f"warning: 读不到 xcodebuild 版本（构建指纹不含工具链）：{exc}", file=sys.stderr)
        parts.append("unavailable")
    return "\0".join(parts)


def app_build_fingerprint(root: Path) -> str:
    """基准 app 构建输入的内容指纹（目录递归按路径排序，跳过 Finder 的 .DS_Store）。"""
    target = _target_config()
    digest = hashlib.sha256()
    for rel in target.APP_BUILD_INPUTS:
        path = root / rel
        if path.is_file():
            entries = [(rel, path)]
        elif path.is_dir():
            entries = [
                (p.relative_to(root).as_posix(), p)
                for p in sorted(path.rglob("*"))
                if p.is_file() and p.name != ".DS_Store"
            ]
        else:
            digest.update(f"missing:{rel}\0".encode())
            continue
        for rel_file, file in entries:
            digest.update(rel_file.encode())
            digest.update(b"\0")
            if file.is_symlink():
                digest.update(os.readlink(file).encode())
            else:
                digest.update(file.read_bytes())
            digest.update(b"\0")
    digest.update(b"toolchain\0")
    digest.update(_toolchain_signature().encode())
    return digest.hexdigest()[:16]


def _read_base_build_cache(root: Path) -> tuple[dict | None, str]:
    path = root / BASE_BUILD_CACHE
    if not path.is_file():
        return None, "no-cache"
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, ValueError) as exc:
        print(f"warning: 基准 app 构建缓存不可读（{path}）：{exc}；将重新构建", file=sys.stderr)
        return None, "corrupt-cache"
    if not isinstance(data, dict):
        print(f"warning: 基准 app 构建缓存格式不对（{path}）；将重新构建", file=sys.stderr)
        return None, "corrupt-cache"
    return data, "ok"


def _write_base_build_cache(root: Path, base_slug: str, fingerprint: str) -> None:
    try:
        write_json_atomic(root / BASE_BUILD_CACHE,
                          {"base_slug": base_slug, "fingerprint": fingerprint,
                           "built_at": time.strftime("%Y-%m-%dT%H:%M:%S%z")})
    except OSError as exc:
        print(f"warning: 写构建缓存失败（下次会重新构建）：{exc}", file=sys.stderr)


def reusable_base_app(root: Path, base_slug: str, fingerprint: str) -> tuple[bool, dict, str]:
    """上次成功构建的基准 app 是否还能用；返回 (可复用, 实例清单, 原因)。"""
    cache, cache_problem = _read_base_build_cache(root)
    if cache is None:
        return False, {}, cache_problem
    if cache.get("fingerprint") != fingerprint:
        return False, {}, "fingerprint-changed"
    if cache.get("base_slug") != base_slug:
        return False, {}, "slug-changed"
    target = _target_config()
    manifest_path = target.instance_path(root, base_slug)
    try:
        meta = json.loads(manifest_path.read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return False, {}, "no-manifest"
    if not isinstance(meta, dict):
        return False, {}, "bad-manifest"
    worktree_raw = meta.get("worktree")
    if not isinstance(worktree_raw, str) or not worktree_raw or not Path(worktree_raw).is_absolute():
        return False, {}, "bad-manifest"
    try:
        if Path(worktree_raw).resolve() != root.resolve():
            return False, {}, "worktree-mismatch"
    except OSError:
        return False, {}, "bad-manifest"
    app = Path(str(meta.get("app") or ""))
    executable = app / "Contents/MacOS" / target.APP_NAME
    if not executable.is_file() or not os.access(executable, os.X_OK):
        return False, {}, "app-missing"
    try:
        info = plistlib.loads((app / "Contents/Info.plist").read_bytes())
    except (OSError, ValueError, plistlib.InvalidFileException,
            xml.parsers.expat.ExpatError):
        return False, {}, "bad-plist"
    if not isinstance(info, dict):
        return False, {}, "bad-plist"
    if info.get("CFBundleIdentifier") != target.instance_bundle_id(base_slug):
        return False, {}, "bundle-id-mismatch"
    framework_bin = (app / "Contents/Frameworks/Chromium Embedded Framework.framework"
                     / "Chromium Embedded Framework")
    helper_bin = (app / f"Contents/Frameworks/{target.APP_NAME} Helper.app"
                  / f"Contents/MacOS/{target.APP_NAME} Helper")
    for path in (framework_bin, helper_bin):
        if not path.is_file() or not os.access(path, os.X_OK):
            return False, {}, "app-incomplete"
    return True, meta, "ok"


def _refresh_manifest_commit(root: Path, base_slug: str, meta: dict) -> None:
    """复用旧构建时把实例清单里的 commit 刷成当前 HEAD（app 来自旧提交但输入等价）。"""
    try:
        commit = subprocess.check_output(
            ["git", "-C", str(root), "rev-parse", "--short", "HEAD"],
            text=True, stderr=subprocess.DEVNULL).strip()
    except (OSError, subprocess.CalledProcessError) as exc:
        print(f"warning: 读不到当前 HEAD 提交（{exc}）；实例清单 commit 保留旧值", file=sys.stderr)
        return
    target = _target_config()
    try:
        write_json_atomic(target.instance_path(root, base_slug),
                          {**meta, "commit": commit,
                           "reused_at": time.strftime("%Y-%m-%dT%H:%M:%S%z")})
    except OSError as exc:
        print(f"warning: 刷新实例清单 commit 失败（不影响本次运行）：{exc}", file=sys.stderr)


def run_build(mode: str, base_slug: str, out: Path, env: dict) -> tuple[int, float, Path]:
    out.mkdir(parents=True, exist_ok=True)
    log = out / "build.log"
    fingerprint = app_build_fingerprint(ROOT)
    reason = "force" if env.get("XHAN_UITEST_FORCE_BUILD") == "1" else "gate-mode"
    if env.get("XHAN_UITEST_FORCE_BUILD") != "1" and mode not in GATE_MODES:
        reusable, meta, reason = reusable_base_app(ROOT, base_slug, fingerprint)
        if reusable:
            _refresh_manifest_commit(ROOT, base_slug, meta)
            log.write_text(
                f"==> [build] 构建指纹命中（{fingerprint}），跳过构建，复用基准 app：{meta.get('app')}\n",
                encoding="utf-8",
            )
            write_json_atomic(out / "gate.json", [])
            print(f"==> [build] 跳过（构建指纹命中 {fingerprint}，复用基准 app）")
            return 0, 0.0, log
    # 先清缓存再构建：中途失败/半截产物不会在下次被指纹命中复用。
    cache_path = ROOT / BASE_BUILD_CACHE
    try:
        cache_path.unlink()
    except FileNotFoundError:
        pass
    except OSError as exc:
        print(f"warning: 清旧构建缓存失败（{cache_path}）：{exc}", file=sys.stderr)
    cmd = [str(RUN_UITEST), "--build-only", "--out", str(out), base_slug]
    if mode in GATE_MODES:
        cmd.insert(1, "--ship")
    else:
        cmd.insert(1, "--dev-server")
    start = time.time()
    print(f"==> [build] 构建基准 app（{mode}）")
    if reason != "ok":
        print(f"    info: {reason}")
    with log.open("w", encoding="utf-8") as fh:
        rc = subprocess.run(cmd, cwd=UITEST_DIR, env=env, stdout=fh,
                            stderr=subprocess.STDOUT).returncode
    seconds = time.time() - start
    if rc == 0:
        _write_base_build_cache(ROOT, base_slug, fingerprint)
    print(f"==> [build] {'✓' if rc == 0 else '✕'} {seconds:.0f}s（{log}）")
    return rc, seconds, log


def _base_app(base_slug: str) -> tuple[Path, dict]:
    target = importlib.import_module("uitest.targets.xhan_helper.config")
    instance_file = target.instance_path(ROOT, base_slug)
    if not instance_file.is_file():
        raise RuntimeError(f"构建作业没有写实例清单：{instance_file}")
    meta = json.loads(instance_file.read_text(encoding="utf-8"))
    app = Path(meta.get("app") or "")
    if not app.is_dir():
        raise RuntimeError(f"实例清单里的 app 不存在：{app}")
    return app, meta


def provision(base_app: Path, jobs: list[Job], run_dir: Path) -> dict[str, Path]:
    target = importlib.import_module("uitest.targets.xhan_helper.adapter")
    apps: dict[str, Path] = {}
    for job in jobs:
        if job.kind != "ui":
            continue
        dest = run_dir / "slots" / job.slug
        apps[job.id] = target.clone_app(base_app, job.slug, dest)
    return apps


def pick_instance(jobs: list[Job], base_meta: dict, run_id: str) -> Path:
    target = importlib.import_module("uitest.targets.xhan_helper.config")
    for job in jobs:
        path = target.instance_path(ROOT, job.slug)
        if path.is_file():
            return path
    fallback = {
        key: base_meta.get(key)
        for key in ("worktree", "commit", "app", "bundle_id", "data_root", "remote_server")
        if base_meta.get(key) is not None
    }
    fallback.update({"slug": run_id, "note": "没有 worker 写出实例清单"})
    path = ROOT / ".opencode/uitest/instances" / f"{run_id}.json"
    path.write_text(json.dumps(fallback, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    return path


def map_gate(gate: dict, base_dir: Path, run_dir: Path, label_prefix: str, key_prefix: str) -> dict:
    """把 job 自己的 gate.json 条目改写成 run 级：日志路径相对报告目录，label/key 带前缀。"""
    item = dict(gate)
    item["label"] = f"{label_prefix} {gate.get('label') or gate.get('key')}"
    item["key"] = f"{key_prefix}{gate.get('key')}"
    if gate.get("log"):
        item["log"] = _relative(base_dir / gate["log"], run_dir)
    return item


def aggregate(results: list[JobResult], build_rc: int, build_seconds: float, build_log: Path,
              build_out: Path, run_dir: Path, run_id: str, base_meta: dict,
              env: dict, mode_name: str | None = None) -> tuple[Path, int]:
    cases: dict[str, dict] = {}
    for result in results:
        for case in result.cases:
            cases[case_nodeid(case)] = case
    order = {nodeid: index for index, nodeid in enumerate(inventory.collect(TESTS_DIR))}
    ordered = sorted(cases.values(), key=lambda case: order.get(case_nodeid(case), 10**9))
    combined = run_dir / "pytest.xml"
    write_junit(ordered, combined)

    gates = [
        map_gate(gate, build_out, run_dir, "[build]", "build:")
        for gate in _read_gates(build_out / "gate.json")
    ]
    gates.append({
        "key": "build", "label": "[build] 构建基准 app", "rc": build_rc,
        "seconds": int(build_seconds), "log": _relative(build_log, run_dir),
    })
    for result in results:
        gates += [
            map_gate(gate, result.job.out, run_dir, f"[{result.job.id}]", f"{result.job.id}:")
            for gate in _read_gates(result.job.out / "gate.json")
        ]
        gates.append({
            "key": result.job.id,
            "label": f"[{result.job.id}] {'✓' if result.rc == 0 else '✕'} "
                     f"{len(result.job.nodeids)} 条"
                     + _retry_note(result),
            "rc": result.rc,
            "seconds": int(result.seconds),
            "log": _relative(result.log, run_dir) if result.log else "",
        })
    gate_json = run_dir / "gate.json"
    gate_json.write_text(json.dumps(gates, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")

    cef_parts = []
    cef_all_ok = True
    for result in results:
        if result.job.kind != "ui":
            continue
        log_path = result.job.out / "cef.log"
        text = log_path.read_text(encoding="utf-8") if log_path.is_file() else "(没有 cef.log)"
        cef_parts.append(f"=== {result.job.id} ===\n{text.strip()}")
        if not cef_ok(result.job.out):
            cef_all_ok = False
    cef_parts.append("\nPASS cef_check（所有 UI 作业）" if cef_all_ok else "\nFAIL cef_check（见上）")
    cef_log = run_dir / "cef.log"
    cef_log.write_text("\n".join(cef_parts) + "\n", encoding="utf-8")

    artifacts = run_dir / "artifacts"
    if artifacts.exists():
        shutil.rmtree(artifacts)
    artifacts.mkdir(parents=True)
    for result in results:
        source = result.job.out / "artifacts"
        if not source.is_dir():
            continue
        for entry in source.iterdir():
            if not entry.is_dir():
                continue
            dest = artifacts / entry.name
            if dest.exists():
                dest = artifacts / f"{result.job.id}-{entry.name}"
            dest.symlink_to(entry.resolve(), target_is_directory=True)

    instance_file = pick_instance([result.job for result in results], base_meta, run_id)
    target = _target_config()
    report = run_dir / "report.html"
    suffix = "targeted 子集" if mode_name == "targeted" else "并行"
    cmd = [
        sys.executable, "-m", "uitest.drivers.report",
        "--slug", run_id,
        "--title", f"{target.REPORT_TITLE}（{suffix}）",
        "--tests-dir", str(TESTS_DIR),
        "--junit", str(combined),
        "--cef-log", str(cef_log),
        "--instance", str(instance_file),
        "--artifacts", str(artifacts),
        "--gate-json", str(gate_json),
        "--out", str(report),
    ]
    rc = subprocess.run(cmd, cwd=UITEST_DIR, env=env).returncode
    if rc != 0:
        print("warning: 报告生成失败", file=sys.stderr)
    return report, rc


def cleanup(slugs: list[str], run_dir: Path) -> None:
    shutil.rmtree(run_dir / "slots", ignore_errors=True)
    target = importlib.import_module("uitest.targets.xhan_helper.adapter")
    for slug in slugs:
        try:
            target.cleanup_slug(slug)
        except (ValueError, OSError) as exc:
            print(f"warning: 清理 {slug} 失败：{exc}", file=sys.stderr)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--fast", action="store_const", const="fast", dest="mode")
    mode.add_argument("--ship", action="store_const", const="ship", dest="mode")
    mode.add_argument("--intrusive", action="store_const", const="intrusive", dest="mode")
    mode.add_argument("--deep", action="store_const", const="deep", dest="mode")
    mode.add_argument("--regress", action="store_const", const="regress", dest="mode")
    mode.add_argument("--safe", action="store_const", const="safe", dest="mode")
    mode.add_argument("--targeted", action="store_const", const="targeted", dest="mode")
    parser.add_argument("--new", action="store_true", help="只跑相对 --base 新增的用例（targeted）")
    parser.add_argument("--base", default=None, help="--new 的基线分支/提交（默认 main）")
    parser.add_argument("--only", action="append", default=[], metavar="NODEID",
                        help="只跑指定 pytest nodeid（可重复，targeted）")
    parser.add_argument("--slots", type=int, default=None, help="App slot 数（覆盖配置 / 环境变量）")
    parser.add_argument("--retry", type=int, default=None, help="失败用例重跑次数（0 = 不重跑）")
    parser.add_argument("--job-timeout", type=float, default=DEFAULT_JOB_TIMEOUT,
                        help=f"单个作业硬超时秒数，超时杀进程组（默认 {DEFAULT_JOB_TIMEOUT:.0f}）")
    parser.add_argument("--keep", action="store_true", help="保留 slot app 与测试数据根")
    parser.add_argument("--plan-only", action="store_true", help="只打印作业包计划，不构建/不跑")
    parser.add_argument("--out-root", type=Path, default=OUT_ROOT)
    args = parser.parse_args()
    mode_name = args.mode or "safe"
    if mode_name == "targeted":
        if args.new == bool(args.only):
            print("error: --targeted 需要且只能指定 --new 或 --only", file=sys.stderr)
            return 2
        if args.only and args.base is not None:
            print("error: --base 只能配合 --new 使用", file=sys.stderr)
            return 2
        if args.slots is not None and args.slots != 1:
            print("error: --targeted 只支持 --slots 1", file=sys.stderr)
            return 2
        try:
            base_ref = inventory.validate_base_ref(args.base or "main")
        except ValueError as exc:
            print(f"error: {exc}", file=sys.stderr)
            return 2
    else:
        if args.new or args.only or args.base is not None:
            print("error: --new/--only/--base 只能配合 --targeted 使用", file=sys.stderr)
            return 2
        base_ref = "main"
    install_sigterm_handler()
    if args.job_timeout <= 0 or not math.isfinite(args.job_timeout):
        print("error: --job-timeout 必须是 > 0 的有限秒数", file=sys.stderr)
        return 2

    try:
        cfg = settings_mod.load(args.slots, args.retry, mode=mode_name)
    except (OSError, ValueError, json.JSONDecodeError) as exc:
        print(f"error: 读配置失败：{exc}", file=sys.stderr)
        return 2

    run_id = f"uitest-p{time.strftime('%H%M%S')}{os.getpid() % 100:02d}"
    run_dir = args.out_root / f"{time.strftime('%Y%m%d-%H%M%S')}-parallel"
    if run_dir.exists():
        run_dir = args.out_root / f"{time.strftime('%Y%m%d-%H%M%S')}-parallel-{os.getpid() % 100:02d}"
    if not args.plan_only:
        run_dir.mkdir(parents=True, exist_ok=True)

    # 和 run_uitest.sh / build_instance.sh 共用同一把 gate 锁（默认路径必须一致）。
    locks.LOCK_DIR = Path(
        os.environ.get("XHAN_UITEST_LOCK_DIR") or _target_config().LOCK_DIR
    )
    queue_job = queue_job_id()
    fd = None
    if not args.plan_only:
        if not should_acquire_gate():
            print(f"==> 队列作业 {queue_job}：跳过 gate 获取（锁由 daemon 持有）")
        else:
            try:
                fd = locks.acquire("gate", timeout=0)
            except SystemExit as exc:
                print(f"error: 另一个完整门正在跑（{exc}）；等它结束或先停掉再试", file=sys.stderr)
                return 2

    workspace_ready = False
    if not args.plan_only:
        try:
            ws = _target_workspace()
            ws.update_latest_link(args.out_root, run_dir)
            ws.reset_tmp_dir(ROOT)
            workspace_ready = True
        except OSError as exc:
            print(f"warning: 准备分支工作区失败：{exc}", file=sys.stderr)

    env = dict(os.environ)
    env["XHAN_UITEST_GATE_LOCKED"] = "1"
    env["PYTHONPATH"] = str(UITEST_DIR.parent) + (
        ":" + env["PYTHONPATH"] if env.get("PYTHONPATH") else ""
    )
    if mode_name == "targeted":
        env["XHAN_UITEST_TARGETED"] = "1"
    # fast 的作业也带 --regress 标记，超时值必须按档位显式给，不能靠 --regress 推断。
    apply_test_timeout(env, mode_name)
    slugs: list[str] = []
    rc = 0
    api_proc = None
    try:
        slots = (1 if mode_name == "targeted"
                 else cfg.fast_app_slots if mode_name == "fast"
                 else 1 if mode_name in ("intrusive", "deep") else cfg.app_slots)
        print(f"==> 并行门 {mode_name}：{slots} 个 App slot，失败重跑 {cfg.retry_failed} 次")
        print(f"==> 运行目录：{run_dir}")

        weights: dict[str, float] = {}
        selection: dict | None = None
        if mode_name == "targeted":
            all_nodeids = collect_all()
            try:
                if args.new:
                    selected, base_commit = inventory.new_nodeids(
                        ROOT, all_nodeids, base_ref=base_ref,
                        baseline_rel=str(inventory.DEFAULT_BASELINE.relative_to(ROOT)),
                    )
                    label = f"新增用例，baseline {base_ref}@{base_commit[:8]}"
                    selection = {"kind": "new", "base": base_ref, "merge_base": base_commit}
                else:
                    selected = inventory.only_nodeids(args.only, all_nodeids)
                    label = "显式指定"
                    selection = {"kind": "only", "nodeids": list(selected)}
            except ValueError as exc:
                print(f"error: {exc}", file=sys.stderr)
                return 3
            if not selected:
                where = f"相对 {base_ref}" if args.new else "指定范围"
                print(f"error: 没有可运行的用例（{where}）；用 --only 指定目标", file=sys.stderr)
                return 3
            target_adapter = importlib.import_module("uitest.targets.xhan_helper.adapter")
            plan = make_target_plan(
                selected,
                api_files=set(target_adapter.API_FILES),
                meta_ids=set(target_adapter.META_NODEIDS),
                no_app_ids=set(inventory.collect(TESTS_DIR, "no_app")),
            )
            print(f"==> 子集门 targeted：{len(selected)} 条（{label}）")
            for nodeid in selected:
                print(f"  - {nodeid}")
        else:
            problem = catalog_problems(TESTS_DIR, UITEST_DIR / "CASES.md")
            if problem:
                print(f"error: {problem}", file=sys.stderr)
                return 3
            all_nodeids = collect_all()
            if mode_name == "regress":
                problem = inventory.layout_problems(ROOT, all_nodeids)
            else:
                problem = inventory.suite_problems(
                    all_nodeids, json.loads((UITEST_DIR / "targets/xhan_helper/baseline/suite.json").read_text())
                )
            if problem:
                print(f"error: {problem}", file=sys.stderr)
                return 3

            safe, intrusive, regress_ui, api, meta, no_app_all, no_app_safe = collect_classes(mode_name)
            slow = inventory.collect(TESTS_DIR, "slow") if mode_name in ("fast", "deep") else []
            weights = load_weights(args.out_root)
            try:
                plan = make_plan(
                    mode_name, safe, intrusive, regress_ui, api, meta,
                    slots, all_nodeids, weights, slow=slow,
                    no_app_all=no_app_all, no_app_safe=no_app_safe,
                )
            except ValueError as exc:
                print(f"error: {exc}", file=sys.stderr)
                return 3

        if args.plan_only:
            print(f"==> 计划（{mode_name}；历史耗时 {len(weights)} 条）")
            shard_prefix = "targeted" if mode_name == "targeted" else "safe"
            for index, shard in enumerate(plan["app_shards"]):
                load = sum(weights.get(nodeid, 0) for nodeid in shard)
                print(f"  {shard_prefix}-{index:<2} {len(shard):3d} 条"
                      + (f" ≈ {load:.0f}s" if weights else ""))
            if plan["exclusive"]:
                print(f"  exclusive {len(plan['exclusive'])} 条（drain 后独占）")
            if plan["api"]:
                print(f"  api       {len(plan['api'])} 条（不占 App slot）")
            if plan["meta"]:
                print(f"  meta      {len(plan['meta'])} 条（并入 api worker，分片时 skip）")
            return 0

        base_slug = base_slug_for(ROOT)
        slugs.append(base_slug)

        jobs: list[Job] = []
        shard_prefix = "targeted" if mode_name == "targeted" else "safe"
        for index, shard in enumerate(plan["app_shards"]):
            job = Job(
                id=f"{shard_prefix}-{index}", kind="ui", slug=f"{run_id}-{index}",
                nodeids=tuple(shard), out=run_dir / f"{shard_prefix}-{index}",
                regress=mode_name in ("regress", "fast", "targeted"),
                port_start=18100 + index * 10,
            )
            jobs.append(job)
        api_job = None
        if plan["api"] or plan["meta"]:
            api_job = Job(
                id="api", kind="api", slug=f"{run_id}-api",
                nodeids=tuple(plan["api"] + plan["meta"]), out=run_dir / "api",
                regress=True, port_start=18100 + (len(jobs) + 1) * 10,
            )
        exclusive_job = None
        if plan["exclusive"]:
            exclusive_job = Job(
                id="exclusive", kind="ui", slug=f"{run_id}-x",
                nodeids=tuple(plan["exclusive"]), out=run_dir / "exclusive",
                regress=mode_name == "regress", exclusive=True,
                port_start=18100 + len(jobs) * 10,
            )
        all_jobs = jobs + ([exclusive_job] if exclusive_job else []) + ([api_job] if api_job else [])
        slugs += [job.slug for job in all_jobs]
        # 提前写清理/计划清单：daemon 清理钩子与 metrics 在崩溃/取消时也能读。
        write_run_manifests(
            run_dir, base_slug, all_jobs, plan, mode_name=mode_name, slots=slots,
            all_nodeids=selected if mode_name == "targeted" else all_nodeids,
            selection=selection,
        )

        build_rc, build_seconds, build_log = run_build(
            mode_name, base_slug, run_dir / "build", env)
        if build_rc != 0:
            if mode_name == "fast":
                nightly.write_fast_marker(build_rc, run_dir, run_dir / "build", {})
            print(f"error: 构建/代码门失败（rc={build_rc}，日志 {build_log}）", file=sys.stderr)
            return build_rc if build_rc in (1, 3) else 1
        base_app, base_meta = _base_app(base_slug)
        apps = provision(base_app, all_jobs, run_dir)

        results: list[JobResult] = []
        if api_job:
            _print_phase_marker(f"==> [api] 开跑（{len(api_job.nodeids)} 条，不占 App slot）")
            api_proc = _spawn(api_job, None, env)
        results += run_pool(jobs, apps, slots, cfg.retry_failed, env, args.job_timeout)
        if exclusive_job:
            _print_phase_marker(f"==> [exclusive] App slot 已空，独占开跑（{len(exclusive_job.nodeids)} 条）")
            results.append(run_with_retry(exclusive_job, apps.get(exclusive_job.id),
                                          cfg.retry_failed, env, args.job_timeout))
        if api_proc and api_job:
            job, proc, start, log, fh = api_proc
            api_timed_out = False
            if proc.poll() is None:
                remaining = args.job_timeout - (time.time() - start)
                if remaining <= 0:
                    _kill_group(proc)
                    api_timed_out = True
                else:
                    api_timed_out = _wait_proc(proc, remaining)
            fh.close()
            seconds = time.time() - start
            if api_timed_out:
                print(f"warning: [api] 作业超时（{args.job_timeout:.0f}s），终止进程组", file=sys.stderr)
                _cleanup_after_timeout(job.slug)
            cases = parse_junit(job.out / "pytest.xml")
            result = JobResult(job=job, rc=1 if api_timed_out else proc.returncode,
                               seconds=seconds, cases=cases, log=log, timed_out=api_timed_out)
            failed = failed_nodeids(result)
            if not api_timed_out and cfg.retry_failed >= 1 and result.rc != 0 and failed:
                retry_job = replace(job, id="api-retry", nodeids=tuple(failed),
                                    out=job.out / "retry")
                retry = run_job(retry_job, None, env, timeout=args.job_timeout)
                result.cases = merge_retry(result.cases, retry.cases)
                result.retried = len(failed)
                result.retry_log = retry.log
                if result.flaky:
                    print(f"==> [api] 重跑通过 {result.flaky} 条；按 flaky 算失败（门保持红）")
                else:
                    print(f"==> [api] 重跑后仍有失败")
            print(f"==> [api] {'✓' if result.rc == 0 else '✕'} {seconds:.0f}s")
            results.append(result)

        report, report_rc = aggregate(
            results, build_rc, build_seconds, build_log, run_dir / "build",
            run_dir, run_id, base_meta, env, mode_name=mode_name,
        )
        print("==> 结果")
        for result in results:
            mark = "✓" if result.rc == 0 else "✕"
            print(f"  {result.job.id:<12} {mark} {result.seconds:6.0f}s  "
                  f"{len(result.job.nodeids):3d} 条{_retry_note(result)}")
        print(f"==> 报告：{report}")
        codes = [result.rc for result in results] + ([1] if report_rc != 0 else [])
        rc = overall_rc(codes)
        if mode_name == "fast":
            nightly.write_fast_marker(rc, run_dir, report, base_meta)
    except (RuntimeError, OSError, ValueError, ET.ParseError) as exc:
        print(f"error: 并行门失败：{exc}", file=sys.stderr)
        rc = 3
    finally:
        if api_proc is not None:
            _stop(api_proc)
        if not args.plan_only and not args.keep:
            cleanup(slugs, run_dir)
        if workspace_ready:
            try:
                _target_workspace().reset_tmp_dir(ROOT)
            except OSError as exc:
                print(f"warning: 清空分支临时目录失败：{exc}", file=sys.stderr)
        if fd is not None:
            os.close(fd)
    return rc


if __name__ == "__main__":
    sys.exit(main())
