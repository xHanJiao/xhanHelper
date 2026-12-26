# worker 成本控制（问题 3：subagent 太贵）

> 2026-12-18 · 分支 `feat/context-governance` · 状态：已实施（1+2+3+4）
> 关联：`docs/design/context-governance/walkthrough-issues.md`（问题 3）、`docs/design/web-tools/design.md`
> 前置：问题 4（compaction 失败）、问题 5（资源区 sticky）已修复；worker 结束后现在能正常落 compaction。

## 背景与问题

上一轮走查 `sub_agent_run` 275 次 / 66.6M prompt tokens（占本次成本约 76%）；单个 worker `6301c1bd` 复用 9 个 brief（含换主题/换交付物），单次请求 prompt 涨到 600k tokens。

compaction 修复后，「worker 完成后的自动压缩」已生效，但仍有三类问题：

1. **task/task_id 语义太松**：`task` 工具描述和主循环规则只说「大任务拆多个 task」「同主题带 task_id」，模型容易让一个 worker 包办全部步骤，换主题也继续复用旧 worker；
2. **worker 没有独立预算 / 压缩阈值**：`explore_max_iterations=30`、`explore_timeout_seconds=600`、worker 压缩沿用主循环阈值（prod 150k）；生产阈值对 worker 太高，且没有续跑前的同步压缩；
3. **单条工具结果偏大**：`web.max_content_chars=4000` / `search_max_chars=6000`，上一轮实测 tool 消息平均 5.3k 字符、单 worker 28 条工具结果共 148k 字符，且在后续每轮重放。

## 已拍板方案（1+2+3+4）

### 1. task 拆分范式 + 收紧 task_id 语义

- `server/internal/tool/task.go` 工具描述补「多来源/多实体调研默认拆」范式：
  1. 列清单（项目/来源名、链接、id、关键标识）；
  2. 分批细查（每 task 3–5 项或一个子问题，可并行，产出数字+来源）；
  3. 汇总新开 task，`known_context` 只带前两步的 id/URL/关键数字；写文档/HTML 仅当用户明确要求时才做（2026-12-26 修正，见 `docs/bugs/103-worker-research-auto-document.md`）。
- `task_id` schema 与描述收紧：**只有同一交付物（文档/HTML/文件）续改，或上次超时/未完成续跑才传**；新阶段、新主题、新交付物一律不传（新建 task）。
- `server/internal/agent/promptbuilder/static.go` 的 `subagentPriorityRule` 同步以上规则。

### 2. worker 专属预算与压缩阈值

- 配置 `subagent`：
  - `explore_max_iterations: 15`（14 轮工具 + 第 15 轮强制收敛；原 30）
  - `explore_timeout_seconds: 300`（原 600）
  - `compaction_threshold_tokens: 50000`（新字段，默认 50000；原沿用主循环 150k）
- 代码兜底同步（`task.go` 默认仍为 20/600 以保兼容；`subagent.go` 零值回退 15/300）。
- worker 结束自动压缩走 worker 阈值：`triggerAutoCompactionWithThreshold(..., o.workerCompactionThreshold())`；
  `compactionJob.autoThreshold` 传给 `executeCompaction`，自动跳过判定（`prev.TokensAfter >= threshold`）使用本 job 阈值而不是主阈值。
- `workerCompactionThreshold()`：主自动压缩禁用/后台任务关闭时返回 0（保持全局开关语义），否则取 worker 阈值（<=0 回退主阈值）。
- 50k 的口径估算（基于上一轮实测：worker 首请求基线 4–8k tokens，新上限后工具结果约 1.3–1.8k tokens/条）：扣除基线约可容纳 24–32 条普通工具结果；并行 2 工具/轮约 12–16 轮；轻量 retrieval worker 14 轮也碰不到 50k。**单轮硬上限是 15 轮（14 工具轮），50k 阈值主要控制「完成后是否落 checkpoint / 续跑前是否同步压缩」**。

### 3. 压缩 web 工具结果上限

- `web_tools.max_content_chars`: 4000 → **2500**
- `web_tools.search_max_chars`: 6000 → **3500**
- `config.go` 默认值、`conf/config.yaml`、`server/internal/tool/web_rules.go` 零值兜底同步；超出部分仍进 `raw_contents`，worker 可用 `raw_content.read` 续读。

### 4. worker resume 前同步压缩

`RunSubAgent` 带 `task_id` 复用子会话时：

1. `LoadHistory(AllNormal: true)` 取 checkpoint + 后续消息；
2. 用 `estimateWorkerPromptTokens` 粗估「历史 + worker system prompt + tools」tokens（`estimateTokens` 口径）；
3. 超过 worker 阈值时调 `maybeCompactWorkerResumeHistory`：
   - 冷却中（10 分钟）跳过；用 `compactionLocks.acquireBlocking` 等同一子会话的后台自动压缩结束（最多 30s），避免和刚完成的自动压缩竞态；**拿到锁后复查冷却**（等锁期间别的压缩可能刚失败写入冷却），冷却中同样跳过；
   - 构造 `compactionJob`（auto / 非 warm；systemPrompt=worker 当前系统提示，tools=worker 工具定义，client=`flashClient`）同步执行 `executeCompaction`；
   - 成功、`ErrNothingToCompact`、`ErrAutoCompactionSkip` 后都重新 `LoadHistory` 拿最新 checkpoint；失败记冷却但降级用原历史继续；
   - 其余错误标记自动压缩失败冷却并继续原历史（不阻塞续跑）。
4. worker 总超时预算从续跑前同步压缩开始计时：`subCtx` 在 resume 历史加载/同步压缩前创建，等锁（≤30s）+ 压缩耗时都计入 `explore_timeout_seconds`；被 worker 预算取消的压缩不落行，worker 直接 timeout。
5. 自动后台压缩 `startAutoCompaction` 抢到锁后同样复查冷却（防止「冷却检查 → 抢锁」窗口内刚写入的失败冷却被忽略）。

## 非目标 / 不做

- 不在 MiniReAct 运行中途裁剪旧工具结果（第 5 项，先观察本轮效果）；
- 不改 worker thinking / 工具组结构 / 主循环 compaction 阈值语义；
- 不改摘要子系统（已由 2026-12-18 A 方案收敛）。

## 涉及文件

| 文件 | 改动 |
|---|---|
| `server/conf/config.yaml` / `server/conf/config.dev.yaml` | subagent 三参数；web 结果上限 |
| `server/internal/config/config.go` / `config_test.go` | SubAgentConfig 新字段/默认值/合并；web 默认 2500/3500 |
| `server/internal/tool/task.go` / `task_test.go` | 拆分范式 + task_id 语义 + 文案断言 |
| `server/internal/agent/promptbuilder/static.go` | `subagentPriorityRule` 同步 |
| `server/internal/agent/orchestrator.go` | `SubAgentCompactionThresholdTokens` 配置接线 |
| `server/internal/agent/compaction.go` | `autoThreshold`、`triggerAutoCompactionWithThreshold`、`workerCompactionThreshold`、`maybeCompactWorkerResumeHistory`、`estimateWorkerPromptTokens` |
| `server/internal/agent/subagent.go` | 默认 15/300；resume 前同步压缩；worker 结束压缩走 worker 阈值 |
| `server/internal/agent/compaction_flow_test.go` / `subagent_test.go` | worker 阈值触发、冷却/锁忙跳过、续跑前同步压缩端到端 |
| `server/internal/tool/web_rules.go` | 零值兜底 2500/3500 |
| `docs/design/context-governance/walkthrough-issues.md` | 问题 3 标记最终方案 |
| `docs/design/web-tools/design.md` | 当前默认值同步 |

## 测试计划

- `config`：默认值 `subagent(15/300/50000)`、`web(2500/3500)` 与 merge；
- `tool`：task 描述 / `task_id` schema 含拆分范式与新语义；
- `agent`：
  - `TestTriggerAutoCompaction_WorkerThreshold`：低于 worker 阈值不触发；高于 worker 但低于主阈值仍触发并落 auto 行；主自动压缩关闭时 `workerCompactionThreshold()==0`；
  - `TestMaybeCompactWorkerResumeHistory_SkipCooldownAndLock`：冷却中/锁忙跳过不调 LLM；
  - `TestRunSubAgent_ResumeCompactsLargeHistoryBeforeReplay`：首跑完成后续跑，先发压缩摘要请求（worker system prompt + tools、不含新 brief），再发 worker 请求且首条为 `<conversation-checkpoint>`；compaction 行落库。
- `make ci` 全绿且覆盖率 >= 80%。

## 验证记录（2026-12-18）

- `make ci` 全绿：`go build ./...`、`go vet ./...`、全量单测通过，覆盖率 83.80%（≥ 80%）。
- 新增/修改测试：`config_test.go`（默认值与 merge）、`task_test.go`（拆分范式 + task_id 语义）、`compaction_flow_test.go`（worker 阈值触发、冷却/锁忙跳过、等锁释放后同步压缩）、`subagent_test.go`（续跑前同步压缩 + scenario 归属）、`raw_content_wrapper_test.go`（零值 2500/3500 兜底）。
- reviewer 评审 3 轮：第 1 轮 4 个 P2（scenario 归属、New 兜底 15/300、测试后台压缩竞态、零值 web 兜底测试）全部修复；第 2 轮 2 个 P2（父 scenario 断言、等锁释放用例）修复；第 3 轮 `VERDICT: PASS`。
- 未做 dev 真机复测（本次只改了提示词/配置/降低上下文的逻辑，单测覆盖核心路径；需重启 dev 服务后按交付清单手工验证）。

## AGENTS.md 影响

- **配置**：`subagent.explore_max_iterations` 30→15、`explore_timeout_seconds` 600→300、新增 `subagent.compaction_threshold_tokens`（默认 50000）；`web_tools.max_content_chars` 4000→2500、`search_max_chars` 6000→3500；删除死配置 `retrieval.resource_zone.budget_profile` / `budget_summary` / `quota_summary`。
- **架构 / 行为**：worker 完成自动压缩与续跑前同步压缩使用 worker 阈值（`autoThreshold` 按 job 传递）；task 工具描述新增拆分范式，`task_id` 仅限同一交付物续改/超时续跑；worker 总超时包含续跑前同步压缩；同步压缩与后台自动压缩抢锁后复查冷却；`compactionJob.mode` 死字段已删除。

## 后续变更

### 2026-12-18 · 技术债清理

- worker 续跑前同步压缩的 `subCtx` 在 resume 前创建 → 等锁/压缩计入 worker 300s 预算；被预算取消不落行。
- `maybeCompactWorkerResumeHistory` 与 `startAutoCompaction` 抢锁后复查自动压缩失败冷却。
- 删除死配置/字段：`retrieval.resource_zone.budget_profile` / `budget_summary` / `quota_summary`、`ctxflow.ZoneBudgets.Profile/Summary`、`ctxflow.ZoneQuotas.Summary`、`compactionJob.mode`；同步 `conf/config.yaml`、`appinit` 接线与 `resource_zone_test.go`。
- 补单测：`TestWorkerCompactionThreshold_Branches`、`TestExecuteCompaction_AutoThresholdSkipBranches`（job 阈值覆盖/回退主阈值/manual 与 overflow 绕过）、`TestStartAutoCompaction_SkipsWhenCoolingDown`、`TestMaybeCompactWorkerResumeHistory_RechecksCooldownAfterLock`、`TestRunSubAgent_ResumeCompactionCountsAgainstWorkerTimeout`、`TestSimpleUserContent_UsesPersistedCreatedAtFromCreate`、disabled 路径 memory legacy 断言。
- 影响文件：`agent/compaction.go`、`agent/compaction_flow.go`、`agent/subagent.go`、`agent/ctxflow/resource_zone.go`、`config/config.go`、`conf/config.yaml`、`appinit/agents.go`、`agent/orchestrator_context.go`、`agent/ctxflow/blocks.go` 及对应测试。

### 2026-12-20 · worker thinking 降到 low + 删除结束自动压缩

- 决策：worker 请求固定使用 `subagent.reasoning_effort`（`none|low|high|max`，默认 `low`；`none` 关闭思考），主循环不读取该配置；worker 正常完成后不再触发结束自动压缩，仅在带 `task_id` 续跑且历史超 `subagent.compaction_threshold_tokens` 时由 `maybeCompactWorkerResumeHistory` 同步压缩。
- 原因：线上调研 worker completion 约 57% 是 reasoning tokens；历史 9/9 次 worker 结束自动压缩（共约 ¥0.392）都发生在最后一次请求之后、无后续续跑消费。
- 影响文件：`agent/subagent.go`、`agent/mini_react.go`、`agent/compaction.go`、`agent/orchestrator.go`、`appinit/agents.go`、`config/config.go`、`conf/config.yaml`、`llm/adapter.go` 及对应测试；详见 `docs/design/worker-thinking-compaction/design.md`。
