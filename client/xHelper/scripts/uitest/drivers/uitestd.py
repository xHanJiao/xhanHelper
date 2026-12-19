#!/usr/bin/env python3
"""唯一设备队列 daemon + CLI（B12，单机 SQLite）。

命令：
    uitestd submit --worktree . --fast [--wait] [--json]
    uitestd status [JOB_ID] [--history N] [--json]
    uitestd wait JOB_ID [--timeout SEC] [--json]
    uitestd cancel JOB_ID [--force]
    uitestd logs JOB_ID [--tail N] [--follow]
    uitestd report JOB_ID [--open]
    uitestd daemon install|uninstall|status|reload
    uitestd serve
"""

from __future__ import annotations

import argparse
import contextlib
import importlib
import json
import math
import os
import plistlib
import re
import shutil
import signal
import sqlite3
import stat
import subprocess
import sys
import tempfile
import threading
import time
import traceback
from pathlib import Path

from . import inventory, locks, queue_store, resource_guard, settings as settings_mod
from .queue_store import QueueStore, QueueVersionError

DAEMON_VERSION = 1
MODES = ("safe", "fast", "ship", "intrusive", "deep", "regress", "targeted")
ALL_MODES = MODES + ("auto",)
MANIFEST_REL = "client/xHelper/scripts/uitest/QUEUE_CONTRACT.json"
POLL_WAIT_S = 0.25
HEARTBEAT_S = 5.0
IDLE_MIN = 5.0
DEFAULT_QUEUE_CONFIG = {
    "poll_idle_s": 1.0,
    "poll_running_s": 0.5,
    "keep_jobs": 100,
    "keep_profile_samples": 10,
    "recent_peak_count": 3,
    "keep_daemon_events": 200,
    "keep_migration_backups": 3,
}
OVERRIDE_ENV_KEYS = (
    "XHAN_UITEST_QUEUE_TIMEOUT",
    "XHAN_UITEST_LOAD_GUARD",
    "XHAN_UITEST_QUEUE_MAX_ATTEMPTS",
    "XHAN_UITEST_XCODE_JOBS",
)
REQUIRED_TOOLS = (
    "node", "npm", "go", "xcodebuild", "xcrun", "swiftc",
    "agent-desktop", "peekaboo", "caffeinate", "ioreg", "lsof", "df",
    "memory_pressure", "vm_stat", "security", "codesign",
)
TERMINAL_STATUSES = set(queue_store.TERMINAL_STATUSES)


def _target_config():
    return importlib.import_module("uitest.targets.xhan_helper.config")


def _target_workspace():
    return importlib.import_module(str(_target_config().WORKSPACE_MODULE))


def _repo_root() -> Path:
    return Path(__file__).resolve().parents[5]


def _state_dir(value: str | Path | None = None) -> Path:
    return Path(value).expanduser() if value else queue_store.default_state_dir()


def _configure_locks() -> Path:
    try:
        default_dir = _target_config().LOCK_DIR
    except Exception as exc:  # noqa: BLE001 - 目标配置缺失时退化，记录原因
        print(f"[uitestd] warning: 读取默认锁目录失败：{exc}", file=sys.stderr)
        default_dir = Path.home() / "Library/Caches/uitest-locks"
    locks.LOCK_DIR = Path(os.environ.get("XHAN_UITEST_LOCK_DIR") or default_dir)
    return locks.LOCK_DIR


def _daemon_label() -> str:
    return str(_target_config().QUEUE_DAEMON_LABEL)


def _daemon_plist_path() -> Path:
    return Path.home() / "Library/LaunchAgents" / f"{_daemon_label()}.plist"


def _daemon_log_paths() -> tuple[Path, Path]:
    cfg = _target_config()
    log_dir = Path(cfg.QUEUE_DAEMON_LOG_DIR)
    prefix = f"{cfg.APP_NAME}-uitestd"
    return log_dir / f"{prefix}.out.log", log_dir / f"{prefix}.err.log"


def _log_stderr(message: str) -> None:
    print(message, file=sys.stderr)


def _env_log(message: str) -> None:
    print(message, flush=True)


# ---------- config ----------


def _default_app_config(app_id: str) -> dict:
    return {
        "timeouts": {mode: resource_guard.DEFAULT_TIMEOUTS[mode] for mode in MODES},
        "resource_guard": resource_guard.merge_resource_guard(None),
    }


def default_config(app_id: str | None = None) -> dict:
    app = app_id or queue_store.default_app_id()
    return {
        "version": 1,
        "queue": dict(DEFAULT_QUEUE_CONFIG),
        "apps": {app: _default_app_config(app)},
    }


def _is_number(value) -> bool:
    return isinstance(value, (int, float)) and not isinstance(value, bool) and math.isfinite(float(value))


def validate_config(raw) -> tuple[dict | None, list[str], list[str]]:
    warnings: list[str] = []
    errors: list[str] = []
    if not isinstance(raw, dict):
        return None, warnings, ["config.json 顶层必须是 JSON 对象"]
    for key in raw:
        if key not in ("version", "queue", "apps"):
            warnings.append(f"config.json: 未知顶层配置项 {key}（忽略）")
    version = raw.get("version", 1)
    if isinstance(version, bool) or not isinstance(version, int) or version != 1:
        errors.append(f"config.json.version 必须是 1：{version!r}")
    queue = dict(DEFAULT_QUEUE_CONFIG)
    q_raw = raw.get("queue", {})
    if not isinstance(q_raw, dict):
        errors.append("config.json.queue 必须是对象")
        q_raw = {}
    int_fields = ("keep_jobs", "keep_profile_samples", "recent_peak_count",
                  "keep_daemon_events", "keep_migration_backups")
    for key, value in q_raw.items():
        if key not in DEFAULT_QUEUE_CONFIG:
            warnings.append(f"config.json.queue: 未知配置项 {key}（忽略）")
            continue
        if key in int_fields:
            if isinstance(value, bool) or not isinstance(value, int) or value < 1:
                errors.append(f"config.json.queue.{key} 必须是 >=1 的整数：{value!r}")
            else:
                queue[key] = value
        else:
            if not _is_number(value) or float(value) <= 0:
                errors.append(f"config.json.queue.{key} 必须是 >0 的数字：{value!r}")
            else:
                queue[key] = float(value)
    apps_raw = raw.get("apps", {})
    if not isinstance(apps_raw, dict):
        errors.append("config.json.apps 必须是对象")
        apps_raw = {}
    default_app = queue_store.default_app_id()
    apps_raw = dict(apps_raw)
    if not apps_raw:
        apps_raw = {default_app: {}}
    elif default_app not in apps_raw:
        apps_raw[default_app] = {}
    apps_norm: dict[str, dict] = {}
    for app_id, app_raw in apps_raw.items():
        if not isinstance(app_id, str) or not app_id:
            errors.append(f"config.json.apps 的 key 必须是非空字符串：{app_id!r}")
            continue
        if app_raw is None:
            app_raw = {}
        if not isinstance(app_raw, dict):
            errors.append(f"config.json.apps.{app_id} 必须是对象")
            continue
        for key in app_raw:
            if key not in ("timeouts", "resource_guard"):
                warnings.append(f"config.json.apps.{app_id}: 未知配置项 {key}（忽略）")
        t_raw = app_raw.get("timeouts", {})
        timeouts = {mode: resource_guard.DEFAULT_TIMEOUTS[mode] for mode in MODES}
        if not isinstance(t_raw, dict):
            errors.append(f"config.json.apps.{app_id}.timeouts 必须是对象")
        else:
            for mode, value in t_raw.items():
                if mode not in timeouts:
                    warnings.append(f"config.json.apps.{app_id}.timeouts: 未知 mode {mode}（忽略）")
                    continue
                if not _is_number(value) or float(value) <= 0:
                    errors.append(f"config.json.apps.{app_id}.timeouts.{mode} 必须是 >0 的数字：{value!r}")
                else:
                    timeouts[mode] = value if isinstance(value, int) else float(value)
        rg, rg_warn, rg_errors = resource_guard.validate_resource_guard(
            app_raw.get("resource_guard", {}), f"config.json.apps.{app_id}.resource_guard")
        warnings.extend(rg_warn)
        errors.extend(rg_errors)
        apps_norm[app_id] = {"timeouts": timeouts, "resource_guard": rg}
    normalized = {"version": 1, "queue": queue, "apps": apps_norm}
    return normalized, warnings, errors


def _write_default_config(path: Path, app_id: str | None = None) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    try:
        os.chmod(path.parent, 0o700)
    except OSError as exc:
        print(f"[uitestd] warning: chmod {path.parent} 失败：{exc}", file=sys.stderr)
    tmp = path.with_name(path.name + f".tmp.{os.getpid()}")
    tmp.write_text(json.dumps(default_config(app_id), ensure_ascii=False, indent=2) + "\n",
                   encoding="utf-8")
    os.chmod(tmp, 0o600)
    os.replace(tmp, path)


def load_config_file(state_dir: Path, *, create: bool = True,
                     log=None) -> tuple[dict | None, list[str], list[str]]:
    path = queue_store.config_path_for(state_dir)
    if not path.is_file():
        if create:
            _write_default_config(path)
        raw = default_config()
        normalized, warnings, errors = validate_config(raw)
        return normalized, warnings, errors
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        return None, [], [f"config.json 读取/解析失败：{exc}"]
    normalized, warnings, errors = validate_config(data)
    if log is not None:
        for warning in warnings:
            log(f"[uitestd] config warning: {warning}")
    return normalized, warnings, errors


def app_config(config: dict, app_id: str | None = None) -> dict:
    app = app_id or queue_store.default_app_id()
    apps = config.get("apps") or {}
    if app in apps:
        return apps[app]
    return _default_app_config(app)


# ---------- daemon environment ----------


def is_sensitive_key(key: str) -> bool:
    upper = key.upper()
    return (upper.endswith("_API_KEY") or "TOKEN" in upper
            or "PASSWORD" in upper or "SECRET" in upper)


def parse_daemon_env(path: Path) -> dict:
    if not path.is_file():
        return {}
    try:
        st = path.stat()
    except OSError as exc:
        raise ValueError(f"读取 {path} 失败：{exc}") from exc
    if stat.S_IMODE(st.st_mode) & 0o077:
        raise ValueError(f"{path} 权限必须是 0600（当前 {oct(stat.S_IMODE(st.st_mode))}）")
    overrides: dict[str, str] = {}
    for lineno, raw_line in enumerate(path.read_text(encoding="utf-8").splitlines(), 1):
        line = raw_line.strip()
        if not line or line.startswith("#"):
            continue
        if line.startswith("export "):
            line = line[len("export "):].strip()
        if "=" not in line:
            raise ValueError(f"{path}:{lineno} 不是 KEY=VALUE")
        key, value = line.split("=", 1)
        key = key.strip()
        if not re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]*", key):
            raise ValueError(f"{path}:{lineno} 非法变量名：{key!r}")
        if is_sensitive_key(key):
            raise ValueError(f"{path}:{lineno} 含敏感/密钥键 {key}；密钥只能放 worktree 的 server/.env 或 Keychain")
        overrides[key] = value.strip()
    return overrides


def _user_name() -> str:
    try:
        import pwd
        return pwd.getpwuid(os.getuid()).pw_name
    except (ImportError, KeyError):
        return os.environ.get("USER") or "user"


def _baseline_path(home: str) -> str:
    entries = [
        "/opt/homebrew/bin",
        "/usr/local/bin",
        str(Path(home) / "go/bin"),
        "/usr/bin",
        "/bin",
        "/usr/sbin",
        "/sbin",
    ]
    return ":".join(entries)


def build_daemon_env(source: dict | None = None, overrides: dict | None = None,
                     *, home: str | None = None, user: str | None = None,
                     logname: str | None = None) -> dict:
    """只组装白名单环境（不复制调用者任意变量；密钥永不进入）。"""
    src = dict(os.environ if source is None else source)
    home_val = home or src.get("HOME") or str(Path.home())
    user_val = user or src.get("USER") or _user_name()
    logname_val = logname or src.get("LOGNAME") or user_val
    env: dict[str, str] = {
        "HOME": str(home_val),
        "USER": str(user_val),
        "LOGNAME": str(logname_val),
        "TMPDIR": str(src.get("TMPDIR") or "/tmp"),
        "PATH": _baseline_path(str(home_val)),
        "LANG": str(src.get("LANG") or "en_US.UTF-8"),
    }
    for key in ("LC_ALL", "LC_CTYPE"):
        if src.get(key):
            env[key] = str(src[key])
    for key in OVERRIDE_ENV_KEYS:
        if src.get(key):
            env[key] = str(src[key])
    for key, value in (overrides or {}).items():
        if key == "PATH":
            merged: list[str] = []
            for entry in str(value).split(":") + env["PATH"].split(":"):
                if entry and entry not in merged:
                    merged.append(entry)
            env["PATH"] = ":".join(merged)
        else:
            env[key] = str(value)
    return env


def _runtime_env(state_dir: Path, log=None) -> tuple[dict, dict]:
    try:
        overrides = parse_daemon_env(queue_store.daemon_env_path_for(state_dir))
    except ValueError as exc:
        raise ValueError(str(exc)) from exc
    env = build_daemon_env(os.environ, overrides)
    return env, overrides


# ---------- preflight / TCC ----------


def _default_run(cmd: list[str], timeout: float = 10.0, env: dict | None = None):
    return subprocess.run(cmd, capture_output=True, text=True, timeout=timeout, env=env)


def preflight(*, env: dict | None = None, which_fn=None, run_fn=None,
              screen_locked_fn=None, disk_free_gb_fn=None,
              state_dir: Path | None = None) -> dict:
    env = dict(env if env is not None else build_daemon_env())
    path = env.get("PATH", "")
    which = which_fn or (lambda name, search_path=None: shutil.which(name, path=search_path))
    run = run_fn or (lambda cmd, timeout=10.0: _default_run(cmd, timeout=timeout, env=env))
    errors: list[str] = []
    warnings: list[str] = []
    checks: dict[str, object] = {}
    missing = [tool for tool in REQUIRED_TOOLS if not which(tool, path)]
    checks["missing_tools"] = missing
    if missing:
        errors.append("缺少必需命令：" + ", ".join(missing) + "（可用 brew install 安装）")
    python3 = which("python3", path)
    if not python3:
        errors.append("缺少 python3")
        checks["pytest"] = False
    else:
        try:
            proc = run([python3, "-m", "pytest", "--version"], timeout=30.0)
            pytest_ok = proc.returncode == 0
        except (OSError, subprocess.SubprocessError) as exc:
            pytest_ok = False
            warnings.append(f"pytest 检查失败：{exc}")
        checks["pytest"] = pytest_ok
        if not pytest_ok:
            errors.append("python3 -m pytest 不可用（python3 -m pip install --user pytest）")
    signing_ok = False
    security = which("security", path)
    if security:
        try:
            proc = run([security, "find-identity", "-v", "-p", "codesigning"], timeout=30.0)
            signing_ok = proc.returncode == 0 and "Apple Development" in (proc.stdout or "")
        except (OSError, subprocess.SubprocessError) as exc:
            warnings.append(f"签名身份检查失败：{exc}")
    checks["signing"] = signing_ok
    if not signing_ok:
        errors.append("钥匙串里没有 Apple Development 签名身份（security find-identity -v -p codesigning）")
    aqua_ok = False
    try:
        proc = run(["launchctl", "managername"], timeout=10.0)
        aqua_ok = proc.returncode == 0 and (proc.stdout or "").strip() == "Aqua"
    except (OSError, subprocess.SubprocessError) as exc:
        warnings.append(f"Aqua 会话检查失败：{exc}")
    checks["aqua"] = aqua_ok
    if not aqua_ok:
        errors.append("当前不是 Aqua 图形登录会话（LaunchAgent 需要图形会话）")
    try:
        locked = bool((screen_locked_fn or resource_guard.screen_is_locked)())
    except Exception as exc:  # noqa: BLE001 - 巡检失败按未锁降级并记录
        locked = False
        warnings.append(f"屏幕锁定检查失败：{exc}")
    checks["screen_locked"] = locked
    if locked:
        errors.append("屏幕已锁定；先解锁再安装/启动")
    try:
        disk_free = float(disk_free_gb_fn() if disk_free_gb_fn else
                          shutil.disk_usage("/System/Volumes/Data").free / (1024 ** 3))
    except OSError as exc:
        disk_free = 0.0
        warnings.append(f"磁盘空间检查失败：{exc}")
    checks["disk_free_gb"] = round(disk_free, 1)
    if disk_free < 15.0:
        errors.append(f"磁盘可用空间不足 15G（当前 {disk_free:.1f}G）")
    sd = Path(state_dir) if state_dir else queue_store.default_state_dir()
    perm_ok = False
    try:
        sd.mkdir(parents=True, exist_ok=True)
        os.chmod(sd, 0o700)
        perm_ok = stat.S_IMODE(sd.stat().st_mode) == 0o700
    except OSError as exc:
        warnings.append(f"状态目录检查失败：{exc}")
    checks["state_dir_0700"] = perm_ok
    if not perm_ok:
        errors.append(f"状态目录权限不是 0700：{sd}")
    return {"ok": not errors, "errors": errors, "warnings": warnings, "checks": checks,
            "path": path, "disk_free_gb": round(disk_free, 1)}


def run_tcc_probe(*, env: dict | None = None, run_fn=None, which_fn=None) -> dict:
    """由 launchd/当前进程实际做一次 AX 读取、截图与 System Events Esc。"""
    env = dict(env if env is not None else build_daemon_env())
    path = env.get("PATH", "")
    which = which_fn or (lambda name, search_path=None: shutil.which(name, path=search_path))
    run = run_fn or (lambda cmd, timeout=15.0: _default_run(cmd, timeout=timeout, env=env))
    checks: dict[str, dict] = {}

    ax_ok = False
    ax_detail = ""
    exe = which("agent-desktop", path) or "agent-desktop"
    try:
        proc = run([exe, "list-windows"], timeout=20.0)
        ax_detail = ((proc.stdout or "")[:200] + (proc.stderr or "")[:200]).strip()
        try:
            payload = json.loads((proc.stdout or "").strip() or "{}")
            ax_ok = proc.returncode == 0 and bool(payload.get("ok"))
        except json.JSONDecodeError:
            ax_ok = False
    except (OSError, subprocess.SubprocessError) as exc:
        ax_detail = str(exc)
    checks["ax"] = {"ok": ax_ok, "detail": ax_detail}

    shot_ok = False
    shot_detail = ""
    tmp_name = ""
    try:
        handle, tmp_name = tempfile.mkstemp(prefix="uitestd-tcc-", suffix=".png")
        os.close(handle)
        proc = run(["screencapture", "-x", tmp_name], timeout=15.0)
        size = os.path.getsize(tmp_name) if os.path.isfile(tmp_name) else 0
        shot_ok = proc.returncode == 0 and size > 0
        shot_detail = f"rc={proc.returncode} size={size} {((proc.stderr or '')[:160]).strip()}"
    except (OSError, subprocess.SubprocessError) as exc:
        shot_detail = str(exc)
    finally:
        if tmp_name:
            with contextlib.suppress(OSError):
                os.unlink(tmp_name)
    checks["screenshot"] = {"ok": shot_ok, "detail": shot_detail}

    osascript_ok = False
    osascript_detail = ""
    oa = which("osascript", path) or "osascript"
    try:
        proc = run([oa, "-e", 'tell application "System Events" to key code 53'], timeout=15.0)
        osascript_ok = proc.returncode == 0
        osascript_detail = ((proc.stderr or "") + (proc.stdout or ""))[:200].strip()
    except (OSError, subprocess.SubprocessError) as exc:
        osascript_detail = str(exc)
    checks["system_events_esc"] = {"ok": osascript_ok, "detail": osascript_detail}

    ok = ax_ok and shot_ok and osascript_ok
    return {"ok": ok, "checks": checks, "at": time.time()}


def _preflight_state_path(state_dir: Path) -> Path:
    return state_dir / "preflight.json"


def save_preflight_state(state_dir: Path, preflight_result: dict, tcc_result: dict) -> None:
    payload = {"at": time.time(), "preflight": preflight_result, "tcc": tcc_result}
    path = _preflight_state_path(state_dir)
    tmp = path.with_name(path.name + f".tmp.{os.getpid()}")
    tmp.write_text(json.dumps(payload, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    os.chmod(tmp, 0o600)
    os.replace(tmp, path)


def load_preflight_state(state_dir: Path) -> dict | None:
    path = _preflight_state_path(state_dir)
    if not path.is_file():
        return None
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
        return data if isinstance(data, dict) else None
    except (OSError, json.JSONDecodeError) as exc:
        _log_stderr(f"[uitestd] warning: 读取 {path} 失败：{exc}")
        return None


# ---------- LaunchAgent ----------


def helper_app_path(state_dir: Path) -> Path:
    cfg = _target_config()
    return state_dir / "helper" / str(cfg.QUEUE_HELPER_APP_NAME)


def helper_binary_path(state_dir: Path) -> Path:
    return helper_app_path(state_dir) / "Contents/MacOS/uitestd-helper"


def _helper_info_plist() -> bytes:
    cfg = _target_config()
    payload = {
        "CFBundleIdentifier": str(cfg.QUEUE_HELPER_BUNDLE_ID),
        "CFBundleName": str(cfg.QUEUE_HELPER_APP_NAME).removesuffix(".app"),
        "CFBundleDisplayName": str(cfg.QUEUE_HELPER_APP_NAME).removesuffix(".app"),
        "CFBundleExecutable": "uitestd-helper",
        "CFBundlePackageType": "APPL",
        "CFBundleInfoDictionaryVersion": "6.0",
        "CFBundleShortVersionString": "1.0",
        "CFBundleVersion": "1",
        "LSUIElement": True,
        "NSHighResolutionCapable": True,
        "LSMinimumSystemVersion": "13.0",
    }
    return plistlib.dumps(payload, fmt=plistlib.FMT_XML)


def _signing_identity(env: dict) -> str:
    security = shutil.which("security", path=env.get("PATH", "")) or "security"
    try:
        proc = subprocess.run([security, "find-identity", "-v", "-p", "codesigning"],
                              capture_output=True, text=True, timeout=30, env=env)
    except (OSError, subprocess.SubprocessError):
        return "-"
    if proc.returncode != 0:
        return "-"
    for line in proc.stdout.splitlines():
        if "Apple Development" in line and '"' in line:
            return line.split('"')[1]
    return "-"


def build_helper_app(state_dir: Path, *, env: dict | None = None,
                     run_fn=None, force: bool = False, log=_env_log) -> Path:
    """在固定路径构建/更新 helper .app（TCC 授权归属；签名 Apple Development）。"""
    cfg = _target_config()
    state_dir.mkdir(parents=True, exist_ok=True)
    with contextlib.suppress(OSError):
        os.chmod(state_dir, 0o700)
    app = helper_app_path(state_dir)
    with contextlib.suppress(OSError):
        os.chmod(app.parent, 0o700)
    binary = helper_binary_path(state_dir)
    contents = app / "Contents"
    plist_path = contents / "Info.plist"
    source = Path(cfg.QUEUE_HELPER_SOURCE)
    info = _helper_info_plist()
    need_build = force or not binary.is_file() or not plist_path.is_file()
    if not need_build:
        try:
            need_build = (plist_path.read_bytes() != info
                          or source.stat().st_mtime > binary.stat().st_mtime)
        except OSError:
            need_build = True
    if not need_build:
        return binary
    if not source.is_file():
        raise FileNotFoundError(f"helper 源文件不存在：{source}")
    contents.joinpath("MacOS").mkdir(parents=True, exist_ok=True)
    plist_path.write_bytes(info)
    compile_env = dict(env or build_daemon_env())
    which = lambda name, search_path=None: shutil.which(name, path=search_path)
    swiftc = which("swiftc", compile_env.get("PATH", "")) or which("xcrun", compile_env.get("PATH", ""))
    if not swiftc:
        raise FileNotFoundError("找不到 swiftc/xcrun，无法构建 TCC helper")
    if Path(swiftc).name == "xcrun":
        cmd = [swiftc, "swiftc", "-O", "-o", str(binary), str(source)]
    else:
        cmd = [swiftc, "-O", "-o", str(binary), str(source)]
    if run_fn is not None:
        proc = run_fn(cmd, timeout=180.0)
    else:
        proc = subprocess.run(cmd, capture_output=True, text=True, timeout=180, env=compile_env)
    if proc.returncode != 0:
        raise RuntimeError(f"helper 编译失败（rc={proc.returncode}）：{((proc.stderr or '') + (proc.stdout or ''))[-600:]}")
    os.chmod(binary, 0o755)
    identity = _signing_identity(compile_env)
    sign_cmd = ["codesign", "--force", "--sign", identity]
    if run_fn is not None:
        signed = run_fn(sign_cmd + [str(app)], timeout=120.0)
        verified = run_fn(["codesign", "--verify", "--strict", str(app)], timeout=60.0)
    else:
        signed = subprocess.run(sign_cmd + [str(app)], capture_output=True, text=True,
                                timeout=120, env=compile_env)
        verified = subprocess.run(["codesign", "--verify", "--strict", str(app)],
                                  capture_output=True, text=True, timeout=60, env=compile_env)
    if signed.returncode != 0 or verified.returncode != 0:
        raise RuntimeError("helper codesign 失败：" + ((signed.stderr or "") + (verified.stderr or ""))[-400:])
    log(f"[uitestd] helper 已构建：{app}（签名：{identity}）")
    return binary


def probe_tcc_via_launchd(helper_bin: Path, wrapper: Path, env: dict, *,
                          uid: int | None = None, run_fn=None,
                          plist_path: Path | None = None,
                          work_dir: Path | None = None) -> dict:
    """通过 launchd 临时 job 启动 helper 实跑 TCC 探针，确认授权归属。"""
    label = f"{_daemon_label()}.tccprobe"
    plist_file = plist_path or (Path.home() / "Library/LaunchAgents" / f"{label}.plist")
    tmp_dir = work_dir or Path(tempfile.mkdtemp(prefix="uitestd-tcc-"))
    tmp_dir.mkdir(parents=True, exist_ok=True)
    out_path = tmp_dir / "probe.out"
    err_path = tmp_dir / "probe.err"
    with contextlib.suppress(OSError):
        if out_path.exists():
            out_path.unlink()
        if err_path.exists():
            err_path.unlink()
    payload = {
        "Label": label,
        "ProgramArguments": [str(helper_bin), str(wrapper), "daemon", "tcc-probe"],
        "RunAtLoad": True,
        "KeepAlive": False,
        "ProcessType": "Background",
        "LimitLoadToSessionType": "Aqua",
        "EnvironmentVariables": {
            key: str(env[key])
            for key in ("HOME", "USER", "LOGNAME", "TMPDIR", "LANG", "PATH")
            if key in env
        },
        "StandardOutPath": str(out_path),
        "StandardErrorPath": str(err_path),
    }
    user_uid = _uid() if uid is None else int(uid)
    plist_file.parent.mkdir(parents=True, exist_ok=True)
    plist_file.write_bytes(plistlib.dumps(payload, fmt=plistlib.FMT_XML))
    result: dict = {"ok": False, "checks": {}, "at": time.time(), "via": "launchd"}
    try:
        _launchctl_run(run_fn, ["launchctl", "bootout", f"gui/{user_uid}/{label}"])
        boot = _launchctl_run(run_fn, ["launchctl", "bootstrap", f"gui/{user_uid}", str(plist_file)],
                              timeout=30.0)
        if boot.returncode != 0:
            result["error"] = f"bootstrap 失败（rc={boot.returncode}）：{(boot.stderr or '').strip()}"
            return result
        deadline = time.monotonic() + 90.0
        parsed = None
        while time.monotonic() < deadline:
            if out_path.is_file():
                text = out_path.read_text(encoding="utf-8", errors="replace").strip()
                if text:
                    try:
                        parsed = json.loads(text)
                        break
                    except json.JSONDecodeError:
                        pass
            time.sleep(0.2)
        if parsed is None:
            stderr = err_path.read_text(encoding="utf-8", errors="replace") if err_path.is_file() else ""
            result["error"] = f"launchd 探针 90s 内没有输出 JSON：{stderr[-400:]}"
            return result
        result = parsed if isinstance(parsed, dict) else result
        result["via"] = "launchd"
        return result
    except (OSError, subprocess.SubprocessError) as exc:
        result["error"] = str(exc)
        return result
    finally:
        with contextlib.suppress(OSError, subprocess.SubprocessError):
            _launchctl_run(run_fn, ["launchctl", "bootout", f"gui/{user_uid}/{label}"])
        with contextlib.suppress(OSError):
            if plist_file.exists():
                plist_file.unlink()


def build_plist(*, label: str, program_args: list[str], env: dict,
                out_log: Path, err_log: Path) -> bytes:
    env_whitelist = {
        key: str(env[key])
        for key in ("HOME", "USER", "LOGNAME", "TMPDIR", "LANG", "PATH")
        if key in env
    }
    payload = {
        "Label": label,
        "ProgramArguments": list(program_args),
        "RunAtLoad": True,
        "KeepAlive": True,
        "ThrottleInterval": 10,
        "ProcessType": "Background",
        "LimitLoadToSessionType": "Aqua",
        "EnvironmentVariables": env_whitelist,
        "StandardOutPath": str(out_log),
        "StandardErrorPath": str(err_log),
    }
    return plistlib.dumps(payload, fmt=plistlib.FMT_XML)


def _uid() -> int:
    return os.getuid()


def _launchctl_run(run_fn, cmd: list[str], timeout: float = 30.0):
    if run_fn is not None:
        return run_fn(cmd, timeout=timeout)
    return subprocess.run(cmd, capture_output=True, text=True, timeout=timeout)


def _daemon_lock_held() -> bool:
    _configure_locks()
    try:
        fd = locks.acquire("daemon", timeout=0)
    except SystemExit:
        return True
    else:
        os.close(fd)
        return False


def _pid_alive(pid: int | None) -> bool:
    if not pid or int(pid) <= 0:
        return False
    try:
        os.kill(int(pid), 0)
        return True
    except ProcessLookupError:
        return False
    except PermissionError:
        return True


def _existing_store(state_dir: Path, log=None) -> QueueStore | None:
    path = queue_store.db_path_for(state_dir)
    if not path.is_file():
        return None
    try:
        return QueueStore.open_existing(path, log=log or _log_stderr)
    except (QueueVersionError, sqlite3.Error, OSError) as exc:
        (log or _log_stderr)(f"[uitestd] error: 打开队列库失败：{exc}")
        return None


def daemon_active(state_dir: Path) -> bool:
    if not _daemon_lock_held():
        return False
    store = _existing_store(state_dir)
    if store is None:
        return False
    try:
        state = store.daemon_state()
        return bool(state and _pid_alive(state.get("pid")))
    finally:
        store.close()


def probe_status(state_dir: Path) -> tuple[str, str]:
    """区分 active / inactive / unknown；锁被持有但队列库不可读时不能当 inactive 放行。"""
    if not _daemon_lock_held():
        return "inactive", ""
    store = _existing_store(state_dir)
    if store is None:
        return "unknown", "daemon 锁已被持有但队列库不可读"
    try:
        state = store.daemon_state()
    finally:
        store.close()
    if not state or not _pid_alive(state.get("pid")):
        return "unknown", "daemon 锁已被持有但 daemon_state 缺失或 pid 不存活"
    return "active", ""


def probe_daemon(state_dir: Path | None = None) -> bool:
    return probe_status(_state_dir(state_dir))[0] == "active"


# ---------- CLI helpers ----------


def _mode_flags_from_args(args) -> str | None:
    return getattr(args, "mode", None)


def _validate_only_nodeid(value) -> str:
    if not isinstance(value, str) or not value or len(value) > 512:
        raise ValueError(f"--only 不是合法 nodeid：{value!r}")
    if any(ch in value for ch in "\r\n\0") or value.startswith("-"):
        raise ValueError(f"--only 不是合法 nodeid：{value!r}")
    if "::" not in value:
        raise ValueError(f"--only 需提供 pytest nodeid（文件::用例）：{value!r}")
    file_part, _ = value.split("::", 1)
    if not file_part.startswith("tests/xhan_helper/") or not file_part.endswith(".py"):
        raise ValueError(f"--only 只接受 tests/xhan_helper/ 下的 pytest nodeid：{value!r}")
    if ".." in Path(file_part).parts:
        raise ValueError(f"--only 路径不能包含 ..：{value!r}")
    return value


def _submit_selection(args) -> tuple[str | None, dict | None]:
    """解析 --new/--only/--base：返回 (mode, select)；命令行参数冲突抛 ValueError。"""
    explicit_mode = _mode_flags_from_args(args)
    new = bool(getattr(args, "new", False))
    only = list(getattr(args, "only", None) or [])
    base_flag = getattr(args, "base", None)
    if not new and not only:
        if base_flag is not None:
            raise ValueError("--base 只能配合 --new 使用")
        return explicit_mode or "safe", None
    if explicit_mode:
        raise ValueError("--new/--only 不能与 --safe/--fast/--ship/--intrusive/--deep/--regress/--auto 同时使用")
    if new and only:
        raise ValueError("--new 与 --only 不能同时使用")
    if new:
        base_ref = inventory.validate_base_ref(base_flag if base_flag is not None else "main")
        return "targeted", {"kind": "new", "base": base_ref}
    if base_flag is not None:
        raise ValueError("--base 只能配合 --new 使用")
    nodes = list(dict.fromkeys(_validate_only_nodeid(item) for item in only))
    return "targeted", {"kind": "only", "nodeids": nodes}


def _worktree_manifest_problem(worktree: Path) -> tuple[str | None, dict | None]:
    manifest = worktree / MANIFEST_REL
    if not manifest.is_file():
        return ("该 worktree 代码不支持队列（缺 QUEUE_CONTRACT.json）；请先合并 main 再提交", None)
    try:
        data = json.loads(manifest.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        return (f"读取 QUEUE_CONTRACT.json 失败：{exc}", None)
    if not isinstance(data, dict):
        return ("QUEUE_CONTRACT.json 必须是 JSON 对象", None)
    if data.get("contract") != 1:
        return (f"QUEUE_CONTRACT.json 的 contract 版本不受支持：{data.get('contract')!r}（需要 1）", None)
    supported = {queue_store.default_app_id()}
    app_id = data.get("app_id")
    if app_id not in supported:
        return (f"不支持的 app_id：{app_id!r}（v1 只支持 {sorted(supported)}）", None)
    runner = data.get("runner")
    if not isinstance(runner, str) or not runner:
        return ("QUEUE_CONTRACT.json 缺少 runner", None)
    runner_path = Path(runner)
    if runner_path.is_absolute() or ".." in runner_path.parts:
        return (f"QUEUE_CONTRACT.json 的 runner 必须是无 .. 的相对路径：{runner!r}", None)
    if not (worktree / runner_path).is_file():
        return (f"runner 文件不存在：{worktree / runner_path}", None)
    return None, {"app_id": app_id, "runner": runner}


def _read_json_object(path: Path) -> dict:
    if not path.is_file():
        return {}
    data = json.loads(path.read_text(encoding="utf-8"))
    if not isinstance(data, dict):
        raise ValueError(f"{path} 必须是 JSON 对象")
    return data


def _validate_positive_int(value, label: str, minimum: int = 1) -> int:
    if isinstance(value, bool) or not isinstance(value, int) or value < minimum:
        raise ValueError(f"{label} 必须是 >= {minimum} 的整数：{value!r}")
    return value


def _build_submit_resources(mode: str, slots: int | None, mem_hint: int | None,
                            config: dict, app_id: str) -> dict:
    templates = (app_config(config, app_id).get("resource_guard") or {}).get("mode_templates") or {}
    template = templates.get(mode) if mode != "auto" else None
    return {
        "slots": None if slots is None else int(slots),
        "fixed_mem_mb": template.get("fixed_mem_mb") if template else None,
        "slot_mem_mb": template.get("slot_mem_mb") if template else None,
        "needs_exclusive_input": mode in ("intrusive", "deep"),
        "build": True,
        "mem_hint_mb": mem_hint,
    }


def cmd_probe(args) -> int:
    status, detail = probe_status(_state_dir())
    if status == "active":
        print("active")
        return 0
    if status == "inactive":
        print("inactive")
        return 1
    print(f"error: {detail}", file=sys.stderr)
    print("unknown")
    return 2


def cmd_submit(args) -> int:
    state_dir = _state_dir()
    worktree_raw = Path(args.worktree or ".").expanduser()
    try:
        worktree = worktree_raw.resolve(strict=True)
    except OSError as exc:
        print(f"error: worktree 不存在：{worktree_raw}（{exc}）", file=sys.stderr)
        return 2
    if not worktree.is_dir():
        print(f"error: worktree 不是目录：{worktree}", file=sys.stderr)
        return 2
    problem, manifest = _worktree_manifest_problem(worktree)
    if problem:
        print(f"error: {problem}", file=sys.stderr)
        return 2
    try:
        mode, select = _submit_selection(args)
    except ValueError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 2
    if args.slots is not None:
        try:
            _validate_positive_int(args.slots, "--slots", 1)
        except ValueError as exc:
            print(f"error: {exc}", file=sys.stderr)
            return 2
    if mode == "targeted" and args.slots is not None and args.slots != 1:
        print("error: targeted 子集只支持 --slots 1", file=sys.stderr)
        return 2
    if args.retry is not None:
        try:
            _validate_positive_int(args.retry, "--retry", 0)
        except ValueError as exc:
            print(f"error: {exc}", file=sys.stderr)
            return 2
    if args.mem_hint_mb is not None:
        try:
            _validate_positive_int(args.mem_hint_mb, "--mem-hint-mb", 1)
        except ValueError as exc:
            print(f"error: {exc}", file=sys.stderr)
            return 2
    if args.timeout is not None and (not _is_number(args.timeout) or float(args.timeout) <= 0):
        print(f"error: --timeout 必须是 >0 的秒数：{args.timeout!r}", file=sys.stderr)
        return 2
    if not daemon_active(state_dir):
        print("error: uitestd daemon 未运行；先跑 uitestd daemon install", file=sys.stderr)
        return 2
    uitest_dir = worktree / "client/xHelper/scripts/uitest"
    try:
        base = _read_json_object(uitest_dir / "uitest.json")
        local = _read_json_object(uitest_dir / "uitest.local.json")
        cli_retry = args.retry
        cfg = settings_mod.resolve(base, local, {}, None, cli_retry)
    except (OSError, ValueError, json.JSONDecodeError) as exc:
        print(f"error: 读取 worktree 配置失败：{exc}", file=sys.stderr)
        return 2
    cli_slots = args.slots
    if cli_slots is not None:
        slots: int | None = int(cli_slots)
    elif mode == "auto":
        slots = None
    elif mode == "fast":
        slots = cfg.fast_app_slots
    elif mode in ("intrusive", "deep", "targeted"):
        slots = 1
    else:
        slots = cfg.app_slots
    retry = cfg.retry_failed if cli_retry is None else int(cli_retry)
    config, warnings, errors = load_config_file(
        state_dir, create=False, log=lambda msg: print(msg, file=sys.stderr))
    if errors or config is None:
        for warning in warnings:
            print(f"warning: {warning}", file=sys.stderr)
        print("warning: daemon config 无效，submit 用内置默认模板估算资源", file=sys.stderr)
        config = default_config()
    resources = _build_submit_resources(mode, slots, args.mem_hint_mb, config,
                                        manifest["app_id"])
    request = {
        "slots": slots,
        "retry": retry,
        "app_slots": cfg.app_slots,
        "fast_app_slots": cfg.fast_app_slots,
        "out_root": (str(Path(args.out_root).expanduser().resolve())
                     if args.out_root else None),
        "keep": bool(args.keep),
        "timeout": float(args.timeout) if args.timeout is not None else None,
    }
    if select is not None:
        request["select"] = select
    store = _existing_store(state_dir)
    if store is None:
        print("error: 队列库未初始化或无法打开；先启动 daemon", file=sys.stderr)
        return 2
    try:
        result = store.enqueue(
            worktree=str(worktree), mode=mode, request=request, resources=resources,
            app_id=manifest["app_id"], runner=manifest["runner"], name=args.name or "",
            allow_duplicate=bool(args.allow_duplicate),
        )
        if args.wait:
            job, code, timed_out = wait_for_job(store, result.id, timeout=None)
            payload = _job_json(store, job) if job is not None else {}
            payload.update({"id": result.id, "deduplicated": result.deduplicated})
            if args.json:
                print(json.dumps(payload, ensure_ascii=False))
            else:
                if result.deduplicated:
                    print(f"提示：已有相同 worktree+mode 的 queued job，复用 {result.id}（deduplicated）",
                          file=sys.stderr)
                print(result.id)
                _print_wait_result(job, timed_out)
            return code
        if args.json:
            print(json.dumps({"id": result.id, "deduplicated": result.deduplicated},
                             ensure_ascii=False))
        else:
            if result.deduplicated:
                print(f"提示：已有相同 worktree+mode 的 queued job，复用 {result.id}（deduplicated）",
                      file=sys.stderr)
            print(result.id)
        return 0
    finally:
        store.close()


def _wait_code(status: str) -> int:
    if status in ("succeeded", "skipped"):
        return 0
    if status in ("failed", "timeout"):
        return 1
    if status in ("canceled", "interrupted"):
        return 3
    return 3


def wait_for_job(store: QueueStore, job_id: str, timeout: float | None = None):
    start = time.monotonic()
    while True:
        job = store.get_job(job_id)
        if job is None:
            return None, 2, False
        if job["status"] in TERMINAL_STATUSES:
            return job, _wait_code(job["status"]), False
        if timeout is not None and time.monotonic() - start >= timeout:
            return job, 124, True
        time.sleep(POLL_WAIT_S)


def _job_result(job: dict) -> dict:
    return {
        "status": job.get("status"),
        "rc": job.get("rc"),
        "report": job.get("report") or "",
        "error": job.get("error") or "",
    }


def _job_json(store: QueueStore | None, job: dict) -> dict:
    payload = dict(job)
    payload["result"] = _job_result(job)
    if store is not None:
        events = store.job_events(job["id"])
        payload["events"] = events
        payload["metrics"] = store.job_metrics(job["id"])
        payload["cleanup_error_count"] = sum(1 for e in events if e["kind"] == "cleanup_error")
    return payload


def _print_wait_result(job: dict | None, timed_out: bool) -> None:
    if job is None:
        print("error: job 不存在", file=sys.stderr)
        return
    if timed_out:
        print(f"wait timeout：job 仍是 {job['status']}", file=sys.stderr)
        return
    print(f"status={job['status']} rc={job.get('rc')}")
    if job.get("report"):
        print(f"report={job['report']}")
    if job.get("error"):
        print(f"error={job['error']}")


def cmd_wait(args) -> int:
    state_dir = _state_dir()
    store = _existing_store(state_dir)
    if store is None:
        print("error: 队列库不存在", file=sys.stderr)
        return 2
    try:
        if args.timeout is not None and (not _is_number(args.timeout) or float(args.timeout) <= 0):
            print(f"error: --timeout 必须是 >0 的秒数", file=sys.stderr)
            return 2
        job, code, timed_out = wait_for_job(store, args.job_id,
                                            float(args.timeout) if args.timeout is not None else None)
        if job is None:
            print(f"error: job 不存在：{args.job_id}", file=sys.stderr)
            return 2
        if args.json:
            payload = _job_json(store, job)
            payload["timed_out"] = timed_out
            print(json.dumps(payload, ensure_ascii=False))
        else:
            _print_wait_result(job, timed_out)
        return code
    finally:
        store.close()


def _waiting_reason_for(state: dict | None, job_id: str) -> str:
    if not state:
        return ""
    try:
        resource = json.loads(state.get("resource_json") or "{}")
    except json.JSONDecodeError:
        return ""
    if not isinstance(resource, dict):
        return ""
    if resource.get("job_id") == job_id and resource.get("detail"):
        return f"{state.get('state')} ({resource.get('detail')})"
    return ""


def _daemon_display(store: QueueStore | None, state_dir: Path) -> dict:
    active = daemon_active(state_dir)
    state = store.daemon_state() if store is not None else None
    lock_held = _daemon_lock_held()
    pid_alive = _pid_alive(state.get("pid")) if state else False
    config_path = queue_store.config_path_for(state_dir)
    config_ok = False
    config_errors: list[str] = []
    if config_path.is_file():
        _, _, config_errors = load_config_file(state_dir, create=False)
        config_ok = not config_errors
    preflight_state = load_preflight_state(state_dir)
    last_unclean = store.last_daemon_event("unclean_exit") if store is not None else None
    last_reload = store.last_daemon_event("config_reload") if store is not None else None
    last_reload_error = (store.last_daemon_event("config_reload_error")
                         if store is not None else None)
    worktree = (state or {}).get("worktree") or ""
    commit = "unknown"
    branch = "unknown"
    if worktree and Path(worktree).is_dir():
        try:
            proc = subprocess.run(["git", "-C", worktree, "rev-parse", "--short", "HEAD"],
                                  capture_output=True, text=True, timeout=5)
            if proc.returncode == 0 and proc.stdout.strip():
                commit = proc.stdout.strip()
            proc = subprocess.run(["git", "-C", worktree, "rev-parse", "--abbrev-ref", "HEAD"],
                                  capture_output=True, text=True, timeout=5)
            if proc.returncode == 0 and proc.stdout.strip():
                branch = proc.stdout.strip()
        except (OSError, subprocess.SubprocessError) as exc:
            _log_stderr(f"[uitestd] warning: 读取 daemon 代码 commit 失败：{exc}")
    code = f"{branch}@{commit}" if commit != "unknown" else "unknown"
    tcc_ok = None
    tcc_failed: list[str] = []
    if preflight_state and isinstance(preflight_state.get("tcc"), dict):
        tcc = preflight_state["tcc"]
        tcc_ok = bool(tcc.get("ok"))
        for name, detail in (tcc.get("checks") or {}).items():
            if isinstance(detail, dict) and not detail.get("ok"):
                tcc_failed.append(name)
    preflight_ok = None
    if preflight_state and isinstance(preflight_state.get("preflight"), dict):
        preflight_ok = bool(preflight_state["preflight"].get("ok"))
    return {
        "active": active,
        "lock_held": lock_held,
        "pid_alive": pid_alive,
        "state_dir": str(state_dir),
        "daemon_state": state,
        "config_path": str(config_path),
        "config_ok": config_ok,
        "config_errors": config_errors,
        "preflight_ok": preflight_ok,
        "tcc_ok": tcc_ok,
        "tcc_failed": tcc_failed,
        "tcc_at": (preflight_state or {}).get("at"),
        "last_unclean_exit": last_unclean,
        "last_config_reload": last_reload,
        "last_config_reload_error": last_reload_error,
        "code": code,
        "worktree": worktree,
        "helper_app": str(helper_app_path(state_dir)),
        "helper_binary": str(helper_binary_path(state_dir)),
    }


def _known_worktrees(store: QueueStore | None) -> list[str]:
    paths: set[str] = set()
    repo = _repo_root()
    if repo.is_dir():
        paths.add(str(repo.resolve()))
    if store is not None:
        try:
            rows = store.conn.execute("SELECT DISTINCT worktree FROM jobs").fetchall()
        except sqlite3.Error as exc:
            _log_stderr(f"[uitestd] warning: 读取 worktree 列表失败：{exc}")
        else:
            for (worktree,) in rows:
                if worktree and Path(worktree).is_dir():
                    paths.add(str(Path(worktree).resolve()))
    return sorted(paths)


def _disk_report(store: QueueStore | None) -> dict:
    """各分支/ worktree 的分支工作区占用与预算（--disk）。"""
    workspace = _target_workspace()
    rows: list[dict] = []
    for worktree in _known_worktrees(store):
        try:
            row = workspace.usage_report(Path(worktree))
        except (OSError, ValueError, RuntimeError) as exc:
            rows.append({"worktree": worktree, "ok": False, "error": str(exc)})
        else:
            row["worktree"] = worktree
            rows.append(row)
    return {"worktrees": rows}


def _print_disk(disk: dict) -> None:
    rows = disk.get("worktrees") or []
    print("disk:")
    if not rows:
        print("  (无)")
        return
    for row in rows:
        worktree = row.get("worktree") or "?"
        if row.get("error"):
            print(f"  {worktree}  error: {row['error']}")
            continue
        state = "ok" if row.get("ok") else f"OVER +{row.get('over_gb', 0):.2f}G"
        details = " · ".join(
            f"{item['label']} {item['used_gb']:.2f}G" for item in row.get("items") or []
        )
        print(f"  {worktree}  {row['used_gb']:.2f}G / {row['budget_gb']:.1f}G  "
              f"{state}  ({details})")


def _job_summary_line(job: dict, state: dict | None = None, ahead: int | None = None) -> str:
    worktree = Path(job.get("worktree") or "").name or job.get("worktree") or "?"
    mode = job.get("mode") or "?"
    if job["status"] == "queued":
        reason = _waiting_reason_for(state, job["id"])
        ahead_text = "" if ahead is None else f"前面 {ahead} 个"
        bits = [b for b in (ahead_text, reason) if b]
        tail = f" ({'; '.join(bits)})" if bits else ""
        return f"  {job['id']}  queued{tail}  {mode} @ {worktree}"
    if job["status"] == "running":
        return f"  {job['id']}  running  {mode} @ {worktree}  pid={job.get('pid')}"
    seconds = ""
    if job.get("started_at") and job.get("finished_at"):
        seconds = f"{job['finished_at'] - job['started_at']:.0f}s"
    report = job.get("report") or ""
    report_note = report
    if report and not Path(report).is_file():
        report_note = f"{report} (report_missing)"
    elif not report:
        report_note = "(无报告)"
    return (f"  {job['id']}  {job['status']}  {seconds}  {mode} @ {worktree}  "
            f"rc={job.get('rc')}  error={job.get('error') or '-'}  report={report_note}")


def cmd_status(args) -> int:
    state_dir = _state_dir()
    store = _existing_store(state_dir)
    disk = _disk_report(store) if getattr(args, "disk", False) else None
    try:
        if store is None:
            if args.json:
                payload = {"daemon": _daemon_display(None, state_dir),
                           "queue": [], "recent": [], "job": None}
                if disk is not None:
                    payload["disk"] = disk
                print(json.dumps(payload, ensure_ascii=False))
            else:
                display = _daemon_display(None, state_dir)
                print(f"daemon: {'running' if display['active'] else 'not running'}  "
                      f"pid={(display['daemon_state'] or {}).get('pid') or '-'}  "
                      f"state={(display['daemon_state'] or {}).get('state') or '-'}  "
                      f"code={display['code']}")
                if disk is not None:
                    _print_disk(disk)
            return 0
        state = store.daemon_state()
        if args.job_id:
            job = store.get_job(args.job_id)
            if job is None:
                print(f"error: job 不存在：{args.job_id}", file=sys.stderr)
                return 2
            payload = _job_json(store, job)
            if disk is not None:
                payload["disk"] = disk
            if args.json:
                print(json.dumps(payload, ensure_ascii=False))
                return 0
            print(f"{job['id']}  {job['status']}  mode={job['mode']}"
                  + (f" resolved={job['resolved_mode']}" if job.get("resolved_mode") else ""))
            print(f"  worktree={job['worktree']}  runner={job['runner']}")
            print(f"  created={job['created_at']} started={job.get('started_at')} "
                  f"finished={job.get('finished_at')} attempts={job['attempts']}")
            print(f"  rc={job.get('rc')}  error={job.get('error') or '-'}")
            report = job.get("report") or ""
            report_note = report if report and Path(report).is_file() else (
                f"{report} (report_missing)" if report else "(无)")
            print(f"  report={report_note}")
            print(f"  resources={job.get('resources_json')}")
            print(f"  request={job.get('request_json')}")
            cleanup_errors = sum(1 for e in payload["events"] if e["kind"] == "cleanup_error")
            print(f"  cleanup_error={cleanup_errors}")
            for event in payload["events"]:
                suffix = f" {event['message']}" if event["message"] else ""
                print(f"  event {event['kind']}{suffix}")
            if disk is not None:
                _print_disk(disk)
            return 0
        queued = store.queued_fifo()
        recent = store.recent_terminal(max(1, min(int(args.history or 10), 100)))
        display = _daemon_display(store, state_dir)
        if args.json:
            queue_payload = []
            for index, job in enumerate(queued):
                item = dict(job)
                item["ahead"] = index
                item["waiting_reason"] = _waiting_reason_for(state, job["id"])
                queue_payload.append(item)
            payload = {
                "daemon": display,
                "queue": queue_payload,
                "recent": recent,
                "job": None,
            }
            if disk is not None:
                payload["disk"] = disk
            print(json.dumps(payload, ensure_ascii=False))
            return 0
        daemon_state = display["daemon_state"] or {}
        print(f"daemon: {'running' if display['active'] else 'not running'}  "
              f"pid={daemon_state.get('pid') or '-'}  state={daemon_state.get('state') or '-'}  "
              f"code={display['code']}")
        config_status = "ok" if display["config_ok"] else "invalid"
        tcc_status = "unknown" if display["tcc_ok"] is None else ("ok" if display["tcc_ok"] else "fail")
        pf_status = "unknown" if display["preflight_ok"] is None else (
            "ok" if display["preflight_ok"] else "fail")
        unclean = display["last_unclean_exit"]
        unclean_text = "none"
        if unclean:
            unclean_text = f"{time.strftime('%Y-%m-%d %H:%M:%S', time.localtime(unclean['at']))} {unclean['message']}"
        print(f"config: v1 {config_status}   TCC: {tcc_status}   preflight: {pf_status}   "
              f"last_unclean_exit: {unclean_text}")
        print("queue:")
        if not queued:
            print("  (空)")
        for index, job in enumerate(queued):
            print(_job_summary_line(job, state, ahead=index))
        print("recent:")
        if not recent:
            print("  (空)")
        for job in recent:
            print(_job_summary_line(job, state))
        if disk is not None:
            _print_disk(disk)
        return 0
    finally:
        if store is not None:
            store.close()


def cmd_cancel(args) -> int:
    state_dir = _state_dir()
    store = _existing_store(state_dir)
    if store is None:
        print("error: 队列库不存在", file=sys.stderr)
        return 2
    try:
        before = store.get_job(args.job_id)
        if before is None:
            print(f"error: job 不存在：{args.job_id}", file=sys.stderr)
            return 2
        if before["status"] in TERMINAL_STATUSES:
            payload = {"id": before["id"], "status": before["status"],
                       "already_finished": True, "cancel_requested": False}
            if args.json:
                print(json.dumps(payload, ensure_ascii=False))
            else:
                print(f"{before['id']} 已结束（{before['status']}），无需取消")
            return 0
        after = store.cancel(args.job_id, force=bool(args.force))
        requested = after is not None and after["status"] == "running"
        payload = {
            "id": args.job_id,
            "status": after["status"] if after else before["status"],
            "already_finished": False,
            "cancel_requested": requested,
            "force": bool(args.force),
        }
        if args.json:
            print(json.dumps(payload, ensure_ascii=False))
        elif requested:
            print(f"{args.job_id} 运行中：已请求取消" + ("（--force 立即 SIGKILL）" if args.force else ""))
        else:
            print(f"{args.job_id} 已取消（queued）")
        return 0
    finally:
        store.close()


def _print_tail(text: str, tail: int | None) -> None:
    if tail is None:
        sys.stdout.write(text)
        sys.stdout.flush()
        return
    lines = text.splitlines(keepends=True)
    sys.stdout.write("".join(lines[-max(0, tail):]))
    sys.stdout.flush()


def cmd_logs(args) -> int:
    state_dir = _state_dir()
    store = _existing_store(state_dir)
    if store is None:
        print("error: 队列库不存在", file=sys.stderr)
        return 2
    try:
        job = store.get_job(args.job_id)
        if job is None:
            print(f"error: job 不存在：{args.job_id}", file=sys.stderr)
            return 2
        path = queue_store.log_path_for(state_dir, args.job_id)
        if job["status"] == "queued" and not path.is_file():
            state = store.daemon_state()
            reason = _waiting_reason_for(state, job["id"]) or "排队中"
            print(f"还没有日志；当前等待原因：{reason}")
            return 0
        if not path.is_file():
            print(f"error: 没有日志文件：{path}", file=sys.stderr)
            return 1
        data = path.read_text(encoding="utf-8", errors="replace")
        _print_tail(data, args.tail)
        if not args.follow:
            return 0
        offset = path.stat().st_size
        try:
            while True:
                time.sleep(POLL_WAIT_S)
                if path.is_file():
                    size = path.stat().st_size
                    if size > offset:
                        with path.open("r", encoding="utf-8", errors="replace") as fh:
                            fh.seek(offset)
                            chunk = fh.read()
                        sys.stdout.write(chunk)
                        sys.stdout.flush()
                        offset = size
                current = store.get_job(args.job_id)
                if current is None or current["status"] in TERMINAL_STATUSES:
                    if path.is_file():
                        size = path.stat().st_size
                        if size > offset:
                            with path.open("r", encoding="utf-8", errors="replace") as fh:
                                fh.seek(offset)
                                sys.stdout.write(fh.read())
                                sys.stdout.flush()
                            offset = size
                    return 0
        except KeyboardInterrupt:
            return 0
    finally:
        store.close()


def cmd_report(args) -> int:
    state_dir = _state_dir()
    store = _existing_store(state_dir)
    if store is None:
        print("error: 队列库不存在", file=sys.stderr)
        return 2
    try:
        job = store.get_job(args.job_id)
        if job is None:
            print(f"error: job 不存在：{args.job_id}", file=sys.stderr)
            return 2
        report = job.get("report") or ""
        if job["status"] in ("queued", "running"):
            print(f"{job['id']} 还在 {job['status']}，还没有报告")
            return 1
        if not report:
            print(f"report_missing: {job['id']} 没有报告路径（status={job['status']}）")
            return 1
        if not Path(report).is_file():
            print(f"report_missing: {report}")
            return 1
        print(report)
        if args.open:
            try:
                proc = subprocess.run(["open", report], capture_output=True, text=True, timeout=30)
                if proc.returncode != 0:
                    print(f"error: open 报告失败：{proc.stderr.strip()}", file=sys.stderr)
                    return 1
            except (OSError, subprocess.SubprocessError) as exc:
                print(f"error: open 报告失败：{exc}", file=sys.stderr)
                return 1
        return 0
    finally:
        store.close()


# ---------- daemon install / uninstall / status / reload ----------


def daemon_install(args, *, state_dir: Path | None = None, env: dict | None = None,
                   which_fn=None, run_fn=None, tcc_probe_fn=None, preflight_fn=None,
                   helper_builder_fn=None, uid: int | None = None,
                   wrapper_path: Path | None = None, log=_env_log) -> int:
    state_dir = _state_dir(state_dir)
    state_dir.mkdir(parents=True, exist_ok=True)
    with contextlib.suppress(OSError):
        os.chmod(state_dir, 0o700)
    cfg, cfg_warnings, cfg_errors = load_config_file(state_dir, create=True, log=log)
    for warning in cfg_warnings:
        log(f"warning: {warning}")
    if cfg_errors or cfg is None:
        log("error: config.json 非法：" + "; ".join(cfg_errors))
        return 3
    need_cancel: list[dict] = []
    store = _existing_store(state_dir)
    if store is not None:
        try:
            running = store.list_running()
            if running and not args.force:
                log(f"error: 有 {len(running)} 个 running job；先等结束或加 --force 取消并重启")
                return 3
            if running and args.force:
                need_cancel = running
        finally:
            store.close()
    try:
        overrides = parse_daemon_env(queue_store.daemon_env_path_for(state_dir))
    except ValueError as exc:
        log(f"error: {exc}")
        return 3
    effective_env = env if env is not None else build_daemon_env(os.environ, overrides)
    wrapper = Path(wrapper_path) if wrapper_path else (
        Path(__file__).resolve().parents[1] / "uitestd")
    wrapper = wrapper.resolve()
    pf_fn = preflight_fn or (lambda: preflight(env=effective_env, which_fn=which_fn,
                                               run_fn=run_fn, state_dir=state_dir))
    pf_result = pf_fn()
    if not pf_result.get("ok"):
        save_preflight_state(state_dir, pf_result, {"ok": False, "checks": {},
                                                    "skipped": "preflight_failed"})
        log("error: 前置检查失败：")
        for item in pf_result.get("errors") or []:
            log(f"  - {item}")
        return 3
    try:
        if helper_builder_fn is not None:
            helper_bin = Path(helper_builder_fn()).resolve()
        else:
            helper_bin = build_helper_app(state_dir, env=effective_env, log=log).resolve()
    except (OSError, RuntimeError, subprocess.SubprocessError) as exc:
        log(f"error: 构建 TCC helper 失败：{exc}")
        return 3
    if tcc_probe_fn is not None:
        tcc_result = tcc_probe_fn()
    else:
        tcc_result = probe_tcc_via_launchd(helper_bin, wrapper, effective_env, uid=uid)
    save_preflight_state(state_dir, pf_result, tcc_result)
    if not tcc_result.get("ok"):
        helper_app = helper_app_path(state_dir)
        log("error: TCC 权限探针失败（launchd 启动的 helper 实跑 AX/截图/System Events 被拒）")
        if tcc_result.get("error"):
            log(f"  - {tcc_result['error']}")
        for name, detail in (tcc_result.get("checks") or {}).items():
            if isinstance(detail, dict):
                log(f"  - {name}: ok={detail.get('ok')} {detail.get('detail', '')}")
        log(f"  固定 helper：{helper_app}")
        log("  请在「系统设置 → 隐私与安全性」里给上面的 helper 一次性授予：")
        log("    - 辅助功能（Accessibility）：x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility")
        log("    - 屏幕录制（Screen Recording）：x-apple.systempreferences:com.apple.preference.security?Privacy_ScreenCapture")
        log("    - 自动化（System Events）：首次探针弹窗时允许，或在「自动化」里勾选 System Events")
        log("  授权后重跑：uitestd daemon install")
        return 3
    out_log, err_log = _daemon_log_paths()
    try:
        out_log.parent.mkdir(parents=True, exist_ok=True)
    except OSError as exc:
        log(f"error: 创建 LaunchAgent 日志目录失败：{exc}")
        return 3
    plist_data = build_plist(
        label=_daemon_label(),
        program_args=[str(helper_bin), str(wrapper), "serve"],
        env=effective_env,
        out_log=out_log,
        err_log=err_log,
    )
    plist_path = _daemon_plist_path()
    try:
        plist_path.parent.mkdir(parents=True, exist_ok=True)
        tmp = plist_path.with_name(plist_path.name + f".tmp.{os.getpid()}")
        tmp.write_bytes(plist_data)
        os.chmod(tmp, 0o644)
        os.replace(tmp, plist_path)
    except OSError as exc:
        log(f"error: 写 plist 失败：{exc}")
        return 3
    user_uid = _uid() if uid is None else int(uid)
    label = _daemon_label()
    if need_cancel:
        store = _existing_store(state_dir)
        if store is not None:
            try:
                for job in store.list_running():
                    store.cancel(job["id"], force=True)
                    log(f"已取消运行中的 job：{job['id']}")
            finally:
                store.close()
    _launchctl_run(run_fn, ["launchctl", "bootout", f"gui/{user_uid}/{label}"])
    if need_cancel:
        if not _wait_daemon_stopped(state_dir, timeout=20.0):
            log("error: 旧 daemon 未在 20s 内退出，取消安装（避免双实例）")
            return 3
    last_error = ""
    try:
        for attempt in range(10):
            proc = _launchctl_run(run_fn, ["launchctl", "bootstrap", f"gui/{user_uid}", str(plist_path)])
            if proc.returncode == 0:
                break
            last_error = f"rc={proc.returncode} {(proc.stderr or '').strip()}"
            # bootout 后 launchd 可能还没卸载完，立刻 bootstrap 会报 Input/output error；短暂重试。
            time.sleep(0.5)
        else:
            log(f"error: launchctl bootstrap 失败（{last_error}）")
            return 3
    except (OSError, subprocess.SubprocessError) as exc:
        log(f"error: launchctl bootstrap 失败：{exc}")
        return 3
    log(f"已安装并启动 LaunchAgent：{label}")
    log(f"  plist: {plist_path}")
    log(f"  state: {state_dir}")
    log(f"  logs:  {out_log} / {err_log}")
    return 0


def _wait_daemon_stopped(state_dir: Path, timeout: float = 20.0) -> bool:
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if not daemon_active(state_dir):
            return True
        time.sleep(0.2)
    return not daemon_active(state_dir)


def daemon_uninstall(args, *, state_dir: Path | None = None, run_fn=None,
                     uid: int | None = None, log=_env_log) -> int:
    state_dir = _state_dir(state_dir)
    store = _existing_store(state_dir)
    counts = {"queued": 0, "running": 0}
    running_jobs: list[dict] = []
    try:
        if store is not None:
            counts = store.count_unfinished()
            running_jobs = store.list_running()
            if counts["running"] and not args.force:
                log(f"error: 有 {counts['running']} 个 running job；先等结束或加 --force 先 cancel")
                return 3
            if getattr(args, "purge", False) and (counts["queued"] or counts["running"]):
                if not args.force:
                    log(f"error: 队列还有 queued={counts['queued']} running={counts['running']}；"
                        "确认清空请加 --force")
                    return 3
            if counts["running"] and args.force:
                for job in running_jobs:
                    store.cancel(job["id"], force=True)
                    log(f"已请求取消运行中的 job：{job['id']}")
    finally:
        if store is not None:
            store.close()
    user_uid = _uid() if uid is None else int(uid)
    label = _daemon_label()
    _launchctl_run(run_fn, ["launchctl", "bootout", f"gui/{user_uid}/{label}"])
    plist_path = _daemon_plist_path()
    try:
        if plist_path.exists():
            plist_path.unlink()
    except OSError as exc:
        log(f"warning: 删除 plist 失败：{exc}")
    if counts["running"] or daemon_active(state_dir):
        _wait_daemon_stopped(state_dir, timeout=20.0)
    if getattr(args, "purge", False):
        if daemon_active(state_dir):
            log("error: daemon 仍在运行，未删除状态目录；稍后重试或先停止 daemon")
            return 3
        store = _existing_store(state_dir)
        if store is not None:
            try:
                if args.force:
                    info = store.cancel_unfinished()
                    log(f"已清空未完成任务：queued={info['queued']} running={info['running']}")
            finally:
                store.close()
        try:
            shutil.rmtree(state_dir)
        except OSError as exc:
            log(f"error: 删除状态目录失败：{exc}")
            return 1
        log(f"已卸载并清空状态目录：{state_dir}")
    else:
        log(f"已卸载 LaunchAgent（保留状态目录）：{state_dir}")
        log("直接 run_parallel.sh 已恢复；重新 install 会继续执行 queued 任务")
    return 0


def daemon_status(args, *, state_dir: Path | None = None, run_fn=None,
                  uid: int | None = None) -> int:
    state_dir = _state_dir(state_dir)
    store = _existing_store(state_dir)
    try:
        display = _daemon_display(store, state_dir)
        user_uid = _uid() if uid is None else int(uid)
        label = _daemon_label()
        plist_path = _daemon_plist_path()
        plist_exists = plist_path.is_file()
        loaded = False
        try:
            proc = _launchctl_run(run_fn, ["launchctl", "print", f"gui/{user_uid}/{label}"], timeout=10.0)
            loaded = proc.returncode == 0
        except (OSError, subprocess.SubprocessError) as exc:
            _log_stderr(f"[uitestd] warning: launchctl print 失败：{exc}")
        payload = {
            "daemon": display,
            "launchd": {"label": label, "plist": str(plist_path),
                        "plist_exists": plist_exists, "loaded": loaded},
            "queue": store.count_unfinished() if store is not None else {"queued": 0, "running": 0},
        }
        if getattr(args, "json", False):
            print(json.dumps(payload, ensure_ascii=False))
            return 0
        print(f"daemon: {'running' if display['active'] else 'not running'}  "
              f"launchd={'loaded' if loaded else 'not loaded'}  plist={'yes' if plist_exists else 'no'}")
        state = display["daemon_state"] or {}
        print(f"  pid={state.get('pid') or '-'} state={state.get('state') or '-'} "
              f"current_job={state.get('current_job') or '-'} "
              f"heartbeat={state.get('updated_at') or '-'} shutdown_clean={state.get('shutdown_clean')}")
        print(f"  worktree={display['worktree'] or '-'} code={display['code']}")
        reload_text = "none"
        if display["last_config_reload_error"]:
            reload_text = "error: " + display["last_config_reload_error"]["message"]
        elif display["last_config_reload"]:
            reload_text = "ok: " + display["last_config_reload"]["message"]
        print(f"  config={display['config_path']} ok={display['config_ok']} last_reload={reload_text}")
        tcc_text = "unknown" if display["tcc_ok"] is None else ("ok" if display["tcc_ok"] else "fail")
        if display["tcc_failed"]:
            tcc_text += "（失败：" + ", ".join(display["tcc_failed"]) + "）"
        print(f"  preflight={'unknown' if display['preflight_ok'] is None else display['preflight_ok']} "
              f"TCC={tcc_text} helper={display['helper_app']}")
        unclean = display["last_unclean_exit"]
        if unclean:
            print(f"  last_unclean_exit={time.strftime('%Y-%m-%d %H:%M:%S', time.localtime(unclean['at']))} "
                  f"{unclean['message']}")
        else:
            print("  last_unclean_exit=none")
        if store is not None:
            counts = store.count_unfinished()
            print(f"  queue: queued={counts['queued']} running={counts['running']}")
        return 0
    finally:
        if store is not None:
            store.close()


def cmd_daemon(args) -> int:
    if args.daemon_cmd == "install":
        return daemon_install(args, log=print)
    if args.daemon_cmd == "uninstall":
        return daemon_uninstall(args, log=print)
    if args.daemon_cmd == "status":
        return daemon_status(args)
    if args.daemon_cmd == "tcc-probe":
        try:
            env, _ = _runtime_env(_state_dir())
        except ValueError as exc:
            print(f"error: {exc}", file=sys.stderr)
            return 3
        result = run_tcc_probe(env=env)
        print(json.dumps(result, ensure_ascii=False, indent=2))
        return 0 if result["ok"] else 3
    if args.daemon_cmd == "reload":
        state_dir = _state_dir()
        store = _existing_store(state_dir)
        if store is None:
            print("error: 队列库不存在", file=sys.stderr)
            return 2
        try:
            state = store.daemon_state()
            if not daemon_active(state_dir) or state is None:
                print("error: daemon 未运行", file=sys.stderr)
                return 2
            try:
                os.kill(int(state["pid"]), signal.SIGHUP)
            except (ProcessLookupError, PermissionError, ValueError) as exc:
                print(f"error: 发送 SIGHUP 失败：{exc}", file=sys.stderr)
                return 3
            print("已请求 daemon 重读 config.json")
            return 0
        finally:
            store.close()
    print("error: 未知 daemon 子命令", file=sys.stderr)
    return 2


# ---------- daemon serve ----------


def _pgid_alive(pgid: int | None) -> bool:
    if not pgid or int(pgid) <= 0:
        return False
    try:
        os.killpg(int(pgid), 0)
        return True
    except ProcessLookupError:
        return False
    except PermissionError:
        return True


def _parse_process_table(text: str) -> list[tuple[int, int, int, str]]:
    rows: list[tuple[int, int, int, str]] = []
    for line in text.splitlines():
        parts = line.split(None, 3)
        if len(parts) < 4:
            continue
        try:
            pid, ppid, pgid = int(parts[0]), int(parts[1]), int(parts[2])
        except ValueError:
            continue
        rows.append((pid, ppid, pgid, parts[3]))
    return rows


def _read_process_table(*, log_error: bool = True) -> list[tuple[int, int, int, str]] | None:
    try:
        result = subprocess.run(
            ["ps", "-axo", "pid=,ppid=,pgid=,stat="],
            capture_output=True, text=True, timeout=5,
        )
    except (OSError, subprocess.SubprocessError) as exc:
        if log_error:
            _log_stderr(f"[uitestd] warning: 查询进程表失败：{exc}")
        return None
    if result.returncode != 0:
        if log_error:
            _log_stderr(f"[uitestd] warning: 查询进程表失败：{result.stderr.strip()}")
        return None
    return _parse_process_table(result.stdout)


def _process_tree(pgid: int, seeds: set[int],
                  table: list[tuple[int, int, int, str]]) -> tuple[set[int], set[int]]:
    """返回 (进程树全部 PID, 仍存活且非僵尸的 PID)；含改 pgid/session 的子孙。"""
    known = {row[0] for row in table}
    selected = {pid for pid, _ppid, group, _stat in table if group == pgid}
    selected |= {pid for pid in seeds if pid in known}
    changed = True
    while changed:
        changed = False
        for pid, ppid, _group, _stat in table:
            if ppid in selected and pid not in selected:
                selected.add(pid)
                changed = True
    live = {
        pid for pid, _ppid, group, stat in table
        if (group == pgid or pid in selected) and not stat.startswith("Z")
    }
    return selected, live


def _pid_alive(pid: int) -> bool:
    if pid <= 1:
        return False
    try:
        os.kill(pid, 0)
        return True
    except ProcessLookupError:
        return False
    except PermissionError:
        return True


def terminate_group(pgid: int | None, grace: float = 15.0, force: bool = False,
                   proc=None) -> None:
    if not pgid or int(pgid) <= 0:
        return
    pgid = int(pgid)
    protected = {os.getpid(), os.getppid()}
    tracked: set[int] = set()
    warned_ps = False

    def refresh() -> bool:
        nonlocal tracked, warned_ps
        if proc is not None:
            with contextlib.suppress(subprocess.SubprocessError, OSError):
                proc.poll()
        table = _read_process_table(log_error=not warned_ps)
        if table is None:
            warned_ps = True
            live = {pid for pid in tracked if pid not in protected}
            return _pgid_alive(pgid) or any(_pid_alive(pid) for pid in live)
        found, live = _process_tree(pgid, tracked, table)
        tracked |= found
        return bool(live)

    def signal_all(sig: int) -> None:
        with contextlib.suppress(ProcessLookupError, PermissionError):
            os.killpg(pgid, sig)
        for pid in sorted(tracked - protected):
            if pid <= 1:
                continue
            with contextlib.suppress(ProcessLookupError, PermissionError):
                os.kill(pid, sig)

    refresh()
    if force:
        signal_all(signal.SIGKILL)
    else:
        signal_all(signal.SIGTERM)
        deadline = time.monotonic() + grace
        while time.monotonic() < deadline:
            if not refresh():
                return
            time.sleep(0.1)
        signal_all(signal.SIGKILL)
    deadline = time.monotonic() + 5.0
    while time.monotonic() < deadline and refresh():
        time.sleep(0.1)


def _signal_name(signum: int) -> str:
    try:
        return signal.Signals(signum).name
    except ValueError:
        return f"signal {signum}"


def _read_log_tail(path: Path, limit: int | None = 65536,
                   from_offset: int = 0) -> str:
    if not path.is_file():
        return ""
    try:
        size = path.stat().st_size
        start = max(int(from_offset or 0), 0)
        begin = start if limit is None else max(start, size - limit, 0)
        with path.open("rb") as fh:
            fh.seek(begin)
            return fh.read().decode("utf-8", errors="replace")
    except OSError as exc:
        _log_stderr(f"[uitestd] warning: 读取日志 {path} 失败：{exc}")
        return ""


def extract_report_paths(text: str) -> tuple[str, str]:
    run_dir = ""
    report = ""
    for line in text.splitlines():
        if "==> 运行目录：" in line:
            run_dir = line.split("==> 运行目录：", 1)[1].strip()
        elif "==> 报告：" in line:
            report = line.split("==> 报告：", 1)[1].strip()
    return run_dir, report


def _extract_error_from_log(text: str) -> str:
    for line in reversed(text.splitlines()):
        stripped = line.strip()
        if stripped.startswith("error:"):
            return stripped[:300]
    return ""


def _tests_phase_started(text: str) -> bool:
    """job 日志出现过 worker 开跑标记 → 构建阶段结束。"""
    return any(line.strip().startswith("==> [") and "开跑（" in line
               for line in text.splitlines())


def _slug_list_for_run(run_dir: str) -> list[str]:
    if not run_dir:
        return []
    path = Path(run_dir) / "slugs.json"
    if not path.is_file():
        return []
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        _log_stderr(f"[uitestd] warning: 读取 {path} 失败：{exc}")
        return []
    if not isinstance(data, dict):
        return []
    slugs: list[str] = []
    for key in ("base", "slots"):
        value = data.get(key)
        if isinstance(value, list):
            for item in value:
                if isinstance(item, str) and item and item not in slugs:
                    slugs.append(item)
    return slugs


def _resolve_timeout(job: dict, resolved_mode: str, config: dict, env: dict,
                     log=_log_stderr) -> float:
    request = json.loads(job.get("request_json") or "{}")
    raw = request.get("timeout")
    if raw is not None:
        try:
            value = float(raw)
            if math.isfinite(value) and value > 0:
                return value
        except (TypeError, ValueError):
            pass
    override = env.get("XHAN_UITEST_QUEUE_TIMEOUT")
    if override:
        try:
            value = float(override)
            if math.isfinite(value) and value > 0:
                return value
            log(f"[uitestd] warning: 忽略非法 XHAN_UITEST_QUEUE_TIMEOUT={override!r}")
        except ValueError:
            log(f"[uitestd] warning: 忽略非法 XHAN_UITEST_QUEUE_TIMEOUT={override!r}")
    timeouts = (app_config(config, job.get("app_id")).get("timeouts") or {})
    value = timeouts.get(resolved_mode)
    if _is_number(value) and float(value) > 0:
        return float(value)
    return float(resource_guard.DEFAULT_TIMEOUTS.get(resolved_mode, 1800))


class Daemon:
    def __init__(self, state_dir: Path, store: QueueStore, config: dict, env: dict,
                 *, prev_state: dict | None = None, log=_env_log):
        self.state_dir = state_dir
        self.store = store
        self.config = config
        self.env = env
        self.prev_state = prev_state
        self.log = log
        self.stopping = threading.Event()
        self.reload_event = threading.Event()
        self.logs_dir = queue_store.logs_dir_for(state_dir)
        self.logs_dir.mkdir(parents=True, exist_ok=True)
        with contextlib.suppress(OSError):
            os.chmod(self.logs_dir, 0o700)
        self.guard = resource_guard.ResourceGuard(
            app_config(config).get("resource_guard"), env=env, log=log)
        self.idle_fn = resource_guard.screen_is_locked
        self.hid_idle_fn = None
        self._last_heartbeat = 0.0
        self._last_sample_mono = float("-inf")
        self._waiting_user_announced: set[str] = set()
        self._deferred_announced: set[str] = set()
        self._last_wait_signature = ""
        self._last_state_signature = None
        self._idle_unknown_warned = False
        self._unknown_announced = False
        self.last_heartbeat_wall = time.time()
        self.gate_fd: int | None = None
        self.daemon_fd: int | None = None

    def set_state(self, state: str, current_job: str = "", resource: dict | None = None) -> None:
        payload = resource or {}
        resource_json = json.dumps(payload, ensure_ascii=False, sort_keys=True)
        signature = (state, current_job, resource_json)
        if signature == self._last_state_signature:
            self.heartbeat()
            return
        self._last_state_signature = signature
        now = time.time()
        try:
            self.store.update_daemon_state(
                state=state, current_job=current_job,
                resource_json=resource_json,
                updated_at=now,
            )
        except sqlite3.Error as exc:
            self.log(f"[uitestd] warning: 更新 daemon_state 失败：{exc}")
        self._last_heartbeat = time.monotonic()
        self.last_heartbeat_wall = now

    def heartbeat(self, force: bool = False) -> None:
        now = time.monotonic()
        if not force and now - self._last_heartbeat < HEARTBEAT_S:
            return
        self._last_heartbeat = now
        self.last_heartbeat_wall = time.time()
        try:
            self.store.update_daemon_state(updated_at=self.last_heartbeat_wall)
        except sqlite3.Error as exc:
            self.log(f"[uitestd] warning: 心跳更新失败：{exc}")

    def wait_stop(self, seconds: float) -> None:
        self.stopping.wait(seconds)

    def prune(self) -> None:
        queue_cfg = self.config.get("queue") or {}
        try:
            result = self.store.prune(
                keep_jobs=int(queue_cfg.get("keep_jobs", 100)),
                keep_daemon_events=int(queue_cfg.get("keep_daemon_events", 200)),
                logs_dir=self.logs_dir,
                log=self.log,
            )
            if result["deleted_jobs"]:
                self.log(f"[uitestd] 裁剪了 {len(result['deleted_jobs'])} 条终态 job")
        except sqlite3.Error as exc:
            self.log(f"[uitestd] warning: 裁剪队列失败：{exc}")

    def handle_reload(self) -> None:
        self.reload_event.clear()
        cfg, warnings, errors = load_config_file(self.state_dir, create=False, log=self.log)
        for warning in warnings:
            self.log(f"[uitestd] config warning: {warning}")
        if errors or cfg is None:
            msg = "; ".join(errors) if errors else "config 读取失败"
            self.log(f"[uitestd] config reload 失败，保留旧配置：{msg}")
            try:
                self.store.daemon_event("config_reload_error", msg)
            except sqlite3.Error as exc:
                self.log(f"[uitestd] warning: 写 daemon_events 失败：{exc}")
            return
        self.config = cfg
        self.guard.config = resource_guard.merge_resource_guard(
            app_config(cfg).get("resource_guard"))
        try:
            self.store.daemon_event("config_reload", f"version={cfg.get('version')}")
        except sqlite3.Error as exc:
            self.log(f"[uitestd] warning: 写 daemon_events 失败：{exc}")
        self.log("[uitestd] config reload 成功")

    def cleanup_artifacts(self, job_id: str, run_dir: str) -> list[str]:
        errors: list[str] = []
        if run_dir:
            slots = Path(run_dir) / "slots"
            if slots.exists():
                try:
                    shutil.rmtree(slots)
                except OSError as exc:
                    errors.append(f"删除 {slots} 失败：{exc}")
            slugs_file = Path(run_dir) / "slugs.json"
            slugs: list[str] = []
            if slugs_file.is_file():
                try:
                    data = json.loads(slugs_file.read_text(encoding="utf-8"))
                    if isinstance(data, dict):
                        for key in ("base", "slots"):
                            value = data.get(key)
                            if isinstance(value, list):
                                for item in value:
                                    if isinstance(item, str) and item and item not in slugs:
                                        slugs.append(item)
                    else:
                        errors.append(f"{slugs_file} 不是 JSON 对象")
                except (OSError, json.JSONDecodeError) as exc:
                    errors.append(f"读取 {slugs_file} 失败：{exc}")
            if slugs:
                try:
                    adapter = importlib.import_module(str(_target_config().QUEUE_ADAPTER))
                except Exception as exc:  # noqa: BLE001 - 清理失败要记录
                    errors.append(f"加载清理 adapter 失败：{exc}")
                else:
                    for slug in slugs:
                        try:
                            adapter.cleanup_slug(slug)
                        except Exception as exc:  # noqa: BLE001
                            errors.append(f"cleanup_slug({slug}) 失败：{exc}")
        if errors:
            message = "; ".join(errors)
            try:
                self.store.add_job_event(job_id, "cleanup_error", message)
                self.store.append_error(job_id, message)
            except sqlite3.Error as exc:
                self.log(f"[uitestd] warning: 写 cleanup_error 失败：{exc}")
        return errors

    def recover_running(self) -> None:
        try:
            running = self.store.list_running()
        except sqlite3.Error as exc:
            self.log(f"[uitestd] warning: 查询 running job 失败：{exc}")
            return
        prev = self.prev_state or {}
        for job in running:
            job_id = job["id"]
            pgid = job.get("pgid")
            if pgid and _pgid_alive(int(pgid)):
                cmd = ""
                try:
                    proc = subprocess.run(
                        ["ps", "-p", str(int(pgid)), "-o", "command="],
                        capture_output=True, text=True, timeout=5,
                        env={**os.environ, "LC_ALL": "C"},
                    )
                    cmd = (proc.stdout or "").strip()
                except (OSError, subprocess.SubprocessError) as exc:
                    self.log(f"[uitestd] warning: 读取 pgid {pgid} 命令行失败：{exc}")
                runner_name = Path(job.get("runner") or "").name
                if cmd and (runner_name in cmd or "run_parallel.sh" in cmd):
                    terminate_group(int(pgid), grace=10.0)
                else:
                    try:
                        self.store.add_job_event(
                            job_id, "interrupted",
                            f"pgid {pgid} 命令行不匹配（未杀进程）：{cmd[:120]}")
                    except sqlite3.Error as exc:
                        self.log(f"[uitestd] warning: 写 job event 失败：{exc}")
            log_path = queue_store.log_path_for(self.state_dir, job_id)
            tail = _read_log_tail(log_path)
            run_dir, _ = extract_report_paths(tail)
            run_dir = run_dir or job.get("run_dir") or ""
            message = (f"cause=daemon_restart prev_pid={prev.get('pid', '?')} "
                       f"last_heartbeat={prev.get('updated_at', '?')}")
            try:
                self.store.finish(job_id, "interrupted", rc=3,
                                  error="daemon restarted while job was running",
                                  message=message, now=time.time())
            except sqlite3.Error as exc:
                self.log(f"[uitestd] warning: 标记 interrupted 失败：{exc}")
            self.cleanup_artifacts(job_id, run_dir)
            self.log(f"[uitestd] 恢复：job {job_id} 标 interrupted 并完成清理")
        if running:
            self.prune()

    def resolve_nightly(self, job: dict) -> dict:
        worktree = Path(job["worktree"])
        py = shutil.which("python3", path=self.env.get("PATH")) or sys.executable
        env = dict(self.env)
        env["PYTHONPATH"] = str(worktree / "client/xHelper/scripts")
        try:
            proc = subprocess.run(
                [py, "-m", "uitest.drivers.nightly", "decide", "--json"],
                cwd=str(worktree), env=env, capture_output=True, text=True, timeout=10,
            )
        except (OSError, subprocess.SubprocessError) as exc:
            return {"mode": None, "reason": "", "error": f"nightly decide 失败：{exc}"}
        if proc.returncode != 0:
            return {"mode": None, "reason": "",
                    "error": f"nightly decide 失败（rc={proc.returncode}）：{(proc.stderr or '').strip()[:200]}"}
        text = (proc.stdout or "").strip()
        try:
            data = json.loads(text)
        except json.JSONDecodeError:
            lines = [line for line in text.splitlines() if line.strip()]
            try:
                data = json.loads(lines[-1]) if lines else {}
            except json.JSONDecodeError as exc:
                return {"mode": None, "reason": "", "error": f"nightly decide 输出无法解析：{exc}"}
        mode = data.get("mode")
        if mode not in ("intrusive", "deep", "regress", "skip"):
            return {"mode": None, "reason": "",
                    "error": f"nightly decide 返回未知 mode：{mode!r}"}
        return {"mode": mode, "reason": data.get("reason") or "", "error": ""}

    def requested_slots(self, resources: dict, request: dict, resolved_mode: str) -> int:
        raw = resources.get("slots")
        if raw is not None:
            try:
                return max(1, int(raw))
            except (TypeError, ValueError):
                pass
        if resolved_mode in ("intrusive", "deep"):
            return 1
        if resolved_mode == "fast" and request.get("fast_app_slots"):
            return max(1, int(request["fast_app_slots"]))
        if resolved_mode not in ("intrusive", "deep") and request.get("app_slots"):
            return max(1, int(request["app_slots"]))
        template = (self.guard.config.get("mode_templates") or {}).get(resolved_mode) or {}
        return max(1, int(template.get("slots", 2)))

    def select_profile(self, job: dict, resolved_mode: str):
        app_id = job.get("app_id") or queue_store.default_app_id()
        worktree = job["worktree"]
        mode_key = f"{app_id}:mode:{resolved_mode}"
        wt_key = f"{app_id}:{queue_store.worktree_hash(worktree)}:{resolved_mode}"
        profiles: dict[str, dict] = {}
        for key in (wt_key, mode_key):
            row = self.store.get_profile(key)
            if row is not None:
                profiles[key] = row
        _, profile = resource_guard.choose_profile(profiles, app_id, worktree, resolved_mode)
        return profile

    def on_signal(self, signum, _frame) -> None:
        if signum == signal.SIGHUP:
            self.reload_event.set()
            return
        self.log(f"[uitestd] 收到 {_signal_name(signum)}，停止认领新 job")
        self.stopping.set()

    def scan_and_claim(self):
        queue_cfg = self.config.get("queue") or {}
        poll_idle = float(queue_cfg.get("poll_idle_s", 1.0))
        candidates = self.store.queued_fifo()
        if not candidates:
            self.set_state("idle", "", {"sample": self._sample_dict()})
            self.wait_stop(poll_idle)
            return
        if self.idle_fn():
            self.set_state("waiting_resource", "",
                           {"reason": "screen_locked", "detail": "screen_locked",
                            "sample": self._sample_dict()})
            self.wait_stop(max(poll_idle, 1.0))
            return
        now_mono = time.monotonic()
        due = (self.guard.last_sample is None
               or now_mono - self._last_sample_mono >= self.guard.sample_interval)
        if due:
            self.guard.refresh()
            self._last_sample_mono = time.monotonic()
        sample = self.guard.last_sample
        if self.guard.metrics_unknown:
            if not self._unknown_announced:
                self._unknown_announced = True
                self.log("[uitestd] warning: 全部系统负载指标读不到，本次按 green 放行")
                try:
                    self.store.add_job_event(candidates[0]["id"], "load_unknown",
                                             "全部系统负载指标读不到，按 green 放行")
                except sqlite3.Error as exc:
                    self.log(f"[uitestd] warning: 写 load_unknown 失败：{exc}")
        chosen = None
        waiting_user = False
        progressed = False
        deferred_state = None
        for cand in candidates:
            worktree = Path(cand["worktree"])
            runner = worktree / cand["runner"]
            if not worktree.is_dir() or not runner.is_file():
                error = f"worktree 或 runner 不存在：{worktree}/{cand['runner']}"
                try:
                    self.store.fail_queued(cand["id"], error, rc=3)
                except sqlite3.Error as exc:
                    self.log(f"[uitestd] warning: 标记 failed 失败：{exc}")
                self.log(f"[uitestd] job {cand['id']} 认领失败：{error}")
                self.prune()
                progressed = True
                continue
            resolved = cand["mode"]
            if resolved == "auto":
                result = self.resolve_nightly(cand)
                if result["mode"] is None:
                    error = result["error"] or "nightly decide 失败"
                    try:
                        self.store.fail_queued(cand["id"], error, rc=3)
                    except sqlite3.Error as exc:
                        self.log(f"[uitestd] warning: 标记 failed 失败：{exc}")
                    self.log(f"[uitestd] job {cand['id']} auto 解析失败：{error}")
                    self.prune()
                    progressed = True
                    continue
                if result["mode"] == "skip":
                    try:
                        self.store.mark_skipped(cand["id"], result["reason"] or "nightly: skip")
                    except sqlite3.Error as exc:
                        self.log(f"[uitestd] warning: 标记 skipped 失败：{exc}")
                    self.log(f"[uitestd] job {cand['id']} nightly skip：{result['reason']}")
                    self.prune()
                    progressed = True
                    continue
                resolved = result["mode"]
            if resolved in ("intrusive", "deep") and self.hid_idle_fn is not None:
                idle = self.hid_idle_fn()
                if idle is None:
                    if not self._idle_unknown_warned:
                        self._idle_unknown_warned = True
                        self.log("[uitestd] warning: 读不到 HIDIdleTime，按空闲放行")
                elif idle < IDLE_MIN:
                    waiting_user = True
                    detail = f"idle {idle:.0f}s < {IDLE_MIN:.0f}s"
                    if cand["id"] not in self._waiting_user_announced:
                        self._waiting_user_announced.add(cand["id"])
                        try:
                            self.store.add_job_event(cand["id"], "waiting_user", detail)
                        except sqlite3.Error as exc:
                            self.log(f"[uitestd] warning: 写 waiting_user 失败：{exc}")
                    self.set_state("waiting_user", "",
                                   {"reason": "waiting_user", "detail": detail,
                                    "job_id": cand["id"], "sample": self._sample_dict()})
                    continue
            try:
                request = json.loads(cand.get("request_json") or "{}")
                resources = json.loads(cand.get("resources_json") or "{}")
            except json.JSONDecodeError as exc:
                self.log(f"[uitestd] warning: job {cand['id']} 配置 JSON 损坏：{exc}")
                request, resources = {}, {}
            slots = self.requested_slots(resources, request, resolved)
            profile = self.select_profile(cand, resolved)
            decision = self.guard.admit(resources, resolved, requested_slots=slots,
                                        profile=profile)
            if not decision.claimable:
                detail = decision.summary
                if cand["id"] not in self._deferred_announced:
                    self._deferred_announced.add(cand["id"])
                    try:
                        self.store.add_job_event(cand["id"], "resource_deferred", detail)
                    except sqlite3.Error as exc:
                        self.log(f"[uitestd] warning: 写 resource_deferred 失败：{exc}")
                deferred_state = {"reason": decision.reason, "detail": detail,
                                  "job_id": cand["id"], "sample": self._sample_dict()}
                break
            chosen = (cand, resolved, decision)
            break
        if chosen is None:
            if deferred_state is not None:
                signature = deferred_state["reason"] + ":" + deferred_state["detail"]
                if signature != self._last_wait_signature:
                    self._last_wait_signature = signature
                    self.log(f"[uitestd] waiting_resource: {deferred_state['detail']}")
                self.set_state("waiting_resource", "", deferred_state)
                self.wait_stop(max(poll_idle, min(2.0, self.guard.sample_interval)))
            elif waiting_user:
                self.wait_stop(poll_idle)
            elif progressed:
                return
            else:
                self.wait_stop(poll_idle)
            return
        if self.stopping.is_set():
            return
        cand, resolved, decision = chosen
        self._waiting_user_announced.discard(cand["id"])
        self._deferred_announced.discard(cand["id"])
        claimed = self.store.claim(cand["id"], resolved_mode=resolved,
                                   effective_slots=decision.effective_slots,
                                   message=decision.summary)
        if not claimed:
            return
        self._last_wait_signature = ""
        job = self.store.get_job(cand["id"])
        if job is None:
            return
        if decision.unknown:
            try:
                self.store.add_job_event(job["id"], "load_unknown", decision.summary)
            except sqlite3.Error as exc:
                self.log(f"[uitestd] warning: 写 load_unknown 失败：{exc}")
        self.log(f"[uitestd] 认领 {job['id']} mode={resolved} {decision.summary}")
        self.run_job(job, resolved, decision)
        self.prune()

    def _sample_dict(self) -> dict:
        sample = self.guard.last_sample
        return sample.as_dict() if sample is not None else {}

    def run_job(self, job: dict, resolved_mode: str, decision) -> None:
        queue_cfg = self.config.get("queue") or {}
        poll_running = float(queue_cfg.get("poll_running_s", 0.5))
        job_id = job["id"]
        attempt = int(job.get("attempts") or 0) + 1
        worktree = Path(job["worktree"])
        runner = worktree / job["runner"]
        log_path = queue_store.log_path_for(self.state_dir, job_id)
        try:
            os.chmod(self.logs_dir, 0o700)
        except OSError:
            pass
        fd = os.open(str(log_path), os.O_WRONLY | os.O_CREAT | os.O_APPEND, 0o600)
        with contextlib.suppress(OSError):
            os.chmod(log_path, 0o600)

        def log_write(text: str) -> None:
            try:
                os.write(fd, text.encode("utf-8"))
            except OSError as exc:
                self.log(f"[uitestd] warning: 写 job 日志失败：{exc}")

        prefix = "\n" if log_path.stat().st_size > 0 else ""
        log_write(f"{prefix}=== attempt {attempt} === started "
                  f"{time.strftime('%Y-%m-%d %H:%M:%S')} slots={decision.effective_slots}\n")
        # 本 attempt 的日志起点：重试时旧 attempt 的「开跑」标记不能被当成已进入测试期。
        try:
            phase_offset = log_path.stat().st_size
        except OSError as exc:
            self.log(f"[uitestd] warning: 读 job 日志大小失败：{exc}")
            phase_offset = 0
        request = json.loads(job.get("request_json") or "{}")
        argv = [str(runner), f"--{resolved_mode}", "--slots", str(decision.effective_slots)]
        if request.get("retry") is not None:
            argv += ["--retry", str(int(request["retry"]))]
        if request.get("out_root"):
            argv += ["--out-root", str(request["out_root"])]
        if request.get("keep"):
            argv.append("--keep")
        select = request.get("select") or {}
        if resolved_mode == "targeted":
            if select.get("kind") == "new":
                argv += ["--new", "--base", str(select.get("base") or "main")]
            elif select.get("kind") == "only":
                for nodeid in select.get("nodeids") or []:
                    argv += ["--only", str(nodeid)]
        job_env = dict(self.env)
        job_env["XHAN_UITEST_QUEUE_JOB"] = job_id
        job_env["XHAN_UITEST_QUEUE_DIR"] = str(self.state_dir)
        timeout = _resolve_timeout(job, resolved_mode, self.config, self.env, log=self.log)
        start_mono = time.monotonic()
        start_wall = time.time()
        try:
            proc = subprocess.Popen(
                argv, cwd=str(worktree), env=job_env, stdout=fd,
                stderr=subprocess.STDOUT, start_new_session=True, close_fds=True,
            )
        except OSError as exc:
            error = f"spawn failed: {exc}"
            log_write(f"=== attempt {attempt} === finished spawn failed: {exc}\n")
            os.close(fd)
            try:
                self.store.finish(job_id, "failed", rc=3, error=error, now=time.time())
            except sqlite3.Error as db_exc:
                self.log(f"[uitestd] warning: 写终态失败：{db_exc}")
            return
        pgid = proc.pid
        try:
            self.store.mark_attempt_started(job_id, proc.pid, pgid,
                                            message=f"attempt={attempt} slots={decision.effective_slots}")
        except sqlite3.Error as exc:
            self.log(f"[uitestd] warning: 写 attempt_started 失败：{exc}")
        self.set_state("running", job_id,
                       {"sample": self._sample_dict(), "slots": decision.effective_slots})

        peak_rss = 0.0
        min_mem: float | None = None
        max_swap: float | None = None
        peak_load: float | None = None
        last_sample_mono = float("-inf")
        last_metrics_mono = float("-inf")
        slugs: list[str] = []
        last_run_dir = ""
        canceled = False
        timed_out = False
        preempted = False
        preempt_reason = ""
        phase = "build"
        last_sample_obj = None

        def current_preempt_reason() -> str:
            return resource_guard.pressure_reason(
                last_sample_obj or resource_guard.SystemSample(), self.guard.config,
                build_phase=(phase == "build"))

        def collect_sample() -> None:
            nonlocal peak_rss, min_mem, max_swap, peak_load, last_sample_mono
            nonlocal slugs, last_run_dir, last_sample_obj, phase
            sample = self.guard.sampler.sample()
            last_sample_obj = sample
            tail = _read_log_tail(log_path)
            if phase == "build" and _tests_phase_started(
                    _read_log_tail(log_path, limit=None, from_offset=phase_offset)):
                phase = "tests"
            self.guard.observe(sample, build_phase=(phase == "build"))
            if sample.mem_free_pct is not None:
                min_mem = sample.mem_free_pct if min_mem is None else min(min_mem, sample.mem_free_pct)
            if sample.swapout_rate is not None:
                max_swap = sample.swapout_rate if max_swap is None else max(max_swap, sample.swapout_rate)
            if sample.load1 is not None:
                peak_load = sample.load1 if peak_load is None else max(peak_load, sample.load1)
            run_dir, _ = extract_report_paths(tail)
            if run_dir and run_dir != last_run_dir:
                last_run_dir = run_dir
                slugs = _slug_list_for_run(run_dir)
            elif run_dir and not slugs:
                slugs = _slug_list_for_run(run_dir)
            rss = self.guard.sampler.process_rss_mb(pgid, slugs)
            if rss > peak_rss:
                peak_rss = rss
            last_sample_mono = time.monotonic()

        try:
            collect_sample()
            last_metrics_mono = time.monotonic()
            while True:
                rc = proc.poll()
                if rc is not None:
                    break
                cancel_flag = self.store.cancel_requested(job_id)
                if cancel_flag:
                    terminate_group(pgid, grace=15.0, force=(cancel_flag >= 2), proc=proc)
                    canceled = True
                    break
                if time.monotonic() >= start_mono + timeout:
                    terminate_group(pgid, grace=15.0, proc=proc)
                    timed_out = True
                    break
                if self.guard.enabled and self.guard.level == "red":
                    preempted = True
                    preempt_reason = current_preempt_reason()
                    terminate_group(pgid, grace=15.0, proc=proc)
                    break
                now_mono = time.monotonic()
                if now_mono - last_sample_mono >= self.guard.sample_interval:
                    collect_sample()
                    last_metrics_mono = time.monotonic()
                    if self.guard.enabled and self.guard.level == "red":
                        preempted = True
                        preempt_reason = current_preempt_reason()
                        terminate_group(pgid, grace=15.0, proc=proc)
                        break
                self.heartbeat()
                time.sleep(poll_running)
            if proc.poll() is None:
                with contextlib.suppress(subprocess.SubprocessError):
                    proc.wait(timeout=10)
        except BaseException:
            terminate_group(pgid, grace=5.0, force=True, proc=proc)
            with contextlib.suppress(subprocess.SubprocessError):
                proc.wait(timeout=5)
            raise
        wall_seconds = time.monotonic() - start_mono
        tail = _read_log_tail(log_path)
        run_dir, report = extract_report_paths(tail)
        if preempted:
            log_write(f"=== attempt {attempt} === preempted {preempt_reason}\n")
            os.close(fd)
            try:
                self.store.record_metrics_and_profiles(
                    job, attempt=attempt, outcome="preempted",
                    peak_mem_mb=round(peak_rss, 1),
                    min_mem_free_pct=min_mem, max_swapout_rate=max_swap,
                    peak_load=peak_load, effective_slots=decision.effective_slots,
                    wall_seconds=round(wall_seconds, 2),
                    keep_samples=int(queue_cfg.get("keep_profile_samples", 10)),
                    recent_peak_count=int(queue_cfg.get("recent_peak_count", 3)),
                )
            except sqlite3.Error as exc:
                self.log(f"[uitestd] warning: 写 preempted metrics 失败：{exc}")
            max_attempts = self.guard.max_attempts
            try:
                attempts, terminal = self.store.preempt(
                    job_id, reason=preempt_reason,
                    max_attempts=max_attempts, now=time.time())
                self.log(f"[uitestd] job {job_id} 被抢占（attempt {attempts}/{max_attempts}）")
            except sqlite3.Error as exc:
                self.log(f"[uitestd] warning: 抢占重排失败：{exc}")
            self.cleanup_artifacts(job_id, run_dir or job.get("run_dir") or "")
            return
        raw_rc = proc.returncode
        signal_note = ""
        error = ""
        if timed_out:
            status, final_rc, error = "timeout", 1, f"timeout after {timeout:.0f}s"
        elif canceled:
            status, final_rc, error = "canceled", 143, "canceled"
        else:
            if raw_rc is not None and raw_rc < 0:
                sig = -raw_rc
                final_rc = 128 + sig
                signal_note = f"killed by signal {_signal_name(sig)}({sig})"
                try:
                    self.store.add_job_event(job_id, "killed_by_signal",
                                             _signal_name(sig), now=time.time())
                except sqlite3.Error as exc:
                    self.log(f"[uitestd] warning: 写 killed_by_signal 失败：{exc}")
                hint = ""
                if last_sample_obj is not None and (
                        (last_sample_obj.mem_free_pct is not None
                         and last_sample_obj.mem_free_pct < 15)
                        or (last_sample_obj.swapout_rate is not None
                            and last_sample_obj.swapout_rate > 100)):
                    hint = (f"；可能被系统内存压力终止（last sample mem_free="
                            f"{last_sample_obj.mem_free_pct}% swapout={last_sample_obj.swapout_rate}/s）")
                error = signal_note + hint
            else:
                final_rc = int(raw_rc) if raw_rc is not None else 1
            status = "succeeded" if final_rc == 0 else "failed"
            if status == "failed" and not error:
                error = _extract_error_from_log(tail) or f"exit rc={final_rc}"
        log_write(f"=== attempt {attempt} === finished status={status} rc={final_rc}\n")
        os.close(fd)
        if status in ("succeeded", "failed"):
            try:
                self.store.record_metrics_and_profiles(
                    job, attempt=attempt, outcome="completed",
                    peak_mem_mb=round(peak_rss, 1),
                    min_mem_free_pct=min_mem, max_swapout_rate=max_swap,
                    peak_load=peak_load, effective_slots=decision.effective_slots,
                    wall_seconds=round(wall_seconds, 2),
                    keep_samples=int(queue_cfg.get("keep_profile_samples", 10)),
                    recent_peak_count=int(queue_cfg.get("recent_peak_count", 3)),
                )
            except sqlite3.Error as exc:
                self.log(f"[uitestd] warning: 写 job metrics 失败：{exc}")
        try:
            self.store.finish(job_id, status, rc=final_rc, error=error,
                              run_dir=run_dir or job.get("run_dir") or "",
                              report=report or job.get("report") or "",
                              message=f"attempt={attempt} slots={decision.effective_slots}",
                              now=time.time())
        except sqlite3.Error as exc:
            self.log(f"[uitestd] warning: 写终态失败：{exc}")
        if report:
            if not Path(report).is_file():
                try:
                    self.store.add_job_event(job_id, "report_missing", report, now=time.time())
                except sqlite3.Error as exc:
                    self.log(f"[uitestd] warning: 写 report_missing 失败：{exc}")
        else:
            try:
                self.store.add_job_event(job_id, "report_missing", "", now=time.time())
            except sqlite3.Error as exc:
                self.log(f"[uitestd] warning: 写 report_missing 失败：{exc}")
        self.cleanup_artifacts(job_id, run_dir or job.get("run_dir") or "")
        self.log(f"[uitestd] job {job_id} {status} rc={final_rc} ({wall_seconds:.1f}s)")

    def run(self) -> int:
        self.log(f"[uitestd] daemon 启动 pid={os.getpid()} state={self.state_dir}")
        try:
            self.recover_running()
            self.prune()
        except Exception as exc:  # noqa: BLE001 - 恢复失败不应静默
            self.log(f"[uitestd] error: 启动恢复异常：{exc}")
            traceback.print_exc()
        gate_fd = None
        stopped_clean = False
        gate_wait_logged = False
        try:
            while not self.stopping.is_set():
                if self.reload_event.is_set():
                    self.handle_reload()
                if self.stopping.is_set():
                    break
                if gate_fd is None:
                    try:
                        gate_fd = locks.acquire("gate", timeout=0)
                    except SystemExit:
                        gate_fd = None
                    if gate_fd is None:
                        if not gate_wait_logged:
                            gate_wait_logged = True
                            self.log("[uitestd] 等待 gate 锁（有直接门正在运行）...")
                        self.set_state("waiting_gate", "", {"reason": "waiting_gate"})
                        self.wait_stop(10.0)
                        self.heartbeat()
                        continue
                    self.gate_fd = gate_fd
                    self.log("[uitestd] 已取得 gate 锁")
                    self.set_state("idle", "", {"sample": self._sample_dict()})
                if self.reload_event.is_set():
                    self.handle_reload()
                self.scan_and_claim()
                self.heartbeat()
            stopped_clean = True
        except Exception as exc:
            self.log(f"[uitestd] error: daemon 顶层异常：{type(exc).__name__}: {exc}")
            traceback.print_exc()
            try:
                self.store.daemon_event("daemon_error", f"{type(exc).__name__}: {exc}")
            except sqlite3.Error as db_exc:
                self.log(f"[uitestd] warning: 写 daemon_error 失败：{db_exc}")
        finally:
            if stopped_clean:
                try:
                    now = time.time()
                    self.store.update_daemon_state(
                        state="stopped", current_job="", updated_at=now, shutdown_clean=1)
                    self.store.daemon_event("clean_stop", f"pid={os.getpid()}", now=now)
                except sqlite3.Error as exc:
                    self.log(f"[uitestd] warning: 写 clean_stop 失败：{exc}")
            if gate_fd is not None:
                with contextlib.suppress(OSError):
                    os.close(gate_fd)
                self.gate_fd = None
        return 0 if stopped_clean else 3


def serve(state_dir: Path | None = None, *, log=_env_log) -> int:
    state_dir = _state_dir(state_dir)
    state_dir.mkdir(parents=True, exist_ok=True)
    with contextlib.suppress(OSError):
        os.chmod(state_dir, 0o700)
    _configure_locks()
    try:
        daemon_fd = locks.acquire("daemon", timeout=0)
    except SystemExit:
        log("[uitestd] 已有另一个 daemon 实例持有 daemon 锁，退出 0")
        return 0
    store: QueueStore | None = None
    try:
        try:
            env, overrides = _runtime_env(state_dir, log=log)
        except ValueError as exc:
            log(f"[uitestd] error: daemon 环境配置错误：{exc}")
            return 3
        config, warnings, errors = load_config_file(state_dir, create=True, log=log)
        for warning in warnings:
            log(f"[uitestd] config warning: {warning}")
        if errors or config is None:
            log("[uitestd] error: config.json 非法：" + "; ".join(errors))
            return 3
        try:
            store = QueueStore(
                queue_store.db_path_for(state_dir), log=log,
                keep_backups=int((config.get("queue") or {}).get("keep_migration_backups", 3)))
        except (QueueVersionError, sqlite3.Error, OSError) as exc:
            log(f"[uitestd] error: 打开/迁移 queue.db 失败：{exc}")
            return 3
        prev_state = store.daemon_state()
        now = time.time()
        if prev_state is not None and not int(prev_state.get("shutdown_clean") or 0):
            message = (f"prev_pid={prev_state.get('pid')} "
                       f"last_heartbeat={prev_state.get('updated_at')} "
                       f"current_job={prev_state.get('current_job') or '-'}")
            try:
                store.daemon_event("unclean_exit", message, now=now)
            except sqlite3.Error as exc:
                log(f"[uitestd] warning: 写 unclean_exit 失败：{exc}")
        try:
            store.write_daemon_state(
                pid=os.getpid(), worktree=str(_repo_root()), started_at=now,
                version=DAEMON_VERSION, state="starting", current_job="",
                resource_json="{}", updated_at=now, shutdown_clean=0)
            store.daemon_event("start", f"pid={os.getpid()} env_overrides={sorted(overrides)}", now=now)
        except sqlite3.Error as exc:
            log(f"[uitestd] error: 写 daemon_state 失败：{exc}")
            return 3
        daemon = Daemon(state_dir, store, config, env, prev_state=prev_state, log=log)
        try:
            from . import user_idle
            daemon.hid_idle_fn = user_idle.hid_idle_seconds
        except Exception as exc:  # noqa: BLE001 - 读不到 idle 按放行并记录
            log(f"[uitestd] warning: 加载 user_idle 失败：{exc}")
        for signum in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
            with contextlib.suppress(ValueError, OSError):
                signal.signal(signum, daemon.on_signal)
        return daemon.run()
    finally:
        if store is not None:
            with contextlib.suppress(Exception):
                store.close()
        with contextlib.suppress(OSError):
            os.close(daemon_fd)


# ---------- argument parser ----------


def _add_mode_args(parser: argparse.ArgumentParser) -> None:
    group = parser.add_mutually_exclusive_group()
    group.add_argument("--safe", action="store_const", const="safe", dest="mode", default=None)
    group.add_argument("--fast", action="store_const", const="fast", dest="mode")
    group.add_argument("--ship", action="store_const", const="ship", dest="mode")
    group.add_argument("--intrusive", action="store_const", const="intrusive", dest="mode")
    group.add_argument("--deep", action="store_const", const="deep", dest="mode")
    group.add_argument("--regress", action="store_const", const="regress", dest="mode")
    group.add_argument("--auto", action="store_const", const="auto", dest="mode")


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        prog="uitestd", description="唯一设备队列 daemon + CLI（单机 SQLite）",
        formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = parser.add_subparsers(dest="command", required=True)

    p_submit = sub.add_parser("submit", help="提交一个门作业")
    p_submit.add_argument("--worktree", default=".")
    _add_mode_args(p_submit)
    p_submit.add_argument("--new", action="store_true",
                          help="只跑本 worktree 相对 --base 新增的用例")
    p_submit.add_argument("--only", action="append", default=[], metavar="NODEID",
                          help="只跑指定 pytest nodeid（可重复）")
    p_submit.add_argument("--base", default=None, help="--new 的基线分支/提交（默认 main）")
    p_submit.add_argument("--slots", type=int, default=None)
    p_submit.add_argument("--retry", type=int, default=None)
    p_submit.add_argument("--out-root", default=None)
    p_submit.add_argument("--keep", action="store_true")
    p_submit.add_argument("--timeout", type=float, default=None)
    p_submit.add_argument("--mem-hint-mb", type=int, default=None)
    p_submit.add_argument("--allow-duplicate", action="store_true")
    p_submit.add_argument("--name", default="")
    p_submit.add_argument("--wait", action="store_true")
    p_submit.add_argument("--json", action="store_true")

    p_status = sub.add_parser("status", help="查看 daemon / 队列 / 最近终态")
    p_status.add_argument("job_id", nargs="?")
    p_status.add_argument("--history", type=int, default=10)
    p_status.add_argument("--disk", action="store_true",
                          help="显示各分支工作区磁盘占用与预算")
    p_status.add_argument("--json", action="store_true")

    p_wait = sub.add_parser("wait", help="等待 job 终态")
    p_wait.add_argument("job_id")
    p_wait.add_argument("--timeout", type=float, default=None)
    p_wait.add_argument("--json", action="store_true")

    p_cancel = sub.add_parser("cancel", help="取消 queued/running job")
    p_cancel.add_argument("job_id")
    p_cancel.add_argument("--force", action="store_true")
    p_cancel.add_argument("--json", action="store_true")

    p_logs = sub.add_parser("logs", help="查看 job 日志")
    p_logs.add_argument("job_id")
    p_logs.add_argument("--tail", type=int, default=None)
    p_logs.add_argument("--follow", action="store_true")

    p_report = sub.add_parser("report", help="查看/打开报告路径")
    p_report.add_argument("job_id")
    p_report.add_argument("--open", action="store_true")

    p_probe = sub.add_parser("probe", help="内部：daemon 是否活跃")

    p_serve = sub.add_parser("serve", help="内部：前台 daemon 循环")

    p_daemon = sub.add_parser("daemon", help="LaunchAgent 管理")
    dsub = p_daemon.add_subparsers(dest="daemon_cmd", required=True)
    p_install = dsub.add_parser("install")
    p_install.add_argument("--force", action="store_true")
    p_uninstall = dsub.add_parser("uninstall")
    p_uninstall.add_argument("--force", action="store_true")
    p_uninstall.add_argument("--purge", action="store_true")
    p_dstatus = dsub.add_parser("status")
    p_dstatus.add_argument("--json", action="store_true")
    dsub.add_parser("reload")
    dsub.add_parser("tcc-probe")
    return parser


def main(argv: list[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    command = args.command
    if command == "submit":
        return cmd_submit(args)
    if command == "status":
        return cmd_status(args)
    if command == "wait":
        return cmd_wait(args)
    if command == "cancel":
        return cmd_cancel(args)
    if command == "logs":
        return cmd_logs(args)
    if command == "report":
        return cmd_report(args)
    if command == "probe":
        return cmd_probe(args)
    if command == "serve":
        return serve()
    if command == "daemon":
        return cmd_daemon(args)
    parser.print_help()
    return 2


if __name__ == "__main__":
    sys.exit(main())
