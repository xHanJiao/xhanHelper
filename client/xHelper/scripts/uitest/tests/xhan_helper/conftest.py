import functools
import http.server
import json
import os
import subprocess
import sys
import threading
import time
from pathlib import Path

import pytest
from _pytest.runner import runtestprotocol

sys.path.insert(0, str(Path(__file__).resolve().parents[3]))

from uitest.targets.xhan_helper import config as target  # noqa: E402

# native.py 导入时会读 locks.LOCK_DIR；先对齐宿主脚本的锁目录，手工 pytest 才和
# run_uitest/build_instance 共用同一把 focus 锁。
os.environ.setdefault("XHAN_UITEST_LOCK_DIR", str(target.LOCK_DIR))

from uitest.drivers import state as state_driver  # noqa: E402
from uitest.drivers.api_client import APIClient  # noqa: E402
from uitest.drivers.bridge_client import Bridge, wait_for  # noqa: E402
from uitest.drivers.native import NativeDriver, NativeError, ownership_errors, tools_available  # noqa: E402
from uitest.drivers.user_idle import UserActivityWatch, hid_idle_seconds, wait_until_idle  # noqa: E402
from uitest.targets.xhan_helper import state_adapter  # noqa: E402

SLUG = os.environ.get("XHAN_UITEST_SLUG", target.DEFAULT_SLUG)
OUT = os.environ.get("XHAN_UITEST_OUT", "")
REMOTE = os.environ.get("XHAN_UITEST_REMOTE_SERVER") == "1"
SERVER = os.environ.get("XHAN_UITEST_DEV_SERVER", target.DEFAULT_SERVER)
AUTH_FILE = os.environ.get("XHAN_UITEST_AUTH_FILE", "")
ROOT = Path(__file__).resolve().parents[6]
INSTANCE = target.instance_path(ROOT, SLUG)

# L5 状态基线（Phase B）：每条 UI 用例 setup 后 / call 结束各拍一次 bridge.state()，
# teardown 按会话基线归位；残留按失败算（XHAN_UITEST_STATE_GATE=0 关闸）。
# XHAN_UITEST_STATE_PROBE=0 整体关闭。只写运行目录，不碰产品数据。
STATE_PROBE = os.environ.get("XHAN_UITEST_STATE_PROBE", "1") != "0"
STATE_DIR = Path(OUT) / "state" if OUT and STATE_PROBE else None
_STATE_BEFORE = pytest.StashKey()
_STATE_POLICY = None
_STATE_SEQ = 0
_STATE_BASELINE = None
_STATE_GATE_FAILURE = pytest.StashKey()
_STATE_STATS = {
    "probed": 0,
    "leaks": 0,
    "must_restore": 0,
    "allowed": 0,
    "unclassified": 0,
    "errors": 0,
    "restored": 0,
    "residual": 0,
    "restore_errors": 0,
    "unresettable": 0,
}
# Phase B：归位后仍有 must_restore 残留（或归位失败）按失败算。
# XHAN_UITEST_STATE_GATE=0 关闭；XHAN_UITEST_STATE_PROBE=0 时整体不启用。
STATE_GATE = os.environ.get("XHAN_UITEST_STATE_GATE", "1") != "0"

# 侵入用例（物理鼠标/键盘/前台）开跑前要求用户空闲；跳过后本轮剩下的直接跳过。
IDLE_GUARD = os.environ.get("XHAN_UITEST_IDLE_GUARD", "1") != "0"
IDLE_MIN = float(os.environ.get("XHAN_UITEST_IDLE_MIN", "5"))
IDLE_WAIT = float(os.environ.get("XHAN_UITEST_IDLE_WAIT", "60"))
# 跑中用户回来：丢弃这一次结果，等空闲后重跑同一条（不判红）。
PAUSE_ON_USER = os.environ.get("XHAN_UITEST_PAUSE_ON_USER", "1") != "0"
IDLE_LEAVE_WAIT = float(os.environ.get("XHAN_UITEST_IDLE_LEAVE_WAIT", "7200"))
USER_RETURN_IDLE = float(os.environ.get("XHAN_UITEST_USER_RETURN_IDLE", "1.5"))
MAX_USER_RERUNS = int(os.environ.get("XHAN_UITEST_USER_RERUNS", "5"))
_intrusive_allowed = None

# 自测开关：XHAN_UITEST_IDLE_FAKE=interrupt-once 让 watch 第一次采样返回 0.1s，
# 用来验证「打断→等空闲→重跑」这条路径（不影响真实 idle 判定）。
_IDLE_FAKE = os.environ.get("XHAN_UITEST_IDLE_FAKE", "")
_fake_interrupted = False


def _watch_idle_fn():
    global _fake_interrupted
    if _IDLE_FAKE != "interrupt-once":
        return hid_idle_seconds

    def fake():
        global _fake_interrupted
        if not _fake_interrupted:
            _fake_interrupted = True
            return 0.1
        return 600.0

    return fake
# 仅侵入用例期间显示的提示蒙版（run_uitest.sh 预编译好，没有就不显示）。
NOTICE_BIN = os.environ.get("XHAN_UITEST_NOTICE_BIN", "")
_notice_proc = None  # type: subprocess.Popen | None


def _start_notice(title: str = "UI 测试进行中",
                  subtitle: str = "这条用例需要独占鼠标与键盘 · 请稍等") -> None:
    global _notice_proc
    if not NOTICE_BIN or not os.path.exists(NOTICE_BIN):
        return
    if _notice_proc is not None and _notice_proc.poll() is None:
        return
    try:
        _notice_proc = subprocess.Popen(
            [NOTICE_BIN, title, subtitle],
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )
    except OSError as exc:
        print(f"warning: 提示蒙版启动失败：{exc}", file=sys.stderr)


def _restart_notice(title: str, subtitle: str) -> None:
    _stop_notice()
    _start_notice(title, subtitle)


def _stop_notice() -> None:
    global _notice_proc
    proc, _notice_proc = _notice_proc, None
    if proc is None or proc.poll() is not None:
        return
    proc.terminate()
    try:
        proc.wait(timeout=2)
    except subprocess.TimeoutExpired:
        proc.kill()


def _state_policy() -> dict:
    global _STATE_POLICY
    if _STATE_POLICY is None:
        _STATE_POLICY = state_driver.load_policy(target.STATE_POLICY_PATH)
    return _STATE_POLICY


def _state_bridge(item):
    """只给真正使用 UI fixture 的用例拍快照；API/meta 用例不强行启动 App。"""
    if STATE_DIR is None:
        return None
    if "bridge" not in set(item.fixturenames or ()):
        return None
    bridge = item.funcargs.get("bridge")
    return bridge if isinstance(bridge, Bridge) else None


def _next_state_seq() -> int:
    global _STATE_SEQ
    _STATE_SEQ += 1
    return _STATE_SEQ


def _snapshot(bridge) -> dict:
    """bridge.state() → 归一化 → 去掉 ignore 字段。"""
    raw = bridge.state(timeout=10)
    return state_driver.drop_ignored(
        state_adapter.normalize(raw), _state_policy()["ignore"]
    )


MINIMAL_PDF = b"""%PDF-1.4
1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj
2 0 obj<</Type/Pages/Kids[3 0 R]/Count 1>>endobj
3 0 obj<</Type/Page/Parent 2 0 R/MediaBox[0 0 200 200]>>endobj
xref
0 4
0000000000 65535 f 
0000000009 00000 n 
0000000052 00000 n 
0000000101 00000 n 
trailer<</Size 4/Root 1 0 R>>
startxref
164
%%EOF
"""

INDEX_HTML = """<!doctype html>
<html><head><meta charset="utf-8"><title>UI Test Home</title></head>
<body>
  <h1 id="h">hello bridge</h1>
  <input id="q" value="">
  <button id="go" onclick="document.getElementById('out').textContent=document.getElementById('q').value">Set</button>
  <p id="out"></p>
  <a id="next" href="/page2.html">next</a>
</body></html>
"""

PAGE2_HTML = """<!doctype html>
<html><head><meta charset="utf-8"><title>UI Test Page 2</title></head>
<body><h1 id="h">page two</h1></body></html>
"""

COOKIE_HTML = """<!doctype html>
<html><head><meta charset="utf-8"><title>Cookie</title></head>
<body><h1 id="h">cookie set</h1><script>document.cookie="uitest=1; path=/"</script></body></html>
"""

# 整页点击 = requestFullscreen（Playwright 的 CDP 点击算 user gesture）；标题跟着
# fullscreenchange 变，pytest 通过 bridge 的 tab title 判断页面进/出了全屏。
# 页面上写明显的测试标识：全屏会真的占满用户屏幕，别让它看起来像 App 白屏。
FULLSCREEN_HTML = """<!doctype html>
<html><head><meta charset="utf-8"><title>Fullscreen</title>
<style>
html,body{margin:0;height:100%}
body{display:flex;align-items:center;justify-content:center;
     background:linear-gradient(135deg,#2F7D63,#1c1c1e);color:#fff;
     font:600 42px -apple-system,"PingFang SC"}
</style></head>
<body onclick="document.documentElement.requestFullscreen().catch(function(e){document.title='FS ERR'})">
UI TEST · FULLSCREEN
<script>
document.addEventListener('fullscreenchange', function () {
  document.title = document.fullscreenElement ? 'FS ON' : 'FS OFF';
});
</script>
</body></html>
"""


@pytest.hookimpl(hookwrapper=True)
def pytest_runtest_makereport(item, call):
    """call 结束拍「测完即测」快照；teardown 落闸；失败时落现场。"""
    outcome = yield
    report = outcome.get_result()

    if report.when == "call":
        saved = item.stash.get(_STATE_BEFORE, None)
        if saved is not None:
            bridge = saved.get("bridge")
            if not saved.get("error") and bridge is not None:
                try:
                    saved["after"] = _snapshot(bridge)
                except Exception as exc:  # noqa: BLE001 — 探针不能掩盖原测试
                    saved["error"] = f"after: {exc}"
            saved["call_ok"] = report.outcome == "passed"

    if report.when == "teardown":
        failure = item.stash.get(_STATE_GATE_FAILURE, None)
        if failure:
            report.outcome = "failed"
            report.longrepr = failure

    if not OUT or not report.failed or report.when not in ("setup", "call"):
        return
    try:
        from uitest.drivers.artifacts import capture

        capture(SLUG, item.nodeid, OUT, instance_file=INSTANCE)
    except Exception as exc:  # noqa: BLE001 — 现场落盘绝不能掩盖原失败
        print(f"warning: 失败现场落盘失败（{item.nodeid}）：{exc}", file=sys.stderr)


@pytest.hookimpl(hookwrapper=True)
def pytest_runtest_setup(item):
    """setup 全部完成后拍 before；只读，不改测试结果。"""
    outcome = yield
    if outcome.excinfo is not None:
        return
    bridge = _state_bridge(item)
    if bridge is None:
        return
    try:
        policy = _state_policy()
        snapshot = _snapshot(bridge)
    except Exception as exc:  # noqa: BLE001 — 探针不能掩盖原测试
        item.stash[_STATE_BEFORE] = {"bridge": bridge, "error": f"before: {exc}"}
        return
    item.stash[_STATE_BEFORE] = {
        "bridge": bridge,
        "snapshot": snapshot,
        "policy": policy,
    }


@pytest.hookimpl(hookwrapper=True)
def pytest_runtest_teardown(item):
    """teardown 结束后按会话基线归位，再落 leaks.jsonl；闸只对残留生效。"""
    yield
    saved = item.stash.get(_STATE_BEFORE, None)
    if saved is None:
        return
    bridge = saved.get("bridge")
    policy = saved.get("policy") or _state_policy()
    error = saved.get("error", "")
    before = saved.get("snapshot")
    after = saved.get("after")
    if after is None and not error and bridge is not None:
        try:
            after = _snapshot(bridge)
        except Exception as exc:  # noqa: BLE001 — 探针不能掩盖原测试
            error = f"after: {exc}"

    changes = state_driver.diff(before, after) if before is not None and after is not None else []
    for change in changes:
        change["policy"] = state_driver.classify(change["path"], policy)

    _STATE_STATS["probed"] += 1
    if error:
        _STATE_STATS["errors"] += 1
    if changes:
        _STATE_STATS["leaks"] += 1
        for change in changes:
            key = change["policy"]
            _STATE_STATS[key] = _STATE_STATS.get(key, 0) + 1

    # Phase B：按会话基线归位（只对有差异的用例发命令）。
    restore_info = {"ok": True, "steps": [], "error": "", "detail": "", "skipped": True}
    residual: list[dict] = []
    report_only: list[dict] = []
    if (
        bridge is not None
        and _STATE_BASELINE is not None
        and not error
        and STATE_DIR is not None
    ):
        started = time.monotonic()
        try:
            restore_info = state_adapter.restore(
                bridge, _STATE_BASELINE, current=after
            )
            restored = restore_info.get("state")
            if restored is not None:
                residual_diff = state_driver.diff(_STATE_BASELINE, restored)
                residual = state_driver.residual(residual_diff, policy)
                report_only = state_driver.unresettable(residual_diff, policy)
        except Exception as exc:  # noqa: BLE001 — 归位失败要报告，不能掩盖原用例
            restore_info = {
                "ok": False,
                "steps": [],
                "error": f"restore: {exc}",
                "detail": "",
                "skipped": False,
            }
        restore_info["seconds"] = round(time.monotonic() - started, 3)

    if not restore_info.get("skipped"):
        _STATE_STATS["restored"] += 1
    if residual or not restore_info.get("ok", True):
        _STATE_STATS["residual"] += 1
    if restore_info.get("error"):
        _STATE_STATS["restore_errors"] += 1
    for _change in report_only:
        _STATE_STATS["unresettable"] += 1

    gate_failure = ""
    if STATE_GATE and saved.get("call_ok") and not error and STATE_DIR is not None:
        if residual:
            gate_failure = "状态未归位：" + "；".join(
                f'{change["path"]} {change.get("before")} -> {change.get("after")}'
                for change in residual[:6]
            )
        elif not restore_info.get("ok", True):
            gate_failure = "状态归位失败：" + (
                restore_info.get("error")
                or restore_info.get("detail")
                or "unknown"
            )
    if gate_failure:
        item.stash[_STATE_GATE_FAILURE] = gate_failure

    if not changes and not error and not residual and not gate_failure:
        return

    record = {
        "schema": 1,
        "test": item.nodeid,
        "worker": SLUG,
        "seq": _next_state_seq(),
        "before_hash": state_driver.sha(before) if before is not None else "",
        "after_hash": state_driver.sha(after) if after is not None else "",
        "changes": changes,
        "restore": {
            "ok": bool(restore_info.get("ok", True)),
            "skipped": bool(restore_info.get("skipped", True)),
            "steps": restore_info.get("steps") or [],
            "error": restore_info.get("error") or "",
            "detail": restore_info.get("detail") or "",
            "seconds": restore_info.get("seconds"),
        },
        "residual": residual,
        "unresettable": report_only,
        "gate": gate_failure,
        "probe_error": error,
    }
    state_driver.write_record(STATE_DIR / "leaks.jsonl", record)


@pytest.fixture(autouse=True)
def intrusive_idle_guard(request):
    """侵入用例开跑前确认用户没在操作电脑；期间显示「别动键鼠」蒙版。

    非侵入用例开始就撤掉蒙版：用户可以用电脑，只在这类用例需要独占输入时提示。
    """
    global _intrusive_allowed
    if request.node.get_closest_marker("intrusive") is None:
        _stop_notice()
        yield
        return
    if not IDLE_GUARD:
        yield
        return
    if _intrusive_allowed is False:
        _stop_notice()
        pytest.skip("用户正在使用电脑：本轮侵入用例已跳过")
    _start_notice()
    idle = hid_idle_seconds()
    if idle is None:
        print("warning: 读不到 HIDIdleTime，跳过空闲守卫", file=sys.stderr)
        _intrusive_allowed = True
        yield
        return
    wait = IDLE_WAIT if _intrusive_allowed is None else min(IDLE_WAIT, 10)
    if idle < IDLE_MIN:
        print(
            f"==> 侵入用例需要电脑空闲 {IDLE_MIN:.0f}s（当前 {idle:.1f}s），"
            f"最多等 {wait:.0f}s；请暂时别动鼠标键盘",
            file=sys.stderr,
        )
        idle = wait_until_idle(IDLE_MIN, wait)
        if idle is None:
            _intrusive_allowed = False
            _stop_notice()
            pytest.skip(f"用户正在使用电脑（{wait:.0f}s 内没有 {IDLE_MIN:.0f}s 空闲）")
    _intrusive_allowed = True
    yield


def _log_reports(item, reports) -> None:
    for report in reports:
        item.ihook.pytest_runtest_logreport(report=report)


def _mark_unverified(item, reports, reason: str) -> None:
    for report in reports:
        if report.when == "call":
            report.outcome = "skipped"
            report.longrepr = (str(item.path), 0, reason)
    _log_reports(item, reports)


@pytest.hookimpl(tryfirst=True)
def pytest_runtest_protocol(item, nextitem):
    """侵入用例跑中用户回来：丢弃这次结果，等空闲后重跑同一条（不判红）。

    只接管侵入用例。结果在最终那一次统一发报告，coordinator 不会把暂停算成 flaky。
    teardown 用真实 nextitem，保持 pytest 的 setupstate 语义（跨 module 不能留栈）。
    """
    if not PAUSE_ON_USER or not IDLE_GUARD:
        return None
    if item.get_closest_marker("intrusive") is None:
        return None

    from uitest.drivers import native as native_driver

    item.ihook.pytest_runtest_logstart(nodeid=item.nodeid, location=item.location)
    attempt = 0
    try:
        while True:
            watch = UserActivityWatch(threshold=USER_RETURN_IDLE, idle_fn=_watch_idle_fn())
            native_driver.ACTIVITY_WATCH = watch
            item._initrequest()
            watch.start()
            reports = runtestprotocol(item, nextitem=nextitem, log=False)
            watch.stop()
            setup_skipped = any(r.when == "setup" and r.outcome == "skipped" for r in reports)
            if setup_skipped or not watch.interrupted:
                _log_reports(item, reports)
                break
            attempt += 1
            if attempt > MAX_USER_RERUNS:
                print(f"warning: {item.name} 被用户操作打断 {attempt} 次，按未验跳过", file=sys.stderr)
                _mark_unverified(item, reports, "用户持续操作，未验")
                break
            print(
                f"==> 检测到用户操作（idle={watch.last_idle if watch.last_idle is None else round(watch.last_idle, 2)}s），"
                f"暂停 {item.name}：等 {IDLE_MIN:.0f}s 空闲后重跑"
                f"（{attempt}/{MAX_USER_RERUNS}，最长等 {IDLE_LEAVE_WAIT:.0f}s）",
                file=sys.stderr,
            )
            _restart_notice("UI 测试已暂停", "检测到你在操作 · 离开后自动继续")
            if wait_until_idle(IDLE_MIN, IDLE_LEAVE_WAIT) is None:
                print(f"warning: 等用户离开超时，{item.name} 按未验跳过", file=sys.stderr)
                _mark_unverified(item, reports, f"用户持续操作（{IDLE_LEAVE_WAIT:.0f}s 内没有空闲），未验")
                break
            _restart_notice("UI 测试进行中", "这条用例需要独占鼠标与键盘 · 请稍等")
    finally:
        native_driver.ACTIVITY_WATCH = None
    item.ihook.pytest_runtest_logfinish(nodeid=item.nodeid, location=item.location)
    return True


def pytest_sessionfinish(session, exitstatus):
    _stop_notice()
    if STATE_DIR is not None:
        try:
            state_driver.write_meta(STATE_DIR / "meta.json", {**_STATE_STATS, "worker": SLUG})
        except Exception as exc:  # noqa: BLE001 — meta 写失败不影响测试结果
            print(f"warning: 状态基线 meta 写入失败：{exc}", file=sys.stderr)


class _Handler(http.server.SimpleHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_GET(self):
        path = self.path.split("?")[0]
        if path == "/app.pdf":
            body = MINIMAL_PDF
            self.send_response(200)
            self.send_header("Content-Type", "application/pdf")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        super().do_GET()


@pytest.fixture(scope="session")
def slug():
    return SLUG


@pytest.fixture(scope="session")
def bridge(slug):
    instance = Bridge.wait_for_info_file(target.bridge_info_path(slug), timeout=90)
    # 后端 + 登录 + ContentView 就绪后 bridge 才能操作侧栏
    import time

    deadline = time.time() + 90
    while time.time() < deadline:
        state = instance.state()
        if state.get("ui_ready"):
            if not INSTANCE.is_file():
                pytest.fail(f"缺实例清单：{INSTANCE}；不能确认桥属于哪个测试实例")
            problems = ownership_errors(json.loads(INSTANCE.read_text()), state)
            if problems:
                pytest.fail("实例归属不明（别继续点）：" + "；".join(problems))
            # 站点内核偏好与上一轮 tab 都会残留，每轮先清掉（测试实例的数据是一次性的）。
            instance.call("reset_engine_preferences")
            instance.call("close_all_tabs")
            # Phase B：清干净后拍会话基线，teardown 按它归位。
            global _STATE_BASELINE
            if STATE_DIR is not None:
                deadline = time.time() + 5
                snapshot = None
                while time.time() < deadline:
                    try:
                        snapshot = _snapshot(instance)
                    except Exception as exc:  # noqa: BLE001 — 基线拍不到就只报告
                        print(f"warning: 会话基线拍失败：{exc}", file=sys.stderr)
                        snapshot = None
                        break
                    sidebar = snapshot["sidebar"]
                    extra = set(sidebar["tabs"]) - {"home"}
                    if not extra and not snapshot["browser"]["tabs"]:
                        break
                    time.sleep(0.1)
                _STATE_BASELINE = snapshot
            return instance
        time.sleep(0.5)
    pytest.fail("UI 未就绪（后端/登录/主窗口没起来），查应用日志")


@pytest.fixture(scope="module")
def auth() -> dict:
    """测试用户凭据；只在 --ship/--dev-server 的远程模式存在。"""
    if not REMOTE:
        pytest.skip("需要测试后端（--ship / --dev-server）")
    path = Path(AUTH_FILE)
    if not path.is_file():
        pytest.fail(f"缺测试用户凭据（{AUTH_FILE}）；应由 run_uitest.sh 生成")
    return json.loads(path.read_text())


@pytest.fixture(scope="module")
def api(auth) -> APIClient:
    return APIClient(SERVER, auth["token"])


@pytest.fixture(scope="module")
def native(bridge) -> NativeDriver:
    if not tools_available():
        pytest.fail("缺 agent-desktop / peekaboo；原生用例不能静默跳过")
    if not INSTANCE.is_file():
        pytest.fail(f"缺实例清单：{INSTANCE}")
    instance = json.loads(INSTANCE.read_text())
    if not instance.get("pid"):
        pytest.fail("实例清单没有 pid（build_instance.sh --launch 后才会回填）")
    driver = NativeDriver(instance, bridge)
    driver.verify_ownership()
    return driver


@pytest.fixture
def open_panel(native, bridge):
    """打开右栏面板 tab；refresh=True 时无视 30s 缓存强制回源。"""
    import time

    def _open(panel: str, refresh: bool = True) -> str:
        # 旧 tab 会保留搜索词/滚动位置/模式；关掉重开，保证新种子数据在首屏。
        try:
            native.click_button(f"browser.tab.close.panel:{panel}")
            wait_for(
                lambda: not any(
                    tab.get("id") == f"panel:{panel}"
                    for tab in (bridge.state().get("sidebar") or {}).get("tabs") or []
                ),
                timeout=5,
                message=f"旧面板 tab 没有关闭：{panel}",
            )
        except NativeError:
            pass
        native.click_button_retry(f"topbar.open-{panel}")
        wait_for(
            lambda: (bridge.state().get("sidebar") or {}).get("active_tab_id") == f"panel:{panel}",
            timeout=15,
            message=f"右栏没有切到面板 {panel}",
        )
        if refresh:
            time.sleep(0.4)
            bridge.call("refresh_active_panel")
        native.scroll_sidebar_to_top()
        return panel

    return _open


@pytest.fixture
def open_home(native, bridge):
    """切到右栏首页并强制回源（首页有 60s 缓存）。"""
    import time

    def _open() -> None:
        sidebar = bridge.state().get("sidebar") or {}
        if not sidebar.get("open"):
            bridge.set_sidebar_open(True)
        # 1440 屏上普通中栏最小 822，右栏最多 ~557 → 卡宽只有 246（三行档，没有信息行）。
        # PiP 会释放中栏并把右栏铺满可用宽，首页才会进信息档、渲染最近条目。
        bridge.set_pip(True)
        time.sleep(0.4)
        native.click_button_retry("browser.home")
        wait_for(
            lambda: (bridge.state().get("sidebar") or {}).get("active_tab_id") == "home",
            timeout=15,
            message="右栏没有回到首页",
        )
        bridge.call("refresh_home")
        native.wait_native("home.greeting", timeout=15)
        time.sleep(0.4)

    return _open


@pytest.fixture(scope="session")
def web(tmp_path_factory):
    root = tmp_path_factory.mktemp("uitest-web")
    (root / "index.html").write_text(INDEX_HTML)
    (root / "page2.html").write_text(PAGE2_HTML)
    (root / "cookie.html").write_text(COOKIE_HTML)
    (root / "fullscreen.html").write_text(FULLSCREEN_HTML)
    (root / "local.html").write_text(
        "<!doctype html><html><head><meta charset='utf-8'><title>Local File</title></head>"
        "<body><h1 id='h'>local file</h1></body></html>"
    )
    (root / "sample.pdf").write_bytes(MINIMAL_PDF)

    handler = functools.partial(_Handler, directory=str(root))
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), handler)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    base = f"http://127.0.0.1:{server.server_address[1]}"
    try:
        yield {"base": base, "root": root, "url": lambda name: f"{base}/{name}"}
    finally:
        server.shutdown()
        server.server_close()
