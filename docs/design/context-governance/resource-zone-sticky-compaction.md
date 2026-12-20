# 资源区 sticky 注入与 compaction 摘要输入打平

> 2026-12-18 · 方案已拍板并实施（2026-12-18）
> 分支：`feat/context-governance`
> 关联：`docs/design/context-governance/walkthrough-issues.md`（dev 走查问题）、`docs/design/user-profile-v2/design.md`、`docs/design/phase-10-token-optimization.md`

## 1. 背景与问题

### 1.1 实际数据（dev 会话 `efb15aae`）

- 用户原文（`messages.content`）：25 字「你可以帮我透视一下大寨路和幸福林带的对比吗？新房的」。
- 实际发送给 LLM 的当前 user 消息（`messages.xml_context`）：**15,744 字符 / 估算 8,368 tokens**，结构为：

  ```xml
  <events> ... 35 个 <event>、38 个 <memory> ... </events>
  <current_datetime>2026年12月18日 星期五 上午09:52 北京时间</current_datetime>
  <user_query>你可以帮我透视一下大寨路和幸福林带的对比吗？新房的</user_query>
  ```

  其中事件摘要带有与本轮无关的旧购房口径（「预算上限 150 万裸房…原 270 万/180 万/30 万口径作废，2028 年计划生育」、高科尚都入住等）。

- 主请求 system prompt（4,670 字符 / 约 3,330 tokens）末尾还带 `<profile>` 用户画像（称呼「韩潇」、籍贯、长期目标、财务轮廓、硬约束等）；会话边界上还会带 `<summary>`（`conversation_summaries` 附着摘要）。
- 自动压缩 summary（`30660b9e`）里出现「用户（韩潇，现居西安高科尚都）」「裸房预算上限 150 万、2027 年买、2028 年生育…」等**用户并未在本轮说过**的内容，来源就是上面的注入资源区与 system prompt 画像。
- 该次自动压缩请求 `prompt_tokens=31,857`；当前 user 消息的 XMLContext 估算约 8,345 tokens（约占 26%），cache hit 31,104。

### 1.2 现状实现差异

| 路径 | messages 里的资源区 XML | system prompt 里的 profile / summary |
|---|---|---|
| 自动压缩（warm 快照） | **带**：快照就是最后一轮主请求，当前 user 消息 = `*userMsg.XMLContext` | **带**：快照原样保留主请求 system prompt |
| 手动 / overflow（DB 重建） | **不带**：`BuildMessagesForFlash` 把带 `XMLContext` 的历史 user 消息替换为 `SimpleUserContent`（`[时间] 原文`） | **带**：`manualCompactionPromptAndTools` 重新调用 `buildStableContextXML` 拼进 system prompt |

根因：
- `server/internal/agent/orchestrator.go` `Run` 调 `buildStableContextXML`（`orchestrator_context.go`：`buildSummaryPackets` + `buildProfilePackets`），经 `promptbuilder.BuildOptions.StableContextXML` 拼进 system prompt；
- `server/internal/agent/orchestrator_react.go` `newReActState` 把当前 user 消息设成 `*userMsg.XMLContext`（资源区 + 日期/notice/检索块 + `<user_query>`），自动快照原样携带；
- `server/internal/agent/compaction.go` `buildCompactionSummaryRequest` 自动 warm 路径只 clone 快照 + 追加最终 assistant + 摘要指令，不做任何注入上下文剥离；手动路径用 DB 中的 `BuildMessagesForFlash`（已简化）。

### 1.3 问题

1. 自动压缩把注入资源区（events/memory 等）和 system prompt 的 profile/summary 当对话总结，checkpoint 固化旧画像/旧事件；下一轮系统又注入最新资源区/profile → 重复、过时甚至冲突。
2. 手动与自动的摘要输入口径不一致（自动带资源区 XML，手动不带；两者 system 都带 profile）。
3. profile/summary 放在 system prompt 开头：后台画像或会话摘要更新会让整段 system prompt 变化 → **整个前缀 prompt cache 失效**；同时它们还会污染 compaction 摘要。
4. `retrieval.resource_zone` 已有 `budget_profile` / `budget_summary` 预算裁剪路径，但画像/摘要是每轮必须完整注入的稳定事实，不应被预算 trim。

## 2. 目标与已拍板决策

1. **profile / summary 改为 resource zone 里的 sticky block**：每轮 fresh 重建、固定完整贴入，**不参与任何预算/配额裁剪**（包括 per-type 与总预算），system prompt 不再包含它们。
2. **资源区拆成两段**：sticky（profile + summary，永远完整）+ 可裁剪（memory / note / event / recent，继续走 quota + 预算）。总预算按「先扣 sticky、剩余给可裁剪」结算。
3. **手动与自动 compaction 摘要输入打平**：两条路径的 messages 都只保留对话正文（user 消息统一 `[时间] 原文`）；共用归一化步骤；摘要 prompt 增加「不要总结注入上下文」规则；校验/长度处理不变。
4. **保留自动 warm 的传输层优势**：自动仍复用快照的 system prompt / tools / client / temperature / thinking 以命中前缀缓存；仅把当前 user 消息替换成原文，缓存从当前 user 消息处分叉（只少命中这一条，代价小）。
5. 本方案只改「注入位置 / 摘要输入口径」，不改 compaction 阈值、thinking 继承、`max_output_tokens=32000`、length 直接失败不 nudge、10 分钟冷却、`keep_tokens` 等既有行为。

## 3. 详细设计

### 3.1 资源区 sticky 注入

**数据来源与构造**
- `profile`：`buildProfilePackets(ctx, userID)`（`orchestrator_context.go`），每轮从 `profileFactRepo` 取，白名单字段值更新即替换。
- `summary`：`buildSummaryPackets(ctx, req)`（现有 attach 规则：最近 `summary_attach_max_days` 内最多 `summary_attach_count=1` 条 + 去重）。**保留现有选条逻辑**（`quota_summary` 已删除，选条由 `chat.summary_attach_count` 控制，不是预算裁剪）；选中的摘要整条原文固定注入。（2026-12-18 后续变更：本轮历史已含 compaction checkpoint 时跳过摘要 sticky；新 session 无 checkpoint 时仍注入，见文末「后续变更」。）
- 两者每轮重新构建，不从上一条 XMLContext 增量携带（避免旧画像/旧摘要残留）。

**渲染与拼接顺序**
- 在 `buildUserMessage` 中，把 sticky XML 与可裁剪区 XML 分开生成后拼接：

  ```xml
  <profile ...>...</profile>
  <summaries ...>...</summaries>
  <events ...>...</events>       <!-- 可裁剪 -->
  <memories ...>...</memories>   <!-- 可裁剪 -->
  <current_datetime>...</current_datetime>
  <notice>...</notice>
  <user_query>...</user_query>
  ```

- sticky 块固定放在最前面；即使 `retrieval.resource_zone.enabled=false` 也照样注入（否则画像/摘要会丢）。

**上一轮 XMLContext 解析**
- `ctxflow.ParseResourceZone` 解析上一条 XMLContext 时**忽略 profile 与 summaries 类型**（只提取 memory / note / event / recent），下一轮由 fresh 重建覆盖；避免增量携带旧数据。

**预算规则**
- `profile` / `summary` 不进 `MergeResourceZone` 的 quota / per-type 裁剪 / 总预算裁剪。
- 总预算仍为 `retrieval.resource_zone.budget_chars`（当前 24000），但结算顺序改为：
  - `stickyChars = profile 块字符数 + summary 块字符数`
  - `trimmableBudget = max(0, budget_chars - stickyChars)`
  - 只有 memory / note / event / recent 使用 `trimmableBudget` 做原有 per-type + 总预算裁剪。
  - 即使 `stickyChars > budget_chars`，sticky 仍完整注入，`trimmableBudget=0`（可裁剪部分清空）。
- `budget_profile` / `budget_summary` 配置项不再参与裁剪：保留字段/配置兼容（注释标 deprecated），移除对应裁剪逻辑；`buildStableContextXML` 原先把两者拼成总帽的逻辑随 stable context 一起删除。

### 3.2 system prompt 去掉 profile / summary

- `orchestrator.go` `Run`：不再调用 `buildStableContextXML`，也不再向 `promptbuilder.Build` 传 `StableContextXML`。
- `compaction_flow.go` `manualCompactionPromptAndTools`：不再调用 `buildStableContextXML`（手动摘要 system prompt 也不带 profile/summary）。
- `promptbuilder`：移除 `StableContextXML` 注入（`stable_context.go` / `types.go` 对应字段与 provider 一并清理），system prompt 仅剩静态内容。
- `buildStableContextXML` 可删除或改造成返回 sticky packets 的内部 helper（不再格式化进 system prompt）。
- 影响：主循环每次请求的 system prompt 变为纯静态（行为准则 / 工具规则等），不随画像/摘要变化。

### 3.3 compaction 摘要输入打平

**共享归一化口径**
- user 消息统一用 `SimpleUserContent`：`[2006-01-02 15:04] 原文`（北京时间，优先 `OriginalContent`，否则 `Content`）。
- 历史消息：`BuildMessagesForFlash` 已对带 `XMLContext` 的 user 消息做此简化；手动/overflow 继续走它。
- 当前 user 消息（自动 warm）：构造快照时记录当前 user 的原始输入与在 messages 中的下标；`buildCompactionSummaryRequest` clone 消息后，只把该条 user 消息内容替换为 `[时间] 原文`。
  - 需要记录：当前 user 原始文本（`OriginalContent` 优先，否则 `req.UserMessageContent`）、消息下标（主循环 `state.turnStartIdx` 指向当前 user 消息）；worker（MiniReAct）消息本身是纯 brief，无 XMLContext，不需要替换。
  - 历史消息、最终 assistant、旧 checkpoint、摘要指令、system prompt、tools、temperature、thinking 均不动。

**摘要 prompt 规则（`buildSummaryPrompt`，两条路径共用）**
- 增加：
  > 只总结用户与助手的实际对话（可提炼工具调用得出的结论并保留关键 id）。system prompt 里的规则/工具定义，以及 user 消息里注入的 `<profile>`、`<summaries>`、`<events>`、`<memories>`、`<current_datetime>`、`<notice>` 等是运行时资料，不是对话内容，不要抄进摘要。
- 校验保持不变：七段 heading 全含；`finish_reason=length/max_tokens` 直接失败不 nudge；模板/缺 heading/空内容/tool_calls 才 nudge 一次；不落截断摘要。

**缓存与成本**
- 自动摘要请求在「当前 user 消息」处与主请求分叉：system prompt + 历史消息仍命中缓存；只当前 user 消息（含被剥离的资源区）不再命中。
- 以 `efb15aae` 为例，当前 user 消息约 8,345 tokens；按 off-peak 1 元/百万 miss 粗算约 ¥0.008/次自动压缩，可接受。
- 不改变自动 warm 的 `Tools / client / Temperature / Thinking`（为了 continue 复用主请求缓存；DeepMode/Pro 下仍用快照 client）。

## 4. 涉及文件

| 文件 | 改动 |
|---|---|
| `server/internal/agent/orchestrator_context.go` | sticky profile/summary 构建；`buildUserMessage` 拆 sticky + 可裁剪资源区；移除 `buildStableContextXML` 进 system prompt 的用法（保留/改造 helper） |
| `server/internal/agent/orchestrator.go` | `Run` 不再构建/传 `StableContextXML` |
| `server/internal/agent/ctxflow/resource_zone.go` | `ParseResourceZone` 忽略 profile/summary；预算裁剪只作用于可裁剪类型；sticky 不参与 trim |
| `server/internal/agent/promptbuilder/{stable_context.go,types.go,builder.go}` + tests | 删除 `StableContextXML` 注入路径 |
| `server/internal/agent/compaction.go` / `orchestrator_react.go` / `mini_react.go` | 快照记录当前 user 原文/下标；warm 摘要请求替换当前 user 消息；`buildSummaryPrompt` 加规则 |
| `server/internal/agent/compaction_flow.go` | 手动重建不拼 `StableContextXML` |
| `server/internal/config/config.go` + `server/conf/config.yaml` | `budget_profile`/`budget_summary` 标 deprecated/不再生效；注释同步 |
| 测试 | 见下节 |

## 5. 测试计划

**资源区 / sticky**
- profile、summary 只出现在资源区，不出现在 system prompt；
- 构造超大 memory/event + 小总预算：profile/summary 完整保留，memory/event 被裁到 `budget_chars - stickyChars`；
- sticky 本身超过 `budget_chars` 时仍完整注入，可裁剪部分为空；
- profile 字段更新后下一轮资源区为新值、不残留旧 key；上一条 XMLContext 中的旧 profile/summary 不被 carry；
- `resource_zone.enabled=false` 时 sticky 仍注入 user 消息；
- 顺序：profile → summaries → 可裁剪区 → datetime → notice → user_query。

**compaction**
- 自动快照当前 user 消息带 `<events>...<user_query>真实问题</user_query>` → 摘要请求中该消息变为 `[时间] 真实问题`，不含资源区标签；历史消息/system/tools/thinking 不变；
- 同一会话状态分别走自动快照与手动 DB 重建，送给摘要的归一化 messages 逐条相等；
- `buildSummaryPrompt` 含「不要抄注入上下文」规则；
- 既有校验/冷却/32000/length 用例保持通过。

**验收**
- `make ci` 通过（覆盖率不低于 80）；
- dev 低阈值短对话复测：system prompt 无 `<profile>`；资源区含 sticky profile/summary；新 compaction summary 不出现「韩潇/高科尚都/150 万/2028 生育」等只来自注入资料的内容；
- 观察 `llm_cost_details`：主循环 cache hit 在 profile 更新后不再全前缀失效；compaction cache hit 下降只对应当前 user 消息那一段。

## 6. 文档同步

- `docs/design/user-profile-v2/design.md`：更新注入路径（profile 从 system prompt 改回资源区 sticky；预算不再裁剪 profile）；
- `docs/design/phase-10-token-optimization.md`：资源区 sticky/预算结算与 profile 历史决策的后续变更；
- `docs/design/context-governance/walkthrough-issues.md`：补记本问题与方案链接；
- 桌面设计文档《上下文治理-worker续跑与compaction》MD/HTML：追加本次方案与实施记录（实施后）；
- `AGENTS.md`：属 release 收口项（新行为/配置语义变化），功能 worktree 不直接改。

## 7. 非目标 / 明确不做

- 不改 compaction 阈值、thinking 继承、`max_output_tokens=32000`、length 失败不 nudge、失败冷却 10 分钟；
- 不改 memory/note/event/recent 的 quota 与 per-type 预算；
- 不改摘要 attach 的选条规则（仍 `quota_summary=1`，选最近一条；选中后不裁）；
- 不改自动 warm 的 system/tools/client/temperature/thinking 复用策略；
- 不做 native compaction / 其他走查问题 1–3（UI 禁发送、圆环刷新、subagent 分拆）。

## 实施记录（2026-12-18）

- `ctxflow/resource_zone.go`：`ParseResourceZone` 只提取 memory/note/event/recent（忽略 profile/summaries）；
  `MergeResourceZone` 忽略 sticky 类型；`BudgetResourceZone` 仅裁 memory/note/event（sticky 不参与）；
  `budget_profile`/`budget_summary` 不再参与裁剪（字段保留 deprecated）。
- `orchestrator_context.go`：`buildStableContextXML` → `buildStickyResourceXML`（每轮 fresh 构建 profile+summary）；
  `buildUserMessage` 先拼 sticky，再算 `trimmableBudget = max(0, resourceZoneBudget - stickyChars)` 给可裁剪区
  （sticky 超总预算时清空可裁剪区）；`resource_zone.enabled=false` 时仍注入 sticky；
  `buildStickyResourceXML` 不受预算裁剪。
- `orchestrator.go` / `compaction_flow.go`：`Run` 与 `manualCompactionPromptAndTools` 不再拼 stable context。
- `promptbuilder`：删除 `stable_context.go`、`ContextProvider`、`BuildOptions.StableContextXML` 与 Layer 4 动态上下文循环。
- `compaction.go` / `orchestrator_react.go`：`compactionSnapshot` 增 `CurrentUserIdx/CurrentUserText`；
  `newReActState` 记录 `SimpleUserContent(userMsg)`；`runOneRound` 写入快照；`buildCompactionSummaryRequest`
  的 warm 路径替换当前 user 为 `[时间] 原文`（不修改快照本身，保持主请求前缀字节）。
- `compaction_tail.go`：`buildSummaryPrompt` 增「只总结实际对话、注入资料不要抄进摘要」规则。
- `config.go` / `conf/config.yaml`：`budget_profile`/`budget_summary` 原标 deprecated（2026-12-18 技术债清理已删除）。
- 测试：`ctxflow/resource_zone_test.go`（sticky 忽略/不裁剪）、`sticky_resource_zone_test.go`（注入位置/预算先扣/
  超预算/disabled/更新 fresh/不 carry 旧值）、`compaction_normalize_test.go`（快照归一化 + 自动/手动词条一致）、
  `compaction_tail_test.go`（prompt 规则）、`promptbuilder/builder_test.go`（system prompt 无 stable context）。
- `make ci` 通过（83.80%）；dev 实测（隔离实例 `:18081` + dev MySQL，`XHAN_DISABLE_BACKGROUND_TASKS=true`，测试数据/临时 token 已清理）：
  - 主请求 `request_json` system prompt 3,047–3,149 字符，无 `<profile>` / `<summaries>` / 画像文本；
  - 当前 user 消息资源区顺序 `<profile>` → `<summaries>`（sticky，含测试摘要标记）→ `<events>` → `<memories>` → `<current_datetime>` → `<user_query>`；
  - 手动压缩 HTTP 200（`llm_cost_details` 记 `compaction` prompt 8,492 / completion 330 / cache hit 1,408），摘要 697 字符七段齐全，不含「韩潇 / 高科尚都 / 150 万 / 2028 / STICKY_SUMMARY_MARKER」等只来自注入资料的内容；
  - 自动压缩摘要输入打平由单测覆盖（隔离实例关闭后台任务，未在 dev 触发自动压缩）。

## AGENTS.md 影响

- **配置**：`retrieval.resource_zone.budget_profile` / `budget_summary` / `quota_summary` 已删除（先标 deprecated，2026-12-18 技术债清理删除）；总预算先扣 sticky。
- **LLM 调用 / 上下文**：profile + 会话摘要注入位置从 system prompt 迁到 user 消息资源区 sticky 块（system prompt 纯静态）；compaction 摘要输入口径自动/手动打平（只总结对话正文，当前 user 统一 `[时间] 原文`）。
- **架构 / 数据模型**：无新建表；`promptbuilder` 移除 `StableContextXML`/`ContextProvider` 动态上下文槽；`ctxflow.ParseResourceZone` 不再解析 profile/summaries。
- **说明**：上述行为变化需要同步到 `AGENTS.md` 的「架构：一次聊天的链路 / 配置 / 数据模型」相关描述，release 收口时对账；本功能分支不直接改 `AGENTS.md`。

## 后续变更

### 2026-12-18 · 摘要子系统定位收敛与死代码清理（用户拍板 A）

- **判断**：连续长对话的上下文压缩已由 compaction 接管；`conversation_summaries` 保留为跨 session 续接（新 session `SkipHistory` 时注入）、worker 历史检索（`unified_search` summary 域 / `get_summary`）、文档批注背景上下文。
- **主会话跳过重复摘要**：`RunRequest.CompactionCheckpoint`（`controller/chat.go` 按 `LoadHistory` 结果 `loaded.Compaction != nil` 传入）为 true 时，`buildStickyResourceXML` 不调用 `buildSummaryPackets`；profile 照常注入；新 session（无 checkpoint）仍注入摘要；每轮日志 `buildSummaryPackets` 不再出现。
- **删除死代码与配置**：
  - `chat.summary_relevance_threshold` / `chat.summary_relevance_history_n`（`config.go` / `conf/config.yaml`）、`OrchestratorConfig` 对应字段与合并/默认值逻辑；
  - `Orchestrator.checkSummaryRelevance`、`embedHistoryUserMessages` 及其结构体字段和单测；
  - `chat.max_summary_rounds` 与 `MessageSearchTool.maxSummaryRounds`（常量参数只传未用，`NewMessageSearchTool` 去掉后两个参数）。
- **测试**：`sticky_resource_zone_test.go` 新增 `TestStickyResourceZone_SkipsSummaryWhenCompactionCheckpoint`（true 跳过摘要保留 profile；false 恢复注入）。

### 2026-12-18 · 技术债清理（死配置删除）

- 删除 `retrieval.resource_zone.budget_profile` / `budget_summary` / `quota_summary`（`config.go` / `conf/config.yaml` / `appinit` 接线）与 `ctxflow.ZoneBudgets.Profile/Summary`、`ZoneQuotas.Summary` 字段；summary 选条由 `chat.summary_attach_count` 控制。
- 旧配置文件中若仍保留上述 key，`yaml.Unmarshal` 忽略未知字段，兼容不报错。
- 影响文件：`server/internal/config/config.go`、`server/conf/config.yaml`、`server/internal/appinit/agents.go`、`server/internal/agent/ctxflow/resource_zone.go`、`server/internal/agent/ctxflow/resource_zone_test.go`。

### 2026-12-20 · Compaction 历史优先 + 无压缩断档兜底（`feat/compaction-history-fallback`）

- 旧摘要（`ConversationSummary`）已随 `6f7f4cc1` 下线/停写（`PostChatWorkerGroup` 不注册 `SummaryWorker`）；本文 §3.1 的「sticky 注入 summary」不再成立（`buildStickyResourceXML` 无生产调用）。
- 现行无 compaction 断档新 session 首条：主循环把最近 3 轮 `<recent>` 与（若库里有）当前会话存量最新 active `conversation_summaries` 1 条 `<summaries>` 注入**当前 user XML 顶层**（顺序 `<summaries>` → `<recent>` → datetime/notice/query，按 `envelope_v=1` 冻结重放，不写 `resource_inject`、不进 system prompt/资源区预算，不按 `resource_zone.enabled` 门控）；存量摘要用 `GetLatest`、不限 3 天窗口、`DescFallbackSummary` 描述、只读不新增/不恢复写入。
- 有合法 compaction checkpoint 时 `<recent>` 与存量旧摘要都不查询/不注入；compaction 资源扫描改为会话级、首次扫描会话起点→through，高 `TokensAfter` 按新增内容节流。详见 `docs/design/compaction-history-fallback/design.md`。
