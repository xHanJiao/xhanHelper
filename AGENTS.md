# xhanHelper — 个人 AI Agent 助手

以聊天为主要交互方式的个人 AI Agent：Go 单体后端 + Vue 3 前端 + Swift 客户端（macOS/iOS）。
用户用自然语言对话，Agent 自主判断意图、调用工具（记账/笔记/文档/检索/提醒/子任务等）完成任务。
具备向量记忆检索、通用 worker 子任务（重上下文工具按组隔离）、自定义智能体、后台后处理流水线（摘要/画像/事件拼装/无痕销毁），以及 HTML 产物、文档批注、语音等能力。

## 技术栈

| 层 | 技术 |
|----|------|
| 后端 | Go **1.26**、Gin、GORM、MySQL（dev/prod 云端）、SQLite（**local 本地版 + test**） |
| AI | provider: `deepseek` / `ark` / `doubao`（`claude` 为 stub）；DeepSeek 原生 function calling；Ark Embedding |
| 前端 | Vue 3 + Naive UI + Pinia + Vue Router + Chart.js + markdown-it + Vite（`front-end/`）。无 Tailwind，样式用 CSS 变量 + Naive token |
| 客户端 | Swift + SwiftUI，macOS 26.3 / iOS 26.0；`Shared/` 同时编进两个 target |
| 通信 | SSE（流式对话）+ HTTP REST。云端前端由 **nginx 独立托管**；本地版由 `client/xHelper/scripts/bundle-backend.sh` 把前端内嵌进 Go（`internal/web`） |
| 向量 | Ark Embedding API + 内存向量存储（余弦相似度 + 时间衰减） |

## 目录结构

```
xhanHelper/
├── AGENTS.md
├── server/                             # Go 后端
│   ├── cmd/                            # xhan-helper（主服务）+ 维护/一次性脚本（entity-gc、profile-rebuild 等，见各自 -h）
│   ├── conf/                           # config.yaml（base）+ config.{dev,local,local.dev,prod,test}.yaml
│   ├── scripts/                        # api-test.sh、client-tool-e2e.sh、control/dump 脚本
│   ├── Makefile
│   └── internal/
│       ├── config/      # YAML 加载 + APP_ENV 覆盖合并 + ${VAR} 展开 + 校验
│       ├── model/       # GORM 结构体 + 常量（只放结构体，不写 DB 操作）
│       ├── service/     # DB Repo 层（每个模型一个 *_repo.go）
│       ├── proactive/   # 主动任务调度纯逻辑（cron/occurrence 时间计算）
│       ├── controller/  # Gin handler + 路由（router.go 为主，另有 admin_extra/cost/llm_io/subagent 分组注册器）
│       ├── middleware/   # Bearer + HttpOnly Cookie 认证 + 请求日志
│       ├── logging/     # zap 默认 logger（L()/S()/Init，LOG_LEVEL）+ GORM logger 适配 + logtest 捕获助手
│       ├── agent/       # 核心：orchestrator、两套 ReAct 循环、后台 worker、检索源、prompt 构建
│       │   ├── pipeline/       # 预处理管线（短输入检测）
│       │   ├── promptbuilder/  # System Prompt 分层构建
│       │   ├── ctxflow/        # 上下文检索 + XML 格式化
│       │   └── retrieval/      # ContextSource 实现（memory/note/history/summary/event…）
│       ├── llm/         # LLM 抽象层（deepseek/ark/doubao/claude + embedding + files 图床）
│       ├── llmcost/     # 成本中心：Recorder（DBRecorder 落库为事实源）+ CostTracker 装饰器 + I/O 审计
│       ├── tool/        # 工具接口 + Registry + 内置工具
│       ├── app/         # 基础设施装配层（InitDB/InitRepos/InitInfra/InitLLM + 跨包接口）
│       ├── appinit/     # 初始化编排 + Serve（HTTP 启动/优雅关闭）
│       ├── imagegen/    # 生图 Provider 隔离层（方舟 Seedream：HTTP/尺寸映射/错误翻译）
│       ├── profilefield/# 用户画像白名单字段定义（字段即代码，人工放行）
│       ├── monitor/     # 监控看板 + Admin 中间件 + 快照注册
│       ├── backup/      # 本地数据备份（仅 local）
│       ├── voice/       # 豆包 ASR / TTS
│       ├── tips/        # 客户端小贴士目录（内嵌 tips.json + 校验；GET /api/tips）
│       ├── web/         # 内嵌 front-end/dist（本地版）
│       ├── entitygc/            # 维护工具库
│       ├── testutil/            # L4 MySQL 测试公共守卫（OpenL4MySQL；白名单库校验）
│       ├── async/ idgen/ util/ view/
├── front-end/                          # Vue 3
│   └── src/{views,components,layouts,composables,stores,api,router,utils,assets}
├── client/xHelper/
│   ├── xHelper/                        # iOS target
│   │   ├── App.swift                   # iOS @main
│   │   └── Shared/{Views,Services,ViewModels,Tools,Models,MCP,Extensions,LocalArtifacts,Utils}/  # 两 target 共用
│   ├── xHelperMac/{App.swift,SettingsStyle.swift,ShortcutGuideView.swift,CEF/} # macOS @main + 风格
│   ├── CEF/                            # CEF helper 模板/入口
│   ├── CEF_VERSION / CEF_VARIANT / CEF_CODECS_SHA256  # 版本三件套
│   ├── third_party/sqlite/3.54.0/      # vendored SQLite amalgamation（macOS target 编入，含 FTS5）
│   ├── Package.swift + Tests/          # 纯逻辑文件的 SwiftPM 单测入口（swift test）；Tests/{FakeMCP,MCPCoreTests}/ 为 MCP 夹具与单测
│   └── ../packages/                    # vendored ELK / Mermaid 包（勿改）
├── docs/                               # design/ agents/ bugs/ code-review/ front-end/ learning/ research/ security/ stats/ todo/
└── .opencode/ .claude/                 # 本地 agent 工作区（已 gitignore，非项目代码）
```

## 架构：一次聊天的链路

```
POST /api/chat
 → middleware/auth.go              Bearer 优先 + HttpOnly Cookie 兜底 → user_id（注入 ctx；Cookie 写请求校验同源 Origin）
 → controller/chat.go              解析参数、经共享 history_loader 载入历史（合法 compaction → checkpoint + 后续消息）、plan 模式提示、注册 chat stop channel
 → agent/pipeline                  ShortInputCheckStep（短输入跳检索）
 → agent/orchestrator.go::Run      embed「原始消息」→ promptbuilder.Build → ctxflow.Retrieve
 → agent/promptbuilder             分层拼静态 system prompt（行为准则 / 角色定义 / 主循环工具定义 / 工具规则；「工具使用」段含用户启用 worker 角色清单；plan/work 同一份字节）
 → agent/ctxflow                   各 ContextSource 并发检索 → 格式化为 XMLContext，注入「当前 user 消息」（profile/events 经 PromptBuilder 资源前缀进 system prompt）
 → llm.Chat（流式）                主聊天只走原生 function calling（文本一律按 markdown 原文，不再解析文本 JSON）；上下文超限时同步 compaction 后重试一次
 → 工具执行                        服务端工具并发（tool_max_concurrency）、客户端工具串行
 → 消息落库 + view.WriteSSE        断开连接不终止执行（runCtx 独立于 Request.Context）
```

硬约束：**进入请求体的动态内容必须字节稳定**（工具定义按工具名排序），否则破坏 DeepSeek 前缀缓存。
检索上下文等动态内容注入当前 user 消息；profile/events 资源快照经 PromptBuilder 资源前缀注入 system prompt（跨轮字节稳定）。

## 两套 ReAct 循环（改循环前先确认改的是哪一套）

| 循环 | 文件 | 调用方式 | 用在哪 |
|------|------|----------|--------|
| 主编排循环 | `agent/orchestrator.go` | 流式 `Chat`，原生 FC 优先，最终轮强制收敛 | `POST /api/chat` 用户主对话 |
| `MiniReAct` | `agent/mini_react.go` | `ChatSync` + 原生 FC，结果以 `role=tool` 回填，主循环耗尽后强制收敛轮 | 后台 worker 与 `task` 的 worker 子任务，事件前缀 `mini_react:*` |

## 上下文治理（工具投影 / compaction / 资源区 sticky）

- **工具结果投影**：工具执行结果经 `tool.Projector` 投影（`tool_projection.default_max_chars` 默认 10000）；整条超阈值且无专用规则时原文存 `raw_contents`（`RawContent` 快照，按 `user_id` 归属），结果返回 `raw_id` 指针。`web` 工具按 `web_tools.max_content_chars`（2500）/ `search_max_chars`（3500）/ `search_summary_max_chars`（500）投影，超出部分同样存 `raw_contents`。worker 用 `raw_content.read` 按字符偏移分页读回（默认 4000 / 上限 8000）。`raw_contents` TTL 跟随 `archive.after_days`（<=0 回退 14 天），清理由 `raw_contents.purge_after_hours` / `cleanup_interval_hours` / `cleanup_batch_rows` 控制；无痕/物理删除会话时按 `ref_type/ref_id` 硬删。
- **会话压缩 compaction**：`ConversationCompaction`（`conversation_compactions`，只存成功行，原 messages 不删不改）。每轮结束按 `compaction.threshold_tokens`（默认 150000）后台自动压缩，尾段保留 `keep_tokens`（默认 15000），摘要输出上限 `max_output_tokens`（默认 32000）；自动失败写入 per-conv 10 分钟冷却（手动/overflow 不受限）。自动/手动/overflow 的 `prev` 取最近 5 条内最新 `through_msg_id` 物理存在的合法行；首次压缩 `resource_extra` 从会话起点扫描；高 `TokensAfter` 时按 `(prev.through, through]` 新增可渲染消息估算 tokens，达到 `max(keep_tokens, autoThreshold/4)` 才继续自动压缩。主请求遇上下文超限时同步压缩当前轮之前的历史并重试一次（已加载 checkpoint 时 `SkipHistory` 路径也允许恢复）；`POST /api/conversations/:id/compact` 手动同步压缩。历史由共享 `history_loader` 加载：会话级存在最新合法 compaction（`through_msg_id` 物理存在，最近 5 条内跳过损坏行）→ `<conversation-checkpoint>`（摘要 + 尾段保留消息）+ through 之后新消息，不受 `session_start_msg_id` / `SkipHistory` / 30 分钟断档约束；否则完整回落旧窗口逻辑（`computeWindowSize` + `window_size` 扩张 + `SkipHistory`，worker 全量正常消息）。摘要输入只总结实际对话（当前 user 归一化 `[时间] 原文`，不抄注入资料），自动/手动/overflow 口径一致。
- **存量摘要兜底 / 资源区**：`ConversationSummary` 已停写（`SummaryWorker` 不注册），只在无 compaction 断档新 session 首条消息的当前 user 顶层 XML 注入存量最新 1 条 active `<summaries>`（不限时间、只读，有 checkpoint 或连续会话不查询不注入；空白跳过、查询失败日志降级）；同场景注入 `<recent>`（最近 3 轮原文，单条默认 2000 字截断，`chat.recent_max_chars` 可配、`<0` 不裁剪）。两者随 `envelope_v=1` 冻结重放，不写 `resource_inject`，不按 `resource_zone.enabled` 门控。profile/events 资源快照由 PromptBuilder 资源前缀注入；`budget_profile` / `budget_summary` / `quota_summary` 已删除。
- **人物卡注入**：`resource_inject` 新增 `kind=person`（小资源区 `<resource_zone>` 的 `- p:` 紧凑行，歧义候选带 `ambiguous_via`），压缩时合并进 checkpoint `resource_extra.people` → system `<people>` 块；system 资源前缀 `<profile>` 后常驻 `<core_relations>`（`is_core=1` active 卡上限 12 行，每轮 fresh 不进 checkpoint）。注入预算/条数/摘要上限由 `person.*` 配置控制；无痕会话允许读注入、拒绝写入，普通会话转无痕销毁时按 `person_facts.source_conv_id` 硬删并 best-effort 重算受影响卡摘要。详见 `docs/design/people-entity/design.md`。
- **plan/work 缓存一致**：plan 与 work 共用同一份 system prompt 与请求体 `tools` 定义字节，模式提示由 `ModeNotice` 注入当前 user 消息；plan 只读限制全部收在执行层（执行级白名单 + Registry 只读校验 + 客户端 `planAllowsClientTool`），plan 不可直连重内容工具（只在 worker 中）。
- **worker 成本控制**：`subagent.explore_max_iterations=20` / `explore_timeout_seconds=600`（硬上限 `max_iterations_limit=40` / `timeout_seconds_limit=1800`；`task.run` 可选 `max_iterations`/`timeout_seconds` 覆盖，优先级 task 显式 > 角色默认 > 全局默认，超限报错）/ `compaction_threshold_tokens=50000`（仅 worker 带 `task_id` 续跑前同步压缩阈值）/ `reasoning_effort=low`（`none|low|high|max`，`none` 关闭思考；通用 worker 请求带映射后的 `thinking`/`reasoning_effort`，角色 worker 用角色配置、空则 low 且不继承全局；主循环不读取该配置、保持不传）；worker 完成后不再自动压缩，仅续跑前同步压缩（`maybeCompactWorkerResumeHistory`）；续跑等锁 + 同步压缩计入 worker 总预算，同步压缩与后台自动压缩抢锁后复查失败冷却。`task` 描述要求多来源调研拆小 task，`task_id` 仅同一交付物续改 / 上次超时未完成时复用；续跑沿用子会话预算快照（不能在续跑时改预算）。worker `content` 组纯联网/检索调研只读：不主动建文档/HTML/灵阅页，只有 brief 明确要求才创建（`docs/bugs/103-worker-research-auto-document.md`）；`task` 描述与静态提示词同口径。

## 主动任务（proactive）与主动发现（reflection）

- 主动任务（`docs/design/proactive/`）：主循环 `proactive` 工具管理任务（写操作走确认条；未声明 `supports_tool_confirm` 的客户端直接 denied）；隐藏 worker 按任务 grant 冻结工具面执行，投递落 `proactive_deliveries`，通知点击才懒创建会话；权限拒绝/重试/失败均有 run 记录，不静默。
- 主动发现（`docs/design/proactive-reflection/`）：Mac 设置页 opt-in 开关（默认关，仅 macOS）；客户端 `ProactiveClientService` 统计连续活跃 ≥30 分钟（`ProactiveCore` 纯逻辑，锁屏/睡眠/idle 重置）→ `POST /api/proactive/reflection/eligible` → 服务端策略门（无并发、距上次 ≥4h、每日 ≤2 次评估/≤2 条投递）建隐藏 reflection run（`SystemKey=reflection:<userID>`、`trigger=reflection`）；固定只读工具面（base + web + unified_search + 隐藏 `proactive_history` + 浏览器只读 11 函数 + 隐藏 `research` + `proactive_finish` reflection 变体），无新增表。
- 内容门槛：`proactive_finish(done)` 必须有非空 summary + ≥1 条 http/https 来源；`need_user(kind=info)` 必须带 `follow_up.event_id`（本人未删事件；活跃 ≤7 天普通可问，7–30 天需 `importance=high` + 非空 `importance_reason`，>30 天不问；同一事件仅一次 `RefKey=follow_up:<event_id>`，唯一索引冲突降级 silent）；无新增价值必须 silent（不投递不通知）。禁用时暂停隐藏任务、取消 pending run、dismiss 未打开 reflection 投递，运行中收尾转 silent。
- 并发/兼容：锁序统一 task→run（Claim/Requeue/ScheduleRetry/Finalize/ExpireRuns）；旧客户端未带 `X-Client-Capabilities: reflection_v1` 看不到/不认领 reflection run，新客户端按 `hello.origin` 派生 owner 前缀并清理后台标签；`OpenDeliveries` 按 run 快照 origin 判 reflection 标题；不升 `APIVersion`。
- 待查看出口：客户端 `ProactivePendingCenter` 把每轮 `pending-deliveries` 映射为通用 `InAppNotice`，由 `InAppNoticeCenter` / `InAppNoticeDeck` 在整窗顶部水平居中展示（淡蓝霜面；一投递一卡、纵向叠卡最多 3 层、点卡背展开全部、15s 自动收起、展开暂停消失且 8s 自动收回）；常驻入口在右栏首页问候行首位（有 pending 时替代「备忘」显示「待查看 N」；点击只重新弹出并展开卡片列表，不跳会话，点卡片正文才走与系统通知共用的 open 链路，打开前退出右栏 PiP）；手动点卡片 X 调 `POST /api/proactive/deliveries/dismiss` 把本人 pending 置 `dismissed`（待查看计数/列表/重启后都不再出现，自动收起不算手动 dismiss）；首页统计行只显示待查看/备忘 + 本月支出（不显示图片）；通知权限被拒不会静默丢投递，设置页显示「系统通知」状态并提供去系统设置入口（`docs/bugs/105-proactive-delivery-silent-without-notification-permission.md`）。

## 数据模型（`server/internal/model/`，按域分组）

- 认证：`User`、`UserToken`
- 对话：`Conversation`（含 parent_id 子会话、mode `work|plan`、`is_ephemeral` 无痕列、`extra.worker_tools` 已启用工具组、`extra.worker_role` / `worker_role_snapshot` / `worker_budget` 子会话角色与预算快照，续跑只读快照）、`Message`（reasoning_content / tool_calls_json / request_json / response_json / image_cards_json / Embedding / Status）、`ConversationSummary`、`ConversationCompaction`（compaction 成功行：摘要 / 尾段保留 / through 边界 / trigger_mode `auto|manual` / tokens / model）、`ConversationPlan` + `PlanStep`、`ContentVersion`、`Artifact`、`MessageShare`、`DocumentShare`
- 内容：`Bill`、`Note`（写路径已退役）、`Document`、`DocumentAnnotation` + `DocumentAnnotationReply`、`ImageRef`（图片被作品引用，免 TTL）、`Reminder`、`Agent`
- 用户层：`UserMemory`、`UserProfile`、`UserProfileFact`、`ProfileRewriteState`、`UserPrompt`、`ImageAsset`、`WorkerRole`（`worker_roles` 表，按用户隔离；新用户事务/启动 seed 内置 `researcher` / `ledger_keeper` / `doc_builder` / `bookkeeping_review`；LLM 通过 `worker_role` 工具维护）
- 事件：`Event`（event-threads）
- 人物：`Person`（status `active/merged/forgotten`、`is_core`）、`PersonFact`（含 `source_conv_id`）、`PersonTopic`、`PersonBuildRun`
- 主动任务：`ProactiveTask`（`Origin`/`TriggerKind`/`SystemKey`；隐藏 reflection 任务 `origin=reflection` / `trigger_kind=client_active`）、`ProactiveRun`（状态含 `silent`，`trigger=reflection`）、`ProactiveDelivery`（`RefKey` nullable + `(user_id, ref_key)` 唯一索引、`(user_id, created_at)` 索引）
- 向量：`Embedding`、`EmbeddingChunk`、`ConceptEmbedding`
- 基建：`SearchUsage`、`LlmCostDetail`、`LlmModelPrice`、`LLMCallIO`、`DelayedTask`、`RawContent`（`raw_contents` 工具结果完整原文快照，含 untrusted / 泛型 ref / 软删）

## LLM 调用

- 接口 `llm/adapter.go`：`Chat`（流式）、`ChatSync`、`ChatWithRawJSON`、`BuildSystemPrompt`、`ModelName`
- 双模型：Flash（日常）+ strong_model Pro（深度推理/思考模式）；`llm_bg` 供后台任务复用（为空则回退主 LLM）
- **服务端是 LLM 参数的唯一事实来源**：`/api/chat` 请求体里的 `temperature` / `max_tokens` / `thinking` 会被解析但**有意不传进 `RunRequest`**（`controller/chat.go`），一律用服务端配置默认。客户端 UI 上那几个旋钮当前不生效 —— 这是设计，不是 bug，别去"修"
- 同理：主聊天链路**没有 `finish_reason == "length"` 处理**，`max_tokens` 触顶是静默硬截断。要限制回答长度请用 prompt（如 `brief_answer` 注入 system prompt 的输出约束），不要靠调 `max_tokens`。唯一例外是 compaction 摘要校验：`finish_reason=length/max_tokens` 直接判失败不 nudge（输出上限 `compaction.max_output_tokens` 默认 32000）
- 主请求遇 provider 上下文超限（`llm/overflow.go`）时同步压缩当前轮之前的历史（当前轮不进摘要）后重试一次（`recoverMainOverflow`）
- 装饰器链：`llmcost.CostTracker`（token 记账，`sub_category` 含 `compaction` 归 `main_chat` 类）+ `IOAuditWrapper`（ChatSync I/O 审计，保留 7 天）
- 主聊天工具调用只走**原生 function calling**（工具定义内置在请求体 `tools`，读 `msg.ToolCalls`）。从前的 prompt engineering 路径（工具定义注入 system prompt → 解析文本 JSON）已彻底移除（`ParseLLMResponse` / `Registry.GeneratePrompt` / `ReactLoop` 于 2026-11-15 删除）

### SSE 事件（`controller/chat.go` 分发）

`message`（由内部 `text_delta` 改名，payload `{"delta":"..."}`）、`thought` / `thought_delta` / `thought_done`、
`status`、`tool_call` / `tool_result`、`image_card`（生图逐张）、`plan` / `plan_node_start` / `plan_node_done` / `plan_done`、
`verify`、`subagent`、`client_tool_call`、`reminders_changed`、`meta`（首帧/续传：turn_id + conversation_id）、`done`、`error`。

前端只消费其中一部分；`subagent` / `client_tool_call` / `reminders_changed` 仅 Swift 客户端处理。

## Tool 系统

```go
type Tool interface {
    Name() string
    Description() string
    Functions() []FuncSchema
    Execute(ec *ExecuteContext, funcName string, args json.RawMessage) *Result
    ReadOnlyFuncs() map[string]bool   // plan 模式只读白名单；nil = 全可写
}
```

所有注册工具（含 hidden）必须实现 `CatalogProvider`（工具短描述 + 高频函数 + `Groups` 声明 worker 工具组归属）；worker 组 server 成员由 registry 自动推导（组元数据 `workerGroupMeta` 持有 Label/RequiresClient/ClientWhitelist/ClientTools/ServerFuncWhitelist，不再维护第二份 `serverTools` 表）；组级 `ServerFuncWhitelist` 为 fail-closed 白名单（`bookkeeping` 组只放 7 个只读函数，写账单仅主循环）。
`Registry` 在启动时强制校验：`ValidateNativeFC`（函数名禁 `__`）、`ValidateReadOnlyFuncs`（声明必须与 `Functions()` 一致）、`ValidateCatalog`（实现 CatalogProvider）与组/Groups 校验，统一走 `ValidateAll`（`InitTools` 末尾与 `InitAgents` 注册完晚注册的 `task` 后、启动后台 goroutine 前各调一次）——违规直接 panic。

**主循环固定工具集 + worker 工具组**：主循环请求体只下发固定小工具集（`task`、`datetime`/`calculator`、`bookkeeping`、`reminder`、`record_memory`、`record_person`、`person`、`plan`、`image_gen`、`agent`、`proactive`、`worker_role`、`raw_content`，加上客户端 `fs` 只读三函数、`shell.run`、`browser.list_tabs`）；plan/work 共用同一份定义字节（plan 只读限制在执行层）。重上下文工具收进 `task` 的 6 个工具组（content / retrieval / files / browser / bookkeeping（只读）/ mcp（Mac 客户端 MCP 元工具）；旧会话持久化的 `logs` 组会被过滤），通用 worker 运行中用组级 `expose_tools` 按需启用，已启用组持久化在 `ConversationExtra.WorkerTools`（同一 `task_id` 只增不减）；角色 worker 工具面/白名单由角色快照固定、不下发 `expose_tools`。主循环 system prompt 的能力目录由 registry 生成（组 + 工具名 + `ShortDesc`，组内 client 先于 server、按字典序，`web` 跨组去重），工具能力变更只改工具自己的 `Catalog()`，不在 prompt/task 描述里维护第二份清单。主循环执行层还有白名单，拒绝 document/html/web/检索/fs 写/browser 的越权调用。

| 工具 | 说明 |
|------|------|
| `bookkeeping` | 记账增改删查 + 分类/月度统计 + 分类/owner 选项；worker 组仅暴露 7 个只读函数（写账单仅主循环） |
| `datetime` / `calculator` | 当前时间 / 安全表达式求值 |
| `record_memory` | 记录长期记忆（决定/结论/洞察/偏好/状态/关系），一条一个 topic；日常流水走 `document` |
| `person` | 只读人物卡查询：`search`/`get`/`facts`（按名字/别名/关系子串搜索，`facts` 游标分页）；plan/批注自动只读暴露，worker 不给 |
| `record_person` | 主循环写入口：记录/纠正/忘掉人物卡（关系/别名/称谓/原话事实），决策循环自动 create/update/merge/forget，写后不确认；写成功结果补 `relation/circle/is_core`（不含 summary）；无痕会话隐藏拒写 |
| `document` | Markdown 文档 CRUD + 标签 + 窗口读（`char_offset`/`char_limit`，大文档回 outline，标题/正文有长度上限）+ 查看/回复用户划线批注；无版本/回滚 |
| `image` | 浏览/搜索用户上传的图片（含描述），给文档或 HTML 页面配图 |
| `image_gen` | 生图/图生图：`generate_image` 文生图；`edit_image` 基于用户已有图片改图/多图融合（先调 `image` 拿 id）；默认 1K；仅 `image_gen.enabled` 且 key 可用时注册，每日额度 `image_gen.daily_limit` |
| `html` | 灵阅：生成/改/读/删右栏可打开的 HTML 页面（改版走 nid/hash + patch：文字/图片/内层/整块/插入/删除/样式，不重传整页），每页 1–5 个标签 |
| `event` | 事件管理：查事件全文、关注、改名、删除、合并重复事件 |
| `agent` | 自定义智能体管理 + 会话绑定 |
| `worker_role` | 用户级 worker 角色管理：`list_roles`/`get_role`/`create_role`/`update_role`/`delete_role` + 只读 `inspect_tools`（按组/工具查看函数 summary 或 full schema）；plan 只放行只读函数；角色模型固定 Flash，仅 `reasoning_effort` 与预算可配，`role` 与 `task.tools` 互斥 |
| `unified_search` | **统一检索入口**：语义/关键词搜索，覆盖 memory / note / summary / event / history 五域 |
| `message_search` | 历史消息按时间范围 / ID / 数量精确查（语义检索走 `unified_search`） |
| `get_summary` | 对话摘要按时间 / ID 查 |
| `reminder` | 待办提醒创建/查询/取消/提及标记 |
| `plan` | 会话执行计划（todo）管理 |
| `task` | 通用 / 角色 worker 子任务：6 个工具组（content/retrieval/files/browser/bookkeeping 只读/mcp 客户端 MCP 元工具）+ 结构化 brief（objective/constraints/known_context/must_return/tools/task_id）+ 可选 `role`（与 `tools` 互斥）/`max_iterations`/`timeout_seconds`；角色与预算解析后写入子会话快照（续跑只读快照）；多来源调研要求拆小 task，`task_id` 仅同一交付物续改 / 上次超时未完成时复用；结果固定 `<worker_result>` envelope（≤4k，完整内容留在子会话）；旧类型别名 `web_explore`/`file_explore`/`file_edit`/`user_context` 保留 |
| `raw_content` | 按 `raw_id` 分页读取 `raw_contents` 完整原文快照（`read`，默认 4000 / 上限 8000 字符）；主循环只读可用 + worker 基础工具 |
| `web` | 联网：`search`（搜索网页，支持 site:/after:/lang: 等语法）+ `fetch`（抓取网页正文，Markdown）。worker content 组；`web_tools.enabled` 控制，每日额度 `web_tools.daily_limit`；正文/结果按 `max_content_chars`/`search_max_chars` 投影，超出存 `raw_contents` |
| `profile` | 画像稳定层只读查询。**HideTool，仅 worker retrieval 组可见**（画像已每轮注入主循环） |
| `proactive` | 主动任务管理（仅主循环）：`capabilities`/`list_tasks`/`get_task`/`create_task`/`update_task` + 删除/暂停/恢复/立即运行/运行历史；创建/修改/删除走调用前确认条（未声明确认能力直接拒绝）；隐藏 reflection 任务对管理工具/overview 不可见 |
| `proactive_finish` | 主动 worker 收尾（内部，仅主动/reflection worker 注入）：`done`/`retry`/`need_user`/`failed`；reflection 变体含 `silent`/`title`/`sources`/`follow_up`（无 `retry`） |
| `proactive_history` | 主动发现历史投递只读（**HideTool，仅 reflection 注入**）：`list_deliveries`/`get_delivery`，本人 30 天窗口分页 + state/keyword 过滤 |
| `research` | 主动发现研究子任务（**HideTool，仅 reflection 顶层注入**）：`run` 单层只读研究子 agent（纯服务端 web/unified_search + 基础工具，最多 2 次/run，不能递归/碰客户端/写） |

## 后台处理流水线

`PostChatWorkerGroup`（`agent/post_chat_group.go`）由 `CronRunner` + `DelayedTask("session_end")` + 30s ticker 驱动，统一分发：

| worker | 产物 |
|--------|------|
| `summary_worker.go` | ~~`ConversationSummary` 增量合并~~（已停写、不注册；存量 active 行只读，仅无 compaction 断档首条兜底） |
| `event_worker.go` / `event_assembler.go` | 把本 session 新增/变更的记忆归到 `Event` |
| `profile_worker.go` | `UserProfileFact`（冷启动 / 增量 / 迁移，配额校验重试） |
| `ephemeral_destroyer.go` | 无痕会话销毁（Stage A + cron Stage B） |

post_chat 记忆抽取已于 2026-12-05 删除；记忆只由主循环 inline `record_memory` 写入。

另外：`profile_consolidate.go` 每周整合画像；`image_indexer.go` / `image_describer.go` 处理上传图片；`annotation_reply.go` 用 MiniReAct 回批注。`CronRunner` 还负责归档、图片清理、向量逐出和回收站清理。

向量侧：`vector_store.go`（内存 + 余弦）、`warmup.go`（启动时把 embedding 表加载进内存）、`chunk_builder.go`（句级 chunk 双路检索）。

## 配置

- 加载顺序（`internal/config`）：`conf/config.yaml` → `conf/config.<APP_ENV>.yaml`（非零值覆盖）→ `${VAR}` 展开 → 校验
- 环境 ↔ DB：**dev / prod = MySQL**、**local / test = SQLite**（local 在 Application Support，test 在 `server/data/xhan_helper.db`）。`db` 配置在 base `config.yaml`，`APP_ENV` 只切换覆盖文件
- **本地版 SQLite 数据根（危险区，务必分清）**：
  - `~/Library/Application Support/xhanHelper/xhan_helper.db` = **prod 库**（`APP_ENV=local`，由 app 启动）。**这是真实数据，绝对禁止在里面测试、写脏数据、跑清洗/迁移等破坏性操作。**
  - `~/Library/Application Support/xhanHelper-dev/xhan_helper.db` = **dev 沙盒库**（`APP_ENV=local.dev`，端口 18924）。**local.dev 沙盒已于 2026-11-27 停维护**；测试统一走 `make dev` 的 dev MySQL。
  - 判据：**路径里带 `-dev` 的才是 dev**。不确定时先 `sqlite3 -readonly <db> "SELECT count(*) FROM user_memories"` 只读确认，绝不写 prod。
- 敏感变量：`LLM_API_KEY`、`EMBEDDING_API_KEY`、`IMAGE_GEN_API_KEY`、`XHAN_HELPER_DB_PASSWORD`、`ALLOWED_USER`、`XHAN_HELPER_ADMIN`、`DOUBAO_VOICE_API_KEY`、`LLM_BG_API_KEY`、`XHAN_LOCAL_TOKEN`。本地放 `server/.env`（已 gitignore，`make dev` 会加载）；`LOG_LEVEL`（`debug|info|warn|error`，默认 `info`，非敏感）控制服务端日志级别，非法值启动失败
- Mac 客户端 MCP：本机配置/缓存位于 `~/Library/Application Support/<ToolsDataRoot>/mcp/`（`servers.json` 0600、目录 0700、含用户 env 明文；不进日志）；本地备份归档跳过数据根下 `mcp/`，恢复时保留当前 `mcp/`。MCP 子进程只继承最小宿主环境白名单 + 用户显式 env；登出/401/App 退出调 `MCPManager.shared.shutdown()` 停全部进程（SIGTERM→SIGKILL 进程组/后代）。
- 顶层 key：`server`（端口/注册开关/后台任务总开关/admin_users/本地单用户 `local_*`）、`db`、`llm`（含 `verification`/`debug_json`）、`llm_bg`、`embedding`、`image_gen`（生图开关/额度）、`snowflake`、`chat`（窗口/摘要/tool_excludes/image_replay）、`archive`、`tool_projection`（工具结果投影阈值）、`raw_contents`（原文快照清理）、`compaction`（会话压缩阈值/保留尾段/输出上限）、`vector`、`storage`、`backup`、`web_tools`、`subagent`（含 worker 轮次/超时/上限/压缩阈值/思考档位）、`retrieval`（含 `resource_zone` 预算与配额）、`event_assembly`、`voice`、`artifact`（灵阅 Profile v1 内联 JS 全局开关 `allow_scripts`）、`global_default_role`、`person`（人物卡注入条数/预算/摘要上限/分页/核心关系上限）、`proactive`（含 `reflection` 主动发现阈值/限额/研究子 agent；`min_interval_minutes=0` 与 `max_research_subagents=0` 可显式关闭）
- 后台任务总开关 `server.disable_background_tasks`，关闭后不启 `CronRunner`、不跑 profile 迁移、`onChatEnd` 短路

## 常用命令

```bash
# 根目录直接跑（根 Makefile 转发到 server/）；也可以 cd server 再 make，两者等价
make dev            # 后端 :8080 + 前端 :5173（dev → MySQL）
make build          # 当前系统编译
make build-linux    # 交叉编译 Linux amd64
make build-frontend # 构建前端静态文件
make ci             # 后端 build/vet/覆盖率（固定 TZ=UTC；pre-push 还会跑 ci-frontend + swift test）
make cover          # 后端覆盖率（统计全部 internal/，低于 COVER_MIN 失败，默认 80）
make ci-frontend    # 前端 node --test + vite build
make hooks          # 安装 .githooks/pre-push（改过钩子后跑一次）
make deploy[-backend|-frontend]   # 部署（需要 .env 里的 DEPLOY_USER/DEPLOY_HOST）
make db-pull / db-import / logs / clean
make uitest-clean    # 清 UI 测试旧 run / 缓存 / 测试数据根（先 clean.sh --dry-run）
```

仓库级开发节奏统计（根目录跑，跨 server/client/docs），产物落 `docs/stats/`：
```bash
python3 scripts/dev-stats.py --out docs/stats/dev-stats.md   # 全历史；--months 3 / --since 2026-07-01 收窗口
python3 scripts/dev-stats.py --selftest                      # 解析器自检
```

**`make test` 已移除**（`scripts/api-test.sh` 与测试库长期不可用）。先满足「开发约定 · 测试」的测试要求，再按影响面选验收：

- 影响主链路（聊天 / 工具调用 / SSE / DB 写入）：`make ci` 全绿 + 针对性单测 + 真机跑一次聊天
- 只影响后台低危任务（记忆 / 摘要 / 事件拼装 / 画像整合等）：`make ci` + 改前端则 `vite build` + 真机跑一次聊天并检查日志无 `[post_chat_group]` 等报错
- 所有改动：若触及 `docs/design/<feature>/` 描述的行为，同步该文档（含在文档尾部追加「后续变更」）

## API（按模块，实现见对应文件）

| 模块 | 实现文件 | 内容 |
|------|----------|------|
| 认证 | `controller/router.go` `middleware/auth.go` `middleware/cookie.go` | `/api/auth/*`（register/login/refresh/logout/change-password；login/register/refresh 下发 `xhan_auth` HttpOnly Cookie，logout/401 清理；Cookie 写请求校验同源 `Origin`） |
| 对话 | `controller/chat.go` `conversations.go` `chat_stop.go` `chat_stream.go` `compact.go` | `/api/chat`（SSE）、`/api/chat/stream`（SSE 续传）、`/api/chat/stop`、`/api/chat/tool-result`、会话 CRUD / messages / messages-v2 / mode / plans / usage / restore / share-messages、`POST /api/conversations/:id/compact`（手动压缩） |
| 账单 / 笔记 / 记忆 / 摘要 | `bills.go` `note.go` `memory.go` `summary.go` | 列表/统计/导出导入、批量增删、摘要按 id 取消息；笔记写路径已退役，记忆评分在 `memory.go` |
| 事件 | `event.go` | `/api/event-threads` 列表与详情（写操作走聊天里的 `event` 工具） |
| 人物 | `person.go` | `GET /api/persons`（active 列表，核心优先 + 最近提及/更新倒序）、`GET /api/persons/:id`（详情 + facts 分页；非 active/他人的卡 404）；写操作走聊天里的 `record_person` 工具 |
| 智能体 / 工具 / Prompt | `agent.go` `tool_controller.go` `prompt.go` | CRUD + `agents-for-input-bar` + prompt 版本回滚 |
| 文档 / 批注 / 图片 / 提醒 | `document.go` `annotation.go` `image.go` `reminders.go` | 文档 CRUD/tags/trash/share；划线批注/回复/重定位；图片上传/读取；提醒 ack/cancel |
| 产物 / 语音 / 本地备份 | `artifact.go` `voice.go` `local_backup.go` | HTML 产物（灵阅）列表/读取/分享；语音 config/asr/tts；`/api/local/backup`（仅 local） |
| 小贴士 | `router.go`（`internal/tips/`） | `GET /api/tips`：客户端小贴士目录（内嵌 `tips.json`，客户端缓存 + 内置兜底） |
| 主动任务 / 主动发现 | `proactive.go` | `GET /api/proactive/overview`（仅用户任务；reflection 隐藏）、`GET/PUT /api/proactive/reflection`（opt-in 开关，默认关）、`POST /api/proactive/reflection/eligible`（策略门）、`GET /api/proactive/pending-run`（按 `X-Client-Capabilities` 过滤）、`GET /api/proactive/pending-deliveries`、`POST /api/proactive/runs/:id/execute`（SSE：`hello`/`client_tool_call`/`done`；reflection 超时 600s）、`POST /api/proactive/deliveries/open` |
| 公开（无认证） | `router.go` | `/api/share/:token`、`/api/share/messages/:token`、`/api/share/artifacts/:token`、`/images/:file`（仅 public） |
| Admin | `admin_extra_routes.go` `cost.go` `llm_io_admin.go` `subagent_admin.go` `compact.go` | health、users、message debug、resource-lookup、`cost/*`、`llm-io`、`subagents`、`/api/admin/conversations/:id/compactions`（compaction 只读分页） |

**接口契约版本（`X-API-Version`）**：`/api` 请求由统一入口带 `X-API-Version` / `X-Client-Platform` / `X-Client-Version`（前端 `api/client.js`、Swift `APIRequest.swift`，禁止裸 `URLRequest` 打自家后端；`publicGet` 公开分享不带头），客户端校验响应 `X-API-Version` 不低于自身契约号；服务端 `middleware.RequireAPIVersion` 仅接受正整数头（缺头按 1），非法 400、过旧/过新 426，豁免 `/api/health`、`/api/share/`、`/api/voice/asr`、`GET /api/images/:id/file`（及非 `/api` 的 `/images/*`）。仅不兼容变更才递增 `APIVersion`（`middleware.APIVersion` / 前端 `clientMeta.js` / Swift `APIRequest.swift` 同提交更新），默认保留旧版兼容窗口，`MinSupportedVersion` 不随 `APIVersion` 自动抬；规则详见 `docs/design/api-versioning/design.md`。

## 分支约定

**唯一长期主干 `main`**，本地版与云端同处一条主干：

- 本地版（Mac + SQLite，双击 app 启动）与云端（阿里云 + MySQL，前端由 nginx 独立托管）由 `APP_ENV` + `conf/` 区分，**同一条 `main` 同时服务两种形态**；云端靠 `config.prod.yaml` 覆盖（如 `registration_enabled: false`；`voice` 在云端是开启的），本地版由 Go 内嵌托管前端。本地部署见 `docs/design/local-sqlite/`。
- **2026-12-06 起正常构建禁用本地版**：`LocalBackendManager.isActive == false`，双击 app 走云模式登录；只有 DEBUG UI 测试实例保留本地 SQLite 后端。设置页不再有本地入口，正常 macOS 不再读 `xhan_server_url`；本地版代码 / onboarding / Touch ID / 备份 / `APP_ENV=local` 的清理另开一轮，见 `docs/design/settings-cloud-only/design.md`。
- **`local-main` 已取消**（历史分支归档为 tag `archive/local-main`）。
- 功能分支从 `main` 切，命名 `feat/*` / `fix/*` / `refactor/*`（不再用 `local/` 前缀）；完成后并回 `main`。

## 开发约定

- 与用户交流只用中文（代码/注释/日志沿用项目既有风格）
- **文档往哪写**：新需求/功能的设计方案写 `docs/design/<feature>/design.md`（先写文档、确认后开发）；bug 修复记录写 `docs/bugs/NNN-<slug>.md`（按编号递增，写新条前先 `ls docs/bugs/` 取号）；**代码审查意见写 `docs/code-review/<feature>/<YYYY-MM-DD>.md`，`<feature>` 与 `docs/design/` 下对应的需求目录同名**（整仓/无对应需求的审查才平铺成 `docs/code-review/<YYYY-MM-DD>-<slug>.md`）
- **bug 文档何时写（非平凡才写）**：根因跨系统 / 有坑易复发 / 用户拍过方案 → 写清「问题表现·根因·最终方案」；一行小改不写
- **文档要跟着改（维护最新）**：改动触及某设计文档所描述的**行为/取值/决策**时，同一次改动里更新该文档；有用户拍板的变更在文档尾部追加一条「后续变更」（日期 + 决定 + 影响文件），别让文档停在旧值。改前先 `rg docs/design/` 找相关文档 —— 同一行为可能被多份文档描述（如「连线」同时写在 `document-highlight-annotation` 与 `document-annotation-reply` 两处）；`docs/bugs/` 同理——修复方案后续若变更，回头更新对应 bug 文档
- model/ 只放结构体，DB 操作放 service/；工具实现放 tool/，不要耦合到 controller 或 agent
- 从数据库列表拉取数据时，必须做分页
- **禁止在循环内逐个访问数据库**（N+1）：插入用 `tx.Create(&slice)` 批量，更新/删除用带 `IN` 条件的 `Updates`/`Delete`，循环里只做内存操作
- 修改代码前必须先说明方案，征得用户同意；提交代码前必须征得用户同意
- 遇到相似功能，抽取公共组件
- **禁止对必要依赖做 nil 检查后静默返回**：通过依赖注入传入的必需组件（repo、client、worker 等）为 nil 意味着接线 bug，让它 panic，炸在明处。可选依赖（如回调）才用 nil 检查

### 测试

**后端新增/修改逻辑默认必须带测试**，同一次改动里补齐：

- **必须**：service/repo 的查询与写入分支、tool 的参数校验与 `Execute`、agent 的纯逻辑、controller 的参数校验与错误码。
- **可豁免**：纯接线（路由注册、DI 装配）、常量/文案/配置、一次性 `cmd/` 脚本；豁免在交付里写一句原因。
- **断言口径**：钉返回值 / 落库结果 / 错误分支；禁止「调用一下不报错」和只验 200（参考 `docs/design/coverage-80/design.md`）。
- **验收**：`make ci` 绿，且改动不让总覆盖率跌到 `COVER_MIN` 以下。
- **主流程改动覆盖率**：涉及主流程（聊天链路 / 工具调用 / SSE / DB 写入 / compaction / worker 等）的后端改动，新增/改动核心逻辑单测覆盖率要求 ≥90%（按改动行/核心函数核对并在交付里给出统计）；`make ci` 总覆盖率仍需 ≥ `COVER_MIN`。
- Swift 纯逻辑（`swift test`）与前端 `node --test` 同样「有纯逻辑就写」，但不设硬卡。

## 密钥与敏感信息（硬规则）

**永远不把密钥提交进 git。** 历史推上去就抹不干净（force push 也不够），唯一有效的防线是提交前拦住。

- **密钥只放两处**：`server/.env`（已 gitignore）或客户端 Keychain。配置文件里一律写 `${VAR}`，真实值走环境变量；新增配置项时默认就写占位符，别先写死再回头改
- **`.env.example` 只放占位符**：IP、用户名、部署路径这类「不是密码但能定位机器」的信息也算敏感
- **机器相关的值不进仓库**：部署路径走 `.env` 的 `DEPLOY_PATH`；脚本里的项目根用 `"$(cd "$(dirname "$0")/.." && pwd)"` 推导；代码和文档里不写 `/Users/<name>` 这类绝对路径
- **数据文件不进仓库**：数据库 dump、日志、导出、`.db`、含真实对话的评测集（都落在 `server/data/`，已 gitignore）；仓库里只留 schema 和迁移 SQL
- **`.gitignore` 不会让已跟踪的文件脱管**：想让某个文件退出跟踪必须 `git rm --cached <file>`，否则规则加了它照样被提交（`xcschememanagement.plist` 踩过：ignore 规则写了，文件还跟踪着）
- **提交前自查**（秒级，养成习惯）：
  ```bash
  gitleaks git --pre-commit          # 只扫暂存区
  gitleaks git --log-opts="--all"    # 全历史，开源/推公开仓库前必跑
  ```
- **发现泄漏先轮换，再清代码**：改代码只是止血；密钥已经进过别人的 clone / 缓存 / 备份，唯一可靠的补救是换掉它

## UI 预览与设计 token

**原生 SwiftUI（`client/`）与 Web 前端（`front-end/`）走不同的预览方式，别混用。**

### Web 前端（Vue）

默认产出可交互 HTML 预览，不要只给文字描述。

- 位置 `docs/design/<feature>/mockup.html`；单文件自包含（不引 CDN，离线可开）；配色只用下面的 token
- 必须带一个演示控制条（页面底部，挂 `.ui` 类以免干扰选区）：主题、字号，以及**我拿不准的取值做成可切换项**（如配色候选），让用户挑而不是我替他定
- 自查：改完先 headless 截图确认，再 `open` 给用户
  ```bash
  "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" --headless=new --disable-gpu \
    --hide-scrollbars --screenshot=/tmp/x.png --window-size=1340,940 \
    --virtual-time-budget=2200 "file://$PWD/docs/design/<feature>/mockup.html"
  ```
  要截交互态：把源码复制到 `/tmp` 并注入 `setTimeout` 脚本合成 `MouseEvent`/`click` 再截。事件必须派发到**具体元素**上——派发到 `document` 会让 `e.target.closest` 抛错。
  要对比多个形态：把候选做成控制条开关 + 支持 `?form=b&w=840&drawer=1` 这类 URL 预设，截图就不用注入点击（也就躲开了「过渡起始帧」那个坑）
- **mockup 里加 JS 前先 `rg` 同名变量**：整个 `<script>` 是一个 IIFE、同一作用域，重名 `const`/`let` 直接 SyntaxError，**整个脚本静默不执行**（headless 不看控制台的话，症状只是「控件全都不生效、样式类没加上」）。诊断用 `--dump-dom` 看 `<html>`/`<body>` 的 class 有没有加上

**Web 前端错误与数据状态**：API 层统一归一错误（`api/response.js` + `api/client.js`：中文 `errMsg` 优先、非 2xx 不误当数据、网络/解析错误分类、401 按路径决定是否清会话）；列表/详情页统一使用 `DataState`（`utils/dataState.js::resolveDataState`，`empty` 必填布尔），无内容失败显示错误 + 重试、旧数据刷新失败只 toast/日志；聊天流错误分类在 `utils/sse.js`（`isNetworkError` / `classifyStreamError`）。

### 原生 SwiftUI（macOS / iOS 客户端）

**不要用 HTML 预览**——那是另一个渲染引擎 + 另一套样式系统，拿它定像素必然漂移。用真实 SwiftUI：

- **主循环**：把界面当**真视图**写（带 `#Preview` 覆盖各状态），用户在 Xcode 画布（⌘⌥P）复核——所见即最终实现，零漂移。agent 侧只 `swiftc -typecheck` 自检编译。
- **agent 自检**：走 SwiftPM `ImageRenderer` 预览靶（`client/xHelper/Package.swift` 里加一个可执行 target，`swift run` 把真视图渲染成 `/tmp/*.png`）。这是 SwiftPM，**不是 xcodebuild**，符合「agent 不跑 xcodebuild」约定。
  - 预览靶**只信布局 / token**：`.ultraThinMaterial` / `GlassBackground` 等材质离屏渲染**不可信**，最终观感以 Xcode 真机为准
  - 视图依赖压到最小（纯展示 + 注入闭包），既便于预览靶接线，也更好测
- 拿不准的取值（配色候选、按钮样式、留白）做成**应用内「UI 画廊」调试页**（真 SwiftUI + 切换条），用户构建后截图挑，选完正式视图直接复用

**设计 token**（唯一来源 `client/xHelper/xHelperMac/Assets.xcassets/*.colorset`）

| token | 浅 | 深 | | token | 浅 | 深 |
|---|---|---|---|---|---|---|
| appAccent | `#2F7D63` | `#92C8B4` | | chatBackground | `#F7EEDD` | `#1C1C1E` |
| accentSecondary | `#41C9E2` | 同（单色） | | chatBackgroundDeep | `#EFE2C8` | `#141416` |
| assistantText | `#3B2E1F` | `#FFFFFF` | | surfaceInput（=bubbleReply） | `#F2F7F3` | `#2C2E2D` |
| userText | `#2A7F58` | `#90D4A8` | | bubbleTool | `#E8E4EF` | `#2E2B36` |

- **不要自造色相**：淡色/描边一律 `color-mix(in srgb, assistantText N%, transparent)`，能落 token 就别写新 hex
- **表面语言**：窗口底是**固定照片底图**（`AppBackdrop`，照片重度模糊成色块 + 40% 遮罩 + 中性白霜 `frost`，本身即不透明玻璃观感），与桌面/其他 app 无关（`GlassWindowModifier.swift` + `AppBackdrop.swift` + `BackgroundPhotoStore.swift`，见 `docs/design/mac-apps/window-background-photos.md`）。**整窗不再压 `.regularMaterial`**——非不透明窗 + 右侧 WebView（CEF 浏览器 / WK 文档）共存时，逐键重合成会让 material 偶发画成灰色兜底、在中栏透明区形成灰闪（`docs/bugs/030`）；原材质兼有的"提亮"改用 `AppBackdrop.frost` 补偿。**底图只能挂在 WindowGroup 根这一处**，绝不许任何列/列表再自铺底层色（曾把色块挂中间列 → 标题栏只盖一半）。内容区=中栏一张**描边 + 白霜提亮底**（`Color.white` 6%，别用 `assistantText` 压暗）+ **只在卡片外的投影**（`CardElevationShadow`，浅色黑 / 深色白）的完整卡片（上边停在窗口内 6pt、向上溢出包住顶栏，见 `docs/design/mac-card-top-wrap/design.md`）、右栏**无描边**直接坐底图；`CardBackground.swift` 的 material 卡片现仅用于部分面板，深色卡片靠**白阴影 + 白 0.5pt 描边**浮起，不是黑阴影
- 暖色渐变 + 光晕（`GlassBackground.swift`）**只有 iOS 用**；macOS 的 `GlassBackground` 已改为复用 `AppBackdrop`（照片底图）。文档正文页（`DocumentFullView`）在 macOS 上铺一层 `.regularMaterial` 当"纸"底（正文 WKWebView 全透明，不铺会直接压在照片上、影响可读性）；底图只透到页面四周
- 正文基线：`FontSizeManager.baseSize=17`，正文 `scaledSize × 1.18`；字体栈 `-apple-system, "PingFang SC"`；列宽 728px
- **正文换 WKWebView 时必须全透明**（`isOpaque=false` + `backgroundColor=.clear` + HTML body 不铺不透明底色），否则糊掉卡片材质
- CSS 坑：带 `var()` 的派生变量在**声明它的元素**上求值 → 主题 class 必须挂 `html`（`:root`）；挂 `body` 会让 `:root { --bg: var(--chat-bg) }` 永远停在浅色

### 讨论产物用 HTML（本地阅读层，不进 git）

聊天里超过一屏的结论，写成单文件 HTML 再给人看，比大段消息好读。**产物不进 git**，放 `.opencode/html/<feature>/`（`.opencode` 已在 `.gitignore`）。

| 时点 | 文件 | 内容 |
|---|---|---|
| 方案定稿 | `summary.html` | 要解决什么 / 改了什么 / 影响面 / 待拍的决定（结论在前，证据在后） |
| 开始测试 | `test-checklist.html` | 可勾选清单 + 进度 + 已验证据 / 未验原因 |

- **不出 HTML**：一句话结论、≤5 条风险清单、代码评审结论（评审走 `docs/code-review/<feature>/<日期>.md`，要能 `rg` 检索）
- 单文件自包含、不引 CDN、离线可开；配色只用上面的设计 token（appAccent `#2F7D63`/`#92C8B4`、正文 `assistantText`），不造新色相；底部 `.ui` 控制条（深浅色 + 字号）
- 骨架直接复制 `.opencode/html/remove-date-normalization/test-checklist.html`（含勾选、localStorage 进度、深浅色切换），不另建模板
- 自查：用 OpenCode 内置浏览器打开 + 截图；没连上就退回上文的 headless 截图，至少 `--dump-dom` 核 `checked` 数量与进度文本
- 进 git 的仍是 `docs/design/<feature>/design.md`、`docs/bugs/*.md`、`docs/code-review/*.md`——HTML 只是阅读层

## 客户端（client/）约定

- **Web 认证凭据走 HttpOnly Cookie**：Web 前端不存/不读 token（旧 `localStorage` token 自动迁移），请求靠同源 Cookie；macOS 内嵌页（`/admin`、`/admin/message-debug/:id`）由 `XHWebView` 加载前经 `WKHTTPCookieStore` 种入 Cookie（`XHWebViewAuth`），`XH_BRIDGE` 不再注入 `token`；原生客户端 API 仍走 Bearer

- **agent 不直接执行 `xcodebuild`**（避免与 Xcode 并发构建争 build database 锁），编译与运行验证由用户在 Xcode 完成。**例外**：UI 测试实例统一走 `client/xHelper/scripts/uitest/targets/xhan_helper/build_instance.sh`（自带 build 锁串行 + 独立 DerivedData/偏好域），不要手搓 xcodebuild 命令
- **UI 改动验收（默认不跑全量，统一走设备队列）**：
  - **选例子集由 agent 负责**：按本次 diff 影响面从 `CASES.md` / 测试源码挑相关 `--only`（连同本次新增或修改的测试）；不把“选哪些”丢给用户。改到共享核心（启动、聊天 SSE、主布局、协议、队列等）或拿不准覆盖时，自动退到非侵入的 `--fast` 兜底。`--regress` / `--ship` 不自动跑，只在用户明确要求或 release/nightly 时使用。
  - **所有 UI 门统一走设备队列**（先定义 `UITESTD=client/xHelper/scripts/uitest/uitestd`；不要绕过队列直接跑旧入口）：
    - **worktree 开发完成**：`$UITESTD submit --worktree . --only <nodeid> --wait --json`（`--only` 可重复，可指定相关旧用例或修改后的用例）；只跑本 worktree 相对 `main` 新增的 nodeid 用 `$UITESTD submit --worktree . --new --wait --json`（`--new` 不会自动选修改后的旧用例）。
    - **日常 / 验收 / 总体回归**：同形 `$UITESTD submit --worktree . --<档位> --wait --json`：`--fast`（日常 320 条）、`--ship`（验收门 311 条）、`--regress`（release 汇总后总体回归 364 条）；其它档位 `--safe` / `--intrusive`（29 条）/ `--deep`（44 条）/ `--auto` 同样提交。
    - **查结果 / 中止**：`$UITESTD status [--json]`；`$UITESTD wait <job-id> [--json]`；`$UITESTD logs <job-id> [--tail N]`；`$UITESTD report <job-id> [--open]`；**中止运行中的作业**用 `$UITESTD stop`（不用查 id，取消当前 running job）；指定条目用 `$UITESTD cancel <job-id>`。
    - **新 worktree 前置**：worktree 需含 `QUEUE_CONTRACT.json`（从最新 `main` 切出即有；旧分支先合 `main`）；确认它有自己的 `server/.env`（daemon 不继承 shell env；没有就从主 worktree 复制一份，文件已 gitignore，至少含 `LLM_API_KEY` / `EMBEDDING_API_KEY`），否则自起后端会报 `llm.api_key is required`。
  - **侵入档 / 完整门触发**：只在用户明确说移交电脑（或明确要求跑侵入/完整门）后跑；测试不再检测用户活动、不会自动暂停/跳过/重跑，要中止由用户执行 `$UITESTD stop`。普通 `--fast` 仍可随时跑。
  - **分层**：`--safe`（293 条）/ `--fast`（320 条）/ `--ship`（311 条）/ `--intrusive`（29 条）/ `--deep`（44 条）/ `--regress`（364 条，326 个测试函数）；精确清单与计数见 `client/xHelper/scripts/uitest/CASES.md` / `README.md`。脚本化 LLM 的 embedding 由 `XHAN_EMBEDDING_BASE_URL` / `XHAN_EMBEDDING_MODEL` / `XHAN_EMBEDDING_API_KEY` 环境变量覆盖。报告在 `.opencode/html/uitest-p0b/<时间戳>/report.html`。
  - **release**：`--regress` 按用户明确信号跑；取消/跳过不靠用户活动检测。
  - **交付汇报**：写明已跑哪些 `--only`/档位、未跑哪些及原因，未覆盖项列为风险，不需要用户逐条拍板选子集。
  - 我明确说「跑全量」时无条件跑。
- `uitestd` 状态在 `~/Library/Application Support/xhanHelper-uitest/`（`queue.db` / `config.json` / `daemon.env` / `helper/`，`XHAN_UITEST_QUEUE_DIR` 可覆盖），worktree 需 `QUEUE_CONTRACT.json`；daemon 不继承调用者 shell 环境，自起后端所需 `LLM_API_KEY` / `EMBEDDING_API_KEY` 等须在 worktree `server/.env`（或 Keychain）。设计见 `docs/design/mac-apps/browser-uitest-harness/uitestd.md`。
- 可用 `xcrun swiftc -typecheck` 自检，一个目标一批，**必须带项目真实设置**（`-default-isolation MainActor`、`-D DEBUG`、macOS 26.3 / iOS 26.0），漏了会假绿：
  ```bash
  cd client/xHelper/xHelper/Shared
  xcrun swiftc -typecheck -sdk "$(xcrun --show-sdk-path --sdk macosx)" \
    -target arm64-apple-macos26.3 -default-isolation MainActor -D DEBUG \
    -import-objc-header ../../xHelperMac/xHelperMac-Bridging-Header.h \
    -I <DerivedData>/Build/Products/Debug \
    $(cat /tmp/shared.txt) ../../xHelperMac/*.swift ../../xHelperMac/CEF/*.swift
  # iOS：sdk 换 iphonesimulator，target 换 arm64-apple-ios26.0-simulator，
  #      -I 用 <DerivedData>/Index.noindex/Build/Products/Debug-iphonesimulator，
  #      源集换 $(cat /tmp/shared.txt) ../App.swift；**不传 -import-objc-header**
  #      （桥接头里的 Cocoa 只属于 macOS target）
  ```
  `/tmp/shared.txt` 是 `Shared/` 的文件清单（新增文件补一行）；Mac 源集 = `Shared/**` + `xHelperMac/*.swift` + `xHelperMac/CEF/*.swift`，iOS 源集 = `Shared/**` + `xHelper/App.swift`。CEF 类型（`XHCefBrowserView` / `XHCefRuntime`）只从桥接头进 Swift，漏 `-import-objc-header` 会在 `BrowserPage.swift` 报一串「cannot find type」假红；`CefSmokeWindow.swift` 整块在 `#if DEBUG` 里，漏 `-D DEBUG` 会连文件带错误一起跳过
- **两个 `@main` 入口各写各的**：`xHelper/App.swift`（iOS）、`xHelperMac/App.swift`（macOS，实际在用）。`swiftc` 一批最多含一个 `@main` → **入口文件天生在 typecheck 盲区**。在入口挂的全局 modifier（`.toast()` / `.lightbox()` 等）**两个入口都要挂**，改完用 grep 确认，否则症状是"改了但完全没生效"
- **声明 `ObservableObject` / `@Published` 的文件必须显式 `import Combine`**（只 `import SwiftUI` 在 Xcode 里不够，且会让引用它的其它文件连带报 `Cannot find 'X' in scope`，极易误判成 target 成员问题）。`swiftc -typecheck` **复现不了这条**，必须真机重编才算验过
- `Message` / `Conversation` 等模型：可变字段用 `var`（`let` 带默认值不会被合成的 `Codable` 解码）；**不要用 memberwise init 重建已有消息**（静默丢新字段）
- **macOS 设置页子页面风格统一**：卡片分组用 `SettingsCard` + `KeycapView`（`client/xHelper/xHelperMac/SettingsStyle.swift`），规范见 `docs/design/mac-apps/settings-sheet-style.md`
- macOS 中缝拖拽手柄坐标上报走 `SeamReportGate`（每个 id 仅最新上报落地），PiP 切换后不会停在过渡位置（`docs/bugs/104-macos-pip-seam-handle-stale.md`）
- 纯逻辑文件在 `client/xHelper/Package.swift` 里镜像成 SwiftPM target，可用 `swift test` 跑（不碰 Xcode）
- **阅读器（文档正文 WKWebView）有两个自查脚本**，模板都从 Swift 源码现抠（`client/xHelper/scripts/reader-template.py`，不会漂移），改了模板必须两个都跑：
  - `client/xHelper/scripts/check-reader-html.sh` —— headless Chrome 里跑模板/JS（渲染、查找、目录跳转、`::selection` 规则），快。**测不了选区的绘制**：Blink 与 WebKit 差别很大（WebKit 会把跨段整块选中画成横跨视图的大矩形，Chrome 不画），拿它判选区长短会得出错误结论。
  - `client/xHelper/scripts/snapshot-reader.sh [输出目录] [light|dark]` —— 真引擎 WKWebView 离屏加载 + 合成选区/折叠/画划线（`marks` job）+ 截图 + 探针（选区长、`hasSel`、每个被覆盖文本节点有几个矩形）。**选区绘制、真实渲染、划线配色这类问题只看这个**。外观必须显式传（默认 light，跟随系统会截出说不清的图）
- **画划线只能逐文本节点包**（`splitText` + 各自 `insertBefore(<mark>)`），**不许 `range.extractContents()` + `insertNode()` 搬 DOM**：跨块时前者会给被部分包含的块级元素造克隆插到 range 起点（起点在 `<h2>` 里＝标题里套列表；表格行更直接被塞进 `<mark>`），非法嵌套下 WebKit 会少画字或重组整段行（真机丢过字），且那坨克隆不是 mark、`unwrapAll()` 擦不掉。自查脚本里「画线不改正文文本 / 不搬块结构 / mark 文本 == 命中区间」这几条就是钉它的
- **划线是「文字底部波浪线」不是底色高亮**：`mark.hl` 用原生 `text-decoration: underline wavy` + 线色/线粗/`text-underline-offset`（引擎逐行片段画，跨段/列表/表格天然正确），并且**必须写 `background: transparent`** —— `mark` 的 UA 默认底色是黄的，去掉原来那行底色后会从波浪线下面透出来。线色是**主题绿**（浅 `#2F7D63` / hover `#245F4B`，深色薄荷 `#92C8B4`），线要实不要半透明（半透明的线在暖米底上看不见）。重叠两条线不错开（只靠 hover 的「重叠划线」标签提示）；`flash` 动画要动 `text-decoration-color`（不再是 `background`）
- **选区不要自绘**（踩过两次，见 `docs/design/document-highlight-annotation/design.md` 的 P2 段）：用 `::selection { color: <写死的 token 值>; background-color: transparent }` 交给引擎画。自绘（`::highlight(sel)` + `selectionchange`）修不掉两件事 —— ①「自己带文本 + 后跟子列表」的容器 `li`，它的直接文本节点永远不着色（range 覆盖了、`getClientRects()` 有矩形，WebKit 就是不画）；② JS 查不到「选区此刻是否可见」，引擎标成不可见但 `getSelection()` 仍返回非折叠 range 时，色带会赖着不走。`var()` 在 `::selection` 里解析不出来，颜色只能写死

### macOS 浏览器（CEF，2026-11-27 起）

- 右栏浏览器默认 **CEF（Chromium 156）**；WK 只保留自动兜底（非 http(s)/PDF/CEF 起不来）。**2026-12-06 起没有手动「兼容模式」开关**：设置页内核 Picker、清除站点偏好、地址栏 `browser.engineSwitch` 都已删除；旧默认内核/站点偏好由 `migrateToCEFOnlyIfNeeded()` 一次性清空。视频站（B站/抖音/小红书）自 2026-11-27 起也默认 CEF（codec 构建补齐 H.264/AAC/HEVC）；`BrowserEngineRouter.videoWhitelistEnabled = false` 仍是回滚开关，改回 true 恢复「视频站默认 WK」。已有 tab 引擎粘性，切引擎 = 销毁重建。
- 代码分区：`client/xHelper/CEF/`（`helper_main.mm` 子进程入口 + `helper-Info.plist.in`）、`xHelperMac/CEF/`（`CefBridge.{h,mm}` 宿主、`CefDisguise.h` 四层伪装、`CefSmokeWindow.swift` 冒烟/探针）、`Shared/Services/BrowserPage.swift`（`WKPage`/`CefPage` 双实现）、`BrowserEngineRouter.swift`（唯一路由真相）。
- 入口约束：`xHelperMac/App.swift` 的 `xhanHelperLauncher.main()` 必须在 NSApplication 起来前调 `XHCefRuntime.executeSubprocessIfNeeded()`；不要把 `@main` 挂回 `App`，否则 CEF 子进程分支失效。
- **版本三件套必须同步**：`CEF_VERSION` / `CEF_VARIANT`（当前只支持 `codecs`）/ `CEF_CODECS_SHA256`。`scripts/fetch-cef.sh` 按 `$VERSION-$VARIANT` 隔离缓存，并把变体写进 framework 的 `Resources/CEF_VARIANT`；安装戳、`check-cef-version.sh --strict`、回归戳都会校验变体。同版本官方包 / codec 包版本号完全一样，只靠这个标记区分。`CEF_CACHE` 指向 `$(SRCROOT)/.cef/current`（每个 worktree 自己一份，`.cef/` 已 gitignore）；共享缓存在 `~/Library/Caches/xhanHelper-cef`，全局 `current` 只留给人看。
- 升级：`scripts/update-cef.sh [版本]` → ⌘B → `scripts/cef-regression.sh`（约 50 项：四层伪装 + H.264/AAC/MSE）→ 人眼谷歌假邮箱 + 百度三站 → `scripts/check-cef-version.sh --strict`。`update-cef.sh` 会先确认新版本有 codec 发布，并从 GitHub API digest 回写 SHA；查不到/拿不到就在改版本文件前退出。
- 改 `CEF/helper-Info.plist.in` 或 `helper_main.mm` / `CefDisguise.h` 后重新构建即可：`make_helpers` 的 `.version` 已包含模板 hash，Prepare CEF（alwaysOutOfDate）会按需重建。
- `swiftc -typecheck` 覆盖不了 `.mm` / `helper_main.mm` / `App.swift` 的 `@main`；CEF 宿主或 Helper 改动只能用户 ⌘B 真机验。纯逻辑路由测试走 `swift test`（`Tests/BrowserEngineCoreTests`）。
- 消息泵不变量：`external_message_pump` 必须配常驻心跳；`OnScheduleMessagePumpWork` 只做 `delay≤0` 的提前补拍，并合并成最多一个待执行 block。不要改回「只靠回调驱动」或无故停心跳——那就是 docs/bugs/078 的白屏。
- 体积/许可：framework 约 327MB（Debug app 约 444MB）；CEF 仅 arm64；codec 构建只自用、不分发（专利，D13）。

## 后端错误处理规范

- controller 禁止裸 `gin.H{"error": ...}`：统一用 `view.JSONError`（中文安全文案，不透传 `err.Error()`），例如文档接口 10 处旧错误体已全部归一。

- **严禁静默吞错误**：任何返回 `error` 的调用都必须处理，判定标准是「该 error 是否影响当前操作的契约（返回/产物是否正确）」
  - **影响流程** → 向上抛出：`fmt.Errorf("context: %w", err)` 逐层加语境、保留错误链，直到最顶层调用方记录一次并返回给调用方
  - **不影响流程（可降级）** → 就地 `logging.L().Warn/Info`（或 `logging.S()`）说明原因后继续，让"继续"是有意为之
  - **「静默吞」的判定（一律禁止）**：`_ = f()` / 不接收返回值；忽略 `json.Unmarshal`、`Decode` 等解析错误；`err != nil` 却照样用零值/半解状态继续；`if err != nil { return nil }` 抹掉原因；`recover()` 后不记录；明知失败却当没发生
  - 核心一句：**没有"允许忽略"的错误，只有"已记录的有意降级"**
- **所有 error 必须打日志**，严禁 500 或其他错误状态下不记录原因
- **一个 error 只打一次日志**，禁止同一 error 在多层重复打印
- 不打断流程的 error（可降级继续）：就地 `logging.L().Warn/Info`（或 `logging.S()`）后继续执行
- 需向上抛出的 error：`fmt.Errorf("context: %w", err)` 附加信息后返回，在调用链最顶层 `logging.L().Error(...)` 一次
- 所有 `view.JSONError(c, 500, ...)` 前必须有日志记录原始 error
- **服务端日志统一走 `uber-go/zap`**（`internal/logging` 的 `L()/S()`，入口调 `logging.Init()`；Console 无色格式保留 `[模块]` 前缀，Error 及以上带栈）；`internal`/`cmd` 全部 `.go`（含测试）禁止 import 标准库 `log`（守卫 `internal/logging/log_guard_test.go`）；测试捕获用 `internal/logging/logtest`（`Capture`/`New`/`NewWithBuffer`）；GORM 日志走 `logging.GormLogger`（SQL 只留 `?` 占位符、跳过 `ErrRecordNotFound`）
- **日志不得写入凭据或正文全文**：token/密码/API Key、用户输入、模型输出、文档/记忆正文只记计数或长度；`RequestLogger` 对 `/s/<token>`、`/s/messages/<token>`、`/api/share/*` 路径打码并清空 query，`/api/admin/users` 请求体记 `<redacted:auth>`

## AGENTS.md 的维护（release 收口）

AGENTS.md 是 agent 的稳定事实源。**功能 worktree 不直接改**（多分支并行必冲突，且看不到别的分支的改动）：统一在 release 分支合 main 前收口。

- **触发**：新增/删除 `server/internal/` 包或目录、`Shared/` 目录；顶层配置 key / `${VAR}`；make 目标；Tool 表 / SSE 事件；数据模型；客户端引擎 / 脚本 / 验收门；行为契约变化；功能下线。
- **收口**：`python3 scripts/check-agents-md.py` 必须 0 退出（目录树 / Shared 目录 / 配置 key / 环境变量 / Tool 表 / make 目标 / 引用的 docs 路径）；再按 `git diff main...HEAD` 对照上面的触发项补行为类描述；单独提交 `docs(agents): release/<slug> 对账`。
- **硬门**：推 `main` 时 `.githooks/pre-push` 会再跑一次脚本（功能分支不拦）；hotfix 直接改 main 同样适用。
- **写法**：脚本不校验的计数（条数、体积、项数）写「约」或删掉；能校验的结构才写精确值。功能实现完在设计文档尾部记 `## AGENTS.md 影响`，release 统一落笔。

## 文档地图

- `docs/design/` — 设计文档主战场，`phase-1` ~ `phase-18` 按阶段归档；`mac-apps/` 是 macOS 客户端专项；每个设计目录下可放 `mockup.html` 交互预览（规范见「UI 预览与设计 token」）
- 常读：`progressive-tool-disclosure.md`、`post-chat-worker-group.md`、`plan-mode-readonly.md`、`phase-18-subagent-explore.md`、`retrieval` 相关、`memory-quality/`（记忆写入质量与噪声回收）、`mac-apps/settings-sheet-style.md`、`mac-apps/swift6-concurrency-fix.md`
- `docs/bugs/` — 按编号递增记录（写新条前先 `ls docs/bugs/` 取号）；`docs/code-review/` — 代码审查报告，按 `docs/design/` 的需求目录名建子目录（`<feature>/<日期>.md`）；`docs/front-end/plan.md` — 前端架构与 nginx 部署
- `docs/learning/` `docs/research/` `docs/security/` `docs/todo/` — 学习笔记 / 调研 / 红队测试 / 待办
- `docs/stats/` — 由 `scripts/dev-stats.py` 生成的开发节奏快照（一次性产物，非设计文档）

## 已知过时/废弃（不要照着做）

- 历史文档里的 `make entity-gc` / `make profile-rebuild` 已无对应目标，要跑这两个一次性工具请在 `server/` 下先 `set -a; . ./.env; set +a`，再 `go run ./cmd/entity-gc/`（或 `./cmd/profile-rebuild/`）；默认 `APP_ENV=dev`。`docs/agents/*.md` 等历史脚手架已过时
- `tool.DynamicToolLoader` 已于 2026-12-05 随动态工具系统删除；"每 30s 从 DB 加载动态工具 + sidecar 转发"不成立。**服务端 MCP 已于 2026-11-15 整体移除**（`server/internal/mcp/`、`config.mcp`、`MCPServerRecord`、`ToolData`）；MCP 只存在于 Mac 客户端（`client/xHelper/xHelper/Shared/MCP/`，见 `docs/design/mac-apps/client-mcp/design.md`；旧 `client-side-mcp.md` 已被取代）。`server.sidecar_url` 是残留配置，无消费者。
- `docs/agents/*.md`、`docs/backend-reference.md` 是历史脚手架（引用的 `CONTEXT-MAP.md`、`docs/adr/`、`/api/devices/register` 都不存在）
- **主题/状态子系统已于 2026-11-05 整体删除**（`agent/theme_*.go`、`agent/state_*.go`、`service/theme_state_repo.go`、`model/theme_state.go`、`reflection` 配置段）。历史设计文档（`docs/design/phase-6/`、`phase-13/`、`phase-15/`）只作考古，别再照着接线。存量库的 `theme_states` / theme 向量可用 `cmd/entity-gc --purge-legacy-themes --write` 清理
- **信箱 / Mission / 死投递管道已于 2026-09-22 下线**（`agent/mission_*.go`、`agent/secretary.go`、`tool/mailbox`、`MailboxItem` / `Mission` / `PendingFinding` 模型与 `missions` 路由）；历史设计文档只作考古。
- **活动埋点（events.db）已于 2026-12-19 整体下线**（`server/internal/activity/`、`/api/events/batch`、`user_action_log`、worker `logs` 工具组、客户端 `Activity*` / `BookActivity.swift` 均删除）；历史设计 `docs/design/activity-events/` 只作考古，旧 events.db 纪律不再适用；本次下线见 `docs/design/remove-activity-events/design.md`。旧客户端连新服务端自动停采，新客户端首启清理本地 `dataRoot/activity` 队列目录
- 根 `scripts/*.sh` 是 device-token 时代脚本，已不适用；服务端脚本在 `server/scripts/`。**例外**：根 `scripts/dev-stats.py` 是仓库级统计工具（见「常用命令」），不是遗留脚本
- **CEF 官方包不再是默认**（不含 H.264/AAC/HEVC）；`scripts/fetch-cef.sh` 只认 `CEF_VARIANT=codecs`，升级前必须确认新版本有 codec 发布。视频白名单默认关闭（`videoWhitelistEnabled = false`），不要再按「视频站始终走 WK」排查
- 旧 `llm.max_tool_result_chars`（丢失式历史截断）、`chat.max_summary_rounds`、`chat.summary_relevance_threshold` / `chat.summary_relevance_history_n`、`retrieval.resource_zone.budget_profile` / `budget_summary` / `quota_summary` 已于 2026-12-18 上下文治理收口删除；`promptbuilder` 的 `StableContextXML` / `ContextProvider` 已删除（profile/events 改走 PromptBuilder 资源前缀，会话摘要停写仅无 compaction 断档只读兜底）
