# 测试计划：主循环工具能力目录（registry 自动生成）

> 2026-12-21 · 配套设计：`docs/design/tool-capability-catalog/design.md`
> 状态：**已实现、评审通过、L1–L4 测试（含 L3 隔离真实 LLM smoke）通过（开发提交 `7bf3b80a`，评审修复 `eb8145c2`；执行记录见 §9）**
> 硬门禁：本次新增/改动核心函数与改动行单测覆盖率 ≥90%；`make ci` 总覆盖率 ≥ `COVER_MIN`（80%）；行为矩阵与自动联动由确定性单测/请求级测试直接钉住；真实 LLM 行为倾向由隔离环境 smoke 验证（真实 key 不可用则记未验 + 原因，不伪造通过）。

---

## 1. 测试目标与分层

本功能要防住的五类回归：

1. **能力失明/漂移**：主循环看不到 worker 组内工具能力（如 `html` = 灵阅/artifact_id、不写本地 `.html`），或能力文案仍是手写副本、新增/修改工具后不同步。
2. **组归属两份表**：worker 工具集仍读 `workerGroupSpecs.serverTools` 而目录读 `CatalogEntry.Groups`（或反之），导致 worker 能用的工具目录不显示、目录显示的工具 worker 拿不到。
3. **破坏主循环边界**：为了“让模型知道能力”把 worker 工具 schema 重新放进主循环请求体 `tools`、恢复主循环 `expose_tools`、或改变 `mainLoopServerTools` / 客户端 canonical tools 字节。
4. **缓存/模式不稳定**：目录含动态值（时间/用户/客户端在线/配置）导致 system prompt 每轮变化；plan/work 字节不一致；map 遍历导致组内工具顺序抖动。
5. **隐藏/条件工具错误**：`profile`（`HideTool`）被目录或 worker 工具集漏掉；`web` 未注册时崩溃或仍出现在目录/工具集；空/`nil` registry 的 builder 路径 panic。

| 层 | 内容 | 何时跑 | 通过标准 |
|---|---|---|---|
| L1 单测 / 契约 | `tool` 包校验/目录生成/派生工具集；`promptbuilder` 渲染/排序/字节稳定；fake tool 联动 | 开发中 + `make ci` | 全绿；核心函数与改动行 ≥90% 覆盖率；无空断言 |
| L2 请求级捕获（`make ci` 内） | `agent` 包用 scripted mock LLM 捕获真实 `llm.ChatRequest`：system prompt 含目录、tools 仍固定边界、plan/work 字节一致 | 开发中 + `make ci` | 断言实际请求结构/字节，不只测 provider 函数 |
| L3 真机 LLM smoke | 隔离临时环境 + 真实 LLM/Embedding key，复现 HTML 任务 + 多轮缓存稳定性 | 开发完成后由 agent 执行（key 不可用记未验+原因） | 主循环 `task(content)` brief 指向 html/灵阅/artifact；worker 调 `html.create` 而非本地写 `.html`；请求 tools 边界不变；system prompt 跨轮字节一致 |
| L4 回归门禁 | `make ci`、覆盖率、`gofmt`、既有测试适配 | 开发后 + 交付前 | 全绿；总覆盖率 ≥80%；核心 ≥90%；不写 prod 本地库、不部署 |

> 控制器 / 前端 / Swift 不改，不新增 HTTP 接口级（L2 harness）或 UI 测试；请求级验证用 `agent` 包 fake LLM 捕获 + L3 隔离实例即可。

---

## 2. 覆盖率口径与统计方法

- **总门槛**：`make ci` 的 `COVER_MIN=80%` 继续满足。
- **核心门槛：改动行与核心函数均 ≥90%**，统计范围：
  - `server/internal/tool/catalog.go` / `registry.go`：`ValidateCatalog`、`ValidateAll`、`validateWorkerGroupMetas` 及新增校验 helper
  - `server/internal/appinit/tools.go` / `agents.go`：`InitTools` 末尾与 `InitAgents` 中任务注册后（后台 goroutine 启动前）的 `ValidateAll()` 接线（晚注册校验；纯接线豁免可说明，但 `ValidateAll` 逻辑本身必须测到）
  - `server/internal/tool/worker_groups.go`（新增）：`WorkerToolsForGroups` / `WorkerGroupServerTools` / `WorkerCapabilityCatalog` 及排序/去重/空组省略/客户端条目 helper
  - `server/internal/agent/worker.go`：`buildWorkerToolset` / `normalizeWorkerGroups` / `workerGroupsRequireClient` / `buildWorkerGroupDefs` 中被改动的逻辑
  - `server/internal/agent/promptbuilder/builder.go` / `static.go`：`NewPromptBuilder` 接线、`toolCatalogProvider.Render`、`subagentPriorityRule` 清理（纯文案常量无独立可执行语句可豁免并说明）
  - 各工具的 `Catalog()` 改动（纯常量/结构体字面量，若 cover block 记 0 条可执行语句则列出豁免，不靠它们凑覆盖率）
- **统计方法**（与 `compaction-history-fallback/test-plan.md` 同口径，可复现）：
  1. `TZ=UTC PATH="$(go env GOROOT)/bin:$PATH" go test ./... -count=1 -coverprofile=data/coverage.out`。
  2. `go tool cover -func=data/coverage.out` 过滤上述文件/函数，输出逐函数百分比。
  3. 改动行覆盖率：对每个生产文件 `git diff -U0 main -- <file>` 取 `+` 行号集合（排除 `+++`），与 `data/coverage.out` cover block 相交的 block 计入；`改动行可执行语句覆盖率 = Σ(numStmts | count>0) / Σ(numStmts)`；纯注释/结构体/常量/互斥空分支列明豁免。L2 测试位于 `server/internal/agent` 包，计入同包覆盖。
  4. 未覆盖行业务分支零容忍；仅允许纯接线、常量/文案、不可达防御分支，并逐条列原因。
- **断言口径**：钉返回值、prompt 精确/分段字符串、顺序、字节 SHA、panic 分支、请求 `ChatRequest` 结构、目录与 worker 工具集集合；禁止「调用一下不报错」和只验非空。

---

## 3. 测试夹具与约定

### 3.1 `tool` 包夹具

- 新建 `server/internal/tool/worker_catalog_test.go`（或 `catalog_test.go` 追加）：
  - `newTestTool(name, shortDesc string, groups []string, fns ...string)` 实现 `Tool` + `CatalogProvider`；`Catalog()` 返回 `CatalogEntry{ShortDesc, Funcs: fns, Groups: groups}`；`Functions()` 用 `fns` 构造最小 schema；`Execute` 返回 `Success: true`；`ReadOnlyFuncs` 返回 nil/`AllReadOnly`。
  - `badCatalogTool`：不实现 `CatalogProvider`（或 `Catalog()` 返回空 `ShortDesc` / `Funcs` 引用未定义函数）用于 panic 测试；`panicContains(t, fn, want)` helper 用 `defer recover()` 断言消息包含关键字。
  - 真实工具元数据验证：同包可直接构造零值结构体（`&DocumentTool{}`、`&HTMLArtifactTool{}`、`&ImageTool{}`、`&WebTool{}`、`&ProfileTool{}`、`&UnifiedSearchTool{}`、`&MessageSearchTool{}`、`&GetSummaryTool{}`、`&EventTool{}`）；检查 `Catalog()` 的 `Groups` / `ShortDesc` / `Funcs`。注意 `NewProfileTool(nil)` 会 panic，测试零值 `&ProfileTool{}` 即可（`Catalog()` 不依赖 repo）。
  - 校验 `ValidateCatalog` / `ValidateAll` 的 registry 测试需显式注册所需工具；沿用 `part1_stub_test.go` 的 `governanceStubTool` 或新 helper。wrapper 透传复用 `governanceStubTool{catalog: &CatalogEntry{..., Groups: []string{"content"}}}`。
  - `ValidateCatalog` 校验只针对**已注册**工具：`web` 不注册时注册 content 其余工具应通过；`WorkerToolsForGroups` 也不应报错。
  - `validateWorkerGroupMetas(order, metas)` 纯函数测试直接构造坏表；不修改包级全局 `WorkerGroupOrder` / `WorkerGroupMetas`（避免测试并发/顺序污染）。晚注册校验用 registry 先通过 `ValidateAll()`、再 `Register` 一个坏 `Groups` 工具、断言再次 `ValidateAll()` panic（模拟 `InitAgents` 任务注册后的二次调用）。

### 3.2 `promptbuilder` 包夹具

- 复用现有 `NewPromptBuilder("base", reg, nil, false)` 构造；测试 registry 用 `tool.NewRegistry()` 注册 fake grouped tools（`content`: `document/html/image/web` 或最小子集；`retrieval`: `profile/unified_search/...` 至少包含核心示例）以复现真实目录结构。
- 目录顺序断言用 `strings.Index` 辅助 `assertOrder(t, prompt, parts...)`；精确块对比可用期望字符串（忽略 `## 行为准则`/角色定义外部内容，只截取 `## 工具使用` 到下一个 `## ` 之间的段落）。
- 字节稳定性：对同一 builder 连续 `Build` 两次比较 `Prompt` 字符串/SHA；用不同注册顺序构建两个 registry 比较输出一致；`Mode: work` vs `Mode: plan` 比较完全相等。
- `nil` registry / 空 registry 用例：`NewPromptBuilder("base", nil, ...)` 与 `NewPromptBuilder("base", tool.NewRegistry(), ...)` 分别验证不 panic、输出符合 §3/设计 §2.4 约定。

### 3.3 `agent` 包请求级夹具

- 请求体边界：沿用 `context_cache_tools_test.go` 的 `toolDefsJSON` helper + 生产方法 `mkLlmChatReq`；但 system prompt 必须来自真实 `PromptBuilder.Build`（不是传 `"sys"`）的用例才覆盖「真实请求带目录」：
  - 用 `registryWithUnifiedSearch()`/新 helper 构造包含主循环工具 + worker grouped 工具的 registry；
  - `pb := promptbuilder.NewPromptBuilder("base", reg, nil, false)` → `built, _ := pb.Build(ctx, promptbuilder.BuildOptions{Mode: ...})` → `o.mkLlmChatReq(req, built.Prompt, &reactState{msgs: ...})` 断言 `req.SystemPrompt` 含层级目录、`req.Tools` 只含固定主循环工具+canonical 客户端、不含 `document/html/.../expose_tools`。
  - 或完整 Orchestrator + `syncMockLLM`（`profile_worker_test.go` 已定义，`reqs` 记录 `ChatRequest`）走一轮，断言 `llmClient.reqs[0].SystemPrompt` 与 `reqs[0].Tools`。优先用最小可运行路径；若 Orchestrator 装配过重，至少保证 `PromptBuilder.Build → mkLlmChatReq` 串联测试 + 既有 `worker_test.go:346` 的 `TestMkLlmChatReq_WorkMode_FixedToolSet` 保持。
- worker 工具集测试：现有 `worker_test.go` 的 `buildWorkerToolset` 夹具改为注册带 `Catalog/Groups` 的 fake tool（新增 helper `groupedFakeTool` 或改造 `ephemeralMockTool` 使其可带 `CatalogEntry`；不修改生产代码适配 fake）。验证 `buildWorkerToolset` 不再读取 `workerGroupSpecs.serverTools`（该字段已删除，编译层面即保证）；`requiresClient`/`clientWhitelist` 从 `tool.WorkerGroupMeta` 读取。
- 请求 tools 集合断言：`slices.Contains(toolNames(out.Tools), heavy)` 对 `document/html/web/unified_search/message_search/get_summary/image/expose_tools` 全 false；`task/datetime/.../event/fs/shell/browser` 存在（沿用现有 `TestMkLlmChatReq_WorkMode_FixedToolSet` 并保留）。

---

## 4. L1/L2 确定性测试清单

### 4.1 组元数据 / 校验 / 派生工具集（T-GRP）

| ID | 测试 | 关键断言 |
|---|---|---|
| T-GRP-01 | 真实工具 `CatalogEntry` 契约 | `document/html/image/web/profile/unified_search/message_search/get_summary/event` 的 `Catalog().Groups` 与设计 §2.1.1 完全一致：`web` == `["content","browser"]` 顺序固定/或集合匹配（明确断言两项）；`profile` 有 `ShortDesc` 且非空、`Funcs == ["get"]`；`html.ShortDesc` 含 `灵阅` / `artifact_id` / `不是本地 .html 文件`；非 worker 工具（`note/bookkeeping/...`）`Groups` 为空 |
| T-GRP-02 | `ValidateCatalog` / `ValidateAll` 通过/panic 分支 + 晚注册 | 注册完整合法工具集 + hidden `profile` → 不 panic；分支：工具不实现 `CatalogProvider`（包括 `HideTool` 的隐藏工具）→ panic；`ShortDesc` 空白 → panic；`Groups` 含未知组名/重复项 → panic；`Funcs` 引用未定义函数 → panic（既有）；`expose_tools` 存在/不存在不影响；`web` 未注册不报错；**`validateWorkerGroupMetas(order, metas)` 纯函数坏表**：缺组、Label 空、RequiresClient 与 ClientWhitelist 非空不一致、ClientTools 缺 ServerName/Name/ShortDesc、ClientTools ServerName 集合与 ClientWhitelist keys 不互相覆盖、无白名单组却有 ClientTools → 均返回错误/panic；**晚注册二次校验**：registry 先过 `ValidateAll()`，再 `Register` 带非法 `Groups` 的工具，再次 `ValidateAll()` 必须 panic（模拟 `unified_search`/`event`/`task` 晚注册）；`ValidateAll` 同时覆盖 NativeFC/ReadOnlyFuncs 违规 |
| T-GRP-03 | `WorkerToolsForGroups` 推导 | 注册全部 worker 工具（fake + 真实 profile）并验证：`content` == `document, html, image, web`；`retrieval` == `event, get_summary, message_search, profile, unified_search`；`browser` == `web`；`files` == 空（纯客户端）；`content+browser` 并集去重；`profile` 经 `HideTool` 仍返回；未知组返回空/不 panic；未注册 `web` 时 `content` 不含 `web`、`browser` 空且不报错；结果字典序、重复调用稳定 |
| T-GRP-04 | `buildWorkerToolset` 行为不变（迁移等价） | 用等价生产 fake registry：`content` 组 defs 含 `document/html/image/web` + base `datetime/calculator/raw_content` + `expose_tools`（组未全开时）；`retrieval` 含 `profile/unified_search/message_search/get_summary/event`；`browser` 含 `web` + 客户端 browser/ui；`files` 含客户端 fs/shell；`content+browser` 同开 `web` 只出现一份；`requiresClient` 仅 files/browser true（来自 `tool.WorkerGroupMeta`）；客户端缺失/白名单缺函数错误分支与既有行为一致；4 组全开时无 `expose_tools` |
| T-GRP-05 | wrapper 透传 `Groups` | `LoggingWrapper` / `ProjectionWrapper` / `RawContentWrapper` 包带 `Groups` 的 helper 工具 → `Catalog().Groups` 与 `ShortDesc` 等同 inner；`WorkerToolsForGroups` 能按 wrapper 的 Groups 命中；inner 不实现 Catalog 时仍返回 false（既有） |
| T-GRP-06 | 组顺序/元数据统一 | `tool.WorkerGroupOrder` == [content, retrieval, files, browser]；`normalizeWorkerGroups` 仍按该顺序去重/排序、过滤 `logs`、未知组报错；`workerExposeDef` enum 与组顺序一致；`workerGroupSpecs` 仍有且仅有 4 组（只含 `playbook`，无 `logs`，不再有 `serverTools`/`requiresClient`/`clientWhitelist` 字段）；`tool.WorkerGroupMeta` 四组 Label/RequiresClient/ClientWhitelist/ClientTools 完整且白名单与展示条目互相覆盖（files: fs/shell；browser: browser/ui.ask_user）；`workerGroupSpecs` 的 4 个 playbook 文案未变 |

### 4.2 能力目录生成（T-CAT）

| ID | 测试 | 关键断言 |
|---|---|---|
| T-CAT-01 | `WorkerCapabilityCatalog` 精确层次与内容 | 注册生产等价 fake 工具后输出包含：`### 通过 task 使用的工具组`、准确导语（含「主循环请求体里已直接提供的工具（如 event）可直接调用，不必派 task」，**不得出现「主循环不直接持有这些工具」**）、`#### content（文档 / HTML / 联网 / 找图）`、`#### retrieval（画像 / 记忆 / 历史 / 事件检索）`、`#### files（本地文件与命令，需 Mac 客户端在线）`、`#### browser（网页交互与用户介入，需 Mac 客户端在线）`；每工具单独一行 `- <name>：<ShortDesc>`；含 `html` 的「灵阅」「artifact_id」「不是本地 .html 文件」、`profile` 的画像描述；`- web：同 content` 仅在 browser 组；**与设计 §2.3 中 `### 通过 task 使用的工具组` 到 `- web：同 content` 的 golden 块逐字节一致**（`## 工具使用` 标题、首尾固定句由 T-PROMPT-01 单独钉）；严格不包含 `Funcs`/`Others`/函数名（如 `get_document`/`create`/`semantic_search`）与 schema 参数名 |
| T-CAT-02 | 顺序与字节稳定 | 组顺序固定 content→retrieval→files→browser；**组内先 client 工具（元数据顺序）后 server 工具（名称字典序）**：content server: document,html,image,web；retrieval server: event,get_summary,message_search,profile,unified_search；files client: fs,shell；browser 先 client `browser,ui.ask_user`，再 server 去重行 `web：同 content`（`web` 是 server 工具，不计入 client 元数据顺序）；连续调用 2 次字节一致；以相反注册顺序构造两个 registry 输出完全一致；空组（无 server 且无 client）不输出标题/空行 |
| T-CAT-03 | 条件注册 / hidden / excludes | 未注册 `web`：content 无 web 行（其余 server 顺序不乱）、browser 无 `web：同 content` 行、仍含 browser/ui 客户端条目；`HideTool("profile")` 后 catalog 仍含 `- profile：`、worker retrieval 工具集仍含 `profile`，但 `o.mkLlmChatReq`/主循环 `Tools` 不含 `profile`；`o.toolExcludes = []string{"document"}` 时 `WorkerCapabilityCatalog` 仍含 `document`（目录反映 worker 可用能力，另断言主循环 tools 已按既有 exclude 过滤，不变）；`nil` registry `WorkerCapabilityCatalog` 返回空串；`WorkerToolsForGroups`/`WorkerGroupServerTools` nil receiver panic（`requirePanic` 断言）；`tool.NewRegistry()` 空 registry 只输出 files/browser 静态组、不 panic |
| T-CAT-04 | 注册/改描述自动联动 | 注册新 fake 工具 `foo` 带 `Catalog{ShortDesc:"新能力", Groups:["content"]}` → catalog 自动新增 `- foo：新能力`（按字典序位置）且 `WorkerToolsForGroups(["content"])` 含 `foo`；改 ShortDesc → 下次生成文本变化；把 Groups 清空 → 两处同时消失；把 Groups 改为未知组 → `ValidateCatalog` panic；证明无第二份手写名单（测试中不修改任何 prompt 源文件） |
| T-CAT-05 | `WorkerGroupServerTools` | 与 `WorkerToolsForGroups([]string{g})` 结果一致；单组查询稳定；空/未知组返回空 slice（或 nil，断言 len==0）；nil receiver panic（见 T-CAT-03）。 |

### 4.3 PromptBuilder 渲染（T-PROMPT）

| ID | 测试 | 关键断言 |
|---|---|---|
| T-PROMPT-01 | 「工具使用」段完整渲染 | `Build` 输出的 `## 工具使用` 段按设计 §2.3 包含固定头、`### 通过 task 使用的工具组`（含「主循环请求体里已直接提供的工具（如 event）可直接调用」导语）、四个 `####` 组标题、每个工具行、`事件查询/关注可直接用 event 工具…`、JSON/FC 固定尾；`## 工具使用` 仍在 `## 子任务优先` / `## 事件全貌` / `## 用户信息深挖` 之前（`TestToolRulesPlacement` 扩展断言） |
| T-PROMPT-02 | plan/work 共用与字节稳定 | `Build(Mode: work)` 与 `Build(Mode: plan)` `Prompt` 逐字节相等；同一 builder 连续 Build 两次相等；`BriefAnswer=true` 仅多 `## 回答长度`、能力目录原样不变（目录段落逐字节一致）；`registry` 注册顺序不同构建的两个 builder 输出相同（仅 test helper） |
| T-PROMPT-03 | nil / 空 registry | `NewPromptBuilder("base", nil, nil, false).Build` 成功，输出无 `### 通过 task 使用的工具组`、仍含 `工具定义已随请求体` / JSON/FC 固定句；空 registry 输出只有 files/browser 静态目录（若按设计保留）且无空 `-` 行；不 panic |
| T-PROMPT-04 | 不泄露 schema / fake 函数名 | 测试工具函数名 `read_fn`/`write_fn`、参数 `secret_param` 不出现在 prompt；目录只有工具名 + ShortDesc；现有 `TestBuild_PlanAndWorkShareSamePromptBytes` 更新后不再断言手写 `"task"`/`"retrieval"` 文本，改为断言生成目录/固定句，且仍断言无函数名 |
| T-PROMPT-05 | 手写重复清理 | `subagentPriorityRule` 不再含具体能力名单（断言不含 `改文档 / 改 HTML / 联网调研` 或旧 `"content：文档 / HTML"` 这类手写枚举）；`TaskTool.Description` 含组名 `content/retrieval/files/browser` 与「工具使用」目录指引/客户端在线说明，不再含旧「何时用」能力列举；`task.Catalog().ShortDesc` 保留组名；`workerBasePrompt`/playbooks 未变（worker 测试回归） |
| T-PROMPT-06 | 现有 provider 回归 | `TestUserContextTriggerToggle`、`TestCorePrinciplesListStructure`、`TestRoleResolution*`、`TestBuild_NoStableContextSection`、资源前缀/compaction prompt 测试仍通过；`promptbuilder` 其它测试若依赖旧固定句按新文案更新但不得删除覆盖 |

### 4.4 请求边界 / 主链路（T-REQ）

| ID | 测试 | 关键断言 |
|---|---|---|
| T-REQ-01 | `PromptBuilder.Build` → `mkLlmChatReq` 请求级 | 以含主循环工具 + worker grouped fake 工具的 registry 构建真实 prompt 并组装请求：`req.SystemPrompt` 含 `### 通过 task 使用的工具组`、`#### content`、`html` 灵阅行、`profile`；`req.Tools` 名称集合只含主循环固定工具（注册了哪些）+ canonical 客户端 `fs/shell/browser`，不含 `document/html/web/unified_search/message_search/get_summary/image/expose_tools`；`html` 的函数定义不在 `req.Tools`；客户端在线/离线 `Tools` 字节仍与既有 canonical 字节测试一致 |
| T-REQ-02 | 完整 Orchestrator 首轮捕获（可选但优先） | 用 `syncMockLLM`/最小 Orchestrator 配置走一轮普通聊天（可用 `Run` 或 `runReActLoop` 既有夹具）：捕获 `ChatRequest[0]` 的 `SystemPrompt` 含新目录、`Tools` 满足上述边界；若装配成本高于 `PromptBuilder.Build → mkLlmChatReq` 组合，则保留 T-REQ-01 并在执行记录注明未走完整 Run 的原因（仍须有 `SystemPrompt` 来自真实 builder 的非手工串联证据） |
| T-REQ-03 | plan 边界 | `Mode=plan` 的 `Build` 输出与 work 相等；`mkLlmChatReq` plan/work tools 字节一致（既有测试保持）；`task` 仍在 plan 执行层被拦（既有 `planAllows*`/execute 测试回归），不因目录新增改变 |

### 4.5 回归 / 适配（T-REG）

| ID | 测试 | 关键断言 |
|---|---|---|
| T-REG-01 | `make ci` 全绿 | `cd server && make ci`（含 build/vet/全量单测覆盖率）通过；总覆盖率 ≥ `COVER_MIN`（80%）；新增/改动核心函数与改动行 ≥90%（按 §2 输出逐函数/改动块表） |
| T-REG-02 | 既有 worker / 主循环测试适配 | 下列文件更新后通过且断言不削弱：`worker_test.go`（`TestWorkerGroupSpecs` 改查 `tool.WorkerGroupMeta`/registry 推导；fake `unified_search/document/web` 补 `Catalog/Groups`；`TestBuildWorkerToolsetRetrieval` 不再断言未注册 profile 在白名单、在 registry 注册 profile 后断言可取；`TestBuildWorkerToolsetBrowser`/`TestWorkerBrowserGroupIncludesWebAndUI` 的 web fake 声明 content+browser；`TestWorkerEnabler`/`TestMiniReActEnableWorkerTools` fake document 声明 content）；`subagent_test.go`（`TestWorkerGroupSpecs` 字段适配）；`browser_user_tab_test.go`（fake web group/browser 断言、`workerGroupSpecs` 字段适配）；`raw_content_access_test.go`（仅 base `raw_content` 断言，无需补 fake，保持通过）；`ask_user_test.go`（`workerGroupSpecs` 字段适配，clientWhitelist 改读 `tool.WorkerGroupMeta`）；`profile_worker_test.go::registryWithUnifiedSearch` fake 实现 Catalog（Groups retrieval）；`promptbuilder/builder_test.go`（`TestBuild_PlanAndWorkShareSamePromptBytes`/`TestToolRulesPlacement` 适配）；所有 `ValidateCatalog()`/`ValidateAll()` 调用点（`appinit/event_assembly.go` 独立 registry 应通过；测试内 registry 若注册裸 fake 补 Catalog）；`appinit/tools.go` 末尾与 `appinit/agents.go` 中任务注册后（任何后台 goroutine/服务启动前：向量预热/清理、debug JSON 队列/retention、extra trace 清理、raw_contents 清理、cron/sweeper/profile migration）均调用 `ValidateAll()`（含晚注册的 `unified_search`/`event`/`task`）；`appinit/debug_json.go` 的 `NewDebugJSON` 延迟启动由 `InitDebugJSON` 兼容包装覆盖 |
| T-REG-03 | 主循环/worker 协议不变 | `TestMainLoopToolSet`、`TestMkLlmChatReq_WorkMode_FixedToolSet`、`TestClientToolsCanonicalBytesStableAcrossClientState`、`TestEventRuleAndTaskPredeclareText`（按新文案适配后仍断言预声明/event 直达）、`TestNormalizeWorkerGroups`/legacy/union、`TestRunSubAgent*`、worker `expose_tools` 持久化与续跑测试全绿；`task` schema 参数未变（`Functions()` 对比/既有断言） |
| T-REG-04 | 不改范围核对 | `git diff --name-only main` 不含 `server/internal/config/`、`server/conf/`、`server/internal/model/`、`server/internal/controller/`、`server/internal/service/`、`main_loop_tools.go`、`canonical_client_tools.go`、前端、Swift、migration；`gofmt` 干净；文档同步清单（设计 §5）在实现时更新（本测试计划不要求开发前改旧文档） |

---

## 5. 既有测试适配清单（实现时逐项处理）

> `buildWorkerToolset` 改为从 registry `Groups` 推导、`workerGroupSpecs` 删除 `serverTools`/`requiresClient`/`clientWhitelist` 后，以下现有测试会编译失败或断言失效，必须在同一提交内补齐，不能删掉覆盖：

- [x] `server/internal/agent/worker_test.go`
   - `TestBuildWorkerToolsetRetrieval`：`registryWithUnifiedSearch()` 的 fake 工具补 `Catalog{ShortDesc, Funcs, Groups:["retrieval"]}`；若保留「allowed 含 profile」断言需先注册 profile fake（隐藏工具通过 registry 仍可被 `GetLLMToolsFiltered` 取出）；也可改断言 `profile` 在 `WorkerToolsForGroups(["retrieval"])` 中。
   - `TestWorkerEnabler` / `TestMiniReActEnableWorkerTools`：`fakeUnifiedSearchTool`、`ephemeralMockTool{name:"document"}` 补 `Catalog/Groups`（或在测试 helper 中统一加）。
   - `TestWorkerGroupSpecs`（在 `subagent_test.go`）：不再访问 `workerGroupSpecs[*].serverTools`/`requiresClient`/`clientWhitelist`；改查 `tool.WorkerGroupMeta`（RequiresClient/Label/ClientWhitelist）与 `registry.WorkerToolsForGroups`；保留 playbook/4 组/logs 不存在断言。
   - `TestMkLlmChatReq_WorkMode_FixedToolSet`（`worker_test.go:346`）：主循环固定集断言保留；若 registry 注册 worker fake 工具用于真实 prompt，其 Catalog 可选（不在 worker 组）。
- [x] `server/internal/agent/subagent_test.go`：`TestWorkerGroupSpecs` 与其它调用 `buildWorkerToolset` 的 fake registry 补 `Groups`；检查 `workerGroupSpecs[...]` 字段引用。
- [x] `server/internal/agent/browser_user_tab_test.go`：`TestWorkerBrowserGroupIncludesWebAndUI` 的 `ephemeralMockTool{name:"web"}` 补 `Catalog{Groups:["content","browser"]}`；`workerGroupSpecs[workerGroupBrowser]` 的 `serverTools` 断言删除/改由 registry 推导；`len(workerGroupOrder)`/`len(workerGroupSpecs)` 仍为 4；`TestBrowserPlaybookMentionsSearchAndUserTabRules` 中 `spec.serverTools` 改由 `WorkerGroupServerTools("browser")` 含 `web`（注册 web fake 后）。
- [x] `server/internal/agent/raw_content_access_test.go`：该测试只注册 `NewRawContentTool`，无需补 fake；`raw_content` 仍作为 base tool 注入（无 Groups 要求），`buildWorkerToolset` 推导改动后断言保持。真正需补 `Catalog/Groups` 的 fake 是 `profile_worker_test.go::fakeUnifiedSearchTool` 与 `worker_test.go`/`subagent_test.go` 的 `ephemeralMockTool{name:"document"}` 等 worker 组工具（见第 1、2、6 条）。
- [x] `server/internal/agent/ask_user_test.go`：检查 `workerGroupSpecs[workerGroupBrowser]`/`workerGroupFiles` 字段引用（`clientWhitelist` 改读 `tool.WorkerGroupMeta.ClientWhitelist`，`requiresClient` 由 `workerGroupsRequireClient`/meta 断言）。
- [x] `server/internal/agent/profile_worker_test.go`：`fakeUnifiedSearchTool` 实现 `Catalog()`（Groups retrieval）；`registryWithUnifiedSearch` 返回的 registry 可直接供 worker 测试复用。
- [x] `server/internal/agent/promptbuilder/builder_test.go`：
   - `TestBuild_PlanAndWorkShareSamePromptBytes`：现断言 `task`/`retrieval` 文案来自手写；改为使用带 grouped fake 工具的 registry，断言新目录标题/工具名 + `函数调用接口`；仍断言不出现 fake 函数名 `read_fn`/`write_fn`、plan==work。
   - `TestToolRulesPlacement`：保持 `## 工具使用` 在工具规则之前；可追加 `### 通过 task 使用的工具组` 存在断言。
   - `TestCorePrinciplesListStructure` 的 banned `html.patch` 仍只检查 `corePrinciples` 常量；不受目录影响。
   - 其它调用 `NewPromptBuilder(..., tool.NewRegistry(), ...)` 的测试若依赖手写固定能力文案，按新固定句调整；不得为了过测试在 provider 里保留第二份组能力名单。
- [x] `server/internal/agent/context_cache_tools_test.go` / `orchestrator_*_test.go`：`TestEventRuleAndTaskPredeclareText` 检查 `task.Description` 含预声明规则/一次声明（保留这些操作规则，清理的只是能力清单/何时用示例）；如有断言依赖旧 `subagentPriorityRule` 组映射文字，改为新目录断言。
- [x] `server/internal/tool/tool_metadata_test.go` / `document_test.go` / wrapper tests：`ValidateCatalog` 扩展后，确认同包测试 registry 注册的 stub 都实现 `Catalog`（`document_test.go:1312` 及相关）；`TestToolMetadataContracts` 可追加 `ProfileTool` Catalog 检查；wrapper 测试追加 `Groups` 透传断言。
- [x] 全仓 `rg -n "workerGroupSpecs\\[.*\\]\\.(serverTools|requiresClient|clientWhitelist)|serverTools|requiresClient" server/internal/agent` 清零测试引用（实现字段删除后编译即抓）；`rg -n "ValidateCatalog\\(|ValidateAll\\(" server/internal` 逐一确认测试/脚本 registry 合法；`appinit/tools.go` 末尾与 `appinit/agents.go` 任务注册后（所有后台 goroutine/服务启动前）都有 `ValidateAll()`（晚注册校验、失败无后台副作用）。

---

## 6. L3 真机 LLM smoke（隔离环境；agent 执行）

**前提**：隔离环境与真实 key 可用（从 `server/.env` 加载，密钥只读入 env，不写入临时配置/日志/仓库；不碰 `~/Library/Application Support/xhanHelper/xhan_helper.db` prod 库，不部署不 push）。若 key 不可用：记录「未验 + 原因」，不假装通过。

### 设置

- 临时目录 `XHAN_CONF_DIR=$(mktemp -d)`：`config.Load()` 先读 `$XHAN_CONF_DIR/config.yaml` 再合并 `config.<APP_ENV>.yaml`，因此**两步**：① `cp server/conf/config.yaml "$XHAN_CONF_DIR/config.yaml"`（base 必须存在，否则报 `load config.yaml: no such file`）；② 在 `$XHAN_CONF_DIR/` 写 `config.l3smoke.yaml` 覆盖，启动时 `XHAN_CONF_DIR=$XHAN_CONF_DIR APP_ENV=l3smoke` 同时设置；启动前必须 `export ALLOWED_USER=l3smoke`（base 的 `allowed_users: [${ALLOWED_USER}]` 展开依赖它）。**必须显式覆盖的最小键**（base 默认 `db.driver: mysql`、`server.registration_enabled: false`，不覆盖则起不来或注册不了）：
  - `server.port: 18085`（独立端口）、`server.registration_enabled: true`（`server.allowed_users` 沿用 base 的 `${ALLOWED_USER}` 占位或显式写 `["l3smoke"]`；`admin_users` 可选）；
  - `db.driver: sqlite`、`db.database: /tmp/xhan-tool-catalog-l3/xhan_helper.db`（临时文件路径，启动前 `mkdir -p`）；
  - `server.disable_background_tasks: true`；
  - `llm.debug_persist_json: true`（抓 `messages.request_json`；`debug_json` 队列仍会启动，只是跳过 retention 清理；`flush_interval_ms` 默认 1000ms）。
  - 若 `storage.image_dir` 等指向默认相对路径，可设到临时目录避免污染 worktree；其它配置沿用 base（`chat.tool_excludes: [note]` 等不影响本测试）。
- 启动前在 `server/` 下 `set -a; . ./.env; set +a`（上次会话已确认 `server/.env` 存在且含真实 key）；检查 `LLM_API_KEY` / `EMBEDDING_API_KEY` 非空；临时配置只写 `${LLM_API_KEY}` 等占位符，不把真实值写盘/写日志/写仓库。
- 编译/启动临时服务（`go run ./cmd/xhan-helper` / 临时二进制，使用临时 `APP_ENV=l3smoke`），确认 `/api/health` 就绪、注册/登录临时用户（自动生成的 user id 即可）；发完请求后等待 `debug_json` 队列 flush（`flush_interval_ms` 默认 1s，轮询 `messages.request_json` 至非空，最多约 10s；或优雅停服让队列刷完）再读取。脚本 `trap` 清理进程/临时配置/临时 SQLite/请求日志；不触碰 prod 本地库。

### 场景与断言

| ID | 操作 | 通过标准 |
|---|---|---|
| T-LLM-01 | 发送事故类请求：「帮我做一个对比 A/B 的 HTML 页面，整理成看板，方便我右栏打开看」（明确只要页面，不要求本地文件） | 主循环首个 `ChatRequest.SystemPrompt` 含 `### 通过 task 使用的工具组`、`#### content`、`html` 的「灵阅」「不是本地 .html 文件」；主循环 `Tools` 不含 `html/document/...` schema；主循环 tool call 为 `task` 且 `tools` 含 `content`，brief（`objective`/`must_return`）指向 html/灵阅/artifact_id（不要求逐字匹配，需体现右栏页面/artifact 产出）；worker 子会话请求 `tools` 含 `html` 定义（`html.create/get/patch` 等）；worker 实际调用 `html.create` 或 `create` 系写操作；DB 产生 `artifacts` 行；**没有** `fs.write`/写本地 `.html` 文件（可 grep worker tool_calls） |
| T-LLM-02 | 同会话紧接着发第二条普通追问（无 `brief_answer`/语音切换） | 两轮主循环请求 `SystemPrompt` 字节/SHA 一致（目录不漂移）；第二轮 `Tools` 字节一致；日志无 panic / 工具注册校验错误（启动阶段 `InitTools` 与 `InitAgents`（任务注册后、后台任务启动前）`ValidateAll` 均通过，含晚注册的 unified_search/event/task） |
| T-LLM-03 | plan 模式回归（可只从请求体/DB 检查，不需真实执行 task） | plan 模式首轮主循环 `SystemPrompt` 与 work 字节一致（含目录）、`Tools` 字节一致；执行层仍拒绝 plan 的 `task`（已有行为回归，不因目录出现改变）；未产生 assistant 写库副作用（按既有 plan 行为断言） |
| T-LLM-04 | 采样与记录 | 至少跑 2 次同类 HTML 请求（不同会话或新会话），至少全部满足 T-LLM-01 的「调用 task(content) + worker 用 html 工具 + 无本地 .html」才记通过；若偶发模型仍写本地文件，记录实际 tool_calls/brief 与 system prompt 摘要，标记失败并回到实现调整文案后重测（不得改写测试当通过）。若 key 不可用：记录「未验（原因：LLM_API_KEY 不可用/网络不可达）」，其余 L1/L2 仍必须通过 |

> 说明：单测能证明「能力信息正确进入 system prompt 且请求边界未破」；真实 LLM 是否按目录选择工具只能由 smoke 验证，存在采样波动，故用行为分类 + 多次采样，不用逐字回复断言。

---

## 7. 执行命令与证据（实现后回填）

```bash
# 工作目录：本 worktree 根
cd server
TZ=UTC PATH="$(go env GOROOT)/bin:$PATH" go test ./... -count=1
TZ=UTC PATH="$(go env GOROOT)/bin:$PATH" go test ./... -count=1 -coverprofile=data/coverage.out
PATH="$(go env GOROOT)/bin:$PATH" go tool cover -func=data/coverage.out | rg 'worker_groups|catalog.go|promptbuilder|agent/worker.go'
make ci
gofmt -l internal/agent internal/tool internal/agent/promptbuilder
git diff --check
```

- 交付证据至少包含：核心函数 `go tool cover -func` 数字、改动行覆盖率表与未覆盖分支说明、`make ci` 结果、L1/L2 测试列表与 PASS 数、L3 smoke 的命令/关键日志/DB 断言摘要（或未验原因）。
- 不修改 `AGENTS.md`（功能 worktree 不直接改，设计 §8 留给 release 收口）。

---

## 8. 验收标准

1. `make ci` 全绿，总覆盖率 ≥80%；核心函数与改动行覆盖率 ≥90%（§2 方法统计并贴表）；`gofmt` 干净。
2. 设计 §3 行为矩阵全部由 L1/L2 测试钉住：
   - 生产标准注册：四组目录完整且含 html 灵阅/artifact_id、profile、客户端静态说明、`web：同 content`；主循环请求 tools 无 worker schema；
   - `web` 未注册：目录与 worker 工具集均自动省略 web 且不 panic；
   - `profile` hidden：目录与 retrieval worker 工具集可见，主循环 tools 不可见；
   - `event`：retrieval 组列出且导语/尾句明确可直接用，不误导成必须走 task；
   - 组内顺序：先 client 后 server 字典序（browser: browser,ui.ask_user 后 `web：同 content`）；
   - 工具 ShortDesc/Groups 变更：目录与 worker 工具集自动同步；缺 Catalog/非法 Groups/组元数据坏表启动 panic（含 `InitAgents` 任务注册后的二次校验晚注册的 unified_search/event/task，且位于所有后台 goroutine/服务启动前）；
   - plan/work system prompt 字节一致、重复 Build 字节一致、注册顺序无关。
3. 现有 worker / promptbuilder / tool 测试适配完成且无覆盖削弱（§5 清单逐项打勾）；无 schema/配置/执行语义/前端/Swift 改动；`workerGroupSpecs` 只保留 `playbook`、`clientWhitelist`/`requiresClient` 从 `tool.WorkerGroupMeta` 读取且行为不变。
4. L3 真机 smoke 按 §6 执行通过；若真实 key 不可用则记录未验 + 原因，不阻塞代码评审但须在交付里列出作为未验项。
5. reviewer 评审通过（P0/P1 清零；P2 修复或明确交代）。

---

## 9. 执行记录

### 9.1 L1 单测 / 契约（`make ci`）

- `cd server && make ci`：exit 0；总覆盖率 **85.56%**（19887/23244，≥ `COVER_MIN` 80%）；`go build ./...`、`go vet ./...` 通过；`gofmt -l internal/agent internal/tool internal/agent/promptbuilder internal/appinit` 为空；`git diff --check` 干净。
- 新增/适配测试：`server/internal/tool/worker_catalog_test.go`（T-GRP-01..06、T-CAT-01..05、wrapper 透传）、`server/internal/agent/promptbuilder/tool_catalog_test.go`（T-PROMPT-01..05）、`server/internal/agent/tool_catalog_request_test.go`（T-REQ-01/03）、`server/internal/agent/worker_test.go`（T-GRP-04 推导/元数据/去重/全组无 expose_tools）、既有 fake/断言适配（`builder_test.go`、`subagent_test.go`、`browser_user_tab_test.go`、`ask_user_test.go`、`profile_worker_test.go`、`orchestrator_ephemeral_test.go`、`worker_test.go`）。
- 核心函数覆盖率（`go tool cover -func=data/coverage.out`）：

| 函数/文件 | 覆盖率 | 说明 |
|---|---|---|
| `tool.ValidateAll` | 100.0% | 早/晚注册坏工具 panic 均测 |
| `tool.ValidateCatalog` | 96.3% | 未覆盖 1 条：全局 `WorkerGroupMetas` 坏表 panic 防御分支（坏表纯函数 `validateWorkerGroupMetas` 100% 覆盖） |
| `tool.validateWorkerGroupMetas` | 100.0% | 10 组坏表纯函数用例 |
| `tool.WorkerToolsForGroups` | 100.0% | 含 hidden profile/未注册 web/未知组/未实现 Catalog/nil panic |
| `tool.WorkerGroupServerTools` | 100.0% | 单组等价/未知组/nil panic |
| `tool.WorkerCapabilityCatalog` | 90.9% | 未覆盖防御分支：meta 缺失、server 循环内 provider/Catalog(visible=false) 兜底（名称来自已过滤的 `WorkerGroupServerTools`，正常不可达） |
| `agent.buildWorkerToolset` | 98.0% | 推导/客户端依赖/全组去重等 |
| `agent.normalizeWorkerGroups` / `workerGroupsRequireClient` / `buildWorkerGroupDefs` / `workerExposeDef` | 100.0% | 既有行为回归 |
| `promptbuilder.NewPromptBuilder` | 100.0% | registry 接线 |
| `toolCatalogProvider.Render` | 100.0% | 头/目录/尾、nil/空 registry、plan/work 稳定 |
| 各工具 `Catalog()` | 100.0% | 纯元数据字面量（`Groups`/`ShortDesc`/`Funcs` 断言见 `TestRealToolCatalogWorkerGroups`） |
| `appinit` 接线（`InitTools`/`InitAgents`/`NewDebugJSON`/`InitDebugJSON`） | 0–32% | 按本节口径属纯接线/既有启动逻辑搬移豁免（`ValidateAll` 逻辑本身 100% 覆盖；`InitDebugJSON` 兼容包装由 `TestInitDebugJSONBranches` 覆盖，`NewDebugJSON` 内大块为既有 retention/start 逻辑搬移） |

- 改动行覆盖率（test-plan §2 口径，`git diff -U0 main` 的 `+` 行与 `data/coverage.out` 相交）：**排除 appinit 接线后 133/137 = 97.1%**（`tool/catalog.go` 41/42=97.6%，`tool/worker_groups.go` 54/57=94.7%，其余改动生产文件 100%；appinit 88 条可执行语句按纯接线/搬移豁免）。未覆盖行为分支仅为上述防御分支 + appinit 装配路径。

### 9.2 L2 请求级（`make ci` 内）

- `TestPromptBuilderToChatRequest_CatalogAndToolBoundary`：`promptbuilder.Build`（真实 builder，非手工 system 字符串）→ `mkLlmChatReq`（生产组装）：
  - `SystemPrompt` 含 `### 通过 task 使用的工具组`、`#### content（文档 / HTML / 联网 / 找图）`、`- html：灵阅：`、`artifact_id，不是本地 .html 文件`、`- profile：用户画像。`、`- web：同 content`；
  - `Tools` 名称仅主循环固定集（`task/datetime/event` + canonical 客户端 `fs/shell/browser`），严格不含 `document/html/web/unified_search/message_search/get_summary/image/profile/expose_tools` 及对应函数名（`create`/`get_document` 等）；
  - plan/work `SystemPrompt` 与 `Tools` JSON 字节逐字节一致；
  - `tool_excludes=["event"]` 只从主循环 `Tools` 过滤 `event`，目录仍保留 `- event：事件管理。`（目录反映 worker 可用能力）。
- 既有 `TestMkLlmChatReq_WorkMode_FixedToolSet`、`TestClientToolsCanonicalBytesStableAcrossClientState`、`TestEventRuleAndTaskPredeclareText`、`TestRunSubAgent_*` / `TestMiniReActEnableWorkerTools` 全绿。
- 未单独走完整 `Orchestrator.Run` 捕获：以 `PromptBuilder.Build → mkLlmChatReq` 生产组合作为确定性证据（系统提示来自真实 builder，请求体由生产方法组装）；完整 `Run` 的真实 LLM 行为由 L3 覆盖。

### 9.3 L3 隔离真实 LLM smoke

- 环境：`XHAN_CONF_DIR=<tmp>/conf`（复制 base `conf/config.yaml` + `config.l3smoke.yaml` 覆盖 `server.port: 18085`、`registration_enabled: true`、`allowed_users: ["l3smoke"]`、`disable_background_tasks: true`、`db.driver: sqlite`、`db.database: <tmp>/data/xhan_helper.db`、`llm.debug_persist_json: true`、`storage.image_dir: <tmp>/images`），`APP_ENV=l3smoke`；`server/.env` 的真实 `LLM_API_KEY` / `EMBEDDING_API_KEY` 经环境变量注入（只读入 env，不写入临时配置/仓库/日志）；临时二进制 + 临时 SQLite；未触碰 `~/Library/Application Support/xhanHelper/xhan_helper.db`，测后删除整个临时目录。
- **T-LLM-01（HTML 看板类请求，通过）**：用户「帮我做一个对比 A/B 的 HTML 页面，整理成看板，方便我右栏打开看…（A=后端开发 B=全栈开发 各 3 条差异）」。
  - 主循环首个请求 `SystemPrompt` 含 `### 通过 task 使用的工具组`、`#### content`、`- html：灵阅…不是本地 .html 文件`；41 个主循环 tools 函数全部不属 worker 重工具（无 `html__`/`document__`/`web__`/`unified_search__`/`profile__`/`expose_tools__`）；
  - 主循环 tool_call = `task__run`，`tools=["content"]`，brief objective 明确「用 html 工具生成…右栏可打开…对比看板」、must_return 含 `artifact_id`；
  - worker 请求 `tools` 含 `html__create`/`html__get`/`html__patch`；worker tool_calls = `html__list_tags` → `html__list` → `html__create` → `html__get`；无 `fs__write`/`fs__edit`/`shell__`，未生成任何本地 `.html` 文件；
  - DB `artifacts` 新增行：`5aaba8cf-...`《后端开发 vs 全栈开发：3 组关键差异对比》（tags `对比,职业发展,技术`）。
- **T-LLM-02（同会话第二轮，通过）**：追问「好的，谢谢，内容我看过了，不用再改。」后，两轮主循环 `SystemPrompt` SHA-256 一致（`2684aaa3e849b0ecf1e8fe822a3de9bb4b77c315f867c4c0519f0b893b020ac9`）、`Tools` 规范化 JSON SHA-256 一致（`dec45208d14bf9dc45113dcaae0124191946f6d23a081e8c191f110a0ff07cb0`）；启动日志无校验 panic/错误。
- **T-LLM-04（2 次同类 HTML 采样，通过）**：
  - 第 1 次见 T-LLM-01；
  - 第 2 次新会话（不同主题同类请求：「对比早睡和熬夜的 HTML 页面，整理成时间线看板…」）：主循环 `task__run(tools=["content"])`，brief objective 明确「右栏打开的 HTML 页面（灵阅）…时间线看板」；worker `html__list_tags` → `html__create`；无本地 `.html`；新 artifact `ca6e0722-...`《早睡 vs 熬夜 · 时间线看板》；主循环 `SystemPrompt` / `Tools` SHA 与第 1 次完全一致。
  - 采样备注：同一测试 DB 用**逐字相同**请求另起新会话时，worker 先 `html__list`/`html__get` 找到上一轮已有同主题页面后复用它（`html__list_tags`→`html__list`→`html__get`×3，未新建也未写本地文件）；这是 worker 复用既有产物的合理行为，非本机制失败；随后改用不同主题的同类 HTML 请求完成第 2 次新建采样并通过。
- **T-LLM-03（plan 模式，通过）**：新会话 `init_mode=plan` 请求方案；主循环首轮 `SystemPrompt` / `Tools` 与 work 模式 SHA 一致并含目录；tool_calls 仅只读 `event__search`/`event__list`，未创建任何 artifact；执行层 plan 限制未改变。
- 隔离 smoke 证据：请求/工具边界由 `messages.request_json` 解析，artifact/消息/tool_calls 由临时 SQLite 只读查询；未使用 prod 本地库/未部署。

### 9.4 L4 回归门禁与仓库级检查

- `make ci`：exit 0，总覆盖率 85.56%（≥80%）。
- `make ci-frontend`：exit 0（`node --test` 116 pass / 0 fail；`vite build` 成功；本 worktree 按既有做法临时软链主 worktree `front-end/node_modules` 后移除）。
- `(cd client/xHelper && swift test)`：exit 0（XCTest 33 tests，0 failures；Swift Testing 套件 0 条）。
- UI 用例收集自检 `(cd client/xHelper/scripts/uitest && python3 -m pytest tests --collect-only -q)`：exit 0，**361 tests collected**。
- UI 套件按用户指令未跑（用户在用电脑，留待合并 release 后 `--regress` 集中回归）；本次无 UI 可见行为变化、无新增/改名 UI 用例，`client/xHelper/scripts/uitest/baseline/suite.json` 无 diff（`git diff --name-only main -- .../tests .../baseline/suite.json` 为空）。
- 文件改动边界核对：`git diff --name-only main` 不含 `config/`、`conf/`、`model/`、`controller/`、`service/`、`main_loop_tools.go`、`canonical_client_tools.go`、前端、Swift、migration；生产改动仅 `tool/`、`agent/worker.go`、`agent/promptbuilder/{builder,static}.go`、`appinit/{tools,agents,debug_json}.go` 与文档/测试。
- §5 适配清单 1–10 已逐项完成（`raw_content_access_test.go` 无需 fake、保持通过；`workerGroupSpecs` 字段引用已清零，编译层面保证）。

### 9.5 遗留风险 / 未验项

- L3 真实 LLM 为采样行为：2 次新建采样均满足「task(content) + html 工具写 + artifact + 无本地 .html」，但模型仍可能因既有产物/上下文取舍走复用或异常路径；目录只保证能力信息准确送达，不保证 100% 采样一致。
- UI 套件未在本 worktree 运行（按用户指令留 release 集中回归）。
- `appinit` 装配/启动路径按纯接线豁免，不纳入核心改动行覆盖率分母；`ValidateAll`/目录生成/工具集推导等逻辑函数均 ≥90%。
- 覆盖率的未覆盖防御分支（`ValidateCatalog` 全局元数据坏表 panic、`WorkerCapabilityCatalog` 内部防御跳过）已在 §9.1 逐条说明。

## 10. 评审记录

### 第 1 轮（reviewer 子智能体，2026-12-21）：VERDICT: MAJOR

无 P0；1 个 P1、3 个 P2、3 个 P3，均已修订：

- **P1**：`ValidateCatalog` 只在 `InitTools` 调用，晚注册的 `unified_search`/`event`（`agents.go:88,97`）/`task`（`agents.go:305`）违规不会 panic → 设计改为 `ValidateAll` + `InitAgents` 末尾二次校验；本计划 T-GRP-02/T-REG-02/§5 第 9–10 条/§8/§6 T-LLM-02 补齐晚注册 panic 测试与调用点核查。
- **P2**：`event` 在主循环直持却在「通过 task 使用的工具组」下，导语矛盾 → 设计 §2.3/§4.9/§3 行为矩阵改准确导语与尾句（event 可直接调用、深挖再派 retrieval）；本计划 T-CAT-01/T-PROMPT-01/§8 同步断言（禁止出现「主循环不直接持有这些工具」）。
- **P2**：组内 client/server 顺序未定义且与 `web` 归类矛盾 → 设计 §2.1.2/§2.2/§4.5 明确先 client 后 server 字典序；本计划 T-CAT-01/02 改为 browser 先 `browser,ui.ask_user` 后 server 去重行 `web：同 content`，`web` 不计入 client 顺序。
- **P2**：组元数据坏表测试污染全局、`clientWhitelist` 与 `ClientTools` 两份信息 → 设计抽出纯函数 `validateWorkerGroupMetas(order, metas)`，`ClientWhitelist` 收进 `tool.WorkerGroupMeta` 并互相覆盖校验，`agent.workerGroupSpecs` 只留 `playbook`；本计划 T-GRP-02/T-GRP-06/§5 第 1–5、10 条同步。
- **P3**：体积估算更新为期望段约 1129 字符 / 2267B（旧段约 255 字符 / 475B，净增约 874 字符）；已在 design §2.3/§7 修正。
- **P3**：测试计划事实引用更正（`TestMkLlmChatReq_WorkMode_FixedToolSet` 在 `worker_test.go:346`；`mkLlmChatReq` 为生产方法，`toolDefsJSON` helper 在 `context_cache_tools_test.go`）。
- **P3**：L3 临时配置必须覆盖 `db.driver=sqlite`/database/registration_enabled/allowed_users 等最小键，`debug_persist_json` 队列 flush 1s 轮询 → §6 已列最小配置与验证步骤、删除不确定兜底句。
- **P3**：`WorkerToolsForGroups`/`WorkerGroupServerTools` nil receiver panic、仅 `WorkerCapabilityCatalog` nil 返回空串 → design §2.2/§4.12、本计划 T-CAT-03/05 补断言。

### 第 2 轮（reviewer 子智能体，2026-12-21 复审）：VERDICT: PASS

第 1 轮问题均已确认修掉，无新 P0/P1/P2；9 条 P3 文档建议已全部落实：

- L3 配置明确两步复制/覆盖 + `export ALLOWED_USER`；
- 行为矩阵 Groups 非法/为空语义修正；event 规则与目录尾句分工明确；
- content/retrieval 矩阵顺序改字典序；T-CAT-01 golden 比对范围明确；
- 测试适配清单移除 `raw_content_access_test.go` 的 fake `unified_search` 误注，更新真正需补 Catalog 的 fake 清单；
- §1 现状引用改 `subagent_test.go`/`browser_user_tab_test.go`；
- `task` 二次注册与 `ValidateAll()` 移到 orch 创建后、后台任务启动前（失败无副作用）；
- agent 旧组常量名以别名指向 `tool.WorkerGroup*`，不复制字面量。

## 11. 实现评审记录

- 第 1 轮（reviewer 子智能体，2026-12-21）：VERDICT: MINOR（无 P0/P1）——1 个 P2（`InitAgents` 在 `ValidateAll()` 前已启动向量预热/debug JSON/trace/raw_contents 清理 goroutine）+ 1 个 P3（文档头部状态/执行记录待测试收口回填）。P2 已修：`debug_json.go` 拆出 `NewDebugJSON` 延迟启动 + `InitDebugJSON` 兼容包装，`agents.go` 将全部后台 goroutine/服务启动移到注册 task + `ValidateAll()` 之后；P3 已于本测试收口提交回填。
- 第 2 轮（reviewer 子智能体，2026-12-21 复审）：**VERDICT: PASS**，确认所有后台 goroutine/服务启动均在 `ValidateAll()` 之后、`debug_json.go` 拆分保持既有行为、无新 P0/P1/P2。详见 `docs/code-review/tool-capability-catalog/2026-12-21.md`。
