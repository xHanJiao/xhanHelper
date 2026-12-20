# 测试计划：Worker 思考降到 low + 删除 worker 结束自动压缩

> 2026-12-20 · 配套设计：`docs/design/worker-thinking-compaction/design.md`
> 状态：**测试计划已定，尚未开发**。
> 硬门禁：`make ci` 全绿且总覆盖率 ≥80%；**本次涉及主流程的改动文件单测覆盖率 ≥90%**（函数/语句覆盖，逐文件用 `go tool cover -func` 核对并记录）。

---

## 1. 测试分层与执行顺序

| 层 | 内容 | 何时跑 | 通过标准 |
|---|---|---|---|
| L1 单测 / 契约 | 配置默认值/覆盖/校验、请求体序列化、MiniReAct 透传、snapshot/job 还原、worker 压缩行为、续跑回归 | 开发中持续 + `make ci` | 全绿；主流程改动文件 ≥90% 覆盖率 |
| L2 回归门禁 | `make ci`（build / vet / 全量单测 / 总覆盖率 ≥80）+ `gofmt` | 提交前 | 全绿、无未格式化文件 |
| L3 Dev 实测 | dev 环境真实 LLM 跑 worker + 续跑，查 `request_json` / `conversation_compactions` / 日志 | 代码 review 通过并提交后 | 与预期逐项一致（见 §4） |
| L4 Review 收敛 | `reviewer` 子代理评审：base ref `HEAD`（文档提交或 main）、锚点三行、范围与测试要求 | 实现完成后、每次修复后 | `VERDICT: PASS`（P0/P1 清零；连续两轮仅 P2/P3 也收工） |

---

## 2. 覆盖率口径与统计方法

- 命令：`cd server && TZ=UTC go test ./... -count=1 -coverprofile=data/coverage.out`（`make cover` 同源），再 `go tool cover -func=data/coverage.out` 过滤本次改动文件；
- 本次计入 ≥90% 的主流程改动文件/函数：
  - `config/config.go`：`SubAgentConfig` 新字段默认值、merge、validate/映射校验分支；
  - `agent/orchestrator.go`：`New` 中 worker effort 回退、`workerThinkingConfig()` 全部分支；
  - `agent/mini_react.go`：`NewMiniReAct` 的 Effort 赋值、普通轮/强制收敛轮/重试轮请求构造；
  - `agent/compaction.go`：`newCompactionSnapshot`、`maybeCompactWorkerResumeHistory` 的 job 字段、`buildCompactionSummaryRequest` 的 warm/non-warm `Effort` 透传；
  - `agent/subagent.go`：worker MiniReAct thinking/effort 接线、删除结束压缩后的成功路径；
  - `llm/deepseek.go`：`buildStreamBody` / `buildSyncBody` 的 `Thinking`/`Effort` 分支（已存在实现，用测试补覆盖）。
- 允许豁免的未覆盖行（逐条在交付里写明）：纯接线（`appinit/agents.go` 的字段赋值）、常量、防御性不可达分支；
- 断言口径：钉返回值、落库行、请求 JSON 字段、`compaction_compactions` 行数、`mock.reqs` 中字段值；禁止「调用不报错」式空测。

---

## 3. L1 单测清单

### 3.1 配置（T-CFG）

| ID | 测试 | 断言 |
|---|---|---|
| T-CFG-01 | 不配置 `subagent.reasoning_effort` | validate 后生效为 `low`（`SubAgentDefaultReasoningEffort`） |
| T-CFG-02 | `config.dev.yaml` 写 `reasoning_effort: high` | merge 后覆盖 base 的 `low` |
| T-CFG-03 | 非法值（`medium` / `""` 以外乱写 / 带空格大小写混合） | `Load`/validate 返回错误；合法值经 trim+lower 规范化后接受 |
| T-CFG-04 | `none` / `low` / `high` / `max` 四值 | validate 通过并正确保存 |
| T-CFG-05 | `SubAgentConfig.EffectiveCompactionThresholdTokens` 回归 | 默认/覆盖口径不变 |

### 3.2 LLM 请求体（T-LLM）

| ID | 测试 | 断言 |
|---|---|---|
| T-LLM-01 | `buildStreamBody`：`Thinking=true, Effort="low"` | 含 `"thinking":{"type":"enabled"}` + `"reasoning_effort":"low"` |
| T-LLM-02 | `buildSyncBody`：`Thinking=true, Effort="low"` | 同上（非流式） |
| T-LLM-03 | `Thinking=false`（对应 `none`），`Effort=""` | 含 `"thinking":{"type":"disabled"}`，**不含** `reasoning_effort` |
| T-LLM-04 | `Thinking=nil, Effort=""`（主循环现状） | 两个字段都不出现，请求体其余字段不变 |
| T-LLM-05 | `Thinking=true, Effort="high"/"max"` 回归 | 仍正确序列化 |

### 3.3 worker 接线与透传（T-AGT）

| ID | 测试 | 断言 |
|---|---|---|
| T-AGT-01 | `workerThinkingConfig()` 表驱动：`""`/`low`/`high`/`max`/`none`/大小写空白 | 返回对应 `(*bool, string)`；`none` 为 `false + ""`，其余为 `true + effort` |
| T-AGT-02 | `OrchestratorConfig.SubAgentReasoningEffort` 空值 | `New` 后回落 `low` |
| T-AGT-03 | 构造 worker（`RunSubAgent`） | 发往 LLM 的 `reqs[0]` 带 `Thinking=true`、`Effort="low"`；`subagent.reasoning_effort=high` 时带 `high` |
| T-AGT-04 | MiniReAct 普通轮 + 多轮工具调用（普通轮们） | 每个普通轮请求均带配置的 `Thinking` + `Effort` |
| T-AGT-05 | MiniReAct 达到 maxIterations 的强制收敛轮（含重试轮） | 收敛轮与重试轮请求同样带 `Thinking` + `Effort`；`none` 时为 `false + ""` |
| T-AGT-06 | 非 worker MiniReAct 不传 Thinking/Effort | 请求中 `Thinking == nil && Effort == ""`（record_loop/profile_worker 等零变化） |
| T-AGT-07 | worker 普通 completion 后 `finalSnapshot` | snapshot 保留 `Effort` 值（普通轮与强制收敛轮两路径） |

### 3.4 compression 透传（T-COMP）

| ID | 测试 | 断言 |
|---|---|---|
| T-COMP-01 | `newCompactionSnapshot` 复制 `Effort` | snapshot.Effort == 请求 Effort；nil 请求/客户端返回 nil 回归 |
| T-COMP-02 | `buildCompactionSummaryRequest` warm 路径 | 生成请求的 `Thinking` / `Effort` 与 snapshot 一致（worker 旧 warm 场景也保留 Effort） |
| T-COMP-03 | `buildCompactionSummaryRequest` 非 warm 路径 | 生成请求的 `Thinking` / `Effort` 与 `job.thinking` / `job.effort` 一致；空值保持空（主循环手动/overflow 不变） |
| T-COMP-04 | 主循环自动/手动/overflow 压缩回归 | 请求 `Thinking` 仍为 nil/原值、`Effort` 为空，现有 `TestExecuteCompaction_*` 全绿 |
| T-COMP-05 | `maybeCompactWorkerResumeHistory` 构造的 job | 续跑压缩请求带 `Thinking=true, Effort="low"`（配置 `high` 时同 `high`；`none` 时 `false + ""`） |

### 3.5 worker 结束压缩删除与续跑回归（T-WORK）

| ID | 测试 | 断言 |
|---|---|---|
| T-WORK-01 | `TestRunSubAgent_CompletedSkipsWorkerCompaction`（替换原 `CompletedTriggersAutoCompaction`） | worker 正常完成且 `Usage` 远超阈值、`compRepo` 已接好：`mock.reqs` 仅 1 次 worker 请求、无压缩 LLM 调用、`conversation_compactions` 为 0 行、`waitCompactions` 空转后仍为 0 |
| T-WORK-02 | `TestRunSubAgent_FailedOrTimeoutDoesNotTriggerCompaction` 回归 | 失败/超时仍不产生压缩请求与 compaction 行 |
| T-WORK-03 | `TestRunSubAgent_ResumeCompactsLargeHistoryBeforeReplay` 回归 + 增强 | 续跑超阈值仍先同步压缩（请求 0 = 压缩、请求 1 = worker），compaction 行落库；并断言请求 0 与请求 1 都带 `Thinking=true, Effort="low"` |
| T-WORK-04 | `TestRunSubAgent_ResumeCompactionCountsAgainstWorkerTimeout` 回归 | 续跑同步压缩仍计入 worker 超时预算；超时取消不落 compaction 行 |
| T-WORK-05 | worker 续跑但历史未超阈值 | 不触发同步压缩，直接带历史跑 worker（现有 `TestRunSubAgent_Resume` 回归） |
| T-WORK-06 | 强制收敛轮 worker（maxIterations 很小）| 不因删除结束压缩而改变结果返回；请求带 low（用 T-AGT-05 覆盖） |

---

## 4. L3 Dev 实测步骤（真实 LLM，隔离/本地 dev）

前置：`make dev` 起本地后端（`APP_ENV=dev`，连 dev MySQL；不碰 prod 本地 SQLite `~/Library/Application Support/xhanHelper/xhan_helper.db`）；需要 `server/.env` 中可用 `LLM_API_KEY`。

1. **发一条触发 worker 的任务**（如「帮我调研 X 并给出 3 个来源」），等待 worker 完成；
2. **查 worker 请求**（按子会话 `messages.request_json` 或 debug JSON）：
   - worker 每个普通轮/强制收敛轮请求体含 `"thinking":{"type":"enabled"}` + `"reasoning_effort":"low"`；
   - 同会话主循环请求体**不出现** `thinking` / `reasoning_effort`；
3. **查 compaction 行**：`SELECT COUNT(*) FROM conversation_compactions WHERE conversation_id = <子会话ID>` 在 worker 完成后为 0；
4. **触发续跑**：对同一 worker 带 `task_id` 再发一次任务（或让历史超 `subagent.compaction_threshold_tokens`；dev 配置可临时调低阈值验证），确认：
   - 续跑前产生 1 条 `trigger_mode=auto` 的 compaction 行；
   - 续跑压缩请求与续跑 worker 请求均带 `thinking enabled + reasoning_effort: low`；
   - 续跑 worker 首条消息为 `<conversation-checkpoint>`；
5. **查日志**：无 `[compaction]` / `[worker]` 新增 error/warning，worker 正常返回 `<worker_result>`；
6. 记录第 2–4 步实际查询结果（请求 JSON 字段、compaction 行数、成本明细变化）到本文档 §6。

---

## 5. 通过标准与交付

- L1：T-CFG / T-LLM / T-AGT / T-COMP / T-WORK 全部有对应测试且绿；
- 覆盖率：主流程改动文件/函数 ≥90%，`make ci` 总覆盖率 ≥80%；
- L2：`make ci` 全绿、`gofmt` 无差异；
- L3：dev 实测步骤逐项通过；若真实 key 不可用则记录「未验 + 原因」，不假装验证；
- L4：reviewer `VERDICT: PASS`（P0/P1 清零）；
- 交付记录：修改文件清单、测试清单、覆盖率报表、实测证据、未验项与风险、回滚方式、待拍决定、AGENTS.md 影响（写入设计文档尾部，不直接改 AGENTS.md）。

---

## 6. 测试执行记录

（开发完成后回填：覆盖率、单测结果、review 轮次、dev 实测证据、未验项）
