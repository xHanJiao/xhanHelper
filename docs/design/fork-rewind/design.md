# 会话 Fork & Rewind（后端，方案 A：完整历史复制）— 设计方案

> 日期：2026-12-24 · 状态：已按两轮 reviewer 评审修订并落地（含 2026-12-24 user 分叉/回退 exclusive 契约变更）· 范围：仅后端（数据模型 / service / agent / controller / 迁移与测试），不含前端与客户端实现

## 1. 目标与已定语义

给会话增加两个能力：

- **Fork**：从会话 A 的某条可见边界消息 M 分叉出新会话 A1。**目标为 user 消息（客户端唯一入口）**：A1 的历史 = A 在 M **之前**的完整可见消息（严格早于 M，M 不复制；若 M 之前没有任何可见消息则为空历史），M 的文字与图片附件由客户端预填到 A1 输入框、编辑后再发送；**目标为 assistant 消息（仅 API 兼容路径，UI 不暴露）**：A1 的历史 = A 在 M 及之前的完整可见消息。A1 独立继续聊。
- **Rewind**：把会话 A 回退到某条可见消息 R。**目标为 user 消息（客户端唯一入口）**：R 本身及其后的消息在 A 中不再可见（exclusive，等价于把历史截到 R 之前；R 是可见首条时回退后为空历史），不回填输入框；**目标为 assistant 消息（仅 API 兼容路径，UI 不暴露）**：R 及之前的消息保留、只隐藏其后的消息（inclusive）。回退后 A 可从保留下来的最新可见消息继续聊出新分支。

已拍板的核心决策（2026-12-24 讨论结果）：

1. **采用方案 A：复制完整历史 + 裁掉调试大列**。Fork 在事务内把边界内可见消息行复制到新会话（新消息 ID），不共享消息行、不建关系表、不做启动回填、不维护双读模式。复制边界按目标角色：user 边界严格早于 M（不含 M；M 之前无可见消息时可为 0 条），assistant 边界 `<= M`（inclusive，仅 API 兼容）。
2. **A fork 出 A1 后，A rewind 到比 fork 点更早的位置，A1 不受任何影响**；反之 A1 的任何操作也不影响 A。每条消息永远只属于一个会话。
3. **禁止从无痕会话 fork**。并且**被 fork 过的会话（存在 `forked_from_conv_id = 源` 的直接子会话）禁止切换为无痕**：子会话复制出的消息仍引用源会话的 `artifacts`（HTML 产物）与 `raw_contents`（工具原文），阻止源无痕销毁即可保住这些引用；源会话仍可正常归档（软删，不删附属数据）。
4. **Fork 时源会话尚未被空闲后处理消费的存量消息归源游标负责**；A1 的 `profile_extract` 游标初始化在已复制集合的最后一条 user 消息（用复制后的新消息 ID；user 边界不含 M；无已复制 user 时为空串），不重抽历史画像。
5. 用户级派生资产（画像事实、事件、记忆、账单、文档、笔记、图片资产、费用记录）不复制、不随 rewind 回滚；compaction 检查点只复制最新合法的一条并做消息 ID 重映射。
6. Rewind 只影响当前会话：user 目标隐藏目标本身及其后、assistant 目标隐藏目标之后的消息（均置 `status=2`，沿用现有软删语义，不物理删）；删除越界 compaction（user 目标按 `through >= 目标`、assistant 目标按 `through > 目标`）、回退 `profile_extract` 游标（user 目标严格早于目标，assistant 目标含目标）、清空当前会话计划（`conversation_plans`）；不删费用/产物/原文/用户级数据。

非目标：

- 不做前端/客户端实现（API 契约在 §4.9 定义）。
- 不做消息物理 GC、消息 ID 体系全量重写、跨会话共享/分段引用方案。
- 不改历史加载/compaction 摘要 prompt 与阈值/后处理 consumer 框架/`usage` 响应字段。
- 不改单条消息删除接口的既有行为（`DELETE /api/conversations/:id/messages/:msgId` 保持现状；无共享后它就是本会话内删除）。
- 不做 rewind 撤销 UI（被截断消息保留 `status=2` 行，不暴露）；不清理旧 `ConversationSummary` / `MessageShare`（已停用/只读遗留）。

## 2. 现实数据评估（本机 dev MySQL 副本只读统计）

数据源：本地 dev MySQL `xhan_helper_test`（线上数据副本，消息最新时间 2026-12-24 00:43），只读查询，未写库、未碰线上。样本：`messages` 90,200 行；`conversations` 1,768（其中 882 个 subagent 子会话，不可 fork）。

- 全库文本内容约 430MB：`content` 147.3MB、`reasoning_content` 60MB、`extra` 23.9MB、`tool_calls_json` 23.3MB；可裁调试列 `xml_context` 89.6MB + `request_json` 83.8MB + `response_json` ~0，合计约 173MB（约 40%）。
- **`xml_context` 细分开销**：status=1 的 user 消息里，9,401 条无 `envelope_v`（其中 8,807 条带 XML，占 89.5MB，均为 legacy 简化重放口径）；2,992 条无 XML；仅 140 条带 `envelope_v=1` 冻结信封（0.1MB，必须保留）。因此复制时「冻结信封 + 含计划提示标记的 legacy XML」保留（样本 0.1MB 量级），其余 legacy XML 可裁，靠显式标记还原 `SimpleUserContent` 重放（§4.2）。
- 可 fork 的顶层活跃会话（`parent_id IS NULL AND is_deleted=0`，非空）126 个，共 15,701 条消息、slim 总量 48.1MB：
  - 单会话消息数：中位 14，p90 56，p95 160，p99 742，最大 11,381；
  - 单会话 slim 大小（裁调试列后）：中位 0.09MB，p90 0.34MB，p95 0.91MB，p99 6.88MB，最大 18.84MB（全列 33MB，其中 `xml_context` 一项 14.2MB）；长会话内容主要是 tool 内部消息 9.0MB + assistant 8.7MB + user 0.9MB。
  - 超过 1MB 的 5 个、超过 5MB 的 2 个、超过 10MB 的 1 个。
- 顶层含归档会话 860 个、57,973 条消息、slim 162MB；p99 1.88MB，最大仍 18.84MB。
- 压缩覆盖：`conversation_compactions` 共 16 行分布在 16 个会话，其中 **15 个是 subagent 子会话（不可 fork），顶层会话只有 1 个有 compaction**；最大 11,381 条的会话没有 compaction。

结论：方案 A 的 fork 复制成本典型几十 KB，p99 约 6.9MB，最坏一次性 18.8MB（窄化消息行、裁掉调试列后），个人规模可接受；**不能依赖 checkpoint 省略历史**（当前顶层会话几乎都没有 checkpoint，且完整历史语义要求 UI/搜索可回翻）。复制需分批 insert、单事务提交。

## 3. 数据模型与迁移（增量极小）

不新增表、不回填、不做 collation 对齐新表。仅 AutoMigrate 加列：

```go
// model.Conversation 新增（仅审计/展示与无痕守卫）
ForkedFromConvID *string `gorm:"size:36;index" json:"forked_from_conversation_id,omitempty"`
ForkedFromMsgID  *string `gorm:"size:36" json:"forked_from_message_id,omitempty"`

// model.PostProcessState 新增（rewind 与 idle runner 的并发保护，见 §4.6）
Revision int64 `gorm:"not null;default:0"`
```

- `messages.conversation_id` 语义保持「消息所属会话」不变；每条消息只属于一个会话，既有读路径（`WHERE conversation_id = ?`）零改动。
- `PostProcessState.Revision` 存量默认 0；无需数据迁移。
- `forked_from_conv_id` 加索引供无痕守卫 `EXISTS` 检查。
- 现有数据库/旧数据零重写；AutoMigrate 只加 nullable/默认值列（SQLite/MySQL 均可）。
- 新增的路由需同步更新 `internal/controller/testdata/routes.golden` 与路由测试。

## 4. 详细设计

### 4.1 读路径保持不变（单一机制，零额外查询）

- **所有用户可见消息读取、历史加载、compaction、usage、后处理、检索、搜索、admin 接口继续按 `messages.conversation_id` 查询**，不引入关系表/JOIN/双模式/`resolvedConv`。
- Fork 出来的 A1 拥有自己的完整消息行（新 ID、相同 `created_at`），所有既有查询天然把它当普通会话；A rewind 只把 A 自己的尾部消息置 `status=2`，既有过滤自动隐藏，不影响 A1。
- 需要新增/调整的写路径与配套：
  - fork：新 service 方法（复制消息/compaction/游标/嵌入，见 §4.2）；
  - rewind：新 service 方法（软删尾部/删越界 compaction/清计划/回退游标，见 §4.3）；
  - 所有新消息（正常聊天 + fork 复制）使用统一的单调有序消息 ID 生成器（§4.2 步骤 3）；
  - `PostProcessStateRepo`：按 revision 条件保存（§4.6）；
  - `BuildMessagesForFlash` 增加 fork 复制 legacy user 消息的 `SimpleUserContent` 重放分支（§4.2 步骤 3）；
  - 既有其他读路径 SQL 不变；时间序展示/轮次查询补 `id` tie-break（§4.2 步骤 3 末）。

### 4.2 Fork

接口：`POST /api/conversations/:id/fork`，body `{"message_id":"<边界消息>","title":"<可选>"}` → 返回新会话对象（字段集与列表/创建一致的会话摘要，含 `forked_from_conversation_id / forked_from_message_id`；不内联消息列表）。

前置校验：

- 源会话存在、属于当前用户、`is_deleted=false`（归档会话需先恢复）、`parent_id == nil`（禁止 fork worker 子会话）。
- 源会话非无痕（`extra.ephemeral == false`）。
- 边界消息在当前会话内且为**安全可见边界**：`status=1`、`is_internal=0`，且满足与 `agent/compaction.go::safeBoundaryIndex` 相同的规则——`role == "user"`，或 `role == "assistant"` 且 `tool_calls_json` 为空（或解析后 `len(tool_calls)==0`）。**带非空 `tool_calls_json` 的中间 assistant 消息拒绝（400）**，避免在 tool 轮中间截断（fork 尾部缺 tool 结果 / rewind 留下悬空 tool_calls）。解析非法 JSON 时记日志并按「安全边界」放行（与现有 `safeBoundaryIndex` 行为一致）；判定抽成共享 helper（§5），service 与 agent 共用同一份逻辑，避免分叉。记录边界坐标 `(m.CreatedAt, m.ID)`。
- `title` 可选：`strings.TrimSpace(title)` 为空则沿用源标题；非空时按 rune 数不得 >200（`varchar(200)` 上限），超限返回 400。
- 源会话无运行中的 chat（共享活动登记见 §4.8，在 opLock 内检查）；获取会话 opLock。

**边界包含规则（2026-12-24 变更）**：
- `M.role == "user"`（客户端消息菜单只在 user 消息上提供 `从此消息分叉`）：A1 只复制严格早于 M 的可见消息，**M 本身不复制**。仅当源会话没有任何严格早于 M 的可见消息时（例如 M 是源会话第一条消息/第一条 user 且之前无 system/internal 等前置可见行），A1 复制集合为空（0 条消息）。M 的文字与 `image_ids` 由客户端放进 A1 输入框（不落库、不重传图片，详见 `frontend-client.md`）；`fork` 响应不新增消息载荷字段。
- `M.role == "assistant"`（仅 API 兼容，UI 不提供入口）：保持原 inclusive 语义，复制坐标 `<= M` 的可见消息（含 M 本身）。
- `forked_from_msg_id` 始终记录 M 的源消息 ID（即使 user 边界下 M 不复制）；标题语义不变。

事务（锁源会话行 FOR UPDATE；顺序见 §4.8）：

1. 锁内复查上述条件（重读源会话 extra/状态）。
2. 创建新会话：新 UUID、`user_id` 同源、`title = trim(title) 非空 ? trim(title) : 源 title`、`mode = NormalizeConvMode(源 mode)`（旧 `strict` 归一 `plan`）、`agent_id` 复制源、`is_default=false`、`pinned_at=NULL`、`parent_id=NULL`、`forked_from_conv_id=源ID`、`forked_from_msg_id=边界消息ID`；`extra` 白名单复制 `used_tool_ids` / `event_focus`，不复制 `ephemeral`（强制 false）、`subagent_*`/`worker_*`/`tool_exposure`/`sub_agent_result`/`worker_budget`。
3. **复制消息（新 ID、裁调试列）**：
   - 选出源会话 `status=1` 且满足边界包含规则的全部消息：user 边界按严格早于 M（`created_at < M.created_at OR (created_at = M.created_at AND id < M.id)`），assistant 边界按 `<= M`（`created_at < M.created_at OR (created_at = M.created_at AND id <= M.id)`；ID 为原有排序坐标，遵守 `(created_at, id)` 比较）。按 `(created_at ASC, id ASC)` 原全序排序（包含 `is_internal`、`tool`、`system`、`assistant` 行，保持展示/上下文的完整工具结果配对）。不复制 `status=2/3` 的消息。user 边界仅当源会话无任何严格早于 M 的可见消息时复制集合为空（0 条消息；如 M 是源首条消息/首条 user 且无前置 system/internal 行）。
   - 复制列：`user_id, role, content, original_content, reasoning_content, encrypted_content, tool_calls_json, tool_call_id, memory_ids, image_ids, extra, artifacts_json, image_cards_json, is_internal, is_sub_agent, created_at`、`conversation_id=新ID`、`status=1`、`id=新消息ID`；**置空** `request_json / response_json`。
   - **`xml_context` 的处理（评审修正，不能一刀切）**：`BuildMessagesForFlash` 对 user 消息的 `XMLContext` 有三态：非空 + `envelope_v>=1` → 原字节重放冻结信封；非空 + `envelope_v<1`/未设置 → `SimpleUserContent`；**空 → 直接使用原始 `Content`（不是 SimpleUserContent）**。所以复制按以下规则：
     - user 消息 `extra.envelope_v >= 1`：`xml_context` 原样复制（冻结信封必须保留，采样仅 0.1MB）；
     - legacy user 消息（`extra` 为 NULL/空串/纯空白，或 `envelope_v` 未设置/<1）：`xml_context` 若含 `planNoticeMarker`（`当前处于计划模式（只读讨论状态）`）则该条保留原样（供 `containsPlanNotice` 判断退出计划提示）；其余非空 `xml_context` 置空，同时在复制后的 `extra` JSON 写入显式标记 `fork_legacy_replay: true`（保留其余 extra 字段；仅「原 XML 非空且被裁掉」才写标记，原来 XML 就为空的保持空且不写标记，避免把原本的原始 Content 重放改成 SimpleUserContent）；`extra` 为 NULL/空串/纯空白视作空对象 `{}`（清空 XML 并写 marker）；**只有非空且不是合法 JSON 的 `extra` 才保留原 `xml_context` 不动且不写 marker**，避免破坏原有内容。
     - 同步修改 `agent/orchestrator_history.go::buildMessagesForFlash`：`role=="user"` 且 `XMLContext` 为空/空串且 `GetForkLegacyReplay(&m)` 为真 → 使用 `SimpleUserContent(&m)`（`OriginalContent` 已复制，结果与源 legacy 重放一致）；非 fork 消息保持现有分支不变，不改动存量会话前缀缓存。
     - 非 user 角色的 `xml_context` 一律置空（加载器不读取；如残留异常值安全忽略）。
     - 把 `planNoticeMarker` 提取到共享常量（或 model/公共包，避免 service↔controller 循环）；`GetForkLegacyReplay`/extra 标记读写放共享包（如 `model` 或 service 可用的轻量包），由 agent 与 service 共用。
   - **新消息 ID 顺序与统一生成器（评审修正）**：单纯只给复制的历史生成有序 ID 不够——fork 后用户立刻续聊的新消息若仍用 `uuid.New()`（随机 UUIDv4），在 `created_at` 相同毫秒时可能字典序落在复制的边界消息之前。改为**所有新消息统一使用单调有序的 36 字符小写 hex ID 生成器**（UUID 形式 `8-4-4-4-12`，lowercase hex + hyphens，`internal/idgen.NewMessageID()`，独立于既有 Snowflake `Next()`；格式由版本位 + 毫秒时间戳 + 同毫秒单调计数/随机位组成）：
     - 替换全部消息创建路径的 ID 生成：`agent/orchestrator_context.go::mkUserMsg`（user；`orchestrator_react.go` 只生成 `TurnID`，不动）、`agent/orchestrator_persist.go::saveAssistantMsgWithFlags`（assistant）、`agent/orchestrator_persist.go::saveToolMsgWithInject`（tool）、`agent/orchestrator_verify.go`（verify assistant）、`agent/subagent.go::subAgentMsgSink`（user/assistant/tool）与子会话内 tool 消息、`controller/reminders.go` 提醒消息；fork 复制走同一 helper；测试夹具走同一 helper；
     - 生成器保证进程内生成的 ID 按时间单调、同毫秒严格递增（同毫秒用计数器，不依赖随机数对比）；复制时按原 `(created_at,id)` 顺序逐条生成新 ID，保证复制集合内同毫秒顺序不变；fork 后同毫秒续聊的新 ID 也排在已生成 ID 之后；
     - 生成器固定 lowercase hex、36 字符 UUID 形式，兼容现有 `varchar(36)` 字段/索引/MySQL collation（lowercase hex + hyphens 在 `ci`/`bin` 下顺序一致），须用 SQLite/MySQL 同毫秒测试锁死；
     - 旧消息的随机 UUIDv4 不改写；旧 `(created_at,id)` 排序语义仅用于既有数据。
     - **读排序 tie-break**：`LoadHistory` / compaction / 游标坐标 helper 已使用 `(created_at,id)`；`MessageRepo` 中以时间为序的消息查询（`ListByConversation`、`ListByConversationRecent`、`loadBefore`、`loadAfter`、`loadMessagesInRange`、`buildRoundsFromUserMsgs`、`ListRecentRounds` 以及其余 `ORDER BY created_at` 的同类查询）补齐 `id ASC/DESC` tie-break，保证展示与轮次顺序确定；`ListByConversationCursor` 的锚点协议仍以 `created_at` 为界（既有游标协议不变，同毫秒跨页边界不保证——列入已知限制，依赖 `(created_at,id)` 的 loader/compaction/后处理游标不受影响）。
   - 维护 `oldMsgID → newMsgID` 映射（用于 compaction 重映射、postprocess 初始游标）。
   - 分批 `CreateInBatches`（每批约 200–500 行）写入 `messages`，全部在同一个事务内；按消息大小/批上限控制包大小。
4. **复制 compaction（仅最新合法一条）**：在源会话中取最新合法 compaction（沿用 `LatestValid` 的「最近 5 条中 through 行存在」语义；`through` 坐标须与复制包含规则一致：user 边界严格早于 M、assistant 边界 `<= M`），且其 `through_msg_id`（及非空 `keep_from_msg_id`）都在刚复制的消息映射中；user 边界的 M 未被复制，through/keep_from 指向 M 时跳过复制。满足则新建一行：新 UUID、`conversation_id=新会话`、`summary/resource_extra/trigger_mode/tokens_before/tokens_after/model/created_at` 原样复制、`through_msg_id=新ID`、`keep_from_msg_id=新ID（空则 NULL）`。不满足（边界早于 checkpoint、through/keep_from 为历史 `status=2` 未被复制）则**不复制 compaction**，A1 历史加载回退为全部可见原始消息（正确但可能上下文更长；保守兼容）。不复制更早 compaction、旧 `ConversationSummary`、plans、reminders、share、费用记录。
   - 理由：复制消息换了新 ID，compaction 的 `through/keep_from` 必须重映射；只保留最新一条即可满足历史加载/usage/后续压缩的 `prev` 推导与 header 展示。
5. **初始化 `profile_extract` 水位**：在同一事务写入 `postprocess_states(consumer='profile_extract', scope_type='conversation', scope_id=新会话ID)`，cursor = 本次**已复制消息**中最后一条同口径 user 消息（`role=user,status=1,is_internal=0,is_sub_agent=0`）的**新消息坐标**（`created_at` 原值 + 新 ID；已复制集合无 user 消息则空串）。user 边界下 M 不复制，故游标不会指向 M；assistant 边界下若 M 不是 user 消息则仍取已复制集合中最后一条 user 消息，与含端点语义一致。`revision=0`；不复制源游标、不建 `conversation_idle` 任务、不碰用户级 `event_assemble` 水位。
6. **复制 message embeddings 与内存向量**：
   - 对复制出来且源消息在事务快照中存在 `entity_type='message'` embedding 行的消息，插入新行：`ID=新消息ID, entity_type='message', entity_id=新消息ID, user_id/model/embedding/created_at` 原样复制（事务内）。
   - 提交后通过注入的 `service` 侧向量接口（`MessageVectorIndexer`，由 app/agent 实现 VectorStore 适配，避免 service 直接依赖 agent/controller）调用内存 `Upsert("msg:"+新ID, vec, metadata{"type":"msg","user_id":userID,"conv_id":新会话ID})`。**metadata 必须同时带 `type`、`user_id`、`conv_id=新会话ID`**：检索按 `type/user_id` 过滤，无痕销毁按 `conv_id` 删内存向量。Upsert 失败只记日志降级（DB 行已在，重启 Warmup 可恢复）。
   - **异步 embedding 竞态（明确限制）**：源会话 user 消息的 embedding 由 `saveUserMsgEmbedding` 在落库后另起 goroutine 异步写入（`orchestrator_react.go`）。若用户在 embedding 落库前立刻 fork，事务快照里该源消息尚无 embedding 行，A1 不会复制/热加载它，且**不做补算/回填**（该消息在 A1 仍可见、关键词搜索可命中，语义历史检索可能缺一条）；测试覆盖「源 embedding 缺失时 fork 正常成功且不报错」。
   - **`HistorySource.Warmup` 补齐 `conv_id` metadata（评审补，方案固定）**：现有 warmup 只写 `{type,user_id}`，导致重启后 `EphemeralDestroyer.DeleteByMetadata("conv_id", id)` 清不掉已预热的消息向量（既有缺陷，fork 复制消息后更需保证）。**固定做法**：warmup 每页按 `embedding.entity_id` 批量查 `messages`（新增 `MessageRepo.ConversationIDsByMessageIDs`，`SELECT id, conversation_id WHERE id IN ?`），写 metadata `{type:"msg", user_id, conv_id: message.ConversationID}`；查不到消息/查询失败记日志并跳过该条（不拖垮 warmup）。不采用「销毁时按实体 ID 删除」替代方案。补「fork 后立即搜索」「子会话无痕销毁 + 重启后销毁」测试。
   - **Embedding 保留窗（明确限制）**：复制 embedding 行保留源 `created_at`；`HistorySource.Warmup` 的 `ListByTypeSince(retentionDays)` 与 `CronRunner.evictStaleVectors` 按 `created_at` 滚窗，因此超保留窗的旧消息 embedding 在 fork 后不会随重启恢复并被 cron 逐出（与既有消息向量保留语义一致，接受；fork 不延寿）。
7. 提交；不改源会话的任何行/消息/compaction/状态/费用/文件。

失败回滚：整个事务失败则新会话/消息/compaction/水位/embedding 行全部回滚，不留半截会话；内存向量 Upsert 在提交后执行，若失败只影响检索热加载（可重启 warmup 恢复）。

### 4.3 Rewind

接口：`POST /api/conversations/:id/rewind`，body `{"message_id":"<回退目标消息>"}` → 200 `{"status":"rewound","conversation_id":"...","message_id":"..."}`。

前置校验：会话存在、属主、`is_deleted=false`、**`parent_id == nil`**（worker 子会话不支持 rewind，返回 409）；目标消息在当前会话内且为**安全可见边界**（同 §4.2 共享 helper：`status=1`、`is_internal=0`、`role=="user"` 或 `role=="assistant"` 且 `tool_calls_json` 为空/解析 len==0；带 tool_calls 的 assistant 400；非法 JSON 记日志按安全放行）；无运行中 chat；获取会话 opLock。

事务（锁会话行 FOR UPDATE）：

1. 复查条件；取目标坐标 `(target.CreatedAt, target.ID)`。
2. **软删目标/尾部消息**：本会话内 `status=1` 的消息按目标角色隐藏：
   - `target.Role == "user"`（exclusive）：坐标 `>= 目标`（`created_at > ? OR (created_at = ? AND id >= ?)`）的消息置 `status=2`，**目标本身也隐藏**，只保留严格早于目标的可见历史；
   - `target.Role == "assistant"`（仅 API 兼容，inclusive）：坐标 `> 目标`（`created_at > ? OR (created_at = ? AND id > ?)`）的消息置 `status=2`，保留目标；
   - 只改状态列、不物理删、不触碰其他会话。
   - 不删 embeddings（检索按 `status=1` 过滤；向量逐出沿用既有 retention）；不删 artifacts / raw_contents / 用户级数据；不删文件。
3. **删除越界 compaction**：user 目标删除本会话 `conversation_compactions` 中 `through` 坐标 `>= 目标` 的行（指向已隐藏目标也删），`through < 目标` 保留；assistant 目标删除 `through > 目标` 的行，`through <= 目标` 保留。`through` 行物理不存在的损坏行一并清理。消息 IDs 未变，无需重映射。
4. **清空当前会话计划**：删除本会话 `conversation_plans` 行（计划是会话域 TODO，rewind 后再显示旧计划步骤属于可见状态不一致）。明确**不清理**：`conversation_summaries`（已停写只读遗留）、`message_shares`（已下线遗留）、`reminders`（到点仍应生效）、`artifacts`（用户可见资产，既有单条删除也不删产物），也**不处理既有 worker 子会话**（其消息/行/费用保留，`/usage` 子会话汇总不变；父时间线本来不含子会话消息）。这些保留项写入契约并有测试说明。
   - Rewind 不删 `llm_cost_details`；`/usage` 的窗口费用仍按保留的最新合法 compaction through 起算（或整会话），被软删尾部消息对应的调用费用仍可能计入 `conversation_cost/window_cost`（不按消息状态回滚费用，接受该口径并写入测试/§4.5）。
5. **回退并确保 `profile_extract` 水位**（本会话 scope；**评审修正：缺失/损坏也建行**）：
   - 读取状态行（内容/游标/revision）。
   - 计算目标安全游标：当前会话中 `status=1`、同口径 user 消息且坐标**严格早于 user 目标**（无则空串）；assistant 目标保持坐标 `<= 目标`（含端点）的最后一条同口径 user 消息坐标（新 `(created_at,id)`）。user 目标已隐藏，游标不会指向目标本身。
   - 规则：
     - 行**缺失**：插入一条新行，cursor = 上述目标安全游标，`revision=1`（使 rewind 前启动、按「行不存在」读取的 runner 无法再 INSERT 成功）；
     - 行存在：若游标解码失败（损坏）、或 user 目标下旧游标坐标 `>= 目标` / 指向目标本身、或 assistant 目标下坐标 `> 目标` → 更新为上述目标安全游标；否则/空游标 → 保持原游标；**无论游标是否变化，`revision = revision + 1`**；
     - 不删除行、不保留损坏游标；记录日志（修复损坏游标时）。
   - **实现约束**：必须在事务内用专用 helper（§5 `SaveRewindProfileStateTx`/内部 boundary 变体，raw UPDATE）写 cursor+`revision=revision+1` 与缺失行 insert `revision=1`；**禁止复用无条件 `SaveSuccessTx`**（其 upsert 不写/不递增 revision，会破坏 CAS 保护）。
   - **user 目标重复 rewind**：目标已不可见 → 前置校验返回 400 边界错误，不再幂等成功/递增 revision；assistant 目标仍可重复 rewind（保留目标，revision 每次 +1）。
   - 其他 conversation-scope consumer 目前只有 `profile_extract`；`event_assemble` 是用户域不动。未来新增会话域坐标 consumer 需实现同样 rewind 回退钩子。
6. 提交。不取消已有的 `conversation_idle` 延迟任务：到期后按新可见消息 + 回退后的游标执行，无新消息即空跑；新消息照常触发防抖入队。

### 4.4 单条消息删除（保持不变）

`DELETE /api/conversations/:id/messages/:msgId` 维持现状 `MessageRepo.SoftDelete`（`status=2`，各会话已独立，无跨会话影响），不新增角色校验或 404 语义变更（与既有行为一致，避免扩大改动面）。被删消息若恰好是 compaction 的 `through`，读取侧按既有「软删 through 行仍存在 → checkpoint 仍可用」语义；新写入压缩的边界校验见 §4.5。

### 4.5 压缩检查点与 usage

- `LoadHistory` / `LatestValid` / `loadCompactionTail` / `executeCompaction` / `resource_inject` 主逻辑与 SQL 保持不变（从 `messages.conversation_id` 读取）。Fork 复制的新会话拥有完整消息与重映射后的最新 compaction，行为与普通会话一致。
- **`CreateIfConversationActive` 新写入校验（评审收敛为确定契约）**：
  - 仍先拿 opLock（§4.8）并 `lockRows` 锁会话行，校验会话存在且 `is_deleted=false`。
  - **`through_msg_id` 必须存在于 `messages`、`conversation_id = 本次压缩会话`、且 `status IN (0,1)`**（与 `filterRenderableMessages` 的「渲染口径正常」一致；拒绝 rewind 产生的 `status=2`、历史隐藏 `status=3`、找不到或跨会话的 through）。校验失败返回 `(false, service.ErrCompactionBoundaryStale)`。
  - `keep_from_msg_id` 非空时：必须存在且 `conversation_id = 本次压缩会话`（允许 `status=2` 历史软删，沿用既有 `loadCompactionTail` 容忍软删 keep_from 的语义），且坐标不晚于 through；否则同样 `ErrCompactionBoundaryStale`。
  - 会话不存在/已归档删除返回 `(false, nil)`，沿用 `ErrConversationInactive`。
  - 为避免改变现有语义/测试：该检查只约束**新写入**的 compaction；`LatestValid` 读取旧行仍接受物理存在即可（软删 through 旧 checkpoint 继续有效）。现有 repo 测试中「不存在的 through 也能写」的夹具需改为真实消息；新增「through 已被 rewind 软删 → 不写入」用例。
  - **sentinel 固定**：`service.ErrCompactionBoundaryStale`（消息/边界校验失败）；`agent.ErrConversationInactive` 仅表示会话行不活跃/不存在。`executeCompaction` 原样向上传递 `ErrCompactionBoundaryStale`，不得折叠成 inactive。
  - **调用方契约固定**：
    - 自动压缩（`startAutoCompaction` 后台 goroutine）：`ErrCompactionBoundaryStale` / `ErrConversationInactive` / `ErrNothingToCompact` / `ErrAutoCompactionSkip` 只记日志跳过，**不调用 `markAutoCompactionFailed`（不写 10 分钟冷却）**；其他失败仍写冷却。下一次新消息/阈值判断再尝试。
    - Worker 续跑同步压缩（`maybeCompactWorkerResumeHistory`）：`ErrCompactionBoundaryStale` 与 `ErrConversationInactive` 列入当前 skip 分支（记日志、不写冷却、按原历史继续），其他错误仍写冷却。
    - overflow 同步恢复：`recoverMainOverflow` 签名改为 `(recovered bool, err error)`；`ErrCompactionBoundaryStale` / `ErrConversationInactive` 返回 `(false, err)`，`orchestrator_react.go` 两个调用点据此向客户端发送 `error` 事件（可读中文文案 "会话内容已变化，请重试"，写入 `UserErrorMessage` 映射或本地常量）并置 `state.failed=true`，不重试/不降级成 LLM API 错误；其他失败沿用现有 false 处理。
    - 手动压缩接口（`controller/compact.go`）：`service.ErrCompactionBoundaryStale` 返回 **409** 中文错误（"会话内容已变化，请重新压缩"）；`ErrConversationInactive` 保持现有 404；其他 500。补 controller/agent 测试。
- `/usage`：读取逻辑与窗口起点规则不变（最新合法 compaction through 时间为 `windowStart`，无则整会话成本）。Fork 不复制 `llm_cost_details`：A1 的 `conversation_cost/window_cost` 只含 A1 自身调用；`context_tokens` 取 A1 最新 assistant 消息（复制历史保留 `extra.usage`）。Rewind 不删费用记录；被 rewind 软删尾部消息对应的调用费用仍按时间窗计入（不按消息状态回滚费用，接受该口径）。

### 4.6 后处理

- **`profile_extract`（会话域）**：读取逻辑不变（按会话 `status=1` 的 user 消息 + 游标）；fork 初始化新 ID 游标（§4.2 步骤 5）；rewind 按 §4.3 步骤 5 回退/建行并递增 revision。
- **`event_assemble`（用户域）**：不变（读 `user_memories` 变更游标；不复制/不回滚记忆与事件）。
- **`conversation_idle`**：fork 不建任务；rewind 保留既有 pending 任务；新消息结束照常防抖入队；不改调度/重试/无痕耗尽转投逻辑。runner 对 conversation-scope consumer 只在「读取状态快照」与「CAS 写入」两小段持 opLock（不持锁跑 LLM）。
- **并发保护：`postprocess_states.revision` CAS（评审修正「行缺失」语义）**：
  - **保持 `Get` 现有签名 `(*model.PostProcessState, error)`（缺失返回 `(nil,nil)`）**，不新增 exists 返回值；runner 以 `exists := st != nil` 判断，记录 `expectedRevision`（存在取 `st.Revision`，不存在视为 0 且 `exists=false`）与 cursor（存在取 `st.Cursor`，不存在为空串）。
  - **`SaveSuccessIfRevision(ctx, consumer, scopeType, scopeID, snapshot, nextCursor, at) (bool, error)`**（`snapshot` 含 `Exists/Revision`）：
    - 行存在：`UPDATE postprocess_states SET cursor=?, last_error='', last_run_at=?, revision=revision+1, updated_at=? WHERE consumer=? AND scope_type=? AND scope_id=? AND revision=?`；`RowsAffected==1` → true，否则 false；
    - 行不存在：`INSERT ... (consumer, scope_type, scope_id, cursor, last_error='', last_run_at, revision=1, updated_at) ON CONFLICT DO NOTHING`（SQLite/MySQL `Clauses(clause.OnConflict{DoNothing:true})`）；`RowsAffected==1` → true，冲突 → false（并发他人已建行）。
  - **`SaveErrorIfRevision`**：行存在时按 revision 条件更新 `last_error/last_run_at/revision+1`（不改 cursor）；行不存在时 `INSERT`（`cursor=""`, last_error, last_run_at, revision=1）`ON CONFLICT DO NOTHING`，返回是否写入；冲突 → false。
  - **runner 处理**：保存返回 false 表示处理期间 rewind/fork 或另一执行修改了状态：记日志并按 **no-op 成功返回（不返回 error，不触发 3 次重试）**；下次新消息/新任务按最新状态游标执行。保存返回 DB 错误仍按原有 error 路径记录/重试。
  - 无条件 `SaveSuccess/SaveSuccessTx/SaveSuccessBatchTx` **只保留给启动迁移 Phase A/B 与 fork 新行初始化（revision=0，迁移沿用现有语义）**；**rewind 不得复用**：存在行必须 `UPDATE cursor=?, revision=revision+1, updated_at=?`，缺失行 `INSERT ... cursor, revision=1`（专用 helper / raw SQL，§5）。
  - **为什么 rewind 必须为缺失行建行**：否则 rewind 前启动的 runner（读到行不存在）可在 rewind 后用 `INSERT DO NOTHING` 成功写入 `m10` 新游标（被截断消息），或永不创建状态行导致每次从空游标重跑（reviewer P0）。规则见 §4.3 步骤 5。
- **启动迁移 `MigratePostProcessingV1`**：Phase A/B/C 逻辑不变（按对话域扫描顶层会话初始化水位；现有会话消息本就是 owner）；`PostProcessState.Revision` 默认 0。启动不新增任何回填任务。

### 4.7 无痕销毁与资产/隐私边界

规则（服务层校验）：

- **禁止从无痕会话 fork**：fork 事务锁内读源 `extra.ephemeral == true` → 409 拒绝（"无痕会话不支持分叉"）。
- **被 fork 过的会话禁止切换为无痕**：`UpdateEphemeral(convID, true)` 事务内检查 `EXISTS (SELECT 1 FROM conversations WHERE forked_from_conv_id = :convID)`（含归档的直接子会话）；存在则返回 `service.ErrHasForkChildren`（sentinel）并记日志，不改 extra；controller `updateConversationEphemeral` 将该 sentinel 映射 409 中文文案（"该会话已有分叉，不能切换为无痕"）。子会话物理销毁后该行删除，之后源才可切无痕。检查只按直接 fork 子会话，任意层级 fork 链中每个有 fork 后代的节点都会被其直接子会话挡住。
  - 目的：fork 复制出的消息 `artifacts_json / tool result 的 raw_id` 仍按 ID 引用源会话的 `artifacts / raw_contents`；源一旦无痕销毁会物理删这些数据导致子会话引用悬空。归档（`SoftDelete`）只改 `is_deleted`，不删附属数据，不受限。
  - fork 子会话本身可以切无痕（只要它没有被自己 fork 出的子会话——同一条 `forked_from_conv_id` 守卫覆盖）；它销毁时只删除自身 scope 的新消息/新产物/新原文/水位与复制出的 embedding，不碰源会话数据。若该 fork 子会话下已有 worker 子会话（`parent_id=子会话`），既有 `ListScopeIDs` 会把它们一并纳入销毁 scope（既有父会话销毁语义，保留）。
- **Fork 后的无痕销毁**：`BeginPurge`/`PurgeMessageBatch`/`FinishPurge` 完全沿用现有实现（消息都已单会话独占）：按 `messages.conversation_id IN scope` 软删/硬删消息、删对应 message embeddings、删 scope 的 artifacts/raw_contents/compactions/postprocess_states；不会涉及源会话。Fork 复制的 `status=1` 消息/compaction/水位/embedding 随新会话 scope 正常销毁。内存向量清理依赖 `conv_id` metadata（§4.2 步骤 6 + Warmup 补齐）。
- **共享的用户级资产**：artifacts 被用户手动删除、图片/文档被删除会影响所有引用它的会话（既有资产语义）；`raw_contents` 按既有 TTL（`archive.after_days`）清理，不因 fork 子会话延长；源会话在子会话存在期间不会被无痕销毁。
- `ListScopeIDs` / `ListSubConversationIDs` 仍只看 `parent_id`，fork 会话 `parent_id=NULL` 不会被误当 worker 子会话纳入源销毁 scope。

### 4.8 并发与事务边界（评审修正包分层、SQLite、重叠 chat）

单实例部署（本地版/云端单进程）。**每会话 opLock 与 chat 活跃登记统一放进 `service` 包的单例 `ConversationRuntime`**（`service/conversation_runtime.go`），由装配层只创建一份并注入所有使用方——**禁止各处各自 `new` 一份锁**（否则静默失效）：

- **唯一实例与注入链（明确落点）**：
  - `app.InitRepos` 中 `rt := service.NewConversationRuntime()`，存入 `app.Repos.Runtime`；`NewConversationRepo(db, rt)`、`NewMessageRepo(db, rt)`、`NewConversationCompactionRepo(db, rt)`（以及需要 opLock 的 repo 构造函数）持有同一 `rt`；更新所有测试构造调用。
  - `agent.PostProcessRunnerConfig` 增加 `Runtime *service.ConversationRuntime`，`appinit/agents.go` 传 `repos.Runtime`。
  - `controller.RouterConfig` 增加 `Runtime *service.ConversationRuntime`，`appinit/router.go` 传 `repos.Runtime`；`controller/chat.go`、`chat_stop.go`、`compact.go`、`conversations.go`（`stopChat`、`updateConversationEphemeral`、fork/rewind handlers）统一使用 `RouterConfig.Runtime`；删除 controller 包级 `chatStops` 全局变量及旧单槽 map 实现（必要处薄封装调 runtime）。
  - `ConversationRepo.extraLock` 合并到 `runtime` 的 opLock（删除 repo 自带 `extraMu`）；`UpdateExtraField`/`UpdateEphemeral`/`BeginPurge`/`FinishPurge`/`MessageRepo.Create`/`SoftDelete`/`CreateIfConversationActive`/`ProcessConversationIdle` 状态临界区/fork/rewind 全部用同一个 `rt.Lock(convID)`（或按 scope 键）。
- **每会话 opLock**（按 convID 键互斥）：
  - 持有者：`MessageRepo.Create`（短临界区）、`MessageRepo.SoftDelete`（单条删除）、`ForkConversation`（整个复制事务）、`RewindConversation`（整个事务）、`UpdateEphemeral`/`UpdateExtraField`、`BeginPurge`/`FinishPurge` 的会话临界区、`CreateIfConversationActive`（本身在 service，也需拿 opLock 覆盖 SQLite 无效行锁的情形）、`ProcessConversationIdle` 的状态读取与 CAS 保存小临界区（不持锁跑 LLM）。
  - 避免同 key 重入：公共入口取锁，事务/内部 helper 使用无锁版本；先 opLock，再 DB 事务（事务内先 `lockRows` 锁 `conversations` 行再写其他表），禁止反向获取。
  - SQLite 行锁为 no-op：以上写路径靠 opLock 串行；事务内仍用 `retryOnSQLiteBusy` 处理 SQLite busy（既有 helper，重试上限 5 次），并补 SQLite 并发测试（每会话操作不会撞锁失败或竞态绕过 through 校验）。
- **Chat 活跃登记（多 token）**：
  - `ConversationRuntime` 从「每会话一个 channel」改为**每会话活跃 token 集合**（每 token 内含自己的 channel）：`Register(convID)` 在已有活跃 token 时关闭所有旧 token 的 channel 取消旧循环（保持既有语义），但旧 token 保留在集合中直到其 `Unregister`；`Unregister(convID, token)` 只移除自己的 token；**`IsRunning(convID)` 在集合非空时恒为 true**。
  - **`Stop(convID)` 固定行为**：关闭该会话集合内所有尚未关闭的 token channel，集合非空即返回 `true`（即使都已关闭也返回 true，与既有「存在注册即 true」语义一致）；集合为空返回 false。`/api/chat/stop` 的 `stopped` bool 语义不变。
  - 修复 reviewer 指出的「新 chat 替换旧 channel 后旧循环脱管，`IsRunning` 返回 false，旧循环晚到工具结果仍写入」窗口：旧 handler 的 `defer Unregister` 执行前 `IsRunning` 一直为 true，fork/rewind 均被 409 拒绝；所有 handler 用 `defer Unregister` 覆盖 panic。
  - **Chat 注册+历史加载在 opLock 内**：`controller/chat.go` 改为在 opLock 临界区内先 `Register` 运行 token，再执行 `LoadHistory`/plan notice 等读取，释放 opLock 后进入 LLM 循环；`defer Unregister` 不变。fork/rewind 在 opLock 内检查 `IsRunning` 并直到事务提交都持锁。聊天期间每次落库仍在 `MessageRepo.Create` 的 opLock 短临界区串行。补重叠 chat + fork/rewind 并发测试。
- **与 compaction**：`CreateIfConversationActive` 先拿 opLock，再事务 `lockRows` 锁会话行并执行 §4.5 校验；与 fork/rewind 的锁顺序一致（opLock → tx 行锁）。`executeCompaction` 在 LLM 期间发生 rewind：提交前校验失败不写入（`ErrCompactionBoundaryStale` 按 §4.5 处理）；极端残留由 `LatestValid`/rewind 删除兜底。
- **与后处理**：rewind 只递增 revision / 建行；idle runner 的 `SaveSuccessIfRevision/SaveErrorIfRevision` CAS 失败按 no-op 成功，不覆盖 rewind 结果（§4.6）。
- **Fork 长事务**：长历史（样本最大 18.8MB）复制在单个事务中分批 insert，期间持有源会话 opLock，源会话的新消息 append/rewind/fork 需等待；可接受（个人规模），不拆多事务以免半截会话。
- 多实例部署假设：opLock/CAS 依赖单实例；未来多实例需升级为 DB 锁/版本号（与现有 extraLock/chatStops 同一前提，列入风险）。

### 4.9 API 契约、错误码与检索重复契约

| 方法 | 路径 | 请求 | 成功响应 | 错误 |
|---|---|---|---|---|
| POST | `/api/conversations/:id/fork` | `{"message_id":"...", "title":"..."}`（title 可选；trim 后为空 = 沿用源会话标题；非空 >200 rune 非法） | **200** 新会话摘要对象（含 `id/user_id/title/is_default/ephemeral/agent_id/agent_name/mode/created_at/updated_at`，`forked_from_conversation_id/forked_from_message_id`；不内联消息） | 403 非属主；404 会话或消息不存在/消息不在本会话；400 参数非法、title 超长、消息不可见（`status!=1`）、内部消息、非 user/assistant、带 tool_calls 的 assistant；409 源会话无痕/运行中 chat/归档未恢复/子会话 |
| POST | `/api/conversations/:id/rewind` | `{"message_id":"..."}` | **200** `{"status":"rewound","conversation_id":"...","message_id":"..."}` | 403/404/400/409 同形（无痕会话允许 rewind；worker 子会话 409；归档/运行中 chat 409） |

- 错误码沿用现有鉴权语义：`requireConversationOwner` 未找到 404、非属主 403；消息在本会话但状态/类型/安全边界不合法 400；不存在或属于别的会话 404；服务层错误映射由 controller 固定并测试。统一 `view.JSONError`、`X-API-Version` 路由组；不新增公开接口、不改 SSE 事件类型。
- 响应中的消息结构/`conversation_id` 字段不变（复制后的消息本来就是 A1 的行；查询 A1 返回 `conversation_id=A1`）。
- **字段对齐（明确 handler）**：本仓库**没有** `GET /api/conversations/:id` 详情接口。仅 `listConversations`（含 archived 分支返回的列表项 map）显式追加 `forked_from_conversation_id` / `forked_from_message_id`（nil 时不输出/omitempty）；fork 接口响应自身带这两个字段；`createConversation` / `getDefaultConversation`（`GET /api/conversations/default`）创建/返回的会话不可能是 fork 子会话，不新增这两个字段（保持现有字段集）；`getDefaultConversation` 等映射不被改动。补 controller 测试。
- **`UpdateEphemeral` 新错误映射**：`service.ErrHasForkChildren` → 409 中文文案（§4.7）；`gorm.ErrRecordNotFound` 仍 404；service 写入 `controller/conversations.go` 落点。
- **`POST /api/chat/stop`**：请求/响应不变；多 token 下 `Stop` 按 §4.8 关闭全部并返回 true；`stopped` 语义不变。
- 同步更新 `internal/controller/testdata/routes.golden`（两条新路由）与路由注册测试。
- **Fork user 边界语义（2026-12-24 变更）**：目标为 user 消息时，响应与列表字段不变（`forked_from_message_id` 仍为 M），新会话消息集合不含 M、可为 0 条（仅当 M 之前无可见消息）；被选中的 M 由客户端放进新会话输入框。assistant 目标保持 inclusive。详见 §4.2。
- **Rewind user 边界语义（2026-12-24 变更）**：目标为 user 消息时，目标本身及其后可见消息置 `status=2`（exclusive），只保留严格早于目标的可见历史；不回填输入框，客户端仅重载历史。compaction 删除 `through >= 目标`、`profile_extract` 游标严格早于目标；重复 rewind 同一 user 目标返回 400（目标已不可见）。assistant 目标保持 inclusive（保留目标）。详见 §4.3。
- **检索重复契约（评审明确）**：fork 复制消息与 message embeddings 后，跨会话检索（`unified_search` 的 history/simple_history 按 user 过滤、`message_search` 未指定 conversation_id 的搜索/计数）会同时命中源会话与 A1 的同内容消息（不同消息 ID/会话）。**本次接受该重复**（每个会话是独立历史副本，按消息各计一次；会话内检索只命中当前会话）；在测试里断言 fork 后源/子各一条，并记录为已知语义，不做跨会话去重（未来若需要可加会话偏好/去重）。`deleteMessage` 接口不改。
- `DELETE /api/conversations/:id/messages/:msgId` 不改动（§4.4）。

### 4.10 前向兼容场景（老会话 / 从未压缩 / 旧数据）

| 场景 | 兼容性 | 依据 / 注意点 |
|---|---|---|
| 老会话从未压缩 | 可用 | 无需回填；fork 直接复制 `status=1` 消息（user 边界严格早于 M；assistant 边界 ≤M），compaction 空集；A1 `LoadHistory` 走「无合法 compaction → 全部可见消息」；rewind 软删尾部、无越界 compaction 可删。 |
| 老会话已有 compaction | 可用 | 消息 ID 重映射后复制最新合法 compaction；若 `through/keep_from` 对应消息是历史 `status=2` 未被复制，则跳过 compaction 复制，A1 回退为原始可见消息（保守正确）。 |
| 老消息 `status=2/3` | 兼容 | 不复制；`LatestValid`/展示过滤行为不变。 |
| 老 user 消息 `xml_context`（legacy） | 兼容 | extra 为 NULL/空串/纯空白视作空对象；非空且合法 JSON 的 legacy 消息 XML 置空并写 `fork_legacy_replay` 标记，`BuildMessagesForFlash` 回退 `SimpleUserContent` 与源重放一致；含 planNotice marker 的保留；`envelope_v>=1` 原样保留；非空且非法 JSON 的 extra 保留原 XML 不写 marker。 |
| 老会话旧 `mode=strict` | 兼容 | fork `NormalizeConvMode` 归一 `plan`。 |
| 老 `extra`（旧窗口字段/`tool_exposure` 等） | 兼容 | fork 白名单只复制 `used_tool_ids/event_focus`；rewind 不动。 |
| 归档老会话 | 需先恢复 | fork/rewind 拒绝归档（409），恢复后正常。 |
| 无痕老会话 | 禁止 fork；rewind 可用 | rewind 只改自身 `status`/compaction/游标/计划；无痕销毁沿用现有逻辑。 |
| 缺 `postprocess_states` 行 | 兼容 | runner 首次保存按 upsert CAS 建行；fork 自己初始化；rewind 确保建行（§4.3/§4.6）。 |
| 旧 `ConversationSummary`/计划/提醒/分享 | 兼容 | 不复制不删除；rewind 清计划、保留旧摘要/分享/提醒/产物（§4.3 步骤 4）。 |
| `artifacts` / `raw_contents` 引用 | 兼容（有守卫） | 源存在 fork 子会话时禁止无痕销毁；手动删产物/TTL 为既有共享资产语义；见 §4.7。 |
| 子会话（worker） | 兼容 | 禁止 fork 子会话；禁止 rewind 子会话（409）；父 rewind 保留既有 worker 子会话行/消息/费用；父时间线不含子会话消息；usage 子会话汇总不变；fork 的新会话没有子会话。 |
| usage 费用 | 兼容 | 不复制成本；A1 只统计自身调用；历史 usage 信息随复制消息 `extra` 保留；rewind 不删费用，被截断消息对应费用仍在窗口/会话成本内（接受口径）。 |
| 旧消息 ID 随机 UUIDv4 | 兼容 | 不改写旧 ID；新消息（含复制）统一单调 ID；复制按原全序生成，同毫秒有序；`ORDER BY created_at` 的时间序查询补 id tie-break，`ListByConversationCursor` 锚点仍为 created_at（同毫秒跨页不保证）。 |

### 4.11 回滚兼容与限制

- AutoMigrate 只加列/新字段，旧二进制忽略多出列可正常读写；fork/rewind 产生的是普通 `messages` 行 + compaction 行 + `status` 状态，旧二进制能正确显示 fork 会话与 rewind 隐藏：
  - Fork 子会话在旧二进制里是完整独立会话（消息已复制）。
  - Rewind 隐藏靠 `status=2`，旧二进制同样过滤 `status=1`；rewind 清空 plan 是正常删除行。
  - 复制的新 compaction 行 IDs 有效，旧二进制可直接使用。
  - Fork 复制的 legacy XML 已置空但旧二进制不认识 `fork_legacy_replay` 标记：`BuildMessagesForFlash` 旧逻辑对空 XML 的 user 消息会直接使用原始 `Content`（丢时间戳，但不会崩溃/丢正文）；回滚期间属于已知展示降级，重新升级恢复。
- **回滚风险**：旧二进制没有「被 fork 过的源会话禁止切无痕」守卫；回滚期间不要对存在 fork 子会话的源会话执行无痕销毁（会删源 artifacts/raw_contents 使子会话引用悬空）。旧二进制也不会使用单调 ID 生成器，回滚期间新写消息仍为随机 UUID（同毫秒顺序可能漂移；恢复升级后不回溯修正旧数据）。
- 回滚后旧二进制不提供 fork/rewind 接口，已有数据无损；重新升级无需迁移/回填。

## 5. 代码改动落点

- `model/conversation.go`：`ForkedFromConvID/ForkedFromMsgID`；`model/postprocess_state.go`：`Revision`；`app/init_db.go`：AllModels 不变（AutoMigrate 自动加列）。
- **共享基础（避免包循环）**：
  - `internal/idgen/idgen.go`（保留既有 Snowflake `Next()`）：新增 `NewMessageID()` 单调有序消息 ID（36 字符 UUID 形式、lowercase hex、同毫秒计数递增，实现/测试独立）。替换全部消息创建点：`agent/orchestrator_context.go::mkUserMsg`（user；不改 `orchestrator_react.go` 的 `TurnID`）、`agent/orchestrator_persist.go::saveAssistantMsgWithFlags`、`saveToolMsgWithInject`、`agent/orchestrator_verify.go`、`agent/subagent.go`（各消息创建点）、`controller/reminders.go`；测试夹具走同一 helper（可用可重置/注入时钟的变体）。
  - `service/conversation_runtime.go`：唯一 `ConversationRuntime`（每会话 opLock + 每会话多 token chat 活跃登记 `Register/Unregister/Stop/IsRunning`）。创建点与注入链见 §4.8：`app/init_repos.go`（`Repos.Runtime`，传给 `NewConversationRepo/NewMessageRepo/NewConversationCompactionRepo` 等）、`appinit/router.go`（`RouterConfig.Runtime`）、`appinit/agents.go`（`PostProcessRunnerConfig.Runtime`）；`controller/chat.go`、`chat_stop.go`、`compact.go`、`conversations.go::stopChat/updateConversationEphemeral` 全部改用它；删除包级 `chatStops` 与旧 repo `extraMu`/`extraLock`。
  - 共享消息边界 helper（放 service 或 model，如 `service.IsSafeMessageBoundary(m *model.Message) bool`）：实现与现有 `safeBoundaryIndex` 相同的规则（user；assistant 的 `tool_calls_json` 为空/解析 len==0；非法 JSON 记日志按安全放行）；`agent/compaction.go::safeBoundaryIndex` 改为调用它，fork/rewind 校验也调用同一 helper。
  - `fork_legacy_replay` extra 标记读写 helper + `planNoticeMarker` 共享常量放到 service/model 可被 agent/controller 共同引用的包（解除 controller→service→controller 依赖）。
  - `service` 侧定义最小向量接口 `MessageVectorIndexer`（`UpsertMessage(msgID,userID,convID,vec)` 等），由 app wiring 用 `agent.VectorStore` 实现；fork 提交后调用。
- 新增 service（建议 `service/fork_rewind.go` 或 `conversation_fork_repo.go`）：
  - `ForkConversation(ctx, ForkInput) (*model.Conversation, error)`：opLock → 事务锁源行 → 校验（安全边界/非无痕/非归档/非子会话/title）→ 建会话 → 按边界包含规则（user 边界严格早于 M，assistant 边界 inclusive）选出消息、按原全序生成新 ID 并批量复制消息（裁 request_json/response_json；xml 按 §4.2 规则；extra 标记）→ 复制并重映射最新 compaction → 插入 profile 初始水位 → 复制 message embeddings → 提交 → 事务外通过 `MessageVectorIndexer` 热注册（失败日志降级）。
  - `RewindConversation(ctx, RewindInput) error`：opLock → 事务锁会话行 → 校验（顶层会话/安全边界；user 目标已隐藏时 400）→ user 目标软删 `status=1` 坐标 `>= 目标`（含目标本身）、assistant 目标软删 `> 目标` → 删越界 compaction（user `through >= 目标`、assistant `through > 目标`）→ 删 `conversation_plans` → ensure/回退 `profile_extract` 游标并 bump revision（user 目标严格早于目标的可见 user，缺失建行 `revision=1`、存在专用 UPDATE `revision=revision+1`，含损坏修复与等于目标的旧游标回退）→ 提交。
  - 公共 helper：`NewMessageID` 调用、`copyMessageRows`（列清单/批量）、`copyLatestCompaction`、`copyMessageEmbeddings`、`ensureProfileExtractStateTx`/`resetProfileCursorTx`/`SaveRewindProfileStateTx`（不得复用无条件 `SaveSuccessTx`）、`lastUserMessageCoordTx`（按目标角色支持严格早于/含端点，基于 `messages` 查询，**仅供 rewind 目标安全游标使用**；fork 初始游标不得调用该 helper 取端点，必须从已复制消息集合/新 ID 映射中取最后一条同口径 user 消息，无则空串）。
- `service/message_repo.go`：消息创建处接受调用方传入的新 ID（不再包内生成）；`Create/SoftDelete` 加入 runtime opLock；补齐时间序查询 `id` tie-break（`ListByConversation`、`ListByConversationRecent`、`loadBefore`、`loadAfter`、`loadMessagesInRange`、`buildRoundsFromUserMsgs`、`ListRecentRounds` 等，方向与 `created_at` 一致）；新增 `ConversationIDsByMessageIDs` 批量查询供 Warmup 补 `conv_id`。
- `service/postprocess_state_repo.go`：保持 `Get` 签名；新增 `SaveSuccessIfRevision` / `SaveErrorIfRevision`（存在按 revision 条件 UPDATE；缺失按 ON CONFLICT DO NOTHING INSERT revision=1；返回是否写入）；新增 rewind 专用事务写方法（存在行按 revision 无条件 bump/cursor 更新、缺失 insert revision=1）；无条件旧方法只留给迁移与 fork 新行（revision=0）。
- `agent/postprocess.go`：runner 用 `st != nil` 判 exists，记录 revision，读取快照与 CAS 保存两段持 runtime opLock（不持锁跑 consumer）；保存走条件方法；false 记日志按 no-op 成功不重试；错误保存亦条件化。
- `agent/orchestrator_history.go`：`buildMessagesForFlash` user 分支补 `GetForkLegacyReplay` + 空 XML → `SimpleUserContent` 路径（非 fork 旧消息行为完全不变）。
- `service/conversation_compaction_repo.go`：`CreateIfConversationActive` 拿 opLock + 校验会话活跃 + through 消息存在于本会话且 `status IN (0,1)` + keep_from 存在/属于本会话/坐标不晚于 through；校验失败返回 `(false, service.ErrCompactionBoundaryStale)`；更新现有 repo 测试夹具（through 必须真实存在且 status 0/1）。
- `agent/compaction.go` / `agent/compaction_flow.go` / `agent/orchestrator_react.go` / `controller/compact.go`：`ErrCompactionBoundaryStale` 传递；auto/worker 续跑 stale/inactive 不写冷却；`recoverMainOverflow` 改返回 `(bool, error)`，overflow 调用点发送可读 error 事件且不重试；手动 409 中文；`safeBoundaryIndex` 改调共享 helper；补测试。
- `agent/retrieval/history_source.go`：`Warmup` 固定按 `embedding.entity_id` 批量查消息补 `conv_id` metadata（查不到消息/查询失败记日志跳过，继续加载其余）；message vector Upsert metadata 规范 `{type:"msg",user_id,conv_id}`；补 MessageRepo 批量查询落点。
- `service/conversation_repo.go`：`UpdateEphemeral(true)` 增加 `ErrHasForkChildren` 检查（`EXISTS forked_from_conv_id=convID`，含归档子会话）；`extraLock` 合并到统一 opLock（`UpdateExtraField`、`BeginPurge`、`FinishPurge` 等全部用 runtime，禁止双锁）；构造函数接收 runtime。
- `controller/chat.go`：opLock 内先 `Register` 再 `LoadHistory`/plan notice；`controller/chat_stop.go`：删除包级 `chatStops` 实现，改为 runtime 薄封装/调用 runtime；`controller/compact.go`：改 runtime 检查 running + 手动压缩 `ErrCompactionBoundaryStale` → 409；`controller/conversations.go`：新增 fork/rewind handler（调 service，错误映射 403/404/400/409）、`stopChat` 用 runtime、`updateConversationEphemeral` 映 `ErrHasForkChildren` → 409、`listConversations` 列表项加 `forked_from_*`（`createConversation`/`getDefaultConversation` 不加字段）；`controller/reminders.go`：消息 ID 改统一生成器；`controller/router.go`：`RouterConfig.Runtime` + 注册两条路由；`app/init_repos.go`/`appinit/router.go`/`appinit/agents.go`：注入 runtime；更新 `routes.golden` 与所有测试构造。
- 不改：`agent/history_loader.go`、`agent/compaction.go` 的主逻辑/阈值（仅复用共享边界 helper 与 sentinel 处理）、`agent/profile_worker.go` 读取、`agent/event_worker.go`、`tool/message_search.go`、`tool/unified_search_sources.go`、`agent/retrieval/*` 检索逻辑（仅 Warmup）、`resource_inject`、`conversation_messages.go`（只经 MessageRepo 排序 tie-break 受益）、`usage` 响应字段、`admin` 读接口、`DeleteMessage`。

## 6. 测试与验收

- **L1/L2（默认测试）**：
  - `service`：
    - Fork 复制：列正确（`request_json/response_json/xml_context` 按规则；其余列/`status=1`/`created_at`/`is_internal` 保留）；只复制 `status=1` 且满足边界包含规则（user 边界严格早于 M、不含 M、目标之前无可见消息时可 0 条；assistant 边界 `<= M`；含 system/tool/internal 行，不含 status 2/3）；`forked_from_msg_id` 仍记目标 M；user 边界 fork 响应不内联/不要求 M 被复制；新消息 ID 按原顺序单调且全局生成器在 fork 后同毫秒续聊仍排在边界之后（含 `mkUserMsg` 等全部创建点走 `idgen.NewMessageID`）；旧→新映射；事务失败全回滚；新会话标题/mode 归一/extra 白名单/来源字段/`title` 超 200 rune 400、空白 title 沿用源标题；`xml_context` 三态矩阵（envelope_v>=1 保留；legacy 清空+`fork_legacy_replay`；legacy 含 planNotice marker 保留；extra NULL/空串/空白按空对象清 XML 写 marker；非空非法 JSON 保留 XML 不写 marker）；`BuildMessagesForFlash` 对源与 fork 复制消息输出字节一致（legacy/frozen/plan notice）。
    - 时间序：`MessageRepo.ListByConversation`/`ListByConversationRecent`/轮次/loader 对同毫秒消息按 `(created_at,id)` 确定排序；`ListByConversationCursor` 同毫秒跨页限制写入文档/测试用例不假装保证。
    - Compaction 复制：最新合法行复制并重映射 through/keep_from；边界早于 checkpoint/through 为 status2/through 指向被排除的 user 边界时跳过；`CreateIfConversationActive` 接受 status 0/1、拒绝 status2/3/跨会话/不存在 through（返回 `ErrCompactionBoundaryStale`）、接受软删 keep_from、拒绝 keep_from 晚于 through、会话缺失/已删返回 inserted=false/ErrConversationInactive；自动 stale/inactive 不写冷却；worker 续跑 stale/inactive 不写冷却；overflow stale 返回可读错误且不重试；手动 stale 409、inactive 404。
    - Rewind：user 目标 exclusive（目标本身及其后 `status=2`，更早保留；目标为可见首条时 0 条可见；不回填输入框；重复 rewind 同目标 400 且状态不变）；assistant 目标（仅 API 兼容）inclusive（含目标，只隐藏其后，重复 rewind 仍 200/bump revision）；同毫秒按 `(created_at,id)` 全序比较（同毫秒 id 更小保留、目标及更大隐藏）；只影响本会话；越界 compaction 删除（user through>=目标含目标、assistant through>目标）/边界内保留；`conversation_plans` 删除且 summaries/shares/reminders/artifacts 保留；父 rewind 保留既有 worker 子会话/费用，worker 子会话 rewind 拒绝（409）；profile 游标回退规则（user 目标严格早于目标、缺失/损坏/坐标>=目标/指向目标回退，assistant >目标回退含目标、≤目标保持、空游标保持、缺失建行 revision=1、损坏修复、每次 bump revision；使用专用 tx 写方法，不能用无条件 SaveSuccessTx 覆盖/漏 bump）；安全边界（带 tool_calls assistant 拒绝、非法 JSON 放行）；归档/无痕/权限校验；rewind 后 usage 仍含被截断尾部费用（接受口径测试）。
    - 无痕守卫：fork 无痕拒绝；有 fork 子会话的源 `UpdateEphemeral(true)` 返回 `ErrHasForkChildren`（含归档子会话）、handler 映 409 中文；子会话可切无痕；子会话无痕销毁不碰源；源归档后仍阻止切无痕；子会话销毁后源可切无痕；fork 子会话带 worker 子会话时按既有 scope 一并销毁。
    - 后处理 CAS：行存在条件更新；行不存在首次保存 INSERT 成功并建立 revision=1；行不存在并发两 runner 仅一个成功；`SaveErrorIfRevision` 首错建行；rewind 建行/坏游标后旧 runner CAS 失败 no-op 成功不重试；缺失行不会每次重跑全历史（回归 reviewer P0）；`Get` 签名保持 `(*PostProcessState, error)`（nil,nil）。
    - Embedding：复制行新 ID/内容一致；`MessageVectorIndexer` metadata 含 conv_id；Warmup 按消息批量补 conv_id 后可删除（无痕销毁内存向量测试）；源 user embedding 尚未写入时 fork 成功（缺该条 embedding，不报错，已知限制测试）；超保留窗旧 created_at 的复制 embedding 不随 warmup 恢复/被逐出（接受口径）。
    - 兼容：从未压缩老会话 fork/rewind、有 compaction 老会话、`status=2` 边界跳过 compaction、旧 `mode=strict`、缺 `postprocess_states` 行、旧 XML 重放。
  - `agent`：history loader 在 fork 会话（复制 compaction 重映射后）正常 checkpoint+tail+after；compaction prev/through 与 `CreateIfConversationActive`；profile worker 在 fork 初始游标只处理新消息、rewind 后不读隐藏消息；`conversation_idle` rewind 后空跑；chat 重叠注册多 token `IsRunning` 直到旧 handler Unregister；`Stop` 关闭全部并返回 true；`BuildMessagesForFlash`/containsPlanNotice 行为不变回归。
  - `controller`：fork/rewind 鉴权 403/404/400/409、成功返回 200 结构与 `forked_from_*` 出现在列表（含 archived）/fork 响应、`createConversation`/`getDefaultConversation` 字段不回归、默认标题、title 超长 400；`routes.golden` 更新；`DELETE message` 回归不变；手动压缩 `ErrCompactionBoundaryStale` 映射 409、inactive 404；无痕守卫 `ErrHasForkChildren` 409 中文文案；stop API stopped 语义回归。
  - `tool`/检索契约：fork 后 `unified_search history`/`message_search` 源与子各一条（接受重复）；会话内搜索只命中当前会话；rewind 后隐藏消息不返回；复制 embedding 生效（立即检索与重启后）。
  - 覆盖率：相对 `main` 改动块覆盖率 ≥90%，总覆盖率不低于 `COVER_MIN`（80%）。
- **L3 脚本**（扩展 `scripts/api-test-context-compaction.sh` 或新增 `scripts/api-test-fork-rewind.sh`，本地 SQLite + mock）：fork → A1 完整历史/继续聊/usage/搜索 → A rewind 到 fork 点前（user 目标 exclusive：目标与尾部隐藏、更早保留、compaction through>=目标删、游标严格早于目标、重复 400）→ A1 不变；A1 rewind 不影响 A；安全边界拒绝；title 超长 400；worker 子会话 rewind 409；无痕守卫（fork 拒绝/源切无痕 409）；重叠 chat running 时 fork/rewind 409；rewind 清计划保留提醒/产物；rewind 后 idle 空跑；XML legacy/frozen/空 extra/坏 extra 重放一致。
- **L4 本地 dev MySQL**（`XHAN_MYSQL_TEST_DSN` 门控，dev 库 `xhan_helper_test`，测试后清行）：AutoMigrate 加列；同毫秒多消息复制与 fork 后同毫秒续聊顺序（`datetime(3)` + 有序 ID + collation + 时间序查询 tie-break）；大批量复制事务/批量 insert/回滚；rewind 同毫秒范围更新（user 目标 exclusive 同毫秒 id 严格比较、compaction through>=目标删除、游标严格早于且等于目标的旧游标回退、重复 400）；`CreateIfConversationActive` 并发与状态校验（opLock/SQLite 与行锁/MySQL 双跑）；revision CAS 多连接并发；无痕守卫并发 `UpdateEphemeral`/fork；embedding 复制/删除；Warmup conv_id 查询。
- **手工/慢速验收**：真实会话 fork/rewind 隔离、fork 长会话耗时、无痕守卫错误提示、`/usage`、语义搜索、前端/客户端联调阶段另列。

## 7. 风险与已知限制

1. **Fork 写放大**：复制完整历史消息行（裁调试列后）。现实样本中位 0.09MB、p99 6.88MB、最坏 18.84MB；长会话 fork/大复制期间持 opLock 阻塞源会话 append/fork/rewind；单事务批 insert 提交。比关系表共享方案写放大高，但换来了单一读路径与极小耦合。
2. **统一消息 ID 生成器**：所有新消息（正常/fork/子会话/提醒）改用单调 36 字符小写 hex UUID 形式 ID，需与现有 `varchar(36)`/索引/collation/测试兼容；旧数据 UUIDv4 不改写。若生成器实现失误可能造成同毫秒排序/游标漂移，用 SQLite+MySQL 测试锁住。`ListByConversationCursor` 锚点仍按 created_at，同毫秒跨页边界不保证（既有游标协议；loader/compaction/后处理坐标游标用完整 `(created_at,id)`）。
3. **XML 裁剪契约**：`xml_context` 不能只清空—保留 `envelope_v>=1`/planNotice legacy；其余依赖 `fork_legacy_replay` 标记 + `BuildMessagesForFlash` 新分支；extra 空/NULL 按空对象、非空非法 JSON 保守保留。若后续代码新增读取旧 XMLContext 的功能，需要同步通知/保留策略；旧二进制回滚会丢时间戳（§4.11）。
4. **资产引用**：fork 消息仍按 ID 引用源会话 `artifacts/raw_contents`；通过「有 fork 子会话的源会话禁止切无痕」保护。用户手动删产物/TTL 清理仍按既有共享资产语义影响所有引用；源会话永久不能切无痕（除非子会话被物理销毁且无后代），需产品/文案知晓。
5. **检索重复**：源与 fork 复制消息/embedding 会在跨会话检索中各命中一条；本次接受并写入测试/契约（§4.9）。`message_search` 计数也各计一次。
6. **Embedding 复制、Warmup 与异步竞态**：Warmup 固定批量补 `conv_id` 修复无痕销毁内存向量残留（既有缺陷一并修）；复制行/向量热加载失败只降级到重启 warmup；源 user 消息 embedding 异步落库，fork 紧邻发送时可能缺失且无回填（A1 语义检索缺该条，消息/keyword 仍可见）；复制保留源 `created_at`，超保留窗旧消息向量不随 warmup 恢复且被 cron 逐出；复制量随源 user 消息数增长（未计入文本统计）。
7. **Rewind 是软删与费用口径**：被隐藏目标/尾部消息保留 `status=2` 在库中（同现有单条删除语义），不是物理删除/隐私删除；隐私删除走无痕会话（注意源会话无痕守卫）。user 目标本身也隐藏且不回填输入框，重复 rewind 该目标返回 400；Rewind 清空 plan 为破坏性但符合分支回退语义；旧摘要/分享/提醒/产物/worker 子会话保留需在 UI/文档告知；费用不删，被截断尾部调用费用仍计入 usage 窗口/会话成本（接受）。
8. **Compaction 新写入校验**：`CreateIfConversationActive` 只约束新行；旧 checkpoint 软删 through 仍可读。sentinel 固定为 `service.ErrCompactionBoundaryStale`；自动/worker 续跑 stale/inactive 不写冷却、overflow 返回可读错误不重试、手动 409、inactive 保持 404；现有 repo 测试夹具改为真实 through 消息。
9. **并发锁前提**：opLock/CAS/chat 多 token 登记依赖单实例；多实例需升级为 DB 会话锁/版本号。`ConversationRuntime` 必须由 `app.InitRepos` 单例注入 repo/router/runner/controller（禁止各自 new）；长 fork 事务期间源会话操作等待；SQLite 下所有会话级写路径必须持有同一 opLock（已列代码落点）。
10. **旧二进制回滚**：数据兼容；缺「fork 源禁无痕」守卫 + 不识别 `fork_legacy_replay`（legacy XML 重放丢时间戳）+ 随机 ID 生成（同毫秒顺序）/无新接口（§4.11）。回滚前停用相关操作，不要销毁有 fork 子会话的源会话。
11. **Chat 多 token 登记**：`Register` 取消旧循环但旧 handler 退出前 `IsRunning` 保持 true；`Stop` 固定关闭全部 token 并在集合非空时返回 true；依赖 handler 一定能执行 `defer Unregister`（panic 也需 defer 覆盖）。

## 8. 决策记录

| # | 决策 | 结论 |
|---|---|---|
| D1 | Fork 实现形态 | **方案 A**：完整历史复制（新消息 ID、裁 `request_json/response_json` 与 legacy `xml_context`、批量复制）；不建关系表、不共享消息、不维护双读模式、不做启动回填（用户 2026-12-24 确认） |
| D2 | 隔离语义 | A1 与 A 完全独立；A 任意 rewind 不影响 A1，反之亦然 |
| D3 | 无痕限制 | 禁止从无痕会话 fork；被 fork 过的源会话禁止切无痕（保护 artifacts/raw_contents 引用）；其他会话正常 |
| D4 | Fork 前未后处理存量 | 归源会话游标负责；A1 游标初始化在已复制集合最后一条 user 消息（复制后新 ID；user 边界不含 M，无已复制 user 时为空串；assistant 边界仍为含端点语义），不重抽历史画像 |
| D5 | 安全边界 | fork/rewind 边界/目标必须是 `status=1,is_internal=0` 且 user 或无 tool_calls 的 assistant（抽共享 helper，非法 tool_calls JSON 记日志按安全放行）；带 tool_calls assistant 400 |
| D6 | Rewind 语义 | **user 目标 exclusive**（客户端唯一入口）：目标本身及其后 `status=1` 消息置 `status=2`，仅保留严格早于目标的可见历史；不回填输入框；compaction 删 through>=目标；profile 游标严格早于目标；重复 rewind 返回 400。**assistant 目标 inclusive（仅 API 兼容）**：保留目标，只隐藏其后消息，compaction 删 through>目标，profile 游标含目标，可重复 rewind bump revision。仅顶层会话；清 `conversation_plans`；保留旧摘要/分享/提醒/产物/worker 子会话与费用 |
| D7 | 复制的 compaction | 只复制最新合法一条，重映射 `through_msg_id/keep_from_msg_id` 为新消息 ID；不满足则跳过；`CreateIfConversationActive` 新写入要求 through 在本会话且 `status IN (0,1)`、keep_from 属本会话且 ≤through；失败返回 `ErrCompactionBoundaryStale` |
| D8 | 消息顺序与 ID 生成 | 所有新消息（`mkUserMsg`/persist/verify/subagent/提醒 + 复制）统一 `idgen.NewMessageID` 单调 36 字符小写 hex UUID 形式；复制按原全序；同毫秒有序，SQLite/MySQL 测试；时间序查询补 `id` tie-break（cursor 锚点仍 created_at，已知限制） |
| D9 | Embedding | 复制 message embedding 行（新消息 ID，保留源 created_at）；Upsert metadata `{type,user_id,conv_id=新会话}`；Warmup 固定按消息批量补 `conv_id`；热加载失败日志降级；异步落库竞态/保留窗逐出列为已知限制 |
| D10 | 后处理 CAS | `postprocess_states.revision`：行存在按 revision 条件 UPDATE，行不存在 INSERT ON CONFLICT DO NOTHING（revision=1）；返回 false no-op 成功不重试；rewind 缺失/损坏也建行/修复并专用 UPDATE bump revision（禁用无条件 SaveSuccessTx）；`Get` 签名不变 |
| D11 | 并发 | 统一 `ConversationRuntime` 单例（`app.InitRepos` 创建并注入 repo/router/runner/controller）per-conv opLock + chat 多 token 登记；`Stop` 关闭全部返回 true；opLock 内先 Register 再 LoadHistory；fork/rewind 持锁至提交；SQLite 靠 opLock + retryOnSQLiteBusy |
| D12 | XML 裁剪 | user `envelope_v>=1` 保留 XML；legacy（extra NULL/空/空白视作空对象）XML 一般置空并写 `fork_legacy_replay`，`BuildMessagesForFlash` 空 XML+标记回退 `SimpleUserContent`；planNotice marker 保留；非空非法 JSON extra 保守保留 XML 不写 marker；非 user XML 置空 |
| D13 | 检索重复契约 | 接受源/子跨会话检索各命中一条；不做跨会话去重；会话内检索隔离；补测试 |
| D14 | API/错误 | 非属主 403、不存在/不在本会话 404、参数/不可见/类型/安全边界/title 超长非法 400、状态冲突 409；fork 成功 200；`forked_from_*` 显式加入 `listConversations`（含 archived）与 fork 响应，`createConversation`/`getDefaultConversation` 不加；`UpdateEphemeral` 遇 fork 子会话 409；更新 routes.golden；deleteMessage 不改 |
| D15 | 数据迁移 | 仅 AutoMigrate 加 `Conversation.ForkedFrom*` 与 `PostProcessState.Revision`；零回填、无新表 |
| D16 | Fork 用户消息边界（2026-12-24 变更） | 目标为 user 消息时不复制目标消息：A1 历史只含严格早于目标的可见消息（目标之前无可见消息时可为 0 条，常见于源首条 user 且无前置行）；目标文字与图片附件由客户端预填到 A1 输入框编辑后发送；`profile_extract` 游标按已复制集合；`forked_from_msg_id` 仍记目标源 ID；assistant 边界仅 API 兼容保持 inclusive；向量/compaction 只基于已复制消息 |
| D17 | Rewind 用户消息边界（2026-12-24 变更） | 目标为 user 消息时隐藏目标本身及其后全部可见消息（exclusive），保留严格早于目标的可见历史；不回填输入框；compaction 删除 through>=目标；`profile_extract` 游标严格早于目标（无则空串，等于目标的旧游标回退）；重复 rewind 同一 user 目标 400；assistant 目标保持 inclusive |

## AGENTS.md 影响

（功能 worktree 不直接改 AGENTS.md，release 收口时落笔）

- 数据模型：`Conversation` 新增 `ForkedFromConvID/ForkedFromMsgID`；`PostProcessState` 新增 `Revision`；无新表；消息仍单会话归属。
- 消息 ID：所有新消息使用统一单调 36 字符小写 hex UUID 形式 ID 生成器（`idgen.NewMessageID`；旧 UUIDv4 不改写）；时间序消息查询补齐 `id` tie-break（cursor 锚点仍 created_at）。
- API：新增 `POST /api/conversations/:id/fork`、`POST /api/conversations/:id/rewind`；会话列表（含 archived）与 fork 响应返回 `forked_from_*`；错误码口径见设计 §4.9；`PATCH /api/conversations/:id/ephemeral` 有 fork 子会话时 409；消息删除接口行为不变；更新 routes.golden。
- 行为契约：fork 按目标角色复制可见历史（user 边界严格早于目标、不含目标、目标之前无可见消息时可 0 条；assistant 边界 inclusive；目标 user 消息由客户端预填输入框；`forked_from_msg_id` 仍记目标；裁 request_json/response_json 与 legacy xml_context 并打 `fork_legacy_replay` 标记；保留 envelope_v>=1/planNotice XML；extra 空按空对象/非空非法 JSON 保守保留；重排新 ID；复制最新合法 compaction 并重映射；复制 message embedding 并热注册（源异步缺失为已知限制）；初始化 profile 游标）；rewind 按目标角色（user 目标 exclusive：目标本身及其后隐藏、不回填输入框、重复 400；assistant 目标 inclusive：保留目标）、仅顶层会话、删越界 compaction（user through>=目标、assistant through>目标）/计划、回退并确保 profile 游标（user 严格早于目标、assistant 含目标）+ 递增 revision；无痕禁止 fork；被 fork 过的源会话禁止切无痕（`ErrHasForkChildren` → 409）；`CreateIfConversationActive` 校验 through 属于本会话且 `status IN (0,1)`、keep_from 属本会话且 ≤through，失败 `ErrCompactionBoundaryStale`（auto 不冷却 / overflow 可读错误 / 手动词 409）；chat 活跃登记改多 token（`Stop` 关闭全部返回 true）且 Register 早于 LoadHistory；统一单例 `ConversationRuntime` 的 per-conv opLock 注入 repo/router/runner/controller（SQLite 下靠它串行）。
- 启动迁移：只 AutoMigrate 加列，无回填/无新表。

## 讨论与评审记录

- 2026-12-24（第一轮）：从「关系表浅拷贝 + 惰性激活双读模式」切换为 **方案 A（完整历史复制 + 裁调试列 + 单一读路径）**；删除关系表/回填/双读/共享退休等设计；补充现实数据评估；无痕守卫简化为「被 fork 过的会话禁止切无痕」。
- 2026-12-24（方案 A 一轮 reviewer 评审，均已修订入上文）：
  1. **P0 `postprocess_states` 缺失行 + revision CAS**：明确存在/不存在两态 CAS 语义（缺失 INSERT ON CONFLICT DO NOTHING）；rewind 对缺失/损坏状态行也建行/修复并 bump revision；补首次保存/首错/并发测试（§4.3 步骤 5、§4.6）。
  2. **`xml_context` 三态重放**：确认 legacy 89.5MB XML 不能只置空（会丢时间戳/plan notice）；改为保留 envelope_v>=1 + planNotice marker，其余置空并加 `fork_legacy_replay` + `BuildMessagesForFlash` 新分支；非法 extra 保守保留（§4.2 步骤 3、§4.10、D12）。
  3. **安全边界**：fork/rewind 排除带 tool_calls 的中间 assistant（复用 `safeBoundaryIndex` 规则）（§4.2/§4.3、D5）。
  4. **`CreateIfConversationActive` 校验契约**：定死 through 属本会话且 `status IN (0,1)`、keep_from 属本会话且 ≤through（允许软删 keep_from）；明确自动/overflow/手动 `inserted=false` 行为与 sentinel；更新 repo 测试夹具（§4.5、D7）。
  5. **重叠 chat 多 token 登记**：`ChatStopRegistry` 改每会话活跃 token 集合，`IsRunning` 直到旧 handler Unregister；`Stop` 行为固定；补并发测试（§4.8、D11）。
  6. **包分层与 SQLite**：opLock/chat 登记下沉 service，避免 service→controller 循环；`CreateIfConversationActive` 也拿 opLock 覆盖 SQLite 无效行锁（§4.8、§5）。
  7. **向量 metadata/warmup**：fork Upsert 必带 `conv_id=新会话ID`；`HistorySource.Warmup` 补 `conv_id`（修既有销毁残留）；service 通过注入向量接口，不依赖 agent（§4.2 步骤 6、§5）。
  8. **统一单调消息 ID 生成器**：覆盖所有新消息写入而不只复制，保证 fork 后同毫秒续聊顺序（§4.2 步骤 3、D8）。
  9. **Rewind 会话域派生数据**：清 `conversation_plans`；明确保留旧摘要/分享/提醒/产物（§4.3 步骤 4）。
  10. **检索重复契约**：接受源/子跨会话各命中一条并补测试（§4.9、D13）。
  11. **API 错误/状态码/路由黄金**：403/404/400/409 口径固定、fork 200、更新 `routes.golden`（§4.9、D14）。
  12. 文档笔误与矛盾清理（`复制并重映射 compaction`、status 复制措辞、缺失行一致性）。
- 2026-12-24（方案 A 二轮 reviewer 评审，均已修订入上文）：
  1. **P1 ID 创建点落点**：`orchestrator_react.go` 只生成 `TurnID`，user 消息 ID 改列 `orchestrator_context.go::mkUserMsg`，并补全 persist/verify/subagent/reminders 清单（§4.2 步骤 3、§5、D8）。
  2. **P1 rewind 禁用无条件 SaveSuccessTx**：区分迁移/fork 新行（revision=0）与 rewind 专用 UPDATE `revision=revision+1` / insert revision=1（§4.3 步骤 5、§4.6、§5）。
  3. **P1 compaction stale 契约固定**：`service.ErrCompactionBoundaryStale`；auto/worker 续跑不写冷却；`recoverMainOverflow` 返回 `(bool, error)` 并发送可读错误；手动 409、inactive 保持 404（§4.5、§5）。
  4. **P1 ConversationRuntime 注入链**：唯一实例由 `app.InitRepos` 创建并经 `Repos.Runtime`、`RouterConfig.Runtime`、`PostProcessRunnerConfig.Runtime` 传入；删除 controller 包级 `chatStops` 与 repo `extraMu`，列出 compact/stop/runner/controller 落点（§4.8、§5）。
  5. **P2 UpdateEphemeral sentinel 与 409 映射**：`ErrHasForkChildren`，写进 `controller/conversations.go` 落点（§4.7、§4.9、§5）。
  6. **P2 rewind 子会话角色**：明确仅顶层会话、worker 子会话 409；父 rewind 保留既有 worker 子会话与费用（§4.3、§4.9、§4.10、§6）。
  7. **P2 legacy extra NULL/空/空白**：视作空对象（清 XML 写 marker），仅非空非法 JSON 保留 XML 不写 marker（§4.2 步骤 3、§4.10、D12）。
  8. **P2 时间序查询 tie-break**：补 `id` tie-break 落点；`ListByConversationCursor` 时间锚点同毫秒跨页列为已知限制（§4.2 步骤 3、§5、§7、§6）。
  9. **P2 异步 user embedding 竞态**：明确 fork 只复制事务快照内已有 embedding、不补算/回填，列已知限制并补缺失测试（§4.2 步骤 6、§6、§7、D9）。
  10. **P2 Warmup 固定方案 + 保留窗**：固定按消息批量查 `conv_id`（新增 `ConversationIDsByMessageIDs`）；复制保留源 `created_at`，超保留窗旧向量被逐出/不恢复（§4.2 步骤 6、§5、§7、D9）。
  11. **P2 子会话切无痕措辞**：修正守卫只查 `forked_from_conv_id` 直接子会话（任意层级链天然覆盖），fork 子会话带 worker 子会话按既有 scope 一并销毁（§4.7）。
  12. **P2 `Get` 签名不变**：保持 `(*PostProcessState, error)`，`exists := st != nil`（§4.6、§5、D10）。
  13. **P2 `Stop` 多 token 契约**：关闭全部 token channel，集合非空返回 true（§4.8、§4.9、§7、D11）。
  14. **P3 其它**：明确无会话详情接口，仅 `listConversations`（含 archived）/fork 响应加字段，`createConversation`/`getDefaultConversation` 不动；usage 费用不随 rewind 回滚的边界写入契约/测试；fork title 校验 ≤200 rune；非法 tool_calls JSON 记日志放行并抽共享边界 helper（§4.2、§4.3、§4.5、§4.9、§5、§6、D5/D14）。

## 后续变更

- 2026-12-24（用户验收意见）：**Fork 用户消息边界改为 exclusive + 客户端输入框预填**。此前设计为「A1 含 M 及之前全部可见消息」（inclusive）；现改为目标 `user` 消息不进入 A1 历史，A1 只复制严格早于 M 的可见消息（M 之前无可见消息时可为 0 条，常见于 M 为源首条 user 且无前置行），M 的文字与 `image_ids` 由 Web/Swift 客户端预填到 A1 输入框（可编辑后发送，图片复用已有 imageId 不重传）。`forked_from_message_id` 仍记 M，标题与响应字段不变；assistant 边界（仅 API，不暴露 UI）保持原 inclusive 语义；`profile_extract` 初始游标改为已复制集合最后一条 user 消息（user 边界不含 M，无则空串）；compaction/embedding 仅基于实际复制消息。影响文件：`server/internal/service/fork_rewind.go` 及基线测试/L3/L4、`front-end/src/views/ChatView.vue`/`utils/forkRewind.js`、`client/xHelper/.../ChatViewModel.swift`/`ChatTabManager.swift`/`ContentView.swift`、`docs/design/fork-rewind/{frontend-client,test-plan}.md`。
- 2026-12-24（用户验收意见）：**Rewind 用户消息边界改为 exclusive（隐藏目标本身）+ 不回填输入框**。此前设计为「保留目标及之前内容」（inclusive）；现 user 目标本身及其后全部可见消息置 `status=2`，只保留严格早于目标的可见历史（目标为可见首条时回退后为空历史），不回填输入框，客户端仅重载历史并保留原草稿；assistant 目标（仅 API 兼容）保持 inclusive。联动：compaction 删除 `through >= 目标`（指向已隐藏目标也删）；`profile_extract` 游标严格早于目标（无则空串，旧游标等于目标时回退）；重复 rewind 同一 user 目标因目标不可见返回 400（不再幂等成功/递增 revision）。影响文件：`server/internal/service/{fork_rewind,postprocess_state_repo}.go` 及单测/L3/L4、`front-end/src/utils/forkRewind.{js,test.js}`（确认文案）、`client/xHelper/.../ForkRewindCore.swift`、`ChatViewModel.swift`（本地卡片裁剪包含目标）、`client/xHelper/scripts/uitest/tests/xhan_helper/test_fork_rewind.py`、`docs/design/fork-rewind/{frontend-client,test-plan}.md`。
