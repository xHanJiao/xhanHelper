# 消息调试页显示单条用户消息消耗（anchor_msg_id 归属）

估算（开工）：9 面 / 1 缝（dev MySQL 启动验证 AutoMigrate）/ 1 次页面目验 / 3 个待拍决定 · ~2–4h
估算（定稿）：11 面 / 1 缝（1 需真启 dev 库）/ 1 次页面目验 / 0 个待拍决定 · ~3–4h

> 2026-12-24（rev4：并入三轮 review 修订；方案定稿）

## 一、要解决什么

`/admin/message-debug/:id`（消息调试页）以一条 user 消息为锚点展示这一轮的消息，但看不到这条消息花了多少钱。成本中心已有每次 LLM 调用一行的 `llm_cost_details` 和按价格表实时折算金额的口径，缺的是「这次调用属于哪条 user 消息」的归属键。

目标：锚点 user 消息下显示本条消息的 LLM 消耗金额（元），并可展开看分组明细（主循环 / 幻觉验证 / 工具内循环 / 各子任务）。

口径边界（已拍板）：

- 只算这条 user 消息**直接引起**的调用：主循环、verify、`record_memory` 内循环、`reminder_gen`、`sub_agent_run`（worker 子会话全部调用）。
- **不算** compaction、title（与这条消息没关系）；post_chat / annotation / admin 等后台或非本轮场景也不带锚点。
- 旧消息不回填、不猜测；上线后新产生的消息才有归属。旧消息调试页不显示成本区。
- 「钱」沿用成本中心口径 = LLM token 折算金额。Embedding 按设计不记，`image_gen` 不在 `llm_cost_details` 里，二者都不计入。

## 二、数据与归属

### 2.1 Schema

`model.LlmCostDetail` 新增：

```go
AnchorMsgID string `gorm:"size:36;index;not null;default:''" json:"anchor_msg_id,omitempty"` // 本轮锚点 user 消息 ID（空=不属于任何消息）
```

`UsageRecord` 增加 `AnchorMsgID string`。`Scenario` **不再持有** `AnchorMsgID`；锚点走独立 ctx key（见 2.2），由 `CostTracker.record` 从 ctx 读出并写入 `UsageRecord`，`DBRecorder` 落列。旧行默认空串。迁移走 `app.InitDB` 的 `AutoMigrate(AllModels()...)`，MySQL/SQLite 自动加列加索引。

### 2.2 锚点：独立 ctx key（默认继承）

`internal/llmcost/types.go`：

```go
func WithTurnAnchor(ctx context.Context, anchorMsgID string) context.Context // 主循环落完 user 消息后调一次
func TurnAnchorFromContext(ctx context.Context) string                      // 读不到/nil ctx 返回 ""
func DetachTurnAnchor(ctx context.Context) context.Context                  // 显式脱钩：把锚点 key 清空（nil-safe）
```

- `CostTracker.record` 统一 `rec.AnchorMsgID = TurnAnchorFromContext(ctx)`，**与 Scenario 如何替换无关**。
- 主循环在 `runReActLoop` 落完 userMsg 后 `ctx = llmcost.WithTurnAnchor(ctx, userMsg.ID)`。其后所有派生 ctx（`WithTimeout`、`WithScenario`、工具执行 `ec.Ctx`、`RunSubAgent` 的 `subCtx`、`record_memory`、verify、收尾轮）自动带锚点，不再逐处手传。
- 明确不计的路径必须显式脱钩：`ctx = llmcost.DetachTurnAnchor(ctx)` 后再调 LLM 或自建 `context.Background()`。当前需要显式脱钩的只有 `compaction`（所有入口集中处理）与 `title`、`annotation_reply`（见 2.4）。
- `context.Background()` / 后台 worker 自己的 ctx 天然没有锚点（无需 Detach）。
- 以 `context.WithoutCancel(ec.Ctx)` 派生（而不是 `Background`）可在 goroutine 里保留锚点：用于 `reminder_gen`。

### 2.3 场景注册表 + 写入 API（防新增调用点绕过）

`internal/llmcost/types.go` 维护唯一的子场景表（替代裸字符串）：

```go
type scenarioMeta struct {
    Category   string
    TurnScoped bool // true = 属于某条 user 消息的 turn，记录必须有锚点
}
var scenarioRegistry = map[string]scenarioMeta{
    SubReActLoop:   {Category: CategoryMainChat, TurnScoped: true},
    SubVerify:      {Category: CategoryMainChat, TurnScoped: true},
    SubSubAgentRun: {Category: CategoryMainChat, TurnScoped: true},
    SubRecordMemory:{Category: CategoryTool,     TurnScoped: true},
    SubReminderGen: {Category: CategoryTool,     TurnScoped: true},
    SubCompaction:  {Category: CategoryMainChat, TurnScoped: false},
    SubTitle:       {Category: CategoryMainChat, TurnScoped: false},
    // 其余已有 Sub*（annotation_reply / post_chat / admin / 历史）逐一登记
}
```

写入 API 改为（不再让调用方传 Category/SubCategory 裸字符串）：

```go
type ScenarioSpec struct {
    UserID, ConvID, RefType, RefID string
    Meta map[string]interface{}
}
func WithScenario(ctx context.Context, sub string, spec ScenarioSpec) context.Context
```

- `Category` 由注册表推出；`sub` 未登记直接 panic（编程错误，沿用「炸在明处」/`Registry.ValidateAll` 风格）。
- `ScenarioFromContext(ctx)` 返回只读 `Scenario`（Category/SubCategory/UserID/ConvID/RefType/RefID/Meta），现有读取方与测试兼容。
- 现有 **20 处生产代码** `llmcost.WithScenario(...)` 调用点全部改为新签名（编译期强制每处重新声明子场景）：`agent/{annotation_reply,compaction×3,compaction_flow×2,event_worker,image_describer,orchestrator_react,orchestrator_verify,profile_consolidate,profile_worker×3,record_loop,subagent}.go`、`controller/{agent×2,chat}.go`、`tool/reminder.go`。测试侧同步改：`llmcost/decorator_test.go`、`llmcost/io_audit_test.go`（含 118–189 行直接构造 Scenario）、`agent/subagent_test.go` 等所有 `WithScenario`/Scenario 构造（实现时 `rg "WithScenario|llmcost.Scenario{"` 全量核对）。
- 注册表完整性单测：遍历 `AllSubCategories` 声明列表，每个常量必须登记、Category 一致、TurnScoped 显式；新增 Sub* 常量未登记直接红。
- 静态扫描测试（见 5.1）额外要求调用点第二个参数是已登记的 `llmcost.Sub*` 常量。

### 2.4 记录层校验（runtime 探针）

`CostTracker.record` 在写 `UsageRecord` 前校验「子场景 × 锚点」一致性，异常**不静默、不 panic 生产聊天**：`log.Printf` 一行 + 包内 `atomic.Int64` 计数（通过 `monitor.Register("llmcost", ...)` 暴露 missing_anchor / unexpected_anchor / unregistered 计数），行照常落库。

- `TurnScoped == true` 且锚点为空 → `missing_anchor`（说明新调用点用了脱离 turn 的 ctx）。
- `TurnScoped == false` 且锚点非空 → `unexpected_anchor`（说明排除路径漏了 `DetachTurnAnchor`）。
- 子场景未登记/为空 → `unregistered`（说明有调用点没走 `WithScenario`，审计同样会记 uncategorized）。
- 计数通过 helper 可读可重置（`llmcost.ScenarioAnomalyCounts()` 返回三项计数，`ResetScenarioAnomalyCounts()` 供跨包测试隔离），snapshot 注册进 monitor。`CostTracker.record` 是异步的，测试断言前需等记录落完并统一用 delta/重置（现有 `subagent_test.go`、`orchestrator_verify_test.go` 用 `context.Background()` 调 TurnScoped 场景会产生 `missing_anchor`）。

### 2.5 传播点（改写后只需改这些）

| 场景 / 子类 | 位置 | 改动 |
|---|---|---|
| 主循环（含收尾轮） | `agent/orchestrator_react.go::runReActLoop` / `runOneRound` | `runReActLoop` 落完 userMsg 后 `ctx = WithTurnAnchor(ctx, userMsg.ID)`；`runOneRound` **无条件** `WithScenario(ctx, SubReActLoop, spec{UserID, ConvID})`（删掉旧的 `if _, ok := ScenarioFromContext(ctx); !ok` 条件，避免上游残留 Scenario 沿用错误子场景），后续轮/工具执行/收尾轮沿用 ctx，锚点自动继承 |
| verify | `agent/orchestrator_verify.go::verifyAndMaybeRetry` | 直接 `ctx = WithScenario(ctx, SubVerify, spec{UserID: req.UserID, ConvID: req.ConversationID})`（**无条件设置**，不再依赖「无 Scenario 才补」，保留无上游场景时的 UserID/ConvID 兜底）；锚点从 ctx 继承，并修正 verify 曾被记成 `re_act_loop` 的既有问题 |
| record_memory 内循环 | `agent/record_loop.go::RecordInline` | 读取现有 Scenario 的 UserID/ConvID/Ref/Meta 后用 `WithScenario(ctx, SubRecordMemory, spec)` 覆盖子场景；锚点留在独立 ctx key，自动保留 |
| reminder_gen | `internal/tool/reminder.go::createReminder` / `generateContent` | `createReminder` 开头归一 `ownerCtx := ec.Ctx; if ownerCtx == nil { ownerCtx = context.Background() }`，repo 写入（现实现直接传 `ec.Ctx` 给 `ReminderRepo.Create`，nil 会在 GORM/sql 层 panic）与后续 `base := context.WithoutCancel(ownerCtx)` 共用（非 nil 时保留锚点、与请求取消解耦）；把 `base` 传进 `generateContent`，**每次重试**在该 `base` 上 `context.WithTimeout` 并 `WithScenario(ctx, SubReminderGen, spec)`；不再手传 AnchorID |
| 子任务 worker | `internal/tool/task.go` → `agent/subagent.go::RunSubAgent` | 无需改 options/ExecuteContext：`subCtx` 从父 ctx `context.WithTimeout` 派生自动带锚点；`WithScenario(subCtx, SubSubAgentRun, spec)` 保留（建议挪到加载/续跑压缩历史之前，语义更清晰）；worker 内工具循环继承锚点；`task_id` 续跑复用同一子会话但用**当前轮**父 ctx，天然是新锚点；worker 内压缩走 compaction 脱钩路径 |
| compaction（排除） | `agent/compaction.go::executeCompaction`（唯一汇点，下接 `generateCompactionSummary`，compaction.go:746） | `compaction_flow.go` 无直接 LLM 调用；在 `executeCompaction` 顶部**一处** `ctx = DetachTurnAnchor(ctx)` 后**无条件** `WithScenario(ctx, SubCompaction, spec)`（替代当前「无 Scenario 才补」），覆盖 overflow / auto / manual / worker 续跑（`maybeCompactWorkerResumeHistory` compaction.go:235 从带锚点 subCtx 派生的路径也会在汇点脱钩） |
| title（排除） | `agent/orchestrator.go::GenerateTitle` | 场景与脱钩收敛到 `GenerateTitle(ctx, userID, convID, userMessage)` 内：先 `DetachTurnAnchor(ctx)` 再 `WithScenario(..., SubTitle, spec{UserID, ConvID})`；`controller/chat.go::mergeTitle` 不再自建 Scenario，避免未来直接调用导出方法继承锚点 |
| annotation_reply（排除） | `agent/annotation_reply.go` | `DetachTurnAnchor(ctx)` + `WithScenario(..., SubAnnotationReply, spec)`（显式，不靠调用方 ctx 碰巧无锚点） |
| post_chat / admin / reflection（排除） | 各 worker / controller | 沿用各自 `context.Background()` / 任务 ctx，不带锚点；不改代码 |

### 2.6 口径影响

`verify` 修复后，成本中心按子场景统计里原本被记进 `re_act_loop` 的验证调用会分到 `verify`（子场景拆分变化，总金额不变）。属于顺手的正确性修正，记录在案。

## 三、查询与接口

### 3.1 Repo：`LlmCostRepo.AnchorCost`

`internal/service/llm_cost_repo.go` 新增：

```go
type AnchorCostGroup struct {
    Category    string  `json:"category"`
    SubCategory string  `json:"sub_category"`
    ConvID      string  `json:"conv_id,omitempty"`
    Description string  `json:"description,omitempty"` // 子任务取 meta_json.description
    Calls       int64   `json:"calls"`                 // 仅计计入金额的调用
    Cost        float64 `json:"cost"`
}

type AnchorCostResult struct {
    Total          float64           `json:"total"`
    Calls          int64             `json:"calls"`
    Groups         []AnchorCostGroup `json:"groups"`
    UnpricedModels []string          `json:"unpriced_models"`
}

func (r *LlmCostRepo) AnchorCost(ctx context.Context, anchorMsgID string, prices []model.LlmModelPrice) (*AnchorCostResult, error)
```

口径（与 `ExpenseQuery` / `costByConvIDs` 对齐）：

- `anchorMsgID == ""` 或查无行：返回空结果 `&AnchorCostResult{Groups: []AnchorCostGroup{}, UnpricedModels: []string{}}`（非 nil 切片）。（`prices` 是入参，由 handler 先 `priceRepo.List` 再调这里；旧消息也会查一次价格表，小表可接受。）
- 查询 `WHERE anchor_msg_id = ?`（命中索引）；`Scan` 取 `id, date, model, category, sub_category, conv_id, created_at, meta_json, hit, miss, output`（`id` 用于排序破平）。
- 价格表**必须先按模型分组并按 `effective_date` 升序**（复用 `costByConvIDs` 的 `byModel` 构造+排序，不能拿乱序入参直接 `priceAt`）。
- 结果行先按 `(created_at, id)` 排序（同毫秒用 `id` 破平，保证后面的 description 取值确定）。
- 价格桶只作 `priceAt` 缓存：按 `(normalizeDateKey(row.Date), row.Model, row.CreatedAt.In(config.BJ).Format("15:04"))` 查价（日期键与 `ExpenseQuery`/`costByConvIDs` 一致，不用 `CreatedAt` 推日期）；**`Calls` 与分组始终遍历原始行**，逐行取桶里的价格算出成本后累加（不能把价格桶数当调用数，否则丢分组维度）。
- 成本 = `hit/1e6*PriceHit + miss/1e6*PriceMiss + output/1e6*PriceOutput`；`hit+miss+output == 0` 的行跳过（不计 Calls、不计钱、不污染未定价列表）。
- 缺定价模型：加入 `UnpricedModels`（去重排序），该行不计金额、不计 `Calls`。
- 按 `(category, sub_category, conv_id)` 累加 `Calls` / `Cost`；`meta_json` 解析失败**每次 `AnchorCost` 调用最多 `log.Printf` 一条汇总日志**并忽略对应行 description（降级）；组 `Description` 取组内首个非空值（仅 `sub_agent_run` 尝试取）。`Groups` 按 `Cost` 降序，同额按 key 三元组 `(category, sub_category, conv_id)` 字典序升序（依次比较 category、sub_category、conv_id）；空组仍返回空切片。
- 致命 DB 错误：`fmt.Errorf("anchor cost: %w", err)` 上抛，不在 repo 内打日志（由 handler 打一次）。

### 3.2 Controller：`GET /api/admin/messages/:id/debug`

- `MessageDebugHandler` 增加 `costRepo *service.LlmCostRepo`、`priceRepo *service.LlmPriceRepo`；`appinit/router.go` 构造处传 `repos.LlmCost` / `repos.LlmPrice`。同步更新既有测试 `controller/handlers_batch2_test.go` 的 `NewMessageDebugHandler` 调用参数与 `newCtrlTestDB` 建表（补 `LlmCostDetail`、`LlmModelPrice`）。
- 响应在 `anchor_msg` / `round_messages` 基础上加 `cost`：

```json
{
  "anchor_msg": { "...": "..." },
  "round_messages": [ "..." ],
  "cost": {
    "total": 0.0123,
    "calls": 7,
    "groups": [
      { "category": "main_chat", "sub_category": "re_act_loop", "conv_id": "main-conv", "calls": 3, "cost": 0.009 },
      { "category": "main_chat", "sub_category": "sub_agent_run", "conv_id": "sub-conv", "description": "查资料", "calls": 4, "cost": 0.0033 }
    ],
    "unpriced_models": []
  }
}
```

- `priceRepo.List` 或 `AnchorCost` 出错：handler `log.Printf("[debug] message cost ... msg=%s err=%v", msgID, err)` 只打一次原始 error，再 `view.JSONError(c, 500, "查询消息消耗失败")`，不降级返回空金额。
- 新增可选响应字段，按 `docs/design/api-versioning/design.md` 规则不递增 `APIVersion`；仅 admin 路由，无新路由。

### 3.3 前端

- `front-end/src/utils/costLabels.js` 增加 `fmtMoneyPrecise(n)`：
  - `const v = Number(n); if (!Number.isFinite(v) || v <= 0) return '¥0'`
  - `v < 0.0001` → `'<¥0.0001'`
  - `v < 0.99995` → `'¥' + v.toFixed(4)`（含 `0.0001`、`0.99994`）
  - 其余（`0.99996` 等舍入到 ≥1）→ `'¥' + v.toFixed(2)`（`0.99996` 显示 `¥1.00`）
- `front-end/src/views/MessageDebugView.vue`：`loadRound()` 取 `cost.value = res.cost ?? null`（容忍旧后端字段缺失）；模板用 `v-if="cost && (cost.calls > 0 || cost.unpriced_models?.length)"`（全是未定价模型时 `calls == 0` 但 `unpriced_models` 非空，也必须显示提示），锚点消息块下方显示：
  - 一行 `¥0.0123 · 7 次调用`；`unpriced_models?.length` 时显示 `含未定价模型：xxx（未计入金额）`。
  - `<details>` 展开分组表：场景（复用 `scenarioLabel`）、子任务描述或 `conv_id` 前 8 位、调用次数、金额；沿用页面现有样式与 token，深浅色正常。
  - 旧消息无锚点行 → `calls === 0` 且 `unpriced_models` 为空 → 不显示成本区。

## 四、开发顺序

1. `llmcost` 改造：`types.go` 独立锚点 key + 注册表 + 新 `WithScenario(ctx, sub, spec)` + `DetachTurnAnchor`；`recorder.go`/`decorator.go`/`db_recorder.go` 落 `AnchorMsgID` 与校验计数（注册 monitor snapshot）；`model/llm_cost.go` 加列；一次改完 20 处生产 `WithScenario` 调用点 + 测试适配（含 `llmcost/io_audit_test.go` 内 Scenario 构造）。
2. 传播点：`orchestrator_react.go`（锚点 + 场景）、`orchestrator_verify.go`、`record_loop.go`、`tool/reminder.go`、`subagent.go`（场景位置）。
3. 排除路径：`compaction.go::executeCompaction`（顶部一处 `DetachTurnAnchor` + 无条件 `SubCompaction`）、`agent/orchestrator.go::GenerateTitle`（签名带 userID/convID，内部 `DetachTurnAnchor` + `SubTitle`，`mergeTitle` 不再自建 Scenario）、`annotation_reply.go`。
4. `service/llm_cost_repo.go::AnchorCost`。
5. `controller/message_debug_handler.go` + `appinit/router.go` 注入；修 `handlers_batch2_test.go`。
6. 前端 `costLabels.js` + `MessageDebugView.vue`；文档同步：
   - `docs/design/llm-cost-center.md`：同一次改动里逐项更新——① 数据模型结构体与字段说明表/索引策略（补 `anchor_msg_id` 及说明）；② 「LLM 调用场景全景」过时行号（`re_act_loop`/`title` 等）；③ 场景填充规则表（补 `record_memory` / `sub_agent_run` 等遗漏项）；④ `record()` 示例段与 `WithScenario(ctx, Scenario)` / `ScenarioFromContext` 代码段（新 API、独立锚点 ctx key、注册表/Detach 规则）；⑤ 末尾示例段整体换成新签名；⑥ 尾部「后续变更」记 `verify` 从 `re_act_loop` 拆出、锚点接入、verify 调用点位置修正（旧文档指向 `agent/orchestrator.go:977`）。
   - `docs/design/phase-11/message-debug-panel.md`：补 `/debug` 响应 `cost` 字段与成本区说明。
7. 补测试（下节）并跑验收。

## 五、测试方案

现有设施：sqlite `:memory:`、`mockLLMClient`（`agent/*_test.go`，需扩展记录 ctx/Scenario 的能力）、`mockRecorder`（`llmcost/decorator_test.go`）、`newCtrlContext`（`controller`）；不真调 LLM。

### 5.1 自动测试

| 层 | 文件 | 断言 |
|---|---|---|
| 锚点 key | 新 `llmcost/anchor_test.go` | `WithTurnAnchor`/`TurnAnchorFromContext` 基本读写；`DetachTurnAnchor` 后为空且不影响父 ctx；nil ctx 返回空不 panic；经 `WithScenario` 替换后锚点仍在 |
| 场景注册表 | `llmcost/types_test.go` | `AllSubCategories` 每个常量都登记、Category 一致、TurnScoped 显式声明；`WithScenario` 未知子场景 panic；空锚点/已登记组合的 `ScenarioFromContext` 读取字段正确 |
| 记录校验 | `llmcost/decorator_test.go` | ctx 带锚点 → `UsageRecord.AnchorMsgID` 正确（Chat done/error/cancel + ChatSync）；TurnScoped 缺锚点 → 计数 missing_anchor 且仍上报；非 TurnScoped 带锚点 → unexpected_anchor；未登记/空子场景 → unregistered |
| 落库 | `llmcost/db_recorder_test.go` | 带锚点写进 `anchor_msg_id`；空锚点旧样式仍可插入 |
| 迁移 | `app/init_db_test.go`（新用例） | 先按旧结构建 `llm_cost_details`（无 anchor 列）→ `AutoMigrate(&model.LlmCostDetail{})` → `HasColumn("anchor_msg_id")` 且 `HasIndex`（GORM 默认索引名） |
| 静态扫描 | 新 `llmcost/scenario_scan_test.go`（`go/parser`+`go/ast`，stdlib，不引 `golang.org/x/tools`） | 扫 `internal/`（实测 25 处）与 `cmd/`（当前 0 处）非测试 `.go` 的 `.Chat(` / `.ChatSync(` / `.ChatWithRawJSON(` 调用点（未发现同名非 LLM 方法误报）。gold list 每条按 `file + 外层函数 + selector + 次数` 断言并带类型：**业务直接调用点**（必须归 `turn`/`background`/`excluded`，含 `agent/topic_namer.go::nameTopic`（turn，经 record_memory 继承）、`agent/orchestrator.go::GenerateTitle`（excluded）、`controller/agent.go::generateSummary`（admin/background））或 **infra/共享执行器**（`llm/temperature.go`、`llm/retry.go`、`llmcost/io_audit.go`、`llmcost/decorator.go` 包装器、`agent/mini_react.go` 的共享执行器，标 `shared`，因为被 record_memory/worker（turn）、annotation_reply（excluded）、post_chat（background）复用，不能按调用点打单一分类）；新增/减少调用点或次数变化直接失败。另：② 所有 `llmcost.WithScenario(` 第二参是已登记的 `llmcost.Sub*` 常量；③ 所有 `DetachTurnAnchor(` 调用点在白名单（compaction/title/annotation_reply）；④ 已登记但无人用的场景标出（人工确认） |
| 主循环 | 新 `agent/orchestrator_cost_anchor_test.go` | 扩展 `mockLLMClient` 或其包装记录每次调用的 ctx（读 `TurnAnchorFromContext` + `ScenarioFromContext`）；用 `recordingMsgRepo` 脚本化多轮工具调用 + 收尾轮：每次调用锚点 == 落库 userMsg.ID、Scenario 为 `main_chat/re_act_loop`（含上游残留 Scenario 时也被无条件覆盖）；流式路径走通（现有 `syncMockLLM` 不走流式） |
| verify | 同上或 `orchestrator_verify_test.go` | 有上游锚点 ctx → verify 调用 Scenario 为 `main_chat/verify` 且锚点仍在；无上游 Scenario/无锚点的 `context.Background()` 兜底调用 → UserID/ConvID 仍正确（不丢失旧 `if !ok` 行为）；该兜底路径及既有 `subagent_test.go:981`、`orchestrator_verify_test.go:338/515` 的 Background 调用预期触发 `missing_anchor`——测试统一用 `ResetScenarioAnomalyCounts`/delta 断言，且等异步记录落完再读 |
| record_memory | `agent/record_loop_*_test.go` | 上游 ctx 带锚点 + 主循环 Scenario，调 `RecordInline` 后假 LLM 看到 `tool/record_memory` 且锚点仍在 |
| worker | `agent/subagent_test.go` / `compaction_flow_test.go` | 父 ctx 带锚点调 `RunSubAgent` → worker 内 LLM 调用 Scenario 为 `main_chat/sub_agent_run` 且锚点正确；用同一旧 `task_id` 在另一锚点 ctx 续跑 → 用新锚点；worker 续跑压缩调用锚点为空；`task_id` 复用不串旧锚点 |
| reminder | `tool/reminder_test.go` | 扩展 `setupReminderTool` 支持注入 fake LLM；`ExecuteContext.Ctx` 带锚点时 create_reminder 的 goroutine 调用（含重试轮）都带锚点；`ec.Ctx == nil` 不 panic（`createReminder` 归一 ownerCtx）且锚点为空；测试轮询等 `UpdateGeneratedContent` 落库（`status != generating`）再 cleanup，避免关库竞态 |
| 排除项 | `agent/compaction*_test.go` / `agent/orchestrator*_test.go`（或新增） | 带锚点 ctx 走 overflow compaction / `executeCompaction` → 记录锚点为 `""` 且子场景 `compaction`（含从带锚点 subCtx 调 `maybeCompactWorkerResumeHistory` 的路径）；`GenerateTitle` 用带锚点 ctx 调用（假客户端捕获）→ 锚点为空、Scenario 为 `main_chat/title`；`annotation_reply` 同理（至少代表一处 + 静态清单）；compaction 汇聚点无条件覆盖 |
| 金额 | `service/llm_cost_repo_test.go` | 表驱动：只算目标锚点行；峰/谷、`weekend_all_off`、跨 `effective_date` 调价、**乱序 `prices` 入参**、缓存命中/未命中/输出手算期望；价格桶仅缓存价格、`Calls` 与分组按原始行累加（含同毫秒 `created_at` 用 `id` 破平）；分组含 `conv_id` 与确定性 description；`Calls` 只计计入金额调用；零 token 行不计；未定价模型进 `unpriced_models` 不计金额（全未定价时 `calls==0` 但列表非空）；`meta_json` 非法/空只降级 description 且一次调用最多一条汇总日志；无行/空锚点返回非 nil 空切片；并列 cost 排序按 `(category, sub_category, conv_id)` 字典序稳定 |
| 接口 | `controller/message_debug_handler_test.go`（新）+ `handlers_batch2_test.go`（改） | sqlite 建齐 message/memory/note/cost/price 表；`/debug` 响应 `cost.total/calls/groups/unpriced_models` 正确；旧消息无成本行 → `calls==0`、`groups==[]`；全未定价 → `calls==0`、`unpriced_models` 非空；cost 查询失败（关表/坏库）→ 500 且只打一次日志；现有 400/404 行为不变 |
| 前端纯函数 | `front-end/src/utils/costLabels.test.js` | `fmtMoneyPrecise`：`0`/负数/NaN/Infinity/字符串空 → `¥0`；`0.0000999` → `<¥0.0001`；`0.0001`/`0.00423` → 四位小数；`0.99994` → `¥0.9999`；`0.99996` → `¥1.00`；`≥1` → 两位小数 |

### 5.2 命令与手工验收

- `make ci`（新逻辑覆盖率 ≥90%，总覆盖 ≥ `COVER_MIN`）；`make ci-frontend`（node --test + vite build）；相关包 `go test -race ./internal/llmcost ./internal/agent ./internal/tool ./internal/service ./internal/controller`。
- 迁移：`make dev`（dev MySQL）启动一次确认 AutoMigrate 加列/索引成功（不碰本地 prod SQLite 库）。
- 手工：dev 发一条带 `record_memory`（或记账工具）与 `task` 子任务的消息 → `/admin/message-debug/<userMsgID>` 看到总额+展开分组；深浅色截图无异常；用只读 SQL 按 `anchor_msg_id` 对账金额一致；打开一条旧消息确认无成本区。
- 上线后只读兜底 SQL（新消息范围）：应归属场景（`main_chat/re_act_loop`、`main_chat/verify`、`main_chat/sub_agent_run`、`tool/record_memory`、`tool/reminder_gen`）在部署时间之后 `anchor_msg_id = ''` 的行数应为 0；排除场景（`main_chat/compaction`、`main_chat/title`、`main_chat/annotation_reply` 等）`anchor_msg_id <> ''` 的行数应为 0；配合 `monitor` 的 llmcost 计数看有无异常。

## 六、不做 / 风险

- 不做第 4 种「改 `llm.LLMClient` 接口强制 scope 参数」的编译期方案：1+2+3（锚点独立 ctx key 默认继承 + 场景注册表/写入 API + 静态扫描与运行时计数）已覆盖未来新增调用点，成本低得多。
- 独立 key 下排除路径若漏 `DetachTurnAnchor` 会多计：靠 `unexpected_anchor` 运行时计数 + 排除项测试 + 静态 Detach 白名单兜住。
- 未定价模型会导致金额偏低：面板显式列出未定价模型；`Calls` 口径为计入金额的调用。
- 历史消息金额为空且不可回填；`verify` 子类拆分变化会影响上线后成本中心子场景统计。
- 静态扫描 gold list 需随正常新增调用点更新（这是「强制声明」的代价，改动很小）。

## AGENTS.md 影响

- 数据模型：`LlmCostDetail` 增 `anchor_msg_id`（本轮 user 消息锚点，来自独立 ctx key）；仅主循环 / verify / `record_memory` / 子任务 worker / `reminder_gen` 写入，compaction / title / 其他非 turn 场景不写。
- LLM 调用约定：新增 LLM 调用点必须用 `llmcost.WithScenario(ctx, llmcost.SubX, spec)` 登记子场景（注册表在 `llmcost/types.go`）；turn 内锚点由 `llmcost.WithTurnAnchor` 自动继承，排除路径必须 `llmcost.DetachTurnAnchor`；静态扫描测试会要求新调用点归类。
- 接口：`GET /api/admin/messages/:id/debug` 响应新增可选 `cost` 字段（金额口径同现有成本中心）。
- 无新增包、配置 key、Tool、SSE 事件；`check-agents-md.py` 预期 0 退出。release 收口时统一落笔。


## 后续变更

- 2026-12-24（`message-action-bar`）：新增 `GET /api/conversations/:id/message-costs?ids=...` 批量返回会话内 user 消息的轻量消耗摘要（只读最小列、不读 `meta_json`，与 `AnchorCost` 共用取行与计价 helper）；消息列表用户操作栏显示金额/未定价；`/api/auth/refresh` 补发 `is_admin`。详见 `docs/design/message-action-bar/design.md`。
