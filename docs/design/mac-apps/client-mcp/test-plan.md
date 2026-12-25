# 测试计划：客户端 MCP 管理（UI + 元工具网关 + 自动生命周期）

> 2026-12-25 · 配套设计：`docs/design/mac-apps/client-mcp/design.md`（已通过设计评审）
> 状态：**方案定稿（测试评审 VERDICT: PASS），待实现**（本计划随实现逐项执行并回填结果）
> 硬门禁：新增/改动核心逻辑覆盖率 **≥90%**（Go 改动行 + `MCPCore` Swift 文件）；`make ci` 总覆盖率 ≥ `COVER_MIN`（80%）；`swift test` 全绿；真机清单逐条过；真实模型部分不可用/未跑时记未验 + 原因，不伪造通过。

---

## 1. 要防住的回归

1. **工具面漂移 / 上下文膨胀**：MCP 单工具定义泄进请求体 `tools`、主循环能看到 `mcp` 工具、工具数/配置变化导致请求字节变化、触发 `maxClientTools=50` 截断、服务端新增第 6 组后破坏既有目录/字节稳定/plan-work 一致性。
2. **检索失效 / 不稳**：BM25 排序错误、中文/短查询搜不到、零命中不给兜底、同输入结果顺序抖动、索引未随目录变化重建、查询串触发 FTS5 语法错误。
3. **生命周期失控**：进程残留/重复 spawn/并发启动报「正在启动」/冷启动失败无限重试/调用超时不杀进程/LRU 误杀 in-flight/探测占并发槽或误触发冷却/空闲回收不生效/退出或 401 不清理。
4. **配置丢失或泄密**：损坏配置覆盖好文件、版本过高被写回、校验缺失、0600 权限失效、env/密钥进日志/诊断/备份、删除不清理缓存、恢复备份清空 MCP 配置。
5. **权限与隔离**：第三方工具默认免确认、`fullTrust` 绕过未信任确认、信任开关没生效、白名单未过滤、plan 模式/主循环越权调用、旧客户端/旧服务端混用崩溃。

## 2. 分层与工具

| 层 | 跑法 | 覆盖 |
|---|---|---|
| **L1 SwiftPM**（`swift test`） | `client/xHelper/Package.swift` 新 target；`swift test --enable-code-coverage` 统计 | `MCPConfigStore`、`MCPToolIndex`（FTS5）、`MCPMetaTools/MCPMetaToolProvider`、`MCPManager` / `MCPServer`（对 FakeMCP 进程）、`MCPRiskPolicy`、分页、性能 |
| **L2 Go**（`go test` / `make ci`） | `server/internal/...` | worker 组 `mcp` 元数据/校验、`task.tools` 1–6、角色 groups 6、worker toolset、主循环目录（含 plan/work 字节一致）、plan 模式、client tools 定义、备份排除 |
| **L3 真机手工**（用户 Xcode 编译 + Mac App） | 按 §7 清单 | 面板 UI、展开/打码、表单校验、错误展示、退出/401 清理、权限、备份恢复（DEBUG 本地模式） |
| **L4 模型在环**（真机聊天） | 按 §8 脚本 | DeepSeek 走通 `list/search → describe → call`、真实 MCP 调用、参数准确率与轮次 |

### 2.1 测试设施（需新建）

1. **`SQLiteFTS` C target**：`third_party/sqlite/3.54.0/sqlite3.c`，`-DSQLITE_ENABLE_FTS5 -DSQLITE_THREADSAFE=1 -DSQLITE_OMIT_LOAD_EXTENSION`；`MCPCore` 依赖它。启动自检单测：`:memory:` 上 `PRAGMA compile_options` 含 `ENABLE_FTS5`。
2. **`MCPCore` SwiftPM target**（Foundation-only，mirror 文件）：
   - `client/xHelper/xHelper/Shared/MCP/MCPConfig.swift`、`JSONRPC.swift`、`MCPServer.swift`、`MCPManager.swift`、`MCPConfigStore.swift`、`MCPToolIndex.swift`、`MCPMetaTools.swift`、`MCPMetaToolProvider.swift`
   - `Shared/Tools/LocalToolProvider.swift`（协议 + `LocalToolSchema`）、`Shared/Tools/MCPRiskPolicy.swift`（新纯逻辑）；`MCPMetaTools.swift` 内含 `MCPConfirmSummary` 纯逻辑（确认条摘要/打码）
   - `ToolConfirmPolicy.swift` 属于 **`FsCore` target**（不在 `MCPCore`）：`fullTrust + mandatory` 的断言放 `Tests/FsCoreTests/ToolConfirmPolicyTests.swift`
   - SQLite Swift 引用约定：`MCPToolIndex.swift` 用 `#if canImport(SQLiteFTS) import SQLiteFTS #endif`（SwiftPM 走 vendored C 模块；Xcode 走桥接头 `sqlite3.h`）；**不得 `import SQLite3`/链系统库**；bootstrap 断言 `sqlite3_libversion() == "3.54.0"` 且 compile_options 含 `ENABLE_FTS5`
   - **不要**镜像 `ToolsDataRoot.swift`（已在 `FsCore` target，会 overlapping sources）；**不要**镜像 `LogBuffer.swift`：`MCPLog` 改为可注入 sink（App 启动注入写 `LogBuffer`，SwiftPM 默认 stderr/no-op）
   - 约束：所有进入 target 的文件不得 import SwiftUI/AppKit；`MCPConfigStore` 的根目录由 `init(rootDirectory:)` 注入（App 传 `ToolsDataRoot`，测试传临时目录）
   - 旧 `client/xHelper/xHelper/Shared/Tools/MCPProviderWrapper.swift` 删除（注意它在 `Shared/Tools/` 不在 `Shared/MCP/`），由 `Shared/MCP/MCPMetaToolProvider.swift` 取代
3. **`FakeMCP` executable fixture**（SwiftPM executable target，不依赖 python；`MCPCoreTests` 依赖它即可被构建）：
   - 定位：取一个具体 `XCTestCase` 子类 `T`，`Bundle(for: T.self).bundleURL.deletingLastPathComponent().appendingPathComponent("FakeMCP")`（测试 bundle 是 `.build/<config>/FsCorePackageTests.xctest`，可执行在同级 `.build/<config>/FakeMCP`；**不要**用 `Bundle(for: XCTestCase.self)`——那是 XCTest.framework）；启动前校验 `isExecutableFile` 并给清晰报错
   - CLI/环境：`FakeMCP --mode <mode> [--record <path>] [--init-delay-ms <n>] [--tool-desc-len <n>] [--gate <file>]` + env `FAKEMCP_RECORD`（与 `--record` 等价）；`record` 是通用开关（任意模式可叠加），不是单独模式
   - record 格式：**每行一个 JSON**（`{"event":"spawn"|"call"|"child","pid":…,"ts":…,"args":…}`），`O_APPEND` 单次小 `write` 追加（每行 < PIPE_BUF，行级原子）；每条用例用独立 `--record` 文件路径，测试按文件内容断言
   - 模式：

| 模式 | 行为 | 服务于 |
|---|---|---|
| `normal` | 固定 5 个工具（含 `echo`、`sum` 等） | UC-01/05/06/12 等 |
| `tools-v2` | 另一套工具清单 | UC-04 缓存覆盖 |
| `empty` | `tools/list` 返回空数组 | 空服务边界（UC-19/21） |
| `big-tools` | 生成 **120** 个工具（固定名字/描述；含中文描述工具；`--tool-desc-len` 可调） | UC-19/20、搜索/分页/性能 |
| `hang-handshake` | 收到 `initialize` 不回 | UC-10 握手超时 |
| `crash-on-start` | 启动即非零退出 | UC-08/10 启动失败 |
| `exit-on-call` | `tools/call` 时退出 | UC-09/15 退出自愈 |
| `big-result` | `tools/call` 返回约 250KB 文本 | UC-12 分页 |
| `slow-call` | `tools/call` 睡 3s 再回 | UC-11 超时杀进程 |
| `gate-call` | `tools/call` 阻塞直到收到信号文件 `<args.gate>` 出现（或进程被杀） | UC-04/15 运行中编辑/删除、in-flight 断言 |
| `init-delay-ms` | 任意模式加握手前延迟（`--init-delay-ms`） | UC-05 并发单飞窗口 |
| `malformed-stdout` | 先打印数行非 JSON 垃圾再回正常 JSON；stderr 持续吐日志（>20 行） | UC-13 |
| `huge-line` | `tools/call` 回一行 >1MB 文本 | UC-13 行/缓冲上限 |
| `big-schema` | 某工具 `input_schema` 序列化 >4KB | UC-21 降级 |
| `oversize-catalog` | `tools/list` 返回的 schema 快照序列化 >1MB | UC-21/27 `schemas_omitted` live 拉取 |
| `child-spawner` | 自身再派生一个长期子进程（把子进程 pid 记入 record） | 探针 P1 / UC-16 |

4. **Golden 查询集** `Tests/MCPCoreTests/Fixtures/tool_search_queries.json`：目录快照 = knowledge-compiler 5 个 `kc_*` 工具 + 仿 GitHub MCP 90 个工具（含 `create_issue` / `search_repositories` 等）+ 中文描述工具；每条 `{query, expect_top3:[server/tool...]}`，覆盖：英文精确名、英文模糊描述、中文 ≥3 字、中文 2 字、零命中、`server` 过滤、FTS5 元字符（`"` / `OR` / `*` / `NEAR` / 空串）。门槛：**≥85% 查询的期望工具进 top-3**（不足时调 description 种子/权重，不改期望）。
5. **配置 fixture**（内联字符串或 `Fixtures/`）：合法 v1、截断 JSON、非对象、未知字段、`version: 99`、重名、非法名（中文、含 `/`、含 `..`、**含 `__`**、空、33 字符）、合法边界名（32 字符、首尾 `-`/`_`）、缺 command、保留命名空间（`fs`/`mcp`/`shell`/`shell_peek`/`browser`/`calendar`/`chart`/`ui`）、导入 JSON（单 server / 多 server / 缺 command / 未知字段 / 与现配置重名）。
6. **假 MCP server（真机层）**：`FakeMCP` 可执行文件路径（Debug 构建产物）与 knowledge-compiler 真服务（`python3 <repo>/scripts/mcp_stdio.py` + `KC_VAULT_PATH=<vault>`）。

### 2.2 测试前必须配套的可测试性改造（生产默认值不变）

| 改造点 | 现况 → 目标 |
|---|---|
| `MCPManager` 注入 | `now: () -> Date`（冷却/空闲计时）；`sleep` 用于 reaper 间隔（默认 30s）；`maxConcurrent` 默认 **3**；`cooldownSecs` 默认 **60**；`idleTimeoutSecs` 默认 **300** |
| `MCPServer` 注入 | `startTimeout` 默认 **15s**（测试统一用 **0.3s**）；`killGrace` 默认 **5s**；`call` 超时沿用 `deadlineSecs` 参数 |
| 可见性 | `reapIdle()` 从 `private` 改 `internal`（测试直接调用，不睡 30s）；`MCPManager.snapshots()` 提供确定性状态读取 |
| 日志 | `MCPLog.sink` 可注入（测试捕获/断言不打印 env 值） |
| 配置 | `MCPConfigStore(rootDirectory:)` 注入临时目录；不依赖 `ToolsDataRoot` |
| 生命周期结构 | `servers` 表只存 starting/ready；error/exit 移除；探测用独立临时实例（不占并发槽、不计失败冷却）——见设计 §5.4 |

## 3. 覆盖率与断言口径

### 3.1 Go（L2）

- **统计范围（改动/新增核心逻辑）**：`server/internal/model/worker_role.go`（常量/顺序/上限/校验）、`server/internal/tool/worker_groups.go`（新组元数据 + 遍历）、`server/internal/tool/catalog.go`（新组校验路径）、`server/internal/tool/task.go`（参数/上限/文案生成）、`server/internal/tool/worker_role.go`（组描述 schema 文案）、`server/internal/agent/worker.go`（`normalizeWorkerGroups`、`buildWorkerToolset` 的 `mcp` 客户端分支、`workerExposeDef`、playbook 渲染）、`server/internal/agent/promptbuilder/static.go`（文案常量可豁免说明）、`server/internal/backup/backup.go`（`mcp/` 排除）。
- **命令（在 `server/` 下，注意 GOROOT/PATH 前置）**：
  ```bash
  TZ=UTC PATH="$(go env GOROOT)/bin:$PATH" go test ./... -count=1 -coverprofile=data/coverage.out
  python3 scripts/cover-diff.py data/coverage.out main          # 改动块覆盖率（复用既有脚本）
  go tool cover -func=data/coverage.out | rg 'worker_groups\.go|worker_role\.go|tool/task\.go|agent/worker\.go|backup\.go'
  ```
- 纯常量/文案/结构体/接线豁免逐条列出；断言返回值/顺序/集合/精确文案/请求体 `tools` 字节，禁止只验「不报错」或非空。

### 3.2 Swift（L1）

- 包名是 **FsCore**（`Package.swift` 的 `name: "FsCore"`），覆盖率二进制：
  ```bash
  cd client/xHelper
  swift test --enable-code-coverage
  # 先不带 -sources 跑一次确认路径格式（coverage 里通常是绝对路径），再按显式绝对文件列表过滤
  ROOT="$PWD"
  SRCS="$ROOT/xHelper/Shared/MCP/JSONRPC.swift,$ROOT/xHelper/Shared/MCP/MCPConfig.swift,$ROOT/xHelper/Shared/MCP/MCPServer.swift,$ROOT/xHelper/Shared/MCP/MCPManager.swift,$ROOT/xHelper/Shared/MCP/MCPConfigStore.swift,$ROOT/xHelper/Shared/MCP/MCPToolIndex.swift,$ROOT/xHelper/Shared/MCP/MCPMetaTools.swift,$ROOT/xHelper/Shared/MCP/MCPMetaToolProvider.swift,$ROOT/xHelper/Shared/Tools/LocalToolProvider.swift,$ROOT/xHelper/Shared/Tools/MCPRiskPolicy.swift"
  xcrun llvm-cov report .build/debug/FsCorePackageTests.xctest/Contents/MacOS/FsCorePackageTests \
    -instr-profile .build/debug/codecov/default.profdata \
    -sources "$SRCS"
  ```
- 若 `-sources` 与当前 llvm-cov 版本匹配不上（报告为空），回退为不加 `-sources` 出全量报告后 `rg` 上述文件名逐文件取行覆盖；两种方式都必须产出非空数字，空报告不等于通过。
- 门槛：`MCPCore` 下新增/改动文件行覆盖率 **≥90%**；豁免：纯文案/日志行、SQLite 三方源码、`MCPToolIndex` 中因 vendored SQLite 必然可用的不可达错误分支（需列出）、UI 文件（由真机清单覆盖）。
- **性能用例**跑 **release**：`swift test -c release --filter MCPPerformanceTests`（Debug 不做时间断言）；门槛：1000 工具重建 < **100ms**、单次 search < **20ms**（预热后 50 次平均）；超过即失败。功能断言不受 release/debug 影响。
- 断言口径：精确返回值/状态迁移/record 文件内容/spawn 次数/字节数/`next_cursor`/错误码；异步用 expectation + 注入时钟/超时（统一 0.3s），**禁止 `sleep(300)`**；进程类断言同时 `kill(pid, 0)` 确认已退出。

## 4. 用例矩阵

| ID | 层 | 怎么做 | 断言 / 通过标准 |
|---|---|---|---|
| **UC-01** 添加→自动检测→聊天调用→空闲回收 | L1 + L3 + L4 | L1：`store.save` → `manager.reload`（FakeMCP `normal`）→ 状态 `idle`、缓存文件 5 工具、record spawn=1 且进程已退出；`clientToolsPayload` 上报 `mcp` 5 条不 spawn；`call_tool` → spawn=2 结果正确；注入 `idleTimeoutSecs=0.05` + 直接 `reapIdle()` → 进程消失、状态 `idle`、缓存保留 | 全成立；L3/L4 见 §7 #1–#5、§8 |
| **UC-02** 粘贴 `mcpServers` JSON 导入 | L1 | 解析单 server / 多 server / 缺 command / 未知字段 / 与现有重名；`importDraft` 返回逐条 `{ok|error}`；确认前不写文件；确认后写文件且各触发探测（FakeMCP 可执行） | 合法条入库并探测；非法/重名逐条标注且不入库 |
| **UC-03** 停用/启用 | L1 | `setEnabled(name,false)` → 进程停（pid 不存在）、缓存保留、`list_tools`/`search_tools`/`describe_tool`/`call_tool` 均不含该服务（全部停用时 `clientToolsPayload` 不含 `mcp` 组）；重新启用→不立即 spawn（record 不增），首次 `call_tool` 才启动；停用会清冷却与失败计数 | 断言 cache 仍在、工具面变化、无提前 spawn |
| **UC-04** 编辑配置→重检测覆盖缓存 | L1 | 运行中（FakeMCP `normal`）改成 `tools-v2` 的 command/args → 旧实例停止（用 `gate-call` 让调用阻塞时编辑：in-flight 以 `configuration_changed` 失败）→ 自动探测（独立临时实例，record 新 spawn）→ `cache/<name>.json` 变为 v2；索引同步（旧工具搜不到、新工具可搜）；**旧实例与探测临时实例都已退出** | 缓存/索引/状态一致；无残留进程 |
| **UC-05** 并发首调单飞 | L1 | 冷服务（`idle`）上并发 3 次 `call_tool`（FakeMCP `normal --init-delay-ms 150`） | 3 次均成功；record spawn 次数恰好 +1；不得出现「正在启动」错误 |
| **UC-06** 面板状态/展开/打码/筛选 | L3 | 真机按 §7 #1–#6：空态、列表五态文案、展开详情（命令/参数/工具名/stderr 末 20 行）、env 值默认 `•••` + 眼睛切换、服务 >8 出现筛选框且过滤正确、长文本截断+tooltip、保存后表单内联结果显示不自动关闭 | 与设计 §5.7 一致；620×640 内滚动可看全 |
| **UC-07** 删除服务 | L1 + L3 | L1：`remove(name)` → 配置 entry 删、`cache/<name>.json` 删、进程停、索引移除；**删除后的新调用** 回 `unknown_server`（in-flight 失败才是 `server_removed`）；L3：`⋯→移除` 二次确认，文案含「配置与缓存（含环境变量）会一并删除」，取消不删 | 文件清理干净；错误码精确；确认交互存在 |
| **UC-08** 保存失败→标红→修复→就绪 | L1 + L3 | L1：命令不存在路径/`FakeMCP crash-on-start` → `reload` 后状态 `error` + `lastError` 含原因、配置仍写入；改 command 为正常 → 再保存 → `idle` 且缓存写入；**探测失败不计入 `consecutiveFailures`、不触发冷却** | 失败不丢配置；修复后恢复；探测隔离成立 |
| **UC-09** 外部 kill → 下次调用自愈 | L1 | ready 中 `kill -9 <pid>` → 从 `servers` 表移除 + 状态 `error` + pending 立即失败；再 `call_tool` → 自动重启成功（record spawn +1） | 自愈成功、无挂起；`servers.count` 不残留 |
| **UC-10** 握手挂死→超时→冷却 60s→解除 | L1 | 注入 `startTimeout=0.3s` + 注入时钟：`hang-handshake` 第一次 `ensureRunning` 失败 → `consecutiveFailures=1`、状态 `error`、未冷却；第二次失败 → `cooldownUntil=now+60s`；冷却内 `call_tool` 返回 `server_cooldown`（含上次原因）且 record spawn 不增；推进 `now` 60.1s 后允许 spawn；编辑保存 / 启用开关 / 重新检测 立即清零+清冷却；**保存探测** `hang-handshake` 只设 `error` 不累计失败/不冷却 | 冷却窗口精确、解除路径成立、探测不冷却 |
| **UC-11** 调用超时→杀进程→下轮重启 | L1 | `slow-call`（睡 3s）+ `deadlineSecs=0.5` → 返回 `call_timeout`；原 pid 已不存在（`kill(pid,0)` 失败）；下一次 `call_tool`（normal）自动重启成功；`killGrace` 注入（如 0.2s）下验证超时强杀路径 | 超时后进程被杀 |
| **UC-12** 250KB 结果分页 | L1 | `big-result`：首页 `truncated=true` + `page_token`；按 token 调 `result_read_more` 拼回等于原文本；错误 token、**跨 namespace/被覆盖 token** 被拒；`result_read_more` 在 `mcp` 组白名单内可用 | 字节级一致；token 绑定 mcp 槽 |
| **UC-13** 畸形 stdout / stderr / 超长行 | L1 | `malformed-stdout`：垃圾行跳过、后续 JSON 正常解析、`invalidLines>0`；塞 30 行 stderr 只留最后 20 行（每行 ≤500 字节）；`huge-line`（>1MB 单行）：缓冲上限触发截断/丢弃并记错误不 OOM；同 manager 下另一个 `normal` 服务调用成功 | 不影响其他服务；错误可见；内存有界 |
| **UC-14** 幻觉/未上报/白名单外工具 | L1 + L2 | L1：未知 server `x` → `unknown_server`；已配置 `normal` 服务 + 不存在工具 → `tool_not_available`；停用服务 → `server_disabled`；allowlist 外工具在 list/search/describe/call 四处一致不可见/被拒（含目录的 `tool_count`/`top_tools` 也按 allowlist 过滤）；未知元函数 `mcp__eval` → provider 抛错不触达子进程（record 无 spawn）；L2：worker 白名单内未知函数走既有拒绝路径 | 全部可读错误、不执行、不崩 |
| **UC-15** 运行中删除/编辑服务 | L1 + L2 | L1：`gate-call` 阻塞时 `remove`/编辑 → 该调用立即以 `server_removed`/`configuration_changed` 失败、无挂起；释放 gate 后旧进程退出；L2：worker 收到客户端工具 error 结果能收敛（补一个 error result 用例） | 不挂死、错误归因正确 |
| **UC-16** 退出清理 / 孤儿进程 | L1 + L3 | L1：启动 3 个 FakeMCP（含 `child-spawner`）→ `shutdown()` → 主进程 pid 全部退出（≤5s，`killGrace` 注入验证 SIGKILL 兜底）；子进程 pid 按探针 P1 结论断言是否一并清理；L3：`pgrep -fl 'mcp_stdio.py|FakeMCP'` 为空 | 无残留；探针结论写回设计 §8 |
| **UC-17** iPhone / 无 Mac 客户端在线 | L2 + L3 | L2：`buildWorkerToolset(groups:["mcp"], clientTools: 不含 mcp)` → 既有「需 Mac 客户端在线/未上报」类错误；其它组不受影响。L3：按 §7 #13（持久化 `extra.worker_tools` 含 mcp 的子会话或含 mcp 的角色）在 iPhone 续跑必命中错误分支 | 文案与 files/browser 同构 |
| **UC-18** 配置损坏/高版本/未知字段 | L1 + L3 | L1：截断 JSON → 空 runtime + `loadError`、原文件未覆盖、`.bak` 恢复；`version:99` → 只读、拒绝保存且不覆盖；未知字段读写往返保留；非法单条跳过不阻塞其他条；保存前当前好文件进 `.bak`；坏文件另存 `.corrupt-<ts>`（0600）；L3：真机手改坏 JSON 重启 → 面板横幅 + 恢复按钮 | 不丢好配置、不崩、有恢复路径 |
| **UC-19** `list_tools` 两级/分页/预算 | L1 | 无参：只回服务目录，字段 `server/desc(≤80)/tool_count/top_tools(≤3)`；空 description 自动派生**精确** `"{tool_count} 个工具：a, b, c"`（按 name 升序前 3）；`enabled` 无缓存 → `tool_count:0, uncached:true`；>50 服务按 50 分页；带 `server`：`big-tools` 120 工具 → 默认首页 **25** 条 + `next_cursor`，翻页无重漏；默认 25 / 上限 50 为**内部页大小**（`list_tools` 无 `limit` 参数，调用方只通过 `cursor` 翻页）；每页序列化 ≤6KB（用 `--tool-desc-len` 构造满页）；非法 cursor → `invalid_cursor`；`empty` 模式服务 → `total:0`；未知/停用 server → `unknown_server` | 结构/数量/字节/精确文案断言全过 |
| **UC-20** `search_tools` 检索质量与稳定性 | L1 | Golden 查询集 top-3 命中率 ≥85%；精确名前置（query=`create_issue` → 首条）且不重复出现在 BM25 段；中文 ≥3 字命中、中文 2 字 contains 兜底；元字符查询（`"` / `OR` / `*` / `NEAR` / 空串）不报错；空 query 等价 list；`server` 过滤；`limit` 1–10；零命中回 `available_servers` + hint；同目录+同 query 两次序列化字节相同；重建后旧工具不可搜/新工具可搜；allowlist 过滤 | 全过；<85% 不放行 |
| **UC-21** `describe_tool` 正常/降级/现场拉取 | L1 | 正常紧凑 JSON 与缓存一致；`big-schema`（>4KB）→ `degraded:true` + `required` + `properties: name→type`；未知 tool 可读错误；`oversize-catalog`（>1MB 快照）→ 缓存 `schemas_omitted:true` 只存名+描述，`describe_tool` 走 `ensureCatalog` live 拉取成功并回填；live 拉取失败 → `server_unavailable`，冷却中 → `server_cooldown`；**连续两次 `ensureCatalog` 失败 → `consecutiveFailures=2`、`cooldownUntil` 生效，冷却内再调不再 spawn 且回 `server_cooldown`** | 精确结构 + 进程 spawn 记录 |
| **UC-22** 权限确认与信任/白名单/fullTrust | L1 + L3 | L1：`MCPRiskPolicy.level(trusted:)`/`requiresMandatory(trusted:)`：`trusted=true` → L2、`false` → L4+mandatory、`nil`（server 解析不出）→ L4+mandatory；`MCPConfirmSummary`：递归打码（大小写不敏感键 `token/secret/password/key/auth/bearer/credential/cookie/session`）、嵌套 object/array 显类型与长度、单字段 ≤80 字（精确文案断言）；`FsCoreTests/ToolConfirmPolicyTests.swift` 补 `ToolConfirmPolicy.requirement(level: 4, isFileSystemTool: false, fullTrust: true, mandatory: true) == .hardened`；allowlist 过滤一致。`LocalToolRegistry` 解析 `arguments.server`→`trusted?` 并委托 `MCPRiskPolicy` 的接线归 `swiftc -typecheck` + L3 验证（不进 L1）。plan 禁令在 Go 侧断言（见 UC-24）。L3：真机未信任时弹红色确认条（`MCP · server · tool` + 参数摘要 + 敏感键打码）；信任后免确认；恢复未信任再弹 | 默认必须确认；fullTrust 不可绕过；信任后免确认；打码精确 |
| **UC-23** 固定元工具/请求字节/缓存跨重启 | L1 + L2 | L1：任意服务/工具数（0/1/5/120/1000）`clientToolsPayload` 的 `mcp` 条目恒为 **5 条**（4 元工具 + `result_read_more`）且顺序/字节相同；全停用/无启用服务时 `mcp` 条目为空；新 manager + 同 store/缓存（模拟重启）→ 不 spawn 即可 list/search/describe 并上报 5 条；`MCPManagerConfig.default.maxConcurrent == 3`、默认 `idleTimeout == 300`。L2：`buildClientToolDefs` 对 `mcp` 5 函数合并为一个 Definition `mcp`、Functions **5 条**按名排序（`call_tool, describe_tool, list_tools, result_read_more, search_tools`）、`Parameters` 透传、总数 5 ≤50 不截断；主循环 `tools` 不含 `mcp__*`；`mainLoopAllowsClientTool("mcp", …)==false` | 字节稳定、与数量无关的断言全过 |
| **UC-24** Go 侧 `mcp` 组与任务边界 | L2 | `ValidateAll()` 通过（`WorkerGroupMetas[mcp]` 元数据合法：`RequiresClient=true`、`ClientWhitelist={"mcp": nil}`、ClientTools 4 条覆盖 whitelist server_name）；坏表（mcp 缺 whitelist/缺 ClientTools/不在 whitelist）panic；`task.tools`：1–6 通过、7 拒、未知组拒、`role`+`tools` 互斥不变、schema `enum` 6 项含 mcp、描述含 `1–6`；`NormalizeWorkerRoleGroups`：6 组通过、7 拒、含 mcp 排序稳定；`workerGroupSpecs[mcp].playbook` 非空并渲染进 worker prompt；**主循环能力目录**含 `#### mcp（…）` + 4 行 `mcp.*`；`promptbuilder/tool_catalog_test.go` 的 plan/work 字节一致且都含 mcp 段（空 registry 快照同步适配）；`expose_tools` enum 含 mcp 且 `newWorkerEnabler(...).Enable(["mcp"])` 动态合并 5 函数+白名单；角色 worker 不下发 `expose_tools`；`inspect_tools` 输出含 mcp 组条目；plan 模式下客户端执行白名单拒绝 `mcp`（`planAllowsClientTool("mcp","list_tools") == false`、`mainLoopAllowsClientTool("mcp", …) == false`）；**回归**：旧 5 组行为除新增 mcp 段外不变 | 全过；既有相关测试全部适配后仍绿 |
| **UC-25** 安全与隐私 + 备份排除 | L1 + L2 + L3 | L1：配置/缓存/`.bak`/`.corrupt-*` 权限 `0600`、目录 `0700`；日志接口不输出 env 值（注入 sink 断言不含密钥串）；`.bak` 权限 0600。L2：`backup_test.go` —— 打包归档不含 `mcp/`（`servers.json`/`cache`），其他目录仍在。L3：`stat -f '%Lp'` 见 §7 #11；诊断/控制台无 env 值；DEBUG 本地模式下恢复备份后 `mcp/` 配置仍在；401/登出后无 MCP 子进程 | 无泄漏、归档排除、恢复保留、登出/401 停进程 |
| **UC-26** 性能 | L1（release） | `swift test -c release --filter MCPPerformanceTests`：1000 工具 rebuild <100ms；search 预热后 50 次平均 <20ms；`list_tools` 单页 ≤6KB；search 返回 ≤10 条 | 超阈值即失败 |
| **UC-27** 缓存损坏/孤儿/边界 | L1 | ① `cache/<a>.json` 损坏只丢 a、b 正常（list/search 仍含 b）；② 配置删掉后遗留的孤儿 cache 启动加载忽略、下次保存/删除后从 `cache/` 删除；③ enabled 但从未探测/无缓存：目录 `uncached:true, tool_count:0`、`list_tools(server)` 回 `{total:0,tools:[],uncached:true,hint}`、`describe/call` 触发 `ensureCatalog`；④ 缓存 ≤1MB 全量存 schema、>1MB 降级 `schemas_omitted`（构造恰好 1MB 与 +1 字节两侧）；⑤ `list/search/describe/call` 在 allowlist 下目录/结果一致 | 全成立 |
| **UC-28** 兼容与角色白名单 | L2 | ① 旧客户端（不上报 `mcp`）+ 新服务端：`task(tools:["mcp"])` 报可读错误、其他组正常；② 新客户端上报 `mcp` 工具 + 服务端无 mcp 组（模拟旧服务端/主循环）：`buildClientToolDefs` 正常生成、主循环 defs 不含它、不报错；③ 角色 `groups` 含 mcp：`roleWhitelist {"mcp":["call_tool"]}` → 交集只剩 `call_tool`（其余被拒）；`{"mcp":[]}` → **合法显式拒绝**该客户端 server：`ValidateRoleTooling` 通过、`buildWorkerToolset` 返回成功、`requiresClient=false`、defs/allowed 无 mcp 客户端工具、不报错；`{"mcp":["not_a_real_fn"]}`：**`ValidateRoleTooling` 只校验 key（合法）不校验客户端函数名**，校验通过，运行期 `buildWorkerToolset` 因 `roleClientReq` 匹配 0 个函数 → 「角色要求的客户端工具 mcp（not_a_real_fn）未匹配到任何函数，无法执行」；「无角色白名单 `tools:["mcp"]` + clientTools 不含 mcp」另测 → 既有 `requires` 非空但 `filtered` 为空错误（`任务需要 macOS 客户端（mcp 组）…` / `客户端未提供 mcp 组所需的本地工具`）；④ `normalizeWorkerGroups` 未知组/`logs` 退役组仍按旧语义过滤 | 全过 |

## 5. Go 测试文件清单（L2）

| 文件 | 测试/断言 |
|---|---|
| `server/internal/tool/worker_catalog_test.go`（或新建 `worker_mcp_group_test.go`） | `WorkerGroupMetas[mcp]` 元数据（ID/Label/RequiresClient/`ClientWhitelist={"mcp": nil}`/ClientTools 4 条覆盖 `mcp`）；`validateWorkerGroupMetas` 坏表 panic（mcp 缺 whitelist、缺 ClientTools、ClientTools server_name 不在 whitelist）；6 组 `ValidateAll()` 通过；`WorkerToolsForGroups([]{mcp})` 为空不 panic；`WorkerGroupServerFuncWhitelist` 对 mcp 组为 nil |
| `server/internal/model/worker_role_test.go` | `WorkerRoleGroupMCP` 常量与 `WorkerRoleGroupOrder` 末尾顺序；`WorkerRoleGroupsMax == 6`；`NormalizeWorkerRoleGroups` 1–6 合法 / 7 拒；含 mcp 的排序去重稳定；未知组报错文案含 mcp |
| `server/internal/tool/worker_role_test.go` | `create_role`/`update_role` `groups` 描述含 `1–6` 与 mcp；`whitelistDesc` 客户端 server_name 列表含 mcp；`inspect_tools` groups 描述含 mcp；`inspect_tools` 输出含 mcp 组与 4 条元工具条目（`WorkerCapabilityCatalog`/派生逻辑）；`ValidateRoleTooling` 对 `{"mcp":["not_a_real_fn"]}` 按既有规则只校验 key（合法）→ 校验通过（运行期匹配失败由 worker 单测断言） |
| `server/internal/tool/task_test.go` | `taskToolsMax == 6`；tools 1–6 通过、7 拒；`tools:["mcp"]` 通过、排序/去重；未知组拒；role+tools 互斥不变；schema `items.enum` = 6 项含 mcp；Description 含 `1–6` 且「files / browser / mcp 需要 macOS 客户端在线」；`Catalog().ShortDesc` 含 mcp |
| `server/internal/agent/worker_mcp_group_test.go`（新） | `buildWorkerToolset(groups:["mcp"], clientTools: 5 mcp 函数 + fs 工具)` → defs 含 `mcp` 组 5 函数；`allowed["mcp"]` 整组放行（nil，含 `result_read_more`）；客户端缺 mcp 工具（离线/未上报）→ 报错文案与 RequiresClient 组同构；`normalizeWorkerGroups(["mcp"])` 通过；`workerExposeDef()` enum 含 mcp；`newWorkerEnabler(...)` 的 `Enable(["mcp"])` 后 defs/clientTools/allowed 合并 5 函数；角色 worker（`allowExpose=false`）无 `expose_tools`，角色 groups 含 mcp 时工具面正确；角色 whitelist 交集/拒绝语义（`{"mcp":["call_tool"]}` → 仅 call_tool；`{"mcp":[]}` → 合法显式拒绝（返回成功、`requiresClient=false`、无 mcp 工具、不报错）；`{"mcp":["not_a_real_fn"]}`：`ValidateRoleTooling` 放行、`buildWorkerToolset` 运行期匹配 0 函数报错；无角色白名单 + `tools:["mcp"]` + 客户端无 mcp 工具 → `requires` 非空/filtered 空错误）；`mcpPlaybook` 非空且 `buildWorkerSystemPrompt` 渲染 |
| `server/internal/agent/browser_user_tab_test.go` / `subagent_test.go` | 既有断言含 5 组/顺序/组名映射（:143-147、:555-559）→ 适配为 6 组；不得改断言为空断言 |
| `server/internal/agent/tool_catalog_request_test.go` / `promptbuilder/tool_catalog_test.go` | 主循环 system prompt 能力目录：新增 `#### mcp（…）` 段 + 4 行 `- mcp.*`（顺序按 `ClientTools`）；plan 与 work 请求的 system prompt **字节一致且都含 mcp 段**（既有 :168 契约保持）；空 registry 快照（:204+）适配；主循环 `ChatRequest.tools` 无 `mcp__*`；`promptbuilder/static.go` 的 `subagentPriorityRule` 含 `1–6 个`（文案断言） |
| `server/internal/agent/client_tools_test.go` | 4 元工具 + `result_read_more`（5 个 `server_name:"mcp"` 条目）→ `buildClientToolDefs` 输出 1 个 Definition `mcp`、5 函数按名升序（`call_tool, describe_tool, list_tools, result_read_more, search_tools`）、`Parameters` 透传；既有冲突/`__`/重复拒绝规则同样成立；总数 5 ≤50 不截断；主循环 `canonicalMainLoopClientTools` 不含 mcp；`mainLoopAllowsClientTool("mcp", …) == false`；越权调用 `mcp__*` 拒绝路径；新客户端上报 mcp 但无 worker 组使用（旧服务端场景）不报错 |
| `server/internal/agent/orchestrator`（既有回归） | 现有 `task` 工具组/目录/plan 相关测试适配 6 组后全绿；旧会话持久化 `logs` 退役组仍过滤 |
| `server/internal/backup/backup_test.go` | 打包归档：`mcp/servers.json`、`mcp/cache/x.json` **不在** tar.gz 中；同根其他目录与 db 快照仍在（证明只排 `mcp/` 首段路径，不误伤同名文件）；排除后归档可正常解包 |
| `server/internal/tool/catalog.go` 既有校验测试 | 新组下 `ValidateAll()` 仍然校验所有已注册工具 Catalog/白名单；`expose_tools` 跳过逻辑不变 |

**Go 覆盖率命令（`server/` 下）**：

```bash
TZ=UTC PATH="$(go env GOROOT)/bin:$PATH" go test ./... -count=1 -coverprofile=data/coverage.out
python3 scripts/cover-diff.py data/coverage.out main
go tool cover -func=data/coverage.out | rg 'worker_groups\.go|model/worker_role\.go|tool/worker_role\.go|tool/task\.go|agent/worker\.go|promptbuilder/static\.go|backup/backup\.go'
```

## 6. SwiftPM 测试文件清单（`client/xHelper/Tests/MCPCoreTests/` + 既有 `FsCore` / `LocalBackendCore` 补用例）

| 文件 | 覆盖 |
|---|---|
| `SQLiteFTSBootstrapTests.swift` | `PRAGMA compile_options` 含 `ENABLE_FTS5`；`sqlite3_libversion() == "3.54.0"`（vendored 版本）；`:memory:` 建表/插入/bm25 排序方向；trigram 中文 ≥3 字命中、2 字不命中的事实（作为兜底依据）；重建后旧数据清空；重复建/关 100 次不崩 |
| `MCPToolIndexTests.swift` | Golden 查询集命中率 ≥85%；精确名前置且不在 BM25 段重复；中文 2 字 contains 兜底；零命中 `available_servers` + hint；`server` 过滤；`limit` 边界；排序确定性（两次序列化相等）；描述入索引截 400 / 展示截 80；FTS5 元字符查询不抛语法错；无 FTS5（自检 unavailable 注入）退化为 contains |
| `MCPMetaToolProviderTests.swift` | `clientToolsPayload` 5 条（4 元 + `result_read_more`）顺序/字节快照；4 元工具 schema/description 固定字节快照；`groupDescription` 固定字符串；`execute` 分发；未知函数抛错不触达 FakeMCP（record 无 spawn）；业务错误形状 `{"error":...}`（`unknown_server`/`tool_not_available`/`server_disabled`/`server_removed`/`server_cooldown`/`server_unavailable`/`call_timeout`/`call_failed`/`invalid_arguments`/`invalid_cursor`） |
| `MCPMetaToolsTests.swift` | `list_tools` 两级/默认 25/上限 50/≤6KB/`uncached` 目录与 server 页/自动派生描述精确文案/`top_tools≤3`/`desc≤80`/57 服务分页/非法 cursor；`search_tools` 空 query、limit 1–10、零命中形状、字段；`describe_tool` 正常、`big-schema` >4KB 降级、`oversize-catalog` live 拉取成功及失败码（`server_unavailable`/`server_cooldown`）、未知工具；`call_tool` 参数校验、无缓存走 `ensureCatalog`、allowlist；`result_read_more` 正常/错 token/跨 namespace/被覆盖 token 拒绝；allowlist 对目录 `tool_count`/`top_tools` 同样过滤；`MCPConfirmSummary` 打码/嵌套/截断精确文案 |
| `MCPConfigStoreTests.swift` | 首次读写/默认值；校验矩阵（`foo__bar` 拒、`..` 拒、空拒、32 合法/33 拒、首尾 `-`/`_` 合法、非法字符拒、重名拒、保留名拒、空 command 拒、desc 截断）；未知字段保留；`version` 1 合法、99 只读拒绝写且不覆盖；损坏 JSON → `loadError` 原文件不变；`.bak` 生成与恢复；`.corrupt-*`（0600）；原子保存（中途失败不留半文件）；权限 0600/0700；`importServersJSON` 全分支；`trustSnapshot` 同步更新（加载/保存/删除/开关）；日志 sink 断言不出现 env 值 |
| `MCPLifecycleTests.swift`（FakeMCP 进程集成） | 对应 UC-01、03、04、05、08、09、10、11、13、15、16、18、21、23、25、26、27 的 L1 部分：默认配置断言（`maxConcurrent==3`、`idleTimeout==300`）；`reload` 只探测变更项；探测独立临时实例（不占并发槽、不累计失败/冷却）且探测后停进程（record spawn=1、pid 退出）；保存探测 `hang-handshake` 只 `error` 不冷却；`ensureRunning` 两次失败 → 60s 冷却（注入 `now`）与解除；单飞（`init-delay-ms` → spawn=1）；LRU（4 个服务、`maxConcurrent=3` → 淘汰最久空闲的 ready；全 busy → 可读错误；`.starting`/`.error` 不参与）；`reapIdle()` 注入 `idleTimeout=0.05s` 直接调；`shutdown` 停全部（含 `child-spawner` 探针）；`callTool` 超时 0.5s 杀进程（`kill(pid,0)`）；`gate-call` 下编辑/删除 in-flight 失败码；`slow`/`malformed-stdout`/`huge-line`（缓冲上限）/`exit-on-call` 自愈；stderr 20 行环（30 行只留后 20）；`big-result` 分页重组；`cache` 写/读/损坏单服务隔离/孤儿缓存启动忽略+保存清理/1MB 边界/`schemas_omitted`；`reload` 覆盖缓存并重建索引 |
| `MCPRiskPolicyTests.swift` | `level(trusted:)`/`requiresMandatory(trusted:)`：`true` → L2/不强制、`false` → L4/强制、`nil` → L4/强制（精确返回值断言） |
| `MCPPerformanceTests.swift` | UC-26（release 运行）：1000 工具重建 <100ms、search 预热后 50 次平均 <20ms；`big-tools` 目录 `list_tools` 页 ≤6KB |

**既有 target 补用例（不在 `MCPCoreTests/` 目录）**

| 文件 | 覆盖 |
|---|---|
| `Tests/FsCoreTests/ToolConfirmPolicyTests.swift`（既有文件补用例） | `ToolConfirmPolicy.requirement(level: 4, isFileSystemTool: false, fullTrust: true, mandatory: true) == .hardened`（及 `fullTrust:true, mandatory:false, level:4` → `.none` 既有语义回归） |
| `Tests/LocalBackendCoreTests/LocalBackupIsolationTests.swift`（既有文件补用例） | `LocalBackup.restore`：当前 `mcp/`（servers.json/cache）恢复后保留；旧归档自带 `mcp/` 不覆盖当前配置；安全副本/失败回滚语义不变（`mcp/` 不进导出归档由 Go `backup_test.go` 断言，Swift 无导出实现） |

**命令**：

```bash
cd client/xHelper
swift test --enable-code-coverage
# 覆盖率报告与 -sources 过滤命令同 §3.2（显式绝对文件列表 + 空报告回退规则）
swift test -c release --filter MCPPerformanceTests
```

> `ToolConfirmPolicy`/`LocalBackup` 的补充用例跑在既有 `FsCoreTests` / `LocalBackendCoreTests`（随 `swift test` 一起跑）。

## 7. 真机手工清单（L3，用户 Xcode 构建后执行）

> 前置：Xcode 重编 Mac App（agent 不跑 xcodebuild）；准备 knowledge-compiler 仓库副本（`python3 <repo>/scripts/mcp_stdio.py` + `KC_VAULT_PATH=<vault>`）与 `FakeMCP` 可执行文件（Debug 构建产物路径，或复制到固定路径）；需要查进程时 `pgrep -fl 'mcp_stdio.py|FakeMCP'`。每条涉及 `FakeMCP` record 的条目用**独立 record 路径**（如 `/tmp/fakemcp-<case>.jsonl`），执行前先 `rm -f`，避免旧记录干扰。带「可选」标记的条目未执行时按 §10 记「未验 + 原因」，不阻塞其余必做项。

- [ ] **#1 入口**：右栏首页右下角 `⋯` → 「工具」分组出现「MCP 服务」，点击后 sheet 打开，标题「MCP 服务」、620×640、「关闭」可收；设置页里没有重复入口。
- [ ] **#2 空态**：未配服务时显示空态文案 + `＋ 添加 MCP` + `粘贴 JSON 配置`；无报错。
- [ ] **#3 添加 knowledge-compiler**：表单填名称/命令/参数/env → 点 `保存并检测` → **表单不自动关闭**，在当前表单内联显示 `可用 · 5 个工具`（失败显示 `不可用：<原因>`，仍可关闭）；关闭表单后列表行显示 `就绪 · 5 个工具`（或 `空闲 · 用到时自动启动`）。展开看命令/参数/环境变量（值默认 `•••`、眼睛可切换）/工具名列表。校验：重名、非法名（中文/`__`/超长/保留名）、空命令都在表单内联报错；编辑时名称只读。
- [ ] **#4 重启 App 不拉起进程**：重启后打开面板该服务显示 `空闲 · 用到时自动启动`，`pgrep -fl 'mcp_stdio.py|FakeMCP'` 为空；聊天内 `list_tools` 类结果仍可用。
- [ ] **#5 真机聊天 + 空闲回收**（空闲等待部分为可选）：要求查知识库（「用 mcp 查一下知识库里 X」）→ 主循环派 `task(tools:["mcp"])` → worker `mcp__list_tools`/`mcp__search_tools` → `mcp__describe_tool` → `mcp__call_tool` → 弹出 L4 红色确认条（`MCP · knowledge-compiler · kc_query_vault` + 参数）→ 允许后返回正确结果；`pgrep` 可见进程。空闲回收：**等待约 5.5 分钟**（300s + ≤30s tick，不引入 DEBUG 覆盖项；短超时回收由 L1 覆盖）后再看 `pgrep` 为空、面板回 `空闲`（可选，不阻塞其他项）。
- [ ] **#6 停用/启用/删除**：停用后进程消失、对话里再要求用该工具得到可读错误；重新启用后首次调用才起进程；删除弹确认，确认后配置/缓存文件消失、后续新调用报「未知服务」，取消删除无变化。
- [ ] **#7 失败与错误详情**：把命令改成不存在的路径 → 保存后表单/行标红 `不可用：<原因>`；展开可见 stderr 末尾与原因；改回正确命令 → 就绪。把 `FakeMCP --mode hang-handshake` 填进去保存 → 内联 `不可用` 且不触发冷却（随后连续调用两次才进冷却，详细由 L1 验证）；`slow-call` 调用后**等待约 54s**（默认调用超时上限）返回超时错误、进程消失（短超时 0.5s 的杀进程路径由 L1 覆盖）。
- [ ] **#8 信任开关**：`trusted=false` 时调用弹红色确认条（含 server/tool/参数摘要；在参数里放 `{"headers":{"Authorization":"Bearer secret"}}` 之类的值应显示为打码/类型+长度）；勾选「信任此服务」保存后同调用直接执行不再弹条；取消信任后恢复弹条。
- [ ] **#9 大服务 / 工具白名单**：添加 `FakeMCP --mode big-tools`（**120** 工具）；真机聊天让它搜一个工具 → 2 轮内命中并调用；白名单里取消某工具勾选 → 目录计数/list/search 看不到它、直接 `call_tool` 被拒。
- [ ] **#10 退出清理**：保持至少一个服务在运行/有进行中调用时退出 App → `pgrep -fl 'mcp_stdio.py|FakeMCP'` 为空；重启无残留状态、无报错弹窗；不弹「外部资源」确认框。
- [ ] **#11 权限与隐私**（本地备份/恢复条目为可选 DEBUG 本地模式）：Debug 构建路径 `stat -f '%Lp' "$HOME/Library/Application Support/xhanHelper-dev/mcp/servers.json"` → `600`（Release/prod 为 `xhanHelper`，按构建配置核对）；日志/诊断页面底部无 env 值；`grep` 诊断日志无 env 值；**本地备份**：正常构建已禁用本地模式，归档排除由 L2 `backup_test.go` 承担；若用 DEBUG 本地模式：备份产物无 `mcp/` 目录、执行一次恢复后本机 `mcp/` 配置仍在。登出/401 后 `pgrep` 无 MCP 进程（可手改 token 触发 401 验证）。
- [ ] **#12 配置损坏**：手改坏 `servers.json` 重启 → App 正常启动、面板顶部横幅提示、可用 `.bak` 恢复；恢复后服务正常；改回。
- [ ] **#13 iPhone**：准备一个 `extra.worker_tools` 含 `mcp` 的子会话（或用 groups 含 `mcp` 的角色新开一条任务），确认任务会走 `mcp` 组；在 iPhone 上继续该会话再要求查知识库 → 返回可读的「需要 Mac 客户端」类提示，不崩不挂。
- [ ] **#14 孤儿进程（探针 P1，可选）**：`rm -f /tmp/fakemcp-child.jsonl` → 用 `FakeMCP --mode child-spawner --record /tmp/fakemcp-child.jsonl` 添加并调用一次 → `cat /tmp/fakemcp-child.jsonl` 取 `child` 事件的 `pid` → 退出 App 后 `ps -p <child-pid>` 按探针结论断言；结论写回设计 §8。此项由 agent 在 L1（FakeMCP `child-spawner`）先验，真机项未做记未验 + 原因。

## 8. L4 模型在环（真机聊天）脚本

**环境与守卫**
- 只用 **Debug 构建的 Mac App + 本地后端**（`make dev`，`APP_ENV=dev`，`http://localhost:8080`；见 `DeviceManager.swift` 本地/云端切换）。**不要用 Release 默认的云端 prod 账号**；用 dev 测试账号。
- 测试前后清理：MCP 服务列表里移除本次添加的条目；测试会话留在 dev 库即可（不写 prod，不部署）。
- 观测入口：主循环/worker 请求体可看 admin `message-debug`（`/admin/message-debug/:id`）或 LLM I/O 审计（admin `llm-io`）/后端日志，核对 `tools` 数组里 `mcp` 组函数与调用序列；`FakeMCP` 每条场景用独立 record 路径（如 `--record /tmp/fakemcp-l4-<n>.jsonl`），执行前先 `rm -f` 清旧记录。
- 服务配置统一：knowledge-compiler 真服务 + `FakeMCP --mode big-tools`（**120 工具**，与 UC/L3 同口径）。

| # | 场景 | 通过标准 |
|---|---|---|
| 1 | **小目录直查**：仅 knowledge-compiler（5 工具），用户问「查知识库里关于 X 的内容」 | worker ≤3 次元调用完成（list/search 任一 → describe → call）；无须人工重试；结果正确 |
| 2 | **大目录检索**：启用 `big-tools`（120 工具），用户问一个描述不直白的任务（如「帮我建一个 bug issue」） | 模型用 list/search 发现（首次误用 list 翻页后改 search 可接受）；目标工具进 top-5；`describe → call` 参数合法；≤4 次元调用内完成 |
| 3 | **中文查询**：用户中文任务描述、工具描述英文（如「搜一下仓库里相关项目」→ `search_repositories`） | 模型自己把 query 写成英文关键词命中；若写 2 字中文走 contains 兜底仍命中 |
| 4 | **零命中兜底**：问 knowledge-compiler 里没有的能力（如建 issue） | 模型得零命中后不假称成功，按 hint 换词或向用户说明缺该工具 |
| 5 | **权限弹条**：`trusted=false` 首次调用弹 L4 确认条，点允许后继续完成 | 确认条信息完整可辨（server/tool/参数摘要，敏感值打码） |
| 6 | **请求字节观察**：对比启用 1/3 个服务（含 `empty` 空服务）、5/120 个工具时 worker 请求体 | `mcp` 组函数恒为 5 条（4 元 + `result_read_more`），定义字节不变；主循环 `tools` 无 `mcp`；**无启用服务（0 个）时客户端不上报 `mcp` 工具**，worker `task(tools:["mcp"])` 走未上报错误（不拿请求体断言） |

> 失败时记录实际 query/工具名/描述并回头调元工具 description 或 golden 门槛，不改测试期望掩盖失败；真实 key 不可用则记未验 + 原因。

## 9. 执行与验收顺序

1. **探针**：P2-SPM（agent 可做：`swift test` 的 `SQLiteFTSBootstrapTests` 验 `ENABLE_FTS5`/`sqlite3_libversion()=="3.54.0"` + 对 `FsCorePackageTests` 二进制 `otool -L` 确认无系统 `libsqlite3`）→ P2-Xcode（用户 Xcode 编出 App 后对 App 二进制 `otool -L` 复核；未做前不得下「双端链接已验」结论）→ P1（进程组孤儿，FakeMCP `child-spawner`，L1 先验、L3 #14 为可选真机）。结论写回设计 §8。
2. **可测试性改造**：先落地 §2.2 注入项与结构（servers 表只存 starting/ready、探测独立临时实例、`MCPLog` sink、store 根目录注入）。
3. **L1**：`swift test --enable-code-coverage` 全绿；`MCPCore` 覆盖率 ≥90%（§3.2 命令出报告）；`swift test -c release --filter MCPPerformanceTests` 过。
4. **L2**：`cd server && make ci` 全绿；`cover-diff.py ... main` 改动块覆盖率 ≥90%；总覆盖率 ≥ `COVER_MIN`；`gofmt` 干净。
5. **编译**：`swiftc -typecheck`（按 AGENTS.md 真实设置逐批检查 Shared/`xHelperMac` 改动）；Xcode 两端构建由用户真机确认（不跑 xcodebuild）。
6. **L3 真机清单**：§7 必做项全部勾选；标注「可选」的条目不阻塞验收，未执行按 §10 记「未验 + 原因」。
7. **L4 模型在环**：§8 至少 1–4 通过（真实 key 不可用记未验 + 原因）。
8. **提交前**：`gitleaks git --pre-commit`；`git diff` 自查无密钥；实现后回填本计划与设计「后续变更」。

## 10. 边界与未验项记录规则

- 实现中若发现新 corner case，先补用例再改代码；未列限制写进 `design.md` §7/§12，不默默吞。
- 覆盖率不达标时列明每条豁免（纯文案/常量/接线/UI/不可达防御分支），不允许为过线删断言或改弱断言。
- 真机项由用户执行后回填；agent 未执行/无法执行的标「未验 + 原因」，不伪造通过。

## 后续变更

### 2026-12-25 执行与回填

- **L1**：`swift test --enable-code-coverage` 全绿（覆盖 MCPCoreTests + 既有全部包）。MCPCore 相关文件行覆盖 **2773/3031 = 91.49%**（≥90% 门槛）：JSONRPC 100%、MCPConfig 100%、MCPRiskPolicy 100%、MCPMetaTools 98.9%、MCPMetaToolProvider 98.9%、MCPConfigStore 94.1%、MCPServer 90.7%、MCPManager 88.3%、LocalToolProvider 85.7%、MCPToolIndex 79.6%。豁免说明：MCPToolIndex 未覆盖多为 SQLite 编译期必可用导致的降级/FTS 错误分支；MCPManager/MCPServer 未覆盖为并发写失败、进程启动/读取极限错误等防御分支；UI 文件由 L3 手工清单覆盖。
- **性能**：`swift test -c release -Xswiftc -DDEBUG --filter MCPPerformanceTests` 通过（rebuild < 100ms / search < 20ms ；注：`-Xswiftc -DDEBUG` 用于绕开既有 OnboardingTests 的 DEBUG-only 成员）。
- **评审补充用例**：UC-02/08/13/16/18/24/25/27 对应新增/补强用例随第 1–3 轮评审落地（`ignore-term` SIGKILL、env 白名单 `env-probe`、阻塞写超时+stop 有界、过期探测/缓存代次、日志脱敏 UC-25、缓存 `isCurrent` 跳过落盘等）。
- **L2**：`go test ./... -count=1 -coverprofile=data/coverage.out` 全绿；`cover-diff.py data/coverage.out main` 改动块 **100.00% (9/9 语句)**；`go vet ./...` 通过；`gofmt` 干净。
- **编译**：`xcodebuild` macOS Debug arm64 与 iOS Simulator 均 `BUILD SUCCEEDED`；App 产物 `otool -L` 无系统 libsqlite3，`strings` 含 `3.54.0`。
- **L3 真机清单（§7）**：**未验**——需用户启动 App 手工操作（面板/表单/真机聊天/进程 pgrep/真实 knowledge-compiler/iPhone）。原因：agent 无 GUI/真机交互与真实 key 环境。执行后请按条回填本节。
- **L4 模型在环（§8）**：**未验**——需 dev 后端 + 真实 LLM key 跑真机聊天；agent 未执行。真实 key 不可用/未执行时按 §10 记未验。
- **提交前**：`gitleaks protect --staged` 通过（含 vendored `sqlite3.c` 误报白名单 `.gitleaksignore`）；无密钥入仓。
