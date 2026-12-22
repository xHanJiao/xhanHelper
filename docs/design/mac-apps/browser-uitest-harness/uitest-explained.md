# UI 测试底座：一页说明

> 面向 agent 的压缩索引；给人看的完整版是 `design.md`、`README.md`、`CASES.md`。
> 用例数字以 `client/xHelper/scripts/uitest/targets/xhan_helper/baseline/suite.json` 为准。

## 它是什么

一套跑在 macOS 上的端到端 UI 测试：从当前 worktree 编译一个**独立 bundle id** 的
`xhanHelper` 测试实例，连**独立 SQLite** 后端，用原生 AX、DEBUG 测试桥、CEF CDP
和 HTTP/SSE 四只手驱动真实界面，断言界面与数据库两边都对。

它替代的是「每次改完手动把 App 点一遍」，不替代单元测试。

## 当前规模（2026-12-22）

| 口径 | 数量 |
|---|---:|
| 收集用例（pytest nodeid） | **320** |
| 测试函数 | 294 |
| 安全档（默认 / `--dev-server`） | 263（53 App + 210 非 App） |
| 日常快档 `--fast` | 287（66 App + 219 非 App + 2 meta skip） |
| 验收门 `--ship` | 276（53 App + 13 侵入独占 + 210 非 App） |
| 只跑侵入 `--intrusive` | 24 |
| 夜间补差 `--deep` | 33 |
| 完整回归 `--regress` | 320（75 App + 24 侵入独占 + 219 非 App + 2 meta skip） |

- 非 App 用例（`no_app` 标记的纯逻辑 / API 契约，含 8 条 API 旅程）由 `api` worker
  （`--no-app --fake-llm --own-server`）执行，不占 App slot；需要 App 的 UI 契约在
  `test_ui_contracts.py`（1 条）仍留 App 分片。

- 参数化展开：`test_api_requires_auth` 10、`test_api_shape` 9、
  `test_bug_034_topbar_clears_card` 7。
- 侵入用例分布：`--ship` 比安全档多 13 条；`--regress` 另有 11 条（菜单/确认框、文件面板、全屏、拖拽、a11y 等）。
- 最近一次并行 `--safe`（B9 时 162 条）：2026-12-12 **162 passed / 0 failed / 0 skipped**，两 slot
  235s / 238s（含构建 17s，报告 `.opencode/html/uitest-p0b/20261212-102143-parallel/report.html`）。
- 最近一次 `--ship`（B9，当时 185 条）：**全绿**（安全档 162：208s / 233s；exclusive 23 条 560s，
  一条既有标签页关闭用例重跑后过）；
  报告 `.opencode/html/uitest-p0b/20261212-102745-parallel/report.html`。
- 最近一次 `--fast`（分层门）：三轮 **4m08s / 4m02s / 4m13s** 全绿（192 条；build 14–16s，
  三 shard 207–238s）；报告 `.opencode/html/uitest-p0b/20261212-122807-parallel/report.html`、
  `.opencode/html/uitest-p0b/20261212-123349-parallel/report.html`、
  `.opencode/html/uitest-p0b/20261212-123959-parallel/report.html`。
- 2026-12-15 侵入档批次 B/C/D（11 条移 safe）后单跑 12 passed（2m13s）；全量 `--fast` 首次
  233/234 通过，1 条 flaky（`test_panel_artifact_row_opens_reader`）已由搜索词泄漏修复并用
  配对回归验证（2 passed / 26.7s），完整 fast 复跑留夜间。
- 最近一次完整 `--regress`（2026-12-14，worker 改版合入后的最终代码）：**278 passed / 0 failed /
  0 skipped**（safe-0 113 + safe-1 115 + exclusive 40 + api 10；**0 重跑**，build 55s）；
  报告 `.opencode/html/uitest-p0b/20261214-225507-parallel/report.html`。
- 夜间 `--deep`（当时 51 条 = 39 侵入 + 14 slow；现 53）：2026-12-12 两轮 **16m45s / 15m45s** 全绿，
  首轮 4 条失败重跑（3 条文档用例是分页用例遗留搜索词，已修），第二轮只剩关后台 tab
  1 条重跑（面板 tab 未清 + tab 条不跟激活项，已修）；9 条故障代理用例 skip
  （只在 `--regress` 跑）。完整 `--regress` 发布前一次。
  上一轮 B4 收口 182 passed / 2 skipped / 约 14 分 42 秒
  （报告 `.opencode/html/uitest-p0b/20261211-193620-parallel/report.html`）。
- API 旅程默认接本地脚本化 LLM（`--fake-llm`，见下文），8 条从约 14 分钟降到 0.2 秒；
  真实供应商契约暂由 UI 旅程（`test_journeys.py`）守。

## 状态基线（Phase B：自动归位 + 闸）

- 每条使用 UI fixture 的用例，setup 后拍 before、call 结束拍「测完即测」，归一化后 diff
  写 `<run>/state/leaks.jsonl`；报告出「状态残留用例（归位后，按失败算）」卡片。
- teardown 按**会话基线**归位（PiP → 标签 → 窗口 → 侧栏宽度 → 开合 → 引擎偏好），
  只对真改过的用例发命令；派生字段（`min_width` / `content_min_width`）只验
  「store == AppKit」+ 稳定，不硬卡基线。
- 归位后仍有 `must_restore` 残留（派生字段除外）或归位失败 → 按失败算，走重跑 / flaky；
  `XHAN_UITEST_STATE_GATE=0` 关闭闸，`XHAN_UITEST_STATE_PROBE=0` 整体关闭。
- 字段语义、政策与 Phase A 首跑数据见
  `docs/design/mac-apps/browser-uitest-harness/state-map.md`。
- 探针自身失败只记 `probe_error`，不掩盖原失败，也不把绿色用例判红。

## 磁盘与构建缓存

- 每分支固定工作区默认 **4G 预算**（`uitest.json` `branch_budget_gb` / `XHAN_UITEST_BRANCH_BUDGET_GB`）；
  超限按 tmp → 旧报告 → 后端缓存 → DerivedData 清，仍超拒绝开跑；`uitestd status --disk` 可看占用。
- 后端二进制固定单份覆盖 `.opencode/uitest/cache/backend/xhan-helper`（`xhan-helper.key` 记源码 key，
  变了才重编；旧 `<key>/` 目录由 clean 清）。
- App 构建的 DerivedData 固定在工作树 `.opencode/uitest/DerivedData`；删 worktree /
  `uitest-clean --all` 时一起清。
- `xcodebuild` 并发上限：≤12GB 机器默认 `-jobs` 减半（8GB/8 核 → 4），
  `XHAN_UITEST_XCODE_JOBS` 可显式覆盖。
- run 目录只留最新 1 份（`latest` 软链指向它）；保留 run 的 `slots/`、`backend-data/` 自动清，
  worker `TMPDIR` 指向分支 `.opencode/uitest/tmp/` 跑前/跑后清空。
- 测试实例数据根/日志根/CEF 启动克隆（`$TMPDIR/../X/xhanx.cn.xHelperMac.dev.<slug>.code_sign_clone`）/
  url_fetcher 临时目录在实例结束（正常/取消/超时/崩溃恢复）由 `cleanup_slug` 删除（活跃实例跳过克隆；
  `--keep` 保留数据根）。
- 可用空间低于 15G 时 `run_parallel.sh` / `run_uitest.sh` 直接拒绝开跑；
  `XHAN_UITEST_MIN_FREE_GB` 可调。
- 清理：`make uitest-clean`；先看会删什么：
  `client/xHelper/scripts/uitest/clean.sh --dry-run`。默认不再删共享 SourcePackages/CEF 缓存与
  daemon locks，纳入 TMPDIR 残留（peekaboo-see / xh-cef-*-probe / 测试前缀 url_fetcher）与测试前缀克隆；
  `--all` 显式才额外清 CEF 缓存和当前 worktree DerivedData。

## 10 个巡逻区

| 区 | 条数 | 主要文件 |
|---|---:|---|
| 真实对话旅程 | 21 | `test_journeys.py` 7、`test_agent_journeys.py` 8、`test_input_bar.py` 6 |
| 会话切换 | 5 | `test_conversations.py`（下拉切换 / 新建 / 改名刷新 / 悬停归档 / ⌘N） |
| 原生窗口与菜单 | 10 | `test_native_ui.py` 7（`native_05` 不进 `--ship`；`--regress`、`--deep`、`--intrusive` 会跑）、`test_deep_probe.py` 2（`deep_04` 已移 safe）、`test_window_chrome.py` 1 |
| 浏览器与 CDP | 8 | `test_browser_bridge.py` |
| 浏览器真实界面 | 4 | `test_browser_surfaces.py`（起始页快捷站 / 地址栏建议 / 收藏夹 / 历史与下载，1 条 intrusive） |
| 接口契约 | 21 | `test_contracts.py`（`no_app`，非 App worker） |
| UI 契约 | 1 | `test_ui_contracts.py`（AX identifier 含无 engineSwitch 负向断言） |
| 面板与图片 | 8 | `test_surfaces.py` 1、`test_images.py` 5、`test_panels.py` 2 |
| 布局几何 | 17 | `test_layout.py` |
| 用例护栏 | 97 | `test_manifest.py` 4、`test_protocol.py` 3、`test_catalog.py` 3、`test_layout_manifest.py` 1、`test_doctor.py` 6、`test_override_state.py` 5、`test_ownership.py` 11、`test_fault_proxy.py` 2、`test_fixtures.py` 2、`test_coordinator.py` 44、`test_nightly.py` 3、`test_build_settings.py` 3、`test_fake_llm.py` 10 |
| 面板状态矩阵 | 3 | `test_panel_states.py`（500 / 延迟，`--regress` + 故障代理） |
| 首页与书架 | 4 | `test_home.py` 3、`test_books.py` 1（数据工厂夹具） |
| 账单列表 | 4 | `test_bills.py`（搜索 / 分类·owner 筛选 / 统计 / 分页） |
| 文档面板 | 5 | `test_documents.py`（模式 / 读者层级 / 搜索 / 回收站恢复 / 分页，`--regress`） |
| 灵阅面板 | 3 | `test_artifacts.py`（模式 / 搜索 / 分页，`--regress`） |

「用例护栏」不测 App，测测试本身没烂：清单没被悄悄删、CASES.md 没过期、
桥协议没被改坏、多实例归属没串、构建残留能自愈。

## 一次运行（以 `--ship` 为例）

1. 静态门：`make ci` → `ci-frontend` → `swift test`；不过就不开 App。
2. 起一次性后端：从当前 worktree `go build`，独立 SQLite（`APP_ENV=test`）、
   一次性测试用户、基线账单、本地假方舟；端口优先 8080–8089。
3. 构建测试实例：独立 DerivedData；bundle id / 数据根 / 日志 / 偏好域 / CDP 端口
   全部带 slug；开测试桥，连第 2 步后端。
4. 跑用例：`--ship` 跑 276 条（53 App 分片 + 13 侵入独占 + 210 非 App worker；并行门把 App 分片分到 2 个 slot）；
   测试不检测用户活动/不自动暂停；要中止执行 `client/xHelper/scripts/uitest/uitestd stop`。
5. CDP 自检：Playwright 连 CEF 验标题、点击、导航、清 cookie，证明网页真能渲染。
6. 出报告并拆沙盘：`report.html` + 失败现场；`--keep` 可留实例手工点。

退出码：`0` 全绿 / `1` 真失败 / `3` 没验成（后端起不来、锁屏、端口抢不到；
**UI 未验，不算通过**）。

## 四只手

| 手 | 能干什么 | 不能干什么 |
|---|---|---|
| HTTP / SSE | 登录、直接发聊天、查库、验 401/字段 | 证明界面更新了 |
| 测试桥（DEBUG only） | 读侧栏/tab/窗口/布局、切引擎、开 URL/文件、注入启动态 | 点控件、任意 JS eval、碰 WK 页面 |
| 原生 AX / 真输入 | 真点击/键盘/拖拽、按 identifier 定位、截图、读 AX 树、点 Dock | 后台发键盘（要前台）、读 SwiftUI 内部状态 |
| CEF CDP | 网页内点击/导航/断言、真实渲染 | 原生控件、WK 页面 |

## 安全边界

- **只碰一次性沙盘**：独立 SQLite、独立用户、独立 bundle id、独立端口；不写 prod。
- `--dev-server` 复用本 worktree 的 `make dev` 时才会写 dev 库；`--ship` / `--regress`
  永远自起独立 SQLite。
- 安全档不点鼠标、不抢前台；侵入档才碰物理鼠标/键盘/前台。
- 测试不再读取 `HIDIdleTime`、不做用户活动暂停/跳过/重跑；侵入用例独占键鼠时显示提示蒙版，
  显式中止用 `uitestd stop`（取消当前 running job，清理进程组/实例/后端）。
- 构建 / 实例 / 焦点 / 鼠标各一把锁，多 worktree 并行不打架。

## 常用命令

```bash
client/xHelper/scripts/uitest/run_uitest.sh                    # 安全档
client/xHelper/scripts/uitest/run_uitest.sh --dev-server       # 同上，调试用
client/xHelper/scripts/uitest/run_uitest.sh --ship             # 验收门
client/xHelper/scripts/uitest/run_uitest.sh --regress          # 完整回归
client/xHelper/scripts/uitest/run_uitest.sh --doctor           # 只读诊断进程归属
client/xHelper/scripts/uitest/run_uitest.sh --dev-server -- -k <函数名>  # 单条
client/xHelper/scripts/uitest/run_parallel.sh --fast           # 日常快档（约 5–6 分钟）
client/xHelper/scripts/uitest/run_parallel.sh --intrusive      # 只跑侵入（独占键鼠）
client/xHelper/scripts/uitest/run_parallel.sh --deep           # 夜间补差：侵入 + slow
client/xHelper/scripts/uitest/run_nightly.sh                   # 睡前后补（按 fast 结果自动选档）
```

报告在 `.opencode/html/uitest-p0b/<时间戳>-<slug>/report.html`。

## 文件地图

```
client/xHelper/scripts/uitest/
├── run_uitest.sh                 # 单实例入口：门 / 起后端 / 构建 / pytest / 报告
├── run_parallel.sh               # 并行门：协调器（一次构建 + N 个 App slot；fast / deep）
├── run_nightly.sh                # 睡前入口：按 fast 结果选档
├── uitest.json                   # app_slots / fast_app_slots / retry_failed 默认配置
├── protocol/                     # 桥协议版本与信封校验
├── drivers/                      # native / bridge / api / locks / artifacts / report / catalog
│                                 #   + coordinator（调度）/ nightly（选档）/ inventory / settings
├── targets/xhan_helper/          # App 专有：常量、构建、克隆、测试用户、种子、假方舟、基线
├── tests/xhan_helper/            # 320 条用例（294 个函数）
├── CASES.md                      # 用例目录（由源码生成，test_manifest 校验）
└── README.md
```

## 已知未覆盖 / 风险

- 双击标题栏缩放**未自动化**：`hiddenTitleBar` 下 topbar 覆盖标题区，真实双击不触发
  系统缩放；需要产品先补手势。
- `--regress` 仍依赖真实 LLM 选工具；模型偶发选错会造成假红。
- 失败重跑只用于诊断：首跑失败 + 重跑通过仍算 `flaky`（失败），JUnit 保留第一次失败；
  门不会因为重跑而变绿。
- 超时：单测默认 180s（`--safe`/`--fast`）；`--regress`/`--deep`/`--targeted`/`--ship`/
  `--intrusive` 300s（`XHAN_UITEST_TEST_TIMEOUT` 可覆盖），作业 30 分钟硬上限；超时按失败算、
  不重跑。`pytest-timeout` 的 signal 法只 dump 其他线程栈，主线程靠早 10s 的
  `faulthandler_timeout` 补。
- `-k` / `-m` 过滤运行时跳过用例清单对账；只有完整门才校验 `suite.json`。
- 后台流水线（摘要/记忆/事件/画像）、云端 Web 前端、admin、分享页、语音、MCP、
  像素截图基线、LLM 文本快照不在本门内。
- CEF 版本落后时只是警告，不会自动升级。

## 维护约定

- 新增/删除用例后：重新生成 `CASES.md`，并把 `suite.json` 更新为当前收集结果；
  `--regress` 会强制核对。
- 用例说明写在测试函数 docstring 第一行，改说明后重新生成 `CASES.md`，不要手改。
- 改桥协议必须同步 `protocol/` 与 `test_protocol.py`；改关键 identifier 要同步
  `targets/xhan_helper/baseline/ax.json`。
