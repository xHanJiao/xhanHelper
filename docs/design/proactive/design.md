# 主动任务（proactive）— 需求清单与用户故事 / 用例

> 2026-12-26 · 状态：**需求已确认、技术设计已定稿（未实现）**
> 技术设计：[`tech-design.md`](tech-design.md) · 测试计划：[`test-plan.md`](test-plan.md)
> 估算（定稿）：18 面 / 5 缝（3 条需先建探针）/ 4 次真机往返 / 0 个待拍决定 · ~10–16h
> 范围：通用「定时/到期触发 → 隐藏执行体干活 → 投递结果 / 追问用户」体系；每日睡眠采集、每周睡眠汇总为首批用例
> 关联：`docs/design/worker-subagent/design.md`（worker 形态）、`docs/design/worker-roles/design.md`、`docs/design/push-card/design.md`（卡片推送 ≠ 本需求）、`docs/design/mac-apps/client-mcp/design.md`

## 0. 一句话

用户通过聊天创建主动任务 → 到点由服务端调度一个隐藏 worker 执行（需要 Mac 能力时等客户端上线）→ 用现有工具写台账 / 看板 → 完成后落一条独立投递记录，Mac 客户端在线时弹本机通知，**点击通知才创建会话**继续聊；缺用户侧信息时把已有结果落盘并以问题收尾，不阻塞、不恢复原隐藏执行体。

## 1. 背景与目标

现状：

- `reminder` 只能到点通知一句话，没有执行体
- 服务端 `CronRunner` / `DelayedTask` 只跑固定系统后台任务（归档、画像、销毁等），没有用户自定义任务
- 用户每天要手动说「拉一下昨晚睡眠、记到台账」；没有失败重试、离线补跑、周报机制
- MCP（`mi-fitness`）、文件、浏览器等能力只在 Mac 客户端侧，服务端后台在无客户端连接时调不到

目标：建设一套**通用**的主动任务体系（不是写死睡眠功能）。睡眠采集 + 台账/看板 + 周报只是它的一组用途，也用来验证权限、重试、追问、离线补跑等能力。

## 2. 范围

**做**

- 通过聊天创建 / 管理主动任务；一次性与周期（每天 / 每周指定时刻，用户时区）
- 服务端调度、去重、错过补跑（24h 窗口）、需要 Mac 的任务等客户端上线后串行拉取
- 隐藏 worker 执行；结构化收尾（完成 / 重试 / 需要用户 / 失败）；工具能力边界与预授权
- 独立投递记录；离线完成保留；本机通知合并；点击通知懒创建会话
- 缺信息时 `need_user` 追问 + 会话内回复由普通聊天继续；信息落持久台账，跨会话补充也能被下一次任务读到

**非目标（首版不做）**

- 完整任务管理页面（用户不直接管理任务：创建 / 修改 / 暂停 / 删除 / 查运行历史全由 agent 工具完成；首版不做任何管理 UI，侧栏只读列表 UI 也推迟，只保留 `GET /api/proactive/overview` API，见 T7）
- 每个任务一条固定长线程（首版每次交付新建会话）
- 服务端真推送（APNs 等）；App 未运行 / 合盖时无系统通知，下次打开再收
- 主动任务写记忆（`record_memory` 一律不给）
- 任意 shell / Python 脚本执行（先用受控 MCP 工具替代；见 P4）
- 任意 RRULE / 秒级 cron（支持一次性 + 标准 5 字段 cron，受 24h 触发次数上限约束）
- 内置睡眠 / 周报模板（由通用任务表达，聊天时由 agent 帮你写）
- 投递附件的富卡片 / 交互控件（首版首条消息为 Markdown 摘要 + 作品链接）

## 3. 已拍板决定（讨论记录）

| # | 决定 |
|---|---|
| D1 | 用户不直接管理任务：**全部创建 / 浏览 / 更新等管理能力都给 agent 工具**（CRUD + 运行历史 + 暂停恢复）；首版无任务管理 UI（侧栏只读列表推迟，只留 overview API）；写操作走**调用前确认条**（复用现有确认条，不设草稿表），确认后才落库生效；agent 不能自确认 |
| D2 | 执行体沿用现有 worker 子任务形态（隐藏会话 / MiniReAct），但工具面按任务冻结、不能动态扩权 |
| D3 | 缺数据重试由执行体通过**结构化收尾工具**自己报告；引擎只管最大尝试次数、截止时间、并发与幂等 |
| D4 | 幂等不靠工具事务：调度层 occurrence 唯一 + 只在写之前允许自动重试 + 台账按日期 upsert 约定；写了之后崩溃只记失败不自动重试 |
| D5 | 产物灵活（文档 / 灵阅 / 其他已授权工具），但**成功必须有非空 summary**；任务可要求必含 artifact；产出由投递落给用户 |
| D6 | 主动任务禁写记忆（`record_memory` 等）；记忆只能来源于用户对话 |
| D7 | 投递记录独立建表，不挂在 run 上；run 完成但用户离线时保持待投递 |
| D8 | 完成时**不提前创建会话**；通知点击（或从待查看入口打开）时才创建会话并回填 delivery |
| D9 | 成功总是投递并通知（客户端在线时）；重试中间过程静默；重试耗尽 / 失败只记 run 历史，不弹系统通知 |
| D10 | 未点开的 pending 投递保留 **7 天**，期间重开 App 可再次提示；过期标 expired |
| D11 | 错过补跑：**24h 内每个 occurrence 都补**，超过 24h 标 missed；同任务串行、全局低并发、低 QPS；同一批补跑通知合并成一条 |
| D12 | 权限预授权：创建任务时由用户确认权限清单；运行中**不弹任何交互确认**；越权 → 拒绝并按需要生成权限申请投递 |
| D13 | 主动追问不恢复原隐藏 run：已有信息先落盘 → `need_user` 投递 → 用户点开新会话回复 → 走普通主循环聊天 + 注入任务上下文 |
| D14 | 周报等只是主动任务的一种用途；通用体系，不写死 |
| D15 | 需要 Mac 能力的任务：到期时无客户端在线就挂起，客户端上线后拉取补跑；服务端调度照常 |

## 4. 术语

| 术语 | 含义 |
|---|---|
| Task 任务 | 用户确认过的主动任务定义：指令、调度、时区、权限清单、产出要求、状态 |
| occurrence | 一个计划触发时点，身份 `(task_id, scheduled_for)` 唯一；一次或周期任务生成多个 |
| Run 运行 | 一次 occurrence 的执行记录；含多次 attempt（重试共用同一个 run） |
| Attempt | run 里第 N 次执行 worker |
| Grant 权限清单 | 任务创建/修改时经用户确认的权限集合：工具函数白名单、MCP 服务+工具、客户端能力 |
| Delivery 投递 | 独立持久记录：给用户看的结果 / 问题 / 权限申请；点开前不创建会话 |
| pending_client | 任务需要 Mac 客户端能力但当前无客户端在线的等待状态 |

## 5. 需求清单

### 5.1 任务定义与创建（T）

- **T1** 创建入口：主循环聊天中由 agent 调用 `proactive` 创建工具提交任务配置，经调用前确认条后落库。字段至少：`name`、`instruction`（给执行体的目标/步骤/产出要求）、`schedule`（`once` 指定 `run_at`；或 `cron` 5 字段表达式 + `timezone`，省略时用 `proactive.default_timezone`，默认 `Asia/Shanghai`）、`grant`（见 5.4）、`required_outputs`（`summary` 恒必须；可选 `artifact: document|html`）。
- **T2** 调用前确认：任务**不设草稿表**，直接走调用前确认条——
  - **需确认条写操作**：create、update（改指令 / 调度 / 权限 / 必含产出）、delete；未确认前服务端不落库、不生效。**无确认能力的客户端（Web / 旧客户端，未发 `supports_tool_confirm`）发起写操作时立即 denied（可读提示使用新版 Mac 客户端），不等待超时、不落库；首版仅新版 Mac 可管理主动任务。**
  - **直接执行**：list / get / run history、pause / resume、`run_now`。
  - 确认条必须给用户看清：何时跑（cron 要有人话摘要 + **未来 3 次触发时间**）、做什么、需要哪些权限（MCP 服务+工具名、客户端能力、要写的文档/看板）、要写的产出；用户同意才执行；拒绝 / 超时 → 工具返回 denied/timeout，无副作用。
  - 确认由用户点击完成（不是模型自确认）；确认经工具调用/消息记录可审计；任务记录 `confirmed_at`。
- **T3** agent 管理能力必须完整（主循环工具，用户对 agent 说需求即可操作，不需要用户自己找入口）：
  - 浏览：任务列表（含状态、调度、下一次触发时间、最近一次 run 的结果 / 失败）、单个任务详情、run 历史（成功 / 失败 / 重试次数 / 产出引用 / 投递状态）
  - 创建：调创建工具（受 T2 确认条门控）
  - 更新：修改指令、调度、权限、必含产出（走 T2 确认条）
  - 生命周期：暂停、恢复、删除；删除走确认条；删除后停止未来触发，未开始的 run 置 `cancelled`，运行中的不打断、已生成 pending 投递保留到过期
  - 手动触发：`run_now` 立刻按任务 grant 执行一次（同一 run 管线；权限用任务 grant，不要求新确认；不算原 occurrence）
  - 修改权限只能通过更新 grant 走确认条，agent 不能自行放权；主动 run 内不能调这些管理工具（见 P4）
- **T4** 调度规格首版：`once`（指定 UTC 时刻 / 来自自然语言的本地时间）或 `cron`（标准 5 字段，按任务时区，跨 DST 行为以 cron 解析器语义为准；不支持秒级）。**护栏**：任意任务 24h 内触发次数上限默认 96（最密约 15 分钟一次，可配），超限拒绝创建/更新；agent 负责把人话转成 cron，确认条回显人话摘要 + 未来 3 次时间供用户核对。
- **T5** 状态：`active / paused / completed / deleted`（无 draft；一次性任务对应 run 进入终态后任务置 `completed`，不再有下一次）。同一任务同时最多一个进行中的 run。
- **T6** agent 工具的返回要足以支撑它转述与排障：列表 / 详情返回人类可读摘要（计划、下一次、最近结果、权限清单），不要求用户自己打开页面。
- **T7** 任务总览 API（供后续只读列表 / 排障用）：`GET /api/proactive/overview` 返回任务列表（任务名、状态、调度 / 下一次触发、最近 run 状态与时间、待查看投递数）与计数；**首版不做侧栏只读列表 UI（已拍板推迟）**，也没有任何手动管理界面。

### 5.2 触发、occurrence 与补跑（S）

- **S1** occurrence 幂等：同一 `(task_id, scheduled_for)` 只能生成一条 run；服务重启、重复 tick、多实例都不产生重复触发。
- **S2** 到点生成 run 并执行；同一任务不并发，后一个 occurrence 若前一个 run 未结束则排队等待（超过 24h 窗口则变 missed）。
- **S3** 错过的 occurrence（服务端停机 / 重启 / 需要客户端但当时不在线）在下一个可用时机补跑，条件：距 `scheduled_for` ≤ **24h**；超出标 `missed`，不补、不通知。补跑按 `scheduled_for` 升序，同任务串行。
- **S4** 需要客户端能力的任务：服务端不 claim；物化后为 `pending`，调度器在该任务没有活跃 run 时晋升 `pending_client`（有 running/pending_client 时排队），客户端轮询拉取并按低 QPS、单并发执行；`attempt_count==0` 等待超过 24h 变 missed。客户端不在线不单独建在线表，轮询/claim 即在线信号。
- **S5** 服务端主动调度不依赖 Mac 客户端在线；纯服务端任务可在客户端离线时正常跑完并生成 pending 投递。
- **S6** 失败重试（见 E3）不算新 occurrence；重试等待只会发生在同一 run 内。

### 5.3 执行与结果协议（E）

- **E1** 每个 run 启动一个隐藏 worker（可复用 worker 角色/工具组形态），不在用户会话列表出现；注入 trigger 上下文：任务名与指令、触发来源（`scheduled` / `manual`；补跑仍是 scheduled）、`scheduled_for`、当前时间、attempt 序号、上次重试原因（如有）、任务时区日历日 `local_date` 与前一日 `previous_local_date`（如「昨晚」取前一日）、必含产出要求、权限清单摘要。
- **E2** 工具面在任务创建时冻结：只下发该任务 grant 内 + 默认允许的工具/函数；禁止 `expose_tools` 之类的运行中扩权；执行层再按白名单 fail-closed 校验一次（防模型幻觉调用）。
- **E3** 结构化收尾工具（暂名 `proactive_finish`，四种 outcome）：
  - `done`：必须带非空 `summary`；可带 `artifacts`（文档 / 灵阅 id 等）；任务声明了 `required_outputs` 含 artifact 时，无有效 artifact 不算 done（按失败处理）。
  - `retry`：带 `reason` + `delay_minutes`；引擎排同一 run 的下一次 attempt（间隔由执行体给，受 max attempts / deadline 约束）；建议默认最多 6 次、deadline 从首次 claim 起 +6h（未开始的等待只受 24h 补跑窗约束），可由任务覆盖，数值在技术设计确认。
  - `need_user`：带 `question` + 非空 `summary`（说明已记录了什么 / 已有进展；权限申请同样写清当前进展与缺的权限）；
  - `failed`：带原因；run 置失败，不产生投递、不弹通知。
  - 未调用收尾工具 / 参数非法 / 超时 / 崩溃：按失败处理，**不自动重试**。
- **E4** 幂等与重试边界：
  - 只有执行体显式 `retry`（预期发生在任何写入之前、因数据未就绪）才自动重试；中途报错 / 崩溃不自动重试，避免重复写。
  - 同一 run 只产生至多一条成功投递；重复收尾只认第一次。
  - 台账写入按日期一节 upsert（已有就更新不追加）；任务指令须包含该约定；任务可返回 `artifacts` 供审计。
- **E5** 产出：执行体用授权工具产出（默认允许集见 5.4）；每个成功 run 至少有 summary；不得调用记忆写入。
- **E6** run 记录：任务、occurrence、trigger、attempt 次数、起止时间、outcome、错误摘要、产出引用、权限拒绝记录；供聊天查询与排障，不静默吞错误。
- **E7** 重试中间 attempt 不产生任何用户通知 / 投递；只有最终 `done` / `need_user` 才产生投递。

### 5.4 权限与工具边界（P）

**P1 预授权**：任务创建 / 修改时 grant 固化并经用户确认。grant 粒度：

- 服务端工具：**工具 + 函数名**（不是整组；例如 `document` 只放 create/update/get/list/query/list_annotations）
- MCP：**服务 + 工具名**配对白名单（如 `mi-fitness` 的 `sync_recent`、`get_health_context` …）；`mcp.call_tool` 仅对清单内工具放行，清单外拒绝；发现类只读元工具（list/search/describe）可放行但范围受清单约束
- 客户端能力：`browser`（按函数）、`fs`（读与写分开授权；写默认关）、`requires_client` 由是否含客户端能力推导
- shell / Python 脚本：**首版禁止**；需要定期跑脚本时，把脚本封装成受控 MCP 工具（实现固定、可审计）后按 MCP 工具授权；命令白名单式 shell 授权留待后续

**P2 运行时**：主动任务执行中**绝不弹交互确认**（MCP 红色确认、shell 审批、fs 确认等都不弹）。客户端 / 服务端按任务 grant 自动放行或拒绝；拒绝结果返回执行体（记录权限拒绝），由它收尾 `need_user` 发起权限申请或 `failed`。普通聊天的信任策略与任务 grant 相互独立，互不继承。

**P3 默认允许（无需逐次确认、任务可选用；仍受函数白名单限制）**

| 工具 | 允许函数 | 备注 |
|---|---|---|
| `document` | `get_document` `list_documents` `query_documents` `create_document` `update_document` `list_annotations` | `delete`、`reply_annotation` 禁 |
| `html` | `create` `list` `get` `patch` | `delete` 禁 |
| `web` | `search` `fetch` | 服务端能力，采集网上信息不需客户端授权 |
| `image` | `list_images` `search_images` | 配图查图 |
| `unified_search` / `message_search` / `get_summary` | 全部（只读） | 找历史、摘要 |
| `profile` | 查询（只读） | 画像已注入，只读 |
| `bookkeeping` | 只读查询函数 | `push_card` 禁 |
| `event` | `list` `get` `search` | 写函数（enable/disable/update/delete/合并等）禁 |
| 基础 | `datetime` `calculator` `raw_content.read` | worker 自带 |

**P4 任何情况下硬禁止（不管任务怎么配、用户怎么授权、配置是否 enable）**

- `record_memory` 及一切记忆写入（用户点开会话后的普通聊天不在此列，仍按现有主循环规则）
- `ui.ask_user`（阻塞式、无人值守不可用；用 `need_user` 代替）
- `task`（嵌套子任务）、`worker_role`、`plan`、`agent`、`reminder`、`image_gen`
- 主动任务自身的管理工具（run 内不能创建 / 修改 / 删除 / 触发任务）
- 动态 `expose_tools`（不得运行中扩展工具组）
- `document.delete` / `html.delete` / `event` 写函数 / `bookkeeping` 写函数
- `push_card`、任何直接发通知 / 发消息的入口（通知只能由 run 收尾的投递产生）
- 任意 `shell` / Python 脚本执行（首版）
- 上述之外的新工具默认不进入主动任务，必须显式评审后加入默认允许或可授权清单

**P5 权限不足的补救**：run 遇到未授权能力 → 收尾 `need_user`（写明缺什么权限、为什么需要）→ 生成权限申请投递 → 用户点开 → 在会话中确认扩展权限（更新 grant，二次确认）→ 下一次 occurrence 或仍在等待范围内的 retry 使用新 grant；全程不阻塞原 run、不在后台弹窗。

**P6 撤销**：暂停 / 删除任务即不再使用 grant；修改 grant 需重新确认。

### 5.5 投递与触达（D）

- **D1** 独立 `delivery` 持久记录，至少：`id / user_id / task_id / run_id / kind(result|question|permission) / title / body（摘要/问题） / state(pending|opened|dismissed|expired) / conversation_id（可空） / created_at / opened_at / expires_at`。与 run 生命周期解耦（run 可清理，delivery 保留到过期）。
- **D2** `done` → `kind=result`；`need_user` → `kind=question`（缺信息）或 `kind=permission`（缺权限）。`failed` / `missed` 不产生 delivery。
- **D3** 用户不在线时 run 正常完成并落 pending delivery；无系统通知；Apple 通知只可能在客户端在线时发出（不接 APNs）。App 下次运行 / 上线上报时拉取 pending。
- **D4** 客户端在线时拉取 pending（30–60s 轮询或一条 SSE 长连即可，2C2G 无压力）；成功投递必弹本机通知（受系统通知权限约束）。同一轮拉取到多条 pending（含同批补跑）合并成一条通知，不逐条轰炸。
- **D5** 点击通知（或待查看入口打开某条 delivery）：**此时才创建会话**，首条 assistant 消息为 delivery 的标题+摘要/问题（含作品引用），原子地把 `pending→opened` 并回填 `conversation_id`；重复点击 / 并发打开幂等，返回同一会话。合并通知的点击：创建一个会话，首条消息按条列出该批各摘要，相关 delivery 一起置 opened 并回填同一会话 id（具体呈现方式技术设计可调，原则是不漏、不重复建会话）。
- **D6** pending 未打开前不创建会话、会话列表不可见（避免用户绕过通知先看到半成品会话）。
- **D7** 接收方长时间未点：pending 保留 7 天，期间重开 App 可再次提示；过期置 `expired`，不再提示、不建会话。用户忽略个别通知保持 pending。
- **D8** 成功（`done`）在客户端在线时必通知；`question` / `permission` 同样通知；重试 / 失败 / missed 静默，只在 run 记录中可查。
- **D9** 通知正文 / 摘要避免放超长原始数据（只放摘要和必要的健康结论），完整内容点开后看。

### 5.6 主动追问与用户回答（Q）

- **Q1** run 发现缺用户侧信息（如咖啡、午睡、作息）：先把已采集 / 可确定的部分写入台账或草稿 → 收尾 `need_user(question, summary)` → run 结束；不等待、不阻塞。
- **Q2** 生成 `question` delivery → 用户点开创建会话：首条消息说明「已记录什么 + 还差什么问题」，会话带隐藏关联 `task_id / run_id`。
- **Q3** 用户回复走**普通主循环聊天**：系统注入该任务上下文（任务目标、已写产物、待答问题、run 关联），agent 用现有工具继续更新台账 / 补全数据。**不恢复原隐藏 worker 进程**，也不需要全局 run 状态机等待。
- **Q4** 回答必须落在持久数据里（台账文档 / 用户画像 / 其他业务记录），使：下一次任务运行能读到；用户在**任何普通会话**里补充同类信息（agent 记录后）也生效；不依赖「必须点那条通知」。
- **Q5** 同一问题不重复轰炸：未点开的 question 投递按 D7 保留 / 过期；用户点开后未回复不主动重复催问（首版）。

### 5.7 通用性与治理（G）

- **G1** 周报 / 月报 = 周期任务 + 指令（读台账 / MCP 数据 → 写报告文档 → done summary 通知）。
- **G2** 任务超时沿用 worker 超时 / 有界预算；单任务并发 1；全局并发与补跑 QPS 有上限；保证 2C2G 单用户场景无压力。
- **G3** 日期与「昨晚」等相对口径一律按任务时区 / 用户时区计算，不用服务器 UTC 日界（任务 `timezone` 缺省用 `proactive.default_timezone`，默认 `Asia/Shanghai`）。
- **G4** 日志与投递不泄漏凭据；权限拒绝、失败都有记录且不静默。

## 6. 用户故事

- **US-01 创建每日睡眠任务**：用户说「每天 9 点拉昨晚睡眠，记到睡眠台账，每周日晚上汇总一次」。助手依次调创建工具，弹两个确认条（每日采集、每周汇总），展示时间 / 行为 / 权限（mi-fitness 的 `sync_recent` 与查询工具、写《睡眠台账》文档、写周报灵阅）/ 未来 3 次触发，用户点同意后生效。
  - 验收：确认前不落库、不跑；同意后列表可见；拒绝 / 超时则不存在任务。
- **US-02 正常采集成功**：09:00 客户端在线，run 调 MCP 拉取（必要时 `sync_recent`）→ 写台账当日节 → `done(summary, artifacts)` → delivery `pending` → 通知 → 点通知创建会话，首条是昨晚睡眠摘要 + 台账链接。
  - 验收：通知前会话列表无该会话；台账只新增/更新当日节；通知正文有摘要。
- **US-03 数据还没上传 → 退避重试**：09:00 云端没有昨晚睡眠 → 执行体不写台账，收尾 `retry(delay=45min)` → 09:45 重试成功 → 只发一次完成通知。
  - 验收：重试期间无通知、无 delivery；台账只写一次。
- **US-04 重试耗尽 / 失败**：到截止时间仍无数据 → run 标 failed；无通知、无 delivery；用户在聊天里问「任务怎么样」可由 run 记录答复。
  - 验收：不弹通知；run 有错误记录。
- **US-05 Mac 离线，上线补跑**：09:00 Mac 没开 → 任务挂起 `pending_client`；10:30 打开客户端 → 低 QPS 串行补跑 → 合并一条通知；点击打开汇总会话。
  - 验收：不并发、不重复；>24h 才开机则标 missed 不补。
- **US-06 每周汇总**：周日 20:00 执行，读本周台账或 MCP 数据，产出周报文档 → 通知。
- **US-07 主动追问（咖啡）**：周报发现本周咖啡记录缺失 → 已把其余数据算完落盘 → `need_user(question="本周有几天喝了咖啡？大概几杯？", summary="周报已生成，仅缺咖啡；其他指标正常")` → 通知点开新会话 → 用户答「周三、周五各一杯」→ 普通聊天更新台账/周报。
- **US-08 在普通聊天里补信息**：用户在其他会话随口说「今天喝了一杯拿铁」→ 主 agent 写入持久记录 → 下一次主动任务自动用上，不需要回头找原追问。
- **US-09 权限不足**：任务运行需要新增一个 MCP 工具 → 拒绝并 `need_user` 权限申请 → 通知 → 点开会话，用户确认扩展权限 → 下次触发自动使用新权限。
- **US-10 硬禁止越界**：模型尝试 `record_memory` / 删文档 / `ui.ask_user` / 嵌套 `task` → 执行层拒绝并记录；不会写入记忆、不会删除、不会卡住等用户。
- **US-11 通知点击与幂等**：同一通知点两次只创建一个会话并打开同一条；已过期 / 已 dismissed 的通知不再打开会话。
- **US-12 管理任务（全由 agent 工具操作）**：用户说「把每日睡眠任务改到 10 点」→ agent 调更新工具，重确认调度后生效；「暂停」→ 不再触发；「删除」→ 未来 occurrence 不生成；「最近跑得怎么样」→ agent 用任务详情 / run 历史工具回答；「现在先跑一次」→ `run_now` 走同一 run 管线。
- **US-13 任务总览（API；列表 UI 推迟）**：首版只保证 `GET /api/proactive/overview` 返回任务名、状态、下一次触发、最近结果 / 失败、待查看投递数（以及 pending run/delivery 的客户端接口）；右侧栏只读列表 UI 留待后续迭代。

## 7. 用例清单（验收用）

| 用例 | 前置 / 操作 | 期望 | 覆盖 |
|---|---|---|---|
| UC-01 | 创建时确认条未点 / 超时 | 服务端不落库；到点不触发；无 run、无 delivery | T2 |
| UC-02 | 用户在确认条点拒绝 | 工具返回 denied；无任务；无调度 | T2 |
| UC-03 | 同一 occurrence 多次 tick / 重启 | 只生成一条 run；只尝试按状态推进 | S1 |
| UC-04 | 两个任务同时到期 | 各自独立调度；同任务不并发；全局并发受上限 | S2, G2 |
| UC-05 | 服务停机 3h 后恢复，错过 1 次 daily | 24h 内补跑一次；scheduled_for 保留原计划时间 | S3 |
| UC-06 | 错过 >24h（如 2 天没开机） | 标 missed，不补跑，不通知 | S3, S4 |
| UC-07 | Mac 离线时到点、30min 后上线 | pending_client → 上线拉取执行；attempt 从 1 开始；低 QPS | S4 |
| UC-08 | 缺数据，执行体 `retry` 2 次后成功 | 中间静默；成功只产生 1 条投递；台账只有 1 个当日节 | E3, E4, E7 |
| UC-09 | 重试达到 max attempts 或 deadline | 后续不再尝试；run failed；无通知 / 无 delivery | E3, D8 |
| UC-10 | 写完台账后 worker 崩溃 | 不自动重试；run failed；已有内容不丢 | E4 |
| UC-11 | `done` 缺 summary 或声明必需 artifact 但没有 | 按失败处理，不产生成功投递 | E3 |
| UC-12 | 执行体调 `record_memory` / `document.delete` / `ui.ask_user` / `task` | 执行层拒绝并记录；无副作用 | P4 |
| UC-13 | 执行体调未授权 MCP 工具 / 未授权客户端工具 | 拒绝（不弹窗）；可按 P5 收尾 need_user | P2, P5 |
| UC-14 | 离线完成 2 条、上线 | 2 条 pending；合并一条通知；点击后一个汇总会话列出两条摘要；两条均 opened；再次点击不重复建会话 | D4, D5 |
| UC-15 | 单条 delivery 离线完成，第 3 天打开 App | 弹出通知；点击创建会话并打开；delivery 填 conversation_id | D3, D5, D7 |
| UC-16 | pending 超过 7 天 | 标 expired；不再提示；打开请求返回过期不给创建会话 | D7 |
| UC-17 | 同一 delivery 并发 open 两次 | 只创建一个会话；两次返回同一 id | D5 |
| UC-18 | `need_user` 问题投递，点击并回复 | 创建带任务/run 关联的会话；回复由普通聊天处理并更新台账；不出现隐藏 worker 恢复调用 | Q1–Q3 |
| UC-19 | 用户在其他普通会话补充咖啡信息 | 信息落持久记录；下一次周报任务读取到 | Q4 |
| UC-20 | 修改任务时间 / 权限 | 重新确认；确认前后续 occurrence 按新值；未确认不生效 | T3 |
| UC-21 | 暂停 / 删除任务 | 暂停不再生成新 run；删除后未来不触发；已有 pending delivery 保留到期 | T3 |
| UC-22 | 通知 / 摘要隐私 | 通知正文只有标题 + 摘要，不含大段原始样本 / 凭据 | D9, G4 |
| UC-23 | agent 用列表 / 详情 / 历史工具查询 | 返回计划、下一次、最近结果、权限清单、run 历史，足以不靠 UI 排障 | T3, T6 |
| UC-24 | `GET /api/proactive/overview`（侧栏 UI 首版不做） | 返回任务状态 / 下一次 / 最近结果 / 待查看数等字段齐全；无写操作接口 | T7 |
| UC-25 | 创建 `* * * * *` 或 24h 内触发 >96 次的 cron | 校验拒绝，agent 收到可读原因并让用户改频率；确认条回显摘要 + 未来 3 次时间 | T4 |
| UC-26 | 一次性任务 run 进入终态 | task 置 `completed`，无下一次触发；不再生成新 run | T5 |

## 8. 实现期风险与后续项

技术设计已定稿（[`tech-design.md`](tech-design.md)，Part 1–5）；需求阶段的 9 个待解项均已落方案。实现期重点验证：

1. **客户端执行通道**（Part 4b）：POST-SSE execute ↔ Swift 客户端；先做探针验证 claim/流/工具回传/断流保险，再铺业务
2. **服务端工具确认握手**（Part 4a）：`tool_confirm` 走现有 TurnStream 帧/续传 + `/api/chat/tool-confirm`；先做探针；无 `supports_tool_confirm` 的客户端写操作立即 denied
3. **真实 LLM 收尾遵循**：`proactive_finish` + 强制收尾轮（`max_iterations`、非法参数/混用边界）的真实 provider 行为，开工先跑第 3 个探针
4. **MySQL/SQLite 双驱动**：唯一索引 `(task_id, occurrence_key)`、`OnConflict DoNothing`、条件 UPDATE claim、delivery open 事务幂等
5. **隐私与隔离**：通知正文摘要级、不落健康数值/凭据日志；隐藏 worker 会话对用户侧不可见不可达（404）
6. **后续项（本版不做）**：右侧栏只读列表 UI（T7，仅留 overview API）、固定任务线程、命令白名单 shell、iOS APNs

## AGENTS.md 影响

> 功能 worktree 不直接改根 AGENTS.md，留给 release 对账；以下为本功能需要回填的条目（`python3 scripts/check-agents-md.py` 检查项）。

- **目录结构**：新增 `server/internal/proactive/`（Cron 解析 + 下一次触发计算）。
- **配置**：顶层新增 `proactive` 配置段（`server/conf/config.yaml`；`server/internal/config/config.go` `ProactiveConfig`，默认值/校验/merge 覆盖）。
- **数据模型**：新增 `ProactiveTask` / `ProactiveRun` / `ProactiveDelivery` 三表（`proactive_tasks` / `proactive_runs` / `proactive_deliveries`）；`Conversation.Hidden bool`；`ConversationExtra.ProactiveContext`。
- **Tool 表**：新增 `proactive`（主循环管理工具，11 函数：capabilities/list_tasks/get_task/list_runs/get_run/create_task/update_task/delete_task/pause_task/resume_task/run_now）与隐藏工具 `proactive_finish`（仅主动 worker 注入）。
- **路由 / SSE**：新增 `/api/proactive/overview`、`/api/proactive/pending-run`、`/api/proactive/pending-deliveries`、`/api/proactive/runs/:id/execute`（POST SSE）、`/api/proactive/deliveries/open`、`/api/chat/tool-confirm`；`/api/chat` 可选 `mcp_catalog` / `supports_tool_confirm`；SSE 新增转发 `tool_confirm`。不升 `APIVersion`。
- **客户端**：新增 `Shared/Services/ProactiveCore.swift`、`ProactiveChatBody.swift`、`ProactiveClientService.swift`、`ClientToolExecutor.swift`；`Package.swift` 新增 `ProactiveCore` / `ProactiveCoreTests`（`ProactiveChatBody.swift` 加入 `ChatWireCore`）；`ChatViewModel` / `ChatView` / `ContentView` / `AppDelegates` / `NotificationManager` / `SSEClient` / `MCPManager` / `APIClient` 接线服务端确认条、通知点击懒会话与客户端轮询；`XHTestBridge` 新增 `simulate_tool_confirm`；uitest 新增 `test_proactive.py`（intrusive）。
- **依赖**：`server/go.mod` 新增 `github.com/robfig/cron/v3`（仅 parser/Next 调度计算）。`server/conf/config.yaml`、`docs/design/proactive/` 新增设计文档。
- **行为变化**：隐藏 worker 会话对用户侧统一 404，`message_search` 排除子会话/隐藏消息；`/api/chat` 新增可选协商字段；后台调度器受 `server.disable_background_tasks` 门控。
