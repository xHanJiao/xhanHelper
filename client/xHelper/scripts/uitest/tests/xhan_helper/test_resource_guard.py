"""资源保护纯逻辑：采样解析/进程树 RSS、档位迟滞、准入 fit/降 slot/profile 估值、磁盘与 load 阻塞。"""

from __future__ import annotations

import plistlib
import subprocess
from types import SimpleNamespace

import pytest

from uitest.drivers import resource_guard as rg


pytestmark = pytest.mark.no_app


def sample(*, mem=40.0, swap=0.0, load=0.5, cores=8, disk=40.0, total=8192):
    return rg.SystemSample(mem_free_pct=mem, swapout_rate=swap, load1=load,
                           cores=cores, disk_free_gb=disk, total_ram_mb=total)


def guard_with(config=None, *, clock=None, enabled=True):
    guard = rg.ResourceGuard(config, enabled=enabled,
                             sampler=SimpleNamespace(), clock=clock or (lambda: 0.0),
                             log=lambda _msg: None)
    guard.sampler = SimpleNamespace(sample=lambda: sample(), process_rss_mb=lambda *a: 0.0)
    return guard


def test_parse_samples_swapout_and_process_tree_rss():
    """解析 memory_pressure/vm_stat/swapout 速率；进程树 + slug App RSS 求和，不含无关进程。"""
    assert rg.parse_memory_pressure(
        "The system has 8589934592 bytes.\nSystem-wide memory free percentage: 39%\n") == 39.0
    assert rg.parse_memory_pressure("foo 12% bar") == 12.0
    assert rg.parse_memory_pressure("no percentage") is None
    assert rg.parse_vm_stat_swapouts("Pageins: 1.\nSwapouts: 6708983.\n") == 6708983
    assert rg.parse_vm_stat_swapouts("foo") is None
    assert rg.swapout_rate(100, 10.0, 300, 12.0) == 100.0
    assert rg.swapout_rate(None, 10.0, 300, 12.0) == 0.0
    assert rg.swapout_rate(300, 10.0, 100, 12.0) == 0.0

    ps_text = "\n".join([
        " 100     1   100  500000 /bin/bash /w/fake_runner.sh --fast",
        " 101   100   100  200000 python3 -m uitest.drivers.coordinator --fast",
        " 102   101   101  300000 python3 -m pytest tests",
        " 200     1   200  400000 /Applications/Test.app --test-instance slot-0",
        " 300     1   300  700000 /Applications/Other.app --test-instance other",
        " 400     1   400  900000 unrelated",
    ])
    # pgid=100 → 100/101 + descendant 102(300MB) = 1000MB? rss KB: 500000+200000+300000 = 1000000KB
    # slug slot-0 → 200 (400000KB)；other/unrelated 不计。
    total = rg.sum_rss_mb(ps_text, 100, ["slot-0"])
    assert total == pytest.approx((500000 + 200000 + 300000 + 400000) / 1024.0)


def test_system_sampler_uses_lc_all_c_and_degrades_on_failure(monkeypatch):
    """采样子进程显式 LC_ALL=C；命令失败返回未知指标并打 warning。"""
    captured_envs: list[dict] = []

    def fake_run(cmd, capture_output=False, text=False, timeout=None, env=None):
        captured_envs.append(dict(env or {}))
        if cmd[0] == "memory_pressure":
            return subprocess.CompletedProcess(cmd, 0, "System-wide memory free percentage: 33%\n", "")
        if cmd[0] == "vm_stat":
            return subprocess.CompletedProcess(cmd, 0, "Swapouts: 10.\n", "")
        if cmd[0] == "sysctl" and cmd[1] == "-n" and cmd[2] == "hw.memsize":
            return subprocess.CompletedProcess(cmd, 0, str(8 * 1024 ** 3) + "\n", "")
        if cmd[0] == "sysctl":
            return subprocess.CompletedProcess(cmd, 0, "8\n", "")
        if cmd[0] == "ps":
            return subprocess.CompletedProcess(cmd, 0, " 1 1 1 1024 cmd\n", "")
        raise AssertionError(cmd)

    monkeypatch.setattr(rg.subprocess, "run", fake_run)
    sampler = rg.SystemSampler(log=lambda _m: None)
    first = sampler.sample(now=10.0)
    second = sampler.sample(now=12.0)
    assert first.mem_free_pct == 33.0 and first.total_ram_mb == 8192 and first.cores == 8
    assert captured_envs and all(env.get("LC_ALL") == "C" for env in captured_envs)
    assert sampler.process_rss_mb(1, []) == 1.0

    def failing_run(cmd, **kwargs):
        return subprocess.CompletedProcess(cmd, 1, "", "nope")

    warnings: list[str] = []
    broken = rg.SystemSampler(run_fn=failing_run, log=warnings.append).sample()
    assert broken.mem_free_pct is None and broken.swapout_rate is None
    assert warnings, "失败要记录 warning，不能静默"


def test_validate_resource_guard_defaults_unknown_and_errors():
    """缺 key 补默认、未知 key warning、非法范围/类型报错、mode_templates 补全。"""
    cfg, warnings, errors = rg.validate_resource_guard({"mem_green_pct": 30, "foo": 1})
    assert not errors
    assert cfg["mem_green_pct"] == 30 and cfg["mem_red_pct"] == 15
    assert warnings and "foo" in warnings[0]
    assert set(cfg["mode_templates"]) == {"safe", "fast", "targeted", "ship", "regress", "intrusive", "deep"}
    assert cfg["mode_templates"]["targeted"]["slots"] == 1
    _, _, errors = rg.validate_resource_guard({"mem_green_pct": 10})
    assert any("mem_green_pct > mem_red_pct" in e for e in errors)
    _, _, errors = rg.validate_resource_guard({"max_attempts": 0})
    assert any("max_attempts" in e for e in errors)
    _, _, errors = rg.validate_resource_guard({"mode_templates": {"fast": {"slots": 0}}})
    assert any("slots" in e for e in errors)
    _, _, errors = rg.validate_resource_guard({"sample_interval": 0})
    assert errors


def test_level_yellow_red_sustained_extreme_and_hysteresis():
    """yellow → 单次低内存仍 yellow；连续 2 次才 red；极端单次立即 red；恢复需连续 3 次 green。"""
    guard = guard_with()
    assert guard.observe(sample(mem=40)) == "green"
    assert guard.observe(sample(mem=20)) == "yellow"
    assert guard.observe(sample(mem=14)) == "yellow"
    assert guard.observe(sample(mem=14)) == "red"
    assert guard.observe(sample(mem=40)) == "red"
    assert guard.observe(sample(mem=40)) == "red"
    assert guard.observe(sample(mem=40)) == "green"
    # 极端单次：从 green 直接 red
    assert guard.observe(sample(mem=7)) == "red"
    assert guard.observe(sample(mem=50)) == "red"
    assert guard.observe(sample(mem=50)) == "red"
    assert guard.observe(sample(mem=50)) == "green"
    assert guard.observe(sample(swap=301)) == "red"
    assert guard.observe(sample(swap=0)) == "red"
    assert guard.observe(sample(swap=0)) == "red"
    assert guard.observe(sample(swap=0)) == "green"
    assert guard.observe(sample(load=1.0, mem=40, cores=1)) == "yellow"


def test_observe_build_phase_ignores_swapout_but_preempts_on_critical_mem():
    """构建期 swapout 尖峰不算 red；只有 mem_free < 8% 极端内存不足才立即 red。"""
    guard = guard_with()
    assert guard.observe(sample(mem=40, swap=5000), build_phase=True) == "green"
    assert guard.observe(sample(mem=14, swap=5000), build_phase=True) == "yellow"
    assert guard.observe(sample(mem=14, swap=5000), build_phase=True) == "yellow"
    assert guard.observe(sample(mem=7, swap=5000), build_phase=True) == "red"
    # 测试期恢复原规则：swapout 超红线仍立即 red
    normal = guard_with()
    assert normal.observe(sample(mem=40, swap=5000)) == "red"


def test_pressure_reason_reports_trigger_and_samples():
    """抢占/准入原因写明触发阈值与当前 mem/swap/load；构建期只报告内存不足触发。"""
    cfg = rg.DEFAULT_RESOURCE_GUARD
    swap_reason = rg.pressure_reason(sample(mem=31, swap=4415.7, load=8.8), cfg)
    assert "swapout=4415.7/s > 300/s" in swap_reason
    assert "mem_free=31.0%" in swap_reason and "load=8.8/8" in swap_reason
    assert "构建期" not in swap_reason

    build_reason = rg.pressure_reason(sample(mem=7, swap=5000, load=4), cfg,
                                      build_phase=True)
    assert "构建期" in build_reason
    assert "mem_free=7.0% < 8%" in build_reason
    assert "swapout=5000.0/s" in build_reason and "load=4.0/8" in build_reason
    assert "swapout=5000.0/s >" not in build_reason

    guard = guard_with()
    guard.observe(sample(mem=7, swap=0, load=0.5))
    decision = guard.admit({}, "fast", requested_slots=2)
    assert not decision.claimable and decision.reason == "memory"
    assert "mem_free=7.0% < 8%" in decision.summary
    assert "swapout=0.0/s" in decision.summary and "load=0.5/8" in decision.summary


def test_admit_green_yellow_slot_cap_and_memory_fit():
    """green 用请求 slots；yellow 封顶 1；内存不够逐级降 slot，仍不够不 claim 并给数字原因。"""
    guard = guard_with(enabled=True)
    guard.observe(sample(mem=40, total=65536, load=0.1))  # avail 26.2G reserve 13.1G
    decision = guard.admit({}, "fast", requested_slots=2)
    assert decision.claimable and decision.effective_slots == 2
    assert "slots=2" in decision.summary and decision.level == "green"
    assert decision.est_mb == pytest.approx(2200.0)

    guard.observe(sample(mem=24, total=65536, load=0.1))  # yellow
    yellow = guard.admit({}, "fast", requested_slots=2)
    assert yellow.level == "yellow"
    assert yellow.claimable and yellow.effective_slots == 1

    tight = guard_with(enabled=True)
    tight.observe(sample(mem=28, total=8192, load=0.1))  # avail 2.29G reserve 1.6G
    assert tight.admit({}, "fast", requested_slots=2).claimable is False
    # 等系统可用到能塞 1 slot（1550+1638=3188MB≈31.1%? 需要 39%）；40% 时 2 slots 也可以
    tight.observe(sample(mem=40, total=8192, load=0.1))
    one = tight.admit({}, "fast", requested_slots=2)
    assert one.claimable and one.effective_slots == 1
    # mem_hint 抬高估计：hint 很大 → 不认领
    tight.observe(sample(mem=80, total=8192, load=0.1))
    hinted = tight.admit({"mem_hint_mb": 12000}, "fast", requested_slots=1)
    assert hinted.claimable is False and hinted.reason == "memory"
    disabled = guard_with(enabled=False).admit({}, "fast", requested_slots=9)
    assert disabled.claimable and disabled.effective_slots == 9


def test_admit_profile_estimate_scaling_and_choice():
    """profile 选取 worktree≥3 → mode≥3；估算取 max(模板, 缩放 p90/recent, hint)。"""
    wt_key = f"app:{rg.worktree_hash('/some/worktree')}:fast"
    profiles = {
        "app:mode:fast": {"samples": 5, "peak_mem_p90_mb": 3000.0, "recent_peak_mb": 1000.0},
        wt_key: {"samples": 2, "peak_mem_p90_mb": 9999.0, "recent_peak_mb": 0.0},
    }
    key, profile = rg.choose_profile(profiles, "app", "/some/worktree", "fast")
    assert key == "app:mode:fast"
    assert profile["samples"] == 5
    profiles[wt_key]["samples"] = 3
    key, profile = rg.choose_profile(profiles, "app", "/some/worktree", "fast")
    assert key == wt_key
    assert rg.choose_profile({}, "app", "/w", "fast") == (None, None)

    guard = guard_with(enabled=True)
    guard.observe(sample(mem=40, total=16384, load=0.1))  # avail 6.55G reserve 3.28G
    # p90=4000 at 2 slots；2 slots est=4000 → need 7.28G > 6.55G；1 slot est=max(1550, 4000*1550/2200=2818)
    decision = guard.admit({}, "fast", requested_slots=2,
                           profile={"peak_mem_p90_mb": 4000.0, "recent_peak_mb": 0.0})
    assert decision.claimable and decision.effective_slots == 1
    assert decision.est_mb == pytest.approx(4000.0 * 1550.0 / 2200.0)
    recent = guard.admit({}, "fast", requested_slots=2,
                         profile={"peak_mem_p90_mb": 0.0, "recent_peak_mb": 5000.0})
    assert recent.claimable is False


def test_admit_blocks_disk_load_block_and_red():
    """磁盘 <15G、load/core≥1.5 持续 30s、red 档位都在认领前阻塞；拒绝原因明确。"""
    clock = SimpleNamespace(now=0.0)
    guard = guard_with(clock=lambda: clock.now)
    guard.observe(sample(disk=10.0, mem=50, load=0.1), now=0.0)
    decision = guard.admit({}, "fast", requested_slots=2)
    assert decision.claimable is False and decision.reason == "disk"

    guard.observe(sample(disk=40.0, mem=50, load=2.0, cores=1), now=0.0)
    assert guard.admit({}, "fast", requested_slots=2).claimable is True
    guard.observe(sample(disk=40.0, mem=50, load=2.0, cores=1), now=29.0)
    assert guard.admit({}, "fast", requested_slots=2).claimable is True
    guard.observe(sample(disk=40.0, mem=50, load=2.0, cores=1), now=30.0)
    assert guard.admit({}, "fast", requested_slots=2).reason == "load"
    guard.observe(sample(disk=40.0, mem=50, load=0.1), now=31.0)
    assert guard.admit({}, "fast", requested_slots=2).claimable is True

    guard.observe(sample(mem=7, disk=40, load=0.1), now=32.0)
    decision = guard.admit({}, "fast", requested_slots=2)
    assert decision.claimable is False and decision.reason == "memory"


def test_admit_unknown_metrics_passes_with_flag():
    """全部指标读不到：按 green 放行但 decision.unknown=True（daemon 写 load_unknown 事件）。"""
    guard = guard_with(enabled=True)
    unknown = rg.SystemSample()
    guard.observe(unknown)
    decision = guard.admit({}, "fast", requested_slots=2)
    assert decision.claimable and decision.effective_slots == 2
    assert decision.unknown is True
    assert guard.metrics_unknown is True


def test_screen_is_locked_parses_ioreg_plist(monkeypatch):
    """屏幕锁定检查解析 IOConsoleUsers.CGSSessionScreenIsLocked。"""
    def locked_output(cmd, timeout=5):
        return plistlib.dumps({"IOConsoleUsers": [{"CGSSessionScreenIsLocked": True}]})

    monkeypatch.setattr(rg.subprocess, "check_output", locked_output)
    assert rg.screen_is_locked() is True

    def unlocked_output(cmd, timeout=5):
        return plistlib.dumps({"IOConsoleUsers": [{"CGSSessionScreenIsLocked": False}]})

    monkeypatch.setattr(rg.subprocess, "check_output", unlocked_output)
    assert rg.screen_is_locked() is False
