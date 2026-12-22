# 测试方案：聊天卡片主动推送（push-card）

> 2026-12-22 · 配套设计：`docs/design/push-card/design.md`
> 状态：**已实现，评审通过，L1–L4 通过，L5 自动化 UI 测试合并为 3 条（08–10，2026-12-22 Tier B；08 定向复跑通过、09/10 已通过；历史执行记录见 §6.5/§7）**（方案 3 轮评审 PASS；实现评审 2 轮 PASS）
> 硬门禁：核心改动函数与改动行单测覆盖率 ≥90%；`make ci` 总覆盖率 ≥ `COVER_MIN`（80%）；新增分支/错误处理全部有确定性测试；`make ci`、`swift test`、macOS/iOS typecheck 全绿；L4/L5 真实模型与真机冒烟不可用/未执行必须写「未验 + 原因」，不得伪造通过。

---

## 1. 测试目标与防回归矩阵

本功能要防住的六类回归：

1. **只读变写 / 越权读取**：`push_card` 污染文档/账单/记忆记录（`updated_at`、标签、会话归属等），或跨用户/已删除/已作废记录被读出；`record_memory.push_card` 在无痕会话绕过闸口读出长期记忆（历史 tool_call / 幻觉调用）。
2. **主循环暴露与执行层不一致**：请求体多了 `push_card` 但执行层拦截，或请求体没有但模型硬调能执行；描述/目录行与实际下发的函数集漂移；破坏 plan/work tools 字节一致与前缀缓存；把写函数带进主循环。
3. **批注回复被只读函数面污染**：`ReadOnlyFuncs` 新增 `push_card` 后，`AnnotationReplier` 意外拿到 4 个 `push_card` 且 `record_memory` 从不可见变可见。
4. **worker 出卡丢失/被挤占**：`collectWorkerWrites` 提炼/合并 push_card 错字段、空标签串丢失、失败结果误出卡；push 与真实写共用 20 条上限导致 push 挤掉真实写。
5. **客户端卡片链路**：4 类卡直连 `push_card` 不出卡；灵阅 push 不经 `artifacts_json` 持久化/重载丢卡；同 id 卡去重/迁移位置破坏；空标签、缺失字段导致崩溃或脏数据。
6. **服务端落库/事件回归**：`html.push_card` 未产 `done.artifacts`/`artifacts_json`；`document/bill/memory` push 误产 artifact；`BillRepo.GetBill` 改动破坏既有错误文案/调用方。

| 层 | 内容 | 何时跑 | 通过标准 |
|---|---|---|---|
| L1 单测 / 契约（Go） | `tool` / `service` / `agent` 包内纯逻辑与 SQLite 契约测试 | 开发中 + `make ci` | 全绿；核心改动函数/改动行 ≥90%；无「调用一下不报错」空测 |
| L2 确定性链路（Go） | scripted LLM + 真实 Orchestrator/Registry/Repo：直连 `push_card`、SSE `tool_result`、`done.artifacts`、`artifacts_json`、plan/无痕闸口、worker `task.writes` | 开发中 + `make ci` | 请求/事件/落库断言全部符合 §4 用例 |
| L3 客户端纯逻辑（Swift） | `LocalArtifactsCoreTests`：3 个 producer + WorkerWriteCards；`swift test` | 开发中 + 提交前 | 全绿；`ChatViewModel` 内分支不在 SwiftPM 包内，由 typecheck + L4 真机兜底 |
| L4 隔离真实 LLM smoke | 临时 SQLite + 独立端口 + 真实 LLM/Embedding key，curl SSE 验证 4 类 `push_card`、worker push、不滥用推卡 | 开发完成后由 agent 执行；key 不可用记未验 | 模型实际调用 `push_card`（不是写操作）；事件/落库符合预期；日志无报错 |
| L5 macOS 真机冒烟 | 用户在 Xcode 构建最新客户端（agent 不跑 xcodebuild），连接 dev/测试环境 | 开发完成后 1 次真机往返 | 4 类卡片出现、可点、重载仍在；worker push 出卡；普通查询/创建不重复出卡 |
| L6 门禁 | `make ci`、覆盖率、`swift test`、typecheck、`gofmt`/gitleaks | 交付前 | 全绿；总覆盖率 ≥80%、核心 ≥90%；不写 prod 本地 SQLite、不部署 |

---

## 2. 覆盖率口径与统计方法

- **总门槛**：`make ci` 的 `COVER_MIN=80%` 继续满足。
- **核心门槛：改动行与核心函数均 ≥90%**，统计范围：
  - `server/internal/tool/document.go` / `document_crud.go` 或 `document_query.go`（`pushDocumentCard` 及 Execute 分支；schema/只读声明常量）
  - `server/internal/tool/html_artifact.go` / `html_artifact_manage.go`（`pushHTMLCard`、Execute、ReadOnlyFuncs）
  - `server/internal/tool/bookkeeping.go` / `bookkeeping_query.go`（`pushBillCard`、Execute、ReadOnlyFuncs）
  - `server/internal/tool/record_memory.go`（构造 nil panic、`push_card` 无痕/校验/查询/错误分支）
  - `server/internal/service/bill_repo.go`（`GetBill` not-found 包装分支）
  - `server/internal/tool/main_loop.go`（`MainLoopPartialFuncs`、描述、现有 helper 改动）
  - `server/internal/agent/worker_writes.go`（push_card 提炼、`Action=pushed`、`hasWrite` 分池配额筛选）
  - `server/internal/agent/orchestrator_persist.go`（`artifactRefsFromResults` 分支）
  - `server/internal/agent/annotation_reply.go`（过滤 `push_card` 的纯 helper）
- **豁免**：`appinit/tools.go` 签名接线、`tool/subagent.go` 注释、`worker.go` 纯文案常量、`text/template` 类字面量；如 cover 显示有可执行语句则按实际覆盖补测，不按「豁免」掩盖业务分支。
- **统计方法（同既有 test-plan 口径）**：
  1. `cd server && TZ=UTC PATH="$(go env GOROOT)/bin:$PATH" go test ./... -count=1 -coverprofile=data/coverage.out`。
  2. `go tool cover -func=data/coverage.out` 过滤上述文件/函数，输出逐函数百分比。
  3. 改动行覆盖率：对每个核心生产文件 `git diff -U0 main -- <file>` 取 `+` 行号集合，与 `coverage.out` cover block 相交；`改动行可执行语句覆盖率 = Σ(numStmts|count>0) / Σ(numStmts)`；纯注释/空行/结构体字段/常量列明豁免。
  4. 未覆盖分支逐条说明原因；业务分支（任何新 if/else、错误分流、无痕闸口、配额筛选）零容忍，必须有测试。
- **断言口径**：钉精确返回值/JSON key 集/错误文案/数据库行前后不变/事件 payload/落库 artifacts_json/请求 tools 字节；禁止只验 `Success==true` 或「不 panic」。

---

## 3. 夹具与环境约定

### 3.1 Go L1 夹具（`tool` / `service`）

- SQLite 内存库或 `t.TempDir()/*.db`，`AutoMigrate`：`Document`、`Artifact`、`Bill`、`UserMemory`、`Conversation`（无痕检查）；沿用既有 helper：`setupDocumentToolWithDB`、`setupArtifactTool`、`setupBookkeepingWithDB`；新增 `setupRecordMemoryToolWithDB`（注入 `service.NewUserMemoryRepo(db)` + 可控 `ephemeralCheck`，复用现有 `fakeRecordRunner`）。
- 种子 helper：`seedDoc(t, db, id, userID, title, tags, content, status)`、`seedArtifact(... source_html 大文本, deleted_at)`、`seedBill(... status)`、`seedMemory(...)`；双用户种子用于越权断言；`seedConversation(convID, ephemeral bool)`。
- 只读断言：调用前后用 `SELECT` 重新读同一行比较 `UpdatedAt` / 关键字段 / 行数；或使用 GORM callback 记录写操作（有写即失败）。
- 错误注入：关闭 `sqlDB`、`DropTable` 或注入 fake repo（如 `BillRepo.GetBill` 不可注入时用删表/关库）；`log.SetOutput` 捕获日志并在 defer 恢复；断言 `log` 含上下文且工具返回可读中文错误。
- `ephemeralCheck` 报错 fail-closed：用可控闭包让 checker 返回 true / error，并用 GORM query spy（`After("gorm:query")` 按目标表计数）断言 `user_memories` 查询次数为 0；删 `user_memories` 表只用于 T-PUSH-09 的 `push_card` DB 错误分支，不用于制造 checker 报错。
- `BillRepo.GetBill`：`errors.Is(err, gorm.ErrRecordNotFound)` 断言 not-found/已作废均成立，错误串仍含 `bill not found`；关库后的错误不满足 `ErrRecordNotFound`。

### 3.2 Go L2 夹具（`agent`）

- 沿用 `ephemeralMockTool` / `governanceStubTool` 构造带 `push_card` 与 `readOnly` 声明的 stub；请求级测试沿用 `newRequestCatalogRegistry`、`toolDefsJSON`、`mkLlmChatReq`、`newCatalogTestRegistry`、`productionLikeRegistry`；所有 stub 的 `fns` 加 `push_card` 并补只读声明，golden 同步更新。
- Orchestrator 链路：用 `orchestrator_streaming_test.go` 的 `mockLLMClient`（实现流式 `Chat`，按队列返回 `mockLLMResponse` 事件/原生 function call/final 文本）或 `orchestrator_coverage_test.go` 的 `covRecordingLLM`（额外记录每次 `ChatRequest`）；不要用 `syncMockLLM`（其 `Chat` 返回 `mock: Chat not implemented`，只适合 `ChatSync`）。需要 `ChatRequest` + 流式响应同时可用时新建一个薄包装 mock（委托 `mockLLMClient.Chat` 并记录请求）。`events` 用带缓冲 channel 收集 `tool_call`/`tool_result`/`done`；SQLite 临时库装配真实 `DocumentRepo`/`ArtifactRepo`/`BillRepo`/`UserMemoryRepo`，`SetArtifactsJSON` 用既有 `covMsgRepo` 或 recording repo 捕获。
- worker 链路：复用 `subagent_test.go` 的 `newSubAgentOrchestrator` 或直接构造 `ToolCallLog` 列表测 `collectWorkerWrites` + `artifactRefsFromResults` 串联；worker LLM 也由 scripted mock 返回 `document.push_card` / `html.push_card` 工具调用。
- 批注回复：新增 filter helper 的纯单测（stub/真实 `ReadOnlyToolDefinitions` 输出）；如接入成本低，用 mock LLM 捕获 `AnnotationReplier` 实际请求 `Tools` 断言无 `push_card`。

### 3.3 Swift L3 夹具

- `cd client/xHelper && swift test`（至少 `--filter LocalArtifactsCoreTests` 覆盖改动包）。
- 更新 `MemoryArtifactProducer.ref` 所有调用点（Swift 测试 + `ChatViewModel`）为新签名 `ref(function:args:data:)`。
- 纯逻辑测试直接构造字典，不依赖网络/UI；`ChatViewModel` 的 `.toolResult` html 分支不在 SwiftPM target 内，不硬塞测试；由 `swiftc -typecheck`（macOS/iOS，带项目真实 flags）+ L5 真机冒烟验证。

### 3.4 L4 隔离真实 LLM smoke 环境

- 临时配置与数据根：把 `server/conf/config.yaml` 和 `server/conf/config.test.yaml`（已是 `db.driver: sqlite`、`registration_enabled: true`）复制到临时 `XHAN_CONF_DIR`，设 **`APP_ENV=test`**（默认 `dev` 会走 MySQL）；设 `XHAN_LOCAL_DATA_ROOT=/tmp/xhan-pushcard-smoke-$$`（sqlite 下覆盖 `db.database` 与图片目录）、`XHAN_SERVER_PORT`（或 `XHAN_LOCAL_PORT`）避开 8080、`XHAN_DISABLE_BACKGROUND_TASKS=true`。**禁止 `APP_ENV=local`、禁止写 `~/Library/Application Support/xhanHelper/xhan_helper.db` 与 `server/data/xhan_helper.db`**。
- 密钥与注册白名单：在 `server/` 下加载 `server/.env` 仅导出真实 `LLM_API_KEY` / `EMBEDDING_API_KEY`（以及需要的 `LLM_BG_API_KEY`）到环境变量；临时配置保留 `${VAR}` 占位符，不写明文；不要 `XHAN_LOCAL_TOKEN` 等本地实例变量。**必须导出非空 `ALLOWED_USER=<临时用户名>`**（或临时 `config.test.yaml` 写非空 `server.allowed_users: [<临时用户名>]`；空列表不会覆盖 base 的 `${ALLOWED_USER}`，未导出时注册会被 `username not in allowlist` 拒绝），后续用该用户名注册/登录。
- 启动与验收：临时目录生成 SQLite 并 `AutoMigrate`（或起服务后注册/登录），用临时账号注册/登录获取 Bearer（临时库 `registration_enabled: true`），通过 SQL/接口种一条文档、一页灵阅、一笔账单、一条记忆；curl `POST /api/chat`（`-N` 读 SSE）；检查 `tool_call`/`tool_result`/`done` 帧、消息表 `artifacts_json`、文档/账单/记忆行无变化、服务端日志无 `[orch]`/工具报错。脚本 `trap cleanup` 杀临时进程、删临时配置/库/二进制目录，不碰 prod/开发共享库。

### 3.5 L5 真机冒烟环境

- 用户在 Xcode 构建最新 macOS 客户端，连 dev/测试环境（不碰本地 prod 库）；用测试账号/测试数据。证据：聊天截图（卡片出现、点击跳转、重载后仍在）+ 服务端日志 excerpt（显示 `tool exec: document.push_card success=true` 等、无报错）。若用户无法构建/验证，记录「未验 + 原因」，不伪造。

---

## 4. 测试用例清单

### 4.1 四个 `push_card` 工具契约与只读性（T-PUSH）

| ID | 测试 | 关键断言 |
|---|---|---|
| T-PUSH-01 | Schema / 只读声明 / Catalog 不变 | 4 个工具 `Functions()` 含 `push_card`：`Display=="推送卡片"`，参数单必填（`document`/`bookkeeping`/`record_memory` 为 `id`，`html` 为 `artifact_id`，与设计 §2.1 表格一致），无其他参数；`ReadOnlyFuncs()["push_card"] == true`；`Catalog().Funcs` 与既有 golden 完全不变（不把 push_card 塞进 Catalog）；真实部分 registry `ValidateAll()` / `ValidateMainLoopPartialFuncs()` 不 panic；Description 含设计 §2.1 原文边界句（「只在用户明确要看某条内容的卡片/可点入口」「不要为了出卡去修改或新建记录」「不知道 id 时先用列表/检索函数找」的固定快照断言） |
| T-PUSH-02 | `document.push_card` 成功字段 + 不写库 | 种子文档（title/tags/长正文）；返回 data 的 key 集**恰为** `{id,title,tags,preview}`；`preview == util.TruncateContent(content, 100)`：短正文原样，长正文为前 100 rune + `...`（总 103 rune，不写「≤100 字」）；空标签文档返回 `tags:""` 且在 JSON 中保留该键；`content`/`audience`/`conversation_id` 不出现；调用前后 DB 行（含 `UpdatedAt`）完全不变、文档行数不变 |
| T-PUSH-03 | `document.push_card` 失败/隔离 | 缺 `id`/空串报校验错误且不查库；不存在/已删除/回收站 status → 「文档不存在或已移入回收站」；他人文档同文案；DB 错误（关库/删表）→ 返回可读错误、日志记录一次、不吞 |
| T-PUSH-04 | `html.push_card` 成功字段 + 不写库 | 种子 artifact（`source_html`/`HTML` 大文本）；data key 集恰为 `{artifact_id,type,title,summary}`，`type=="html"`，不含 HTML/SourceHTML/tags/policy_version；调用前后 DB 行不变；经 `ProjectionWrapper` 时按原样透传（无投影规则改动） |
| T-PUSH-05 | `html.push_card` 失败/隔离 | 缺 `artifact_id` 校验错误；软删除（`DeletedAt` 置值）/不存在/他人 artifact → 「页面不存在或已被删除」；DB 错误日志 + 可读错误 |
| T-PUSH-06 | `bookkeeping.push_card` 成功字段 + 不写库 | 种子 Bill 含 remark/date/owner/consume_type/pay_type；返回 data key 集恰为 `{id,category1,category2,item,amount}`，金额/分类/条目值正确；不出现 remark/date/owner/status 等；DB 行不变；不调用任何写方法 |
| T-PUSH-07 | `bookkeeping.push_card` 失败/隔离 | 缺 `id`；不存在/已作废 `status=2`/他人账单 → 「账单不存在」；DB 错误与 not-found 分流（错误日志含原始 err，文案仍中文可读） |
| T-PUSH-08 | `record_memory.push_card` 成功字段 + 不写库 | 种子 UserMemory（带 facts/raw_json/tags）；data key 集恰为 `{id,topic,memory_value}`，`memory_value` 与库一致，不返 facts/raw_json/event_id；DB 行不变、不调用 runner |
| T-PUSH-09 | `record_memory.push_card` 失败/隔离 | 缺 `id`；不存在/已硬删/他人记忆 → 「记忆不存在或已删除」；DB 错误日志 + 可读错误；`NewRecordMemoryTool(..., nil)` 既无 checker 也新增 nil memRepo 均 panic；既有 `record_memory` 构造调用全部更新 |
| T-PUSH-10 | `record_memory.push_card` 无痕闸口 | `ephemeralCheck` 返回 true → 错误含「无痕会话不展示记忆」/设计中文文案，且不查 `user_memories`、不调 runner；checker 返回 error → fail-closed 拒绝、日志记录、不查记忆；`ConvID==""` 跳过检查正常读取；普通会话 false 正常读取。测试同时给旧 `record_memory` 写路径做回归（无痕仍拒写、普通仍写） |
| T-PUSH-11 | 参数校验与坏 JSON | 4 个工具分别测缺失参数、空串、类型错误（id 为数字）、畸形 JSON → 校验/解析错误，不触库；`document.push_card` 用旧参数名 `artifact_id` 必报错，`html.push_card` 用 `id` 必报错（钉死参数名契约） |
| T-PUSH-12 | `BillRepo.GetBill` 包装兼容 | 既有 `TestGetBillNotFound` / `TestGetBillWrongUser` / `TestGetBillExcludesCancelled` 更新后断言：错误串仍含 `bill not found`；`errors.Is(err, gorm.ErrRecordNotFound)` 为 true；正常账单仍返回；关库/坏 SQL 错误不满足 `ErrRecordNotFound` 且向上返回 |

### 4.2 主循环白名单 / 请求体 / 计划模式（T-ML）

| ID | 测试 | 关键断言 |
|---|---|---|
| T-ML-01 | 白名单矩阵 | `tool.MainLoopAllowsServerFunc("document","push_card")`、`("html","push_card")` 为 true；既有 allowed 不变；denied 仍含 `get_document`/`create_document`/`html.get`/`html.patch`/`web.search`；`agent.mainLoopAllowsServerTool` 对 `bookkeeping.push_card`/`record_memory.push_card` 为 true（整工具放行），对 `document.create_document`/`html.patch` 为 false |
| T-ML-02 | `PartialMainLoopToolDefs` 精确集合 | 函数数与顺序：document=`[query_documents,list_documents,list_tags,push_card]`（4）、html=`[list,list_tags,push_card]`（3）、image 仍 2；工具 Description 含新措辞「主循环仅开放只读函数，正文读写与其余操作通过 task 工具组调用」且不再含旧「列表/查询函数」；JSON 字节稳定、与注册顺序无关；JSON 含 `push_card` 参数必填名；仍不泄露 `get_document/create_document/get/patch/create/delete`；与旧 golden 的预期 diff = 3 处 Description 措辞变化（document/html/image 都走通用描述）+ 2 处 push_card 函数新增 |
| T-ML-03 | 能力目录直达行 golden | `mainLoopDirectCallLine(realPartialRegistry())` 精确等于：`主循环已直接下发（可直接调用，不必派 task）：document.query_documents、document.list_documents、document.list_tags、document.push_card；html.list、html.list_tags、html.push_card；image.list_images、image.search_images`；重复调用一致；`promptbuilder/tool_catalog_test.go`、`tool/worker_catalog_test.go` 的 golden 同步更新且仅该行变化 |
| T-ML-04 | 启动校验 panic 分支 | `realPartialRegistry().ValidateMainLoopPartialFuncs()` 通过；stub `document.push_card` 缺失（未在 Functions）→ panic `references undefined function: document.push_card`；声明了但 `ReadOnlyFuncs` 未标 true → panic `must be read-only: html.push_card`；`ValidateAll` 同样覆盖 |
| T-ML-05 | 执行层 guard（work / plan） | `enforceMainLoopTools=true` 的 `executeConcurrently`：伪造 `document.push_card` / `html.push_card` 正常执行成功；`document.create_document` / `html.patch` 被拒且错误含「主循环无权调用工具」+ task 提示；`bookkeeping.push_card` / `record_memory.push_card` 放行。plan 模式：4 个 `push_card` 经 `Registry.ExecuteByName` 只读校验放行并真正执行；同工具写函数（document create/update、html create/patch/delete、bookkeeping create_bill、record_memory.record_memory）返回计划模式只读错误 |
| T-ML-06 | 请求级工具边界与缓存稳定 | `newRequestCatalogRegistry`（stub 补 push_card 与只读）→ `PromptBuilder.Build` → `mkLlmChatReq`：work/plan `SystemPrompt` 与 `Tools` 字节完全一致；请求 `tools` 的 document/html 含 push_card，bookkeeping/record_memory 整工具含 push_card（补该两工具 stub 时必须断言）；不含 `get_document/create/patch/delete` 等写函数；`tool_excludes=["document"]` 时请求体无 document 及其 push_card，但能力目录仍列出 document；`worker_test.go` 的 MainLoopPartialFuncs 结构回归更新为新表 |
| T-ML-07 | 夹具与元数据回归 | `tool/worker_catalog_test.go` 的 `expectedProductionEntries`/`Catalog().Funcs` 镜像仍与真实工具一致（push_card 不进 `Catalog().Funcs`，但真实 `Functions()`/只读声明供派生）；`tool_metadata_test.go` 等既有 metadata 测试全绿；注册/校验流程真实工具零 panic |

### 4.3 批注回复只读工具过滤（T-ANN）

| ID | 测试 | 关键断言 |
|---|---|---|
| T-ANN-01 | 过滤 helper 纯逻辑 | 输入含多工具多函数的 `[]llm.ToolDefinition`：所有名为 `push_card` 的函数被移除；其余函数名/顺序/描述不动；某工具过滤后函数为空则整条工具丢弃（如仅含 push_card 的 `record_memory`）；不修改入参切片/底层元素；幂等 |
| T-ANN-02 | 与真实 `ReadOnlyToolDefinitions` 联调 | 用 stub registry（document/html/bookkeeping/record_memory 均声明 push_card 只读，另含原有只读函数）构造 `ReadOnlyToolDefinitions()`：原始结果含 4 个 push_card；经批注过滤后结果不含任何 `push_card`、不含 `record_memory`，document/html/bookkeeping 保留原只读函数集合；`filterToolDefs` 既有 `tool_excludes` 行为不变 |
| T-ANN-03 | 批注回复请求侧（可选但优先） | 用 mock LLM 捕获 `AnnotationReplier` 请求的 `Tools`：无 `push_card`、无 `record_memory`，其余只读工具仍在；`TestAnnotationReplier_FollowupOrderStable` 回归绿 |

### 4.4 worker writes 提炼 / 合并 / 分池上限（T-WW）

| ID | 测试 | 关键断言 |
|---|---|---|
| T-WW-01 | document push_card 提炼 | `writeLog("document","push_card",{"id":"d1"},{"id":"d1","title":"旧文","tags":"a，b","preview":"摘要\n 多行"})` → 1 条 `Kind=document ID=d1 Action="pushed"`；Title/Tags/Preview 正确，Tags 非 nil；空 tags `""` 产出 Tags 非 nil 且 `*Tags==""`，JSON 序列化保留 `"tags":""`；Preview 走 `workerPreview`（折叠空白 + ≤200 字 + `...`） |
| T-WW-02 | html push_card 提炼 | `html.push_card` 成功 data `{artifact_id:"a1",type:"html",title:"页",summary:"摘要"}` → `Kind=html ID=a1 Action="pushed"`，Title/Summary 正确；空 summary 不崩 |
| T-WW-03 | 跳过坏输入 | push_card 失败结果（Success=false）、坏 JSON、缺 id/空 id、data 缺 `artifact_id`、非 push 读函数（get/list/query）均不产出 write；与既有跳过测试合并/新增 |
| T-WW-04 | 合并序列 | `create→push` 同 id：1 条，Action=pushed，字段取 push 的权威 title/tags/preview；`push→update/patch` 同 id：1 条，Action=updated，字段取后写且非空字段覆盖规则不变；`push→push` 同 id：1 条 Action=pushed 后写覆盖；document 与 html 各覆盖一组；html push 后 patch 空 summary 保留旧 summary 规则不变 |
| T-WW-05 | 配额分池（核心） | 25 条真实 update → 截 20（既有回归）；20 条不同 push + 1 条后续真实 update → 真实 update 必须保留、纯 push 截到 `workerPushMax=10`、总 11 条，纯 push 取首次出现前 10；纯 25 条 push → 截 10；`write→push` 同 id 计入真实写池（20 个此类 id 全部保留，不被 push 10 截断）；10 纯 push + 20 真实写 = 30 条都保留；超限丢弃有日志（捕获 log 断言含丢弃信息，不静默）；workerPushMax 常量值断言 10、workerWriteMax 20 |
| T-WW-06 | 协议字段序列化 | `tool.WorkerWrite{Kind:"html",ID:"a1",Action:"pushed",...}` JSON 含 `"action":"pushed"`；`Action` 注释扩展但字段不变；既有客户端解析不依赖 action 的回归在 T-SWIFT-04；`task` 的 `tool_result` 事件带 `writes`（`json:"-"` 不落主循环文本/DB）回归 |
| T-WW-07 | worker 引导与工具面 | `contentPlaybook` 含 `document.push_card` / `html.push_card` 引导与「不要为了出卡去修改内容或新建页面」文案（固定子串断言）；worker content 组工具定义含 document/html `push_card`，worker 工具集不含 bookkeeping/record_memory（其 push_card 仅主循环可用） |

### 4.5 服务端 artifact 引用与持久化（T-ART）

| ID | 测试 | 关键断言 |
|---|---|---|
| T-ART-01 | `artifactRefsFromResults` 直连 | `html.push_card` 成功 → 产 1 条 `ArtifactRef{ID,Type:html,Title,Summary}`；`html.get/list` 仍不产；`html.patch` 仍产；`document.push_card`/`bookkeeping.push_card`/`record_memory.push_card` 不产；失败 `html.push_card` 不产；既有测试改名/扩展为 create/patch/push_card 三例 |
| T-ART-02 | task writes 产 artifact | `WorkerWrite{Kind:html,Action:"pushed"}` → ref；document pushed → 不产；空 id → 不产；与 create/update 混合同 id 去重留一条（`mergeArtifactRefs` 既有行为回归）；`compactArtifactRefs` 仍只存 id/type |
| T-ART-03 | Orchestrator 落库链路 | 用既有 `TestOrchestrator_RunReActLoopPersistsArtifactsAndImageCards` 夹具走 scripted `html.push_card`：`done` 事件 `artifacts` 含该 ref、`SetArtifactsJSON` 写入 `artifacts_json`、DB 中 artifact 行未被修改、消息 tool_result 的 LLM 内容仅含卡片元数据；document push 不触发 `SetArtifactsJSON` 新卡；`attachArtifacts` 重载展开回归（既有测试或补一条） |

### 4.6 客户端纯逻辑（T-SWIFT）

| ID | 测试 | 关键断言 |
|---|---|---|
| T-SWIFT-01 | `DocumentArtifactProducer` push_card | `function:"push_card", args:["id":"d1"], data:["id":"d1","title":"旧文档","tags":"技术，Go","preview":"摘要"]` → patch id/title/tags=`["技术","Go"]`/preview 折叠；`tags:""` → `[]`（区别 nil）；data 缺 preview/title 时对应字段 nil（不取 args 当内容）；缺 id/空 id → nil；`get_document`/`query_documents` 仍 nil；`create_document`/`update_document` 既有全部用例回归绿 |
| T-SWIFT-02 | `BillArtifactProducer` push_card | `function:"push_card"` + data（仅 id/category1/category2/item/amount 轻量字段）→ BillRef 全部字段与展示文案正确（含两级/单级/空分类回退、amountText 分位）；无 data/缺 id → nil；`query_bills`/`get_bill_by_id`/未知函数仍 nil；既有 create/update 用例回归绿 |
| T-SWIFT-03 | `MemoryArtifactProducer` 新签名 | 全部调用点改为 `ref(function:args:data:)`；`push_card` 从 data 取 `id/topic/memory_value`（无 `action` 字段也出卡，不读 args 的 topic/summary）；data 缺 memory_value 或 id → nil；`record_memory` 仍只认 `action=add/update`，旧服务端回退 args 的既有用例保持；`confirm/none/delete` 仍 nil |
| T-SWIFT-04 | `WorkerWriteCards` pushed | `action:"pushed"` 的 html write → `htmlCard` 字段正确；document write（含空 tags `""`）→ `documentPatch` 正确；既有 created/updated/未知 kind 用例回归绿 |
| T-SWIFT-05 | 合并/去重纯逻辑回归（补用例） | 同 id 文档 push patch 与本轮既有 `DocumentRef` 合并（title/tags/preview 覆盖、空 tags 清空）；同 id 灵阅 push 的 `appendArtifactRef` 合并保留一条最新；`ChatCardDedupe.lastOwner`/`lastCardOwner` 对同 id 迁移到最新消息的行为不变（用既有 helper 测试补 push 等价场景；若 helper 在 App target 不可测则在真机 smoke 验证并注明） |
| T-SWIFT-06 | `ChatViewModel` 分支（非单测） | `.toolResult` 对 `pending.tool=="html"` 的 `create|patch|push_card` 成功结果都走 `appendArtifactRef`；是否调 `reloadIfOpen` 不作硬断言（设计允许 reload 均可，倾向于只对 create/patch reload；worker writes 路径仍会 reload）；document/bookkeeping/record_memory 三条 producer 调用签名同步；本文件无 SwiftPM 单测，靠 `swiftc -typecheck`（macOS+iOS）+ L5 真机验证 |

### 4.7 确定性链路（T-CHAIN，L2）

| ID | 测试 | 关键断言 |
|---|---|---|
| T-CHAIN-01 | scripted LLM 直连 4 类 push | 依次脚本调用 `document.push_card`/`html.push_card`/`bookkeeping.push_card`/`record_memory.push_card`（每轮或同一轮多调用）：`tool_call`/`tool_result` SSE 事件 `success:true` 且 data 为轻量卡片字段；下一轮 LLM 收到 `role=tool` 结果含该字段；文档/账单/记忆 DB 行前后一致；无 `writes` 字段；工具成功后最终回复正常 `done` |
| T-CHAIN-02 | html push 的 artifacts 端到端 | scripted `html.push_card` 轮次：`done` 事件 `artifacts` 含 ref；消息表 `artifacts_json` 写入；`source_html`/`HTML` 不进事件与 LLM 上下文；重载读取消息附 artifacts（`attachArtifacts`）；同轮 task writes `pushed` html 与直连 push 同 id 合并为一条 |
| T-CHAIN-03 | 无痕会话防御纵深 | 无痕会话请求工具定义不含 `record_memory`；脚本强制模型发出 `record_memory.push_card`（模拟历史/幻觉）：执行结果失败、错误为无痕拒读、tool_result/消息中不含记忆内容、DB 无变更、日志记录；`document/html/bookkeeping.push_card` 在无痕会话仍可只读推送（若设计/现有 exclude 未排除它们，按设计语义断言） |
| T-CHAIN-04 | plan 模式整链路 | plan 模式脚本调用 `document.push_card` / `html.push_card` 成功并出卡；同轮脚本调整工具写函数 `bookkeeping.create_bill` / `record_memory.record_memory` 被计划模式只读校验拦截（错误为计划模式只读提示）；调不在主循环白名单的 `html.patch` / `document.update_document` 在主循环 guard 就被拦截（错误为「主循环无权调用工具」，不是计划模式提示；计划模式只读拦截已在 T-ML-05 用 `Registry.ExecuteByName` 覆盖）；plan/work 请求 Tools 字节一致（T-ML-06 回归） |
| T-CHAIN-05 | worker task writes 整链路 | 最小 Orchestrator + scripted worker LLM：父模型调 `task(tools:["content"])`，worker 子会话调用 `document.push_card` 与 `html.push_card`；父 `task` tool_result 的 `writes` 含 2 条 `action:pushed`；父 `done` artifacts 含 html ref；document 不进 artifacts；worker 失败/部分完成场景按现有 writes 收集规则保留成功 push（结合 `worker_writes_test` 覆盖） |
| T-CHAIN-06 | 同 id 多来源去重 | 直连 `html.push_card` a1 + task writes html a1（pushed）同轮：artifacts 合并为一条、标题摘要以较后写入为准（既有 `mergeArtifactRefs` 规则）；document 直连 push d1 与本轮 task write d1 不产生重复 artifact；`lastCardOwner` 客户端行为由 T-SWIFT-05/L5 覆盖 |

### 4.8 真实模型趋势与真机冒烟（T-SMOKE，L4/L5）

| ID | 场景 | 通过标准 |
|---|---|---|
| T-SMOKE-01（L4） | 隔离后端真实 LLM：4 类记录各一条，依次发「把 XX 的卡片发我」类请求 | SSE 中出现对应 `tool_call` 工具名为对应工具 `push_card`（不是 update/create/patch）；`tool_result` 成功且字段正确；html 有 `done.artifacts`；记录 DB 行未修改；日志无报错。真实 key 不可用则记「未验 + 原因」 |
| T-SMOKE-02（L4） | 普通查询/「看一下 XX 内容」不要求卡片 | 模型不调用 `push_card`（或至少不无故刷卡）；没有额外卡片；创建/修改后仍自动出卡且无重复 push |
| T-SMOKE-03（L4） | worker 任务：「让子任务把已有文档/灵阅推给我」 | 父 `task` `tool_result.writes` 含 `action:pushed`；html 进 `done.artifacts`；日志无越权/解析错误 |
| T-SMOKE-04（L5） | macOS 真机：文档卡 push | 卡片出现且标题/标签/摘要正确；点击打开对应文档；重载对话后仍在；同一文档旧卡位置迁到最新轮（若构造旧卡场景） |
| T-SMOKE-05（L5） | macOS 真机：灵阅卡 push | 卡片出现、标题/摘要正确；点击右栏打开对应页面；重载后仍在（artifacts_json 展开）；右栏是否因 push 被重拉不作硬要求（设计允许，worker 路径会重拉），只要求内容正确不报错 |
| T-SMOKE-06（L5） | macOS 真机：账单卡 / 记忆卡 push | 账单卡条目/金额/分类正确可点；记忆卡 topic/正文正确可点；重载后本地卡片仍在（LocalToolResultStore）；无崩溃 |
| T-SMOKE-07（L5） | macOS 真机：worker push 与 plan 模式 | 派 worker 推已有文档/灵阅 → 主对话出现对应卡、重载仍在；plan 模式让模型推已有卡片 → 卡片出现且不产生写操作 |
| T-SMOKE-08（L5） | macOS 真机：异常与日志 | 推不存在 id / 无权限记录 → 工具失败提示、不出卡、不崩溃；全程日志无 `main-loop tool guard` 越权误报、无解析/panic |

### 4.9 门禁与交付检查（T-GATE）

| ID | 检查 | 通过标准 |
|---|---|---|
| T-GATE-01 | 后端全量门禁 | `cd server && make ci` 全绿；覆盖率报表满足总 ≥80%、核心改动 ≥90%；无新增静态检查/格式问题 |
| T-GATE-02 | 客户端检查 | `cd client/xHelper && swift test` 全绿；macOS 与 iOS 各跑一次带真实 flags 的 `swiftc -typecheck`（参考 AGENTS.md 命令，含 `-default-isolation MainActor -D DEBUG`、macOS/iOS target 与桥接头规则） |
| T-GATE-03 | 范围与安全 | 无新依赖/配置/模型/SSE 事件/HTTP 接口/Db migration；不改 `Catalog().Funcs` golden 以外的无关产物；不写 prod 本地 SQLite、不部署；提交前 `gitleaks` 自查；设计文档相关「后续变更」在实现交付时同步（非本测试方案范围） |
| T-GATE-04 | 未验登记 | 任何未执行项（真实 LLM key 缺失、真机用户未构建、某分支不可测）在交付记录明确写「未验 + 原因」，不写成通过；已执行项贴命令/日志/截图证据路径 |

---

## 5. 执行顺序与失败处理

1. 评审：本测试方案经 reviewer 子智能体 3 轮只读评审（最终 PASS，记录见 `docs/code-review/push-card/2026-12-22-test-plan.md`），已落盘并在 `docs/design/push-card/design.md` §5 链接。
2. 实现中：先补齐夹具与 T-PUSH/T-ML/T-ANN/T-WW/T-ART/T-SWIFT 纯逻辑单测，再跑 T-CHAIN；红→绿后跑 T-GATE-01/02。
3. 开发完成：agent 跑 L4 隔离 smoke（不可用记未验），然后 1 次 macOS L5 真机冒烟（用户构建/配合），回填执行记录（建议在 test-plan.md 末尾追加 §6 执行记录：日期、commit、命令结果、覆盖率表、未验原因与证据）。
4. 任一确定性测试失败即阻塞；禁止以「只调用不报错」、只验 HTTP 200、或跳过/删除既有断言来过关；修改既有 fixture 时只允许按新契约更新期望值，不得删掉覆盖的场景。

---

## 6. 其他口径备忘

- 参数名已消歧（设计 §2.1）：`document`/`bookkeeping`/`record_memory` 用 `id`，`html` 用 `artifact_id`；设计表格、测试方案与客户端/测试保持一致。
- `document.push_card` 返回的 `tags` 是逗号分隔字符串（与现有 `document` 写结果一致）；Swift `DocumentArtifactProducer` 的 push 分支必须走 `parseTags` 且不得从 args 回退内容字段。
- `record_memory.push_card` 在无痕会话的 `ephemeralCheck` 行为需与既有 `record_memory` 完全一致（`ConvID==""` 跳过检查、报错 fail-closed）。
- worker 配额分池的「合并后筛选」细节：同 id 是否计入写池取决于 `hasWrite`，需覆盖 `write→push`、`push→write`、纯 push 触发上限的精确组合。

---

## 6. 执行记录（2026-12-22）

### 6.1 提交与评审

- 开发完成提交：`959bfccf feat(push-card): 四类工具只读 push_card 主动推送卡片`
- 评审通过提交：`2ec20dee docs(design): push-card 代码评审通过记录并清理未使用测试辅助函数`
- 方案评审：设计 `docs/code-review/push-card/2026-12-22.md`（2 轮 PASS）、测试方案 `docs/code-review/push-card/2026-12-22-test-plan.md`（3 轮 PASS）。
- 实现评审：`docs/code-review/push-card/2026-12-22-impl.md`（第 1 轮 MINOR 仅 3 条 P3；第 2 轮 PASS）。两条死代码 P3 已顺手删除，执行记录随本提交落盘。

### 6.2 本地门禁（最终提交前重跑）

| 检查 | 命令 | 结果 |
|---|---|---|
| 后端全量门禁 | `cd server && make ci`（build + vet + 覆盖率） | exit 0；总覆盖率 **86.02%**（≥80%） |
| 核心改动覆盖率 | `go tool cover -func` + `git diff -U0 dc4f97f4` 与 coverage block 相交 | 改动行 **142/142 语句 = 100%**；核心改动函数全部 **100%**（`pushDocumentCard`/`pushHTMLCard`/`pushBillCard`/`pushMemoryCard`/`collectWorkerWrites`/`documentWorkerWrite`/`htmlWorkerWrite`/`mergeWorkerWrite`/`artifactRefsFromResults`/`stripToolsPushCard`/`GetBill`/`checkEphemeral`/`recordMemory`/`main_loop.go` 各 helper） |
| 客户端纯逻辑 | `cd client/xHelper && swift test` | exit 0；682 个测试用例通过（`LocalArtifactsCoreTests` 覆盖 T-SWIFT-01..05） |
| macOS typecheck | `xcrun swiftc -typecheck -sdk macosx -target arm64-apple-macos26.3 -default-isolation MainActor -D DEBUG -import-objc-header xHelperMac-Bridging-Header.h -I <DerivedData>/Build/Products/Debug Shared/** xHelperMac/*.swift xHelperMac/CEF/*.swift` | exit 0，0 error（仅既有 warning） |
| iOS typecheck | 同上换 iphonesimulator / `arm64-apple-ios26.0-simulator` / `-I <DerivedData>/Index.noindex/Build/Products/Debug-iphonesimulator` / 源集 `Shared/** App.swift`（不带桥接头） | exit 0，0 error（仅既有 warning） |
| 密钥/格式 | gitleaks pre-commit 钩子 + `gofmt` 钩子 | 无泄露、格式通过 |

### 6.3 L1–L3 确定性测试（均已执行通过）

- `server/internal/tool/push_card_test.go`：T-PUSH-01..09/11/12（四工具契约、只读、字段精确集合、不写库、越权/已删/作废、错误分流与日志、`ProjectionWrapper` 透传、参数名契约）、T-PUSH-10 的无痕/ checker 报错/空 convID/普通会话分支（`record_memory_test.go`）、`BillRepo.GetBill` not-found 包装与 DB 错误分流（`service/bill_repo_test.go`）。
- `server/internal/tool/main_loop_test.go`、`server/internal/agent/main_loop_tools_test.go`、`tool_catalog_request_test.go`、`promptbuilder/tool_catalog_test.go`、`tool/worker_catalog_test.go`：T-ML-01..07（白名单、部分定义精确集合与旧 golden diff、能力目录行、校验 panic、guard/plan 只读、请求体字节稳定、fixture/metadata 回归）。
- `server/internal/agent/annotation_reply_test.go`：T-ANN-01..03（纯过滤 helper、真实 `ReadOnlyToolDefinitions` 联调、`AnnotationReplier` 请求 Tools 不含 `push_card`/`record_memory`）。
- `server/internal/agent/worker_writes_test.go`：T-WW-01..07（push 提炼、跳过坏输入、合并序列、真实写 20 / 纯 push 10 分池、`action=pushed` JSON、playbook 与 content 组工具面）。
- `server/internal/agent/artifact_refs_test.go`：T-ART-01..02（直连 `html.push_card`、task writes pushed、文档/账单/记忆不产 artifact、合并/压缩回归）。
- `server/internal/agent/push_card_chain_test.go`：T-CHAIN-01..06 与 T-ART-03（scripted LLM + 真实 Registry/Repos：四工具直连 SSE/LLM role=tool/DB 不变、html artifacts 端到端与同轮 task writes 合并、无痕隐藏与强制调用拒读、plan 四 push 放行/整工具写拦截/非白名单 guard、worker `task(tools=["content"])` 整链路 writes+artifacts），均通过。
- Swift：`MemoryArtifactTests`、`BillArtifactTests`、`DocumentArtifactTests`、`DocumentRefMergeTests`、`ChatCardDedupeTests`、`WorkerWriteCardsTests` 更新并通过。

### 6.4 L4 隔离真实 LLM smoke（已执行通过）

- 环境：临时目录复制 `server/conf/config.yaml` + `config.test.yaml`；`APP_ENV=test`、`XHAN_CONF_DIR=<tmp>/conf`、`XHAN_LOCAL_DATA_ROOT=<tmp>/data`、`XHAN_SERVER_PORT=18980`、`XHAN_LOCAL_PORT=18980`、`XHAN_DISABLE_BACKGROUND_TASKS=true`、`ALLOWED_USER=testsmoke`；从 `server/.env` 仅加载真实 `LLM_API_KEY`/`EMBEDDING_API_KEY` 到环境变量；临时 SQLite 由后端启动建表后直接 seed 4 条记录（`smoke-doc-1` 旧文档、`smoke-art-1` 手账页、`smoke-bill-1` 精酿啤酒、`smoke-mem-1` 旅行记忆）；临时账号 `testsmoke` 注册获取 Bearer；`curl -N POST /api/chat` 读 SSE。结束后已 kill 临时进程并删除临时配置/库/二进制，未触碰 prod/local 库。
- **T-SMOKE-01 通过**：
  - 「把《旧文档》的卡片发给我」→ `document.query_documents` success，随后 `document.push_card` success，data `{id:"smoke-doc-1", title:"旧文档", tags:"测试,出行", preview:"..."}`；无 `done.artifacts`。
  - 「把《手账页》那张灵阅的卡片发给我」→ `html.list` success，随后 `html.push_card` success，data `{artifact_id:"smoke-art-1", type:"html", title:"手账页", summary:"杭州出行一页纸手账"}`；`done.artifacts` 含该引用；消息表 `artifacts_json` 已落库。
  - 「把「精酿啤酒」那笔账单的卡片发给我」→ `bookkeeping.query_bills` success，随后 `bookkeeping.push_card` success，data 仅 `{id, amount:80.5, category1, category2, item}`（无 remark/date/owner）。
  - 「把我关于旅行的记忆卡片发给我」→ 模型先用 `task(tools=["retrieval"])` 检索到 `smoke-mem-1`，再 `record_memory.push_card` success，data `{id:"smoke-mem-1", topic:"旅行", memory_value:"计划十月去杭州旅行，喜欢慢节奏和手账记录。"}`。
  - 4 次对话前后 seed 行（documents/artifacts/bills/user_memories 关键字段）`diff` 为空（未修改）；服务端日志无 `main-loop tool guard`、无 panic/ERROR，`tool exec` 全部 `success=true`。
- **T-SMOKE-02 通过**：请求「看一下《旧文档》里写了什么，用一两句话总结，不要发卡片」→ 工具调用仅 `task.run`，`push_card` 次数 0，无额外卡片/artifacts。
- **T-SMOKE-03 通过**：请求派 content 组子任务推已有文档与灵阅 → 父 `task.run` `tool_result.writes` 含 2 条 `action:"pushed"`（document `smoke-doc-1` 含 tags/preview，html `smoke-art-1` 含 summary），`done.artifacts` 含 html 引用；父 `artifacts_json` 落库；日志无越权/解析报错。
- 证据：以上为本次会话实际 curl SSE 解析输出与服务端日志摘要（临时环境清理后无独立日志文件留存）。

### 6.5 L5 macOS 真机冒烟（自动化 UI 测试部分覆盖）

- **自动化 UI 测试（uitest 设备队列，2026-12-22）**：新增 `test_journey_08..12`（`regress` + `slow`，仅跑这 5 条与受影响样例，未跑全量回归）。
  - 通过：`test_journey_09`（账单卡/记忆卡推送与点击）、`10`（worker 推卡 + plan 只读推卡）、`11`（普通查询/创建不误推、推不存在 id 失败不出卡、日志无越权/panic）、`12`（同轮四类卡重载后仍在）；`test_journey_06_card_size_uniform`、`test_browser_bridge.py::test_01_health_capabilities_state`（新桥命令 `reload_conversation`）也通过。
  - 未通过：`test_journey_08`——文档卡已渲染且字段断言通过，但测试驱动点文档卡被 `agent-desktop` 交互策略 `POLICY_DENIED`（focus_steal）；已按 `journey_02` 顺序改为先开右栏切面板再点卡，尚未重跑验证。对应 T-SMOKE-04 的「点击打开」仍属未验。
- 人工真机（用户在 Xcode 构建并连接测试环境）尚未执行 T-SMOKE-04..08 的完整手工清单；若真机发现偏差，按 L5 步骤回填本节。
- 本轮部署的环境是云端（prod）；自动化 UI 测试只验证 dev 测试实例，未对 prod 做写操作冒烟。

---

## 7. 后续变更（2026-12-22 Tier B 精简）

push-card UI 自动化从 5 条合并为 3 条，L5 覆盖不变（旧 08–12 与合并后 08–10 的对应）：

- `test_journey_08_push_all_card_types_and_reload` ← 旧 08（文档卡/灵阅卡推送、字段、点击打开、记录不改）+ 旧 09（账单/记忆卡推送、字段、可点进列表/详情）+ 旧 12（同轮四类卡重载后仍在、会话 id 不变）。现为同一会话两轮、每轮 2 张（第 1 轮文档+灵阅、第 2 轮账单+记忆，避免四张卡同条横向溢出）：断言四张卡字段/点击/只读不改库，以及 `reload_conversation` 后四张卡仍在。
- `test_journey_09_push_worker_and_plan_mode` ← 旧 10（覆盖不变：`task(content)` 子任务出 push 卡、plan 模式只读出卡且不写库）。
- `test_journey_10_push_card_guardrails` ← 旧 11（覆盖不变：普通查询不刷卡、推不存在 id 失败不出卡、日志无 panic/主循环越权误报）。

§6.5 的历史执行记录按旧 08–12 编号保留；后续跑 UI 自动化按新 08 / 09 / 10 三条。

- Tier B targeted 记录（合并后编号）：
  - 首轮 5 条 targeted：`test_journey_09`、`test_journey_10`、`test_deep_04_browser_history_and_reload`、图片合并用例 4 条通过；`test_journey_08` 的创卡/字段/记录不变与前序 `topbar.open-账单` 通过。首次失败是点文档卡被 `agent-desktop` safe click 策略以 `POLICY_DENIED`（`opens_dialog`/`focus_steal`）拒绝，未执行后续灵阅/账单/记忆点击与对应面板断言。
  - 加 Peekaboo AX 兜底后第二次复跑：文档卡点击通过；随后点 `chat.artifact-card` 因四张卡同条横向在 `ScrollView` 视口外失败（`agent-desktop` 报 `ACTION_FAILED` / `Target is not actionable: live offscreen state is true`）。四类卡点击尚未全部通过，L5 仍未全部通过。
  - 现已改为同一会话两轮、每轮 ≤2 张卡（文档+灵阅 / 账单+记忆），并给 `_click_card` 的 Peekaboo 点击补异常轮询与 verify 未生效时重试一次（仍保持 safe，不动光标/不抢前台）；待 targeted 复跑确认 08 点击段与重载四卡。
  - 第三次 targeted：两轮推卡、四类卡点击、对应面板/阅读器与四类 DB 行断言均通过；仅 `reload_conversation` 后两条卡片条各自收起，`_reveal_cards` 只按首张可见卡面匹配 deck，展开了第一条（round1）却永远找不到第二条（round2）的 deck，导致缺 memory 超时。已修 `_reveal_cards` 逐个可见卡面按同一行匹配并展开对应 deck（每次循环只点一个，单 deck 行为不变），待 targeted 复跑确认重载后四卡全部仍在。
  - 第四次 targeted：两轮点击与 DB 断言仍通过；reload 后两个卡片条（round1 deck y=206、round2 deck y=586）都收起，多 deck 展开仍未在 AX 命中 memory（最后 `展开后命中 ['artifact', 'bill', 'doc']`）——根因是窄窗（右栏开，middle=574，卡条可用宽 ~474 放不下两张）下每轮 2 张也收起，与多 deck/自动收起时序耦合，非卡片持久化问题（deck 文案 items.count=2）。改为 reload 前后各调用一次 `_ensure_sidebar(native, bridge, False)` 收起右栏（幂等，防 reload 恢复右栏打开），让宽窗下两轮各 2 张都不再收起，reload 后仍用 `_reveal_cards` 校验四卡；保留 `_reveal_cards` 多 deck 修复。
  - 第五次 targeted 复跑通过：`job-20261222-181050-b0ea`，`test_journey_08_push_all_card_types_and_reload` passed（rc=0，用例 80.243s，真实执行非 skip；pytest 0 failed / 0 skipped）。Tier B 合并后 08 点击与重载四卡验证完成；其余 4 条受影响用例此前已通过，未跑全量/回归。
