# 聊天卡片主动推送（push-card）

> 2026-12-22 · 状态：**已实现、代码评审通过（2 轮 PASS）、L1–L4 测试通过（L5 真机待用户）**；执行记录见 [`test-plan.md`](test-plan.md) §6
> 配套测试方案（详细用例/夹具/覆盖率口径）：[`test-plan.md`](test-plan.md)
> 实现评审记录：[`docs/code-review/push-card/2026-12-22-impl.md`](../../code-review/push-card/2026-12-22-impl.md)
> 关联：`docs/design/main-loop-list-tools/design.md`（主循环只读函数级白名单）、`docs/design/local-artifacts/design.md`（文档卡本地管线）、`docs/design/chat-card-bills-memory/design.md`（账单/记忆卡）、`docs/design/html-artifact/design.md`（灵阅卡与 `artifacts_json`）、`docs/design/worker-subagent/design.md`（`task.writes` 协议）、`docs/design/plan-mode-readonly.md`

估算（开工）：7 面 / 1 缝（真 LLM 是否克制调用、不刷屏）/ 1 次真机往返 / 1 个待拍决定 · ~3–5h
估算（定稿）：8 面 / 1 缝（真 LLM 是否克制调用；worker 是否按 playbook 走 push 而不改内容）/ 1 次真机往返 / 0 个待拍决定 · ~3.5–5h

## 1. 要解决什么

macOS 现有 5 类聊天卡片，全部只在**创建/修改落库**时被动产生：

| 卡片 | 对应工具 | 当前出卡触发 | 数据路径 |
|---|---|---|---|
| 文档卡 | `document` | `create_document` / `update_document` 成功 | 客户端 `LocalArtifacts`（本地落盘） |
| 灵阅卡 | `html` | `create` / `patch` 成功 | 服务端 `artifacts_json` → 读时 `attachArtifacts` 展开 |
| 账单卡 | `bookkeeping` | `create_bill` / `update_bill` 成功 | 客户端 `LocalArtifacts` |
| 记忆卡 | `record_memory` | `action = add / update` 成功 | 客户端 `LocalArtifacts` |
| 图片卡 | `image_gen` | `generate_image` / `edit_image` 成功 | 服务端 `image_cards_json` |

用户想回看一篇已有文档、一页旧灵阅或一笔旧账单时，模型没有「只把卡片推给用户看」的工具，只能：
- 用自然语言提一句标题/链接；或
- 为了出卡去做一次无意义的更新（污染修改时间、批注锚点、版本/活动记录，且模型未必有可改内容）。

2026-12-22 起主循环已有函数级白名单机制（`tool.MainLoopPartialFuncs`），`document` / `html` 的列表查询只读函数可直接下发。本需求在其上补一组**只读的 `push_card` 函数**，让模型按需把已有记录以卡片形式推到当前聊天；同一函数对 worker 也可用，子任务推的卡片经现有 `task.writes` 协议带回主对话。

### 1.1 用户拍板

1. **范围 A**：只做文档 / 灵阅 / 账单 / 记忆 4 类；图片卡仍只在生图/改图时出，不做 `image_gen.push_card`。
2. `push_card` **也开放给 worker**（`document` / `html` 在 worker `content` 组内）；不另建 worker 专用入口。
3. 本轮只出设计并评审，不开发。

## 2. 范围

### 2.1 新增的 4 个只读函数

函数名统一为 `push_card`，按工具命名空间区分（`document.push_card` / `html.push_card` / `bookkeeping.push_card` / `record_memory.push_card`），展示名统一「推送卡片」。单必填参数：`document` / `bookkeeping` / `record_memory` 为 `id`，`html` 为 `artifact_id`（空串/缺字段报错），一次推一张；多张由模型并行/多次调用，复用现有卡片槽聚合。

| 函数 | 入参 | 服务端读取（用户隔离 + 有效状态） | 返回 `data`（仅卡片元数据） |
|---|---|---|---|
| `document.push_card` | `id` | `DocumentRepo.GetByID`（active + user） | `{id, title, tags, preview}`，`preview = util.TruncateContent(content, docPreviewLen=100)` |
| `html.push_card` | `artifact_id` | `ArtifactRepo.GetMeta`（user） | `{artifact_id, type:"html", title, summary}` |
| `bookkeeping.push_card` | `id` | `BillRepo.GetBill`（normal + user） | `{id, category1, category2, item, amount}`（只给卡片正文需要的轻量字段，不返 remark/date/owner） |
| `record_memory.push_card` | `id` | `UserMemoryRepo.FindByID(userID, id)` | `{id, topic, memory_value}`（`memory_value` 即卡片正文，长度沿用既有记忆正文；不返 facts/raw_json） |

- 全部加入各自工具的 `ReadOnlyFuncs()`，因此 plan 模式放行（不写库、不改数据）；不加入 `Catalog().Funcs`（保持现有三工具 `Catalog().Funcs` 与镜像/golden 不变，主循环可见性由 `MainLoopPartialFuncs` + schema 负责）。
- 只返回卡片展示所需的最小字段：文档不返 `content`（`preview = util.TruncateContent(content, 100)`，超长时取前 100 字 + `...`）、灵阅不返 HTML、账单不返 remark/日期、记忆不返 facts/raw_json；`memory_value` 是既有记忆卡正文，原 `record_memory` add/update 已整段返回，不新增暴露面。
- **无痕闸口**：`record_memory.push_card` 必须复用 `record_memory` 现有的 `ephemeralCheck`（`ConvID != ""` 时检查）：无痕返回「无痕会话不展示记忆」；`ephemeralCheck` 报错 fail-closed 拒读并 `log.Printf` 一次。只靠 `ephemeralToolExcludes`（只隐藏请求体工具定义，执行层 `mainLoopServerTools` 仍放行 `record_memory`）挡不住历史 tool_call/幻觉调用，所以必须在 `push_card` 分支同样拦截。
- 失败口径：缺 id → 校验错误；记录不存在/已删/不属于当前用户 → 中文错误（「文档不存在或已移入回收站」/「页面不存在或已被删除」/「账单不存在」/「记忆不存在或已删除」）；DB 报错 → 顶层工具处 `log.Printf` 一次并返回可读错误，不静默吞。
  - 为使「不存在」与 DB 错误可区分：`DocumentRepo.GetByID` / `ArtifactRepo.GetMeta` 已返回可 `errors.Is(gorm.ErrRecordNotFound)` 的底层错误，直接据此分流；`BillRepo.GetBill` 现把 not-found 拍平成 `fmt.Errorf("bill not found: %s", id)`，改为 `fmt.Errorf("bill not found: %s: %w", id, gorm.ErrRecordNotFound)`（字符串仍含 `bill not found`，兼容既有断言），`push_card` 用 `errors.Is` 分流；`UserMemoryRepo.FindByID` 不存在返回 `(nil, nil)`，单独判断。
- 函数 Description 统一写清使用边界：**只在用户明确要看某条内容的卡片/可点入口，或模型确实要在回复里给出可点入口时调用；普通查询、刚创建/修改（已有自动出卡）都不必再 push；不知道 id 时先用列表/检索函数找；不要为了出卡去修改或新建记录。**

### 2.2 非目标

- 不新增卡片类型、不改任何卡片视图/尺寸/点击行为。
- 不做图片卡 `push_card`。
- 不新增 SSE 事件、数据库字段、接口、配置项。
- 不做批量 `ids` 参数；不自动对 `get_*` / `query_*` / `list_*` 出卡。
- 不改变现有「写操作自动出卡」；push 与写共存。
- 不改 `tool_excludes` 语义；无痕会话仍通过现有 `ephemeralToolExcludes` 隐藏整个 `record_memory`（记忆 `push_card` 一并不可用）。

## 3. 方案设计

### 3.1 服务端函数实现位置

| 工具 | 现有文件 | 改动 |
|---|---|---|
| `document` | `tool/document.go`、`document_crud.go` / `document_query.go` | `Functions()` 加 `push_card` schema；`ReadOnlyFuncs` 加 `push_card`；`Execute` 新分支调 `pushDocumentCard`（只 `GetByID` + 组结果） |
| `html` | `tool/html_artifact.go`、`html_artifact_manage.go` | 同上；`pushHTMLCard` 调 `repo.GetMeta`。工具整体仍被 `appinit` 的 `ProjectionWrapper` 包着，但只有 `get` 投影规则，`push_card` 结果按原样透传（不拆包装、无新增投影规则） |
| `bookkeeping` | `tool/bookkeeping.go`、`bookkeeping_query.go` | 同上；复用 `BillRepo.GetBill` |
| `record_memory` | `tool/record_memory.go` | `NewRecordMemoryTool` 增加必需依赖 `memRepo *service.UserMemoryRepo`（nil panic；接线在 `appinit/tools.go` 传 `repos.Mem`）；`Functions()` / `ReadOnlyFuncs` / `Execute` 加 `push_card`（`record_memory` 原函数不动；`push_card` 不调 `runner.RecordInline`，但复用同一 `ephemeralCheck` 闸口，见 §2.1） |

`ReadOnlyFuncs()` 加入 `push_card` 会影响 `Registry.ReadOnlyToolDefinitions()` 的另一个消费者——批注回复 agent（`annotation_reply.go` 用它下发全部只读工具）：
- 新增后批注回复会多出 4 个 `push_card`（且 `record_memory` 从原本没有只读函数变得可见），徒增 token 还可能误推卡。
- 处理：在 `annotation_reply.go` 组装工具后过滤掉 `push_card` 函数，过滤后函数集为空的工具整条丢弃（`record_memory` 因此仍像原来一样不出现）；不改 `ReadOnlyToolDefinitions()` 的通用语义。抽成一个可单测的纯过滤 helper，并加回归测试（批注只读工具集不含 `push_card`、不含 `record_memory`，其余只读函数保留）。

### 3.2 主循环暴露

- `tool/main_loop.go` 的 `MainLoopPartialFuncs` 追加（顺序放在原列表之后，减少既有顺序含义变化）：
  ```go
  "document": {"query_documents", "list_documents", "list_tags", "push_card"},
  "html":     {"list", "list_tags", "push_card"},
  "image":    {"list_images", "search_images"}, // 不变
  ```
- `PartialMainLoopToolDefs` 的工具描述从「主循环仅开放列表/查询函数」改为通用措辞：`ShortDesc + "（主循环仅开放只读函数，正文读写与其余操作通过 task 工具组调用）"`（`image` 没有 push_card，所以描述不点名推卡片）。
- `WorkerCapabilityCatalog` 的「主循环已直接下发（可直接调用，不必派 task）：…」行由 `mainLoopPartialEntries` 自动派生，新增 `document.push_card` / `html.push_card`，无需改帮助函数。
- `bookkeeping` / `record_memory` 本就在 `mainLoopServerTools` 整工具下发，加函数即自动出现在主循环请求体，无需改白名单。
- 执行层：`mainLoopAllowsServerTool` 已委托 `tool.MainLoopAllowsServerFunc`；启动校验 `ValidateMainLoopPartialFuncs` 自动校验新函数存在且只读。请求体组装顺序不变（固定服务端工具 → 部分工具 → client 工具），plan/work tools 字节仍一致。
- 模型引导只放函数 Description；不新增 system prompt 段落（能力目录自动出现）。

### 3.3 worker 暴露（经 `task.writes` 出卡）

可用性：`document` / `html` 属于 `content` worker 组，worker 拿到的是整工具全函数（含新 `push_card`）；`bookkeeping` / `record_memory` 的 `Groups` 为空，不在任何 worker 组，worker 无法调用，其 `push_card` 仅主循环可用。

数据流（复用 `docs/design/worker-subagent/design.md` §15）：

```
worker 调 document.push_card / html.push_card
  → 子会话 tool_result（仅卡片元数据，进入 worker 上下文很小）
  → RunSubAgent 结束（含超时/失败部分结果）时 collectWorkerWrites 从真实 ToolCallLog 提炼
  → tool.WorkerWrite（顶层 writes，json:"-"，不进主循环文本/不落库）
  → task 的 tool_result SSE 带 writes
  → 客户端现有 task writes 分支：
       document → WorkerWriteCards.documentPatch → upsertRoundDocumentRef → 文档卡（本地落盘）
       html     → WorkerWriteCards.htmlCard → appendArtifactRef（+ reloadIfOpen，内容未变则无害）
  → 服务端 artifactRefsFromResults 认 task 的 html writes → done.artifacts / artifacts_json
```

具体改动：

1. `tool.WorkerWrite.Action` 契约扩为 `created | updated | pushed`（新常量 `workerWriteActionPushed = "pushed"`）；客户端 `WorkerWriteCards.parse` 不读取/不依赖 action，卡片映射不变。
2. `agent/worker_writes.go`：
   - `documentWorkerWrite` 增加 `case "push_card"`：从结果 data 解析 `{id,title,tags,preview}`，生成 `Kind=document, Action=pushed`；`tags` 结果恒为权威串（含显式空串），置 `tagsSet=true`；`preview` 走 `workerPreview`（折叠空白 + ≤200 字）。缺 id / 坏 JSON / 非成功结果跳过并保持现日志口径。
   - `htmlWorkerWrite` 增加 `case "push_card"`：从 `{artifact_id,title,summary}` 生成 `Kind=html, Action=pushed`。
   - 合并规则沿用 `mergeWorkerWrite`：同 `kind|id` 后写覆盖 action + 非空字段 + tags 带过即覆盖。序列 `create → push` 得 push 的权威字段；`push → update/patch` 得更新后的字段与 action；纯 `push` 也出卡。
   - **上限分池，push 不能挤掉真实写**：draft 增加内部标记 `hasWrite`（create/update 置 true，merge 时 OR；push 不置）。原 `workerWriteMax=20` 只约束 `hasWrite=true` 的条目（含被 push 过的同一 id），新增 `workerPushMax=10` 只约束纯 pushed 条目。收集期先按 `kind|id` 合并全量日志，再按首次出现顺序做配额筛选：真实写优先保留（>20 才按原口径丢弃并日志），纯 push 最多 10 条（超出日志丢弃）。这样 worker 先推 20 张不同卡片，也不会把后续真正的文档/灵阅写挤出 `writes`；`write → push` 同 id 仍计入写配额。
3. `agent/orchestrator_persist.go::artifactRefsFromResults`：
   - 直连条件从 `html create/patch` 扩为 `html create/patch/push_card`；
   - `task` 的 writes 分支不变（对任意 action 的 html write 都认）。
4. worker 引导：`agent/worker.go::contentPlaybook` 增一行：展示已有文档/灵阅页面卡片用 `document.push_card` / `html.push_card`，不要为了出卡去修改内容或新建页面。
5. 客户端无需为 worker 新增分支：`task` 结果已统一按 `writes` 出卡；`DocumentRef`/`ArtifactRef` 现有合并与去重逻辑复用。

主循环直连与 worker 同轮推同一 id：document 走 `roundDocRefs` 合并为一条本地消息；html 在消息 `artifacts` 字段按 id 合并（`mergeArtifactRefs`/客户端 `appendArtifactRef`），最终 `lastCardOwner` 只渲染最新一处。

### 3.4 客户端识别 `push_card`

直连 `tool_result`（主循环直接调 `bookkeeping.push_card` / `record_memory.push_card`，或部分工具 `document.push_card` / `html.push_card`）：

- `LocalArtifacts/DocumentArtifactProducer.swift::patch`：增加 `case "push_card"`，从服务端结果 data 取权威 `title` / `tags` / `preview` 生成 `DocumentRefPatch`（缺字段按现有 Optional 语义保留/兜底；空 `tags` 串 = 空数组）。
- `LocalArtifacts/BillRef.swift::BillArtifactProducer.ref`：接受函数名 `push_card`（仍只认 `create_bill` / `update_bill` / `push_card`），data 优先，字段解析不变。
- `LocalArtifacts/MemoryRef.swift::MemoryArtifactProducer.ref`：签名增加 `function: String`；`push_card` 时从 data 取 `id/topic/memory_value`（不依赖 `action`）；原 `record_memory` 路径仍只认 `action = add / update`。
- `ViewModels/ChatViewModel.swift` `.toolResult`：
  - `pending.tool == "html"` 分支函数集加 `push_card`（与 `create`/`patch` 一样 `appendArtifactRef`；push 不需要 `reloadIfOpen`——内容没变，是否 reload 均可，建议只对 create/patch reload）。
  - document / bookkeeping / record_memory 三条 producer 分支自然覆盖新函数。
- 持久化与展示复用现有链路：
  - 文档/账单/记忆卡走 `LocalToolResultStore` 本地落盘，流式插在当前回复前，重载后按锚点恢复；
  - 灵阅卡走 `artifacts_json`，`done.artifacts` 兜底，重载后 `attachArtifacts` 展开；
  - 同 id 卡片沿用「只在最新一条消息渲染」去重（`ChatCardDedupe.lastOwner` / `lastCardOwner`）；再次推送一张旧卡会把它在聊天流里的展示位置迁到最新一轮（与现有重复修改/再次出卡行为一致），旧位置不再渲染。
- Web 前端：html push_card 经 `done.artifacts` 正常持久化与展示，无需改动；文档/账单/记忆卡仍仅 macOS。
- iOS：不新增卡片类型，不涉及。

## 4. 改动文件清单

服务端：

| 文件 | 改动 |
|---|---|
| `server/internal/tool/document.go` / `document_crud.go`（或新函数所在文件） | `push_card` schema、`ReadOnlyFuncs`、`Execute` 分支与查询函数 |
| `server/internal/tool/html_artifact.go` / `html_artifact_manage.go` | 同上（`GetMeta`） |
| `server/internal/tool/bookkeeping.go` / `bookkeeping_query.go` | 同上（`GetBill`；结果投影为 `{id,category1,category2,item,amount}`） |
| `server/internal/service/bill_repo.go` | `GetBill` 的 not-found 用 `%w` 包装 `gorm.ErrRecordNotFound`（保留 `bill not found` 文案），供 `push_card` 区分不存在与 DB 错误 |
| `server/internal/tool/record_memory.go` | 构造注入 `UserMemoryRepo`（nil panic）；`push_card` schema/只读/分支；`push_card` 复用 `ephemeralCheck`（无痕/查询失败均拒读） |
| `server/internal/appinit/tools.go` | `NewRecordMemoryTool` 传 `repos.Mem`（签名变更） |
| `server/internal/tool/main_loop.go` | `MainLoopPartialFuncs` 追加 `push_card`；通用化部分工具描述措辞 |
| `server/internal/agent/worker_writes.go` | document/html `push_card` 提炼、`action=pushed`、`hasWrite` 分池上限（`workerWriteMax=20` / `workerPushMax=10`） |
| `server/internal/agent/worker.go` | `contentPlaybook` 增加 push_card 引导一行 |
| `server/internal/agent/orchestrator_persist.go` | `artifactRefsFromResults` 直连认 `html.push_card` |
| `server/internal/agent/annotation_reply.go` | 从 `ReadOnlyToolDefinitions()` 结果过滤 `push_card`（空工具丢弃） |
| `server/internal/tool/subagent.go` | `WorkerWrite.Action` 注释扩展 `pushed` |

客户端：

| 文件 | 改动 |
|---|---|
| `client/xHelper/xHelper/Shared/LocalArtifacts/DocumentArtifactProducer.swift` | 识别 `push_card` |
| `client/xHelper/xHelper/Shared/LocalArtifacts/BillRef.swift` | `BillArtifactProducer` 识别 `push_card` |
| `client/xHelper/xHelper/Shared/LocalArtifacts/MemoryRef.swift` | `MemoryArtifactProducer.ref` 加 `function` 参数并识别 `push_card`（同步调用点与单测） |
| `client/xHelper/xHelper/Shared/ViewModels/ChatViewModel.swift` | html 直连分支函数集加 `push_card`；其余 producer 调用签名同步 |

文档：

| 文件 | 改动 |
|---|---|
| `docs/design/push-card/design.md` | 本文件（含评审记录链接） |
| `docs/code-review/push-card/2026-12-22.md` | 评审记录 |
| `docs/design/main-loop-list-tools/design.md` | 后续变更：部分函数新增 `push_card`、描述措辞更新 |
| `docs/design/worker-subagent/design.md` | 后续变更：`WorkerWrite.Action` 增 `pushed`；`collectWorkerWrites` 认 push_card |
| `docs/design/local-artifacts/design.md`、`docs/design/chat-card-bills-memory/design.md`、`docs/design/html-artifact/design.md`、`docs/design/plan-mode-readonly.md` | 后续变更补 push_card 出卡口径 |

（实现完成后按约定补 `AGENTS.md` 影响与 release 收口对账。）

## 5. 测试计划

详细测试方案（分层、用例 ID、夹具、覆盖率口径、真机 smoke）见 [`test-plan.md`](test-plan.md)，本节只列摘要。

| 层 | 断言 |
|---|---|
| 工具单测 | 4 个 `push_card`：有效记录返回权威卡片字段（文档含 title/tags/preview；灵阅含 artifact_id/type/title/summary；账单只含 id/category1/category2/item/amount；记忆含 topic/memory_value）；缺 id / 不存在 / 他人记录 / 已删除/回收站 → 错误；DB 报错路径有日志且不吞；调用前后 DB 记录不被修改；`ReadOnlyFuncs()["push_card"] == true`；`NewRecordMemoryTool` 传 nil memRepo panic；**无痕会话 / ephemeralCheck 报错时 `record_memory.push_card` 拒读且不查记忆**（更新 `record_memory_test.go` 现有 5 处构造调用并补用例）；`BillRepo.GetBill` not-found 仍含 `bill not found` 且 `errors.Is(..., gorm.ErrRecordNotFound)` 成立 |
| 批注只读工具 | `agent/annotation_reply` 回归：过滤 helper 去掉 `push_card` 后 `record_memory` 整条消失，document/html/bookkeeping 保留其余只读函数，`ReadOnlyToolDefinitions` 通用语义不变 |
| 主循环白名单 | `main_loop_test`：allowed 含 `document.push_card`/`html.push_card`；partial defs 函数集 = 新表且请求体含 push_card、仍不含 create/update/get；`PartialMainLoopToolDefs` 描述新措辞；direct-call 行 golden 含两个新函数；启动校验通过（未加只读声明会 panic） |
| 请求体/目录 | `agent/tool_catalog_request_test.go`、`promptbuilder/tool_catalog_test.go`、`worker_catalog_test.go`：stub 补 `push_card` 与只读声明；请求体顺序/字节稳定；plan/work tools 字节一致；tool_excludes 仍能剔除部分工具；目录 golden 更新 |
| 执行层 guard | 伪造 `document.push_card` / `html.push_card` 通过；`document.create_document` / `html.get` 仍被主循环拒绝；plan 模式下 push_card 只读放行 |
| worker writes | `worker_writes_test`：document push_card 提炼（权威 title/tags 空串保留/preview 截断）、html push_card 提炼、`action=pushed`；create→push、push→update、push→patch 合并；失败/坏 JSON/空 id 跳过；20 次 update 仍截 20；**20 张 push + 1 条真实写：真实写保留、push 截到 10**；write→push 同 id 计入写配额 |
| artifacts | `artifact_refs_test`：直连 `html.push_card` 产 ref；task writes（含 `action=pushed`）产 ref；`document.push_card` 不产 artifact |
| 客户端纯逻辑 | Swift `LocalArtifactsCoreTests`：`DocumentArtifactProducer.patch` 接受 push_card（含空 tags）；`BillArtifactProducer.ref` 接受 push_card 且仍拒绝查询函数；`MemoryArtifactProducer.ref(function:args:data:)` push_card 走 data、record_memory 仍只认 add/update；`WorkerWriteCards` 对 `action=pushed` 正常出卡 |
| 构建/门禁 | `cd server && make ci` 全绿；`cd client/xHelper && swift test` 全绿；macOS / iOS `swiftc -typecheck` 通过 |
| 真机冒烟 | ① 用户说「把上次那篇 XX 的卡片发我」→ 主循环直接调 `document.push_card` → 文档卡出现、点击开文档、重载仍在；② 「把那个手账的卡片给我」→ `html.push_card` → 灵阅卡出现、点击开右栏、重载仍在；③ 「把 XX 那笔账单的卡片发我」「把关于 XX 的记忆卡给我」→ 对应卡出现可点；④ 派 `task(tools=["content"])` 让 worker 推送已有文档/灵阅 → 主对话出现卡片且重载仍在；⑤ 普通查询/创建后不出现多余重复卡片；日志无越权/解析报错 |

## 6. 风险与取舍

| 风险 | 说明 | 应对 |
|---|---|---|
| 模型刷屏 / 滥用推送 | push_card 只读，模型可能在每次提到记录时都推卡 | Description 明确「仅在用户要卡片/入口时调用」；worker playbook 同口径；真机冒烟观察；不新增配置开关（可后续按需加） |
| 请求体 token 增加 | 4 个函数 schema 含中文描述，预估约 1–1.5k 字节；主循环新增仅 document/html 两个（bookkeeping/record_memory 已整工具下发） | 描述简短、参数只有 1 个 string；前缀缓存命中后增量小 |
| 同 id 卡迁移位置 | 推送旧卡会按现有 dedupe 把展示迁到最新轮、旧位置消失 | 与现有「改版/再次写只留最新一处」契约一致；design 与测试写明，不新增第二套去重 |
| 旧 macOS 客户端兼容窗口 | 服务端无条件下发新函数；旧客户端没有 document/bill/memory 的 `push_card` producer 分支，会静默不出卡（html 还能靠 `done.artifacts` 兜底），模型却已返回成功 | 发布顺序：先更新 macOS 客户端再上服务端（或同批发布）；不加运行时版本门控（与服务端新增工具函数的既有发布方式一致）。风险在 release 说明里登记，不静默 |
| worker `writes` 协议变更 | 新增 `action=pushed`，旧客户端若按 created/updated 判断行为可能忽略 | 现有 Swift/Web 客户端不读取 action；doc/单测钉住；兼容窗口内旧客户端只是不区分 action，动作字段仍向后兼容 |
| worker push 卡片被配额吞掉 / 挤掉真实写 | 原有 20 条上限把 push 与真实写混在一起，20 次 push 会挤掉后续写 | §3.3 分池：真实写上限 20 不变，纯 push 单独上限 10；合并后再筛选，真实写不被 push 挤占；超出记日志丢弃，不静默 |
| 测试 fixture 大面积补 stub | 主循环部分白名单新增函数导致多处 golden/stub 需同步 | 设计列出精确文件与断言；按 `docs/design/main-loop-list-tools/design.md` §3.7 的同一做法逐文件补 |
| 无痕会话 | `record_memory` 整工具被 exclude，记忆 push_card 不可用 | 设计接受，符合无痕不暴露/不写会话外痕迹的语义 |

## 7. 不做（YAGNI）

- 不做图片卡推送、不做 `ids` 批量推卡、不做带筛选条件推「所有匹配结果」。
- 不做 `get_document` / `html.get` / `get_bill_by_id` 自动出卡（继续只读不推，避免过期快照与刷屏）。
- 不新增卡片渲染开关、配置项、SSE 事件、DB 字段、HTTP 接口。
- 不改 worker 工具组划分、`expose_tools`、`task` schema 与输出契约。
- 不重构客户端 LocalArtifacts 为统一 producer；仅按现有 producer 增加 push 分支。

## 8. AGENTS.md 影响

- 主循环工具集段：部分函数白名单追加 `document.push_card`、`html.push_card`；`bookkeeping` / `record_memory` 主循环整工具新增 `push_card` 只读函数。
- Tool 表：`document` / `html` / `bookkeeping` / `record_memory` 描述补「可 push_card 主动推已有卡片」。
- 后台 worker/`task.writes` 段：`WorkerWrite.Action` 增 `pushed`；`collectWorkerWrites` 认 document/html `push_card`。
- 无新增包/配置/模型/SSE 事件。
