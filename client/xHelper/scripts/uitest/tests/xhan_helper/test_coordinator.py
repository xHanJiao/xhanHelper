"""并行门纯逻辑：分片、覆盖、重跑合并、JUnit 往返、配置覆盖顺序。

不启动 App、不跑 xcodebuild；真正的并发/克隆由 coordinator 冒烟覆盖。
"""

from __future__ import annotations

import json
import os
import re
import subprocess
import sys
import time
import xml.etree.ElementTree as ET
from pathlib import Path

import pytest

from uitest.drivers import coordinator, inventory, settings
from uitest.drivers.report import parse_junit
from uitest.targets.xhan_helper import adapter


pytestmark = pytest.mark.no_app


def test_base_slug_is_stable_and_valid():
    """基准 app 的 slug 按 worktree 固定：源码不变时不再每次换 bundle id 重签。"""
    slug = coordinator.base_slug_for(Path("/tmp/wt-a"))
    assert slug == coordinator.base_slug_for(Path("/tmp/wt-a"))
    assert slug != coordinator.base_slug_for(Path("/tmp/wt-b"))
    assert re.fullmatch(r"[a-z0-9][a-z0-9-]{0,19}", slug), slug


def test_split_by_file_keeps_files_whole_and_balances():
    """按文件整组切分片：不拆模块、顺序不变、两边条数接近。"""
    nodeids = [
        "tests/a.py::a1", "tests/a.py::a2", "tests/a.py::a3",
        "tests/b.py::b1", "tests/b.py::b2",
        "tests/c.py::c1",
    ]
    shards = coordinator.split_by_file(nodeids, 2)
    assert [len(shard) for shard in shards] == [3, 3]
    for shard in shards:
        files = {nodeid.split("::")[0] for nodeid in shard}
        for file in files:
            whole = [nodeid for nodeid in nodeids if nodeid.startswith(file + "::")]
            assert all(nodeid in shard for nodeid in whole), f"{file} 被拆开了"
    assert sorted(n for s in shards for n in s) == sorted(nodeids)


def test_split_by_file_uses_history_weights():
    """有历史耗时时按耗时配平：重的文件单独占一个 slot，不和轻文件挤在一起。"""
    nodeids = [
        "tests/heavy.py::h1", "tests/heavy.py::h2",
        "tests/light.py::l1", "tests/light.py::l2",
    ]
    weights = {
        "tests/heavy.py::h1": 50.0, "tests/heavy.py::h2": 50.0,
        "tests/light.py::l1": 1.0, "tests/light.py::l2": 1.0,
    }
    shards = coordinator.split_by_file(nodeids, 2, weights)
    assert [len(shard) for shard in shards] == [2, 2]
    heavy = next(shard for shard in shards if "tests/heavy.py::h1" in shard)
    assert all("heavy" in nodeid for nodeid in heavy)


def test_make_plan_covers_ship_and_regress():
    """ship 排 safe + intrusive + no_app_safe；regress 加 API journeys、no_app_all 与 meta，不重不漏。"""
    safe = ["tests/a.py::a1", "tests/a.py::a2"]
    intrusive = ["tests/b.py::b1"]
    regress_ui = ["tests/c.py::c1"]
    api = ["tests/d.py::d1"]
    meta = ["tests/e.py::e1"]
    no_app_all = ["tests/g.py::g1", "tests/g.py::g2"]
    no_app_safe = ["tests/g.py::g1"]
    all_nodeids = safe + intrusive + regress_ui + api + meta + no_app_all

    ship = coordinator.make_plan(
        "ship", safe, intrusive, regress_ui, api, meta, 2, all_nodeids,
        no_app_all=no_app_all, no_app_safe=no_app_safe,
    )
    assert {n for s in ship["app_shards"] for n in s} == set(safe)
    assert ship["exclusive"] == intrusive
    assert ship["api"] == no_app_safe and ship["meta"] == []

    regress = coordinator.make_plan(
        "regress", safe, intrusive, regress_ui, api, meta, 2, all_nodeids,
        no_app_all=no_app_all, no_app_safe=no_app_safe,
    )
    got = set(regress["exclusive"]) | set(regress["api"]) | set(regress["meta"])
    for shard in regress["app_shards"]:
        got |= set(shard)
    assert got == set(all_nodeids)
    assert regress["exclusive"] == intrusive
    assert regress["api"] == api + no_app_all
    assert regress["meta"] == meta


def test_make_plan_safe_routes_no_app_safe_to_api_worker():
    """safe 档把 no_app_safe 放 api worker，不占 App shard；meta 不跑。"""
    safe = ["tests/a.py::a1"]
    no_app_safe = ["tests/g.py::g1"]
    all_nodeids = safe + no_app_safe
    plan = coordinator.make_plan(
        "safe", safe, [], [], [], [], 1, all_nodeids, no_app_safe=no_app_safe,
    )
    assert plan["app_shards"] == [safe]
    assert plan["api"] == no_app_safe and plan["meta"] == [] and plan["exclusive"] == []


def test_make_plan_fast_covers_non_intrusive_non_slow():
    """fast 跑所有非侵入、非 slow 用例（含 no_app）；侵入与 slow 留给夜间/完整回归。"""
    safe = ["tests/a.py::a1", "tests/a.py::a2"]
    intrusive = ["tests/b.py::b1"]
    slow = ["tests/f.py::f1", "tests/g.py::g2"]
    regress_ui = ["tests/c.py::c1"]
    api = ["tests/d.py::d1"]
    meta = ["tests/e.py::e1"]
    no_app_all = ["tests/g.py::g1", "tests/g.py::g2"]
    no_app_safe = ["tests/g.py::g1"]
    all_nodeids = safe + intrusive + slow + regress_ui + api + meta + ["tests/g.py::g1"]

    plan = coordinator.make_plan(
        "fast", safe, intrusive, regress_ui, api, meta, 3, all_nodeids,
        slow=slow, no_app_all=no_app_all, no_app_safe=no_app_safe,
    )
    got = set(plan["api"]) | set(plan["meta"])
    for shard in plan["app_shards"]:
        got |= set(shard)
    assert got == set(all_nodeids) - set(intrusive) - set(slow)
    assert plan["exclusive"] == []
    assert plan["api"] == api + ["tests/g.py::g1"]
    assert plan["meta"] == meta


def test_make_plan_deep_covers_intrusive_and_slow():
    """deep 把 fast 不跑的侵入与 slow 合成一个独占作业，重叠项只跑一次。"""
    intrusive = ["tests/b.py::b1", "tests/f.py::f1"]
    slow = ["tests/f.py::f1", "tests/f.py::f2"]
    plan = coordinator.make_plan(
        "deep", [], intrusive, [], [], [], 1, intrusive + slow, slow=slow)
    assert plan["app_shards"] == []
    assert plan["exclusive"] == ["tests/b.py::b1", "tests/f.py::f1", "tests/f.py::f2"]
    assert plan["api"] == [] and plan["meta"] == []


def test_make_plan_intrusive_only():
    """intrusive 档只产一个独占作业，不切安全分片、不带 API。"""
    intrusive = ["tests/b.py::b1", "tests/b.py::b2"]
    plan = coordinator.make_plan(
        "intrusive", [], intrusive, [], [], [], 1, intrusive)
    assert plan["app_shards"] == []
    assert plan["exclusive"] == intrusive
    assert plan["api"] == [] and plan["meta"] == []


def test_make_plan_fast_rejects_missing_case():
    """fast 少排一条非侵入用例也必须报错，不能悄悄漏测。"""
    safe = ["tests/a.py::a1"]
    all_nodeids = safe + ["tests/c.py::c1"]
    with pytest.raises(ValueError, match="作业包没有覆盖全集"):
        coordinator.make_plan("fast", safe, [], [], [], [], 2, all_nodeids)


def test_make_target_plan_splits_ui_api_meta():
    """targeted 计划：优先级 meta > API_FILES > no_app > UI；no_app 走 api worker，不做全集覆盖断言。"""
    meta_id = "tests/xhan_helper/test_manifest.py::test_suite_inventory"
    journey = "tests/xhan_helper/test_agent_journeys.py::j1"
    no_app = "tests/xhan_helper/test_nightly.py::test_x"
    nodeids = [
        "tests/xhan_helper/test_a.py::t1",
        "tests/xhan_helper/test_b.py::t2",
        journey,
        meta_id,
        no_app,
    ]
    plan = coordinator.make_target_plan(
        nodeids, api_files={"test_agent_journeys.py"},
        meta_ids={meta_id},
        no_app_ids={no_app, meta_id, journey},
    )
    assert plan["app_shards"] == [["tests/xhan_helper/test_a.py::t1",
                                   "tests/xhan_helper/test_b.py::t2"]]
    assert plan["api"] == [journey, no_app]
    assert plan["meta"] == [meta_id]
    assert plan["exclusive"] == []


def test_collect_classes_keeps_no_app_out_of_regress_ui_and_api_wins_intersection(monkeypatch):
    """no_app 不进 regress_ui；同时是 API_FILES 的节点只归 api，不重复进 no_app。"""
    journey = "tests/xhan_helper/test_agent_journeys.py::j1"
    meta = "tests/xhan_helper/test_manifest.py::test_suite_inventory"
    ui = "tests/xhan_helper/test_ui.py::u1"
    session_api = "tests/xhan_helper/test_session.py::test_private_image_not_exposed_by_public_url"
    noapp = "tests/xhan_helper/test_nightly.py::test_x"

    def fake_collect(tests_dir, markexpr=None):
        return {
            None: [ui, journey, meta, session_api, noapp],
            "intrusive": [],
            "intrusive and not regress": [],
            "regress and not intrusive": [journey, ui, meta, session_api],
            "no_app": [journey, noapp, meta, session_api],
            "no_app and not regress": [journey, noapp],
            "not regress and not intrusive and not no_app": [],
        }[markexpr]

    monkeypatch.setattr(coordinator.inventory, "collect", fake_collect)
    safe, intrusive, regress_ui, api, metas, no_app_all, no_app_safe = \
        coordinator.collect_classes("regress")

    assert safe == [] and intrusive == []
    assert api == [journey] and metas == [meta]
    assert no_app_all == [noapp, session_api]
    assert no_app_safe == [noapp]
    assert regress_ui == [ui]


def test_default_test_timeout_by_mode():
    """regress/deep/targeted/ship/intrusive 默认 300s；safe/fast 180s；显式 env 优先。"""
    for mode in ("regress", "deep", "targeted", "ship", "intrusive"):
        env = {}
        coordinator.apply_test_timeout(env, mode)
        assert env["XHAN_UITEST_TEST_TIMEOUT"] == "300", mode
    for mode in ("safe", "fast"):
        env = {}
        coordinator.apply_test_timeout(env, mode)
        assert env["XHAN_UITEST_TEST_TIMEOUT"] == "180", mode
    env = {"XHAN_UITEST_TEST_TIMEOUT": "42"}
    coordinator.apply_test_timeout(env, "regress")
    assert env["XHAN_UITEST_TEST_TIMEOUT"] == "42"


def test_inventory_new_nodeids_and_only_validation(tmp_path):
    """--new 相对 main merge-base 的基线 suite.json 取新增；--only 校验当前收集集合。"""
    repo = tmp_path / "repo"
    repo.mkdir()
    subprocess.run(["git", "init", "-q", "-b", "main"], cwd=repo, check=True)
    subprocess.run(["git", "-C", str(repo), "config", "user.email", "t@example.com"], check=True)
    subprocess.run(["git", "-C", str(repo), "config", "user.name", "tester"], check=True)
    suite = repo / "suite.json"
    suite.write_text(json.dumps(["tests/xhan_helper/a.py::a"]))
    subprocess.run(["git", "-C", str(repo), "add", "suite.json"], check=True)
    subprocess.run(["git", "-C", str(repo), "commit", "-q", "-m", "base"], check=True)
    suite.write_text(json.dumps(["tests/xhan_helper/a.py::a", "tests/xhan_helper/b.py::b"]))
    new, base = inventory.new_nodeids(
        repo, ["tests/xhan_helper/a.py::a", "tests/xhan_helper/b.py::b",
               "tests/xhan_helper/c.py::c"], base_ref="main", baseline_rel="suite.json",
    )
    assert new == ["tests/xhan_helper/b.py::b", "tests/xhan_helper/c.py::c"]
    assert len(base) == 40
    with pytest.raises(ValueError, match="merge-base|失败"):
        inventory.new_nodeids(repo, ["tests/xhan_helper/a.py::a"], base_ref="no-such-ref",
                              baseline_rel="suite.json")
    with pytest.raises(ValueError, match="不是合法的 git ref"):
        inventory.new_nodeids(repo, ["tests/xhan_helper/a.py::a"], base_ref="--octopus",
                              baseline_rel="suite.json")
    assert inventory.only_nodeids(
        ["tests/xhan_helper/a.py::a", "tests/xhan_helper/a.py::a"],
        ["tests/xhan_helper/a.py::a", "tests/xhan_helper/b.py::b"]) == ["tests/xhan_helper/a.py::a"]
    with pytest.raises(ValueError, match="不在当前收集结果"):
        inventory.only_nodeids(["tests/xhan_helper/missing.py::x"], ["tests/xhan_helper/a.py::a"])


def test_targeted_arg_validation_rejects_bad_combo():
    """--new/--only/--base/--slots 只允许与 --targeted 正确搭配；plan-only 目标解析成功/失败分支。"""
    env = {**os.environ, "PYTHONPATH": str(coordinator.UITEST_DIR.parent)}
    for args in (["--targeted"], ["--targeted", "--new", "--only", "tests/xhan_helper/a.py::a"],
                 ["--new"], ["--base", "main"],
                 ["--targeted", "--new", "--base=--octopus"],
                 ["--targeted", "--new", "--slots", "2"]):
        proc = subprocess.run(
            [sys.executable, "-m", "uitest.drivers.coordinator", *args],
            cwd=str(coordinator.UITEST_DIR), env=env,
            capture_output=True, text=True, timeout=20,
        )
        assert proc.returncode == 2, (args, proc.stderr)
    nodeid = "tests/xhan_helper/test_bills.py::test_bills_search_filters_and_clears"
    ok = subprocess.run(
        [sys.executable, "-m", "uitest.drivers.coordinator", "--targeted",
         "--only", nodeid, "--plan-only"],
        cwd=str(coordinator.UITEST_DIR), env=env,
        capture_output=True, text=True, timeout=60,
    )
    assert ok.returncode == 0, ok.stderr
    assert "子集门 targeted：1 条" in ok.stdout and nodeid in ok.stdout
    assert "targeted-0" in ok.stdout
    missing = subprocess.run(
        [sys.executable, "-m", "uitest.drivers.coordinator", "--targeted",
         "--only", "tests/xhan_helper/test_bills.py::test_missing", "--plan-only"],
        cwd=str(coordinator.UITEST_DIR), env=env,
        capture_output=True, text=True, timeout=60,
    )
    assert missing.returncode == 3 and "不在当前收集结果" in missing.stderr
    bad_base = subprocess.run(
        [sys.executable, "-m", "uitest.drivers.coordinator", "--targeted",
         "--new", "--base", "no-such-ref", "--plan-only"],
        cwd=str(coordinator.UITEST_DIR), env=env,
        capture_output=True, text=True, timeout=60,
    )
    assert bad_base.returncode == 3 and "git merge-base" in bad_base.stderr


def test_targeted_main_manifest_and_env(tmp_path, monkeypatch):
    """coordinator main targeted：plan.json 记录选中数与 select，worker env 带 XHAN_UITEST_TARGETED=1。"""
    nodeid = "tests/xhan_helper/test_a.py::test_one"
    out = tmp_path / "out"
    seen_env = {}

    def fake_run_build(mode, base_slug, build_out, env):
        assert mode == "targeted"
        seen_env.update(env)
        build_out.mkdir(parents=True, exist_ok=True)
        log = build_out / "build.log"
        log.write_text("ok", encoding="utf-8")
        return 0, 0.1, log

    def fake_base_app(slug):
        app = tmp_path / "app"
        app.mkdir(exist_ok=True)
        return app, {"worktree": "test"}

    def fake_aggregate(results, build_rc, build_seconds, build_log, build_out,
                       run_dir, run_id, base_meta, env, mode_name=None):
        assert mode_name == "targeted"
        report = run_dir / "report.html"
        report.write_text("<html></html>", encoding="utf-8")
        return report, 0

    monkeypatch.setenv("XHAN_UITEST_QUEUE_JOB", "job-test")
    # 绝不能清真实分支工作区 tmp（队列里它同时是当前 pytest 的 TMPDIR 根）。
    monkeypatch.setattr(coordinator, "ROOT", tmp_path)
    monkeypatch.setattr(coordinator, "collect_all", lambda: [nodeid])
    monkeypatch.setattr(coordinator, "run_build", fake_run_build)
    monkeypatch.setattr(coordinator, "_base_app", fake_base_app)
    monkeypatch.setattr(coordinator, "provision", lambda *args, **kwargs: {})
    monkeypatch.setattr(coordinator, "run_pool", lambda *args, **kwargs: [])
    monkeypatch.setattr(coordinator, "aggregate", fake_aggregate)
    monkeypatch.setattr(coordinator, "cleanup", lambda *args, **kwargs: None)
    seen_retry = []

    def fake_load(cli_slots=None, cli_retry=None, mode=None, **kwargs):
        seen_retry.append((cli_retry, mode))
        return coordinator.settings_mod.resolve({}, {}, {}, cli_slots, cli_retry, mode=mode)

    monkeypatch.setattr(coordinator.settings_mod, "load", fake_load)
    monkeypatch.setattr(sys, "argv", [
        "coordinator", "--targeted", "--only", nodeid, "--out-root", str(out),
    ])
    assert coordinator.main() == 0
    assert seen_retry == [(None, "targeted")], "定向入口要把 mode=targeted 交给 settings 解析默认 retry"
    assert (tmp_path / ".opencode/uitest/tmp").is_dir(), "应只重置隔离的 ROOT 临时目录"
    assert seen_env.get("XHAN_UITEST_TARGETED") == "1"
    assert seen_env.get("XHAN_UITEST_TEST_TIMEOUT") == "300"
    run_dirs = list(out.glob("*-parallel"))
    assert len(run_dirs) == 1
    plan = json.loads((run_dirs[0] / "plan.json").read_text(encoding="utf-8"))
    assert plan["mode"] == "targeted"
    assert plan["nodeids"] == 1 and plan["safe_cases"] == 1
    assert plan["select"] == {"kind": "only", "nodeids": [nodeid]}


def test_app_build_fingerprint_covers_app_inputs_only(tmp_path):
    """指纹只跟 App 构建输入走：新增/修改源码与 CEF 版本会变，Tests 改动不影响。"""
    def write(rel: str, text: str) -> None:
        path = tmp_path / rel
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text, encoding="utf-8")

    write("client/xHelper/xHelper/Shared/A.swift", "a")
    write("client/xHelper/CEF_VERSION", "v1")
    write("tests/xhan_helper/test_a.py", "old")
    base = coordinator.app_build_fingerprint(tmp_path)
    assert coordinator.app_build_fingerprint(tmp_path) == base

    write("tests/xhan_helper/test_a.py", "changed")
    assert coordinator.app_build_fingerprint(tmp_path) == base, "Tests 改动不该触发重建"

    write("client/xHelper/xHelper/Shared/New.swift", "new")
    added = coordinator.app_build_fingerprint(tmp_path)
    assert added != base, "新增未跟踪 Swift 文件必须失效"

    write("client/xHelper/xHelper/Shared/A.swift", "b")
    edited = coordinator.app_build_fingerprint(tmp_path)
    assert edited != added, "源码改动必须失效"

    write("client/xHelper/scripts/uitest/targets/xhan_helper/build_instance.sh", "echo x")
    assert coordinator.app_build_fingerprint(tmp_path) != edited, "构建脚本改动必须失效"

    write("client/xHelper/CEF_VERSION", "v2")
    assert coordinator.app_build_fingerprint(tmp_path) != edited, "CEF 版本改动必须失效"


def test_run_build_reuses_cached_base_app(tmp_path, monkeypatch):
    """指纹命中跳过 xcodebuild 并复用基准 app；源码变/产物缺失/强制重建才真构建，失败清缓存。"""
    root = tmp_path / "root"
    (root / "client/xHelper/xHelper/Shared").mkdir(parents=True)
    source = root / "client/xHelper/xHelper/Shared/A.swift"
    source.write_text("a", encoding="utf-8")
    subprocess.run(["git", "init", "-q"], cwd=root, check=True)
    subprocess.run(["git", "config", "user.email", "t@example.com"], cwd=root, check=True)
    subprocess.run(["git", "config", "user.name", "t"], cwd=root, check=True)
    subprocess.run(["git", "add", "-A"], cwd=root, check=True)
    subprocess.run(["git", "commit", "-qm", "init"], cwd=root, check=True)
    calls = tmp_path / "calls.log"
    app = tmp_path / "base.app"
    script = tmp_path / "fake_run_uitest.sh"
    script.write_text(
        "#!/bin/bash\n"
        "set -e\n"
        'echo "$*" >> "$XHAN_FAKE_BUILD_CALLS"\n'
        'if [ "${XHAN_FAKE_FAIL:-0}" = 1 ]; then exit 1; fi\n'
        "out=''; slug=''\n"
        "while [ $# -gt 0 ]; do\n"
        '  case "$1" in\n'
        '    --out) out="$2"; shift 2 ;;\n'
        "    -*) shift ;;\n"
        '    *) slug="$1"; shift ;;\n'
        "  esac\n"
        "done\n"
        'mkdir -p "$out"; echo build > "$out/build.log"\n'
        'mkdir -p "$XHAN_FAKE_APP/Contents/MacOS"\n'
        'touch "$XHAN_FAKE_APP/Contents/MacOS/xhanHelper"\n'
        'chmod +x "$XHAN_FAKE_APP/Contents/MacOS/xhanHelper"\n'
        'mkdir -p "$XHAN_FAKE_APP/Contents/Frameworks/Chromium Embedded Framework.framework"\n'
        'touch "$XHAN_FAKE_APP/Contents/Frameworks/Chromium Embedded Framework.framework/Chromium Embedded Framework"\n'
        'chmod +x "$XHAN_FAKE_APP/Contents/Frameworks/Chromium Embedded Framework.framework/Chromium Embedded Framework"\n'
        'mkdir -p "$XHAN_FAKE_APP/Contents/Frameworks/xhanHelper Helper.app/Contents/MacOS"\n'
        'touch "$XHAN_FAKE_APP/Contents/Frameworks/xhanHelper Helper.app/Contents/MacOS/xhanHelper Helper"\n'
        'chmod +x "$XHAN_FAKE_APP/Contents/Frameworks/xhanHelper Helper.app/Contents/MacOS/xhanHelper Helper"\n'
        'python3 - "$XHAN_FAKE_ROOT" "$slug" "$XHAN_FAKE_APP" <<\'PY\'\n'
        "import json, plistlib, sys\n"
        "from pathlib import Path\n"
        "root, slug, app = sys.argv[1:4]\n"
        "app = Path(app)\n"
        "(app / 'Contents/Info.plist').write_bytes(plistlib.dumps(\n"
        "    {'CFBundleIdentifier': 'xhanx.cn.xHelperMac.dev.' + slug}, fmt=plistlib.FMT_XML))\n"
        "path = Path(root) / '.opencode/uitest/instances' / f'{slug}.json'\n"
        "path.parent.mkdir(parents=True, exist_ok=True)\n"
        "path.write_text(json.dumps({'slug': slug, 'worktree': root, 'app': str(app), 'commit': 'old'}), encoding='utf-8')\n"
        "PY\n",
        encoding="utf-8",
    )
    os.chmod(script, 0o755)
    monkeypatch.setattr(coordinator, "ROOT", root)
    monkeypatch.setattr(coordinator, "RUN_UITEST", script)
    env = {**os.environ, "XHAN_FAKE_BUILD_CALLS": str(calls),
           "XHAN_FAKE_ROOT": str(root), "XHAN_FAKE_APP": str(app)}
    slug = "uitest-base-12345678"
    manifest = root / f".opencode/uitest/instances/{slug}.json"

    def count() -> int:
        return len(calls.read_text(encoding="utf-8").splitlines()) if calls.is_file() else 0

    for i in range(2):
        rc, _, log = coordinator.run_build("targeted", slug, tmp_path / f"out{i}", env)
        assert rc == 0
    assert count() == 1, "第二次同指纹应跳过构建"
    assert "指纹命中" in log.read_text(encoding="utf-8")

    # 不碰构建输入的新提交：复用时要把清单 commit 刷成当前 HEAD。
    (root / "docs").mkdir()
    (root / "docs/note.md").write_text("note", encoding="utf-8")
    subprocess.run(["git", "add", "-A"], cwd=root, check=True)
    subprocess.run(["git", "commit", "-qm", "docs"], cwd=root, check=True)
    head = subprocess.check_output(["git", "-C", str(root), "rev-parse", "--short", "HEAD"],
                                   text=True).strip()
    rc, _, _ = coordinator.run_build("targeted", slug, tmp_path / "out-reuse", env)
    assert rc == 0 and count() == 1
    meta = json.loads(manifest.read_text(encoding="utf-8"))
    assert meta["commit"] == head and "reused_at" in meta

    source.write_text("changed", encoding="utf-8")
    rc, _, _ = coordinator.run_build("targeted", slug, tmp_path / "out2", env)
    assert rc == 0 and count() == 2, "源码改动必须重新构建"

    (app / "Contents/MacOS/xhanHelper").unlink()
    rc, _, _ = coordinator.run_build("targeted", slug, tmp_path / "out3", env)
    assert rc == 0 and count() == 3, "基准 app 缺失必须重新构建"

    rc, _, _ = coordinator.run_build("targeted", slug, tmp_path / "out4",
                                     {**env, "XHAN_UITEST_FORCE_BUILD": "1"})
    assert rc == 0 and count() == 4, "XHAN_UITEST_FORCE_BUILD=1 必须重新构建"

    manifest.unlink()
    rc, _, _ = coordinator.run_build("targeted", slug, tmp_path / "out4b", env)
    assert rc == 0 and count() == 5, "实例清单缺失必须重新构建"

    cache = root / coordinator.BASE_BUILD_CACHE
    cache.write_text("{broken", encoding="utf-8")
    rc, _, _ = coordinator.run_build("targeted", slug, tmp_path / "out4c", env)
    assert rc == 0 and count() == 6, "缓存损坏必须重新构建"

    source.write_text("again", encoding="utf-8")
    rc, _, _ = coordinator.run_build("targeted", slug, tmp_path / "out5",
                                     {**env, "XHAN_FAKE_FAIL": "1"})
    assert rc != 0
    assert not cache.exists(), "构建失败不能留旧缓存"
    rc, _, _ = coordinator.run_build("targeted", slug, tmp_path / "out6", env)
    assert rc == 0 and count() == 8

    # 完整门（ship/regress）每次都走真构建 + 代码门，不因缓存命中跳过。
    for mode in ("ship", "regress"):
        rc, _, log = coordinator.run_build(mode, slug, tmp_path / f"out-{mode}", env)
        assert rc == 0
    assert count() == 10
    assert "--ship" in calls.read_text(encoding="utf-8")


def test_reusable_base_app_rejects_bad_manifest_or_bundle(tmp_path):
    """缓存/清单/plist 损坏或不匹配一律按不可复用，不抛异常。"""
    root = tmp_path / "root"
    slug = "uitest-base-12345678"
    app = tmp_path / "base.app"
    (app / "Contents/MacOS").mkdir(parents=True)
    fw_dir = app / "Contents/Frameworks/Chromium Embedded Framework.framework"
    fw_dir.mkdir(parents=True)
    helper_bin = app / "Contents/Frameworks/xhanHelper Helper.app/Contents/MacOS/xhanHelper Helper"
    helper_bin.parent.mkdir(parents=True)
    helper_bin.write_text("x", encoding="utf-8")
    os.chmod(helper_bin, 0o755)
    exe = app / "Contents/MacOS/xhanHelper"
    exe.write_text("x", encoding="utf-8")
    os.chmod(exe, 0o755)
    fw_bin = fw_dir / "Chromium Embedded Framework"
    fw_bin.write_text("x", encoding="utf-8")
    os.chmod(fw_bin, 0o755)
    manifest = root / f".opencode/uitest/instances/{slug}.json"
    manifest.parent.mkdir(parents=True)
    cache = root / coordinator.BASE_BUILD_CACHE
    cache.parent.mkdir(parents=True)
    fp = "fp"
    cache.write_text(json.dumps({"base_slug": slug, "fingerprint": fp}), encoding="utf-8")
    meta = {"slug": slug, "worktree": str(root), "app": str(app)}
    manifest.write_text(json.dumps(meta), encoding="utf-8")

    ok, _, reason = coordinator.reusable_base_app(root, slug, fp)
    assert not ok and reason == "bad-plist"
    import plistlib
    (app / "Contents/Info.plist").write_bytes(b"<plist><dict>")
    ok, _, reason = coordinator.reusable_base_app(root, slug, fp)
    assert not ok and reason == "bad-plist", "损坏 XML 应降级重建而不是抛异常"
    (app / "Contents/Info.plist").write_bytes(plistlib.dumps({"CFBundleIdentifier": "wrong"}))
    ok, _, reason = coordinator.reusable_base_app(root, slug, fp)
    assert not ok and reason == "bundle-id-mismatch"
    (app / "Contents/Info.plist").write_bytes(plistlib.dumps(
        {"CFBundleIdentifier": f"xhanx.cn.xHelperMac.dev.{slug}"}))
    ok, _, reason = coordinator.reusable_base_app(root, slug, fp)
    assert ok and reason == "ok"
    ok, _, reason = coordinator.reusable_base_app(root, "uitest-base-other", fp)
    assert not ok and reason == "slug-changed"
    helper_bin.unlink()
    ok, _, reason = coordinator.reusable_base_app(root, slug, fp)
    assert not ok and reason == "app-incomplete", "缺 Helper 可执行文件不能复用"
    helper_bin.write_text("x", encoding="utf-8")
    os.chmod(helper_bin, 0o755)
    fw_bin.unlink()
    ok, _, reason = coordinator.reusable_base_app(root, slug, fp)
    assert not ok and reason == "app-incomplete", "缺 CEF framework 二进制不能复用"
    fw_bin.write_text("x", encoding="utf-8")
    os.chmod(fw_bin, 0o755)
    manifest.unlink()
    ok, _, reason = coordinator.reusable_base_app(root, slug, fp)
    assert not ok and reason == "no-manifest"
    manifest.write_text("[]", encoding="utf-8")
    ok, _, reason = coordinator.reusable_base_app(root, slug, fp)
    assert not ok and reason == "bad-manifest"
    manifest.write_text(json.dumps(meta), encoding="utf-8")
    meta["worktree"] = "relative/path"
    manifest.write_text(json.dumps(meta), encoding="utf-8")
    ok, _, reason = coordinator.reusable_base_app(root, slug, fp)
    assert not ok and reason == "bad-manifest", "空/相对 worktree 不能落回当前目录"
    meta["worktree"] = "/elsewhere"
    manifest.write_text(json.dumps(meta), encoding="utf-8")
    ok, _, reason = coordinator.reusable_base_app(root, slug, fp)
    assert not ok and reason == "worktree-mismatch"
    meta["worktree"] = str(root)
    manifest.write_text(json.dumps(meta), encoding="utf-8")
    os.chmod(exe, 0o644)
    ok, _, reason = coordinator.reusable_base_app(root, slug, fp)
    assert not ok and reason == "app-missing"


def test_make_plan_rejects_regress_collection_mismatch():
    """regress 的作业包必须等于 pytest 全量收集；不一致直接拒绝开跑。"""
    safe = ["tests/a.py::a1"]
    with pytest.raises(ValueError, match="全量收集不一致"):
        coordinator.make_plan("regress", safe, [], [], [], [], 2, ["tests/a.py::a1", "tests/b.py::b1"])


def test_case_nodeid_roundtrip_shape():
    """JUnit 的 classname + name 能还原成 pytest nodeid（重跑只喂失败项）。"""
    case = {"classname": "tests.xhan_helper.test_x", "name": "test_a[p]"}
    assert coordinator.case_nodeid(case) == "tests/xhan_helper/test_x.py::test_a[p]"


def test_merge_retry_keeps_first_failure_and_marks_flaky():
    """重跑只作附注：首跑失败保留为主结果；重跑通过标 flaky，但仍算失败。"""
    first = [
        {"classname": "c", "name": "pass", "status": "passed", "time": 1, "detail": ""},
        {"classname": "c", "name": "flake", "status": "failed", "time": 1, "detail": "first boom"},
        {"classname": "c", "name": "stays", "status": "failed", "time": 1, "detail": "first bad"},
    ]
    retry = [
        {"classname": "c", "name": "flake", "status": "passed", "time": 2, "detail": ""},
        {"classname": "c", "name": "stays", "status": "failed", "time": 2, "detail": "retry bad"},
        {"classname": "c", "name": "pass", "status": "failed", "time": 2, "detail": "ignored"},
    ]
    merged = coordinator.merge_retry(first, retry)
    by_name = {case["name"]: case for case in merged}
    assert by_name["pass"]["status"] == "passed"
    assert "retry_status" not in by_name["pass"]
    assert by_name["flake"]["status"] == "failed"
    assert by_name["flake"]["flaky"] is True
    assert by_name["flake"]["detail"] == "first boom"
    assert by_name["flake"]["retry_status"] == "passed"
    assert by_name["stays"]["status"] == "failed"
    assert by_name["stays"]["flaky"] is False
    assert by_name["stays"]["detail"] == "first bad"
    assert by_name["stays"]["retry_detail"] == "retry bad"
    # 不改输入 dict：附注只写在副本上
    assert "flaky" not in first[1]


def test_retry_cleans_slug_before_rerun(tmp_path, monkeypatch):
    """重跑前先收掉同 slug 的旧实例；重跑通过仍保持红（flaky 按失败算）。"""
    calls = []
    job = coordinator.Job(
        id="exclusive", kind="ui", slug="uitest-x", nodeids=("t",), out=tmp_path,
    )
    failed = {"classname": "tests.x", "name": "bad", "status": "failed", "time": 1, "detail": "boom"}
    passed = {"classname": "tests.x", "name": "bad", "status": "passed", "time": 1, "detail": ""}

    def fake_run(current, app, env, timeout=None):
        calls.append(("run", current.id))
        return coordinator.JobResult(
            job=current, rc=1 if current.id == "exclusive" else 0, seconds=0,
            cases=[failed if current.id == "exclusive" else passed],
        )

    monkeypatch.setattr(coordinator, "run_job", fake_run)
    monkeypatch.setattr(coordinator.time, "sleep", lambda _: None)
    monkeypatch.setattr(adapter, "cleanup_slug", lambda slug: calls.append(("cleanup", slug)))
    (tmp_path / "cef.log").write_text("PASS cef_check\n", encoding="utf-8")

    result = coordinator.run_with_retry(job, tmp_path / "app", 1, {})
    assert calls == [("run", "exclusive"), ("cleanup", "uitest-x"), ("run", "exclusive-retry")]
    assert result.rc == 1
    assert (result.failed, result.flaky) == (1, 1)
    assert result.cases[0]["status"] == "failed"
    assert result.cases[0]["flaky"] is True


def test_junit_roundtrip_keeps_status_and_detail(tmp_path):
    """合并后的 JUnit 必须能被 report.parse_junit 原样读回（状态 / 详情 / 跳过原因）。"""
    cases = [
        {"classname": "tests.t", "name": "ok", "status": "passed", "time": 0.5, "detail": ""},
        {"classname": "tests.t", "name": "bad", "status": "failed", "time": 1.5, "detail": "trace"},
        {"classname": "tests.t", "name": "skip", "status": "skipped", "time": 0, "detail": "why"},
    ]
    path = tmp_path / "junit.xml"
    coordinator.write_junit(cases, path)
    parsed = {case["name"]: case for case in parse_junit(path)}
    assert parsed["ok"]["status"] == "passed"
    assert parsed["bad"]["status"] == "failed"
    assert "trace" in parsed["bad"]["detail"]
    assert parsed["skip"]["status"] == "skipped"
    assert parsed["skip"]["detail"] == "why"


def test_junit_keeps_flaky_first_failure_and_retry(tmp_path):
    """flaky 在 JUnit 里仍是 failure；第一次详情保留，重跑结果走 system-out。"""
    cases = [
        {
            "classname": "tests.t", "name": "flaky", "status": "failed", "time": 1.0,
            "detail": "first failure",
            "flaky": True, "retry_status": "passed", "retry_detail": "", "retry_time": 2.0,
        },
        {
            "classname": "tests.t", "name": "still-bad", "status": "failed", "time": 1.5,
            "detail": "first bad",
            "flaky": False, "retry_status": "failed", "retry_detail": "retry bad", "retry_time": 3.0,
        },
    ]
    path = tmp_path / "junit.xml"
    coordinator.write_junit(cases, path)
    root = ET.parse(path).getroot()
    nodes = {node.get("name"): node for node in root.iter("testcase")}
    assert nodes["flaky"].get("flaky") == "1"
    assert nodes["flaky"].get("retry_status") == "passed"
    assert nodes["flaky"].find("failure").text == "first failure"
    assert nodes["still-bad"].get("flaky") is None
    assert nodes["still-bad"].find("failure").text == "first bad"
    assert "retry bad" in nodes["still-bad"].findtext("system-out")
    suite = root.find("testsuite")
    assert suite.get("failures") == "2"
    assert suite.get("flaky") == "1"

    parsed = {case["name"]: case for case in parse_junit(path)}
    assert parsed["flaky"]["status"] == "failed"
    assert parsed["flaky"]["flaky"] is True
    assert parsed["flaky"]["retry_status"] == "passed"
    assert parsed["flaky"]["detail"] == "first failure"
    assert parsed["still-bad"]["flaky"] is False
    assert parsed["still-bad"]["retry_status"] == "failed"
    assert parsed["still-bad"]["retry_detail"] == "retry bad"


def test_map_gate_rewrites_logs_relative_to_run_dir(tmp_path):
    """job 自己的 gate 日志改写成 run 级相对路径，且不修改原 dict。"""
    gate = {"key": "dev", "label": "后端", "rc": 0, "seconds": 3, "log": "gate-dev.log"}
    item = coordinator.map_gate(gate, tmp_path / "safe-0", tmp_path, "[safe-0]", "safe-0:")
    assert item["log"] == "safe-0/gate-dev.log"
    assert item["label"] == "[safe-0] 后端"
    assert item["key"] == "safe-0:dev"
    assert gate["log"] == "gate-dev.log"


def test_pkill_cmd_marks_end_of_options():
    """slug 清理的 pattern 以 -- 开头，必须带 `--`，否则 pkill 当选项报错。"""
    assert adapter.pkill_cmd("--test-instance uitest-1") == [
        "pkill", "-f", "--", "--test-instance uitest-1",
    ]


def test_overall_rc_counts_rc1_without_failed_cases():
    """CEF/报告失败只有 rc=1、没有失败用例，门也必须红；环境失败归 3。"""
    assert coordinator.overall_rc([]) == 0
    assert coordinator.overall_rc([0, 0]) == 0
    assert coordinator.overall_rc([0, 1]) == 1
    assert coordinator.overall_rc([0, 3]) == 3
    assert coordinator.overall_rc([1, 3]) == 1


def test_stop_terminates_process_group(tmp_path):
    """异常兜底会终止整个 worker 进程组（连 pytest 子进程），不是只杀外壳。"""
    import subprocess
    import sys

    fh = (tmp_path / "child.log").open("w", encoding="utf-8")
    proc = subprocess.Popen(
        [sys.executable, "-c", "import time; time.sleep(30)"],
        stdout=fh, stderr=subprocess.STDOUT, start_new_session=True,
    )
    coordinator._stop((None, proc, 0, None, fh))
    assert proc.poll() is not None


def test_cef_ok_uses_worker_failure_format(tmp_path):
    """worker 失败写的是 `FAIL: ...`（不含 cef_check）；最后一行不是 PASS 就必须红。"""
    (tmp_path / "cef.log").write_text("PASS cef_check: attach\n", encoding="utf-8")
    assert coordinator.cef_ok(tmp_path)
    (tmp_path / "cef.log").write_text("FAIL: click failed\n", encoding="utf-8")
    assert not coordinator.cef_ok(tmp_path)
    (tmp_path / "cef.log").write_text(
        "PASS cef_check: attach\nFAIL: later step\n", encoding="utf-8"
    )
    assert not coordinator.cef_ok(tmp_path)
    (tmp_path / "cef.log").write_text("PASS cef_check (skipped: no app)\n", encoding="utf-8")
    assert coordinator.cef_ok(tmp_path)
    assert not coordinator.cef_ok(tmp_path / "missing")


def test_env_marks_sharded_only_for_regress_jobs(tmp_path, monkeypatch):
    """分片标记只给 regress 作业；worker TMPDIR 指向分支 tmp，原系统临时根保留给清理。"""
    monkeypatch.setattr(coordinator, "ROOT", tmp_path)
    ws_tmp = coordinator._target_workspace().tmp_dir(tmp_path)
    ws_tmp.mkdir(parents=True)
    base = {"PATH": "/bin", "XHAN_UITEST_GATE_LOCKED": "1", "PYTHONPATH": "/ws",
            "TMPDIR": "/sys/T"}
    regress = coordinator.Job(
        id="api", kind="api", slug="s", nodeids=(), out=tmp_path, regress=True,
    )
    plain = coordinator.Job(
        id="safe-0", kind="ui", slug="s", nodeids=(), out=tmp_path,
    )
    env = coordinator._env(regress, base)
    assert env["XHAN_UITEST_SHARDED"] == "1"
    assert env["XHAN_UITEST_GATE_LOCKED"] == "1"
    assert env["PATH"] == "/bin" and env["PYTHONPATH"].endswith(":/ws")
    assert env["TMPDIR"] == str(ws_tmp)
    assert env["XHAN_UITEST_SYSTEM_TMPDIR"] == "/sys/T"
    plain_env = coordinator._env(plain, base)
    assert "XHAN_UITEST_SHARDED" not in plain_env
    assert plain_env["TMPDIR"] == str(ws_tmp)


def test_settings_precedence_and_retry_zero():
    """配置覆盖顺序 CLI > 环境变量 > local > base；retry=0 合法（关闭重跑）。"""
    assert settings.resolve({"app_slots": 2}, {}, {}).app_slots == 2
    assert settings.resolve({"app_slots": 2}, {}, {}).fast_app_slots == 2
    assert settings.resolve({"app_slots": 2, "fast_app_slots": 3}, {}, {}).fast_app_slots == 3
    assert settings.resolve({"app_slots": 2}, {"app_slots": 3}, {}).app_slots == 3
    assert settings.resolve({"app_slots": 2}, {"app_slots": 3}, {"app_slots": "4"}).app_slots == 4
    assert settings.resolve({"app_slots": 2}, {}, {"fast_app_slots": "4"}).fast_app_slots == 4
    resolved = settings.resolve({"app_slots": 2}, {}, {}, cli_slots=5, cli_retry=0)
    assert (resolved.app_slots, resolved.fast_app_slots, resolved.retry_failed) == (5, 5, 0)
    with pytest.raises(ValueError, match="app_slots"):
        settings.resolve({"app_slots": 0}, {}, {})
    with pytest.raises(ValueError, match="fast_app_slots"):
        settings.resolve({"app_slots": 2, "fast_app_slots": 0}, {}, {})


def test_settings_targeted_retry_default_and_override_order():
    """targeted 默认 retry=0；local/env/CLI 可显式覆盖，正式档位仍吃 uitest.json 的 1。"""
    base = {"retry_failed": 1}
    assert settings.resolve(base, {}, {}).retry_failed == 1
    assert settings.resolve(base, {}, {}, mode="fast").retry_failed == 1
    assert settings.resolve(base, {}, {}, mode="targeted").retry_failed == 0
    assert settings.resolve(base, {"retry_failed": 2}, {}, mode="targeted").retry_failed == 2
    assert settings.resolve(base, {"retry_failed": 2}, {}, mode="fast").retry_failed == 2
    assert settings.resolve(base, {"retry_failed": 2}, {"retry_failed": "1"},
                            mode="targeted").retry_failed == 1
    assert settings.resolve(base, {"retry_failed": 2}, {"retry_failed": "1"},
                            mode="targeted", cli_retry=3).retry_failed == 3
    assert settings.resolve(base, {}, {}, mode="targeted", cli_retry=0).retry_failed == 0


def test_inventory_diff_report_is_bounded():
    """清单 diff 最多列 40 条，余下只报总数（失败信息不刷屏）。"""
    missing = [f"tests/a.py::t{i}" for i in range(60)]
    report = inventory.diff_report(missing, [], limit=40)
    lines = report.splitlines()
    assert len([line for line in lines if line.startswith("  - ")]) == 40
    assert "还有 20 条" in report
    assert "共 60 处差异" in report


def test_inventory_reads_collected_nodeids():
    """collect-only 输出只取 nodeid 行，忽略统计尾行与空行。"""
    stdout = (
        "tests/xhan_helper/test_a.py::test_one\n"
        "tests/xhan_helper/test_a.py::test_two[1]\n"
        "\n"
        "2/2 tests collected in 0.01s\n"
    )
    assert inventory.collected_nodeids(stdout) == [
        "tests/xhan_helper/test_a.py::test_one",
        "tests/xhan_helper/test_a.py::test_two[1]",
    ]


def test_suite_problems_uses_bounded_diff():
    """suite_problems 的失败信息沿用 ≤40 条 diff，不整表打印。"""
    problem = inventory.suite_problems(
        ["tests/a.py::a"], [f"tests/a.py::t{i}" for i in range(50)]
    )
    assert problem and "少了 50 条" in problem
    assert sum(1 for line in problem.splitlines() if line.startswith("  - ")) <= 40


def test_adapter_rejects_bad_slug_before_touching_disk(tmp_path):
    """adapter 在碰磁盘前就拒绝非法 slug（防止写进奇怪的数据根）。"""
    from uitest.targets.xhan_helper import adapter

    with pytest.raises(ValueError, match="非法 slug"):
        adapter.clone_app(tmp_path / "missing.app", "Bad Slug", tmp_path / "slot")


def test_config_files_load_local_override(tmp_path, monkeypatch):
    """uitest.local.json 覆盖 uitest.json；环境变量未设置时不受宿主影响。"""
    monkeypatch.delenv("XHAN_UITEST_APP_SLOTS", raising=False)
    monkeypatch.delenv("XHAN_UITEST_RETRY_FAILED", raising=False)
    base = tmp_path / "uitest.json"
    local = tmp_path / "uitest.local.json"
    base.write_text(json.dumps({"app_slots": 2, "retry_failed": 1}), encoding="utf-8")
    local.write_text(json.dumps({"app_slots": 3}), encoding="utf-8")
    assert settings.load(base_file=base, local_file=local).app_slots == 3


def test_parse_junit_marks_timeout(tmp_path):
    """pytest-timeout 的失败消息单独标 timeout；普通断言失败不能被误标。"""
    path = tmp_path / "junit.xml"
    path.write_text(
        "<?xml version='1.0'?><testsuites><testsuite name='pytest' tests='2'>"
        "<testcase classname='tests.t' name='slow' time='180.0'>"
        "<failure message='Timeout (&gt;180.0s) from pytest-timeout.'>"
        "Timeout (&gt;180.0s) from pytest-timeout.</failure></testcase>"
        "<testcase classname='tests.t' name='boom' time='1.0'>"
        "<failure message='AssertionError: boom'>AssertionError: boom</failure></testcase>"
        "<testcase classname='tests.t' name='setup-timeout' time='180.0'>"
        "<error message='failed on setup with &quot;Failed: Timeout (&gt;180.0s) "
        "from pytest-timeout.&quot;'>"
        "failed on setup with &quot;Failed: Timeout (&gt;180.0s) "
        "from pytest-timeout.&quot;</error></testcase>"
        "</testsuite></testsuites>",
        encoding="utf-8",
    )
    parsed = {case["name"]: case for case in parse_junit(path)}
    assert parsed["slow"]["status"] == "failed"
    assert parsed["slow"]["timeout"] is True
    assert parsed["boom"]["timeout"] is False
    assert parsed["setup-timeout"]["timeout"] is True


def test_pytest_timeout_contract(tmp_path):
    """钉住 pytest-timeout 2.4.0 的失败消息：setup 与 call 都要能识别。"""
    pytest.importorskip("pytest_timeout")
    (tmp_path / "test_slow.py").write_text(
        "import time\n\nimport pytest\n\n\n"
        "@pytest.fixture\n"
        "def slow_setup():\n"
        "    time.sleep(5)\n\n\n"
        "def test_setup_timeout(slow_setup):\n"
        "    pass\n\n\n"
        "def test_call_timeout():\n"
        "    time.sleep(5)\n",
        encoding="utf-8",
    )
    junit = tmp_path / "junit.xml"
    proc = subprocess.run(
        [sys.executable, "-m", "pytest", str(tmp_path / "test_slow.py"), "-q",
         "-p", "no:cacheprovider", "--timeout=1", "--timeout-method=signal",
         f"--junitxml={junit}"],
        capture_output=True, text=True, timeout=30, cwd=tmp_path,
    )
    assert proc.returncode == 1, proc.stdout + proc.stderr
    cases = {case["name"]: case for case in parse_junit(junit)}
    assert set(cases) == {"test_setup_timeout", "test_call_timeout"}
    for case in cases.values():
        assert case["status"] == "failed"
        assert case["timeout"] is True
        assert "from pytest-timeout" in case["detail"]


def test_timeout_job_is_red_and_not_retried(tmp_path, monkeypatch):
    """作业超时是终态失败：不重跑、不清理重跑现场，门按红算。"""
    job = coordinator.Job(id="safe-0", kind="ui", slug="uitest-x", nodeids=("t",), out=tmp_path)
    calls = []

    def fake_run(current, app, env, timeout=None):
        calls.append(current.id)
        return coordinator.JobResult(job=current, rc=1, seconds=1, timed_out=True)

    monkeypatch.setattr(coordinator, "run_job", fake_run)
    result = coordinator.run_with_retry(job, None, 1, {})
    assert calls == ["safe-0"]
    assert result.timed_out is True
    assert result.rc == 1
    assert coordinator.overall_rc([result.rc]) == 1


def test_env_resolves_real_system_tmpdir_when_tmpdir_missing(tmp_path, monkeypatch):
    """base env 缺 TMPDIR（或 /tmp）时，不把 /tmp 当 X 根，改用 target 解析的真实临时根。"""
    monkeypatch.setattr(coordinator, "ROOT", tmp_path)
    ws_tmp = coordinator._target_workspace().tmp_dir(tmp_path)
    ws_tmp.mkdir(parents=True)
    target_mod = coordinator._target_config()
    monkeypatch.setattr(target_mod, "system_temp_dir", lambda: Path("/real/system/T"))
    job = coordinator.Job(id="safe-0", kind="ui", slug="s", nodeids=(), out=tmp_path)
    for base in ({}, {"TMPDIR": "/tmp"}):
        env = coordinator._env(job, base)
        assert env["TMPDIR"] == str(ws_tmp)
        assert env["XHAN_UITEST_SYSTEM_TMPDIR"] == "/real/system/T"


def test_run_job_uses_worker_env_even_exclusive(tmp_path, monkeypatch):
    """run_job（exclusive / 重跑路径）也必须走 _env：TMPDIR 指向分支 tmp，系统根保留。"""
    monkeypatch.setattr(coordinator, "ROOT", tmp_path)
    ws_tmp = coordinator._target_workspace().tmp_dir(tmp_path)
    ws_tmp.mkdir(parents=True)
    job = coordinator.Job(
        id="exclusive", kind="ui", slug="s", nodeids=(), out=tmp_path / "out", exclusive=True,
    )
    script = (
        "import os; print(os.environ.get('TMPDIR')); "
        "print(os.environ.get('XHAN_UITEST_SYSTEM_TMPDIR'))"
    )
    monkeypatch.setattr(coordinator, "job_command",
                        lambda current, app: [sys.executable, "-c", script])
    result = coordinator.run_job(job, None, {"TMPDIR": "/sys/T"}, timeout=5)
    assert result.rc == 0
    lines = (job.out / "pytest.log").read_text(encoding="utf-8").splitlines()
    assert lines[:2] == [str(ws_tmp), "/sys/T"]


def test_run_job_timeout_kills_process_group(tmp_path, monkeypatch):
    """单作业路径超时：杀掉进程组，rc 记 1，并清理同 slug 残留。"""
    job = coordinator.Job(id="safe-0", kind="ui", slug="uitest-x", nodeids=(), out=tmp_path)
    monkeypatch.setattr(
        coordinator, "job_command",
        lambda current, app: [sys.executable, "-c", "import time; time.sleep(30)"],
    )
    cleaned = []
    monkeypatch.setattr(adapter, "cleanup_slug", lambda slug: cleaned.append(slug))
    result = coordinator.run_job(job, None, {}, timeout=0.3)
    assert result.timed_out is True
    assert result.rc == 1
    assert result.seconds < 10
    assert cleaned == ["uitest-x"]


def test_run_pool_marks_hung_job_timeout(tmp_path, monkeypatch):
    """并行路径同样按 deadline 收掉卡住的作业，报告拿 rc=1 而不是永远等。"""
    job = coordinator.Job(id="safe-0", kind="ui", slug="uitest-x", nodeids=(), out=tmp_path)
    log = tmp_path / "pytest.log"
    fh = log.open("w", encoding="utf-8")
    proc = subprocess.Popen(
        [sys.executable, "-c", "import time; time.sleep(30)"],
        stdout=fh, stderr=subprocess.STDOUT, start_new_session=True,
    )
    monkeypatch.setattr(
        coordinator, "_spawn",
        lambda current, app, env: (current, proc, time.time(), log, fh),
    )
    cleaned = []
    monkeypatch.setattr(adapter, "cleanup_slug", lambda slug: cleaned.append(slug))
    results = coordinator.run_pool([job], {}, 1, 1, {}, job_timeout=0.2)
    assert len(results) == 1
    assert results[0].timed_out is True
    assert results[0].rc == 1
    assert cleaned == ["uitest-x"]


def test_job_timeout_must_be_positive():
    """--job-timeout 0/负数会让作业一开跑就被杀；启动前直接拒绝。"""
    env = {**os.environ, "PYTHONPATH": str(coordinator.UITEST_DIR.parent)}
    proc = subprocess.run(
        [sys.executable, "-m", "uitest.drivers.coordinator", "--fast", "--plan-only",
         "--job-timeout", "0"],
        cwd=coordinator.UITEST_DIR, env=env, capture_output=True, text=True, timeout=30,
    )
    assert proc.returncode == 2
    assert "--job-timeout" in proc.stderr


def test_timeout_case_is_not_retried(tmp_path, monkeypatch):
    """pytest 级 timeout 与作业级一样不重跑：重跑只会再等一轮超时。"""
    job = coordinator.Job(id="safe-0", kind="ui", slug="uitest-x", nodeids=("t",), out=tmp_path)
    timeout_case = {
        "classname": "tests.t", "name": "hung", "status": "failed", "time": 180.0,
        "detail": "Failed: Timeout (>180.0s) from pytest-timeout.", "timeout": True,
    }
    calls = []

    def fake_run(current, app, env, timeout=None):
        calls.append(current.id)
        return coordinator.JobResult(
            job=current, rc=1, seconds=180, cases=[timeout_case],
        )

    monkeypatch.setattr(coordinator, "run_job", fake_run)
    result = coordinator.run_with_retry(job, None, 1, {})
    assert calls == ["safe-0"]
    assert result.retried == 0
    assert coordinator.failed_nodeids(result) == []


def test_queue_job_skips_gate_and_manifest_helpers(tmp_path):
    """队列子进程带 XHAN_UITEST_QUEUE_JOB 时不抢 gate；提前写 slugs.json/plan.json 原子落盘。"""
    assert coordinator.should_acquire_gate({}) is True
    assert coordinator.should_acquire_gate({"XHAN_UITEST_QUEUE_JOB": ""}) is True
    assert coordinator.queue_job_id({"XHAN_UITEST_QUEUE_JOB": "job-1"}) == "job-1"
    assert coordinator.should_acquire_gate({"XHAN_UITEST_QUEUE_JOB": "job-1"}) is False
    jobs = [
        coordinator.Job(id="safe-0", kind="ui", slug="run-safe-0", nodeids=("a",), out=tmp_path),
        coordinator.Job(id="exclusive", kind="ui", slug="run-x", nodeids=("b",), out=tmp_path),
    ]
    plan = {
        "app_shards": [["a", "b"]], "exclusive": ["c"], "api": ["d"],
        "meta": ["e"],
    }
    coordinator.write_run_manifests(
        tmp_path / "run", "uitest-base-12345678", jobs, plan,
        mode_name="ship", slots=2, all_nodeids=["a", "b", "c", "d", "e"])
    slugs = json.loads((tmp_path / "run" / "slugs.json").read_text())
    assert slugs == {"base": ["uitest-base-12345678"], "slots": ["run-safe-0", "run-x"]}
    manifest = json.loads((tmp_path / "run" / "plan.json").read_text())
    assert manifest == {
        "mode": "ship", "slots": 2, "safe_shards": 1, "safe_cases": 2,
        "exclusive_cases": 1, "api_cases": 1, "meta_cases": 1, "nodeids": 5,
    }
    assert not list((tmp_path / "run").glob("*.tmp.*"))


def test_sigterm_handler_exits_143_for_cleanup():
    """SIGTERM 处理器让 coordinator 以 143 退出，finally 里的清理仍能执行。"""
    code = (
        "import os, signal\n"
        "from uitest.drivers import coordinator\n"
        "coordinator.install_sigterm_handler()\n"
        "os.kill(os.getpid(), signal.SIGTERM)\n"
        "raise SystemExit(0)\n"
    )
    env = {**os.environ, "PYTHONPATH": str(coordinator.UITEST_DIR.parent)}
    proc = subprocess.run(
        [sys.executable, "-c", code],
        cwd=coordinator.UITEST_DIR, env=env, capture_output=True, text=True, timeout=20,
    )
    assert proc.returncode == 143
