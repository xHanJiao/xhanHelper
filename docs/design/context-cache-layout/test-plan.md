# 测试计划：上下文缓存友好布局（Event 资源区 / Message Extra / Compaction Resource Snapshot）

> 2026-12-19 · 配套设计：`docs/design/context-cache-layout/design.md`
> 状态：**测试计划已定，尚未开发**。
> 硬门禁：**新增/核心改动代码单测覆盖率 ≥ 90%**；注入、重放、compaction、工具修复场景必须由单测直接覆盖，真机/E2E 只做兜底验证。

---

## 1. 测试分层与执行顺序

| 层 | 内容 | 何时跑 | 通过标准 |
|---|---|---|---|
| L1 单测 / 契约 / golden | 新布局、字节稳定、schema、collector、promptbuilder、event/tool | 开发中持续 + `make ci` | 全绿；新增/核心改动代码函数级覆盖 ≥90% |
| L2 离线模拟 | 用本地 dump 重放历史请求，对比新旧布局 miss/成本/大小 | 开发后、真机前 | 指标符合预期、无异常增长 |
| L3 Mock E2E | 隔离 dev 实例 + 脚本化 LLM / HTTP 级端到端 | 开发后自动化 | 注入→重放→compact→渲染全链路通过 |
| L4 真机 smoke | 真实 LLM + 隔离 dev 实例少量对话 | 今晚用户离开电脑后 | 真实缓存命中/落库/compaction 与预期一致 |
| L5 回归门禁 | `make ci` / `make ci-frontend` / `swift test` / AGENTS 对账 | 开发后 + release 收口 | 全绿；前端/Swift 仅改动时跑对应测试 |

---

## 2. 覆盖率口径与统计方法

- **总门槛** `make ci` 覆盖 `COVER_MIN=80%` 继续满足，但这不是本设计验收标准。
- **核心新代码门槛：≥90%（函数级）**，统计范围：
  - `server/internal/agent/msg_extra.go`
  - `orchestrator_context.go`、`orchestrator_history.go`、`history_loader.go`
  - `ctxflow/resource_zone.go`、`ctxflow/blocks.go`、新增/改动的渲染与预算函数
  - `retrieval/event_source.go`、`retrieval/memory_source.go`、`tool/event.go`
  - `promptbuilder/*` 新增 ResourceProvider / BuildDefaultResource / 合并渲染
  - `compaction.go`、`compaction_tail.go`、新增 resource collector / merge / cap 文件
  - `main_loop_tools.go`、`client_tools.go`、`orchestrator_react.go`、`mini_react.go`、`worker.go`、`tool/task.go` 改动部分
  - `config/config.go` 新增配置解析/默认值/覆盖
- 方法：`TZ=UTC go test ./... -count=1 -coverprofile=data/coverage.out`，再用 `go tool cover -func=data/coverage.out` 过滤上述文件/函数，输出逐文件覆盖率报表；**未覆盖行逐条写原因**（只允许纯接线/常量/不可达防御分支，业务分支必须补测试）。
- 断言口径：返回錯誤/成功、落库行、序列化字节 SHA-256、树/参数裁剪结果、日志存在性；禁止「调用不报错」式空测。

---

## 3. L1 单测 / 契约测试清单

### 3.1 字节稳定与重放（T-REPLAY）

| ID | 测试 | 断言 |
|---|---|---|
| T-REPLAY-01 | user 信封渲染确定性：同一 `message.extra.resource_inject` 重复 render | 输出字节 SHA 完全相同；`xml_context` 快照与 render 一致 |
| T-REPLAY-02 | 冻结快照不随 DB 变化：render 一条已发消息后，修改/删除 memories/events/profile、新增事件，再重放历史 | 旧消息字节 SHA 不变；新消息才变化 |
| T-REPLAY-03 | 历史重放路径全覆盖：主循环 / worker / plan↔work / tool call+tool result / compaction checkpoint + tail / worker resume | 每条路径重放的消息内容与发送时快照字节一致；仅追加新消息 |
| T-REPLAY-04 | 新旧兼容：上线前无新格式的旧 user 消息走 legacy 简化重放；新消息走冻结信封 | 旧消息不变、新消息字节稳定；不报错 |
| T-REPLAY-05 | tool 消息投影/untrusted 信封/raw_id 指针重放 | 字节稳定，不被二次改写 |
| T-REPLAY-06 | JSON/XML 序列化确定性：乱序输入、map 遍历、时间格式 | 多次构建请求 SHA 一致 |

### 3.2 编码与渲染（T-FMT）

| ID | 测试 | 断言 |
|---|---|---|
| T-FMT-01 | XML 顶层分块 + 紧凑行格式 golden | 输出固定字节；无 score/mode/memory_count/updated/date 冗余属性；events 近期(index 前)分组、`- 标题 [event:id]`、`摘要：`、缩进记忆行格式正确且不输出 memory id |
| T-FMT-02 | 标签开销对比基准（可选 benchmark） | 记录字符数，紧凑格式明显低于旧 XML |
| T-FMT-03 | 特殊字符转义/换行/空字段/多行 summary | 渲染稳定、可解析、不破坏外界 tag |
| T-FMT-04 | 排序确定性：events 固定顺序、memories 按 `(created_at,id)` | 同输入不同顺序结果字节一致 |

### 3.3 Event 注入与保留期（T-EVT）

| ID | 测试 | 断言 |
|---|---|---|
| T-EVT-01 | retention：`last_memory_at` 365 天过滤；`<=0` 关闭；NULL 回退 created_at；pinned 豁免 | 对应事件是否出现在 system 资源列表/注入；过期非 pinned 不出现 |
| T-EVT-02 | 无条件形态：recent-14 → summary+最近3；老 event → id+title index | system 资源段内容正确；不注入细节 |
| T-EVT-03 | hit event：query 命中现有阈值/字面标题命中；recent-14 事件仅额外 memories（扣除 system 已有3条）；old index 事件带 summary+命中记忆 | 写入当前 user 消息 `resource_inject`（kind=event, reason=hit），内容/去重正确 |
| T-EVT-04 | 自由记忆 relevance：维持现有 decay/threshold/quota；只来自 event_id IS NULL | 写入 kind=memory reason=relevance；阈值行为与旧逻辑一致（回归锁） |
| T-EVT-05 | pinned 首包：recent-14 vs index 两种形态；`reason=pin` 写在注入承载消息（tool/user）extra | 首包内容正确、不含 system 已有重复内容、不重复写 |
| T-EVT-06 | pinned 后续新增记忆：`reason=pin_delta` 只写未投递 delta；已投递不重复；历史可重放 | 多轮测试：第二轮不重复、新记忆只出现一次 |
| T-EVT-07 | pinned 详情不每轮重复：连续多轮请求 | 小资源区不重复出现已投递记忆；历史仍可见 |
| T-EVT-08 | event.get 工具结果：不进当前 user 小资源区；tool 消息 extra 记录结构化快照（reason=event_get）供 compaction | tool 内容可见、user XML 不重复、extra 可被 collector 读取 |
| T-EVT-09 | event.enable/disable 状态变化与 EventFocus 跨窗口 | 状态写入正确、保留规则生效；窗口/新 session 行为符合设计 |
| T-EVT-10 | 主循环固定工具集含 `event`；plan 只读 `get/list/search` 拦截写函数；work 允许 `enable` | 工具列表/执行白名单/错误返回断言；prompt 规则文案更新断言 |
| T-EVT-11 | 15 个 active event → `index` 列表紧凑格式 / retention 变更导致 system 变化 | 变化仅发生在预期边界；golden 验证 |

### 3.4 Message Extra schema（T-EXTRA）

| ID | 测试 | 断言 |
|---|---|---|
| T-EXTRA-01 | v1 序列化/反序列化：event pin/pin_delta/hit/event_get、memory relevance 全字段 | round-trip 相等；空 entries 省略；字段命名稳定 |
| T-EXTRA-02 | 与现有 `MsgExtra` 字段合并：providers/usage/window_size/session_start/no_merge 不丢 | 写入/读取 resource_inject 后旧字段保持不变 |
| T-EXTRA-03 | 非法输入：缺 event_id、空 memory id、空 text、非法 kind/reason、未知 v、损坏 JSON | 明确错误/日志；不静默清空/覆盖；行为符合设计（单条跳过 vs 关键失败） |
| T-EXTRA-04 | 多 entry 同 memory_id 去重（单条消息内） | 只保留一份，顺序稳定 |
| T-EXTRA-05 | 大小统计日志：entry 数/字符数（第一周不设上限） | 日志字段/hook 输出正确，可观测 p50/p95/max |

### 3.5 PromptBuilder / System Prompt（T-PB）

| ID | 测试 | 断言 |
|---|---|---|
| T-PB-01 | `BuildDefaultResource` 快照内容：profile + recent-14 + index + retention/pinned 豁免规则 | 与预期快照完全一致（golden） |
| T-PB-02 | 首次 compaction 基线一致性：`BuildDefaultResource` 渲染 == 无 checkpoint 时 `Build` 的 system 资源段 | 字节级相等 |
| T-PB-03 | checkpoint `resource_extra` 合并：fresh default 优先、额外 memories 并集去重、排序稳定 | 渲染结果正确；重复输入幂等 |
| T-PB-04 | plan/work 同 resource snapshot 下 system prompt 字节相同；模式提示仍在 user 消息 | SHA 相等 |
| T-PB-05 | worker 路径不注入主会话资源 | worker system prompt 不含 profile/events |
| T-PB-06 | 异步更新 system 变化：profile/event summary/last_memory_at 改变 | 仅下一次 Build 内容变化；同输入字节稳定 |

### 3.6 Compaction（T-COMP）

| ID | 测试 | 断言 |
|---|---|---|
| T-COMP-01 | 首次 compaction 基线 = builder default + 扫描**会话起点→through** 的所有 message extra（2026-12-20 后续变更：去掉 session 起点限制） | snapshot 内容正确；不含 pinned 额外（除非 message extra 有） |
| T-COMP-02 | 后继 compaction：prev `resource_extra` 继承 + `(prev.through, through]` 新 message extra 合并 | 旧资源保留、新资源追加、无重复 |
| T-COMP-03 | 扫描覆盖 user/assistant/tool 消息 extra；包含 tail 区间（keep_from..through） | tail 内注入资源进入新 snapshot（不丢） |
| T-COMP-04 | 去重与覆盖：同 event_id/memory_id 多来源（pin/hit/pin_delta/event_get）按消息坐标后写覆盖；确定性排序 | 结果唯一、顺序固定、重复运行字节一致 |
| T-COMP-05 | 不做 DB 补齐：pinned 无 message extra → snapshot 无该记忆；旧消息无 extra 不报错 | 明确断言无 DB 查询依赖；旧 compaction `resource_extra=NULL` 回退 builder default |
| T-COMP-06 | 上限与裁剪：单 event 20、free 20、events 200、渲染 50000 runes | 超出按优先级裁；不截断单条正文；裁剪确定性；日志记录 dropped 数 |
| T-COMP-07 | 摘要校验：空内容、tool_calls、finish_reason length/max_tokens 失败不落行；缺 heading nudge 一次；包装剥离；truncate 32000；失败冷却 | 与现有行为一致；写库结果/错误正确 |
| T-COMP-08 | `tokens_after` 计入 resource_extra 渲染大小；阈值/自动跳过逻辑 | tokens_after 数值断言；auto skip 条件正确 |
| T-COMP-09 | 摘要 prompt 规则：system `<profile>/<events>` 不抄进摘要（prompt 文本断言 + mock 校验） | 输出不含运行时资源标记 |
| T-COMP-10 | compaction 后请求渲染：system 带合并资源、checkpoint summary+tail、旧 messages 未改 | 请求字节 golden；DB 行无 UPDATE/DELETE 旧消息 |
| T-COMP-11 | 异常：prev resource_extra 损坏 → compaction 失败并走冷却；message extra 损坏 → 日志计数/跳过或按设计失败 | 错误路径断言、不落坏行 |
| T-COMP-12 | 链式多次 compaction（≥3 次）幂等/继承/裁剪 | snapshot 不抖、重复跑结果一致 |

### 3.7 工具修复（T-TOOL）

| ID | 测试 | 断言 |
|---|---|---|
| T-TOOL-01 | worker 强制收敛轮：tools 数组与上一轮字节完全相同；末尾追加收敛指令；模型仍调工具时执行层拒绝并返回错误/再收敛 | 请求 JSON tools SHA 相等；不再出现 `Tools:nil` 大 miss；结果有最终文本 |
| T-TOOL-02 | 主循环客户端工具 canonical 定义：带/不带/乱序/字段版本变化 `client_tools` | `tools` JSON hash 完全一致；plan/work 相同字节；客户端离线调用返回明确 tool 错误 |
| T-TOOL-03 | task 工具描述 + prompt 规则含预声明工具组规则；现有 task_id 语义不退化 | 文案断言 + 现有 task/worker 测试回归 |
| T-TOOL-04 | worker expose_tools 现有行为回归（一次 enable 仍一次缓存重建；组持久化） | 现有测试保持 + 新增断言 |
| T-TOOL-05 | `event` 主循环工具 schema 与结构回归测试 | fixed tools 含 event；测试同步更新 |

### 3.8 ConversationSummary 下线（T-SUM，若本轮同步清理）

| ID | 测试 | 断言 |
|---|---|---|
| T-SUM-01 | post_chat 不再创建 ConversationSummary | 调用后表无新行 |
| T-SUM-02 | sticky 不再注入 `<summaries>`；无 compaction 断档首条按 2026-12-20 后续变更只读存量最新 active 1 条注入当前 user 顶层（有 checkpoint/连续会话不注入） | prompt 断言无 sticky 摘要块；断档首条按新语义断言 `<summaries>` 与 `<recent>` 顺序 |
| T-SUM-03 | unified_search summary 域 / get_summary 行为调整或不可用 | 按清理设计断言返回/报错 |
| T-SUM-04 | 旧数据不存在/存在摘要行时不影响新流程；2026-12-20 后续变更：仅无 compaction 断档首条只读存量最新 active 1 条 `<summaries>`，有 checkpoint/连续会话不查询不注入，不新建/修改 summary | 不报错；无摘要行时只注 recent；`conversation_summaries` 行数/status 不变 |

---

## 4. L2 离线模拟（本地 dump，只读）

数据：`xhan_helper_test`（`xhan_helper_cloud-20261219-114508.sql` 导入；不用 prod 本地库）。只读，不写 DB。

模拟内容：

1. **主循环过去 30 天（1,761 user 轮）** 重建新布局，统计：
   - 小资源区非空概率（命中 event + 自由记忆；pinned 只在 enable/delta 轮）：与现有统计对照（约 6% 轮；每轮额外块中位 ~510 字符、avg ~940、p90 ~2355、max ~3659，改造后去重后应更小）；
   - system prompt 资源区字符数、触发 system 变化的轮次比例（events/profile 异步更新）；
   - 预估每轮新 user 首调 prompt 组成与 miss tokens/成本，对比改造前（当前新轮 miss 12,627 tokens）；
2. **Compaction 模拟**：用真实/构造消息序列（含 hit/pin/pin_delta/relevance/event_get entries）模拟 1–3 次 compaction：
   - collector 幂等、排序/去重/裁剪正确；
   - `resource_extra` 实际渲染大小分布与 50,000 上限命中率（若频繁触发裁剪需记录并反馈）；
   - 预估 compaction 后 system prompt 大小与下次请求前缀行为；
3. **事件保留期模拟**：用 38 active events 的 `last_memory_at` 分布估算 365 天后数量/字符变化（当前最早 81 天，需用合成数据外推）。

---

## 5. L3 Mock E2E（隔离 dev 实例 + 脚本化 LLM/HTTP）

**环境**：不碰 `~/Library/Application Support/xhanHelper/xhan_helper.db`；备份/复制 `xhan_helper_test` 到隔离测试库（或 `APP_ENV=dev` 临时库）；独立端口（如 `:18081`）；不部署、不 push、不改 prod。

测试驱动：用 Go httptest/集成测试或隔离实例 + 脚本化 LLM client（mock 固定响应/工具调用序列）跑完整请求链路：

| 场景 | 步骤 | 断言 |
|---|---|---|
| E2E-01 正常多轮 append-only | 发 3 轮普通消息（含工具调用） | 第 2/3 轮请求历史前缀字节与上一轮完全一致；仅新消息后缀变化；DB `resource_inject` 空；cache hit 模型正确 |
| E2E-02 hit/relevance 注入 | query 命中事件/自由记忆（用已知 dump 数据或固定 mock 向量） | 当轮 user 消息小资源区/`resource_inject` 正确；下一轮旧消息字节不变 |
| E2E-03 pinned 闭环 | 主循环调用 `event.enable` → 后续新记忆 → compaction → 下一轮 | tool 结果带首包、extra 记录 pin；后续不重复、新记忆 pin_delta；compaction 后 `resource_extra` 包含、system prompt 渲染正确 |
| E2E-04 event.get 闭环 | 主循环 `event.get` 查事件详情 → compaction | tool 结果可见、不进小资源区、compaction 把 event_get 记忆收进对应 event 下 |
| E2E-05 event 工具权限 | plan 模式调 `enable` vs work 模式调 `get/enable` | plan 被拒；work 成功；工具列表文件/结构测试通过 |
| E2E-06 compaction 首次/后继/手动/自动/overflow | 隔离实例调低 `compaction.threshold_tokens` 或手动 POST /compact；连续两次 compaction | 首次基线=default+extras；后继继承；summary 7 段；resource_extra ≤50000；旧 messages 未改；失败冷却路径 |
| E2E-07 worker 强制收敛 | 配置临时 `explore_max_iterations=2` 强制命中 | 最后收敛轮 tools 不变（与上一轮 hash 相等）、无 `Tools:nil`；worker 仍给出最终答案/compaction 正常 |
| E2E-08 客户端工具固定 | 同一会话客户端在线→离线/乱序 `client_tools` | 请求 tools hash 不变；离线调用得明确 tool error；重连后正常 |
| E2E-09 compaction 失败 | 注入坏 summary 响应 / 损坏 prev resource_extra | 不落行、错误日志/冷却生效、旧数据完好 |
| E2E-10 ConversationSummary 下线（若在本轮） | 触发 post_chat / 查询摘要接口 | 不新建 summary、不进 system prompt/sticky；2026-12-20 后续变更：仅无 compaction 断档首条只读存量最新 active 1 条（有 checkpoint/连续会话不注入） |

---

## 6. L4 真机 smoke（今晚用户离开后，真实 LLM，隔离 dev 实例）

使用 `server/.env` 的 LLM key，仅少量调用（预算控制在几元以内），环境隔离、结束后清理测试会话/数据：

1. **两轮普通聊天**：对比 `request_json` 第 1/2 轮，验证旧 user 消息字节不变、新轮 prompt 组成与 `llm_cost_details` 的 hit/miss；确认无异常日志；
2. **event 工具主循环**：发一条触发事件查询的消息，确认真实调用 `event.get`（必要时发「关注某事件」确认 `event.enable`），检查 `message.extra.resource_inject` 落库与下一轮不重复；
3. **手动压缩**：对测试会话 `POST /api/conversations/:id/compact`，检查 compaction 行、summary 7 段、resource_extra 大小 ≤50000、旧消息未改、压缩后下一轮 system prompt 带合并资源且缓存重建行为符合预期；
4. **观察日志**：确认无新的 `[compaction]` warning/error、无 N+1/解析失败告警。

> 若真实 key 不可用或额度不足：跳过 L4，在交付中明确写「未验 + 原因」，不假装验证。

---

## 7. L5 回归门禁与测试环境安全

- 必跑：`make ci`（build/vet/all tests/覆盖率 ≥80% + 本设计核心文件 ≥90% 报表）、`gofmt` 检查；
- 若改前端：`make ci-frontend`（`npm test` + `vite build`）；
- 若改 Swift：`swift test`；如涉及客户端 UI 且用户明确移交电脑（不再检测用户活动，跑中可用 `uitestd stop` 中止），走 `uitestd submit --worktree . --fast/--only ... --wait --json` 设备队列；agent 不手搓 xcodebuild；
- release 收口：`python3 scripts/check-agents-md.py`（本次设计文档不直接改 AGENTS.md，功能完成后的 release 对账再更新新配置/工具/模型说明）；
- **安全红线**：
  - 不写/不测 prod 本地 SQLite（`~/Library/Application Support/xhanHelper/xhan_helper.db`）；
  - 测试前备份/克隆 `xhan_helper_test` 或使用独立测试库；测试产生的会话/compaction/raw_contents/llm_cost_details 行清理或明确标注；
  - 不自动部署、不自动提交/推送，除非用户明确同意。

---

## 8. 通过标准与交付

- **L1**：全部测试绿；核心改动文件函数级覆盖率 ≥90%，未覆盖行逐条说明；注入/压缩/工具场景测试矩阵全部覆盖；
- **L2**：离线模拟指标符合预期（小资源区非空约 6%、size 分布、50k 裁剪率低、新轮 miss 明显下降）；
- **L3/L4**：Mock E2E 全绿；真实 smoke 落库/缓存/compaction 符合预期（或明确记录未验原因）；
- **L5**：回归门禁全绿；
- 交付物：测试执行结果摘要、覆盖率报表、未验项清单、1 周观察指标清单；不自动提交/部署。


---

## 9. 测试执行记录（2026-12-20）

### L1 单测 / 契约 / golden

- `make ci` 全绿：build / vet / 全量单测；总覆盖率 **84.83% ≥ 80%**（含 `79be502f` hit 去重修复后的最终结果）。
- 核心新增/改动文件函数级均值（`go tool cover -func=data/coverage.out`）：

| 文件 | 函数数 | 函数级均值 |
|---|---:|---:|
| `agent/ctxresource/resource.go` | 26 | 97.7% |
| `agent/resource_provider.go` | 10 | 98.3% |
| `agent/resource_inject.go` | 9 | 95.3% |
| `agent/compaction_resource.go` | 3 | 99.3% |
| `agent/msg_extra.go` | 14 | 96.4% |
| `agent/promptbuilder/builder.go` | 6 | 99.5% |
| `agent/canonical_client_tools.go` | 1 | 100% |
| `agent/retrieval/event_source.go` | 20 | 93.4% |
| `tool/event.go` | 33 | 95.6% |
| `config/config.go` | 28 | 91.2% |
| `agent/compaction.go` | 37 | 90.9% |
| `agent/compaction_tail.go` | 16 | 92.8% |
| `agent/orchestrator_context.go` | 16 | 92.9% |
| `agent/orchestrator_history.go` | 9 | 100% |
| `agent/history_loader.go` | 5 | 95.8% |
| `agent/orchestrator_react.go` | 8 | 99.0% |
| `agent/orchestrator_tools.go` | 7 | 90.0% |
| `agent/mini_react.go` | 14 | 94.5% |
| `agent/client_tools.go` | 13 | 97.8% |
| `service/conversation_compaction_repo.go`（改动函数） | — | `isSQLiteBusyError` 100% / `CreateIfConversationActive` 92.6% |

- 文件均值全部 ≥90%；低于 90% 的个别函数为旧逻辑/空方法/不可达防御分支：`EventSource.Warmup`（空实现）、`mini_react.emitDone` 的 `json.Marshal` 不可达错误分支、`buildStickyResourceXML`（已不在生产路径的旧 sticky helper，随 ConversationSummary 依赖清理删除）、旧 repo 查询/错误分支。新增核心逻辑（schema/渲染/合并/裁剪/降级/回填/工具修复）的断言均钉返回值、落库字节或错误分支。
- 新增测试文件：`agent/ctxresource/resource_test.go`、`agent/promptbuilder/resource_test.go`、`agent/context_cache_layout_test.go`（含手工测试后新增的 `TestBuildResourceInject_DedupAgainstMergedSystemSnapshot`）、`agent/compaction_resource_test.go`、`agent/context_cache_tools_test.go`、`agent/mini_react_helpers_test.go`、`tool/event_resource_test.go`、`tool/event_edges_resource_test.go`、`config/context_cache_config_test.go`、`service/conversation_compaction_repo_retry_test.go`；并更新事件源、history loader、projector、sticky 等旧测试断言。

### L2 离线模拟（本地 dev MySQL `xhan_helper_test`，只读）

- 数据源：dev MySQL 只读查询导出到 `/tmp`（未写库），窗口 2026-11-19 ~ 2026-12-20。
- 30 天窗口 1,925 条 user 消息（1,766 条含 XMLContext）：旧布局 `mode="hit"` 87 条（4.9%），`mode="full"` 224 条（12.7%）；旧 user XML 平均 13,232 字符（p50 13,462 / p90 15,945）。
- 当前 active events 38 个（recent-14 15 个 summary+3 / 旧 23 个 index），active profile facts 29 条聚合为 12 个字段；新紧凑 system 资源前缀（profile 900 + events 10,965）共 **11,866 字符**。
- 用 30 天真实历史 hit 事件记忆模拟累积 `resource_extra`：44 个命中轮次新增 90 条额外记忆，模拟快照渲染 **22,862 字符**，远低于 50,000 runes 上限；全部 38 事件 × 466 条记忆全量渲染为 73,341 字符（极端上限下会触发裁剪，L1 已覆盖确定性裁剪/不截断正文）。
- 预计小资源区非空率约 5–6%（hit 4.9% + 少量 relevance/pin_delta；pinned 首包仅在 enable 轮），与设计预估一致。

### L3 Mock E2E（隔离 `APP_ENV=test` + 临时 SQLite `/tmp/xhan-l3` + 脚本化 LLM，独立端口 18081）

脚本化 mock 记录完整请求 payload；通过 HTTP `/api/chat`、`/api/compact` 驱动隔离实例。全部断言通过：
- **E2E-01** 3 轮普通聊天：system prompt 与 tools 字节跨轮一致；第 1 轮 user 信封在第 2 轮历史中字节一致；第 2/3 轮历史前缀逐字节保持，仅追加后缀；普通轮无 `resource_inject`。
- **E2E-02** 字面命中旧事件：命中条目写入当前 user `resource_inject`（`reason=hit`，summary+memory），与 `xml_context` 同源；下一轮旧消息/extra 冻结不变。
- **E2E-03** pinned 闭环：`event.enable` 工具消息 extra 记录 `reason=pin` 首包；`EventFocus` 持久化；后续普通轮不重复 pin；新增记忆后当轮 user extra 出现 `reason=pin_delta`（仅新记忆）且 `xml_context` 含资源区；再下一轮不重复。
- **E2E-04** `event.get`：工具结果可见、tool 消息 extra 记录 `reason=event_get` 快照；当前 user 小资源区不出现 tool 结果；system prompt 中旧事件为 index（只有标题，无摘要）；未触发字面命中。
- **E2E-05** plan 模式：主循环 tools 仍含 `event__get/event__enable`；调用 `event.enable` 被服务端拦截并返回含「计划模式」的 tool 错误，`EventFocus` 未落库。
- **E2E-06（手动压缩 + 后继渲染）**：`POST /api/conversations/:id/compact` 200；compaction 行 `resource_extra` 含 `old-event-1` 及 m-pin-1/m-pin-2；压缩前后旧消息行数与内容完全一致；压缩后下一轮 history 含 `<conversation-checkpoint>`，system prompt 合并出对应记忆正文行（不渲染 memory id）。
- **E2E-08（tools 固定）**：同一会话中不带 `client_tools` / 乱序完整列表 / 改描述 / 空列表 4 次请求，tools JSON SHA-256 完全一致；canonical 客户端函数恰为 `fs__glob/fs__grep/fs__read/shell__run/browser__agent_browser_list_tabs`；tools 含 `event__get/event__enable`。
- **E2E-09（损坏 prev 快照）**：把最新 compaction 行 `resource_extra` 改为坏 JSON 后再手动压缩 → HTTP 500、无新 compaction 行、不覆盖旧行。
- L1 已直接覆盖的同计划条目（未重复起 HTTP 实例）：E2E-06 自动/overflow 触发与失败冷却（`TestAutoCompactionDebounceAndSkip` / `TestExecuteCompaction_OverflowBeforeCurrentTurn` / `TestCompactionSummary_OverflowDegradeLadder`）、E2E-07 worker 强制收敛轮 tools 字节不变与工具调用拒绝（`TestMiniReAct_FinalRoundKeepsToolsAndRepromptsOnToolCalls` 等）、E2E-08 离线/缺函数明确错误（`TestClientToolsOfflineCallReturnsExplicitError`）、E2E-10 ConversationSummary 不注入（`TestResourceLayout_ProfileInSystemPromptSummaryRetired`）与 post_chat 不再注册 SummaryWorker（appinit 接线）。
- **测试期间发现并修复**：隔离 SQLite 实例上手动 compaction 插入与异步成本落库并发触发 `database is locked`（SQLite 事务读快照升级写失败）；`ConversationCompactionRepo.CreateIfConversationActive` 对 SQLite busy 错误做有限重试（5 次、递增 20ms 退避）并补单测，L3 全量重跑通过。

### L4 真机 smoke（真实 LLM/Embedding + 隔离 `APP_ENV=test` 临时 SQLite `/tmp/xhan-l4`，端口 18082）

- 隔离实例注册临时用户、种子旧事件/记忆；执行 5 轮真实对话（2 轮普通、1 轮字面命中事件、1 轮 `event.get`、1 轮 `event.enable`）+ 手动压缩 + 压缩后一轮，全部通过：
  - 字面命中：`resource_inject`（reason=hit）落库，模型正确围绕「旧事件一」回答；
  - 主循环真实调用 `event.get` 与 `event.enable`：tool 消息 extra 出现 `event_get`、`pin`；`EventFocus` 落库；
  - 手动压缩 HTTP 200，摘要含 7 个必需 heading，`resource_extra` 含 `old-event-1/m-pin-1`；压缩后继续对话正常；
  - `llm_cost_details` 记录：第一轮 re_act prompt 9,619 tokens（miss 9,619）；随后稳态轮次 hit 9,472/9,694（97.7%）、9,600/9,793（98.0%）、9,856/10,039（98.2%）等；compaction 调用 miss 9,874 / hit 768（重建前缀一次，符合预期）。
- 结束后已停止临时进程并清理 `/tmp/xhan-l3`、`/tmp/xhan-l4`；未触碰 prod 本地 SQLite（`~/Library/Application Support/xhanHelper/xhan_helper.db`）；L2 对 dev MySQL 仅只读查询。

### L5 回归门禁与未验项

- `make ci` 全绿（总覆盖率 84.83%）；`gofmt`、提交钩子 `gitleaks` 通过；前端/Swift 未改动，故未跑 `make ci-frontend` / `swift test`；`python3 scripts/check-agents-md.py` 通过（AGENTS.md 未直接修改，release 收口仍按设计文档 `## AGENTS.md 影响` 对账）。
- 未验/边界：E2E-06 自动/overflow 与 E2E-07/E2E-10 目前由 L1 mock/单测覆盖，未单独起 HTTP 实例；L4 真机样本量小（5 轮 + 1 次压缩），一周观察指标（小资源区大小分布、50k 裁剪率、真实主循环 cache hit）待上线后按 §9 观测项复盘。

### 手工测试清单（dev MySQL 真实服务，2026-12-20）

25 项人工/DB 混合清单（`.opencode/html/context-cache-layout/test-checklist.html`）最终 **19/25 项 DB 已验证**（A1–A3、B1–B4、C2–C3、D1–D3、E1、F1–F5、G1）；DB 证据均来自 dev MySQL `xhan_helper_test` 的测试会话 `6ffd83a6-…`（已清理临时消息/token）。剩余 6 项为语义/人工闭合项（见末尾）。

- **F5（损坏快照手动压缩）**：把最新 compaction 行 `resource_extra` 改为非法 JSON `{bad json`，先直接 `POST /api/conversations/:id/compact` 得到 `200 nothing_to_compact`（prev.through 已是最后一条消息，解析 `resource_extra` 之前就短路）；补 2 条 through 之后的临时消息（dev `compaction.keep_tokens: 300`）后重试 → **HTTP 500** `{"status":"error","errorCode":500,"errMsg":"压缩失败，请稍后重试","data":null}`（约 35ms）；compaction 行数保持 2→2、最新行 id 未变且坏值未被覆盖、`llm_cost_details` 91→91（失败在调 LLM 前）；日志 `[compact] manual compaction failed: … parse prev resource_extra: … invalid character 'b'`。`finally` 中按 `HEX` 原字节还原 `resource_extra`（46,303 bytes 一致）、删除临时消息与临时 `user_tokens` 行（messages 回 112、token 0、compactions 2）。
- **G1（主循环客户端 tools 字节稳定）**：同会话 56 次 LLM 请求，55 次带 tools（43 个定义 = 38 服务端 + 5 canonical 客户端函数）的 `request_json.tools` JSON SHA-256 全部为 `091d16b8870462c8a10e0aad47db13412ee51af753ec8a5f552a4e1bed1788be`；日志确认同会话 `client_tools=0`（11 次）与 `client_tools=39`（11 次）下 hash 不变；内置客户端函数恰为 `browser__agent_browser_list_tabs` / `fs__glob` / `fs__grep` / `fs__read` / `shell__run`。唯一 1 次无 tools 请求是达到 `max_iterations` 后的 `finalRound` 收尾轮（设计禁用工具，`TestMkLlmChatReq_FinalRound_NoTools` 覆盖），期间触发了一次 auto compaction（45,333→14,584 tokens）。
- **hit 去重修复（`79be502f`）**：手工测试在压缩后发现 hit 条目重复注入已在 system 快照里的记忆（如 `78d93621`、`a5bbc935`、`e6ffeb27`）；根因是 `event_source` hit 去重只排除 fresh default 最近 3 条，不知道 checkpoint `resource_extra` 合并后的 system 快照。修复为 `buildResourceInject` 在汇总 hit/relevance/pin_delta 后调用新增的 `filterInjectAgainstSnapshot`：用本轮 `req.DefaultResourceSnapshot` 过滤事件条目 memories；过滤后无 summary 且无 memories 的事件条目整条丢弃；snapshot 为 nil 或无关时不过滤。补 `TestBuildResourceInject_DedupAgainstMergedSystemSnapshot` 覆盖部分重复、全部重复、保留自由记忆、nil/无关快照分支；`filterInjectAgainstSnapshot` 覆盖率 100%，`make ci` 全绿。手动测试时 dev 服务运行的是修复前二进制，修复后的线上行为由单测覆盖。
- **D4/D5（`pin_delta` 未触发说明）**：新记忆经 `event.update` 挂到 pinned 事件会推进 `last_memory_at` → 事件进入 recent-14 默认窗口且新记忆在最近 3 条内，下一轮直接出现在 system 快照，按「system 可见即已投递」不再发 `pin_delta`；压缩后的 checkpoint 快照也会吸收已有 pinned 记忆。该行为符合当前设计（未来事件快速更新时 `pin_delta` 才会成为主要增量通道）；真实 `pin_delta` 闭环由 E2E-03 与单测覆盖，若要手工复现需把一条不在 system 快照里的旧自由记忆挂到 pinned 事件。
- **C1 / E2 / G2 / G3**：C1 注入数据正确（C2 已验证），该轮模型回复为 plan 拒绝文字，属对话上下文而非注入缺陷；E2 用户目视确认 plan 模式拦截但 dev 日志/DB 无 plan 拒绝记录（仅有 work 模式成功 enable），服务端拦截由 L3 mock/单测覆盖；G2 前端无 UI 回归，待用户手勾；G3 收尾交回已通过聊天完成。

### 2026-12-20 · Compaction 历史优先 + 无压缩断档兜底（`feat/compaction-history-fallback`）

- 后续行为以 `docs/design/compaction-history-fallback/design.md` / `test-plan.md` 为准：`ConversationSummary` 仍停止创建/写入，不再注入 system prompt/sticky；仅在无合法 compaction 的断档新 session 首条只读当前会话存量最新 active 1 条（`GetLatest`、不限 3 天窗口、`DescFallbackSummary`）到当前 user 顶层 `<summaries>`，与 `<recent>` 一起按 `envelope_v=1` 冻结重放，有 checkpoint/连续会话不查询不注入。
- 首次 compaction 资源扫描改为会话起点→through（`T-COMP-01`）；`skipHistory`/旧 session 不再阻止合法 compaction 加载；`compaction.keep_tokens` 等配置与后处理/`window_cost` 口径不变。
