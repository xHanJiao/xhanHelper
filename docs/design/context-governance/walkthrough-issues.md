# 上下文治理 · dev 走查问题与建议（待逐项讨论）

> 2026-12-18 · 分支 `feat/context-governance`（Part 1–3 已提交）
> 状态：**问题 4（P0 compaction 全部失败）已修复并验证；问题 5（资源区 sticky + compaction 摘要输入打平）已按方案实施；问题 3（subagent 成本）已按 1+2+3+4 实施（见 `worker-cost.md`）；问题 1（压缩中禁输入 + 输入位置占位，形态 C）已按反馈改版待真机验证；问题 2（压缩后圆环刷新）已实施待真机验证**
> 相关方案：`docs/design/context-governance/resource-zone-sticky-compaction.md`（资源区 sticky + compaction 摘要输入打平，已实施）
> 数据来源：dev MySQL `xhan_helper_test` + `server/logs/dev-2026-12-18.log`，本次跑测 07:52–08:58（UTC+8）
> 建议讨论顺序：先 **4**（compaction 全部失败，阻塞 2 和 3），再 **1 → 2 → 3**；每项确认后再动代码。

---

## 结论摘要

- **Part 1 工具投影 / raw_contents 符合预期**：本次产生 38 行 raw 原文（288,948 字符，单条最大 18,800），49 条 tool 消息带 `raw_id`，`raw_content.read` 被调 10 次，681 条 tool 结果带不可信信封。
- **Part 2 compaction 完全没跑通**：10 次尝试（9 次自动 + 1 次手动）= 20 次 LLM 请求，全部 `finish_reason=length`，`conversation_compactions` **0 行**。手动压缩不是没执行，是执行 13.14s 后校验失败返回 500。
- **Part 3 plan/work 缓存本次未验到**：这次所有会话都是 `work` 模式，没有 plan↔work 切换记录。
- **subagent 成本占绝对大头**：本次共 275 次 `sub_agent_run`、66.6M prompt tokens（按当前 off-peak 价粗算约 ¥3.57，占本次约 76%）；主循环只有 22 次、1.0M prompt tokens（约 ¥0.27）。

### 本次验证调用与花费（粗算）

| 类别 | 调用数 | prompt tokens | cache hit | completion | 粗算金额 |
|---|---:|---:|---:|---:|---:|
| `sub_agent_run` | 275 | 66,596,330 | 65,661,568 | 330,483 | ≈ ¥3.57 |
| `compaction` | 20 | 6,326,254 | 5,844,352 | 40,960 | ≈ ¥0.76 |
| `re_act_loop`（主循环） | 22 | 1,013,465 | 853,248 | 21,971 | ≈ ¥0.27 |
| post_chat / 其他 | — | — | — | — | ≈ ¥0.06 |

> 口径：`llm_cost_details`，`deepseek-flash` 当前价 off-peak（hit 0.02 / miss 1 / output 4 元每百万 tokens）；本次全部落在 09:00 前，按 off-peak 估算，金额以平台账单为准。

---

## 问题 1：压缩上下文时的输入/发送交互

**你的记录**：压缩上下文时不让输入（担心失败后会一直不让输入？）；或者压缩时不让发送吧，以前有类似逻辑。

**代码现状**
- 当前 Swift 代码**并没有禁用输入框**：`TextEditor` 始终可编辑；`isCompacting` 只禁用了 `CompactPill` 压缩按钮本身（截图里发送箭头灰是因为草稿为空）。
- **发送也没有拦**：`sendDraft()` 没有检查 `isCompacting`，压缩中回车/点发送会正常开新一轮——这才是真正的并发隐患。
- `isCompacting` 用 `defer { isCompacting = false }` 清理，客户端请求超时 150s、服务端压缩超时 120s，因此失败/超时**不会永久锁输入**。

**建议做法**
- 允许输入（保持草稿可编辑）；
- 压缩中**禁用发送**：普通输入栏和全屏输入的发送按钮置灰、回车不发送、`sendDraft` 入口加 `isCompacting` 守卫；
- 保留 `defer` 清理，压缩失败（包括超时）自动恢复可发送；
- 失败 toast 继续显示「压缩失败，请稍后重试」。

**待确认**：确认采用「可输入、禁发送（不排队）」，而不是压缩中入队。

**最终方案（已实施，2026-12-18；方案 A 已提交 `73c42448`，后按用户反馈改为形态 C：压缩中直接禁用输入 + 输入位置占位）**：
- 客户端仅改 UI/发送闸门，无服务端/API 变更（旧客户端仍兼容）：
  - 压缩中直接**禁用输入**：`InputBar`（macOS/iOS）与 `ExpandedComposer` 在 `isCompacting` 时不再渲染 `TextEditor`/`CustomTextView`，输入区原位置显示占位提示「正在压缩上下文…」（形态 C：灰字、无 spinner、无额外状态行）；草稿仍在 `draftText` 绑定里，压缩成功/失败/超时后原样恢复可编辑（全屏输入恢复后自动回焦）。
  - 发送键直接禁用（`SendStopButton` 不可点，tooltip「正在压缩上下文…」）；`CompactPill` 压缩中沙漏 pulse；压缩中点击输入胶囊不再聚焦编辑器。
  - 语音/全局热键仍走 `ChatViewModel.sendMessage` / `enqueueWhilePreparing` / `sendDraft` 守卫，压缩中弹 toast「正在压缩上下文…」并拒绝（不排队、保留草稿）；`ChatView.sendDraft()` / `sendExpandedDraft()` 仅保留静默守卫。
  - 压缩状态按会话隔离：`ChatViewModel.compactingConversationIDs: Set<String>`，`isCompacting` 只对当前会话判断；切会话不继承状态/不禁输入，完成/失败 toast 只弹在发起会话。
  - `compactConversation` 的 `defer { compactingConversationIDs.remove(cid) }` 按发起会话清理，成功/失败/超时后恢复输入与发送。
  - **自动压缩不会触发该状态**：服务端一轮对话结束后后台异步压缩（`maybeTriggerAutoCompactionForTurn` → `startAutoCompaction`），无 SSE 通知客户端，不禁输入也不显示占位；下轮 `done` 带真实 `context_tokens` 刷新圆环。

---

## 问题 2：压缩后输入框左下角上下文圆环没有变化

**你的记录**：压缩后左下角上下文提示（圆环）没改变。

**原因（两层）**
1. 本次压缩**全部失败、没有落库任何 compaction 行**，所以圆环不变是当前故障的必然结果；
2. 即使以后压缩成功，Swift 端 `compactConversation()` 成功后也**只弹 toast，没有更新 `contextTokens`**；圆环目前只在下一轮聊天 `done` 事件（或切会话/usage 刷新）时更新。接口返回的 `compaction.tokens_before / tokens_after` 被忽略。

**建议做法**
- 手动压缩成功后立即用返回的 `tokens_before / tokens_after` 差值更新 `contextTokens`（例如 `contextTokens = max(0, contextTokens - (tokensBefore - tokensAfter))`），圆环马上反映降幅；
- 下一轮真实聊天 `done` 事件再用服务端实际 `context_tokens` 覆盖；
- 自动压缩（后台）下一次 `done` 事件也会自然刷新，不额外刷新 UI。

**待确认**：按差值更新是否可接受（`tokens_after` 不含 system prompt/tools，是有效历史估算值；下轮会被真实值覆盖）。

**最终方案（已实施，2026-12-18）**：
- 客户端仅改解码与状态更新，无服务端/API 变更（旧客户端仍兼容）：
  - `CompactConversationResponse.CompactionInfo` 的 `id` / `tokens_before` / `tokens_after` 改为可选，兼容旧后端缺字段响应（不因解码失败把成功压缩报成错误）。
  - 新增纯逻辑 `CompactContextUpdate.adjustedTokens(current:tokensBefore:tokensAfter:)`（`ViewModels/CompactContextUpdate.swift`，SwiftPM `CompactTokensCore` + 单测）：`saved = max(0, before - after)`，`saved > 0` 时返回 `max(0, current - saved)`；字段缺失或未减少时返回 nil 不更新。
  - `ChatViewModel.compactConversation()` 在 `status == "ok"` 且仍停留发起会话时立即更新 `contextTokens`（圆环马上反映降幅）；下一轮聊天 `done` 的真实 `context_tokens` 覆盖，自动压缩仍由下一轮 `done` 自然刷新。

---

## 问题 3：subagent 太贵，且总是一个 worker 包办全部步骤

**你的记录**：让 agent「调研大寨路附近新房」时，它还是倾向派一个 subagent 完成所有事；可以发 subagent 时拆步骤，让每个步骤上下文更小；主循环不贵，但 subagent 很花钱，降低 subagent 消费很重要。

**本次数据**
- `sub_agent_run` 275 次调用分布在 4 个 worker：
  - `6301c1bd`（幸福林带 worker）：**201 次调用 / 62.17M prompt tokens**（占 subagent 93%）；953 条消息（9 条 user brief / 743 tool / 201 assistant）；
  - `ef409f4d`：50 次 / 3.71M；`9e516a40`：17 次 / 0.41M；`0f0e18ee`：7 次 / 0.30M。
- `6301c1bd` 单次请求 prompt 从 00:23 的 29,865 tokens 一路涨到 00:57 的 **600,506 tokens**；9 个 brief 全都复用同一个 `task_id`，连「幸福林带 → 大寨路 → 新建独立 HTML」这种**换主题/换交付物**也继续沿用同一个 worker。
- 单分钟消耗示例：00:53 该 worker 16 次调用合计 8.84M prompt tokens。

**根因**
1. `task` 工具描述和 `subagentPriorityRule` 只写了「大任务拆成多个 task」「同一文档/页面/主题需要继续时带 task_id」——太模糊；
2. worker 续跑 `LoadHistory(AllNormal: true)` 重放全部正常消息；compaction 失败没有 checkpoint 截断历史；
3. 自动压缩只在任务结束触发，且失败后会再次自动触发（见问题 4），形成「上下文越滚越大 → 每轮 600k prompt → 压缩失败 → 继续滚」的循环。

**建议做法（分两层）**

必做：
- **Prompt/工具描述写清拆分范式**：多步调研强制拆成多个小 task，例如「调研大寨路附近新房」拆为：
  1. 找项目/预售证清单（产出：项目名、证号、URL、`raw_id`/文档 id）；
  2. 按项目或楼幢分批细查网签（每 task 3–5 项，可并行，产出数字与来源）；
  3. 汇总/写灵阅 HTML（新 task，`known_context` 只带前两步的 id/摘要/关键数字，不带原文）。
- **收紧 `task_id` 语义**：只有同一交付物的续改（同一个 HTML/文档修正）或上次超时/未完成真的需要原位续跑时才复用它；**新阶段、新主题、新交付物必须新建 task（不传 `task_id`）**。
- 中间结果通过 `artifact_id / doc_id / raw_id / URL / 关键数字` 传递，不往 `known_context` 塞大段原文。
- 修复问题 4 的 compaction + 失败冷却，让 worker 续跑能用 checkpoint 而不是全量历史。

可选结构兜底（待拍）：
- worker 专用自动压缩阈值降到 60k，或 worker 续跑前若加载历史已超阈值先同步压缩一次；
- 防止模型不听话时再次出现 60 万 token 的单 worker 历史。

**待确认**
1. 是否接受收紧 `task_id` 语义（新阶段/新主题必须新 task）；
2. 是否加 worker 结构兜底（推荐加），阈值选 60k 还是沿用当前 150k。

**最终方案（已实施，2026-12-18，拍板 1+2+3+4）**：详见 `docs/design/context-governance/worker-cost.md`
- 提示词/工具描述：task 拆分范式（列清单 → 分批细查 → 汇总另起 task）+ 收紧 `task_id`（仅同一交付物续改 / 上次超时未完成复用；新阶段/新主题/新交付物不传）；主循环 `subagentPriorityRule` 同步。
- worker 专属预算：`subagent.explore_max_iterations` 30→15、`explore_timeout_seconds` 600→300、新增 `subagent.compaction_threshold_tokens=50000`（prod 不再沿用主循环 150k）；worker 结束自动压缩走 worker 阈值（`autoThreshold` 随 job 传递）。
- 工具结果上限：`web.max_content_chars` 4000→2500、`search_max_chars` 6000→3500（超出仍存 `raw_contents`）。
- resume 前同步压缩：带 `task_id` 续跑时若「历史 + worker system/tools」估算超 worker 阈值，先等后台压缩锁、同步执行压缩并重载 checkpoint；冷却中/锁忙/失败降级继续。
- 不做运行中裁剪旧工具结果（第 5 项，留观察）。

---

## 问题 4：手动触发压缩，感觉没执行

**你的记录**：手动触发压缩，但感觉没执行。

**实际发生了什么**
- 08:47:58（UTC 00:47:58）对主会话 `09a26b65` 发起了 `POST /api/conversations/09a26b65-.../compact`；
- 请求确实执行了：**13.14s**，发出 2 次 LLM 请求（prompt 42,089 / 44,218 tokens，completion 都卡在 **2048**），随后返回 **500**；
- 日志：
  - `[compaction] summary invalid (summary response finish_reason=length (truncated)), nudging once`
  - `[compact] manual compaction failed: ... compaction summary invalid after nudge: summary response finish_reason=length (truncated)`
- 同一次跑测里自动压缩也全部失败：`ef409f4d` 1 次、`6301c1bd` 8 次，加上手动 1 次，共 **10 次尝试 / 20 次 LLM 请求**，全部 `completion_tokens=2048`，`conversation_compactions` 表 0 行。
- 为什么 2048 总是不够：`compaction.max_output_tokens` 配置为 2048，摘要请求把 `max_tokens` 固定传 2048；而 DeepSeek Flash 响应带 `reasoning_content`（主请求 `request_json` 里没有 `thinking` 字段也照样带），思考 + 七段摘要很快把 2048 吃满，`finish_reason=length`；校验按设计拒绝截断摘要，nudge 时仍用同一个 2048 再次截断。

**最终方案（已实施，2026-12-18，对齐 opencode）**
- 核对 opencode 本机历史（`opencode.db`，55 个会话 272 条 compaction：268 成功、4 条用户取消）：同模型 `deepseek-v4.1-flash` 下 **opencode 没有关闭 thinking**（`variant=max` 的 109 次成功压缩里 84 次有 reasoning，最大 6,793 tokens），靠的是**足够大的输出上限**（`SUMMARY_OUTPUT_FLOOR = 32_000`）：output 最大 7,617 tokens，output+reasoning 最大 9,377，无一条因 length 失败。
- 因此照抄 opencode：摘要请求继续继承会话 thinking 设置（**不强制关闭 thinking**）；`compaction.max_output_tokens` 默认 **2048 → 32000**（只是上限不是预扣，正常输出仍 2–4k；32k 覆盖思考+摘要）。
- `finish_reason=length / max_tokens` 直接判失败，**不 nudge 重试**（对齐 opencode；避免再烧一次大 prompt）；缺 heading / 空内容 / tool_calls 才 nudge 一次；校验继续保持严格，不落截断摘要。
- **自动压缩失败冷却 10 分钟**（per-conv，手动/overflow 不受限；手动或 overflow 成功清除冷却），避免每轮/每次续跑重复烧大 prompt。
- 落地文件：`server/internal/agent/compaction.go`、`compaction_flow.go`、`orchestrator.go`、`compaction_flow_test.go`、`server/internal/config/config.go`、`config_test.go`、`server/conf/config.yaml`。单测覆盖：`max_tokens=32000` 且保留快照 thinking、length 单次失败不 nudge、自动失败冷却跳过、手动绕过冷却并清除；`make ci` 通过（83.81%）。
- **dev 实测（2026-12-18 09:44）**：对主会话 `09a26b65` 手动压缩成功（HTTP 200，7.96s）：`llm_cost_details` 记 `compaction` prompt 49,976 / completion 1,783 / cache hit 41,728；`conversation_compactions` 落行 `6d9afdf7-3b85-4447-a65b-596cf26da93c`（tokens_before 25,660 → tokens_after 16,348，摘要 2,639 字符、七段 heading 全含，through 钉在 `b9895287...` 最终 assistant）。

---

## 问题 5：compaction 摘要把注入的资源区/画像当对话总结（已实施）

**现象**：dev 会话 `efb15aae` 用户原文仅 25 字「你可以帮我透视一下大寨路和幸福林带的对比吗？新房的」，
实际主请求当前 user 消息 `xml_context` 15,744 字符（35 event + 38 memory），system prompt 末尾还有
`<profile>`；自动压缩产物 summary 出现「韩潇 / 高科尚都 / 预算上限 150 万 / 2028 年计划生育」等
只存在于注入资料的内容。自动路径带资源区 XML、手动/overflow 路径不带（但 system 仍带 profile），两边口径不一致。

**最终方案（已实施，2026-12-18）**：`docs/design/context-governance/resource-zone-sticky-compaction.md`
- profile + summary 迁回资源区 **sticky 块**：每轮 fresh 重建、固定完整注入、不参与任何预算/配额裁剪
  （总预算先扣 sticky，剩余给 memory/note/event/recent；sticky 超总预算仍完整注入、可裁剪清空；
  `resource_zone.enabled=false` 时 sticky 仍注入；`ParseResourceZone` 忽略上一条 profile/summaries）。
- system prompt 纯静态：`promptbuilder` 删除 `StableContextXML`/`ContextProvider`，`Run` 与手动压缩重建都不再拼 stable context。
- compaction 自动/手动打平：自动快照记录当前 user 归一化原文与下标，摘要请求把当前 user 消息替换为
  `SimpleUserContent` 口径 `[时间] 原文`；手动/overflow 继续用 `BuildMessagesForFlash`；
  `buildSummaryPrompt` 增加「只总结实际对话，注入资料不要抄进摘要」规则。
- `budget_profile`/`budget_summary` 已删除（死配置，2026-12-18 技术债清理），不再参与裁剪。

**dev 复测（2026-12-18，隔离实例 `:18081` + dev MySQL）**：主请求 system prompt 无 `<profile>`/`<summaries>`；
资源区顺序 `<profile>` → `<summaries>`（sticky）→ `<events>` → `<memories>` → `<current_datetime>` → `<user_query>`；
手动压缩 HTTP 200，摘要七段齐全且不含「韩潇 / 高科尚都 / 150 万 / 2028 / 测试摘要标记」等只来自注入资料的内容。
测试会话/摘要/token/费用行已清理；自动压缩摘要输入由单测覆盖（隔离实例关闭后台任务）。

**评审遗留 P3（2026-12-18 技术债清理已全部处理）**：① `ZoneQuotas.Summary` / `quota_summary` 与 `budget_profile` / `budget_summary` 死配置已删除（选条由 `chat.summary_attach_count` 控制）；② `user-profile-v2/design.md` 顶部现状表已同步 sticky 口径；③ `orchestrator_context.go` / `blocks.go` 注释已改；④ 已补 `Create→newReActState` 时间来源单测；⑤ disabled 路径已补 memory legacy 断言。

---

## 本次走查数据附录

### 会话与 worker

- 主会话：`09a26b65-b0f1-471a-ac11-c5d950dc8b3d`（三小区定居调研，work）
- worker 子会话：
  - `9e516a40` 查用户定居与购房口径（42 msgs）
  - `0f0e18ee` 调研北京三个小区（26 msgs）
  - `ef409f4d` 查西安中建幸福序去化（245 msgs）
  - `6301c1bd` 梳理幸福林带板块新盘去化（953 msgs，9 条 user brief，后 3 个 brief 实际跑的是大寨路调研/HTML）

### 日志与 DB 定位

- 日志：`server/logs/dev-2026-12-18.log`
  - 自动压缩失败：08:21（`ef409f4d`），08:30 / 08:31 / 08:39 / 08:41 / 08:45 / 08:52 / 08:54 / 08:58（`6301c1bd`）
  - 手动压缩：08:47:52 nudge、08:47:58 500（`09a26b65`）
- 数据表：`llm_cost_details`（`sub_category in ('sub_agent_run','compaction','re_act_loop')`）、`conversation_compactions`（空）、`raw_contents`（38 行）、`messages`。

### 修复时预计涉及文件

- compaction 修复 / 冷却：`server/internal/agent/compaction.go`、`server/internal/agent/compaction_flow.go`、`server/internal/agent/compaction_flow_test.go`、`server/internal/config/config.go`、`server/conf/config.yaml`
- UI 交互 / 圆环：`client/xHelper/xHelper/Shared/ViewModels/ChatViewModel.swift`、`client/xHelper/xHelper/Shared/Views/ChatView.swift`（按需 `InputBarButtons.swift` / `InputBar.swift`）
- subagent 拆分：`server/internal/tool/task.go`、`server/internal/agent/promptbuilder/static.go`、按需 `server/internal/agent/worker.go`；若加结构兜底再动 `server/internal/agent/subagent.go` / 历史加载
- 文档：桌面设计文档《上下文治理-worker续跑与compaction》MD/HTML 的实施记录、`AGENTS.md` release 收口清单（新配置/行为变更）

---

## 后续变更

### 2026-12-18 · 技术债清理（用户拍板「按建议来，多写单测」）

- **服务端行为**：
  - worker 续跑前同步压缩的 `subCtx` 提前到 resume 之前创建：等锁（≤30s）+ 压缩耗时计入 worker `explore_timeout_seconds` 总预算；被预算取消的压缩不落行、worker 直接 timeout。
  - `maybeCompactWorkerResumeHistory` / `startAutoCompaction` 抢锁后复查自动压缩失败冷却（防等锁/检查窗口内刚写入的冷却被忽略）。
- **服务端清理**：删除死配置 `retrieval.resource_zone.budget_profile` / `budget_summary` / `quota_summary`、`ctxflow.ZoneBudgets.Profile/Summary`、`ctxflow.ZoneQuotas.Summary`、`compactionJob.mode`；`orchestrator_context.go` / `blocks.go` 注释改为 sticky 口径；`user-profile-v2/design.md` 顶部现状表同步。
- **服务端单测**：`TestWorkerCompactionThreshold_Branches`、`TestExecuteCompaction_AutoThresholdSkipBranches`、`TestStartAutoCompaction_SkipsWhenCoolingDown`、`TestMaybeCompactWorkerResumeHistory_RechecksCooldownAfterLock`、`TestRunSubAgent_ResumeCompactionCountsAgainstWorkerTimeout`、`TestSimpleUserContent_UsesPersistedCreatedAtFromCreate`、disabled 路径 memory legacy 断言。
- **客户端 P3**：
  - `ExpandedComposer`：压缩中占位可聚焦（独立 `@FocusState`，不上报 `ChatInputFocus`），与编辑器共用 Esc/Tab/⌃C 快捷键；占位出现/消失自动切焦。
  - `InputBar`：`focusToken` 监听移到容器级，压缩中收到回焦请求时挂起，压缩结束后补回焦。
  - `InputBar`：压缩占位高度沿用当前草稿（封顶 4 行），多行草稿压缩时不塌缩；压缩中占位优先于语音条显示。
- **影响文件**：`server/internal/agent/{compaction.go,compaction_flow.go,subagent.go,orchestrator_context.go,ctxflow/blocks.go,ctxflow/resource_zone.go}`、`server/internal/config/config.go`、`server/conf/config.yaml`、`server/internal/appinit/agents.go`、`client/xHelper/xHelper/Shared/Views/{ExpandedComposer.swift,InputBar.swift}`、相关测试与 `docs/design/context-governance/{worker-cost.md,resource-zone-sticky-compaction.md}`、`docs/design/user-profile-v2/design.md`、`docs/design/phase-10-token-optimization.md`。
