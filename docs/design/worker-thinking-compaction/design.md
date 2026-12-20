# Worker 思考降到 low + 删除 worker 结束自动压缩

> 2026-12-20 · 分支 `feat/worker-thinking-compaction` · 状态：已实现（review PASS + dev 实测通过）
> 关联：`docs/design/context-governance/worker-cost.md`、`docs/design/context-cache-layout/design.md`
> 前置数据：2026-12-20 线上 dump → 本地 `xhan_helper_test`（只读分析）；见下方「数据依据」
> 配套测试计划：`docs/design/worker-thinking-compaction/test-plan.md`

---

## 0. 数据依据

以 2026-12-20 最新调研会话 `3224e85f`（4 个 worker，50 次联网调用，约 ¥0.4104）为例：

- worker 侧合计 **¥0.366** = 4 个 worker 调用 ¥0.321 + worker 自动压缩 ¥0.045；
- worker completion 共 34,172 tokens，其中约 **19.5k（57%）是 reasoning**（估算约 ¥0.078）；
- 历史 9/9 次 worker 自动压缩共 **¥0.392**，全部发生在该 worker 最后一次请求之后，之后没有任何续跑请求消费该 checkpoint；
- DeepSeek API 在请求不传 `thinking` / `reasoning_effort` 时默认是 **thinking 开启、effort=high**；代码里 `MiniReActConfig` / `compactionSnapshot` / `compactionJob` 目前只有 `Thinking`，没有 `Effort`，无法把 worker 单独降到 low；
- 主循环、后台/工具类 LLM 调用与本方案解耦；本轮**不改主循环 thinking**。

## 1. 目标与非目标

### 目标

1. worker 固定使用 DeepSeek 最低档开启思考（`thinking=true, reasoning_effort=low`），并可通过 `subagent.reasoning_effort` 配置（`none|low|high|max`）；`none` 映射为 `thinking=false` 完全关闭。
2. worker 正常完成后不再立即触发后台自动压缩（不再产生无后续消费的 compaction 行与 LLM 调用）。
3. 保留 worker 带 `task_id` 续跑前的同步压缩路径（`maybeCompactWorkerResumeHistory`），并把新的 thinking 配置透传到续跑前压缩请求。
4. 主循环请求、主循环自动压缩、其他 MiniReAct 调用方行为完全不变（`Thinking=nil, Effort=""` 仍不传这两个字段）。

### 非目标（本轮不做）

- 不改主循环 thinking / reasoning_content 回传；
- 不删除主循环自动压缩，不改 `triggerAutoCompactionIfNeeded` / `triggerAutoCompactionWithThreshold` 的主循环语义；
- 不调整后台/工具类 Flash 调用（title / event_assemble / record_memory / image_describe / profile_extract / summary 等）的默认 thinking（下一轮单独做）；
- 不改 web 搜索投影、top5、工具组拆分、raw_content.read；
- 不做旧 worker 子会话数据迁移（历史里的 `reasoning_content` 继续按 DeepSeek 工具调用轮次规则原样回传）。

## 2. 方案

### 2.1 配置：`subagent.reasoning_effort`

`server/internal/config/config.go`：

- 新增常量 `SubAgentDefaultReasoningEffort = "low"`；
- `SubAgentConfig` 新增字段：
  ```go
  ReasoningEffort string `yaml:"reasoning_effort"` // worker 思考档位：none|low|high|max，默认 low
  ```
- `merge`：`src.SubAgent.ReasoningEffort != ""` 时覆盖 `dst`；
- `validate`（默认值与校验统一入口）：空值填 `low`，规范化后只允许 `none|low|high|max`，非法值返回配置错误；
- `server/conf/config.yaml` 的 `subagent` 段新增 `reasoning_effort: low`；`compaction_threshold_tokens` 注释改为「worker 续跑前同步压缩阈值」。

取值映射（在 agent 层统一为一个 helper，供 worker MiniReAct 与续跑压缩共用）：

| 配置值 | `Thinking` | `Effort` | 实际请求 |
|---|---|---|---|
| `none` | `&false` | `""` | `thinking:{"type":"disabled"}`，不传 `reasoning_effort` |
| `low`（默认） | `&true` | `"low"` | `thinking:{"type":"enabled"}` + `reasoning_effort:"low"` |
| `high` | `&true` | `"high"` | `thinking enabled` + `reasoning_effort:"high"` |
| `max` | `&true` | `"max"` | `thinking enabled` + `reasoning_effort:"max"` |

> 主循环不读取该配置，`ChatRequest.Thinking` 保持 nil、`Effort` 保持空，请求体不出现 `thinking` / `reasoning_effort`，仍走 API 默认 high。

### 2.2 接线与透传

1. `server/internal/agent/orchestrator.go`
   - `OrchestratorConfig` / `Orchestrator` 新增 `SubAgentReasoningEffort string` / `subAgentReasoningEffort string`；
   - `New`：空值回退 `config.SubAgentDefaultReasoningEffort`（`low`）；
   - 新增 `workerThinkingConfig()`：返回 `(*bool, string)`，按上表映射；直接从结构体构造的测试 Orchestrator 零值也按 `low` 处理，避免 worker 意外回到 high。
2. `server/internal/appinit/agents.go`：把 `cfg.SubAgent.ReasoningEffort` 传入 `OrchestratorConfig.SubAgentReasoningEffort`。
3. `server/internal/agent/mini_react.go`
   - `MiniReActConfig` 与 `MiniReAct` 新增 `Effort string`；
   - 普通轮与强制收敛轮 `ChatRequest` 都带 `Thinking: m.thinking, Effort: m.effort`；
   - `subagent.go` 构造 worker MiniReAct 时传入 `o.workerThinkingConfig()` 的 `Thinking` + `Effort`；
   - 其他 MiniReAct 调用方（record_loop / profile_worker / event_assembler / annotation_reply）不传新字段，行为不变。
4. `server/internal/agent/compaction.go`
   - `compactionSnapshot` 新增 `Effort string`，`newCompactionSnapshot` 复制 `req.Effort`；
   - `compactionJob` 新增 `effort string` 与 `thinking *bool` 配套；
   - `buildCompactionSummaryRequest`：warm 路径从 snapshot 还原 `Effort`；非 warm 路径从 job 取 `effort`；
   - `maybeCompactWorkerResumeHistory` 构造 `compactionJob` 时传入 `o.workerThinkingConfig()` 的 `Thinking` + `Effort`（续跑压缩与 worker 请求同档）；
   - 主循环自动/手动/overflow 压缩的 `Thinking` / `Effort` 保持现状。
5. `server/internal/llm/adapter.go`：`Effort` 注释更新为 `low / high / max`；`deepseek.go` 的 `buildStreamBody` / `buildSyncBody` 已有 `Thinking=true` 时透传 `reasoning_effort` 的逻辑，无需改实现，补测试钉住 `low` 与 `none` 的序列化。

### 2.3 删除 worker 结束自动压缩

`server/internal/agent/subagent.go`：删除 `react.Run` 成功分支中的：

```go
if result != nil && result.finalAssistant != nil {
    measured := ...
    o.triggerAutoCompactionWithThreshold(...)
}
```

- worker 完成后只返回结果与写子会话 Extra，不再调用压缩 LLM、不写 `conversation_compactions` 行；
- `maybeCompactWorkerResumeHistory` 原样保留：带 `task_id` 续跑、估算历史（含 system prompt + tools）超过 `subagent.compaction_threshold_tokens` 时，先同步压缩再加载 checkpoint；等锁/冷却/超时预算逻辑不变；
- `triggerAutoCompactionWithThreshold` / `workerCompactionThreshold` 保留：前者继续供主循环使用，后者继续供续跑同步压缩使用；同步更新注释与配置注释；
- 清理只写不读的死字段：`subAgentMsgSink.lastAssistantMsgID`、`MiniReActResult.finalSnapshot/finalAssistant`（后者相关测试改为断言 `mock.reqs`）。

## 3. 行为影响与回滚

- **不续跑的 worker**：省掉一次结束压缩调用（本次样本省 ¥0.045；历史 9 次共 ¥0.392），`conversation_compactions` 不再出现 worker 结束后的 auto 行；
- **续跑的 worker**：压缩从「结束时预做」变为「续跑前同步做」，成本相同；首次续跑请求多一次同步压缩耗时（已计入 worker 300s 总预算，现有测试覆盖）；
- **thinking 降到 low**：预计显著降低 worker completion 中 reasoning tokens，但具体降幅与调研质量影响需 dev 实跑与线上观察；如质量下降，把 `subagent.reasoning_effort` 改回 `high` 即可回滚，无需改代码；
- **主循环不变**：请求体不出现 `thinking` / `reasoning_effort`，自动压缩路径的 `Thinking` / `Effort` 为空；用测试钉住；
- **回滚**：`git revert` 本次提交即可；配置 `reasoning_effort: high` 可只回滚 thinking 档位。

## 4. 涉及文件

| 文件 | 改动 |
|---|---|
| `server/internal/config/config.go` / `config_test.go` | `SubAgentConfig.ReasoningEffort` 默认值/合并/校验；compaction 阈值注释 |
| `server/conf/config.yaml` | `subagent.reasoning_effort: low`；阈值注释 |
| `server/internal/agent/orchestrator.go` | `SubAgentReasoningEffort` 配置字段与 `workerThinkingConfig()` |
| `server/internal/appinit/agents.go` | 配置接线 |
| `server/internal/agent/mini_react.go` / `mini_react_test.go` | `Effort` 字段透传到普通轮/强制收敛轮 |
| `server/internal/agent/compaction.go` / `compaction_flow_test.go` / `compaction_mini_test.go` / `context_cache_tools_test.go` | snapshot/job 的 `Effort`；续跑压缩传入 worker thinking；warm/non-warm 还原测试；删除死快照字段后测试改断言请求 |
| `server/internal/agent/subagent.go` / `subagent_test.go` | worker MiniReAct 传入 thinking；删除结束自动压缩；续跑回归断言（含 `high`/`none` 档位） |
| `server/internal/llm/adapter.go` / `deepseek_client_test.go` | `Effort` 注释；`low` / `none` / 不传字段的序列化测试 |
| `docs/design/context-governance/worker-cost.md` | 追加后续变更 |
| `docs/design/context-cache-layout/design.md` | 追加后续变更 |
| `docs/design/worker-thinking-compaction/test-plan.md` | 测试计划与执行记录 |

## 5. 验收标准

1. `make ci` 全绿（build / vet / 全量单测），总覆盖率 ≥ `COVER_MIN`（80%）；**本次涉及主流程的改动文件（config / orchestrator / mini_react / compaction / subagent）单测覆盖率 ≥90%**，未覆盖行逐条说明只能属于纯接线/常量/不可达防御分支。
2. `subagent.reasoning_effort` 默认 `low`、可被环境配置覆盖、非法值启动即报错；`none` 发 `thinking:disabled` 且不带 `reasoning_effort`；`low/high/max` 发 `thinking:enabled` + 对应 `reasoning_effort`。
3. worker 普通轮、强制收敛轮、续跑前同步压缩请求都带 worker 配置的 thinking/effort；主循环请求与主循环压缩请求不出现 `thinking` / `reasoning_effort`。
4. worker 正常完成且上下文超过阈值时不产生 compaction 行、不追加压缩 LLM 调用；带 `task_id` 续跑超阈值时仍先同步压缩并落 compaction 行。
5. dev 实测（真实 LLM）：请求 JSON 符合预期、worker 完成后无新 compaction 行、续跑仍会压缩、日志无新增报错（若真实 key 不可用则明确记录未验原因）。

## AGENTS.md 影响

- **配置**：`subagent` 新增 `reasoning_effort`（`none|low|high|max`，默认 `low`）；`subagent.compaction_threshold_tokens` 语义收窄为「worker 续跑前同步压缩阈值」。
- **架构 / 行为**：worker 请求固定带 `subagent.reasoning_effort` 映射的 `thinking`/`reasoning_effort`（默认 `low`）；worker 完成后不再自动压缩，仅保留续跑前同步压缩（`maybeCompactWorkerResumeHistory`）；主循环请求与压缩保持不传 `thinking`/`reasoning_effort`。
- **测试**：涉及主流程的后端改动，新增/改动核心逻辑单测覆盖率 ≥90%（与 `make ci` 总门槛 80% 并行，不低于 90%）。
