# Compaction 历史优先 + 无压缩回落旧 session 窗口

> 2026-12-20 · 状态：**已实现、代码评审收敛、L1–L4 测试通过（`make ci` 总覆盖率 85.46%，核心改动函数 ≥90%、改动行 100%；执行记录见 test-plan §9）**（第 1–6 轮设计评审意见已修订，最终 VERDICT: PASS；含 2026-12-20 补充「无 compaction 断档首条只读存量旧摘要」兜底，见 §2.2.6）
> 测试计划：`docs/design/compaction-history-fallback/test-plan.md`（L1 单测 / L2 接口级 / L3 隔离实例 / L4 真机 / L5 门禁）
> 关联：`docs/design/context-cache-layout/design.md`、`docs/design/session-handoff.md`、`docs/design/context-governance/worker-cost.md`
> 事故样本：2026-12-20 会话「西安射频测试薪资调研」（`3c5bc52f-f94d-4648-b71a-cab84e184677`），详见 §0

---

## 0. 背景与数据依据

### 0.1 线上现象（会话「西安射频测试薪资调研」）

- 12:35 用户发「给我做一个html 来说明后端和全栈的薪资吧…」时，距上一条 user 消息 80 分钟，超过 `chat.session_gap_minutes=30`。`computeWindowSize` 判定新 session：`SkipHistory=true`。
- 12:35:59 主循环请求 `messages` 只有 **2 条**（system + 当前 user），`messages.xml_context` 仅 234 字（`<current_datetime>` + `<user_query>`），没有任何旧对话。模型因此用 `fs__glob` / `fs__grep` / `shell` 在本地翻找数据，直到用户提醒后才回头。
- 该会话**没有任何 compaction 行**；旧实现中「新窗口首条注入最近 3 轮对话」的 `buildRecentUserPackets` 调用在 `6f7f4cc1`（cache-friendly resource layout 改造）中被删除，`RecentUserMessages` / `buildRecentUserPackets` 成为只写/只测不用的死代码。因此 30 分钟断档后主循环完全失忆。

### 0.2 线上老会话数据（2026-12-20 dump → `xhan_helper_test` 只读统计）

- 830 个有消息的主会话中：**48 个**历史请求 prompt 曾 > 150k tokens；**0 个主会话**有 compaction 行（现有 compaction 行均来自 worker 子会话）；
- 68 个主会话总字符数 > 150k，13 个 > 500k，3 个 > 100 万（最大「默认对话」11,381 条消息、738 万字符）。
- 结论：**不能把「没有 compaction」解释成「把全部旧消息全塞进主循环」**，也不能在主请求前偷偷做同步预压缩；老会话必须回落到现有 session/窗口逻辑，保持与上线前一致的行为。

### 0.3 本轮用户拍板

1. **主循环历史加载按有无合法 compaction 二选一**：
   - **有合法 compaction → 新逻辑**：取最新合法 compaction 的 `checkpoint + tail + through 之后消息`；不再按 `session_start_msg_id` 过滤/忽略旧 compaction，不再受 `SkipHistory` / 30 分钟断档 / 旧 session 起点影响；
   - **无合法 compaction → 回落老逻辑**：完整保留现有 `computeWindowSize` / session 窗口扩张 / `SkipHistory` 逻辑，并恢复（而非保留现有）`RecentUserMessages` 最近轮 `<recent>` 保底注入（当前渲染路径已在 `6f7f4cc1` 丢失，见 §1.2.2）；**不做「全量加载」也不做「请求前同步预压缩」**。
2. **后处理完全不动**：仍是 30 分钟空闲延迟任务 + session 时间窗口取消息，与 compaction 解耦；compaction 只影响发给模型的上下文，不删消息表。
3. **时间窗口与 compaction 的关系**：未压缩会话的主循环仍临时走老时间窗口（回退路径）；一旦有合法 compaction，主循环上下文只看 compaction。`window_size` / `session_start_msg_id` 继续原样写入，后处理与 `window_cost` 继续读它们。
4. **不改任何表结构 / 字段 / migration / 回填**，不删任何现有配置项（`history_rounds`、`recent_user_msgs`、`max_window_rounds`、`session_gap_minutes` 全保留）。
5. **不做**：请求前预算预压缩、无压缩全量历史加载、后处理 `DelayedTaskMeta` 首尾 ID 改造、压缩 `prev` 跨 session 合并改造以外的压缩语义扩展。
6. **无 compaction 的断档兜底：恢复存量旧摘要注入（2026-12-20 补充拍板）**：对「有旧摘要的老会话、上线后未压缩时继续聊」——没有合法 compaction 且 `SkipHistory=true`（30 分钟断档后的新 session 首条）时，除 `<recent>` 最近 3 轮外，再读取当前会话**存量最新一条 active `conversation_summaries`**（1 条，不限 `summary_attach_max_days` 3 天窗口）作为更早话题的导航级背景；**有合法 compaction checkpoint 时完全不注入旧摘要**（checkpoint 优先且覆盖更全）。`ConversationSummary` 已于 `6f7f4cc1` 下线（`SummaryWorker` 不再注册、停止写入），本次只读存量、不恢复写入、不新增同步/异步摘要生成，后处理 / 表结构不变。

### 0.4 非目标

- 不改主循环 / worker 的 thinking 与工具能力提示词（「做 HTML 应走灵阅 html 工具而非本地文件」另开一轮）；
- 不改 post-chat 的触发时机、worker 实现、`session_end` 延迟任务 meta；
- 不改 `window_cost` / `subagent_window_cost` 计算口径；
- 不改压缩阈值、`keep_tokens`、`max_output_tokens`、worker 续跑压缩逻辑；
- 不迁移 / 重写旧消息的 `window_size`、`session_start_msg_id`。

---

## 1. 现状梳理

### 1.1 主循环历史加载（当前代码）

`controller/chat.go`:

1. `wr := computeWindowSize(ctx, msgRepo, conv.ID, cfg)`：
   - 同会话最近一条 user 消息 `extra.window_size` 存在则作为 `lastWindow`，否则回退 `chat.history_rounds`（默认 10）；
   - 距上一条 user 消息 > `chat.session_gap_minutes`（30m）→ `WindowResult{Size:1, IsNewSession:true, SkipHistory:true}`；
   - 否则 `newWindow = lastWindow + 1`，`>= max_window_rounds`（800）时折半为 400；`SessionStartMsgID = GetSessionStart(lastUserMsg)`；
   - 无上一条 user 消息 → `WindowResult{Size:3, IsNewSession:true}`（首次会话）。
2. 若 `wr.SkipHistory && cfg.Chat.RecentUserMsgs > 0`：`ListRecentRounds(conv, 3)` → `ReduceRecentRounds` 得 `recentUserMsgs`。
3. `LoadHistory(ctx, HistoryLoadInput{ConvID, SkipHistory: wr.SkipHistory, WindowRounds: wr.Size, SessionStartMsgID: wr.SessionStartMsgID})`：
   - 先 `tryLoadCompactionHistory`：查最近 5 条 compaction，取最新 `through_msg_id` 物理存在的行；**若 `SessionStartMsgID` 晚于该 through 行，则忽略（旧 session 的 compaction 不用）**；
   - `SkipHistory` → 返回空；
   - 否则 `loadFallbackHistory`：`ListRecentRounds(conv, WindowRounds)` 每轮 `FlattenRound` 后 `BuildMessagesForFlash`。
4. `RunRequest` 携带 `Window: wr`、`RecentUserMessages: recentUserMsgs`、`CompactionCheckpoint: loaded.Compaction != nil`。
5. `orchestrator_context.go::prepareUserMsg` 把 `window_size` / `session_start_msg_id` 写入每条 user 消息 `extra`。

### 1.2 已确认的缺口

1. **有 compaction 时旧 session 仍会失忆**：断档 >30m 时 `SkipHistory=true` 直接返回空，即使历史上有合法 compaction 也不加载；`tryLoadCompactionHistory` 还会按 `SessionStartMsgID` 忽略旧 session 的 compaction。新逻辑要求 compaction 成为会话级唯一上下文来源，不受 session 边界约束。
2. **无 compaction 时最近对话注入丢失**：`6f7f4cc1` 把旧 `zoneFresh = append(zoneFresh, buildRecentUserPackets(req.RecentUserMessages)...)` 从 `buildUserMessage` 删除后，`RecentUserMessages` 仍由 controller 计算、`RunRequest` 仍传递，但无任何渲染路径；`buildRecentUserPackets` / `ReduceRecentRounds` / `RecentPacket` 仍在但无调用。`ctxflow` 的 `typeOrder` 也缺少 `TypeRecent`（`FormatResourceZone` 的 `zoneTypeOrder` 有），即便直接塞进 `FormatUserMessage` 的 packets 也会被静默丢弃——这是恢复时容易踩的坑。
3. **存量老摘要未被主循环使用**：`6f7f4cc1` 已在资源区重写的同时下线 `ConversationSummary` 的创建/注入（`appinit/agents.go:133-139` 的 `PostChatWorkerGroup` 只注册 `EventWorker` 与 `profileWorker`；`buildSummaryPackets` / `buildStickyResourceXML` 无生产调用），`conversation_summaries` 仅剩历史存量行。用户补充拍板：对「已有存量旧摘要的老会话、上线后未压缩时继续聊」在无 compaction 断档首条做只读兜底注入（不恢复 `SummaryWorker` 写入），有 checkpoint 时不注入。

### 1.3 压缩相关现状

- 自动压缩：每轮结束后 `maybeTriggerAutoCompactionForTurn` 取最终 assistant 的 `usage` 总 tokens，`>= compaction.threshold_tokens`（150000）则后台压缩（`startAutoCompaction`，warm snapshot 路径）；失败 10 分钟 per-conv 冷却。
- `executeCompaction`：
  - 读取会话全部 renderable 消息；查最近 5 条 compaction，**只接受 `sessionStart` 不晚于 through 的「同 session prev」**；找不到则 `prev=nil`；
  - 自动压缩按 `throughMsgID` 钉死边界；手动取最后安全边界；overflow 取当前轮 user 之前；
  - `buildCompactionResourceSnapshot`：有 prev 继承 `resource_extra` 并从 `prev.through` 扫描；无 prev 用默认基线并**只从 `sessionStart` 扫描消息 `extra.resource_inject`**；
- overflow：`recoverMainOverflow` 在 provider 报上下文超限时同步压缩当前轮之前历史并重载重试一次；当前 `req.Window.SkipHistory` 为 true 时直接放弃恢复。

### 1.4 后处理与时间窗口现状

- `CronRunner.NotifySessionEnd`：每轮聊完入队去重 `session_end` 延迟任务，`session_gap_minutes`（30m）空闲后执行；
- `PostChatWorkerGroup.Process`：读 `lastMsg` 的 `extra.session_start_msg_id` → 找到本轮空闲窗口起点 → `ListChatMessagesBetween(start, end)` → 分发给 `EventWorker`、`UserProfileWorker`；无痕会话先判 `IsEphemeral` 走销毁；
- `conversation_usage.go`：`window_cost` 以最新 user 消息的 `session_start_msg_id` 对应消息时间为窗口起点；
- 以上本轮全部不变。

### 1.5 ConversationSummary（存量老摘要）现状

- **已停止写入**：`6f7f4cc1` 之后 `ConversationSummary` 已下线——`server/internal/appinit/agents.go:133-139` 的 `PostChatWorkerGroup` 只注册 `EventWorker` 与 `profileWorker`，`SummaryWorker` 不再注册（`NewSummaryWorker` 无生产调用）；`conversation_summaries` 不再产生新行，只剩历史存量可读。事故会话的 Session A（12-20 11:15）晚于 `6f7f4cc1`（00:15），**不会**有 Session A 的摘要。
- **存量行怎么来的（历史口径）**：旧 `SummaryWorker` 在 `session_end`（最后消息 + `session_gap_minutes` 30m 后）触发，先 `summaryRepo.GetLatest(convID)` 读上一条 active 摘要，把 `previous_summary` 与当前 session 的 user+assistant 对话交给 Flash 合并生成摘要，`saveSummary` 写入新 active 行（`cover_from/to` 为当前 session 首/尾消息，`parent_summary_id` 指向上一条）并把旧行标 `superseded`。
- **内容是导航级**：旧 prompt 要求「只记录话题流、分岔和结论方向，不记录具体事实细节」「300 字以内」「旧话题可淡出或删除」。因此存量摘要只能提示更早聊过什么方向，不能替代 compaction checkpoint 的详细摘要。
- **读取口径**：repo 已有 `GetLatest(ctx, convID)` 取会话最新 active 摘要；旧 `summary_attach` 用的 `ListByTimeRange` 带 `summary_attach_max_days=3` 天窗口且不区分 status，本轮不沿用（隔几天回来续聊反而最需要老摘要）。本次兜底只读存量 active 摘要——不恢复 `SummaryWorker`、不新建/回填行、不依赖后台任务是否运行。
- **可用性**：存量摘要可能不存在、也可能滞后任意多轮（不含最近会话）；没有或过旧时按现有值 best-effort 注入或跳过，只靠 `<recent>` 兜底，绝不新增同步/异步生成。

---

## 2. 方案设计

### 2.1 主循环历史加载：compaction 优先，无合法 compression 回落旧逻辑

改动 `server/internal/agent/history_loader.go`：

```go
// 伪代码，保留现有函数拆分与错误处理
func (o *Orchestrator) LoadHistory(ctx, in HistoryLoadInput) (HistoryLoadResult, error) {
    // 1. 先找最新合法 compaction（不管 SkipHistory / SessionStartMsgID）
    if o.compRepo != nil && o.subMsgRepo != nil {
        if res, ok, err := o.tryLoadCompactionHistory(ctx, in); err != nil {
            return ..., err
        } else if ok {
            return res, nil
        }
    }
    // 2. 没有任何合法 compaction → 完全回落旧逻辑
    if in.SkipHistory {
        return HistoryLoadResult{}, nil
    }
    return o.loadFallbackHistory(ctx, in) // 老逻辑：主循环 ListRecentRounds(WindowRounds)；worker AllNormal 全量
}
```

具体变化：

1. **移除 `SkipHistory` 早退位于 compaction 查询之前**：只要存在合法 compaction，即使当前消息处于 30 分钟断档后的新 session（`SkipHistory=true`），也返回 `checkpoint + tail + through 之后消息`；`SkipHistory` 只在「没有任何合法 compaction」时生效。
2. **`tryLoadCompactionHistory` 去掉 `SessionStartMsgID` 读取与「旧 session 忽略」判断**（`GetByIDAnyStatus(SessionStartMsgID)` 与 `msgCoordAfter(sessionStart, throughRow)` 分支删除）；仍保留「最近 5 条中跳过 `through_msg_id` 物理缺失的损坏行、往前找上一条合法行」的既有修复语义。
3. **`HistoryLoadInput` 删除 `SessionStartMsgID` 字段**（loader 不再使用；controller 的 `WindowResult.SessionStartMsgID` 保留用于写 `messages.extra` / 后处理）。
4. **`HistoryLoadInput` 其余字段保留**：`SkipHistory`、`WindowRounds`、`AllNormal` 继续服务无 compaction 的老路径与 worker：
   - 主循环无 compaction：`SkipHistory=true` → 空历史（随后 `<recent>` + 旧摘要兜底注入，见 §2.2）；`SkipHistory=false` → `ListRecentRounds(conv, WindowRounds)` 老窗口扩张逻辑不变；
   - worker 无 compaction：`AllNormal=true` → `ListRenderableMessages` 全量正常消息，不变。
5. `Loaded.Compaction != nil` 仍由 controller 传入 `RunRequest.CompactionCheckpoint` 与 `CompactionResourceExtra`。
6. **`controller/chat.go` 调整 recent 查询时机**：先 `LoadHistory` 得到 `loaded`，仅当 `wr.SkipHistory && cfg.Chat.RecentUserMsgs > 0 && loaded.Compaction == nil` 时才 `ListRecentRounds(conv, cfg.Chat.RecentUserMsgs)` + `ReduceRecentRounds`；避免有 compaction 且断档时白白查询/构造最近 3 轮（含大工具结果）。原有查询错误处理（log + 500）不变。旧摘要查询在 orchestrator 内完成（见 §2.2.6），controller 无新增查询。
7. `computeWindowSize` / `window_size` / `session_start_msg_id` / `max_window_rounds` / `history_rounds` / `session_gap_minutes` 全部保留原样；每条 user 消息仍照旧写入这些 extra 字段。

### 2.2 无 compaction 回落时恢复 `<recent>` 注入 + 旧摘要兜底（修复 `6f7f4cc1` 回归）

目标：无 compaction 的会话在 30 分钟断档（`IsNewSession=true, SkipHistory=true`）后的第一条消息，把 `RecentUserMessages`（`recent_user_msgs=3` 轮：user 原文 + 该轮最后一条非 tool-call assistant 最终文本，单条截断 `chat.recent_max_chars` 字，默认 2000，<0 不裁剪）重新注入当前 user 消息的 XML 上下文，**仅当 `!req.CompactionCheckpoint`**；同一场景（`!CompactionCheckpoint && IsNewSession && SkipHistory`）下若当前会话库里已有存量 active `ConversationSummary`，再注入最新 1 条老摘要（§2.2.6），与 `<recent>` 互补：老摘要给更早话题方向，recent 给最近几轮的原文细节。

具体改动：

1. `server/internal/agent/ctxflow/blocks.go`：
   - `typeOrder` 增加 `TypeRecent`（放在 `TypeSummary` 之后、`TypeHistory` 之前，与 `zoneTypeOrder` 的 profile/summary/recent/event/memory/note 顺序一致）；否则 `FormatUserMessage` 的 `typeRank` 查不到 recent，会静默丢弃。
   - 保持 `recentBlock` / `buildRecentBlock` / `RecentPacket` / `sortPacketsByType(TypeRecent)` 不变（按输入时间正序不重排）。
2. `server/internal/agent/orchestrator_context.go::buildUserMessage`：
   ```go
   if !req.CompactionCheckpoint && req.Window.IsNewSession && len(req.RecentUserMessages) > 0 {
       packets[ctxflow.TypeRecent] = buildRecentUserPackets(req.RecentUserMessages, o.recentMaxChars)
   }
   if !req.CompactionCheckpoint && req.Window.SkipHistory {
       // 存量旧摘要兜底：见本节第 6 条（GetLatest active → TypeSummary；无/出错/未接线跳过）
   }
   ```
   `FormatUserMessage` 会把 `<recent description="...">` 块按 `typeOrder` 渲染在 `<current_datetime>` / `<user_query>` 之前。
3. 冻结与重放：当前 user 消息 `XMLContext` 照旧 `SetEnvelopeV(userMsg, 1)`，`<recent>` 随 `xml_context` 冻结保存并在后续同窗口历史中按 `envelope_v=1` 原字节重放；**不写入 `messages.extra.resource_inject`**。
   - 与 `6f7f4cc1` 前旧实现的差异：旧实现是把 recent 作为 `zoneFresh` 放进 `<resource_zone>`，随 `MergeResourceZone` 每轮增量携带，当时仅受 `resourceZoneEnabled` 开关门控（`BudgetResourceZone` 的 `zoneBudgetOf` / `budgetTypePriority` 不含 recent，不会被预算裁剪）；资源区改造后小资源区改为冻结 `resource_inject`，`buildUserMessage` 不再 merge 上一条 XML。本次恢复改为在**当前 user 顶层 XML**（与 `current_datetime` / `notice` / `user_query` 同级）由 `FormatUserMessage` 渲染，仅靠 `envelope_v=1` 冻结重放，不再有「资源区增量携带」。
   - 不按 `resource_zone.enabled` 门控：该开关在 `6f7f4cc1` 后的资源区小注入路径已无消费者（`resourceZoneEnabled` 字段仅赋值不被读取；profile 已由 PromptBuilder system 资源前缀注入，summary 不再走资源区/sticky——仅 §2.2.6 无 compaction 断档首条顶层兜底注入存量旧摘要，`buildStickyResourceXML` 已无生产调用），因此 `resource_zone.enabled=false` 时 recent（及存量旧摘要）仍注入（recent 3 轮 × `chat.recent_max_chars` 默认 2000 字上限，量小）。
   - `ctxflow.ParseResourceZone` 的 `zoneContainer` 仍含 `Recent` 字段，`orchestrator.go:442` 也仍会把上一条 user XML 解析进 `PrevZonePackets`；该字段当前无消费者，暂无功能影响（不属本轮清理范围）。
4. 旧条件语义：
   - `IsNewSession=true` 且 `SkipHistory=false` 的「会话第一条消息」（无上一条 user 消息）`RecentUserMessages` 为空，不注入空 `<recent>`；
   - 有 compaction 的会话即使 `Window.IsNewSession=true` 也不注入 recent（由 `CompactionCheckpoint` 门控）；
   - 无 compaction 且 `SkipHistory=false` 时 controller 不构建 recent，`RecentUserMessages` 为空，不注入。
5. 同步更新过时注释（`RecentUserMessages`、`recentBlock`、`buildRecentUserPackets` 描述注明的「资源区增量携带」语义改为「当前 user XML 注入 + envelope 冻结重放」），不新增字段/配置。
6. **存量旧摘要兜底注入（无 compaction 专用，2026-12-20 补充）**：
   - **门控**：独立判断 `!req.CompactionCheckpoint && req.Window.SkipHistory`（不依赖 `SkipHistory ⇒ IsNewSession` 的隐含不变量；`SkipHistory=true` 仅由 30 分钟断档产生，会话第一条消息 `SkipHistory=false` 不查）；有合法 compaction 的会话即使库里存在存量老摘要也不注入（checkpoint 已包含更完整的总结 + tail，**有压缩后的 checkpoint 就不用管这个**）；连续会话 / 会话第一条消息不查询也不注入，避免无谓 DB 查询。
   - **选条**：在 `buildUserMessage` 内查 `o.summaryRepo.GetLatest(ctx, req.ConversationID)`（`summaryRepo` 已有注入，不新增 `RunRequest` 字段、不改 controller、不新增 repo 方法）：只取当前会话**最新 1 条 active** 存量摘要、不限时间——**不用** `ListByTimeRange` / `summary_attach_max_days=3` 天窗口（隔几天回来续聊反而最需要它），也不做 `summary_attach_count` / `summary_dedup_threshold` 去重逻辑。存量行由旧 `SummaryWorker` 增量合并产生（现在已停写），最新 active 即当时累积摘要，不注入旧 `superseded` 版本。
   - **渲染与描述**：复用现有 `ctxflow.TypeSummary` / `summariesBlock`（`FormatUserMessage` 已支持，无需新 block 类型）：构造 `retrieval.ContextPacket{ID: s.ID, Type: ctxflow.TypeSummary, Text: s.SummaryText, Score: 1.0, Meta: retrieval.SummaryMeta{SummaryID, SummaryText, ConversationID, CoverFromMsgID, CoverToMsgID, ParentSummaryID, Topics, CreatedAt, Description: retrieval.DescFallbackSummary}}` 放进 `packets[ctxflow.TypeSummary]`；字段顺序沿用 `buildSummariesBlock` / 确定性排序。**不复用 `DescSummary` 文案**：原 `DescSummary` 写「覆盖用户最近几天的所有会话」「可用 get_summary 工具追溯」，与本路径（只注入当前会话 1 条存量摘要、不限时间、主循环固定工具集没有 `get_summary`）不符；在 `retrieval.SummaryMeta` 新增 `Description string`（空=沿用 `DescSummary`，不影响检索/旧路径与 `unified_search_test.go:382` 对 `DescSummary` 的断言），`buildSummariesBlock` 若 `meta.Description != ""` 则用它，新增 `retrieval.DescFallbackSummary` 文案：「本会话更早对话的存量导航级摘要（只记话题方向、不含事实细节，可能已过时；具体以最近对话与用户最新陈述为准）」。
   - **顺序**：`typeOrder` 已有 `TypeSummary`，`TypeRecent`（§2.2.1）加在它之后 → 当前 user 顶层 XML 输出 `<summaries>`（更早话题）→ `<recent>`（最近 3 轮原文）→ `<current_datetime>` / `<notice>` / `<user_query>`。
   - **冻结/重放**：与 recent 相同，只写当前 user 顶层 XML；`envelope_v=1` 冻结，后续历史原样重放；不写 `resource_inject`、不进 system prompt、不参与资源区预算；**不按 `resource_zone.enabled` 门控**（与 recent 一致，关闭时仍注入）；后续非新 session 轮次不 fresh 重复注入（历史重放里已有）。下一次断档新 session 首条再 `GetLatest` 取存量最新 active（若仍在）。
   - **失败降级**：`o.summaryRepo == nil` 时复用现有 `buildSummaryPackets` 做法打 WARNING 日志后跳过（不静默；生产由 appinit 注入，测试夹具未接不影响）；`GetLatest` 报错就地 `log.Printf` 一次后跳过、聊天继续（可选兜底增强，不 500）；`SummaryText` 去空白后为空不注入空块；不因读不到摘要而同步/异步生成，存量摘要停写前留下的旧值也不阻断主流程。
   - **不改**：`summary_worker.go`（不重新注册 `NewSummaryWorker`，`6f7f4cc1` 已下线）、`post_chat_group.go`、`conversation_summary_repo.go`、配置、`buildSummaryPackets` / `buildStickyResourceXML` 旧死代码保持现状（后续独立清理）；`summary_attach_count` / `summary_attach_max_days` / `summary_dedup_threshold` 配置继续保留但不参与本路径。

### 2.3 压缩逻辑改为会话级（配合「有 compaction 走新逻辑」）

改动 `server/internal/agent/compaction.go`、`compaction_flow.go`、`compaction_resource.go`：

1. **`compactionJob` 删除 `sessionStartID`**；`executeCompaction` 删除：
   - 按 `job.sessionStartID` 查 `sessionStart` 消息；
   - 选择 `prev` 时 `sessionStart != nil && msgCoordAfter(sessionStart, throughRow)` 则跳过的「同 session prev」限制。
   - `prev` 统一变为「最近 5 条中最新一条 `through_msg_id` 物理存在的合法 compaction」；损坏行跳过、继续往前找；找不到则 `prev=nil`。与 `tryLoadCompactionHistory` 的选取口径保持一致（最近 5 条上限不变，第 6 条及更早历史 compaction 不参与查找）。
2. **修正 `prev.TokensAfter >= autoThreshold` 自动跳过守卫（去掉同 session 限制后不能变成会话级永久锁死）**：
   - 现状：`executeCompaction` 在自动模式（非 overflow）下，若 `prev != nil && prev.TokensAfter >= autoThreshold` 直接返回 `ErrAutoCompactionSkip`。旧逻辑每个新 session 选不到旧 prev 后可以解封；新逻辑 prev 是会话级最新合法行，一旦 `TokensAfter` 超阈值（如 dev `threshold_tokens=40000` 而摘要上限 32000 token / `resource_extra` 50000 runes 导致 `TokensAfter` 越线），之后所有自动压缩都会被永久跳过。
   - 新守卫：当 `prev != nil && prev.TokensAfter >= autoThreshold`（自动、非 overflow）时，**不再无条件跳过**；计算 `prev.through`（不含）→ 本次 `throughMsg`（含）之间新增可渲染消息的估算 tokens：
     - **必须按坐标过滤** `msgCoordAfter(m.CreatedAt, m.ID, prevThrough.CreatedAt, prevThrough.ID)` 计算（用 `snapshotUpTo` 过滤或 DB 查询均可），**不能按 slice index / ID 在 `snapMsgs` 里查找**——`prevThrough` 来自 `GetByIDsAnyStatus`，可能是软删/隐藏行（status≠1），不会出现在 `snapMsgs` / `snapshotUpTo` 中。
     - 节流阈值取 `max(o.compactionKeepTokens, autoThreshold/4)`（不新增配置；dev `keep_tokens=300`、`threshold_tokens=40000` 时阈值为 10000，避免退化为每轮小增量都压缩；生产 150k 时为 37500）：
       - 新增量 `< growthThreshold` → 返回 `ErrAutoCompactionSkip`（避免同一大 checkpoint 下每轮小增量都触发压缩）；
       - 新增量 `>= growthThreshold` → 正常执行本次自动压缩（压缩后新行的 `TokensAfter` 若仍超阈值，同样按新增量节流，最多每积累 `growthThreshold` 新内容压一次）。
   - 正常配置（`threshold_tokens` 150k 大于 `TokensAfter` 常见值）不触发该守卫，行为不变；`ErrNothingToCompact`（prev 已覆盖本轮 through）判断仍在此之前；手动 / overflow 不受该守卫影响。
3. **`buildCompactionResourceSnapshot` 去掉 `sessionStart` 参数**：无 prev（首次压缩）时扫描全部 `snapMsgs`（会话起点 → through）里的 `extra.resource_inject`；有 prev 的继承/增量扫描路径不变。
4. 调用方清理：
   - 手动压缩 `CompactConversationNow`：删除 `ListRecentUserMessages` 取 `sessionStart` 的逻辑及 `job.sessionStartID`；
   - 自动压缩 `maybeTriggerAutoCompactionForTurn` / `triggerAutoCompactionIfNeeded` / `triggerAutoCompactionWithThreshold` / `startAutoCompaction`：删除 `sessionStartID` 参数计算与透传；`estimateEffectiveHistoryTokens` 的 `HistoryLoadInput` 仅保留 `ConvID`、`SkipHistory`、`WindowRounds`（与无 compaction 老路径一致，不再传 `SessionStartMsgID`）；
   - overflow `recoverMainOverflow`：删除 `job.sessionStartID`；重载 `LoadHistory` 传 `ConvID`、`SkipHistory`、`WindowRounds`；**溢出门禁调整**：
     ```go
     // 老逻辑：SkipHistory 新窗口首条不压旧上下文；
     // 但若本轮已加载 compaction checkpoint（req.CompactionCheckpoint），断档新 session
     // 也必须允许同步压缩重试。
     if ... || (req.Window.SkipHistory && !req.CompactionCheckpoint) {
         return false
     }
     ```
     重载成功得到 checkpoint 时同步置 `req.CompactionCheckpoint = true`（保持该标志与实际已加载历史一致；当前 `buildUserMessage` 在 ReAct 循环前只执行一次、重载后无消费者，置位为防御未来消费者误用）。
5. 自动压缩触发条件、阈值、后台 goroutine、失败冷却、`maybeCompactWorkerResumeHistory`、worker 续跑压缩阈值不变（除 §2.3.2 的高 `TokensAfter` 节流修正）。现有无 compaction 会话在连续聊天把老窗口扩张到 150k 后，下一轮结束后照常触发后台自动压缩；写出的 compaction 行从下一条消息起被 loader 按新逻辑消费。

### 2.4 后处理 / usage / 配置保持不变

- `PostChatWorkerGroup`、`CronRunner`、`DelayedTaskMeta`、`session_end` 任务、`session_gap_minutes`、`computeWindowSize`、`messages.extra.window_size` / `session_start_msg_id` 的写入与读取全部不动；
- `conversation_usage.go` 的 `window_cost` 仍按最新 user 消息 `session_start_msg_id` 起算；
- `server/conf/config.yaml` 的 `history_rounds`（10）、`recent_user_msgs`（3）、`max_window_rounds`（800）、`session_gap_minutes`（30）及 `compaction.*` 全部保留，无配置变更。

---

## 3. 数据字段与兼容性

**结论：0 张表结构变更、0 个字段新增/删除/改名、无 migration、无数据回填。**

| 表 | 字段 | 变化 |
|---|---|---|
| `conversations` | 全部 | 不变 |
| `messages` | `extra.window_size` | 继续原样写入（老窗口扩张回退路径） |
| | `extra.session_start_msg_id` | 继续原样写入（压缩前回退窗口、后处理 session 窗口、usage 窗口起点） |
| | `xml_context` | 结构不变；仅「无 compaction + 断档新 session 首条」重新包含 `<recent>` 块与（若存在 active 摘要）`<summaries>` 块（`envelope_v=1` 冻结，后续重放原字节；顺序 summary → recent → datetime/notice/user_query） |
| | `extra.envelope_v` / `resource_inject` / `usage` | 不变 |
| | 其他字段 | 不变 |
| `conversation_summaries` | 全部列 | 表/字段不变；只读存量：无 compaction 断档首条 `GetLatest` 取最新 active 1 条注入（不限 3 天窗口）；有 compaction 不读；`SummaryWorker` 已于 `6f7f4cc1` 下线，不恢复写入 |
| `conversation_compactions` | 全部列 | 列与类型不变；语义变化：最新合法行成为会话级唯一 checkpoint 边界（不再被旧 session 过滤）；`resource_extra` 首次压缩从会话起点扫描 |
| `delayed_tasks` | `task_meta`（`{conv_id,last_msg_id}`） | 不变；后处理仍走旧时间窗口 |
| `llm_cost_details` | 全部 | 不变；`window_cost` 仍按时间窗口 |

旧数据兼容：

- 老消息的 `window_size` / `session_start_msg_id` 若存在直接沿用；若缺失，`computeWindowSize` 回退 `history_rounds` 的行为不变；
- 已有 compaction 行（目前均为 worker 子会话）按新语义直接读取；
- 存量 active `conversation_summaries` 行直接读取（`GetLatest`，不限创建时间；`SummaryWorker` 已停写，不会新增）；会话没有存量摘要/摘要为空则只注入 `<recent>`，无 migration、不回填；
- 老主会话无 compaction 时行为与上线前一致（恢复 `<recent>` 注入与断档首条存量旧摘要只读兜底）；有合法 compaction 的老会话以 checkpoint 为准，不注入旧摘要。

---

## 4. 行为矩阵

| 场景 | 主循环 LoadHistory | `<recent>` / 老摘要注入 | 压缩 prev / resource 扫描 | 后处理 / 窗口字段 |
|---|---|---|---|---|
| 有合法 compaction，间隔 ≤30m | checkpoint + tail + through 后消息 | 都不注入（`CompactionCheckpoint=true`） | 全会话最新合法 compaction；首次压缩扫描会话起点 | 字段照常写入；后处理/usage 仍用时间窗口 |
| 有合法 compaction，间隔 >30m（`SkipHistory=true`） | **仍** checkpoint + tail + through 后消息（不再返回空） | 都不注入（checkpoint 优先，旧摘要也不读） | 同上 | 同上（本条 `window_size=1`、新 `session_start_msg_id`） |
| 无 compaction，间隔 >30m | `SkipHistory=true` → 空历史 | **注入**最近 3 轮 user/最终 assistant（`<recent>`，默认 2000 字/条，`chat.recent_max_chars` 可配）；若库里有当前会话存量最新 active 旧摘要，再注入 1 条 `<summaries>`（在 `<recent>` 之前；无摘要/读失败则不注入） | 下次压缩 `prev=nil`，账号/资源扫描会话起点 | 字段照常写入 |
| 无 compaction，间隔 ≤30m | `ListRecentRounds(window_size)` 老逻辑（逐轮 +1，800 折半 400） | 都不注入（窗口已有真实历史） | 同上 | 同上 |
| 最新 compaction 行损坏（through 缺失） | 往前找上一条合法行；**最近 5 条内均无合法行** → 回落无 compaction 老逻辑（含 SkipHistory/recent；第 6 条及更早不查找） | 仅在回落且 `SkipHistory=true` 时注入 `<recent>` +（若有）存量最新 active 旧摘要 | 压缩时同样跳过损坏行（5 条内） | 同上 |

---

## 5. Corner cases（设计已考虑）

1. **有 compaction + 断档 + `SkipHistory=true`**：loader 先查 compaction 再判 `SkipHistory`；`recentUserMsgs` 查询移后并限定 `loaded.Compaction == nil`；orchestrator 注入再受 `!req.CompactionCheckpoint` 门控，三重保证不误用旧窗口也不丢 checkpoint。
2. **`FormatUserMessage` 静默丢 recent**：必须把 `TypeRecent` 加入 `typeOrder`（当前缺失），并加单测断言 `<recent>` 块真实出现在输出且位于 `<current_datetime>` 之前；`TypeSummary` 已存在，与老摘要同时注入时 `<summaries>` 位于 `<recent>` 之前。
3. **旧 `<recent>` 的体积/截断**：沿用 `ReduceRecentRounds` 规则（user 原文 + 最后一条非 tool-call assistant；单条 `recentText` 按 `chat.recent_max_chars` 截断，默认 2000 字、`<0` 不裁剪；无 tool 中间消息）；`recent_user_msgs=3` 不变。
4. **最近 5 条内没有合法 compaction 行**：loader 在 `ListRecentByConversation(..., 5)` 内跳过损坏行后仍无合法行 → 回落到无 compaction 老路径；后续压缩 `prev` 同样只在最近 5 条内跳过损坏行（找不到则 `prev=nil`），保持 loader 与 `executeCompaction` 选取口径一致（更早的第 6 条及以前不查找，维持既有 5 条上限）。
5. **compaction 存在但相隔断档后的新 user 消息**：写入 `window_size=1` / 新 `session_start_msg_id` 不影响主循环（compaction 优先），也不影响后处理（时间窗口重置）和 usage（本窗口消费重新计）——这是保留时间窗口的既定语义。
6. **overflow**：无 compaction 的 `SkipHistory` 首条仍按老逻辑不恢复；已加载 compaction checkpoint 的会话（即使 `SkipHistory=true`）允许 overflow 同步压缩并重试；重载 `LoadHistory` 会重新命中最新 compaction，并同步把 `req.CompactionCheckpoint` 置 true。
7. **老会话首次自动压缩**：老逻辑下 30 分钟断档每次都会重置 `window_size=1`；如果用户总是断档单发，窗口可能永远到不了 150k，继续走老逻辑（已知且接受）；一旦某次连续聊到阈值、压缩成功，下一条消息起走新逻辑，哪怕后续再断档也加载 checkpoint。
8. **手动压缩**：`CompactConversationNow` 也会写合法 compaction 行，下一条消息起走新逻辑；首次无 prev 时资源扫描覆盖整个会话。
9. **worker 子会话**：`AllNormal=true` 无 compaction 时仍全量正常消息；有 compaction 时 checkpoint 行为不变；移除 session 过滤对 worker 无影响（worker 从不传 `SessionStartMsgID`）。
10. **后处理解耦**：`PostChatWorkerGroup` / `DelayedTaskMeta` / `session_end` 完全未改；compaction 不删消息，是否有 compaction 都不阻断后处理。
11. **`window_cost` 与 compaction 不完全同步**：`window_cost` 仍是时间窗口口径（用户确认保留时间窗口逻辑），有 compaction 且断档后语义仍是「本时间窗口花费」，不做改动。
12. **缓存稳定性**：`<recent>` 与旧摘要 `<summaries>` 仅出现在无 compaction 的断档新 session 首条 user 消息里（动态内容区），system prompt + tools 字节不变；有 compaction 会话请求的 checkpoint 为既有确定性渲染。
13. **高 `TokensAfter` 下自动压缩不永久锁死**：`prev.TokensAfter >= autoThreshold` 时改用「prev.through → 本次 through 新增消息按坐标估算 tokens >= `max(compaction.keep_tokens, autoThreshold/4)`」才继续压缩、否则跳过；避免会话级 prev 后永久跳过或每轮重复压缩；需覆盖跨断档+高 `TokensAfter`、dev `keep_tokens=300` 小增量仍 skip、`prev.through` 为软删行时坐标过滤正确的用例。
14. **存量旧摘要的可用性/滞后**：`6f7f4cc1` 已下线 `SummaryWorker`（`PostChatWorkerGroup` 只注册 `EventWorker` / `profileWorker`），`conversation_summaries` 不再新增；事故会话 Session A（12-20 11:15）晚于 `6f7f4cc1`（00:15），没有摘要。兜底只读存量 active：可能缺失，也可能滞后任意多轮（不含最近会话/最近几轮）；`GetLatest` 返回 nil 或旧值都按 best-effort 注入或跳过，只靠 `<recent>`；不因读不到摘要而同步/异步生成、不依赖后台任务开关。
15. **存量旧摘要的质量/选条/体积/描述**：存量行由旧 `SummaryWorker` 产生，定位是导航级（prompt 要求 300 字以内、只记话题流/分岔/结论方向、不记具体事实细节、合并时旧话题可淡出）；只取 `GetLatest` 最新 active 1 条（旧 worker 已增量合并，旧 `superseded` 行不再注入），无 3 天时间窗口限制，通常约 300 字；旧 worker 无硬截断，本轮不新增截断。它只做「更早话题地图」，具体事实由最近 3 轮 `<recent>` 原文与用户当前消息承担；有 checkpoint 时完全不注入旧摘要，不能当 checkpoint 用。渲染用 `SummaryMeta.Description = retrieval.DescFallbackSummary` 专属描述，避免 `DescSummary` 的「最近几天所有会话 / get_summary 工具」误导主循环（`DescSummary` 本身不改）。
16. **旧摘要注入的门控/顺序/降级**：仅在 `!CompactionCheckpoint && SkipHistory`（无 compaction 的断档新 session 首条，独立判断）时查询并注入；与 recent 同层写当前 user XML 顶层并由 `envelope_v=1` 冻结重放，不写 `resource_inject`、不进 system prompt / 资源区预算，不按 `resource_zone.enabled` 门控；后续非新 session 轮次不 fresh 重复注入（历史重放里已有）。`summaryRepo == nil` 打 WARNING 后跳过（与现有 `buildSummaryPackets` 一致，不静默），`GetLatest` 出错日志后跳过、不返回 500；摘要文本空白不渲染空 `<summaries>` 块。

---

## 6. 涉及文件

| 文件 | 改动 |
|---|---|
| `server/internal/agent/history_loader.go` / `history_loader_test.go` | compaction 查询移至 `SkipHistory` 之前；删 `SessionStartMsgID` 字段/旧 session 忽略分支；保留 5 条内损坏跳过；旧 fallback/AllNormal 不变；`TestLoadHistory_SessionBoundary` 与 Edge 中「old session ignored / load session start message」断言删除或改为「compaction 跨旧 session 仍生效」；新测试 |
| `server/internal/controller/chat.go` / 控制器测试 | 删除调用 `LoadHistory` 时传入的 `SessionStartMsgID: wr.SessionStartMsgID`（字段删除后编译要求）；`recentUserMsgs` 查询移到 `LoadHistory` 后，仅 `loaded.Compaction == nil` 时执行；不改变错误响应/SSE 流程。新增控制器分支测试：`SkipHistory+compaction` 不查/不带 recent、`SkipHistory`+无 compaction 注入 recent、`ListRecentRounds` 报错返回 500（旧摘要查询在 orchestrator，controller 无新增） |
| `server/internal/agent/orchestrator_context.go` / 对应测试 | `buildUserMessage` 在 `!req.CompactionCheckpoint && req.Window.IsNewSession` 时放 `buildRecentUserPackets` 到 `ctxflow.TypeRecent`；在 `!req.CompactionCheckpoint && req.Window.SkipHistory` 时按 §2.2.6 用 `summaryRepo.GetLatest` 取存量最新 active 旧摘要 1 条构造 `ctxflow.TypeSummary` packet（无限时窗口、带 `DescFallbackSummary`；`summaryRepo == nil` 打 WARNING 跳过，`GetLatest` 报错日志后跳过，空白跳过） |
| `server/internal/agent/ctxflow/blocks.go` / `blocks_test.go` | `typeOrder` 加入 `TypeRecent`；`buildSummariesBlock` 支持 `meta.Description` 非空覆盖默认 `DescSummary`；同步 `recentBlock` 旧注释（资源区增量携带 → 当前 user XML 注入）；补 `FormatUserMessage` 渲染 `<recent>`、`<summaries>`（含 fallback 描述）及顺序（summary → recent → current_datetime）测试，以及 `resource_zone.enabled=false` 语义说明 |
| `server/internal/agent/retrieval/types.go` / `context_sources.go` / `retrieval` 测试 | 新增 `DescFallbackSummary` 常量与 `SummaryMeta.Description`（空=沿用 `DescSummary`）；**不改 `DescSummary`**（保持 `unified_search_test.go:382` 既有断言），补 fallback 描述单测 |
| `server/internal/agent/compaction.go` / `compaction_flow.go` / `compaction_resource.go` / `compaction_resource_test.go` / `compaction_flow_test.go` / `history_loader_test.go` | 删 `sessionStartID` / 同 session prev 过滤 / resource 扫描 sessionStart 过滤；prev 取最新合法；`TokensAfter>=autoThreshold` 自动跳过改为按「`prev.through`（不含）→ 本次 `through`（含）新增消息用 `msgCoordAfter` 坐标过滤估算 tokens >= `growthThreshold = max(compaction.keep_tokens, autoThreshold/4)`」节流；overflow 门禁改为 `(SkipHistory && !CompactionCheckpoint)` 并同步置 `req.CompactionCheckpoint=true`；`compaction_resource_test.go:96` 的 `sessionStartID` 入参与「pre-session message must not be scanned」断言改为扫描会话起点并包含旧消息；`compaction_flow_test.go` 的 `triggerAutoCompaction*`/`startAutoCompaction` 调用签名与用例更新 |
| `server/internal/agent/orchestrator_history.go` | 注释同步（不删 `ReduceRecentRounds` / `buildRecentUserPackets`） |
| `server/internal/agent/orchestrator.go` | `RunRequest.RecentUserMessages` 注释同步（「渲染后注入资源区 recent 段」→ 当前 user XML 顶层 `<recent>`）；`maybeTriggerAutoCompactionForTurn` 调参同步；`summaryRepo` 沿用现有注入（nil 打 WARNING 跳过）；无字段删改（`WindowResult`/`Window` 保留，不新增 summary 字段） |
| `server/internal/service/conversation_summary_repo.go` / `summary_worker.go` / `post_chat_group.go` / `appinit/agents.go` | 不改：复用 `GetLatest` 最新 active 存量；`SummaryWorker` 已于 `6f7f4cc1` 从 `PostChatWorkerGroup` 注销，不恢复注册/写入；摘要生成/后处理时机/字段全部保持现状（`buildSummaryPackets` / `buildStickyResourceXML` 死代码也不顺手删） |
| `docs/design/session-handoff.md` | 追加后续变更：断档窗口仍留给后处理/未压缩回退，compaction 会话优先 checkpoint；同步修正第 98 行「注入资源区」→ 当前 user 顶层 `<recent>` +（存量）旧摘要，及第 99 行「3 天内摘要」旧描述（实际无 compaction 断档首条只读存量最新 active 1 条，不限时间） |
| `docs/design/context-cache-layout/design.md` | 追加后续变更：recent / 存量旧摘要兜底注入、压缩会话级选取；同步修正第 36 行目标「不再创建/注入 `ConversationSummary`」（创建仍停止；无 compaction 断档首条恢复只读存量注入） |
| `docs/design/context-cache-layout/test-plan.md` | 追加后续变更 / 同步修正 T-COMP-01「扫描当前 session 起点→through」为会话起点→through；同步修正 L129 / L131 / L170（T-SUM-02/T-SUM-04/E2E-10：「旧摘要不注入」→ 无 compaction 断档首条注入存量 active 1 条、有 compaction/连续会话不注入、不新建 summary） |
| `docs/design/context-governance/resource-zone-sticky-compaction.md` | 追加后续变更：旧摘要已随 `6f7f4cc1` 下线（`SummaryWorker` 停写）；本轮无 compaction 断档首条只读存量 active 摘要 1 条（`GetLatest`，不限 3 天窗口）+ recent 注入当前 user 顶层 XML，有 compaction 不注入 |
| `docs/design/compaction-history-fallback/design.md` | 本文件；评审后补评审记录 |
| `docs/design/compaction-history-fallback/test-plan.md` | 可执行测试计划（L1 单测 / L2 进程内接口级 T-API / L3 隔离实例脚本 / L4 真机 smoke / L5 门禁、覆盖率口径与执行记录模板） |
| `AGENTS.md` | release 时按尾部「AGENTS.md 影响」对账（不随功能分支直接改） |

不改：`PostChatWorkerGroup`、`appinit/agents.go`、`CronRunner`、`model/delayed_task.go`、`conversation_usage.go`、`config.go`、`conf/*.yaml`、`summary_worker.go`、`conversation_summary_repo.go`、`messages` / `conversation_compactions` / `conversation_summaries` / `delayed_tasks` 表结构、migrations。

---

## 7. 测试与验收

> 详细可执行测试计划（测试 ID、L2 接口级 `httptest` 夹具与 T-API 矩阵、L3 隔离实例脚本、L4 真机步骤、覆盖率统计方法、执行记录模板）见 `docs/design/compaction-history-fallback/test-plan.md`；本节为摘要。

### 7.1 单测（主流程改动单测覆盖率 ≥90%，`make ci` 总覆盖率 ≥80%）

1. **有 compaction 优先，无视 `SkipHistory` / 旧 session 边界**
   - `LoadHistory{ConvID, SkipHistory:true, WindowRounds:1}` 且存在合法 compaction → 返回 checkpoint + tail + through 后消息（非空）；
   - `SessionStartMsgID` 已删除，不再存在「旧 session 忽略 compaction」分支；
   - 确定性与现有 checkpoint 字节稳定断言保留。
2. **无 compaction 回落老逻辑**
   - `SkipHistory=true` → 空；`WindowRounds=1` → 仅最后一轮（旧窗口逻辑回归）；
   - `AllNormal=true` worker 全量正常消息（过滤 system/internal assistant/deleted/hidden、保留 tool）不变。
3. **损坏 compaction 行**
   - 最新 through 缺失 → 选中上一条合法行；**最近 5 条内**全部损坏 → 回落无 compaction 路径（5 条上限与 executeCompaction 一致）。
4. **recent 注入恢复**
   - `ctxflow.FormatUserMessage` 含 `TypeRecent` packets → 输出包含 `<recent description=...>` 与 `message` 项、位于 `<current_datetime>` 之前；
   - `buildUserMessage` / orchestrator 级测试：`Window.IsNewSession=true` + `RecentUserMessages` 非空 + `CompactionCheckpoint=false` → 当前 user `xml_context` 含 `<recent>`（user/assistant role、时间、默认 2000 字截断、`chat.recent_max_chars` 可覆盖/<0 不裁剪）；`CompactionCheckpoint=true` → 不含 `<recent>`；非 `IsNewSession` → 不含；
   - 无 compaction 断档首条（模拟 `SkipHistory=true`）注入且 `envelope_v=1` 冻结；下一条历史重放保留；有 compaction 断档首条不注入 recent；
   - 控制器级测试（复用 `compact_test.go` 的 `agent.New` 构造方式）：`SkipHistory=true` + compaction 存在 → 不查询/不传 recent；`SkipHistory=true` + 无 compaction → recent 注入到请求；`ListRecentRounds` 报错 → HTTP 500 + 日志。
5. **压缩会话级选取与自动跳过节流**
   - 旧 session 的 compaction 行在新的 session 边界之后依然被 `prev` 选中/被 loader 使用；
   - `executeCompaction` 首次压缩（无 prev）`resource_extra` 扫描包含会话起点（旧 session）的 `resource_inject`（更新 `compaction_resource_test.go` 旧断言）；
   - 最新损坏行跳过，选上一条合法；
   - 高 `TokensAfter >= autoThreshold`：跨断档后新增消息估算 `< max(keep_tokens, autoThreshold/4)` → 仍 `ErrAutoCompactionSkip`；新增消息 `>= max(keep_tokens, autoThreshold/4)` → 正常压缩（不会永久锁死，也不会每轮小增量重复压缩）；补 `keep_tokens=300` 且小增量仍 skip 的 dev 场景用例；补 `prev.through` 为软删行（不在 `snapMsgs`）时按坐标过滤仍能正确累计新增量的用例；手动 / overflow 仍不受影响；同步更新 `TestAutoCompactionDebounceAndSkip` / `TestExecuteCompaction_AutoThresholdSkipBranches`（其现有小增量场景继续断言 skip）。
6. **overflow 门禁**
   - `SkipHistory=true` + `CompactionCheckpoint=false` → `recoverMainOverflow` 不执行（老行为）；
   - `SkipHistory=true` + `CompactionCheckpoint=true` → 执行同步压缩并重载 checkpoint，重载后 `req.CompactionCheckpoint` 置 true。
7. **自动压缩 → 新逻辑续接**
   - 模拟无 compaction 会话触发自动压缩写行后，下一条消息 `LoadHistory` 返回 checkpoint+after（跨 30 分钟断档亦然）；
   - 阈值/失败冷却/worker 续跑压缩回归不变。
8. **后处理回归**
   - 现有 `post_chat_group_test.go` / `post_chat_chain_test.go` / `cron_extra_test.go` 全绿，断言旧时间窗口（`session_start_msg_id`）路径未变。
9. **配置/字段**
   - 未删配置 key；`config_test.go` 现有默认值/merge 用例保持不变；无 schema 改动测试。
10. **既有测试适配清单**
   - `history_loader_test.go`：`TestLoadHistory_SessionBoundary` / Edge 的 `SessionStartMsgID` 字段与 old-session 断言删除/改写；
   - `compaction_resource_test.go:96`：删除 `sessionStartID` 入参，改为断言首压扫描包含会话起点旧消息；
   - `compaction_flow_test.go`：`triggerAutoCompaction*` / `startAutoCompaction` 调参签名与 `WindowResult{SessionStartMsgID: ...}` 仅保留给 `RunRequest` 的用例更新。
11. **存量旧摘要兜底注入（§2.2.6）**
   - `buildUserMessage` 级（用 sqlite 种子存量 `ConversationSummary` 或现有 orchestrator 测试夹具）：
     - `SkipHistory=true` + `IsNewSession=true` + `CompactionCheckpoint=false` + active 摘要 → 当前 user `xml_context` 含 `<summaries>` 块与 `SummaryText`、metadata（id/created_at/cover_from/cover_to/parent/topics）正确；无 recent 时也单独注入；块 `description` 为 `DescFallbackSummary`（非 `DescSummary`）；
     - 同时有 recent 与摘要 → 输出顺序 `<summaries>` → `<recent>` → `<current_datetime>` / `<user_query>`；`envelope_v=1` 冻结，下一轮历史重放保留、不进入 `resource_inject`；
     - `CompactionCheckpoint=true`（即使库里有 active 摘要）→ 不注入 `<summaries>` / `<recent>`；`SkipHistory=false`（连续会话或会话第一条消息）→ 不查询/不注入 `<summaries>`；
     - 会话无 active 摘要 / `SummaryText` 空白 → 不渲染空 `<summaries>`（仍可注 recent）；`summaryRepo == nil` → 打 WARNING 后跳过、不 panic、其余内容照常；`GetLatest` 查询报错 → 沿用 `annotation_origin_test.go:65` 的 DropTable 手法制造仓库错误，断言打日志且 `buildUserMessage` 不失败（其余内容照常）；
     - 存量摘要 `created_at` 早于 `summary_attach_max_days`（3 天）仍注入（验证走 `GetLatest`、不受 3 天窗口限制）；只取最新 active 1 条（旧 superseded 行不注入）。
   - `ctxflow.FormatUserMessage`：`TypeSummary` + `TypeRecent` 同传时块顺序与既有单类型渲染回归；`buildSummariesBlock` 在 `SummaryMeta.Description` 非空时用专属描述、为空时仍输出 `DescSummary`；`unified_search_test.go:382` 既有断言不变。
   - controller 层无新增 summary 查询（存量旧摘要查询归属 orchestrator，控制器既有 recent 三分支测试保持不变）。

### 7.2 dev 实测（实现后，隔离 test 环境：临时 SQLite 或 `xhan_helper_test` 副本，真实或 mock LLM）

- 会话 `3c5bc52f-f94d-4648-b71a-cab84e184677`（无 compaction）：等待/模拟 >30m 断档后再发消息**前先查该会话 `conversation_summaries`**——若存在更早 session 留下的存量 active 摘要，则 `request_json` 当前 user 的 `content` 应出现最新 1 条 `<summaries>`；若不存在则不应出现 `<summaries>`（Session A 晚于 `6f7f4cc1` 只说明 Session A 没有摘要，不能推出整个会话无存量）；两种情况都应出现 `<recent>`（若有最近轮），旧逻辑窗口字段照旧；确认无 compaction 时不加载全量旧历史。
- 选一个原本无存量 active 摘要的无 compaction 老会话 / 或清理后种子一条存量 active 摘要（模拟旧 worker 留下的老摘要）复测：确认 `<summaries>`（`DescFallbackSummary` 描述）注入、`<recent>` 仍在后；确认日志无摘要读取报错、不新增 `conversation_summaries` 行（`SummaryWorker` 不恢复写入）。
- 构造一条合法 compaction 的测试会话（或使用 dev 临时数据）：断档 >30m 后请求，确认 `messages.request_json` 历史为 `<conversation-checkpoint>` + tail + through 后消息，不是 2 条；确认 `<recent>` 与 `<summaries>` 都未被注入（即使库里有存量摘要）。
- 日志/DB 检查：无新增报错、无 schema/migration 变更、后处理 `session_end` 任务照旧运行、`conversation_summaries` 无新行。

### 7.3 验收标准

1. `make ci` 全绿，总覆盖率 ≥ `COVER_MIN`（80%）；本次主流程改动文件/核心函数单测覆盖率 ≥90%（改动可执行行与 `LoadHistory`、`controller/chat.go` 的 recent 门控与 `LoadHistory` 删参、`buildUserMessage`（含旧摘要门控/降级）、`FormatUserMessage`、`executeCompaction` 选取/资源收集/节流守卫、`recoverMainOverflow` 门禁逐项统计）。
2. 行为矩阵（§4）全部由单测钉住；无 compaction 老会话行为与上线前一致且 `<recent>` 恢复、有存量 active 旧摘要时兜底注入 1 条最新 active 摘要（`DescFallbackSummary` 描述）；有 compaction 会话跨断档/旧 session 始终加载 checkpoint，且不注入 `<recent>` / 存量旧摘要；`SummaryWorker` 不恢复注册、无新摘要行。
3. 无表结构变更、无 migration、无配置 key 删除。
4. reviewer 评审通过（P0/P1 清零，P2 修复或明确交代）。

---

## 8. 风险与回滚

- **老会话压缩触发依赖连续聊天**：若老会话每次消息间隔都 >30m，`window_size` 每次重置为 1，可能长期不触发 150k 自动压缩，继续保持老窗口/断档逻辑（用户已明确接受，不引入预压缩）。
- **上下文注入体积**：`<recent>` 为最近 3 轮 × 每条默认 2000 字截断（`chat.recent_max_chars` 可配，最坏约 12000 字）；存量旧摘要最多 1 条（旧 SummaryWorker prompt 约 300 字）且仅无 compaction 断档首条出现，量小；无 compaction 断档首条若两者都无则用户 XML 照旧只有 datetime/notice/query。
- **存量旧摘要质量/可用性**：`SummaryWorker` 已于 `6f7f4cc1` 下线，只读存量 active 摘要；可能缺失或滞后任意多轮（事故会话就没有），且仅含导航级话题方向、不含事实细节；读失败 WARNING/日志降级、不新增同步/异步生成、不阻塞主流程。有 checkpoint 的会话完全不受旧摘要影响。
- **恢复 `TypeRecent` 到 `typeOrder`** 只影响显式传入 `TypeRecent` packets 的 user 消息格式化（当前仅恢复的断档首条路径），system prompt/工具定义字节不变；测试覆盖不会影响其他 block 顺序。
- **现有旧 compaction 行**：当前主会话 0 条、worker 13 条；新语义直接兼容，无回填。已有 `conversation_summaries` 仅被只读兜底，无需迁移。
- **回滚**：全部为代码逻辑改动，无数据/配置/schema 依赖；`git revert` 即可恢复。若新逻辑上线后需临时关闭，可在代码回滚前将 `compaction.threshold_tokens` 调整（仅影响是否产生新 compaction）；无远端开关变更需求。

---

## 9. AGENTS.md 影响（release 收口时更新）

- **会话历史加载**：`history_loader` 仍为共享入口；存在最新合法 compaction（`through_msg_id` 物理存在）时优先返回 `checkpoint + tail + through 后消息`，不再受 `session_start_msg_id` / `SkipHistory` / 30 分钟断档约束；无合法 compaction 时回落旧主循环窗口逻辑（`computeWindowSize` + `window_size` 扩张 + `SkipHistory` + 无 compaction 断档新 session 首条注入 `<recent>` 最近轮与（若存在）存量最新 active `conversation_summaries` 1 条 `<summaries>`，有 compaction checkpoint 时两者都不注入；`ConversationSummary` 仍停写、只读存量）与 worker 全量正常消息。
- **压缩**：`conversation_compactions` 为会话级 checkpoint（无 session 过滤）；自动/手动/overflow 的 `prev` 取最新合法行；首次压缩 `resource_extra` 从会话起点扫描；overflow 在已加载 checkpoint 时允许 `SkipHistory` 路径恢复。
- **后处理/配置/字段**：`session_gap_minutes` 与 `session_start_msg_id`/`window_size` 继续由后处理时间窗口与未压缩回退使用；四配置项保留；无表结构变更。

---

## 10. 评审记录

### 第 1 轮（reviewer 子智能体，2026-12-20）：VERDICT: MINOR

无 P0/P1；2 个 P2、5 个 P3，均已在本轮修订设计：

- **P2**：去掉同 session prev 限制后，`prev.TokensAfter >= autoThreshold` 自动跳过会变成会话级永久生效 → §2.3.2 改为按「prev.through→through 新增消息估算 tokens >= `compaction.keep_tokens`」节流放行，并加测试（§7.1.5）。
- **P2**：`controller/chat.go` 仍需删除 `LoadHistory` 的 `SessionStartMsgID` 入参（否则编译失败），且缺三个控制器新分支测试 → §6 文件清单与 §7.1.4 补齐。
- **P3**：`<recent>` 不写入 `resource_inject` 的旧实现描述不准确（旧实现走 resource zone 增量且受 `resource_zone.enabled` 门控）→ §2.2.3 改为当前 user 顶层 XML + envelope 冻结重放，明确不按 `resource_zone.enabled` 门控及 `PrevZonePackets` 无消费者说明。
- **P3**：与新语义冲突的既有测试未点名 → §6/§7.1.10 列出 `history_loader_test.go`、`compaction_resource_test.go`、`compaction_flow_test.go` 适配清单。
- **P3**：overflow 重载成功不回写 `req.CompactionCheckpoint` → §2.3.4 增加重载成功时置 true，§5.6 同步说明。
- **P3**：「全部损坏」实际只在最近 5 条内成立 → §2.3.1 / §5.4 / §7.1.3 改为「最近 5 条内无合法行」，明确保持 5 条上限。
- **P3**：文档清单漏 `docs/design/context-cache-layout/test-plan.md`、`docs/design/context-governance/resource-zone-sticky-compaction.md`、`session-handoff.md:98` → §6 补齐。

### 第 2 轮（reviewer 子智能体，2026-12-20 复审）：VERDICT: MINOR

无 P0/P1；1 个 P2、3 个 P3，均已修订：

- **P2**：节流阈值取 `o.compactionKeepTokens` 在 dev（`keep_tokens=300`）下退化为几乎每轮压缩 → §2.3.2 改为 `max(o.compactionKeepTokens, autoThreshold/4)`（dev 阈值 10000；不新增配置），补小增量仍 skip 与 `>= growthThreshold` 才压的用例。
- **P3**：`prevThrough` 可能为软删/隐藏行不在 `snapMsgs` 中，按 index/ID 定位会错位 → §2.3.2 / §5.13 / §7.1.5 明确用 `msgCoordAfter` 坐标过滤并补软删 through 用例。
- **P3**：§2.2.3 关于「sticky profile/summary 仍无条件注入」与「受资源区预算门控」不准确 → 按现状改为 `resourceZoneEnabled` 无消费者、profile 走 PromptBuilder system 资源前缀、summary 不再注入、`buildStickyResourceXML` 无生产调用、旧 recent 不被 `BudgetResourceZone` 裁剪（仅受 `resourceZoneEnabled` 开关门控）；`resource_zone.enabled=false` 仍注入 recent 的结论不变。
- **P3**：§4 行为矩阵仍写「全部损坏」→ 改为「最近 5 条内均无合法行 → 回落（第 6 条及更早不查找）」。

### 第 3 轮（reviewer 子智能体，2026-12-20 确认）：VERDICT: MINOR

无 P0/P1/P2；3 个 P3 均为文档一致性，已修订：

- **P3**：§6 文件清单的自动跳过描述未同步 `growthThreshold = max(compaction.keep_tokens, autoThreshold/4)` 与 `msgCoordAfter` 坐标过滤 → 已同步。
- **P3**：文档头状态未同步第 2 轮修订 → 已更新为方案定稿。
- **P3**：§7.3 覆盖率统计清单未含 `controller/chat.go` → 已纳入（recent 门控与 `LoadHistory` 删参）。

结论：设计评审通过（最近一轮仅有文档一致性 P3，已全部修复；无遗留代码/设计问题）。

### 第 4 轮（reviewer 子智能体，2026-12-20 补充旧摘要兜底评审）：VERDICT: MINOR

无 P0/P1；1 个 P2、4 个 P3，均已修订：

- **P2**：§1.5 误把 `SummaryWorker` 写成仍在 `session_end` 写入 active/superseded，并据此假设 80 分钟断档后通常已有 Session A 摘要；实际 `6f7f4cc1` 后 `appinit/agents.go:133-139` 的 `PostChatWorkerGroup` 只注册 `EventWorker` / `profileWorker`，`SummaryWorker` 已注销、`conversation_summaries` 停写，事故会话 Session A 晚于该提交不会有摘要 → §0.3.6、§1.2.3、§1.5、§3、§4、§5.14、§6、§7.2、§7.3、§8、§9 统一改为「只读存量 active 摘要、不恢复写入；缺失或滞后任意多轮时 best-effort」；解释页场景 1 同步改为「存量旧摘要」文案。
- **P3**：复用 `DescSummary` 会向主循环输出「覆盖最近几天所有会话 / 可用 get_summary 工具」等不符文案 → §2.2.6 / §5.15 / §6 新增 `retrieval.DescFallbackSummary` + `SummaryMeta.Description`（空=沿用 `DescSummary`），`buildSummariesBlock` 支持覆盖；不改 `DescSummary` 本身（保持 `unified_search_test.go:382` 断言）。
- **P3**：§6 文档冲突清单遗漏 `session-handoff.md:99`、`context-cache-layout/design.md:36`、`test-plan.md:129/131/170`、`resource-zone-sticky-compaction.md`，及 `ctxflow/blocks.go` 的 `recentBlock` 注释、`orchestrator.go` 的 `RecentUserMessages` 注释 → §6 补齐。
- **P3**：摘要门控嵌在 `IsNewSession` 分支内依赖隐含不变量 `SkipHistory ⇒ IsNewSession`，且未写明 `resource_zone.enabled=false` 行为 → §2.2.2 将摘要查询独立为 `!CompactionCheckpoint && SkipHistory`；§2.2.6 / §5.16 补充不依赖该不变量、关闭 `resource_zone.enabled` 时仍注入。
- **P3**：`summaryRepo == nil` 静默跳过违背错误处理约定，`GetLatest` 报错用例未写触发方式 → §2.2.6 / §5.16 / §6 改为打 WARNING 后跳过（与现有 `buildSummaryPackets` 一致）；§7.1.11 注明沿用 `annotation_origin_test.go:65` 的 DropTable 手法制造仓库错误。

### 第 5 轮（reviewer 子智能体，2026-12-20 复审）：VERDICT: MINOR

无 P0/P1/P2；2 个文档一致性 P3，均已修订：

- **P3**：§2.2.3 仍写「summary 不再注入」、§0.3.1 仍写「保留现有 `RecentUserMessages` 保底注入」，与 §2.2.6 及 §1.2.2 冲突 → §2.2.3 改为「summary 不再走资源区/sticky，仅 §2.2.6 顶层兜底注入存量旧摘要」；§0.3.1 改为「恢复（而非保留现有）`RecentUserMessages` 最近轮 `<recent>` 保底注入（当前渲染路径已在 `6f7f4cc1` 丢失）」。
- **P3**：§7.2 写「事故会话 Session A 晚于 `6f7f4cc1` 没有存量摘要，不应出现 `<summaries>`」，把 Session A 无摘要过度推断为整个会话无存量 → 改为实测前先查该会话 `conversation_summaries`：若有更早 session 存量 active 摘要则可能注入最新 1 条，否则不应出现；种子复测措辞同步。

### 第 6 轮（reviewer 子智能体，2026-12-20 最终确认）：VERDICT: PASS

复核第 5 轮 2 个 P3 修订后回报「未发现问题」，设计评审通过，无遗留问题。

## 11. 后续变更（2026-12-21）：补齐「做 HTML 走灵阅工具」能力提示

- 落实 §0.4 非目标中留待另开一轮的「做 HTML 应走灵阅 html 工具而非本地文件」：主循环「工具使用」段注入由 registry 生成的 worker 能力目录，含 `html` 工具 ShortDesc「灵阅…产出 artifact_id，不是本地 .html 文件」；`subagentPriorityRule` / `TaskTool.Description` 不再手写能力清单。见 `docs/design/tool-capability-catalog/design.md`。
- 无 schema/配置/DB/历史加载/compaction 语义变更。

## 12. 后续变更（2026-12-21）：`<recent>` 单条截断 500 → 默认 2000 + 可配置

- 原 500 字硬编码（`agent/orchestrator_context.go::recentText`）对正常长文粘贴偏小：约 500 字的手账原文在 `<recent>` 里会被尾部截断。
- 新增 `chat.recent_max_chars`（默认 2000 rune；`<0` 不裁剪，`0` 走默认），由 `appinit/agents.go` 传入 `OrchestratorConfig.RecentMaxChars` → `Orchestrator.recentMaxChars` → `buildRecentUserPackets(msgs, maxRunes)`。
- 无 schema/DB/历史加载/compaction 语义变更；最坏注入体积 3 轮 × 2 条 × 2000 字。
- 影响文件：`server/internal/config/config.go`、`server/conf/config.yaml`、`server/internal/appinit/agents.go`、`server/internal/agent/orchestrator.go`、`server/internal/agent/orchestrator_context.go`、对应单测与 `docs/design/compaction-history-fallback/test-plan.md`、`AGENTS.md`。
