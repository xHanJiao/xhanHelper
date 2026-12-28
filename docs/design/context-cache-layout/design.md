# 上下文缓存友好布局：Event 资源区 / Message Extra / Compaction Resource Snapshot

> 2026-12-19 · 状态：**已按本设计实现（待 review / 测试）**；落地补充见文末 §13
> 关联：`docs/design/context-governance/walkthrough-issues.md`、`docs/design/context-governance/worker-cost.md`、`docs/design/context-governance/resource-zone-sticky-compaction.md`
> 数据来源：线上 dump `xhan_helper_cloud-20261219-114508.sql` → 本地 `xhan_helper_test`；只看主会话 / worker 真实请求，估算口径见文末。
> 配套测试计划：`docs/design/context-cache-layout/test-plan.md`

---

## 0. 背景：为什么还要再改一次

上一轮上下文治理（compaction / 资源区 sticky / worker 成本控制）解决了 worker 上下文膨胀与 compaction 失败，但上线后复盘发现主循环缓存命中率下降，且资源区结构与前缀缓存冲突：

- 部署后主循环稳态 cache hit **88.0% → 76.9%**，稳态平均 miss **4,808 → 6,362 tokens**（+32%）；
- 新 user 轮首调平均 miss **11,687 → 12,627**，主循环单次稳态成本约 **+10%**（峰价 ¥0.0182 → ¥0.0201）；
- 当前 user 消息中位约 **1.8 万字符**，其中 `<events>` 块平均 **14,533 字符**；按 49 个可解析新 user 轮拆解：
  - recent-14 无条件 `summary + 3 条记忆` 占 events 块 **82%**（其中记忆正文 44.3%、summary 正文 21.4%、标签/属性约 16%）；
  - 更老 event 的 `index` 占 15.8%；真正按 query 命中的 `hit` 仅占 **0.1%**；
- events 块 XML 标签/属性占 **52.7%**（整个 user 消息标签占比 51.2%）——每个 `<memory id=topic=date>` 重复 UUID/topic/date，每个 `<event id=title=mode=updated=memory_count>` 重复属性；
- 34/35 个 `index` 标题实际只占 ~471 字符/轮，其余是 id/属性/标签开销；
- 主循环 `event` 工具被移入 worker 后，部署后主循环主动调用 event 工具 **0 次**；用户在 30 天窗口内有 224 个 user 轮（12.7%）处于 `event.enable` pinned/full 状态，说明主循环仍需要 event 工具；
- `event` detail 大部分是「最近 14 天有活动就无条件展开」，并非 query 命中；且旧方案把完整资源区放在最新 user 消息，历史消息又被改写为 `[时间] 原文`，导致资源区每轮都要重新 miss；
- 工具侧：部署后 `expose_tools` 仅 3/17 worker 命中（3 次调用，每 worker 最多 1 次），但 **worker 强制收敛轮 `Tools:nil`** 造成 4/17 worker 共 119k miss tokens；主循环客户端工具集合中途变化（30↔35 / hash 变化）造成 2 次 miss 共 48k tokens。

结论：继续小修 sticky 位置不够，需要把**稳定资源移到缓存前缀、每条消息只带自己的增量、工具集合稳定**。

---

## 1. 目标与非目标

### 目标

1. 主循环请求按「稳定在前、增量在后、append-only」排列，显著降低每轮新 user 首调 miss，同时不丢 profile / event 详情；
2. events 的「无条件展开」进 system prompt 缓存前缀；query 命中 / pinned 首包与新增记忆按条写入当前消息的小资源区，历史消息字节永不改写；
3. 每条消息的小资源区以 `message.extra.resource_inject` 为结构化事实源；compaction 只通过扫描 checkpoint 区间内的 message extra 汇总资源，逻辑统一；
4. conversation 内不再创建/写入 `ConversationSummary`；无 compaction 地断档新 session 首条仅只读存量最新 active 1 条作导航兜底（2026-12-20 后续变更：不注入 sticky/资源区，改当前 user XML 顶层 `<summaries>`，有 checkpoint/连续会话不注入）；
5. 主循环重新获得 `event` 工具；修复两类工具导致的缓存断点（worker 强制收敛 `Tools:nil`、主循环客户端工具集合漂移），task brief 预声明工具组；
6. 所有重放路径字节稳定，有 100% 单测保障；新增/核心改动代码单测覆盖率 ≥ 90%。

### 非目标（本轮不做）

- 通用动态工具代理（generic proxy / `tool_call` 元工具）——不做；worker `expose_tools` 仍走现有「enable 时合并 `tools` 定义」逻辑（一次断缓存可接受）；
- 修改记忆时间 decay / 阈值（已知「自由记忆 >100 天数学上无法注入」，见 §10 已知问题）；
- 物理删除过期 events（只做注入侧过滤）；
- 旧消息数据迁移/回写（旧消息保持旧格式，兼容处理见 §9）；
- 客户端 UI 视觉改动（如实现中发现 API 响应字段需同步再单独评审）。

---

## 2. 最终请求布局

```text
┌─ system prompt（每轮由 promptbuilder 构建）──────────────────────────────┐
│ 静态规则 / 角色定义 / 工具规则（plan/work 共用同一份字节）                │
│ <profile>  ...（当前 profile 字段）                                      │
│ <events>                                                                  │
│   pinned 事件（不含 pinned 额外记忆；仅按普通 recent/index 形态展示）      │
│   recent-14 事件：summary + 最近 3 条记忆                                 │
│   其他保留期内事件：id + title（index）                                   │
│   [checkpoint.resource_extra 合并进来的额外 memories]                     │
│ </events>                                                                 │
└───────────────────────────────────────────────────────────────────────────┘
tools = [服务端固定工具（含 event）] + [服务端 canonical 主循环客户端工具定义（固定 5 个）]
        （顺序固定、字节稳定；plan/work 共用同一份 tools 定义）

历史消息（append-only，字节与发送时完全一致）：
  user：{自己的 XML 信封：小资源区（可能为空）+ current_datetime + notice + user_query}
  assistant：文本 / tool_calls / reasoning_content / encrypted_content
  tool：工具结果（含投影 / raw_id 指针 / untrusted 信封）

当前 user 消息：
  <resource_zone>（仅本轮额外注入：hit 事件额外记忆、自由记忆 relevance 命中、pinned 新记忆 delta）</resource_zone>
  <current_datetime>...</current_datetime>
  <notice>...</notice>（plan 模式提示等）
  <user_query>...</user_query>
```

### 2.1 为什么这样排

- `system + tools` 永远在最前且基字节稳定；资源区中「无条件展开」部分（profile + recent-14 events + 老 event index）也在 system，跨轮都是 cache hit；
- profile / events 异步更新、或 retention 到期导致 system 变化时，接受**当轮一次前缀重建**（Letta 对 memory block 编辑同口径）；线上的 async 变化频率约 3 次 / 35 次轮间转换；
- 历史消息不再重写：曾经「当前 user 完整 XML → 下一轮简化 `[时间] 原文`」会把上一轮 user 消息起的全部内容变成 miss；新布局下历史全部字节复用；
- 每条新 user 的 miss 只剩：本轮小资源区（约 94% 的轮次为空）+ `current_datetime/notice/query` + 上一轮生成的最终 assistant 回复（此前不在 prompt 里）。

---

## 3. System prompt 资源层与 PromptBuilder

### 3.1 资源种类

**A. 无条件进 system prompt 的资源**

- `profile`：当前 `UserProfileFact` 中活跃字段，按现有确定顺序（层 → 字段名）；
- 活跃 events（`events.is_deleted=0` 且满足以下之一）：
  - `last_memory_at >= now - retrieval.event.retention_days`（默认 365 天，可配置；`last_memory_at IS NULL` 回退 `created_at`）；
  - 或该 event 在当前会话 `Conversation.Extra.EventFocus.Enabled` 中（pinned 豁免保留期）；
  - 形态：
    - `last_memory_at` 在最近 14 天（`event_recent_window_days`）内：`summary + 最近 3 条记忆`；
    - 否则（更老但保留期内 / pinned 已过期）：`id + title`（index，仅标题）；
  - 排序：确定性（建议按 event id 升序或稳定创建顺序，具体在实现中固定并加 golden test）。

**B. 当前 user 消息的小资源区（额外被动注入）**

- **hit event 额外记忆**（`reason=hit`）：沿用现有 EventSource hit 判定（query embedding 搜自由记忆向量 `score × freshness ≥ threshold`，或 query 字面包含事件名；最多 `quota_event_hit=3` 个命中事件，命中记忆 top 10）。只注入 system 里没有的部分：
  - 若事件是 recent-14 形态（system 已有 summary + 最近 3 条）→ 小资源区只带额外命中的记忆（按 memory_id 去重，剔除 system 已展示的最近 3 条）；
  - 若事件是 index 形态（system 只有 id+title）→ 小资源区带 summary + 命中记忆；
- **自由记忆 relevance**（`reason=relevance`）：只来自 `user_memories.event_id IS NULL` 的匹配；阈值/衰减/配额保持现状不变；
- **pinned 新增记忆**（`reason=pin_delta`）：已 pinned 事件产生的新记忆，且尚未投递给本会话的，按 delta 写入当前 user 消息小资源区；已投递过的记忆留在历史/checkpoint，不重复注入。

**C. 主动工具结果（不进小资源区，只作为 tool message）**

- 主循环 `event.get` / `event.search` / `event.enable` 等返回内容走原生 `role=tool` 消息，模型当轮及后续历史重放都能看到；
- 但为 compaction 汇总，当工具结果包含事件/记忆时，**同一条 tool 消息的 `extra.resource_inject` 也记录结构化快照**（`reason=event_get` 或 `pin`），供 compaction 收集；不写入当前 user 的 XML 小资源区。

### 3.2 `event.enable` pinned 语义

- `event.enable` 仍写 `Conversation.Extra.EventFocus.Enabled`（跨窗口保留）；
- **首包**（`reason=pin`）：`event.enable` 当轮把 system 默认形态中未包含的该事件内容写进该次注入承载消息（`event.enable` 的 tool 结果消息）的 `extra.resource_inject`：
  - recent-14 事件：system 已有 summary + 最近 3 条，额外包 = 其余最近 20 条内记忆（去重）；
  - index 事件：额外包 = summary + 最近 20 条记忆；
- **后续新增记忆**（`reason=pin_delta`）：pinned 事件在之后新增且未投递的记忆，按 delta 写入当轮当前 user 消息小资源区；已投递的按历史 message extra 判定不重复；
- pinned 事件额外内容**每轮不重复注入**，只在 enable / delta 时写一次；历史重放可见；
- pinned 事件不受 365 天保留期过期过滤影响；
- 不通过每轮 full 模式重新生成 pinned 详情（避免每轮 fresh miss 与历史重复）。

### 3.3 `ConversationSummary` 下线

- 停止创建：post_chat summary worker / 相关步骤不再生成 `ConversationSummary`；
- 停止注入：sticky 资源区不再有 `<summaries>`；
- 依赖清理（作为本设计的独立清理项，与核心布局改动分提交）：
  - `ConversationSummary` 模型/repo、summary worker、`summary_source`、`unified_search` summary 域、`get_summary` 工具、摘要相关 API/前端入口；
  - 配置 `chat.summary_attach_count` / `summary_attach_max_days` / `summary_dedup_threshold` 等；
  - 存量表先停写停读，后续单独迁移删除，不在本设计内物理删数据。
- compaction 摘要成为唯一摘要来源。

### 3.4 PromptBuilder 默认资源 provider

为了让「第一次 compaction 的默认基线」与「system prompt 资源区」永远同口径：

```go
// promptbuilder 概念接口（实现可注入 DB loader，或由 orchestrator 注入）
type ResourceProvider interface {
    // BuildDefault: 返回当前 system prompt 资源段的完整快照：
    // profile + 当前无条件 events（retention 过滤；recent-14 summary+3；老 event id+title；不含 pinned 额外详情）
    BuildDefault(ctx context.Context, opts ResourceBuildOptions) (*ResourceSnapshot, error)
    // Render: 把 merge 后的 snapshot 渲染为 system prompt 资源段（默认实现共用同一渲染器）
    Render(ctx context.Context, snap *ResourceSnapshot) (string, error)
}
```

- `PromptBuilder.Build(ctx, opts)`：
  1. 调 `ResourceProvider.BuildDefault` 得 fresh default；
  2. 若会话存在合法 compaction 的 `resource_extra`，与 fresh default 合并（fresh default 的 profile / 当前 events 默认形态优先；checkpoint 的额外 memories 按 event_id/memory_id 去重合并；过期/删除事件过滤，pinned 豁免）；
  3. `Render` 输出 system prompt 的 `<profile>` + `<events>` 段（顶层 XML 分块 + 紧凑行格式，见 §4.3）；
- 对外提供 `PromptBuilder.BuildDefaultResource(ctx, opts)` 供第一次 compaction 初始化快照；
- **一致性黄金测试**：`BuildDefaultResource` 渲染结果必须与「无 checkpoint 时 Build 输出的资源段」字节一致；plan/work 共用相同资源快照与字节；
- Worker 使用自己的 system prompt 路径，不注入主会话 profile/events 资源。

---

## 4. 消息信封、append-only 历史与编码

### 4.1 历史重放规则

- 新消息（上线后的 user/assistant/tool）历史重放使用**发送时的原字节**：
  - user 消息发送时确定完整 envelope（Content + XMLContext 渲染快照）并冻结；重放不再改写为 `[时间] 原文`；
  - 旧 user 消息（上线前的历史行）兼容：继续走现有 `SimpleUserContent` 简化重放（没有新格式冻结信封），不迁移旧数据；
  - tool 消息继续走稳定投影 / untrusted 信封 / raw_id 指针（字节稳定）；
  - assistant 的 reasoning_content / encrypted_content / tool_calls 继续原样回传；
- 唯一允许改写历史的边界是 **compaction**（checkpoint 替换旧消息进入 prompt）；
- 必须保证请求序列化确定性：JSON/XML 字段顺序、events/memories 排序、时间格式、无浮动元数据；任何历史渲染重算路径都需通过字节稳定测试（见测试计划）。

### 4.2 每条 user 消息的 XML 信封

- 当前 user 消息发送时根据「系统默认资源快照 + 本轮额外注入 entries」渲染：
  - 小资源区只包含 §3.1-B 的额外 entries（可能为空）；
  - 其他块：`<current_datetime>`、`<notice>`（如 plan 模式）、`<user_query>`；
  - 渲染结果存入 `messages.xml_context` 作为冻结信封快照（供重放/MessageDebug），`message.extra.resource_inject` 是结构化事实源；
  - 测试保证 `render(extra)` 与发送时 `xml_context` 字节一致。
- 历史消息各自保留自己的信封，不再被新轮次的资源区 merge 覆盖/改写。

### 4.3 编码规范（XML 顶层 + 紧凑行格式）

保留 XML 做顶层分块（`<profile>` / `<events>` / `<memories>` 等边界，兼容现有解析/不可信边界），块内改紧凑行/TSV/Markdown 风格：

- **去掉重复属性**：不再在每条资源上输出 `score` / `mode` / `memory_count` / `updated` / `date`（除非某字段是程序解析必需）；
- 典型行格式（示意，实现以 golden test 固定）：
  ```text
  <events>
  近期事件（含摘要）：
  - 生活手账 [event:2118132021090848768]
    摘要：睡眠台账以用户自述为准……
    - 饮酒管理：用户2026-11-01决定彻底戒酒……

  更早事件（仅标题，问及细节先调 event.get）：
  - 旧事件 [event:...]
  </events>
  ```
  - 近期（有 summary）在前、更早 index 在后分组，组内按 event_id 升序（`SortSnapshot` 确定性排序）；`摘要：` 与缩进 `- 主题：正文` 标明字段；无 topic 的记忆只输出 `- 正文`。
  - event id 保留完整并以 `[event:<id>]` 标出（`event.get` 要用）；**memory id 不进渲染 prompt**（模型无按 memory id 的消费工具，完整 id 仍保留在 snapshot / `resource_inject` JSON 中用于合并去重与排查）；`<resource_zone>` / `<memories>` 共用无 id 的 `- 主题：正文` 记忆行。
  - summary 仅在非 index 事件渲染；index 事件的额外 memories 仍缩进输出。
- 目标：去掉目前约 50% 的标签/属性开销；历史实测旧 events 块改紧凑行可省约 43% 字符（保留内容前提）；
- 保持确定性模板与转义规则（文本中的 `<` `&` 等统一处理）。

---

## 5. `message.extra.resource_inject` schema（v1）

`messages.extra` 现有字段（providers / usage / window_size / session_start_msg_id / no_merge）全部保留；新增：

```json
{
  "resource_inject": {
    "v": 1,
    "entries": [
      {
        "kind": "event",
        "reason": "pin_delta",
        "event_id": "2118132021090848768",
        "memories": [
          {
            "id": "47ebacd9-0e57-46eb-96af-4ab187f0590a",
            "topic": "饮酒管理",
            "text": "用户2026-11-01决定彻底戒酒……",
            "created_at": "2026-11-01T00:00:00Z"
          }
        ]
      },
      {
        "kind": "event",
        "reason": "hit",
        "event_id": "2133381705677934592",
        "summary": "12-17 用户明确 xhanHelper 的两层意义……",
        "memories": [
          { "id": "...", "topic": "...", "text": "...", "created_at": "..." }
        ]
      },
      {
        "kind": "memory",
        "reason": "relevance",
        "memory": {
          "id": "...",
          "topic": "...",
          "text": "...",
          "created_at": "..."
        }
      }
    ]
  }
}
```

字段约束：

- `v`：schema 版本，当前 `1`；未知版本按错误处理（不会静默当作空）。
- `kind`：`"event"` | `"memory"`；`reason`：`event` 用 `pin` / `pin_delta` / `hit` / `event_get`，`memory` 用 `relevance`。
- `event` 条目必须带 `event_id`；`summary` 仅当本次确实注入了 summary 时存在（recent-14 已带 summary 的 hit 不重复带）；`memories[]` 为本次实际注入的记忆快照。
- `memory` 条目带 `memory` 快照对象。
- 冻结快照：`id` 为合并/去重键，`topic/text/created_at` 冻结用于历史重放与 compaction 合并；不依赖 DB 当前状态。
- 数组顺序即渲染顺序；同一消息内同一 memory id 只出现一次；跨消息由 compaction 按消息坐标去重。
- 空小资源区：`resource_inject` 可省略/`entries` 为空；不写空壳。
- 解析失败/非法结构：读取路径必须记录日志并明确降级（见测试计划），不得静默覆盖。

---

## 6. Compaction 与 checkpoint `resource_extra`

### 6.1 数据模型

`ConversationCompaction` 新增列：

```go
ResourceExtra *string `gorm:"type:mediumtext;column:resource_extra" json:"resource_extra,omitempty"`
```

JSON schema（v1，完整快照）：

```json
{
  "v": 1,
  "profile": [
    { "key": "常驻地", "updated_at": "2026-12-12", "text": "西安" }
  ],
  "events": [
    {
      "event_id": "2118132021090848768",
      "title": "生活手账",
      "summary": "睡眠台账以用户自述为准……",
      "memories": [
        {
          "id": "47ebacd9-0e57-46eb-96af-4ab187f0590a",
          "topic": "饮酒管理",
          "text": "……",
          "created_at": "2026-11-01T00:00:00Z"
        }
      ]
    }
  ],
  "memories": [
    { "id": "...", "topic": "...", "text": "...", "created_at": "..." }
  ]
}
```

- `profile` 存当时默认基线中的 profile 快照（完整快照口径）；渲染时 fresh default profile 覆盖；
- `events` 存完整事件资源快照（默认基线形态 + 收集的额外 memories 合并）；`title` 可省略? 需用于 snapshot-only/pinned 渲染，保留；
- `memories` 存未归属事件的自由记忆额外快照；
- `resource_extra` 为 NULL 的旧 compaction 行：兼容按「无基线快照」处理。

### 6.2 收集规则（统一来自 message extra，无 DB 补齐）

一次 compaction（边界 `through_msg_id`）：

1. **base 快照**：
   - 存在同 session 的合法 `prev` compaction 且 `prev.resource_extra` 非空：解析 `prev.resource_extra` 为 base；
   - 首次 compaction（无 prev）/旧行无 `resource_extra`：调用 `promptbuilder.BuildDefaultResource(ctx, opts)` 生成默认基线；
     - 默认基线 = `profile` + 无条件 events（recent-14 summary+3 / 其余保留期内 event 的 id+title；**不含 pinned 额外记忆**）；
2. **扫描范围**：按 `(created_at, id)` 坐标：
   - 有 prev：`prev.through_msg_id < msg <= through_msg_id` 之间所有可渲染消息（user/assistant/tool 都扫）的 `extra.resource_inject`；
   - 首次：当前 session 起点 → `through_msg_id`；
   - **包含 tail 区间（keep_from..through）**：当前 checkpoint 的 `<recent-context>` 用 `renderRecent` 简化渲染，tail 的原始信封不保留，必须收集；
3. **合并**：
   - 只读取 message extra（不查 DB 补 pinned / 不查 DB 补任何资源）；pinned 事件也全部来自 message extra（`pin` / `pin_delta` / `event_get` entries）；
   - 去重键：event 用 `event_id`；event 下 memory 用 `memory_id`；自由 memory 用 `memory_id`；
   - 同一 id 多次出现：按消息坐标顺序后出现者覆盖前者（冻结文本保留最新快照；后续实现可决定是否保留首次，但必须固定并有测试）；
   - event summary：后出现覆盖；`resource_inject` 中 `event_get`/`pin` 快照按同规则合并；
   - 排序确定性：events 固定顺序（建议按 event_id 或默认 builder 顺序）；memories 按 `(created_at, id)` 升序；
   - 旧消息无 `resource_inject` → 无操作；
4. **写入**：新 compaction 行的 `resource_extra` 存合并后的完整快照；旧 messages 不改/不删。

### 6.3 长度上限与裁剪

| 对象 | 默认上限 | 超限处理 |
|---|---:|---|
| 单条消息小资源区 | **暂不设硬上限**（观察 1 周） | 记录每条注入的字符数/条目数、p50/p95/max；一周后再定 |
| 单 event 合并 memories | **20 条** | 去重后按确定性规则裁剪（保留策略固定：pinned/额外收集优先，其次较新 `created_at,id`）；记录 dropped 数 |
| 自由 memories | **20 条** | 按 `(created_at,id)` 保留较新，超出裁剪并日志 |
| 事件条数 | **200 个**（安全帽） | 保留 pinned + 最近活跃优先（具体规则在实现时固定并测试） |
| checkpoint `resource_extra` 渲染后总字符 | **50,000 runes**（观察 1 周） | 确定性优先级裁剪：先裁自由记忆/老 index 事件，再裁非 pinned 额外记忆，pinned 最后；记录裁剪前后大小 |
| 摘要文本 | 维持 `compaction.max_output_tokens=32000`、32,000 runes 上限、7 个必需 heading | 现状逻辑不变（`finish_reason=length` 直接失败不 nudge；缺 heading nudge 一次） |
| tail `recent-context` | 维持 `keep_tokens=15000`、单 tool 结果 1,250 runes | 现状不变 |

- `tokens_after` 估算需计入 `resource_extra` 渲染后大小（以免自动压缩阈值低估实际上下文）；
- 上限配置建议：`retrieval.event.retention_days: 365`；`compaction.resource_extra_max_chars: 50000`；其余上限可先常量/配置，默认如上；`<=0` 关闭/无限需明确校验。

### 6.4 渲染合并（system prompt 与 checkpoint）

- 有 checkpoint 时，PromptBuilder 合并：
  - fresh default（当前 profile + 当前无条件 events 形态；retention 过滤；pinned 豁免）
  - checkpoint `resource_extra`（额外 memories / 已收集事件 / profile 快照兜底）
  - 规则：fresh default 的 profile、event title/summary/index 优先；checkpoint 的额外 memories 按 `(event_id,memory_id)` 并集去重追加；snapshot 中已过期且非 pinned 的事件按 retention 过滤；pinned 事件保留；排序和渲染与无 checkpoint 时使用同一渲染器；
- 从 compaction 之后开始，新消息的小资源区再次从空开始按 delta 收集；下次 compaction 再合并；
- compaction 摘要 prompt 更新：system prompt 中 `<profile>/<events>` 属于运行时资源，不得抄进摘要（沿现有规则并同步措辞）。

### 6.5 校验与错误处理

- **Summary**：沿用现有严格校验（空、tool_calls、finish_reason length/max_tokens → 失败不落行；缺 7 heading → nudge 一次；去包装/截断；失败冷却）；
- **Message extra**：`resource_inject` 解析/字段合法性校验；单条消息 extra 损坏/未知版本 → 明确日志 + 跳过（可统计告警）；不得静默清空覆盖已有 extra 字段；`mergeMsgExtra` 对关键字段需严格化；
- **Prev checkpoint `resource_extra`**：解析失败/未知版本/结构非法 → 本次 compaction 失败（走既有失败处理/冷却），不基于坏快照继续；
- **Collector**：纯函数，无 LLM 参与；重复运行/不同输入顺序结果确定性一致；收集结果做 ID 唯一性/大小上限校验与裁剪日志；
- **重放**：compaction 后 checkpoint summary/recent-context/resource_extra 与 system prompt 资源段通过字节稳定 golden 测试。

---

## 7. 工具侧修复（本轮）

### 7.1 `event` 工具回主循环

- `mainLoopServerTools` 加回 `"event"`（与 `task`、`datetime` 等固定下发，工具列表仍稳定）；
- plan 模式 `ReadOnlyFuncs` 白名单放行 `get/list/search`，执行层拦 `enable/disable/update/delete/merge`；work 模式允许完整 event 工具；
- 更新 `eventOverviewProvider` 规则：不再要求「先派 task(tools=["retrieval"])」查事件全文，改为：事件非 full/命中时可先直接 `event.get`，正在深入谈某事件用 `event.enable` 关注；主循环不再绕 worker；
- 主循环执行层白名单/结构回归测试同步更新；上线后 tools 定义字节变化，旧会话首次请求有一次前缀重建（预期）。

### 7.2 Worker 强制收敛轮不再清空 `Tools`

- 现状：`mini_react.go` 达到最大轮次后发送 `Tools: nil`，导致前缀在 tools 处断裂，部署后 4/17 worker 共 119,406 miss tokens（≈¥0.12）；
- 新方案：强制收敛轮保持 `tools` 与上一轮**完全相同**，仅在消息序列末尾追加一条收敛指令（system/user/assistant 形式实现时固定，不改历史前缀）；若模型仍尝试工具调用，执行层/循环拒绝并再次提示直接输出最终内容（不把工具结果写进上下文）；测试断言收敛请求的 tools JSON 字节与普通轮完全一致。

### 7.3 主循环客户端工具固定

- 现状：客户端每轮在 `/api/chat` 上报 `client_tools`，服务端过滤白名单后拼入 `tools`；客户端离线/重连/版本变化导致 30↔35 或 hash 变化，`d7c8ddf0` 因此产生 2 次大 miss；
- 新方案：
  - 服务端维护**固定的主循环客户端工具 canonical 定义**（当前白名单：`fs` glob/grep/read、`shell.run`、`browser.list_tabs`），定义/描述/schema/顺序固定；
  - 主循环每次请求无条件带上这 5 个定义（不论客户端当前是否在线、上报顺序/字段是否变化）；plan/work 共用同一份字节；plan 限制仍在执行层；
  - 执行时再按当前 `req.ClientTools` / 连接状态检查：客户端不在线或缺某工具 → 返回普通 tool 错误结果（提示客户端未连接/不支持），不删除请求 schema；
  - 加测试：带/不带/乱序 `client_tools` 时主循环 `tools` JSON hash 完全一致；离线调用返回明确错误。

### 7.4 task brief 预声明工具组 / expose_tools

- task 工具描述与 worker 规则要求：能预见的工具组在 `task` 的 `tools` 参数一次声明（例如睡眠任务直接 `["content","files","retrieval"]`），减少运行中 `expose_tools`；
- worker `expose_tools.enable` 仍按现状合并新组定义到 `tools`（一次 enable 一次缓存重建，按线上 3/17 worker 的频率可接受）；
- 通用代理工具不做；后续若做，可在 `resource_inject` 预留 `kind:"tool"` 并在 compaction 时提升进 `tools` 参数（本轮不实现）。

---

## 8. 配置变更

| 配置 | 默认 | 说明 |
|---|---:|---|
| `retrieval.event.retention_days` | 365 | 按 `last_memory_at` 过滤注入/system sticky 的保留期；`<=0` 关闭保留期过滤；`last_memory_at IS NULL` 回退 `created_at`；pinned 豁免 |
| `compaction.resource_extra_max_chars` | 50000 | checkpoint `resource_extra` 渲染后总字符上限；观察一周后调整 |
| 小资源区上限 | 无（暂不设） | 第一周只观测日志，不裁剪 |
| 事件单 event 记忆上限 / 自由记忆上限 / 事件数帽 | 20 / 20 / 200 | 硬上限（可配置或常量，实现时固定并测试） |
| `chat.summary_*` 等 | 删除/废弃 | 随 ConversationSummary 下线清理 |

`retrieval.event.retention_days` 接入 `config.go` 默认值/覆盖合并/校验；`compaction.resource_extra_max_chars` 接入 `CompactionConfig`。

---

## 9. 兼容、发布与观测

- **旧消息/旧 compaction**：上线前历史消息走 legacy 简化重放（与现状一致），无 `resource_inject` 视为空；旧 compaction 行 `resource_extra=NULL` 按「无基线快照」走 builder default + 新消息收集；不做数据迁移；
- **上线后灰度/观测（1 周）**：
  - 记录每轮：system prompt 资源区字符数/变化原因、当前消息小资源区字符数/条目数（p50/p95/max）、`resource_extra` 渲染大小与裁剪次数/dropped 条目数、compaction 成功/失败与耗时；
  - 观测 `llm_cost_details` 主循环新 user 首调 miss tokens、cache hit、稳态成本对比改造前；
  - 观测 `event` 工具调用次数（get/enable）与 pinned 会话行为，确认没有回到「每轮重复注入」；
  - 一周后复盘：小资源区上限、`resource_extra` 50k 上限是否需要调整；
- **回滚**：保留配置开关/代码可回退（如新布局相关 feature flag 视实现成本决定；至少 compaction resource_extra 列可空兼容旧行，旧消息无需迁移）。

---

## 10. 已知问题/不做项（记录）

- 记忆时间 decay：`retrieval.memory.freshness_decay=0.01` + threshold 0.5 下，超过 100 天的自由记忆数学上不可能通过阈值（`vecScore×freshness ≤ 1×0.5`）；部署后 54 轮顶层 `<memories>` 注入 0 次。本轮**维持现状**，后续单独评估（阈值/混合关键词/按需检索）；
- 自由记忆目前只能靠 worker `unified_search` 主动查；主循环固定工具集不含 unified_search（本轮不扩）；
- 通用动态工具代理、worker 运行中动态加组优化暂不做；
- `ConversationSummary` 下线涉及面较大，清理分阶段提交（先停写停注入，再删依赖/表）。

---

## 11. 预计涉及文件（实现阶段参考）

服务端：
- `server/internal/model/message.go`（extra 字段不变，复用）；`server/internal/model/conversation_compaction.go`（新增 `ResourceExtra` + migration）
- `server/internal/agent/msg_extra.go`（`ResourceInject` schema、严格解析/写入）
- `server/internal/agent/orchestrator_context.go`（小资源区注入、资源区构建切换）
- `server/internal/agent/orchestrator_history.go` / `history_loader.go`（append-only 重放、legacy 兼容）
- `server/internal/agent/ctxflow/*`（事件/记忆注入模式、紧凑渲染、budget/上限）
- `server/internal/agent/retrieval/event_source.go` 及 `event.go`/worker 工具组（retention、mode、pinned 首包/delta）
- `server/internal/agent/promptbuilder/*`（ResourceProvider / BuildDefaultResource / system prompt 资源渲染）
- `server/internal/agent/compaction.go` / `compaction_tail.go` / 新 collector（resource snapshot 合并、首压基线、上限校验、tokens_after）
- `server/internal/agent/mini_react.go`（收敛轮 tools 固定）、`orchestrator_react.go` / `client_tools.go`（客户端工具 canonical 定义与执行层检查）、`worker.go` / `tool/task.go`（预声明工具组）
- `server/internal/agent/main_loop_tools.go` / `tool/event.go` / `promptbuilder/static.go`（event 工具回主循环与规则文案）
- `server/internal/config/config.go` / `conf/config.yaml`（retention_days、resource_extra_max_chars 等）
- ConversationSummary 清理相关文件（summary_worker/summary_source/unified_search/get_summary/API/config 等）

测试：详见 `docs/design/context-cache-layout/test-plan.md`。

---

## 12. 验收摘要（完整清单见测试计划）

- 字节稳定 golden 测试覆盖所有重放路径；
- 注入/压缩场景单测覆盖：hit / relevance / pin / pin_delta / event_get、首次 compaction 基线、后继 compaction 继承、去重排序、tail 收集、50k/20/20/200 上限裁剪、summary 校验、失败路径；
- 工具修复测试：收敛轮 tools 字节不变、客户端工具 hash 固定、task 预声明规则；
- 新增/核心改动代码单测覆盖率 ≥ 90%（函数级，按改动文件统计，未覆盖行逐条说明）；
- 离线模拟 + 隔离 dev 真机/E2E 通过后，观察一周再调整上限。


---

## 13. 实现落地补充（2026-12-20）

- **事件条目 `title`**：`message.extra.resource_inject` 的 `event` 条目在 §5 字段外增加可选 `title`（冻结标题），用于小资源区渲染与 compaction 快照合并时保留可读标题；`event_id` 仍是唯一键。
- **user 信封冻结标记**：`messages.extra` 增加 `envelope_v: 1`（`MsgExtra.EnvelopeV`），仅新布局 user 消息写入；历史重放见到 `>=1` 才原字节重放 `xml_context`，旧消息（无标记）仍走 `SimpleUserContent`，损坏标记记录日志并降级 legacy。`resource_inject` 空时不写空壳，因此不能靠它判断冻结。
- **工具快照落库**：`event.get` / `event.search` / `event.enable` 结果经 `tool.Result.ResourceInject` 携带结构化快照；`saveToolMsgWithInject` 写入同条 tool 消息 `extra.resource_inject`（`reason=event_get` 或 `pin`，重复 enable 不重复写 pin）。`event.enable` pinned 首包按 recent-14（排除 system 默认最近 3）与 index（summary+最近 20）两种口径生成；`pin_delta` 由当前 user 构建时按已投递集合（checkpoint 快照 + 历史消息 extra + 当前 system 默认可见记忆）增量补齐。
- **观测日志**：每轮 `resource_inject` 记录 `conv/entries/runes/bytes`；`promptbuilder` 记录 `resource_prefix` runes/bytes；compaction 记录 `resource_extra` 渲染大小与裁剪 dropped 统计（观察一周用）。
- **安全帽口径**：事件条数安全帽 200 含 pinned；pinned 永不裁剪，若 pinned 自身超过 200 则超帽保留。裁剪顺序仍为 自由记忆 → 非 pinned index 事件 → 非 pinned 记忆/摘要/事件 → pinned 最后 → profile 兜底；不截断单条正文。`compaction.resource_extra_max_chars` 显式 `<=0` 关闭 rune 上限（`EffectiveResourceExtraMaxChars` 保留显式 0，appinit 映射为内部 -1；默认 nil = 50000）。
- **worker 子会话隔离**：worker 子会话 compaction 跳过主会话默认资源基线（`resource_extra` 为空快照），不把主用户 profile/events 混入 worker；`isSubConversation` 通过 `Conversation.ParentID != nil` 判定。
- **摘要输入**：手动/overflow/历史摘要输入使用 `BuildMessagesForSummary`（所有 user 消息统一 `[时间] 原文`）；自动 warm 路径保持快照前缀字节复用（仅当前 user 归一化），摘要规则明确禁止抄 system `<profile>/<events>` 与 `<resource_zone>` 等运行时资料。
- **ConversationSummary 下线范围**：已停止 post_chat 注册 SummaryWorker（不再新建行）与 system/user 注入；`ConversationSummary` 模型/repo、summary_source/unified_search summary 域、get_summary 工具、API/前端与配置的删除仍按 §3.3 作为独立清理项，不在本次核心改动内。
- **配置结构**：`retrieval.event.retention_days` 复用 `SourceWeights.RetentionDays *int`（nil=365；显式 `<=0` 关闭过滤）；`compaction.resource_extra_max_chars` 为 `*int`；`SourceWeights` 的 event 权重合并补全（此前 merge 漏了 event）。
- **迁移**：`ConversationCompaction.ResourceExtra` 由 GORM AutoMigrate 自动加列（`mediumtext`，可空）；旧行 NULL 按无基线走 builder default。
- **Review 修复（2026-12-20）**：
  - system 合并同 memory id 时 **fresh 当前文本优先**，checkpoint 只补缺失的额外记忆（`mergeMemoryLists(checkpoint, fresh)`）；
  - 主链路 `PromptBuilder.Build` 对 provider 失败 / 损坏 checkpoint `resource_extra` / render 失败记录 error 日志并降级（跳过资源或无 checkpoint 合并），不再让会话永久失败；`BuildDefaultResource`（compaction 基线）仍严格返回错误；
  - `pin_delta` 复用本轮 `BuildResult.ResourceSnapshot`（不再同轮重复查 profile/events），历史已投递扫描改用 `MessageRepo.ListRenderableExtras`（只取 id/extra 两列），并跳过 snapshot 为 nil 的降级情况；
  - `conversationPinnedEventIDs` / `isSubConversation` 在 repo 缺失、查询失败、会话不存在时返回错误让本次 compaction 失败（不静默退化），并更新测试装配；
  - 小资源区在校验通过后才渲染/写 extra；空正文/无 id 记忆在转换时过滤，避免 envelope 与 extra 事实源不一致；
  - `event.enable` pin 首包按 `event_recent_memories` 配置与 memory id 排除 system 默认可见记忆（新增 `WithEventPinRecentMemories`）；
  - `CapStats` 补 `EventSummariesCleared` 并由 compaction 日志输出，rune 裁剪摘要清空不再漏计。
  - 第 2 轮 review 修复：`BuildResult.ResourceSnapshot` 仅在资源成功渲染时返回（provider/render 失败为 nil）；`pin_delta` 只使用该实际渲染快照，不再回头查 provider 把未注入记忆误标已投递；`applyResourceInject` 抽出并单测非法 inject 整包拒绝；补 `ListRenderableExtras` 关闭 DB 错误分支、`mergeMemoryLists` 空 id/重复 id 断言。
  - 第 3 轮 review 修复：`applyResourceInject` 返回被接受的 inject；仅接受结果才调用 `recordResourceInjectMemories`，被整包拒绝的 inject（含附带合法记忆）不更新 `confirm_count`，并有单测覆盖。
  - 测试期修复（L3）：SQLite 隔离实例上 compaction 插入事务与异步成本落库并发触发 `database is locked`（读快照升级写失败），`ConversationCompactionRepo.CreateIfConversationActive` 对 SQLite busy 错误做有限重试（5 次、20ms 递增退避）并补单测；生产 MySQL 事务语义不变。
  - 手工测试修复（`79be502f`）：压缩后 hit 去重原先只排除 fresh default 的最近 3 条，未考虑 checkpoint `resource_extra` 合并后的 system 实际快照，导致已进 system 的记忆再次写入 `resource_inject`；`buildResourceInject` 新增 `filterInjectAgainstSnapshot`，按 `req.DefaultResourceSnapshot` 过滤事件条目的 memories（无 summary 且 memories 全被过滤时整条事件条目丢弃；snapshot 为 nil 时不过滤保持原行为），并补 `TestBuildResourceInject_DedupAgainstMergedSystemSnapshot`（覆盖部分/全部重复、保留自由记忆、nil/无关快照），`filterInjectAgainstSnapshot` 覆盖率 100%。
  - 手工测试记录（dev MySQL 真实服务，25 项清单 19 项 DB 已验证）：F5 将最新 compaction 行 `resource_extra` 改为非法 JSON 后手动压缩 → HTTP 500、compaction 行数不变且旧行未被覆盖、`llm_cost_details` 未增（未调 LLM），测完按原字节还原并删除临时消息/token；G1 同会话 56 次 LLM 请求中 55 次带 tools（43 个）`tools` JSON SHA-256 全部一致（`client_tools=0` / `39` 切换 hash 不变；唯一无 tools 请求为 `max_iterations` 收尾轮），内置客户端函数恰为 canonical 5 个。未验 6 项均为语义/人工闭合：C1（注入数据正确，模型回复受会话上下文影响）、D4/D5（`pin_delta` 正常新记忆路径被 recent-14 system 快照覆盖而不触发，逻辑由 E2E-03/单测覆盖）、E2（服务端 plan 拦截由 L3 mock/单测覆盖，dev DB/日志无 plan 拒绝记录）、G2（前端无 UI 回归）、G3（收尾交回）。详见 `test-plan.md §9`。

---

## AGENTS.md 影响

- 架构：一次聊天的链路 — system prompt 增加 profile + 默认 events 资源前缀（含 checkpoint resource_extra 合并）；当前 user 只留小资源区（hit/relevance/pin_delta）与 datetime/notice/query；新 user 消息 `envelope_v=1` 原字节重放，只有 compaction 重写历史。
- 上下文治理 — event 默认资源（recent-14 summary+3 / 老 index / 365 天保留期 pinned 豁免）进 system；hit/pin/pin_delta 写 `messages.extra.resource_inject`；compaction 生成 `conversation_compactions.resource_extra` 快照（20/20/200/50000 runes，纯 message extra 来源、不查 DB 补 pinned）并计入 `tokens_after`；ConversationSummary 停止创建/注入（依赖清理另项）。
- 数据模型 — 新增 `ConversationCompaction.ResourceExtra` 列；`MsgExtra` 新增 `resource_inject`（v1）与 `envelope_v`。
- Tool 系统 — `event` 工具回到主循环固定工具集（plan 只读放行 get/list/search）；主循环客户端工具改为服务端 canonical 固定 5 个定义（离线/缺函数执行层返回明确错误）；mini_react 强制收敛轮保持 `tools` 不变并拒绝工具调用/再提示；task brief 要求预声明工具组；`tool.Result` 增加内部 `ResourceInject` 字段。
- 配置 — 新增 `retrieval.event.retention_days`（默认 365，`<=0` 关闭过滤）与 `compaction.resource_extra_max_chars`（默认 50000，`<=0` 关闭 rune 上限）；`conf/config.yaml` 同步默认值。
- 已知过时/废弃 — ConversationSummary 已停止新写与新注入（旧表/旧行保留兼容）；旧 user 消息无 `envelope_v` 继续 legacy 简化重放，不做数据迁移。

---

## 后续变更

### 2026-12-20 · worker thinking / 结束自动压缩（`feat/worker-thinking-compaction`）

- worker 请求固定带 `subagent.reasoning_effort` 映射的 `thinking` + `reasoning_effort`（默认 `low`；`none` 关闭思考）；主循环请求与主循环压缩请求保持不传 `thinking` / `reasoning_effort`。
- 删除 worker 完成后的自动压缩；`subagent.compaction_threshold_tokens` 收窄为「worker 续跑前同步压缩阈值」，仅 `maybeCompactWorkerResumeHistory` 使用；主循环自动压缩不变。
- 影响文件：`agent/subagent.go`、`agent/mini_react.go`、`agent/compaction.go`、`agent/orchestrator.go`、`appinit/agents.go`、`config/config.go`、`conf/config.yaml`、`llm/adapter.go` 及对应测试；详见 `docs/design/worker-thinking-compaction/design.md`。

### 2026-12-20 · Compaction 历史优先 + 无压缩断档兜底（`feat/compaction-history-fallback`）

- 历史加载：有合法 compaction 优先返回会话级 `checkpoint + tail + through 后消息`（删 `HistoryLoadInput.SessionStartMsgID` / 旧 session 忽略分支，`SkipHistory` 仅在无合法 compaction 时生效）；无 compaction 完整回落旧窗口逻辑。
- 恢复无 compaction 断档首条注入：最近 `recent_user_msgs` 轮 `<recent>` +（若存在）当前会话存量最新 active `conversation_summaries` 1 条 `<summaries>`（`GetLatest`、不限 3 天窗口、专属 `DescFallbackSummary`、只读不写）；两者写入当前 user XML 顶层并通过 `envelope_v=1` 冻结重放，不写 `resource_inject`、不按 `resource_zone.enabled` 门控；有 checkpoint 时两者都不查询/不注入。
- 压缩会话级化：删 `sessionStartID` / 同 session `prev` 过滤 / 首次资源扫描 session 起点限制；`prev.TokensAfter >= autoThreshold` 按 `(prev.through, through]` 新增可渲染内容估算 tokens，增长阈值 `max(keep_tokens, autoThreshold/4)` 才继续压；overflow 门禁改为 `SkipHistory && !CompactionCheckpoint` 并重载成功置 `CompactionCheckpoint=true`。
- 不改表结构/字段/配置项/后处理/`window_cost`/`window_size` 写入；`SummaryWorker` 仍不注册不写入。详见 `docs/design/compaction-history-fallback/design.md`。

### 2026-12-21 · 主循环能力目录（`feat/tool-capability-catalog`）

- 主循环 system prompt「工具使用」段新增紧凑生成式能力目录：仅组 + 工具名 + `ShortDesc`（来自工具 `Catalog()`），不列函数名/参数 schema、不把 worker 工具 schema 放回请求体；目录静态字节稳定（DeepSeek 前缀缓存不变），plan/work 一致。
- 组归属收进 `CatalogEntry.Groups`，worker 工具集由 registry 自动推导；`event` 仍在 retrieval 组且主循环可直接调用（目录导语/尾句明确）；`profile` hidden 仍列目录并被 retrieval worker 使用。详见 `docs/design/tool-capability-catalog/design.md`。

### 2026-12-28 · system 资源区事件渲染分组与去 memory id

- `RenderSystemResources` 的 `<events>`：近期（非 index）事件在前、更早 index 在后（空组不输出标题，组间空行），事件行 `- 标题 [event:<id>]`，摘要行 `  摘要：…`，记忆行 `  - 主题：正文`；memory id 不再渲染进 prompt（snapshot / `resource_inject` JSON 仍保留完整 id）。
- `<resource_zone>` / `<memories>` 的 `memoryLine` 同步去 memory id，输出 `- 主题：正文`（无 topic `- 正文`）。
- 消息 debug：`PromptViewer` 把规则正文后的资源 XML 拆出交 `PromptXmlBlocks` 渲染；`PromptXmlBlocks` 兼容新 `<events>` 行格式（旧 XML 子元素与旧紧凑格式均兼容）以及 `<profile>`（`parseProfileLines` 解析 `字段: 值`）/<memories>（`parseMemoryBlockLines` 解析 `- 正文`）紧凑行；`parseResourceZoneLines` 同时兼容旧 `- m:` 与新 `- 主题：正文` 记忆行（无前缀行与旧前缀撞头的歧义已注释）。
- 影响文件：`server/internal/agent/ctxresource/resource.go`、`front-end/src/utils/promptPerson.js`、`front-end/src/utils/promptSections.js`、`front-end/src/components/PromptViewer.vue`、`front-end/src/components/PromptXmlBlocks.vue` 及对应测试；无 schema / 配置变更，前缀缓存仅上线后失效一次。
