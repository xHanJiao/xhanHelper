#!/usr/bin/env python3
"""系统负载保护与 job 资源模型（纯逻辑可单测）。

- 系统采样：`memory_pressure -Q`（free%）、`vm_stat`（swapouts 速率）、`getloadavg`、
  `shutil.disk_usage`；子进程显式 `LC_ALL=C`。
- 历史 profile：取 worktree+mode ≥3 → mode ≥3 的 p90 / recent_peak。
- 认领前准入：green/yellow/red 档位、磁盘/load 阻塞、内存 fit、降 slot。
- 运行中 red（含极端单次）供 daemon 抢占重排。

    python3 -m uitest.drivers.resource_guard --sample
"""

from __future__ import annotations

import argparse
import json
import os
import plistlib
import re
import shutil
import subprocess
import sys
import time
from dataclasses import asdict, dataclass, replace

from .queue_store import worktree_hash

DEFAULT_TIMEOUTS = {
    "safe": 1800,
    "fast": 1800,
    "targeted": 1800,
    "ship": 3600,
    "intrusive": 3600,
    "deep": 14400,
    "regress": 14400,
}
DEFAULT_MODE_TEMPLATES = {
    "safe": {"slots": 2, "fixed_mem_mb": 900, "slot_mem_mb": 650},
    "fast": {"slots": 2, "fixed_mem_mb": 900, "slot_mem_mb": 650},
    "targeted": {"slots": 1, "fixed_mem_mb": 900, "slot_mem_mb": 650},
    "ship": {"slots": 2, "fixed_mem_mb": 1100, "slot_mem_mb": 650},
    "regress": {"slots": 2, "fixed_mem_mb": 1100, "slot_mem_mb": 650},
    "intrusive": {"slots": 1, "fixed_mem_mb": 1000, "slot_mem_mb": 700},
    "deep": {"slots": 1, "fixed_mem_mb": 1000, "slot_mem_mb": 700},
}
DEFAULT_RESOURCE_GUARD = {
    "mem_green_pct": 25.0,
    "mem_red_pct": 15.0,
    "mem_critical_pct": 8.0,
    "swapout_yellow": 20.0,
    "swapout_red": 100.0,
    "swapout_critical": 300.0,
    "load_yellow": 0.8,
    "load_admit_block": 1.5,
    "load_block_seconds": 30.0,
    "reserve_pct": 20.0,
    "reserve_min_mb": 1024.0,
    "disk_min_gb": 15.0,
    "sample_interval": 2.0,
    "max_attempts": 3,
    "mode_templates": DEFAULT_MODE_TEMPLATES,
}

MEM_PRESSURE_RE = re.compile(r"memory free percentage:\s*(\d+(?:\.\d+)?)%", re.IGNORECASE)
MEM_PERCENT_FALLBACK_RE = re.compile(r"(\d+(?:\.\d+)?)%")
SWAPOUT_RE = re.compile(r"Swapouts:\s*(\d+)")
IDLE_MIN = 5.0


@dataclass
class SystemSample:
    mem_free_pct: float | None = None
    swapout_rate: float | None = None
    load1: float | None = None
    cores: int = 1
    disk_free_gb: float | None = None
    total_ram_mb: int = 0

    def as_dict(self) -> dict:
        return asdict(self)

    @property
    def load_ratio(self) -> float | None:
        if self.load1 is None:
            return None
        return self.load1 / max(1, int(self.cores or 1))

    @property
    def unknown(self) -> bool:
        return (self.mem_free_pct is None and self.swapout_rate is None
                and self.load1 is None and self.disk_free_gb is None)


@dataclass
class AdmissionDecision:
    claimable: bool
    effective_slots: int
    requested_slots: int
    level: str
    reason: str
    est_mb: float
    avail_mb: float | None
    reserve_mb: float
    summary: str
    unknown: bool = False

    def as_dict(self) -> dict:
        return asdict(self)


def parse_memory_pressure(text: str) -> float | None:
    match = MEM_PRESSURE_RE.search(text)
    if match:
        return float(match.group(1))
    match = MEM_PERCENT_FALLBACK_RE.search(text)
    return float(match.group(1)) if match else None


def parse_vm_stat_swapouts(text: str) -> int | None:
    match = SWAPOUT_RE.search(text)
    return int(match.group(1)) if match else None


def swapout_rate(prev_pages: int | None, prev_t: float | None,
                 cur_pages: int | None, cur_t: float | None) -> float:
    if prev_pages is None or cur_pages is None or prev_t is None or cur_t is None:
        return 0.0
    elapsed = cur_t - prev_t
    if elapsed <= 0:
        return 0.0
    return max(0.0, (cur_pages - prev_pages) / elapsed)


def parse_ps_table(text: str) -> list[dict]:
    rows: list[dict] = []
    for line in text.splitlines():
        parts = line.strip().split(None, 4)
        if len(parts) < 4:
            continue
        try:
            pid, ppid, pgid, rss = (int(parts[0]), int(parts[1]), int(parts[2]), int(parts[3]))
        except ValueError:
            continue
        command = parts[4] if len(parts) > 4 else ""
        rows.append({"pid": pid, "ppid": ppid, "pgid": pgid, "rss_kb": rss,
                     "command": command})
    return rows


def sum_rss_mb(ps_text: str, pgid: int | None, slugs: list[str] | tuple[str, ...] = ()) -> float:
    """外层 pgid 的整棵进程树 + 命令行 `--test-instance <slug>` 的测试 App。"""
    rows = parse_ps_table(ps_text)
    selected: set[int] = set()
    if pgid:
        selected = {row["pid"] for row in rows if row["pgid"] == int(pgid)}
        changed = True
        while changed:
            changed = False
            for row in rows:
                if row["ppid"] in selected and row["pid"] not in selected:
                    selected.add(row["pid"])
                    changed = True
    for slug in slugs:
        marker = f"--test-instance {slug}"
        for row in rows:
            if marker in row["command"]:
                selected.add(row["pid"])
    total_kb = sum(row["rss_kb"] for row in rows if row["pid"] in selected)
    return total_kb / 1024.0


def _default_run(cmd: list[str], timeout: float = 5.0) -> subprocess.CompletedProcess:
    env = dict(os.environ)
    env["LC_ALL"] = "C"
    return subprocess.run(cmd, capture_output=True, text=True, timeout=timeout, env=env)


class SystemSampler:
    """macOS 系统采样；命令失败只打 warning 并按该指标未知降级。"""

    def __init__(self, run_fn=None, *, disk_path: str = "/System/Volumes/Data",
                 log=None):
        self._run = run_fn or _default_run
        self.disk_path = disk_path
        self._log = log or (lambda msg: print(msg, file=sys.stderr))
        self._prev_swapouts: int | None = None
        self._prev_time: float | None = None
        self._total_ram_mb: int | None = None
        self._cores: int | None = None
        self._probe_warned: set[str] = set()

    def _warn_once(self, key: str, message: str) -> None:
        if key not in self._probe_warned:
            self._probe_warned.add(key)
            self._log(message)

    def total_ram_mb(self) -> int:
        if self._total_ram_mb is None:
            value = 0
            try:
                proc = self._run(["sysctl", "-n", "hw.memsize"])
                if proc.returncode == 0:
                    value = int(proc.stdout.strip()) // (1024 * 1024)
                else:
                    self._warn_once("ram", f"[resource_guard] warning: sysctl hw.memsize 失败：{proc.stderr.strip()}")
            except (OSError, ValueError, subprocess.SubprocessError) as exc:
                self._warn_once("ram", f"[resource_guard] warning: 读总内存失败：{exc}")
            self._total_ram_mb = value
        return self._total_ram_mb

    def cores(self) -> int:
        if self._cores is None:
            try:
                count = self._run(["sysctl", "-n", "hw.ncpu"])
                self._cores = int(count.stdout.strip()) if count.returncode == 0 else 0
            except (OSError, ValueError, subprocess.SubprocessError):
                self._cores = 0
            if self._cores <= 0:
                self._cores = os.cpu_count() or 1
        return self._cores

    def sample(self, now: float | None = None) -> SystemSample:
        ts = time.time() if now is None else float(now)
        mem_free = None
        try:
            proc = self._run(["memory_pressure", "-Q"])
            if proc.returncode == 0:
                mem_free = parse_memory_pressure(proc.stdout)
                if mem_free is None:
                    self._warn_once("memparse", "[resource_guard] warning: 无法解析 memory_pressure 输出")
            else:
                self._warn_once("mem", f"[resource_guard] warning: memory_pressure 失败：{proc.stderr.strip()}")
        except (OSError, subprocess.SubprocessError) as exc:
            self._warn_once("mem", f"[resource_guard] warning: memory_pressure 失败：{exc}")

        swapout = None
        try:
            proc = self._run(["vm_stat"])
            if proc.returncode == 0:
                pages = parse_vm_stat_swapouts(proc.stdout)
                swapout = swapout_rate(self._prev_swapouts, self._prev_time, pages, ts)
                self._prev_swapouts, self._prev_time = pages, ts
            else:
                self._warn_once("vm", f"[resource_guard] warning: vm_stat 失败：{proc.stderr.strip()}")
        except (OSError, subprocess.SubprocessError) as exc:
            self._warn_once("vm", f"[resource_guard] warning: vm_stat 失败：{exc}")

        load1 = None
        try:
            load1 = float(os.getloadavg()[0])
        except (OSError, ValueError) as exc:
            self._warn_once("load", f"[resource_guard] warning: getloadavg 失败：{exc}")

        disk = None
        try:
            usage = shutil.disk_usage(self.disk_path)
            disk = usage.free / (1024 ** 3)
        except OSError:
            try:
                disk = shutil.disk_usage("/").free / (1024 ** 3)
            except OSError as exc:
                self._warn_once("disk", f"[resource_guard] warning: 磁盘可用空间读取失败：{exc}")

        return SystemSample(
            mem_free_pct=mem_free,
            swapout_rate=swapout if self._prev_time is not None and swapout is not None else None,
            load1=load1,
            cores=self.cores(),
            disk_free_gb=disk,
            total_ram_mb=self.total_ram_mb(),
        )

    def process_rss_mb(self, pgid: int | None, slugs: list[str] | tuple[str, ...] = ()) -> float:
        if not pgid and not slugs:
            return 0.0
        try:
            proc = self._run(["ps", "-axo", "pid=,ppid=,pgid=,rss=,command="])
            if proc.returncode != 0:
                self._warn_once("ps", f"[resource_guard] warning: ps 失败：{proc.stderr.strip()}")
                return 0.0
            return sum_rss_mb(proc.stdout, pgid, slugs)
        except (OSError, subprocess.SubprocessError) as exc:
            self._warn_once("ps", f"[resource_guard] warning: ps 失败：{exc}")
            return 0.0


def screen_is_locked() -> bool:
    """沿用 run_uitest.sh 的 CGSSessionScreenIsLocked 检查；读不到按未锁处理。"""
    try:
        data = subprocess.check_output(["ioreg", "-n", "Root", "-d1", "-a"], timeout=5)
        users = plistlib.loads(data).get("IOConsoleUsers") or []
        return any(bool(user.get("CGSSessionScreenIsLocked")) for user in users)
    except Exception as exc:  # noqa: BLE001 - 读不到只降级
        print(f"warning: 无法判断屏幕锁定状态：{exc}", file=sys.stderr)
        return False


def merge_resource_guard(raw: dict | None) -> dict:
    """内置默认 ← 配置（深度合并；mode_templates 按 mode 补全）。"""
    merged = dict(DEFAULT_RESOURCE_GUARD)
    templates = {name: dict(tpl) for name, tpl in DEFAULT_MODE_TEMPLATES.items()}
    for key, value in dict(raw or {}).items():
        if key == "mode_templates" and isinstance(value, dict):
            for name, tpl in value.items():
                if isinstance(tpl, dict):
                    base = dict(templates.get(name, templates["fast"]))
                    base.update(tpl)
                    templates[name] = base
        else:
            merged[key] = value
    merged["mode_templates"] = templates
    return merged


def validate_resource_guard(raw: dict | None, prefix: str = "resource_guard") -> tuple[dict, list[str], list[str]]:
    """返回 (补齐后的配置, warnings, errors)。"""
    warnings: list[str] = []
    errors: list[str] = []
    if raw is None:
        raw = {}
    if not isinstance(raw, dict):
        errors.append(f"{prefix} 必须是对象")
        raw = {}
    for key in raw:
        if key not in DEFAULT_RESOURCE_GUARD:
            warnings.append(f"{prefix}: 未知配置项 {key}（忽略）")
    merged = merge_resource_guard({k: v for k, v in raw.items() if k in DEFAULT_RESOURCE_GUARD})
    numeric_ranges = {
        "mem_green_pct": (0, 100), "mem_red_pct": (0, 100), "mem_critical_pct": (0, 100),
        "swapout_yellow": (0, None), "swapout_red": (0, None), "swapout_critical": (0, None),
        "load_yellow": (0, None), "load_admit_block": (0, None), "load_block_seconds": (0, None),
        "reserve_pct": (0, 100), "reserve_min_mb": (0, None), "disk_min_gb": (0, None),
        "sample_interval": (0.01, None),
    }
    for key, (low, high) in numeric_ranges.items():
        value = merged.get(key)
        if isinstance(value, bool) or not isinstance(value, (int, float)):
            errors.append(f"{prefix}.{key} 必须是数字：{value!r}")
            continue
        if low is not None and value < low:
            errors.append(f"{prefix}.{key} 必须 >= {low}：{value}")
        if high is not None and value > high:
            errors.append(f"{prefix}.{key} 必须 <= {high}：{value}")
    if not errors:
        if not (merged["mem_green_pct"] > merged["mem_red_pct"] > merged["mem_critical_pct"]):
            errors.append(f"{prefix}: 需要 mem_green_pct > mem_red_pct > mem_critical_pct")
        if not (merged["swapout_yellow"] <= merged["swapout_red"] <= merged["swapout_critical"]):
            errors.append(f"{prefix}: 需要 swapout_yellow <= swapout_red <= swapout_critical")
    max_attempts = merged.get("max_attempts")
    if isinstance(max_attempts, bool) or not isinstance(max_attempts, int) or max_attempts < 1:
        errors.append(f"{prefix}.max_attempts 必须是 >=1 的整数：{max_attempts!r}")
    templates = merged.get("mode_templates")
    if not isinstance(templates, dict) or not templates:
        errors.append(f"{prefix}.mode_templates 必须是非空对象")
    else:
        for name, tpl in templates.items():
            if not isinstance(tpl, dict):
                errors.append(f"{prefix}.mode_templates.{name} 必须是对象")
                continue
            for field in ("slots", "fixed_mem_mb", "slot_mem_mb"):
                value = tpl.get(field)
                if isinstance(value, bool) or not isinstance(value, (int, float)):
                    errors.append(f"{prefix}.mode_templates.{name}.{field} 必须是数字：{value!r}")
                    continue
                if field == "slots" and (int(value) != value or value < 1):
                    errors.append(f"{prefix}.mode_templates.{name}.slots 必须是 >=1 的整数")
                if field != "slots" and value < 0:
                    errors.append(f"{prefix}.mode_templates.{name}.{field} 必须 >= 0")
    return merged, warnings, errors


def choose_profile(profiles: dict[str, dict], app_id: str, worktree: str,
                   mode: str) -> tuple[str, dict] | tuple[None, None]:
    """worktree+mode ≥3 样本优先，其次 mode ≥3，否则无 profile。"""
    candidates = [
        f"{app_id}:{worktree_hash(worktree)}:{mode}",
        f"{app_id}:mode:{mode}",
    ]
    for key in candidates:
        profile = profiles.get(key)
        if profile and int(profile.get("samples") or 0) >= 3:
            return key, profile
    return None, None


def pressure_reason(sample: SystemSample, config: dict | None = None, *,
                    build_phase: bool = False) -> str:
    """抢占/准入事件原因：写明真实触发指标与阈值，并附当前 mem/swap/load 样本。"""
    cfg = merge_resource_guard(config)
    mem = sample.mem_free_pct
    swap = sample.swapout_rate
    triggers: list[str] = []
    if mem is not None and mem < float(cfg["mem_critical_pct"]):
        triggers.append(f"mem_free={mem:.1f}% < {cfg['mem_critical_pct']:g}%")
    if not build_phase:
        if swap is not None and swap > float(cfg["swapout_critical"]):
            triggers.append(f"swapout={swap:.1f}/s > {cfg['swapout_critical']:g}/s")
        if not triggers:
            if mem is not None and mem < float(cfg["mem_red_pct"]):
                triggers.append(f"mem_free={mem:.1f}% < {cfg['mem_red_pct']:g}%（持续）")
            if swap is not None and swap > float(cfg["swapout_red"]):
                triggers.append(f"swapout={swap:.1f}/s > {cfg['swapout_red']:g}/s（持续）")
    parts: list[str] = []
    if mem is not None:
        parts.append(f"mem_free={mem:.1f}%")
    if swap is not None:
        parts.append(f"swapout={swap:.1f}/s")
    if sample.load1 is not None:
        parts.append(f"load={sample.load1:.1f}/{sample.cores}")
    cause = "、".join(triggers) if triggers else "red"
    sample_text = " ".join(parts) if parts else "样本未知"
    prefix = "系统内存压力："
    phase = "构建期" if build_phase else ""
    return f"{prefix}{cause}（{phase}样本 {sample_text}）"


class ResourceGuard:
    def __init__(self, config: dict | None = None, *, sampler=None,
                 clock=time.monotonic, enabled: bool | None = None, log=None,
                 env: dict | None = None):
        self.config = merge_resource_guard(config)
        self.sampler = sampler or SystemSampler(log=log)
        self._clock = clock
        self._log = log or (lambda msg: print(msg, file=sys.stderr))
        self._env = dict(os.environ if env is None else env)
        if enabled is None:
            enabled = self._env.get("XHAN_UITEST_LOAD_GUARD", "1") != "0"
        self.enabled = bool(enabled)
        self._load_blocked = False
        self.level = "green"
        self._green_count = 3
        self._red_count = 0
        self._load_block_since: float | None = None
        self.last_sample: SystemSample | None = None
        self.metrics_unknown = False

    @property
    def sample_interval(self) -> float:
        return float(self.config["sample_interval"])

    @property
    def max_attempts(self) -> int:
        raw = self._env.get("XHAN_UITEST_QUEUE_MAX_ATTEMPTS")
        if raw:
            try:
                value = int(raw)
                if value >= 1:
                    return value
            except ValueError:
                self._log(f"[resource_guard] warning: 忽略无效 XHAN_UITEST_QUEUE_MAX_ATTEMPTS={raw!r}")
        return int(self.config["max_attempts"])

    @property
    def disk_blocked(self) -> bool:
        sample = self.last_sample
        if sample is None or sample.disk_free_gb is None:
            return False
        return sample.disk_free_gb < float(self.config["disk_min_gb"])

    @property
    def load_blocked(self) -> bool:
        return bool(getattr(self, "_load_blocked", False))

    def observe(self, sample: SystemSample, now: float | None = None, *,
                build_phase: bool = False) -> str:
        """更新档位/load block 状态并返回 level（green/yellow/red）。

        构建期 Swift 编译的 swapout 尖峰是正常现象：忽略 swapout/低内存持续累计，
        只在极端内存不足（mem_free < mem_critical_pct）时判 red 抢占。
        """
        self.last_sample = sample
        self.metrics_unknown = sample.unknown
        if not self.enabled:
            self.level = "green"
            return self.level
        ts = self._clock() if now is None else float(now)
        cfg = self.config
        mem = sample.mem_free_pct
        swap = sample.swapout_rate
        ratio = sample.load_ratio

        if build_phase:
            extreme = mem is not None and mem < cfg["mem_critical_pct"]
            severe = False
            yellow = ((mem is not None and mem < cfg["mem_green_pct"])
                      or (ratio is not None and ratio >= cfg["load_yellow"]))
        else:
            extreme = ((mem is not None and mem < cfg["mem_critical_pct"])
                       or (swap is not None and swap > cfg["swapout_critical"]))
            severe = ((mem is not None and mem < cfg["mem_red_pct"])
                      or (swap is not None and swap > cfg["swapout_red"]))
            yellow = ((mem is not None and mem < cfg["mem_green_pct"])
                      or (swap is not None and swap > cfg["swapout_yellow"])
                      or (ratio is not None and ratio >= cfg["load_yellow"]))

        if extreme:
            self._red_count = 2
            self._green_count = 0
            self.level = "red"
        elif severe:
            self._red_count += 1
            self._green_count = 0
            self.level = "red" if self._red_count >= 2 or self.level == "red" else "yellow"
        elif yellow:
            self._red_count = 0
            self._green_count = 0
            if self.level != "red":
                self.level = "yellow"
        else:
            self._red_count = 0
            self._green_count += 1
            if self.level == "green" or self._green_count >= 3:
                self.level = "green"

        if ratio is not None and ratio >= cfg["load_admit_block"]:
            if self._load_block_since is None:
                self._load_block_since = ts
            self._load_blocked = ts - self._load_block_since >= cfg["load_block_seconds"]
        else:
            self._load_block_since = None
            self._load_blocked = False
        return self.level

    def refresh(self, now: float | None = None) -> SystemSample:
        sample = self.sampler.sample()
        self.observe(sample, now=now)
        return sample

    def _template(self, resolved_mode: str) -> dict:
        templates = self.config.get("mode_templates") or {}
        return templates.get(resolved_mode) or templates.get("fast") or {
            "slots": 2, "fixed_mem_mb": 900, "slot_mem_mb": 650}

    def admit(self, resources: dict | None, resolved_mode: str, *,
              requested_slots: int | None = None,
              profile: dict | None = None) -> AdmissionDecision:
        resources = dict(resources or {})
        template = self._template(resolved_mode)
        fixed = float(template.get("fixed_mem_mb", 0))
        slot_mem = float(template.get("slot_mem_mb", 0))
        template_slots = max(1, int(template.get("slots", 2)))
        if requested_slots is None:
            raw = resources.get("slots")
            requested_slots = int(raw) if raw is not None else template_slots
        requested = max(1, int(requested_slots))
        sample = self.last_sample or SystemSample()
        level = "green" if not self.enabled else self.level
        mem_hint = float(resources.get("mem_hint_mb") or 0)

        def slots_mem(slots: int) -> float:
            return fixed + slot_mem * slots

        base_mem = max(1.0, slots_mem(template_slots))
        p90 = float((profile or {}).get("peak_mem_p90_mb") or 0)
        recent = float((profile or {}).get("recent_peak_mb") or 0)

        def estimate(slots: int) -> float:
            scale = slots_mem(slots) / base_mem
            return max(slots_mem(slots), p90 * scale, recent * scale, mem_hint)

        total_ram = sample.total_ram_mb
        mem_free = sample.mem_free_pct
        if total_ram and mem_free is not None:
            avail = total_ram * mem_free / 100.0
            reserve = max(float(self.config["reserve_min_mb"]),
                          total_ram * float(self.config["reserve_pct"]) / 100.0)
        else:
            avail = None
            reserve = float(self.config["reserve_min_mb"])

        def reject(reason: str, est: float, detail: str) -> AdmissionDecision:
            return AdmissionDecision(
                claimable=False, effective_slots=0, requested_slots=requested,
                level=level, reason=reason, est_mb=est, avail_mb=avail,
                reserve_mb=reserve, summary=detail, unknown=sample.unknown,
            )

        if self.enabled and self.disk_blocked:
            return reject("disk", estimate(requested),
                          f"disk_free={sample.disk_free_gb:.1f}G < {self.config['disk_min_gb']}G")
        if self.enabled and self.level == "red":
            return reject("memory", estimate(requested), pressure_reason(sample, self.config))
        if self.enabled and self._load_blocked:
            return reject("load", estimate(requested),
                          f"load={sample.load1}/{sample.cores} >= {self.config['load_admit_block']} "
                          f"持续 {self.config['load_block_seconds']:.0f}s")

        candidate_max = 1 if level == "yellow" else requested
        last_est = estimate(candidate_max)
        for slots in range(candidate_max, 0, -1):
            est = estimate(slots)
            last_est = est
            need = est + reserve
            if (self.enabled and mem_free is not None and avail is not None
                    and avail < need):
                continue
            summary = (
                f"slots={slots} est={est / 1024:.2f}G avail="
                f"{'?' if avail is None else f'{avail / 1024:.2f}G'} "
                f"reserve={reserve / 1024:.2f}G level={level}"
            )
            return AdmissionDecision(
                claimable=True, effective_slots=slots, requested_slots=requested,
                level=level, reason="ok", est_mb=est, avail_mb=avail,
                reserve_mb=reserve, summary=summary, unknown=sample.unknown,
            )
        need = last_est + reserve
        detail = (
            f"memory: est={last_est / 1024:.2f}G + reserve={reserve / 1024:.2f}G "
            f"> avail={'?' if avail is None else f'{avail / 1024:.2f}G'} (level={level})"
        )
        return reject("memory", last_est, detail)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__,
                                     formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--sample", action="store_true")
    args = parser.parse_args(argv)
    if args.sample:
        sample = SystemSampler().sample()
        print(json.dumps(sample.as_dict(), ensure_ascii=False, indent=2))
        return 0
    parser.print_help()
    return 0


if __name__ == "__main__":
    sys.exit(main())
