# Monitor v2 — 系统监控与 LLM 事实源重构

> 2026-12-05 | 状态：已实现（reviewer 3 轮，无 P0/P1；P2/P3 已修）
>
> 估算（定稿）：14 面 / 1 缝（无需新建探针，SQLite 单测 + dev MySQL 覆盖）/ 1 次真机往返 / 3 个待拍决定 · ~4–6h
>
> 说明：本次入口是调研后的方案设计，未单独做开工粗估；上面的面 / 缝已是定稿口径。

## 1. 背景

2026-12-05 的只读调研（`.opencode/html/monitor-audit/report.html`）确认了三类问题：

1. **页面有确定性错误**：`AdminView` 用 `llm_calls` 的客户端 key 去查 `llm_tokens`，token 行永不渲染；`markdown_files` 是前端单方面引用的死卡；`panic_counts`、`local_backup` 采了不展示；9 个 hook 字段只渲染 4 个。
2. **LLM 统计三层口径不一致**：monitor 的「调用次数」按模型客户端分桶，「延迟 / token」只覆盖主 ReAct；成本中心按场景持久化，覆盖最完整。三个数字回答三个不同问题，放在同一页会被误读。
3. **新场景漏接**：批注 AI 回复没有 `Scenario`（成本行空分类）、图片描述不在 I/O 审计白名单；`reflection` 是已停用的分类但仍出现在筛选器里。

本方案不改 monitor 的定位，而是把「LLM 的账」整体交给 `llmcost`，让 monitor 退回它擅长的进程 / 工具 / 队列实时指标；同时把系统监控页重构成一个能回答「今天花了多少、哪里慢、哪里错、后台在跑什么」的运维台。

## 2. 目标与非目标

### 目标

- 页面上每个数字只有一个事实源，不再出现「有卡片、没数据」或「同名指标三套口径」。
- LLM 的调用次数、token、成本、耗时、失败率统一由 `llmcost` 按场景提供。
- 总览页第一屏给出：服务健康、今日 LLM 概况、场景明细、后台任务。
- 成本中心补上「调用明细」入口和「按场景看耗时 / 失败率」。
- 保持 monitor 轻量：不持久化、不引入新表、不做告警。

### 非目标

- 不重写 monitor，不给 monitor 加持久化。
- 不把 `activity`（events.db）接成运维看板；它继续服务 `user_action_log` / 用户行为分析。
- 不做 HTTP / DB / 语音 / 客户端工具的全局指标。
- 不做配额告警、阈值通知、Prometheus / OpenTelemetry 导出。
- 不改 `llm_call_io` 的 7 天抽样审计定位；只补白名单漏项。

## 3. 现状证据（只列本方案会动的）

| 问题 | 证据 |
|---|---|
| token 卡片永不出数 | `front-end/src/views/AdminView.vue:685-694` 用 `llm_calls` 的 key 查 `llm_tokens`；后者只由 `orchestrator.go:1394` 写入，key 是 `orchestrator` / `orchestrator-pro` |
| LLM 调用次数按客户端分桶 | `server/internal/app/init_llm.go:23-47` 四个桶；verify / title / subagent / annotation 全混进 `orchestrator/flash` |
| 延迟 / token 只统计主 ReAct | `server/internal/agent/orchestrator.go:1200-1204` 只在主循环 `done` 事件调用 `recordLLMCall` |
| `markdown_files` 死卡 | `AdminView.vue:680` 有引用；全仓无 `monitor.Register("markdown_files", ...)` |
| hooks 只展示 4/9 | `server/internal/agent/cron_runner.go:245-275` 返回 9 个字段；`AdminView.vue:740-745` 只渲染 4 个 |
| 批注回复空分类 | `server/internal/agent/annotation_reply.go:149-164` 调 `MiniReAct.Run` 前没有 `llmcost.WithScenario` |
| 图片描述不审计 | `server/internal/llmcost/io_audit.go:34-44` 白名单无 `SubImageDescribe` |
| `reflection` 已死 | `server/internal/controller/cost.go:153-160` 仍返回；该分类自 2026-11-15 起无新数据 |
| 活跃会话吞错 | `server/internal/service/conversation_repo.go:131-137` 查库失败返回 0 |
| `cost/details` 无人用 | 前端无调用；`SearchUsageRepo.Snapshot` 也无调用点 |

## 4. 核心原则：三个事实源，各管一段

| 问题 | 事实源 | 保留期 | 页面用途 |
|---|---|---|---|
| LLM 调用量 / token / 成本 / 耗时 / 失败 | `llm_cost_details`（`llmcost`） | 永久 | 总览「今日 LLM」、场景表、成本中心 |
| 进程 / 工具 / 队列 / 快照实时状态 | `monitor`（内存） | 重启归零 | 总览健康条、运行时、工具 Top、延迟趋势 |
| LLM I/O 内容（排障） | `llm_call_io` | 7 天 | 后处理审计 Tab |
| 用户行为时序 | `activity`（events.db） | 90 天 | 不在 Admin 页；只给 `user_action_log` |

落地规则：

- **monitor 删除全部 LLM 计数 / 延迟 / token**（`MonitoredLLMClient`、`llm_calls`、`llm_tokens`、`latency.llm`）。LLM 调用次数由成本中心按场景提供。
- monitor 继续保留：uptime、goroutines、heap/RSS、SSE、活跃会话、工具调用、pipeline、embedding、端到端请求耗时、panic、vector/debug/backup 快照。
- `llmcost` 的扩展只加「调用耗时 + 结果状态」两列，不新建表、不改保留期。

## 5. 总体架构

```
采集                                 事实层                          查询                         展示
────────────────────────────────────────────────────────────────────────────────────────────────
Chat / ChatSync ──▶ CostTracker ──▶ llm_cost_details ──▶ /api/admin/cost/* ──▶ 总览 / 成本中心
                         │              (latency_ms, status)
                         └──────────▶ llm_call_io（仅 ChatSync 白名单，7 天）──▶ 后处理审计

进程 / 工具 / SSE ──▶ monitor（内存） ──▶ /api/admin/health ──▶ 总览健康条 / 运行时
CronRunner ────────▶ HookStatus ─────▶ /api/admin/hooks ──▶ 总览后台任务
```

关键点：

- `CostTracker` 已经是全局唯一 LLM 出口（`init_llm.go` 包装在主 / 后台客户端上），插桩一处覆盖所有场景。
- 主聊天流式调用的耗时从 `Chat()` 调用开始，到 `done` 事件结束；ChatSync 从调用开始到返回。
- 失败调用也写一行零 token 记录（`status=error`），否则「失败率」只能从日志里猜。
- 旧数据 `latency_ms=0`、`status=ok`；聚合时用 `NULLIF(latency_ms,0)` 排除旧行，不伪造历史耗时。

## 6. 数据模型变更

### 6.1 `llm_cost_details`

```sql
ALTER TABLE llm_cost_details
  ADD COLUMN latency_ms BIGINT NOT NULL DEFAULT 0,
  ADD COLUMN status VARCHAR(10) NOT NULL DEFAULT 'ok';
```

| 字段 | 取值 | 说明 |
|---|---|---|
| `latency_ms` | `>= 0` | 一次 LLM 调用的总耗时（流式到 done） |
| `status` | `ok` / `error` / `cancel` | 成功 / 失败 / 上下文取消；旧行默认 `ok` |

- 走 GORM `AutoMigrate`（`app.AllModels()` 已包含 `LlmCostDetail`），MySQL / SQLite 都会加列，无需手工迁移脚本。
- 不新增索引：查询仍按 `date` + `category` / `sub_category`，现有 `idx_date_user_cat` / `idx_user_date` 足够；`latency_ms` 只做聚合。
- 历史行 `latency_ms=0`；所有平均耗时用 `AVG(NULLIF(latency_ms,0))`，避免把旧数据算成 0ms。

### 6.2 Go 结构

```go
// model/llm_cost.go
LatencyMs int64  `gorm:"not null;default:0" json:"latency_ms"`
Status    string `gorm:"type:varchar(10);not null;default:'ok'" json:"status"`

// llmcost/recorder.go
type UsageRecord struct {
    // ...现有字段
    LatencyMs int64
    Status    string // ok | error | cancel
}
```

### 6.3 聚合结构

`service.TokenTotal` 增加：

```go
AvgLatencyMs float64 `json:"avg_latency_ms"`
ErrorCount   int64   `json:"error_count"`
ErrorRate    float64 `json:"error_rate"`
```

`tokenSelectCols` 增加两段跨库 SQL：

```sql
COALESCE(AVG(NULLIF(latency_ms, 0)), 0) AS avg_latency_ms,
COALESCE(SUM(CASE WHEN status = 'error' THEN 1 ELSE 0 END), 0) AS error_count
```

`error_rate = error_count / call_count`（`call_count` 包含失败调用）。`Query` 和 `TotalsByConversations` 两条聚合路径都要在 Go 里补 `ErrorRate`，避免子任务列表拿到 0。

`service.ExpenseRow` / `ExpenseResult` 增加子类维度：

```go
type ExpenseRow struct {
    // ...现有字段
    SubCategory string
}

type ExpenseResult struct {
    // ...现有字段
    SubCategories []ExpenseGroup `json:"sub_categories"`
}
```

`ExpenseGroup` 的 JSON 契约保持 `{key, cost}`。总览按 `stats.groups[].key` 与 `expense.sub_categories[].key` 合并（`mergeScenarioRows`），不依赖字段名 `sub_category`；零 token / 未定价行只影响成本缺失，不阻塞场景行展示。

`ExpenseQuery` 的 SELECT 增加 `sub_category`，内存聚合 key 增加 `sub_category`，最后按成本倒序输出。这样总览的场景表可以一次拿到「按子类的成本」，不用再发 N 个请求。

## 7. 采集链路

### 7.1 CostTracker

`server/internal/llmcost/decorator.go` 改为：

- `Chat`：
  - `start := time.Now()`；如果 `inner.Chat` 同步返回错误 → 记一行 `status=error`，耗时 `time.Since(start)`，然后返回错误。
  - 包装 channel 时只记一次：`done` 且 `Usage != nil` → `ok`；`error` 事件 → `error`；channel 关闭仍未记录且 ctx 取消 → `cancel`；channel 关闭仍未记录且 ctx 超时 → `error`；channel 关闭仍未记录且无 ctx 错误 → 不记（没有 usage 的完成无法计费）。
  - 记录后把 `LatencyMs` / `Status` 填进 `UsageRecord`。
- `ChatSync`：
  - 成功且 `Usage != nil` → `ok`；
  - 成功但 `Usage == nil` → 不记（同现有口径）；
  - 错误 → 记 `error`（零 token），便于失败率统计。
- `ChatWithRawJSON` 保持透传（当前无生产调用）。
- `record()` 对 `req == nil` 做兜底（UserID 为空），避免错误行记录时解引用空指针。
- 注意：`CostTracker.Chat` 现在用非阻塞 `select` 透传事件；本次只加记录逻辑，不动这个行为。

### 7.2 场景补齐

| 场景 | 改动 |
|---|---|
| 文档批注 AI 回复 | `annotation_reply.go` 在 `react.Run(runCtx, prompt)` 前 `runCtx = llmcost.WithScenario(runCtx, Scenario{Category: CategoryMainChat, SubCategory: SubAnnotationReply, UserID: userID, ConvID: doc.ConversationID 非空时取它})`；新增常量 `SubAnnotationReply = "annotation_reply"` |
| 图片描述 | `io_audit.go` 的 `CategoryPostChat` 白名单加 `SubImageDescribe: true` |
| reflection / 历史子类 | `reflection` 分类与 `SubEvalPreLabel` 常量保留（读旧数据用）；`SubMemoryExtract` / `SubReplay` 已随 2026-12-05 后端陈旧功能清理删除，前端 label 只用字符串兜底并标「历史（已停用）」，不重建后端常量 |

批注回复归到 `main_chat` 的理由：它是用户主动触发的交互式生成，不是后台后处理，也不是工具内部循环；`main_chat/annotation_reply` 在成本页最容易被理解。

### 7.3 monitor 收缩

删除：

- `server/internal/monitor/llm_wrapper.go` 及 `MonitoredLLMClient`；
- `Monitor` 的 `llmCalls` / `llmLats` / `llmTokens` 字段、`IncLLMCall`、`RecordLLMCall`、`latencySnapshot` 里的 `llm`、`countersSnapshot` 里的 `llm_calls` / `llm_tokens`，以及只服务 LLM 的 `TokenTracker` 类型；
- `init_llm.go` 的 4 处 `monitor.WrapLLMClient`；
- `orchestrator.go` 的 `recordLLMCall` 调用 / 函数，以及只给它用的 `llmStart`、`elapsedMs` 计算；
- `monitor_test.go` / `monitor_http_test.go` 中的 LLM wrapper 与相关断言。

保留：工具、pipeline、embedding、request、SSE、panic、snapshot。

### 7.4 两个顺手修掉的观测缺口

- `ConversationRepo.CountActive` 改为 `(int, error)`；`snapshotProvider.ActiveConversations` 在错误时 `log.Printf` 并返回 `nil`，前端显示「—」而不是 0。
- `DBRecorder` 增加 `Stats()`：`queued` / `dropped` / `written` / `failed` 四个原子计数；在 `main.go` 注册为 `llm_cost_queue` 快照。总览「运行时」显示「成本写入队列：0 排队 / 丢弃 0」，不再只靠日志。

### 7.5 本期不做

- `SearchUsageRepo.Snapshot` 的配额展示：本期删除该未使用的方法，避免继续悬空；后续要做配额时再按 provider 注册快照。
- `activity` 的队列丢弃计数、后台 worker 成功率、语音 / 客户端工具指标。

## 8. API 变更

| 端点 | 变更 | 消费方 |
|---|---|---|
| `GET /api/admin/cost/stats` | `total` / `groups[]` 增加 `avg_latency_ms`、`error_count`、`error_rate` | 总览场景表、成本页 |
| `GET /api/admin/cost/expense` | 增加 `sub_categories[]` | 总览场景成本、成本页构成 |
| `GET /api/admin/cost/details` | 行内自动带 `latency_ms` / `status`（模型字段直出） | 成本页调用明细 |
| `GET /api/admin/health` | 删除 `counters.llm_calls`、`counters.llm_tokens`、`latency.llm`；`snapshots.active_conversations` 可为 `null`；新增 `snapshots.llm_cost_queue` | 总览 |
| `GET /api/admin/hooks` | 不变；前端渲染全部 9 个字段 | 总览 |
| `GET /api/admin/cost/categories` | 不变（保留 `reflection` 以支持历史筛选） | 成本页筛选 |

不新增端点。总览一次加载 6 个请求：`health`、`hooks`、`cost/summary`、`cost/expense`（近 7 天，用于花费卡）、`cost/expense`（今日，用于场景表花费）、`cost/stats?group_by=sub_category`（今日）。成本页按需加载 `summary` / `stats` / `expense` / `details` / `prices`。

## 9. 前端设计

### 9.1 页面骨架

```
系统监控
├─ 概览
│  ├─ 健康条：运行时间 / goroutines / 堆内存 / 活跃会话 / SSE / 备份
│  ├─ 今日 LLM：调用 / Token / 花费 / 平均耗时
│  ├─ 左：LLM 按场景（调用 / Token / 花费 / 平均耗时 / 失败率）
│  ├─ 右：后台任务（待处理 + 9 个 hook）
│  └─ 下：向量存储 / 调试与队列 / 工具 Top / 延迟趋势
├─ 成本中心
│  ├─ 筛选 + 5 个 KPI
│  ├─ 每日 Token / 每日花费
│  ├─ 成本构成（分类 / 子类 / 模型切换）+ 缓存与效率
│  ├─ 调用明细（分页）
│  └─ 模型定价（折叠 + 弹窗表单）
├─ 后处理审计（保持现有 LLMIOAuditTab）
└─ 子任务（保持现有 SubAgentTab）
```

### 9.2 组件拆分

| 文件 | 职责 |
|---|---|
| `front-end/src/views/AdminView.vue` | 页面壳：TopBar、Tabs、刷新定时器；概览内容保留在此 |
| `front-end/src/components/CostCenterTab.vue` | 从 AdminView 迁出成本 Tab 的全部状态 / 请求 / 图表 |
| `front-end/src/utils/costLabels.js` | 场景 label、分类映射、图表色板、数字格式化（`fmtTokens` / `fmtMoney` / `fmtMs`） |
| `front-end/src/components/LLMIOAuditTab.vue` | 不动 |
| `front-end/src/components/SubAgentTab.vue` | 不动 |

拆出 `CostCenterTab` 是为了不让 AdminView 继续膨胀；也沿用现有「审计 / 子任务各自一个组件」的模式。概览不单独拆，避免为了拆而拆。

### 9.3 概览页信息层级

1. **健康条**（一张卡）：绿色状态点 + 6 个指标。`active_conversations=null` 显示「—」；RSS 在 macOS 显示「N/A」；panic > 0 时红色。
2. **今日 LLM**（四张卡）：数据来自 `cost/summary` + `cost/expense` + `cost/stats`。调用卡显示失败数与失败率；Token 卡显示缓存命中率；花费卡显示较昨日；耗时卡显示最慢场景。
3. **LLM 按场景**：按今日花费倒序；场景名 + 分类 chip；平均耗时用「数值 + 相对条」；失败率 > 0 标色（≥1% 红，其余琥珀）。点击「查看成本明细 →」切到成本 Tab。
4. **后台任务**：顶部 `pending_delayed_tasks` + `next_delayed_task_at` + `task_queues` chips；下面 6 个定时任务（archive / image / vector / doc / activity / profile）+ 本地备份 + 成本写入队列。`disabled` 显示「未启用」。
5. **向量 / 调试 / 工具**：三张卡。向量显示 by_type 条形；调试显示 debug_json_queue 与 llm_cost_queue；工具 Top 5 用 `tool_calls` + `latency.tool` 合并。
6. **延迟趋势**：只保留主聊天端到端 + Embedding 两条 sparkline；标题旁注明「LLM 延迟见成本中心」。

### 9.4 成本页

- 筛选：时间范围、用户（多选）、分类、模型（多选）；右侧「刷新」。
- KPI：今日 Token / 今日花费 / 本月 Token / 近 7 日花费 / 缓存命中率（近 7 日花费复用同一次 `expense` 响应，不再多发月账单请求）。
- 图表：
  - 每日 Token：堆叠（命中 / 未命中 / 生成），点击柱子进入分时（保留现有交互）。
  - 每日花费：堆叠（命中 / 未命中 / 生成），柱顶显示当日总额；点击进入分时。
- 成本构成卡：分段控件 `[分类 | 子类 | 模型]`，环形图 + 图例列表（金额 + 占比）。数据全部来自一次 `expense` 响应。
- 缓存与效率卡：命中率、命中/未命中条、最慢场景 Top 3、未定价模型警告。
- 调用明细：`cost/details` 首次接入；列：时间 / 场景 / 模型 / 命中 / 未命中 / 生成 / 耗时 / 状态；分页 20 条。
- 模型定价：默认折叠；编辑/新增走弹窗，避免现在一整排输入框占满页面。

### 9.5 视觉规范

- 沿用 `front-end/src/style.css` 的 token；不新增色相。
- 卡片：`background: var(--color-surface-strong)`（浅 `#FBF6EC` / 深 `#242426`）、`border: 1px solid var(--color-border)`、`border-radius: 14px`、轻阴影。
- 图表色板改为 token 派生，替换现有 Chart.js 的蓝/红/绿：
  - 浅色：`#2F7D63`（命中）、`#B7791F`（未命中）、`#41C9E2`（生成）、`#8A7A63`（其他）
  - 深色：`#92C8B4`、`#E0B25C`、`#41C9E2`、`#A99A85`
- 数字统一 `font-variant-numeric: tabular-nums`；标签 11–12px muted；KPI 数字 24–28px。
- 表格行高 38px，hover 用 accent 4% 混色；状态 chip：成功绿、失败红、取消灰。

## 10. 实施阶段

| 阶段 | 内容 | 预估 |
|---|---|---|
| P0 页面止血 | 删 token 死行 / `markdown_files` 死卡；渲染 panic、local_backup；hooks 补齐 9 字段；`CountActive` 返回错误 | 0.5–1h |
| P1 数据底座 | 加 `latency_ms` / `status`；CostTracker 记录；Query / Expense 聚合；场景补齐；删 monitor LLM 统计；DBRecorder Stats | 1.5–2h |
| P2 页面重构 | `CostCenterTab.vue` 迁出；概览新布局；成本页构成 / 明细 / 定价弹窗；色板统一 | 2–3h |
| P3 验证与文档 | 单测、`make ci`、`vite build`、dev 环境手工验收；更新 3 份设计文档 | 0.5–1h |

P0 可以独立提交；P1 的表结构变更向后兼容，旧前端忽略新列即可回滚页面。

## 11. 测试计划

### 后端

- `llmcost/decorator_test.go`：
  - `Chat` done → `ok` + `latency_ms > 0`；
  - `Chat` 同步错误 → `error`；
  - `Chat` 流内 `error` 事件 → 只记一次 `error`；
  - `ctx` 取消 → `cancel`；
  - 更新原 `TestChatSync_ErrorOrNilUsage_Skips`：错误现在记 `error`，nil usage 仍跳过。
- `llmcost/db_recorder_test.go`：落库断言 `latency_ms` / `status`。
- `service/llm_cost_repo_test.go`：
  - 平均耗时忽略 0；
  - 失败数 / 失败率；
  - `ExpenseQuery` 返回 `sub_categories` 且金额正确。
- `monitor`：删除 LLM wrapper 测试；health 断言不再依赖 `llm_calls` / `llm_tokens`。
- `service/extra_repo_test.go`：`CountActive` 返回 error 的新签名。

### 前端

- `CostCenterTab.vue`：场景 label / 格式化函数是纯逻辑，可放 `costLabels.js`；至少保证 null / 空数组不崩。
- `vite build` 通过；headless 截图核对浅色 / 深色 / 成本 Tab。
- 手工验收：
  1. 概览健康条、今日 LLM、场景表、后台任务都有数；无「有卡无数据」。
  2. hooks 的 6 个定时任务 + 3 个队列字段都能看到。
  3. 成本页切分类 / 子类 / 模型，环形图与图例一致。
  4. 调用明细分页、状态 chip、耗时显示正确。
  5. `active_conversations` 在 DB 故障时显示「—」而不是 0（可用单测替身验证）。

### 验收命令

```bash
cd server && make ci
cd front-end && npm run build
# dev 环境手工打开 /admin
```

## 12. 风险与回滚

| 风险 | 处理 |
|---|---|
| 历史行 `latency_ms=0` 拉低平均 | 聚合用 `NULLIF(latency_ms,0)`；UI 注明「耗时仅统计新数据」 |
| 失败行零 token / 超时拉高平均耗时 | 本期不展示「平均 token/次」；`call_count` 含失败、平均耗时也含失败调用是刻意口径（超时也是真实体验），文档写明 |
| 流式取消 / 超时口径 | 用户取消记 `cancel`；ctx 超时（DeadlineExceeded）记 `error`，与 `ChatSync` 一致；两者都只落一次行 |
| `record()` 遇到 nil `req` | 先兜底 UserID 为空，避免错误行记录解引用空指针 |
| 流式取消产生额外行 | 只在 `ctx.Err()!=nil` 时记 `cancel`；有单测钉「只记一次」 |
| 删除 monitor LLM 指标影响外部消费者 | 全仓只有 AdminView 与 monitor 测试引用；先 `rg` 确认 |
| 批注历史空分类行 | 不回填；前端把空 key 显示为「未分类（历史）」 |
| 成本页图表在隐藏 Tab 初始化失败 | 沿用现有 `v-if` + `nextTick` + `onUnmounted` 销毁；组件挂载时再建图 |
| MySQL / SQLite 聚合差异 | `NULLIF` + `CASE WHEN` 两边都支持；SQLite 单测 + dev MySQL 手工验 |

回滚：新列是 additive，旧代码读取时忽略；页面可单独 revert `CostCenterTab.vue` / `AdminView.vue`；`llm_cost_details` 无需回滚数据。

## 13. 已拍板（2026-12-05）

1. **LLM 统计是否彻底归成本中心？** → **A**
   删除 monitor 的 LLM 计数 / 延迟 / token，页面只读 `llmcost`。

2. **成本明细是否加 `latency_ms` + `status` 两列？** → **A**
   加两列，失败调用也落零 token 行；页面能按场景看耗时 / 失败率。

3. **`reflection` 历史分类怎么处理？** → **A**
   保留分类 + 前端标「历史」，旧数据仍可筛选。

小决定：**`image_describe` 进 I/O 审计白名单**。图片描述是后处理黑盒，排障需要。

## 14. 附：场景 label 映射

| 子类 | 分类 | 显示 |
|---|---|---|
| `re_act_loop` | main_chat | 主聊天 ReAct |
| `verify` | main_chat | 幻觉验证 |
| `title` | main_chat | 标题生成 |
| `sub_agent_run` | main_chat | 子代理 |
| `annotation_reply` | main_chat | 批注回复 |
| `summary` | post_chat | 会话摘要 |
| `event_assemble` | post_chat | 事件拼装 |
| `profile_extract` / `profile_cold_start` / `profile_rewrite` | post_chat | 画像提取 / 冷启动 / 周整合 |
| `image_describe` | post_chat | 图片描述 |
| `reminder_gen` | tool | 提醒生成 |
| `record_memory` | tool | 记录记忆 |
| `agent_summary` | admin | 智能体摘要 |
| 空 | — | 未分类（历史） |
| `memory_extract` / `replay` / `eval_prelabel` / `theme_*` / `state_*` | post_chat / admin / reflection | 历史（已停用） |

## 15. 后续变更

- **2026-12-05 对齐 main 的后端陈旧功能清理**（`feat/backend-stale-cleanup` 合并后）：`memory_extract`、`replay` 常量、`event-bootstrap` CLI，以及消息 trace / eval / replay 的页面与接口已删除。本方案相应调整：§7.2 不再补 event-bootstrap；历史子类只在前端 label 保留字符串，后端不重建常量；§14 的 `memory_extract` 移入历史。影响文件：`docs/design/monitor-v2/design.md`、`docs/design/monitor-v2/mockup.html`。业务代码尚未开始。
