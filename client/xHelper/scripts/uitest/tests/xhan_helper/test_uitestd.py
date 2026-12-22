"""uitestd CLI/daemon：submit 校验、config/env/preflight/plist、wait/status/logs/report、调度与服务、fake runner 集成。"""

from __future__ import annotations

import contextlib
import json
import os
import plistlib
import signal
import stat
import subprocess
import sys
import time
import types
from pathlib import Path
from types import SimpleNamespace

import pytest

from uitest.drivers import locks, queue_store, resource_guard, uitestd
from uitest.drivers.queue_store import QueueStore
from uitest.targets.xhan_helper import config as target


pytestmark = pytest.mark.no_app

SCRIPTS_DIR = Path(__file__).resolve().parents[3]
NOW = time.time()


_RUNTIME_ENV_KEYS = (
    "XHAN_INSTANCE_LOCKED", "XHAN_BUILD_LOCKED", "XHAN_KEEP_INSTANCE",
)


def _env(tmp_path, extra=None):
    env = dict(os.environ)
    # 这些测试也会在 B12 队列自己的 job 里跑（fast/safe 分片）：父 job 注入的
    # 队列/实例锁/gate/模式/TMPDIR 标记必须清掉，否则子脚本按父进程状态走分支。
    for key in list(env):
        if key in _RUNTIME_ENV_KEYS or key.startswith("XHAN_UITEST_"):
            env.pop(key, None)
    env["PYTHONPATH"] = str(SCRIPTS_DIR)
    env["XHAN_UITEST_QUEUE_DIR"] = str(tmp_path / "state")
    env["XHAN_UITEST_LOCK_DIR"] = str(tmp_path / "locks")
    env["XHAN_UITEST_LOAD_GUARD"] = "0"
    env.update(extra or {})
    return env


def test_env_clears_inherited_runtime_markers(tmp_path, monkeypatch):
    """_env 必须清掉外层 job 注入的运行标记，只保留自己的测试配置。"""
    for key in ("XHAN_INSTANCE_LOCKED", "XHAN_BUILD_LOCKED", "XHAN_KEEP_INSTANCE",
                "XHAN_UITEST_QUEUE_TIMEOUT", "XHAN_UITEST_QUEUE_MAX_ATTEMPTS",
                "XHAN_UITEST_QUEUE_JOB", "XHAN_UITEST_QUEUE_DIR",
                "XHAN_UITEST_GATE_LOCKED", "XHAN_UITEST_TARGETED",
                "XHAN_UITEST_SHARDED", "XHAN_UITEST_SYSTEM_TMPDIR"):
        monkeypatch.setenv(key, "1")
    env = _env(tmp_path)
    assert not any(key in env for key in _RUNTIME_ENV_KEYS)
    assert not any(key.startswith("XHAN_UITEST_") for key in env
                   if key not in ("XHAN_UITEST_QUEUE_DIR", "XHAN_UITEST_LOCK_DIR",
                                  "XHAN_UITEST_LOAD_GUARD"))
    assert env["XHAN_UITEST_QUEUE_DIR"] == str(tmp_path / "state")
    assert env["XHAN_UITEST_LOCK_DIR"] == str(tmp_path / "locks")
    assert env["XHAN_UITEST_LOAD_GUARD"] == "0"


def _write_fast_config(state_dir: Path):
    state_dir.mkdir(parents=True, exist_ok=True)
    cfg = uitestd.default_config()
    cfg["queue"].update({"poll_idle_s": 0.05, "poll_running_s": 0.05,
                         "keep_daemon_events": 200})
    for app in cfg["apps"].values():
        app["resource_guard"]["sample_interval"] = 0.2
    (state_dir / "config.json").write_text(json.dumps(cfg, ensure_ascii=False, indent=2) + "\n",
                                           encoding="utf-8")
    os.chmod(state_dir / "config.json", 0o600)


def make_worktree(tmp_path, name="wt", *, sleep=0.05, exit_rc=0, self_kill=False,
                  nightly=None):
    wt = tmp_path / name
    manifest_dir = wt / "client/xHelper/scripts/uitest"
    manifest_dir.mkdir(parents=True)
    (manifest_dir / "QUEUE_CONTRACT.json").write_text(json.dumps({
        "contract": 1,
        "app_id": target.QUEUE_APP_ID,
        "runner": "fake_runner.sh",
    }), encoding="utf-8")
    script = """#!/bin/bash
base="$(cd "$(dirname "$0")" && pwd)"
echo "fake args: $*"
out=""
while [ $# -gt 0 ]; do
  case "$1" in
    --out-root) out="$2"; shift 2 ;;
    *) shift ;;
  esac
done
[ -n "$out" ] || out="$base/run"
mkdir -p "$out/slots/dummy"
echo '{"base":[],"slots":[]}' > "$out/slugs.json"
echo "<html>ok</html>" > "$out/report.html"
echo "==> 运行目录：$out"
echo "==> 报告：$out/report.html"
if [ -f "$base/self_kill" ]; then kill -9 $$; fi
sleep_seconds=$(cat "$base/sleep_seconds" 2>/dev/null || echo 0.05)
trap 'echo trap >> "$base/trap.log"; exit 143' TERM
sleep "$sleep_seconds"
rc=$(cat "$base/exit_rc" 2>/dev/null || echo 0)
echo "fake done"
exit "$rc"
"""
    runner = wt / "fake_runner.sh"
    runner.write_text(script, encoding="utf-8")
    os.chmod(runner, 0o755)
    (wt / "sleep_seconds").write_text(str(sleep), encoding="utf-8")
    (wt / "exit_rc").write_text(str(exit_rc), encoding="utf-8")
    if self_kill:
        (wt / "self_kill").write_text("1", encoding="utf-8")
    if nightly is not None:
        pkg = wt / "client/xHelper/scripts/uitest"
        (pkg / "drivers").mkdir(parents=True, exist_ok=True)
        (pkg / "__init__.py").write_text("", encoding="utf-8")
        (pkg / "drivers/__init__.py").write_text("", encoding="utf-8")
        payload = json.dumps(nightly, ensure_ascii=False)
        (pkg / "drivers/nightly.py").write_text(
            "import sys\n"
            f"print({payload!r})\n"
            "sys.exit(0)\n", encoding="utf-8")
    return wt


def run_cli(env, *args, timeout=20):
    return subprocess.run(
        [sys.executable, "-m", "uitest.drivers.uitestd", *args],
        cwd=str(SCRIPTS_DIR), env=env, capture_output=True, text=True, timeout=timeout,
    )


def _daemon_state_pid(env):
    path = queue_store.db_path_for(env["XHAN_UITEST_QUEUE_DIR"])
    if not path.is_file():
        return None
    try:
        with QueueStore.open_existing(path) as store:
            state = store.daemon_state()
        return int(state["pid"]) if state else None
    except Exception:
        return None


@contextlib.contextmanager
def daemon_running(env, tmp_path):
    state = Path(env["XHAN_UITEST_QUEUE_DIR"])
    out_path = tmp_path / f"daemon-{time.time_ns()}.out"
    err_path = tmp_path / f"daemon-{time.time_ns()}.err"
    with out_path.open("w") as out_fh, err_path.open("w") as err_fh:
        proc = subprocess.Popen(
            [sys.executable, "-m", "uitest.drivers.uitestd", "serve"],
            cwd=str(SCRIPTS_DIR), env=env, stdout=out_fh, stderr=err_fh,
        )
        try:
            deadline = time.monotonic() + 10
            while time.monotonic() < deadline:
                if proc.poll() is not None:
                    raise AssertionError("daemon 提前退出：\n" +
                                         err_path.read_text() + out_path.read_text())
                if _daemon_state_pid(env) == proc.pid:
                    break
                time.sleep(0.02)
            else:
                raise AssertionError("daemon 未在 10s 内就绪")
            assert run_cli(env, "probe").returncode == 0
            yield proc
        finally:
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    proc.wait(timeout=5)


def _wait_until(predicate, timeout=10.0, interval=0.05):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        value = predicate()
        if value:
            return value
        time.sleep(interval)
    raise AssertionError("等待条件超时")


def _job_cli(env, job_id):
    proc = run_cli(env, "status", job_id, "--json")
    assert proc.returncode == 0, proc.stderr
    return json.loads(proc.stdout)


def test_cli_submit_validation_rejects_bad_manifest_and_options(tmp_path):
    """submit 校验 worktree/清单/runner/参数；daemon 未运行退出 2，旧 worktree 提示合并 main。"""
    env = _env(tmp_path)
    wt = make_worktree(tmp_path)
    # 没有 daemon：合法 worktree 也必须拒绝
    proc = run_cli(env, "submit", "--worktree", str(wt), "--fast")
    assert proc.returncode == 2 and "daemon 未运行" in proc.stderr
    # 缺清单
    bare = tmp_path / "bare"
    bare.mkdir()
    proc = run_cli(env, "submit", "--worktree", str(bare), "--fast")
    assert proc.returncode == 2 and "合并 main" in proc.stderr
    # 不存在 worktree
    assert run_cli(env, "submit", "--worktree", str(tmp_path / "nope"), "--fast").returncode == 2
    # 清单非法：版本 / app / 绝对 runner / .. / 不存在
    manifest = wt / "client/xHelper/scripts/uitest/QUEUE_CONTRACT.json"
    original = manifest.read_text()
    for bad in (
        {"contract": 2, "app_id": target.QUEUE_APP_ID, "runner": "fake_runner.sh"},
        {"contract": 1, "app_id": "otherApp", "runner": "fake_runner.sh"},
        {"contract": 1, "app_id": target.QUEUE_APP_ID, "runner": "/bin/sh"},
        {"contract": 1, "app_id": target.QUEUE_APP_ID, "runner": "../escape.sh"},
        {"contract": 1, "app_id": target.QUEUE_APP_ID, "runner": "missing.sh"},
    ):
        manifest.write_text(json.dumps(bad))
        proc = run_cli(env, "submit", "--worktree", str(wt), "--fast")
        assert proc.returncode == 2, (bad, proc.stderr)
    manifest.write_text(original)
    # 参数错误
    assert run_cli(env, "submit", "--worktree", str(wt), "--bogus").returncode == 2
    assert run_cli(env, "submit", "--worktree", str(wt), "--fast", "--ship").returncode == 2
    assert run_cli(env, "submit", "--worktree", str(wt), "--fast", "--slots", "0").returncode == 2
    assert run_cli(env, "submit", "--worktree", str(wt), "--fast", "--retry", "-1").returncode == 2
    assert run_cli(env, "submit", "--worktree", str(wt), "--fast",
                   "--mem-hint-mb", "0").returncode == 2
    assert run_cli(env, "submit", "--worktree", str(wt), "--fast",
                   "--timeout", "0").returncode == 2
    # targeted 选择参数校验：模式冲突、--new/--only 互斥、非法 nodeid/ref
    for extra in (
        ("--new", "--fast"),
        ("--new", "--only", "tests/xhan_helper/test_a.py::test_a"),
        ("--only", "not-a-nodeid"),
        ("--only", "tests/xhan_helper/../x.py::test_a"),
        ("--base", "main", "--fast"),
        ("--new", "--base=-bad"),
        ("--new", "--slots", "2"),
    ):
        proc = run_cli(env, "submit", "--worktree", str(wt), *extra)
        assert proc.returncode == 2, (extra, proc.stderr)


def test_config_defaults_unknown_warning_invalid_and_file_load(tmp_path):
    """config.json 缺 key 补默认、未知 key warning、非法值报错；新建写完整默认且 0600。"""
    cfg, warnings, errors = uitestd.validate_config({})
    assert not errors and not warnings
    assert cfg["version"] == 1
    assert cfg["queue"]["keep_jobs"] == 100 and cfg["queue"]["keep_daemon_events"] == 200
    app = cfg["apps"][target.QUEUE_APP_ID]
    assert app["timeouts"]["fast"] == 1800 and app["timeouts"]["deep"] == 14400
    assert app["timeouts"]["targeted"] == 1800
    assert app["resource_guard"]["mode_templates"]["fast"]["slots"] == 2
    assert app["resource_guard"]["mode_templates"]["targeted"]["slots"] == 1

    cfg, warnings, errors = uitestd.validate_config({
        "version": 1, "queue": {"keep_jobs": 50, "bogus": 1},
        "apps": {target.QUEUE_APP_ID: {"timeouts": {"fast": 99, "bogus": 1},
                                       "resource_guard": {"mem_green_pct": 30, "x": 2},
                                       "bogus": 1}},
        "top_bogus": 1,
    })
    assert not errors
    assert cfg["queue"]["keep_jobs"] == 50
    assert len(warnings) >= 4
    assert cfg["apps"][target.QUEUE_APP_ID]["timeouts"]["fast"] == 99
    assert cfg["apps"][target.QUEUE_APP_ID]["timeouts"]["ship"] == 3600
    assert cfg["apps"][target.QUEUE_APP_ID]["resource_guard"]["mem_green_pct"] == 30

    for bad in (
        {"version": 2},
        {"version": 1, "queue": {"keep_jobs": 0}},
        {"version": 1, "queue": {"poll_idle_s": -1}},
        {"version": 1, "apps": {target.QUEUE_APP_ID: {"timeouts": {"fast": 0}}}},
        {"version": 1, "apps": {target.QUEUE_APP_ID: {"resource_guard": {"mem_green_pct": 5}}}},
        {"version": 1, "apps": "nope"},
    ):
        _, _, errors = uitestd.validate_config(bad)
        assert errors, bad

    state = tmp_path / "state"
    loaded, warnings, errors = uitestd.load_config_file(state, create=True)
    assert not errors and loaded is not None
    path = state / "config.json"
    assert path.is_file()
    assert stat.S_IMODE(path.stat().st_mode) == 0o600
    assert stat.S_IMODE(state.stat().st_mode) == 0o700
    # 非法 JSON 不覆盖文件
    path.write_text("{bad json")
    bad_cfg, _, errors = uitestd.load_config_file(state, create=False)
    assert bad_cfg is None and errors
    assert path.read_text() == "{bad json"


def test_daemon_env_whitelist_secret_rejection_and_path(tmp_path):
    """环境白名单不复制调用者任意变量/密钥；daemon.env 拒绝密钥键与宽权限；PATH 合并基线。"""
    source = {
        "HOME": "/fake/home", "USER": "tester", "LOGNAME": "tester", "TMPDIR": "/tmp/x",
        "LANG": "zh_CN.UTF-8", "PATH": "/evil/bin",
        "LLM_API_KEY": "secret", "AWS_SECRET_ACCESS_KEY": "x", "PYTHONPATH": "/evil",
        "XHAN_UITEST_QUEUE_TIMEOUT": "55", "XHAN_UITEST_XCODE_JOBS": "6",
    }
    env = uitestd.build_daemon_env(source, None)
    assert env["HOME"] == "/fake/home" and env["USER"] == "tester" and env["TMPDIR"] == "/tmp/x"
    assert "LLM_API_KEY" not in env and "AWS_SECRET_ACCESS_KEY" not in env
    assert "PYTHONPATH" not in env and "/evil/bin" not in env["PATH"]
    assert env["PATH"].startswith("/opt/homebrew/bin:/usr/local/bin:/fake/home/go/bin:/usr/bin")
    assert env["XHAN_UITEST_QUEUE_TIMEOUT"] == "55"
    assert env["XHAN_UITEST_XCODE_JOBS"] == "6"

    state = tmp_path / "state"
    state.mkdir()
    path = state / "daemon.env"
    assert uitestd.parse_daemon_env(path) == {}
    path.write_text("DEVELOPER_DIR=/Applications/Xcode.app/Contents/Developer\n"
                    "PATH=/custom/bin:/opt/homebrew/bin\n"
                    "HTTP_PROXY=http://127.0.0.1:7890\n")
    os.chmod(path, 0o644)
    with pytest.raises(ValueError, match="0600"):
        uitestd.parse_daemon_env(path)
    os.chmod(path, 0o600)
    overrides = uitestd.parse_daemon_env(path)
    assert overrides["DEVELOPER_DIR"].endswith("Developer")
    merged = uitestd.build_daemon_env(source, overrides)
    assert merged["DEVELOPER_DIR"].startswith("/Applications/Xcode")
    assert merged["PATH"].startswith("/custom/bin:") and "/opt/homebrew/bin" in merged["PATH"]
    assert "/evil/bin" not in merged["PATH"]
    for secret_line in ("OPENAI_API_KEY=x\n", "GITHUB_TOKEN=abc\n",
                        "DB_PASSWORD=pw\n", "MY_SECRET=sec\n"):
        path.write_text(secret_line)
        with pytest.raises(ValueError, match="密钥|敏感"):
            uitestd.parse_daemon_env(path)
    path.write_text("BROKEN LINE\n")
    with pytest.raises(ValueError, match="KEY=VALUE"):
        uitestd.parse_daemon_env(path)


def test_preflight_tool_signing_aqua_screen_disk_and_state_dir(tmp_path):
    """前置检查：缺工具/签名身份/非 Aqua/锁屏/磁盘不足/状态目录权限分别报错。"""
    state = tmp_path / "state"
    env = {"PATH": "/fake/bin"}

    def which_factory(missing=()):
        return lambda name, path=None: None if name in missing else f"/fake/bin/{name}"

    def run_factory(signing="Apple Development: X", aqua="Aqua", pytest_rc=0):
        def fake_run(cmd, timeout=10.0):
            if "pytest" in cmd:
                return SimpleNamespace(returncode=pytest_rc, stdout="pytest 8", stderr="")
            if "security" in cmd[0]:
                return SimpleNamespace(returncode=0, stdout=signing + "\n", stderr="")
            if "launchctl" in cmd[0]:
                return SimpleNamespace(returncode=0, stdout=aqua + "\n", stderr="")
            return SimpleNamespace(returncode=0, stdout="", stderr="")
        return fake_run

    ok = uitestd.preflight(
        env=env, which_fn=which_factory(), run_fn=run_factory(),
        screen_locked_fn=lambda: False, disk_free_gb_fn=lambda: 50.0, state_dir=state)
    assert ok["ok"] and not ok["errors"], ok
    assert ok["checks"]["signing"] and ok["checks"]["aqua"] and ok["checks"]["pytest"]
    assert stat.S_IMODE(state.stat().st_mode) == 0o700

    missing = uitestd.preflight(
        env=env, which_fn=which_factory({"node", "agent-desktop"}), run_fn=run_factory(),
        screen_locked_fn=lambda: False, disk_free_gb_fn=lambda: 50.0, state_dir=state)
    assert not missing["ok"]
    joined = " ".join(missing["errors"])
    assert "node" in joined and "agent-desktop" in joined

    for kwargs, needle in (
        ({"run_fn": run_factory(signing="-")}, "Apple Development"),
        ({"run_fn": run_factory(aqua="Background")}, "Aqua"),
        ({"screen_locked_fn": lambda: True}, "锁定"),
        ({"disk_free_gb_fn": lambda: 10.0}, "15G"),
        ({"run_fn": run_factory(pytest_rc=1)}, "pytest"),
    ):
        params = dict(env=env, which_fn=which_factory(), run_fn=run_factory(),
                      screen_locked_fn=lambda: False, disk_free_gb_fn=lambda: 50.0,
                      state_dir=state)
        params.update(kwargs)
        result = uitestd.preflight(**params)
        assert not result["ok"] and any(needle in e for e in result["errors"]), (needle, result)


def test_tcc_probe_checks_ax_screenshot_system_events():
    """TCC 探针执行 AX 读取/截图/System Events Esc 并汇总 ok/失败。"""
    def which(name, path=None):
        return f"/fake/{name}"

    def fake_run(cmd, timeout=15.0):
        name = Path(cmd[0]).name
        if name == "agent-desktop":
            return SimpleNamespace(returncode=0, stdout=json.dumps({"ok": True}), stderr="")
        if name == "screencapture":
            Path(cmd[-1]).write_bytes(b"\x89PNG-data")
            return SimpleNamespace(returncode=0, stdout="", stderr="")
        if name == "osascript":
            return SimpleNamespace(returncode=0, stdout="", stderr="")
        if name == "peekaboo":
            return SimpleNamespace(returncode=0, stdout="Screen Recording (Required): Granted\n"
                                   "Accessibility (Required): Granted\n", stderr="")
        raise AssertionError(cmd)

    result = uitestd.run_tcc_probe(env={"PATH": "/fake"}, run_fn=fake_run, which_fn=which)
    assert result["ok"], result
    assert result["checks"]["ax"]["ok"] and result["checks"]["screenshot"]["ok"]
    assert result["checks"]["system_events_esc"]["ok"]

    def failing_run(cmd, timeout=15.0):
        if Path(cmd[0]).name == "osascript":
            return SimpleNamespace(returncode=1, stdout="", stderr="not authorized")
        return fake_run(cmd, timeout=timeout)

    bad = uitestd.run_tcc_probe(env={"PATH": "/fake"}, run_fn=failing_run, which_fn=which)
    assert not bad["ok"] and not bad["checks"]["system_events_esc"]["ok"]


def test_plist_content_and_daemon_install_refuses_running(monkeypatch, tmp_path):
    """plist 内容完整且无密钥；daemon install 遇 running job 默认拒绝，--force 先 cancel 再安装。"""
    env = dict(os.environ)
    env["LLM_API_KEY"] = "secret"
    env["HOME"] = str(tmp_path / "home")
    env["LLM_API_KEY"] = "secret-value"
    wrapper = tmp_path / "uitestd"
    wrapper.write_text("#!/bin/bash\n")
    out_log = tmp_path / "logs" / "out.log"
    err_log = tmp_path / "logs" / "err.log"
    plist_path = tmp_path / "LaunchAgents" / "daemon.plist"
    monkeypatch.setattr(uitestd, "_daemon_plist_path", lambda: plist_path)
    monkeypatch.setattr(uitestd, "_daemon_log_paths", lambda: (out_log, err_log))
    daemon_env = uitestd.build_daemon_env(env)
    data = plistlib.loads(uitestd.build_plist(
        label="cn.test.uitestd", program_args=[str(wrapper), "serve"],
        env={**daemon_env, "SECRET_TOKEN": "x"}, out_log=out_log, err_log=err_log))
    assert data["Label"] == "cn.test.uitestd"
    assert data["ProgramArguments"] == [str(wrapper), "serve"]
    assert data["RunAtLoad"] is True and data["KeepAlive"] is True
    assert data["ThrottleInterval"] == 10 and data["ProcessType"] == "Background"
    assert data["LimitLoadToSessionType"] == "Aqua"
    assert data["StandardOutPath"] == str(out_log)
    assert data["StandardErrorPath"] == str(err_log)
    assert "SECRET_TOKEN" not in data["EnvironmentVariables"]
    assert "LLM_API_KEY" not in data["EnvironmentVariables"]
    assert data["EnvironmentVariables"]["PATH"].startswith("/opt/homebrew/bin")

    state = tmp_path / "state"
    test_env = _env(tmp_path, {"HOME": str(tmp_path / "home")})
    store = QueueStore(queue_store.db_path_for(state))
    job = store.enqueue(worktree="/w/a", mode="fast", app_id=target.QUEUE_APP_ID,
                        runner="fake_runner.sh").id
    assert store.claim(job, resolved_mode="fast", effective_slots=2)
    store.close()
    calls: list[list[str]] = []

    def fake_run(cmd, timeout=30.0):
        calls.append(list(cmd))
        return SimpleNamespace(returncode=0, stdout="", stderr="")

    helper_bin = tmp_path / "helper-bin"
    helper_bin.write_text("#!/bin/sh\n")
    os.chmod(helper_bin, 0o755)

    def invoke(force):
        args = SimpleNamespace(force=force)
        return uitestd.daemon_install(
            args, state_dir=state, env=test_env,
            which_fn=lambda name, path=None: "/fake/" + name,
            run_fn=fake_run,
            preflight_fn=lambda: {"ok": True, "errors": []},
            tcc_probe_fn=lambda: {"ok": True, "checks": {}},
            helper_builder_fn=lambda: helper_bin,
            uid=501, wrapper_path=wrapper, log=lambda _msg: None)

    assert invoke(False) == 3
    assert not plist_path.exists() and not calls
    assert invoke(True) == 0
    assert plist_path.is_file()
    parsed = plistlib.loads(plist_path.read_bytes())
    assert parsed["Label"] == target.QUEUE_DAEMON_LABEL
    assert parsed["ProgramArguments"] == [str(helper_bin.resolve()), str(wrapper.resolve()), "serve"]
    assert any(cmd[:2] == ["launchctl", "bootout"] for cmd in calls)
    assert any(cmd[:2] == ["launchctl", "bootstrap"] for cmd in calls)
    with QueueStore.open_existing(queue_store.db_path_for(state)) as check:
        snap = check.get_job(job)
        assert snap["cancel_requested"] == 2
    preflight_state = uitestd.load_preflight_state(state)
    assert preflight_state and preflight_state["tcc"]["ok"] is True


def test_uninstall_retains_data_and_purge_requires_force(monkeypatch, tmp_path):
    """uninstall 默认保留 queue.db/plist 删除；--purge 非空队列拒绝，--force 取消清空并删 state。"""
    state = tmp_path / "state"
    plist_path = tmp_path / "daemon.plist"
    plist_path.write_text("plist")
    monkeypatch.setattr(uitestd, "_daemon_plist_path", lambda: plist_path)
    calls: list[list[str]] = []

    def fake_run(cmd, timeout=30.0):
        calls.append(list(cmd))
        return SimpleNamespace(returncode=0, stdout="", stderr="")

    store = QueueStore(queue_store.db_path_for(state))
    queued = store.enqueue(worktree="/w/a", mode="fast", app_id=target.QUEUE_APP_ID,
                           runner="fake_runner.sh").id
    store.close()
    logs: list[str] = []
    args = SimpleNamespace(purge=True, force=False)
    assert uitestd.daemon_uninstall(args, state_dir=state, run_fn=fake_run, uid=501,
                                    log=logs.append) == 3
    assert (state / "queue.db").is_file() and plist_path.exists()
    assert not calls, "非空队列 purge 拒绝时不应动 launchd"

    assert uitestd.daemon_uninstall(SimpleNamespace(purge=True, force=True), state_dir=state,
                                    run_fn=fake_run, uid=501, log=logs.append) == 0
    assert not state.exists() and not plist_path.exists()
    assert any(cmd[:2] == ["launchctl", "bootout"] for cmd in calls)

    # 默认 uninstall 保留数据
    state2 = tmp_path / "state2"
    plist_path.write_text("plist")
    store = QueueStore(queue_store.db_path_for(state2))
    store.enqueue(worktree="/w/a", mode="fast", app_id=target.QUEUE_APP_ID,
                  runner="fake_runner.sh").id
    store.close()
    assert uitestd.daemon_uninstall(SimpleNamespace(purge=False, force=False), state_dir=state2,
                                    run_fn=fake_run, uid=501, log=logs.append) == 0
    assert (state2 / "queue.db").is_file() and not plist_path.exists()


def test_wait_exit_codes_logs_report_and_status_errors(tmp_path):
    """wait 退出码 0/1/3/124；logs queued 提示；report 缺失/路径；不存在 id 退出 2。"""
    env = _env(tmp_path)
    state = tmp_path / "state"
    store = QueueStore(queue_store.db_path_for(state))

    def finish_job(status, rc, *, report="", error="", mode="fast", now=NOW):
        job = store.enqueue(worktree="/w/a", mode=mode, app_id=target.QUEUE_APP_ID,
                            runner="fake_runner.sh", now=now).id
        assert store.claim(job, resolved_mode=mode, effective_slots=1, now=now)
        if status == "succeeded":
            assert store.finish(job, "succeeded", rc=0, report=report, error=error, now=now + 1)
        else:
            assert store.finish(job, status, rc=rc, report=report, error=error, now=now + 1)
        return job

    succeeded = finish_job("succeeded", 0, report=str(tmp_path / "missing.html"))
    failed = finish_job("failed", 1, error="exit rc=1")
    timeout = finish_job("timeout", 1)
    canceled = finish_job("canceled", 143)
    interrupted = finish_job("interrupted", 3)
    queued = store.enqueue(worktree="/w/a", mode="ship", app_id=target.QUEUE_APP_ID,
                           runner="fake_runner.sh", now=NOW + 10).id

    proc = run_cli(env, "wait", succeeded, "--json")
    assert proc.returncode == 0
    payload = json.loads(proc.stdout)
    assert payload["result"]["status"] == "succeeded"
    assert payload["result"]["report"] == str(tmp_path / "missing.html")
    assert run_cli(env, "wait", failed).returncode == 1
    assert run_cli(env, "wait", timeout).returncode == 1
    assert run_cli(env, "wait", canceled).returncode == 3
    assert run_cli(env, "wait", interrupted).returncode == 3
    wait_timeout = run_cli(env, "wait", queued, "--timeout", "0.15")
    assert wait_timeout.returncode == 124
    assert run_cli(env, "wait", "job-missing").returncode == 2

    logs_queued = run_cli(env, "logs", queued)
    assert logs_queued.returncode == 0 and "还没有日志" in logs_queued.stdout
    assert run_cli(env, "logs", "job-missing").returncode == 2
    assert run_cli(env, "report", queued).returncode == 1
    missing_report = run_cli(env, "report", succeeded)
    assert missing_report.returncode == 1 and "report_missing" in missing_report.stdout
    report_file = tmp_path / "report.html"
    report_file.write_text("<html></html>")
    job2 = finish_job("succeeded", 0, report=str(report_file))
    report_ok = run_cli(env, "report", job2)
    assert report_ok.returncode == 0 and str(report_file) in report_ok.stdout
    assert run_cli(env, "report", "job-missing").returncode == 2
    assert run_cli(env, "cancel", "job-missing").returncode == 2

    status_json = run_cli(env, "status", "job-missing", "--json")
    assert status_json.returncode == 2
    status_all = run_cli(env, "status", "--history", "3", "--json")
    assert status_all.returncode == 0
    data = json.loads(status_all.stdout)
    assert len(data["recent"]) == 3
    assert data["queue"][0]["id"] == queued
    status_job = run_cli(env, "status", succeeded, "--json")
    assert status_job.returncode == 0
    assert "events" in json.loads(status_job.stdout)
    store.close()


def test_daemon_happy_path_serial_fifo_metrics_cleanup_and_clean_stop(tmp_path):
    """daemon 串行跑两个 fake job（时间不重叠）；日志/报告/metrics/profile/清理/status 与干净退出。"""
    env = _env(tmp_path)
    state = tmp_path / "state"
    _write_fast_config(state)
    wt = make_worktree(tmp_path, sleep=0.1)
    with daemon_running(env, tmp_path):
        assert run_cli(env, "probe").returncode == 0
        run1, run2 = tmp_path / "run1", tmp_path / "run2"
        p1 = run_cli(env, "submit", "--worktree", str(wt), "--fast",
                     "--out-root", str(run1), "--json")
        assert p1.returncode == 0, p1.stderr
        job1 = json.loads(p1.stdout)["id"]
        p2 = run_cli(env, "submit", "--worktree", str(wt), "--fast",
                     "--out-root", str(run2), "--allow-duplicate", "--json")
        assert p2.returncode == 0, p2.stderr
        job2 = json.loads(p2.stdout)["id"]
        w1 = run_cli(env, "wait", job1, "--json")
        assert w1.returncode == 0, w1.stderr
        w2 = run_cli(env, "wait", job2, "--json")
        assert w2.returncode == 0, w2.stderr
        j1 = json.loads(w1.stdout)
        j2 = json.loads(w2.stdout)
        assert j1["status"] == "succeeded" and j2["status"] == "succeeded"
        assert j2["started_at"] >= j1["finished_at"], "队列必须串行，不能时间重叠"
        assert Path(j1["report"]).is_file() and Path(j2["report"]).is_file()
        assert not (run1 / "slots").exists(), "清理钩子要删 <run_dir>/slots"
        assert not (run2 / "slots").exists()
        log_path = queue_store.log_path_for(state, job1)
        assert stat.S_IMODE(log_path.stat().st_mode) == 0o600
        log_proc = run_cli(env, "logs", job1, "--tail", "20")
        assert "=== attempt 1 === started" in log_proc.stdout
        assert "=== attempt 1 === finished status=succeeded rc=0" in log_proc.stdout
        assert "fake args: --fast --slots 2" in log_proc.stdout and "--out-root" in log_proc.stdout
        report_proc = run_cli(env, "report", job1)
        assert report_proc.returncode == 0 and str(run1 / "report.html") in report_proc.stdout
        job_status = _job_cli(env, job1)
        kinds = [e["kind"] for e in job_status["events"]]
        assert kinds[:4] == ["submitted", "claimed", "attempt_started", "finished"]
        assert job_status["cleanup_error_count"] == 0
        assert job_status["metrics"] and job_status["metrics"][0]["outcome"] == "completed"
        assert job_status["metrics"][0]["effective_slots"] == 2
        status_proc = run_cli(env, "status", "--history", "10", "--json")
        assert status_proc.returncode == 0
        status_data = json.loads(status_proc.stdout)
        assert status_data["daemon"]["active"] is True
        assert len(status_data["recent"]) == 2
        store = QueueStore.open_existing(queue_store.db_path_for(state))
        try:
            group = f"{target.QUEUE_APP_ID}:mode:fast"
            wt_group = f"{target.QUEUE_APP_ID}:{queue_store.worktree_hash(str(wt.resolve()))}:fast"
            assert store.get_profile(group) is not None
            assert store.get_profile(wt_group) is not None
        finally:
            store.close()
    store = QueueStore.open_existing(queue_store.db_path_for(state))
    try:
        daemon_state = store.daemon_state()
        assert daemon_state["shutdown_clean"] == 1 and daemon_state["state"] == "stopped"
        events = [e["kind"] for e in store.daemon_events()]
        assert "start" in events and "clean_stop" in events and "unclean_exit" not in events
    finally:
        store.close()


def test_dedupe_queued_cancel_and_allow_duplicate_cli(tmp_path):
    """运行中 job 不参与去重；同 worktree+mode queued 去重返回原 id；cancel queued；--allow-duplicate 强排。"""
    env = _env(tmp_path)
    state = tmp_path / "state"
    _write_fast_config(state)
    wt = make_worktree(tmp_path, sleep=10.0)
    with daemon_running(env, tmp_path):
        p1 = run_cli(env, "submit", "--worktree", str(wt), "--fast",
                     "--out-root", str(tmp_path / "r1"), "--json")
        job1 = json.loads(p1.stdout)["id"]
        _wait_until(lambda: (_job_cli(env, job1)["status"] == "running"))
        p2 = run_cli(env, "submit", "--worktree", str(wt), "--fast",
                     "--out-root", str(tmp_path / "r2"), "--json")
        assert p2.returncode == 0
        data2 = json.loads(p2.stdout)
        job2 = data2["id"]
        assert data2["deduplicated"] is False and job2 != job1
        p3 = run_cli(env, "submit", "--worktree", str(wt), "--fast",
                     "--out-root", str(tmp_path / "r3"), "--json")
        data3 = json.loads(p3.stdout)
        assert data3["deduplicated"] is True and data3["id"] == job2
        p4 = run_cli(env, "submit", "--worktree", str(wt), "--fast",
                     "--out-root", str(tmp_path / "r4"), "--allow-duplicate", "--json")
        data4 = json.loads(p4.stdout)
        assert data4["deduplicated"] is False and data4["id"] != job2
        cancel_proc = run_cli(env, "cancel", job2)
        assert cancel_proc.returncode == 0
        wait_canceled = run_cli(env, "wait", job2)
        assert wait_canceled.returncode == 3
        assert _job_cli(env, job2)["status"] == "canceled"
        # 重复 cancel 幂等
        assert run_cli(env, "cancel", job2).returncode == 0
        # 清掉队列里剩下的 job4，并强制取消运行中的 job1
        run_cli(env, "cancel", data4["id"])
        assert run_cli(env, "cancel", job1, "--force").returncode == 0
        assert run_cli(env, "wait", job1).returncode == 3
        assert _job_cli(env, job1)["status"] == "canceled"


def test_running_cancel_timeout_force_and_signal_kill(tmp_path):
    """运行中 cancel/timeout/--force 杀死进程组并清理；子进程被信号杀 rc=128+sig + killed_by_signal。"""
    env = _env(tmp_path)
    state = tmp_path / "state"
    _write_fast_config(state)
    wt = make_worktree(tmp_path, name="slow", sleep=10.0)
    wt_kill = make_worktree(tmp_path, name="kill", sleep=1.0, self_kill=True)
    with daemon_running(env, tmp_path):
        # timeout
        p = run_cli(env, "submit", "--worktree", str(wt), "--fast", "--timeout", "0.3",
                    "--out-root", str(tmp_path / "run-timeout"), "--json")
        job_t = json.loads(p.stdout)["id"]
        assert run_cli(env, "wait", job_t).returncode == 1
        jt = _job_cli(env, job_t)
        assert jt["status"] == "timeout" and jt["rc"] == 1
        assert "timeout" in jt["error"]
        assert not uitestd._pgid_alive(jt["pgid"])
        assert "status=timeout rc=1" in run_cli(env, "logs", job_t).stdout
        assert not (tmp_path / "run-timeout" / "slots").exists()
        # cancel running
        p = run_cli(env, "submit", "--worktree", str(wt), "--fast",
                    "--out-root", str(tmp_path / "run-cancel"), "--json")
        job_c = json.loads(p.stdout)["id"]
        _wait_until(lambda: (_job_cli(env, job_c)["pid"] is not None))
        assert run_cli(env, "cancel", job_c).returncode == 0
        assert run_cli(env, "wait", job_c).returncode == 3
        jc = _job_cli(env, job_c)
        assert jc["status"] == "canceled" and jc["rc"] == 143
        assert not uitestd._pgid_alive(jc["pgid"])
        assert not (tmp_path / "run-cancel" / "slots").exists()
        # --force cancel
        p = run_cli(env, "submit", "--worktree", str(wt), "--fast",
                    "--out-root", str(tmp_path / "run-force"), "--json")
        job_f = json.loads(p.stdout)["id"]
        _wait_until(lambda: (_job_cli(env, job_f)["pid"] is not None))
        assert run_cli(env, "cancel", job_f, "--force").returncode == 0
        assert run_cli(env, "wait", job_f).returncode == 3
        assert not uitestd._pgid_alive(_job_cli(env, job_f)["pgid"])
        # signal kill
        p = run_cli(env, "submit", "--worktree", str(wt_kill), "--fast",
                    "--out-root", str(tmp_path / "run-kill"), "--json")
        job_k = json.loads(p.stdout)["id"]
        assert run_cli(env, "wait", job_k).returncode == 1
        jk = _job_cli(env, job_k)
        assert jk["status"] == "failed" and jk["rc"] == 137
        assert "killed by signal SIGKILL" in jk["error"]
        assert any(e["kind"] == "killed_by_signal" for e in jk["events"])


def test_daemon_restart_recovery_unclean_exit_queued_survives(tmp_path):
    """daemon 被 kill -9：下次启动写 unclean_exit、running 标 interrupted 并杀遗留进程、queued 继续跑。"""
    env = _env(tmp_path)
    state = tmp_path / "state"
    _write_fast_config(state)
    wt_slow = make_worktree(tmp_path, name="slow", sleep=15.0)
    wt_fast = make_worktree(tmp_path, name="fast", sleep=0.05)
    with daemon_running(env, tmp_path) as proc:
        p1 = run_cli(env, "submit", "--worktree", str(wt_slow), "--fast",
                     "--out-root", str(tmp_path / "run-slow"), "--json")
        slow_id = json.loads(p1.stdout)["id"]
        _wait_until(lambda: (_job_cli(env, slow_id)["pid"] is not None))
        slow_pgid = _job_cli(env, slow_id)["pgid"]
        p2 = run_cli(env, "submit", "--worktree", str(wt_fast), "--fast",
                     "--out-root", str(tmp_path / "run-fast"), "--json")
        fast_id = json.loads(p2.stdout)["id"]
        assert _job_cli(env, fast_id)["status"] == "queued"
        os.kill(proc.pid, signal.SIGKILL)
        proc.wait(timeout=5)
    assert uitestd._pgid_alive(slow_pgid), "daemon 被 SIGKILL 时子进程组理应还在"
    with daemon_running(env, tmp_path):
        w_slow = run_cli(env, "wait", slow_id)
        assert w_slow.returncode == 3
        js = _job_cli(env, slow_id)
        assert js["status"] == "interrupted" and js["rc"] == 3
        assert "daemon restarted while job was running" in js["error"]
        assert any(e["kind"] == "interrupted" and "daemon_restart" in e["message"]
                   for e in js["events"])
        _wait_until(lambda: not uitestd._pgid_alive(slow_pgid), timeout=5)
        assert not (tmp_path / "run-slow" / "slots").exists()
        w_fast = run_cli(env, "wait", fast_id)
        assert w_fast.returncode == 0
        assert _job_cli(env, fast_id)["status"] == "succeeded"
    store = QueueStore.open_existing(queue_store.db_path_for(state))
    try:
        unclean = store.last_daemon_event("unclean_exit")
        assert unclean is not None
        assert "prev_pid=" in unclean["message"] and f"current_job={slow_id}" in unclean["message"]
        assert store.get_job(slow_id)["status"] == "interrupted"
    finally:
        store.close()


class _FakeSampler:
    def __init__(self, sample):
        self.current = sample

    def sample(self, now=None):
        return self.current

    def process_rss_mb(self, pgid, slugs=()):
        return 5.0


def _inprocess_daemon(tmp_path, *, sample=None, screen_locked=False):
    env = _env(tmp_path)
    state = tmp_path / "state"
    state.mkdir(parents=True, exist_ok=True)
    cfg = uitestd.default_config()
    cfg["apps"][target.QUEUE_APP_ID]["resource_guard"]["sample_interval"] = 0.01
    app_cfg = uitestd.app_config(cfg)
    store = QueueStore(queue_store.db_path_for(state))
    store.write_daemon_state(pid=1, worktree=str(tmp_path), started_at=1.0, version=1,
                             state="idle", updated_at=1.0, shutdown_clean=0)
    daemon = uitestd.Daemon(state, store, cfg,
                            uitestd.build_daemon_env(env, None, home=str(tmp_path)),
                            log=lambda _m: None)
    daemon.env = uitestd.build_daemon_env(env, None, home=str(tmp_path))
    daemon.guard = resource_guard.ResourceGuard(app_cfg["resource_guard"],
                                                env=daemon.env, log=lambda _m: None)
    sampler = _FakeSampler(sample or resource_guard.SystemSample(
        mem_free_pct=50.0, swapout_rate=0.0, load1=0.1, cores=8,
        disk_free_gb=50.0, total_ram_mb=16384))
    daemon.guard.sampler = sampler
    daemon.idle_fn = lambda: screen_locked
    return daemon, store, sampler


def test_tests_phase_started_markers():
    """识别 worker 开跑标记（构建期结束）；构建/构建结果行不算。"""
    assert not uitestd._tests_phase_started("==> [build] 构建基准 app（fast）\n")
    assert not uitestd._tests_phase_started("==> [build] ✓ 353s（...）\n")
    assert uitestd._tests_phase_started("==> [safe-0] 开跑（148 条，slug=x）\n")
    assert uitestd._tests_phase_started("==> [api] 开跑（10 条，不占 App slot）\n")
    assert uitestd._tests_phase_started("==> [exclusive] App slot 已空，独占开跑（2 条）\n")


def test_build_phase_swapout_spike_does_not_preempt_until_tests(tmp_path):
    """构建期 swapout 尖峰不抢占；worker 开跑后同样 swapout 才 red 并写明真实指标。"""
    daemon, store, sampler = _inprocess_daemon(
        tmp_path, sample=resource_guard.SystemSample(
            mem_free_pct=40.0, swapout_rate=1000.0, load1=0.5, cores=8,
            disk_free_gb=50.0, total_ram_mb=16384))
    daemon.guard.enabled = True
    daemon.config["queue"]["poll_running_s"] = 0.02
    wt = make_worktree(tmp_path, name="phase", sleep=5.0)
    # 用真实 coordinator 的标记打印函数（Python 非 TTY 块缓冲，必须 flush 才立即可见）
    (wt / "fake_runner.py").write_text(
        "import sys, time\n"
        f"sys.path.insert(0, {str(SCRIPTS_DIR)!r})\n"
        "from uitest.drivers.coordinator import _print_phase_marker\n"
        "_print_phase_marker('==> [build] 构建基准 app（fast）')\n"
        "time.sleep(0.25)\n"
        "_print_phase_marker('==> [safe-0] 开跑（2 条，slug=phase-0）')\n"
        "time.sleep(5)\n", encoding="utf-8",
    )
    (wt / "fake_runner.sh").write_text(
        "#!/bin/bash\n"
        "exec python3 \"$(dirname \"$0\")/fake_runner.py\"\n", encoding="utf-8",
    )
    os.chmod(wt / "fake_runner.sh", 0o755)
    job_id = store.enqueue(worktree=str(wt), mode="fast", app_id=target.QUEUE_APP_ID,
                           runner="fake_runner.sh", now=1.0, resources={"slots": 1}).id
    assert store.claim(job_id, resolved_mode="fast", effective_slots=1)
    job = store.get_job(job_id)
    # 重试场景：旧 attempt 日志里已有「开跑」标记，不能算作本 attempt 的测试期
    log_path = queue_store.log_path_for(Path(daemon.state_dir), job_id)
    log_path.parent.mkdir(parents=True, exist_ok=True)
    log_path.write_text("=== attempt 0 === started\n==> [safe-0] 开跑（old）\n",
                        encoding="utf-8")
    started = time.monotonic()
    daemon.run_job(job, "fast", SimpleNamespace(effective_slots=1))
    elapsed = time.monotonic() - started
    assert elapsed >= 0.2, f"构建期不应抢占（{elapsed:.2f}s）"
    log_text = log_path.read_text(encoding="utf-8")
    assert "开跑（" in log_text, "必须等 worker 开跑后才进入测试期抢占"
    snap = store.get_job(job_id)
    assert snap["status"] == "queued" and snap["attempts"] == 1
    assert "preempted: 系统内存压力" in snap["error"]
    assert "swapout=1000.0/s > 300/s" in snap["error"]
    assert "mem_free=40.0%" in snap["error"] and "load=0.5/8" in snap["error"]
    events = [e for e in store.job_events(job_id) if e["kind"] == "preempted_resource"]
    assert events and "swapout=1000.0/s > 300/s" in events[-1]["message"]
    store.close()


def test_terminate_group_kills_setsid_descendant(tmp_path):
    """子孙用 start_new_session 改了 pgid/session，terminate_group 也要按进程树清掉。"""
    pid_file = tmp_path / "child.pid"
    leader_code = (
        "import subprocess, sys, time\n"
        "child = subprocess.Popen([sys.executable, '-c', 'import time; time.sleep(60)'],"
        " start_new_session=True)\n"
        "open(sys.argv[1], 'w').write(str(child.pid))\n"
        "time.sleep(60)\n"
    )
    proc = subprocess.Popen([sys.executable, "-c", leader_code, str(pid_file)],
                            start_new_session=True)
    child_pid = 0
    try:
        deadline = time.monotonic() + 5
        while time.monotonic() < deadline and not pid_file.is_file():
            time.sleep(0.02)
        child_pid = int(pid_file.read_text(encoding="utf-8"))
        assert os.getpgid(child_pid) != proc.pid, "子进程应已脱离原进程组"
        uitestd.terminate_group(proc.pid, grace=0.2, proc=proc)
        assert proc.poll() is not None
        # macOS 无 /proc：用 kill(pid,0) 确认进程已消失（僵尸也由 launchd 很快收走）
        deadline = time.monotonic() + 3
        while time.monotonic() < deadline and uitestd._pid_alive(child_pid):
            time.sleep(0.05)
        assert not uitestd._pid_alive(child_pid), f"setsid 子进程 {child_pid} 仍存活"
    finally:
        if proc.poll() is None:
            proc.kill()
            proc.wait(timeout=5)
        if child_pid and uitestd._pid_alive(child_pid):
            with contextlib.suppress(ProcessLookupError, PermissionError):
                os.kill(child_pid, signal.SIGKILL)


def test_terminate_group_ps_failure_warns_once_and_falls_back(monkeypatch, capsys):
    """ps 失败：每次终止只告警一次，并退回 _pgid_alive 探活。"""
    assert uitestd._parse_process_table(" 1 0 1 S\n") == [(1, 0, 1, "S")]
    assert uitestd._parse_process_table("bad line\n") == []

    def fail_ps(*_args, **_kwargs):
        raise OSError("ps unavailable")

    monkeypatch.setattr(uitestd.subprocess, "run", fail_ps)
    monkeypatch.setattr(uitestd.os, "killpg", lambda *_a: None)
    states = iter([True, False])
    calls: list[int] = []

    def fake_pgid_alive(pgid):
        calls.append(pgid)
        return next(states, False)

    monkeypatch.setattr(uitestd, "_pgid_alive", fake_pgid_alive)
    uitestd.terminate_group(999999, grace=0.02)
    err = capsys.readouterr().err
    assert err.count("查询进程表失败") == 1, err
    assert len(calls) >= 2


def test_process_tree_excludes_zombies_and_includes_detached_descendant():
    """进程树跨 pgid/session 追 ppid 子孙；stat=Z 的僵尸不算存活。"""
    table = uitestd._parse_process_table(
        " 100 1 100 Z\n"
        " 101 100 101 S\n"
        " 102 101 102 Z\n"
        " 200 1 200 S\n"
    )
    found, live = uitestd._process_tree(100, set(), table)
    assert found == {100, 101, 102}
    assert live == {101}


def test_read_log_tail_from_offset_ignores_old_and_large_segment(tmp_path):
    """重试从 attempt 起点读；测试标记后超过 64KB 输出仍能识别（phase 扫描不截断）。"""
    path = tmp_path / "job.log"
    old = "=== attempt 0 === started\n==> [safe-0] 开跑（old）\n"
    marker = "=== attempt 1 === started\n"
    path.write_text(old + marker + "==> [safe-0] 开跑（new）\n" + "x" * 70000,
                    encoding="utf-8")
    offset = len((old + marker).encode("utf-8"))
    # 普通 tail 截断 64KB 会漏掉标记后的长输出窗口；phase 用无截断读取
    assert not uitestd._tests_phase_started(
        uitestd._read_log_tail(path, from_offset=offset))
    full = uitestd._read_log_tail(path, limit=None, from_offset=offset)
    assert "开跑（old）" not in full
    assert uitestd._tests_phase_started(full)


def test_scheduling_claims_intrusive_screen_lock_and_resource_block(tmp_path):
    """侵入不再等用户空闲；锁屏/资源 red 时不抢占、不越过队头。"""
    daemon, store, sampler = _inprocess_daemon(tmp_path)
    ran: list[tuple[str, str]] = []

    def fake_run_job(job, resolved_mode, decision):
        ran.append((job["id"], resolved_mode))
        assert store.finish(job["id"], "succeeded", rc=0)

    daemon.run_job = fake_run_job
    wt_a = make_worktree(tmp_path, name="wt-a")
    wt_b = make_worktree(tmp_path, name="wt-b")
    wt_c = make_worktree(tmp_path, name="wt-c")
    wt_d = make_worktree(tmp_path, name="wt-d")
    wt_e = make_worktree(tmp_path, name="wt-e")
    intrusive = store.enqueue(worktree=str(wt_a), mode="intrusive", app_id=target.QUEUE_APP_ID,
                              runner="fake_runner.sh", now=1.0).id
    fast = store.enqueue(worktree=str(wt_b), mode="fast", app_id=target.QUEUE_APP_ID,
                         runner="fake_runner.sh", now=2.0).id
    daemon.scan_and_claim()
    assert ran == [(intrusive, "intrusive")], ran
    daemon.scan_and_claim()
    assert ran == [(intrusive, "intrusive"), (fast, "fast")], ran
    assert store.get_job(intrusive)["status"] == "succeeded"
    assert store.get_job(fast)["status"] == "succeeded"

    # 屏幕锁定：全部等待
    locked_job = store.enqueue(worktree=str(wt_c), mode="fast", app_id=target.QUEUE_APP_ID,
                               runner="fake_runner.sh", now=3.0).id
    daemon.idle_fn = lambda: True
    daemon.scan_and_claim()
    assert store.get_job(locked_job)["status"] == "queued"
    assert store.daemon_state()["state"] == "waiting_resource"
    assert "screen_locked" in store.daemon_state()["resource_json"]
    # 清掉锁屏期间留下的 queued job，避免干扰后续 red 阻塞用例
    store.cancel(locked_job)

    # resource red 不越过：队头 intrusive 被资源挡时，后面 fast 也不能跑
    daemon.idle_fn = lambda: False
    daemon.guard.enabled = True
    sampler.current = resource_guard.SystemSample(
        mem_free_pct=7.0, swapout_rate=0.0, load1=0.1, cores=8,
        disk_free_gb=50.0, total_ram_mb=16384)
    blocked_intrusive = store.enqueue(worktree=str(wt_d), mode="intrusive",
                                      app_id=target.QUEUE_APP_ID,
                                      runner="fake_runner.sh", now=4.0).id
    blocked_fast = store.enqueue(worktree=str(wt_e), mode="fast", app_id=target.QUEUE_APP_ID,
                                 runner="fake_runner.sh", now=5.0).id
    before = len(ran)
    daemon.scan_and_claim()
    assert len(ran) == before
    assert store.get_job(blocked_intrusive)["status"] == "queued"
    assert store.get_job(blocked_fast)["status"] == "queued"
    assert store.daemon_state()["state"] == "waiting_resource"
    assert "red" in store.daemon_state()["resource_json"] or "memory" in store.daemon_state()["resource_json"]
    assert any(e["kind"] == "resource_deferred" for e in store.job_events(blocked_intrusive))
    store.close()


def test_stop_cancels_running_without_id_and_errors_when_idle(tmp_path):
    """uitestd stop：submit 提示中止命令；running 直接取消（JSON 形状/--force）；无 running rc=2。"""
    env = _env(tmp_path)
    state_dir = tmp_path / "state"
    _write_fast_config(state_dir)
    wt = make_worktree(tmp_path, name="wt-stop", sleep=5.0)
    with daemon_running(env, tmp_path):
        p = run_cli(env, "submit", "--worktree", str(wt), "--fast",
                    "--out-root", str(tmp_path / "run-stop"))
        assert "uitestd stop" in p.stderr
        job_id = p.stdout.strip()
        _wait_until(lambda: _job_cli(env, job_id)["status"] == "running")
        stopped = run_cli(env, "stop", "--json")
        assert stopped.returncode == 0, stopped.stderr
        data = json.loads(stopped.stdout)["canceled"]
        assert len(data) == 1 and data[0]["id"] == job_id
        assert data[0]["cancel_requested"] is True and data[0]["force"] is False
        assert run_cli(env, "wait", job_id).returncode == 3
        assert _job_cli(env, job_id)["status"] == "canceled"
        idle = run_cli(env, "stop")
        assert idle.returncode == 2 and "没有运行中的 job" in idle.stderr
        idle_json = run_cli(env, "stop", "--json")
        assert idle_json.returncode == 2
        assert json.loads(idle_json.stdout) == {"canceled": [], "error": "当前没有运行中的 job"}
        # --force：同一事务里写 cancel_requested=2
        p = run_cli(env, "submit", "--worktree", str(wt), "--fast",
                    "--out-root", str(tmp_path / "run-stop-force"), "--json")
        job_force = json.loads(p.stdout)["id"]
        _wait_until(lambda: _job_cli(env, job_force)["status"] == "running")
        forced = run_cli(env, "stop", "--force", "--json")
        assert forced.returncode == 0, forced.stderr
        forced_data = json.loads(forced.stdout)["canceled"]
        assert forced_data[0]["id"] == job_force and forced_data[0]["force"] is True
        assert run_cli(env, "wait", job_force).returncode == 3
        assert _job_cli(env, job_force)["status"] == "canceled"


def test_missing_worktree_auto_nightly_and_load_unknown_inprocess(tmp_path):
    """认领前校验 worktree 不存在→failed rc=3；auto skip 不占设备；auto 解析 mode；load_unknown 事件。"""
    daemon, store, sampler = _inprocess_daemon(tmp_path)
    ran: list[tuple[str, str]] = []
    daemon.run_job = lambda job, mode, decision: (ran.append((job["id"], mode)),
                                                  store.finish(job["id"], "succeeded", rc=0))
    missing = store.enqueue(worktree="/w/gone", mode="fast", app_id=target.QUEUE_APP_ID,
                            runner="fake_runner.sh", now=1.0).id
    daemon.scan_and_claim()
    snap = store.get_job(missing)
    assert snap["status"] == "failed" and snap["rc"] == 3
    assert "不存在" in snap["error"]

    wt_skip = make_worktree(tmp_path, name="skip", nightly={"mode": "skip", "reason": "fast 是红的"})
    skip_id = store.enqueue(worktree=str(wt_skip), mode="auto", app_id=target.QUEUE_APP_ID,
                            runner="fake_runner.sh", now=2.0,
                            request={"app_slots": 2, "fast_app_slots": 2},
                            resources={"slots": None}).id
    daemon.scan_and_claim()
    snap = store.get_job(skip_id)
    assert snap["status"] == "skipped" and snap["rc"] == 0
    assert "fast 是红的" in snap["error"]
    assert ran == []

    wt_reg = make_worktree(tmp_path, name="reg", nightly={"mode": "regress", "reason": "源码改了"})
    reg_id = store.enqueue(worktree=str(wt_reg), mode="auto", app_id=target.QUEUE_APP_ID,
                           runner="fake_runner.sh", now=3.0,
                           request={"app_slots": 2, "fast_app_slots": 2},
                           resources={"slots": None}).id
    daemon.scan_and_claim()
    assert (reg_id, "regress") in ran
    assert store.get_job(reg_id)["resolved_mode"] == "regress"

    # 全部指标未知：按 green 放行 + load_unknown 事件
    sampler.current = resource_guard.SystemSample()
    wt_ok = make_worktree(tmp_path, name="ok")
    unknown_id = store.enqueue(worktree=str(wt_ok), mode="fast", app_id=target.QUEUE_APP_ID,
                               runner="fake_runner.sh", now=4.0,
                               resources={"slots": 1}).id
    daemon.scan_and_claim()
    assert store.get_job(unknown_id)["status"] == "succeeded"
    assert any(e["kind"] == "load_unknown" for e in store.job_events(unknown_id))
    store.close()


def test_cleanup_hook_deletes_slots_calls_adapter_and_records_error(monkeypatch, tmp_path):
    """清理钩子删 run_dir/slots + 调 adapter.cleanup_slug；adapter 失败写 cleanup_error/error 不改终态。"""
    state = tmp_path / "state"
    state.mkdir()
    store = QueueStore(queue_store.db_path_for(state))
    cfg = uitestd.default_config()
    daemon = uitestd.Daemon(state, store, cfg,
                            uitestd.build_daemon_env(_env(tmp_path), None, home=str(tmp_path)),
                            log=lambda _m: None)
    calls: list[str] = []
    fake_module = types.ModuleType("fake_adapter_mod")

    def cleanup_slug(slug):
        calls.append(slug)

    fake_module.cleanup_slug = cleanup_slug
    monkeypatch.setitem(sys.modules, "fake_adapter_mod", fake_module)
    monkeypatch.setattr(uitestd, "_target_config",
                        lambda: SimpleNamespace(QUEUE_ADAPTER="fake_adapter_mod",
                                                APP_NAME=target.QUEUE_APP_ID))
    job = store.enqueue(worktree="/w", mode="fast", app_id=target.QUEUE_APP_ID,
                        runner="fake_runner.sh").id
    assert store.claim(job, resolved_mode="fast", effective_slots=1)
    assert store.finish(job, "succeeded", rc=0)
    run_dir = tmp_path / "run"
    (run_dir / "slots" / "app").mkdir(parents=True)
    (run_dir / "slugs.json").write_text(json.dumps({"base": ["base-x"], "slots": ["slot-a", "slot-b"]}))
    errors = daemon.cleanup_artifacts(job, str(run_dir))
    assert errors == []
    assert not (run_dir / "slots").exists()
    assert calls == ["base-x", "slot-a", "slot-b"]

    def failing(slug):
        raise OSError(f"boom {slug}")

    fake_module.cleanup_slug = failing
    (run_dir / "slots").mkdir()
    errors = daemon.cleanup_artifacts(job, str(run_dir))
    assert errors and not (run_dir / "slots").exists()
    snap = store.get_job(job)
    assert snap["status"] == "succeeded"
    assert "cleanup_error" in snap["error"] or "boom" in snap["error"]
    assert any(e["kind"] == "cleanup_error" for e in store.job_events(job))
    store.close()


def test_timeout_priority_and_config_reload_keeps_old_on_error(tmp_path):
    """超时优先级 --timeout > env > config > 默认；reload 成功更新，非法配置保留旧值并写事件。"""
    cfg = uitestd.default_config()
    env = {"XHAN_UITEST_QUEUE_TIMEOUT": "44"}
    job = {"app_id": target.QUEUE_APP_ID, "request_json": json.dumps({"timeout": 11})}
    assert uitestd._resolve_timeout(job, "fast", cfg, env, log=lambda _m: None) == 11.0
    job["request_json"] = "{}"
    assert uitestd._resolve_timeout(job, "fast", cfg, env, log=lambda _m: None) == 44.0
    assert uitestd._resolve_timeout(job, "fast", cfg, {}, log=lambda _m: None) == 1800.0
    warnings: list[str] = []
    invalid_env = {"XHAN_UITEST_QUEUE_TIMEOUT": "abc"}
    assert uitestd._resolve_timeout(job, "fast", cfg, invalid_env, log=warnings.append) == 1800.0
    assert warnings
    cfg_slow = uitestd.validate_config({
        "version": 1, "apps": {target.QUEUE_APP_ID: {"timeouts": {"fast": 77}}}})[0]
    assert uitestd._resolve_timeout(job, "fast", cfg_slow, {}, log=lambda _m: None) == 77.0

    state = tmp_path / "state"
    state.mkdir()
    _write_fast_config(state)
    store = QueueStore(queue_store.db_path_for(state))
    cfg, _, errors = uitestd.load_config_file(state, create=False)
    assert not errors
    daemon = uitestd.Daemon(state, store, cfg,
                            uitestd.build_daemon_env(_env(tmp_path), None, home=str(tmp_path)),
                            log=lambda _m: None)
    new_cfg = uitestd.default_config()
    new_cfg["queue"]["keep_jobs"] = 7
    (state / "config.json").write_text(json.dumps(new_cfg))
    daemon.handle_reload()
    assert daemon.config["queue"]["keep_jobs"] == 7
    assert any(e["kind"] == "config_reload" for e in store.daemon_events())

    (state / "config.json").write_text("{invalid")
    daemon.handle_reload()
    assert daemon.config["queue"]["keep_jobs"] == 7, "reload 失败要保留旧配置"
    assert any(e["kind"] == "config_reload_error" for e in store.daemon_events())
    store.close()


def test_daemon_reload_signal_and_status_json(tmp_path):
    """daemon reload 发 SIGHUP 热读配置（新旧配置事件）；daemon status --json 输出字段。"""
    env = _env(tmp_path)
    state = tmp_path / "state"
    _write_fast_config(state)
    with daemon_running(env, tmp_path):
        assert run_cli(env, "daemon", "reload").returncode == 0
        store = QueueStore.open_existing(queue_store.db_path_for(state))
        try:
            _wait_until(lambda: any(e["kind"] == "config_reload"
                                    for e in store.daemon_events()), timeout=5)
            (state / "config.json").write_text(json.dumps({"version": 1, "queue": {"keep_jobs": 0}}))
            assert run_cli(env, "daemon", "reload").returncode == 0
            _wait_until(lambda: any(e["kind"] == "config_reload_error"
                                    for e in store.daemon_events()), timeout=5)
        finally:
            store.close()
        proc = run_cli(env, "daemon", "status", "--json")
        assert proc.returncode == 0
        payload = json.loads(proc.stdout)
        assert payload["daemon"]["active"] is True
        assert payload["daemon"]["config_ok"] is False
        assert "preflight" in str(payload).lower() or "tcc" in str(payload).lower()
        assert payload["launchd"]["label"] == target.QUEUE_DAEMON_LABEL
    # daemon 不在时 reload 退出 2
    assert run_cli(env, "daemon", "reload").returncode == 2


def test_run_parallel_guard_blocks_direct_and_allows_plan_only(tmp_path, monkeypatch):
    """daemon 活跃时直接跑设备门退出 2 并提示 submit；--plan-only/--doctor 放行。"""
    # 模拟队列 worker 里继承外层实例锁/模式标记：_env 必须清掉它们才能走到实例锁。
    for key in ("XHAN_INSTANCE_LOCKED", "XHAN_UITEST_GATE_LOCKED",
                "XHAN_UITEST_TARGETED", "XHAN_UITEST_SHARDED"):
        monkeypatch.setenv(key, "1")
    env = _env(tmp_path)
    state = tmp_path / "state"
    _write_fast_config(state)
    script = SCRIPTS_DIR / "uitest/run_parallel.sh"
    ui_script = SCRIPTS_DIR / "uitest/run_uitest.sh"
    guard_script = SCRIPTS_DIR / "uitest/queue_guard.sh"
    with daemon_running(env, tmp_path):
        blocked = subprocess.run(["bash", str(script), "--fast"], cwd=str(SCRIPTS_DIR),
                                 env=env, capture_output=True, text=True, timeout=20)
        assert blocked.returncode == 2
        assert "uitestd submit" in blocked.stderr and "--fast" in blocked.stderr
        plan = subprocess.run(["bash", str(script), "--plan-only"], cwd=str(SCRIPTS_DIR),
                              env=env, capture_output=True, text=True, timeout=60)
        assert plan.returncode == 0, plan.stderr
        assert "计划" in plan.stdout
        for args, hint in ((["--ship"], "--ship"), (["--regress"], "--regress"),
                           ([], "--safe"), (["--dev-server"], "--safe")):
            blocked_ui = subprocess.run(
                ["bash", str(ui_script), *args], cwd=str(SCRIPTS_DIR), env=env,
                capture_output=True, text=True, timeout=20,
            )
            assert blocked_ui.returncode == 2, (args, blocked_ui.stderr)
            assert "uitestd submit" in blocked_ui.stderr and hint in blocked_ui.stderr
        doctor = subprocess.run(["bash", str(ui_script), "--doctor"], cwd=str(SCRIPTS_DIR),
                                env=env, capture_output=True, text=True, timeout=30)
        assert doctor.returncode == 0, doctor.stderr
        # targeted 直跑被拦时保留 --new/--base 或 --only 参数提示（含 = 写法与乱序参数）
        for args, expects in (
            (["--targeted", "--new", "--base", "main"], ("--new", "--base", "main")),
            (["--base", "main", "--targeted", "--new"], ("--new", "--base", "main")),
            (["--targeted", "--new", "--base=main"], ("--new", "--base", "main")),
            (["--targeted", "--only", "tests/xhan_helper/test_a.py::test_one"],
             ("--only", "tests/xhan_helper/test_a.py::test_one")),
            (["--targeted", "--only=tests/xhan_helper/test_a.py::test_one"],
             ("--only", "tests/xhan_helper/test_a.py::test_one")),
        ):
            blocked_target = subprocess.run(
                ["bash", str(script), *args], cwd=str(SCRIPTS_DIR), env=env,
                capture_output=True, text=True, timeout=20,
            )
            assert blocked_target.returncode == 2, blocked_target.stderr
            assert "uitestd submit" in blocked_target.stderr
            for text in expects:
                assert text in blocked_target.stderr, blocked_target.stderr
            assert "--safe" not in blocked_target.stderr

    # probe 区分 unknown：锁被持有但 queue.db 不可读时不能伪装 inactive 放行
    broken_env = _env(tmp_path / "broken")
    broken_state = Path(broken_env["XHAN_UITEST_QUEUE_DIR"])
    broken_state.mkdir(parents=True, exist_ok=True)
    (broken_state / "queue.db").write_text("not sqlite", encoding="utf-8")
    old_lock_dir = locks.LOCK_DIR
    locks.LOCK_DIR = Path(broken_env["XHAN_UITEST_LOCK_DIR"])
    fd = locks.acquire("daemon", timeout=0)
    try:
        unknown = run_cli(broken_env, "probe")
        assert unknown.returncode == 2
        assert "unknown" in unknown.stdout and "不可读" in unknown.stderr
    finally:
        os.close(fd)
        locks.LOCK_DIR = old_lock_dir

    # fake python3：probe 可控；catalog/inventory 预检放行；其余 python 调用返回 42，验证守卫豁免而不真构建
    fake_bin = tmp_path / "fake-bin"
    fake_bin.mkdir()
    fake_log = tmp_path / "fake-python.log"
    fake_py = fake_bin / "python3"
    fake_py.write_text(
        "#!/bin/bash\n"
        "[ -n \"${FAKE_PY_LOG:-}\" ] && echo \"$*\" >> \"$FAKE_PY_LOG\"\n"
        "if [ \"$1\" = \"-m\" ] && [ \"$2\" = \"uitest.drivers.uitestd\" ] "
        "&& [ \"$3\" = \"probe\" ]; then\n"
        "  [ -n \"${FAKE_PROBE_OUT:-}\" ] && printf '%s\\n' \"$FAKE_PROBE_OUT\"\n"
        "  exit \"${FAKE_PROBE_RC:-0}\"\n"
        "fi\n"
        "if [ \"$1\" = \"-m\" ] && { [ \"$2\" = \"uitest.drivers.catalog\" ] "
        "|| [ \"$2\" = \"uitest.drivers.inventory\" ]; }; then\n"
        "  exit 0\n"
        "fi\n"
        "exit 42\n", encoding="utf-8",
    )
    os.chmod(fake_py, 0o755)
    fake_env = {**env, "PATH": f"{fake_bin}:/usr/bin:/bin", "FAKE_PY_LOG": str(fake_log),
                "FAKE_PROBE_OUT": "active", "FAKE_PROBE_RC": "0"}
    for args in (["--build-only"], ["--ship", "--build-only"],
                 ["--regress", "--build-only"], ["--dev-server", "--", "-k", "foo"]):
        fake_log.write_text("", encoding="utf-8")
        exempt = subprocess.run(["bash", str(ui_script), *args], cwd=str(SCRIPTS_DIR),
                                env=fake_env, capture_output=True, text=True, timeout=20)
        assert exempt.returncode == 42, (args, exempt.stderr)
        calls = fake_log.read_text(encoding="utf-8")
        if "--dev-server" not in args:
            # build-only 不抢 gate 锁（daemon 可能正持锁），应直接走到 instance 锁
            assert "locks.py run --timeout 0 gate" not in calls, (args, calls)
        assert "locks.py run instance:uitest-probe" in calls, (args, calls)
    # probe 异常（rc=1 但不是 inactive）必须 fail-closed 拦截
    failing_env = {**fake_env, "FAKE_PROBE_OUT": "", "FAKE_PROBE_RC": "1"}
    failed_probe = subprocess.run(
        ["bash", "-c", f'. "{guard_script}"; uitestd_guard_or_exit "$1" "--fast" test',
         "_", str(SCRIPTS_DIR)],
        cwd=str(SCRIPTS_DIR), env=failing_env, capture_output=True, text=True, timeout=20,
    )
    assert failed_probe.returncode == 2 and "probe 异常" in failed_probe.stderr
    inactive_env = {**fake_env, "FAKE_PROBE_OUT": "inactive", "FAKE_PROBE_RC": "1"}
    inactive = subprocess.run(
        ["bash", "-c", f'. "{guard_script}"; uitestd_guard_or_exit "$1" "--fast" test',
         "_", str(SCRIPTS_DIR)],
        cwd=str(SCRIPTS_DIR), env=inactive_env, capture_output=True, text=True, timeout=20,
    )
    assert inactive.returncode == 0, inactive.stderr
    # 队列子进程环境变量放行共用守卫（helper + run_uitest.sh + run_parallel.sh 脚本级）
    bypass = subprocess.run(
        ["bash", "-c", f'. "{guard_script}"; uitestd_guard_or_exit "$1" "--fast" test',
         "_", str(SCRIPTS_DIR)],
        cwd=str(SCRIPTS_DIR), env={**env, "XHAN_UITEST_QUEUE_JOB": "job-test"},
        capture_output=True, text=True, timeout=20,
    )
    assert bypass.returncode == 0, bypass.stderr
    queue_env = {**fake_env, "XHAN_UITEST_QUEUE_JOB": "job-test"}
    for cmd in ([str(ui_script), "--ship"], [str(script), "--fast"]):
        bypass_script = subprocess.run(["bash", *cmd], cwd=str(SCRIPTS_DIR),
                                       env=queue_env, capture_output=True, text=True, timeout=20)
        assert bypass_script.returncode == 42, (cmd, bypass_script.stderr)


def test_run_uitest_direct_run_calls_workspace_enforce(tmp_path):
    """直接跑（已过实例锁）走分支预算 enforce；不要把该钩子漏出测试假 python。"""
    env = _env(tmp_path)
    fake_bin = tmp_path / "fake-bin"
    fake_bin.mkdir()
    fake_log = tmp_path / "fake-python.log"
    fake_py = fake_bin / "python3"
    fake_py.write_text(
        "#!/bin/bash\n"
        "[ -n \"${FAKE_PY_LOG:-}\" ] && echo \"$*\" >> \"$FAKE_PY_LOG\"\n"
        "if [ \"$1\" = \"-m\" ] && { [ \"$2\" = \"uitest.drivers.catalog\" ] "
        "|| [ \"$2\" = \"uitest.drivers.inventory\" ] "
        "|| [ \"$2\" = \"uitest.targets.xhan_helper.workspace\" ]; }; then\n"
        "  exit 0\n"
        "fi\n"
        "exit 42\n", encoding="utf-8",
    )
    os.chmod(fake_py, 0o755)
    fake_env = {**env, "PATH": f"{fake_bin}:/usr/bin:/bin", "FAKE_PY_LOG": str(fake_log),
                "XHAN_INSTANCE_LOCKED": "1"}
    proc = subprocess.run(
        ["bash", str(SCRIPTS_DIR / "uitest/run_uitest.sh"), "--build-only"],
        cwd=str(SCRIPTS_DIR), env=fake_env, capture_output=True, text=True, timeout=20,
    )
    assert proc.returncode == 2, proc.stderr
    calls = fake_log.read_text(encoding="utf-8").splitlines()
    assert any(call.startswith("-m uitest.targets.xhan_helper.workspace enforce --root")
               for call in calls), calls
    assert not any("locks.py" in call for call in calls), calls


def test_targeted_submit_daemon_argv_and_resources(tmp_path):
    """--new/--only 提交为 targeted 模式：1 slot、资源模板、daemon argv 透传选择参数。"""
    env = _env(tmp_path)
    state = tmp_path / "state"
    _write_fast_config(state)
    wt = make_worktree(tmp_path, sleep=0.05)
    nodeid = "tests/xhan_helper/test_a.py::test_one"
    with daemon_running(env, tmp_path):
        run_only = tmp_path / "run-only"
        p = run_cli(env, "submit", "--worktree", str(wt), "--only", nodeid,
                    "--only", "tests/xhan_helper/test_a.py::test_two",
                    "--out-root", str(run_only), "--json")
        assert p.returncode == 0, p.stderr
        job = json.loads(p.stdout)["id"]
        w = run_cli(env, "wait", job, "--json")
        assert w.returncode == 0, w.stderr
        data = json.loads(w.stdout)
        assert data["mode"] == "targeted" and data["resolved_mode"] == "targeted"
        logs = run_cli(env, "logs", job, "--tail", "50").stdout
        assert "fake args: --targeted --slots 1" in logs
        assert f"--only {nodeid}" in logs
        store = QueueStore.open_existing(queue_store.db_path_for(state))
        try:
            row = store.get_job(job)
            req = json.loads(row["request_json"])
            res = json.loads(row["resources_json"])
        finally:
            store.close()
        assert req["select"] == {"kind": "only", "nodeids": [nodeid,
                                                              "tests/xhan_helper/test_a.py::test_two"]}
        assert req["slots"] == 1 and res["slots"] == 1
        assert req["retry"] == 0, "定向模式默认不自动重跑"
        assert "--retry 0" in logs, "targeted 默认快照 retry=0 传给 daemon"
        assert data["metrics"] and data["metrics"][0]["effective_slots"] == 1

        run_new = tmp_path / "run-new"
        p2 = run_cli(env, "submit", "--worktree", str(wt), "--new", "--base", "main",
                     "--out-root", str(run_new), "--json")
        assert p2.returncode == 0, p2.stderr
        job2 = json.loads(p2.stdout)["id"]
        w2 = run_cli(env, "wait", job2, "--json")
        assert w2.returncode == 0, w2.stderr
        logs2 = run_cli(env, "logs", job2, "--tail", "50").stdout
        assert "fake args: --targeted --slots 1" in logs2
        assert "--new --base main" in logs2
        store = QueueStore.open_existing(queue_store.db_path_for(state))
        try:
            req2 = json.loads(store.get_job(job2)["request_json"])
        finally:
            store.close()
        assert req2["select"] == {"kind": "new", "base": "main"}
        assert req2["retry"] == 0

        p3 = run_cli(env, "submit", "--worktree", str(wt), "--only", nodeid,
                     "--retry", "1", "--json")
        assert p3.returncode == 0, p3.stderr
        job3 = json.loads(p3.stdout)["id"]
        w3 = run_cli(env, "wait", job3, "--json")
        assert w3.returncode == 0, w3.stderr
        logs3 = run_cli(env, "logs", job3, "--tail", "50").stdout
        assert "--retry 1" in logs3
        store = QueueStore.open_existing(queue_store.db_path_for(state))
        try:
            req3 = json.loads(store.get_job(job3)["request_json"])
        finally:
            store.close()
        assert req3["retry"] == 1, "显式 --retry 1 覆盖 targeted 默认"
