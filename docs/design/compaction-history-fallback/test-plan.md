# 测试计划：Compaction 历史优先 + 无压缩回落旧 session 窗口（含存量旧摘要兜底）

> 2026-12-20 · 配套设计：`docs/design/compaction-history-fallback/design.md`
> 状态：**测试计划已定稿（经 3 轮 reviewer 子智能体评审，最终 VERDICT: PASS）；实现、代码评审收敛、L1–L4 测试完成，完整执行记录见 §9**。
> 硬门禁：**核心改动单测覆盖率 ≥ 90%**（函数 / 改动行口径）；`make ci` 总覆盖率 ≥ `COVER_MIN`（80%）；本计划覆盖的历史加载、recent/存量旧摘要注入、会话级压缩、自动跳过节流、overflow 门禁必须由单元测试 + 进程内接口级测试直接钉住；隔离实例 / 真机只做接线与兜底验证。
> **执行主体（2026-12-20 用户确认）**：本计划全部测试均由 agent 执行，用户不插手、不参与手工步骤/勾选/导出。HTML 测试清单（`.opencode/html/compaction-history-fallback/test-checklist.html`）仅作进度与证据展示，由 agent 根据实际执行结果回填（源码 `verified`/`checked` 标记 + 本文件 §9），不是用户待办；L3/L4 也由 agent 自行启动隔离实例执行（真实 key/环境不可用时写「未验 + 原因」，不假装验证，也不转交给用户手工跑）。

---

## 1. 测试目标与分层

本功能要防住的四类回归：

1. **有合法 compaction 却失忆**：断档（>30m，`SkipHistory=true`）或跨旧 session 边界时，请求必须仍是 `checkpoint + tail + through 之后消息`，不受 `session_start_msg_id` / 断档 / 旧 session 影响。
2. **无 compaction 的断档兜底丢失**：无合法 compaction 时必须完整回落旧窗口逻辑（`computeWindowSize`、`window_size` 逐轮 +1 / 800 折半 400、`SkipHistory`）；断档首条注入最近 3 轮 `<recent>`，若当前会话库里已有**存量 active `conversation_summaries`**再注入最新 1 条 `<summaries>`（在 `<recent>` 之前）；有 checkpoint 时两者都不注入。
3. **压缩/恢复语义错位**：压缩 `prev` / `resource_extra` 扫描改为会话级；`TokensAfter >= autoThreshold` 时按 `max(keep_tokens, autoThreshold/4)` 的新增量节流，不永久锁死也不每轮压缩；overflow 在已加载 checkpoint 时允许 `SkipHistory` 路径同步压缩重试，无 compaction 时保持老行为。
4. **只读兼容与不扩范围**：不改表结构/字段/配置/migration，不复活 `SummaryWorker`（`6f7f4cc1` 已下线，存量摘要只读），后处理 `session_end` / `window_cost` / `window_size` 写入全部不变。

| 层 | 内容 | 何时跑 | 通过标准 |
|---|---|---|---|
| L1 单测 / 契约 | `agent` / `ctxflow` / `controller` 包内单测与渲染顺序/落库断言 | 开发中持续 + `make ci` | 全绿；核心改动文件与函数 ≥90% 覆盖率；无「只调用不报错」空测 |
| L2 接口级自动测试 | 进程内 Gin + `httptest` + SQLite + 脚本化 mock `llm.LLMClient`，走完整 `POST /api/chat` SSE 与 `POST /api/conversations/:id/compact` 链路 | 开发后 + `make ci` | 请求 XML / mock LLM 实际收到历史 / SSE 帧 / 落库行全部符合行为矩阵 |
| L3 隔离实例 API 冒烟 | 编译真实二进制，临时 SQLite + 独立端口 + 本地脚本化 LLM HTTP mock，curl 真实路由/认证/SSE | 开发后、真机前 | 3 条核心链路走通；清理临时进程/文件 |
| L4 真机 smoke | 隔离实例 + 真实 LLM/Embedding key，少量真实聊天 | 开发完成后由 agent 自动执行（无需用户操作） | `request_json`、日志、存量摘要只读无新增行符合预期；真实 key/环境不可用则记未验 + 原因 |
| L5 回归门禁 | `make ci` / 覆盖率报表 / `gofmt` / 安全检查 | 开发后 + 交付前 | 全绿；总覆盖率 ≥80%、核心 ≥90%；不写 prod 本地库、不部署 |

> L1 与 L2 都必须进 `make ci` 自动运行；L3 是真实二进制接线冒烟；L4 是项目「主链路改动真机跑一次聊天」的兜底。

---

## 2. 覆盖率口径与统计方法

- **总门槛**：`make ci` 的 `COVER_MIN=80%` 继续满足，但不算本功能验收。
- **核心门槛：改动行与核心函数均 ≥90%**，统计范围：
  - `server/internal/agent/history_loader.go`（`LoadHistory` / `tryLoadCompactionHistory` / `loadCompactionTail` / `loadFallbackHistory`）
  - `server/internal/agent/compaction.go`（`executeCompaction`、自动触发/节流守卫、`estimateEffectiveHistoryTokens`、`maybeTriggerAutoCompactionForTurn` 调用链）
  - `server/internal/agent/compaction_flow.go`（`CompactConversationNow`、`recoverMainOverflow`）
  - `server/internal/agent/compaction_resource.go`（`buildCompactionResourceSnapshot`）
  - `server/internal/agent/orchestrator_context.go`（`buildUserMessage` 新增的 recent / 存量旧摘要门控、决策、降级分支）
  - `server/internal/agent/ctxflow/blocks.go`（`typeOrder` recent 顺序、`buildSummariesBlock` 描述覆盖）
  - `server/internal/controller/chat.go`（`computeWindowSize` 相关回归、`LoadHistory` 删参、recent 查询门控/错误分支）
  - `server/internal/agent/retrieval/types.go` / `context_sources.go` 仅常量/结构体字段，无独立可执行语句则豁免并在报表说明。
- **统计方法**：
  1. `TZ=UTC PATH="$(go env GOROOT)/bin:$PATH" go test ./... -count=1 -coverprofile=data/coverage.out`（`make cover` 同口径）。
  2. `go tool cover -func=data/coverage.out` 过滤上述文件/函数，输出逐函数百分比。
  3. **改动行覆盖率算法（可复现）**：
     - 对每个关键生产文件执行 `git diff -U0 main -- <file>`，取 `+` 行号集合（排除 `+++` 头）；未跟踪的新生产文件取全文件行号（当前预计只新增 `_test.go`，不计入生产覆盖率；若产生新生产文件则整文件纳入）。
     - 读 `data/coverage.out` 的 cover block（`file:startLine.startCol,endLine.endCol numStmts count`）：行范围与改动行集合相交的 block 计入「改动块」；`改动行可执行语句覆盖率 = Σ(numStmts | count>0) / Σ(numStmts)`。无 cover block 的改动行（注释/空行/结构体字段/常量/import）列出并注明豁免。
     - L2 接口级测试位于 `server/internal/controller` 包内，其覆盖的 `controller/chat.go` 行计入该文件覆盖率统计（与 L1 同包 profile 合并）。
     - 交付时贴：`go tool cover -func` 逐函数数字 + 改动块覆盖率表 + 未覆盖分支逐条说明。
  4. 未覆盖行逐条给原因：只允许纯接线、常量/空实现、不可达防御分支；业务分支（任何新 if/else、错误处理、降级、排序/门控）必须补测试。
- **断言口径**：钉返回值、落库行/字段、XML 顺序与文本、mock LLM 收到请求的字节/结构、SSE 帧、错误分支与日志；禁止「调用一下不报错」和只验 HTTP 200。

---

## 3. 测试夹具与环境约定

### 3.1 L1 单测夹具

- SQLite 内存库或 `filepath.Join(t.TempDir(), "*.db")`，`AutoMigrate` 所需模型；沿用 `setupCompactionEnv` / `newCtrlTestDB` 等既有 helper 模式；`summaryRepo` 是具体类型，按现有 `sticky_resource_zone_test.go` / `orchestrator_coverage_test.go` 方式建表种子摘要。
- Mock LLM 记录 `llm.ChatRequest` 深拷贝（`Messages`、`SystemPrompt`、`Tools`），流式按 `text_delta` + `done` 脚本返回；手动/自动压缩的 `ChatSync` 返回带 7 个必需 heading 的摘要。
- 仓库错误注入：沿用 `annotation_origin_test.go:65` 的 `DropTable(&model.ConversationSummary{}, &model.Message{})` 制造 `GetLatest`/摘要读取错误；日志用 `log.SetOutput` 捕获后恢复。
- 涉及 `buildUserMessage` 的测试直接检查 `userMsg.XMLContext`、`MsgExtra`（`EnvelopeV`、`ResourceInject`、`WindowSize`、`SessionStart`）；重放用 `BuildMessagesForFlash`；必要处可重复调用断言确定性字节。

### 3.2 L2 接口级 harness（新增 `server/internal/controller/chat_history_e2e_test.go` + helper）

- **驱动方式**：`gin.SetMode(gin.TestMode)` 构建最小 router（测试 auth 中间件 `c.Set("user_id", "u1")`），挂 `POST /api/chat`（`chat(orch, cfg, convRepo, msgRepo, nil, nil)`）与 `POST /api/conversations/:id/compact`（`compactConversation`）；**优先用 `httptest.NewServer` + 真实 `http.Client` 读响应流**；避免用 `httptest.ResponseRecorder`（不支持 `SetWriteDeadline`，会让 `chat.go` 的 `newDeadlineSetter` 每轮打印 `[chat_stream] set write deadline failed ... feature not supported` 污染「无报错日志」断言；若个别用例用 Recorder，须在日志断言 helper 白名单该条并注明）。测试函数统一以 `TestChatHistory...` 前缀命名（`-run 'TestChatHistory|TestCompact'` 可选中全部 L2 用例）。
- **依赖装配**：
  - `agent.New(&agent.OrchestratorConfig{FlashClient: scriptedLLM, MsgRepo, ConvRepo, CompRepo, SummaryRepo, Registry: tool.NewRegistry(), PromptBuilder: 测试用简单实现或 promptbuilder.NewPromptBuilder(BaseSystemPrompt, registry, nil, false), CompactionKeepTokens/MaxOutputTokens/..., BackgroundTasksDisabled: true})`；聊历史类用例关闭自动压缩（`BackgroundTasksDisabled: true` 或高阈值），压缩/overflow 用例单独配置低阈值；`OnChatEnd` 留 nil（不触发后处理任务）。
  - `PromptBuilder` **必须返回非 nil 的 `*promptbuilder.BuildResult`**（`Run` 直接访问 `result.Prompt`，返回 nil 会 panic）；简单 mock 返回 `&promptbuilder.BuildResult{Prompt: "SYS"}` 即可。
  - **`Embedder` 与 `ContextRetriever` 默认都留 nil**（`Run` 仅在 `o.embedder != nil && !SkipRetrieval` 时 embed，`queryVec` 为空不调用 `contextRetriever.Retrieve`）；如果给 `Embedder` 配了非 nil 而没有配 `ContextRetriever`，`Run` 会在 `o.contextRetriever.Retrieve` panic——不要半接线，需要检索测试时两者一起配 fake。
  - `cfg`: `Chat.HistoryRounds=10`、`RecentUserMsgs=3`、`MaxWindowRounds=800`、`SessionGapMinutes=30`、`Compaction.*`；`GlobalDefaultRole` 与 `ImageReplayRounds` 置零；会话预置 `Title != "新对话"`（跳过 `mergeTitle` 额外 LLM 调用）；消息无图片附件（避免 `ImageStore` nil 依赖）。
  - 测试 SQLite 临时文件库，**`sqlDB.SetMaxOpenConns(1)`（同 `newCtrlTestDB`）或 DSN 加 busy_timeout/WAL**，避免 handler 异步 goroutine + 并发 `ListRecentRounds` 触发 `database is locked`；`AutoMigrate`：`Conversation`、`Message`、`ConversationCompaction`、`ConversationSummary`（以及实际 `Run` 会读写的最小模型集，实现时以 `convRepo`/`msgRepo`/`compRepo`/`summaryRepo` 需要为准）。
  - `scriptedLLM` 记录每次 `ChatRequest` 深拷贝；支持排队流式响应/错误（overflow 用 `&llm.StatusError{Code: 400, Body: "context length exceeded"}` 或实际 `llm` 构造函数）；手动压缩 `ChatSync` 返回 7 段摘要。
- **种子 helper**：
  - `seedConv(t, convID, userID, title)`；
  - `seedRound(t, convID, roundIdx, at, userMsgExtra...)` 创建 user+assistant 消息，支持指定 `CreatedAt`、`Extra.WindowSize` / `SessionStart` / `XMLContext` / `EnvelopeV`；
  - `seedCompaction(t, row)`（summary/resource_extra JSON/keep_from/through/trigger/tokens_after/created_at）；`seedSummary(t, row)`（active/superseded、parent、cover、topics、created_at）。
  - 断档场景用 `time.Now().Add(-2*time.Hour)` 的旧消息（>30m）；连续场景用 `time.Now().Add(-1*time.Minute)`。
- **请求/数据库断言 helper**：
  - 解析 SSE 帧列表，断言包含 `meta` / `message`（delta 拼接等于脚本回复）/ `done`，无 `error`；`Content-Type` 为 `text/event-stream`。**错误契约区分**：前置校验/加载错误（`ListRecentRounds` / `LoadHistory` 失败等）→ HTTP 500 JSON 且无 SSE 输出；运行期错误（如无 compaction 的 overflow）→ HTTP 200 SSE `error` 帧（无 `done`，见 T-API-11）。
  - 从 mock 捕获的 `ChatRequest.Messages` 拼装 `content`，用 `strings.Index` 断言块顺序与内容；查 SQLite 断言新 user 的 `extra`（`window_size`、`session_start_msg_id`、`envelope_v`、`xml_context`、`resource_inject` 空）；断言 `conversation_summaries` / `conversation_compactions` 行数变化符合预期。
  - 错误注入与查询计数：`DropTable` 制造 `LoadHistory`（删 `conversation_compactions`）/ `GetLatest`（删 `conversation_summaries`）错误。对「不查询」「只让 recent 查询失败」用统一 GORM 回调 helper：
    - 计数/零调用断言：注册 `After("gorm:query")` 读取已构建的 `Statement.SQL.String()`（表名/`LIMIT`/Clause 特征）记录目标查询次数（如 `ListRecentRounds`、`GetLatest`），用于断言 0 次。
    - 定向错误注入：不要在 `Before("gorm:query")` 按尚未构建的 SQL 匹配、也不要宽泛匹配 `messages` 表（`computeWindowSize`/`containsPlanNotice` 的前置 `ListRecentUserMessages(...,1)` 会被误伤）；用 `After("gorm:query")` 按目标查询的 SQL 特征（如 `ListRecentRounds` 的 `LIMIT 3`/分组结构，区别于前置 `LIMIT 1`）或调用序计数附加错误。实现后先在 helper 单测中验证只命中目标查询。

### 3.3 L3 / L4 环境

- **L3**：`server/scripts/api-test-history-fallback.sh` 编译临时二进制；使用**独立临时配置**（`XHAN_CONF_DIR=$(mktemp -d)` 复制 base `conf/config.yaml` 并生成 `config.historysmoke.yaml`，**且同时设置 `APP_ENV=historysmoke`**；或唯一 `APP_ENV=historysmoke` + `conf/config.historysmoke.yaml`；**不要复用 `conf/config.smoke.yaml`**，避免与 `api-test-annotations.sh` 同名互删）；SQLite `/tmp/xhan-history-smoke-$$/xhan_helper.db`、独立端口（如 `18083`）、`server.disable_background_tasks: true`、`server.registration_enabled: true`、**`compaction.keep_tokens: 20`**（手动压缩对短种子必须 `estimatedBefore > keep_tokens` 才写行，否则返回 `nothing_to_compact`）。启动本地脚本化 LLM HTTP mock：
  - `stream: true` → DeepSeek 兼容流式 SSE（text chunks + usage）；
  - `stream: false`（手动压缩 `ChatSync`）→ **非流式 JSON** 响应，内容含 7 个必需 heading 的摘要（只返回 SSE 会让 L3 手动压缩 500）；
  - embedding 走实际路径 `/api/v3/embeddings/multimodal`，响应形状 `{"data":{"embedding":[...固定向量...]}}`（对齐 `deepseek.go:407`、`embedding.go:52/79`）；
  - 请求体记录到日志文件；通过 `XHAN_LLM_BASE_URL` / `XHAN_LLM_MODEL` / `XHAN_EMBEDDING_BASE_URL` / `XHAN_EMBEDDING_MODEL` / `XHAN_EMBEDDING_API_KEY` 接管。
  - 启动临时进程前**不要 `source .env`**（会把真实 key 注入占位值被覆盖）；显式 export 占位 `LLM_API_KEY=...`、`EMBEDDING_API_KEY=...` 等。脚本 `trap cleanup` 杀进程、删临时配置/二进制/库，不碰 prod 本地 SQLite。
- **L4**：隔离实例使用临时 `XHAN_CONF_DIR`（复制 base `conf/config.yaml` + 生成 `config.l4.yaml`，配 `APP_ENV=l4` 加载，覆盖 sqlite 路径、端口、`llm.debug_persist_json: true`、`server.disable_background_tasks: true`、**`compaction.keep_tokens: 20`**）并设 `XHAN_LOCAL_DATA_ROOT=/tmp/xhan-history-l4`、`XHAN_LOCAL_PORT=18084`（或等价显式覆盖，**禁止 `APP_ENV=local` / prod 本地库**）；若使用 `xhan_helper_test` 副本需先 clone 到独立文件。启动前在 `server/` 下 `set -a; . ./.env; set +a`（或等价 export）加载真实 LLM/Embedding key 并检查 `LLM_API_KEY` / `EMBEDDING_API_KEY` 非空，临时配置只写 `${LLM_API_KEY}` 等占位符不写真实值；**`messages.request_json` 仅在 `llm.debug_persist_json=true` 时异步落库**，临时配置必须显式开启并轮询 assistant 行等待 flush（或改用日志/调试接口取证）。不部署、不 push；测试后清理会话/临时库或明确保留标注。

---

## 4. L1 单测 / 契约测试清单

### 4.1 历史加载（T-HIST）

| ID | 测试 | 关键断言 |
|---|---|---|
| T-HIST-01 | 有合法 compaction + `SkipHistory=true` + `WindowRounds=1` | `LoadHistory` 返回 `checkpoint(user 消息) + tail + through 后全部可渲染消息`；`Compaction != nil`；不返回只有旧窗口/空；重复调用字节确定 |
| T-HIST-02 | 有合法 compaction 跨旧 session 边界（`SessionStartMsgID` 已删） | 不再存在「旧 session 忽略 compaction」分支；`through` 早于当前 session 起点仍命中；`HistoryLoadInput` 无 `SessionStartMsgID` 字段 |
| T-HIST-03 | 无 compaction + `SkipHistory=true` / `false` / worker `AllNormal` / worker+compaction | 无 compaction：`SkipHistory=true` → 空历史；`SkipHistory=false` → `ListRecentRounds(WindowRounds)` 老窗口 `BuildMessagesForFlash`；worker `AllNormal=true` 无 compaction → 全量正常消息（过滤 system/hidden/deleted、保留 tool）；**worker `AllNormal=true` + 合法 compaction → 仍优先返回 checkpoint + tail/after（design §5.9）** |
| T-HIST-04 | 损坏 compaction 行 | 最新 `through` 缺失 → 选上一条合法行；最近 5 条 `through` 全缺失 → 回落无 compaction 路径；更早第 6 条合法行不参与查找；软删但物理存在的 through 行仍有效（`GetByIDsAnyStatus`） |
| T-HIST-05 | 错误传播 | `compRepo.ListRecentByConversation` / through 批量查询 / `loadCompactionTail` / after 坐标查询 / fallback `ListRecentRounds` 报错均带语境返回；`LoadHistory` 不静默吞错 |
| T-HIST-06 | 既有测试适配 | `history_loader_test.go` 的 `TestLoadHistory_SessionBoundary` / Edge 删除/改写 `SessionStartMsgID` 与 old-session 断言改为「compaction 跨旧 session 仍生效」；其余 golden 字节断言保持 |

### 4.2 `<recent>` 注入与格式（T-RECENT）

| ID | 测试 | 关键断言 |
|---|---|---|
| T-RECENT-01 | `ctxflow.FormatUserMessage` 块顺序 | 同时传 `TypeSummary` + `TypeRecent` → `<summaries>` → `<recent>` → `<current_datetime>` → `<notice>`（若有）→ `<user_query>`；无数据不产生空块；`<recent description=...>` 与 `message` 项字段正确 |
| T-RECENT-02 | recent 内容/截断 | `ReduceRecentRounds` 取 user 原文 + 该轮最后非 tool-call assistant（无 tool 中间消息）；单条默认 2000 字截断（`chat.recent_max_chars` 可覆盖，<0 不裁剪）；3 轮时间正序；转义正常 |
| T-RECENT-03 | `buildUserMessage` 注入门控 | `!CompactionCheckpoint && IsNewSession && len(RecentUserMessages)>0` → 当前 user 顶层 XML 含 `<recent>`；`CompactionCheckpoint=true` 不注入；`IsNewSession=false` 不注入；`IsNewSession=true, SkipHistory=false` 首条（recent 空）不注入空块 |
| T-RECENT-04 | 冻结/资源区语义 | 当前 user `SetEnvelopeV(userMsg, 1)`、`msg.XMLContext` 含 `<recent>`、不写 `resource_inject`；`resource_zoneEnabled=false` 仍注入；下一轮 `BuildMessagesForFlash` 原字节重放；非新 session 轮次不 fresh 重复注入；system prompt/工具定义字节不变 |

### 4.3 存量旧摘要兜底（T-SUM）

| ID | 测试 | 关键断言 |
|---|---|---|
| T-SUM-01 | 门控与顺序（独立判断，不依赖 `SkipHistory ⇒ IsNewSession`） | 门控严格为 `!CompactionCheckpoint && SkipHistory`；`SkipHistory=true, IsNewSession=false` **仍注入存量摘要**（recent 因 `IsNewSession=false` 不 fresh 注入）；`SkipHistory=true, IsNewSession=true` + recent + 存量 active 摘要 → `<summaries>` 在 `<recent>` 前、都在 `<current_datetime>` 前；只有摘要无 recent 时也单独注入；summary 元数据（id/created_at/cover_from/cover_to/parent/topics/正文）完整渲染；不读写 `resource_inject`；`resourceZoneEnabled=false` 仍注入 |
| T-SUM-02 | 选条与存量语义 | `summaryRepo.GetLatest` 取最新 active 1 条；`created_at` 早于 `summary_attach_max_days=3`（例如 5 天前）仍注入（不走 `ListByTimeRange`）；多个 active 取最新；只有 `superseded` / 无记录 / `SummaryText` 空白 → 无 `<summaries>` 空块（仍可注 recent）；不新增/修改 `conversation_summaries` 行 |
| T-SUM-03 | 有 checkpoint / 连续会话不注入且不查询 | `CompactionCheckpoint=true`（即使库里有 active 存量摘要）→ 不注入 `<summaries>` / `<recent>`；`SkipHistory=false`（连续会话与会话第一条消息）→ 不注入 `<summaries>`；**强制断言未执行 `GetLatest`**：用 query spy 计数 0（或删 `conversation_summaries` 表后跑这些分支，断言无 `GetLatest` 报错日志且正常返回；两种方式至少落实一种，不得写成可选） |
| T-SUM-04 | 描述文案 | 兜底路径 `SummaryMeta.Description == retrieval.DescFallbackSummary`；`buildSummariesBlock` 在 `Description` 非空时输出该描述、为空时仍输出 `DescSummary`；`unified_search_test.go:382` 断言不变；`DescFallbackSummary` 不含「最近几天所有会话 / get_summary」误导文案 |
| T-SUM-05 | 失败降级 | `summaryRepo == nil` → 打 WARNING 日志后跳过、不 panic；`GetLatest` 报错（DropTable 手法）→ 日志记录且 `buildUserMessage` 成功返回其余 XML（recent/datetime 等）；不因读不到摘要而同步/异步生成 |
| T-SUM-06 | 冻结重放 | 持久化后下一轮历史以 `envelope_v=1` 原字节重放含 `<summaries>` 的消息；连续轮次不重复 fresh 注入；下一次断档首条按当时存量 active 重新 `GetLatest` |

### 4.4 会话级压缩、资源扫描与节流（T-COMP）

| ID | 测试 | 关键断言 |
|---|---|---|
| T-COMP-01 | `prev` 会话级选取 | 旧 session 的合法 compaction（through 早于新 session 起点）仍被选为 `prev`；最新损坏行跳过；`prev.through == throughMsg` → `ErrNothingToCompact`；prev 更晚（异常）忽略；最近 5 条上限不变 |
| T-COMP-02 | 首次资源扫描 | 无 `prev` 首次压缩扫描**会话起点 → through** 的全部 `snapMsgs`（包含旧 session 消息 `resource_inject`；更新 `compaction_resource_test.go:96` 旧断言）；有 `prev` 继承快照 + 只扫 `(prev.through, through]`；`prev.through` 为软删/隐藏行按 `msgCoordAfter` 坐标过滤；损坏 message `resource_inject` 跳过并日志计数；损坏 `prev.resource_extra` 失败 |
| T-COMP-03 | 增量摘要输入 | 有 `prev`：有效历史 = 旧 checkpoint + `prev.through` 之后到本次 through 的消息（update=true 合并），不重压全会话；无 `prev`：`BuildMessagesForSummary(snapshotUpTo)`；7 段校验/截断/失败冷却回归不变 |
| T-COMP-04 | 高 `TokensAfter` 节流（核心，含跨断档） | `prev.TokensAfter >= autoThreshold` 时按 `prev.through`（不含）→ 本次 through（含）新增可渲染消息估算 tokens：`< growthThreshold = max(keep_tokens, autoThreshold/4)` → `ErrAutoCompactionSkip`；`>=` → 正常执行并写新行；dev 场景 `keep_tokens=300, threshold=40000` → 阈值 10000，小增量仍 skip；生产 `15000/150000` → 37500；`prev.through` 软删/隐藏不在 `snapMsgs` 时按坐标过滤正确；**跨断档高 TokensAfter**：旧 session 合法 `prev`（through 早于新 session 起点）+ 断档后的新增消息（无 `sessionStart` 过滤重置 prev），新增量仍从 `prev.through` 坐标累计，`< growthThreshold` skip / `>=` proceed；手动 / overflow 不受守卫影响；`ErrNothingToCompact` 判断仍先于守卫；新行仍高 `TokensAfter` 时下一轮继续按增量节流 |
| T-COMP-05 | 调用链清理 | `compactionJob` 无 `sessionStartID`；手动 `CompactConversationNow` 不再查 `ListRecentUserMessages` 取 session 起点且行为不变；自动链 `maybeTriggerAutoCompactionForTurn` / `triggerAutoCompactionIfNeeded` / `triggerAutoCompactionWithThreshold` / `startAutoCompaction` 签名更新；`estimateEffectiveHistoryTokens` 的 `HistoryLoadInput` 仅 `ConvID` / `SkipHistory` / `WindowRounds` |
| T-COMP-06 | 压缩后新逻辑续接 | 无 compaction 会话触发自动/手动压缩写行后，下一轮即使断档 >30m 也由 `LoadHistory` 走 checkpoint；worker 续跑压缩阈值/失败冷却回归不变 |
| T-COMP-07 | 压缩失败路径 | 锁占用 / 语义空 / 会话非活跃 / LLM 失败 / 缺 heading / `finish_reason=length` 不落坏行；`compaction_timeout` / cooldown / 并发语义不变；`TestAutoCompactionDebounceAndSkip` 等既有用例按新阈值语义更新 |

### 4.5 Overflow 门禁（T-OVF）

| ID | 测试 | 关键断言 |
|---|---|---|
| T-OVF-01 | 门禁分支 | `SkipHistory=true && CompactionCheckpoint=false` → `recoverMainOverflow` 返回 false（不压缩/不重试，老行为）；`SkipHistory=true && CompactionCheckpoint=true` → 放行进入同步压缩；`overflowRetries > 0` 第二次不递归；`compRepo`/`subMsgRepo`/`state` 依赖缺失处理不变 |
| T-OVF-02 | 恢复成功路径 | provider 报上下文超限时压缩当前轮 user 之前（`beforeMsgID = state.userMsgID`，当前轮不进摘要）；重载 `LoadHistory`（不传 `SessionStartMsgID`）拿到新 checkpoint，`state.msgs` 替换为 checkpoint + 尾部 + 当前轮，并置 `req.CompactionCheckpoint=true`；重发一次成功；新 compaction 行落库 |
| T-OVF-03 | 恢复失败/降级 | 无历史可压 `ErrNothingToCompact` 仍重试降级；压缩失败只日志并继续重试降级；重载失败日志；`turnStartIdx` 非法返回 false；锁等待超时 / sem ctx 取消；当前轮降级函数 `degradeMainRetryMessages`（`compaction_flow.go`）行为不变 |
| T-OVF-04 | 流式 error 帧触发 | ReAct 收到流式 error 事件且文本为 context overflow 时同样走 `recoverMainOverflow`（既有路径回归）；非 overflow 错误不触发 |

### 4.6 适配与回归（T-AGG）

| ID | 测试 | 关键断言 |
|---|---|---|
| T-AGG-01 | 后处理回归 | `post_chat_group_test.go` / `post_chat_chain_test.go` / `cron_session_end_test.go` 全绿：`session_end`、`session_start_msg_id`、`DelayedTaskMeta` 不变；`PostChatWorkerGroup` 仍只注册 `EventWorker` + profile worker，不复活 `SummaryWorker` |
| T-AGG-02 | 字段与用量回归 | `prepareUserMsg` 仍写 `window_size` / `session_start_msg_id`；`computeWindowSize` 断档/连续/首条/800 折半 400 回归；`conversation_usage` 的 `window_cost` 时间窗口口径不变；配置 key 默认值/覆盖测试不变 |
| T-AGG-03 | 文档/断言适配清单 | `compaction_resource_test.go:96`（删 `sessionStartID` 入参，改断言扫描会话起点）；`compaction_flow_test.go`（自动压缩调用签名、`WindowResult{SessionStartMsgID:...}` 仅留 `RunRequest` 用例）；`history_loader_test.go`（旧 session 断言）。**`sticky_resource_zone_test.go::TestResourceLayout_ProfileInSystemPromptSummaryRetired` 的 `WindowResult` 为零值（`SkipHistory=false`），按新语义仍必须不注入，保留该用例不变**；新增 `SkipHistory=true` 断档首条注入存量摘要用例。`context_cache_layout_test.go` 同法检查（仅无 compaction 断档首条用例按新语义新增，勿削弱旧回归） |
| T-AGG-04 | 数据只读约束 | `messages` / `conversation_compactions` / `conversation_summaries` 无 schema/migration 改动；聊天/压缩不修改 `conversation_summaries` 行数或 status；`window_size` / `session_start_msg_id` 继续写入 |

---

## 5. L2 接口级自动测试清单（T-API）

夹具见 §3.2；全部用例不依赖外网，进 `make ci`。核心断言同时覆盖「SSE 响应 + mock LLM 收到的请求 + 落库行」。

| ID | 场景/步骤 | 关键断言 |
|---|---|---|
| T-API-01 | 无 compaction + 断档 >30m + 存量 active 摘要 + recent | `POST /api/chat` 200 SSE 含 `meta` / `message`（delta 拼接为 mock 回复）/ `done`；mock 第一轮 `ChatRequest`：`SystemPrompt` 非空、`Tools` 非空、**`len(Messages)==1`**（system 在独立 `SystemPrompt` 字段，不在 `Messages` 里；无 Session A 旧历史），`Messages[0].Content` 顺序为 `<summaries>`（含摘要文本与 `DescFallbackSummary` 描述）→ `<recent>`（最近 3 轮）→ `<current_datetime>` → `<user_query>`；DB 新 user 消息 `extra.window_size=1`、`session_start_msg_id=self`、`envelope_v=1`、`xml_context` 含两块、`resource_inject` 无注入；`conversation_summaries` 行数未变 |
| T-API-02 | 无 compaction + 断档 + 无存量摘要 / 仅 superseded / 空白摘要 | 200 SSE 正常；当前 user 含 `<recent>`、**无** `<summaries>` 空块；DB extras 正常；无报错日志 |
| T-API-03 | 无 compaction + 断档 + 存量摘要 `created_at` 5 天前（active） | 当前 user 仍含 `<summaries>`（验证不走 3 天窗口）；SSE 成功 |
| T-API-04 | T-API-01 后紧接着第二轮（≤30m，连续） | 第二轮 mock history 含第一轮 user 消息 `XMLContext` 原字节（含 `<summaries>`/`<recent>`）与第一轮 assistant；第二轮当前 user 不 fresh 注入 `<summaries>`/`<recent>`；新 user `window_size=2`、`session_start_msg_id` 沿用；无重复块 |
| T-API-05 | 有合法 compaction + 断档 >30m + 库里有存量摘要 | mock history 含 `<conversation-checkpoint>` + tail + through 后消息（不是仅 2 条）；当前 user 不含 `<recent>` / `<summaries>`；DB 新 user `window_size=1` 且新 `session_start_msg_id=self`；`conversation_compactions` 不变。**用 query spy 强制断言本轮 `ListRecentRounds` 调用 0 次（让该查询注入错误也应仍 200 SSE 成功）且 `GetLatest` 调用 0 次** |
| T-API-06 | 有合法 compaction + 间隔 ≤30m | 同样走 checkpoint 历史；当前 user 无 recent/summary；正常窗口字段写入（非新 session）；SSE 成功 |
| T-API-07 | 无 compaction + 间隔 ≤30m（连续会话） | mock history 为 `ListRecentRounds(window_size)` 老逻辑的最近轮；当前 user 不含 `<recent>` / `<summaries>`；新 user `window_size` 递增（按种子 lastWindow +1 / 800 折半规则） |
| T-API-08 | 损坏 compaction 行：最新 through 缺失选前一条合法；最近 5 条全损坏 + 断档 + 存量摘要 | 前者走前一条 checkpoint（无 recent/summary）；后者回落无 compaction：当前 user 含 `<summaries>` → `<recent>`；均 200 SSE 正常 |
| T-API-09 | 错误分支：`ListRecentRounds` 失败 / `LoadHistory` 失败 / `GetLatest` 失败 | 前两者：HTTP 500 JSON（非 SSE），日志有原因，mock LLM **未被调用**，不写消息；`GetLatest` 失败（删 `conversation_summaries` 表）：HTTP 200 SSE 成功、无 `<summaries>`、日志记录降级、`<recent>` 仍注入 |
| T-API-10 | 手动压缩接口 `POST /api/conversations/:id/compact` | 夹具把 `CompactionKeepTokens` 设小（如 20）或种长消息，保证 `estimatedBefore > keep` 才执行（否则返回 `nothing_to_compact`）；老 session 已有 compaction + 新消息场景：200、响应 compaction 字段（id/tokens_before/tokens_after/created_at）正常；mock `ChatSync` 摘要请求含旧 checkpoint + 增量消息（update=true 合并、不重压全会话；`ConversationCompaction` 无 `parent` 字段，去掉该断言）；下一轮断档 `/api/chat` 立即走 checkpoint；无消息/锁占用/损坏 prev 的既有错误回归 |
| T-API-11 | Overflow 接口级 | mock LLM 按顺序排响应：`Chat` 首次返回 `llm.StatusError{Code:400, Body:"context length exceeded"}` → `ChatSync` 返回 7 段摘要 → `Chat` 恢复后返回 `text_delta`+`done`。有 checkpoint + 断档首条：**在 checkpoint through 之后、本轮 user 之前至少种一条可渲染消息**（否则同步压缩 `ErrNothingToCompact` 不会写新行），断言同步压缩写新行、200 SSE 成功且只重试 1 次（`req.CompactionCheckpoint=true` 置位无 HTTP 层消费者，仅由 L1 T-OVF-02 断言）；无 compaction + 断档首条：不恢复、不新增 compaction 行、返回 **200 SSE `error` 帧且无 `done`**；`overflowRetries` 不递归 |
| T-API-12 | SSE 与消息落库契约 | 所有成功用例解析 SSE 事件名序列与 `done` payload，确认 `meta` 携带 `turn_id`/`conversation_id`；`GET /api/conversations/:id/messages`（或 DB 断言）确认本轮 user/assistant 落库且 user `content` 为原文、`xml_context` 为冻结 HTML/XML 文本；无 `error` 帧 |

---

## 6. L3 隔离实例 API 冒烟

新增 `server/scripts/api-test-history-fallback.sh`（仿 `api-test-annotations.sh`）：

- 编译临时二进制；**独立临时配置**：`XHAN_CONF_DIR=$(mktemp -d)` 复制 base `conf/config.yaml` 并生成 `config.historysmoke.yaml`，**同时 export `APP_ENV=historysmoke`**（或统一使用唯一 `APP_ENV=historysmoke` + `conf/config.historysmoke.yaml`；漏设 `APP_ENV` 会只读 base `config.yaml` 的 MySQL 配置；**不要复用 `conf/config.smoke.yaml`**，避免与 `api-test-annotations.sh` 同名互删），SQLite `/tmp/xhan-history-smoke-$$/xhan_helper.db`、独立端口 `18083`、`server.disable_background_tasks: true`、`server.registration_enabled: true`、`compaction.keep_tokens: 20`。
- 启动本地脚本化 LLM HTTP mock：记录每个请求体到日志文件；
  - `stream: true` → DeepSeek 兼容流式 SSE（text chunks + usage）；
  - `stream: false`（手动压缩 `ChatSync`）→ **非流式 JSON**，内容含 7 个必需 heading 的摘要；
  - embedding 实际路径 `/api/v3/embeddings/multimodal` → `{"data":{"embedding":[...固定向量...]}}`（对齐 `deepseek.go:407`、`embedding.go:52/79`）；
  - 通过 `XHAN_LLM_BASE_URL` / `XHAN_LLM_MODEL` / `XHAN_EMBEDDING_BASE_URL` / `XHAN_EMBEDDING_MODEL` / `XHAN_EMBEDDING_API_KEY` 指向 mock。启动前**不要 `source .env`**（真实 key 会覆盖占位值）；显式 export 占位 `LLM_API_KEY` / `EMBEDDING_API_KEY` 等。
- 流程：启动（自动迁移）→ 真实 `POST /api/auth/register` + `/api/auth/login` 拿 Bearer 与 `user_id` → **停服** → 用 `sqlite3` 种存量老会话数据（避免运行中写库锁）→ 重启 → curl 验证（会话归属该测试用户；**各用例使用独立种子会话，且种子 user 消息 `created_at` 设为 >30m 前**，否则刚发完消息后间隔 ≤30m 跑不到断档分支）：
  1. 无 compaction 老会话 A：Session A 轮次（created_at 2 小时前、`window_size`/`session_start_msg_id`）+ 一条 active `conversation_summaries`。
  2. 有 compaction 老会话 B：Session A 轮次 + 合法 `conversation_compactions`（summary/resource_extra/keep_from/through）+ 一条 active summary（验证不被注入）。
  3. 无 compaction 老会话 C（用于手动压缩续接）：种子轮次均 >30m 前，无 compaction 行。
- 用例（curl `-N`）：
  1. 对会话 A 断档 `POST /api/chat` → 断言 SSE 有 `meta`/`message`/`done`；mock 记录请求当前 user 含 `<summaries>` → `<recent>`；紧接着再发一轮（间隔 ≤30m，连续分支）验证第一轮历史原字节重放/无重复注入；查 DB 用户消息 extras（首轮 `window_size=1`，次轮 `window_size=2`）。
  2. 对会话 B 断档 `POST /api/chat` → mock 请求历史含 `<conversation-checkpoint>` + tail + after，当前 user 无 `<summaries>` / `<recent>`；DB 新 user `window_size=1`。
  3. 对会话 C `POST /api/conversations/:id/compact` → **断言 HTTP 200 且响应含 compaction.id / tokens 字段（不能是 `nothing_to_compact`）**，`sqlite3` 查 `conversation_compactions` 新增 1 行（`keep_tokens=20` 保证短种子可压，mock 非流式 JSON 7 段摘要生效）；再对会话 C `POST /api/chat`（种子消息仍 >30m 前，手动压缩不改 `created_at`，自然走 `SkipHistory=true` 断档分支）→ 断言 `window_size=1` 且 mock 历史含新 `<conversation-checkpoint>`、当前 user 无 `<summaries>` / `<recent>`。
- 清理：`trap cleanup` 杀 mock/server 进程、删临时配置/二进制/DB/请求日志；输出 PASS/FAIL 汇总与关键断言证据。
- 运行：本地验收必跑；不依赖外网 key、不碰 `~/Library/Application Support/xhanHelper/xhan_helper.db`。

---

## 7. L4 真机 smoke（真实 LLM/Embedding）

按项目约定「影响主链路：`make ci` 全绿 + 针对性单测 + 真机跑一次聊天」执行；**由 agent 自行启动隔离实例完成，不需要用户参与**。隔离环境：临时 `XHAN_CONF_DIR`（复制 base `conf/config.yaml` + `APP_ENV=l4` 的 `config.l4.yaml`，覆盖 sqlite 路径/端口/`llm.debug_persist_json: true`/`server.disable_background_tasks: true`/`compaction.keep_tokens: 20`），或用 `xhan_helper_test` 的独立副本；设 `XHAN_LOCAL_DATA_ROOT=/tmp/xhan-history-l4`、`XHAN_LOCAL_PORT=18084`，**禁止 `APP_ENV=local` / prod 本地库**。启动前在 `server/` 下 `set -a; . ./.env; set +a`（或等价 export）加载真实 LLM/Embedding key 并检查 `LLM_API_KEY` / `EMBEDDING_API_KEY` 非空，临时配置只写 `${LLM_API_KEY}` 等占位符；若 key 不存在/无效则按 L4 未验处理，不阻塞并如实记录。少量调用、控制成本；`request_json` 仅在 `llm.debug_persist_json=true` 时异步落库，断言前轮询 assistant 行等待 flush。**每个步骤使用独立种子会话（种子 user 消息 >30m 前）**；若要复用已聊过的会话，停服后用 `sqlite3` 将其最近 user 消息 `created_at` 改到 >30m 前（或另起断档老会话）再重启验证，否则间隔 ≤30m 跑不到断档分支：

1. **事故样本会话**（若隔离测试库/副本有 `3c5bc52f-f94d-4648-b71a-cab84e184677`）：发消息前先查该会话 `conversation_summaries`——若存在更早 session 留下的存量 active 摘要，则模拟 >30m 断档发消息后 `request_json` 当前 user 的 XML 应出现最新 1 条 `<summaries>`（在 `<recent>` 前）；若不存在则不应出现 `<summaries>`（Session A 晚于 `6f7f4cc1` 只说明 Session A 无摘要，不能推出整个会话无存量）；`<recent>` 视最近轮是否非空出现。
2. 隔离种子会话 1（无 compaction + active 存量摘要；旧消息时间戳 >30m 或临时配置小 gap）：发真实消息 → 检查 `request_json` 当前 user 的 XML 含 `<summaries>` 先于 `<recent>`；模型回复能接上旧话题；确认 `conversation_summaries` 无新行。
3. 隔离种子会话 2（无 compaction + 无存量摘要 / 去掉摘要行，独立于会话 1 且种子消息 >30m 前；若要复用会话 1 则先停服把最近 user 消息 `created_at` 调到 >30m 前再重启）再跑断档 → 请求只含 `<recent>`；确认没有报错。
4. 隔离种子会话 3（无 compaction 老会话，种子消息 >30m 前）调用 `POST /api/conversations/:id/compact`（`keep_tokens=20` 确保写行；或构造合法 compaction 行）→ 验证 `conversation_compactions` 新增行（非 `nothing_to_compact`），随后同一会话断档发消息（手动压缩不改种子 `created_at`，仍 >30m）→ `request_json` 历史为 checkpoint + tail + through 后消息、`window_size=1`，当前 user 无 `<recent>`/`<summaries>`；日志无 `[compaction]` / `[post_chat_group]` 错误。
5. 检查服务日志无新 warning/error、无 schema/migration 变更、无新增 `conversation_summaries` 行；结束后清理临时库/会话或明确标注。
6. 若真实 key 不可用或无法隔离运行：写明「未验 + 原因」，不假装验证。

---

## 8. L5 回归门禁与安全红线

- 必跑：`make ci`（`go build ./...` + `go vet ./...` + `make cover`，固定 `TZ=UTC`）；核心文件/函数覆盖率报表与改动行覆盖率；`gofmt -l` 检查。
- 本次不改前端 / Swift，默认不跑 `make ci-frontend` / `swift test`；若实现顺带改到对应文件再跑。
- 不碰 prod 本地 SQLite（`~/Library/Application Support/xhanHelper/xhan_helper.db`）；测试 SQLite 一律 `t.TempDir()` / `/tmp`；`xhan_helper_test` 只读或副本；测试后清理临时库/临时配置/二进制/进程。
- 不部署、不自动提交/推送；`AGENTS.md` 不随功能分支改，release 收口时跑 `python3 scripts/check-agents-md.py` 并按设计 §9 对账。
- 关键命令（在 `server/` 下执行；定向 `go test` 与 Makefile 对齐带 `TZ=UTC PATH="$(go env GOROOT)/bin:$PATH"`）：
  - `make ci`
  - `TZ=UTC PATH="$(go env GOROOT)/bin:$PATH" go test ./internal/agent/... ./internal/controller/... -count=1 -coverprofile=data/coverage.out`
  - `go tool cover -func=data/coverage.out`（过滤核心文件/函数）
  - `TZ=UTC PATH="$(go env GOROOT)/bin:$PATH" go test ./internal/controller -run 'TestChatHistory|TestCompact' -count=1 -v`（L2 测试函数统一 `TestChatHistory...` 前缀）
  - `bash scripts/api-test-history-fallback.sh`（在 `server/` 下）

---

## 9. 执行记录（2026-12-20 回填）

> 执行主体：agent（用户未参与手工测试/勾选/导出）；测试 SQLite 均为 `t.TempDir()` / `/tmp`；未触碰 prod 本地 SQLite；未部署/未 push；临时配置/二进制/库/mock 进程均已清理。

### 9.1 L1 覆盖率与单测

- `make ci` 结果：**通过**（`go build ./...` + `go vet ./...` + `go test ./... -count=1 -coverprofile=data/coverage.out`）；总覆盖率 **85.46%（19773/23136）≥ 80%**；`gofmt -l internal/agent internal/controller` 干净。
- 新增/适配测试文件：
  - `server/internal/agent/history_loader_test.go`（T-HIST-01/02/03/04/05 适配与补充；5 条上限 / 第 6 条不查找 / compRepo nil / ListRecent 报错）
  - `server/internal/agent/compaction_flow_test.go`（调用签名适配、overflow 回归）
  - `server/internal/agent/compaction_resource_test.go`（T-COMP-02 首次扫描会话起点包含旧 session 消息）
  - `server/internal/agent/orchestrator_history_fallback_test.go`（T-RECENT-01..04、T-SUM-01..06，含查询 0 次/降级/冻结重放/新断档重新 GetLatest）
  - `server/internal/agent/compaction_history_level_test.go`（T-COMP-01..07、T-OVF-01..04，含跨断档高 TokensAfter、dev/prod 阈值、软删 through 坐标、高 TokensAfter 连续节流、overflow 门禁与置位）
  - `server/internal/agent/ctxflow/blocks_test.go`（`<summaries>` → `<recent>` → datetime/notice/user_query 顺序、描述覆盖/默认、metadata）
  - `server/internal/agent/retrieval/context_sources_test.go`（`DescFallbackSummary` 文案与 `SummaryMeta.Description` 默认空）
- 核心文件/函数覆盖率（`PATH="$(go env GOROOT)/bin:$PATH" go tool cover -func=data/coverage.out`）：

| 文件 | 函数 | 覆盖率 |
|---|---|---|
| `history_loader.go` | `LoadHistory` / `tryLoadCompactionHistory` / `loadCompactionTail` / `loadFallbackHistory` / `msgCoordAfter` | 90.9% / 93.3% / 93.3% / 100% / 100% |
| `compaction.go` | `executeCompaction` / `maybeTriggerAutoCompactionForTurn` / `triggerAutoCompactionIfNeeded` / `triggerAutoCompactionWithThreshold` | 91.9% / 100% / 100% / 90.0% |
| `compaction_flow.go` | `CompactConversationNow` / `recoverMainOverflow` | 92.6% / 94.1% |
| `compaction_resource.go` | `buildCompactionResourceSnapshot` | 97.7% |
| `orchestrator_context.go` | `buildUserMessage` | 97.0% |
| `ctxflow/blocks.go` / `formatter.go` | `buildSummariesBlock` / `buildRecentBlock` / `FormatUserMessage` | 100% / 100% / 100% |
| `controller/chat.go` | `computeWindowSize` | 100% |

- 改动行覆盖率算法与结果（`git diff -U0 main -- <file>` 新增行号 ∩ `data/coverage.out` 的 cover block 相交，按 block 的 `numStmts` 汇总）：

| 文件 | 改动块 | 可执行语句 | 覆盖语句 | 改动行覆盖率 |
|---|---|---|---|---|
| `history_loader.go` | 2 | 2 | 2 | 100% |
| `compaction.go` | 14 | 21 | 21 | 100% |
| `compaction_flow.go` | 4 | 8 | 8 | 100% |
| `orchestrator_context.go` | 11 | 13 | 13 | 100% |
| `ctxflow/blocks.go` | 2 | 2 | 2 | 100% |
| `controller/chat.go` | 6 | 13 | 13 | 100% |
| `retrieval/types.go` / `context_sources.go` / `compaction_resource.go`（仅常量/字段/注释） | 0 | 0 | 0 | 豁免（无可执行语句） |
| **合计** | **39** | **59** | **59** | **100%** |

- 未覆盖分支说明：改动行无未覆盖业务分支；全文件未覆盖比例来自未改动的旧路径（如 `chat` 整函数 63.9% 的客户端工具/图片上传/续传分支、`startAutoCompaction` 84.4% 的并发/冷却旧分支、`sortPacketsByType` 既有其它类型排序分支）；`retrieval` 本次改动仅常量与结构体字段，无独立可执行语句，豁免。新增/改动核心逻辑均以返回值/落库/XML 顺序/请求字节/SSE/错误日志/查询 spy 0 次钉住。

### 9.2 L2 接口级测试

- 命令：`TZ=UTC PATH="$(go env GOROOT)/bin:$PATH" go test ./internal/controller -run 'TestChatHistory|TestCompact' -count=1 -v` → **23 PASS / 0 FAIL**（包含既有 `TestCompact*` 3 项；`TestChatHistory*` 使用 `httptest.NewServer` + 真实 HTTP + 临时文件 SQLite + 脚本化 mock `llm.LLMClient`）。
- `T-API` 矩阵执行结果：
  - `T-API-01` / `T-API-12`：`TestChatHistory_NoCompactionGapSummaryRecentAndSSEContract` PASS — 无 compaction 断档带存量摘要：SSE `meta`（turn_id/conversation_id）+ `message`（delta 拼接回复）+ `done`（message_id/user_message_id 与落库一致）；mock 第一轮 `SystemPrompt`/`Tools` 非空、`len(Messages)==1`，当前 user 顺序 `<summaries>`（含正文 + fallback 描述）→ `<recent>`（最近 3 轮）→ `<current_datetime>` → `<user_query>`；新 user `extra.window_size=1`、`session_start_msg_id=self`、`envelope_v=1`、无 `resource_inject`；`conversation_summaries` 行数不变。
  - `T-API-02` / `T-API-03`：`TestChatHistory_NoCompactionGapSummaryVariants` PASS — 无摘要/仅 superseded/空白 active 只注入 `<recent>` 无空 `<summaries>`；5 天前 active 摘要仍注入（不走 3 天窗口）。
  - `T-API-04`：`TestChatHistory_NoCompactionGapFollowUpContinuousReplay` PASS — 第二轮历史原字节重放第一轮冻结 user XML（含 summaries/recent）+ 第一轮 assistant；第二轮当前 user 不 fresh 重复注入；`window_size=2`、`session_start` 沿用；`conversation_summaries` 不变。
  - `T-API-05` / `T-API-06`：`TestChatHistory_CompactionGapContinuousAndQuerySpy` PASS — 有合法 compaction 断档走 `<conversation-checkpoint>` + tail + through 后消息；query spy 强制断言 `ListRecentRounds` 与 `GetLatest` 调用均 **0 次**（且回调注错仍 200 SSE 成功）；当前 user 无 recent/summary、`window_size=1`、compaction 行数不变；连续会话同样走 checkpoint 且 `window_size` 按 5→6 递增、`session_start` 继承。
  - `T-API-07`：`TestChatHistory_NoCompactionContinuousWindowFallback` + `TestChatHistory_ComputeWindowSizeWindowRules` PASS — 连续无 compaction 走 3 轮旧窗口（7 条历史+当前）、`window_size=3→4`、`session_start` 继承；`computeWindowSize` 覆盖首条/30m 断档/连续/799 与 800 折半 400。
  - `T-API-08`：`TestChatHistory_BrokenCompactionRowsFallbackAndPrev` PASS — 最新 through 缺失选上一条合法 checkpoint（无 recent/summaries）；最近 5 条全损坏回落无 compaction，当前 user 注入 `<summaries>` → `<recent>`。
  - `T-API-09`：`TestChatHistory_ErrorBranches` PASS — `LoadHistory` 失败（删 compaction 表）与 `ListRecentRounds` 定向注错均 HTTP 500 JSON、非 SSE、未调 mock LLM、未写消息、日志有原因；`GetLatest` 失败（删 summary 表）200 SSE 成功、无 `<summaries>`、`<recent>` 仍在、日志记录降级。
  - `T-API-10`：`TestChatHistory_ManualCompactEndpointAndNextGap` PASS — `POST /api/conversations/:id/compact` 200、响应 compaction.id/tokens 正常且非 `nothing_to_compact`、DB 新增行基于旧 checkpoint 合并（update 指令、带增量消息、不重发旧 raw）；再次调用 `nothing_to_compact`；下一轮断档 chat 立即走新 checkpoint + 当前轮，当前 user 无 recent/summary。
  - `T-API-11`：`TestChatHistory_OverflowInterface` PASS — 有 checkpoint 断档首条：Chat 首次 400 overflow → ChatSync 摘要（不含当前轮）→ 重载新 checkpoint → 重试 Chat 成功（2 次 Chat / 1 次 ChatSync / 新增 compaction 行 through=中间 assistant / 200 SSE 无 error）；无 compaction 断档首条不恢复、不写行、1 次 Chat、0 次 ChatSync、200 SSE `error` 帧无 `done`。
- 失败与修复记录：
  - L2 初版用 `:memory:` SQLite 时偶发 `no such table`：handler 返回后 `runCtx` 取消，后台 `Touch` 查询被取消使 database/sql 丢弃连接，`:memory:` 重开得到空库 → 改为 `t.TempDir()` 临时文件 SQLite + `_busy_timeout=5000` + `SetMaxOpenConns(1)`，连续 8 次全量重跑稳定。
  - 评审第 1 轮 P2（初始 `CompactionCheckpoint=true` 时断言置位为空断言）→ 移除空断言并新增初始 `false` + `SkipHistory=false` 重载置位用例 `c8174354`。

### 9.3 L3 / L4

- **L3**：`bash scripts/api-test-history-fallback.sh` → **PASS=24 / FAIL=0**。独立临时配置（`APP_ENV=historysmoke` + `XHAN_CONF_DIR`、临时 SQLite、端口 18083、`disable_background_tasks=true`、`compaction.keep_tokens=20`），本地 mock LLM/Embedding（流式 SSE / 非流式 JSON 7 段摘要 / `/api/v3/embeddings/multimodal`），真实注册/登录后停服种 A/B/C 三条会话再重启验证：
  - A（无 compaction 断档 + 存量摘要）：200 SSE（meta/message/done，无 error）；mock 请求当前 user 含 `<summaries>`「SMOKE-A 存量导航摘要」→ `<recent>` 且无旧 session 历史；连续追问第二轮原字节重放第一轮冻结 XML、无 fresh 重复注入、`window_size=2`；`conversation_summaries` 1→1、`conversation_compactions` 0。
  - B（有合法 compaction 断档 + 存量摘要）：历史含 checkpoint + tail（旧问题2/旧回答2）+ through 后（旧问题3），不含旧摘要/压缩前消息；当前 user 无 recent/summary；`window_size=1`、`session_start=self`；compaction/summary 行数不变。
  - C（无 compaction 手动压缩）：HTTP 200 且 `.data.status=ok` 非 `nothing_to_compact`；DB `conversation_compactions` +1 行（manual，7 段摘要生效）；压缩后断档 chat 走新 checkpoint、「SMOKE-MOCK-COMPACT-SUMMARY」在 checkpoint 中、当前 user 无 recent/summary、`window_size=1`；`conversation_summaries` 未新增。
  - 脚本 `trap cleanup` 已杀 mock/server 进程并删除临时配置/二进制/DB/请求日志；日志无 panic/compaction 失败。
- **L4 真机 smoke（真实 LLM/Embedding + 隔离 `APP_ENV=l4` 临时配置/SQLite 端口 18084，`.env` 真实 key 仅通过环境变量注入不落盘）**：**PASS=14 / FAIL=0**，临时环境已清理。
  - 隔离用户注册/登录 + 种 3 条老会话（A 无 compaction+存量摘要；B 无 compaction 无摘要；C 无 compaction 待手动压缩；旧消息均 >30m 前）。
  - L4-A：200 SSE；真实 LLM 回复「大唐、中兴、华为。……」（接上旧话题）；异步 `request_json` 当前 user XML 顺序 `<summaries>` → `<recent>`，摘要含「西安射频测试 / 大唐 / 中兴 / 华为」；新 user `extra.window_size=1`、`session_start_msg_id=self`、`envelope_v=1`、无 `resource_inject`；`messages.xml_context` 含两块。
  - L4-B：200 SSE；回复「周末去成都玩三天，预算 3000 元，住春熙路附近。」；`request_json` 当前 user 含 `<recent>`、无 `<summaries>`；extras 正常。
  - L4-C：`POST /api/conversations/l4-c/compact` 200，`compaction.id/tokens` 正常，DB 新增 manual 行且 7 个必需 heading 齐全；压缩后断档 chat 200 SSE，`request_json` 历史为 `<conversation-checkpoint>`（含旧计划摘要）+ 当前 user、当前 user 无 recent/summary，回复「第一步是整理需求清单。」（接上旧计划）；extras 正确。
  - 存量摘要只读：`conversation_summaries` 始终 1 条 active 未变；服务日志无 panic / `[compaction] failed` / `[post_chat_group]` error；未触碰 prod 本地 SQLite。
  - 事故样本会话 `3c5bc52f-f94d-4648-b71a-cab84e184677`：隔离环境为全新临时 SQLite，不含该样本（未读取 prod 本地库），按 test-plan 条件步骤记为 **N/A（隔离库无此会话；已用种子会话 A 覆盖等价场景）**。

### 9.4 未验项与风险

- 事故样本会话未在真实历史库上重放（隔离库无该会话且不碰 prod 本地库）；等价旧会话断档 + 存量摘要场景由 L2/L3/L4-A 覆盖。
- L4 为单次真实 LLM 采样，具体回复措辞可能随模型波动；断言只钉「能接上旧话题的关键词」及 `request_json`/DB 事实；不保证未来模型版本措辞一致。
- 存量摘要缺失/滞后任意多轮、仅约 300 字导航级（设计已知限制，见 design §5.14/§5.15）；本次只读、不恢复写入，无摘要时仅 `<recent>` 兜底。
- 核心改动函数与改动行覆盖率均 ≥90%（改动行 100%）；`chat` 等大函数整函数覆盖率含未改动旧分支（见 §9.1 说明）；前端/Swift 无改动，未跑 `make ci-frontend` / `swift test`。
- 评审 P3（`test-plan.md` 头部状态与 §9 待填不一致）已由本次 §9 回填与状态同步消除；代码评审记录见 `docs/code-review/compaction-history-fallback/2026-12-20.md`。

---

## 10. 评审记录

### 第 1 轮（reviewer 子智能体，2026-12-20）：VERDICT: MINOR

无 P0/P1；5 个 P2、16 个 P3，均已修订：

- **P2**：L3 mock 只返回流式 SSE + 固定向量，手动压缩 `ChatSync` 走非流式 JSON，embedding 实际路径 `/api/v3/embeddings/multimodal` 响应形状为 `{"data":{"embedding":[...]}}` → §3.3/§6 改为 mock 按 `stream` 分支并补齐 embedding 路径/形状。
- **P2**：T-SUM-01 门控误写 `&& IsNewSession` → 改为独立 `!CompactionCheckpoint && SkipHistory`，补 `SkipHistory=true, IsNewSession=false` 仍注入存量摘要（recent 不 fresh 注入）用例。
- **P2**：T-API-01 把 system 当成 `Messages` 一条 → 改为 `ChatRequest.SystemPrompt` 非空、`Tools` 非空、`len(Messages)==1`（仅当前 user）。
- **P2**：T-API-05 未钉住「compaction 优先时不查 recent」→ 加 query spy 强制断言 `ListRecentRounds` 调用 0 次（注入错误仍 200 SSE 成功）且 `GetLatest` 调用 0 次。
- **P2**：L4 要检查 `messages.request_json` 但 `llm.debug_persist_json` 默认 false 且异步落库 → 临时配置开 `llm.debug_persist_json: true` 并轮询 assistant 行等 flush（或日志/调试接口取证）。
- **P3**：改动行覆盖率补可复现算法（`git diff -U0` 行号 ∩ cover block + 未跟踪新文件规则）并注明 L2 计入 controller 覆盖；L2 改优先 `httptest.NewServer` 避免 Recorder `SetWriteDeadline` 日志噪声；补 PromptBuilder 非 nil、Embedder/ContextRetriever 不半接线、SQLite 单连接/busy_timeout、GORM `After("gorm:query")` 计数/定向错误注入（勿按未构建 SQL 或宽泛匹配 `messages` 表）、L2 测试函数 `TestChatHistory...` 前缀；T-HIST-03 补 worker+合法 compaction；T-SUM-03 强制 query spy；T-COMP-04 补旧 session prev + 跨断档高 TokensAfter；T-OVF-03 函数名改 `degradeMainRetryMessages`；保留 `sticky_resource_zone_test.go::TestResourceLayout_ProfileInSystemPromptSummaryRetired` 不变；T-API-10 去掉不存在的 `parent` 字段断言并说明 `CompactionKeepTokens`/`nothing_to_compact`；T-API-11 补种子/三段 mock 队列/无 compaction 200 SSE error 帧；L3 用独立临时配置、`APP_ENV` 明确、停服→sqlite3 种子→重启、不 `source .env` 用占位 key；L4 补事故会话先查 `conversation_summaries`；§8 命令补 `TZ=UTC PATH="$(go env GOROOT)/bin:$PATH"` 前缀。
- 同时按用户要求写明「全部测试由 agent 执行、用户不插手」，HTML 清单仅作进度与证据展示并由 agent 回填。

### 第 2 轮（reviewer 子智能体，2026-12-20 复审）：VERDICT: MINOR

无 P0/P1；1 个 P2、5 个 P3，均已修订：

- **P2**：L3/L4 临时配置未调小 `compaction.keep_tokens`（base 默认 15000），短种子手动压缩会 `nothing_to_compact` → `config.historysmoke.yaml` / `config.l4.yaml` 加 `compaction.keep_tokens: 20`；L3 会话 C 断言 HTTP 200 含 compaction.id/tokens 非 `nothing_to_compact` 且 DB 新增行；L4 同步断言新增行。
- **P3**：错误契约统一写成 500 JSON 与 T-API-11 的 200 SSE `error` 帧冲突 → §3.2 区分「前置校验/加载错误 500 JSON」与「运行期 overflow 200 SSE error 帧」。
- **P3**：T-API-11 在 HTTP 层断言 `req.CompactionCheckpoint=true` 无法观测 → 删除该断言（仅 L1 T-OVF-02 覆盖），L2 只断言新 compaction 行、重试次数与 SSE 结果。
- **P3**：L3 `XHAN_CONF_DIR` 未写同时设置 `APP_ENV=historysmoke`（漏设会读 base 的 MySQL 配置）→ §3.3/§6 明确两项一起 export 或统一唯一 `APP_ENV` 方案。
- **P3**：L3 用例 3 / L4 第 3 步「下一轮断档」实际间隔 ≤30m → L3 改为会话 A/B/C 独立种子（C 种子 >30m 前，手动压缩不改 `created_at`，随后自然 `SkipHistory=true`，断言 `window_size=1`）；L4 每步独立种子或停服改 `created_at` / 另起断档老会话。
- **P3**：L4 未写加载 `server/.env` 真实 key 的动作 → §3.3/§7 明确在 `server/` 下 `set -a; . ./.env; set +a` 后检查关键 key 非空，临时配置只写占位符。

### 第 3 轮（reviewer 子智能体，2026-12-20 最终确认）：VERDICT: PASS

复核第 2 轮修订后回报「未发现问题」，测试计划评审通过，无遗留问题。
