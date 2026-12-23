# 测试计划：Worker 角色与可配置能力（只读工具面 / 预算参数化 / DB 角色）

> 2026-12-23 · 配套设计：`docs/design/worker-roles/design.md`
> 状态：**已执行 L1/L2/L3（§9 已回填）**（评审记录见 `docs/code-review/worker-roles/2026-12-23.md`）
> 硬门禁：本次新增/改动核心函数与改动行单测覆盖率 ≥90%；`make ci` 总覆盖率 ≥ `COVER_MIN`（80%）；行为矩阵由确定性单测/请求级测试直接钉住；真实 LLM 行为用隔离 dev smoke 验证（真实 key 不可用则记未验 + 原因，不伪造通过）。

---

## 1. 测试目标与分层

要防住的回归：

1. **只读面被绕过**：worker 通过组白名单、角色白名单或 `expose_tools` 拿到 `bookkeeping` 写函数（`create_bill/update_bill/batch_update_bills/cancel_bill`），或只过滤了请求体展示但执行层 `allowed` 仍放行。
2. **预算仍被写死**：task/role/global 优先级错、超限静默截断、续跑用新配置覆盖旧快照、`MiniReAct` 实际轮次/timeout 没用解析值。
3. **角色快照不可复现**：续跑重读 `worker_roles`，角色改 playbook/组/effort/预算后旧 `task_id` 行为变化；旧子会话被误当角色任务。
4. **role/tools 边界破**：同时传 `role` 与 `tools` 被接受、带 role 仍下发 `expose_tools`、通用 worker 行为回归、`task` schema 角色 enum 导致请求体随角色编辑变化。
5. **角色编辑不可靠**：校验放过非法组/函数/effort/预算、跨用户读写、内置角色被删、`inspect_tools` 不反映组白名单或把大 schema 无控制地灌进主上下文、plan 模式能写角色。
6. ** Prompt / 缓存回归**：角色清单顺序不稳定、plan/work system prompt 字节不一致、角色查询失败阻断聊天、`worker_role` 未进主循环固定工具集或未生效。
7. **DB / seed 回归**：AutoMigrate 在 MySQL/SQLite 失败、唯一索引缺失、seed 重复插入或循环逐条查库（N+1）。

| 层 | 内容 | 何时跑 | 通过标准 |
|---|---|---|---|
| L1 单测 / 契约 | config / tool 组白名单 / 角色校验与 repo / task 参数 / RunSubAgent / `worker_role` / `inspect_tools` / promptbuilder / orchestrator | 开发中 + `make ci` | 全绿；核心函数与改动行 ≥90% 覆盖率；无空断言 |
| L2 请求级捕获（`make ci` 内） | `agent` 包 scripted mock LLM：捕获真实 `ChatRequest`，断言角色清单进 system prompt、请求体 tools 字节稳定、角色 worker 请求 prompt/effort/tools/预算 | 开发中 + `make ci` | 断言实际请求结构/字节与落库 `Extra`，不只测 helper |
| L3 Dev 真机 smoke | 隔离 `APP_ENV=dev` / 真实 LLM key：LLM 调 `inspect_tools`→`create_role`→`task(role)`，只读账单/预算/角色编辑/续跑快照/plan | 开发完成、评审通过后由 agent 执行 | 行为与落库符合 §6；失败记录实际请求/断言，不伪造 |
| L4 回归门禁 | `make ci`、覆盖率、`gofmt`、既有测试适配、范围核对 | 开发后 + 交付前 | 全绿；总覆盖率 ≥80%；核心 ≥90%；不碰 prod 本地库、不部署 |

> 前端 / Swift / controller HTTP 接口本轮不改；除新用户注册 seed 的接线测试外，不新增 HTTP 接口级或 UI 测试。

---

## 2. 覆盖率口径与统计方法

- **总门槛**：`make ci` 的 `COVER_MIN=80%` 继续满足。
- **核心门槛：改动行与核心函数均 ≥90%**，统计范围：
  - `tool/worker_groups.go`：`WorkerGroupOrder` / `WorkerGroupMeta` 白名单 / `WorkerToolsForGroups` / `WorkerCapabilityCatalog` 中被改逻辑
  - `tool/catalog.go`：`ValidateCatalog` / `validateWorkerGroupMetas` 新增 server 白名单校验
  - `tool/task.go`：`taskRunParams.validate` / schema / `Execute` 新参数透传
  - `tool/worker_role.go`（新）：校验 helper、CRUD 各函数、`inspect_tools`
  - `agent/worker.go`：`buildWorkerToolset` 函数过滤/交集、`buildWorkerGroupDefs`、`buildWorkerSystemPrompt`、`workerGroupsFromExtra`/快照续跑 helper
  - `agent/subagent.go`：角色解析、快照/预算落库、续跑分支、effort/预算/模型接线
  - `agent/orchestrator.go`：`New`/角色查询接线、`Run` 查询角色传 `BuildOptions`
  - `agent/promptbuilder/builder.go` / `static.go`：角色清单渲染/排序/空清单/降级
  - `model/worker_role.go`、`service/worker_role_repo.go`：CRUD、seed、JSON 编解码、用户隔离、内置保护
  - `config/config.go`：新字段默认/merge/validate
  - `app/*` / `appinit/*`：AutoMigrate/Repo 装配/工具注册/seed/Orchestrator 注入（纯接线可列豁免，但 `SeedBuiltinRoles`、`worker_role` 注册与 `mainLoopServerTools` 必须测到）
  - `controller/auth.go` / `controller/admin_user.go` / `service/user_repo.go`：三条用户创建路径的 seed 接线与事务回滚测试（覆盖 register / admin / 本地 `EnsureByUsername`）
- **统计方法**（同 `docs/design/tool-capability-catalog/test-plan.md` §2）：
  1. `cd server && TZ=UTC PATH="$(go env GOROOT)/bin:$PATH" go test ./... -count=1 -coverprofile=data/coverage.out`
  2. `go tool cover -func=data/coverage.out` 过滤上述文件/函数。
  3. 改动行覆盖率：`git diff -U0 main -- <file>` 取 `+` 行号集合，与 cover block 相交统计 `Σ(numStmts | count>0) / Σ(numStmts)`；纯注释/结构体/常量/纯接线/不可达防御分支逐条列豁免原因。
  4. 未覆盖行业务分支零容忍；L2 测试位于 `internal/agent` 计入同包覆盖。
- **断言口径**：钉返回值、落库行/JSON 字段、prompt 精确片段/顺序/SHA、请求 `ChatRequest` 字段、`allowed` 白名单、panic 消息、错误中文关键字；禁止「调用一下不报错」和只验非空。

---

## 3. 测试夹具与约定

### 3.1 `tool` 包

- 新增 `worker_role_test.go`、扩展 `worker_catalog_test.go` / `task_test.go`：
  - 最小 fake `Tool` + `CatalogProvider`：`name/shortDesc/groups/functions/readOnly` 可配置；fake `bookkeeping`（含 4 个写函数 + 7 个只读函数，`ReadOnlyFuncs` 按真实 `BookkeepingTool` 口径）用于白名单测试。
  - `newTestWorkerRoleTool(t, repo, reg, limits)` 用内存 fake role repo 或 SQLite 测试库；`requirePanicContains` 复用现有 helper。
  - 校验 `ValidateCatalog` / `validateWorkerGroupMetas` 时注册所需工具，不修改包级全局表（坏表用纯函数参数构造）。
  - `inspect_tools` 测试用真实 `BookkeepingTool` 零值 + fake 组工具，断言输出 JSON 结构与顺序；大 schema 投影测 `ProjectionWrapper`/`Projector` 实际返回 `raw_id`。

### 3.2 `agent` 包

- 请求级夹具沿用 `syncMockLLM`（`profile_worker_test.go` 现有）记录 `ChatRequest` 与 `reqs`；`runWorker` 走 `RunSubAgent`，断言请求体 `SystemPrompt` / `Tools` / `Thinking` / `Effort`。
- 角色 repo 用内存 fake（`FindByName`/`ListEnabledByUser`/`Update...` 预置角色）或 SQLite test DB；`OrchestratorConfig.WorkerRoleRepo` 注入 fake，记录查询次数验证每轮一次。
- 捕获子会话 `Extra`：复用 `subConvRepo` 内存/SQLite，断言 `WorkerRoleSnapshot` / `WorkerBudget` JSON 落库；角色表在建任务后故意修改/删除/禁用，再续跑断言仍用旧快照。
- `buildWorkerToolset` 测试 fixture registry 注册带 `Catalog/Groups` 的 fake；断言 `allowed` 精确到函数名（不只是 defs）。

### 3.3 `service` / `model` 包

- SQLite 测试库 `AutoMigrate(&model.WorkerRole{}, ...)`；MySQL 兼容在 L3 手动验证（本地 dev MySQL）。
- 注入 GORM callback / SQL 计数观察 seed 是否 N+1；幂等测试重复调用 seed 两次。

### 3.4 `promptbuilder` / `config`

- `BuildOptions.WorkerRoles` 传不同顺序切片验证输出按 name 排序；空切片不输出角色节；角色名称/描述含中文/特殊字符按原样转义/渲染（无额外 markdown 破坏）。
- 配置测试复用 `config.Load` / `merge` 测试夹具，不写真实 `.env`/密钥。

---

## 4. L1 测试清单

### 4.1 预算配置与参数化（T-CFG / T-BUD）

| ID | 测试 | 关键断言 |
|---|---|---|
| T-CFG-01 | 新默认值与 shipped 配置 | 常量默认 `explore_max_iterations=20`、`explore_timeout_seconds=600`、`max_iterations_limit=40`、`timeout_seconds_limit=1800`；**直接加载真实 `server/conf/config.yaml` 与 `server/conf/config.dev.yaml` 后生效值也是 20/600 + 40/1800**（防只改常量/夹具而 shipped 配置仍写 15/300） |
| T-CFG-02 | 覆盖与校验（钉死行为） | env 文件覆盖 limit/默认值后 merge 生效；**limit 省略/0 → 取默认 40/1800（不报错，兼容现有零值 Config validate 测试）**；limit 为负值或显式正值 `< 默认值`（默认回退/补齐之后）→ `Load` 返回错误（错误关键字含 limit / 默认值）；默认值 `0` → 回退常量 20/600，负值报错；`reasoning_effort` 四档校验仍通过 |
| T-BUD-01 | task 参数边界表驱动 | `max_iterations` 省略/0 合法；2、limit 接受；1、limit+1、负数报错；`timeout_seconds` 30、limit 接受；29、limit+1、负数报错；错误信息含上下界（含实际 limit 值） |
| T-BUD-02 | 优先级 | 表驱动：task 显式 > role 默认 > 全局默认（max_iterations 与 timeout 两条独立验证）；role 字段为 0 时回落全局 |
| T-BUD-03 | 实际生效 | `RunSubAgent` 构造的 `MiniReAct.MaxIterations == 解析值`、ctx deadline ≈ 解析 timeout；`buildWorkerSystemPrompt` 显示文字同步解析值（stub 捕获） |
| T-BUD-04 | 快照落库与续跑 | 创建子会话 `Extra.WorkerBudget` 写入解析值；带 `task_id` 续跑沿用快照（即使全局/角色变更）；续跑传不同非零预算报错；旧子会话无 `WorkerBudget` 首次续跑：**未显式传预算也把解析出的全局默认写入 `WorkerBudget`**（显式传则写入显式值），第二次续跑不同值报错（防首次不落快照绕过） |
| T-BUD-05 | 非法值不静默 | 超上限/非法返回 tool 参数错误；不截断、不修改调用方参数 |

### 4.2 只读工具面 `bookkeeping` 组（T-GRP）

| ID | 测试 | 关键断言 |
|---|---|---|
| T-GRP-01 | 组元数据与 playbook | `WorkerGroupOrder` == `[content, retrieval, files, browser, bookkeeping]`；`WorkerGroupMetas[bookkeeping]` Label 正确、无 Client 依赖；`ServerFuncWhitelist["bookkeeping"]` == 7 个只读函数集合（顺序固定）；`workerGroupSpecs` 含 `bookkeeping` 且有非空 `bookkeepingPlaybook`；**`ValidateWorkerGroupSpecs()` 断言每个 `WorkerGroupOrder` 组都有非空 playbook（缺书/空串失败）**；`normalizeWorkerGroups(["bookkeeping"])` 成功；`buildWorkerSystemPrompt`/`enable` 取到非空 playbook |
| T-GRP-02 | `BookkeepingTool.Catalog().Groups` 与 ShortDesc | 含 `bookkeeping`；`ShortDesc` **含「只读」且带限定语「仅主循环/worker 仅只读」**（不出现无限定的「加/改/删账单」式 worker 可写误导；目录、inspect_tools、角色校验同口径）；主循环 `bookkeeping` 工具定义仍为全量（主循环不受影响） |
| T-GRP-03 | 组白名单 fail-closed 校验 | `ValidateCatalog` / `validateWorkerGroupMetas`：合法白名单通过；**非 nil map 缺已注册工具 key → panic**；空数组 → panic；函数不存在 panic；函数非只读（`create_bill`）panic；tool 不属于该组 panic；未注册可选工具不 panic；`bookkeeping` 未注册时跳过（与现有 web 可选口径一致）；构造「缺 key」坏元数据断言不回落全量 |
| T-GRP-04 | `buildWorkerToolset` 过滤与 allowExpose | 通用 worker `tools=["bookkeeping"]`：defs 只含 7 个只读函数、base 工具、`expose_tools`（未全组时，`allowExpose=true`）；`allowed["bookkeeping"]` 为 7 个函数名（非 nil）；prompt 含非空 `bookkeepingPlaybook`；调用 `create_bill` 被 MiniReAct 执行层拒绝；角色 worker `allowExpose=false` 时即使组数 <5 请求体也无 `expose_tools`、`allowed` 不含 `expose_tools` 且 MiniReAct 拒绝该调用 |
| T-GRP-05 | 角色白名单交集、显式拒绝与客户端/UI | 角色 `whitelist={"bookkeeping":["query_bills","get_monthly_stats"]}` → defs/allowed 只有交集；角色试图列 `create_bill` 在角色校验直接报错；角色白名单函数名不存在报错；**`{"bookkeeping":[]}` 为合法显式拒绝（该工具不下发、不报错）**；角色 `{fs:["glob","grep","read"]}` 客户端过滤生效、明确要求但 0 函数运行期报错；**角色 `{"fs":[]}` 时不再要求客户端提供 fs、不报「缺少 fs 工具」**；角色 `{"ui":[]}` 不注入 `ui.ask_user`、`allowed` 不含 `ui`；`{"ui":["ask_user"]}` 正常注入并 `allowed["ui"]` 含 `ask_user`；`{"ui":["ui.ask_user"]}` 不匹配运行期报错；未写 `ui` 继承 browser 组默认 |
| T-GRP-06 | `expose_tools` 仍受限与描述同步 | 通用 worker 起始 `content`，运行中 enable `bookkeeping` → 返回只读 7 函数与**非空 `bookkeepingPlaybook`**；`workerExposeDef` 描述/枚举由 `WorkerGroupOrder` 生成（含 `bookkeeping`，不再写死四组）；`expose_tools` 不能绕过组白名单；角色 worker `allowed` 无 `expose_tools` 且执行层拒绝 |
| T-GRP-07 | 目录与既有顺序 | `WorkerCapabilityCatalog` 新增 `#### bookkeeping（只读账单查询与统计）` 且 `bookkeeping` 行描述含只读说明；旧四组顺序/内容保持（golden 更新）；`task.tools` enum 1–5 与 `taskToolsMax=5` 生效（6 个报错）；新组 playbook 与 prompt 字节稳定 |

### 4.3 角色模型、仓储与 seed（T-ROLE）

| ID | 测试 | 关键断言 |
|---|---|---|
| T-ROLE-01 | AutoMigrate / JSON 编解码 / Enabled=false | SQLite 建表成功；GroupsJSON/WhitelistJSON 往返一致（含空 `{}`/nil）；唯一索引 `(user_id,name)` 生效（重复创建报错）；`Create` 显式 `Enabled=false` 落库读回仍为 false（防 GORM default:true 回填）；显式 true 仍 true |
| T-ROLE-02 | CRUD / 用户隔离 | Create/FindByName/FindByID/ListByUser/ListEnabledByUser/Update/Delete 正确；按 name 排序；跨用户查/改/删返回不存在/失败；`Update` 不能改 UserID/Name/IsBuiltin |
| T-ROLE-03 | 内置保护 | `delete` 内置返回错误；内置可 `Update`（改 prompt/effort/enabled）；禁用角色不出现在 `ListEnabledByUser`；`FindByName` 仍能查到但 RunSubAgent 拒绝 |
| T-ROLE-04 | seed 幂等与性能 | 初始 0 行 → seed 4 条（researcher/ledger_keeper/doc_builder/bookkeeping_review），字段符合设计 §4.3；重复 seed 不新增（OnConflict DoNothing）；多用户分页一次性 seed 不产生 per-user 查询循环（计数断言/批处理）；已有内置角色被编辑后再次 seed 不覆盖；DB 真实错误向上返回不吞 |
| T-ROLE-05 | 配置解析 helper 与依赖边界 | 纯结构归一 helper 在 model/独立包（不 import tool）；name 前后空白 trim 后校验、内部空格/换行/控制字符拒绝；description 换行/控制字符拒绝；groups/whitelist/effort/budget/长度错误信息明确；规范化 groups 顺序、effort 小写、whitelist 空 map 归一；`service` 不 import `tool`（构建依赖检查/代码评审确认） |

### 4.4 `task` schema 与运行时分流（T-TASK / T-SUB）

| ID | 测试 | 关键断言 |
|---|---|---|
| T-TASK-01 | 参数校验矩阵 | 仅 role、仅 tools、两者都无（新任务报错 / 有 task_id 允许）、两者都有、role+legacy `subagent_type`、role 超 50、tools 5 个合法、6 个报错、未知组报错；role/tools 互斥错误关键字「互斥」；**role `" role "` 被 trim 为 `role` 接受；内部空格/换行/控制字符拒绝**；续跑 `task_id` + 空 role/tools 的校验通过；续跑 `task_id` + role + tools 仍报互斥 |
| T-TASK-02 | schema 静态 | `task.Functions()` properties 含 `role`、`max_iterations`、`timeout_seconds`；`Parameters["required"]` 精确为 `["description","objective"]`（**不含 `tools`**）；`role` 无 `enum`（请求体字节不随角色变化）；`tools` enum 含 `bookkeeping`；`tools` 描述写明「未传 role 时必填」；`Catalog`/`Description` 角色优先措辞、不再手写角色名单 |
| T-TASK-03 | 参数透传与上限注入 | `Execute` 把 role/预算写入 `SubAgentRunOptions`；`TaskTool` 注入 max_iterations_limit/timeout 上限，超限在 tool 参数校验报错；`RunSubAgent` 对角色默认预算再次校验越界；成功/失败结果原样返回 envelope（回归） |
| T-SUB-01 | 新任务带 role | 查 role（一次）→ 校验 → 生成快照/预算 → 子会话 Extra 落库，**逐字段断言** `SubAgentType="worker"`、`WorkerRole=role.Name`、`WorkerTools==snapshot.Groups`、`WorkerRoleSnapshot==解析快照`、`WorkerBudget==解析预算` → toolset 按快照组/白名单/交集（`allowExpose=false`，`allowed` 不含 `expose_tools`）→ prompt 使用角色版 base（不含 tools 预声明/expose_tools 指令）+ role playbook + 各初始组 playbook（含非空 `bookkeepingPlaybook`，顺序稳定）→ `Client` 为 flash、`Thinking/Effort` 取 role → 无 `expose_tools`；断言 mock LLM 请求体 |
| T-SUB-02 | 不存在/禁用/过期角色 | 不存在/禁用报错并列出可用角色名；角色引用已移除工具/函数报错「配置已过期」且不静默过滤；客户端工具过滤后为空报错；角色 `ui` 空数组不注入 `ui.ask_user` |
| T-SUB-03 | 角色参数与特性 | reasoning_effort 四档表驱动（none→false+""；low/high/max→true+值）；**角色 effort 省略/空在创建与 seed 时规范化为 `low` 并持久化；运行时快照/旧数据 effort 为空也按 `low`**（即使全局 `SubAgentReasoningEffort=high`，角色仍用 low；通用 worker 才跟随全局 high——回归断言）；角色默认预算优先于全局；模型始终 flash（注入 fake flash/pro 验证 pro 不被调用）；角色默认预算超过当前 limit 报错 |
| T-SUB-04 | 续跑快照不可变与 task_id-only/旧类型兜底 | 创建带 role 子会话后修改角色 playbook/groups/effort/预算、禁用或删除角色 → 带同 `task_id` 续跑（可只传 task_id，不传 role/tools）仍用旧快照、不查 role 表（fake repo 查询计数不增加）；**传相同 role / 相同预算续跑成功**；传不同 role/任意非空 tools/不同预算均报错；快照引用已移除函数/工具 → 续跑前置校验报错（不静默降级）；旧无快照子会话传 role 报错；**旧无快照子会话按旧 `SubAgentType`（web_explore/file_explore/file_edit/user_context）可续跑还原组**，既无 WorkerTools 也无合法旧类型才报错；旧通用 worker 不传 tools 用已存 `WorkerTools`、传 tools 并集回归；`requestedWorkerGroups` 旧逻辑在 task_id 续跑分支不会被先调用（step 0 顺序重构测试） |
| T-SUB-05 | 通用 worker 回归 | 无 role 的现有测试全绿：tools 并集续跑、expose_tools、旧 `SubAgentType` 别名、客户端组错误分支；预算新参数生效但不改变旧缺省行为 |
| T-SUB-06 | 快照 JSON / Extra 兼容 | 旧 `ConversationExtra` JSON（无新字段）解析不报错；快照 marshal 后落库再读出与创建时一致；Admin 子任务列表展示不崩（若读取额外字段保持兼容） |

### 4.5 `worker_role` 工具与 `inspect_tools`（T-TOOL / T-INSPECT）

| ID | 测试 | 关键断言 |
|---|---|---|
| T-TOOL-01 | 注册与契约 | `worker_role` 在主循环固定工具集 `mainLoopServerTools`；`CatalogProvider` 有 ShortDesc、`Groups` 为空；不在任何 worker 组；`ReadOnlyFuncs` 仅 `list_roles/get_role/inspect_tools=true`；`ValidateAll` 通过 |
| T-TOOL-02 | CRUD 成功路径 | create 返回完整角色并落库；`create_role(enabled=false)` 即使省略预算也存 false；list 按 name 排序摘要；get 返回完整（含 playbook/whitelist）；update 局部字段（含 `enabled=false`、清空 whitelist `{}`）；`update_role` 显式 `max_iterations:0`/`timeout_seconds:0` 清回全局默认、省略字段保持不变；delete 自定义角色成功；内置 delete 报错 |
| T-TOOL-03 | CRUD 错误/边界 | 重名、超长 name/description/playbook、空 playbook、**name 内部空格/换行、description 含换行/控制字符**、非法 groups、非法 per-key whitelist 函数/组外 key、非法 effort、预算越界、update 不存在/内置改名（name 不可改）、未知函数名、**top-level `whitelist` 为 `null`/`[]`/字符串/数字报错（必须是 JSON 对象；per-key `[]` 仍为合法显式拒绝，另在 T-GRP-05 覆盖）**；校验失败不产生/不修改 DB 行 |
| T-TOOL-04 | 用户隔离与 plan 模式 | 用户 B 看不到/改不了用户 A 角色；plan 模式 `list_roles/get_role/inspect_tools` 可执行，`create/update/delete` 被执行层拒绝（用执行层 helper/registry 测试） |
| T-TOOL-05 | 解析与校验错误不吞与日志脱敏 | repo 报错向上返回 `Success:false`；用 `log.SetOutput` 捕获：日志含角色名/操作，**不含 playbook 全文/调用参数敏感内容** |
| T-INSPECT-01 | summary 结构 | 无过滤返回全部 5 组按固定顺序；每组含 id/label/requires_client/tools；每 tool 含 name/short_desc/functions（name/description/read_only）；`bookkeeping` 只列 7 个只读函数且 `read_only=true`；summary 不返回 parameters；description 截短到约定上限（首句/≤80 字符） |
| T-INSPECT-02 | 过滤与 detail（语义钉死） | `groups=["bookkeeping"]` 只返回该组；`tools=["document","bookkeeping"]` 只返回对应工具；**`groups`+`tools` 同时传 = 先按 groups 再从其中按 tools 过滤（交集），断言精确输出**；`detail="full"` 每函数带完整 description + `parameters` 原 schema；未知组/工具报错关键字含可选值 |
| T-INSPECT-03 | 客户端组（运行时函数名口径） | `files`/`browser` 只返回静态元数据（无伪造函数 schema），label/requires_client 正确；**`ui` 输出 `server_name:"ui"` + 运行时函数名 `ask_user`（不输出展示名 `ui.ask_user` 作为 whitelist 值）**；未注册的 web 不出现/不崩 |
| T-INSPECT-04 | 投影/体积（真实工具集） | 构造大 full schema 触发 `Projector` 原文外置：结果含 `raw_id` 指针且原文落 `raw_contents`，主循环可 `raw_content.read` 续读；**用含真实 `BookkeepingTool` + 生产等价工具描述的 registry 断言 summary 全组 JSON ≤8KB 且不触发投影**（fake 小 registry 只作辅助）；超限则压缩描述/失败 |
| T-INSPECT-05 | 组白名单同步 | 注册新 tool/改 ShortDesc/改组白名单后 `inspect_tools` 自动同步（无第二份手写名单）；`bookkeeping` 写函数永远不出现；`BookkeepingTool.ShortDesc` 含「只读」+「仅主循环」限定语（不出现无限定写措辞）并进目录 golden |

### 4.6 PromptBuilder / Orchestrator 接入（T-PROMPT / T-ORCH）

| ID | 测试 | 关键断言 |
|---|---|---|
| T-PROMPT-01 | 角色清单渲染与角色优先规则 | `BuildOptions.WorkerRoles` 非空时「工具使用」段按顺序含 `### 可用子代理角色（常规任务优先用 role）` 与 `- name：description（允许组：...；effort：low）`；与通用组目录顺序固定；空列表不输出角色节且与旧无角色 prompt 一致（除新增 bookkeeping 组 golden）；`toolCatalogProvider` opts 感知接口（`RenderWithOptions` 或 Build 特判）能拿到 `WorkerRoles`，其它 provider 不回归；`subagentPriorityRule`（「子任务优先」段）含角色优先/无合适角色再用 tools 指引，不含旧手写组能力清单 |
| T-PROMPT-02 | 字节稳定 | `WorkerRoles` 逆序输入输出相同（按 name 排序）；连续 Build 两次 SHA 一致；`Mode work` == `Mode plan` 字节一致；`BriefAnswer=true` 只多回答长度段、角色/目录段逐字节不变；无 map 遍历顺序抖动；角色 `Description` 含换行在角色校验阶段被拒（不进入渲染），渲染层兜底单行化测试 |
| T-PROMPT-03 | 降级 | Orchestrator `ListEnabledByUser` 返回错误：仅记录一次日志（日志含 error）、`BuildOptions.WorkerRoles` 为空、对话请求继续且不含角色节；返回空列表正常不记错误 |
| T-ORCH-01 | 查询口径、用户隔离与依赖注入 | 每次 `Run` 调用角色 repo 查询**恰好一次**、`runReActLoop` 内零次（不重复查询/不在轮内查）；两个用户注入不同角色清单，各自 system prompt 只含自己的角色（跨用户隔离）；`workerRoleLister` 接口 fake 注入；`OrchestratorConfig` 缺 repo 时 `New` panic（测试）；`ListEnabledByUser` 仅取 enabled；现有 `New(&OrchestratorConfig{})` 测试构造统一适配（§5 清单） |
| T-ORCH-02 | 请求级捕获 | 真实 `PromptBuilder.Build` → `mkLlmChatReq` / Orchestrator 首轮 mock：`req.SystemPrompt` 含角色清单与新 bookkeeping 组；`req.Tools` 仍固定主循环集 + `worker_role`（含客户端 canonical），不含 worker 重工具 schema；角色编辑后下一次请求 system prompt 变化但 `req.Tools` 字节不变（`task` 无 enum） |
| T-ORCH-03 | 角色 worker 真实请求 | `RunSubAgent` mock LLM 捕获：带 role 请求的 system prompt 使用 `workerRoleBasePrompt`（不含 tools 预声明/expose_tools 指令）+ role playbook + 组 playbook，tools 为角色组过滤后定义，`Thinking/Effort` 符合角色；无 `expose_tools`；通用 worker 请求有 `expose_tools`、旧 base prompt 且无 role playbook（回归） |

### 4.7 配置/装配/迁移接线（T-WIRE）

| ID | 测试 | 关键断言 |
|---|---|---|
| T-WIRE-01 | AutoMigrate 与 Repo | `app.AllModels()` 含 `WorkerRole`；`app.Repos` 装配 `WorkerRole` 非 nil；测试启动 AutoMigrate 建表成功 |
| T-WIRE-02 | 工具注册与主循环白名单 | `InitTools` 注册 `worker_role`（LoggingWrapper 包裹后仍可通过 `Name()`/`ReadOnlyFuncs`/`Catalog` 查到？如 wrapper 透传已有模式验证）；`mainLoopServerTools` 含 `worker_role`；`mainLoopAllowsServerTool("worker_role", ...)` 放行；角色限额从 `cfg.SubAgent` 注入 TaskTool/WorkerRoleTool |
| T-WIRE-03 | 三条用户创建路径 seed | register `controller/auth.go`、管理员建用户 `controller/admin_user.go`、本地 `service/user_repo.go::EnsureByUsername` 均在同事务 seed 4 条内置角色；`userRepo.Create` 内部事务内批量 Create（不是 controller 另开事务）；任一 seed 失败回滚用户创建并返回错误；重复创建/已存在用户不产生重复行 |
| T-WIRE-04 | 启动 seed 幂等与分页 | `SeedBuiltinRoles` 对已有用户分页（每页 200）只补缺；OnConflict DoNothing 仅忽略唯一冲突、真实错误返回；不覆盖用户编辑；批量查询+批量插入避免 N+1（记录 SQL 次数/注入 gorm logger）；并发调用幂等 |

---

## 5. 既有测试适配清单（实现时逐项处理）

> 新增第 5 组、新增主循环工具、新增 `OrchestratorConfig` 依赖、预算默认值变化会打破以下现有测试/夹具，必须在同一提交里适配，不能删掉覆盖：

- [ ] `server/internal/tool/worker_catalog_test.go` / `main_loop_test.go` / `task_test.go`：组数 4→5、`WorkerGroupOrder` 期望、`WorkerCapabilityCatalog` golden（含 `bookkeeping` 只读 ShortDesc）、`task.tools` enum/校验、`taskToolsMax` 5、`tools` 必填文案、`required` 移除 tools 的 schema 断言；`task` 描述断言更新；`NewTaskTool` 新签名/limits 注入适配。
- [ ] `server/internal/tool/catalog_test.go`（或 `part1_stub_test.go`）：新增 `ServerFuncWhitelist` fail-closed 校验分支（缺 key/空/非只读/组外）；所有注册 stub 工具的测试补 `Catalog` 形态符合新校验（不削弱既有断言）。
- [ ] `server/internal/agent/worker_test.go` / `subagent_test.go` / `browser_user_tab_test.go` / `ask_user_test.go` / `worker_writes_test.go:469` / `raw_content_access_test.go:31,43`：`workerGroupSpecs` 5 组断言（含 bookkeeping playbook）；`normalizeWorkerGroups` 改查 `WorkerGroupMetas`；`buildWorkerToolset` 新签名（`allowExpose` + 角色白名单参数）全部调用点适配并断言交集/`allowed` 精确到函数；客户端白名单交集/`ui` 注入条件；角色版 base prompt；`expose_tools` 数量/组枚举；新增 role 子会话与快照测试；旧 `len(workerGroupOrder)==4` 期望改 5。
- [ ] `server/internal/agent/orchestrator*_test.go`（含 `orchestrator_coverage_test.go:151,239,325`）/`subagent_test.go:134,138`：构造 `OrchestratorConfig` 统一通过 helper 补 `workerRoleLister` fake（或 noop），新增缺依赖 panic 测试；**直构 `&Orchestrator{}` 并调用 `Run` 的夹具（`orchestrator_streaming_test.go:127 newTestOrchestrator`、`orchestrator_helpers_test.go:239`、`context_cache_layout_test.go:704`、`orchestrator_streaming_test.go:416,540`）全部注入 noop/fake lister**；固定工具集数量/名称断言补 `worker_role`；主循环请求 tools 捕获测试补 `worker_role` schema 且仍禁止 worker 重工具。
- [ ] `server/internal/agent/promptbuilder/builder_test.go`：无角色 prompt golden 更新（新增 bookkeeping 组 + 角色节空时不含）；plan/work 字节断言保持；`StaticProvider` opts 接口/`toolCatalogProvider.RenderWithOptions` 适配；直接调用旧 `Render` 的测试更新。
- [ ] `server/internal/config/config_test.go`：默认值断言从 15/300 改 20/600；新 limit 字段默认/merge/校验测试；`Effective*` 相关断言保持；增加**加载真实 `server/conf/config.yaml` 与 `server/conf/config.dev.yaml`** 的场景断言（dev 不再停留 15/300，新 limit 为 40/1800）。
- [ ] `server/internal/controller/auth_cookie_test.go:92`、`auth_test.go:64,80`、`auth_reminders_profile_test.go:23,29,34,39`、`chat_history_e2e_test.go:214`、`compact_test.go:95`：`registerUser` / 用户创建测试迁移 `worker_roles` 并走真实 `seedBuiltinWorkerRolesTx`（seed 不吞错）；`OrchestratorConfig` 构造统一注入 noop/fake `workerRoleLister`（防 `New` panic）。
- [ ] `server/internal/app/*_test.go` / `appinit/*_test.go`：`AllModels` 表清单断言（如有）补 `WorkerRole`；Repo 装配、启动 seed 接线测试；`InitAgents` 注入 `WorkerRoleRepo` 的 fixture 适配；`appinit` 测试若创建工具 registry 需注册 `worker_role` 依赖的 repo/limits。
- [ ] `server/internal/service/user_repo_test.go:26`、`middleware/auth_test.go:24`、`controller/handlers_batch2_test.go:171`、`appinit/router_test.go:18`、`service/misc_more_test.go:15` 等调用 `UserRepo.Create`/`EnsureByUsername` 的夹具：AutoMigrate 统一补 `&model.WorkerRole{}`（或共享迁移 helper）；seed 失败回滚断言；admin/register/local 路径测试（controller/auth、admin_user 相关）补 4 条角色断言。
- [ ] 全仓 `rg -n "explore_max_iterations|explore_timeout_seconds|SubAgentDefaultMaxIterations|SubAgentDefaultTimeoutSeconds|len\\(workerGroupOrder\\)|tasks.*4|tools.*1–4"` 核对测试/注释/文档/前端提示；`worker_role` 新增后 `TestMainLoopToolSet` 类测试同步。
- [ ] 不修改 `AGENTS.md`（功能 worktree 不直接改；设计 §AGENTS.md 影响留 release 收口），但实现时同步设计文档尾部「后续变更」和 `docs/design/worker-subagent/design.md` 的行为引用（若有测试断言这些文档文本则更新）。

---

## 6. L3 Dev 真机 smoke（隔离环境；agent 执行）

**前提**：使用 `APP_ENV=dev` / 本地 dev MySQL（`xhan_helper_test`，禁止写 prod SQLite `~/Library/Application Support/xhanHelper/xhan_helper.db`），真实 key 从 `server/.env` 读入 env、不写盘/不打印；不部署不 push。若 key 不可用：记录「未验 + 原因」，不伪造通过。测试后保留/清理测试数据的做法按既有 dev 实测约定（在 §9 写明）。

| ID | 操作 | 通过标准 |
|---|---|---|
| T-LLM-01 | 主对话让模型查工具建自定义角色：「看看账单工具的函数，然后建一个<code>ledger_reviewer</code> 子代理」 | 主循环请求 tools 含 `worker_role` 新工具；模型调用 `inspect_tools(groups=["bookkeeping",...])` 结果只含只读函数；模型调用 `create_role(name="ledger_reviewer", ...)` 成功（不用内置名，避免与 seed 重名）；`worker_roles` 出现该用户行、字段/白名单合法；第二次同请求 prompt 含角色清单；请求体 tools SHA 不变 |
| T-LLM-02 | 派角色任务：「按 <code>ledger_reviewer</code> 统计本月分类支出并列出退款/漏记」 | 主循环 `task(role="ledger_reviewer", ...)`；子会话 `Extra` 有 `WorkerRoleSnapshot` + `WorkerBudget`；worker 请求 system prompt 含角色 playbook、tools 仅只读 bookkeeping+retrieval（无 `create_bill` 等写函数、无 `expose_tools`）、固定 flash + role effort；worker 实际调用只读查询/统计，没有写账单；返回 `<worker_result>` 含数字与待确认问题 |
| T-LLM-03 | 续跑快照不可变 | `update_role` 修改 `ledger_reviewer` 的 playbook/effort/白名单（或禁用/删除）后，带上一 task `task_id` 续跑（可只传 task_id + objective，不传 role/tools）：子会话请求仍用旧 playbook/工具面/effort；新 task 用新配置；传不同 role/tools 被拒绝 |
| T-LLM-04 | 预算参数化 | `task(max_iterations=..., timeout_seconds=...)` 生效：worker 请求轮数/日志预算与配置一致；超过全局上限/非法值 tool 返回错误；续跑不同预算报错 |
| T-LLM-05 | plan 模式（可观测部分） | plan 会话里 `worker_role` 只读函数（`list_roles`/`inspect_tools`）可执行且 DB 无变化；`task` 仍被拒绝（既有行为）；写函数拒绝由 L1 执行层测试（T-TOOL-04）固定覆盖，L3 不依赖模型自发发起写调用取证 |
| T-LLM-06 | 边界/失败路径 | 角色名不存在/禁用/过期工具函数返回明确错误并提示可用角色/修复；客户端离线选 `files`/`browser` 角色返回客户端缺失错误；日志无 panic/未处理错误 |

> 真机 smoke 以工具调用/落库/请求 JSON 为证据（复用 `messages.request_json` 或 dev 日志）；同时确认 `make ci` 全绿。若 L3 某场景因当前客户端离线无法执行，记录未验并说明原因（不阻塞 L1/L2）。

---

## 7. 执行命令与证据（实现后回填 §9）

```bash
# 工作目录：本 worktree 根
cd server
TZ=UTC PATH="$(go env GOROOT)/bin:$PATH" go test ./... -count=1
TZ=UTC PATH="$(go env GOROOT)/bin:$PATH" go test ./... -count=1 -coverprofile=data/coverage.out
PATH="$(go env GOROOT)/bin:$PATH" go tool cover -func=data/coverage.out | rg 'worker_groups|catalog.go|task.go|worker_role|worker.go|subagent.go|promptbuilder|orchestrator.go|worker_role_repo|config.go'
make ci
gofmt -l internal/tool internal/agent internal/agent/promptbuilder internal/service internal/model internal/config
git diff --check
```

- 交付证据至少包含：核心函数 `go tool cover -func` 数字、改动行覆盖率表与未覆盖分支说明、`make ci` 结果、L1 测试列表与 PASS 数、L3 smoke 命令/关键请求或 DB 断言摘要（或未验原因）。
- MySQL 兼容验证：在本地 dev MySQL 跑迁移/seed 一次并记录表结构与 seed 结果（不触碰 prod）。

---

## 8. 验收标准

1. `make ci` 全绿，总覆盖率 ≥80%；核心函数与改动行覆盖率 ≥90%（§2 方法贴表）；`gofmt` 干净。
2. §4 全部 L1 测试通过，尤其：
   - worker `bookkeeping` 组与角色交集只读、执行层拒绝写函数、`expose_tools` 不能扩权；
   - role/tools 互斥、带 role 无 expose_tools、role 快照续跑隔离修改/删除、预算优先级与范围校验；
   - `worker_role` CRUD/用户隔离/内置保护/plan 只读；`inspect_tools` 过滤/白名单同步/体积投影；
   - 角色清单 prompt 排序/字节稳定/降级/不随角色编辑改请求体 tools；
   - seed 幂等、无 N+1、AutoMigrate 双驱动。
3. 既有测试适配完成（§5 逐项打勾），无覆盖削弱；不改范围外前端/Swift/HTML 页面/`agent` 工具语义/异步架构。
4. L3 dev smoke 按 §6 执行通过；未验项逐条写明原因。
5. reviewer 评审通过（P0/P1 清零；P2 修复或明确交代）。

---

## 9. 执行记录

### 2026-12-23 · L1/L2 执行

- `cd server && make ci`：build / vet / 单测全绿。
- 全仓覆盖率：**86.53%**（22846/26402，≥ `COVER_MIN` 80%）。
- 改动核心行覆盖率（`git diff`/新增文件与 `coverage.out` 相交，剔除 `cmd/` 启动接线与 `appinit/agents.go` 纯 DI 接线）：约 **95%+**（核心文件：`worker_groups.go` 100%、`task.go` 100%、`worker.go` 98.3%、`subagent.go` 92.0%、`orchestrator.go` 100%、`promptbuilder/{builder,static}.go` 100%、`worker_role.go` 94.4%、`worker_role_validate.go` 98.4%、`worker_role_repo.go` 98.7%、`worker_role_seed.go` 91.7%、`config.go` 100%、`model/worker_role.go` 96.1%）。
- 未达分支：不可达防御分支（JSON marshal 失败 / `json.Marshal` 仅受支持类型）、DB 连接失败的部分错误回滚路径与 `cmd/xhan-helper/main.go` 启动接线（3 行，按纯接线豁免）；`appinit/agents.go` 的 13 行 DI 接线由 `appinit/tools_test.go` 间接覆盖工具注册/限额注入，纯接线豁免。
- L1/L2 测试文件：
  - `internal/config/config_test.go`（默认值/limit 校验/merge/真实 `conf/config.yaml`+`config.dev.yaml` 加载）
  - `internal/model/worker_role_test.go`（归一/白名单/内置角色/Extra JSON 兼容）
  - `internal/service/worker_role_repo_test.go`（AutoMigrate/Enabled=false/CRUD/隔离/内置保护/seed 分页幂等并发/错误分支/用户创建事务 seed 回滚）
  - `internal/tool/worker_role_test.go`、`worker_catalog_test.go`、`task_role_test.go`（只读组 fail-closed/角色 CRUD/隔离/plan/`inspect_tools` 过滤/体积 ≤8KB/投影/日志脱敏/task schema/预算边界）
  - `internal/agent/worker_roles_test.go`（工具集交集/显式拒绝/client+ui/角色 prompt/快照续跑不可变/旧类型兜底/预算快照/模型固定 Flash/Orchestrator 角色清单查询与降级/工具字节稳定/跨用户隔离）
  - `internal/agent/promptbuilder/worker_roles_test.go`（角色节顺序/字节稳定/plan==work/单行兜底/OptionsStaticProvider）
  - `internal/controller/worker_role_seed_test.go`、`internal/appinit/router_test.go`、`internal/appinit/tools_test.go`、`internal/app/init_test.go`（register/admin/local seed、AutoMigrate/Repo 装配、`worker_role` 注册与限额注入）
- L3 dev 真机 smoke（隔离 `APP_ENV=dev`，本地 dev MySQL `xhan_helper_test`，真实 LLM key 从 `server/.env` 读取；不写 prod SQLite、不部署）：
  - T-LLM-01 **PASS**：注册 smoke 用户后主循环调用 `worker_role.inspect_tools(groups=["bookkeeping","retrieval"],detail="summary")`（结果 bookkeeping 仅 7 个只读函数、无写函数）与 `worker_role.create_role("ledger_reviewer", ...)`（成功落库）；第二轮请求 system prompt 角色清单可见 `ledger_reviewer`（后续计划模式 list_roles 也列出 5 角色）。
  - T-LLM-02 **PASS**：`task(role="ledger_reviewer", ...)` 创建子会话；worker system prompt/工具面由角色固定，只调用 `bookkeeping.query_bills` / `get_monthly_stats` 等只读函数，无 `create_bill` 等写函数、无 `expose_tools`；返回含 `open_questions` 的 `<worker_result>`（dev 账本为空，如实报告未编造）。
  - T-LLM-03 **PASS**：`update_role` 把 `ledger_reviewer` 改为 playbook `CHANGED_PLAYBOOK`、effort=high、max_iterations=2、timeout=30 后，旧 task `fa34ad71-...` 仅传 `task_id`+objective 续跑仍显示 `第 1/20 轮`（旧快照预算 20），新 role 任务按新预算；快照不可变路径生效（playbook/effort/tool 由 L1 T-SUB-04 逐字段断言）。
  - T-LLM-04 **PASS**：`task(role="ledger_reviewer", max_iterations=3, timeout_seconds=60)` 子任务显示 `第 1/3 轮`（task 显式预算覆盖角色默认）；超限/非法值由 L1 T-BUD-01/T-TASK-01 覆盖。
  - T-LLM-05 **PASS（可观测部分）**：plan 会话（`init_mode=plan`）中 `worker_role.list_roles` / `inspect_tools` 成功执行且无写库；`task` 不可用与写函数拒绝由 L1 T-TOOL-04/T-TOOL-01 执行层测试覆盖（L3 不依赖模型自发写调用）。
  - T-LLM-06 **PASS（部分）**：`task(role="no_such_role")` 返回明确错误并列出可用角色；客户端离线 files/browser 角色错误由 L1 T-SUB-02/T-GRP-05 覆盖（本轮 smoke 未带客户端）。服务端日志无 panic/未处理错误。
- 评审轮次：设计文档 2 轮 + 定向终审 PASS；测试计划 2 轮 + 定向终审 PASS；代码评审第 1 轮 P3×5（无 P0/P1/P2）、第 2 轮收敛确认 PASS（见 `docs/code-review/worker-roles/2026-12-23.md`）。
