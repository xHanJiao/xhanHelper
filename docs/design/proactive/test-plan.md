# 主动任务（proactive）— 测试计划（含 UC 验收矩阵与 Corner Case）

> 2026-12-26 · 对应需求 [`design.md`](design.md) UC-01–26 · 技术设计 [`tech-design.md`](tech-design.md) Part 1–5 + §5.8
> 状态：待实现（实现时按本表补测试；量产前 `make ci` 全绿；主流程改动核心逻辑单测覆盖 ≥90%）
> 说明：§2–§4 为按模块的常规用例；§6 为 UC-01–26 逐条验收矩阵；§7 为边界 / 竞态 / 故障 / 越权 / 兼容 corner case；§8 为已拍板口径（实现唯一依据）；§9 为真机手测补充。

## 1. 测试分层与命令

**开工先跑 3 条探针**：① `POST /api/proactive/runs/:id/execute` SSE + `ClientToolBridge` 回传 + 断流保险；② `tool_confirm` 走 TurnStream 重连续传；③ 真实 LLM 的 `proactive_finish` 遵循率 + 强制收尾轮命中（真实 provider 跑脚本化任务，不是 fake LLM）。探针结果出来再铺实现。

| 层 | 位置 / 方式 | 命令 |
|---|---|---|
| Go 单测（纯逻辑 / tool / agent） | `server/internal/{tool,agent,service,controller}/proactive_*_test.go` | `cd server && go test ./internal/...`；收官 `make ci` |
| 双驱动 DB | repo/调度/claim/open 事务用例分别跑 SQLite（默认）与 MySQL（`testutil.OpenL4MySQL`，沿用 L4 白名单库守卫） | 同 L4 既有测试入口；新增用例需进白名单说明 |
| Swift 纯逻辑 | 纯策略/分组/状态文件镜像进 `client/xHelper/Package.swift` 的 SwiftPM target；`Tests/*Tests` | `cd client/xHelper && swift test` |
| Swift 编译 | 按仓库口径 `xcrun swiftc -typecheck`（macOS 26.3 / iOS 26.0、`-default-isolation MainActor`、`-D DEBUG`、桥接头） | 见 AGENTS.md「客户端约定」 |
| 真机 / 端到端 | Mac app 构建后人工 + 必要 `uitestd` 选例 | 见 §4、§9；UI 门统一走 `uitestd submit --worktree . --only …` / `--fast` |

夹具建议：fake LLM 脚本驱动 `proactive_finish` 协议；fake `ClientToolBridge` / 假客户端结果；**可注入时钟 `now func`** 用于 cron / 24h / deadline / 7d / 重试判定（不 sleep 真时钟）；MySQL 用例隔离库；日志用 `logtest.Capture` 断言哨兵串。

**断言口径**：钉 DB 行前后状态、精确 SQL 谓词结果、状态机终态、事件 payload、HTTP 状态码、LLM 调用次数、tool defs 字节集；禁止「不 panic / 返回 200」空测。

## 2. 服务端用例（按模块）

### 2.1 调度 / cron / 任务（UC-01,02,05,06,20,21,25,26）

| ID | 场景 | 期望 |
|---|---|---|
| SCH-01 | cron `0 9 * * *`，时区 Asia/Shanghai | 预览未来 3 次正确；`next_scheduled_for` 存 UTC |
| SCH-02 | 非法 cron、6 字段/秒级、描述符 `@daily` / `@every` | `cron.NewParser` 不含 Descriptor/Second，全部拒绝；显式拒 `@` 与 `TZ=`/`CRON_TZ=` 前缀；依赖在 go.mod |
| SCH-03 | `*/15 * * * *`（96 次/天）与 `*/5 * * * *`（288 次/天） | 96 允许；>96 拒绝；预览共用同一校验 |
| SCH-04 | once：过去时间 vs 未来时间 | 过去拒绝；未来物化一次后游标 nil；计划 occurrence 终态后 task → `completed` |
| SCH-05 | 物化幂等：同 `(task_id, occurrence_key)` 重复 tick / 事务重放 | 只一条 run；游标 CAS 冲突时回滚重试不重复 |
| SCH-06 | 错过 3h（≤24h）与 25h（>24h） | 前者补跑（scheduled_for 原值、state pending）；后者落 `missed`（attempt 0） |
| SCH-07 | 长停机每轮 >200 个发生点 | 每轮最多 200，下轮继续，不丢不重 |
| SCH-08 | 同 task 已有 running/pending_client 时又有到期（含 requires_client 排队） | 新 run 落 `pending` 不 claim/不晋升；按 `scheduled_for` 升序；前一个结束后调度器把最早的 requires_client `pending` 晋升 `pending_client`；排队超 24h（attempt_count==0）→ missed |
| SCH-08b | 删除任务时有 running 且其收尾为 retry | run 直接 `cancelled(task_deleted)`，不再产生可执行的 pending/pending_client；claim/晋升/客户端 execute 均拒非 active 任务 |
| SCH-09 | 两个调度器同时 claim 同一 pending | 条件 UPDATE 仅一个成功，attempt_count 只 +1 |
| SCH-10 | retry 到 max_attempts 或 deadline | 不再 claim；pending → failed；无 delivery |
| SCH-11 | 启动时 DB 有 running 孤儿 / 超时孤儿 | 统一 failed（scheduler_restarted / stale），不自动重试；pending/pending_client 保留 |
| SCH-12 | pause / resume / delete | pause 不物化不 claim、running 不打断；resume 后超窗自然 missed/failed；delete 未开始 run → cancelled、running 照常、pending delivery 保留 |
| SCH-13 | `run_now` | 仅 active；busy（running/pending_client）拒绝；manual run 多次触发各自唯一 key；不推进 next_scheduled_for |
| SCH-14 | requires_client 物化/晋升/claim | 物化 state=pending、requires_client=true；同 task 无活跃 run 时调度器晋升 pending_client；服务端 claim 永不取 requires_client；客户端 execute 在 8h（attempt=0）仍可 claim（未按 6h deadline 拒），首次 claim 写 deadline=now+6h；attempt=0 超 24h → missed |
| SCH-14b | `requires_client` 任务 finish(retry, delay=45) | 下一状态直接是 `pending_client`（不经晋升；attempt_count>0），`next_attempt_at=now+45m`；pending-run 过滤 `next_attempt_at<=now`；到点后可 claim（不再看 24h 窗） |
| SCH-14c | 24h 窗口只作用于 attempt_count==0 | attempt=0 在 25h → missed；首次 claim 在 23h、retry 后到 25h/28h（deadline 内）仍可 claim；已开始（attempt>0）超 deadline → failed |
| SCH-14d | claim/晋升 SQL 谓词与 scan 顺序 | 同 task 两条 pending + 并发 claimer：`NOT EXISTS` 守卫保证同一时刻只 claim 一条；超窗/超次（attempt>=max）/非 active 的 run 不会被 claim；scan 先过期判定后 claim；attempt_max 边界；孤儿回收只回收启动遗留或超 `timeout+grace` 且不在本进程活跃集合的 running |
| SCH-15 | delivery 过期清理 | pending 超 7 天 → expired；已 opened 不变 |
| SCH-16 | pause/resume 与已物化 run | pause 期间 pending/pending_client 不 claim；resume 后仍在 24h 内可继续；超窗 missed/failed |
| SCH-17 | 配置校验（proactive 段） | 默认值加载正确；非法值启动失败；覆盖 merge 与 SubAgentConfig 同款行为 |

### 2.2 执行 / 收尾协议（UC-08–11,18）

| ID | 场景 | 期望 |
|---|---|---|
| FIN-01 | `done` summary 空白 / 正常 | 空白 → 失败；正常 → done + artifacts 取 ToolCallLog 真实写（document/html） |
| FIN-02 | 任务声明 require_artifact 但本次无写 | failed `missing_required_artifact`，无 delivery |
| FIN-03 | `retry` delay 合法范围、超 max attempts / deadline | 合法写 next_attempt_at；超 max_attempts / 恰等 deadline→failed `retry_exhausted`；delay 越界→failed `finish_invalid`（不钳制）；无 delivery |
| FIN-04 | 本次已调用过 `document.create/update` 或 `html.create/patch` 后再 `retry` | failed `retry_after_write`，不重试 |
| FIN-05 | 只调了 `mcp.sync_recent`（非 durable write）后 `retry` | 允许 retry |
| FIN-06 | `need_user` kind=info / permission，summary/question 空 | 空 → 失败；kind 映射 delivery question / permission；permission 的 body 自动附本次可授权拒绝清单 |
| FIN-07 | `failed`、未调用 finish、非法参数、超时、ctx 取消 | failed；无 delivery；不自动重试 |
| FIN-08 | 连续/重复调用 finish；同轮混有其他 tool_call | 只认第一次且成功执行即停；一轮里含 finish+其它调用 → 本轮全部不执行、各回 tool 错误、循环继续；强制轮仍如此 → failed |
| FIN-08b | finish 与 document.create 同响应 | 两者都不执行；不出现「finish 后再写」；history 保留完整 tool 响应 |
| FIN-09 | 纯文本自然结束 / 迭代上限未调用 finish | 进入预留的强制收尾轮（只挂 `proactive_finish`）；总 LLM 轮数 ≤ max_iterations（含该轮，不额外 +1）；强制轮对空内容/乱调工具**不再追加第 2 次 LLM 调用**；成功收尾、未调用→failed `finish_not_called`、唯一调用但参数非法→failed `finish_invalid` |
| FIN-10b | retry 复用会话时历史超阈值 | 续接前同步压缩（沿用 worker 压缩阈值），`worker_conv_id` 不变；断流重排则新会话 |
| FIN-10 | 隐藏 worker 会话 | `Conversation.Hidden=true`，不出现在用户会话列表/归档/scope 扫描/`ArchiveStale`/`CountActive`/`CountTouchedSince`；**用户侧按 id 读/改/删隐藏会话一律 404**；消息 `IsSubAgent=true`；admin 子任务列表不含，但 admin 消息接口允许 `Hidden=true`，可按 `run.worker_conv_id` 查消息 |
| FIN-11 | `retry` 同 run 下次 attempt；断流保险重排 | 显式 retry 复用同一隐藏会话并追加 brief；断流重排用**新**隐藏会话，`worker_conv_id` 更新 |
| FIN-12 | trigger brief / system prompt 纯逻辑 | 含 name/instruction/schedule/scheduled_for/local_date/previous_local_date/attempt/last_retry/outputs/occurrence；边界：跨 UTC 日界但本地同日/前一日计算正确；retry 日期用原 occurrence、manual 用 claim 时刻；强制 finish 文案存在 |
| FIN-13 | worker 工具面 fail-closed | 只授权 `document` 的 4 个函数时：`web`/`image`/`html`/`document.delete_document`/`push_card`/`document.reply_annotation` 全部不在 defs；只授权 `fs` 读时 `shell`/`ui` 不在 defs；`expose_tools`/`record_memory` 永不在 defs；P3 未写入 grant 的函数不自动下发 |
| FIN-14 | 客户端工具 owner | 主动 worker 调客户端工具时 `SubAgentExt.OwnerOverride` 生效，payload owner=`proactive:<run_id>`；普通 worker 仍 `subagent:<convID>` |
| FIN-15 | attempt 超时 vs 客户端断流 | worker 自身 run_timeout 到期 → failed(`run_timeout`)，绝不退回 pending_client；只有请求 ctx 取消/SSE 写失败且无 durable write → 断流保险退回；两路 ctx 原因可区分 |
| FIN-16 | `proactive_finish` 工具注册 | 注册在 Registry 但 Catalog visible=false / Groups=[]，不出现在主循环或 worker 目录；只由主动 worker 工具集显式注入；validate 通过 |

### 2.3 权限 / grant / 硬禁（UC-12,13,20）

| ID | 场景 | 期望 |
|---|---|---|
| GRT-01 | 启动分类自检：registry 所有 worker 组函数 | 每个函数都在默认允许或硬禁之一；漏分类启动测试失败 |
| GRT-02 | grant 校验/归一 | 允许函数通过；未知/硬禁/格式错误拒绝；空函数数组/空 tools/空 client 命名空间拒绝；重复 MCP server 合并；去重排序稳定；`requires_client` 推导正确 |
| GRT-03 | 模型幻觉调用 `record_memory` / `document.delete_document` / `html.delete` / `ui.ask_user` / `task` / `expose_tools` / `shell` / `bookkeeping` 写 / `event` 写 / `push_card` | 工具定义里不存在；执行层再拒并记录；无副作用 |
| GRT-04 | MCP `call_tool` 授权 pair / 未授权 pair；元工具 | 授权 pair 放行；未授权拒绝并返回可读能力描述；**服务端分派 `client_tool_call` 前按 arguments 的 server/tool 校验并拦截未授权 pair（不产生发给客户端的帧）**；客户端第二道同样拒；元工具只读可用 |
| GRT-09 | `capabilities` 与隐藏/权限边界 | 未授权函数、硬禁函数不出现；MCP 目录含 env 泄漏检查（不含 env/密钥）；plan 模式只读函数可用、写/确认函数被拦；`can_confirm` 反映客户端能力 |
| GRT-05 | 客户端工具（Swift 单测）：函数不在 grant、MCP pair 不在 grant | 返回 `permission_denied`，不执行、不弹确认；不继承聊天 trust |
| GRT-06 | 客户端硬安全（真机/既有用例）：fs 敏感路径、browser owner 非本 run | 仍按现有拦截拒绝，不能借 grant 绕过 |
| GRT-07 | `capabilities` + `/api/chat` 携带 `mcp_catalog`；老客户端缺字段 | 目录内容正确、不透传敏感；缺 catalog 时 MCP 授权被拒并可读报错 |
| GRT-08 | update 改 grant | 传完整新 grant 并展示 diff；旧 run snapshot 不变；新 occurrence 用新 grant |

### 2.4 确认握手 / 管理工具（UC-01,02,20,21,23,25）

| ID | 场景 | 期望 |
|---|---|---|
| CNF-01 | create/update/delete 调 `ec.Confirm` | SSE `tool_confirm` 作为 TurnStream 普通帧到达；同意→落库；拒绝→denied 无写入；超时→timeout 无写入 |
| CNF-02 | 重复/并发回执；错误 user/turn | 只第一次生效；不存在/越权 404；不会二次落库 |
| CNF-03 | 确认期间 SSE 断线重连 `/api/chat/stream` | 复用 TurnStream 按 seq 重放补发 pending `tool_confirm`（无第二份缓存）；超时后回执无效 |
| CNF-04 | 后台 worker 无 Confirm 回调 / 发送失败 | worker 调管理/确认被明确拒绝（不 panic、不静默）；主循环发帧超时→denied |
| MGT-01 | `proactive` 工具函数清单与 schema | 11 个函数命名/参数/描述完整；ValidateCatalog 通过；worker 不可见 |
| MGT-02 | list_tasks/get_task/list_runs/get_run | 返回字段齐全（人话摘要、未来 3 次、pending count、run 历史分页、delivery 状态）；用户隔离；不返回 `worker_conv_id`/隐藏消息 |
| MGT-03 | create/update/delete 返回 | 校验错误可读（cron 超频/过去时间/未知权限/空数组）；成功含 id/next/confirmed_at |
| MGT-04 | pause/resume/run_now | 直接执行不走确认；run_now busy 返回可读错误；非 active 任务的 run_now/pause/resume 边界（可读错误、不改状态）；plan 模式写函数被拦才走 |
| MGT-05 | `capabilities` | 返回默认允许函数 + 客户端可授权函数 + MCP 目录（有/无 mcp_catalog）+ 基础工具 + `can_confirm` |

### 2.5 投递 / 打开会话 / 追问（UC-14–19,24）

| ID | 场景 | 期望 |
|---|---|---|
| DLV-01 | done / need_user / failed / missed / cancelled | 仅 done/need_user 产生一条 delivery（run_id 唯一）；其它无 |
| DLV-02 | pending 查询 | 仅本人 pending 且未过期（查询条件含 `expires_at > now`）；字段含 kind/title/body/task_name/run_id/expires_at |
| DLV-03 | open 单条 pending | 事务建普通会话 + 一条 assistant 消息（=body）+ Extra.ProactiveContext；delivery → opened + conversation_id + opened_at |
| DLV-04 | 同一 delivery open 两次 / 真并发 open（SQLite + MySQL，goroutine + barrier） | `SELECT ... FOR UPDATE`（/SQLite 串行写事务）先行锁；只建一个会话、只一条消息；后到返回同一 conversation_id |
| DLV-04b | open 传入重复 ids / 空数组 | 重复去重后只建一个；空数组 400 |
| DLV-05 | open 多条 pending（合并通知） | 一个会话、一条消息按任务分节列出（标题日期用各 run 快照时区）；全部 opened 同 conv；重复点击幂等 |
| DLV-06 | open 已过期 / dismissed / 他人 delivery | 410 / 404，不建会话；`expires_at<=now` 即使未清理也按过期 |
| DLV-07 | 部分已 opened 的混合 ids | 仅 pending 子集新建会话；已 opened 忽略；如全已 opened 同一 conv 则返回它；全 opened 但会话不一致 → 409 |
| DLV-08 | `<proactive_context>` 注入 | 追问会话首轮/后续轮包含任务/问题/权限上下文，不泄漏到其他会话；上下文持久在 Conversation.Extra |
| DLV-09 | 追问回复走普通聊天并落持久数据；权限申请触发 update（确认条） | 回复能更新台账；权限经确认后新 grant 生效（下个 occurrence） |
| DLV-10 | `GET /api/proactive/overview` | 返回任务/状态/下一次/最近 run/待查看数/计数；默认不含 deleted；无写接口；用户隔离 |

## 3. 客户端（Swift）用例

### 3.1 纯逻辑（SwiftPM `swift test`）

| ID | 场景 | 期望 |
|---|---|---|
| SW-01 | Grant-only 判定：函数/命名空间/MCP pair 是否允许 | 数学纯逻辑用例覆盖 allow/deny；未知 namespace 拒绝；与 Go 同一 fixture 判定一致 |
| SW-02 | 本地通知分组：0/1/N 条新 pending；已通知集合 | 0 不发；1 单条；N 合并一条（列前 3）；同 App 运行不重复；重启重新提示 |
| SW-03 | 通知正文截断与隐私 | 超长 body 截断；不含原始样本/凭据 |
| SW-04 | pending tap 去重/队列（冷启动先缓存，登录后处理） | 同 id 不重复 open；未登录先排队；仅 404/410 丢弃，网络/5xx 保留重试 |
| SW-05 | ProactiveClientService 状态机（轮询/忙/一次只跑一个 execute 流/401 停止） | 纯状态转换符合约定；401/登出停止；5xx/超时不停（下一轮重试） |
| SW-06 | 客户端通道杂项 | 断流保险与 attempt 超时区分（`run_timeout` 不退回 pending_client）；execute claim 条件/heartbeat；`GET pending-run` 过滤 next_attempt/窗口；`owner` 覆盖 |
| SW-07 | 隐藏 worker 排障接口 | admin 消息接口对 `Hidden=true`（ParentID=nil）的 `worker_conv_id` 返回消息；非管理员/越权 404 |

### 3.2 编译与真机（Mac）

| ID | 内容 |
|---|---|
| SW-10 | Mac 目标 `xcrun swiftc -typecheck` 通过（含新 `ProactiveClientService` / `ClientToolExecutor` / 通知/确认分支） |
| SW-11 | `UITESTD` 选例：确认条/通知/会话跳转如有 UI 测试面，按 diff 选 `--only` 或 `--fast`；不默认全量（已新增 `tests/xhan_helper/test_proactive.py::test_server_tool_confirm_bar_renders_and_rejects`，已通过 `uitestd --only` 实跑：用例先退出 PiP，确认条在聊天输入栏上方） |
| SW-12 | 真机手测清单见 §4 与 §9 |

## 4. 真机 / 端到端手测清单（必须真人）

1. **确认条**：聊天里让 agent 建「每日 9:00 睡眠采集 + 写《睡眠台账》」；确认条显示 cron 摘要 + 未来 3 次 + 权限清单 + 产出；点拒绝不落库；点同意生效；重连一次再确认重放正常
2. **MCP 客户端任务端到端**：已有 `mi-fitness` MCP；`run_now`（或等到点）→ 客户端 poll/claim → MCP `sync_recent`/查询 → 写台账 → done → delivery → 通知 → 点击打开新会话；确认从未弹交互确认
3. **断流保险**：合盖/杀网络在「尚未写产物」前中断 → 开盖后重新拉取并成功（attempt 计数、用新隐藏会话）；在已写文档后中断 → failed，不出现第二份台账
4. **通知与合并**：离线期间完成多条 → 上线上报一条合并通知；点击进汇总会话；App 重开 pending 再提示；通知正文无原始健康样本
5. **追问闭环**：周报任务缺咖啡信息 → 通知 → 点开会话看到「已记录…还差…」→ 回复 → 台账/周报更新；再在另一会话补信息，下次任务能读到
6. **权限申请闭环**：任务需未授权 MCP 工具 → run 收尾 need_user(permission) → 通知含缺失权限 → 用户回复「加上」→ 确认条 diff → 同意 → 下次跑成功
7. **overview API**：curl/客户端验证字段；侧栏 UI 本轮不做（不测）

## 5. 验收口径

- 对应需求 UC-01–26 全部有自动化或手测覆盖（矩阵见 §6）；缺口在交付时列明
- Go 主流程新增/改动核心逻辑单测覆盖 ≥90%；`make ci` 总覆盖 ≥ `COVER_MIN`
- `make ci`、`swift test`、Mac `xcrun swiftc -typecheck` 全绿；真机 §4 + §9 逐项过
- 日志/通知/投递不出现健康数值、凭据；隐藏 worker 会话对用户侧不可见不可达（404）

## 6. UC-01–26 验收矩阵

| UC | 自动化主用例（既有 + Corner） | 手测 / 备注 |
|---|---|---|
| 01 未确认不落库 | CNF-01、CNF-05、CNF-06（超时/迟到回执）、CNF-10 | 真机确认条超时 |
| 02 拒绝确认 | CNF-01、CNF-06（approve/reject 竞态） | 真机拒绝 |
| 03 occurrence 幂等 | SCH-05、SCH-22（CAS 并发/重放）、SCH-33（重启） | — |
| 04 并发/单任务串行 | SCH-26、SCH-14d、SCH-34（槽位）、SCH-09 | — |
| 05 停机 3h 补跑 | SCH-06、SCH-20（逐 occurrence 补）、SCH-23（24h 边界） | — |
| 06 超 24h missed | SCH-06、SCH-21（>200 批）、SCH-23 | 合盖 2 天手测 |
| 07 Mac 离线补跑 | SCH-14、SCH-14b、SCH-28（晋升队列）、SW-08 | 真机离线/上线 |
| 08 重试后成功 | FIN-19、FIN-20、FIN-23、FIN-24、DLV-01 | 真机 MCP 数据未上传 |
| 09 重试耗尽/失败 | SCH-10、FIN-19（边界）、SCH-25、FIN-25 | — |
| 10 写完崩溃不重试 | FIN-19（`retry_after_write`）、FIN-20、FIN-24/25、SW-06（断流保险） | 真机合盖/断网 |
| 11 done 不满足要求 | FIN-01、FIN-02、FIN-18、FIN-21 | — |
| 12 硬禁越界 | GRT-12、GRT-13、FIN-22 | — |
| 13 未授权能力 | GRT-12、GRT-13、GRT-16、DLV-14（权限追问） | 真机权限申请闭环 |
| 14 离线多结果合并 | DLV-11、DLV-13、DLV-16、SW-10 | 真机合并通知 |
| 15 离线后重开提示 | DLV-11、SW-09、SW-10 | 真机重开 App 再提示 |
| 16 超过 7 天过期 | SCH-15、DLV-11、DLV-12、SW-09 | — |
| 17 并发 open 幂等 | DLV-04、DLV-12、DLV-13、SW-09（重复点击/丢失响应重试） | 真机连点 |
| 18 追问会话回复 | DLV-14、CNF-08（update 走确认） | 真机追问闭环（§4 第 5 项） |
| 19 其他会话补信息 | E2E-01（脚本：普通会话写文档→下次 run 读取） | 真机（§4 第 5 项） |
| 20 修改任务重确认 | CNF-05、CNF-08、MGT-08、GRT-15 | 真机确认条 diff |
| 21 暂停/删除 | SCH-12、SCH-16、SCH-29、SCH-08b、MGT-09、DLV-11 | — |
| 22 通知隐私 | SEC-03、SW-10 | 真机通知截图 |
| 23 列表/详情/历史 | MGT-02、MGT-08、MGT-10、MGT-11、SEC-02 | 聊天里问 agent |
| 24 overview API | DLV-15、SEC-02、SEC-04 | curl |
| 25 cron 超频拒绝 | SCH-18、SCH-19、MGT-06、MGT-07 | 真机确认条回显 |
| 26 once 终态 | SCH-04、SCH-30、SCH-31 | — |

## 7. Corner Case 清单

> 层标记：`G1` Go 单测/SQLite · `G2` Go scripted 链路/HTTP · `GM` MySQL 双驱动必跑 · `Sw` SwiftPM · `LLM` 真实模型探针 · `Mac` 真机手测。

### 7.1 调度 / cron / 游标 / 恢复（SCH-18–34）

| ID | 层 | 场景 / 操作 | 期望 |
|---|---|---|---|
| SCH-18 | G1 | cron 语法边界：前后空白；`TZ=`/`CRON_TZ=` 前缀；6 字段；`@daily`/`@every 1h`；月日矛盾（`0 0 31 2 *`）；非法分钟（60）；非法 IANA 时区；纯 `@` | 除首尾空白 trim 外全部可读拒绝；`TZ=`/`CRON_TZ=` 显式拒（时区只能用 `timezone`）；永不触发表达式拒；不 panic |
| SCH-19 | G1 | 频次护栏：`0,15,30,45 * * * *`（96）；`0,14,28,42,56 * * * *`（120）；`* * * * *`；DST 时区每日 9 点 | 恰 96 允许，97/120/1440 拒绝；合法 DST 计划通过且预览 3 次 UTC 递增；校验与预览共用同一计数函数；错误文案带实际次数/上限 |
| SCH-20 | G1/G2 | 停机补跑逐 occurrence：hourly cron 停机 3h；其中 1 个 occurrence >24h、2 个在窗内 | 物化 **3 行**（1 missed + 2 pending），按 `scheduled_for` 升序串行；不是只补最后一个；`scheduled_for` 为原计划时刻 |
| SCH-21 | G1 | 长停机 >200：`*/15` 停机 3 天（288 个）；再停机 5 天（480 个） | 每轮每 task 恰 ≤200 行；游标停在未物化下一个；多轮后总数准确、无丢无重；旧 occurrence 全 missed、24h 内 pending；`LIMIT 20` 多任务公平续扫 |
| SCH-22 | G1/GM | 物化 CAS/事务：两 scanner 并发同一 task；tx 插行后人为失败；`(task_id,occurrence_key)` 已存在时重放 | 一个 CAS 成功一个重试成功不重复；中途失败整 tx 回滚（游标与 runs 一致）；唯一冲突 `DO NOTHING` 仍推进游标且不报错 |
| SCH-23 | G1 | 24h 边界：`now-scheduled_for == 24h`、`== 24h+1s`；`pending` 与 `pending_client` 的 attempt=0 超窗；`attempt>0` 的 retry 超 24h（未超 deadline） | 恰 24h 仍 pending/可晋升可 claim；+1s → missed（在 claim 之前判定）；attempt>0 不受 24h 约束 |
| SCH-24 | G1/GM | 时间谓词边界：`next_attempt_at==now`；`deadline_at==now`；`now+delay==deadline_at`；`attempt_count==max_attempts`；deadline 首次 claim 写入后 COALESCE 不改；首次 claim 在 23h、retry 到 28h（deadline 29h） | 到点可 claim；deadline 恰等不可 claim→failed；retry 恰等 deadline→`retry_exhausted`；满次不 claim；deadline 只写一次；28h 可跑 |
| SCH-25 | G1 | scan 顺序：一轮里同时存在超窗 pending、超次 pending、deadline 已过 pending、可 claim pending | 仅可 claim 的进 running；超窗→missed、超次/超 deadline→failed；不会出现「先 claim 跑一次再 failed」 |
| SCH-26 | G1/GM | 同 task 串行防竞态：同 task 两条 pending + 两个 claim goroutine；两个不同 task + 槽位 | `NOT EXISTS` 下同 task 只能成功一条；不同 task 可并行至上限；失败方 `RowsAffected=0` 不启动 worker、不计 attempt |
| SCH-27 | G1 | 孤儿回收：启动时 DB 有 running；活跃集合里的 run 即使 `started_at` 注入很旧；非活跃且超 `run_timeout+grace`；pending/pending_client 混合 | 启动时全部 running→failed(`scheduler_restarted`)；每轮不误杀本进程活跃 run；超时孤儿→failed；pending 家族不动；不产生 delivery |
| SCH-28 | G1 | 客户端任务排队晋升：同 task 3 条 requires_client pending；第 1 条晋升 pending_client 后 finish(done)；有 running 时到期；attempt=0 超窗 | 一次只有 1 条 pending_client；其余保持 pending；前一条终态后下一轮按 `scheduled_for,id` 晋升最早一条；超窗 pending 直接 missed 不晋升；服务端 claim 永不取 requires_client |
| SCH-29 | G1/GM | pause/delete 与调度竞态：pause 与 claim 同刻；delete 与 claim/execute 同刻；running 中 pause 后 finish(retry/done)；paused 期间 pending_client 被 poll/execute；resume 后超窗 | claim/晋升/execute SQL 均校验 task active，只有合法一侧生效；pause 不打断 running；retry 写 pending 冻结，resume 按 deadline/24h 续判；pause 期间 poll 不返回、execute 410；delete 后未开始→cancelled，running retry→cancelled，done/need_user 照常+delivery 保留 |
| SCH-30 | G1 | once 全生命周期：正常 done→completed；停机 >24h 物化 missed→completed；paused 期间计划 occurrence 终态→completed；run_now 后计划 occurrence 仍跑且 manual 终态不置 completed；pause 期间到点、resume 超窗；update run_at（新值未来/过去）；completed/paused/deleted 上再 update/run_now | 仅计划 occurrence 终态（含 missed）使 active/paused 的 once 任务 completed；deleted 保持 deleted；manual 不改变 `next_scheduled_for`、不提前 completed；过去 run_at update 拒；非 active 的 run_now/pause/resume 边界可读拒绝 |
| SCH-31 | G1 | manual run 排队：task 有 pending scheduled 时 run_now；连续两次 run_now；manual 与 scheduled 同时到点 | manual 新建唯一 key（`manual:<uuid>`）；`scheduled_for=now`；排序 `scheduled_for,id` 下老 scheduled 先；manual 不推进游标；两次 manual 各自一条；busy 仅看 running/pending_client |
| SCH-32 | G1 | DST/时区：`America/New_York` 春令 02:30 与秋令 01:30 的 Next；任务 `Asia/Shanghai` 与 UTC 日界附近 `local_date/previous_local_date`；预览跨 DST | 结果单调递增、UTC 存储；重复/跳过本地时刻行为以 cron 库为准并写成 golden；日期口径按任务时区日历日；不因服务器 TZ 变化 |
| SCH-33 | G1/G2 | 重启恢复：进程停 30min 再起（pending + 旧 next_scheduled_for）；连续重启两次；`server.disable_background_tasks=true` | 重启不丢 pending、不重复物化；恢复首轮补物化；后台禁用时不启调度器/不扫表/不写库 |
| SCH-34 | G1/G2 | 槽位与错误降级：3 个 due server 任务 + `max_concurrent_runs=2`；单 task 数据非法校验错；DB 查询单步报错 | 最多 2 个 claim 成 running，第 3 个留 pending（不预占 attempt/deadline、无 running 无 worker 状态）；失败 task 跳过、其余继续、错误日志一次、不 panic；槽位释放后下一轮取第 3 个 |

### 7.2 执行体 / `proactive_finish` / 强制收尾 / 隐藏会话（FIN-17–28）

| ID | 层 | 场景 / 操作 | 期望 |
|---|---|---|---|
| FIN-17 | G1/G2 | finish 独占轮矩阵：finish+document.create；两个 finish；finish+硬禁调用；普通轮（含第 max-1 轮）mixed；强制轮 mixed | 含混合时**本轮任何工具都不执行**，每个调用回 role=tool 错误（「必须单独调用」），无写入；普通轮继续并进强制轮；强制轮 mixed → failed `finish_not_called`，不追加 LLM 调用；合法 finish 立即停 |
| FIN-18 | G1/G2 | finish 非法参数（普通轮或强制轮唯一调用）：空/未知 outcome；done 空白 summary；summary 超 2000；`need_user` 空 question/summary 或 kind 非 `info/permission`；`retry` 缺 reason / delay 非整数 / 0 / -1 / 1441；`failed` 空 error；artifacts 结构错 | 枚举/语义非法 → 直接 `failed(finish_invalid)`，不再追加 LLM 轮次、无 delivery；summary 超 2000 **截断存储/投递不失败**；工具定义/参数校验报错不 panic |
| FIN-19 | G1/G2 | retry 判定顺序与边界：attempt=6 再 retry；`now+delay==deadline`；先写文档再 retry；attempt 5 retry→claim 6；paused 中 retry；delete 中 retry；delete 中 done/need_user/failed | 固定优先级：参数校验→次数/deadline→durable write；非法 delay→`finish_invalid`（不钳制）；attempt 6 或恰等 deadline→`retry_exhausted`；写后 retry→`retry_after_write`；paused→pending/pending_client 冻结；deleted→`cancelled(task_deleted)`；delete 不影响 done/need_user/failed 正常收尾与投递 |
| FIN-20 | G1 | durable write / artifacts 分类表驱动：document create/update、html create/patch 成功/失败/未执行；mcp.sync_recent、web、image、unified_search、datetime、document.get、html.get、bookkeeping 只读、失败调用结果 | 仅成功执行的 4 类写为 durable；失败/未执行/只读/同步不算；同表驱动（未知函数 fail-closed）；`collectWorkerWrites` 提取真实写入引用（去重、稳定排序），模型自报错 id 被忽略但可核对；`require_artifact=document` 只写 html → `missing_required_artifact`；写两份文档 → 两个 artifacts |
| FIN-21 | G2 | 强制收尾轮（注入 `max_iterations=3/4`）：turn1 纯文本结束；turn 满前正常 finish；turn max-1 调普通工具；强制轮合法 finish / 纯文本 / 调普通工具 / finish 混用 / 唯一调用 finish 但参数非法 | 提前纯文本→立刻进强制轮（总调用 ≤ max_iterations）；强制轮 `Tools` 恰只有 `[proactive_finish]` + user 收尾指令；强制轮合法 finish→正常终态；**纯文本/调普通工具/混用/未调用→failed `finish_not_called`；唯一调用但参数非法→failed `finish_invalid`**；**总 LLM 调用次数精确等于上限，无第 2 次补救调用**；正常轮 finish→立刻停、无强制轮 |
| FIN-22 | G1/G2 | 工具集 fail-closed 精确集：grant 空；只给 document 的 get+create；只给 html patch；只给 client fs.read；给 MCP pair；给 P3 中未列出的函数；普通 worker/main loop 各一次 | 空 grant 仅 base（datetime/calculator/raw_content）+proactive_finish；只出现显式 grant 的函数，同组未授权函数不出现；P3 **不自动注入**；ui/shell/expose_tools/record_memory/管理工具永不下发；client server 按函数裁剪；工具 defs 排序字节稳定（同 run 重试一致）；`proactive_finish` 不出现在主循环/普通 worker 目录 |
| FIN-23 | G2 | retry 复用隐藏会话 + 日期口径：attempt 1 scheduled_for=23:50 retry，attempt 2 次日 00:10；历史超压缩阈值；断流保险重排（与 FIN-11 互补） | 显式 retry 复用同一 `worker_conv_id`，追加 brief 的 `attempt/last_retry/local_date/previous_local_date` 用原 occurrence 的时区日（不随 claim 时刻变）；续接前同步压缩、`worker_conv_id` 不变；断流保险换新隐藏会话并更新 `worker_conv_id`，旧会话保留 |
| FIN-24 | G1/G2 | 收尾原子性：done/need_user 写 run 与 delivery 同事务，注入 delivery 插入失败；两个 finish 并发（模拟 bug）；finalize 时 DB 写失败 | 任一步失败 → 整 tx 回滚（run 非终态、无 delivery）且错误记录；重试可成功；`run_id` 唯一约束兜底第二份 delivery 插入失败干净；不会出现终态无投递半状态 |
| FIN-25 | G1 | worker 异常：attempt 超时；超时前正常 finish；panic；取消；关停取消 | timeout→failed `run_timeout` 无 delivery/不重试；panic 被 recover 记日志→failed；取消与断流保险分流（FIN-15）；不泄漏 goroutine |
| FIN-26 | G1 | 隐藏会话写入与复用：首次 attempt 创建；retry 不新建；断流重排新建；字段/消息 | `Hidden=true, ParentID=nil, Extra.SubAgentType="proactive_worker", WorkerTools=[]`；消息 `IsSubAgent=true`；每 run 首次 attempt 一条；旧会话保留可审计；不进入任何列表/计数/归档查询 |
| FIN-27 | G2 | 空工具/纯聊天收尾：模型直接输出 checklist/计划文本但没调 finish；调了 finish 但还要继续输出 | 纯文本不结束执行，进强制轮；finish 后一律停，不再接受后续输出；无额外 LLM 调用 |
| FIN-28 | G2 | 自报 artifacts 与真实写入冲突：done 给假 id、给别的 run 的 doc id、给空数组但实际写了文档 | canonical 取本次真实成功写入，忽略假 id；自报空但写了文档 → artifacts 含真实写入；`missing_required_artifact` 只在真实无写入时触发；error 摘要落库 |

### 7.3 权限 / grant / 越权（GRT-10–16）

| ID | 层 | 场景 / 操作 | 期望 |
|---|---|---|---|
| GRT-10 | G1 | grant 规范化：重复函数/重复 MCP 服务条目；工具函数空数组；MCP `tools: []`；client 命名空间空数组；缺 version/错 version；未知字段；未知 server 工具/函数；任何硬禁函数混入；全空 grant | 去重合并排序稳定；空数组/空命名空间**拒绝**（不得静默变全放行）；仅 version=1 接受；未知/硬禁一律可读拒绝；全空 grant 合法（仅 base）；`requires_client` 真值表（mcp 非空或 client 非空） |
| GRT-11 | G1/G2 | 目录校验：`mcp_catalog` 空/缺省；server disabled / state!=ready / 未缓存 tools；catalog 截断；client 函数不在静态白名单 / 不在当前 `client_tools`；update 仅改名不改 grant | 不可用 MCP 服务/工具/空目录 → 可读错误并拒 create/update；目录无 env/secret；截断后超限项拒；client grant 必须同时在静态可授权清单与当前 `client_tools` 中；改名不需要 catalog |
| GRT-12 | G1/G2 | 执行层二次拦截：模型幻觉调未下发函数/未授权 MCP pair/未知工具/malformed JSON arguments/硬禁函数 | 全部返回结构化 `permission_denied`（不崩、不下发客户端帧、不执行）；服务端分派 `client_tool_call` 前对 `mcp.call_tool` arguments 解析 pair 并拦截（未授权绝不发帧）；客户端第二道同样拒；meta 工具仅在 grant 有 mcp 时可用，`call_tool` 仍限 pair；硬禁调用无任何副作用 |
| GRT-13 | G1/G2 | 拒绝清单汇聚：先拒绝 2 次再成功；重复拒绝去重；硬禁函数被调；need_user(permission) 带/不带拒绝；need_user(info) 也带拒绝 | 仅**可授权**的拒绝项进清单（硬禁/未知不进权限申请，只记 run 拒绝日志）；去重稳定排序；`permission` delivery body 自动附清单；`question` delivery 不自动附；拒绝记录可在 run 详情/错误看到 |
| GRT-14 | G2 | plan 模式 / 只读：`capabilities/list_tasks/get_task/list_runs/get_run` 可调；create/update/delete/pause/resume/run_now 被 plan 只读层拦；模型幻觉调写函数 | 读函数正常；写全部 `permission_denied/只读拒绝`，**不产生 `tool_confirm` 帧、不落库**；worker 永远拿不到管理工具；普通聊天确认条/信任行为不变 |
| GRT-15 | G1/G2 | grant 快照冻结：创建→物化→更新 grant/调度/必含产出→旧 run 仍跑；pending/pending_client 期间更新；删除任务后旧快照；同 task 下一次 occurrence | 旧 run 用旧快照（指令/grant/required_outputs/timezone）完整执行；新 occurrence 用新值；update 只影响未来；确认条 diff 只显示增删项 |
| GRT-16 | Sw/G1 | 客户端 grant-only 交叉：Go 与 Swift 用同一组 fixture 判定 server/MCP pair/client 函数；全局信任/已授权 shell/服务信任开启；fs 敏感路径；browser owner | Go/Swift 判定表完全一致；proactive owner 不看任何聊天信任；fs 敏感路径/未授权目录仍拦；browser 只碰本 run 后台标签、流结束关闭；`shell/ui` 永不执行；不弹任何确认条；普通 chat owner 仍走原路径 |

### 7.4 确认握手（CNF-05–10）

| ID | 层 | 场景 / 操作 | 期望 |
|---|---|---|---|
| CNF-05 | G2 | create/update/delete 确认条内容与审计：create 四要素 + 未来 3 次；update 仅 diff（时间/指令/权限/产出）；delete 目标任务；成功/拒绝/超时后的 `confirmed_at` 与 DB | 内容由服务端结构生成，含 cron 人话 + 未来 3 次 UTC/本地、grant 全量（MCP server+tool、client ns+func）、产出要求；无 env/密钥；update diff 准确；仅同意才写库并刷新 `confirmed_at`；拒绝/超时原记录不变 |
| CNF-06 | G1/G2 | 回执竞态：双击同意；同意+拒绝并发；超时瞬间同意；超时后迟到回执；重复 confirm 不同 id；错误 user/turn/不存在 id；畸形 body | 同一 confirm 只生效一次；同意与超时竞态恰一侧赢且 DB 与返回值一致；迟到→404/410；错误 user/turn→404 不泄露；重复不同 id 互不唤醒；空/非 bool 400；pending map 清理无泄漏 |
| CNF-07 | G2 | 断线重连与取消：等待确认时 `/api/chat` 断线 → `/api/chat/stream` from seq 重放；turn 先取消/超时后回执；event 发送阻塞 >5s；SSE 写入失败 | 重连按 seq 重放 `tool_confirm` 而不复制第二份；重连后同意仍可唤醒；turn 结束后回执 404；发送失败/阻塞超时→工具得 denied，无写入；日志一次 |
| CNF-08 | G1/G2 | 无 Confirm 上下文与前置校验：后台 worker/annotation 调管理工具；坏 cron/坏 grant 调 create；event 帧通道关闭 | Confirm==nil → 明确 denied 错误（不 panic、不静默）；参数/catalog/权限校验先于发确认帧（坏参数不弹条，直接工具错误）；事件写入失败→denied；update 不改 grant 不依赖 catalog |
| CNF-09 | Mac/Sw | Swift 接入：收到 `tool_confirm` 渲染既有确认条组件（sections/未来 3 次/diff/权限）；同意/拒绝 POST `/api/chat/tool-confirm`；同时多条确认；与客户端工具确认条不混淆 | 确认条只由 tool_confirm 驱动；不触发 client_tool_call 确认逻辑；点击后按钮防重；超时 UI 与后端一致；同意后任务生效/拒绝不变；`tool_confirm` 重放不重复弹窗（按 confirm_id 去重） |
| CNF-10 | G2/Mac | 无确认能力客户端（Web/旧 Mac/未发 `supports_tool_confirm`）：`create` 直接调用；带 flag=true 但客户端不处理（模拟） | 未发 flag：写操作**立即**可读 denied（「当前客户端不支持任务确认条，请使用新版 Mac 客户端」），**不等 120s、不发 `tool_confirm` 帧、不落库**，聊天继续；`capabilities.can_confirm=false`；带 flag 但无人回执：120s 后 timeout denied，无写入；其余 SSE 事件不受影响 |

### 7.5 管理工具 / 参数校验 / 列表（MGT-06–12）

| ID | 层 | 场景 / 操作 | 期望 |
|---|---|---|---|
| MGT-06 | G1 | 参数 schema 边界：create 空 name/空 instruction/名字超长/多字段/未知 schedule_kind/once 无 run_at/cron 无 expr/时区缺失；update 空 task_id/无可改字段/只传 name；delete 无 task_id；list_runs 负 offset/超大 limit/非法状态过滤 | 可读校验错误；只 trim 允许的首尾空白；省略 timezone 用 `proactive.default_timezone`（默认 `Asia/Shanghai`）；update 仅改 name 不重置调度；分页参数钳制/拒绝并写明 |
| MGT-07 | G2 | 校验先于确认：create 坏 cron、超频、过去 run_at、未授权 MCP 均在确认前拒绝 | 工具错误直接返给模型，**不产生 tool_confirm**、不落库；错误含修正建议（如次数/上限） |
| MGT-08 | G2 | update 语义：改时间重算 `next_scheduled_for`；改 grant 全量替换；只传旧 grant 子集即清掉其他权限；已完成/已删除/暂停任务；有 pending/running 时更新 | 时间重算从 now 起、旧 pending 快照不变；grant 为完整替换（未传则不变）；completed/deleted 不可 update（可读错误）；paused 可 update 但保持 paused；运行中不打断 |
| MGT-09 | G2 | pause/resume/delete/run_now 状态边界：对 paused 再 pause、active resume、completed pause/resume/run_now、deleted 任意操作；busy 时 run_now；他人 task | 幂等/非法态有明确可读错误且状态不变；busy 只在 running/pending_client；他人 task 一律 not found 不泄露存在性 |
| MGT-10 | G2 | list/get/history 分页与字段：无 run、多 run（含 missed/cancelled/manual）、多 task 排序；get_task 未来 3 次（paused/completed once）；list_runs 按 task 过滤；pending_delivery_count；deleted 默认不可见 | 字段齐全（schedule 人话、next、last_run、attempt、error、delivery 状态）；分页稳定无重无漏；`list_tasks`/overview 默认不含 deleted（显式过滤可查）；pending 计数仅 pending 未过期；不暴露 `worker_conv_id`/隐藏消息 |
| MGT-11 | G2 | 工具输出边界与泄漏：get_run/list_runs/list_tasks/get_task 输出是否含 `worker_conv_id`/隐藏消息正文/系统提示/凭据；list 系列长 instruction/摘要截断；run 详情 artifacts 只给引用；长输出受投影上限 | 工具返回不含 `worker_conv_id`、worker 会话消息全文、系统提示、凭据；artifacts 只给引用 id/类型；list 系列长 instruction 截断且有界；get_task 配置返回受工具结果投影上限约束（超限走 raw_content 指针）；无 panic/无全量 dump |
| MGT-12 | G1/G2 | capabilities：server 默认允许函数全集、client 可授权函数、mcp_catalog、can_confirm；旧客户端无 catalog/无 flag；catalog 截断；不出现硬禁函数 | 与 `proactive_policy.go` 单一事实源一致；不含 `record_memory`/`ui.ask_user`/写函数等硬禁项；不带 env；无 catalog 时 mcp 清单为空；`can_confirm` 随 flag；plan 模式可调用 |

### 7.6 投递 / open / 上下文 / overview（DLV-11–18）

| ID | 层 | 场景 / 操作 | 期望 |
|---|---|---|---|
| DLV-11 | G1/GM | pending 列表与过期：`expires_at==now`、`now-1s`、清理滞后时；已 opened/dismissed；删除/暂停任务遗留 pending；多条排序；清理只置 state | 恰到期即不返回且不可 open（即使清理未跑）；清理仅 `pending && expires_at<=now → expired`，不动 opened/dismissed、不删行；重复清理幂等；其他用户不可见；返回字段与 spec 一致 |
| DLV-12 | G1/GM | open 输入矩阵：空/缺 ids/非数组/重复 id；不存在/他人 id；混合 own+other；混合 pending+expired/dismissed；全 opened 同会话/不同会话；opened+pending 混合 | 400/404/410/409 按 spec；校验全有或全无（混入他人/过期时**不建任何会话、不改任何 delivery**）；重复去重后单会话；全 opened 同 conv 幂等返回；全 opened 不同 conv→409；opened+pending→仅 pending 建新会话、返回新 id |
| DLV-13 | G1/GM | open 并发与事务：同 id 两并发；同组 ids 两并发；组 [1,2] vs [2,1] 并发；子集 [1] vs [1,2] 并发（SQLite + MySQL barrier）；注入建消息/更新失败回滚 | 每个 pending delivery 只指向一个会话；同组并发只建 1 会话 1 条消息、双方得同 id；锁顺序按 id 不死锁、无 500；子集并发不变量成立（不出现同一 delivery 两个 conv、不孤儿会话）；注入失败全回滚且可重试；会话字段（Hidden=false、ParentID nil、Mode work、title、user_id）与首条 assistant 消息格式（单条=body；多条分节标题用各 run 快照时区日期、N 条准确） |
| DLV-14 | G2 | `<proactive_context>` 注入：打开 question/permission/result 会话首轮与后续轮；多条合并；超长 body；含 `<`/`</proactive_context>`/prompt injection 文本；其他会话；普通聊天无 context | 仅注入该会话且每轮稳定；字段（task/run/delivery/kind/question/summary/denied）；有界截断；XML 转义/当不可信数据；不恢复隐藏 worker、不创建新隐藏会话；其他会话与普通聊天无泄漏；消息正文原样保留 |
| DLV-15 | G2 | overview：own only；字段齐全；状态计数；last_run 各状态/missed/manual；无 run；`pending_delivery_count` 仅 pending 未过期；打开/过期后变化；deleted 默认不可见 | 返回字段精确；排序稳定；计数与 DB 一致（expired 不计）；其他用户数据绝不出现；无任何写端点；版本头缺失/正确可访问 |
| DLV-16 | G1/G2 | 懒创建边界：run done/need_user 写到 delivery；多次 poll pending-deliveries；通知发出；均不建会话；open 后才恰好一条 Conversation + 一条 Message | delivery 写入前后 Conversation 计数 0 → open 后 1；poll 无副作用（重复 poll 行不变）；message 关联 artifacts 正确（如有）；delivery `conversation_id` 回填前为空 |
| DLV-17 | G2 | 内容渲染细节：done 无 artifacts / 有 artifacts；question 的 summary+question；permission 带 denied 清单；多任务合并标题含 task_name；空 title/body 不可能落库 | 投递 title/body 非空且有界；artifacts 引用可展开为链接/标题；合并消息顺序与 ids 输入无关（按稳定排序）；不会把 instruction/系统提示原文灌进通知 |
| DLV-18 | G1/G2 | 多 run 同 task 只一条 delivery：同一 run 重复终态尝试；delivery 已存在时再次 finish；missed/failed/cancelled 无 delivery | `run_id` 唯一兜底生效；重复 finish 不产生第二条 delivery/不覆盖已 opened/conversation_id；failed/missed/cancelled 永不写 delivery |

### 7.7 客户端（SW-08–12）

| ID | 层 | 场景 / 操作 | 期望 |
|---|---|---|---|
| SW-08 | Sw/Mac | `ProactiveClientService` 网络/生命周期：未登录不轮询；登录启动；登出停；poll/execute/tool-result 各自 401 停；5xx/超时/断网继续下轮；一次只跑一个 execute 流；poll 与执行不重叠；execute 前 body 带当前 `client_tools`；**`SSEClient.swift` 的 `/api/chat` 请求体固定带 `supports_tool_confirm: true` 与 `mcp_catalog`（有值）**；404/409/410 忽略继续；合盖唤醒与前后台切换；iOS 不启动 | 状态机纯逻辑用例全过；401/登出立即停且不发后续请求；瞬时错误不永久停；无双定时器/双流；无请求泄露；正常结束清空当前 run；唤醒后下一个周期恢复拉取；chat 请求体字段存在性断言 |
| SW-09 | Sw/Mac | pending-tap 队列：冷启动未登录点击入队；登录+device ready 后消费一次；同 id 连点多开去重；合并通知一次 POST 组；404/410 丢弃；网络失败保留重试；成功响应丢包重试返回同会话；不同组连续点击顺序；与 `reminder_id` 并存；已过期点击不弹会话 | 队列状态纯逻辑用例；每个 id 只消费一次；终态错误不重试；可重试错误不丢点击；重试不建重复会话（依赖 open 幂等）；reminder 行为不回归；打开后导航到 conversation_id |
| SW-10 | Sw | 通知合并/重开/隐私边界：0/1/N 新 pending；>3 条；已提示集合；App 重启重提示；已 opened/expired 不提示；正文截断；权限拒绝；并发两次 sync；userInfo 仅 ids | 0 条不发、1 条单发、N 条合并列前 3 + 余数；同次运行不重复；重启再提示仅 pending；正文有界且无原始健康样本/凭据；权限拒绝不崩；userInfo 无正文；已通知集合去重 |
| SW-11 | Sw | `ClientToolExecutor`：proactive owner vs chat/subagent owner；grant 内/外 server 函数；MCP pair 大小写/malformed args/多余字段/元工具；fs 读写默认/显式；敏感路径；browser owner 隔离与流结束关标签；被拒时不调用确认回调 | proactive 路径不咨询任何 trust/confirm；grant 外→`permission_denied` 且无副作用；与 FIN-22/GRT-16 同 fixture 对拍；流结束关闭本 run 拥有的后台标签；普通聊天行为不回归 |
| SW-12 | G1/Sw | 编译与真机门：`swift test`；macOS/iOS typecheck（真实 flags）；按 diff 选 `uitestd --only` 或 `--fast`；手工 §4/§9 | 全绿；无新增 `@main` 文件；`ObservableObject` 文件 import Combine；遗漏项写未验原因 |

### 7.8 隔离 / 隐私 / 兼容 / 配置 / 双驱动（SEC、CFG、DB）

| ID | 层 | 场景 / 操作 | 期望 |
|---|---|---|---|
| SEC-01 | G1/G2 | **隐藏会话用户侧访问边界**：普通会话列表/归档/计数；按 id 调消息/重命名/删除/恢复/切 mode/归档/plans/usage/compact/fork/rewind/chat_stream；`/api/chat` 指定 hidden `conversation_id`；`FindDefaultByUser`；reminder ack；`get_run/list_runs/list_tasks` 输出 `worker_conv_id`；admin 子会话列表与消息接口；非 admin；**owner 与非 owner 请求 hidden 会话** | 用户侧任何接口对 Hidden 会话返回 404（Hidden 判定先于归属检查：owner 与非 owner 都是 404，不能用 403/404 区分存在性）；`/api/chat` 拒绝 hidden 会话；默认会话查询不含 hidden；reminder 不关联 hidden；工具输出不含 `worker_conv_id`/隐藏消息；admin 子会话列表不含，admin 消息接口允许 Hidden 且仅 admin；隐藏消息不进入 unified/message 搜索（`is_sub_agent=0`）；计数/归档/清理不碰隐藏会话 |
| SEC-02 | G1/G2 | 跨用户隔离全表：工具 get/update/delete/pause/resume/run_now/list_runs/get_run；`pending-run`/`pending-deliveries`/`execute`/`open`/`overview`；tool-result call_id；confirm_id | 全部按 owner 过滤；他人资源 404/空列表（不泄露存在性）；不能改他人任务状态、不能触发/认领/打开他人 run 或 delivery；tool-result 跨用户无效 |
| SEC-03 | G1/Sw | 日志/错误/通知哨兵：把哨兵串（假 API key、假健康数值、prompt 注入串）放进 instruction/summary/错误/arguments，抓 zap 日志、HTTP 错误体、通知 payload、SSE hello | 服务端日志仅 id/状态/次数/错误码，无哨兵；HTTP 错误用安全文案不泄 err 细节；通知截断且无原始样本；SSE hello 只含必要字段；客户端日志不记工具 args/result 原文；不重复打日志 |
| SEC-04 | G2 | API 兼容：新端点无/错/过旧/过新 `X-API-Version`；不升 `APIVersion`；SSE `tool_confirm` 转发与重连重放；旧客户端无 `mcp_catalog` / 无 `supports_tool_confirm`；旧客户端忽略未知事件；Cookie 写请求 Origin 校验 | 缺失头按 1 放行（新端点同理）；非法 400、过旧/过新 426；`/api/chat` 老请求体行为不变；SSE 既有事件不变；无 `mcp_catalog` 普通聊天/纯服务端任务可用、MCP grant 明确拒；无 `supports_tool_confirm` 写操作 immediate denied 不落库；未知事件不影响旧客户端 |
| CFG-01 | G1 | 配置默认值/覆盖/非法值：§5.5 全字段默认（含 `default_timezone: Asia/Shanghai`）；env yaml 覆盖合并；每个字段 0/负/超上限；非法 IANA `default_timezone`；`run_timeout_seconds_limit`、`max_iterations_limit`；`disable_background_tasks` 联动 | 默认值与文档一致；合并按既有非零覆盖规则；非法启动失败且错误可读；上限内合法；后台开关关闭时不启调度器/不扫表 |
| CFG-02 | G1 | 迁移与兼容：`AllModels` 含三张新表 + `Conversation.Hidden` 默认 false；旧库已有 conversations/messages 升级；AutoMigrate 可重复执行；旧会话查询行为不变 | 迁移成功且可重入；旧数据 hidden=false 行为不变；三表唯一索引/普通索引齐全；SQLite 与 MySQL DDL 均成功 |
| DB-01 | GM | 双驱动行为对拍：唯一索引冲突（MySQL `ON DUPLICATE KEY` vs SQLite `ON CONFLICT`）、条件 UPDATE claim/晋升、`COALESCE` 首次 deadline、`FOR UPDATE` 行锁与 id 排序、`BEGIN IMMEDIATE` SQLite、时间精度、bool、JSON 大字段 | 所有新 repo 用例在 SQLite 与 MySQL 得到同一状态结果；SQLite busy 下不丢更新；MySQL RR 下 open 并发不误 409；错误路径日志一次 |
| DB-02 | G1 | 事务失败注入：物化 CAS、claim、finish+delivery、open 建会话+回写 delivery 各注入一次失败 | 全部原子回滚；重跑成功；无孤儿行/无半状态；错误向上冒泡并记录 |
| DB-03 | G1/G2 | 并发压力（小规模）：同 task 高频 cron + 多 run；多 task 同时到期；10 个并发 open；两个 scanner；客户端同时轮询/认领 | 无重复 occurrence/run/delivery/conversation/message；无死锁/500；状态计数与 DB 一致；不出现 running 孤儿 |

### 7.9 执行预校验与端到端脚本（EXE、E2E）

| ID | 层 | 场景 / 操作 | 期望 |
|---|---|---|---|
| EXE-01 | G2 | `POST /api/proactive/runs/:id/execute` claim 前预校验：body 缺 grant 所需 client 函数；grant 含 mcp 但缺 `mcp.call_tool` 元工具；body 空/缺字段；随后用合法完整 body 重试 | 缺失 → 400 JSON 可读错误：**不 claim、不动 `attempt_count`/`state`/`deadline_at`/`next_attempt_at`（保持 `pending_client`）、无 SSE hello、无 worker**；合法 body → 正常 claim + hello；body 多出未授权工具按 grant 裁剪忽略，不影响通过 |
| E2E-01 | G2 | 脚本化跨会话补信息：普通会话聊天写持久文档/记录（如咖啡记录）→ 下一 occurrence 主动 run 读取同一持久数据 → `done` | run 的 worker 工具结果/终态 summary 体现该信息；不依赖原追问会话；不创建/恢复隐藏 worker 之外的会话；结束后无重复写 |

## 8. 已拍板口径（2026-12-26，实现唯一依据）

- **A 隐藏会话访问**：用户侧所有接口对 `Hidden=true` 一律 404（owner 亦然），`/api/chat` 拒绝 hidden `conversation_id`，`FindDefaultByUser`/reminder ack 排除 hidden，工具不返回 `worker_conv_id`；仅内部 worker/调度器与 admin 排障接口可读。
- **B finish 非法参数**：独立 finish 枚举/语义非法 → `failed(finish_invalid)` 不追加 LLM 调用、无 delivery（强制收尾轮里唯一调用但参数非法同样 `finish_invalid`）；summary 超 2000 **截断**；混合调用按 FIN-17（普通轮报错继续、强制轮 failed `finish_not_called`）。
- **C 工具面/grant**：P3 仅可授权白名单不自动注入；只下发显式 grant 函数 + 自动基础工具 + `proactive_finish`；空函数数组/空 `tools`/空 client 命名空间拒绝；重复 MCP server 合并；client grant 校验 = 静态可授权清单 ∩ 当前 `client_tools`。
- **D 调度槽位**：只按空闲槽 claim，claim 成功即分配 worker 槽，不出现 running 无 worker；`max_concurrent_runs` 仅约束服务端 worker，`pending_client` 不占槽。
- **E 拒绝清单**：`need_user(permission)` 仅自动附**可授权**拒绝项；硬禁/未知只记 run 拒绝记录；`need_user(info)` 不附权限清单。
- **F 可见性/计数**：`list_tasks`/overview 默认不含 `deleted`（显式过滤可查）；`pending_delivery_count` 仅 pending 且未过期；`last_run` 取最近一条 run（含 missed/cancelled/manual）。
- **G execute 预校验**：claim 前校验 grant 所需客户端函数与 `mcp.call_tool` 均在 body `client_tools`；缺失 400 JSON、不 claim、不耗 attempt、保持 `pending_client`（EXE-01）。
- **H pending-tap**：仅 404/410 丢弃；网络/5xx 保留退避重试；重试依赖 open 幂等。
- **I 强制收尾轮**：普通轮（含最后一个普通轮）mixed → 报错继续并进强制轮；强制轮 mixed/纯文本/调普通工具/未调用 → `failed(finish_not_called)`；唯一调用但参数非法 → `failed(finish_invalid)`（与 B 一致）；均不追加 LLM 调用；总 LLM 调用 ≤ `max_iterations`。
- **J once 完成**：计划 occurrence 终态（含 missed）→ `completed`（即使 paused；deleted 保持 deleted）；manual run 终态不置 completed。
- **K 确认能力协商**：`/api/chat` 可选 `supports_tool_confirm` 默认 false；false 时 create/update/delete **立即**可读 denied（不等 120s、不发帧、不落库），`capabilities.can_confirm=false`；新版 Mac 在 `SSEClient.swift` 请求体固定发 true；首版仅新版 Mac 可管理主动任务，Web 前端不改 UI。
- **L 时区日期**：`timezone` 缺省用 `proactive.default_timezone`（默认 `Asia/Shanghai`）；`local_date` 取 `scheduled_for` 任务时区日历日（manual 取 claim 时刻）；retry 不随 claim 日期漂移；合并会话分节日期用各 run 快照时区。
- **边界比较器**：`next_attempt_at<=now`、`deadline_at>now`（过期判定 `deadline_at<=now`）、`attempt_count<max_attempts`、`attempt_count>0 || scheduled_for>=now-24h`（恰 24h 仍补）、`now+delay>=deadline_at` → exhausted、`expires_at<=now` 过期、`run_timeout` 到点 → `failed(run_timeout)`。

## 9. 真机手测补充（在 §4 七项之外）

1. 确认条超时 120s → 不落库、聊天可继续；拒绝 → 不变；断线重连后确认仍生效；连点同意只生效一次。
2. 多任务同时到期/补跑：收到合并通知；点开后只有一个汇总会话；重复点击不新建会话；某条过期后点击不再建会话。
3. 合盖/断网断流：写台账前断 → 开盖自动续跑成功且没有重复；写台账后断 → failed 不生成第二份台账。
4. 隐藏会话：会话列表/归档/搜索都看不到隐藏 worker 会话；用其 id 调会话/聊天接口返回 404；admin 排障接口可查消息。
5. 跨日 retry（23:5x 触发，次日 0 点后重试）：「昨晚」口径仍指任务时区的前一日。
6. 后台通知与隐私：通知正文只有摘要（无健康 JSON/凭据）；>3 条合并格式正确；App 重开后仍 pending 的再提示一次。
7. 无确认能力客户端（Web/旧客户端）：发起 create → **立即**收到可读 denied（不等 120 秒）、不落库、聊天不卡死；`capabilities` 报 `can_confirm=false`。
8. 权限闭环：run 缺 MCP 工具 → permission 通知 → 点开会话 → 回复「加上」→ update 确认条 diff → 同意 → 下一次 occurrence 成功。
