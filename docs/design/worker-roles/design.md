# Worker 角色与可配置能力（只读工具面 / 预算参数化 / DB 角色）

> 2026-12-23 · 状态：**已实现并通过代码评审与测试（待部署/真机验收）**（设计评审记录见 `docs/code-review/worker-roles/2026-12-23.md`）
> 收益 review：`docs/design/worker-roles/benefit-review.md`（T+3/T+7/T+15）
> 关联：`docs/design/worker-subagent/design.md`、`docs/design/tool-capability-catalog/design.md`、`docs/design/main-loop-list-tools/design.md`、`docs/design/worker-thinking-compaction/design.md`
> 数据依据：2026-11-01 ~ 2026-12-21 本地 dump（344 个主会话 / 179 个子会话）中提炼的 worker 任务族：联网调研（~58%）、文档/灵阅生成（~17%）、台账/看板/手账维护（~15%）、本地文件调查与检索回忆（~7%）；预算决算类会话约 8 个、主循环 `bookkeeping` 调用 841 次。

估算（开工）：10 面 / 1 缝（0 条需先建探针）/ 0 次真机往返 / 3 个待拍决定 · ~8–12h
估算（定稿）：10 面 / 1 缝（0 条需先建探针）/ 0 次真机往返 / 0 个待拍决定 · ~6–9h

---

## 0. 背景与用户拍板

### 0.1 要解决什么

worker 子任务目前有三个明确限制：

1. **工具面缺只读账单**：`bookkeeping` 是主循环专属，worker 拿不到，账单 review / 预算决算类任务派不下去（没有只读子集）。
2. **预算写死且偏紧**：`explore_max_iterations=15`（14 轮工具 + 1 轮强制收敛）、`explore_timeout_seconds=300`，主循环和角色都没有按任务放宽的入口。
3. **角色与模型不可配置**：worker 只有一套通用 prompt + 四个组 playbook，模型固定 Flash、思考档位全局一个值；无法沉淀“调研员 / 台账维护 / 文档灵阅 / 账单 review”这类常规任务角色。

### 0.2 本轮用户拍板

1. **角色走方案 C：DB 表 `worker_roles`（按用户隔离）**，并**让 LLM 自己编辑**，像现有 `agent` 工具管理自定义智能体一样。
2. 角色编辑入口用**独立新工具 `worker_role`**，不挂到现有 `agent` 工具；配套提供 `inspect_tools` 能力，让 LLM 能查**全部或指定工具组 & 函数定义（含参数 schema）**，否则不会写角色白名单/playbook。
3. **模型档位固定 Flash**（全部角色 `flashClient`），角色只配置 `reasoning_effort`（`none|low|high|max`，默认 `low`）。
4. **角色与 `task.tools` 互斥**：带 `role` 的 task 工具面由角色固定、不下发 `expose_tools`；通用 worker 的 `task(tools=[...])` 保留作临时组合兜底与旧兼容，不删除。
5. **子会话存解析后的角色快照**：续跑只读快照、不重读角色表，角色之后怎么改都不影响旧 `task_id`。
6. 补只读工具面：新增 worker 工具组 `bookkeeping`（只放 `BookkeepingTool.ReadOnlyFuncs()` 的子集），角色/通用 worker 都只能只读。
7. 预算参数化：`task.run` 增加可选 `max_iterations` / `timeout_seconds`；角色可配默认预算；全局配置新增硬上限；解析后的预算同样落子会话快照。
8. **本轮只出设计文档，经 subagent 评审后等用户确认再开发**。

### 0.3 非目标

- 不做异步启动 / 完成通知（仍是同步 `task` 调用，另开一轮）。
- 不做任意 provider/model 路由，不引入更多 LLM client；角色模型固定 Flash。
- 不做前端设置页 / REST CRUD（先只通过 LLM 工具管理；未来可加 API/UI，复用同一 repo）。
- 不把 `bookkeeping` 写函数开放给任何 worker；写账单仍只在主循环。
- 不改 `<worker_result>` 输出契约、worker 压缩阈值、worker 调用成本分类。
- 不删除通用 worker 与 `expose_tools`；不把 `agent` 工具与角色混在一起。
- 不改 plan 模式下 `task` 整体不可用的语义；`worker_role` 的只读函数在 plan 下可用，写函数被执行层拦截。

---

## 1. 现状梳理

| 位置 | 现状（改动相关） |
|---|---|
| `server/internal/tool/worker_groups.go` | 4 个组 `content / retrieval / files / browser`；`WorkerGroupMeta` 有 Label / RequiresClient / ClientWhitelist / ClientTools，**没有 server 函数白名单**；`WorkerToolsForGroups` 由 `CatalogEntry.Groups` 推导 |
| `server/internal/agent/worker.go` | `buildWorkerToolset` 按组取 `GetLLMToolsFiltered(server)`，`allowed[tool]=nil`（全部函数）；组 playbook 在 `workerGroupSpecs`；`workerEnabler` 只支持 4 组；`filterClientToolsByWhitelist` 已支持函数级（仅客户端） |
| `server/internal/agent/subagent.go` | `RunSubAgent` 固定 `Client: o.flashClient`；预算取 `o.subAgentMaxIterations` / `o.subAgentTimeout`；子会话 `Extra` 只存 `SubAgentType` / `WorkerTools`；续跑按 `WorkerTools` 并集合并 |
| `server/internal/tool/task.go` | `run` 参数：description/objective/constraints/known_context/must_return/tools/task_id；`tools` 必填 1–4 个组；超限直接报错不截断 |
| `server/internal/agent/promptbuilder` | `toolCatalogProvider` 只拿到 registry（无用户/DB），`BuildOptions` 无角色字段；system prompt 中只有组目录，无角色列表 |
| `server/internal/tool/bookkeeping.go` | `ReadOnlyFuncs`：`query_bills`、`get_bill_by_id`、`get_monthly_stats`、`get_category_stats`、`get_category_options`、`get_owner_options`、`push_card`；`Catalog().Groups` 为空（主循环专属） |
| `server/internal/agent/main_loop_tools.go` | 主循环固定工具集 11 个（含 `agent`、`task`）；新增 `worker_role` 需同时加入固定集 |
| `server/internal/model/conversation.go` | `ConversationExtra` 含 `SubAgentType` / `WorkerTools` / `SubAgentResult` |
| `server/internal/app/init_db.go` | `AutoMigrate(AllModels()...)`；`app.Repos` 在 `init_repos.go` 装配；`agents` 的 CRUD 在 `tool/agent.go` + `service/agent_repo.go` |

关键约束：

- `promptbuilder` 只 import `tool`，不能 import `agent`；`Build` 每轮必须字节稳定以保 DeepSeek 前缀缓存。
- `Registry.ValidateAll` 在注册工具后强制校验 NativeFC / ReadOnlyFuncs / Catalog / 主循环部分白名单；新增组/工具/白名单必须纳入校验。
- `tool` 包不能依赖用户会话数据；角色列表必须由 `agent` 层查 DB 后传入 `BuildOptions`。

---

## 2. 只读工具面：新增 worker 组 `bookkeeping`

### 2.1 组元数据

`tool/worker_groups.go`：

- `WorkerGroupOrder` 末尾追加 `WorkerGroupBookkeeping = "bookkeeping"`（固定顺序 `content / retrieval / files / browser / bookkeeping`，保持旧组相对顺序不变）。
- `WorkerGroupMetas` 增加：

```go
WorkerGroupBookkeeping: {
    ID:    WorkerGroupBookkeeping,
    Label: "bookkeeping（只读账单查询与统计）",
    // 无 RequiresClient / ClientWhitelist / ClientTools
}
```

- `agent/worker.go` 的 `workerGroupSpecs` 同步补 `workerGroupBookkeeping: {playbook: bookkeepingPlaybook}`；`bookkeepingPlaybook` 明确只读查询/统计、口径不清写入 `open_questions`、不得尝试写账单。**组名校验统一以 `tool.WorkerGroupOrder` / `WorkerGroupMetas` 为准**（`normalizeWorkerGroups` 不再依赖 `workerGroupSpecs` 白名单校验，避免新组漏 map 变成「未知工具组」或取到空 playbook）；新增 `ValidateWorkerGroupSpecs()`（agent 包初始化/`InitAgents` 调用）断言每个 `WorkerGroupOrder` 组在 `workerGroupSpecs` 中都有非空 playbook，漏配启动即报错/测试失败。
- `WorkerGroupMeta` 新增 `ServerFuncWhitelist map[string][]string`，语义为 **fail-closed**：
  - `nil` map（整个组未声明白名单）= 该组内工具函数全量；
  - **非 nil map = allowlist 模式**：组内每个已注册 server 工具都必须在 map 中有**非空**条目；缺 key / 空数组 / 白名单里的 tool 不属于该组 / 函数不存在 / 非只读函数 → `ValidateCatalog` 启动直接 panic。**不允许「白名单 map 里查不到 key 就回落全量」**，防止拼错或漏写导致 worker 拿到写函数。
  - `bookkeeping` 组填 `"bookkeeping": []string{"query_bills","get_bill_by_id","get_monthly_stats","get_category_stats","get_category_options","get_owner_options","push_card"}`。
- `BookkeepingTool.Catalog()` 的 `Groups` 追加 `WorkerGroupBookkeeping`；`ShortDesc` 改为面向主循环/worker 都准确的说明，明确标注「worker 组仅只读查询/统计，写账单（新增/修改/取消/批量改）仅主循环」，防止主模型误以为 task 的 `bookkeeping` 可写。
- `ValidateCatalog` / `validateWorkerGroupMetas` 按上述 fail-closed 规则扩展校验；`GetLLMToolsFiltered`/`WorkerToolsForGroups` 返回组内工具时，调用方必须按 `ServerFuncWhitelist` 过滤，不得直接下发全量函数。
- 主循环 `mainLoopServerTools` 里的 `bookkeeping` 不变（主循环仍全量）；worker 只能经新组拿只读子集。

### 2.2 工具集构建：组白名单 ∩ 角色白名单

`agent/worker.go::buildWorkerToolset` 增加显式选项 `allowExpose bool`（通用 worker 为 true，角色 worker 为 false；`buildWorkerGroupDefs` 构造新组同样按组白名单过滤）：

- 对每个 server 工具计算有效函数白名单：
  - `base = WorkerGroupMetas[group].ServerFuncWhitelist[tool]`（nil=全量；非 nil=allowlist）
  - `role = roleWhitelist[tool]`（nil=未限制；非 nil=allowlist；**空数组 `[]` = 显式拒绝该工具/客户端**）
  - 合并规则：base 非 nil 且 role 为 nil → base；base 为 nil 且 role 非 nil → role；两者均非 nil → 交集（role `[]` → 空=拒绝）；两者 nil → 全量（`allowed[tool]=nil`）。合并后为空：**role 显式 `[]` 是合法拒绝（静默不下发，不算错）**；role 非空集合因组白名单/过期而变空 → 角色校验/任务启动直接报错，不产出空工具；role 引用组外工具 → 报错。
- 客户端工具：`clientWL = 组 ClientWhitelist ∩ roleWhitelist`（键缺省继承；`[]` 显式拒绝）。**必填客户端 server 清单按合并后的有效 `clientWL` 计算**（被 `[]` 拒绝的 server 不再要求客户端提供，也不触发「客户端未提供 fs/browser 工具」错误）；对 `files`/`browser` 组在 `filterClientToolsByWhitelist` 之后按角色进一步过滤；**`ui.ask_user` 不再无条件 `allowed["ui"]=nil`**：仅当有效 `clientWL` 允许 `ui` 时才通过 `appendAskUserTool` 注入，`allowed["ui"]` 设为有效函数名（角色 `{"ui":[]}` 可显式关闭用户介入；未写 `ui` 继承 browser 组默认含 `ui`）。客户端实际函数名以运行期上报为准（`ui` 的运行时函数名是 `ask_user`，不是展示名 `ui.ask_user`）；过滤后角色明确要求的客户端工具若为 0 个函数 → 任务启动报错。
- `workerExposeDef` 的描述与 enum 从 `WorkerGroupOrder` 生成（含 `bookkeeping`），不再写死「content / retrieval / files / browser」；测试断言 enum/描述同步。
- 用新 helper 从 `Registry.GetLLMToolsFiltered(server)` 返回的完整定义中按有效函数过滤 `Functions`；`allowed[tool]` 设为有效函数名列表（非 nil），这样 `MiniReAct` 执行层白名单也会拒绝白名单外的函数（不只是请求体不展示）。
- `buildWorkerGroupDefs`（worker 内 `expose_tools.enable`）复用同一构建逻辑，天然继承组白名单；通用 worker 也没法借 `expose_tools` 拿到 `bookkeeping` 写函数。
- **`expose_tools` 注入由 `allowExpose` 控制**：原逻辑 `len(groups) < len(workerGroupOrder)` 自动追加；角色 worker 传 `allowExpose=false`，即使角色组数 < 5 也不下发 `expose_tools`，执行层同样拒绝。
- `taskToolsMax` 从 4 改为 5；`task` schema 的 `tools` enum 加 `bookkeeping`；`taskWorkerGroups` map 加 `bookkeeping`。
- `WorkerCapabilityCatalog` 自动多出 `#### bookkeeping（只读账单查询与统计）` 一节（由 `Catalog().ShortDesc` 生成，含只读说明）。

### 2.3 测试点

- `WorkerToolsForGroups(["bookkeeping"])` 只列出 `bookkeeping`；通用 worker 选 `bookkeeping` 时工具定义只有 7 个只读函数、`allowed` 精确到函数。
- 组白名单与角色白名单交集/空数组显式拒绝；角色试图放行 `create_bill` 在创建/更新角色时直接报错；角色 `{"ui":[]}` 时 `browser` 组不注入 `ui.ask_user`、`allowed` 不含 `ui`。
- `expose_tools.enable(["bookkeeping"])` 在通用 worker 下也只得到只读子集；`allowExpose=false` 时任何组数下请求体都不含 `expose_tools`；`ValidateCatalog` 对白名单 map 缺 key / 空数组 / 函数不存在 / 非只读 / 不属于组 panic（测试 stub）。
- 现有四组行为、客户端组白名单、主循环工具目录保持（golden 更新预期新增一节与 ShortDesc 只读说明）。

---

## 3. 预算参数化与放宽

### 3.1 配置

`config.SubAgentConfig`（`server/conf/config.yaml` `subagent:`）：

| 字段 | 现默认 | 新默认/新增 | 说明 |
|---|---:|---:|---|
| `explore_max_iterations` | 15 | **20** | 全局默认最大轮次（含强制收敛轮） |
| `explore_timeout_seconds` | 300 | **600** | 全局默认超时秒数 |
| `max_iterations_limit` | — | **40** | 单任务硬上限（配置可调） |
| `timeout_seconds_limit` | — | **1800** | 单任务超时硬上限（配置可调） |
| `compaction_threshold_tokens` | 50000 | 不变 | — |
| `reasoning_effort` | low | 不变（角色可覆盖） | — |

配置语义（与现有零值配置测试兼容）：`max_iterations_limit` / `timeout_seconds_limit` 为 `int`，**省略/0 → 取默认 40/1800**（不报错）；负值或显式正值小于默认值时 `Load` 报错（错误含上下界）；`explore_max_iterations` / `explore_timeout_seconds` 为 0/空 → 回退常量 20/600（沿用现有 `Effective*` 风格），负值报错。校验顺序：先用有效默认值补齐 0，再检查 limit 与默认值关系。

**同步修改所有覆盖文件**：`server/conf/config.dev.yaml` 目前只有 `explore_max_iterations: 15`（没有 `explore_timeout_seconds` 覆盖，timeout 沿用 base）；把它改为 `20`（或删除覆盖沿用 base 600），其它 `config.*.yaml` 若显式覆盖同名值也统一改为新默认；配置测试覆盖真实 base + dev 文件加载后为 20/600，避免 base 改了 dev 仍停在 15 并与 limit 校验冲突。`AGENTS.md` 默认值 release 收口同步。

### 3.2 `task.run` 参数与优先级

新增可选字段：

| 参数 | 类型 | 校验 |
|---|---|---|
| `max_iterations` | int | 省略/0 = 用下层默认；提供时 2..`max_iterations_limit`，超出报错 |
| `timeout_seconds` | int | 省略/0 = 用下层默认；提供时 30..`timeout_seconds_limit`，超出报错 |

优先级：**task 显式值 > 角色默认值（`worker_roles.max_iterations/timeout_seconds`，0=未设） > 全局默认**。超限/非法直接返回参数错误（不静默截断，沿用 task brief 规则）。

- `RunSubAgent` 构造 `MiniReAct` 的 `MaxIterations` 与 `context.WithTimeout` 使用解析后的值；`buildWorkerSystemPrompt` 显示的预算文字同步用解析值。
- 强制收敛轮语义不变（`MaxIterations` 最后 1 轮强制收敛；`MiniReAct` 内置）。
- 续跑：预算在创建时解析并写入快照；`task_id` 续跑沿用快照预算，传了不同非零值直接报错「续跑沿用原预算」。
- 后台/其它 `MiniReAct` 调用方（profile/annotation/event）不受影响；只改 `RunSubAgent` 传参。

### 3.3 测试点

- 配置加载/校验（默认、limit、非法值）；precedence 三档；上下界拒绝；`MaxIterations` 实际传入 `MiniReAct`（stub 捕获）与 timeout context deadline 传播。
- 续跑：旧子会话无 `WorkerBudget` 用全局默认；带快照的续跑拒绝不同预算。
- 文档/配置同步：`AGENTS.md` 配置段、`docs/design/worker-subagent/design.md` 后续变更。

---

## 4. Worker 角色数据模型与 DB 存储

### 4.1 表 `worker_roles`（新增 `model/worker_role.go`）

```go
type WorkerRole struct {
    ID              string `gorm:"primaryKey;size:36"`
    UserID          string `gorm:"size:36;not null;uniqueIndex:uk_worker_roles_user_name"`
    Name            string `gorm:"size:50;not null;uniqueIndex:uk_worker_roles_user_name"` // 用户内唯一；task.role 按此引用
    Description     string `gorm:"size:200;not null"`
    Playbook        string `gorm:"type:text;not null"`
    GroupsJSON      string `gorm:"type:text;not null"` // []string，JSON
    WhitelistJSON   string `gorm:"type:text;not null"` // map[string][]string，JSON；"" / "{}"=无额外限制
    ReasoningEffort string `gorm:"size:10;not null;default:low"` // none|low|high|max
    MaxIterations   int    `gorm:"not null;default:0"`   // 0=用全局默认
    TimeoutSeconds  int    `gorm:"not null;default:0"`   // 0=用全局默认
    IsBuiltin       bool   `gorm:"not null"`              // 显式写入，不靠 default
    Enabled         bool   `gorm:"not null"`              // 显式写入；GORM 对带 default:true 的 bool 零值会回填 true，故不设 gorm default
    CreatedAt       time.Time `gorm:"autoCreateTime"`
    UpdatedAt       time.Time `gorm:"autoUpdateTime"`
}
```

- 名称 `Name` 是用户内主键引用（`task(role="...")`），**创建后不可改名**（改名=新建+删除）；`ID` 内部使用。
- **`Enabled` 去掉 `gorm:"default:true"`**：GORM Create 会把 bool 零值当作未赋值而落库默认值 true，导致 `create_role(enabled=false)` / repo 创建禁用角色被静默写成启用；改为由 service `Create`/tool 显式赋值（未提供时 true），并补 SQLite/MySQL 持久化测试（`false` 真能存成 false）。
- JSON 用 `text` 而非 DB JSON 类型，兼容 MySQL / SQLite（沿用 `params_json` / `ConversationExtra` 风格）；`service/worker_role_repo.go` 负责 marshal/unmarshal 与默认值。
- 加到 `app.AllModels()`（AutoMigrate）；`app.Repos` 增加 `WorkerRole *service.WorkerRoleRepo`。
- 所有查询按 `user_id` 隔离；列表按 `name` 字典序（字节稳定）；禁止循环内逐条查库（seed 用批量查询+批量插入/upsert）。

### 4.2 Repo 能力与依赖边界

`service.WorkerRoleRepo`：

- `Create(ctx, role)` / `FindByName(ctx, userID, name)` / `FindByID(ctx, userID, id)` / `ListByUser(ctx, userID)`（含禁用，供管理）/ `ListEnabledByUser(ctx, userID)`（按 name 排序，主循环 prompt 与 task 解析用）
- `Update(ctx, role)`（全字段受控更新，不能改 UserID/Name/IsBuiltin）
- `Delete(ctx, userID, name)`（仅 `is_builtin=false`；内置拒绝）
- `SeedBuiltinRoles(ctx)`：启动时**分页**读取用户（每页 200），一次查询该页已有 `(user_id,name)`，批量插入缺失内置角色；使用 `clause.OnConflict{DoNothing: true}` + 唯一索引保证并发幂等（不吞真实 DB 错误，仅唯一冲突忽略）。**单用户 seed 不在 repo 上再开一套 API**：由 service 包级 helper `seedBuiltinWorkerRolesTx(ctx, tx *gorm.DB, userID string) error`（`service/worker_role_seed.go`，内部批量 `Create(&slice)` 4 条）承担，供用户创建路径同事务调用（见 §4.3/§8.2）。
- **依赖方向**：`tool` 包已 import `service`（不能反向）；因此**纯结构校验/JSON 归一/内置角色常量**放 `model/worker_role.go`（或独立无依赖 `internal/workerrole` 包），`service` 只用它做 seed/持久化校验；**依赖 `Registry` 的组/函数/白名单校验**放 `tool` 包（`worker_role_validate.go`），`RunSubAgent`/`worker_role` 调用。`service` 不 import `tool`，避免循环依赖。
- 注意同类「tool 不得 import service 反向」的边界同样适用于新 helper。

### 4.3 内置角色（seed）

四个内置角色 `is_builtin=1`，**可编辑/可禁用、不可删除**；名称固定：

| name | description | groups | 说明 |
|---|---|---|---|
| `researcher` | 只读多来源调研/选购/政策核验 | `content`, `retrieval`, `browser` | playbook 强调先 `web.search/fetch`、再需要时 browser；返回 key_facts + 来源；不编造 |
| `ledger_keeper` | 台账/看板/手账维护 | `content`, `files`, `retrieval` | playbook 强调先读当前结构、局部精确改、回头核对文档与看板一致；返回 changes |
| `doc_builder` | 文档与灵阅页生成/编辑 | `content` | playbook 强调先 outline/window、局部 patch、返回 doc_id/artifact_id/changes |
| `bookkeeping_review` | 账单统计/预算决算/核对（只读） | `bookkeeping`, `retrieval` | playbook 强调只读查数与统计、输出数字+口径+待确认问题，不写库；遇到口径不清写入 open_questions |

全部 `reasoning_effort=low`、`max_iterations=0`、`timeout_seconds=0`（用全局默认）、`whitelist_json="{}"`；`bookkeeping` 组的只读函数已由组白名单兜底。

**用户创建路径统一 seed**：不仅在注册 handler，还要覆盖管理员建用户（`admin_user.go`）与本地单用户 `EnsureByUsername`（`service/user_repo.go`）。`userRepo.Create` 内部已持有事务，controller 不能另起事务插角色；**实现为 service 包级 helper** `seedBuiltinWorkerRolesTx(ctx, tx *gorm.DB, userID string) error`（放在 `service/worker_role_seed.go`，内部批量 `Create(&slice)` 4 条角色），由 `UserRepo.Create`、`EnsureByUsername` 在各自事务内调用；不要求 `UserRepo` 新增 `roleSeeder` 字段/改 `NewUserRepo` 签名。admin/register/local 三条路径共用；任一步失败回滚用户创建并向上返回错误（不吞错）。测试按真实 SQLite 迁移 `worker_roles` 执行该 helper，失败回滚用 error callback/临时删表模拟（不需要 fake 注入）。启动时 `SeedBuiltinRoles` 给存量用户补缺，不覆盖已编辑内置角色。测试覆盖 register / admin / local 三条创建路径各产生 4 条角色且事务失败不留半成品。

### 4.4 子会话快照（`ConversationExtra`）

```go
// model/conversation.go
type WorkerRoleSnapshot struct {
    Name            string              `json:"name"`
    Playbook        string              `json:"playbook"`
    Groups          []string            `json:"groups"`
    Whitelist       map[string][]string `json:"whitelist,omitempty"`
    ReasoningEffort string              `json:"reasoning_effort,omitempty"`
}

type WorkerBudget struct {
    MaxIterations  int `json:"max_iterations"`
    TimeoutSeconds int `json:"timeout_seconds"`
}

type ConversationExtra struct {
    // ... 已有字段 ...
    WorkerRole         string              `json:"worker_role,omitempty"`          // 角色名；空=通用 worker
    WorkerRoleSnapshot *WorkerRoleSnapshot `json:"worker_role_snapshot,omitempty"` // 解析后的完整快照
    WorkerBudget       *WorkerBudget       `json:"worker_budget,omitempty"`       // 解析后的预算（所有 worker）
}
```

- 创建子会话时一次性解析并写入 `WorkerRoleSnapshot` + `WorkerBudget`；**续跑只从 `Extra` 读取**，不查 `worker_roles`。
- 角色名/预算在快照后不可变：续跑传不同 `role` 或不同非零预算 → 返回错误；角色被删/禁用/修改不影响旧 `task_id`。
- 旧子会话 `WorkerRole` 为空 → 通用 worker 路径（`WorkerTools` 并集，预算缺省全局默认）；旧子会话传 `role` 直接报错（无法混用）。
- `WorkerRoleSnapshot` 与 `WorkerTools` 同时存在时：`WorkerTools` 只记录**角色组内**实际启用的组（角色下初始即全部角色组；不做动态扩展，仅作兼容/可观测）。

### 4.5 测试点

- AutoMigrate 两驱动（SQLite 测试 + 本地 MySQL 手动）；唯一索引 `(user_id,name)`；repo CRUD / 用户隔离 / 禁用 / 内置删除拒绝。
- seed 幂等：重复启动不重复插入；新用户注册 seed 4 条；批量 seed 不产生 N+1（sqlite 观察 SQL 条数或注入 fake 计数）。
- `ConversationExtra` JSON 兼容旧数据；快照落库/读取。

---

## 5. 运行链路：角色 worker 与通用 worker

### 5.1 `task.run` schema 与校验（`tool/task.go`）

新增字段与 **JSON schema `required` 调整**：

| 参数 | 必填 | 说明 |
|---|---|---|
| `role` | 否 | 角色名（用户内唯一）。与 `tools` **互斥**：同一调用不允许两者同时非空；传 `role` 时 `tools` 须省略 |
| `tools` | 条件 | 新任务不传 `role` 时必填 1–5 个组（旧行为扩展 `bookkeeping`） |
| `max_iterations` / `timeout_seconds` | 否 | 见 §3.2 |
| `task_id` | 否 | 续跑时 **role/tools 均可省略**（由子会话快照或旧 `WorkerTools` 还原）；显式传则必须与快照一致 |

- **JSON schema `required` 从 `["description","objective","tools"]` 改为 `["description","objective"]`**（仅 role 任务可不传 tools，原生 FC 不能强制模型输出 tools 字段）；`tools` 必填由 Go `validate()` 按组合校验。
- 校验规则（全部返回明确错误、不静默修正）：
  - `task_id == ""`（新任务）且 `role == "" && len(tools) == 0 && SubAgentType == ""` → 报错；`task_id != ""` 续跑允许 `role=="" && len(tools)==0`（由 `RunSubAgent` 按子会话恢复工具组/角色快照；旧通用子会话无 `WorkerTools` 时报错「子会话缺少工具组信息」）。
  - `role != ""` 且 `len(tools) > 0` → 报错「role 与 tools 互斥，请只选其一」（续跑同样适用）。
  - legacy `SubAgentType` 存在且 `role != ""` → 报错（旧别名只走通用 worker）。
  - `role`：**先 trim 前后空白**（`" role "` 规范化为 `role`）；trim 后非空 ≤50，禁止内部空白/换行/控制字符；实际存在性/启用状态在 `RunSubAgent` 查库报错（并给出当前可用角色名列表）。
  - `task` 描述与 `Catalog()` 更新：**先看系统提示角色清单，命中就用 role；无合适角色再用 tools 派通用 worker**；`role` 参数不写 enum（避免角色增删改导致请求体 `tools` 定义字节变化破坏缓存）。
  - 预算上下限校验需要 `TaskTool` 拿到配置上限：构造时注入 `maxIterationsLimit`/`timeoutLimit`（由 `InitAgents` 从 `cfg.SubAgent` 传入），同时 `RunSubAgent` 解析角色默认预算时再校验一次（防配置变更/绕过）；`SubAgentRunOptions` 增加 `Role`、`MaxIterations`、`TimeoutSeconds` 字段。

### 5.2 `RunSubAgent` 分流（`agent/subagent.go` + `worker.go`）

**新任务带 role**：

1. `roleRepo.FindByName(ctx, userID, opts.Role)` → 不存在/禁用报错；校验角色 JSON 可解析。
2. 以当前 `Registry` 校验 `groups` / `whitelist` 仍有效（工具可能已移除/改函数）：无效时报错「角色配置已过期，请用 worker_role.update_role 修复」；不静默丢组/丢函数。
3. 解析预算：`opts.MaxIterations/Timeout > role 配置 > 全局默认`，校验上限；生成 `WorkerBudget`。
4. 生成 `WorkerRoleSnapshot`（复制 playbook/groups/whitelist/effort；预算单独存）。
5. 建子会话：`Extra.SubAgentType="worker"`, `WorkerRole`, `WorkerRoleSnapshot`, `WorkerBudget`, `WorkerTools=groups`（角色全组初始下发）。
6. `buildWorkerToolset(snapshot.Groups, roleWhitelist, clientTools, allowExpose=false)`：组白名单 ∩ 角色白名单（客户端同样交集、`ui` 按有效白名单注入）；**不添加 `expose_tools`**（显式开关，不依赖组数）。
7. `buildWorkerSystemPrompt`：角色模式使用**角色版 base prompt**（`workerRoleBasePrompt`，删除「task brief 的 tools 参数预声明工具组 / 运行中调用 expose_tools.enable」这类与角色无关的指令，保留独立上下文/不提问/工具结果是数据等通用规则）+ `role.Playbook` + 各初始组 playbook（固定顺序）；`Client: o.flashClient`；`workerThinkingConfig(effectiveEffort)`：**角色 `reasoning_effort` 创建/seed 时规范化并持久化为四档之一（默认 `low`，永不存空）；运行时若快照/旧数据为空也按 `low`**（不继承全局 `subagent.reasoning_effort`；全局只影响通用 worker）；预算用快照值。
8. `workerEnabler.EnableWorkerTools` 置 nil，且 toolset `allowExpose=false`（请求体无 `expose_tools`，即使模型幻觉调用也被执行层白名单拒绝）。

**续跑带 task_id（含 step 0 顺序调整）**：

- **现有 `RunSubAgent` step 0 的 `requestedWorkerGroups(opts)` 会先校验 `opts.Tools` 非空并直接报「tools 不能为空」，必须重构顺序**：先分支——`opts.TaskID != ""` 时从子会话 `Extra` 恢复工具组/角色快照，再校验；`new task` 才走现有 `requestedWorkerGroups`/`workerGroupsUnion` 逻辑。否则只传 `task_id` 的续跑到不了恢复逻辑。
- 读取子会话 `Extra`（`task.validate` 已允许续跑不传 role/tools）：
  - 有 `WorkerRoleSnapshot`：**先用当前 Registry 校验快照 `groups`/`whitelist` 与工具/函数仍一致**；无效返回「角色配置已过期」（与新建一致，不静默空过滤）；若 `opts.Role` 非空且不等于快照 `Name` → 报错；若 `opts.Tools` 非空 → 报错；预算同；用快照重建 toolset/prompt/effort，不查角色表。
  - 无快照且 `opts.Role != ""` → 报错（旧子会话不能变角色）；无快照且 `opts.Tools` 为空：先走现有 `workerGroupsFromExtra` 旧逻辑（`WorkerTools` → 旧 `SubAgentType` 别名 `web_explore`/`file_explore`/`file_edit`/`user_context` 还原），都不可用才报「子会话缺少工具组信息」。
  - 无快照（通用 worker）：`opts.Tools` 为空时用已恢复的 `WorkerTools`/旧类型组；非空时保持现状并集合并；预算：**旧子会话无 `WorkerBudget` 时，首次续跑无论是否显式传预算，都把解析值（task 显式 > 全局默认）写入 `WorkerBudget`**，之后续跑沿用并拒绝不同值（防止第一次不落快照导致第二次可绕过）。
- 锁、同步压缩、超时包裹顺序保持现状；预算用快照值；压缩阈值仍 `compaction_threshold_tokens`。

**通用 worker 不带 role**：行为保持现状，新增预算解析与 `WorkerBudget` 落库；`buildWorkerToolset(..., allowExpose=true)`，`expose_tools` 仍只允许 5 个组（`bookkeeping` 走组只读白名单）。

### 5.3 角色配置校验（依赖边界拆分）

**纯字段/JSON 归一**放 `model/worker_role.go`（或独立无依赖 `internal/workerrole`），供 `service` seed 使用且不 import `tool`：

- `name`：**先 trim 前后空白**；trim 后非空 ≤50，禁止内部空白/换行/控制字符；用户内唯一（DB 唯一索引 + repo 检查）。
- `description`：trim 非空 ≤200，**禁止换行/回车/制表符等控制字符**（单行；防止渲染进角色清单时伪造条目/破坏字节结构；校验失败直接报错，不静默折叠）。
- `playbook`：trim 非空 ≤4000 字符（rune）。
- `groups`：去重后 1–5 个，必须是 `WorkerGroupOrder`/`WorkerGroupMetas` 成员；顺序按 `WorkerGroupOrder` 规范化（字节稳定）。
- `reasoning_effort`：空→`low`；必须是 `none|low|high|max`。
- `max_iterations`：0 或 2..limit；`timeout_seconds`：0 或 30..limit。

**依赖 `Registry` 的校验**放 `tool/worker_role_validate.go`（`worker_role` 工具与 `RunSubAgent` 共用；不放在 service）：

- `whitelist`：顶层必须是 JSON 对象 `map[string][]string`（顶层 `null`/数组/标量报错；`{}` 合法清空）；key 必须是所选 groups 内出现的 tool（server tool）或 client server_name（`fs/shell/browser/ui`）；server 函数名必须存在于该工具 `Functions()` 且若组级白名单非 nil 必须在组白名单内（不允许借角色放行 `bookkeeping` 写函数）；per-key 值为字符串数组，**空数组 `[]` = 显式拒绝该工具/客户端（不再下发、合法不报错）**；非空则为函数白名单；不支持通配符 `*`（省略 key 即继承组默认）。
  - 客户端工具 key 只校验属于所选组；具体函数名在运行期与客户端上报的 `ClientTools` 过滤；角色明确要求的客户端 key 过滤后 0 个函数 → 任务启动报错（与现有 `buildWorkerToolset` 客户端缺失一致性）。
- 返回规范化后的结构；所有错误中文、含可选值。

### 5.4 测试点

- task 参数校验矩阵（新任务空参数报错 / 续跑空 role+tools 允许、role/tools 互斥、上限、legacy 别名、`required` 不含 tools 的 schema 断言）。
- 新建角色任务：快照写库、预算 precedence、prompt 使用角色 base（不含 tools/expose 预声明）且包含 role playbook、分组顺序稳定、toolset 过滤、无 expose_tools（含组数 <5 时）、模型固定 flash、effort 生效。
- 续跑：只传 task_id 也能按快照恢复；角色不可变、tools 拒绝、预算沿用、角色修改/删除/禁用后旧 task 仍用快照；旧数据兼容；旧通用 worker 不传 tools 用已存组。
- 通用 worker 回归（原测试全绿）+ 新预算参数；`bookkeeping` 组只读执行层拒绝写函数；客户端白名单交集/`ui` 显式拒绝。
- 角色配置过期（移除工具/函数）报错；客户端白名单空交集（明确要求但 0 函数）报错；description 换行拒绝。

---

## 6. LLM 编辑入口：`worker_role` 工具 + `inspect_tools`

### 6.1 新工具 `worker_role`（主循环固定工具）

- 注册位置：`appinit/tools.go`（依赖 `repos.WorkerRole`、`tools.Registry`、`cfg.SubAgent` 限额）；加入 `agent.main_loop_tools.go` 的 `mainLoopServerTools`。
- `Name() = "worker_role"`；不加入任何 worker 组（`Catalog().Groups` 为空），worker 不可见；`CatalogProvider` 必须实现（ShortDesc 中文）。
- `ReadOnlyFuncs()` 仅 `list_roles` / `get_role` / `inspect_tools` 为 true；plan 模式这些只读函数可用，`create_role/update_role/delete_role` 由执行层拦截（与 `agent` 工具一致）。
- 独立于 `agent` 工具；不改 `agent` 的 schema/描述/行为。

函数（工具目录 `Funcs` 列出高频函数，`Others` 写删除等）：

| 函数 | 参数 | 返回/行为 |
|---|---|---|
| `list_roles` | 无 | 当前用户全部角色摘要（name/description/groups/reasoning_effort/enabled/is_builtin），按 name 排序 |
| `get_role` | `name` | 完整角色配置（含 playbook/whitelist/budget） |
| `create_role` | `name`, `description`, `playbook`, `groups`；可选 `whitelist`, `reasoning_effort`, `max_iterations`, `timeout_seconds`, `enabled`（**入参 `*bool`**：nil=默认 true，显式 false 落 false） | 校验→创建；重复 name 报错；返回完整角色 |
| `update_role` | `name` + 可选字段；**字段存在性用指针/原文区分**：`max_iterations`/`timeout_seconds` 用 `*int`（显式 0 = 改回用全局默认，省略 = 不改）、`enabled` 用 `*bool`、`whitelist` 用 `json.RawMessage`（省略 = 不改，`{}` = 清空；**顶层必须是 JSON 对象**，顶层 `null`/`[]`/数组/标量报错；对象内 per-key `[]` 是合法显式拒绝并保留） | 局部更新；name 不可改；内置可改；校验失败整体不写；`max_iterations:0`/`timeout_seconds:0` 能清回默认，`whitelist:{}` 能清空 |
| `delete_role` | `name` | 仅非内置；硬删除；不存在报错；旧子会话快照不受影响 |
| `inspect_tools` | 可选 `groups: []string`, `tools: []string`, `detail: "summary"|"full"`（默认 summary） | 只读查询 worker 工具组/工具/函数定义 |

结果输出：JSON 字符串 `Data`（与现有工具风格一致）；错误用 `Result{Success:false, Error}` 带具体原因/可选值；不打印敏感信息；日志只记角色名/操作，不记 playbook 全文。

### 6.2 `inspect_tools` 返回格式与大小控制

目的：LLM 写角色 `playbook` / `whitelist` 前知道确切的工具组、工具、函数名、描述、参数 schema。

`summary`（默认）结构（JSON）：

```json
{
  "groups": [
    {
      "id": "bookkeeping",
      "label": "bookkeeping（只读账单查询与统计）",
      "requires_client": false,
      "tools": [
        {
          "name": "bookkeeping",
          "short_desc": "记账。...",
          "functions": [
            {"name": "query_bills", "description": "...", "read_only": true}
          ]
        }
      ]
    }
  ]
}
```

- 只列**worker 可见**的组（`WorkerGroupOrder` 顺序）与工具；函数列表已应用组级 `ServerFuncWhitelist`（`bookkeeping` 只列 7 个只读函数），`read_only` 取 `ReadOnlyFuncs()`。
- 不传 `groups`/`tools`：全部组（summary 紧凑）；传 `tools` 时按工具名过滤（未知名字报错并列可选工具）；传 `groups` 时只列该组（未知组报错）。
- `detail="full"`：每个函数额外带 `parameters`（`FuncSchema.Parameters` 原样 JSON schema）；客户端工具组（`files`/`browser`）只列静态元数据，**不伪造函数 schema**（客户端函数定义仅在线时随请求上报，服务端没有）；提示 LLM 对客户端工具尽量整组放行或运行期按需验证。
- **客户端函数名口径**：`WorkerClientToolMeta.Name` 是展示名（如 `ui.ask_user`），但角色 whitelist 按 `server_name` + **运行时函数名**匹配（`filterClientToolsByWhitelist` 用 `c.Name`；`ui` 的运行时函数名是 `ask_user`，不是 `ui.ask_user`）。`inspect_tools` 对客户端条目明确输出 `server_name`（`fs/shell/browser/ui`）与**已知运行时函数名**（`ui` 列 `ask_user`；其余未知时提示整组放行或运行期验证），不得输出会被误填进 whitelist 的展示名；补 `{"ui":["ask_user"]}` 正向与 `{"ui":["ui.ask_user"]}` 不匹配测试。
- 体积控制（summary 可能超 10k）：**summary 默认 description 截取首句/≤80 字符**，仅保留函数名 + `read_only` + 截短描述；测试实测 summary 全部组大小并断言 ≤8KB（超则再压短描述或按组默认折叠）；`detail=full` 才给完整 description + parameters；full 可能超 `tool_projection.default_max_chars`，沿用现有 `Projector` 原文外置 → 返回 `raw_id` 指针，主循环可用 `raw_content.read` 分页读（不另写截断逻辑）；工具描述提示「查大 schema 时尽量按 group/tool 过滤」；测试覆盖 summary 与 full 两种体积/投影行为。
- `groups` 与 `tools` 同时传：按**交集**过滤（先选组再选工具），未知名字报错；文档/工具 schema description 写清语义并测试。

### 6.3 测试点

- `Catalog`/`ReadOnlyFuncs` 校验；主循环固定白名单包含 `worker_role`；plan 模式只读函数放行、写函数拒绝。
- CRUD：创建/查/列/改/删/内置删除拒绝/名称重复/非法组/非法函数/非法 effort/预算越界/whitelist 交集语义（空数组显式拒绝）/`update_role` 省略字段 vs 显式 0/`{}` 清空；`create_role(enabled=false)` 持久化为 false；用户隔离（跨用户查不到/改不了）。
- `inspect_tools`：无过滤、按 group、按 tool、group+tool 交集、summary/full、未知组/工具报错、`bookkeeping` 只出只读函数、客户端组静态条目、summary ≤8KB、超大 full 触发投影（用 projector 测试）。
- 工具结果字段/顺序稳定（golden）。

---

## 7. 主循环接入（角色清单 + 工具目录）

### 7.1 角色清单渲染

- `promptbuilder.BuildOptions` 增加 `WorkerRoles []WorkerRoleSummary`（`Name`, `Description`, `Groups []string`, `ReasoningEffort string`；按 name 排序、只含 enabled，空=不渲染该节）。`Description` 由校验保证单行（禁止换行/控制字符），渲染时仍做行内规范化兜底。
- `toolCatalogProvider` 需要拿到 opts 才能渲染角色清单，但现有 `StaticProvider.Render(ctx)` 无 opts 参数：**具体实现落点**为给 `StaticProvider` 增加可选接口 `RenderWithOptions(ctx, opts) string`（或 `Build` 对 `tool_catalog` 特判传 opts，类似 `answerLengthProvider` 的构建期条件处理）；`Build` 优先调用 opts 版本、未实现则回落 `Render(ctx)`，不影响其它 provider；`toolCatalogProvider.RenderWithOptions` 用 `opts.WorkerRoles` 渲染角色节，保证 work/plan 字节一致。现有 `postRoleStatic` provider 测试/接口断言按此适配。
- `Orchestrator.Run`（及 compaction 首次基线路径如需要）在 `PromptBuilder.Build` 前通过 `WorkerRoleRepo.ListEnabledByUser(ctx, userID)` 查一次（单查询；不分页/少量）；查询失败按**有意降级**处理：`log.Printf` 一次并继续无角色清单的对话（不阻断聊天，符合错误处理规则）。
- **依赖注入与测试适配**：`OrchestratorConfig` 增加 `WorkerRoleRepo`，类型收窄为接口 `workerRoleLister`（`ListEnabledByUser(ctx, userID) ([]model.WorkerRole, error)`），生产接线必须注入；`New` 缺依赖 panic（符合必要依赖规则）。现有大量 `New(&OrchestratorConfig{})` / 测试构造（`orchestrator_coverage_test.go:151,325`、`subagent_test.go:134,138` 等）统一通过测试 helper 注入 noop/fake lister；适配清单列入 §8.2。补「缺依赖 panic」与「注入 fake 查询一次」测试。
- `toolCatalogProvider` 的「工具使用」段渲染顺序：
  1. 固定头（工具定义已随请求体下发）
  2. `### 可用子代理角色（常规任务优先用 role）`：`- name：description（允许组：...；effort：low）`
  3. `### 通过 task 使用的工具组（无合适角色时的通用 worker）`：现有组目录（新增 `bookkeeping` 只读组）+ 直接调用行
  4. 固定尾（事件/纯文本规则）
- 若无角色（查询失败/空）：仍输出通用组目录，不输出空角色节。system prompt 保持 plan/work 字节一致（角色清单在两者一致）；角色编辑只影响下一次请求（一次性缓存未命中，可接受，写入文档）。
- `subagentPriorityRule`（toolRules）与 `task.Description` 改为角色优先措辞；不把角色清单写进 worker system prompt 或请求体 `tools` 定义。
- 字节稳定：排序仅按 name；组按 `WorkerGroupOrder`；不使用 map 遍历；测试 golden 覆盖「有角色 / 无角色 / 角色改动后」输出。

### 7.2 主循环工具集与执行层

- `mainLoopServerTools` 增加 `worker_role`；主循环请求体多一个固定工具 schema（约 6 个函数定义）。
- 主循环执行级白名单 `mainLoopAllowsServerTool` 自动放行固定集中的 `worker_role`；plan 模式执行层按函数级 `ReadOnlyFuncs` 拦截写函数（复用 `agent` 工具现有机制；实现时确认执行层如何判定只读函数并加测试）。
- 既有 `document/html/image` 只读函数回迁、`task` 调用方式不变。

### 7.3 测试点

- prompt builder：有/无角色、排序稳定、plan/work 字节一致、降级日志。
- orchestrator：角色查询一次（fake 计数）、失败降级、`BuildOptions.WorkerRoles` 传递。
- 主循环固定工具集回归（数量/名字/白名单）；角色编辑后 prompt 变化但请求体 definitions 不变（无 enum）。

---

## 8. 迁移、兼容与文件清单

### 8.1 启动/迁移

- `model.WorkerRole` 加入 `app.AllModels()` AutoMigrate；`service.WorkerRoleRepo` 加入 `app.Repos` + `InitRepos`。
- 启动时（`InitRepos` 之后/`InitDB`）调用 `SeedBuiltinRoles`：分页批查询用户 + 已有角色，批插入缺失内置角色（4 条/用户，`OnConflict DoNothing`）；**用户创建路径统一在 `service/user_repo.go` 内同事务 seed**（`Create` / `EnsureByUsername` 共用 helper，覆盖注册 / 管理员建用户 / 本地单用户），失败回滚并向上返回错误，不吞错。
- 旧数据：无 `worker_role` 子会话保持通用 worker；`WorkerTools` 逻辑保留；`logs` 退役组过滤保留。

### 8.2 预计改动文件

| 文件 | 改动 |
|---|---|
| `server/internal/tool/worker_groups.go` | 新增 `bookkeeping` 组常量/元数据/`ServerFuncWhitelist`（fail-closed）；`WorkerGroupOrder`；组名校验 helper |
| `server/internal/tool/bookkeeping.go` | `Catalog().Groups` 追加 `bookkeeping`；`ShortDesc` 标注 worker 只读 |
| `server/internal/tool/catalog.go` | 扩展 `ValidateCatalog` / `validateWorkerGroupMetas` 校验 server 白名单（缺 key/空/非只读/组外均 panic） |
| `server/internal/agent/worker.go` | `workerGroupSpecs` 加 `bookkeepingPlaybook`；`normalizeWorkerGroups` 改查 `WorkerGroupMetas`；`buildWorkerToolset(..., allowExpose bool)` 函数级过滤 + server/客户端角色 whitelist 交集 + `ui` 条件注入；`workerRoleBasePrompt`；角色 prompt 组装 |
| `server/internal/agent/subagent.go` | **step 0 顺序重构**（task_id 先恢复快照/旧 WorkerTools/旧 SubAgentType 再校验 groups）；角色解析、快照/预算写入（旧会话首次续跑落预算）、续跑快照过期校验、模型/effort/预算接入；依赖 `WorkerRoleRepo` |
| `server/internal/tool/subagent.go` | `SubAgentRunOptions` 增加 `Role`、`MaxIterations`、`TimeoutSeconds` |
| `server/internal/agent/orchestrator.go` | `OrchestratorConfig` 增加 `workerRoleLister` 接口依赖；每轮查启用角色传 `BuildOptions`；构造缺依赖 panic |
| `server/internal/agent/promptbuilder/*` | `BuildOptions.WorkerRoles`；`StaticProvider` 可选 `RenderWithOptions`（或在 `Build` 对 tool_catalog 特判传 opts）；角色清单渲染/单行兜底 |
| `server/internal/agent/main_loop_tools.go` | `mainLoopServerTools` 加 `worker_role` |
| `server/internal/tool/task.go` | `role`/预算参数、schema（`required` 移除 `tools`）、校验、描述；`taskToolsMax`/组 enum；`NewTaskTool`/`TaskTool` 注入上下限 |
| `server/internal/tool/worker_role.go`（新） | `worker_role` 工具 CRUD（指针/raw 字段区分）+ `inspect_tools` + Registry 校验 helper |
| `server/internal/model/worker_role.go`（新） | `WorkerRole` 表模型 + 纯结构校验/归一 helper（供 service 无循环依赖使用） |
| `server/internal/model/conversation.go` | `WorkerRoleSnapshot` / `WorkerBudget` / Extra 字段 |
| `server/internal/service/worker_role_repo.go`（新） | repo + seed（分页 + OnConflict DoNothing） |
| `server/internal/service/worker_role_seed.go`（新） | 包级 `seedBuiltinWorkerRolesTx(ctx, tx, userID)` 批量 Create 4 条 |
| `server/internal/service/user_repo.go` | `Create`/`EnsureByUsername` 内同事务调用 `seedBuiltinWorkerRolesTx`（覆盖注册 / admin / 本地单用户；不改 `NewUserRepo` 签名） |
| `server/internal/config/config.go` + `conf/config.yaml` + `conf/config.dev.yaml` 等覆盖文件 | 预算默认 20/600、上限 40/1800 字段与校验；同步 dev 覆盖值 |
| `server/internal/app/init_db.go` / `init_repos.go` / `appinit/*` | AutoMigrate/Repo 装配/工具注册/启动 seed/Orchestrator 注入/`NewTaskTool` 传 limits |
| `server/internal/agent/*_test.go`、`service/user_repo_test.go`、`middleware/auth_test.go`、`controller/{auth*,handlers_batch2,chat_history_e2e,compact}_test.go`、`appinit/router_test.go` 等 | 既有 `New(&OrchestratorConfig{})` 及**直构 `&Orchestrator{}` 调 `Run` 的夹具（含 `newTestOrchestrator`）**统一注入 noop/fake `workerRoleLister`；UserRepo/注册/管理员/本地用户 seed 测试迁移 `worker_roles`（补 `&model.WorkerRole{}`）并断言事务回滚 |
| 测试 | 上述各包 `_test.go`；golden 更新；`make ci` 覆盖改动核心 ≥90% |
| 文档 | `docs/design/worker-subagent/design.md` 尾部追加后续变更；`AGENTS.md` 工具/配置/模型表收口；本文件 + 测试计划 |

---

## 9. 验收与测试计划（摘要）

- `cd server && make ci`：build/vet/覆盖率全绿（总覆盖率 ≥ `COVER_MIN`；新增/修改核心逻辑 ≥90%）。
- 单元/集成覆盖：
  - 只读组白名单（tool 定义、allowed、写函数拒绝、校验 panic 路径）
  - 预算参数化（配置/校验/precedence/快照/续跑拒绝）
  - 角色模型/repo/seed/用户隔离/内置保护
  - task role/tools 互斥与 legacy
  - RunSubAgent 新任务/续跑/角色修改后快照仍生效/generic 回归
  - `worker_role` CRUD + `inspect_tools` + plan 只读 + 投影
  - promptbuilder 角色清单稳定/降级；orchestrator 单查询
- 手工/接口冒烟（开发后）：本地 MySQL `AutoMigrate` + seed 幂等；真实对话让 LLM `inspect_tools` → `create_role` → `task(role=...)`；`bookkeeping_review` 只能读不能写；`task_id` 续跑在角色被改后沿用旧快照；`make ci` 后无后台日志报错。
- 未验/不做：前端无改动；不做真机 UI 测试（后端工具/提示词变更用 `make ci` + 真机聊天冒烟）。

---

## 10. 风险与注意事项

1. **系统提示缓存**：角色清单进 system prompt，角色增删改会导致该用户下一次请求前缀缓存失效一次；角色编辑低频可接受，排序/空清单必须字节稳定。
2. **角色配置过期**：工具/函数改名或下线后旧角色可能指向不存在的函数；`RunSubAgent` 启动时报错并提示用 `update_role` 修复，不静默降级/扩权。旧子会话快照同样可能在运行时因工具移除而报错（与工具下线一致性）。
3. **客户端工具白名单**：服务端不知道客户端函数全集，角色白名单里的客户端函数名只有运行期随客户端工具过滤；过滤后为空时任务启动报错，避免“角色看起来能用实际没工具”。
4. **`inspect_tools` 体积**：`detail=full` 可能触发原文外置；依赖现有 Projector/raw_content 链路，不把大 schema 默认灌进主上下文。
5. **seed 启动性能**：批量查询+批量插入，禁止 per-user 查询循环；唯一索引保证并发安全（重复插入忽略/冲突处理按驱动实现）。
6. **内置角色编辑**：允许用户/LLM 修改内置 playbook/whitelist，但删除拒绝；提供重新 seed 不覆盖（未来可提供 reset）。
7. **`worker_role` 写工具风险**：LLM 可创建/修改角色影响后续 worker 行为（类似 `agent` 工具）；按用户隔离，playbook 长度/校验严格，错误必返；plan 模式只读。不把角色创建加进 worker（worker 不可见）。

---

## AGENTS.md 影响

实现完成后需在根 `AGENTS.md`（release 收口）同步：

- Tool 系统表：主循环固定工具新增 `worker_role`（`list_roles/get_role/create_role/update_role/delete_role/inspect_tools`）；`task` 增加 `role` 与可选 `max_iterations`/`timeout_seconds`，`role` 与 `tools` 互斥。
- worker 工具组从 4 组扩为 5 组（新增只读 `bookkeeping` 组及组级 `ServerFuncWhitelist`）；`worker` 角色化后不下发 `expose_tools`。
- 数据模型：新增 `WorkerRole`（`worker_roles` 表）；`ConversationExtra` 增加角色快照/预算字段。
- 配置：`subagent` 新增 `max_iterations_limit` / `timeout_seconds_limit`，默认 `explore_max_iterations=20` / `explore_timeout_seconds=600`。
- promptbuilder：`BuildOptions.WorkerRoles`、主循环「工具使用」段角色清单；`worker_role` 工具注册。

## 后续变更（2026-12-25）：worker 工具组新增 `mcp`

- 角色 `groups` 可选项新增 `mcp`（`WorkerRoleGroupMCP`，`WorkerRoleGroupsMax=6`），角色白名单仍按 `{"mcp": [...]}` 客户端函数过滤；`task.tools` 上限同步为 1–6；`worker_role` 工具 schema/描述与 `inspect_tools` 摘要同步 6 组。
- `mcp` 组元数据 `RequiresClient=true`、`ClientWhitelist={"mcp": nil}`（需 Mac 客户端在线并上报 5 个 mcp 函数）。详见 `docs/design/mac-apps/client-mcp/design.md`。
