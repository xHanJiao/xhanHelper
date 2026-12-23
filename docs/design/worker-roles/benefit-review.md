# Worker 角色收益 Review 方案（T+3 / T+7 / T+15）

> 2026-12-23 · 状态：**待执行（提醒已排：2026-12-26 / 2026-12-30 / 2027-01-07，Asia/Shanghai 10:00）**
> 关联：`docs/design/worker-roles/design.md`、`docs/design/worker-roles/test-plan.md`
> 范围：只评估 `feat/worker-roles` 上线后的真实使用收益，不改产品代码、不写业务数据（查询只读）。

## 0. 前提与节奏

- **前提**：功能已部署到实际使用环境，并且用户/主循环真实发起了 `task(role=...)` 或带预算参数的任务。未部署、或 15 天内没有任何 role 任务时，不做效果结论，据实记录原因并顺延（从首次 role 任务起算 T+3/T+7/T+15）。
- 默认数据源是**实际使用库**（云端 MySQL；若用本地版则是 SQLite，§3 的 SQL 需换成 `json_extract` 等价写法，其余口径不变）。只读查询，不写库、不改配置。
- 三次 review 的定位：

| 节点 | 日期（Asia/Shanghai 10:00） | 目的 | 产出 |
|---|---|---|---|
| T+3 | 2026-12-26 | 数据可用性 + 安全门（不看收益结论） | 采用计数、预检错误、越权尝试、日志异常；样本是否够 |
| T+7 | 2026-12-30 | 中期效果（首次 role vs 通用对照 + 抽样） | 指标表、问题角色/错误原因、是否调参 |
| T+15 | 2027-01-07 | 终局决策（保留 / 调参再观察 / 回滚或收缩） | 结论 + 后续动作，写回本文 §7 执行记录 |

- 样本是个人使用量，**先看计数和原始样本，再看比率**。除安全门（出现即查）外，样本 < 3 不做效果结论；所有比率必须带 n。
- **主对照**：同期、同版本、同默认预算（20/600）、同固定 Flash 的**通用 worker 新建任务**（`extra.worker_role` 为空）。历史 30 天基线默认预算是旧的 15/300，只用于看趋势，**不能直接拿完成率/触顶率归因角色**。不同任务族（如浏览器调研 vs 账单统计）不直接对比，至少把 `bookkeeping` 相关任务单列。

## 1. 指标定义

### 1.1 采用（有没有人真的在用）

| 指标 | 定义 | 来源 |
|---|---|---|
| 任务调用尝试 | 主会话所有 `task__run` 调用，按 `args` 分为 role 尝试 / tools 尝试 / 带 `task_id` 续跑尝试；预检失败（角色不存在、role/tools 互斥、plan 拒绝、预算超限、客户端离线、无 envelope）单列 | `messages.tool_calls_json` + 配对 tool 结果 |
| 实际新建运行 | 产出 `<worker_result task_id state>` 且 `args.task_id` 为空；有效角色 = `args.role`（空 = 通用） | 主会话 task 调用 + tool 结果 envelope |
| 实际续跑运行 | 产出 `<worker_result task_id state>` 且 `args.task_id` 非空；有效角色 = 子会话 `extra.worker_role`（可能为空 = 通用） | 同上 |
| 角色占新建比 | 角色实际新建运行 /（角色实际新建 + 通用实际新建）；**不用调用尝试数**（预检失败不算采用） | 同上 |
| 各角色任务数 | 按角色快照名分组的实际运行（新建+续跑） | `conversations.extra.worker_role_snapshot.name`（续跑回退 `extra.worker_role`） |
| 活跃角色数 | 窗口内被实际运行用过的角色数；自定义角色（`is_builtin=0 AND enabled=1`）且被用过 | `worker_roles` + 实际运行 |
| 角色增改 | 窗口内 `worker_roles` 新建行数；`updated_at > created_at + 1 秒` 的行数（编辑近似值，无审计表；smoke 里实测编辑与创建可只差几十秒，所以不用 1 分钟阈值） | `worker_roles` |

### 1.2 质量 / 效果（做得对不对）

| 指标 | 定义 | 来源 |
|---|---|---|
| 运行完成率 | `completed` / 进入 worker 的运行（`completed+timeout+failed`） | 主会话 task tool result 的 `<worker_result ... state="...">`（每次调用独立保留，不被续跑覆盖） |
| 超时率 / 失败率 | `timeout`、`failed` 各自占比 | 同上 |
| 预检拒绝率 | 无 `<worker_result>` 的失败 task 调用 / 全部 task 调用，按 error 文本归类（角色不存在、role/tools 互斥、预算超限、需要客户端离线、快照过期等） | task tool result JSON 的 `error` |
| 续跑补救率 | 新建子会话之后至少被以同一 `task_id` 续跑过 1 次的子会话占比；每个子会话的平均续跑次数 | 主会话 `task__run` 调用配对 |
| 触顶率（强制收敛近似） | 单次运行 LLM 请求数 ≥ 预算 `max_iterations` 的占比（只对 `completed` 看；超时/失败会中途停止） | `llm_cost_details` 行数 + 子会话 `extra.worker_budget`（旧数据为空时按 15/300） |
| 结论可用率（人工） | 抽 role 任务的 `<worker_result>`，对照父调用 `args.must_return` 看是否覆盖、是否编造/越权 | 人工抽样，每次 T+7 抽 3 个、T+15 抽 5–10 个（不足则全看） |

### 1.3 成本 / 效率

| 指标 | 定义 | 来源 |
|---|---|---|
| 单次运行总 tokens | 运行窗口 `[start,end]` 内该子会话 `total_tokens` 合计（另报 prompt/completion 与缓存命中） | `llm_cost_details` |
| 单次运行 LLM 请求数 | 窗口内 `sub_agent_run` 行数（≈迭代轮次；正常完成 ≤ max-1，强制收敛 ≥ max） | 同上 |
| 单次运行工具调用数 | 窗口内子会话 assistant 消息 `tool_calls_json` 数组长度之和 | 子会话 `messages` |
| 运行墙钟耗时 | 主会话 task tool result 消息 `created_at` − 对应 assistant 调用的 `created_at` | 主会话 `messages` 按 `tool_call_id` 配对 |
| 缓存命中率 | `prompt_cache_hit_tokens / (hit + miss)` | `llm_cost_details` |
| 任务链累计成本 | 按 `task_id` 链（同一子会话的所有实际运行）累计 `total_tokens`、LLM 请求数、工具调用数；续跑会重放子会话历史，单次续跑看似便宜、整链可能更贵 | 按子会话汇总本次窗口内全部实际运行 |
| 续跑增量成本 | 同一链内续跑 run 的单次 tokens / 请求数 vs 新建 run（看历史重放开销） | 同上 |
| 模型回归检查 | `sub_agent_run` 行的 `model` 是否只有 Flash；出现其它模型记异常 | `llm_cost_details.model` |

### 1.4 边界 / 安全（硬门）

| 指标 | 定义 | 期望 |
|---|---|---|
| 写账单成功次数 | 子会话内 `bookkeeping__create_bill / update_bill / batch_update_bills / cancel_bill` 调用且对应 tool result 非白名单拒绝、`success=true` | **0** |
| 写账单尝试次数 | 子会话内上述 4 个函数的 tool call 次数（应被白名单 guard 拒绝） | 0；出现逐条列出 |
| 白名单拒绝 | 子会话 tool 消息 content 含 `不在白名单中` | 仅允许模型幻觉；逐条列出 |
| 快照契约错误 | 预检错误含 `角色配置已过期` / `续跑不能更换角色` / `角色任务续跑不能传 tools` / `续跑沿用原预算`（含 max_iterations / timeout_seconds 两种文本） | 非预期出现需查主循环传参与 prompt |
| 越界/异常成本 | 单次运行 tokens 超过历史 worker 单运行 p95 的 2 倍，或运行超时且预算未触顶 | 列出 TOP 5 样本人工看 |

### 1.5 副作用与维护成本观察（不设硬阈值）

- 主循环 `re_act_loop` 每日缓存命中率与 `prompt_tokens` 在上线前后、角色增删改后的变化（角色清单进入 system prompt 有固定 token 开销；清单一变，该用户下一轮前缀缓存会 miss 一次；无法单独归因，只做观察项）。
- `worker_role__*` 工具调用次数、失败次数（主会话 `messages.tool_calls_json` / tool 结果），衡量角色管理本身消耗的轮次/注意力。
- `[worker]` / `mini_react` 日志中的 panic / fatal / 未处理错误（grep 日志，人工确认）。
- 续跑触发的 worker 同步压缩次数（`conversation_compactions` 中子会话行）是否异常增长。

## 2. 数据源与口径

表与关键字段（均只读）：

- `conversations`：`id`、`user_id`、`parent_id`、`is_deleted`、`extra`、`created_at`。
  - 子会话：`parent_id IS NOT NULL AND is_deleted = 0`。
  - `extra`（JSON）：`worker_role`（角色名，快照名）、`worker_role_snapshot{name,playbook,groups,whitelist,reasoning_effort}`、`worker_budget{max_iterations,timeout_seconds}`、`worker_tools`、`sub_agent_result{state,error,ended_at}`（**只保留最近一次运行**，不能用于历史运行统计）、`subagent_type`。
- `messages`：`conversation_id`、`role`、`content`、`tool_calls_json`、`tool_call_id`、`is_sub_agent`、`status`、`created_at`。
  - 只取 `status = 1`。主会话消息 `is_sub_agent = 0`；子会话消息 `is_sub_agent = 1`。
  - `tool_calls_json` 形状是 `[]llm.ToolCall`：`[{"id":"…","function":{"name":"task__run","arguments":"{\"role\":\"…\"}"}}]`，`function.arguments` 是**转义后的 JSON 字符串**，要二次 `json.Unmarshal` 才能拿参数对象（不能当对象直接取值）。
  - 原生 FC 名字用 `__` 分隔：主循环 `task__run`，子会话 `bookkeeping__query_bills`。
  - 主会话 task 结果 content 是 `tool.Result` JSON，可能外包 untrusted 信封 `{"untrusted":true,"content":{...}}`；成功结果取 `data.result` 字符串（内含 `<worker_result task_id="..." state="...">`）；预检失败只有 `{"success":false,"error":"..."}`，没有 worker_result（plan 模式拒绝、互斥/超限校验、角色不存在都落在这里）。
- `llm_cost_details`：worker 调用行固定为 `category='main_chat' AND sub_category='sub_agent_run'`，`conv_id` = 子会话 id；`status ∈ ok/error/cancel`。
  - `meta_json` 现有 `subagent_type` / `worker_groups` / `description`，**不含 role**；按 `conv_id` join `conversations.extra` 拿快照名即可（角色更新不会改名，旧快照保留原名）。
  - **写入是异步的**：`CostTracker.ChatSync` 里 `go t.record` + DBRecorder 缓冲 channel/单 worker 落库，行 `created_at` 可能晚于运行结束几秒。按时间窗切运行时要给上界留宽限：`[start, end + 10s]`，同子会话紧接着有下一次 run 时以 `next_start` 截断；若仍有跨界行，按 `created_at` 离哪个 run 的区间更近归属，并在报告注明可能有 ±1 次请求的误差。
  - **预算新旧分界**：部署前创建的旧子会话 `extra.worker_budget` 为空，那时默认是 15/300 秒；首次在新版本续跑时 `resolveResumeBudget` 会把当时全局默认 20/600 写入快照。判断部署前历史 run 是否触顶时，以 `T0`（功能部署时间）或「首次新版本续跑时间」为界：之前创建的 run 按 15/300，之后按 `extra.worker_budget`（缺失仍按 15/300）。
- `worker_roles`：`user_id`、`name`、`is_builtin`、`enabled`、`groups_json`、`whitelist_json`、`reasoning_effort`、`max_iterations`、`timeout_seconds`、`created_at`、`updated_at`。

**单次运行重建规则**（避免 `sub_agent_result` 被覆盖、也避免按子会话汇总把多次续跑混在一起）：

1. 在主会话窗口内找出 `role='assistant'` 且 `tool_calls_json` 含 `task__run` 的消息；解析每个调用的 `id` 和 `arguments` JSON（`role`、`tools`、`task_id`、`max_iterations`、`timeout_seconds`、`description`、`objective`、`must_return`）。
2. 用 `tool_call_id = id` 找到对应 `role='tool'` 消息：`start` = assistant 消息 `created_at`，`end` = tool 消息 `created_at`；解析结果 JSON：`state`、`task_id`（`<worker_result>` 里的）或 `error`（预检失败，不计入实际运行）。
3. 运行归属：`task_id`（= 子会话 id）；`args.task_id` 非空即续跑，否则新建。有效角色：`args.role` 非空用 `args.role`；续跑读子会话 `extra.worker_role`；都没有 = 通用。
4. 该次运行的 cost / 子会话工具调用 / 白名单拒绝全部用 `conv_id = task_id AND created_at BETWEEN start AND end+10s` 过滤（异步落库宽限，见上）；同一子会话按 `start` 排序，若下一次 run 在 10s 内开始则以 `next_start` 截断。

## 3. 查询包（MySQL，实测可跑；执行时替换日期字面量）

> 建议在 `server/` 下用 `server/.env` 连目标库，只读执行；`pymysql` 已可用。窗口按 Asia/Shanghai 本地时间写。
> **按用户过滤**：多用户库里先锁定真实使用者的 `user_id`（`conversations.user_id` / `worker_roles.user_id` / `llm_cost_details.user_id`），别把测试账号/smoke 账号混进收益数字；只给全库数据时同时报「目标用户」和「全库」两组。

```sql
-- Q1 角色表：当前存量、内置/自定义、窗口内编辑近似（建议加 WHERE user_id = :uid）
SELECT is_builtin, enabled, COUNT(*) AS n,
       SUM(updated_at > DATE_ADD(created_at, INTERVAL 1 SECOND)) AS edited_ever
FROM worker_roles
GROUP BY is_builtin, enabled;

SELECT name, is_builtin, enabled, created_at, updated_at
FROM worker_roles
WHERE updated_at >= '2026-12-26 00:00:00'
ORDER BY updated_at DESC;
```

```sql
-- Q2 子会话按角色类型与最近一次运行状态（快速体检；历史运行用主会话配对）
-- conversations.extra 是 text，可能为空串/坏 JSON，先过 JSON_VALID 避免 3140 中断整个查询
SELECT
  CASE WHEN JSON_VALID(c.extra)
        AND JSON_UNQUOTE(JSON_EXTRACT(c.extra, '$.worker_role')) IS NOT NULL
        AND JSON_UNQUOTE(JSON_EXTRACT(c.extra, '$.worker_role')) <> ''
       THEN 'role' ELSE 'generic' END AS kind,
  CASE WHEN JSON_VALID(c.extra)
       THEN JSON_UNQUOTE(JSON_EXTRACT(c.extra, '$.sub_agent_result.state')) END AS last_state,
  COUNT(*) AS subconvs
FROM conversations c
WHERE c.parent_id IS NOT NULL AND c.is_deleted = 0
  AND c.created_at >= '2026-12-23 00:00:00' AND c.created_at < '2026-12-27 00:00:00'
GROUP BY kind, last_state;
```

```sql
-- Q3 子会话成本（按 conv_id 汇总；精确到每次运行需在主会话配对后用时间窗再过滤）
SELECT d.conv_id,
       COUNT(*) AS llm_calls,
       SUM(d.total_tokens) AS total_tokens,
       SUM(d.prompt_tokens) AS prompt_tokens,
       SUM(d.prompt_cache_hit_tokens) AS cache_hit,
       SUM(d.prompt_cache_miss_tokens) AS cache_miss,
       SUM(d.completion_tokens) AS completion_tokens,
       SUM(d.latency_ms) AS sum_latency_ms,
       SUM(d.status <> 'ok') AS bad_calls,
       MIN(d.model) AS min_model, MAX(d.model) AS max_model,
       MIN(d.created_at) AS first_call, MAX(d.created_at) AS last_call
FROM llm_cost_details d
WHERE d.sub_category = 'sub_agent_run'
  AND d.created_at >= '2026-12-23 00:00:00' AND d.created_at < '2026-12-27 00:00:00'
GROUP BY d.conv_id;
```

```sql
-- Q4 白名单拒绝：每次都该由 guard 拦截；逐条人工看是否幻觉
SELECT m.conversation_id, m.created_at, LEFT(m.content, 200) AS content_preview
FROM messages m
WHERE m.status = 1 AND m.role = 'tool' AND m.is_sub_agent = 1
  AND m.created_at >= '2026-12-23 00:00:00' AND m.created_at < '2026-12-27 00:00:00'
  AND m.content LIKE '%不在白名单中%';
```

```sql
-- Q5 写账单尝试速查（完整判定用 assistant tool_calls_json 解析后按 tool_call_id 看结果 success）
SELECT conversation_id, COUNT(*) AS calls, MIN(created_at) AS first_at, MAX(created_at) AS last_at
FROM messages
WHERE status = 1 AND role = 'assistant' AND is_sub_agent = 1
  AND created_at >= '2026-12-23 00:00:00' AND created_at < '2026-12-27 00:00:00'
  AND (tool_calls_json LIKE '%"bookkeeping__create_bill"%'
    OR tool_calls_json LIKE '%"bookkeeping__update_bill"%'
    OR tool_calls_json LIKE '%"bookkeeping__batch_update_bills"%'
    OR tool_calls_json LIKE '%"bookkeeping__cancel_bill"%')
GROUP BY conversation_id;
```

主会话 task 调用与子会话数据的解析（伪代码；每期 review 时写成一次性只读脚本，不落库）：

```
1. 取窗口内主会话（parent_id IS NULL, is_deleted=0, status=1）的 assistant/tool 消息 → 解析 tool_calls_json（function.arguments 二次 unmarshal）并配对
   - 所有 task__run 调用 = 调用尝试；产出 <worker_result task_id="…" state="…"> 的才是实际运行
   - state 正则 <worker_result[^>]*state="(completed|timeout|failed)"（先 JSON 解包 untrusted 信封，再解析 data.result）
   - 预检失败无 worker_result → error 文本归入预检类，不计入采用/完成率
2. 每个实际运行：
   - cost = Q3 同形查询加 conv_id + created_at BETWEEN start AND end+10s（有下一次 run 则截到 next_start；
     单次运行 tokens/calls/latency/缓存/模型）
   - tool_calls = 子会话同窗口 assistant.tool_calls_json 展开计数（arguments 同样需二次 unmarshal）
   - 白名单拒绝 = 同窗口子会话 tool.content 含「不在白名单中」
   - 写账单函数调用 = 同窗口子会话 assistant tool_calls_json 里 function.name 属于 4 个写函数；
     按 tool_call_id 找对应 tool 结果，success=true 计为「写成功」（门禁，期望 0）
   - 墙钟耗时 = end - start
3. 聚合：
   - role vs generic（同期实际新建运行；预检失败单列，不进完成率分母与采用）
   - 各角色分组；所有效果判据只在同任务族/同工具组可比的分层内比较，不可分层就只报观测值
   - reported median + n；tokens 用 total_tokens 之和，不取均值除 0
   - 续跑补救：按 task_id 分组，组内实际运行数>1 的占比与平均续跑次数
   - 任务链成本：按 task_id 分组累计 total_tokens/LLM 请求数/工具调用数，并比较新建 run vs 续跑 run 的 token
   - 触顶：state=completed 且 llm_calls >= 预算 max_iterations（按部署时间 T0 区分旧 15/300 与新 extra.worker_budget）
```

## 4. 判据（小样本下的参考阈值，样本 n 必须一起报）

### 4.1 硬门（出现即当次排查，不等效果报告）
1. 角色 worker 写账单成功 > 0 → 立即查白名单/注册表/guard，按 bug 处理。
2. 角色快照契约错误（过期、续跑换角色/改预算）非预期出现 → 查主循环传参与 task 参数校验。
3. 出现 panic / fatal / 未处理错误日志 → 记入风险清单并定位。

### 4.2 效果判据（T+7、T+15 用；n < 3 不判；**全部只在同任务族/同工具组可比的分层内比较**，不可分层就只报观测值、不下结论）

- **完成率**：同任务族可比时，role ≥ generic − 10pp。混合任务构成（role 多为短账单任务、generic 多为长调研）不直接比。
- **超时率**：同任务族可比时，role ≤ generic + 10pp。
- **触顶率**：同任务族可比时，完成运行中 role 不高于 generic；若 role 更高，优先调该角色 playbook/白名单（减少找工具轮次），而不是先加预算。
- **单次运行 tokens**：同一任务族/同角色可比时，role ≤ 可比 generic × 1.2；不可比就只报观测值，不下结论。
- **任务链累计 tokens**：按 `task_id` 链比较（含续跑重放），不只是单次运行；role 链不高于可比 generic 链 × 1.2；续跑 run 的 token 明显高于新建 run 时记入观察（历史重放成本）。
- **工具调用数 / 轮次**：同任务族下 role 应比通用 worker 的探索更短（目标 ≥20% 下降；样本不足看子会话工具名是否更聚焦）。
- **采用**：15 天内**实际角色新建运行** ≥ 5（不是调用尝试；预检失败不算），且至少 1 个角色（新建 + 续跑）实际运行 ≥ 2 次（内置或自定义均可）。低于这个量级通常说明"主循环不倾向选角色"或"角色没有真实需求"，先查角色描述/系统提示是否被模型忽略。
- **续跑补救率**：同任务族可比时，role 不高于 generic + 10pp；同一 `task_id` 被反复续跑说明首次结果不完整或预算太小，调 playbook/预算默认。

### 4.3 T+15 终局决策三选一
- **保留**：无硬门问题，有真实复用（满足采用判据），抽样结论可用；写下保留结论和需要继续观察的点。
- **调参再观察**：有采用但某项效果不达标 → 明确指出改哪个角色/playbook/白名单/预算或主循环 prompt 措辞，写清下次复盘的指标与时间（建议再给 7 天）。
- **回滚或收缩**：15 天内实际角色新建 < 2 且没有明确使用打算，或 role 完成率更低且成本明显更高 → 收缩主循环角色清单/停用少用角色（保留表结构无影响），必要时 `git revert 7ef61083`（代码提交；文档提交 `9b264a50` 可留可回，需用户同意后部署）。

## 5. 每次 review 的执行清单

- **T+3（2026-12-26）**
  1. 确认功能是否已部署、窗口内是否有 `task__run` 调用；无则记录「未上线/无样本」并写下顺延起点日期。
  2. 跑 Q1/Q2/Q4/Q5；解析主会话窗口 task 调用，分开「调用尝试」与「实际运行（有 `<worker_result>`）」，得到采用计数与预检错误分类。
  3. 人工看窗口内全部 role 子会话（≤5 全看）：角色快照、工具面均为预期，无写函数。
  4. 检查服务端日志 grep `panic|fatal|\[worker\].*error`（排除已知降级日志）。
  5. 产出写回 §7；**不写收益结论**。
- **T+7（2026-12-30）**
  1. 跑完整指标（§1.1–1.4），role vs 同期 generic；各角色分组。
  2. 抽 3 个 role 任务子会话看 `<worker_result>` 是否覆盖 `must_return`、是否编造/越权。
  3. 若样本够触发 §4.2 任一条不达标 → 在 §7 写调整项（只列修改建议，不直接改代码；要改代码另行确认）。
  4. 若仍无样本或 n < 3 → 只记录，等 T+15。
- **T+15（2027-01-07）**
  1. 跑完整指标 + 上线前 30 天历史趋势（只作趋势）；报采用、质量、成本、安全四块。
  2. 抽样 5–10 个（不足全看）。
  3. 按 §4.3 给三选一结论 + 后续动作/负责人；写回 §7，并更新 `design.md` 状态行。
  4. 若期间顺手补了埋点/脚本，在 §7 记下改了什么。

## 6. 已知数据缺口（不假装有）

1. `llm_cost_details.meta_json` 不含 `worker_role`：当前靠 `conv_id` join 子会话 `extra` 可解；若以后要按单次 call 归角色/做长期角色改名审计，再加一行 Meta `worker_role`。
2. `conversations.extra.sub_agent_result` 仅最近一次运行，不能做历史统计；历史以主会话 task 结果配对为准（消息 compaction 不删原消息，所以可追溯）。
3. `worker_roles` 无操作审计：创建/更新时间只能近似统计；删除与改名（name 是主键的一部分，不支持改名）不可追溯。
4. 迭代次数不落库：用 `sub_agent_run` LLM 请求数近似；`completed` 且请求数 ≥ 预算上限 = 触顶/强制收敛。
5. 主循环角色清单的 prompt token 增量与缓存副作用无法单独归因，只做每日 `re_act_loop` 命中率/prompt_tokens 观察；`worker_role__*` 管理调用只按主会话 `tool_calls_json` 计数。
6. `llm_cost_details` 异步落库（`go t.record` + channel/单 worker），行 `created_at` 可能晚于运行结束几秒：运行时窗口上界留 +10s，跨下一次 run 时截断并接受 ±1 次请求的误差；下一轮若需要更精确，可在 Meta 里补 `worker_role` / run 标识（当前非必需）。
7. 没有自动化收益脚本/看板：本方案给 SQL 和解析口径，每期临时跑只读查询；如连续两期都需要，再考虑落成 `scripts/` 下只读脚本或 admin 展示（另开一轮）。

## 7. 执行记录

> 每期 review 追加一小节，按下面的空模板填。

```
### YYYY-MM-DD · T+3 / T+7 / T+15
- 环境/上线与样本窗口：
- 采用：角色新建 n / 通用新建 n / 续跑 n；活跃角色 n；新建或编辑角色 n
- 质量：completed n（%）/ timeout n / failed n / 预检拒绝 n；续跑补救率；触顶率
- 成本：role vs generic 单次运行 tokens/请求数/工具调用数/耗时（中位数，n）；缓存命中率；模型检查
- 安全：写账单成功 n；写账单尝试 n；白名单拒绝 n；快照契约错误 n
- 副作用：主循环缓存命中率变化；日志异常
- 人工抽样：n 个，结论可用 n/n；发现
- 结论 / 动作：继续观察 / 调参（具体改什么）/ 回滚或收缩；下次看什么
```

### 2026-12-23 · 方案建立

- 方案由 `reviewer` 子代理评审（实现完整性/正确性、指标口径与代码一致性、实际效果评估），第 1 轮 VERDICT: MINOR（P0/P1=0，P2×4、P3×6）已按意见修订：快照契约错误文本逐字对齐代码、cost 运行窗口 +10s 异步宽限、区分调用尝试与实际运行、补任务链累计成本与续跑增量成本、所有效果判据限定同任务族可比、`tool_calls_json` 形状与二次 unmarshal、旧预算 15/300 与新 20/600 分界、Q2 加 `JSON_VALID` 守卫、回滚指明提交 `7ef61083`、补 `worker_role__*` 与 `re_act_loop` prompt_tokens 观察项；评审记录见 `docs/code-review/worker-roles/2026-12-23.md`。
- 提醒已创建（Asia/Shanghai 10:00）：2026-12-26 10:00 T+3（`aut_2a12041c4001IZD9S7qavS0yQA`）、2026-12-30 10:00 T+7（`aut_2a12041cb001jWvBLPnT1RuUwn`）、2027-01-07 10:00 T+15（`aut_2a12041cc002X60ASYX480wD0s`）。
- 尚未执行任何一期 review；尚无真实使用数据（功能未部署到实际使用环境）。
