# bug 098：`agent_browser_select` 在 macOS CEF 下弹原生 Cocoa 菜单卡死主线程

## 问题表现（2026-12-19 `job-20261219-124017-34f1`，mode=fast，8GB M1）

- `tests/xhan_helper/test_browser_agent_tools.py::test_form_fill_type_select_check_press_and_ref_stability`
  首跑与重跑都失败在同一调用：`agent_browser_select(tabId, selector="#color", value="green")`。
- 测试桥 `POST /command` 在客户端侧等满 60s 报 `socket.timeout`；重跑阶段 `cef_check` 的 `state`
  也 15s 超时（`retry/cef.log: bridge timeout`），即整个应用主线程不再响应测试桥。
- 首跑失败后其余 152 条用例仍通过（原生菜单后来被关掉）；重跑只有这一条用例，应用一直卡到被清理。
- 12 月 15 日 `d5b73c12` 引入 CEF 控制通道迁移后该用例即未在真机通过（2026-12-17 定向作业
  `job-20261217-112502-dcb9` 已失败），不是 bug 097 的 uitest 框架改动引入。

## 根因

- `BrowserToolProvider.cefSelect` 先 `inspectJS` 给 `<select>` 调 `e.focus()`，目标选项与当前
  `selectedIndex` 不同时用 `Input.dispatchKeyEvent` 发送 `ArrowDown`/`ArrowUp` 循环切换。
- macOS 的 Blink（`MenuListSelectType`）与 Linux/Windows 不同：聚焦的闭合 `<select>` 收到
  `ArrowDown`/`ArrowUp`/`Space` 会打开浏览器进程的原生 Cocoa 弹出菜单（`ExternalPopupMenu` /
  `NSMenu`），而不是在渲染进程原地改选中项。
- 菜单模态追踪期间，宿主 CEF 的 `external_message_pump` 心跳（`CefBridge.mm` 的 `pumpOnce`）
  与 GCD 主队列无法推进：`devToolsCallMethod` 的 5s 超时 `dispatch_after(main)` 不触发、
  `TestBridge` 的 `Task { @MainActor }` 也排不上，HTTP 响应挂到客户端 60s 超时。测试页开在
  后台 parked agent tab，菜单无人关闭就一直卡住。
- 表单测试里 `#color` 初始选中 `red`，目标 `green`（index 0 → 1），正好触发一次 `ArrowDown`。
- 设计文档 `docs/design/mac-apps/browser-cdp-control/design.md` §3.5 当初已把 `select` 标成
  「低风险例外；后续真机复核」，未在真机通过过。

## 最终方案（2026-12-19）

- `BrowserToolProvider.cefSelect` 删除 focus + `ArrowDown`/`ArrowUp` 键盘路径；改为单条
  isolated-world JS：校验元素是 `<select>` 且找到匹配选项（错误文案保持原样）→ 若
  `e.value !== _hit.value` 则 `e.focus()`、`e.value = _hit.value`、派发冒泡 `input`/`change`、
  `blur` → 回读 `e.value === _hit.value` 校验。
- 事件 `isTrusted=false`，属设计文档已记录的低风险例外（表单提交/受控组件按 value 与事件处理）。
- 同步更新 `docs/design/mac-apps/browser-cdp-control/design.md` §3.5、风险、§4.3 和尾部「后续变更」。
- 不做（另行评估）：`agent_browser_press` 若对聚焦的 `<select>` 发方向键/空格，仍会触发同一
  原生 Cocoa 菜单。

## 验证

- 本地：`git diff --check`、`scripts/check-agents-md.py`、`client/xHelper` `swift test`（rc=0）、
  `make ci`（Go 覆盖率 83.95%）通过；测试文件 `python3 -m py_compile` 通过。
- 真机队列单条（worktree `fix/browser-select-macos-popup`，`job-20261219-185420-87b7`）：
  `test_form_fill_type_select_check_press_and_ref_stability` **passed 12.5s**，`cef_check` PASS。
- 真机队列 `--fast`（`job-20261219-185647-33a3`，`attempts=0`，wall 860.8s）：
  **315 passed / 0 failed / 2 skipped**（`safe-0` 154、`safe-1` 153、`api` 8 passed + 2 skipped）；
  目标用例 `safe-1 passed 12.3s`；`job_metrics(outcome=completed, peak_mem=830.9MB,
  min_mem_free=48%, max_swapout=0.0, peak_load=8.29, slots=2)`。
- 第 1 轮评审 P2 补测：用例新增断言 select 派发的 `input`/`change` 事件（`trusted:false`、
  `value:"green"`），以及非 `<select>`、无匹配选项、受控 `<select id="locked">` 回滚后
  「下拉赋值失败」三条错误文案；补测后单条队列 `job-20261219-191607-e891` **passed 12.2s**，
  `--fast` 重跑 `job-20261219-191852-3d18` succeeded（`attempts=0`，wall 740s，
  **315 passed / 0 failed / 2 skipped**，目标用例 `safe-1 passed 10.8s`）。
- 第 2 轮评审 P2 补测：新增同值重复选择断言（不新增 `input`/`change` 事件且值仍为 `green`）；
  最终测试树单条队列 `job-20261219-192057-512d` succeeded，目标用例 **passed 13.75s**。
- 收尾：报告只留最新一份，worktree 1.15G / 4.0G，测试 tmp / 测试数据根清零；评审第 3 轮
  **VERDICT: PASS**。
