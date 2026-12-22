# UI 测试活动看门狗误报修复 + 非 UI 用例分层方案

- 日期：2026-12-21
- 状态：**已被后续变更取代（2026-12-22：整体移除 HIDIdleTime 看门狗与空闲门，改为显式 uitestd stop；保留 no_app 分层与超时默认值）**
- 分支：`fix/uitest-watchdog-tiering`
- 关联：
  - `docs/bugs/099-uitest-watchdog-hid-false-positive.md`
  - `docs/design/mac-apps/browser-uitest-harness/`（主设计 `design.md`、`intrusive-tier.md`、`targeted-subset.md`）
  - `client/xHelper/scripts/uitest/README.md`
  - `docs/bugs/097-uitest-fast-tmpdir-memory-guard.md`

估算（开工）：5 面 / 1 缝（targeted 真机验证需离场 4–6 分钟）/ 1 次真机往返 / 3 个待拍决定 · 约 2–4h
（阻塞主因是等离场窗口；本地纯逻辑与文档改动约 1–1.5h）

## 0. 一句话

先把 `HIDIdleTime` 看门狗的忽略窗口从「命令启动前」改成「命令执行全程（进行中抑制计数）+ 结束后冷却」并补齐 `osascript`/物理输入路径；修重试与超时放大；同时给 UI 套件加 `no_app` 标记，把约 204 条纯逻辑/API 契约用例从 App slot 拆到现有非 App worker，让「UI 回归」只跑真正需要 App 的约 147 条。

## 1. 范围

### 做什么

1. 修 `UserActivityWatch` 误报（`user_idle.py` 增加「注入进行中」抑制；`native.py` 所有物理输入入口统一包住 + 结束后冷却）。
2. 修重试/超时的放大问题：`conftest.py` 每个 retry attempt 重新 arm 超时；`ship` / `intrusive` / `targeted` / `regress` / `deep` 默认超时 300s（`safe` / `fast` 仍 180s）。
3. 给 UI 套件加 `no_app` 标记，把不需要 App 的用例路由到现有 `api` worker（`--no-app --fake-llm`，不占 App slot）；不改测试断言、不删除用例。
4. 补对应单测、bug 记录与文档/清单同步方案。

### 不做什么

- 不删除、不弱化任何现有非 UI 用例；只迁移执行位置。
- 不在本期逐条裁减剩下的真 UI 用例（约 147 条）——那属于按 `intrusive-tier.md` §4「unique yield 收益账」做的单独一轮审计。
- 不改产品代码（`server/`、`front-end/`、`client/xHelper/xHelper/`、`xHelperMac/`）。
- 不顺手改 iOS 或其他门禁。
- 不直接提交/合并/部署；实现完成后按流程评审、验证，提交需用户同意。

## 2. 背景与证据

### 2.1 一次 3 条 targeted 跑成 25 分钟的经过

作业 `job-20261221-183925-ce0d`（targeted，只选了 3 条；`plan.json`：`safe_cases=3`、`api_cases=0`、`exclusive_cases=0`）：

| 用例 | 首跑/重跑 | 结果与日志 |
|---|---|---|
| `test_document_delete_confirm` | 1 次 | 37s 通过 |
| `test_deep_05_help_and_replay` | 6 遍 | 首遍因 targeted 默认 180s 超时判失败（170s 时 faulthandler 打 `Timeout (0:02:50)!`，`pytest.xml` 的 232.184s 是它正常完整一遍的耗时；首遍被 180s 截断，第 2–6 遍各约 232s 且无超时保护）；6 遍都因 `interrupted` 被丢弃，最终 `skipped: 用户持续操作，未验` |
| `test_confirm_sheet_buttons_and_escape` | 6 遍 | 每遍约 20s（`dev-server.log` 的 6 次 `/api/images/upload` 时间戳每 21.3s 一次）；全部因 `interrupted` 被丢弃，最终 `skipped: 用户持续操作，未验` |

- `pytest.log` 45–56 行：deep_05 的 5 个误报采样 idle 为 `1.39/1.48/1.31/1.28/1.33s`（第 6 次只有 warning 无 idle；详情见 bug 099），confirm_sheet 为 `0.58/0.3/0.32/0.86/1.03s`；用户确认全程没有碰键鼠。
- 对照组 `test_document_delete_confirm` 没有被打断（37s 通过）——它使用 `activate()` + `agent click` / `peek click`，没有 `peekaboo press` 与 `osascript` Esc。
- 当前 `conftest.py` 的 `pytest_runtest_protocol` 在 `watch.interrupted` 时丢弃结果并重跑同一条最多 6 次；而 `pytest-timeout` 的计时器包在整个 protocol 外面（`pytest_timeout.py::pytest_runtest_protocol`），只 arm 一次，第一遍超时/触发后后续重跑不再计时。因此误报一次的成本是**整条用例重跑最多 6 遍**。

### 2.2 根因

1. **忽略窗口锚点在命令启动前，且没有结束冷却**
   - `drivers/native.py::_ignore_user_activity` 在 `agent()` / `peek()` 调子进程**之前**执行 `ACTIVITY_WATCH.ignore_for(3.0)`；命令自己耗时（peekaboo 冷启动实测 ~2.0s，热 ~0.54s；回归负载下更慢）时，HID 事件在窗口尾部才发生，`ignore_for` 到期后剩余 idle 不足阈值 1.5s；`UserActivityWatch`（`drivers/user_idle.py`）下一次 ~1s 轮询（`ioreg` 读 `HIDIdleTime`）就看到 `idle < 1.5s`。
   - deep_05 的误报值密集落在 1.28–1.48s（3s 窗口边界），符合命令延迟把冷却吃掉的形态。
   - 更不利的是：若命令本身执行超过 3s（例如 `type_native(headed=True)` 长文本、逐事件拖拽、CI 负载下 CLI 卡顿），中途 `ignore_until` 就过期，`finally` 还没机会设冷却。
2. **`osascript` 物理输入完全没进忽略机制**
   - `native.py::press_escape_foreground()` 直接 `subprocess.run(["osascript", "-e", 'tell application "System Events" to key code 53', ...])`，前后都没有忽略；它被 `test_confirm_sheet_buttons_and_escape` 调用，导致该用例每次被判「用户回来」。`exit_native_fullscreen()`、`click_dock_icon()` 的 System Events 点击同样没有包装。
3. **`activate()` / `ensure_user_front()` 的手工忽略只在启动前**
   - `activate()` 开头 `ignore_for(5.0)` 后调用 `dismiss_sheets()` + `peek("window", "focus", ...)` + `wait_front()`；若 focus 调用晚于 3.5s 才投递事件，剩余冷却同样不足。
4. **物理命令清单漏项**
   - `PHYSICAL_AGENT_COMMANDS` 缺 `mouse-wheel`（`native.mouse_wheel()` 用 `--headed` 发物理滚轮）；`agent-desktop` 文档还有 `double-click` / `triple-click` / `right-click` / `mouse-move` / `key-down` / `key-up` 等物理命令未列入。
5. **重试与超时的放大器**
   - `pytest-timeout` 的 `pytest_runtest_protocol` hookwrapper 只在整个 protocol 外层 arm 一次 `SIGALRM`；`conftest.py` 在内部循环重跑，第一次超时后 timer 已触发/取消，后续重跑无超时保护。
   - `drivers/coordinator.py:924-925` 只在 `regress` / `deep` 默认给 300s；`targeted`、`ship`、`intrusive` 都仍是 180s，而 `test_deep_05_help_and_replay`（约 232s，标记为 `intrusive` 且不是 `regress`）会被 `targeted`、`ship`（18 条独占）和 `intrusive`（29 条）执行——这三个模式不调都会必然超时判红。
   - `wait_until_idle` / `MAX_USER_RERUNS` 本身的设计（等 5s 空闲后重跑、最多 5 次）不需要改变；误报消失后只对真实的用户输入生效。

### 2.3 UI 套件现状（按 fixture 依赖重算当前 `suite.json` 361 条）

分类口径：测试函数签名（含参数化展开）依赖 `native`/`bridge`/`open_panel`/`open_home` → 需要 App/UI；只依赖 `api` → API-only；其余 → 纯逻辑（含 harness 自测）。

| 类别 | 条数 | 占比 | 当前执行位置 |
|---|---:|---:|---|
| 真需要 App/UI | 147（118 进 `app_shards` + 29 exclusive） | 41% | App slot（含 `test_12_token_file_is_private` 这种实测依赖运行中 App 的用例） |
| 只打后端 API（不需要 App） | 30 | 8% | 8 条 `test_agent_journeys` 已在 api worker；21 条 `test_contracts` + 1 条 `test_session` API 仍在 App 分片里 |
| 纯逻辑 / harness 自测（不依赖 App） | 184（按 fixture 粗分时把 `test_browser_bridge::test_12_token_file_is_private` 1 条也归在纯逻辑，共 185） | 51% | 182 条在 `app_shards`（占着 App slot worker 跑）+ 2 条 meta（`test_suite_inventory` / `test_layout_bug_samples`）skip |

> 口径说明：`test_browser_bridge.py::test_12_token_file_is_private` 虽然不请求 `bridge`/`native` fixture，但读取运行中 App 写出的 `test-bridge.json`，实际依赖 App，归入「真需要 App/UI 147」；因此上表三类之和 147 + 30 + 184 = 361。

按档位看：

- `--regress` 的 `app_shards` = 322 条：118 条依赖 App（117 UI + `test_12`）+ 182 纯逻辑 + 22 API-only → **204/322（63%）不需要 App**；加上 29 条 exclusive 才是全部真 App 用例（147）。
- `--fast` 的 `app_shards` = 307 = 103 依赖 App（102 UI + `test_12`）+ 182 纯逻辑 + 22 API-only。
- `--ship` 的 `app_shards` = 290 = 87 依赖 App（86 UI + `test_12`）+ 182 纯逻辑 + 21 API-only，另有 18 条 exclusive。
- 纯逻辑相关文件分布（含 2 条实际需 App 的用例，合计 186；其中非 App 纯逻辑 184）：`test_coordinator.py` 41、`test_uitestd.py` 27、`test_clean.py` 21、`test_state.py` 17（16 纯 + 1 条 `test_state_bridge_fields(bridge)` 需要 App）、`test_ownership.py` 11、`test_queue_store.py` 11、`test_resource_guard.py` 11、`test_fake_llm.py` 10、`test_doctor.py` 6、`test_nightly.py` 5、`test_override_state.py` 5、`test_build_cache.py` 3、`test_build_settings.py` 3、`test_catalog.py` 3、`test_manifest.py` 3（含 1 条 meta `test_suite_inventory`）、`test_protocol.py` 3、`test_fault_proxy.py` 2、`test_fixtures.py` 2、`test_layout_manifest.py` 1（meta）、`test_browser_bridge.py::test_12_token_file_is_private` 1（需要 App，保留在 UI 侧）。

**之前只做过侵入档内部迁移，没有做过非 UI 降级**：

- `intrusive-tier.md` 的批次 A–D 只是把 14 条从 `intrusive` 移到 `safe`（43 → 29），仍在 UI 套件里。
- `suite.json` 从 2026-12-15 的 278 条增长到当前 361 条，没有移出/删除提交。
- 文档里的计数（`client/xHelper/scripts/uitest/README.md` 的 279/270/323 等）也已落后于当前 361 条。

## 3. 方案 A：看门狗误报修复

### A1. `drivers/user_idle.py` + `drivers/native.py`：进行中抑制 + 结束冷却

**`UserActivityWatch` 增加「注入进行中」计数**（只靠 `ignore_for` 的固定截止时间无法覆盖任意长命令）：

```python
class UserActivityWatch:
    def __init__(...):
        ...
        self._lock = threading.Lock()
        self._active_injections = 0

    def begin_injection(self) -> None:
        # 物理注入命令执行期间一直抑制（无论命令耗时多久）
        with self._lock:
            self._active_injections += 1

    def end_injection(self, cooldown: float = 3.0) -> None:
        # 命令结束后再加完整冷却：事件可能在进程尾部才真正投递
        with self._lock:
            self._active_injections = max(0, self._active_injections - 1)
            if self._active_injections == 0:
                self._ignore_until = max(self._ignore_until, time.monotonic() + cooldown)

    def ignore_for(self, seconds: float) -> None:
        with self._lock:
            self._ignore_until = max(self._ignore_until, time.monotonic() + seconds)

    def _run(self):
        while not self._stop.wait(self.interval):
            # 先读 idle，再在同一把锁里复查抑制：若 ioreg 阻塞期间 begin_injection()
            # 开始并投递了物理事件（或刚好结束进入冷却），这次采样仍按抑制丢弃。
            idle = self._idle_fn()
            self.last_idle = idle
            with self._lock:
                suppressed = self._active_injections > 0 or time.monotonic() < self._ignore_until
            if suppressed:
                continue
            if idle is not None and idle < self.threshold:
                self.interrupted = True
                return
```

**`native.py` 统一入口**：新增私有上下文管理器（用 `begin_injection`/`end_injection`，异常路径也走 `finally`）：

```python
@contextmanager
def _suppress_user_activity(cooldown: float = 3.0):
    watch = ACTIVITY_WATCH
    if watch is None:
        yield
        return
    watch.begin_injection()
    try:
        yield
    finally:
        watch.end_injection(cooldown)
```

替换现有 `_ignore_user_activity(command, allowed)`，应用清单：

- `agent(*args)`：`physical = bool(args) and args[0] in PHYSICAL_AGENT_COMMANDS`，physical 时用 `with _suppress_user_activity(): return _run_json([...])`；非物理命令不包裹。
- `peek(*args)`：同上，用 `PHYSICAL_PEEK_COMMANDS`。
- `PHYSICAL_AGENT_COMMANDS` 补齐 `mouse-wheel`、`double-click`、`triple-click`、`right-click`、`mouse-move`、`key-down`、`key-up`（与 `agent-desktop` 文档/现状对齐）；`PHYSICAL_PEEK_COMMANDS` 在现有 `{press, click, type, drag, scroll}` 基础上补 `move`、`paste`（peekaboo 的合成指针/剪贴板粘贴输入；`action`/`set-value`/`see` 等非合成输入不列，`window focus` 由 `activate()` 显式包）。`dock`/`dialog` 等当前驱动未直接调用，留 R1 监控。
- `activate()`：去掉开头裸 `ignore_for(5.0)`，改成包住 `peek("window", "focus", ...)`（前 + 后冷却；`dismiss_sheets()` 里的 click 走 `agent()` 自己的包裹）。
- System Events 输入统一走 `_run_system_events(script, action: str, timeout: float = 15)`：在 `_suppress_user_activity()` 内跑 `osascript`，非零退出保留原有 `NativeError` 文案（不吞）；调用方：`press_escape_foreground()`、`click_dock_icon()`、`exit_native_fullscreen()`。
- `ensure_user_front()` 的 `ignore_for(5.0)`：它只做 `open -b`（不投 HID），可保留现值/改由统一 helper 管理，不算必须改动。
- `UserActivityWatch` 的阈值（1.5s）、轮询（1s）不变；不通过放大阈值/多次采样掩盖问题。

**已知取舍**：结束后 3s 冷却意味着用户在注入刚结束的 3s 内只碰一次键鼠、随后停手，可能被忽略（冷却结束后 idle 已 >1.5s）；持续使用电脑仍会在冷却结束后被捕获。为了测试不被误报打断，这个 tradeoff 可接受（见 §6 D1）。

### A2. `conftest.py` 重试循环：每个 attempt 独立超时

- 在 `pytest_runtest_protocol` 的 `while True` 内，每个 attempt 的 `runtestprotocol(...)` 前：
  - **按 item 级别取 timeout 设置**：用 `pytest_timeout._get_item_settings(item)`（pytest-timeout 2.4.0 已固定并在 `run_uitest.sh` 校验版本；尊重 `@pytest.mark.timeout(...)` 与全局 `--timeout`，不只用 `get_env_settings`）；在 conftest 里延迟 `import pytest_timeout`（放进 helper，不要顶层 import，避免 `inventory.collect --collect-only` 在缺插件环境直接 ImportError；导入失败给明确错误信息）。
  - 把 arm/cancel 包成 conftest 私有 helper（如 `_arm_attempt_timeout(item)` / `_cancel_attempt_timeout(item)`，内部调用 `item.config.pluginmanager.hook.pytest_timeout_cancel_timer(item=item)` / `pytest_timeout_set_timer(item=item, settings=settings)`），便于单测 monkeypatch。
  - `_arm_attempt_timeout` 与插件同条件守卫：仅当 `settings.timeout is not None and settings.timeout > 0 and not settings.func_only` 才 set（`func_only=True` 时由插件的 `pytest_runtest_call` wrapper 每次 attempt 自行覆盖，不重复 arm；未配置/0 时不 set，避免 `setitimer(..., None)` 报错）；任何情况都先 cancel 旧 timer。
  - 每个 attempt 前先 cancel 旧 timer，再按条件 arm；attempt 结束（`finally`）cancel。
- 注意：`pytest-timeout` 的 `pytest_runtest_protocol` hookwrapper 在进入我们的函数前会先设一次顶层计时器，外层 wrapper 退出时还会 cancel；我们的 `cancel → set` 会覆盖它，最后的 cancel 幂等。
- 不改变「先跑完当前 attempt 再丢弃结果」的行为（无法安全地在子进程中途中断）；只在 timeout / watchdog 提前触发时减少重复时长。

### A3. `coordinator.py`：默认超时按档位对齐

- `drivers/coordinator.py:924-925` 改为：
  ```python
  env.setdefault("XHAN_UITEST_TEST_TIMEOUT",
                 "300" if mode_name in ("regress", "deep", "targeted", "ship", "intrusive")
                 else "180")
  ```
  `safe` / `fast` 保持 180s；`ship` / `intrusive` / `targeted` 都会跑 `deep_05`（~232s），需要 300s；`XHAN_UITEST_TEST_TIMEOUT` 仍可显式覆盖。
- 同步/新增 `test_coordinator.py` 断言：`targeted/ship/intrusive/regress/deep` 默认 300、`safe/fast` 180；显式 env 覆盖优先。

### A4. 测试计划（实现时）

新增纯逻辑单测 `tests/xhan_helper/test_activity_guard.py`（属于非 App `no_app` 用例）：

1. `agent()` 物理命令（`click` 等）在命令执行期间 `watch._active_injections > 0`，结束时恢复并设冷却；非物理命令（`find`）不改变抑制状态。
2. `peek()` 同上（`press` 物理、`see` 非物理）。
3. 物理输入清单覆盖：`mouse_wheel()` / `mouse-wheel` 被判定为物理（并补 `double-click` 等集合成员断言）。
4. **长命令（> 冷却时长）**：用可控 clock/Event（或把「是否抑制」抽成 `_suppressed(now)` 纯函数 + 注入 clock）确定性断言：命令执行期间（含绕过多个冷却周期）不误报；结束冷却到点后才恢复判定；异常退出也走 `finally` 冷却。不要用真实 `sleep` + 线程调度赌时序。
5. **`idle_fn` 阻塞期间开始注入的竞态**：用 Event 卡住 `_idle_fn`（返回 0.1），期间调用 `begin_injection()`，释放后断言采样被丢弃、`interrupted` 为 False；再验证 `end_injection` 后冷却到点前仍忽略、到点后能判用户。
6. System Events 三个调用点（`press_escape_foreground`、`exit_native_fullscreen`、`click_dock_icon`）与 `activate()` 的 focus 包裹：fake watch 断言前后 begin/end 次数；`osascript` 非零退出仍抛 `NativeError` 且 `end_injection` 已执行。
7. `conftest` 重试循环：monkeypatch 私有 `_arm_attempt_timeout` / `_cancel_attempt_timeout` 与 `runtestprotocol`，模拟第一次被打断、第二次通过 → 断言每个 attempt 都 arm+cancel 一次、第一次报告被丢弃、第二次结果被记录；另断言 `timeout=None/0` 或 `func_only=True` 时 `_arm` 不调用 set；单测里不需要 patch pluggy hook。

真机 targeted 验证（需用户离场/空闲 ≥5s，通过 `uitestd submit --worktree . --only ...`）：

- `test_deep_05_help_and_replay` → **passed**（不再 skipped / 不再反复重跑；耗时约 3–4 分钟）
- `test_confirm_sheet_buttons_and_escape` → **passed**（~20s）
- `test_document_delete_confirm` → **passed**（~37s）
- 日志中不再出现 `检测到用户操作（idle=...），暂停 ...`；完整 `--regress` 留到实现+评审后再按 release 流程跑。

## 4. 方案 B：非 UI 用例分层（拆出 App slot）

### B1. 原则

- **只有需要 App（AX/桥/CEF/窗口/物理输入）的用例才进 App slot**；纯逻辑、harness 自测、HTTP 契约不占 App slot，但**继续执行、继续守门**。
- 不修改这些用例的断言内容；只加标记、必要时去掉 autouse `bridge` 依赖；仍由 pytest + uitestd 报告产出，失败仍让作业 rc 非 0。
- 复用现有 `api` worker（`kind="api"`，`run_uitest.sh --no-app --fake-llm --own-server`，不克隆/启动 App、不需要 App slot）；不改报告 schema/命令入口。

### B2. 标记与分类（精确清单与计数）

`pytest.ini` 注册新 marker（带说明）：`no_app: 不依赖 App 的纯逻辑 / API 契约；由非 App worker 执行`。

| 处理 | 文件/用例 | 条数 | 说明 |
|---|---|---:|---|
| 模块级 `pytestmark = pytest.mark.no_app` | `test_coordinator.py`、`test_uitestd.py`、`test_clean.py`、`test_ownership.py`、`test_queue_store.py`、`test_resource_guard.py`、`test_fake_llm.py`、`test_doctor.py`、`test_nightly.py`、`test_override_state.py`、`test_build_cache.py`、`test_build_settings.py`、`test_catalog.py`、`test_manifest.py`、`test_protocol.py`、`test_fault_proxy.py`、`test_fixtures.py`（17 个文件） | 167（含 `test_manifest::test_suite_inventory` 1 条 meta） | `test_manifest` 的 meta 用例按 B3 meta 优先级处理，有效路由 166 |
| 模块级 `pytestmark = pytest.mark.no_app` | `test_state.py`（先移出 `test_state_bridge_fields`，见下） | 16 | 把 `test_state_bridge_fields(bridge)` 移到 `test_ui_contracts.py` |
| 模块级 `pytestmark = pytest.mark.no_app` | `test_contracts.py`（21 条 API 契约） | 21 | 先移出 `test_ax_inventory` 到 `test_ui_contracts.py`；移除模块级 autouse `_clean_tabs(bridge)`（只给 AX 契约用的清理跟着移） |
| 函数级 `@pytest.mark.no_app` | `test_session.py::test_private_image_not_exposed_by_public_url` | 1 | 该文件 `pytestmark = pytest.mark.regress`；把 autouse `_clear_draft(bridge)` 改成只挂在 `test_panel_error_keeps_draft_and_retry` 上（显式 fixture 参数），否则整个模块仍会请求 `bridge` |
| 新文件 | `test_ui_contracts.py` | 2 | 放 `test_ax_inventory`（从 `test_contracts.py` 移出）和 `test_state_bridge_fields`（从 `test_state.py` 移出），需要 App/AX/bridge，留在 UI 分片；同步 `suite.json`/`CASES.md` 分组 |
| **不移动** | `test_browser_bridge.py::test_12_token_file_is_private` | 1 | 读取运行中 App 写出的 `test-bridge.json`，实际依赖 App 实例 |
| 保持 meta | `test_manifest.py::test_suite_inventory`、`test_layout_manifest.py::test_layout_bug_samples` | 2 | 需要全量收集结果，meta 优先、分片时 skip；`test_layout_manifest.py` 只有这 1 条，不加 `no_app` |

**数字核对**：

- `no_app` 标记收集 = 17 模块 167 + `test_state` 16 + `test_contracts` 21 + `test_session` 1 = **205 条**（含 1 条 meta，即 `test_manifest::test_suite_inventory`）。
- meta 优先剔除 1 条后，实际进入非 App worker 的 `no_app` = **204 条**：17 模块有效 166 + state 16 + contracts 21 + session 1。
- 其中 `no_app_safe`（不带 `regress` 标记，用于 `safe`/`ship`）= **203 条**；`test_session::test_private_image_not_exposed_by_public_url` 是 regress 标记（1 条），仅随 `fast`/`regress` 跑。
- 加上原有 `API_FILES` 的 8 条 `test_agent_journeys`（fast/regress）：`--fast`/`--regress` 的 api worker = **212 条**；`--safe`/`--ship` 的 api worker = **203 条**。
- 移出后 App 侧：`--regress` app_shards = 322 - 182 纯逻辑 - 22 API-only = **118**（117 UI + `test_12`）；加 29 exclusive 共 **147** 条 App 用例；`test_ui_contracts.py` 2 条（AX 契约 + bridge state 字段）留在 UI 分片，计入 118 里的 117 UI。
- 361 条收集总数不变；`test_layout_bug_samples` 保持 meta skip。

各档位最终计划（实现时以 `make_plan` 实际结果为准，先写测试钉住）：

| 模式 | app_shards | exclusive | api（非 App worker） | meta | 合计 |
|---|---:|---:|---:|---:|---:|
| `--safe`（默认） | 87 | 0 | 203（no_app_safe） | 0 | 290 |
| `--fast` | 103 | 0 | 212（8 journeys + 204 no_app，应用 slow 过滤） | 2（skip） | 317 |
| `--ship` | 87 | 18 | 203（no_app_safe，不含 regress journeys） | 0 | 308 |
| `--regress` | 118 | 29 | 212（8 journeys + 204 no_app） | 2（skip） | 361 |
| `--intrusive` | 0 | 29 | 0 | 0 | 29 |
| `--deep` | 0 | 44（29 侵入 + 15 slow） | 0 | 0 | 44 |

### B3. 调度改动（`drivers/coordinator.py`）

`collect_classes(mode)` 增加并显式返回几类集合，返回签名固定为 `(safe, intrusive, regress_ui, api, meta, no_app_all, no_app_safe)`（协调器解包顺序，测试同步）：

- 先算 `api_set = {n for n in regress_plain if Path(n.split("::")[0]).name in API_FILES}`（与 `api` 列表同一口径，当前 8 条 journeys；`regress_plain` 已排除 intrusive）；
- `no_app_all = [n for n in inventory.collect(TESTS_DIR, "no_app") if n not in meta_ids and n not in api_set]`（**204 条**，含 1 条 regress 的 `test_session`）；
- `no_app_safe = [n for n in inventory.collect(TESTS_DIR, "no_app and not regress") if n not in meta_ids and n not in api_set]`（**203 条**；不要用「`n not in regress_plain`」推导——`regress_plain` 排除了 intrusive，口径不等同「所有 regress」）；
- 过滤优先级：**`meta`（2 条） > `API_FILES`（journeys，8 条） > `no_app`（204 条） > 常规 regress/UI/safe**；`no_app_all`/`no_app_safe` 已在收集时剔除 meta 与 api_set；当前 API_FILES 与 no_app 无交集，仍加单测钉住「交集节点只进 api、不重复进 no_app」；
- 未来往 `API_FILES` 加非 regress 的用例：若标 `no_app`，会被 `no_app_all`/`no_app_safe` 收录并仍由 api worker 执行（不会漏跑）；若没标 `no_app`，会落入常规 safe/UI 分片（新增 API 文件用例时按此选标记）；
- `safe` 用 `inventory.collect(TESTS_DIR, "not regress and not intrusive and not no_app")`（fast 再 `and not slow`）；
- `api = [n for n in regress_plain if n in api_set]`（保持收集顺序，用于 `regress`/`fast`）；`regress_plain` 的其余部分去掉 `api`/`meta` 进 `regress_ui`；`no_app` 不进 `regress_ui`（`test_session` 那条是 regress，但已归 no_app）。

`make_plan` 保持现有位置参数顺序，只在末尾新增 keyword-only 默认空元组的两个参数：

```python
def make_plan(mode, safe, intrusive, regress_ui, api, meta,
              slots, all_nodeids, weights=None, slow=None, *,
              no_app_all=(), no_app_safe=()):
```

- `coordinator` 真实调用用关键字传入 `no_app_all=no_app_all, no_app_safe=no_app_safe`；既有单测可省略（默认空元组）但仍需按新语义补覆盖；`app = safe + (regress_ui if mode in ("regress","fast") else [])`（不含 `no_app`）。
- `plan["api"]`：
  - 原有 `api`（journeys）仍在 `regress` / `fast` 加入；
  - `no_app` 加入规则：`safe` / `ship` 用 `no_app_safe`（203，不含 regress 的 session API）；`fast` / `regress` 用 `no_app_all`（204，含 session API）；`intrusive` / `deep` 不加；
  - `fast` 的 `slow` 过滤统一应用在 `safe` / `regress_ui` / `no_app_all`（以及 `api`/`meta` 若未来出现 slow；当前无）；`safe`/`ship`/`regress` 不过滤 slow。
  - `plan["meta"]` 保持仅 `regress` / `fast`（`safe` / `ship` 不跑 meta）。
- `expected` 按模式显式相加：`safe` = safe + no_app_safe；`fast` = safe + regress_ui + api_journeys + no_app_all + meta（各集合已应用 slow 过滤）；`ship` = safe + intrusive + no_app_safe；`regress` = 全量；`intrusive` / `deep` 不变。继续执行严格「覆盖全集 / 不重不漏」检查。
- `targeted`：`make_target_plan(nodeids, *, api_files, meta_ids, no_app_ids)` 新增 `no_app_ids` 分类，优先级 `meta > api_files > no_app > ui`；`coordinator` 用 `inventory.collect(TESTS_DIR, "no_app")` 传入（或先收集一次复用）。选中的 `no_app` 用例走 api worker（`--no-app`，不启 App）；targeted 仍会先 `run_build` 构建基准 app（v1 语义，约 1 分钟构建开销；验收口径说明「不再占 App slot」而非「零构建」）。
- `plan.json` 字段保持兼容：`api_cases` 现在含非 App worker 的全部条数；`safe_cases` 仅 App shard 条数；不新增 schema 字段（文档和报告文案改称「非 App worker」；实现时检查 report 标签是否需要改）。
- `api` worker 本身已用 `--no-app --fake-llm --own-server`，可以跑纯逻辑用例（不依赖 App/桥）；`test_fake_llm` / `test_fault_proxy` 等自带临时端口，实现时在 api worker 实测确认不与 `--fake-llm`/自起后端冲突；`test_uitestd` / `test_coordinator` 的环境隔离沿用 bug 097 修复。

### B4. 守卫、测试与文档同步

- **护栏测试（必做）**：按**带 `no_app` 标记的 nodeid** 解析 fixture 传递闭包（通过 pytest 收集项的 fixture 依赖或等价解析；忽略 conftest 中未被该 nodeid 请求的 autouse 夹具——当前 conftest 没有请求 bridge 的 autouse），断言闭包中不含 `bridge` / `native` / `open_panel` / `open_home`。注意 `test_session.py` 模块里仍有使用 `bridge` 的 UI 用例（以及 `test_contracts.py` 拆分后仍有 UI 文件），不能按模块整体扫描；只检查被标记 `no_app` 的 nodeid。补正反例单测：正例（`test_session` 的 UI 用例用 bridge 不报；`test_private_image...` 标记 no_app 且闭包无 bridge 不报）、反例（给一个 no_app 测试加 `bridge` 参数应被护栏抓住）。
- 更新/新增 `test_coordinator.py`（纯逻辑，仍属 `no_app` 组）；**既有 make_plan/make_target_plan 调用点全部检查/更新**：`test_make_plan_covers_ship_and_regress`（`ship` 的 `api`/`meta` 断言更新：`ship` 有 `api`=no_app_safe、无 meta；`regress` 全量）、`test_make_plan_fast_covers_non_intrusive_non_slow`（fast 含 no_app 且应用 slow 过滤）、`test_make_plan_deep_covers_intrusive_and_slow`、`test_make_plan_intrusive_only`、`test_make_plan_fast_rejects_missing_case`、`test_make_plan_rejects_regress_collection_mismatch`、`test_make_target_plan_splits_ui_api_meta`（签名/优先级：meta > API_FILES > no_app > UI）、`test_targeted_main_manifest_and_env`（会真实调 `inventory.collect`，需覆盖 no_app 集合传递）；新增 `test_make_plan_no_app_api_intersection_is_exclusive`（交集只归 api）与 `test_no_app_files_have_no_bridge_fixture` 护栏（按 nodeid 闭包口径）。
- 重生成/更新：
  - **步骤 2 内先做**：`client/xHelper/scripts/uitest/targets/xhan_helper/baseline/suite.json`（361 条不变，文件成员变化；`inventory update`）与 `client/xHelper/scripts/uitest/CASES.md`（`catalog --write` 重生成），否则 `run_parallel.sh --plan-only` 会被 `catalog_problems` / `suite_problems` 预检拦住（rc=3）；
  - `client/xHelper/scripts/uitest/drivers/catalog.py`：把 `no_app` 加入 `RUN_MARKERS`，让 `CASES.md` 的「标记」列显示 `no_app`（说明该用例在非 App worker 执行），并补/更新 `test_catalog.py` 断言；
  - `client/xHelper/scripts/uitest/README.md`（各档计数 279/270/323 旧值 → 实际 290/317/308/361 或「约」写法；非 App worker 说明；超时文案 180s 那处同步）；
  - `docs/design/mac-apps/browser-uitest-harness/`：`intrusive-tier.md` §5（看门狗忽略生命周期、冷却、错误文案、排期口径）、`uitest-explained.md`（契约 22 条等旧引用 + 超时文案第 185 行附近）、`design.md` 相关计数 + 超时文案第 318 行附近；
  - `client/xHelper/scripts/uitest/targets/xhan_helper/baseline/coverage.md`（`test_contracts.py::test_ax_inventory` 路径改为 `test_ui_contracts.py`；`test_session` 行数/intrusive 描述校正）；
  - grep `test_contracts` / `test_ax_inventory` / `test_state_bridge_fields` / `180s` 全仓核对引用；
  - `pytest.ini` 新增 `no_app` marker；
  - 实现完成并验证后：更新 `docs/bugs/099-uitest-watchdog-hid-false-positive.md` 状态从「方案已定，待实现」改为已修复，并回填验证结果。
- 不改变 `AGENTS.md`（feature 分支不直接改；在本文末尾记 `## 实现与验证记录（2026-12-21）

- 本地纯逻辑：`test_activity_guard.py`（17 收集条：物理命令包裹、命令清单、长命令/异常冷却、`idle_fn` 阻塞竞态、三个 osascript 入口、activate focus、`_arm` 守卫、重试每 attempt arm/cancel）+ `test_coordinator.py`/`test_catalog.py`/`test_manifest.py`/`test_nightly.py` 全绿。
- 新增单测 21 条（`test_activity_guard` 17 + coordinator 3 + guardrail 1），总收集由 361 变 **382**（338 函数）；`suite.json` / `CASES.md` 已重生成。
- `run_parallel.sh --plan-only` 实测：safe 87 App + 224 api（合计 311）；fast 103 App + 233 api + 2 meta（338）；ship 87 App + 18 exclusive + 224 api（329）；regress 118 App + 29 exclusive + 233 api + 2 meta（382）；intrusive 29；deep 44。`no_app` 实际 225 条（含 21 条新增单测；`no_app_safe` 224；另 1 条 meta 优先）。
- 真机 targeted（2026-12-22，`job-20261222-102908-7bee`，主工作区）：`deep_05` 257.6s、`confirm_sheet` 20.4s、`document_delete` 41.3s 均 passed（3 passed / 319.5s，0 重跑、0 跳过），日志无「检测到用户操作」；`test_agent_physical_command_is_suppressed_for_duration` 走 `api` worker passed（0.08s），api 分片无 App 实例、不占 App slot。

## AGENTS.md 影响`，release 收口统一对账）。

## 5. 实现顺序与验收

1. **A**：改 `user_idle.py` + `native.py` + `conftest.py` + `coordinator.py` + 单测；跑相关纯逻辑测试（`test_activity_guard`、`test_coordinator`、`test_nightly` 等）。
2. **B**：加 `no_app` 标记、移 `test_ax_inventory`/`test_state_bridge_fields` 到 `test_ui_contracts.py`、拆 `test_contracts`/`test_session` 的 autouse `bridge`，补 `make_plan`/`targeted`/护栏单测；**先更新 `suite.json`（`inventory update`）与 `CASES.md`（`catalog --write`）**，再跑纯逻辑测试 + `run_parallel.sh --plan-only` 核对各档计数（不启动 App/不跑真机）。
3. ~~真机 targeted（需用户离场）：`deep_05`、`confirm_sheet`、`document_delete` 三条通过且无「检测到用户操作」；另跑一条 `no_app` 逻辑用例经 queue 走 api worker 通过，确认纯逻辑不再占 App slot。~~（已完成，见「实现与验证记录」）
4. 同步 `README.md`、`coverage.md`、`intrusive-tier.md`、`uitest-explained.md`、`browser-uitest-harness/design.md` 等文档与 bug 099 验证记录；等用户确认再决定提交/完整回归。

验收标准：

- 上述 3 条 targeted 结果 `1 passed` / 无 skip、无 watchdog 暂停日志；`deep_05` 首遍即可通过（300s 超时内）；`ship`/`intrusive`/`targeted` 默认超时 300s 的单测通过。
- `make_plan` 相关单测全绿：各模式无遗漏、无重复；`--regress` 计划 = app_shards 118 + exclusive 29 + api 212 + meta 2；`--safe` 87+203、`--fast` 103+212+2、`--ship` 87+18+203、`--intrusive` 29、`--deep` 44；`no_app` 不进 App shard。
- 361 条仍可全部收集且原有测试断言未被删改；新增测试钉住所有行为（含长命令 > 冷却、异常路径冷却、三个 osascript 入口、activate focus、targeted/ship/intrusive 超时、meta 优先级、no_app fixture 护栏）。
- 不引入产品代码改动；`scripts/check-agents-md.py` 通过（本轮不动 AGENTS.md）。

## 6. 风险 / 待拍决定

- **D1（冷却时长）**：结束后冷却 3s（与现有 3s 一致）还是 5s？推荐 3s；代价是注入后 3s 内用户的一次瞬时输入可能被吞（见 §A1 取舍）；进行中抑制已覆盖长时间命令，不依赖冷却长度。
- **D2（非 App worker 复用还是新建）**：推荐复用现有 `api` worker（no new job kind，改动最小）；若担心纯逻辑与 API journeys 共用进程互相拖累，可拆第二个 `--no-app` worker，但需要增加报告/队列改动（本期不做）。
- **D3（真 UI 用例的进一步裁减）**：本期只移非 UI 用例，不删真 UI；是否另开一轮按 `intrusive-tier.md` §4 收益账逐条审，留待你定。
- **R1**：`pytest-timeout` 2.4.0 的 `_get_item_settings`/hook 使用依赖 pin 版本；升级时需复查（单测与版本校验约束）。`HIDIdleTime` 行为依赖 macOS 与各 CLI 的注入实现；若仍有未覆盖的物理入口会再次误报，用「所有物理入口走统一上下文 + 统一 osascript helper」降低遗漏。
- **R2**：`test_deep_05` 单跑仍可能暴露冷启动等待「暂无消息」的时序问题（与看门狗无关）；若真机 targeted 复现，单独定位，不混入本方案。
- **R3**：`test_fake_llm` / `test_fault_proxy` 等用例在 `--no-app` worker 下自带临时端口，实现时在 api worker 实测确认不与 `--fake-llm`/自起后端冲突；`test_contracts`/`test_session` 去掉 autouse `bridge` 后需确认状态隔离无回归。
- **R4**：`suite.json`/`CASES.md`/README/baseline/coverage.md/uitest-explained.md 计数目前与现状 361 已漂移，本次一并更新，但 `AGENTS.md` 不动。
- **R5**：`test_targeted_main_manifest_and_env` 等既有测试真实调用 `collect`/`coordinator.main`，改签名/集合后需同步更新并避免触碰共享 tmp（bug 097 的隔离修复不能退化）。

## AGENTS.md 影响

- 「UI 改动验收 / 分层」：`--regress`/`--fast`/`--ship` 用例计数（当前 382 / 338 / 329；safe 311）、非 App worker 承接纯逻辑与 API 契约用例、`no_app` 标记与看门狗冷却/超时口径，需在 release 收口同步。
- 「Web 前端 / 客户端」无产品行为变更；仅测试工具链与文档计数变化。

## 后续变更（2026-12-22）

用户拍板：用户活动自动暂停/跳过机制的复杂度与鲁棒性问题不值得保留，改为**显式中止**。
- 删除 `drivers/user_idle.py`、`tests/xhan_helper/test_activity_guard.py`、`native.py` 的注入抑制、
  `conftest.py` 的暂停/重跑/空闲守卫（仅保留侵入提示蒙版，副标题指向 `uitestd stop`）、
  `uitestd` 的 `waiting_user` 门、`run_nightly.sh` 的等空闲逻辑；不再读取 `HIDIdleTime`。
- 新增 `uitestd stop [--force]`：不用查 id，取消当前 running job；`uitestd submit` 输出提示该命令。
- 保留 `no_app` 分层与超时默认值。当前套件 364（326 函数）：safe 293 / fast 320 / ship 311 /
  intrusive 29 / deep 44 / regress 364（app 118 + exclusive 29 + api 215 + meta 2）。
