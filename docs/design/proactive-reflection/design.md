# 主动发现（proactive reflection）— 需求与方案

> 2026-12-26 · 状态：**方案已评审（PASS，待确认实现）**
> 关联：[`docs/design/proactive/design.md`](../proactive/design.md)（主动任务执行/投递基石）、[`docs/design/proactive/tech-design.md`](../proactive/tech-design.md)
> 配套：[`tech-design.md`](tech-design.md) · [`test-plan.md`](test-plan.md)
> 估算（初稿）：约 20 面 / 4 缝（3 条需先建探针）/ 3 次真机往返 / 1 个默认值待确认（追问窗口与“重要”口径） · ~12–18h
> 范围：在已有主动任务（调度 / 隐藏 worker / grant / 投递 / 通知 / 懒创建会话）之上，增加 **opt-in、客户端活跃触发的 reflection**：周期性看用户关注，联网找**用户不知道的新信息**或做**适时的未闭环追问**；没有增量就静默。

## 0. 一句话

xhanHelper 常驻 macOS；当 Mac 连续活跃使用满 30 分钟时客户端上报一次“可评估”信号 → 服务端按 opt-in / 冷却 / 每天最多 2 次决定是否创建一次 reflection run → 顶层 reflection worker 看记忆、事件、历史投递，联网搜索 + 必要时只读 macOS 浏览器，最多派 2 个**单层固定只读研究子 agent** → 只有拿到**外部新事实 + 来源 URL**，或一个**够近且没问过的未闭环追问**，才落 `ProactiveDelivery`；否则 `silent`，不投递、不通知。

## 1. 背景与旧 reflection 失败教训

之前尝试过 reflection，但当时没有 macOS 客户端、也没有联网搜索能力，LLM 只能把用户告诉它的信息换个说法再讲一遍——**没有任何新知**，最终下线。

本次的硬验收：

1. **信息类投递必须含用户上下文之外的新事实 + 可追溯来源 URL**；只复述记忆/事件/历史投递 → 必须静默。
2. **追问类必须是具体的、未闭环的、没问过的、并且是近期的事**：默认只问最近 7 天内仍有活动的事件；7–30 天只有明确重要才允许；超过 30 天一律不问（默认值可调）。
3. **没找到价值就 `silent`**：不写 delivery、不通知、不创建会话。宁可这次白跑，也不能为“触发了”而打扰。
4. **首版靠数据说话**：不先造 embedding/SimHash/facts 表等精密去重设施；历史投递通过只读工具按需查，少量最近投递直接压进上下文。

## 2. 范围

**做（第一版）**

- Mac 设置页新增「主动发现」opt-in 开关（默认关）；开启即一次性同意只读联网 + 后台浏览器只读权限。
- 客户端本地维护“连续活跃使用”计时：解锁 + Mac 有用户活动；短暂 idle ≤3 分钟算连续；锁屏/睡眠/退出重置；满 30 分钟上报 `eligible`。
- 服务端策略门：opt-in；无并发 reflection；距上次 reflection ≥4h；每天最多 2 次评估、最多 2 条投递；优先用暗号返回，不报错。
- 复用现有主动任务基建：隐藏 `ProactiveTask`（`origin=reflection`、`trigger_kind=client_active`）、`ProactiveRun`、隐藏 worker、`ProactiveDelivery`、通知合并、点击懒创建会话；不进入用户任务列表/CRUD/overview。
- 顶层 reflection worker（MiniReAct）：
  - 服务端只读：`web`（search/fetch）、`unified_search`、新增隐藏只读 `proactive_history`；
  - macOS 浏览器只读子集（后台标签打开/读/关；不点击、不填表、不下载、不切用户 tab）；
  - 新增隐藏 `research` 派发工具：最多派 2 个**单层固定只读研究子 agent**（纯服务端 web/检索，不能再派发、无写、无客户端工具）。
- 结构化收尾扩展（仅 reflection 模式）：`done`（带来源 URL）/ `need_user(kind=info)`（适时追问）/ `silent` / `failed`；不允许 `retry`；信息类无有效来源、追问超窗/已问过/非本人事件 → 静默失败，不投递。
- 历史读取工具 `proactive_history`：分页列本人投递（30 天默认窗口）、按状态/keyword 过滤、按 id 读完整正文与来源；用于去重和避免重复追问。
- 追问去重：`ProactiveDelivery.RefKey = follow_up:<event_id>` 唯一，配合事件归属/活跃时间/重要度校验，从数据层保证同一事件不会被问第二次。

**不做（第一版非目标）**

- 不做 embedding / SimHash / URL 指纹表 / `delivery_facts` / 主题简报表；等真实数据量变大再评估。
- 不做多层级 agent、不做子 agent 调浏览器/客户端工具、不做子 agent 写任何东西。
- 不做 reflection 写记忆/写文档/写账单/发消息/MCP/shell/命令确认条；没有任何副作用（除了投递）。
- 不做复杂指数退避/主题权重学习/显式 👍👎 反馈表；先用固定间隔 + 每日上限 + 投递状态。
- 不做聊天中 agent 自主创建任务（自主安排任务留待后续，本次只做 reflection）。
- 不做新通知通道 / APNs；沿用现有本机通知与 7 天 pending 过期。
- 不做 Web/iOS 设置入口（仅 macOS 设置页；服务端 API 可用）。
- 不做 reflection 专属列表 UI（overview 只展示用户任务；投递仍在现有待查看/通知流程里）。

## 3. 已拍板与默认约定

| # | 约定 |
|---|---|
| D1 | Reflection 是 **opt-in**（Mac 设置页开关，默认关）；开启即用户同意只读联网/后台浏览器；不每次弹确认条，因为全是只读且无副作用。 |
| D2 | 触发条件 = 客户端进程在线 + 屏幕解锁/未睡眠 + 用户连续活跃使用 Mac 满 **30 分钟**（允许 ≤180s idle）；锁屏/睡眠/退出重置计时。**不要求 xhanHelper 在前台**（它常驻）。 |
| D3 | 30 分钟只触发表格资格：客户端上报 `eligible`，不直接执行也不直接通知；服务端策略门决定是否真的建 run。 |
| D4 | 策略门默认：无并发 reflection、距上次 reflection run ≥ **4h**、每天最多 **2 次评估 / 2 条投递**；silent 计入评估、进入冷却；静默/失败/超时都不自动重试。 |
| D5 | 全部复用 proactive 存量：隐藏系统 `ProactiveTask`（`origin=reflection`，`trigger_kind=client_active`，不在用户任务列表/工具/overview）、`ProactiveRun`、隐藏 worker、`ProactiveDelivery`、通知、懒创建会话；运行状态加 `silent`。 |
| D6 | Reflection 工具面固定只读：顶层可用 `web` / `unified_search` / `proactive_history` / 浏览器只读 / `research` / `proactive_finish` + 基础工具；无写工具、无 `fs`、无 MCP/shell、无 `record_memory`、无 `ui.ask_user`、无 `expose_tools`。 |
| D7 | 子 agent 为**单层**固定只读：仅服务端 `web` + `unified_search`（+ 基础工具）；每次 reflection run 最多 2 个、并发 ≤2；子 agent 不能派发、不能碰客户端/浏览器；隐藏会话不进入用户会话/搜索。 |
| D8 | 信息类（`done`）：`summary` 非空且至少 1 条有效 http(s) 来源 URL；只复述已知/历史投递 → 必须 `silent`；服务端校验来源非空并把来源链接附到投递正文；无来源 → 静默失败不投递。 |
| D9 | 追问类（`need_user(kind=info)`）：必须带 `follow_up.event_id`；事件属本人、未删除；事件最近活动 ≤ **7 天**默认可问；7–30 天需 `importance=high` + 基于用户内容的 `importance_reason`；>30 天一律不问；同一事件只问一次（`ref_key` 唯一）；不发 permission 类请求。 |
| D10 | `silent`：run 终态 `silent`，无 delivery、无通知、无会话；可带简短原因存 `Summary` 供排障；不计入投递但计入当天评估次数。 |
| D11 | 历史去重不建指纹表：服务端预载最近 ≤10 条紧凑投递 + 最近事件/记忆摘要（总量有界），worker 通过 `proactive_history` 按需查 30 天/关键词；LLM 负责语义判断，来源 URL 由服务端格式校验。 |
| D12 | 禁用（开关关）：隐藏任务 paused；取消 `pending`/`pending_client` reflection run；已投递未打开的 reflection pending delivery 标记 dismissed；运行中的不打断，但收尾发现已禁用则按 silent 结束不投递。 |
| D13 | 失败/断流/超时：不自动重试（MaxAttempts=1），无 delivery；只记日志/run 失败；下一次需重新满足 30 分钟活跃 + 冷却 + 每日额度。 |
| D14 | 默认窗口/预算可配置：`follow_up_soft_days=7`、`follow_up_hard_days=30`、`max_evaluations_per_day=2`、`max_deliveries_per_day=2`、`min_interval_minutes=240`、`client_active_minutes=30`、`idle_reset_seconds=180`、`max_research_subagents=2` 等。 |
| D15 | 接口纯增量，不升 `APIVersion`；新端点走现有认证与 `X-API-Version` 中间件；日志只记 id/状态/计数/错误码，不记用户正文/网页正文/凭据。 |
| D16 | 旧客户端不执行 reflection：新客户端在 `pending-run`/`execute` 携带 capability（`reflection_v1`），服务端对旧客户端隐藏/拒绝 reflection run；新客户端从 `hello.origin` 决定 owner 前缀（`reflection:<runID>` / `proactive:<runID>`），关闭本 run 打开的后台标签。 |

## 4. 术语

| 术语 | 含义 |
|---|---|
| Reflection | 主动发现：系统在用户活跃使用时自行判断是否要找一条新信息或追问；非用户创建的定时任务 |
| eligible | 客户端本地连续活跃达到阈值后发给服务端的一次“可评估”信号；不等于执行/投递 |
| evaluation | 一次 reflection run（从创建 pending_client 开始计数；无论最终 done/need_user/silent/failed） |
| silent | 终态：完成但无内容值得打扰用户；不产生 Delivery、不弹通知 |
| research subagent | 顶层 reflection worker 派发的单层只读研究子 agent；只返回事实+来源 |
| follow-up | 追问未闭环事件（`need_user(kind=info)`），带 `follow_up.event_id` 与有效期规则 |
| 投递（Delivery） | 复用 `proactive_deliveries`：结果 / 追问；`expires_at=now+7d`（沿用配置）；点击才懒创建会话 |

## 5. 需求清单

### 5.1 触发与策略（TRG）

- **TRG-01 开关**：Mac 设置页有「主动发现」开关，默认关；读取/修改走服务端设置，重启 App/换设备一致；无权限/未登录不可操作。
- **TRG-02 活跃计时**：开关开启且登录后，客户端统计“xhanHelper 进程存活 + 屏幕未锁/未睡眠 + 用户输入活跃（idle ≤ idle_reset_seconds）的连续使用时间”。锁屏、睡眠、退出/重启客户端、idle 超阈值 → 清零；短暂停顿内在阈值内继续累计。
- **TRG-03 达到阈值**：连续活跃 ≥ active_seconds（默认 1800s，±一次采样间隔）→ 客户端调用 eligible 上报一次并清零本地计时（继续重新累计）；同一段连续活跃不会每 30s 重复上报。
- **TRG-04 服务端策略**：eligible 仅当 opt-in 开启、存在 active 隐藏任务、无 reflection run 处于 pending/pending_client/running、距最近 reflection run 创建 ≥ min_interval、当天（任务时区日历日）reflection run 数 < max_evaluations_per_day 时接受；接受则创建 1 条 reflection run（`pending_client`），否则 200 返回 `{accepted:false, reason, next_eligible_at?}`。并发 eligible 只允许成功 1 次。
- **TRG-05 客户端响应处理**：收到响应后更新本地 `next_eligible_at`；`disabled` 则暂停计时；网络错误/5xx 不崩溃、不重复轰炸（下一个周期或退避重试），401 交现有停止逻辑。
- **TRG-06 空闲/休眠/锁屏**：锁屏/睡眠事件立即清零；唤醒/解锁后重新从 0 累计，不把睡眠前时间算进连续活跃。
- **TRG-07 禁用/重新开启**：PUT 关闭 → 隐藏任务 paused；取消 pending/pending_client reflection run；pending reflection delivery 标 dismissed；运行中收尾按 silent 不投递。再次开启 → 激活任务，不恢复被取消失败的 run；历史投递保留。

### 5.2 执行（RUN）

- **RUN-01 系统隐藏任务**：每个用户最多一个 `origin=reflection` 的隐藏任务（`SystemKey=reflection:<userID>` 唯一）；不在 `proactive` 工具（list/get/update/delete/pause/resume/run_now/overview）出现，不可被用户工具操作；权限预设固定只读。
- **RUN-02 Run 创建**：reflection run 由服务端策略门直接创建：`trigger=reflection`、`requires_client=true`、`state=pending_client`、`attempt_count=0`、`max_attempts=1`、`scheduled_for=now`、`next_attempt_at=now`；occurrence key 唯一；快照含任务指令/固定 grant/`origin=reflection`。
- **RUN-03 客户端认领执行**：沿用现有 `GET pending-run` / `POST runs/:id/execute` SSE + client_tools 预校验 + 隐藏会话执行路径；不需要确认条；`grant` 所需浏览器只读函数必须齐全；旧客户端（未带 `reflection_v1` capability）不返回/不认领 reflection run，执行超时按 reflection 配置（默认 600s）而非 1800s。
- **RUN-04 顶层 reflection worker**：隐藏 MiniReAct（隐藏会话、IsSubAgent 消息、用户侧 404）；注入 reflection 专用 system prompt 与 brief（用户上下文摘要 + 最近投递摘要 + 规则）；工具集见 TOOL；结束时只认一次 `proactive_finish`；未调用/超时 → failed 无投递；强制收尾轮也走 reflection 规则。
- **RUN-05 无重试**：reflection 不自动 retry；失败/断流/panic/timeout 只记 run（failed）与日志，无 delivery；禁用期间收尾走 silent。
- **RUN-06 内容资源**：worker 不写记忆、不写文档/灵阅、不调 MCP/fs/shell/客户端写工具/提醒；唯一外部输出是 `ProactiveDelivery`（或 silent/failed）。
- **RUN-07 子 agent 隔离**：研究子 agent 会话 `Hidden=true` + `is_sub_agent`；不出现在用户会话/归档/搜索；父 run 的 SSE 不把子 agent 中间过程当作普通聊天消息推送（沿用 worker 事件边界）。

### 5.3 工具与权限（TOL）

- **TOL-01 顶层工具面**：基础 `datetime` / `calculator` / `raw_content`；服务端只读 `web(search,fetch)`、`unified_search(semantic_search,keyword_search)`、`proactive_history(list_deliveries,get_delivery)`；客户端 `browser` 只读子集（见 TOL-04）；隐藏 `research`；`proactive_finish`（reflection 变体：`done/need_user/silent/failed`，含 `title`/`sources`/`follow_up`）。
- **TOL-02 `proactive_history`**：新增隐藏只读工具，仅 reflection 工具集注入；`list_deliveries` 按本人投递归属过滤，支持 `from/to/state/keyword/limit(≤50)/offset` 分页，返回紧凑字段（id/created_at/title/kind/state/opened_at/body 截断/ref_key），默认近 30 天；`get_delivery(id)` 返回完整正文/状态/时间；非本人/不存在返回可读错误，不泄露存在性。
- **TOL-03 `research` 派发**：新增隐藏工具（仅 reflection 顶层注入），参数 `objective`（必填 ≤500 字）、`must_return`（可选 ≤5 条 ×200 字）；不接受 tools/role/task_id/client；内部固定只读研究 profile；每次 reflection run 最多调用成功 2 次（服务端计数并发 ≤2）；子 agent 超时/轮数预算来自配置（默认 8 轮 / 180s），失败/超时返回 `<worker_result>` 失败，不重试。
- **TOL-04 浏览器只读白名单**：`agent_browser_open`（强制 `background:true`，不激活用户视图）、`agent_browser_close_tab`、`agent_browser_close`、`agent_browser_read`、`agent_browser_snapshot`、`agent_browser_get_text`、`agent_browser_get_url`、`agent_browser_get_title`、`agent_browser_scroll`、`agent_browser_wait_for_load`、`agent_browser_wait_for_selector`；**不开 `agent_browser_list_tabs`**（避免枚举用户 tab 标题/URL），也不开 click/fill/type/press/select/check/uncheck/download/switch_tab/go_back/go_forward/get_media_sources；客户端浏览器层（`BrowserToolProvider`）对 reflection owner 的**所有**函数（含 read/get/scroll/wait）强制只允许本 run 打开的 agent 后台 tab，不回退到用户/激活 tab；登录墙/验证码不升栏、不发系统通知、不 `ui.ask_user`，直接让模型放弃换源。
- **TOL-05 子 agent 工具面**：固定为 `datetime`、`calculator`、`raw_content`、`web(search,fetch)`、`unified_search(semantic_search,keyword_search)`；不含 `research`/`task`/`proactive_finish`/`proactive_history`/浏览器/任何写工具/客户端工具/`expose_tools`/MCP/shell/fs；不能递归派发（depth=1 结构性禁止）。
- **TOL-06 权限 fail-closed**：未列出的工具/函数永不下发；若模型幻觉调用未授权工具，执行层拒绝并记录；`ProactivePolicy` 分类/`ValidateAll` 守卫覆盖新增隐藏工具；普通主动任务 grant 与工具面不因 reflection 改动。
- **TOL-07 预留工具不变**：`task` 仍对普通主动任务禁用；reflection 用独立隐藏 `research`，不把通用 `task` 开放给 reflection。

### 5.4 内容门槛与历史（CNT）

- **CNT-01 信息类新事实**：`proactive_finish(done)` 必须带非空 `summary` 和至少 1 条 `sources`（去重后 http/https URL，≤5 条，单条 ≤2000 字符）；服务端在正文末尾追加“来源”列表；缺/非法 URL → 按 silent 结束，不创建 delivery（日志记 `reflection_missing_sources`）。
- **CNT-02 只复述已知信息禁止**：prompt 明确：用户记忆/事件/历史投递是已知上下文；只重复这些内容、或只是改写旧投递标题，必须 `silent`；新增事实必须来自本次外部检索/浏览器读取且带来源。
- **CNT-03 追问时效与重要度**：
  - `need_user(kind=info)` 必须提供 `follow_up.event_id`；服务端校验事件存在、属于当前用户、未删除；`last_activity_at` = 该事件记忆最大 updated_at（无记忆则 Event.LastMemoryAt/UpdatedAt）。
  - `last_activity` 距 now ≤ `follow_up_soft_days`（默认 7 天）：允许普通追问；
  - `soft < age ≤ hard`（默认 30 天）：仅 `importance="high"` 且 `importance_reason` 非空（≤200 字，必须引用用户事件/记忆里的明确依据）才允许；
  - `age > hard`：一律拒绝（按 silent 结束，无 delivery）；
  - 事件不存在/非本人/已删除/非 info 类型/权限类请求：拒绝（按 silent 结束）。
- **CNT-04 同一事件不重复追问**：`need_user` 成功投递写入 `ProactiveDelivery.RefKey = follow_up:<event_id>`（nullable，`(user_id, ref_key)` 唯一）；已有任意状态投递（pending/opened/dismissed/expired）即拒绝再次追问（并发由唯一索引兜底，冲突按 silent）。
- **CNT-05 未闭环判断**：prompt 要求 worker 先查事件最新记忆与历史会话确认仍无结果；若用户后续已给出结果/事件已结束则不追问（prompt/工具语义判断；代码层强约束为事件活跃时间 + 未问过）。找不到具体未闭环事件一律 silent；不要泛泛问“最近怎么样”。
- **CNT-06 历史读取**：服务端 brief 预载紧凑上下文（最近 ≤10 个事件、≤15 条记忆摘要、≤10 条最近投递，总量 ≤约 6000 字符，全部 XML 转义并标记为数据）；worker 通过 `proactive_history` 查询更多历史/关键词，避免重复投递；30 天窗口不是硬性存储删除，投递过期仍可按 30 天内的 `created_at` 查到（即使 state=expired）。
- **CNT-07 投递标题**：reflection 可传 `title`（≤100 字）；没有则默认 `主动发现`；通知/待查看使用该 title；单条 reflection 投递打开会话的标题使用 `d.Title`（≤200 截断，而非旧逻辑 `TaskName · 日期`），多条合并/普通任务沿用现有分节规则；不暴露内部 prompt/instruction。

### 5.5 投递与可见性（DLV）

- **DLV-01 正常投递**：done（信息）→ `kind=result`；need_user(info)（追问）→ `kind=question`；两者都走现有 `FinalizeRun` 生成 pending delivery（TTL 7 天）与通知合并/点击懒创建会话；打开后正常聊天、`ProactiveContext` 注入。
- **DLV-02 silent / failed**：state=`silent` 或 `failed`，无 delivery、无通知、无会话；`silent` 成功终态不记 Error（原因写 Summary 供排障），`failed` 记 Error code。
- **DLV-03 限流**：收尾创建 delivery 前再次校验当日 reflection deliveries 数 < `max_deliveries_per_day`；超限则降级 silent 无投递；禁用/paused 同样降级 silent（事务内检查任务状态）。
- **DLV-04 可见性**：reflection 隐藏任务不出现在 `proactive` 工具/overview/用户任务计数；reflection run 不出现在用户可查 run 列表；但 reflection delivery 正常出现在待查看/通知/打开会话中（用户可看可聊）；`proactive_history` 可读本人全部投递（含用户自建任务和 reflection）。
- **DLV-05 禁用清理**：关闭开关时 pending/pending_client reflection run 取消、未打开 reflection pending delivery 置 dismissed；打开过的投递/会话保留；用户自建任务投递不受影响。

### 5.6 客户端与设置（UI）

- **UI-01 设置开关**：macOS 设置页（`MacSettingsView` 内新增分区/卡片，沿用 `SettingsStyle` 卡片风格）提供「主动发现」开关；加载时 `GET /api/proactive/reflection`，切换调 `PUT`；未登录/失败显示可读错误，不改变本地开关状态；默认关。
- **UI-02 说明文案**：说明触发条件（连续活跃 30 分钟）、频率（每天最多 2 次，没有值得说的不通知）、权限（只读记忆/事件/投递历史，可能联网搜索和后台只读浏览器，不写不操作你的页面/文件）、可随时关闭。
- **UI-03 客户端服务**：`ProactiveClientService` 登录启动时加载 reflection 配置并跟踪活跃；登出/401 停止并清状态；开关关闭时停止上报；不新增系统权限请求/不常驻额外进程。
- **UI-04 平台**：仅 macOS 显示开关（iOS 不触发、可忽略）；旧客户端忽略新增 API/字段不崩。

## 6. 验收标准

- 核心功能：手动把 active 阈值/冷却调小后，开启开关 → 活跃到阈值 → 服务端建 reflection run → 客户端执行 → 真实/fake LLM 按规则输出；带新事实+来源 → 通知 + 点击懒创建会话可聊；只复述记忆/无来源 → 无 delivery、无通知；同一事件追问第二次被拒；超 7/30 天追问按规则拒绝。
- 历史与安全：30 天历史投递工具分页/过滤/用户隔离；reflection 工具面/子 agent 工具面无任何写/客户端越权；隐藏任务/run 不出现在用户 proactive 工具和 overview；禁用后不再新接收、取消 pending、paused 任务收尾不投递。
- 工程门：`make ci` 绿（总覆盖 ≥ COVER_MIN；改动核心 ≥90% 单测覆盖率）、`swift test` 绿、macOS/iOS typecheck 绿、`docs/design/proactive-reflection/` 与 AGENTS.md 影响记录同步。

## 7. AGENTS.md 影响（待 release 收口）

- **配置**：`proactive.reflection` 子配置（新增默认值/校验键，配置文档同步）。
- **数据模型**：`ProactiveTask` 新增 `Origin` / `TriggerKind` / `SystemKey`；`ProactiveRun` 新增 `ProactiveTriggerReflection` 与状态 `silent`；`ProactiveDelivery` 新增 nullable `RefKey` + `(user_id, ref_key)` 唯一索引、`(user_id, created_at)` 索引；无新表。
- **Tool 表**：新增隐藏工具 `proactive_history`（`list_deliveries` / `get_delivery`）与 `research`（`run`）；`proactive_finish` reflection 变体新增 `silent` / `title` / `sources` / `follow_up`；`proactive` 工具和 overview 排除 `origin=reflection` 任务。
- **API / SSE**：新增 `GET/PUT /api/proactive/reflection`、`POST /api/proactive/reflection/eligible`；不新增 SSE 事件类型；沿用现有 `pending-run` / `execute` / `pending-deliveries` / `deliveries/open`；不升 `APIVersion`。新增 `X-Client-Capabilities: reflection_v1` 客户端能力声明：旧客户端未带能力时 `pending-run` 不返回 reflection run、`execute` 对 reflection run 不认领；新客户端按 `hello.origin` 派生 owner 前缀并清理后台标签。
- **客户端**：`ProactiveClientService` 增加活跃计时/配置上报；`ProactiveCore` 增加 reflection tracker 纯逻辑（SwiftPM 镜像可测）；`MacSettingsView` 增加开关；隐藏会话/子 agent 隔离沿用 `Hidden` + `is_sub_agent`。
- **行为变化**：主动任务新增 opt-in 的 reflection trigger；隐藏任务/run 不可见；reflection 工具面只读且单层子 agent；追问有 7/30 天窗口与唯一事件约束。

## 8. 评审前待确认的默认值（1 项）

1. `follow_up_soft_days=7` / `follow_up_hard_days=30`（“不能问太久，除非真的很重要”的量化口径；也是 `importance` 例外上限）。`importance=high` 仍由模型判断，代码只校验字段/理由非空/事件归属与活跃时间/未问过（见 tech-design §8 已接受风险）；若需更严可另定事件标签规则。
