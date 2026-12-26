# Worker 子任务：把重内容挡在主循环外

> 2026-12-13 · 基于「判断知乎回答」会话的线上数据分析 · 设计 + 实施 + 测试计划
>
> 状态：已定稿，待实施。本文是 `docs/design/worker-subagent/` 的唯一方案来源；讨论版 HTML 在桌面，不进 git。

## 1. 要解决什么

主循环的上下文不是被单条超大工具结果撑爆的，而是被 document / html / web / fs / 检索的**很多中等结果**逐步叠爆的。

「判断知乎回答」会话（`17d41bde-d3ca-4a45-9a8d-2d62cdabeebf`）实测：

| 项 | 值 |
|---|---|
| 总费用 | 8.71 元（当天全部约 10.1 元） |
| LLM 调用 | 331 次 / 90 个用户回合 |
| prompt | 60.1M tokens（平均 18.2 万/次，最大 43.9 万） |
| cache miss | 5.72M tokens → 5.72 元（67%） |
| 工具结果占 prompt | 39.6%；reasoning 28.8%；tool_calls 16.0% |
| 单条工具结果 | 中位 369 字符，p90 6,005，>50KB 仅 0.1% |
| 单次请求累计 | 中位 24,574 字符，p90 154,370 |
| 本会话单次请求累计 | 中位 85,305，p90 228,852，>50KB 占 85.9% |

结论：OpenCode 的「50KB 单条截断」对我们几乎不触发，不照搬；真正有效的是**把会膨胀的工具整体隔离到子上下文**，主循环只收 2–4k 的结论。

目标：

- 主循环平均 prompt 163k → 61k tokens（约 -62%）；
- 同类会话总费用降 ≥25%；
- 回答质量不下降；等待时间可接受。

不做什么：

- 不关闭思考（P1 已否决）；
- 不缩资源区（P2 已否决）；
- 本期不做累计预算/prune（P3 后 60k/40k 触发 0/304；40k/20k 仅省约 0.16 元，未计断缓存）；
- 不做 50KB/2000 行单条闸（我们的单条结果 0.1% 超 50KB、0% 超 2000 行）；
- 不改 plan 模式的只读工具集（本期只改 work 模式）。

## 2. 方案总览

```
现在：
主循环 document / html / web / 检索 / fs 写
  每次工具调用都把结果堆进主上下文（平均 16.3 万 token）

改后：
主循环 task + 小工具 + 只读 fs/shell（8k 上限）
  重内容只进 worker 子会话；主循环收 ≤4k 的 worker_result
```

一次任务链路：

```
用户：「把保利天悦四期补进台账」
→ 主循环判断要改文档，写结构化 brief + tools=["content"]
→ worker 读文档 → 局部改 → 验证 → 输出 <worker_result>
→ 主循环读结论，回复用户
```

worker 的中间过程（网页原文、文档全文、工具参数）留在子会话；主循环只看最终结论。需要更多细节时带 `task_id` 续跑同一个 worker，不重跑。

## 3. 一个通用 worker + 5 个工具组

不再按任务类型拆 `file_explore` / `file_edit` / `web_explore` / `user_context`，只有一个 worker，复杂度收在工具组里。

| 组 | 包含 | playbook 要点 |
|---|---|---|
| `content` | `document`、`html`、`web`、`image`（找图） | 纯调研只读（不把结果写成文档/页面）；先 outline/窗口再局部改；建/改了才返回 doc_id / artifact_id + changes，调研返回 key_facts |
| `retrieval` | `profile`、`unified_search`、`message_search`、`get_summary`、`event` | 先定域，多轮深挖；返回 key_facts + 来源 |
| `files` | `fs` 全量、`shell` | 先 glob/grep 定位，再 read；写操作会弹客户端确认；返回路径 + changes |
| `browser` | `browser`、`ui.ask_user`、`web`（search/fetch） | 默认只操作自己的 tab（ownerKind=mine）；用户明确要求/brief 指定 tabId 可用用户标签（读免费、首次写确认、不关闭）；先 web.search/fetch 再 browser.open；验证码/登录墙用 ask_user；返回 sources |

- `datetime` / `calculator` 对 worker 常驻，不算组。
- `bookkeeping` / `reminder` / `plan` / `agent` / `image_gen` 是主循环专属，worker 不能 enable。
- 主循环创建 worker 时只选组名，1–4 个；初始只下发这些组的完整函数定义。
- worker 可在自己的 `expose_tools.enable` 里再启用其他组（只限这 4 个；旧会话持久化的已下线 `logs` 组会被过滤）。enable 的返回体带该组 playbook，system prompt 不变。
- 组依赖客户端：`files` / `browser` 需要 macOS 客户端在线；其余纯服务端。客户端离线时选这些组直接报错，不空转。

## 4. task brief：主循环只说「要什么」

`task.run` 参数（不再有 `subagent_type` / 大段 `prompt`）：

| 参数 | 必填 | 上限 | 说明 |
|---|---|---|---|
| `description` | 是 | ≤60 字符 | 3–5 词标题，用于 UI / 子会话名 |
| `objective` | 是 | ≤500 字符 | 一句话说清要完成什么 |
| `constraints` | 否 | ≤10 条 × 200 字符 | 只改哪里、不要动什么、只读还是允许写 |
| `known_context` | 否 | ≤10 条 × 500 字符 | doc_id / artifact_id / URL / 事实；不放大段原文 |
| `must_return` | 否 | ≤10 条 × 200 字符 | 期望返回的重点；不填用默认契约 |
| `tools` | 是 | 1–4 个组名 | `content` / `retrieval` / `files` / `browser` |
| `task_id` | 否 | — | 复用同一个 worker |

超限直接返回参数错误，让主循环重写；**不静默截断**。`known_context` 是信任边界：主循环把大段原文塞进来会重新制造上下文膨胀。

服务端把 brief 包成 worker 的第一条 user 消息：

```xml
<task_brief>
  <objective>...</objective>
  <constraints><item>...</item></constraints>
  <known_context><item>...</item></known_context>
  <must_return><item>...</item></must_return>
</task_brief>
```

兼容旧调用：解析到 `subagent_type` 时按别名映射到组；`prompt` 仅在 `objective` 为空时作为 objective 兜底（仍受 500 字符上限）。

## 5. worker system prompt：服务端说「怎么做」

主循环不写 worker 的 system prompt，原因：信任边界、缓存稳定、可测试。

worker system prompt = 三段：

```
[base]
你是独立上下文的 worker；主 agent 看不到你的中间过程，只收最终结果。
一次只做一件事；不要向用户提问，除非任务必须（有 ui.ask_user 才用）。
优先用初始工具；需要更多工具时调用 expose_tools.enable，一次启用完，不要反复 enable。

[初始组 playbook]
content: ...
retrieval: ...
（只放初始 tools 里的组）

[输出契约]
<worker_result> ... </worker_result>
总长 ≤4000 字符。
```

- 初始组 playbook 固定；同一组请求的 system prompt 字节稳定，worker 内前缀缓存可命中。
- worker enable 新组时，playbook 放在 `expose_tools.enable` 的返回里，例如：
  `已启用 content/document。用法：先 document.get_document(id, char_offset/char_limit) 看窗口；修改用 update_document(id, old_text, new_text)；不要整篇重写；返回 doc_id + changes。`

## 6. worker_result：主循环只看结论

worker 最终输出固定 XML：

```xml
<worker_result task_id="..." state="completed">
  <summary>3-5 句话，≤300 字</summary>
  <artifacts>
    <!-- 可选，每项 type:id:title:action，最多 5 项 -->
    document:8ad5f082-...:《软东楼盘台账》:updated
  </artifacts>
  <changes>
    <!-- 写任务用；每行「目标 + 位置 + 一句话」，最多 10 行 -->
    doc:8ad5... 第二节价格表：新增 2 行，删除 1 行
  </changes>
  <key_facts>
    <!-- 检索 / 调研用；每行「事实 — 来源」，最多 10 行 -->
    保利天悦四期 2026 年成交 3 套 — doc:8ad5... 第二节
  </key_facts>
  <open_questions>最多 5 行；没有填「无」</open_questions>
  <failed>失败尝试 / 被拒写入；最多 5 行；没有填「无」</failed>
</worker_result>
```

| 字段 | 上限 |
|---|---|
| `summary` | 300 字符 |
| `artifacts` | 5 项 |
| `changes` | 10 条 × 100 字符 |
| `key_facts` | 10 条 × 100 字符 |
| `open_questions` | 5 条 × 100 字符 |
| `failed` | 5 条 × 100 字符 |
| 总长 | 4000 字符（含标签） |

服务端负责：

1. 从 worker 最终文本提取 `<worker_result>`；缺失时把原文当 `summary` 包成契约；
2. 按字段截断、XML 转义；总长超 4000 时截断并追加
   `[结果超长已截断，完整内容在子会话 <id>]`；
3. 完整原文留在子会话；主循环需要更多时带 `task_id` 继续问，不重跑。

`state`：`completed` / `timeout` / `failed`。超时/失败时用工具日志摘要填 `summary` 与 `failed`，不丢部分成果。

## 7. 主循环固定集：留什么、移什么

| 类别 | 工具 | 去向 |
|---|---|---|
| 调度 | `task` | 主循环（worker 入口） |
| 小工具 | `datetime`、`calculator`、`bookkeeping`、`reminder`、`record_memory`、`plan` | 主循环 |
| 本地只读 | `fs.glob`、`fs.grep`、`fs.read` | 主循环 + 8k 上限 |
| 命令 | `shell.run` | 主循环 + 8k 上限 |
| 图片生成 | `image_gen.generate_image`、`edit_image` | 主循环 |
| 智能体读 | `agent.list_agents`、`find_agent`、`bind_agent`、`unbind_agent` | 主循环 |
| 智能体写 | `agent.create_agent`、`update_agent` | 主循环 + 8k 上限 |
| 内容 | `document`、`html`、`web` | worker（content） |
| 检索 | `unified_search`、`message_search`、`get_summary`、`event` | worker（retrieval） |
| 图片检索 | `image.list_images`、`search_images` | worker（content） |
| 文件写 | `fs.write`、`fs.edit` | worker（files） |
| 渐进暴露 | `expose_tools` | 主循环移除；worker 内部保留一个组级 `expose_tools` |

硬规则：

- 主循环请求体不再出现 `expose_tools`；工具集固定，不再中途 enable。
- 主循环不再注入完整工具目录（目录原本占 prompt 4.7%）；工具定义随请求体下发，task 描述里写清组用途。
- 主循环的 `fs.read` / `shell.run` / `agent.create_agent` / `update_agent` 结果超过 8k 时按保结构 JSON 截断。
- plan 模式本期保持原样（只读工具全集），不在 P3 范围；后续若要统一，另开设计。

## 8. task_id 复用与旧类型迁移

- `task_id` 就是子会话 ID。复用 = 接着同一个子会话跑，worker 历史与已 enable 的组都还在。
- 工具组**只增不减**：复用时可传 `tools` 做并集；不能移除，也不能传 5 组之外的组。
- 同一 `task_id` 有进程内串行锁，文档编辑不会并发覆盖。
- 子会话 `Extra.WorkerTools` 存已启用组；旧数据没有该字段时按 `SubAgentType` 推导：
  - `web_explore` → `["browser"]`
  - `file_explore` / `file_edit` → `["files"]`
  - `user_context` → `["retrieval"]`
  - 空 / `worker` → 报错，让主循环重新发起
- 群组失效（worker 空闲太久或历史被截断）：新建一个并传当前摘要，避免「失忆还硬改」。本期不做自动失效检测，依靠 `task_id` 显式复用与历史预算。

## 9. 配置与回滚

- 不加新配置开关；行为由代码版本决定。
- 回滚：`git revert` 本分支合并提交；旧 4 类 subagent 的别名与旧子会话仍可读。
- 主循环隐藏工具名单是代码常量 `mainLoopServerTools` / `mainLoopClientWhitelist`，便于测试与后续调整。

## 10. 实施顺序

1. 设计文档（本文）。
2. worker 基础设施：通用 worker 类型 + 工具组 + worker 内 `expose_tools`。
3. 主循环改造：固定工具集、移除 `expose_tools`、更新 prompt 规则。
4. task 工具改造：结构化 brief、worker_result、task_id 复用、旧别名。
5. 单测 + mock 集成 + 真实链路冒烟 + A/B（成本/质量）。

## 11. 测试计划

### 11.1 单测（`make ci` 必绿）

| 测什么 | 断言 |
|---|---|
| 工具组映射 | 5 组 → 工具/函数表；旧别名映射 |
| brief 校验 | objective 空/超 500、constraints >10、must_return >10、tools 0/6 → error，不截断 |
| task_id 复用 | 已存组 + 本次并集；移除组、组外工具 → error |
| worker system prompt | 只含初始组 playbook；enable 返回新组 playbook；enable 幂等 |
| 主循环固定集 | work 模式请求体没有 document/html/web/unified_search/expose_tools/fs.write |
| worker_result | 字段截断、总长 4000、超限附子会话 id、XML 转义 |
| 成本记账 | worker 调用记 `main_chat/sub_agent_run`、ConvID=子会话、不重复 |
| 兼容 | 旧 `subagent_type` 别名、旧 task_id resume 不炸 |
| 结果上限 | 主循环 fs.read/shell.run/agent 写结果 8k 保结构截断 |

### 11.2 mock 集成（sqlite + mock LLM）

- 完整 worker 循环：请求体（system prompt / tools / brief）→ tool_call → 最终 envelope。
- 动态 enable：第 1 轮只有初始组；第 2 轮 enable；第 3 轮请求体含新组工具且旧工具不消失。
- 不泄露重内容：worker 返回 20k 文本 + 文档正文 marker；主循环后续请求搜不到 marker，只有 ≤4k envelope。
- 落库：子会话 parent_id、worker 消息、tool_call_log、浏览器 tab 清理。
- 工具定义字节稳定：同输入两次构建序列化一致。

### 11.3 真实链路冒烟（dev）

5 类任务各一次：文档编辑、HTML 修改、检索回忆、浏览器调研、文件探索。检查 SSE、子会话落库、成本行、日志无报错。负向：主循环要 document 应走 task；worker 要组外工具应报错；同 task_id 续跑。

### 11.4 A/B（真钱，需用户确认）

同一批 5 个固定任务、同模型、同环境，旧代码 / 新代码各跑一次；指标从 `llm_cost_detail` / `conversation_usage` 拉。验收：主循环 prompt 总和 -50%，整任务费用 -25%，must_return 齐全，质量人工对照不差于旧版。n=5 为方向性验证，波动大重复两轮取中位。

### 11.5 UI 验收

worker 协议影响 SSE `subagent` 事件与 task 卡片。用户在场 → 手工清单；离场 → `run_uitest.sh --ship`；release 前 `--regress`。开工前确认 `--regress` 的 API 工具旅程是否依赖被移走的工具。

## 12. 风险与取舍

| 风险 | 说明 | 应对 |
|---|---|---|
| worker enable 断缓存 | worker 中途加工具会改 tools 数组，前缀缓存断一次 | worker 上下文小、生命周期短；prompt 要求开始时一次 enable 完 |
| 主循环选错组 | worker 可 enable 补齐，但多一次 schema 变更 | task 描述写清 5 组；默认 content |
| 短读延迟 | 文档/检索全走 worker，简单问题多 2–5 秒 | 先激进版跑真实任务；必要时再加 3k 窗口的只读 peek |
| worker 成本 | 每个 worker 有自己的 system prompt + schema | task_id 复用、一次 enable 完、结果 2–4k |
| 数据边界 | 5 个组都能读用户数据 | 同一 user 内可接受；worker 不能 enable 主循环专属工具 |
| 旧 task_id 兼容 | 旧类型没有工具组字段 | 别名映射；旧子会话按类型推导组 |

## 13. 待定 / 不在本期

- 累计预算/prune（P3 后先不做）；
- 50KB/2000 行单条闸（不适用）；
- plan 模式工具集是否也收窄（本期不动）；
- worker 群组自动失效检测（本期不做）；
- 真实 A/B 需要用户确认预算后执行。

## AGENTS.md 影响

- `python3 scripts/check-agents-md.py` 当前报 `[STALE] Tool 表写了 expose_tools，源码没有该工具`；release 收口时删除该行并把「渐进式工具暴露」段改为「主循环固定工具集 + worker 组级 expose」。

- 「Tool 系统」：`task` 从 4 类子 agent 改为通用 worker + 4 工具组（`logs`/`user_action_log` 已随活动埋点下线）；主循环不再有 `expose_tools`；document/html/web/检索/image 检索/fs 写归 worker。
- 「架构 · 一次聊天」：主循环工具集固定；worker 动态组启用。
- 「数据模型」：`ConversationExtra` 新增 `worker_tools`。
- 「配置」：`subagent.user_context_enabled` 的语义从「注入 user_context 触发规则」变为「注入 retrieval worker 触发规则」。
- 「SSE 事件」：无新增事件；`subagent` 事件继续复用。

## 14. 实施记录（2026-12-13）

### 14.1 代码落点

- `server/internal/agent/worker.go`：5 组定义 + playbook + 组校验/并集 + 工具定义 + worker 内 enable + `worker_result` 规范化。
- `server/internal/agent/main_loop_tools.go`：主循环固定工具集与 8k 结果上限。
- `server/internal/agent/subagent.go`：`RunSubAgent` 改为通用 worker；task_id 复用与旧类型映射；保留历史/锁/事件/标签清理。
- `server/internal/agent/mini_react.go`：`SubAgentExt.EnableWorkerTools` + `expose_tools.enable` 拦截，动态合并工具/客户端工具/白名单。
- `server/internal/tool/task.go`：结构化 brief、参数 caps、worker_result 原样回传。
- `server/internal/agent/orchestrator_react.go` / `orchestrator_tools.go` / `promptbuilder`：work 模式固定工具集、移除主循环 expose_tools、固定结果上限、prompt 规则改写。
- `server/internal/tool/expose_tools.go` 删除；`expose_tools` 仅存在于 worker 内部（agent 层动态注入）。
- `client/xHelper/.../SubagentResultParser.swift`：支持 `<worker_result>`（带属性）与 changes/key_facts/failed；`ShellCommandParser` / `ShellToolProvider` 文案改指 task 工具组；前端 `SubAgentTab` 增加 worker 标签。
- `client/xHelper/scripts/uitest/tests/test_agent_journeys.py`：API 工具旅程改为 task 工具组协议。

### 14.2 与最初设计的差异

- `worker_result` 增加 `task_id` / `state` 属性，便于主循环续跑与展示；字段与总长限制不变。
- worker 单条工具结果上限固定为客户端注入预算（约 20KB），避免运行中 enable files 后读页被旧预算截断。
- plan 模式保持原只读工具集不变（本期不缩）。
- task 的 browser / content 组结果包不可信信封；taint 写门控已于 2026-12-14 拆除（见 `docs/design/browser-agent-hardening/design.md`）。
- 主循环仍保留 `bookkeeping` / `reminder` / `record_memory` / `plan` / `image_gen` / `agent` / `datetime` / `calculator` / `task` / `fs` 只读 / `shell.run`；完整工具目录不再注入 prompt。

### 14.3 已验证

- `cd server && make ci`：绿；覆盖率 83.65%（阈值 80%）。
- `cd server && go build ./... && go vet ./...`：通过。
- `cd front-end && node --test "src/**/*.test.js"`：100 通过；`vite build`：通过（worktree 缺 node_modules，临时软链主 worktree 依赖）。
- `cd client/xHelper && swift test`：通过（含新增 worker_result 解析用例）。
- 真实链路冒烟（`APP_ENV=test` + 独立 SQLite + 真实 LLM）：主循环只下发 8 个工具；`task.run(tools=["retrieval"])` → worker 6 轮检索 → `<worker_result>` 回填 → 主循环正常回复；子会话与完整结果落库；日志无报错。
- UI 门首轮 69/70：journey_02 仍用旧 `document` 提示词导致失败；同步改为 `task(tools=["content"])` 后复跑通过。复跑中又发现 content task 被自身组预扫误 taint，导致 worker 的 document 写被拦；已改为 task 只继承本批之前 state + 非 task 不可信来源，并补测试。
- UI 门全量复跑：`--ship` exit 0，pytest 70 passed / 15 deselected；报告 `.opencode/html/uitest-p0b/20261213-235509/report.html`。

- 评审：第三轮 VERDICT PASS；无 P0/P1/P2。两个 P3（旧测试名与新 guard 相反、执行 guard 未叠加 `subagent_only_client_tools`）已顺手修掉。

### 14.4 未验证 / 待办

- 真实 A/B（旧代码 vs 新代码，5 任务 × 2）未跑：需要用户确认预算（预计约 10 元）。
- UI 验收门：已跑 `--ship`，70/70 通过（见 14.3）。
- `--regress` 的 9 条 API 工具旅程已改协议（document/html/检索/子任务改 task 工具组），但尚未在真实 LLM 下重跑。
- worker 运行中 enable 的 mock 集成已测；真实任务里跨组 enable 尚未触发。

## 15. 后续变更（2026-12-14）：worker 产物出卡 + 流断线兜底

### 15.1 问题

- worker 的 `document` / `html` 写发生在子会话，主循环只收到一条 `task` 的 `tool_result`：
  - 客户端卡片是在主循环 `tool_result` 里识别 `document.create/update`、`html.create/patch` 生成的；
  - 服务端 `done.artifacts` / 消息 `artifacts_json` 也只认主循环的 `html` 结果。

  结果：文档卡、灵阅卡全部消失，重载后也没有。
- Swift 续传流若以 HTTP 200 正常关闭但没收到终帧（续传恰好错过 `error`/`done`），
  `SSEClient` 只在传输错误/非 2xx 时回调，`ChatViewModel` 会永远停在流式态。

### 15.2 协议：task 结果带 writes（事件专用）

- `tool.WorkerWrite`：`kind(document|html)`、`id`、`action(created|updated)`、`title`、
  `tags(*string)`、`preview(≤200 字)`、`summary`。
- `RunSubAgent` 从真实 `ToolCallLog` 提炼：只认成功的写；同 id 后写覆盖（title/tags/preview/summary）；
  读操作、失败结果、坏 JSON 跳过；单任务最多 20 条。
- `tool.Result.Writes` 带 `json:"-"`，不进 LLM 上下文与落库；只由 `toolResultEvent` 顶层 `writes` 下发
  给客户端（`data` 与旧字段逐字节不变）。
- 主循环 `artifactRefsFromResults` 认 `task` 的 html writes → `done.artifacts` + `artifacts_json`
  （消息表仍只存 `{id,type}`，读时 `attachArtifacts` 展开）。
- 客户端：Swift 在 `task` 的 `tool_result` 里复用 `DocumentArtifactProducer` / `appendArtifactRef` 出文档卡/灵阅卡，
  worker 改灵阅页时右栏已打开则静默重拉；Web 无需改（`done.artifacts` 已覆盖灵阅卡）。

### 15.3 断线兜底

- `SSEClient.onComplete`：2xx 正常关闭且本次流未派发过终帧（`done`/`error`/`idle`/`reset`）时回调。
- `ChatViewModel`：turn 仍活跃 → `handleStreamEnded(reload: true)`（提示「连接中断，已重新加载」）。
- LLM 错误路径不补裸 `done`：避免 controller 的 `mergeTitle` 为错误提示多跑一次标题生成；
  `error` 仍是终帧，2xx 半途关闭由 `onComplete` 兜底。
- `ChatWireCore` 合并原 `SSELineDecoderCore`（SSE 切行/拼事件/连接层同一 target）。

### 15.4 验证

- `cd server && make ci`：exit 0，覆盖率 83.70%。
- `cd client/xHelper && swift test`：exit 0；macOS `swiftc -typecheck`：exit 0。
- UI journey 02（一次 `task(content)` 建文档 + 灵阅）：两张卡 AX 标识都出现、`artifacts_json` 可读；
  报告 `.opencode/html/uitest-p0b/20261214-104335/report.html`。
- 故障注入 E2E（临时钩子丢弃终帧，测完已删除）：客户端收尾日志出现、回到 idle；
  报告 `.opencode/html/uitest-p0b/20261214-104708/report.html`。
- 安全档 UI 套件（`run_uitest.sh --dev-server`）：59 passed / 26 deselected，exit 0；
  报告 `.opencode/html/uitest-p0b/20261214-104752/report.html`。
- 故障注入首次跑失败是测试断言写错（空输入时发送键本就 disabled），改为断言「流式态下不存在的 `chat.send` 重新出现」后通过；
  产品侧行为首次即正确。
- 未验：完整 `--ship`（侵入用例）在用户在场时未跑；iOS typecheck 未跑（改动均为共享纯逻辑）。

## 16. 后续变更（2026-12-15）：browser 组挂 web + 用户标签规则

- 仍保持 5 个工具组不变；`browser` 组 `serverTools` 增加 `web`（search/fetch），客户端仍 `browser` + `ui.ask_user`、`requiresClient=true`；`content` 组仍含 `web`；`content` + `browser` 同时启用时 `serverSet`/`mergeToolDefs` 去重不会出现两份 `web`。
- `browserPlaybook` 改为：默认只操作本任务自己的标签（`list_tabs` 的 `ownerKind=mine`）；用户明确要求使用其标签或 `task_brief` 指定用户标签页 tabId 时直接用该 tabId（读免费、首次写/交互弹一次授权确认、同一对话内该标签免再确认、不关闭用户标签）；搜索/查资料先 `web.search` 再 `web.fetch`，只有需要 JS 渲染/登录态/交互才 `browser.open`，不默认打开搜索引擎结果页。
- 主循环函数级白名单只放行只读 `browser.list_tabs`（用于取 `ownerKind=user` tabId 写进 `task.known_context`）；其余 browser 函数与写操作仍不可见/不可执行，plan 模式继续拦 `list_tabs`。
- 用户标签写授权客户端缓存粒度改为 `(父对话 conversationId, tabId)` 对话级，首次确认仍 mandatory 优先 fullTrust。见 `docs/design/mac-apps/browser-user-tab/design.md`。

## 17. 后续变更（2026-12-21）：主循环能力目录与 worker 组单一事实源

- 主循环「工具使用」段改为注入由 registry 生成的层级能力目录（`### 通过 task 使用的工具组` → `#### 组（组说明）` → `- 工具：Catalog().ShortDesc`，无函数名/参数 schema），主循环请求体工具集仍固定；plan/work system prompt 字节一致。见 `docs/design/tool-capability-catalog/design.md`。
- worker 组的 server 工具成员不再由 `workerGroupSpecs[].serverTools` 手写，改由 `tool.CatalogEntry.Groups` 推导（registry `WorkerToolsForGroups`）；`WorkerGroupMeta` 持有 Label / RequiresClient / ClientWhitelist / ClientTools，`workerGroupSpecs` 只留 playbook。新增/修改工具能力只改工具自身 `Catalog()`，启动校验（`ValidateAll`，含 `InitAgents` 注册 `task` 后二次校验）防漂移。
- `browser` 组的 `web` 成员由 `web.Catalog().Groups = ["content","browser"]` 决定（原 §16 的 `serverTools` 描述已迁移到 `CatalogEntry.Groups`）。
- `subagentPriorityRule` / `TaskTool.Description` 清理手写能力枚举；`profile` 补齐 `Catalog()`（hidden 但 worker 可见并在目录列出）。无 schema/配置/DB/执行语义变更。

## 18. 后续变更（2026-12-22）：主循环函数级白名单（列表/查目录函数回迁）

- 主循环请求体在固定 11 工具之外，直接下发 `document`（`query_documents` / `list_documents` / `list_tags`）、`html`（`list` / `list_tags`）、`image`（`list_images` / `search_images`）的函数级白名单；正文读取与写函数、`web`、检索类仍只在 worker。见 `docs/design/main-loop-list-tools/design.md`。
- 单一事实源在 `tool.MainLoopPartialFuncs`（`tool/main_loop.go`）：请求体 `PartialMainLoopToolDefs()`、执行层 `MainLoopAllowsServerFunc`、能力目录直接调用行共用同一 helper；`ValidateAll` 增加 `ValidateMainLoopPartialFuncs`（函数存在且只读，违规 panic）。
- 执行层 guard `mainLoopAllowsServerTool(tool, func)` 支持部分函数；显式传参的测试调用点同步更新。worker 工具集 / playbook / `expose_tools` 不变。
- 同步下线已退役的 `note` 工具（删 `appinit/tools.go` 注册与 `tool/note*.go`，清理 `tool_excludes: [note]`）；`unified_search` 的 note 检索域与 `record_memory` 不变。

## 19. 后续变更（2026-12-22）：worker push_card 出卡与 action=pushed

- `WorkerWrite.Action` 契约扩展 `created | updated | pushed`；`collectWorkerWrites` 认 `document.push_card` / `html.push_card`（权威 title/tags/preview、title/summary），纯 push 与真实写分池上限（真实写 20、纯 push 10），合并后再筛选；`contentPlaybook` 增加已有文档/灵阅推卡引导。详见 `docs/design/push-card/design.md`。

## 20. 后续变更（2026-12-23）：worker 角色 / 只读 bookkeeping 组 / 预算参数化

- 新增 `worker_roles` 表（`model.WorkerRole`，按用户隔离；内置 `researcher` / `ledger_keeper` / `doc_builder` / `bookkeeping_review` 由用户创建事务与启动 `SeedBuiltinRoles` 补齐）；LLM 通过主循环固定工具 `worker_role`（`list_roles/get_role/create_role/update_role/delete_role` + 只读 `inspect_tools`）管理角色，plan 模式只放行只读函数。详见 `docs/design/worker-roles/design.md`。
- worker 工具组从 4 组扩为 5 组：末尾新增只读 `bookkeeping` 组（组级 `ServerFuncWhitelist` fail-closed，仅 7 个只读函数；`BookkeepingTool.ShortDesc` 标注 worker 只读、写账单仅主循环）；通用 worker 的 `expose_tools` 也只能拿到只读子集。
- `task.run` 新增 `role`（与 `tools` 互斥）、可选 `max_iterations` / `timeout_seconds`；schema `required` 改为 `["description","objective"]`；新建/续跑解析后的角色配置与预算写入子会话 `ConversationExtra`（`WorkerRole` / `WorkerRoleSnapshot` / `WorkerBudget`），续跑只读快照不查角色表；角色 worker 使用角色版 base prompt、不下发 `expose_tools`、模型固定 Flash、`reasoning_effort` 角色默认 low 且不继承全局。
- 预算配置默认 `explore_max_iterations=20` / `explore_timeout_seconds=600`，新增硬上限 `max_iterations_limit=40` / `timeout_seconds_limit=1800`（`config.yaml` 与 `config.dev.yaml` 同步）；优先级 task 显式 > 角色默认 > 全局默认，超限报错不截断。
- 主循环 system prompt「工具使用」段新增用户启用角色清单（`BuildOptions.WorkerRoles`，按 name 排序、单行描述、plan/work 字节一致）；`Orchestrator` 新增必需依赖 `WorkerRoleRepo`（每轮 Run 查询一次，失败 log 降级无角色节）。
- `workerExposeDef` 描述/enum 由 `WorkerGroupOrder` 生成；`ValidateWorkerGroupSpecs` 断言各组 playbook 非空。

## 21. 后续变更（2026-12-25）：worker 工具组新增 `mcp`（客户端 MCP）

- `model.WorkerRoleGroupMCP` 末尾加入 `WorkerRoleGroupOrder`，`WorkerRoleGroupsMax` 4→...→6；`tool.WorkerGroupMetas[mcp]` 声明 `RequiresClient=true`、`ClientWhitelist={"mcp": nil}`、`ClientTools` 仅 4 个元工具（`list_tools/search_tools/describe_tool/call_tool`，`result_read_more` 为通用只读函数）；`task.tools` / 角色 `groups` 上限与 schema 文案更新为 **1–6**。
- `agent.workerGroupSpecs[mcp]` 新增 `mcpPlaybook`；Worker 工具目录/执行层白名单对 `mcp` 按客户端组处理（主循环不直连、plan 拒绝、worker 首次调用走固定元工具）；主循环能力目录与 `inspect_tools` 同步出现 `mcp` 段。
- 详见 `docs/design/mac-apps/client-mcp/design.md`。

## 22. 后续变更（2026-12-26）：worker 纯调研不再顺手落文档

- `content` 组 playbook 加「纯联网/检索调研只读」：不把查到的内容写成文档或 HTML/灵阅页，只有 brief 明确要求时才 create；返回契约改为「建/改了才返回 doc_id/artifact_id + changes，调研返回 key_facts」。
- `task` 描述拆分范式第 3 步、`subagentPriorityRule` 同步改为「汇总（回复用户）」，写明写文档/生成 HTML 仅在用户明确要求时做。
- 详见 `docs/bugs/103-worker-research-auto-document.md`。
