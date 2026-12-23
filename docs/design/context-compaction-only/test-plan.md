# 测试计划：去时间窗口（只留压缩检查点）+ 通用后处理水位

> 日期：2026-12-23 · 配套设计：`docs/design/context-compaction-only/design.md`
> 状态：已实施；L1/L2/L3/L4 通过（`make ci` 总覆盖 87.08%、vs main 改动块 92.5%；L3 PASS=63 FAIL=0；L4 dev MySQL 本地验证 PASS）· 范围：后端上下文加载/压缩恢复/会话空闲后处理/水位/无痕销毁/启动迁移/配置兼容
> 硬门禁：`make ci` 全绿且总覆盖率 ≥ `COVER_MIN`；**改动核心逻辑与新增/改动函数覆盖率 ≥ 90%**；断言钉返回值/落库行/请求字节/日志，禁止「调用一下不报错」。

---

## 1. 测试目标与分层

本功能要防住的五类回归：

1. **历史边界漂移**：删掉时间窗口/session 后，无 compaction 应返回会话全部正常消息，有合法 compaction 只返回 checkpoint + through 之后消息；旧 `<recent>` / `<summaries>` 注入与 `window_size/session_start_msg_id` 写入彻底消失。
2. **旧数据升级丢处理或重复处理**：旧 pending/failed `session_end`、旧 session 消息、旧 summary、旧配置、旧任务在启动迁移后必须正确转换/补跑/跳过，且二次启动幂等。
3. **后处理水位语义错**：`postprocess_states` 只有成功才推进；profile/event 的解析/写库失败不能静默吞掉并推进水位；event 的 `{t, ids}` 游标不能因随机 UUID 或 MySQL 毫秒精度跳行。
4. **空闲任务/无痕销毁竞态**：新消息 debounce 不能被 `MarkDone` 覆盖；无痕会话销毁与 `PATCH ephemeral=false` 不能互相误伤；销毁失败重试耗尽不能留下明文数据/孤儿水位/内存向量。
5. **配置/接口兼容**：旧配置键不报错、默认配置不刷 deprecated 日志；`idle_postprocess_minutes` 真正进入调度；`/usage`/消息接口/routes/`X-API-Version` 保持兼容。

### 1.1 分层

| 层 | 内容 | 何时跑 | 通过标准 |
|---|---|---|---|
| L1 单测 / repo 契约 | `service` 新查询/更新/条件更新/tx 形态；`agent` 历史加载、compaction/overflow、consumer、runner、迁移、cron、无痕；`controller` usage/路由参数；`config` 合并回退 | 开发中持续 + `make ci` | 全绿；核心改动 ≥90% 覆盖率；每条业务分支有断言 |
| L2 进程内接口级 | Gin + `httptest` / 临时 SQLite 走 `POST /api/chat`、`POST /api/conversations/:id/compact`、`PATCH /api/conversations/:id/ephemeral`、`GET /api/conversations/:id/usage`、`GET /api/conversations/:id/messages` | 开发后 + `make ci` | SSE/HTTP 响应、mock LLM 请求历史、落库行、`postprocess_states` 全部符合预期 |
| L3 隔离实例短时延验收 | 临时配置 + 临时 SQLite + 本地脚本化 LLM mock，设置 **`chat.idle_postprocess_minutes: 1`** 真实走 cron ticker（或 DB 把 `process_at` 改到过去） | 开发后、提交前 | 自动/手动压缩、空闲后处理、重启幂等、无痕销毁、旧数据迁移逐项通过 |
| L4 MySQL 兼容验证（环境可用时） | 复用 dev MySQL 测试库（独立 DSN，不碰 prod）；验证 `datetime(3)` 精度、`IN/NOT IN` SQL、迁移分页与并发锁 | 提交前，若 DSN 可用 | 与 SQLite 结果一致；不可用则记「未验 + 原因」，不假装验证 |
| L5 回归门禁 | `make ci` / `gofmt` / 覆盖率 / 文档与路由 golden | 交付前 | 全绿；总覆盖率 ≥ `COVER_MIN`，核心 ≥90% |

### 1.2 “30 分钟太长”的处理

- **自动化测试从不 sleep 等空闲时间**：直接插入 `ProcessAt` 在过去/未来的 `DelayedTask`，或直接调用 `processConversationIdleTasks` / `ScheduleConversationIdle` / `MarkDoneIfUnchanged`；需要验证“debounce 推进到 now+idle”时只断言时间差（带容差）。
- **隔离实例/手动验收用短时延**：`chat.idle_postprocess_minutes` 临时设为 `1`（1 分钟；cron ticker 为 30s，最坏约 90s 触发）。若想更快：发完消息后直接用 `sqlite3` 把该任务 `process_at` 改到过去，等待下一个 30s tick 即可触发，无需等满 1 分钟。测试配置不提交。
- 不引入第二套秒级配置键；不把默认值改成短时间。

---

## 2. 覆盖率口径与统计方法

- 总门槛：`make ci`（`go build ./...` + `go vet ./...` + `make cover`）通过，总覆盖率 ≥ `COVER_MIN`（当前 80%）。
- **核心 ≥90% 范围**（按 `go tool cover -func` 逐函数核对 + 改动行覆盖率统计）：
  - `agent/history_loader.go`、`agent/compaction.go`、`agent/compaction_flow.go`、`agent/subagent.go`（`HistoryLoadInput{ConvID}` 续跑路径）、`agent/resource_inject.go`（去 prev XML 后回归）、`agent/msg_extra.go`（窗口字段不再写）
  - `agent/postprocess.go`（或替代 `post_chat_group.go` 的新文件）：Consumer 接口实现接线、Registry、Runner、`MigratePostProcessingV1` 及 Phase A/B/C
  - `agent/profile_worker.go`（`ProcessMessages`、错误返回、`runColdStartReAct` 的 convID）
  - `agent/event_worker.go`（consumer Run、游标推进、失败语义）
  - `agent/cron_runner.go`（`ScheduleConversationIdle`、`processConversationIdleTasks`、`MarkDoneIfUnchanged`、失败耗尽分支）
  - `agent/ephemeral_destroyer.go`（`SchedulePurge`、`RunPurge` 向量清理、`BeginDestroy` found=false 分支）
  - `agent/orchestrator_context.go`、`orchestrator_history.go`、`orchestrator.go`、`orchestrator_react.go`（删除/改造后的有效分支）
  - `service/postprocess_state_repo.go`、`service/message_repo.go` 新查询（`ListUserMessagesAfterCoord`/`LatestUserMessageCoords`/`PreviousUserMessageCoordsBefore`/`GetByIDsAnyStatusTx`）、`service/user_memory_repo.go`（`ListChangedAfter` + `UpdateColumns` 路径）、`service/delayed_task_repo.go`（`MarkDoneIfUnchanged`/分页）、`service/conversation_repo.go`（`ListScopeRefsAfter`/`ListRefsByIDs`/`BeginPurge`/`FinishPurge`）、`service/conversation_compaction_repo.go`（`LatestValid`）、`service/user_repo.go`（`ListIDsAfter` 分页）
  - `controller/chat.go`（删 window 后 plan notice/OnChatEnd 接线）、`controller/conversation_usage.go`（新 windowStart）、`controller/conversations.go`（PATCH ephemeral 分支）
  - `config/config.go`（`idle_postprocess_minutes` 回退与默认填充顺序、deprecated 键）
- 允许豁免并单列说明：纯接线（`appinit` 装配字段）、结构体/常量、不可达防御分支。
- 统计方法：`TZ=UTC PATH="$(go env GOROOT)/bin:$PATH" go test ./... -count=1 -coverprofile=data/coverage.out`；`go tool cover -func=data/coverage.out`；改动行覆盖率按 `git diff -U0 main -- <file>` 新增行与 cover block 相交统计（同既有测试计划口径）。

---

## 3. 测试夹具与环境约定

### 3.1 通用夹具

- **SQLite**：单测用 `:memory:`（适当 `SetMaxOpenConns(1)`）；涉及并发/事务竞态/DropTable/HTTP handler 异步的用例用 `t.TempDir()` 临时文件库（`_busy_timeout=5000`），避免 `database is locked` 和 `:memory:` 多连接空库问题。
- **模型集**：涉及迁移/runner/无痕的测试 `AutoMigrate` 需包含 `Conversation`、`Message`、`ConversationCompaction`、`ConversationSummary`、`DelayedTask`、`PostProcessState`、`UserMemory`、`UserProfile`、`UserProfileFact`、`User`、`Embedding`、`EmbeddingChunk`、`ConceptEmbedding`、`ContentVersion`、`RawContent`、`Artifact`、`ConversationPlan`、`MessageShare` 的最小并集；按测试实际读写的 repo 补齐。内存向量走 `VectorStore`，无 DB 模型。
- **LLM/Embedder**：复用 `syncMockLLM`（记录 `ChatRequest` 与 `llmcost.Scenario`）与 `fakeEmbedder`；需要按调用顺序注入错误/解析失败时扩展响应队列。
- **时间**：不 sleep 等真实延迟；插入任务时直接写 `ProcessAt`（过去=到期、未来=未到期）。配置/调度断言只检查时间差（如 idle=1 分钟时 `ProcessAt ≈ now+1m`，容差 ±2s）。
- **错误注入**：GORM 回调按目标查询 SQL 特征计数/注入错误（沿用 `worker_role_repo_test.go` 的查询计数/Create 注入模式）；`DropTable` 造粗粒度失败；日志用 `log.SetOutput` 捕获并断言无吞错。
- **MySQL 可选验证**：新测试统一用环境变量 `XHAN_MYSQL_TEST_DSN`（未设置则 `t.Skip`，并在交付记录写明未验原因；**不要**与旧 `QUOTA_MYSQL_DSN` 混用）；复用 dev MySQL 测试库，不写 prod，测试后清理测试行。重点覆盖 SQLite 不敏感项：`datetime(3)` 毫秒精度、`updated_at = ? AND id NOT IN (?)`、`>=` 条件、多连接下事务/条件更新、分页性能。

### 3.2 种子 helper（建议）

- `seedConvWithExtra(t, db, id, userID, extraJSON, parentID, isDeleted)`：造普通/无痕/子会话/归档会话。
- `seedMsg(t, db, id, convID, role, content, createdAt, status, isInternal, isSubAgent, extra)`：精确控制坐标/状态/内部标志。
- `seedCompaction(t, db, convID, throughID, keepFromID, summary, resourceExtra)`。
- `seedDelayedTask(t, db, id, userID, taskType, metaJSON, status, processAt, retryCount)`。
- `seedPostProcessState(t, db, consumer, scopeType, scopeID, cursor)`。
- `seedMemory(t, db, id, userID, updatedAt, ...)`。
- query spy helper：统计某 repo 方法调用次数（断言批量查询/无 N+1/不查询旧摘要）。

---

## 4. L1 单测 / 契约测试清单

### 4.1 历史加载与 compaction（T-HIST）

| ID | 场景 | 关键断言 |
|---|---|---|
| T-HIST-01 | 无 compaction：多轮（>旧 `history_rounds`）且消息间隔 >30 分钟 | `LoadHistory(ctx, HistoryLoadInput{ConvID})` 返回全部 `status=1` 可渲染消息；不按轮数/时间截断；`Compaction == nil` |
| T-HIST-02 | 可渲染过滤 | 过滤 `deleted/hidden`、内部 assistant draft、system；保留内部 `tool` 消息并带 `ToolCallID`；按 `(created_at,id)` 全序（同毫秒稳定） |
| T-HIST-03 | 合法 compaction | 返回 checkpoint（summary + `resource_extra` + `keep_from..through` 尾段渲染）+ through 后全部消息；through 为软删/hidden 但物理存在仍合法（`GetByIDsAnyStatus` 口径） |
| T-HIST-04 | 损坏/边界 compaction | 最近 5 条内 through 缺失选上一条合法；5 条全损坏回退全量；第 6 条合法不参与；`keep_from` 为空/缺失、`ResourceExtra=NULL` 兼容分支回归 |
| T-HIST-05 | `HistoryLoadInput` 收敛 | 结构不再有 `WindowRounds/SkipHistory/AllNormal`；`subagent.go` 续跑与主循环同规则；无窗口分支残留 |
| T-HIST-06 | 旧数据兼容 | 旧消息带 `window_size/session_start_msg_id` 加载不报错且被忽略；旧 `ConversationSummary` 不读取/不注入；旧 `ConversationCompaction` 表结构不变 |
| T-HIST-07 | 错误传播 | compaction 查询/尾段查询/`ListRenderableMessages`/through 批量查询报错带语境向上返回；不静默吞错 |
| T-HIST-08 | 调用侧行为清理 | `Orchestrator`/`RunRequest` 无 `WindowResult`、`PrevUserXML/PrevEventXML/PreviousUserXMLContext/PrevZonePackets` 读取；`buildUserMessage` 不注入 `<recent>`/`<summaries>`、不调 `GetLatest`；`plan notice` 回归（沿用最近 user `XMLContext` 查询）；`prepareUserMsg` 只保留 `mkUserMsg`（含 `SetImageIDs`），不写窗口字段；`buildUserMessage` 仍写 `SetEnvelopeV`；资源区仅走 checkpoint/`resource_extra` |
| T-HIST-09 | dead code 清理（静态检查项） | `go build ./...` 通过；`rg` 断言 `ReduceRecentRounds`/`FlattenRound`/`buildRecentUserPackets`/`buildStickyResourceXML`/`buildProfilePackets`/`buildSummaryPackets`/`dedupSummaries`/`getOrEmbedSummary`/`WindowResult`/`computeWindowSize` 无生产引用；`orchestrator_test.go` 旧 `FlattenRound` 单测已删/迁；`subagent.go` 无 `AllNormal`；受影响既有测试按 §9 清单处置 |

### 4.2 Compaction / Overflow（T-COMP）

| ID | 场景 | 关键断言 |
|---|---|---|
| T-COMP-01 | `recoverMainOverflow` 去掉 SkipHistory 守卫 | 无检查点且全量历史溢出：同步压缩当前轮之前历史 → 生成 compaction → 重载 → 重试一次成功；`overflowRetries` 防递归保持 |
| T-COMP-02 | 溢出中途新 checkpoint 的 `resource_extra` | 本轮重试 system prompt 仍为入口旧值（checkpoint 不渲染 `resource_extra`），被压缩旧消息资源条目本轮不可见；下一轮 `LoadHistory`/controller 加载新 checkpoint 后 `resource_extra` 进入 system prompt（测试锁住“下一轮生效”） |
| T-COMP-03 | 当前轮过大 | 无历史可压 / 压缩后仍超 / 降级路径：按现状降级，不无限重试；`ErrNothingToCompact` 能触发一次降级重试 |
| T-COMP-04 | `threshold_tokens <= 0` | 后台自动压缩不触发；`workerCompactionThreshold` 返回 0（worker 续跑前同步压缩关闭）；但 overflow 同步恢复仍工作 |
| T-COMP-05 | 自动压缩回归 | `maybeTriggerAutoCompactionForTurn` / `estimateEffectiveHistoryTokens` 新 `LoadHistory` 签名下阈值、冷却、单飞锁、手动压缩 / worker 续跑压缩既有用例全绿 |

### 4.3 `postprocess_states` repo 与 Runner（T-STATE / T-RUN）

| ID | 场景 | 关键断言 |
|---|---|---|
| T-STATE-01 | `Get`/`SaveSuccess`/`SaveError` upsert | 不存在返回 `nil,nil`；首次成功写入 cursor+`LastRunAt`；二次成功覆盖 cursor、清 `LastError`；失败保留原 cursor、写 `LastError`+`LastRunAt`（首次失败也建行，cursor 空串） |
| T-STATE-02 | scope 隔离 | 同 consumer 不同 `scope_type`/`scope_id` 互不覆盖；不同 consumer 互不覆盖 |
| T-STATE-03 | `LastError` 截断 | 超 512 **rune**（中英混合/emoji）截断至 ≤512 rune；不超时原样保留；`DeleteByScope`/`DeleteByScopeTx` 幂等 |
| T-STATE-04 | 批量初始化接口 | `profile_extract`/`event_assemble` 均实现 `InitCursors`；给定多 scope 一次返回映射、空结果为空串；query spy 确认分块查询非逐 scope |
| T-STATE-05 | DB 错误路径 / tx | 注入 `SaveSuccess`/`SaveError`/`DeleteByScope`/`DeleteByScopeTx` DB 错误：返回 error 且不静默吞；`SaveSuccessTx` 在回滚后不残留行；`DeleteByScopeTx` 随事务回滚恢复 |
| T-RUN-01 | Runner 正常路径 | 会话存在且 user 匹配 → 依次跑 registry consumer，scope=conversation 用 convID、scope=user 用 conv.UserID；成功后各水位推进 `SaveSuccess` |
| T-RUN-02 | 单 consumer 失败 | consumer A 失败、B 成功：A 保持原 cursor+写 `LastError`，B 推进，runner 返回聚合 error；重试时 B 基本 no-op（cursor 未变/Read 无新内容），A 从原 cursor 重跑 |
| T-RUN-03 | 跳过条件 | 会话不存在/已硬删 → 记日志返回 nil（任务完成）；`conv.UserID != task.UserID` → 记日志跳过，任何 consumer 不执行、水位不变 |
| T-RUN-04 | 无痕分支 | `IsEphemeral=true` → 只调 `BeginDestroy`，不调任何 consumer、不写/清任何水位；`BeginDestroy` 报错 → 返回 error 触发重试 |
| T-RUN-05 | 无痕切换竞态（拆两段） | ① 先 `PATCH ephemeral=false` 后直接调 `BeginDestroy`：`BeginPurge` 返回 `found=false`，不删记忆/不入队/不隐藏/水位保留；② runner 已读到 `IsEphemeral=true` 后在进入 `BeginDestroy` 前被 PATCH false：`PostProcessRunner` 依赖接口（`IsEphemeral`/`BeginDestroy`，在 `postprocess.go` 定义或复用 `EphemeralPurger`），测试注入包装 double——`IsEphemeral` 先返回 true 再把会话 PATCH 回普通、`BeginDestroy` 委托真实 destroyer——断言不销毁/不误删、不跑任何 consumer、不写水位，普通会话留待下一次空闲周期正常处理；③ 已被 `BeginPurge` 后 PATCH 失败/不复活。文件型 SQLite 多连接并发用例 + `extraLock` 串行断言 |
| T-RUN-06 | 无痕销毁清理 | `BeginPurge`/`FinishPurge` 均幂等删除该会话 `scope_type=conversation` 的 `postprocess_states`，用户级 event 水位保留；普通 `SoftDelete` 保留水位；`RunPurge` 清会话内每个 ID 的 `vectorStore.DeleteByMetadata("conv_id", id)`（直接 `RunPurge` 后内存向量为空） |
| T-RUN-07 | 销毁失败重试耗尽 | `BeginDestroy` 重试耗尽（MarkFailed）且仍无痕 → 调导出 `SchedulePurge` 入队 `ephemeral_purge`（同 conv 去重）；已切回普通不入队；新任务/旧 `ephemeral_purge` cron 回归 |

### 4.4 空闲任务 `conversation_idle` 与配置（T-IDLE / T-CFG）

| ID | 场景 | 关键断言 |
|---|---|---|
| T-CFG-01 | 默认值 | 未配新键、未配旧键 → `IdlePostprocessMinutes=30`；不触发 deprecated 日志 |
| T-CFG-02 | 新键优先 | `chat.idle_postprocess_minutes: 5`（含同时存在旧键 45）→ 生效 5；默认填充不覆盖 |
| T-CFG-03 | 旧键回退 | 仅旧 `chat.session_gap_minutes: 45`（env 配置文件覆盖，如 `config.<APP_ENV>.yaml`，非 shell env）→ 生效 45，打一次 deprecated 日志；**静态检查 `server/conf/config.yaml` 与各 `config.*.yaml` 不含 YAML 键行（正则 `^\s*session_gap_minutes\s*:` 无匹配；注释行允许）**，默认配置加载不打 deprecated 日志 |
| T-CFG-04 | 调度接线 | `CronRunnerConfig` 吃解析后的 `IdlePostprocessMinutes`；配置 1 时 `ScheduleConversationIdle` 写入 `ProcessAt ≈ now+1m`（直接验证不是 30m） |
| T-CFG-05 | 旧配置键兼容 | 旧 `config.<APP_ENV>.yaml`（非 shell env）含 `history_rounds/max_window_rounds/recent_user_msgs/recent_max_chars/summary_attach_*` 加载成功；业务不读取；`config_test.go` 受影响断言更新 |
| T-CFG-06 | `idle_postprocess_minutes` 非正值回退 | 新键=`0` 且旧键=`45` → 45；新键=`-1` 且旧键=`45` → 45；新键=`0`/`-1` 且无旧键 → 30；新键=`5` 且旧键=`45` → 5；均不 panic、不产生 NaN/负时长 |
| T-IDLE-01 | 首次入队 | 无 pending → 新建 `task_type=conversation_idle`、`meta={"conv_id":...}`（无 LastMsgID）、`ProcessAt≈now+idle` |
| T-IDLE-02 | debounce | 同 user+conv 再次聊天 → 仍 1 条 pending，`process_at` 后移、meta 更新，不新建；不同 conv 各自一条；**`PATCH ephemeral=true` 触发 debounce，`PATCH ephemeral=false` 不排任务/不新建** |
| T-IDLE-03 | `MarkDoneIfUnchanged` | 处理期间 `process_at` 被 debounce 更新 → 条件更新 RowsAffected=0、任务保持 pending，按新 `process_at` 重跑；未 debounce → 正常 done；已 done/failed/不同 id 不匹配 |
| T-IDLE-04 | 失败重试 | runner 返回 error → `ScheduleRetry` 推进 2 分钟、`retry_count` +1；最多 3 次后 `MarkFailed`（无痕再走转投） |
| T-IDLE-05 | 批处理与去重 | 同批重复 `user|conv` 只处理一条、其余标 done；坏 meta 标 done；每批 ≤20 |
| T-IDLE-06 | 后台任务关闭守卫 | 在 appinit 接线层断言：`OnChatEnd`/`NotifySessionEnd`/PATCH 回调在 `BackgroundTasksDisabled()` 时不调用调度（不入队）；实现需给 `CronRunnerConfig`/`CronRunner` 注入关闭标记（实现时同步 design §4.2.3 字段名），使直接调 `ScheduleConversationIdle` 也防御性返回、不写 `delayed_tasks`（单测断言 0 行） |

### 4.5 `profile_extract`（T-PROF）

| ID | 场景 | 关键断言 |
|---|---|---|
| T-PROF-01 | 输入过滤 | 只取 `role=user,status=1,is_internal=0,is_sub_agent=0` 且 `(created_at,id) > cursor`；忽略 assistant/tool/删除/隐藏/内部/子代理消息；同毫秒按 id 全序 |
| T-PROF-02 | 空批 | 无新消息 → 返回原 cursor、nil、不调 LLM、不触冷启动（mock 调用次数 0） |
| T-PROF-03 | 成功推进 | 处理完返回最后一条 user 坐标；下次再跑只取之后新消息；无 user 消息会话 `InitCursor` 返回空串 |
| T-PROF-04 | 解析/transport 失败 | JSON 解析失败（原 `return nil,nil`）、LLM/DB 错误返回非 nil error；consumer 返回原 cursor + error；不推进水位 |
| T-PROF-05 | 冷启动失败 | `TerminatedEarly`/空内容/解析失败返回 error（不再 nil）；成功时写入事实并推进；llmcost scenario `SubProfileColdStart` 且 `ConvID=TriggerConvID` |
| T-PROF-06 | `applyExtracted` 原子性/失败重试 | 单字段 `ReconcileFieldFacts` 失败 → `ReconcileFieldsAtomic` 单事务整体回滚（不出现部分字段已写）；重试同一批提取后成功字段 `evidence_count` 不重复 +1、pending 不被提前晋升；`CleanupOutdated` 失败仅日志、不返回 error |
| T-PROF-07 | legacy / quota | 旧画像 legacy 分支仍走 `extractNormal(legacy=true)`；quota 重试、`HasActive` 分支既有用例回归；正常场景 `SubProfileExtract` 带 `ConvID=TriggerConvID` |
| T-PROF-08 | 批量 InitCursors | 200 会话分块、每会话取最后一条同口径 user 消息坐标；无消息返回空串；query spy 确认非 N+1 |
| T-PROF-09 | repo 查询错误路径 | `ListUserMessagesAfterCoord` 报错（DropTable/回调注入）带语境返回 error；cursor JSON 损坏/时间解析失败返回 error 不静默从头重抽；同毫秒 `(created_at,id)` 严格大于边界 |
| T-PROF-10 | Runner 成功后 SaveSuccess 失败（pin at-least-once） | 注入 `SaveSuccess` 失败：返回 error、cursor 未推进；重试重新调用 LLM 并再次对账 → 同一事实 `evidence_count` 再 +1（显式断言该已知行为，不假装幂等）；第二次成功推进 cursor；记录为已知 at-least-once 风险 |

### 4.6 `event_assemble`（T-EVT）

| ID | 场景 | 关键断言 |
|---|---|---|
| T-EVT-01 | `updated_at` 语义 | `BatchUpdateConfirm`、`SetRating`、event_id 回写不改变 `updated_at`；内容 `Update`（主题/正文/facts）会推进 `updated_at` |
| T-EVT-02 | `ListChangedAfter` 基础 | 空 cursor（`t` 零值、`ids` 空）按 `(updated_at, id)` 返回全部；`ids=[]` 用 `updated_at >= t` 条件；`ids` 非空用 `updated_at > t OR (updated_at = t AND id NOT IN ?)`；排序/limit 正确；不串用户 |
| T-EVT-03 | `{t, ids}` 游标 | 同时间戳多行全部返回并记录 `ids`；游标推进后同时间戳迟到的新 ID 仍被查出（不丢）；下一批最大时间戳变化时旧 `ids` 被丢弃；无新行返回原 cursor |
| T-EVT-04 | 循环取空 | 积压 >limit 时 Run 内循环分批直到 `< limit`/空；一次任务处理完全部积压；中途某批失败返回初始 cursor + error（已处理批次可重放，at-least-once） |
| T-EVT-05 | InitCursor / InitCursors | 无记忆空串；有记忆取 `MAX(updated_at)+同刻 ID 集合`；模拟 MySQL `datetime(3)` 截断（纳秒截到毫秒）后边界不丢；批量 `GROUP BY user_id` + 同刻 ID 查询，无 N+1 |
| T-EVT-06 | 失败语义 | Assembler 硬错误或 `stats.Failed>0` → 返回 error，cursor 不推进，任务重试；`stats.Unparsed>0` → 记日志、继续推进；（mock 注入写库失败/无计划两种响应分别验证） |
| T-EVT-07 | 费用场景 | 触发 Run 内 `llmcost.WithScenario` 为 `CategoryPostChat` + `SubEventAssemble` + `ConvID=TriggerConvID`（mock LLM 记录 scenario 断言） |
| T-EVT-08 | 空批/删除记忆 | 无新记忆 no-op 不调 LLM；删除记忆不捕获（与现状一致），不报错 |
| T-EVT-09 | repo 错误路径 | `ListChangedAfter` DB 错误返回 error；cursor JSON 损坏/时间解析失败返回 error（不静默重放全部）；`ids` 中不存在的 ID 不报错 |

### 4.7 启动迁移 `MigratePostProcessingV1`（T-MIG）

| ID | 场景 | 关键断言 |
|---|---|---|
| T-MIG-01 | 空库 / 全新库 | Phase A/B 无数据、Phase C 写 marker `_migration/global/postprocess_v1`；返回 nil；重跑跳过 |
| T-MIG-02 | 旧 pending `session_end`（普通） | 转 `conversation_idle`、`meta={"conv_id":...}`、`process_at` 原样保留；profile cursor = 起点前一条同口径 user 坐标；event cursor 按最旧起点回写 |
| T-MIG-03 | 旧 pending `session_end`（无痕） | 转 `conversation_idle`、保留 `process_at`；不写 profile/event 水位；后续空闲到期走销毁 |
| T-MIG-04 | 旧 failed `session_end`（无痕） | 重新 `pending`、`process_at≈now`、`retry_count=0`、类型转换；重启后入销毁队列 |
| T-MIG-05 | 旧 failed `session_end`（普通） | 不转换、不补跑、状态保持 failed；Phase B 只按默认初始化该会话/用户 |
| T-MIG-06 | 旧任务缺锚点 | `LastMsgID` 缺失/消息不存在/无 `session_start_msg_id`：记日志不补跑，走 Phase B 默认水位 |
| T-MIG-07 | profile 起点前坐标边界 | 起点为会话第一条 user → profile cursor 空串；前一条 user 与后续同毫秒多行按 `(created_at,id)` tie-break 正确；前一条是 assistant 时取更早的 user 坐标 |
| T-MIG-08 | event 回写矩阵 | 无记忆用户 → `{旧起点, ids:[]}`；`latest.t < 旧起点` → 默认 `{latest.t, latest.ids}`；`latest.t >= 旧起点`（含 `==`）→ `{旧起点, ids:[]}`；同用户多个普通任务取最旧起点；无痕任务不参与；其他用户不受影响 |
| T-MIG-09 | Phase A tx 原子性 | 注入批次中途错误（写库/查询失败）→ 任务转换与 cursor 回写全部回滚；重跑仍匹配原 `session_end`；tx-aware 方法被使用（通过 tx 内查询/回滚断言） |
| T-MIG-10 | Phase A 分页与批量 | >1 页任务；`ORDER BY id ASC` 就地改类型不跳行/不重复；failed 会话 extra 批量取；`GetByIDsAnyStatusTx`/`ListRefsByIDsTx`/`PreviousUserMessageCoordsBeforeTx`/`InitCursorsTx`/`SaveSuccessTx` 均走事务；query spy 确认非逐任务查库 |
| T-MIG-11 | Phase B 范围与幂等 | 只初始化 `parent_id IS NULL` 非无痕会话（**包含 `is_deleted=true` 归档**）；跳过子会话与无痕；无 user 消息写空串行；Phase A 特殊 cursor 不被覆盖；已有行跳过；分批崩溃重跑补齐 |
| T-MIG-12 | Phase B 批量 | 多会话/多用户一次 `InitCursors`（profile 分块、event GROUP BY）；query spy 确认无 N+1 |
| T-MIG-13 | Phase C 幂等 | marker 写入前崩溃重跑 A/B 幂等；marker 后跳过；marker 行存 cursor 不影响消费 |
| T-MIG-14 | 备份恢复场景 | 恢复含旧 `session_end` 与已有部分 `postprocess_states` 的库：Phase A 对旧任务对应行覆盖 upsert，Phase B 保留其它已存在行 |
| T-MIG-15 | 启动顺序/后台开关（可测拆分） | `MigratePostProcessingV1` 返回 error 单测（注入失败，不涉 `os.Exit`）；`InitAgents` 返回 `*AgentBundle` 且本身不返回 error，抽可注入 migration func 的 helper（如 `runStartupMigration`）并在 appinit/agent 单测断言：error → `log.Fatalf` 分支（用可替换 fatal 钩子或仅测 error 返回，fatal 留给子进程/接线）、成功不触发；helper 位于 `go cronRunner.Start` 之前；`BackgroundTasksDisabled` 时仍迁移但不启 cron |
| T-MIG-16 | 旧任务类型无关 | 旧 `ephemeral_purge`、done/failed 其他类型任务不被修改；新 `conversation_idle` 已存在时不被重复转换 |
| T-MIG-17 | 分页扫描边界 / 异常任务 | `ListScopeRefsAfter` 为 Go 侧过滤无痕后不足 limit 继续翻页凑满批；`extra` JSON 解析失败记日志并按非无痕保守初始化；`ListIDsAfter` 按 id 游标分页 >1 页无重复/遗漏；**`ListRefsByIDs` 会话缺失或 `conv.UserID != task.UserID`：不转换该 `session_end` 任务、任务行各字段/状态原样保留、不写任何 `postprocess_states` 行、记日志**；query spy 验证批量与分页 |
| T-MIG-18 | repo 错误路径 | Phase A/B 任一批查询或写入失败返回 error（不写 marker、不静默跳过）；`ListScopeRefsAfter`/`ListRefsByIDs`/`ListByTypeAfter`/`ListIDsAfter`/`LatestValid` 等 DB 错误带语境返回；Phase C marker 写失败返回 error 下次重试 |
| T-MIG-19 | Phase A 空串 cursor 不被 Phase B 覆盖 | 起点为会话第一条 user → Phase A 写 profile cursor 空串行；随后 Phase B 必须识别该行已存在不覆盖为“最后一条 user”；再跑 profile consumer 从会话第一条 user 消息开始处理（不丢旧 session） |

### 4.8 无痕销毁 / Ephemeral（T-EPH）

| ID | 场景 | 关键断言 |
|---|---|---|
| T-EPH-01 | BeginDestroy 正常 | 复查通过：隐藏会话、清会话域水位、清内存向量、删本会话记忆、入队 `ephemeral_purge`（同 conv 去重）；重复调用幂等 |
| T-EPH-02 | BeginPurge `found=false` | PATCH 切回普通后再调 `BeginDestroy`：不隐藏/不删记忆/不清向量/不入队，返回 nil；`BeginPurge` 返回 `(nil,false,nil)` |
| T-EPH-03 | `FinishPurge` 清理水位 | 走 `RunPurge`/`FinishPurge`（不经过 BeginPurge）也会清会话域 `postprocess_states`；重复清理幂等；用户级水位保留 |
| T-EPH-04 | `RunPurge` 内存向量 | 直接 `RunPurge` 后，对应 conv 的内存向量为空（`DeleteByMetadata("conv_id", id)`），其他 conv 向量保留；DB 行/向量表/chunk 也清 |
| T-EPH-05 | 重试耗尽转投 | `conversation_idle` 对无痕失败 3 次 → `SchedulePurge` 入队；已切回普通不入队；cron `MarkFailed` 分支先 `IsEphemeral` |
| T-EPH-06 | PATCH 并发 | 文件 SQLite 并发：PATCH `ephemeral=false` 与 `BeginPurge` 竞争时，最终要么普通会话存活且水位保留、要么已销毁不再复活；`extraLock` 串行、条件更新 rows 检验 |
| T-EPH-07 | 普通删除 | 普通会话 `SoftDelete` 不改水位；Restore 后继续从原水位处理 |

### 4.9 `/usage` 与 API 兼容（T-API 单测部分）

| ID | 场景 | 关键断言 |
|---|---|---|
| T-API-01 | `LatestValid` helper | 合法 compaction 取最近 5 条内最新、through 物理存在（任意 status）；损坏行跳过；>5 条不找；无 compaction 返回未命中；与 history_loader 共用同一 helper |
| T-API-02 | `conversation_usage` 新口径 | 有合法 compaction：`windowStart` = through 消息 `created_at`，`window_cost`/`subagent_window_cost` 按新起点计算；**费用行 `CreatedAt == windowStart` 计入窗口**（`!row.CreatedAt.Before(windowStart)` 含等号）；`CreatedAt < windowStart` 不计；无 compaction：`windowStart` 零值（整会话成本）；损坏 compaction 忽略；响应字段集合不变（无 `window_start` 键）；`context_tokens` 逻辑不变 |
| T-API-03 | usage 接线 | 不加 `NewRouter` 必填校验（保持 `routeTestConfig()` 全 nil 可注册的既有约定）；`getConversationUsage` 显式接收 `compRepo`，直接单测真实/报错/损坏数据 repo 的窗口起点与错误日志；**`compRepo == nil` 时记日志并降级零起点（整会话成本），响应仍 200 不 panic**；`appinit/router.go` 接线传 `repos.Compaction`；同步更新旧调用点 `conversation_usage_test.go`、`conversations_coverage_test.go` 等为 6 参签名（新增 `compRepo`） |
| T-API-04 | 消息接口 | `getMessages`/`messages-v2` 结构不变；新消息 `extra` 不含 `window_size/session_start_msg_id`；旧消息含旧字段仍可返回/反序列化不报错 |
| T-API-05 | 路由 golden | `go test ./internal/controller -run TestRouteInventory` 通过；`routes.golden` 无变化（未增删路由） |
| T-API-06 | API 版本 | `go test ./internal/controller -run TestAPIVersionGate` 通过；`X-API-Version` 未 bump；`OnChatEnd` 签名改动不影响请求头校验与路由注册 |

---

## 5. L2 进程内接口级测试（T-L2）

使用 Gin `httptest` + 临时文件 SQLite + 脚本化 mock LLM，扩展既有 `chat_history_e2e_test.go` 的 `historyHarness`（它用 `gin.New()` 挂单 handler，不是 `NewRouter`）：增加 mount `POST /api/chat`、`POST /api/conversations/:id/compact`、`GET /api/conversations/:id/usage`、`PATCH /api/conversations/:id/ephemeral`、`GET /api/conversations/:id/messages` 的选项，并注入真实 `CronRunner` 回调/调度对象；断言「HTTP/SSE + mock 请求 + 落库 + `postprocess_states`」。

- 现有 `newHistoryHarness` 硬编码 `BackgroundTasksDisabled: true`，而 `agent.OrchestratorConfig.BackgroundTasksDisabled` 直接映射 `compactionDisabled`（`orchestrator.go:434`、`compaction.go:143,164,182`；且不拦 `recoverMainOverflow`），该 harness 又把 `threshold==0` 重映射为 100000（`agent.New` 本身不做此重映射）。为避免两个关闭语义混用：harness 增加独立字段（如 `CompactionDisabled *bool`/`ThresholdSet bool` 或显式 `AutoCompactionDisabled`），自动压缩用例设 `BackgroundTasksDisabled: false` + 可控阈值；`threshold_tokens<=0` 语义用例设 `BackgroundTasksDisabled: false` + 阈值 0/负值（不再被重映射）；关闭后台任务守卫走 appinit 层测试，不用该 harness 假扮。
- `BackgroundTasksDisabled` 守卫不在 controller 单测里假装构造 disabled router（`NewRouter` 不读该开关，守卫在 `appinit/agents.go` 的 `OnChatEnd` 与 `appinit/router.go` 的 `NotifySessionEnd` 闭包里）；守卫测试放 `appinit` 包，L2 的 T-L2-06 只断言 `chat` 产出的回调在 appinit 胶水层的真实行为，或注入一个记录回调验证 chat/PATCH 确实调用了它。

| ID | 场景 | 关键断言 |
|---|---|---|
| T-L2-01 | 无 compaction 长会话多轮/跨时间断档聊天 | `POST /api/chat` 200 SSE 含 `meta`/`message`/`done`；mock 收到的历史 = 全部正常消息（不被轮数/30 分钟截断）；当前 user XML 无 `<recent>`/`<summaries>`；新 user `extra` 无 `window_size/session_start_msg_id`；`envelope_v`/资源区正常 |
| T-L2-02 | 有 compaction 聊天 | mock 历史为 `<conversation-checkpoint>` + through 后消息；当前 user 不注入旧摘要；不读 `ConversationSummary`（query spy 或 DropTable 后仍成功）；plan notice 仍能生效（最近 user XML 查询） |
| T-L2-03 | 自动/手动压缩后下一轮 | `POST /api/conversations/:id/compact` 200（非 `nothing_to_compact`），新增 compaction 行；下一轮聊天走 checkpoint；压缩后 user extra 不写旧窗口字段 |
| T-L2-04 | Overflow 接口级 | 无检查点/有检查点两种：首次 Chat 返回 overflow `StatusError` → `ChatSync` 摘要 → 重载 checkpoint → 重试 Chat 成功（200 SSE 无 error）；本轮 resource_extra 延迟到下一轮 system prompt；`threshold_tokens<=0` 时同样恢复 |
| T-L2-05 | 聊天后空闲任务入队 | 一次 chat 后 DB 有 1 条 `conversation_idle` pending，meta `conv_id` 正确、无 LastMsgID；再次 chat（不等待）process_at 后移、任务仍 1 条；`idle_postprocess_minutes` 配置 1 时差为约 60s |
| T-L2-06 | 回调/关闭守卫 | L2 harness 注入记录回调，断言 chat 结束与 PATCH ephemeral 各自触发 `ScheduleConversationIdle(userID, convID)` 一次（debounce 后仍 1 条任务）；`BackgroundTasksDisabled` 的 wiring 守卫单测放 `appinit`（断言 `OnChatEnd`/`NotifySessionEnd` 不调调度、DB 0 任务） |
| T-L2-07 | PATCH ephemeral 切换 | `PATCH /api/conversations/:id/ephemeral` 传 `{"ephemeral":true}` → 入队/重置 `conversation_idle`；传 false 恢复普通；响应结构不变；与 `BeginPurge` 并发/已删除状态返回合理错误且不复活 |
| T-L2-08 | `/usage` 响应 | 响应键集合与客户端结构一致；有/无 compaction 的 window_cost 数值按新起点计算；与 L1 T-API-02 同口径 |
| T-L2-09 | 消息接口兼容 | `GET /api/conversations/:id/messages` 与 `messages-v2` 返回结构不变；旧消息 extra 保留旧字段、新消息无窗口字段 |
| T-L2-10 | 软删会话 / 空历史首条 | 现有契约已核对：`FindByID`/`requireConversationOwner`/`chat.go` 均不按 `is_deleted` 拦截，因此软删会话显式 id 聊天仍按当前行为 **200 SSE 正常返回并落库**、并触发 `conversation_idle` 入队（本功能不改此语义，测试钉住该行为，避免未来无意混入“拒绝软删”改动）；新会话空历史首条 chat：200 SSE 含 `meta`/`message`/`done`，落库 user+assistant 各 1 条，当前 user XML 无 `<recent>`/`<summaries>`，新 user `extra` 无窗口字段 |

> L2 用例统一前缀 `TestContextCompaction...` / `TestPostProcess...` 方便定向运行；不引入真实等待（空闲后处理通过直接调用 cron 处理函数 + 种 `process_at` 过去）。

---

## 6. L3 隔离实例短时延验收（真实二进制 + 脚本化 LLM）

新增/扩展脚本 `server/scripts/api-test-context-compaction.sh`（或在已有 api-test 脚本上扩展，沿用 `XHAN_CONF_DIR` 临时配置模式，禁止 `APP_ENV=local` 碰 prod 本地 SQLite）：

### 6.1 环境

参考现有 `server/scripts/api-test-history-fallback.sh`（同样模式）：新增 `server/scripts/api-test-context-compaction.sh`，`XHAN_CONF_DIR` 临时配置 + 临时 SQLite + 本地脚本化 mock。**不能只复制 base config**，临时 `config.ctxsmoke.yaml` 必须显式覆盖：

- `db.driver: sqlite`、`db.database: /tmp/xhan-ctx-smoke-$$/xhan_helper.db`（base 是 mysql，`XHAN_LOCAL_DATA_ROOT` 只对 sqlite 生效）；
- `server.port` 独立端口（如 `18086`）、`server.registration_enabled: true`、`server.allowed_users` 覆盖为测试用户或 export `ALLOWED_USER`（否则 register 403）；
- `server.disable_background_tasks: false`（需要 cron ticker；迁移在禁后台时单独测一份配置）；
- `chat.idle_postprocess_minutes: 1`（短时延验证）；
- `llm` / `llm_bg`（含 `strong_model` 请求）`base_url` 指向本地 mock，占位 `api_key`（避免打真实外网）；`embedding.base_url`/`api_key` 指向 mock；`llm.api_key`/`llm_bg.api_key`/`embedding.api_key` 用占位值（不 source `.env`）；`compaction` 阈值按需调低，`storage.image_dir` 指临时目录。
- `XHAN_*` 环境变量可覆盖 `base_url`/`model`（沿用 `api-test-history-fallback.sh` 的 `XHAN_LLM_BASE_URL`/`XHAN_EMBEDDING_BASE_URL` 等）。
- **mock 必须覆盖所有实际会调用的端点与形状**：
  - `POST .../chat/completions` `stream:true`：DeepSeek 兼容流式 SSE（`text_delta` 可解析、`finish_reason:stop`、`usage`、`[DONE]`）；
  - `POST .../chat/completions` `stream:false`（手动/overflow 摘要，以及 **profile 冷启动 MiniReAct / event_assemble 的 `ChatSync` 工具调用**）：按请求最后一条消息/工具定义区分返回 7 段摘要 JSON、profile 提取 JSON（含 `facts`/空更新）、event 装配 JSON（含 `assignments` 等）；profile 冷启动走强模型时 `llm.strong_model` 也走同一 mock 并记录请求体；
  - `POST /api/v3/embeddings/multimodal`：`{"data":{"embedding":[...固定向量...]}}`。
  - mock 记录全部请求 JSONL（path/stream/body），供断言；本地脚本化 mock 不依赖外网/真实 key。
- **自动化脚本覆盖**：T-SMOKE-01..06、08、09（限手动压缩，避免自动压缩后台并发）、10、11 + 基本无痕切换（T-SMOKE-07 轮询 `ephemeral_purge`）。
- **手动/慢速验收（可选）**：真实等待 `idle_postprocess_minutes: 1` 约 60s 后触发（无需改 `process_at`）；自动压缩后台触发；真实 key 的 L4 聊天 smoke 不在本脚本内。不把慢速/真实 LLM 步骤混进 `make ci`。

### 6.2 步骤

| ID | 步骤 | 期望 |
|---|---|---|
| T-SMOKE-01 | 启动服务（首次启动执行迁移 Phase A/B/C），查 `postprocess_states` | marker 行存在；为空库时无其它行（或按种子） |
| T-SMOKE-02 | 发一条普通聊天（mock 流式），查 `delayed_tasks` | 1 条 `conversation_idle`，meta 仅 `conv_id`，`process_at ≈ now + 1m`；消息 `extra` 无 `window_size/session_start_msg_id` |
| T-SMOKE-03 | 立即再发一条（debounce） | 仍 1 条任务，`process_at` 后移；任务仍 pending |
| T-SMOKE-04 | 不等 1 分钟，直接用 `sqlite3` 把任务 `process_at` 设为过去；等一个 cron tick（≤30s） | 任务 done；`postprocess_states` 出现 `profile_extract`（conversation）与 `event_assemble`（user）水位；无重复处理；日志无 panic 与 error 级任务失败（不断言未定义前缀文案；若实现的日志前缀在代码中固化，可断言该前缀无 error） |
| T-SMOKE-05 | 再发一条新消息后重复触发（或等 1 分钟） | 只处理新增 user 消息/新增记忆；已有水位之前的旧消息不重复抽取（查 `evidence_count`/profile facts 行数稳定） |
| T-SMOKE-06 | 停服重启 | 迁移因 marker 跳过；水位保留；再触发空闲后不重复处理旧内容 |
| T-SMOKE-07 | 无痕会话：新建会话 → `PATCH ephemeral=true` → chat → 缩短 `process_at` 触发空闲 | 首次 tick 只做 Stage A（隐藏会话 + 入队 `ephemeral_purge`）；**轮询 `delayed_tasks` 等 `ephemeral_purge` done（可能再等一个 30s tick）**，再断言 `messages` 物理删除、记忆/向量清理、无 `postprocess_states` 会话域行；用户级 event 水位保留 |
| T-SMOKE-08 | 旧数据迁移：停服向临时 SQLite 种旧 pending `session_end`（普通+无痕）、旧 failed 无痕 `session_end`、旧 session/窗口消息、旧 `conversation_summaries`、旧 compaction → 重启 | 旧任务转 `conversation_idle`；无痕 failed 重新入队销毁；profile/event cursor 按旧 session 起点补跑；旧 summary 不被注入；消息加载符合新规则；二次重启幂等 |
| T-SMOKE-09 | 压缩链路：先种一条记忆/事件资源；长会话触发自动压缩（临时降低 `compaction.threshold_tokens`）或调用手动压缩接口 | 生成 compaction 行；后续聊天走 checkpoint；**压缩前先种记忆/事件后断言下一轮 mock 收到的 system prompt 含该资源条目或 `resource_extra` 非空可解析**；`/usage` window_cost 按 through 时间计算且响应键不变 |
| T-SMOKE-10 | 关闭后台任务开关重启：chat + PATCH ephemeral | `delayed_tasks` 无新任务；迁移仍执行（若首次）；重启无报错 |
| T-SMOKE-11 | 配置兼容：临时配置只写旧 `session_gap_minutes: 45`，启动 | 日志有一次 deprecated 回退提示，生效空闲时长约 45 分钟（或断言任务 `process_at` 差约 45m）；默认配置（base 已删旧键、无新键）启动无 deprecated 日志 |

> 说明：`T-SMOKE-02` 验证 1 分钟配置真实生效；`T-SMOKE-04` 用改 `process_at` 避免每次等满 1 分钟；若要求严格按配置等 1 分钟，可跑一次慢速验收（可选，不算常规门禁）。
>
> 既有脚本处理：`server/scripts/api-test-history-fallback.sh` 对 `<recent>`/`<summaries>`/`window_size`/`session_start_msg_id`/旧摘要兜底的断言在本功能下会整体变红。本轮必须二选一：
> - **T-LEGACY-01**：更新该脚本（删除旧窗口/旧摘要断言，保留并扩展 checkpoint/手动压缩/overflow 断言）；或
> - 退役该脚本，由新 `api-test-context-compaction.sh` 覆盖其仍有价值的 compaction 场景，并在交付说明中注明。
> 两种做法都不允许放任其失败或将就跳过。
> **T-LEGACY-01 处理结果**：本实现选择**退役** `server/scripts/api-test-history-fallback.sh`，由新增 `server/scripts/api-test-context-compaction.sh` 覆盖 compaction/checkpoint 等场景。

---

## 7. L4 MySQL 兼容验证（DSN 可用时）

- 统一通过 `XHAN_MYSQL_TEST_DSN` 在 dev MySQL 测试库运行（不与旧 `QUOTA_MYSQL_DSN` 混用），未设置则 skip 并记「未验 + 原因」。
- 必验点：
  1. `postprocess_states` AutoMigrate 字段类型/主键/`LastError` 512 截断在 MySQL 严格模式下写库成功；
  2. `UserMemory.UpdatedAt` 为 `datetime(3)`：`ListChangedAfter` 同毫秒多行 + `ids` 排除 + 迟到新 ID 不丢；
  3. `ids=[]` 走 `updated_at >= ?`、`ids` 非空走 `NOT IN` 的 SQL 在 MySQL 下结果正确（与 SQLite 对照）；
  4. 迁移 Phase A/B 在 >1 页数据上的分页与批量查询、事务回滚、二次启动幂等；
  5. 多连接条件更新 `MarkDoneIfUnchanged` 与 `BeginPurge`/PATCH 串行（`extraLock` + 行锁）无竞态；
  6. `GetByIDsAnyStatusTx` 取软删 through 行仍有效；
  7. 大表 `ListScopeRefsAfter`/`ListByTypeAfter` 分页无 N+1（query 数或耗时观察）。
- 清理测试数据；不写 prod、不部署。

### 7.1 执行结果（2026-12-23，本地 dev MySQL `xhan_helper_test`）

- 环境：本机 MySQL 9.6（`xhan_helper_test`，`XHAN_MYSQL_TEST_DSN='xhan:<pwd>@tcp(127.0.0.1:3306)/xhan_helper_test?charset=utf8mb4&parseTime=true&loc=Local'`）；测试只创建唯一前缀 `l4pp*` / `l4pt_*` 行并全部清理，不碰线上服务器/线上库。
- 新增门控测试（未设置 `XHAN_MYSQL_TEST_DSN` 时 `t.Skip`，`make ci` 不依赖外部 MySQL）：
  - `server/internal/service/postprocess_mysql_l4_test.go`：
    - `TestL4MySQL_PostProcessStateStrictWriteAndTruncate`：`postprocess_states` AutoMigrate 建表列型（`last_error varchar(512)`、`last_run_at/updated_at datetime(3)`）、严格模式下 600 中文字符错误截断 512 rune 写库成功、成功推进/失败保留 cursor；
    - `TestL4MySQL_UserMemoryCursorDatetime3AndRank`：`updated_at datetime(3)` 同毫秒多行、`ids=[]` 走 `>=`、`ids` 非空走 `NOT IN`（迟到同毫秒新 ID 不丢 + 排序）、`RANK()` 取 `MAX(updated_at)` 同刻全部 ID；
    - `TestL4MySQL_DelayedTaskConditionalUpdatesConcurrent`：多连接并发 `ScheduleRetryIfUnchanged` 仅 1 个命中旧 `process_at`；debounce 后 `ScheduleRetryIfUnchanged` / `MarkFailedIfUnchanged` 不覆写新 `process_at`/不改状态；`MarkDoneIfUnchanged` 条件完成；
    - `TestL4MySQL_ConversationBeginPurgeAndPatchSerial`：`BeginPurge` 隐藏会话/软删消息/清会话域水位、PATCH false 在隐藏后 `ErrRecordNotFound`、`PurgeMessageBatch` 先删消息再 `FinishPurge` 满足 MySQL FK 且 `FinishPurge` 幂等；两个 repo 实例并发 `BeginPurge` vs `UpdateEphemeral(false)` 靠行锁事务复查保持一致；
    - `TestL4MySQL_GetByIDsAnyStatusAndWindowQueries`：`GetByIDsAnyStatusTx` 取软删消息；`LatestUserMessageCoords` 同毫秒按 `id DESC`、`PreviousUserMessageCoordsBefore` 同毫秒按 `(created_at,id)` 严格更早；
    - `TestL4MySQL_PaginationQueryCountAndBatchUpsert`：`ListByTypeAfter` 游标分页每页 1 条查询、`ListScopeRefsAfter` 单页 1 条查询（`gorm:query`/`gorm:row` 计数，无 N+1）、`SaveSuccessBatch` 二次运行幂等 + 事务回滚不留行。
  - `server/internal/agent/postprocess_mysql_l4_test.go`：
    - `TestL4MySQL_MigratePostProcessingV1Idempotent`：dev 库 `postprocess_states` 为空时快照旧 pending/failed `session_end` 任务 → 运行完整 `MigratePostProcessingV1` Phase A/B/C（实际 profile/event consumer 初始化水位；校验 marker、profile/event 水位行数与用户数）→ 二次启动幂等（行数不变）→ 恢复旧任务原字段并清空 `postprocess_states`。
- 复跑结果：`go test ./internal/service -run TestL4MySQL_ -count=1` 6 项全 PASS；`go test ./internal/agent -run TestL4MySQL_ -count=1` PASS。
- 清理核对：`l4pp*`/`l4pt_*` 行数为 0；`postprocess_states` 为 0 行（空表保留，符合新 schema）；旧 `session_end` pending 任务字段与测试前完全一致（任务数仍为 1）。

---

## 8. 通过标准与命令

- L1 全绿：新增/改动核心逻辑覆盖率 ≥90%；`make ci` 总覆盖率 ≥ `COVER_MIN`；`gofmt -l` 干净。
- L2 全绿：接口级用例覆盖上述 T-L2 全部场景，SSE/落库/水位断言生效。
- L3：脚本通过（PASS/FAIL 汇总 + DB 证据）；短时延验收通过；临时进程/文件清理。
- L4：DSN 可用则通过；否则明确记录未验原因。
- 不碰 prod 本地 SQLite；不部署、不提交；`AGENTS.md` 不在功能分支改（release 收口另做）。
- 常用命令（`server/` 下）：
  ```bash
  make ci
  TZ=UTC PATH="$(go env GOROOT)/bin:$PATH" go test ./internal/service ./internal/agent ./internal/controller ./internal/config -count=1 -coverprofile=data/coverage-subset.out
  go tool cover -func=data/coverage-subset.out | rg 'postprocess|history_loader|compaction|profile_worker|event_worker|cron_runner|ephemeral_destroyer|conversation_usage|conversations.go|config.go'
  TZ=UTC PATH="$(go env GOROOT)/bin:$PATH" go test ./internal/agent -run 'Test(PostProcess|Migrate|ConversationIdle|ProfileExtract|ProfileWorker|EventAssemble|EventAssembler|EventWorker|LoadHistory|History|RecoverMainOverflow|ContextCompaction)' -count=1 -v
  go test ./internal/controller -run 'TestContextCompaction|TestPostProcess|TestRouteInventory|TestAPIVersionGate|TestGetConversationUsage' -count=1 -v
  bash scripts/api-test-context-compaction.sh
  ```
  - `data/coverage-subset.out` 独立文件名，避免覆盖 `make ci` 的全量 `data/coverage.out`；最终覆盖率以 `make ci` 全量 profile 为准。
  - 新测试函数命名尽量统一新前缀（如 `TestContextCompaction*` / `TestPostProcess*` / `TestMigratePostProcessing*`），同时保留/适配既有 `TestLoadHistory_*`、`TestProfileWorker_*`、`TestEventWorker_*` 名称并在上面正则中包含；定向跑不到旧名时以 `-run` 实际测试名核对。

## 9. 测试风险与待确认

- **短时延**：手动验收用 `idle_postprocess_minutes: 1` + 直接改 `process_at` 触发，不引入秒级配置；如果要求 10 秒级真实等待，需要把配置改为小数分钟（额外实现改动），本计划不默认包含。
- **MySQL 环境**：若提交前无可用 dev MySQL DSN，L4 记为未验 + 原因，仅以 SQLite 单测 + code review 覆盖 SQL 方言风险。
- 改动涉及的既有测试同步清理/改写（不能只新增）：
  - 删除或改写（**以 `go build ./... && go test ./...` 的编译错误为准补全，下面为已知命中面**）：`post_chat_group_test.go`（旧 `PostChatWorkerGroup`/`SessionSnapshot`）、`post_chat_chain_test.go`、`summary_attach_test.go`/`summary_worker_behavior_test.go`（旧摘要注入与 `SummaryWorker` 断言）、`cron_session_end_test.go` 与 `cron_extra_test.go`（`NotifySessionEnd`/`sessionGapMinutes`/`ProcessSessionEndTasks` 改为 `conversation_idle`/`idleMinutes`/`MarkDoneIfUnchanged`）、`chat_history_e2e_test.go`（旧 `SummaryRepo`/`SessionGapMinutes`/`<recent>`/`<summaries>`/`window_size` 断言改为新规则）、`orchestrator_coverage_test.go`（`prepareUserMsg` 窗口断言删掉）、`orchestrator_history_fallback_test.go`（`<recent>`/旧摘要 `<summaries>` 兜底改为不注入/不回读）、`history_loader_test.go`（`WindowRounds`/`AllNormal`/`SkipHistory` 用例改写）、`compaction_flow_test.go`/`compaction_history_level_test.go`/`compaction_normalize_test.go`（`HistoryLoadInput` 与旧 `SkipHistory` 守卫断言更新）、`annotation_origin_test.go`、`context_cache_layout_test.go`、`misc_extra_test.go`、`orchestrator_event_zone_test.go`、`orchestrator_helpers_test.go`、`orchestrator_streaming_test.go`、`orchestrator_test.go`、`sticky_resource_zone_test.go`、`conversations_coverage_test.go`、`conversation_usage_test.go`（`getConversationUsage` 旧签名）、`conversation_ephemeral_test.go`（三参回调、`gotMsg==""` 断言改为两参 `ScheduleConversationIdle`）。
  - 保留并回归：资源区/缓存布局/压缩阈值/`/usage`/路由等既有不相关断言不得削弱；旧消息 `extra` 含窗口字段的反序列化/输出兼容用例保留。
  - 既有脚本 `server/scripts/api-test-history-fallback.sh` 大量断言 `<recent>`/`<summaries>`/旧 `window_size/session_start_msg_id` 与旧摘要兜底，本次会整体变红：必须同步更新（删除旧窗口/旧摘要断言，保留并扩展 checkpoint/compaction 断言）或退役并由新脚本覆盖，列入验收（T-LEGACY-01）。
- **并发测试**：SQLite 并发能力不等价 MySQL；`T-EPH-06`/`T-RUN-05` 用文件库 + 多连接，MySQL L4 再补一次真锁验证。

- **覆盖豁免（测试计划 §2 允许的不可达防御分支）**：
  - `service/message_repo.go::EncodeMessageCursor` 71.4% 与 `agent/event_worker.go::encodeEventCursor` 77.8%：唯一未覆盖块是 `json.Marshal` 错误分支（输入仅 string/[]string，不可达）；保留显式错误处理避免静默吞错，记豁免。
  - `agent/profile_worker.go::RunStartupMigration` 63.9%：存量启动迁移函数（本次仅改 `applyExtracted` 错误日志分支），不在本次核心改动清单。
- **有意保留的异常旧任务**：Phase A 对 `task_meta` 损坏/缺 `conv_id` 的旧 `session_end` 仅记日志跳过且保持原样（由 `TestMigratePostProcessingV1_BadMetaAndCorruptAnchors` 锁定），属有意避免静默丢弃异常任务，记入风险。

---

## 10. 最终验证记录（2026-12-23，基于 `6bde4f9c`）

- L1/L2：`cd server && make ci`（`go build ./...` + `go vet ./...` + 全量 `go test ./... -count=1 -coverprofile=data/coverage.out`）全绿；总覆盖率 **87.08%**（23337/26798，阈值 80%）。
- 核心改动覆盖：`go tool cover -func=data/coverage.out` 核对关键新增/改动函数（`processConversationIdleTasks` / `BeginPurge` / `FinishPurge` / `PurgeMessageBatch` / `BeginDestroy` / `purgeMemories` / `extractNormal` / `parseExtractedFacts` / `InitCursor` / `InitCursors` / `reloadWorkerHistory` / `estimateEffectiveHistoryTokens` 等 100%，`buildExtractionXML` 96.6%、`LatestValid` 95.2%、`enqueuePurge` 92.3%、`RunPurge` 90.5%、`retryOnSQLiteBusy` 91.7%）；相对 `main` 改动块覆盖率 **92.5%**（1127/1218）；不可达 Marshal 错误分支按 §9 豁免。
- L3：`cd server && bash scripts/api-test-context-compaction.sh` 通过，**PASS=63 FAIL=0**（最终复跑；修复前连续两次同结果）；临时配置/二进制/SQLite/mock/日志已清理，未触碰 prod 本地 SQLite。
- L4 MySQL：**通过**（2026-12-23 补验，本地 dev MySQL `xhan_helper_test`，见 §7.1 与下文补验记录）；测试行已清理，旧任务快照恢复，未改线上/服务器。
- 提交策略：`89f0cb31` 实现；`6bde4f9c` review 修复（reviewer 复审 `VERDICT: PASS`）；本记录随第 3 次测试通过提交。

---

## 11. L4 补验记录（2026-12-23）

- 触发：用户指出本地已有 MySQL（dev 配置 `xhan_helper_test`）应完成 L4，不应记未验。
- 新增测试文件：`server/internal/service/postprocess_mysql_l4_test.go`（6 项）、`server/internal/agent/postprocess_mysql_l4_test.go`（1 项），均由 `XHAN_MYSQL_TEST_DSN` 门控，未设置时 skip，不影响 `make ci`。
- 结果：service 6/6 PASS、agent 1/1 PASS（本地 MySQL 9.6 / `xhan_helper_test`）；`make ci` 仍全绿（87.08%）；L3 `PASS=63 FAIL=0`。
- 数据清理：唯一前缀测试行全部删除；`postprocess_states` 清空（保留 AutoMigrate 新建空表）；旧 pending `session_end` 任务已恢复原 `task_type/task_meta/status/retry_count/process_at`。
- 安全边界：只连接本机 dev 库 `xhan_helper_test`；未触碰线上服务/线上库/远端部署。
