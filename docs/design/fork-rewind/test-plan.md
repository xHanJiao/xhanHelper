# Fork & Rewind — 测试方案（基线样例 + 代跑验收）

> 日期：2026-12-24 · 状态：已按三轮 reviewer 评审修订并完成基线落地验证（2026-12-24） · 依赖：`docs/design/fork-rewind/design.md`（后端）、`docs/design/fork-rewind/frontend-client.md`（Web/Swift UX）

## 1. 测试拆分与原则

- **A. 基线（进 git，长期回归）**：可重复、可在 CI/明确门禁复跑的自动化测试与少量契约样例；不依赖真实 LLM、不依赖真实用户数据。未来改 fork/rewind 或消息/会话通用逻辑时作为回归基线。
- **B. 代跑验收（agent 在 dev 环境替用户做手工等价测试）**：用 Playwright 驱动真实浏览器（dev 前端 + dev 后端 + dev MySQL）+ 设备队列跑 macOS UI；不写入仓库长期门；产出报告、截图、网络/控制台证据。无法代跑的（iOS 真机/模拟器交互、Xcode 真编译、归档 UI 入口）明确列「未验 + 原因」，不假装验过。

原则：
- 基线只断言稳定契约（状态码/字段/顺序/文案常量/可见性/落库结果），不断言 LLM 文案或像素截图。
- **已知限制必须有契约测试**：异步 embedding 竞态、embedding 保留窗、cursor 同毫秒跨页、rewind 费用口径都必须有专门断言（见 §2.1/§2.4），不能只在风险表写「允许记录」。
- 代跑使用真实 dev 链路；测试数据限定在**专用一次性测试账号**，禁止触碰其他用户数据、禁止部署/写 prod/local 真实库。
- 实现顺序：先后端实现并过基线，再接 Web/Swift 与代跑。

## 2. A. 基线（进 git，长期保留）

### 2.1 后端 / 契约基线（可执行测试，落点见 §4）

- **L1/L2（`go test ./...`，含在 `make ci`）**：
  - `service`：
    - fork 复制列与 `status=1` 过滤、按 `(created_at,id)` 全序/同毫秒新 ID 单调、边界安全 helper（user/无 tool_calls assistant 正例、带 tool_calls assistant 拒绝、非法 JSON 记日志放行）、`fork` 初始 `profile_extract` 游标（含端点、新 ID、不复制源游标、不被源游标覆盖）、新会话字段白名单/`mode` 归一/`title` 语义（省略 title 保留源标题原样；title 超 200 rune 校验）；
    - `xml_context/extra` 落库三态矩阵（复制行本身断言）：`envelope_v>=1` 保留原 XML；legacy 非空 XML 被裁时清空 XML 并写 `fork_legacy_replay`（原 `extra` 为 NULL/空串/纯空白按空对象写入；原 `extra` 合法非空时保留原字段并追加 marker）；原 XML 为空时保持空且不写 marker（`extra` 原样）；含 planNotice 的 legacy 保留原 XML；非空非法 JSON `extra` 保留原 XML 且不写 marker；非 user XML 置空；
    - fork usage/费用隔离：A1 不复制 `llm_cost_details`、`conversation_cost/window_cost` 只含 A1 自身调用、复制历史保留 `extra.usage` 且 `context_tokens` 取 A1 最新 assistant 消息、源会话 usage 不受影响（L3 断言 `context_tokens==777`、`window_cost==conversation_cost`、源 `/usage` 前后一致）；fork 只复制会话白名单 extra + 消息/最新合法 compaction/embedding + 初始 `profile_extract` 水位，**不复制** `conversation_plans`、`reminders`、`conversation_summaries`、`message_shares`、`artifacts`、`raw_contents`、worker 子会话与费用行（源会话这些行保持不变）；
    - compaction 复制/重映射/跳过（含 `through` 为历史 `status=2` 跳过、keep_from 未被复制跳过、边界早于 through 跳过）、`CreateIfConversationActive` 新校验（through 本会话 `status IN (0,1)`、keep_from 本会话且 ≤through、软删 keep_from 允许、失败 `ErrCompactionBoundaryStale`；**分层契约**：repo 对会话不存在/归档删除返回 `(false, nil)`，仅边界不合法返回 `(false, ErrCompactionBoundaryStale)`；agent `executeCompaction` 把 `inserted=false` 转 `ErrConversationInactive`；controller 手动压缩把 stale 映 409、inactive 映 404）、repo 夹具改为真实 through 消息；
    - rewind 仅顶层会话：坐标严格大于目标的全部 `status=1` 行（含目标后的 assistant/tool 后续行）置 `status=2`、目标及之前不变；已是最后一条 visible 消息时成功 no-op/仅清计划；重复 rewind 同一目标：可见消息/计划/compaction 不再变化、游标保持目标安全游标，但 `revision` 每次 +1（不是完全不写）；清 `conversation_plans`、越界 compaction（含 `through` 消息物理缺失的损坏行）删除/边界内保留、保留摘要/分享/提醒/产物/费用/worker 子会话；`profile_extract` 游标回退规则（缺失建行 revision=1、损坏修复、>目标回退含目标本身、≤目标保持、空游标保持、每次 bump，使用专用 tx 写方法且不复用 `SaveSuccessTx`）；
    - 无痕守卫 `ErrHasForkChildren`（检查先于活跃行过滤：含归档的直接子会话，源会话归档后仍返回 `ErrHasForkChildren` 而非 404；非 fork 归档会话仍 404）、fork 无痕拒绝、无痕会话 rewind 允许、worker 子会话 fork/rewind 拒绝、fork 子会话自身可切无痕及既有 worker 子会话销毁 scope；fork 子会话无痕销毁后源才可切无痕、子会话无痕销毁不删源会话数据/源向量（`TestEphemeralDestroyer_ForkChildPurgeKeepsSource` 走 `EphemeralDestroyer.BeginDestroy`（内部调 repo `BeginPurge`）+ `RunPurge` 真删子会话）；
    - embedding 复制行/元数据契约数据准备、**异步 user embedding 尚未落库时 fork 成功且不报错（缺该条）**、**超过保留窗的旧 `created_at` 复制 embedding 不随 Warmup 恢复且被 cron 逐出**（agent 的 `TestForkRewindEmbeddingRetentionWarmupAndEvict`；复制保留 `created_at` 由本包 `TestForkConversation_CopiesVisiblePrefixAndMatrix` 断言）；
    - `Get` 签名保持 `(*PostProcessState, error)`；rewind 后 `/usage` 仍计入被截断尾部消息费用（接受口径断言）；
    - 时间序查询 `id` tie-break；`ListByConversationCursor` 仍以 created_at 为锚点，同毫秒跨页边界按已知限制不保证（`TestMessageRepo_CursorSameTimestampBoundary` 锁定现状契约，不假装全序分页）。
  - `agent`：
    - 后处理 CAS：行存在按 revision 条件更新、行不存在首次 INSERT revision=1、并发两 runner 仅一成功、`SaveErrorIfRevision` 首错建行、rewind 建行/坏游标后旧 runner CAS 失败 no-op 成功不重试；`ProcessConversationIdle` 仅在读快照/CAS 保存两小段持 opLock；
    - history loader 在 fork 会话（复制 compaction 重映射后）正常返回 checkpoint + tail + through 之后消息（`TestLoadHistory_ForkCopiedCompactionRemap`）；
    - profile worker：fork 初始游标只处理新消息、不重抽历史；rewind 后不读隐藏消息、游标回退（`TestProfileConsumer_ForkInitialCursorAndRewindHidden`）；
    - fork 子会话无痕销毁：走 `BeginPurge` + `RunPurge` 真删子会话后源会话/源消息/源向量仍在，源随后才可切无痕（`TestEphemeralDestroyer_ForkChildPurgeKeepsSource`）；
    - 复制 embedding 保留源 `created_at`：超过保留窗的旧行在 `retentionDays>0` Warmup 不加载，cron 逐出仅清旧复制行、保留近期行（`TestForkRewindEmbeddingRetentionWarmupAndEvict`）；
    - `conversation_idle`：fork 不建任务；rewind 后既有 pending 任务到期空跑；无新消息不产生额外抽取；
    - 自动压缩/worker 续跑 stale/inactive 不写冷却、overflow 返回 `(false, Err...)` 且可读错误不重试、`BuildMessagesForFlash` legacy XML 重放（`fork_legacy_replay`）/planNotice 保留/非 user XML 清空、多 token chat 登记 `IsRunning`/`Stop` 全关返回 true/重叠 handler 直到 Unregister。
  - `controller`：
    - fork/rewind 200/201 固定 200、400/403/404/409 映射、title 超长 400、`rewind` worker 子会话 409、`UpdateEphemeral` 遇 fork 子会话 `ErrHasForkChildren` → 409 中文；`listConversations`（含 archived）返回 `forked_from_*`、`createConversation`/`getDefaultConversation` 字段不回归；手动 compact `ErrCompactionBoundaryStale` → 409、inactive 404；
    - `routes.golden` 新增两条路由；成功/错误响应只断言必需字段与禁止字段（不新增独立响应体 golden JSON，避免无关字段噪音；文档场景矩阵为契约描述）。
  - `tool`/检索（`internal/tool/fork_rewind_search_test.go`，SQLite 真 fork/rewind + 真 `HistorySource` Warmup + 最小向量桩）：
    - fork 后 `unified_search.keyword_search`（types=`history`）对源/子各唯一命中的关键词返回 2 条（源 + 子会话各 1），`unified_search.semantic_search`（history 域）经复制后的 embedding 返回源与子副本 ID 共 4 条；两者都**没有 conversation_id 过滤**，跨会话同时命中；
    - `message_search.search_by_time` 不带 `conversation_id` 返回源 + 子全部 user 消息（4 条），带 `conversation_id=子会话` 只返回子会话 2 条；
    - 子会话 rewind 到目标消息后，隐藏消息 ID 不再出现在 keyword/semantic/message_search 结果（keyword 剩源唯一 1 条、semantic 剩源 2 + 子目标 1 条、message_search 不带 conv 剩 3 条 / 带子会话 conv 只剩目标 1 条）；源会话不受影响；
    - 无 embedding 的 assistant 消息 fork 成功不报错（本测试来源数据仅 user 有 embedding，另由 service 矩阵与 L3 覆盖缺失条）。
- **L3 可重复脚本**（`server/scripts/api-test-fork-rewind.sh`，独立临时 SQLite + 本地 mock LLM/Embedding + 真实二进制；`PASS/FAIL` 汇总 + 非零退出；`set -euo pipefail`；当前实测 PASS=83 FAIL=0）：
  - 确定性 fixture：临时用户 + 固定会话/消息（含 legacy/frozen XML、extra、tool 轮、compaction、计划/摘要/分享/提醒/产物/费用、embedding、无痕/归档/worker 子会话、运行中/ idle 会话），不依赖外网/真实数据。
  - 实际覆盖（与脚本 `check()` 清单一致）：fork 复制边界/裁列/XML 三态与 extra 白名单/compaction 重映射/embedding 复制/`profile_extract` 初始游标、`/usage` 隔离与 `context_tokens`/`window_cost`/源 usage 不变；省略 title 与显式 title、空白 title；边界 400/403/404/409 文案；fork 子会话再 fork（链式）、源 rewind 不影响子会话、重复 rewind 幂等与 revision 递增；rewind 清计划/保留提醒/产物/摘要/费用；无痕 fork 409 / 无痕 rewind 200 / 源切无痕 409（含归档子会话后源仍 409、归档 F1 断言 200）/ 无痕子会话可切 / 非 fork 归档会话 404；手动压缩慢请求期间 rewind 不被阻塞且完成后边界 stale 409、正常手动压缩 200；rewind 后 `/usage` 仍计入被截断尾部费用；流式慢 chat 中 fork/rewind 409、`/api/chat/stop` 200、结束后 token 注销；C-idle 先 rewind 隐藏尾部后 `conversation_idle` 到期空跑（初始 revision=3 → rewind 4 → CAS 5 严格 +1，隐藏 a1 不参与抽取）。不在此脚本断言搜索/续聊/XML 重放（分别由 tool 单测 / 代跑 P5 / agent `BuildMessagesForFlash` 单测覆盖）。
- **L4 本地 dev MySQL 门控**（仅 `XHAN_MYSQL_TEST_DSN` 设置时运行，未设置 `t.Skip`；**未设置 DSN 时自动跳过，但一旦 shell 导出 DSN，`make ci` / `go test ./...` 也会执行并操作共享 dev 库** —— 跑 L4 时用定向命令，勿同时跑完整 `make ci`/`make dev`）：
  - **安全守卫**：把 L4 MySQL 打开+守卫抽到跨包可复用包 `server/internal/testutil`（`OpenL4MySQL(t)`：仅 `XHAN_MYSQL_TEST_DSN` 设置时打开，未设置 `t.Skip`；查询 `SELECT DATABASE()`，**白名单只允许 `xhan_helper_test`**，空/`prod`/`xhan_helper`/`xhan_helper_dev` 等其他库一律 `t.Fatalf`；`TestValidateL4MySQLDBName` 覆盖同名库拒绝负例），service/agent L4 测试统一复用；测试用户/会话/行用唯一前缀（如 `frl4_<ts>`）；只创建/清理自己的前缀行，禁止整表清空；先 dry-run 计数，清理后断言残留 0。**L4 与 `make dev`/Playwright 代跑不要并发**（共享 `xhan_helper_test`）；跑 L4 时停掉自己的 dev 实例，或确保目标库是另一 MySQL 实例/端口且库名仍为白名单 `xhan_helper_test`。定向命令（`server/` 下执行，精确匹配新增 3 个用例，不带会匹配全部 `TestL4MySQL_*` 的通配）：`XHAN_MYSQL_TEST_DSN='...xhan_helper_test...' TZ=UTC go test ./internal/service ./internal/agent -run 'TestL4MySQL_ForkRewind(Core|StateCASAndConcurrency|PostProcessCAS)' -count=1`（落点：`internal/service/fork_rewind_mysql_l4_test.go` 的 `TestL4MySQL_ForkRewindCore` / `TestL4MySQL_ForkRewindStateCASAndConcurrency`、`internal/agent/fork_rewind_mysql_l4_test.go` 的 `TestL4MySQL_ForkRewindPostProcessCAS`）。
  - 实际覆盖：AutoMigrate 加列；MySQL `datetime(3)` 下同毫秒复制/rewind 尾部隐藏边界与 compaction 复制/删除/保留；`CreateIfConversationActive` 边界校验（通用 through 合法、删除 through stale、会话不存在 `(false,nil)`、跨会话 keep_from stale、软删 keep_from≤through 允许、keep_from>through stale）与并发插入；revision CAS 多连接并发仅一成功、agent runner stale rewind CAS no-op 不覆盖；无痕守卫：源有 fork 子会话后 `UpdateEphemeral(true)` 并发均返回 `ErrHasForkChildren`、fork 子会话自身切无痕成功；fork 复制 embedding 且 `ConversationIDsByMessageIDs` 归属正确；fork/rewind 后 `profile_extract` 游标、计划清理、费用不复制且 rewind 后 `ConversationCost`/最新模型仍可读；清理 dry-run + 残留断言 0。不覆盖 Warmup/批量回滚/并发 fork（Warmup 由 SQLite 单测 `TestForkRewindEmbeddingRetentionWarmupAndEvict` 覆盖）。
  - 门禁：提交/交付前若 DSN 可用则必跑；不可用写「未验 + 原因」，不假装通过。
- **契约样例**：仅保留 `internal/controller/testdata/routes.golden` + controller/service 单测内断言必需/禁止字段；不建独立 fork-rewind 响应 JSON 文件。各层测试用 §2.4 场景矩阵作为样例描述。

### 2.2 Web 前端基线（`front-end`，`node --test` + `make ci-frontend`）

- 纯逻辑 helper 测试（`front-end/src/utils/forkRewind.test.js`，按现有 `front-end/src/**/*.test.js` 风格）：
  - 菜单项状态矩阵：非 user 角色；临时 ID（纯数字/`local-*`/`local_*`/`voice-*`/流式无 ID）；生成中；动作 busy；无痕（Fork 隐藏、Rewind 可用）；**已是最后一条可见消息（Rewind 仍显示）**；**非管理员/移动端不出现调试项** → 显示/禁用/顺序/文案/破坏性标记；归档会话在聊天页不可达，归档场景由后端 API 409 覆盖（前端不留死隐藏分支）；
  - Fork 标题生成：先按 `200 - runeLen('（分叉）')` 截断 trim 后的源标题，再拼 `（分叉）` 保证后缀完整且总长 ≤200 rune，空标题兜底；与后端「省略 title 保留源标题」区分测试；覆盖源标题 198–201 rune 边界与 emoji 代理对；
  - 请求载荷/路径/列表归约纯函数：`forkPath`/`rewindPath`、`forkRequestBody`（可选 `title` 省略空值）/`rewindRequestBody`、`chatPath` 导航目标、`forkListEntry`（默认标题/mode/ephemeral/来源字段）；`conversations.fork` 用 `forkListEntry` 喂既有 `prepend`（去重由 store 既有逻辑 + 代跑 P2 断言新项出现在列表）；
  - 错误归一：用 `parseApiError` + `errorMessage` 断言后端中文 `errMsg` 原样展示（409 运行中/无痕/归档、400 title 超长、403/404 样例），英文/未知错误走兜底，网络 `Error` 走调用方 fallback；错误分类在既有 `api/response.test.js` / `api/client.test.js` 覆盖；
  - 动作后本地状态归约纯函数：`createComposerStash`/`restoreComposerStash`（空内容返回 null、深拷贝草稿图片/待发送队列、恢复）、`applyRewindReset`（清 `pendingSends`/`queuePaused`/错误/`planNodes`/`planEdges`、保留草稿与其它字段）；fork 清空新会话输入的视图逻辑与 rewind 重载历史由代跑 P2/P3 覆盖。
- 构建门：`make ci-frontend`（node test + vite build）。
- 不做组件级自动测试（仓库无组件测试基建，不为本功能新引 Vue Test Utils/Playwright 依赖）；视觉/交互由代跑验收覆盖。

### 2.3 Swift 客户端基线（`swift test` + 纯逻辑 target + macOS uitestd 用例）

- **纯逻辑 SwiftPM 测试**（沿用 `client/xHelper/Package.swift` + `Tests/`；建议新增/扩展纯逻辑 target 如 `ForkRewindCore`，包含 API 请求/响应模型与菜单状态纯函数）：
  - `Conversation` 新增 `forked_from_conversation_id` / `forked_from_message_id` 为 Optional `var` + `CodingKeys`：含字段、缺字段（旧响应）、`null`、`omitempty` 缺失均可解码，既有字段不回归；
  - fork/rewind 请求路径/方法/body（`message_id`、可选 `title`）/响应解码（`RewindResponse`）；标题生成（保留 `（分叉）` 后缀，先截源标题至 200-后缀长度，总量 ≤200 rune；覆盖 198–201 边界）；
  - 菜单状态决策纯函数：user/真实 ID、临时/本地消息（`local_*`/`local-*`/`pending-*`/`temp-*`/`voice-*`/`__streaming__`）、生成中、busy、无痕隐藏 Fork、已是最后一条仍显示 Rewind、非管理员无调试项；归档会话不在聊天页可达（仅 API 409）；
  - 错误映射：本功能不新增 Swift 错误映射纯逻辑测试；错误透传沿用既有 `apiErrorMessage`（后端中文 `errMsg`），归入人工/后续补测边界，不在交付里冒充已验；
  - 文件放置：新文件放 `Shared/` 下，Xcode 工程用 `PBXFileSystemSynchronizedRootGroup` 自动纳入 `xHelper/Shared`（无需改 `.xcodeproj` 成员）；需同步加入 `Package.swift` 纯逻辑 target 的源文件列表并补 `Tests/ForkRewindCoreTests/`。
- **静态检查（不是编译通过）**：
  - 按仓库约定分批 `swiftc -typecheck`（`cd client/xHelper`；macOS 目标带 `-import-objc-header`、iOS 目标不带、`-D DEBUG`、真实 SDK/target；源集按 `/tmp/shared.txt` 清单 + 对应入口，**新增 Shared 文件同步追加到 `/tmp/shared.txt` 并补入 `Package.swift` 源列表**），覆盖改动的 Shared/Views/ViewModel/APIClient 文件。
  - 显式检查：新增 `ObservableObject`/`@Published` 文件必须 `import Combine`（typecheck 复现不了）；新增全局 modifier 必须挂到 macOS 与 iOS 两个 `@main` 入口（grep 核对）。
  - **真实 Xcode 重编仍为必做用户验收项**（agent 不直接 xcodebuild；typecheck 不能替代真编译，列未验/用户验收，不把 typecheck 当通过）。
- **macOS UI 基线样例（设备队列，必交用例；无法运行记未验原因）**：
  - **可测性 hook（实施时一并提交）**：SwiftUI 消息行加 `.accessibilityIdentifier("message.row.<消息ID>")`（user/assistant/tool 行均带，供稳定定位）；`NativeDriver` 新增 `right_click_native(nativeID)`（`agent-desktop right-click <ref>`，不依赖坐标；Peekaboo `click --right` 作兜底）；不改变生产交互/菜单结构。
  - 在 `client/xHelper/scripts/uitest/tests/xhan_helper/` 新增基线用例（扩展/自定义 fixture 造 ≥2 轮会话，含 tool 轮；既有 `fixtures.seed_conversations` 只种 1 轮，需补 fixture）：自起后端 + SQLite，打开会话 → `right_click_native` user 消息行的 `message.row.<id>` 出现 `从此消息分叉` / `回退到此消息`，`menu_labels()` 核对顺序/文案；非 user 消息行右键无这两项；点 `回退到此消息` 出现确认 dialog，取消后消息不变；确认后目标为最后一条、旧尾部消失且旧尾部 assistant/tool 行同时隐藏；刷新 `CASES.md`（`Routes.golden` 是后端路由快照，与本用例无关）。
  - 运行：`client/xHelper/scripts/uitest/uitestd submit --worktree . --only <nodeid> --wait --json`（新增用例用 `--new` 自动选；改旧用例显式 `--only`）；不跑 `--regress`/`--ship` 全量。
- **iOS UI 自动化基线**：无 iOS UI 队列；仅纯逻辑测试 + typecheck。iOS 交互列入 §3.3 未验/用户真机验收清单。

### 2.4 基线样例场景矩阵（后续回归按此对照）

| 编号 | 场景/输入 | 期望基线 | 落点 |
|---|---|---|---|
| B1 | 源会话 ≥2 轮（含 tool/internal、legacy XML、frozen XML、extra NULL/空白/非法 JSON），fork 到 user 消息 | 200 新会话含 ≤边界全部 `status=1` 行；新 ID 有序；裁 `request_json/response_json` 与非计划 legacy XML；`xml_context/extra` 三态矩阵逐项断言（frozen 保留、legacy 清空+marker、planNotice 保留、extra NULL/空/空白写 marker、非法 JSON 保 XML 不写 marker、非 user 清空）；**省略 title 时响应沿用源标题原样**（`（分叉）` 后缀只由 Web/Swift 客户端生成并截断 ≤200）；源不变；响应含 `forked_from_*`；`profile_extract` 初始游标为新消息坐标含端点；**fork 不复制 `llm_cost_details`，A1 usage 仅含自身调用、源 usage 不变、复制历史保留 `extra.usage`** | Go service/controller、L3、Web 纯逻辑、Swift 解码/逻辑 |
| B2 | rewind 到第 2 个 user 消息 | 200；目标及之前保留且目标为最后一条；**坐标严格大于目标的全部 `status=1` 行（含其后的 assistant/tool 等）置 `status=2`**；计划清空；越界 compaction 删除/边界内保留；费用记录仍在且 `/usage` 仍计入被截断尾部；提醒/产物保留；profile 游标回退；重复 rewind 同一目标幂等 | Go service/agent、L3、L4、Web 归约、Swift 逻辑 |
| B3 | fork 在 user2；源 rewind 到 user1（fork 点之前） | 源只保留 user1（其后的 assistant1/user2 等全部隐藏）；A1 仍为 user1 + assistant1 + user2 且顺序/数量/搜索结果/标题不变 | L3、L4、代跑 |
| B4 | fork 子会话再 fork/rewind；worker 子会话（`parent_id!=nil`）fork/rewind | 子会话操作只影响自身；worker 子会话 fork/rewind 409；父 rewind 保留既有 worker 子会话/费用 | Go service/controller、L3、L4 |
| B5 | 边界矩阵：user / 无 tool_calls assistant / tool_calls assistant / 内部消息 / status 2/3 / 跨会话 / 不存在 / title>200 rune / 已是最后一条 rewind | user/安全 assistant 成功（assistant 边界 fork/rewind 均验）；带 tool_calls assistant 400；不可见/非法 400；不存在/跨会话 404；title 超长 400；最后一条 rewind 成功 no-op/仅清计划 | Go service/controller、L3、Web/Swift 逻辑、macOS UI |
| B6 | 无痕/归档/并发：无痕 fork、无痕 rewind、fork 源切无痕、归档操作、运行中 chat 操作、重叠 chat 多 token | 无痕 fork 409、无痕 rewind 200；fork 源切无痕 409 且不改 extra（含源归档后仍 409）；fork 子会话可切无痕，子会话销毁后源才可切无痕且销毁不删源数据/源向量；归档 fork/rewind 409；运行中操作 409；`Stop` 关闭全部且 `IsRunning` 持续到旧 handler Unregister | Go service/controller/agent、L3、L4、Web/Swift 逻辑、代跑 |
| B7 | 菜单不可用态矩阵（临时 ID/流式/无痕/busy/非 admin/移动端/已是最后一条） | 按 UX 定稿隐藏/禁用，顺序文案一致；复制/调试不回归；非 admin/移动端无调试项；最后一条仍显示 Rewind | Web 纯逻辑、Swift 纯逻辑、代跑、macOS UI |
| B8 | 检索重复契约：fork 后跨会话 `unified_search`/`message_search` | keyword 搜源/子各唯一词各命中 1；semantic 经复制 embedding 命中源/子副本各 2（两者 history 域均无 conversation_id 过滤）；`message_search` 不带 conv 4 条、带 child conv 只 2 条；子 rewind 后隐藏消息三种搜索都不返回；复制 embedding 可检索；缺 embedding assistant fork 成功（缺该项不报错）；超保留窗旧复制向量 Warmup 不恢复、cron 逐出 | Go tool/service/agent（`fork_rewind_search_test.go`、`fork_rewind_agent_test.go`）、L3、L4（embedding 复制/删除；Warmup 由 SQLite 单测，不做检索性能） |
| B9 | 数据兼容：老会话无 compaction/有 compaction/`mode=strict`/status=2/3/缺 `postprocess_states`/extra NULL/空白/非法 JSON | 按设计 §4.10 展示/跳过/保留，不报错、不丢正文；XML/extra 矩阵与 B1 同断言 | Go service/agent、L3、L4 |
| B10 | 并发与限制契约：ListByConversationCursor 同毫秒跨页、rewind 费用、fork 缺失 embedding | 限制有显式断言/现状锁定（`TestMessageRepo_CursorSameTimestampBoundary` 锁定同毫秒 before/after 跳过；rewind 后 `/usage` 仍计入尾部费用且 L3 断言 A1 仅自身费用；缺失 embedding fork 成功且不补算） | Go service/controller、L3 usage、L4、Web 归约 |

## 3. B. 代跑验收（agent 在 dev 环境替用户做手工等价测试）

### 3.1 环境、安全与清理

- **环境前置检查**：
  - 当前 worktree 分支；`server/.env` 存在（缺则从主 worktree 复制，gitignore，但测试只读配置不打印密钥）；`APP_ENV=dev`（dev MySQL `xhan_helper_test`，数据副本，不是 prod 本地 SQLite）。
  - 端口检查：`lsof -nP -iTCP:8080 -sTCP:LISTEN` / `:5173`；若被占用先确认进程 cwd：若是本 worktree 自己遗留/已启动服务记录 PID；若是别的 worktree/用户进程则**不杀他人进程**，放弃/改期并记录原因。记录本次 `make dev` 子进程 PID/进程组与日志（`server/logs/dev-*.log`），结束时只清理自己启动的进程（`kill` 子进程组；别 `pkill` 全局）。
  - 后端 `make dev` 会跑 `go run ./cmd/xhan-helper/` + Vite（`:8080`/`:5173`，`VITE_DEV_HTTP=1`）；启动后验证 `/api/health` ready、页面版本匹配当前分支；不 deploy、不重启远端、不碰 prod/local 真实库、后台任务默认开着（可能触发画像/事件等，需纳入清理）。
- **浏览器运行**：全局 Playwright 在 `/opt/homebrew/bin/playwright`（1.60.0）；脚本内用仓库现有方式解析全局模块：`const globalRoot = process.env.PLAYWRIGHT_ROOT || execSync('npm root -g').toString().trim(); const { chromium } = require(path.join(globalRoot,'playwright'));`（或 ESM createRequire）；优先 `chromium`；若缓存浏览器缺失则用 `channel: 'chrome'`（系统 Chrome）；不向仓库新增 npm 依赖，临时脚本放 `.opencode/`（gitignore）。
- **数据隔离**：
  - 通过 dev 注册接口创建一次性账号（用户名前缀 `fr-uitest-<timestamp>`，dev `registration_enabled=true`），记录 `user_id`/用户名/会话 ID 列表（含 fork 子会话/worker 子会话）；只操作此账号数据。
  - **测试数据方式**：主流程用真实 dev 链路（登录后发送 2–3 条 user 短消息，按实际轮次记录，生成真实历史，记录少量 LLM 消费/耗时）；需要 plan/todo、compaction、legacy XML、同毫秒、无痕等确定性状态时，用 dev MySQL **仅针对该测试 user_id / 其 conversation_id** 的受控 fixture 插入；禁止无 `WHERE user_id`/无范围的 SQL。
  - **清理（先 dry-run 计数，再按依赖顺序删，最后残留断言 0）**：
    - 先收集 `convIDs` = 测试用户名下全部 conversations（含 parent/子会话/fork 子会话）+ `msgIDs` = 这些会话全部 messages。
    - 按 `model.AllModels()` 逐表核对归属并清理（含 `embedding_chunks`/`concept_embeddings` 等派生向量表按测试实体/user 归属核对；禁止只删 `users` 留孤儿行；禁止整表清空）：`messages`/`embeddings`（按 `entity_type='message' AND entity_id IN msgIDs` + 该 user_id 其余实体向量）/`artifacts`/`raw_contents`（按测试会话引用或 user 归属）/`conversation_plans`/`conversation_compactions`/`conversation_summaries`/`message_shares`/`content_versions`/`postprocess_states`（`scope_id IN convIDs OR scope_id=user_id`）/`delayed_tasks`（`task_meta` 含测试 convID/userID 的相关任务）/`conversations`；用户域：`user_profile_facts`/`user_profiles`/`profile_rewrite_states`/`events`/`event_*`/`user_memories`/`reminders`/`llm_cost_details`/`llm_call_ios`/`search_usages`/`image_refs`/`image_assets`/`documents`/`document_annotations`/`document_annotation_replies`/`document_shares`/`notes`/`bills`/`agents`/`user_prompts`/`worker_roles`（注册/启动 seed 会建内置角色，按该 `user_id` 删除）/`user_tokens`/`users`（仅测试 `user_id`；若某表没有 `user_id` 则通过其关联的测试实体 ID 子查询）。图片资产表为 `image_assets`、引用表为 `image_refs`（仓库无 `images` 表）；本地图片文件目录按 `image_assets` 行清理。
    - 清理前打印每表待删行数，清理后复查每表残留 0 并写报告；若清理脚本未覆盖某表，记录残留表名/行数（不隐瞒）。所有 SQL 只在 `APP_ENV=dev` 且库名验证为 dev 测试库（与 L4 相同的拒绝 prod/`xhan_helper` 守卫）执行。

### 3.2 Web Playwright 代跑矩阵

一次性脚本 `.opencode/e2e/fork-rewind.cjs`（或 `.mjs`），真实点击/输入/右键/移动端长按；逐场景截图（桌面 1440×900 + 移动 390×844 touch）与网络/console 记录：

| 编号 | 代跑场景 | 预期/断言 | 证据 |
|---|---|---|---|
| P1 | 登录测试账号（非 admin），发送 2–3 条短消息完成；右键第 1 个 user 消息 | 菜单出现复制、分隔线、`从此消息分叉`、`回退到此消息`；无调试项；文案/顺序/破坏性色正确 | 截图 + DOM 文本 |
| P2 | 点 `从此消息分叉`（在第 2 个 user 消息上） | 无确认弹窗；跳新会话 URL；标题 `${源标题}（分叉）`（客户端生成，截断保留后缀、总长 ≤200）；新会话历史截至第 2 个 user 消息且它为最后一条（不含 assistant2）；源会话返回后不变；刷新仍在新会话；列表出现新项 | 截图 + URL/接口 200 + 列表/历史断言 |
| P3 | 源会话点 `回退到此消息`（到第 1 个 user 消息）→ 先取消，再确认 | 确认框标题/正文/按钮文案正确；取消后消息不变；确认后仅保留到目标 user1 这一条，其后的 assistant1/后续 user 及 tool 等全部隐藏、目标为最后一条、成功提示、草稿保留、刷新后结果保持；**后端 `GET /plans` 为空**（本地 `planNodes/planEdges` 清空由纯逻辑测试保证，不要求真实 dev UI 可观察） | 截图（确认框/前后）+ 接口 200 + `/plans` 断言 |
| P4 | P3 之后切回 fork 会话（P2 产物，fork 点为 user2） | fork 会话仍为 user1 + assistant1 + user2（不含 assistant2），消息/顺序/数量/标题不变，未受源会话 rewind 影响；源会话保持只保留 user1 | 截图 + 消息断言 |
| P5 | 在 fork 会话继续发一条消息并等待完成 | 新消息追加在复制历史之后、跨刷新保持；源会话不受影响 | 截图 + 接口/顺序断言 |
| P6 | 用**新建独立会话**（不复用已有 fork 子会话的源会话）：Web 无无痕 UI 入口，用测试账号登录态 `PATCH /api/conversations/:id/ephemeral` `{"ephemeral":true}`（再刷新会话列表取 `ephemeral=true`，并确认后端返回 200）；打开 user 消息菜单 | `从此消息分叉` 隐藏；`回退到此消息` 可用并能完成 rewind；无 409 报错 | 截图 + DOM + PATCH 响应 + 列表 `ephemeral` 字段 |
| P7 | 对**独立 fixture 会话**用 mock/长 prompt 稳定延长流式时窗：流式中右键最新临时 user 消息；右键更早的已落库 user 消息；API 直调 fork/rewind；流结束再查一次 | **最新临时/流式用户消息不显示两项**；已落库旧 user 消息两项可见但 `disabled` 不可点；API 直调（运行中）返回 409 且会话不变；流结束恢复可用（提供确定性长流方法/重试，失败保留当次状态） | 截屏 + DOM 属性 + 响应状态 |
| P8 | 错误注入：Playwright `route` 拦截 fork/rewind 返回 409/500；用同一测试账号请求不存在/不属于该账号的会话验证 404（**不新建第二账号**，避免清理残留）；403 非属主由 L1 controller 单测（及 L3 双用户夹具，如需要则在独立测试库且纳入清理）覆盖 | toast 友好归一文案；无跳转；控件恢复；console 有记录但无未捕获异常；**归档入口不在可进入的聊天页（Web 归档列表只有恢复按钮），归档场景仅由 API 409/后端测试覆盖，代跑标未验** | 截图 + 响应/console |
| P9 | 移动端 390×844 touch：长按独立会话第 1 个 user 消息 | 菜单在触点处出现、两项可见可点；执行 fork 或 rewind 成功；系统文本菜单不干扰 | 截图 |
| P10 | 回归：右键/长按 copy 正常；非 admin 无调试项 | copy 内容正确；调试入口不出现（admin 既有行为由既有测试/代码逻辑回归，不用 admin 账号在 dev 实测） | 截图/剪贴板断言 |

执行策略：先跑 P1–P3 主链路；全绿后再 P4–P10；失败即保留 URL/截图/失败请求，不继续破坏数据；最后执行 §3.1 清理并检查残留。

### 3.3 Swift / macOS / iOS 代跑边界

- **可代跑（macOS）**：
  - `swift test`（纯逻辑/解码）+ 静态检查/`swiftc -typecheck`（明确不是编译通过，见 §2.3）。
  - 设备队列 macOS UI：`client/xHelper/scripts/uitest/uitestd submit --worktree . --only <新/相关 nodeid> --wait --json`（自起 SQLite+后端，非 dev MySQL）；看报告/截图；不跑 `--ship`/`--regress` 全量。
- **不可代跑（未验 + 原因）**：
  - **真实 Xcode 构建**：agent 不直接跑 `xcodebuild`（并发锁约定），需用户在 Xcode 重编验收；typecheck 复现不了 `import Combine`/`@main` 入口/真机编译问题。
  - **iOS 真机/Simulator UI**：无 iOS UI 设备队列，agent 不跑 xcodebuild 启动 Simulator；iOS 长按多行菜单、确认 dialog、切换默认会话到 fork、rewind 后计划清空/滚动/草稿保留列入手工验收清单，由用户在 Xcode/真机完成（给步骤与预期）。
  - **归档会话菜单隐藏**：Web/Swift 归档列表无进入聊天页路径，只覆盖 API 409/后端测试，UI 不可代跑（标未验）。
- macOS 代跑与 Web 一致性：同一文案/顺序/确认正文/成功提示/错误提示对照表核对。

### 3.4 交付与通过标准

- **代跑报告**：`.opencode/html/fork-rewind-test-report/`（或 `.opencode/fork-rewind-test-report.md`）含：commit/环境/账号 `user_id`/场景 P1–P10 结果、截图、请求状态与 console 摘录、macOS uitestd job id/报告路径、L4 运行结果或未验原因、未验项清单（iOS 真机/Xcode 重编/归档 UI）、测试数据清理每表计数与残留结果。
- **通过标准（全部核对）**：
  - 基线 A：`make ci` 全绿（含总覆盖率 ≥`COVER_MIN` 80%）+ **改动块覆盖率 ≥90%**（口径：`cd server && TZ=UTC go test ./... -count=1 -coverprofile=data/coverage.out` 后用新增脚本 `python3 scripts/cover-diff.py data/coverage.out main` 计算 `git diff -U0 main -- internal/` 新增/改动行与 cover block 行区间相交的语句加权覆盖率；`go tool cover -func=data/coverage.out` 辅助核对关键函数）、新增 L3 脚本全绿、`make ci-frontend` 全绿、`swift test` 全绿、`swiftc -typecheck` + static checks 通过（不替代真编译）、macOS 新增 UI 基线用例已提交并运行（若队列不可用则明确未验+原因，不省略用例）；
  - L4：`XHAN_MYSQL_TEST_DSN` 可用时必跑并绿；不可用明确「未验 + 原因」；
  - 代跑 B：P1–P10 关键断言全过（不可代跑项按 §3.3 标未验），无未捕获 console 错误，数据清理残留为 0；
  - 所有已知限制（异步 embedding 竞态、保留窗逐出、cursor 同毫秒跨页、rewind 费用口径）有基线断言（B8/B10）而非只写在风险表；
  - 任何失败/未验如实记录证据与原因，不假装绿。

## 4. 文件落点摘要

- 后端基线：`server/internal/**/*_test.go`（含 `service/fork_rewind_test.go`、`agent/fork_rewind_agent_test.go`、`controller/fork_rewind_test.go`、`tool/fork_rewind_search_test.go`、`appinit/router_init_test.go`）、`server/scripts/api-test-fork-rewind.sh`、`server/scripts/cover-diff.py`、`server/internal/controller/testdata/routes.golden`、MySQL L4 门控测试（`server/internal/testutil` 守卫 + `XHAN_MYSQL_TEST_DSN`，`service/fork_rewind_mysql_l4_test.go`、`agent/fork_rewind_mysql_l4_test.go`）。
- Web 基线：`front-end/src/utils/forkRewind.js` + `front-end/src/utils/forkRewind.test.js`（纯逻辑/契约样例）+ `make ci-frontend`。
- Swift 基线：`client/xHelper/Package.swift` 纯逻辑 target + `Tests/ForkRewindCoreTests/`（新 Shared 文件自动入 Xcode，同步入 Package.swift）；macOS UI 用例 `client/xHelper/scripts/uitest/tests/xhan_helper/test_fork_rewind.py` 并刷新 `CASES.md`/`suite.json`。
- 代跑（不入库）：`.opencode/` 下 Playwright 脚本/截图/报告；文档 `docs/design/fork-rewind/test-plan.md` 入 git。

## 5. 代跑执行记录（2026-12-24，代码提交 `a3512f68`）

- **Web Playwright P1–P10**：连续两次完整通过（`run-1798102537097`、`run-1798102600809`，每次 16 张截图、pageErrors=0；P8 注入 409/500 的 4 条 console error 为预期错误日志）。测试账号 `fr-uitest-1798102537097`（`fa0069f6-...`）与 `fr-uitest-1798102600809`（`c1a8b912-...`）各清理 58 行，逐表残留 0，全局 `fr-uitest-%` 账号及孤儿消息/会话均为 0。
- **macOS UI 基线**：`test_fork_rewind_message_menu` 设备队列通过（`job-20261224-114206-4779`，`.opencode/html/uitest-p0b/20261224-114208-parallel/report.html`）。
- **基线**：`make ci` 87.15%；改动块覆盖率 90.68%（1849/2039）；L3 `PASS=83 FAIL=0`；Web 183 项 + build；`swift test` 全绿；macOS/iOS typecheck 0。
- **L4 MySQL**：用 dev 配置的本机 MySQL `xhan_helper_test` DSN 定向运行 3 条用例全部 PASS（`TestL4MySQL_ForkRewindCore` / `TestL4MySQL_ForkRewindStateCASAndConcurrency` / `TestL4MySQL_ForkRewindPostProcessCAS`，`TZ=UTC -count=1`；测试自建前缀行已清理，残留 0）。
- **未验**：真实 Xcode 重编；iOS 真机/模拟器交互；归档会话聊天页 UI（仅 API 409 覆盖）；admin 调试菜单（非 admin 无调试项已验）。
- 交付报告：`.opencode/fork-rewind-test-report.md`（未入 git）；本次 `make dev` 进程组已停止、端口已释放。
