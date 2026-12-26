# 主动发现（proactive reflection）— 测试计划

> 2026-12-26 · 对应 [`design.md`](design.md) / [`tech-design.md`](tech-design.md) · 状态：方案已评审（PASS，尚未实现）
> 验收：`make ci` 绿（总覆盖 ≥ `COVER_MIN`，改动核心逻辑单测 ≥90%）、`swift test` 绿、macOS/iOS `swiftc -typecheck` 绿、真机手测通过；新测试随实现同提交。

## 1. 测试分层与开工探针

| 层 | 位置 / 方式 | 命令 |
|---|---|---|
| Go 单测 | `server/internal/{service,agent,tool,controller,config}/reflection*_test.go` / `proactive*_test.go` | `cd server && go test ./internal/...`；收官 `make ci`（固定 TZ=UTC） |
| 双驱动 DB | repo/策略/finalize 用例分别 SQLite（默认）与 MySQL（`testutil.OpenL4MySQL`，原有白名单库守卫） | 同上；MySQL 用例可被跳过（未设 `XHAN_MYSQL_TEST_DSN`） |
| Swift 纯逻辑 | `ProactiveReflectionTracker` / config / eligible 响应解码镜像 `ProactiveCore` SwiftPM target | `cd client/xHelper && swift test` |
| Swift 编译 | macOS 26.3 / iOS 26.0、`-default-isolation MainActor`、`-D DEBUG`、macOS 带桥接头 | 按 AGENTS.md 客户端约定执行 |
| 真机 / UI | Mac app 构建 + 设置开关/活跃阈值调小后实测；`uitestd` 选例仅当触及 UI 自动化面 | 人工 + `uitestd submit --worktree . --only …`（不默认全量） |

**开工前 3 条探针**（探针不过不铺实现）：

1. **Mac 活跃采集探针**：真机确认 `CGEventSource.secondsSinceLastEventType(.combinedSessionState, .anyInput)`、锁屏/解锁、睡眠/唤醒通知在本项目 macOS 26.3 环境可稳定拿到；采样失败时按不活跃处理。
2. **Reflection fake-LLM 探针**：用现有 fake client/脚本化响应跑通 `run.Trigger=reflection` → 顶层 MiniReAct → `proactive_finish`（done/need_user/silent）→ `FinalizeRun`；确认强制收尾轮、未调用 finish 失败、silent 不落 delivery。
3. **单层 research 探针**：脚本化父 worker 调 `research.run` → 子循环固定服务端工具面（web+unified_search）→ 返回 `<worker_result>`；确认深度 1（子工具面无 research/task/写/客户端）、最多 2 次、隐藏子会话不出现在用户 API；**真实 LLM 小样本探针（非阻塞自动测试）**：给定“旧记忆+旧投递”是否敢 silent/是否只在有新来源时 done，用于人工判断提示词质量。

夹具：可注入时钟（repo/handler/runner `now`，不 sleep 真时钟）；fake/脚本化 LLM（不联网）；fake client tools；`logtest.Capture` 断言哨兵不泄漏；SQLite 临时 DB；MySQL 复用 `OpenL4MySQL`。**断言口径**：钉 DB 状态/行数、HTTP 码/body、SSE 事件、LLM 调用次数/工具定义集合、错误分支；禁止只测 200/不 panic。

## 2. 服务端用例

### 2.1 配置（CFG）

| ID | 场景 | 期望 |
|---|---|---|
| CFG-R01 | 默认 `proactive.reflection` 全部字段（默认值见 tech §3） | 加载后值与文档一致；`max_deliveries_per_day ≤ max_evaluations_per_day` |
| CFG-R02 | 边界/非法：active=0/负数/超 240、idle 30/1800 外、min_interval 0/1440 外、每日超 24、soft>hard、hard>90、timeout/iterations 边界、0 值填默认 | 合法通过；非法启动失败且错误可读；yaml 合并覆盖生效 |
| CFG-R03 | env 覆盖/load 顺序与现有 config 测试一致 | `APP_ENV` 覆盖合并正确；不新增敏感项 |

### 2.2 数据模型 / 迁移（DB-R）

| ID | 场景 | 期望 |
|---|---|---|
| DB-R01 | AutoMigrate 新列/索引（SQLite + MySQL，重复跑） | `origin` 默认 `user`、`trigger_kind` 默认 `schedule`；`system_key` 唯一 nullable；`ref_key` + `(user_id, ref_key)` 唯一 nullable；`(user_id, created_at)` 索引存在；旧行不丢 |
| DB-R02 | 多用户各有 1 条 reflection 隐藏任务；普通任务 `system_key=NULL` 多条 | 唯一索引允许多个 NULL；同 usersystem_key 重复插入冲突；按 `system_key` 查/锁准确 |
| DB-R03 | 同一事件并发/重复写 `ref_key=follow_up:<event>` 两次 | 唯一约束拒绝第二条；不同事件/不同用户各自允许 |

### 2.3 开关与隐藏任务（OPT）

| ID | 场景 | 期望 |
|---|---|---|
| OPT-01 | `GET /api/proactive/reflection` 未开启/未登录/登录 | 未登录 401；未开启 `{enabled:false, active_seconds, idle_reset_seconds}`；不泄露任务内部字段 |
| OPT-02 | `PUT {enabled:true}` 首次：创建隐藏任务；重复 enable 幂等 | 仅 1 行 reflection 任务：name=主动发现、origin=reflection、trigger_kind=client_active、status=active、grant=只读预设、confirmed_at 非空、system_key 唯一；不产生 run |
| OPT-03 | `PUT {enabled:false}`：任务 paused；取消 pending/pending_client reflection run；pending 未打开 reflection delivery → dismissed；opened/失败/用户自建投递与任务不受影响 | 状态精确；再次 enable 激活同一任务不新建、历史投递保留；幂等 disable |
| OPT-04 | 禁用时有 running reflection：不打断，但收尾成功路径被降级 silent、无新 delivery；已有已打开会话不删 | run 最终 silent；无通知；日志状态正确 |
| OPT-05 | 参数非法：未知字段/非 bool/空 body/超大 body/错误 method | 400/405 由现有 Gin；`view.JSONError` 安全中文；日志只记安全信息；不改变任务 |
| OPT-06 | 非法 JSON / DB 注入失败 | 400 / 500 并记录日志（logtest 捕获）；无部分写入/无任务半创建 |
| OPT-07 | `proactive` 工具/overview 隐藏：list_tasks/get_task/update/delete/pause/resume/run_now/list_runs/get_run 传 reflection task_id/run_id；overview 计数；list_tasks(deleted) | 一律等同不存在/404/可读错误；不修改隐藏任务/run；overview 不列 reflection；用户自建任务行为不变 |
| OPT-08 | 首次 `PUT {enabled:true}` 并发（goroutine + barrier，SQLite/MySQL）：两个请求都查无任务 | 唯一键冲突被捕获并重查；两请求均 200 且返回同一任务；DB 仅 1 行隐藏任务；不返回 500/不半创建 |
| OPT-09 | 禁用与 finalize/claim/断流并发：run 正在收尾（done/need_user）或客户端 claim/断流重排同时 `PUT {enabled:false}`（task→run 统一锁序，MySQL + SQLite barrier 重复） | 最终无新 pending delivery/待通知（finalize 被降级 silent）；禁用前已存在且未打开的 reflection pending delivery 变 dismissed、已打开保留；无 AB-BA 死锁/500/半状态；重复多次稳定 |

### 2.4 触发策略（TRG）

| ID | 场景 | 期望 |
|---|---|---|
| TRG-R01 | opt-in 开启、无活跃 run、距上次 ≥ interval、当日 < 2 → eligible | 200 accepted=true；创建 1 条 run：trigger=reflection、state=pending_client、requires_client=true、max_attempts=1、attempt_count=0、scheduled_for=now、next_attempt_at=now、occurrence_key 唯一、快照含 origin=reflection |
| TRG-R02 | 未开启 / 任务不存在 / paused → eligible | 200 `{accepted:false, reason:"disabled"}`；不建 run |
| TRG-R03 | 已有 pending_client / running reflection run → eligible | reason=busy；不建第二条；并发两次 eligible 只 1 成功（goroutine + barrier，SQLite+MySQL） |
| TRG-R04 | 距上次 reflection run < min_interval；恰等边界；不同状态（silent/failed/cancelled 也计入冷却） | 拒绝 cooldown；`next_eligible_at` = 上次 created_at + interval；边界 now==eligible 允许 |
| TRG-R05 | 当日已达 max_evaluations_per_day（含 silent/failed）；恰边界；跨任务时区日界（如 UTC 16:00 = 上海次日 0 点） | 拒绝 daily_limit + next_eligible_at=次日 0 点；边界按 `[dayStart, dayEnd)` 半开；UTC 跨日测试精确 |
| TRG-R06 | 客户端跨用户/伪造 user_id/伪造 active_seconds（body 多余字段） | 只认 auth user；多余字段拒绝或忽略（不可影响策略）；不信任客户端时间/秒数 |
| TRG-R07 | 服务端时钟注入：eligible 的 `now` 来自 handler/repo 时钟 | 测试无真实等待；不同时区一致性 |
| TRG-R08 | 请求体非法（非 JSON / 超大） | 400 安全文案；无 run；日志一次 |
| TRG-R09 | 禁用时并发 eligible | 锁任务行后 disabled；不产生 run |

### 2.5 Reflection 执行与收尾（RFL）

| ID | 场景 | 期望 |
|---|---|---|
| RFL-01 | reflection run 认领执行：客户端 poll pending-run 返回 run；execute 携带浏览器只读 client_tools → claim → worker | 复用现有 claim；attempt=1；hello 含 origin=reflection；缺 browser 只读函数 / 缺 client_tools → 400 不 claim 保持 pending_client |
| RFL-02 | `proactive_finish(done)` 正常带 title/summary/sources(1..5) | run done；delivery kind=result、title=title 或默认、body 含 summary+来源列表；无写副作用；TTL=7d |
| RFL-03 | done 缺 sources / sources 空或非法 URL（ftp/file/相对/超长）/ 全重复后为空 / summary 空白 | 按 silent 收尾（无 delivery、无通知）、日志 reason code；普通任务不受影响 |
| RFL-04 | `proactive_finish(need_user, kind="info")` 带合法近期事件 | run need_user；delivery kind=question，title/question/body 正确；ref_key=`follow_up:<eventID>`；进入现有 pending/通知/懒创建会话 |
| RFL-05 | reflection `need_user(kind="permission")` / 缺 follow_up / 缺 event_id / 空 question / 空 summary | 拒绝并按 silent 结束；无 delivery |
| RFL-06 | follow-up 时效：事件活跃 ≤7d 普通允许；8..30d importance=normal 拒绝、high+reason 允许；>30d 即使 high 也拒绝；恰 7d/30d 边界 | 允许/拒绝精确；拒绝无 delivery（silent）；日志 reason（too_old/too_old_need_high/missing_importance_reason） |
| RFL-07 | follow-up 归属/状态：事件不存在/他人事件/is_deleted=true/无记忆用 Event 时间/事件无活动时间退 UpdatedAt | 拒绝（event_not_found/too_old）不泄露事件存在；不投递 |
| RFL-08 | 同一事件追问一次后再次（任意 delivery 状态 pending/opened/dismissed/expired）；并发提交两次（唯一索引）；finalize 时 `(user_id, ref_key)` 已存在/插入冲突 | 第二次降级 silent；仅 1 条 delivery；检查 RowsAffected/唯一冲突并在同一事务把 run 置 silent（不依赖 `OnConflict(run_id)` 吞错）；run 与 delivery 一致，无 500/死锁；SQLite 与 MySQL 均验证 |
| RFL-09 | follow-up 语义绑定为已接受风险：测试只验证代码门槛（事件归属/时间/未问过/字段）；prompt/fixture 断言含“问题须引用事件名/事件内容、importance_reason 须引用用户事实”；真实模型样本由人工观察“已闭环仍追问/问无关问题”，不声称代码语义审计 | 文档/风险说明与 prompt 文本断言；人工样本结果记录 |
| RFL-10 | `proactive_finish(silent)`：普通/带 summary；无 delivery、无通知、无会话；run state=silent、summary 存原因、error 空；计入当日 eval/cooldown | 精确落库 |
| RFL-11 | reflection `retry` / `failed` / 未知 outcome / 未调用 finish / 纯文本结束 / 混调 finish+其它工具 | retry → 拒绝/ silent 无 retry 无 delivery；failed → failed 无 delivery；未调用/强制收尾轮失败 → failed 无 delivery；无自动新 attempt |
| RFL-12 | 强制收尾轮：普通轮数耗尽/未 finish → 只挂 reflection finish 定义、只允许一次 finish；调用成功则可投递；调用非法/未调用 → failed 无 delivery；总 LLM 调用 ≤ max_iterations | 与现有 FIN 口径一致；无额外重试 |
| RFL-13 | 运行中禁用（paused）/当日投递达上限：FinalizeRun 门强制 silent 无 delivery；已 opened 不受影响 | 锁内一致；无孤儿 delivery；状态精确 |
| RFL-14 | 断流/超时/panic/finalize 重复调用：reflection MaxAttempts=1 → failed 无 delivery；不 requeue 成 pending_client；日志一次 | 无重试循环；不产生投递 |
| RFL-15 | 普通 active run 行为不回归：silent/reflection 字段不影响普通任务 finish（普通任务传 silent 拒绝）；普通任务仍 4 outcomes/retry | 既有 proactive 测试全绿；新增 guard 测试 |
| RFL-16 | 工具 gate：reflection worker 调未授权工具（写文档/记账/record_memory/fs/shell/task/MCP/ui/未给浏览器函数/agent_browser_list_tabs） | 定义不下发；执行层拒绝并记录 refusal；无副作用 |
| RFL-17 | 强制轮/finish 字段普通 vs reflection 两套 schema 字节：普通不含 silent/sources/follow_up；reflection 含且不含 retry | 集合精确断言；`ValidateAll` 通过 |
| RFL-18 | 旧客户端/能力协商：`GET pending-run` 不带 `reflection_v1` capability 时只返回 origin=user 的 run；带 capability 返回 reflection run；`POST runs/:id/execute` 对 reflection run 缺 capability → 400/409 且不 claim（attempt/state/deadline 不动）；带 capability 正常 claim，hello 含 `origin=reflection` | 旧客户端永远拿不到/认领不了 reflection run；新客户端正常；owner override=`reflection:<runID>`；补客户端 capability 发送断言 |
| RFL-19 | `ExecuteRun` 超时接线：注入 `proactive.reflection.run_timeout_seconds` 与 `proactive.run_timeout_seconds` 不同值，检查 reflection attempt context/prompt 使用反射值，普通任务仍用全局值 | 超时上下文/prompt 秒数一致；RFL-14 覆盖到期终态；普通任务不变 |

### 2.6 隐藏任务/子 agent 与工具（TOL）

| ID | 场景 | 期望 |
|---|---|---|
| TOL-R01 | `proactive_history.list_deliveries`：默认 30 天、from/to 边界、state 过滤、keyword（title/body）、limit 1..50、offset 分页、无数据、非法参数（未知字段/负数/过大/时间倒置） | 返回本人投递，排序 `created_at DESC,id DESC`，分页无重无漏；total/has_more 正确；非法可读错误；不查全表（按索引/SQL 断言） |
| TOL-R02 | `proactive_history` 用户隔离 / get_delivery 他人/不存在 / 空 id | 只返回 auth 用户；他人不泄露（统一“不存在”）；不显示其他用户数据 |
| TOL-R03 | 历史包含 reflection pending/expired 投递；过期后 30 天内仍可查（若行未被清理）；开/关/删任务不删除历史 | 查询语义一致；`ref_key` 可见用于去重 |
| TOL-R04 | `proactive_history` 注册/Catalog/ReadOnly/HideTool：主循环与普通 worker 目录不含；**`ReadOnlyToolDefinitions`/`VisibleToolNames`/annotation_reply 等所有目录不含**（显式 `reg.HideTool`）；reflection 顶层含；全函数只读；调用不产生写/日志泄漏 | ValidateAll 通过；目录集合断言覆盖 HideTool（含 annotation_reply 可见工具集）；readonly 定义不含隐藏工具 |
| TOL-R05 | `research.run` 参数校验：空 objective/超长/must_return 超条数/未知字段/传 role/tools/task_id/client | 可读错误；不创建子会话/不增计数 |
| TOL-R06 | 正常派发：最多 2 次成功；第 3 次拒绝；两个并发调用只启动 ≤2；max_research_subagents=0/1/2 边界；run-scoped 计数不跨 run 泄漏 | 计数精确；子会话仅成功调用创建；失败不超限 |
| TOL-R07 | 子 agent 工具面/执行层双保险：只有 datetime/calculator/raw_content/web(search,fetch)/unified_search(semantic_search,keyword_search)；无 research/task/finish/history/browser/fs/MCP/shell/write/expose_tools；**模型幻觉调用 `document__create_document` / `task__run` / `research__run` / `shell__run` 等 registry 工具（不在 defs）** | defs 集合精确；MiniReAct 执行层通过 `SubAgentExt.AllowedTools`/ToolGate 拒绝并返回 permission_denied，无任何副作用/无子会话递归；depth=1 |
| TOL-R08 | 子 agent 隐藏与会话隔离：对话 `Hidden=true`、消息 `IsSubAgent=true`；用户会话列表/归档/搜索/消息查询/按 id 访问（含 owner）/`/api/chat`/reminder 等一律 404/排除；admin 排障可查 | 复用现有 SEC 隐藏边界断言；用户无法感知子 agent 会话 |
| TOL-R09 | 子 agent 预算：超时/轮数耗尽/panic/模型错/返回超长 → 返回 failed/截断 envelope；父 worker 继续且可 silent；无自动重试；子会话保留可排障 | 不崩、不投递、日志一次；父 finish 可正常 |
| TOL-R10 | 浏览器只读 grant：reflection grant/client_tools 集合只含白名单；`agent_browser_list_tabs`/click/fill/type/download 等未授权；主循环/普通主动任务 grant 不被放宽 | 集合断言；客户端 executor 也拒绝 |
| TOL-R11 | 浏览器 owner/background 强约束（`BrowserToolProvider` 全已授权函数）：reflection 执行 hello origin=reflection；read/snapshot/get_text/get_url/get_title/scroll/wait/close_tab/open/close 对显式用户 tabId 或其他 owner 一律拒绝；无 tabId 只回退本 run 自己的 agent 后台 tab（无则报错），绝不回退用户/激活页；`agent_browser_open(background=false)` 被拒绝；流结束按 hello.origin 得到的实际 owner 清理本 run 标签（旧客户端无 reflection capability 拿不到 run）。`get_value` 不在授权集合，若被调按未授权拒绝 | 服务端参数校验 + 客户端可自动化的 owner 策略单测；BrowserToolProvider 实际行为走真机手测（SwiftPM 外文件，交付注明自动化边界）；无用户 tab 被读/关 |
| TOL-R12 | `research`/`proactive_history` 注册时机与 `ValidateAll`：普通任务 grant 申请这些工具/函数被拒（不在 P3 默认允许）；`ProactivePolicy` 分类测试覆盖新工具函数；隐藏工具 `HideTool` 生效（目录/只读定义不含） | 校验通过；用户 grant 不可授权；启动不 panic |
| TOL-R13 | 登录墙/验证码不打扰：reflection owner 的后台页命中 wallReason | 不 promoteAgentTab、不开右栏、不发系统通知、不等待用户；返回工具错误让模型换源；普通聊天/主循环浏览器行为不回归（仍按原逻辑升栏提示） |

### 2.7 投递 / 通知 / 懒会话回归（DLV-R）

| ID | 场景 | 期望 |
|---|---|---|
| DLV-R01 | reflection done/need_user 投递 → pending-deliveries 返回 item（task_name 主动发现、title 有意义）→ 客户端通知合并；不提前建会话（D8 仍成立） | 复用现有断言；无泄露 prompt/instruction |
| DLV-R02 | 点击/打开 reflection delivery：open 懒创建会话，首条消息=body（含来源链接）、ProactiveContext 注入、conversation_id 回填、opened 并发幂等；**按 run 快照 origin=reflection 识别**（不按 TaskName）；单条 reflection 会话标题使用 delivery.Title（≤200，不是 `主动发现 · 日期` 旧逻辑）；多条合并 reflection 分节用各自 title；**普通任务即使命名为「主动发现」仍走原 `TaskName · 日期` 逻辑** | 复用现有 DLV 用例扩展断言会话标题/正文/来源/上下文；同名普通任务回归用例；普通任务标题行为不回归 |
| DLV-R03 | reflection delivery 7 天过期（TTL 精确边界）；过期后不可 open、不能通过通知新建；`proactive_history` 仍可 30 天内查询 | 复用现有过期边界；历史工具语义一致 |
| DLV-R04 | 禁用时 pending 未打开 reflection delivery dismissed；已打开不改变；不影响用户任务 delivery | 状态精确；poll 不返回 dismissed；打开返回 404/409 按现有 |
| DLV-R05 | 多任务合并/通知/隐私：reflection 与用户任务 pending 同时存在 | 通知合并、打开会话按现有；正文无凭据/日志哨兵 |

### 2.8 日志/隐私/隔离（SEC-R）

| ID | 场景 | 期望 |
|---|---|---|
| SEC-R01 | 注入哨兵（密钥样字符串、用户正文、网页正文、URL query）到事件/记忆/历史/网页/finish 参数/错误 | 日志/HTTP 错误/推送/SSE hello 不含哨兵正文；只含 id/状态/count/错误码/耗时；错误只打一次（logtest） |
| SEC-R02 | 跨用户全端点：GET/PUT reflection、eligible、execute、pending-deliveries/open、proactive_history、research 隐藏任务/run | 全部按 auth user 隔离；越权 404/空，不泄露存在性；不能触发/打开他人 run/delivery |
| SEC-R03 | 隐藏任务/run 在用户侧所有接口：proactive tool/overview/GET runs?、conversations hidden、message search；子 agent conv 同上 | 一律不可见/404（与既有隐藏会话口径一致） |
| SEC-R04 | API 兼容：新端点缺/错/过旧/过新 X-API-Version；旧客户端忽略新字段；不升 APIVersion；Cookie Origin 校验 | 与既有契约一致：缺头按 1、非法 400、过旧/过新 426；旧客户端不崩 |

## 3. 客户端（Swift）用例

| ID | 场景 | 期望 |
|---|---|---|
| SW-R01 | `ProactiveReflectionTracker` 累加/阈值：enabled、active 连续采样达到 1800s 返回 true 一次后清零；不足/disabled 不报 | 纯逻辑确定性（注入时间）；边界 1800s 精确；不会每 tick 重复上报 |
| SW-R02 | idle 重置：单次 idle > reset 清零；短暂 idle ≤ reset 连续；锁屏/睡眠 isSystemActive=false 清零；恢复重新从 0 累计 | 精确状态转换；不把睡眠前时长算入 |
| SW-R03 | `nextEligibleAt` 与响应：cooldown/daily_limit/disabled/busy 更新 enabled/next；accepted 后等待间隔；网络错误策略（不清空配置/下轮重试/不崩溃）；401 停止 service | 状态测试 + ProactiveErrorPolicy 集成断言 |
| SW-R04 | API 编解码：GET/PUT config、eligible response 字段缺失/null/未知字段兼容；**`next_eligible_at` 为 RFC3339 `String?`（非 `Date?`），经 ISO8601 解析**，null/缺失/带/不带小数秒都测；`APIClient` 走 APIRequest + version 头/capabilities 头 | 默认 JSONDecoder 解码不失败；解析得到正确 Date；缺字段容错；测试覆盖 cooldown/daily_limit 响应 |
| SW-R05 | Reflection owner 策略可自动化部分：`ProactiveClientService` 根据 hello.origin 计算 owner 前缀（reflection/proactive）并传给清理；grant 外函数拒绝；open background 强制；纯逻辑 owner/tab 策略表（若抽取可 SwiftPM 测）。**实际 `BrowserToolProvider` 读取/滚动/关闭 tab 的 owner 强制与回退禁止不在 ProactiveCore SwiftPM 内** → 由真机手测/UI 集成覆盖并注明未自动化 | 纯逻辑单测通过；BrowserToolProvider 实际行为列为未自动化手测项（见 §5） |
| SW-R06 | 设置开关逻辑：加载/切换/失败回滚/未登录禁用状态；**PUT 成功后立即调用/通知 `ProactiveClientService.refreshReflectionConfig()`，tracker 立即开始/停止计时（无需重启）**；关闭立即清零；重登后状态同步 | 纯逻辑断言或测试；不闪假开启状态；可注入 service 回调断言被调用与 tracker 状态变化 |
| SW-R07 | 编译门：`swift test`；macOS/iOS `xcrun swiftc -typecheck`（真实 flags） | 全绿；新文件同步 target/Package.swift；无新 `@main`；ObservableObject import Combine |
| SW-R08 | 活跃采样独立于 executeRun：模拟 execute 流长时间运行（不返回），采样 Timer 仍按 30s 更新 tracker；恢复/时间跳变时增量按实际采样间隔封顶，不误累计；idle/锁屏仍清零 | 结构/纯逻辑测试（tracker + 独立采样调度可注入 clock）；无 tick 阻塞导致的跳跃累计 |

## 4. 自动化端到端脚本（fake LLM）

| ID | 场景 | 期望 |
|---|---|---|
| E2E-R01 | 完整 fake-LLM：opt-in → eligible → pending-run → execute SSE → worker 调 web.search/fetch → finish(done with sources) → pending delivery → open 会话 | 全链路一次成功；DB 状态/E2E 事件正确；无额外确认条/无写副作用 |
| E2E-R02 | 旧失败回归：输入上下文全是用户已知内容，fake/真实小样本模型被要求无新信息时 | 必须 silent：无 delivery/无通知；确认“只复述”路径不可投递 |
| E2E-R03 | 追问闭环：记忆事件 → worker 查历史（未问过）→ need_user info → 打开会话回复；再 eligible/reflection 同事件 | 第一次投递+ref_key；第二次被硬门/历史拒绝；用户回复后普通聊天正常 |
| E2E-R04 | research：父 worker 调 research ×2 → 子 agent 返回 facts+URL → 父 finish(done with sources) | 子会话隐藏、深度 1、工具集/计数正确；父投递含来源 |
| E2E-R05 | 失败/禁用回归：eligible 后未执行、执行中断流、执行中禁用、当天超 2 次 | 无 delivery/通知；状态不卡 running（孤儿回收）；下次按策略允许/拒绝 |

## 5. 真机手测清单（必须真人 / Mac 构建）

1. **开关与配置**：登录 Mac app → 设置页出现「主动发现」默认关；打开后服务端出现隐藏任务（仅 admin/DB 可见）；关掉立即停用、未读投递不再提示；重开正常。
2. **活跃触发**：临时调小 `client_active_minutes=1`（或调试配置）→ 解锁使用 1 分钟 → 观察 eligible 被接受；测试锁屏 30 秒/合盖/切睡眠/短暂空闲不误触发；连续活跃满后才触发；一天最多 2 次、间隔 4h（可调小验证）。
3. **真实内容门槛**：打开后跑一轮真实/受控模型 + 联网：应有外部新事实+来源链接才通知；只有旧记忆时无通知（silent）；浏览器只读后台 tab 不抢当前页/不碰用户标签；登录墙放弃。
4. **通知/懒会话**：收到通知（合并正确）→ 点击创建新会话，首条含摘要+来源链接，可直接继续聊天；未点开保留 7 天，过期不可打开；`待查看`不建会话。
5. **追问时效**：近期事件被追问一次后不再问；7–30 天普通事件不问、重要事件可问；>30 天不问；验证看起来不像“硬凑”。
6. **工具/权限边界**：检查日志/抓包无写工具/无用户 tab 读取/无 `task` 递归/无 `record_memory`；子 agent 不出现在用户会话列表/搜索/归档；隐藏任务不出现在 agent 的 `proactive.list_tasks`/get_run/list_runs。真机浏览器：reflection 后台标签读取正常、显式传用户 tabId 被拒、登录墙页面不升栏不弹系统通知；流结束后后台标签清理干净。
7. **禁用/断流/异常**：执行中断网、合盖、退出登录、禁用开关：不产生投递/不重复执行；重新开启不泄漏旧 run；服务端重启无孤儿 running；日志不出现正文/凭据。
8. **旧功能回归**：普通主动任务创建/确认/执行/投递/通知/打开会话/重试/暂停删除仍正常；proactive UI/Swift 测试无回归。

## 6. 验收矩阵与覆盖目标

- 需求逐条映射：TRG-01..07 → TRG-R* + SW-R01..04 + 手测 2；RUN-01..07/SEC → OPT/RFL/TOL-R07..09/SEC-R；TOL-01..07 → TOL-R* + SW-R05；CNT-01..07 → RFL-02..09 + TOL-R01..03 + E2E-R02/03；DLV-01..05 → RFL/DLV-R；UI-01..04 → SW-R06 + 手测 1。
- 必须测试的核心改动（建议 ≥90% 覆盖）：`CreateReflectionRunIfEligible` 分支/并发/边界、`EnsureReflectionTask/SetReflectionEnabled`、`FinalizeRun` reflection guard/ref_key/`silent`、`ValidateReflectionFollowUp`、`decideProactiveFinish` reflection 变体、`proactive_history` 查询/隔离/分页、`research` 计数/固定工具面/隐藏子会话、reflection toolset/策略 gate、handler 输入校验/错误分支。
- 纯接线（路由注册、appinit 注册、DI）可豁免单测但需集成/手测；`make ci` 总覆盖率不得低于 `COVER_MIN`。
- 未验证项必须在交付写明（如真实模型内容质量/未实跑 UI 套件/MySQL 未设 DSN 跳过等）。
