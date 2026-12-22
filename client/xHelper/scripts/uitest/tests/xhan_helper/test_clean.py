"""磁盘清理与分支预算：实例清理、全局清理保护、TMPDIR 残留与每分支预算。"""

from __future__ import annotations

import json
import os
import subprocess
import sys
import time
from pathlib import Path
from types import SimpleNamespace

import pytest

from uitest.drivers import uitestd
from uitest.targets.xhan_helper import adapter, clean, config, workspace


pytestmark = pytest.mark.no_app


def _touch(path: Path, data: bytes = b"x") -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(data)


def _set_tmp(monkeypatch, tmp_path: Path) -> tuple[Path, Path]:
    tmp = tmp_path / "T"
    tmp.mkdir(exist_ok=True)
    monkeypatch.setenv("TMPDIR", str(tmp))
    monkeypatch.delenv("XHAN_UITEST_SYSTEM_TMPDIR", raising=False)
    return tmp, tmp_path / "X"


def test_cleanup_slug_removes_slug_artifacts_and_keeps_other_bundles(monkeypatch, tmp_path):
    """cleanup_slug 清数据根/日志根/该 slug 的 CEF 克隆与 url_fetcher，不碰生产 App 克隆。"""
    _, x_root = _set_tmp(monkeypatch, tmp_path)
    slug = "uitest-a"
    data = tmp_path / "data"
    log = tmp_path / "log"
    clone = x_root / f"{config.instance_bundle_id(slug)}.code_sign_clone"
    other = x_root / f"{config.instance_bundle_id('uitest-b')}.code_sign_clone"
    prod = x_root / "xhanx.cn.xHelperMac.code_sign_clone"
    url = tmp_path / "T" / f"{config.instance_bundle_id(slug)}.chromium_chrome_url_fetcher_.abcd"
    for path in (data, log, clone, other, prod, url):
        _touch(path / "file")
    calls: list[str] = []
    monkeypatch.setattr(adapter, "_best_effort_pkill", lambda pattern: calls.append(pattern))
    monkeypatch.setattr(adapter, "_wait_slug_gone", lambda s: True)
    monkeypatch.setattr(config, "data_root", lambda s: data)
    monkeypatch.setattr(config, "log_root", lambda s: log)
    monkeypatch.setattr(config, "sign_clone_root", lambda s: clone)
    monkeypatch.setattr(config, "chromium_url_fetcher_roots", lambda s=None: [url] if s else [])

    adapter.cleanup_slug(slug)

    assert not data.exists() and not log.exists()
    assert not clone.exists() and not url.exists()
    assert other.exists() and prod.exists()
    assert calls == [f"--test-instance {slug}( |$)", f"xhanHelper-dev-{slug}/CEF"]


def test_cleanup_slug_uses_system_tmpdir_when_worker_tmpdir_overridden(monkeypatch, tmp_path):
    """worker TMPDIR 指向分支 tmp 时，CEF 克隆仍按 XHAN_UITEST_SYSTEM_TMPDIR 的真实 X 定位并清理。"""
    system_tmp = tmp_path / "system" / "T"
    system_tmp.mkdir(parents=True)
    branch_tmp = tmp_path / "branch-tmp"
    branch_tmp.mkdir()
    monkeypatch.setenv("TMPDIR", str(branch_tmp))
    monkeypatch.setenv("XHAN_UITEST_SYSTEM_TMPDIR", str(system_tmp))
    slug = "uitest-x"
    clone = system_tmp.parent / "X" / f"{config.instance_bundle_id(slug)}.code_sign_clone"
    _touch(clone / "x")
    assert config.sign_clone_base() == system_tmp.parent / "X"
    assert config.sign_clone_root(slug) == clone
    monkeypatch.setattr(adapter, "_best_effort_pkill", lambda pattern: None)
    monkeypatch.setattr(adapter, "_wait_slug_gone", lambda s: True)
    monkeypatch.setattr(config, "data_root", lambda s: tmp_path / "data")
    monkeypatch.setattr(config, "log_root", lambda s: tmp_path / "log")
    adapter.cleanup_slug(slug)
    assert not clone.exists()


def test_slug_has_live_process_direct_and_fail_closed(monkeypatch, capsys):
    """活跃判定：精确匹配 slug 边界；pgrep 异常 fail-closed；非法 slug 抛错。"""
    slug = "uitest-abc"
    calls: list[list[str]] = []

    def fake_run(cmd, **_kwargs):
        calls.append(cmd)
        return SimpleNamespace(returncode=1, stderr="")

    monkeypatch.setattr(adapter.subprocess, "run", fake_run)
    assert adapter.slug_has_live_process(slug) is False
    assert calls[0][-1] == f"--test-instance {slug}( |$)"
    assert calls[1][-1] == f"xhanHelper-dev-{slug}/CEF"

    monkeypatch.setattr(adapter.subprocess, "run",
                        lambda cmd, **_kw: SimpleNamespace(returncode=0, stderr=""))
    assert adapter.slug_has_live_process(slug) is True

    monkeypatch.setattr(adapter.subprocess, "run",
                        lambda cmd, **_kw: SimpleNamespace(returncode=2, stderr="pgrep bad"))
    assert adapter.slug_has_live_process(slug) is True
    assert "pgrep 查询失败" in capsys.readouterr().err
    with pytest.raises(ValueError, match="非法 slug"):
        adapter.slug_has_live_process("Bad Slug")


def test_slug_has_live_process_real_pgrep_exact_slug():
    """真进程命令行带 --test-instance <slug> 时命中；前缀相邻的别的 slug 不误命中。"""
    slug = f"uitest-live-{os.getpid()}"
    proc = subprocess.Popen(
        [sys.executable, "-c", "import time; time.sleep(10)", "--test-instance", slug]
    )
    try:
        assert adapter.slug_has_live_process(slug) is True
        assert adapter.slug_has_live_process(f"{slug}-2") is False
    finally:
        proc.terminate()
        try:
            proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait(timeout=5)


def test_system_temp_dir_ignores_tmp_override_and_uses_getconf(monkeypatch, tmp_path):
    """override/TMPDIR 都是 /tmp 时不落成 /X，改走 getconf 解析真实用户临时根。"""
    real = tmp_path / "real" / "T"
    real.mkdir(parents=True)
    monkeypatch.setenv("TMPDIR", "/tmp")
    monkeypatch.setenv("XHAN_UITEST_SYSTEM_TMPDIR", "/tmp")
    monkeypatch.setattr(config.subprocess, "check_output",
                        lambda *args, **kwargs: str(real) + "/\n")
    assert config.system_temp_dir() == real
    assert config.sign_clone_base() == real.parent / "X"


def test_cleanup_slug_keeps_clone_while_instance_still_live(monkeypatch, tmp_path, capsys):
    """实例进程没退出时保留克隆/临时目录并告警；数据根/日志根仍按原逻辑清。"""
    _, x_root = _set_tmp(monkeypatch, tmp_path)
    slug = "uitest-live"
    data = tmp_path / "data"
    log = tmp_path / "log"
    clone = x_root / f"{config.instance_bundle_id(slug)}.code_sign_clone"
    for path in (data, log, clone):
        _touch(path / "file")
    monkeypatch.setattr(adapter, "_best_effort_pkill", lambda pattern: None)
    monkeypatch.setattr(adapter, "_wait_slug_gone", lambda s: False)
    monkeypatch.setattr(config, "data_root", lambda s: data)
    monkeypatch.setattr(config, "log_root", lambda s: log)
    monkeypatch.setattr(config, "sign_clone_root", lambda s: clone)

    adapter.cleanup_slug(slug)

    assert clone.exists()
    assert not data.exists() and not log.exists()
    assert "仍在运行" in capsys.readouterr().err


def test_clean_keeps_shared_caches_locks_and_prunes_test_artifacts(monkeypatch, tmp_path):
    """默认 clean 保留共享缓存/locks、旧 dev 根与生产克隆，清旧 run/旧多份缓存/TMPDIR/克隆。"""
    tmp, x_root = _set_tmp(monkeypatch, tmp_path)
    home = tmp_path / "home"
    monkeypatch.setenv("HOME", str(home))
    root = tmp_path / "repo"
    reports = workspace.reports_root(root)
    old_run = reports / "20260101-000000-parallel"
    new_run = reports / "20260102-000000-parallel"
    for run in (old_run, new_run):
        _touch(run / "report.html")
    _touch(old_run / "slots" / "x")
    _touch(new_run / "slots" / "x")
    _touch(new_run / "backend-data" / "db.sqlite")
    (reports / "latest").symlink_to(new_run.name)

    legacy_backend = workspace.backend_cache_dir(root) / "abc123" / "xhan-helper"
    _touch(legacy_backend)
    single_bin = workspace.backend_binary(root)
    _touch(single_bin)
    _touch(workspace.backend_key_file(root))
    derived = workspace.derived_data(root) / "Build" / "cache"
    _touch(derived)
    branch_tmp = workspace.tmp_dir(root) / "worker"
    _touch(branch_tmp)

    cache = home / "Library/Caches/xhanHelper-uitest"
    _touch(cache / "SourcePackages" / "checkouts" / "dep")
    _touch(cache / "locks" / "daemon.lock")
    _touch(cache / "settings" / "k")
    cef_cache = home / "Library/Caches/xhanHelper-cef" / "v" / "bin"
    _touch(cef_cache)
    _touch(home / "Library/Application Support/xhanHelper-dev-probe" / "db.sqlite")
    _touch(home / "Library/Logs/xhanHelper-dev-probe" / "backend.log")
    kept_legacy_root = home / "Library/Application Support/xhanHelper-dev" / "CEF" / "cache"
    _touch(kept_legacy_root)

    slug_clone = x_root / f"{config.instance_bundle_id('uitest-old')}.code_sign_clone"
    prod_clone = x_root / "xhanx.cn.xHelperMac.code_sign_clone"
    chrome_clone = x_root / "com.google.Chrome.code_sign_clone"
    for path in (slug_clone, prod_clone, chrome_clone):
        _touch(path / "x")
    _touch(tmp / "peekaboo-see" / "snap")
    _touch(tmp / "xh-cef-fingerprint-probe" / "CEF")
    _touch(tmp / "xh-cef-devtools-probe" / "CEF")
    url_fetcher = tmp / f"{config.instance_bundle_id('uitest-old')}.chromium_chrome_url_fetcher_.x"
    _touch(url_fetcher / "f")
    other_app_tmp = tmp / "com.other.chromium_chrome_url_fetcher_.x"
    _touch(other_app_tmp / "f")

    monkeypatch.setattr(adapter, "slug_has_live_process", lambda slug: False)
    clean.run_clean(root, dry_run=False)

    assert not old_run.exists()
    assert new_run.joinpath("report.html").exists()
    assert not (new_run / "slots").exists()
    assert not (new_run / "backend-data").exists()
    assert (reports / "latest").is_symlink()  # 软链保留
    assert not legacy_backend.parent.exists()
    assert single_bin.exists() and workspace.backend_key_file(root).exists()
    assert derived.exists()
    assert not branch_tmp.parent.exists()
    assert not slug_clone.exists()
    assert prod_clone.exists() and chrome_clone.exists()
    assert not url_fetcher.exists()
    assert other_app_tmp.exists()
    assert not (tmp / "peekaboo-see").exists() and not (tmp / "xh-cef-fingerprint-probe").exists()
    assert cache.joinpath("SourcePackages/checkouts/dep").exists()
    assert cache.joinpath("locks/daemon.lock").exists()
    assert cache.joinpath("settings/k").exists()
    assert cef_cache.exists()
    assert not (home / "Library/Application Support/xhanHelper-dev-probe").exists()
    assert kept_legacy_root.exists()


def test_clean_all_removes_derived_data_and_cef_but_keeps_locks(monkeypatch, tmp_path):
    """--all 额外清 DerivedData 与 CEF 缓存；仍保留共享 SourcePackages 与 daemon locks。"""
    _set_tmp(monkeypatch, tmp_path)
    home = tmp_path / "home"
    monkeypatch.setenv("HOME", str(home))
    root = tmp_path / "repo"
    derived = workspace.derived_data(root) / "Build" / "x"
    _touch(derived)
    cache = home / "Library/Caches/xhanHelper-uitest"
    _touch(cache / "locks" / "daemon.lock")
    _touch(cache / "SourcePackages" / "dep")
    cef_cache = home / "Library/Caches/xhanHelper-cef" / "v" / "bin"
    _touch(cef_cache)
    monkeypatch.setattr(adapter, "slug_has_live_process", lambda slug: False)

    clean.run_clean(root, all_flag=True, dry_run=False)

    assert not derived.exists()
    assert not cef_cache.exists()
    assert cache.joinpath("locks/daemon.lock").exists()
    assert cache.joinpath("SourcePackages/dep").exists()


def test_clean_skips_active_slug_clone_and_respects_runs_only(monkeypatch, tmp_path, capsys):
    """活跃实例的克隆跳过；--runs-only 只裁 run 与旧多份后端缓存。"""
    tmp, x_root = _set_tmp(monkeypatch, tmp_path)
    home = tmp_path / "home"
    monkeypatch.setenv("HOME", str(home))
    root = tmp_path / "repo"
    reports = workspace.reports_root(root)
    old_run = reports / "old"
    new_run = reports / "new"
    for run in (old_run, new_run):
        _touch(run / "report.html")
    live_clone = x_root / f"{config.instance_bundle_id('uitest-live')}.code_sign_clone"
    dead_clone = x_root / f"{config.instance_bundle_id('uitest-dead')}.code_sign_clone"
    for path in (live_clone, dead_clone):
        _touch(path / "x")
    _touch(tmp / "peekaboo-see" / "snap")
    _touch(home / "Library/Application Support/xhanHelper-dev-probe" / "db")
    live_data = home / "Library/Application Support/xhanHelper-dev-uitest-live" / "db"
    dead_data = home / "Library/Application Support/xhanHelper-dev-uitest-dead" / "db"
    _touch(live_data)
    _touch(dead_data)
    legacy = workspace.backend_cache_dir(root) / "oldkey"
    _touch(legacy / "xhan-helper")
    monkeypatch.setattr(adapter, "slug_has_live_process", lambda slug: slug == "uitest-live")

    clean.run_clean(root, runs_only=True, dry_run=False)
    assert not old_run.exists() and new_run.exists()
    assert live_clone.exists() and dead_clone.exists()
    assert (tmp / "peekaboo-see").exists()
    assert (home / "Library/Application Support/xhanHelper-dev-probe").exists()
    assert not legacy.exists()

    clean.run_clean(root, dry_run=False)
    out = capsys.readouterr().out
    assert "skip active test instance uitest-live" in out
    assert live_clone.exists() and not dead_clone.exists()
    assert live_data.exists() and not dead_data.exists()


def test_clean_dry_run_lists_without_deleting(monkeypatch, tmp_path, capsys):
    """clean --dry-run 只打印 [dry-run] 清单，不删克隆/残留。"""
    tmp, x_root = _set_tmp(monkeypatch, tmp_path)
    monkeypatch.setenv("HOME", str(tmp_path / "home"))
    root = tmp_path / "repo"
    clone = x_root / f"{config.instance_bundle_id('uitest-dry')}.code_sign_clone"
    _touch(clone / "x")
    _touch(tmp / "peekaboo-see" / "snap")
    monkeypatch.setattr(clean, "_active", lambda: False)
    monkeypatch.setattr(adapter, "slug_has_live_process", lambda slug: False)

    assert clean.main(["--root", str(root), "--dry-run"]) == 0
    out = capsys.readouterr().out
    assert "[dry-run]" in out and str(clone) in out
    assert clone.exists() and (tmp / "peekaboo-see").exists()


def test_workspace_budget_cleanup_order_and_dry_run(monkeypatch, tmp_path):
    """预算超限按 tmp→旧报告→后端缓存→DerivedData 清；dry-run 只报计划不删。"""
    root = tmp_path / "repo"
    reports = workspace.reports_root(root)
    old_report = reports / "old"
    new_report = reports / "new"
    _touch(old_report / "f", b"x" * 600_000)
    _touch(new_report / "f", b"x" * 100_000)
    _touch(workspace.tmp_dir(root) / "f", b"x" * 600_000)
    _touch(workspace.backend_cache_dir(root) / "xhan-helper", b"x" * 600_000)
    _touch(workspace.derived_data(root) / "f", b"x" * 600_000)

    dry = workspace.enforce_budget(root, dry_run=True, budget_gb=0.001, log=lambda _m: None)
    assert [a["label"] for a in dry["actions"]] == ["临时目录", "旧报告", "后端缓存"]
    assert old_report.exists() and workspace.tmp_dir(root).exists()

    result = workspace.enforce_budget(root, budget_gb=0.001, log=lambda _m: None)
    assert [a["label"] for a in result["actions"]] == ["临时目录", "旧报告", "后端缓存"]
    assert result["ok"] and result["after"]["ok"]
    assert not workspace.tmp_dir(root).exists()
    assert not old_report.exists() and new_report.exists()
    assert not workspace.backend_cache_dir(root).exists()
    assert workspace.derived_data(root).exists()

    # 更小预算：清完可再生项仍超，最后才清 DerivedData。
    again = workspace.enforce_budget(root, budget_gb=0.0001, log=lambda _m: None)
    assert "DerivedData" in [a["label"] for a in again["actions"]]
    assert again["ok"] and not workspace.derived_data(root).exists()


def test_workspace_budget_resolution_and_report(monkeypatch, tmp_path):
    """预算优先级 env > uitest.local.json > uitest.json > 默认 4G；非法值报错。"""
    root = tmp_path / "repo"
    script_dir = root / "client/xHelper/scripts/uitest"
    script_dir.mkdir(parents=True)
    monkeypatch.delenv(workspace.BUDGET_ENV, raising=False)
    assert workspace.resolve_budget_gb(root) == workspace.DEFAULT_BRANCH_BUDGET_GB == 4.0
    (script_dir / "uitest.json").write_text(json.dumps({"branch_budget_gb": 3}), encoding="utf-8")
    assert workspace.resolve_budget_gb(root) == 3.0
    (script_dir / "uitest.local.json").write_text(json.dumps({"branch_budget_gb": 2.5}), encoding="utf-8")
    assert workspace.resolve_budget_gb(root) == 2.5
    monkeypatch.setenv(workspace.BUDGET_ENV, "5")
    assert workspace.resolve_budget_gb(root) == 5.0
    monkeypatch.setenv(workspace.BUDGET_ENV, "0")
    with pytest.raises(ValueError, match="> 0"):
        workspace.resolve_budget_gb(root)

    _touch(workspace.reports_root(root) / "new" / "f", b"x" * 2 * 1024 * 1024)
    report = workspace.usage_report(root, budget_gb=0.01)
    assert report["ok"] and report["used_gb"] > 0
    item_keys = {item["key"] for item in report["items"]}
    assert item_keys == {"derived_data", "backend", "reports", "tmp"}


def test_workspace_latest_link_updates_atomically(tmp_path, capsys):
    """latest 软链指向最新报告目录，连续更新替换旧链接；真实目录不覆盖、告警。"""
    out = tmp_path / "reports"
    first = out / "20260101-000000-parallel"
    second = out / "20260102-000000-parallel"
    first.mkdir(parents=True)
    second.mkdir(parents=True)
    assert workspace.update_latest_link(out, first)
    assert (out / "latest").is_symlink()
    assert (out / "latest").resolve() == first.resolve()
    assert workspace.update_latest_link(out, second)
    assert (out / "latest").resolve() == second.resolve()
    (out / "latest").unlink()
    (out / "latest").mkdir()
    assert workspace.update_latest_link(out, first) is False
    assert "真实目录" in capsys.readouterr().err


def test_run_uitest_pids_parses_and_handles_failures(monkeypatch, capsys):
    """_run_uitest_pids：rc=0 解析数字、rc=1 空集、rc=2 返回 None、非数字 token 跳过并告警。"""
    monkeypatch.setattr(
        clean.subprocess, "run",
        lambda *a, **kw: SimpleNamespace(returncode=0, stdout="111\n222\n", stderr=""),
    )
    assert clean._run_uitest_pids() == {111, 222}
    monkeypatch.setattr(
        clean.subprocess, "run",
        lambda *a, **kw: SimpleNamespace(returncode=1, stdout="", stderr=""),
    )
    assert clean._run_uitest_pids() == set()
    monkeypatch.setattr(
        clean.subprocess, "run",
        lambda *a, **kw: SimpleNamespace(returncode=2, stdout="", stderr="pgrep bad"),
    )
    assert clean._run_uitest_pids() is None
    assert "pgrep bad" in capsys.readouterr().err
    monkeypatch.setattr(
        clean.subprocess, "run",
        lambda *a, **kw: SimpleNamespace(returncode=0, stdout="111 abc 222\n", stderr=""),
    )
    assert clean._run_uitest_pids() == {111, 222}
    assert "abc" in capsys.readouterr().err


def test_clean_skip_if_other_run_defers_prune(monkeypatch, tmp_path, capsys):
    """直接跑收尾：还有别的 run_uitest.sh 存活时跳过裁剪；只剩自己才裁旧报告。"""
    monkeypatch.setenv("HOME", str(tmp_path / "home"))
    root = tmp_path / "repo"
    reports = workspace.reports_root(root)
    old_run = reports / "old"
    new_run = reports / "new"
    for run in (old_run, new_run):
        _touch(run / "report.html")
    os.utime(old_run, (100, 100))
    os.utime(new_run, (200, 200))
    monkeypatch.setattr(clean, "_active", lambda: False)
    monkeypatch.setattr(clean, "_ancestor_pids", lambda: {111})
    monkeypatch.setattr(clean, "_run_uitest_pids", lambda: {111, 222})
    assert clean.main(["--root", str(root), "--runs-only", "--skip-if-other-run"]) == 0
    assert old_run.exists() and "还有其它 run_uitest.sh" in capsys.readouterr().err

    monkeypatch.setattr(clean, "_run_uitest_pids", lambda: {111})
    assert clean.main(["--root", str(root), "--runs-only", "--skip-if-other-run"]) == 0
    assert not old_run.exists() and new_run.exists()


def test_clean_skip_if_other_run_excludes_locks_wrapper_ancestor(tmp_path):
    """真实 locks.py 风格包装父进程（argv 含 run_uitest.sh）不会被差集误当其它实例。

    注意 macOS pgrep 默认已排除当前进程及其祖先进程；另起一个非祖先后台进程保证
    「原始 pgrep 结果」非空，这样无论 pgrep 是否回报祖先，断言都确定成立。
    """
    wrapper = tmp_path / "wrapper.py"
    child_code = (
        "import json, os\n"
        "from uitest.targets.xhan_helper import clean\n"
        "raw = clean._run_uitest_pids() or set()\n"
        "ancestors = clean._ancestor_pids() or set()\n"
        "print(json.dumps({\n"
        "  'raw': sorted(raw), 'ancestors': sorted(ancestors),\n"
        "  'diff': sorted(raw - ancestors - {os.getpid()}),\n"
        "}))\n"
    )
    wrapper.write_text(
        "import subprocess, sys\n"
        f"raise SystemExit(subprocess.call([sys.executable, '-c', {child_code!r}]))\n",
        encoding="utf-8",
    )
    scripts_dir = Path(__file__).resolve().parents[3]
    env = {**os.environ, "PYTHONPATH": str(scripts_dir)}
    # 非祖先的假 run_uitest.sh 进程：确保 pgrep 原始结果里有 PID（不依赖全局进程表）
    sibling = subprocess.Popen(
        [sys.executable, "-c", "import time; time.sleep(10)", "run_uitest.sh"],
        env=env,
    )
    proc = subprocess.Popen(
        [sys.executable, str(wrapper), "run_uitest.sh"],
        env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
    )
    try:
        out, err = proc.communicate(timeout=30)
    finally:
        if proc.poll() is None:
            proc.kill()
            proc.wait(timeout=5)
        sibling.terminate()
        try:
            sibling.wait(timeout=5)
        except subprocess.TimeoutExpired:
            sibling.kill()
            sibling.wait(timeout=5)
    assert proc.returncode == 0, err
    payload = json.loads(out)
    assert sibling.pid in payload["raw"]
    assert sibling.pid not in payload["ancestors"]
    assert proc.pid in payload["ancestors"]
    assert proc.pid not in payload["diff"]
    assert sibling.pid in payload["diff"]


def test_ancestor_pids_failure_returns_none(monkeypatch, capsys):
    """ps 失败或输出非数字：_ancestor_pids 返回 None 并告警（调用方据此保守跳过）。"""
    monkeypatch.setattr(
        clean.subprocess, "run",
        lambda *a, **kw: SimpleNamespace(returncode=1, stdout="", stderr="ps bad"),
    )
    assert clean._ancestor_pids() is None
    assert "查询祖先进程失败" in capsys.readouterr().err
    monkeypatch.setattr(
        clean.subprocess, "run",
        lambda *a, **kw: SimpleNamespace(returncode=0, stdout="not-a-pid\n", stderr=""),
    )
    assert clean._ancestor_pids() is None
    assert "ps 输出无法解析" in capsys.readouterr().err


def test_clean_skip_if_other_run_conservative_on_ancestor_failure(monkeypatch, tmp_path, capsys):
    """祖先查询失败时保守跳过裁剪、保留旧报告并告警。"""
    root = tmp_path / "repo"
    old_run = workspace.reports_root(root) / "old"
    _touch(old_run / "report.html")
    monkeypatch.setattr(clean, "_active", lambda: False)
    monkeypatch.setattr(clean, "_run_uitest_pids", lambda: {111})
    monkeypatch.setattr(clean, "_ancestor_pids", lambda: None)
    assert clean.main(["--root", str(root), "--runs-only", "--skip-if-other-run"]) == 0
    assert old_run.exists()
    assert "无法确认" in capsys.readouterr().err


def test_clean_skip_if_other_run_pgrep_error_is_conservative(monkeypatch, tmp_path, capsys):
    """pgrep 查询失败时保守跳过裁剪并告警，不删任何报告。"""
    root = tmp_path / "repo"
    old_run = workspace.reports_root(root) / "old"
    _touch(old_run / "report.html")
    monkeypatch.setattr(clean, "_active", lambda: False)
    monkeypatch.setattr(clean, "_run_uitest_pids", lambda: None)
    assert clean.main(["--root", str(root), "--runs-only", "--skip-if-other-run"]) == 0
    assert old_run.exists()
    assert "无法确认" in capsys.readouterr().err


def test_enforce_cli_returns_3_when_still_over(monkeypatch, tmp_path, capsys):
    """预算清理完可再生项仍超时，workspace enforce CLI 退出 3 并给出提示。"""
    root = tmp_path / "repo"
    _touch(workspace.reports_root(root) / "only" / "f", b"x" * 200_000)
    monkeypatch.setenv(workspace.BUDGET_ENV, "0.00001")
    assert workspace.main(["enforce", "--root", str(root)]) == 3
    assert "仍超出预算" in capsys.readouterr().err


def test_disk_status_json_reports_worktree_budget(monkeypatch, tmp_path, capsys):
    """uitestd status --disk --json 返回各 worktree 占用、预算与 breakdown。"""
    monkeypatch.setenv("XHAN_UITEST_QUEUE_DIR", str(tmp_path / "missing-state"))
    monkeypatch.delenv(workspace.BUDGET_ENV, raising=False)
    wt = tmp_path / "worktree"
    _touch(workspace.reports_root(wt) / "latest" / "report.html", b"x" * 2048)
    monkeypatch.setattr(uitestd, "_known_worktrees", lambda store: [str(wt)])
    args = SimpleNamespace(json=True, disk=True, job_id=None, history=1)
    assert uitestd.cmd_status(args) == 0
    payload = json.loads(capsys.readouterr().out)
    assert "disk" in payload
    rows = payload["disk"]["worktrees"]
    assert len(rows) == 1
    assert Path(rows[0]["worktree"]).resolve() == wt.resolve()
    assert rows[0]["budget_gb"] == 4.0
    assert rows[0]["ok"] is True
    assert {item["key"] for item in rows[0]["items"]} == {
        "derived_data", "backend", "reports", "tmp"
    }
