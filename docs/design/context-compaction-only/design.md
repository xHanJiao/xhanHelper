# 去时间窗口、只留压缩检查点与通用后处理水位 — 设计方案

> 日期：2026-12-23 · 状态：设计评审中（已合并两轮 review 意见） · 范围：后端上下文加载/后处理重构，不含 UI 与历史回溯能力

## 1. 目标

当前上下文相关的概念有三套并存：

1. **时间窗口**：`chat.history_rounds / max_window_rounds / session_gap_minutes`，`computeWindowSize` 按轮数扩张/折半、按 30 分钟断档重置；
2. **session**：user 消息 `extra.session_start_msg_id / window_size`，并借此驱动 `session_end` 延迟后处理；
3. **compaction 检查点**：`conversation_compactions`（`through_msg_id / keep_from_msg_id / summary / resource_extra`），有检查点时 loader 完全忽略时间窗口。

三套概念混杂：上下文边界一套、后处理边界又一套、旧摘要 fallback 再一套，后处理每加一项就多一个专用字段/锚点。本设计把它收敛为：

- **历史加载只有一条规则**：最新合法 compaction 检查点 + 检查点之后全部正常消息；没有检查点时 = 会话全部正常消息。
- **删除时间窗口与 session 概念**：不再计算/写入/读取 `window_size`、`session_start_msg_id`、`SkipHistory`、`<recent>`、旧 `<summaries>` 注入。
- **后处理保留，但改为“会话空闲任务 + 通用水位表 + consumer 注册表”**：`DelayedTask` 负责什么时候跑/防抖/重试，`postprocess_states` 副表负责每个后处理跑到哪，新增后处理不再加表/加字段/改 cron 分发。
- **无痕会话销毁仍由同一个会话空闲任务触发**（不纳入水位 consumer，特殊分支直接销毁，且销毁入口在事务内二次确认无痕标记防竞态）。

非目标（明确不做）：
- 不删除旧表/旧列、不做物理数据清洗（`conversation_summaries`、旧 message extra 字段保留但不读）。
- 不改 compaction 摘要 prompt、阈值、手动压缩/overflow/worker 续跑接口。
- 不改 `profile_consolidate` 每周整合、`ephemeral_purge` 任务流程（仅 `ConversationRepo.FinishPurge` 补幂等清理水位、`RunPurge` 补内存向量清理）、图片描述/索引、归档、向量逐出等独立后台任务。
- 不改 API 路由；不 bump `X-API-Version`。
- 不做历史回溯/分支类功能。

## 2. 现状与必须处理的问题

| 现状 | 位置 | 本设计处理 |
|---|---|---|
| 时间窗口扩张/断档判定、`<recent>` 注入 | `controller/chat.go::computeWindowSize`；`chat.go:309-318`；`agent/orchestrator_context.go:208-214` | 删除窗口计算与 `<recent>`/`<summaries>` 注入 |
| `WindowResult` 承载 size/session/prev XML | `agent/orchestrator.go:35-47` | **整块删除**（见下：prev XML 字段无生产读取方） |
| 死字段 `PrevUserXML/PrevEventXML/PreviousUserXMLContext/PrevZonePackets` | `agent/orchestrator.go:42-46,74-77,475-479` | 无生产读取方，随窗口一并删除；plan notice 单独查最近 user 消息 XML |
| 历史加载依赖窗口与 `SkipHistory` | `agent/history_loader.go`（`HistoryLoadInput`、`loadFallbackHistory`）；`agent/subagent.go:390` 也传 `AllNormal` | 无 compaction 时直接加载全部 `status=1` 可渲染消息；调用方统一为 `HistoryLoadInput{ConvID}` |
| overflow 恢复对 `SkipHistory` 的豁免 | `agent/compaction_flow.go:102-107` | 去掉该守卫；并明确本轮中途新 checkpoint 的 resource_extra 下一轮才进 system prompt（见 4.1） |
| 每条 user 消息写 `window_size/session_start_msg_id` | `agent/msg_extra.go`；`orchestrator_context.go::prepareUserMsg` | 停止写入/读取；旧字段留在 struct/旧 JSON 中仅兼容 |
| 旧摘要仍会注入主上下文 | `orchestrator_context.go::buildStickyResourceXML/buildSummaryPackets`；`buildUserMessage` 的 `GetLatest` fallback | 主上下文彻底不再注入 `ConversationSummary`；表/只读接口保留；相关字段/函数一并退役（见 §4.6） |
| `usage` 窗口起点依赖 `session_start_msg_id` | `controller/conversation_usage.go:50-60` | 改用最新合法 compaction 的 through 消息时间为内部 `windowStart`；无检查点则零值（整会话成本）；响应键不变 |
| `session_end` 任务按 `last_msg_id → session_start_msg_id` 取消息区间 | `agent/post_chat_group.go`；`agent/cron_runner.go:228-320,579-635` | 任务改名为 `conversation_idle`，meta 仅 `conv_id`；改为水位 consumer 驱动 |
| `EventWorker` 以 session 首条消息时间为 since | `agent/event_worker.go:40-66` | 改为用户级记忆内容变更水位（`{t, ids}` 精确游标，见 4.2.5） |
| `ProfileWorker` 吃 `SessionSnapshot` | `agent/profile_worker.go` | 改为读取本会话水位之后的原始 user 消息（保留 `is_internal=0` 口径） |
| `ProfileWorker` 解析失败返回 nil；`applyExtracted` 写库失败只打日志 | `profile_worker.go:242-252,301-305,390-437` | 解析/写库失败改为返回 error，不推进水位 |
| `EventAssembler` `stats.Failed>0` 仍返回 nil | `event_assembler.go:129-133,405-409,...` | `Failed>0` 返回 error 不推进；`Unparsed` 明确为 best-effort 跳过并推进（见 4.2.5） |
| `BatchUpdateConfirm` 刷新 `updated_at` 造成事件输入噪声 | `service/user_memory_repo.go:191-202` | 非内容更新改用 `UpdateColumns`，保持 `UpdatedAt` = 内容变更时间 |
| `cron_runner` ProcessAt 检查与 MarkDone 之间 TOCTOU | `cron_runner.go:624-632` | `MarkDoneIfUnchanged` 条件更新（带 process_at 条件）消除窗口 |
| 无痕销毁借 `session_end` 触发 | `post_chat_group.go` 开头；`controller/conversations.go:409-445` PATCH ephemeral；`controller/router.go:60-62,150` | 改为 `conversation_idle` 到期分支直接调 `EphemeralDestroyer`；`BeginPurge` 事务内二次确认 ephemeral；保留后台任务开关守卫 |
| 旧 pending/failed `session_end` 任务 | `delayed_tasks`；`cron_runner.go:615-617` | 启动迁移事务内转换 pending（及无痕 failed），保 `process_at`/销毁 |

## 3. 概念收敛

| 旧概念 | 新定位 |
|---|---|
| 时间窗口（`history_rounds`/`max_window_rounds`/`session_gap_minutes` 的上下文含义） | 删除。历史边界只由 compaction 检查点决定 |
| session / `session_start_msg_id` / `window_size` | 删除。消息不再携带会话分组锚点 |
| compaction 检查点 | 唯一历史边界：checkpoint + through 之后全部 `status=1` 可渲染消息；无检查点 = 全部正常消息 |
| `session_end` 延迟任务 | `conversation_idle`：每会话一个 30 分钟空闲防抖任务（有新消息重置 `process_at`），驱动后处理与无痕销毁 |
| 后处理私有水位（无） | `postprocess_states` 副表：`(consumer, scope_type, scope_id) → cursor`；成功才前进，失败保水位 |
| `ConversationSummary` | 遗留只读数据：不再生成、不再注入主上下文；表与历史读取接口保留 |

术语约定：后续文档里的 “context window” 只指模型 token 上下文上限；历史加载不再使用“窗口/轮数/gap”说法。

## 4. 详细设计

### 4.1 历史加载（唯一检查点规则）

`LoadHistory(ctx, HistoryLoadInput{ConvID})`：

1. 若存在合法 compaction（沿用现有规则：最近 5 条中 `ThroughMsgID` 对应消息物理存在；保留现有 loader 细节），返回 `<conversation-checkpoint>`（summary + `resource_extra` 资源快照 + `keep_from..through` 尾段渲染） + `through` 之后全部 `status=1` 可渲染消息；
2. 否则返回该会话全部 `status=1` 可渲染消息（`ListRenderableMessages`，按 `(created_at, id)` 全序），不再按轮数/时间截断；
3. 删除 `HistoryLoadInput.WindowRounds / SkipHistory / AllNormal` 与 `loadFallbackHistory` 的窗口分支；worker 续跑与主循环共用同一规则（`agent/subagent.go:390` 改 `HistoryLoadInput{ConvID}`）。

调用侧调整：
- `controller/chat.go`：删除 `computeWindowSize`、`containsPlanNotice` 改为直接查最近一条 user 消息的 `XMLContext`（逻辑不变）；不再为了资源区增量/事件粘滞取 prev XML（见下）。
- `WindowResult` 整块删除；`RunRequest` 同步删掉 `Window`、`PreviousUserXMLContext`、`PrevZonePackets`、`PrevUserXML/PrevEventXML` 链条。资源区增量实际走 checkpoint `resource_extra` + `ListRenderableExtras`（`agent/resource_inject.go:220-240`），不依赖上一条 user XML；`plan notice` 独立用最近 user 消息 XML。
- `prepareUserMsg`：仅保留 `mkUserMsg`（含 `SetImageIDs`，`orchestrator_context.go:460`）；删除 `SetWindowSize/SetSessionStart` 写入（`buildUserMessage` 里的 `SetEnvelopeV` 不动，`:253`）。
- `buildUserMessage`：删除 `<recent>` 与 `GetLatest` summary fallback；保留 `resource_inject`、profile/events 资源区逻辑；`buildStickyResourceXML`（`orchestrator_context.go:173`）无生产调用方，整函数删除并连带只被它使用的 `buildProfilePackets`；`buildSummaryPackets`/`dedupSummaries`/`getOrEmbedSummary` 及 `Orchestrator.summaryRepo/summaryAttach*` 字段随之删除（`behavior` 只由 `get_summary`/检索源保留只读）。
- 死代码/死配置清理：`ReduceRecentRounds` 与 `FlattenRound`（`orchestrator_history.go:28,61`）一并删除（`FlattenRound` 唯一生产调用方是 `history_loader.go:142` 的窗口分支，随窗口一起删；同步删/迁 `orchestrator_test.go:942+` 的 `FlattenRound` 单测）、`buildRecentUserPackets/recentText`（`orchestrator_context.go:464-497`）、`RecentUserMessages` 等 RunRequest 字段；`chat.summary_attach_count/summary_attach_max_days/summary_dedup_threshold`、`chat.history_rounds/recent_user_msgs/recent_max_chars/max_window_rounds` 标 Deprecated（不再读取；config.yaml 标 deprecated；保留字段与现有默认填充逻辑不删，仅业务不再读取；更新 `config_test.go` 受影响的默认/合并断言）。
- `recoverMainOverflow`：
  - 去掉 `(req.Window.SkipHistory && !req.CompactionCheckpoint)` 守卫；
  - 重载后把新 compaction 的 `ResourceExtra` 同步回 `req.CompactionResourceExtra`（仅状态同步，本 Run 无读取方）；**本轮重试**的 system prompt 已在 `Run` 入口（`orchestrator.go:492-506`）用旧 `CompactionResourceExtra` 构建、`buildUserMessage` 也仅在首轮用旧 `DefaultResourceSnapshot`，而 checkpoint 消息本身不渲染 `resource_extra`，因此被压缩掉旧消息里扫进新 `resource_extra` 的资源条目在本轮重试暂不可见，下一轮 controller 加载最新 checkpoint 时补齐（记为已知一轮延迟并用测试锁住：overflow 恢复后本轮可继续、下一轮 prompt 合并新 resource_extra）。
- 自动压缩触发 `maybeTriggerAutoCompactionForTurn` / `estimateEffectiveHistoryTokens` 按新 `LoadHistory` 签名收发；阈值/冷却/单飞锁不变。
- **关闭自动压缩（`compaction.threshold_tokens<=0`）语义**：关闭后台自动压缩，同时 `workerCompactionThreshold` 在阈值<=0 时也返回 0（worker 续跑前同步压缩随之关闭，与现状一致）；不关闭 overflow 同步恢复——首次全量历史超过 provider 上下文时仍由 `recoverMainOverflow` 同步生成 checkpoint 后重试（与现状一致，且 `recoverMainOverflow` 不检查 threshold）。在配置注释与文档写明：关闭自动压缩后每轮仍可能因上下文超限触发同步压缩，且 worker 续跑前不再同步压缩；不保留时间窗口兜底；加测试覆盖 threshold<=0 + overflow 恢复。
- 旧 `ConversationSummary` 不再被主上下文读取；`unified_search`/`get_summary` 仍可只读历史摘要（不属于主上下文注入）。

### 4.2 通用后处理机制

#### 4.2.1 水位副表 `postprocess_states`

```go
type PostProcessState struct {
    Consumer  string     `gorm:"primaryKey;size:64"`
    ScopeType string     `gorm:"primaryKey;size:20"` // conversation | user
    ScopeID   string     `gorm:"primaryKey;size:36"`
    Cursor    string     `gorm:"type:text"`           // 不透明，consumer 自定义
    LastRunAt *time.Time `json:"last_run_at,omitempty"`
    LastError string     `gorm:"size:512" json:"last_error,omitempty"`
    UpdatedAt time.Time  `gorm:"autoUpdateTime" json:"updated_at"`
}
```

- 表名 `postprocess_states`，加入 `app.AllModels()` 自动迁移；无外键，无历史行（一行只存当前进度）。
- `Cursor` 由 consumer 解释，runner 不解析；空字符串 = 该作用域还没有处理过任何内容（从头开始）。老数据迁移会显式写入初始 cursor，避免把旧历史当成“从头”。
- `LastRunAt/LastError` 仅排查用；失败时记录错误但不改 cursor，成功时更新 cursor + 清 error。`LastError` 写入前按 rune 截断到 512（避免 MySQL 严格模式 1406 导致错误落库失败、诊断丢失）。

Repo（`service/postprocess_state_repo.go`）：
- `Get(ctx, consumer, scopeType, scopeID) (*model.PostProcessState, error)`（不存在返回 nil,nil）
- `SaveSuccess(ctx, consumer, scopeType, scopeID, cursor string, at time.Time) error`（upsert，清 LastError）
- `SaveError(ctx, consumer, scopeType, scopeID, errMsg string, at time.Time) error`（upsert 不动 cursor；保留已有 cursor；截断 LastError）
- `DeleteByScope(ctx, scopeType, scopeID) error`；供 `BeginPurge` 事务内批量删除时传入 tx（`DeleteByScopeTx` 或 tx 版本）
- `ListByConsumer(ctx, consumer) ([]PostProcessState, error)`（迁移/排查）

#### 4.2.2 Consumer 接口与注册表

```go
type PostProcessScopeType string
const (
    ScopeConversation PostProcessScopeType = "conversation"
    ScopeUser         PostProcessScopeType = "user"
)

type PostProcessScope struct {
    Type PostProcessScopeType
    ID   string
}

type PostProcessRun struct {
    Scope        PostProcessScope
    Cursor       string
    TriggerConvID string // 触发本次空闲任务的会话 ID（user scope 记录费用场景用）
}

type PostProcessConsumer interface {
    Name() string
    Scope() PostProcessScopeType
    // Run 从 cursor 处理增量；没有新内容时原样返回 cursor。
    // 返回的 nextCursor 只在 Run 成功（err==nil）后由 runner 落库。
    Run(ctx context.Context, run PostProcessRun) (nextCursor string, err error)
    // InitCursor 给升级迁移初始化已有作用域，返回初始 cursor。
    InitCursor(ctx context.Context, scope PostProcessScope) (string, error)
}
```

- 可选批量初始化接口（避免启动迁移 N+1）：`type PostProcessBatchInitConsumer interface { InitCursors(ctx context.Context, scopes []PostProcessScope) (map[string]string, error) }`；`profile_extract` 与 `event_assemble` 都实现——profile 按 200 会话分块取各会话最后一条 user 消息坐标；event 用一次 `GROUP BY user_id` 取各用户 `MAX(updated_at)`，再一次按 `(user_id, updated_at)` 批量取同刻全部 ID（无记忆用户映射空串）。未实现者才逐 scope 调 `InitCursor`。
- 注册表 `PostProcessRegistry` 在 appinit 组装完成后注册：`profile_extract`（scope=conversation）、`event_assemble`（scope=user）。
- Runner `PostProcessRunner` 持有 registry、state repo、ephemeral checker/purger、各 consumer 依赖；由 cron 的 `conversation_idle` 任务调用，**cron 单协程串行**（现有 `processSessionEndTasks` 形态）。消费者内部若写共享数据（profile facts 是用户级），依赖串行或后续显式加 per-user 锁（见 §6 风险）。
- 新增后处理只需：实现 consumer + 注册 + 如需迁移实现 `InitCursor`；不需要新表、新 `delayed_task` 类型、不改 cron 分发。
- 费用场景：runner/consumer 内保留 `llmcost.WithScenario`：profile 用 `CategoryPostChat` + `SubProfileExtract`（冷启动 `SubProfileColdStart`），event 用 `CategoryPostChat` + `SubEventAssemble` + `ConvID=run.TriggerConvID`，避免成本中心掉类目。

#### 4.2.3 会话空闲任务 `conversation_idle`

- `DelayedTask` 结构不变；`TaskType` 新增常量 `conversation_idle`（替代 `session_end`）；`DelayedTaskMeta` 继续保留 `ConvID`（`LastMsgID` 字段仅为解析旧任务/兼容，不再被新任务写入）。
- 调度函数 `ScheduleConversationIdle(userID, convID)`：
  - `FindPendingByUserAndType(userID, "conversation_idle")` 找 `meta.ConvID == convID` 的 pending 任务：
    - 找到：更新 `process_at = now + idleMinutes`、`task_meta = {"conv_id": convID}`（沿用 `UpdateProcessAtAndMeta`）；
    - 没找到：新建 pending 任务（`ProcessAt = now + idleMinutes`）。
  - 调用点：`OnChatEnd`（每轮结束）、`PATCH /api/conversations/:id/ephemeral`（转无痕也要重置计时；不再需要旧 `NotifySessionEnd(user, conv, "")` 的 LastMsgID 兼容分支）。
  - `OnChatEnd` 回调签名简化为 `func(userID, convID string)`（不再传 `userMsgID`）；同步更新 `controller/router.go` `NotifySessionEnd`/PATCH 接线、`controller/conversations.go`、`appinit/router.go`、`appinit/agents.go`。**后台任务关闭守卫**保留在 wiring 层（`cfg.Server.BackgroundTasksDisabled()` 时不入队），`CronRunnerConfig` 同时接收关闭标记（如 `BackgroundTasksDisabled`），`ScheduleConversationIdle` 据此防御性返回；补“关闭后台任务时聊天/转无痕不入队”用例。
  - 配置：新增 `chat.idle_postprocess_minutes`（默认 30）；**base `conf/config.yaml` 不写新键**，旧 `chat.session_gap_minutes`（env 覆盖后仍有效）作为回退，默认值填充在回退判断之后（细则见 §4.4）。
- Cron `processConversationIdleTasks`（替换 `processSessionEndTasks`）：
  - 保持现有批处理 20、同批 `user|conv` seen 去重；任务失败走现有 `ScheduleRetry(2min, 最多 3 次)`。
  - **消除 debounce 与 MarkDone 的 TOCTOU**：不再 `FindByID` 比较 ProcessAt 后再 `MarkDone`；改为 `DelayedTaskRepo.MarkDoneIfUnchanged(ctx, id, processAt)` → `UPDATE ... SET status='done' WHERE id=? AND status='pending' AND process_at=?`，RowsAffected=0 视为处理期间被 debounce，跳过本轮，下轮按新 process_at 重跑（替代 `cron_runner.go:621-632` 的检查逻辑）。
  - 逐个任务调用 `PostProcessRunner.ProcessConversationIdle(ctx, meta.ConvID, task.UserID)`；纯“消息拉取/后处理失败”由 runner 返回 error 触发重试。
- Runner 执行流程：
  1. 加载会话（不存在 → 记日志、返回 nil，任务完成）；校验 `conv.UserID` 与任务 user 一致（不一致记日志跳过，避免串用户）。
  2. **无痕会话**：调 `EphemeralDestroyer.IsEphemeral`，为真 → `BeginDestroy(ctx, convID, userID)`，直接返回（不跑任何 consumer，不写水位）。`BeginDestroy` → `BeginPurge` 事务内先取进程内 `extraLock`（与 `PATCH` 共用，SQLite 也生效）再复查 `extra.ephemeral` 仍为 true 才隐藏、清理会话域副表；若已被 PATCH 切回普通会话则 no-op：`BeginPurge` 返回 `(scope=nil, found=false, err=nil)`，`BeginDestroy` 按 `!found` 跳过向量清理、记忆删除与入队（不误删普通会话记忆）。`PATCH ephemeral=false` 侧同样在 `extraLock` + 事务内条件更新（`WHERE id=? AND is_deleted=false`）与 BeginPurge 串行，重建的普通会话不会被销毁。若 `BeginDestroy` 重试耗尽（MarkFailed）时会话仍为无痕：经 `EphemeralDestroyer` 导出的入队方法（现 `enqueuePurge` 导出，如 `SchedulePurge`，同 conv 去重）转入 `ephemeral_purge`（Stage B 兜底物理销毁），避免新失败的 failed 任务永久残留；cron `MarkFailed` 分支先 `IsEphemeral` 再入队，已切回普通会话不入队。`ephemeral_purge` 路径（`RunPurge`）对 scope 内每个会话 ID 幂等调用 `vectorStore.DeleteByMetadata("conv_id", id)`，兜住 `BeginDestroy` 未清内存向量的重启前残留。
  3. 普通会话：对 registry 中每个 consumer：
     - `scope=conversation`：`scope.ID = convID`
     - `scope=user`：`scope.ID = conv.UserID`
     - 依次 `Get cursor` → `Run(PostProcessRun{Scope, Cursor, TriggerConvID: convID})` → 成功 `SaveSuccess(nextCursor)`；失败 `SaveError` 并继续跑下一个 consumer（一个失败不阻断其他）；结束后若存在失败返回聚合 error（触发任务重试）。
     - 重试时已成功的 consumer 水位已前进，重新 `Run` 基本 no-op；失败的从原 cursor 重跑。
- 旧 `ephemeral_purge` 任务与处理器保留不变；**无痕会话的 `postprocess_states` 清理同时放进 `ConversationRepo.BeginPurge` 与 `ConversationRepo.FinishPurge`（幂等删除会话域行）**：`BeginPurge`（仅 `BeginDestroy` 调用）覆盖 controller 无痕删除与 `conversation_idle` 两条触发；普通删除走 `SoftDelete` 刻意保留水位（归档/恢复可继续）；重试耗尽转投 `ephemeral_purge` 只走 `RunPurge/FinishPurge` 时由后者兜住，避免孤儿水位；用户级 event 水位保留。

#### 4.2.4 Consumer 1：`profile_extract`

- **Scope**：`conversation`。
- **输入**：本会话 `role=user, status=1, is_internal=0, is_sub_agent=0` 且消息坐标 `(created_at, id)` 严格大于 cursor 的消息，按 `(created_at, id)` 升序全量取出（保留旧 `ListChatMessagesBetween` 的 `is_internal=0` 口径，不按 session/window 截断）。
- **Cursor 格式**：JSON `{"t":"RFC3339Nano","id":"<msgID>"}` 表示“已处理到这条 user 消息”；空串 = 从会话第一条 user 消息开始。
- **Run**：
  1. 查询水位后的 user 消息；为空 → 返回原 cursor，nil（不调 LLM，不触发冷启动）。
  2. 调用改造后的 `UserProfileWorker.ProcessMessages(ctx, userID, convID, userMsgs)`：
     - 保留 `llmcost.WithScenario`：`CategoryPostChat` + `SubProfileExtract`（冷启动用 `SubProfileColdStart`，同现有 `profile_worker.go:139-144`）；现有冷启动覆盖场景时丢 `ConvID`，本次给 `runColdStartReAct` 传 `convID` 并写入 `ConvID=run.TriggerConvID`（与正常提取一致）；
     - 复用 `HasActive` / legacy 判断 / `buildExtractionXML` / `chatExtractWithQuotaRetry` / `applyExtracted`；
     - 无 active facts 且无旧画像时仍走现有冷启动 `runColdStartReAct`；
     - legacy 迁移分支仍由 `extractNormal(legacy=true)` 处理。
  3. **失败语义（修复现有丢弃点）**：
     - `chatExtractWithQuotaRetry` 的 JSON 解析失败改为返回明确 error（原 `return nil, nil`）；transport/DB 错误同样返回 error；
     - 冷启动的 `TerminatedEarly/空内容/解析失败` 改为返回 error（原 `return nil`；旧注释“下次 session_end 重跑”在水位模式下不成立）；
     - `applyExtracted` 改为返回 error：逐字段 `ReconcileFieldFacts` 失败聚合返回 error（原只 log+continue），任何写库失败都不推进 cursor；**全字段写入必须原子化**：新增 `UserProfileFactRepo.ReconcileFieldsAtomic(ctx, userID, map[field][]FactInput, batchID)`（内部单事务逐字段对账，任一字段失败整体回滚），`applyExtracted` 一次调用，不出现部分字段已写；重试后已成功字段不得再次 `evidence_count+1` 或提前晋升 pending，测试断言失败重试后 `evidence_count`/`status` 不变；`CleanupOutdated` 失败仍按现状仅 `log.Printf`、不返回 error、不阻塞 cursor（清理非数据正确性前提）；
     - 任何 error → 返回原 cursor + error，由任务重试；`Run` 成功但 runner `SaveSuccess` 失败的重放属已接受的 at-least-once 极小窗口：重试会重新调用 LLM 并对同一批事实再对账一次（`evidence_count` 可能再 +1），不假装幂等，测试显式钉住该重放行为并在风险记录。
  4. 成功后返回最后一条已处理消息的坐标。
- **InitCursor / InitCursors（升级迁移）**：取该会话当前最后一条 user 消息坐标（按上条输入口径）；没有 user 消息返回空串；批量实现按 200 会话分块查询取各会话最后一条 user 消息坐标，避免 N+1。
- 说明：现有 `ProfileWorker.Process(SessionSnapshot)` 替换为 `ProcessMessages`；`SessionSnapshot`/`PostChatWorkerGroup` 随旧 session_end 路径删除。`ProfileWorker.applyExtracted` 改为返回 error，并按 §4.2.4 上条要求做全字段单事务批量对账（失败整体回滚、重试不重复累加证据）；非原子化实现不得合入。
- 旧画像/事实数据不迁移不改写；`source_msg_id` 悬空问题不在本设计范围。

#### 4.2.5 Consumer 2：`event_assemble`

- **Scope**：`user`。
- **语义修正**：`UserMemory.UpdatedAt` 只代表记忆**内容变更**（创建/更新主题/正文/facts）。非内容更新改用 `UpdateColumns`（不改 `updated_at`）：
  - `UserMemoryRepo.BatchUpdateConfirm`（`confirm_count/last_confirmed_at`）
  - `UserMemoryRepo.SetRating`（`rating`）
  - `EventAssembler` 回写 `event_id` 的更新路径（确认现有 `UpdateColumn` 用法并加测试钉住）
  - 保留 `UserMemoryRepo.Update`（`Updates`）会刷 `updated_at` 作为内容变更时间。
- **Cursor 格式（避免随机 UUID + 毫秒时间戳跳行）**：JSON `{"t":"RFC3339Nano","ids":["<memoryID>", ...]}`：
  - `t` = 已处理到的最大 `updated_at`；
  - `ids` = 在时间 `t` 这一批已处理过的记忆 ID 集合（仅保留当前最大时间戳的批，集合通常很小）；
  - 空串 = 从未处理。
- **Repo 新查询**：`UserMemoryRepo.ListChangedAfter(ctx, userID, t time.Time, ids []string, limit int)`：
  - `WHERE user_id=? AND (updated_at > ? OR (updated_at = ? AND id NOT IN (?))) ORDER BY updated_at ASC, id ASC LIMIT ?`；`ids` 为空时必须跳过 `id NOT IN ()` 条件（SQL 方言兼容，查询条件在 Go 里组装为 `updated_at >= ?`）；
  - 新 cursor 计算：对本次返回集合取最大 `updated_at` 为 `t'`；把返回集合中 `updated_at == t'` 的所有 ID 作为新 `ids`（若本次无新行返回原 cursor）；
  - 同一时间戳迟到的新 ID 因不在 `ids` 中会被再次查出，不丢；同一行在同一毫秒内再次更新无法区分（DB 精度极限），接受 at-least-once 语义，测试覆盖“游标后同时间戳新增另一 ID”不丢。
  - 旧 `ListUpdatedSince` 仅保留给其它既有调用/测试，新 consumer 用 `ListChangedAfter`。
- **Run**：
  1. **循环分批直到取空**：while `ListChangedAfter(..., limit)` 返回非空：取批、累计内存 cursor 并调 `EventAssembler.Assemble`；返回 `< limit` 或空则结束；每批更新内存 cursor（`t/ids`）；整次 Run 成功后才返回最终 cursor；中途任何失败返回原 cursor + error（任务重试；已完成的批可能重放，靠 EventAssembler 幂等 + at-least-once）。`limit` 仅作单批上限，不允许滞留到“下次有人说话”。
  2. 保留 `llmcost.WithScenario`：`CategoryPostChat` + `SubEventAssemble` + `ConvID=run.TriggerConvID`。
  3. **失败语义**：`EventAssembler.Assemble` 硬错误返回 error；`stats.Failed > 0`（写库失败）视作失败返回 error、不推进 cursor；`stats.Unparsed > 0`（模型输出无计划/空）按现状视为 best-effort 不写库、记录日志并继续推进 cursor（避免同一批不可解析内容无限重试；验收口径明确区分 `Failed` 不推进、`Unparsed` 推进）。
  - 删除的记忆不会被 `updated_at` 捕获（与现状一致）；不在本设计扩展。
- **InitCursor / InitCursors（升级迁移）**：不使用 `time.Now()`（MySQL datetime(3) 截断会吞同毫秒更新）：
  - 若用户已有记忆：取 `MAX(updated_at)` 作为 `t`，`ids` = 该时间戳下所有记忆 ID（等价游标“停在这批已处理最新行”；升级后新变更时间 ≥ t 且新 ID 不在 ids 会被处理）；
  - 若用户没有任何记忆：返回空串（首次有记忆时从头处理）；
  - 若用户有旧 pending `session_end` 补跑：取 `min(该 cursor, 旧 session 起点 created_at)` 并把 `ids` 清空仅在 `t` 取旧 session 起点时执行（见 4.3.1）；
  - 批量实现 `InitCursors`：`GROUP BY user_id` 一次取各用户 max，再批量取同刻 ID；无记忆用户给空串；
  - 加 MySQL 精度边界用例（无需真库，按时间戳截断逻辑单测）。
- `EventWorker` 文件改为 consumer 实现或由 consumer 复用其逻辑。

### 4.3 升级迁移与旧数据兼容（幂等）

#### 4.3.1 启动迁移 `MigratePostProcessingV1`

执行位置：**只在 `appinit.InitAgents` 中、`go cronRunner.Start(bgCtx)` 之前同步执行**（不是 router；失败 `log.Fatalf` 拒绝带病启动 cron）；迁移本身需要 consumer/`PostProcessStateRepo`，`InitDB` 只建表/AutoMigrate。幂等标记：`postprocess_states` 内写入特殊行 `consumer="_migration", scope_type="global", scope_id="postprocess_v1"`；但**每一步独立幂等**，不把“已写 marker”当作跳过前置步骤的唯一依据。即使后台任务关闭也执行迁移（只初始化数据/转换任务；不启动 cron）。

新增 repo 查询（分页遍历，禁止循环内单条查库）：
- `ConversationRepo.ListScopeRefsAfter(ctx, afterID string, limit int) ([]ConversationRef{ID, UserID, Extra}, error)`：按 `id ASC` 游标分页扫描 `parent_id IS NULL` 的顶层会话（**包含 `is_deleted=true`**：归档与用户删除在库里不可区分，保守初始化以兜住 Restore 后不重抽历史；唯一排除无痕），**Go 侧解析 extra 过滤无痕**（extra 是 JSON 文本，MySQL/SQLite 无法可靠 SQL 过滤；过滤后不足 `limit` 继续翻页凑满批）；解析失败记日志并按非无痕保守初始化。
- `ConversationRepo.ListRefsByIDs(ctx, ids []string) ([]ConversationRef, error)`：Phase A 批量取任务会话的 user/extra（筛 failed 无痕、校验 user 一致），禁止逐任务 `FindByID`。
- `UserRepo.ListIDsAfter(ctx, afterID string, limit int) ([]string, error)`：按 `id ASC` 游标分页遍历用户。
- `DelayedTaskRepo.ListByTypeAfter(ctx, taskType, statuses []string, afterID string, limit int) ([]model.DelayedTask, error)`：按 `id ASC` 游标分页列出旧 `session_end` 任务（`statuses` 含 pending/failed；failed 是否无痕由 Phase A 批量取会话 extra 后在 Go 侧筛）。
- `MessageRepo.LatestUserMessageCoords(ctx, convIDs []string) (map[string]string, error)`：分块批量取各会话最后一条 `role=user,status=1,is_internal=0,is_sub_agent=0` 消息的 `created_at|id` 游标，供 profile 批量 `InitCursor` 使用。
- `MessageRepo.PreviousUserMessageCoordsBefore(ctx, starts map[string]MessageCoord) (map[string]string, error)`：对一批会话起点坐标，批量取同口径（`role=user,status=1,is_internal=0,is_sub_agent=0`）且 `(created_at,id) < (t,id)` 的最后一条 user 消息坐标；不存在映射空串（起点是会话第一条 user 消息 → 空串）。不能复用只按 `created_at < T` 的 `ListUserMessagesBefore`（同毫秒会退化成空串重抽旧历史）。

迁移步骤（分阶段、每阶段幂等；不使用跨全库单事务，避免大事务锁库）：
- **Phase A（单事务）：转换旧任务 + 回写补跑 cursor**
  1. 事务内按 `id ASC` 游标分页读所有 `task_type='session_end'` 且 `status IN ('pending','failed')` 的任务（就地改 `task_type` 不会跳行/死循环）；**本阶段所有 repo 读写都走 tx-aware 形态**（`ListByTypeAfterTx` / `GetByIDsAnyStatusTx` / `ListRefsByIDsTx` / `PreviousUserMessageCoordsBeforeTx` / event `InitCursorsTx` / `SaveSuccessTx`，或统一传 `*gorm.DB`），否则回滚后残留不一致状态；本批**批量**取会话（筛 failed 无痕）、批量取 `LastMsgID` 及 `session_start_msg_id` 起点消息（禁止逐任务 GetByID）。
  2. 对每个命中任务（pending 普通/无痕、failed 且无痕）：
     - **任务所属会话不存在、或 `conv.UserID != task.UserID`**：记日志，**不转换该任务、不改任何字段、不写任何 `postprocess_states` 行**；任务原样保留（避免串用户/把异常任务静默改丢），跳过后续回写；
     - 记下旧 `ConvID`/`LastMsgID`；非无痕任务才记录会话起点用于回写；
     - 更新任务：`task_type='conversation_idle'`，`task_meta={"conv_id": convID}`，`process_at` 保留（pending）或置 `now`（无痕 failed 重新入队销毁），无痕 failed 同时置 `status='pending'`、`retry_count=0`；
     - 非无痕且起点消息存在：
       - 本批起点集合一次调 `PreviousUserMessageCoordsBeforeTx` 得到各会话“起点前一条 user 消息坐标”，批量 upsert 到 `profile_extract`（无前置则空串）；
       - 同批涉及用户一次调 event 批量 `InitCursorsTx` 得到默认 `{latest.t, latest.ids}`（空记忆用户为空串；同用户只算一次）。**只有无痕任务不参与 event 回写**（避免无痕会话把普通用户水位拉回重放）；多个普通任务取最旧起点：
         - 用户无记忆（默认空串）→ 写 `{t: 旧起点, ids: []}`；
         - `latest.t < 旧起点` → 保持默认 `{latest.t, latest.ids}`；
         - `latest.t >= 旧起点` → 写 `{t: 旧起点, ids: []}`（含 `==`：at-least-once 最安全，旧 session 起点同毫秒写入的记忆不会被当作已处理）。
  3. 事务提交；崩溃则整体回滚，重跑 Phase A 仍能匹配到原 `session_end` 任务（关键：Phase B 不得先于 Phase A 运行）。
- **Phase B（分批幂等）：初始化已有作用域默认水位**
  - 分页会话：对每个 `Scope()==conversation` 的 consumer，若 `postprocess_states` 无该行则用批量 `InitCursors` 写入（已有 Phase A 特殊 cursor 的行不覆盖）；无 user 消息的会话写空串行标记已初始化。
  - 分页用户：对每个 `Scope()==user` 的 consumer，用批量 `InitCursors` 一次算出并写入缺失行（event: MAX(updated_at)+ids 或空；不逐用户 N+1）。
  - 每批独立事务；中途崩溃重跑跳过已存在行；启动期间服务尚未对外，不会产生新会话/新消息干扰。
- **Phase C：写入 migration marker 行**（单条 upsert；若崩溃在 marker 前，下次启动重跑 Phase A/B：Phase A 已无旧任务→no-op，Phase B skip existing→正确；marker 写入后后续启动跳过全部迁移）。

迁移覆盖的旧任务场景：
- pending `session_end`（普通/无痕）：转 `conversation_idle`，保留 `process_at`；无痕保证销毁。
- failed `session_end` 且会话为无痕：转 `conversation_idle`、置 pending、`process_at=now`，重启销毁队列。
- failed 普通会话任务：不动（旧代码已重试耗尽；旧 session 内容可通过后续新消息的空 cursor 处理？不自动补，避免升级反复失败任务）。
- 旧消息/起点缺失或状态异常：只做 Phase B 默认初始化，不补跑（记日志）。

其他旧数据兼容：
- `messages.extra` 的 `window_size/session_start_msg_id`：忽略；`MsgExtra` 字段保留（标 Deprecated）避免旧 JSON 测试/工具损坏；新消息不再写。
- `conversations.extra`：无新增字段；旧字段解析不变。
- 旧 `conversation_compactions`：完全沿用现有 loader 规则与 `ResourceExtra=NULL` 兼容分支；不改表。
- 旧 `conversation_summaries`：不再被主上下文注入；`get_summary`/检索源仍可读；数据不删。
- 旧 `DelayedTask` done/failed/其他类型：不动；`ephemeral_purge` 不动。
- 旧备份恢复：AutoMigrate 建 `postprocess_states`；启动迁移无 marker → Phase A/B/C 重跑；**Phase B 跳过已存在行，Phase A 对旧 pending `session_end` 对应的行允许覆盖 upsert**（恢复场景有旧任务时以 Phase A 特殊 cursor 为准），其余已存在行保留。
- 旧 `Conversation.Extra.Ephemeral`/`EventFocus`/worker 字段：不变。

### 4.4 配置兼容

- 新增 `chat.idle_postprocess_minutes`（默认 30）。加载/合并规则：
  - base `conf/config.yaml` **不写 `idle_postprocess_minutes`**，避免 base 的 30 把旧 env 覆盖的 `session_gap_minutes` 变成“新键已配”；
  - 配置合并（base + env 覆盖）完成后先判回退：若 `idle_postprocess_minutes > 0` 用它；否则若 `chat.session_gap_minutes > 0` 用它（记一次 deprecated 日志）；否则 30；
  - 默认值填充放在回退判断**之后**（`IdlePostprocessMinutes` 与 `SessionGapMinutes` 的默认 30 都在回退判断后填充，默认值不触发 deprecated 日志），并加测试：只有旧键 env 覆盖（如 45）时最终值=45；新键存在时优先；`config.yaml` 合并层（`merge` 里 `src.Chat.SessionGapMinutes != 0` 覆盖）保持现有语义；
  - CronRunner 接线：`CronRunnerConfig` 的防抖字段改吃解析后的 `cfg.Chat.IdlePostprocessMinutes`（不再传 `SessionGapMinutes`），并加测试“新键值实际进入调度延迟”。
- `chat.history_rounds / max_window_rounds / recent_user_msgs / recent_max_chars / summary_attach_count / summary_attach_max_days / summary_dedup_threshold`：struct 字段保留标 Deprecated（接受旧 `config.yaml` 不报错），业务不再读取；现有 `config.go` 对这批键没有范围校验，只需保留默认填充逻辑并更新 `config_test.go` 受影响断言；`conf/config.yaml` 注释更新并标注 deprecated。
- `session_gap_minutes` 保留为回退键：从 `conf/config.yaml` 及 `config.dev/local/local.dev/test.yaml` 删除该行（仅保留注释说明其为旧回退键），避免合并后恒走回退分支并每次启动打 deprecated 日志；配置测试在真实 conf 目录上断言默认配置不触发 deprecated 日志。

### 4.5 API / 前端兼容

- 无新增/删除路由，无 `APIVersion` 变化。
- `/api/conversations/:id/usage` 保持响应键集合不变（Swift `APIClient` 等按字段解码；响应本就没有 `window_start` 键，只有 `window_cost/subagent_window_cost`）：
  - `context_tokens` 逻辑不变（最新 assistant 的 `extra.usage`）；
  - 内部 `windowStart` 改法：取该会话最新**合法** compaction（through 消息物理存在）的 through 消息 `created_at`；无合法 compaction 用零值（整会话成本都算窗口）；
  - `window_cost` / `subagent_window_cost` 用上述内部起点计算；响应键不改、不 bump API 版本。
  - 需要把 `ConversationCompactionRepo` 注入 `RouterConfig`（`controller/router.go`）并在 `appinit/router.go` 接线；抽一个与 loader 共用口径的合法 compaction 查询 helper `ConversationCompactionRepo.LatestValid(ctx, convID, msgRepo) (comp, throughRow, err)`（through 行按 `GetByIDsAnyStatus` 任意 status/软删均有效，见 `history_loader.go:54,66`；最近 5 条内取最新合法行），loader 与 usage 共用，并补单测。`getConversationUsage` 显式接收 `compRepo`；若 `compRepo == nil` 记日志并降级零起点（按整会话成本），不 panic、不静默。
- 消息接口不变：`extra` 里不再出现新写的 `window_size/session_start_msg_id`；客户端不依赖这两个键。
- `Message` 模型字段不变（保留窗口字段兼容旧数据）；`DelayedTask` 模型字段不变。

### 4.6 代码落点清单

| 文件 | 改动 |
|---|---|
| `server/internal/model/postprocess_state.go`（新增） | `PostProcessState` 模型 |
| `server/internal/model/delayed_task.go` | 注释/常量补 `conversation_idle`；`LastMsgID` 标兼容 |
| `server/internal/model/message.go` / `agent/msg_extra.go` | 窗口字段标 Deprecated；不再读写 `window_size/session_start_msg_id` |
| `server/internal/service/postprocess_state_repo.go`（新增） | 水位 CRUD（含 tx 删除 Scope、Phase A `SaveSuccessTx`、LastError 截断） |
| `server/internal/service/message_repo.go` | 新增 `ListUserMessagesAfterCoord`（status=1/is_internal=0/is_sub_agent=0，坐标 > cursor）、`LatestUserMessageCoords` 批量初始化查询、`PreviousUserMessageCoordsBefore`（批量，(created_at,id) < 起点、同口径，含 `PreviousUserMessageCoordsBeforeTx` 供 Phase A）、`GetByIDsAnyStatusTx`；现有窗口查询留给其它调用（批注回复等）不删 |
| `server/internal/service/user_memory_repo.go` | `ListChangedAfter`（(updated_at,id) 游标 + 同时间戳 ids 去重）；`BatchUpdateConfirm`/`SetRating` 改 `UpdateColumns`；event 批量 `InitCursors` 查询（含 tx 形态供 Phase A） |
| `server/internal/service/delayed_task_repo.go` | `MarkDoneIfUnchanged` 条件更新；`ListByTypeAfter` 分页查询（含 `ListByTypeAfterTx` tx 形态） |
| `server/internal/service/conversation_repo.go` | `ListScopeRefsAfter` 分页迁移（含 `is_deleted=true` 顶层会话，Go 侧解析 extra 仅过滤无痕）；`ListRefsByIDs`（含 `ListRefsByIDsTx` tx 形态供 Phase A）批量取会话；`BeginPurge` 事务内 `extraLock` + 复查 ephemeral（不满足返回 `found=false`）+ 清理 `postprocess_states`；`FinishPurge` 幂等清理会话域 `postprocess_states`；PATCH ephemeral 与 BeginPurge 共用 `extraLock` + 事务条件更新串行（SQLite 也生效） |
| `server/internal/service/conversation_compaction_repo.go` | 新增 `LatestValid(ctx, convID, msgRepo)` 合法 compaction 查询 helper（any-status through 行），loader 与 `/usage` 共用 |
| `server/internal/service/user_repo.go` | `ListIDsAfter` 分页迁移查询（或复用 `ListAll` + 分页方案） |
| `server/internal/agent/postprocess.go`（新增，或替换 post_chat_group.go） | `PostProcessConsumer`/Registry/Runner/Cron idle 执行 + `MigratePostProcessingV1`（Phase A/B/C） |
| `server/internal/service/user_profile_fact_repo.go`（新增改动） | 新增 `ReconcileFieldsAtomic(ctx, userID, map[field][]FactInput, batchID) error`：单事务逐字段对账，任一字段失败整体回滚（供 `applyExtracted` 原子落库） |
| `server/internal/agent/profile_worker.go` | 输入改为 `ProcessMessages(ctx, userID, convID, userMsgs)`；consumer 适配 + 批量 `InitCursors`；`applyExtracted` 改用 `ReconcileFieldsAtomic` 并返回 error（`CleanupOutdated` 仅日志）；解析/冷启动失败改为返回 error；冷启动场景补 `ConvID`；保留 llmcost 场景 |
| `server/internal/agent/event_worker.go` | 改为/包装成 `event_assemble` consumer，走 `{t, ids}` 游标 + 批量 `InitCursors`；`stats.Failed>0` 返回 error；保留 llmcost 场景（含 `ConvID=TriggerConvID`） |
| `server/internal/agent/post_chat_group.go` | 删除 `SessionSnapshot`/`PostChatWorkerGroup`/旧 session_end Process |
| `server/internal/agent/cron_runner.go` | `NotifySessionEnd`→`ScheduleConversationIdle`；`processSessionEndTasks`→`processConversationIdleTasks`；任务类型/常量更新；防抖/重试复用；`MarkDoneIfUnchanged`；失败耗尽分支 `IsEphemeral` 为真时调导出的 `SchedulePurge` 入队 |
| `server/internal/agent/ephemeral_destroyer.go` | 导出 `SchedulePurge`（原 `enqueuePurge`）；`RunPurge` 对 scope 内每个会话 ID 幂等 `vectorStore.DeleteByMetadata("conv_id", id)`；`BeginDestroy` 依 `BeginPurge` 返回的 `found=false` 跳过清理/入队与新无痕 failed 转投 |
| `server/internal/agent/history_loader.go` | 去掉 window/SkipHistory/AllNormal；无 compaction 全量正常消息 |
| `server/internal/agent/compaction.go` / `compaction_flow.go` | `HistoryLoadInput` 调用简化；`recoverMainOverflow` 去 SkipHistory 守卫 + 更新 `CompactionResourceExtra`（本轮延迟生效）；worker 续跑加载调用简化 |
| `server/internal/agent/subagent.go` | `HistoryLoadInput{ConvID}`（去掉 `AllNormal`） |
| `server/internal/agent/orchestrator.go` / `orchestrator_react.go` / `orchestrator_context.go` / `orchestrator_history.go` | `WindowResult` 整块删除、死 prev XML 字段删除；`prepareUserMsg` 不写 session/window；`buildUserMessage` 去 recent/summaries fallback；删 `buildSummaryPackets/dedupSummaries/getOrEmbedSummary/buildStickyResourceXML/buildProfilePackets/ReduceRecentRounds/FlattenRound/buildRecentUserPackets/recentText` 及 `summaryRepo/summaryAttach*` 字段；`OnChatEnd` 回调签名改 `func(userID, convID string)`（`orchestrator.go:204,277,393`、`orchestrator_react.go:61`） |
| `server/internal/agent/resource_inject.go` | 确认不再依赖 `PreviousUserXMLContext/PrevZonePackets`；仅保留 checkpoint/extra 逻辑 |
| `server/internal/controller/chat.go` | 删除 `computeWindowSize`；保留最近 user 查询供 plan notice；不再拉 `ListRecentRounds`/recent；`OnChatEnd` 接线改签名 |
| `server/internal/controller/conversation_usage.go` | 内部窗口起点改合法 compaction through 时间（共用 helper）；响应键不变 |
| `server/internal/controller/router.go` | `RouterConfig` 注入 `CompactionRepo`；`NotifySessionEnd` 改 `ScheduleConversationIdle` 签名/守卫；usage handler 接线 |
| `server/internal/controller/conversations.go` | PATCH ephemeral 改调用新 `ScheduleConversationIdle` 回调（签名更新）；条件更新/事务与 BeginPurge 串行 |
| `server/internal/app/init_db.go` | `AllModels` 加 `PostProcessState` |
| `server/internal/appinit/agents.go` / `router.go` | 构造/注册 consumer（含批量 `InitCursors`）与 runner；**`InitAgents` 中在 `go cronRunner.Start` 之前同步执行 `MigratePostProcessingV1`（失败 log.Fatalf）**；`CronRunnerConfig` 防抖时长改吃 `IdlePostprocessMinutes`；`OnChatEnd` 改 `func(userID, convID string)` 与后台任务关闭守卫；移除传给 Orchestrator 的摘要附着/`RecentMaxChars`/`SummaryRepo` 接线（`agents.go:231,238-241`） |
| `server/internal/config/config.go` / `server/conf/*.yaml` | `idle_postprocess_minutes` + 旧键兼容回退顺序；废弃窗口/摘要附着键标 Deprecated；`session_gap_minutes` 从 base 与各 env yaml 删除（留注释） |
| 测试文件 | 见 §5；更新受 `WindowResult`/`HistoryLoadInput`/`OnChatEnd`/router 签名影响的单测 |

## 5. 测试与验收

后端单测（目标各新增/改动核心逻辑覆盖 ≥90%，`make ci` 绿且总覆盖 ≥ `COVER_MIN`）：
1. **历史加载**：
   - 有 compaction：checkpoint + through 后全部消息（含旧 `ResourceExtra=NULL`、keep_from null/缺失分支现有用例回归）；
   - 无 compaction：返回全部 `status=1` 正常消息（不按轮数/时间截断）；
   - `SkipHistory/recent/summaries` 删除后，chat 请求不再注入 `<recent>`/`<summaries>`；资源区逻辑不依赖 prev XML；plan notice 查最近 user XML 正确；
   - `recoverMainOverflow` 在无检查点/全量历史上溢出后可强制压缩当前轮之前历史并重试一次，本轮继续成功；下一轮 `LoadHistory`/system prompt 合并新 `resource_extra`；当前轮过大仍走降级；
   - `threshold_tokens<=0`（关闭自动压缩）+ overflow 时同步恢复仍工作；不触发后台自动压缩用例。
2. **水位与 runner**：
   - `postprocess_states` upsert/成功推进/失败保 cursor/LastError；scope 隔离；同 scope 二次成功覆盖；LastError 超 512 rune 截断用例；
   - runner 单 consumer 失败不推进且返回 error；另一 consumer 成功仍推进；重试只补失败项；
   - 会话不存在跳过；user/conv 不匹配跳过；
   - 无痕会话走 `EphemeralDestroyer`，不调用任何 consumer、不写水位；`BeginDestroy` 失败重试，重试耗尽后若仍无痕入队 `ephemeral_purge`（已切回普通不入队）；`BeginPurge` 复查失败返回 `found=false`，先 PATCH false 后 runner 不销毁/不清记忆/不入队；直接 `RunPurge` 后内存向量为空；
   - 水位行随无痕物理销毁清理（`ConversationRepo.BeginPurge` 与 `FinishPurge` 幂等清理会话域行）；**PATCH ephemeral=false 与 BeginPurge 竞态**（`extraLock` 串行；已被 BeginPurge 后 PATCH 失败/不复活；先 PATCH false 后 runner 不销毁；SQLite 并发用例）；
   - 关闭后台任务时聊天/转无痕不入队。
3. **profile_extract**：
   - cursor 后的 user 消息批（忽略 status=2、is_internal=1、is_sub_agent=1、assistant/tool）；空批不调用 LLM；
   - 成功推进到最后 user 消息坐标；LLM/解析/DB 错误保持原 cursor 并返回 error；`applyExtracted` 单字段写失败聚合 error、不推进（注入失败用例）；冷启动解析失败返回 error 不推进；
   - 冷启动/legacy 分支在首次空闲任务仍触发；llmcost 场景标签仍写入（冷启动 `ConvID=TriggerConvID`）；
   - 复用现有 quota/解析/apply 用例。
4. **event_assemble**：
   - 游标 `{t, ids}`：同时间戳多行不丢不重；**游标推进后同时间戳迟到的新 ID 不丢**；
   - `ListChangedAfter` 排序/分页/limit 边界与 `ids=[]` SQL 兼容测试；Run 多批循环直到取空（>limit 积压一次任务处理完）；
   - `BatchUpdateConfirm` / `SetRating` / event_id 回写不改变 `updated_at`；内容更新会改变；
   - 空批 no-op；Assembler 硬错误/`stats.Failed>0` 不推进并返回 error；`stats.Unparsed>0` 明确推进并记日志；InitCursor MAX(updated_at)+ids / 无记忆空串 / MySQL 精度边界；event 费用场景 `ConvID=TriggerConvID` 断言。
5. **延迟任务与迁移**：
   - 同一 user+conv 再次聊天只更新 pending `conversation_idle` 的 `process_at` 不新建；不同 conv 不串；PATCH ephemeral 重置；
   - **TOCTOU 回归**：处理期间被 debounce 时 `MarkDoneIfUnchanged` RowsAffected=0、任务保持 pending 并按新 process_at 重跑；未 debounce 时正常 done；
   - 失败 ScheduleRetry 最多 3 次；
   - `MigratePostProcessingV1`：空库/已有水位/旧 pending session_end（普通+无痕）/无痕 failed session_end/**failed 普通 session_end 不转换**/旧消息缺 session_start/二次启动幂等；Phase A 事务回滚后重跑仍匹配旧任务；Phase B 中途崩溃重跑不覆盖 Phase A 特殊 cursor；转换后 `process_at` 保留；旧 session 补跑 cursor 正确（含 `PreviousUserMessageCoordsBefore` 同毫秒 tie-break、起点为首条 user→空串、用户无记忆→`{旧起点, ids:[]}`、`latest.t == 旧起点` → `{旧起点, ids:[]}`）；分页遍历（>1 批、同 id 改类型不跳行）与批量 InitCursors/GetByIDsAnyStatus 无 N+1；只初始化非无痕顶层会话（含 `is_deleted=true` 归档可恢复），跳过子会话；无痕旧任务不影响 event 水位；
   - 配置：仅旧键 `session_gap_minutes` env 覆盖生效（base 无新键）；新键优先；新键值实际进入 CronRunner 调度延迟；默认值不触发 deprecated 日志；旧 `config.yaml` 加载成功；`config_test.go` 受影响断言更新；旧 message extra 反序列化不报错。
6. **接口兼容**：`getMessages`/`messages-v2` 输出结构不变；`/usage` 键集合不变且窗口起点按新规则（需 `CompactionRepo` 注入）；`controller/testdata/routes.golden` 无变化（未增删路由）。
7. **验收**：`make ci` 全绿；本地起服务跑一轮长对话触发自动压缩/手动压缩；验证空闲 30min（可临时配小值）触发 profile/event 且水位落库、重启不重复；无痕会话空闲到期自动销毁；关闭后台任务时无入队。

## 6. 风险与回滚

- **首次压缩前全量历史**：去掉窗口后，长会话在第一次自动压缩前每次请求发送全量消息；依赖阈值（默认 150k）触发后台压缩 + 同步 overflow 恢复兜底。风险是单轮超大请求首包延迟/费用上升；测试需覆盖 overflow 恢复，若线上关注可下调自动压缩阈值（配置项已有）。
- **关闭自动压缩**：`threshold_tokens<=0` 时无后台压缩，仅靠 provider 超限后的同步压缩恢复，首次超限请求仍会失败重试一次、有延迟/成本尖峰；配置注释与验收明确该语义。
- **迁移窗口**：Phase A 单事务保证任务转换+特殊 cursor 回写；Phase B 分批幂等；Phase C marker。升级瞬间旧 pending `session_end` 转换、水位初始化若顺序/幂等出错，可能出现旧会话重复抽取（`evidence_count` 增长）或漏跑最后一段。用启动迁移测试（重复启动/旧任务/崩溃重入）+ 分页遍历兜底；关键迁移失败 `log.Fatalf` 拒绝启动（避免半迁移跑 cron）。
- **事件水位时间边界**：随机 UUID + 毫秒时间戳用 `{t, ids}` 游标解决同时间戳迟到新行；同毫秒同行二次更新仍可能丢（DB 精度极限，接受）。`BatchUpdateConfirm`/`SetRating`/event_id 回写不得刷 `updated_at`，否则会自我触发/重复拼装；用单测锁死 repo 不刷 `updated_at`。`Unparsed` 走 best-effort 推进，可能漏一次事件归并（记忆仍在普通池）。
- **profile 串行假设**：现在 cron 单协程串行执行空闲任务；若未来并行化，profile 写用户 facts 需加 per-user 锁（或 consumer 内部锁）。本设计明确当前串行前提。
- **profile 落库原子性与重放窗口**：`applyExtracted` 经 `ReconcileFieldsAtomic` 单事务全字段对账，失败整体回滚（重试不重复计证据）；`Run` 成功但 runner `SaveSuccess` 失败时 cursor 未推进，重试会重新调 LLM 并再次对账（同一事实 `evidence_count` 可能再 +1），属已接受的 at-least-once 极小窗口，测试显式钉住。
- **回滚**：新消息不再写 `window_size/session_start_msg_id`，若回滚旧代码，旧 `computeWindowSize` 对缺字段消息按默认窗口运行、`session_end` 可能跳过部分旧消息后处理，直到新消息由旧代码写入；这是单向迁移。若需保回滚，可过渡版本双写这两个字段，待稳定后停写（列为实施时可选决策）。
- **旧摘要**：表/只读接口保留避免历史数据丢失；检索源可能返回旧摘要内容，但不再注入主上下文。后续如需彻底下线另立设计。
- **`/usage` 口径变化**：`window_cost` 键保留但语义从 “session 起点” 变为 “最近检查点以来”；客户端仅解码未发现展示逻辑，保持键兼容。
- **中途 checkpoint 资源快照一轮延迟**：overflow 同步压缩产生的 `resource_extra` 当前轮不重建 system prompt；且 checkpoint 消息本身不渲染 `resource_extra`，被压缩掉旧消息里的资源条目本轮暂不可见，下一轮由 controller 加载新 checkpoint 补齐（本轮 system prompt 仍含 Run 入口构建的新鲜 profile/events 资源）；测试锁定下一轮生效。
- **无痕销毁竞态与失败残留**：`BeginPurge`/PATCH 共用 `extraLock` + 事务内复查 `extra.ephemeral`（失败返回 `found=false`）；`BeginDestroy` 重试耗尽转投 `ephemeral_purge` 兜底（`RunPurge` 补清内存向量），`ConversationRepo.BeginPurge`/`FinishPurge` 均幂等清会话域水位；历史 failed 无痕 `session_end` 在迁移 Phase A 重新入队。

## 7. 决策记录

- 历史边界只认 compaction 检查点；无检查点=全量正常消息。
- session/`window_size`/`session_start_msg_id` 概念删除，旧字段只保留兼容不读不写；`WindowResult` 与 prev XML 死字段一并删除。
- 后处理机制 = `DelayedTask`（调度/防抖/重试，`MarkDoneIfUnchanged` 原子收口） + `postprocess_states`（水位副表） + consumer 注册表；不把水位塞进任务 meta。
- 空闲任务仍按会话防抖 30 分钟（新配置键 `idle_postprocess_minutes`，回退旧 `session_gap_minutes`，base 不写新键），到期统一处理无痕销毁 / profile / event。
- event 水位按用户、profile 水位按会话；`UserMemory.UpdatedAt` 仅代表内容变更；event 游标使用 `{t, ids}`，InitCursor 用 MAX(updated_at)+ids 不用 now；profile/event 解析及写库失败返回 error 不推进水位；event `Failed` 不推进、`Unparsed` best-effort 推进。
- 旧 pending/failed(无痕) `session_end` 启动迁移为 `conversation_idle`；Phase A 事务处理任务转换+特殊 cursor，Phase B 分批幂等默认水位，Phase C 写 marker；旧数据水位按“跳过历史 + 最后未处理旧 session 补跑”初始化；`BeginPurge` 事务内删会话域水位并复查 ephemeral。
- 不删旧表/旧列/旧摘要；`ConversationSummary` 退出主上下文但仍可读。

## AGENTS.md 影响

> 功能分支不改 `AGENTS.md`；release 收口时按本节更新（与实现一致）：

- 目录/文件：`agent/post_chat_group.go`、`agent/summary_worker.go` 已删除；新增 `agent/postprocess.go`（Scope/Consumer/Registry/PostProcessRunner）、`agent/postprocess_migration.go`（Phase A/B/C）、`model/postprocess_state.go`、`service/postprocess_state_repo.go`。`agent/history_loader.go` 只认 compaction 检查点。
- 数据模型：新增 `PostProcessState`（`postprocess_states`：consumer/scope_type/scope_id/cursor/last_run_at/last_error，成功才推进）。
- 后台处理流水线：原 `PostChatWorkerGroup`/`session_end` 已替换为 `conversation_idle` 延迟任务（配置 `chat.idle_postprocess_minutes` 默认 30，回退旧 `chat.session_gap_minutes`）→ `PostProcessRunner` → consumer 注册表（`profile_extract` 会话域 / `event_assemble` 用户域）。摘要 worker 停写/删除；存量 `ConversationSummary` 只读不注入。启动迁移 `MigratePostProcessingV1` 写 marker `_migration/global/postprocess_v1`。
- 聊天链路/上下文：无时间窗口与 `<recent>/<summaries>` 注入，新消息不再写 `window_size/session_start_msg_id`；`OnChatEnd` 回调签名改为 `func(userID, convID string)`；`/api/conversations/:id/usage` 窗口成本起点改为最新合法 compaction 的 through 消息时间；`getConversationUsage` 依赖新增 `CompactionRepo`。
- 配置：`chat.idle_postprocess_minutes` 为新增项；旧 `session_gap_minutes` 与 `history_rounds`/`max_window_rounds`/`recent_user_msgs`/`recent_max_chars`/`summary_attach_*` 标为 Deprecated（仅解析/回退兼容，不再读写），base 与各 env yaml 不含 `session_gap_minutes` 键行。
- 测试/脚本：新增 `server/scripts/api-test-context-compaction.sh`；退役 `server/scripts/api-test-history-fallback.sh`（T-LEGACY-01 选退役，compaction/checkpoint 场景由新脚本覆盖）。


## 后续变更

- 2026-12-23（review 修复）：
  - `conversation_idle` 失败/重试耗尽改用条件更新 `DelayedTaskRepo.ScheduleRetryIfUnchanged` / `MarkFailedIfUnchanged`（仅 `status='pending' AND process_at=?` 命中时更新）；处理期间被 debounce（`process_at` 已后移）时 `RowsAffected=0`，跳过本轮重试/MarkFailed 与无痕 `SchedulePurge`，保留新空闲时间，避免覆盖 debounce 或提前销毁。影响 `server/internal/agent/cron_runner.go`、`server/internal/service/delayed_task_repo.go` 及测试。
  - Phase A 跨分页累积最旧起点：`phaseAAccumulator` 跨批累积 `convStarts/userStarts`，全部页扫描完成后由 `savePhaseACursorsTx` 在同一事务内统一写 cursor，避免同会话/用户多条旧任务跨页时较新起点覆盖更旧起点；同毫秒起点按 `(created_at,id)` 取更旧。影响 `server/internal/agent/postprocess_migration.go` 及测试。
  - SQLite 写锁重试：`service/db.go` 新增 `retryOnSQLiteBusy`（5 次退避，重跑事务已回滚），用于 `UserProfileFactRepo.ReconcileFieldsAtomic`、`ConversationRepo.BeginPurge` / `PurgeMessageBatch` / `FinishPurge`，解决后台异步写入并发时快照升级 `SQLITE_BUSY` 导致空闲处理/无痕销毁进入 2 分钟重试的偶发失败。影响 `server/internal/service/db.go`、`user_profile_fact_repo.go`、`conversation_repo.go` 及测试。
- 2026-12-23（测试收口）：L1/L2 `make ci` 总覆盖率 87.08%（≥80%），相对 `main` 改动块覆盖率 92.5%（1127/1218），核心改动函数按 `go tool cover -func` 逐项核对；L3 `api-test-context-compaction.sh` 连续两次 PASS=63 FAIL=0；L4 MySQL 补验通过——本地 dev MySQL `xhan_helper_test` 新增 `XHAN_MYSQL_TEST_DSN` 门控测试（`service/postprocess_mysql_l4_test.go` 6 项 + `agent/postprocess_mysql_l4_test.go` 1 项）覆盖 AutoMigrate 列型/strict 截断、datetime(3) 同毫秒游标与 RANK、条件更新并发与 debounce、BeginPurge/PATCH 行锁竞争、GetByIDsAnyStatus/窗口查询、分页查询数/批量 upsert 回滚、完整 Phase A/B/C 启动迁移与二次幂等；测试行清理、旧任务快照恢复、`postprocess_states` 为空。详见 `test-plan.md` §7.1 / §10 / §11。
