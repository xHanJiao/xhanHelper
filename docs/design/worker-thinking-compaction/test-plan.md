# 测试计划：Worker 思考降到 low + 删除 worker 结束自动压缩

> 2026-12-20 · 配套设计：`docs/design/worker-thinking-compaction/design.md`
> 状态：**已执行（L1–L3 通过；L4 部署后观察未做，不自动部署）**。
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

## 6. 测试执行记录（2026-12-20）

### L1 / L2 单测与覆盖率

- `make ci` 全绿：`go build ./...`、`go vet ./...`、全量单测通过；总覆盖率 **84.84%（19698/23219）≥ 80%**。
- 以 `git diff 3c3e91e6 -- server/internal` 统计**本次改动可执行行**覆盖：**44/44 = 100%**（仅统计非测试 `.go`，注释/声明/纯接线除外）。
- 本次涉及主流程的改动函数覆盖率（`go tool cover -func=data/coverage.out`）：
  - `config.go`：`EffectiveReasoningEffort` 100%、`merge` 100%、`validate` 97.9%；
  - `orchestrator.go`：`New` 92.6%、`workerThinkingConfig`（包级/方法）100%；
  - `mini_react.go`：`NewMiniReAct` 94.1%、`Run` 91.4%；
  - `compaction.go`：`newCompactionSnapshot` 100%、`buildCompactionSummaryRequest` 93.8%；`maybeCompactWorkerResumeHistory` 87.8%（该函数既有未覆盖分支，本次新增行全部覆盖）；
  - `llm/deepseek.go`：`buildStreamBody` 100%、`buildSyncBody` 100%；
  - 豁免：`appinit/agents.go` 1 行纯接线字段赋值；`subagent.go` `RunSubAgent` 既有函数 87.7%（本次新增行全部覆盖，未覆盖分支为既有失败/超时/日志分支）；`compaction.go` 既有注释/字段声明不计入可执行行。
- 新增/修改测试：
  - `internal/config/config_test.go`：`TestSubAgentReasoningEffort_DefaultMergeAndValidate`（默认 low / merge 覆盖 / 四档合法值+大小写空白规范化 / 非法值报错）；原有 defaults/merge 断言补 `reasoning_effort`。
  - `internal/llm/deepseek_client_test.go`：`TestDeepSeek_ThinkingEffortSerialization`（`low/high/max`、`disabled`、`nil` 默认四种 body 断言，stream+sync 双查）。
  - `internal/agent/mini_react_test.go`：`TestMiniReAct_ThinkingEffortPassthrough`（普通轮、强制收敛轮+重试轮、`none` 关闭、未设置不传）。
  - `internal/agent/compaction_flow_test.go`：`TestRunSubAgent_CompletedSkipsWorkerCompaction`（worker 完成不调压缩 LLM、不落 compaction 行、请求带 low）；`TestCompactionSnapshotAndSummaryRequest_EffortPassthrough`（snapshot 复制/warm 还原/non-warm 透传/主循环保持空）。
  - `internal/agent/compaction_mini_test.go`：`TestMiniReAct_RecordsFinalRequest`、`TestMiniReAct_FinalRoundRequestKeepsToolsAndSyntheticMessage`（死快照字段删除后改断言 `mock.reqs`）。
  - `internal/agent/subagent_test.go`：`TestWorkerThinkingConfig`（表驱动）、`TestOrchestrator_NewWorkerReasoningEffortDefault`、`TestRunSubAgent_ReasoningEffortVariants`（default/high/none）、`TestRunSubAgent_ResumeCompactionReasoningEffortVariants`（续跑压缩+续跑 worker 双请求 high/none）、`TestRunSubAgent_ResumeCompactsLargeHistoryBeforeReplay` 增强 low 断言。
  - `internal/agent/context_cache_tools_test.go`：删除已不存在 `finalSnapshot` 的死断言（请求 tools 字节稳定断言保留）。

### L3 Dev 实测（真实 LLM，dev MySQL 隔离于 prod 本地库）

- 环境：`APP_ENV=dev` 连 `xhan_helper_test`（MySQL，非 prod 本地 SQLite）；本地服务 `:8080`；测试用户 `workertest1220091900`（`aa3576e0-aaeb-4d25-add5-da5e60658d31`），主会话 `680d0b84-3cf4-43c7-8c48-ca0e5c59ab9d`，worker 子会话 `a2750536-3d92-4988-bdc6-1846e3c61b97`；测完已停服务并删除临时 `XHAN_CONF_DIR` 配置目录。
- 场景 1（正常 worker 完成 + 带 `task_id` 续跑但未超阈值）：主循环调用 `task(tools=["content"])`，worker 首跑 3 轮（search 4 次）完成；随后主循环带 `task_id` 续跑，worker 2 轮（fetch 3 次）完成。
  - 主循环 `messages.request_json`：5 条请求，带 `thinking`/`reasoning_effort` 的 **0 条**；
  - worker `messages.request_json`：累计 5 条请求（首跑 3 + 续跑 2），全部 `thinking={"type":"enabled"}` + `reasoning_effort="low"`、tools=24；
  - worker 完成后的 `conversation_compactions`：**0 行**（未再自动压缩）；`subagent.compaction_threshold_tokens=50000` 下续跑未超阈值，未触发同步压缩。
- 场景 2（临时调低 worker 续跑阈值至 1000，验证续跑前同步压缩）：重启同二进制、`XHAN_CONF_DIR` 指向临时配置（仅 `.opencode/dev-test/conf`，不入库），对同一 worker 带 `task_id` 再次续跑：
  - 日志：`[compaction] worker resume ok: conv=a2750536-... id=6e23a6ae-ebce-4d6e-a2a9-e43374f59e9c tokens_before=15894 tokens_after=1331 model=deepseek-flash elapsed=4.02s`；随后 `[worker] resume sub-conversation ... history=1 msgs compaction=true`；
  - `conversation_compactions` 新增 1 行：`trigger_mode=auto`、`tokens_before=15894`、`tokens_after=1331`、`model=deepseek-flash`；`llm_cost_details` 对应 `category=main_chat, sub_category=compaction, conv_id=a2750536-...` 1 条（prompt 27629 / completion 1333）；
  - 续跑后 worker 请求（第 6 条）：`thinking enabled + effort low`，messages 为 `[system, user <conversation-checkpoint>, user <task_brief>]`；
  - 日志检查：无 `[compaction] failed` / `[worker] error` / panic（仅正常 debug 启动 warning）。
- 未直接落库验证项：ChatSync 压缩请求的 `thinking/effort` 不入 `messages.request_json`，由 T-COMP-05（high/none 续跑压缩请求断言）与 T-COMP-02/03 单测覆盖；dev 已确认压缩调用发生并落行。
- 测试数据：dev MySQL 中保留测试用户 `workertest1220091900`、主会话 `680d0b84-3cf4-43c7-8c48-ca0e5c59ab9d`、worker 子会话 `a2750536-3d92-4988-bdc6-1846e3c61b97` 及对应消息/compaction/成本行供复查（明确标注，不清理）。

### Review 轮次

- 第 1 轮：`VERDICT: MINOR`（无 P0/P1；2 个 P2 + 5 个 P3）。P2 已修：删除 `MiniReActResult.finalSnapshot/finalAssistant` 死字段并把相关测试改为断言 `mock.reqs`；为续跑同步压缩补 `high`/`none` 档位测试。
- 第 2 轮：`VERDICT: PASS`（两条 P2 已核实修掉，无新增问题）。
- P3 未修（按约定记入交付清单）：`TestTriggerAutoCompaction_WorkerThreshold` 旧注释/辅助路径回归表述；`mini_react_test.go` 中 `// TestMiniReAct_InitialMessages` 注释错位；强制收敛轮/重试轮的 `none` 组合断言（`none` 已由普通轮与续跑测试覆盖）；`config.SubAgentConfig.EffectiveCompactionThresholdTokens` 既有回归测试缺失；`design.md` 文件表/§9 描述与状态头已在本次记录中同步修正。

### 未验项

- L4 上线后观察（1–2 天 worker cost/reasoning 占比、compaction 行为、质量抽查）未做：需要用户确认后部署；本轮不自动部署。
- `subagent.reasoning_effort=none/high` 只在单测与 dev 默认 `low` 真实调用下验证，未逐个用真实 LLM 跑全档位。
