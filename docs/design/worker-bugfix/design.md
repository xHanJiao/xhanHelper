# Worker 上线首日缺陷修复方案（bookkeeping 白名单 / 强制收敛 reasoning / 取消落库）

> 2026-12-24 · 状态：进行中 · 关联：`docs/bugs/100-*`、`101-*`、`102-*`；数据复盘见 `.opencode/worker-review/`（本地阅读层）

## 定锚

- **做什么**：修复 2026-12-23 线上数据暴露的 3 个 worker 缺陷——`bookkeeping` 组白名单跨组误杀其他服务端工具、thinking 模式强制收敛轮缺 `reasoning_content`、父上下文取消时子会话结果未落库——并补齐回归测试。
- **不做什么**：不改角色/工具组/预算契约与 HTTP/SSE 公共接口；不处理 worker HTTP 120s 超时与成本治理（另开一轮，见 `benefit-review.md` 观察项）；不改前端/客户端；不改 `AGENTS.md`；不部署。
- **怎么算做完**：3 个修复落地且有对应自动化回归测试（组合组工具集/角色白名单、thinking 强制收敛含新建/续跑/重试、取消后结果落库）；`cd server && make ci` 全绿且总覆盖率 ≥ `COVER_MIN`、改动核心逻辑覆盖率 ≥90%；reviewer 子代理收敛 `VERDICT: PASS`；无未修 P0/P1/P2。

粗估：3 面 / 0 缝 / 0 次真机往返 / 0 个待拍决定 · ~1–2h

## 1. P1-1 `WorkerGroupServerFuncWhitelist` 跨组误杀

**设计**：

- 函数签名改为 `WorkerGroupServerFuncWhitelist(reg *Registry, groups []string, toolName string) []string`。
- 对每个选中组 `g`：
  - `meta.ServerFuncWhitelist == nil` → 跳过（不限）。
  - `g` 声明的服务端工具不包含 `toolName`（用 `reg.WorkerToolsForGroups([]string{g})` 判断）→ 跳过，该工具由其他组负责。
  - `g` 包含 `toolName` 但 map 缺 key → 仍返回空切片 fail-closed。
  - 多个白名单组都包含 `toolName` → 交集；首个限制组顺序保持。
- 更新调用点：`agent/worker.go`（toolset 构建）、`tool/worker_role_validate.go`（角色 whitelist 校验）、`tool/worker_role.go`（`inspect_tools`）。
- 影响面：`buildWorkerToolset` 与 `ValidateRoleTooling` 共用同一语义；不再出现“组白名单存在 → 其他组服务端工具变 0 函数”。

**测试矩阵**（`tool/worker_role_test.go` + `agent/worker_roles_test.go`）：

| 用例 | 期望 |
|---|---|
| `["bookkeeping","retrieval"]` + `unified_search` | `nil`（不限制） |
| `["bookkeeping","retrieval"]` + `bookkeeping` | 7 个只读函数 |
| 组包含工具但白名单缺 key | 非 nil 空切片（fail-closed） |
| `buildWorkerToolset(["retrieval","bookkeeping"])` | retrieval 工具完整 + bookkeeping 仅 7 只读，`allowed` 正确 |
| `buildWorkerToolset(["content","bookkeeping"])` | content 工具完整 + bookkeeping 仅 7 只读 |
| 角色 whitelist `{"unified_search":["keyword_search"]}` + 上述组合组 | 校验通过；toolset 只保留 keyword_search，bookkeeping 仍只读 |

## 2. P1-2 thinking 模式强制收敛轮 `reasoning_content`

**设计**：

- `agent/mini_react.go` 正常轮 `msgs = append(...)` 携带 `ReasoningContent: resp.ReasoningContent`。
- 强制收敛轮不再追加无 reasoning 的 assistant 消息，改为追加 `llm.Message{Role: "user", Content: m.finalRoundPrompt}`；tools 与 system prompt 字节不变（保留前缀缓存友好）。
- 重试路径已有 user 提示，不动。
- **第 1 轮评审 P2 补充（同源主循环路径）**：`agent/orchestrator_react.go::runFinalRound` 同样把收尾指令改为 `Role: "user"`；`agent/orchestrator_verify.go` verify 不通过注入的 assistant 草稿补齐 `ReasoningContent` / `EncryptedContent`。同步更新主循环收尾/verify 测试与 deep mode 回归。
- **第 2 轮评审 P2 补充**：`agent/mini_react.go` 内存历史追加与 `SaveAssistantMsg`（工具轮 / 收敛轮）同步保留 `EncryptedContent`（方舟/doubao 思考链要求回传 `encrypted_content`）；测试客户端同时校验 reasoning/encrypted 两字段。

**测试矩阵**（`agent/mini_react_test.go`）：

| 用例 | 期望 |
|---|---|
| thinking 开启 + 2 轮 tool_call + 强制收敛（MaxIterations=3） | fake client 模拟 DeepSeek 规则（thinking 下 assistant 缺 reasoning 即 400），全程成功；req[1] 的 assistant tool_calls 带 `reasoning_content`；req[2] 收敛提示为 user 且 tools JSON 字节不变 |
| 强制收敛轮返回 tool_calls 再 retry | thinking 开启下两次收敛请求历史合法，成功返回文本 |
| 续跑 `InitialMessages`（assistant 历史带 reasoning）+ 强制收敛 | 成功；保留历史 reasoning 不被清掉 |
| 既有 none/默认 thinking 测试 | 行为不变 |
| 主循环 deep mode 收尾轮（`orchestrator_final_round_test.go`） | `Thinking=true`，assistant 历史均带 reasoning，末尾收尾指令为 `user` |
| 主循环 verify 不通过重试（`orchestrator_coverage_test.go`） | 注入的 assistant 草稿保留 `ReasoningContent`/`EncryptedContent`，deep mode 下一轮请求合法 |

## 3. P2 取消时结果落库

**设计**：

- `agent/subagent.go` `RunSubAgent` 结果写回 defer 使用 `context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)`；写库失败仍 `log.Printf` 记录一次。
- 状态口径不变：父 ctx 取消映射为 `state="failed"`（`error` 含 `context canceled`）。

**测试矩阵**（`agent/subagent_test.go`）：

| 用例 | 期望 |
|---|---|
| `ChatSync` 内触发父 ctx cancel | `RunSubAgent` 返回失败、`state=failed` |
| 取消后用 `context.Background()` 查子会话 extra | `SubAgentResult != nil`、`State=="failed"`、`Error` 含 `context canceled`、`EndedAt` 非零 |
| 既有超时兜底 `TestRunSubAgent_TimeoutSalvagesPartial` | 仍通过，`state=timeout` |

## 4. 验证与回滚

- 本地验证：`cd server && make ci`（build/vet/覆盖率）；按需单跑 `go test ./internal/tool ./internal/agent -run '<相关>' -count=1`。
- 覆盖率：改动核心逻辑（三个修复点及其调用路径）≥90%，总覆盖率不跌破 `COVER_MIN`。
- 回滚：`git revert <fix commit>`；无 schema/配置变更，无数据迁移。

## AGENTS.md 影响

- 无结构变化（工具组语义、工具表、配置项、数据模型均不变；修复回到既有设计），本次无需更新 `AGENTS.md`，release 时仅需确认。
