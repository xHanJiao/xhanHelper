# 099 · UI 测试活动看门狗（HIDIdleTime）误报与重试放大

- 发现：2026-12-21（release `2026-12-21` 集中回归 / targeted 3 条验证）
- 影响：macOS UI 测试侵入档（`deep_05`、`confirm_sheet` 等）；纯测试工具链问题，不影响产品功能
- 状态：**已关闭（2026-12-22 后续变更：整体移除 HIDIdleTime 看门狗与空闲门，改为显式 `uitestd stop`）**
- 关联方案：[`docs/design/uitest-watchdog-tiering/design.md`](../design/uitest-watchdog-tiering/design.md)

## 问题表现

1. 用户全程没有碰键鼠，但侵入用例被反复判「用户操作回来」：
   - `job-20261221-183925-ce0d`（targeted，只选 3 条）：
     - `test_deep_05_help_and_replay` 被误报 6 次：首遍因 targeted 默认 180s 超时被截断，第 2–6 遍各约 232s 且无超时保护；结果全部丢弃，最终 `skipped: 用户持续操作，未验`；
     - `test_confirm_sheet_buttons_and_escape` 被误报 6 次，每遍 ~20s（`dev-server.log` 的 POST `/api/images/upload` 每 21.3s 一次），最终 `skipped`；
     - 对照 `test_document_delete_confirm` 37s 通过，没有被判「用户操作」。
   - 日志中的采样值：deep_05 为 `idle=1.39/1.48/1.31/1.28/1.33s`，confirm_sheet 为 `idle=0.58/0.3/0.32/0.86/1.03s`，恰好落在阈值 `USER_RETURN_IDLE=1.5s` 边缘。
2. 一次误报会被放大成整条重跑：
   - `conftest.pytest_runtest_protocol` 在 `watch.interrupted` 后丢弃当前结果并重跑同一条，最多 6 次（`MAX_USER_RERUNS=5`）；
   - 3 条 targeted 作业因此跑了约 25 分钟（pytest 1516s）。
3. 顺带暴露：`pytest-timeout` 只在第一次 attempt 外层 arm 一次计时器，后续重跑没有超时保护；targeted/ship/intrusive 默认 180s，`deep_05` 正常一遍要 ~232s，必然判超时红。

## 根因

1. **忽略窗口锚点在命令启动前，且没有结束冷却**：
   `drivers/native.py::_ignore_user_activity()` 在 `agent()`/`peek()` 调子进程**之前**执行 `ACTIVITY_WATCH.ignore_for(3.0)`。peekaboo/agent-desktop 命令启动耗时（冷启动实测 ~2.0s，热 ~0.54s，负载下更慢）把 HID 事件推到窗口尾部；窗口到期后 `UserActivityWatch`（`drivers/user_idle.py`，轮询 ~1s）读到 `idle < 1.5s` 就判「用户回来」。deep_05 的 1.28–1.48s 正是这个边界的采样结果。
   另外，命令执行超过 3s 时（如较长文本键入、拖拽、负载卡顿），`ignore_for` 中途就过期，`finally` 还没机会设冷却。
2. **`osascript` 物理输入完全没进忽略机制**：
   `native.press_escape_foreground()` 直接 `subprocess.run(["osascript", "-e", 'tell application "System Events" to key code 53'])`，前后无任何忽略；`exit_native_fullscreen()`、`click_dock_icon()` 同样。`test_confirm_sheet_buttons_and_escape` 正是调用它按 Esc 后被判用户操作。
3. **`activate()` 的手工 `ignore_for(5.0)` 只在 `peek("window","focus",...)` 前设一次**，同样可能被耗时吃掉。
4. **物理命令集合漏项**：`PHYSICAL_AGENT_COMMANDS` 缺 `mouse-wheel`（`native.mouse_wheel()` 的 `--headed` 物理滚轮），也未覆盖 `double-click`/`triple-click`/`right-click`/`mouse-move`/`key-down`/`key-up`。
5. **重试/超时放大**：
   - `pytest_timeout.py` 的 `pytest_runtest_protocol` hookwrapper 只在整个 protocol 外层 arm 一次 `SIGALRM`，`conftest` 内部循环重跑后 timer 已消耗，后续 attempt 无超时；
   - `coordinator.py:924-925` 仅 `regress`/`deep` 默认 300s，`targeted`（选到 deep_05）、`ship`（18 条独占含 deep_05）、`intrusive`（29 条含 deep_05）都仍 180s，必然超时判红。

## 最终方案

### 看门狗忽略生命周期

- `UserActivityWatch` 增加「注入进行中」计数（`begin_injection()` / `end_injection(cooldown)`）+ 锁：`_run` 先读取 `_idle_fn()`，再在同一把锁内复查 `_active_injections > 0 or now < _ignore_until`，命中则丢弃该次采样（覆盖 `ioreg` 阻塞期间 `begin_injection()` 开始并投递事件的竞态）；`ignore_for()` 也持同一把锁。`end_injection` 在计数归零时把 `_ignore_until` 推到 `now + cooldown`（默认 3s）。
- `drivers/native.py` 用 `_suppress_user_activity()` 上下文管理器包住所有物理输入：`agent()` 的物理命令（补齐 `mouse-wheel` 等）、`peek()` 的物理命令（`PHYSICAL_PEEK_COMMANDS` 补 `move`/`paste`）、`activate()` 的 `peek("window","focus",...)`、以及统一 `_run_system_events()` 包装的 `press_escape_foreground` / `exit_native_fullscreen` / `click_dock_icon`（异常路径也走 `finally` 冷却，`osascript` 非零退出保留原报错）。
- 保持阈值 1.5s / 轮询 1s 不变。

### 重试与超时

- `conftest.py` 每个 attempt 前用 `pytest_timeout._get_item_settings(item)`（延迟 import；尊重 item marker 与全局 `--timeout`）重新 arm `SIGALRM`/timer，attempt 结束即 cancel；`runtestprotocol` 的丢弃/重跑逻辑不变。
- `coordinator.py` 默认超时：`regress`/`deep`/`targeted`/`ship`/`intrusive` = 300s；`safe`/`fast` = 180s；`XHAN_UITEST_TEST_TIMEOUT` 可覆盖。
- `test_deep_05` 等长用例在 `ship`/`intrusive`/`targeted` 不再被 180s 判红。

### 验证

- 新增纯逻辑单测：长命令（> 冷却）中途不误报、结束后冷却、异常路径冷却、`idle_fn` 阻塞期间 `begin_injection()` 竞态、三个 osascript 入口、`mouse-wheel`、peek `move`/`paste`、`activate()` focus 包裹；`conftest` 每个 attempt 重新 arm/cancel 与报告丢弃/记录行为；各模式默认超时。
- 真机 targeted 三条（需用户离场）：`deep_05`、`confirm_sheet`、`document_delete` 均 passed，且日志无「检测到用户操作」。
- 完整 `--regress` 留实现+评审后按 release 流程执行；细节以 design.md §A1/A2 为准。

## 复发自查（2026-12-22 起已无看门狗）

- 测试不再自动暂停/跳过/重跑；跑中要停止用 `uitestd stop [--force]`（无需 job id），确认取消后状态为
  `canceled` rc=143 且清理无残留。
- 若再出现「用户操作导致自动暂停/跳过」，先检查是否有人重新引入 HIDIdleTime/用户活动检测（当前代码
  不应包含该逻辑）。
- 检查 targeted/ship/intrusive 默认 `XHAN_UITEST_TEST_TIMEOUT=300`。

## 实现与验证

- 修改文件：`drivers/user_idle.py`、`drivers/native.py`、`drivers/coordinator.py`、`tests/xhan_helper/conftest.py`、`drivers/catalog.py`、`pytest.ini`、`tests/xhan_helper/test_activity_guard.py`、`test_ui_contracts.py`、`test_coordinator.py`、`test_manifest.py`、`test_catalog.py` 及各 `no_app` 标记文件；文档与 `suite.json`/`CASES.md` 已同步。
- 本地验证：`test_activity_guard.py`、`test_coordinator.py`、`test_manifest.py`、`test_catalog.py`、`test_nightly.py` 全绿；`run_parallel.sh --plan-only` 各档计数与设计一致（382 总收集；regress 118 App + 29 exclusive + 233 api + 2 meta）。
- 真机 targeted（2026-12-22，`job-20261222-102908-7bee`，主工作区）：`deep_05` 257.6s、`confirm_sheet` 20.4s、`document_delete` 41.3s 均 passed（3 passed / 319.5s，无重跑），日志无「检测到用户操作」；`test_activity_guard.py::test_agent_physical_command_is_suppressed_for_duration` 经 `api` worker passed（0.08s，api 目录无 App 实例），确认 `no_app` 不占 App slot。

## 后续变更（2026-12-22）

修复后续真机 targeted 验证通过（`deep_05`/`confirm_sheet`/`document_delete` 均 passed、无「检测到用户操作」），
但用户认为「检测用户活动 → 自动暂停/跳过/重跑」本身复杂、鲁棒低，拍板整体移除：
- 删除 `drivers/user_idle.py`、物理注入抑制、conftest 暂停重跑与超时重 arm、侵入空闲守卫、`uitestd waiting_user`
  与 `run_nightly.sh` 等空闲；测试不再读取 `HIDIdleTime`。
- 显式中止：新增 `uitestd stop [--force]`（取消当前 running job，不用查 job id；SIGTERM 进程组清理 + 状态
  `canceled` rc=143），提示蒙版与 `submit` 提示该命令；`uitestd cancel <job-id>` 继续支持指定 job。
- 保留 `no_app` 分层（套件 364 / 326 函数）与按档位超时默认值（300s/180s）。
