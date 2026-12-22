# 主循环列表查询函数回迁：先认 id，再派 worker

> 2026-12-22 · 状态：**已实现、实现评审 MINOR 已闭环**（本文件为唯一方案来源；实现记录见 §9）
> 关联：`docs/design/worker-subagent/design.md`（主循环固定工具集 + worker 工具组的由来）、`docs/design/tool-capability-catalog/design.md`（主循环能力目录）、`docs/design/progressive-tool-disclosure.md`（历史方案，主循环已不用）
> 代码评审：`docs/code-review/main-loop-list-tools/2026-12-22.md`（第 1 轮 BLOCK，意见已并入本稿）

估算（开工）：7 面 / 1 缝（0 条需先建探针：真实 LLM 是否按新工具集正确路由与不过度调用，需真跑一次）/ 1 次真机往返 / 0 个待拍决定 · ~1–1.5h
估算（定稿）：7 面 / 1 缝（0 条需先建探针）/ 1 次真机往返 / 0 个待拍决定 · ~1–1.5h

## 1. 要解决什么

P3 把 `document` / `html` / `image` 等重内容工具整体移进 `task` worker，主循环只看得到能力目录（组 + 工具名 + `ShortDesc`），看不到任何函数。实际用下来暴露出两类问题：

1. **主循环不知道「要动哪个」**：用户说「改一下保利那个台账」「把那张页换个颜色」「用我上次拍的海边那张图改一下」，主循环没有 `document.query_documents` / `html.list` / `image.list_images`，拿不到 `doc_id` / `artifact_id` / `image_id` 写进 `task.known_context`，只能先派一个 worker 去查 id，多一轮往返；或者直接把 brief 写含糊，worker 自己猜目标。
2. **现行文案已经自相矛盾**：`image_gen.edit_image`（在主循环）的 Description 写着「改图先调 `image` 工具拿参考图 id（本轮附件用 `list_images scope=turn`）」，但主循环根本没有 `image` 工具；`html.create` / `html.patch`（worker）要求「不知道是哪一页先 `html.list` 找 id」，主循环写 brief 时同样看不到这一能力。

这几类「列表 / 查目录」函数的共同点：**只读、有分页上限、默认字段不含正文**，返回的是 id + 标题/标签/描述（约 1–6k 字符），不是把主循环撑爆的正文；而且它们回答的是「要动哪个」，不是「内容是什么」。

### 1.1 用户拍板（2026-12-22）

- 只把「查 id / 查目录」的只读小函数放回主循环，正文读写仍走 `task` worker。
- 同步下线已退役的 `note` 工具（注册了但主循环与 4 个 worker 组都拿不到它，模型无法调用）。

## 2. 范围

### 2.1 放回主循环的 7 个函数（函数级白名单）

| 工具（worker 组） | 函数 | 作用 | 结果大小（代码上限） |
|---|---|---|---|
| `document`（content） | `query_documents` | 按 `tag` / 关键词筛文档，按更新时间倒序分页 | `limit` 默认 20、上限 50；默认字段 `id,title,tags,created_at,updated_at,conversation_id`，不含 `preview`；`preview` 仅正文前 100 字；`limit=0` 只取 `total` |
| `document`（content） | `list_documents` | 无筛选文档列表（误传 tag/keyword 报错并指向 `query_documents`） | 同上 |
| `document`（content） | `list_tags` | 当前用户文档用过的标签清单 | `{tags: [...]}` |
| `html`（content） | `list` | 灵阅页面目录（按时间倒序，可 keyword/tag 筛），带 `artifact_id` | `limit` 默认 10、最多 30（超 30 按 30）；单条 title ≤80、summary ≤200、tags ≤5；附可选 `untagged` 计数 |
| `html`（content） | `list_tags` | 灵阅标签清单（按使用次数降序，独立于文档标签） | `{tags: [...]}` |
| `image`（content） | `list_images` | `scope=turn` 本轮用户附件（不分页）；`scope=all` 全部图片（默认） | 每页默认 20、上限 50；每条 id/description/markdown/html/bytes/source/available/created_at |
| `image`（content） | `search_images` | 按图片描述搜图：`keyword` 精确（默认）/ `semantic` 语义 | `top_k` 默认 10、上限 20；结构同上，语义模式多 `score` |

全部函数已声明 `ReadOnlyFuncs`，因此 plan 模式（共用同一份 tools 字节 + 执行层只读校验）自动可用，无需额外改动。`image` 两个函数都放回后，`image` 成为「整工具下发」；`document` / `html` 仍是部分函数。

### 2.2 不放回的（保持只在 worker）

| 工具 | 剩余函数 | 不放原因 |
|---|---|---|
| `document` | `get_document`、`list_annotations`、`create_document`、`update_document`、`delete_document`、`reply_annotation` | 正文窗口 3k–20k 是当初移走的主因；`list_annotations` 单条最多 quote 500 + note 2000 + 最近回复，非小结果且不是路由；其余是写 |
| `html` | `get`、`create`、`patch`、`delete` | `get` 同一函数可传 `view=full`（上限 128KB），函数级白名单控不住参数；`create/patch/delete` 是写 |
| `web` | `search`、`fetch` | 网页内容，检索内容不是路由 |
| `unified_search` / `message_search` / `get_summary` | 全部 | 检索结果成串叠加，是主循环膨胀主因之一；回答「是什么」不是「改哪个」 |
| `profile`（hidden） | `get` | 画像每轮已由资源区注入 system prompt，主循环再查冗余；保持隐藏 |
| 客户端 `fs.write/edit`、`browser` 交互函数、`ui.ask_user` | — | 写 / 需客户端确认 / 主循环直接文字问用户 |

### 2.3 `note` 工具下线

`note` 在 `appinit/tools.go` 注册，但 `Catalog().Groups` 为空、不在主循环白名单、也没 `HideTool`，主循环和 4 个 worker 组都拿不到它（唯一能看到只读函数的是批注回复后台的 `ReadOnlyToolDefinitions()`）。笔记写路径已退役，新记录走 `record_memory`。本轮删除注册与实现；`unified_search` 的 `note` 检索域（读旧笔记数据）和 `record_memory` 不变。

删除 `tool/note.go` 前需先搬走仍被别处使用的符号（否则编译失败）：

- `defaultQueryLimit`（20）/ `maxQueryLimit`（50）→ 搬到 `tool/message_search.go`（唯一另一个使用点）；`defaultSemanticTopK` / `maxSemanticTopK` / `defaultNoteQueryLimit` 仅 note.go 内部用，随文件删除。
- `mockNoteEmbedder`（定义在 `note_test.go`）→ 搬到 `tool/event_edges_test.go`（唯一使用点，`event_edges_test.go:27`）。

### 2.4 非目标

- 不改 worker 的工具集、playbook、`expose_tools`、输出契约（worker 仍然全量拿 `document` / `html` / `image`）。
- 不改 `event` 在主循环的整工具暴露（含写函数与 `event.get` 全文）；这是既有不一致，单独另开，不在本轮。
- 不改 plan 模式执行层限制、客户端白名单、`task` 工具 schema、`tool_excludes` 语义。
- 不加配置开关；不做累计预算 / 请求体 token 上限。
- 不改前端 / Swift 客户端（新增的主循环 `tool_call` / `tool_result` 事件与现有渲染兼容）。

## 3. 方案设计

### 3.1 现状（改动前的链路）

| 位置 | 现状 |
|---|---|
| `agent/main_loop_tools.go` | `mainLoopServerTools []string`（11 个整工具）：请求体按工具名整工具下发；`mainLoopAllowsServerTool(name)` 只看工具名 |
| `agent/orchestrator_react.go::mkLlmChatReq` | `tools = filterToolDefs(o.registry.GetLLMToolsFiltered(mainLoopServerTools), excludes)` |
| `agent/orchestrator_tools.go` 主循环 guard | `if o.enforceMainLoopTools && !mainLoopAllowsServerTool(tc.Tool) { 拒绝 }` |
| `tool/registry.go::GetLLMToolsFiltered` | 按工具名取全部 `Functions()`，不按函数过滤 |
| `tool/worker_groups.go::WorkerCapabilityCatalog` | 主循环「工具使用」段：`### 通过 task 使用的工具组` + 介绍句（写死「主循环请求体里已直接提供的工具（如 event）可直接调用」）+ 组内工具 `ShortDesc` |
| `agent/promptbuilder/static.go::toolCatalogProvider` | 用 `registry.WorkerCapabilityCatalog()` 渲染，工具定义字节稳定 |
| `agent/promptbuilder/builder.go` | `NewPromptBuilder(..., registry, ...)` 已把 registry 传进 promptbuilder（同 package 不能 import agent） |
| `tool/catalog.go::ValidateAll` | 启动校验 `ValidateNativeFC` / `ValidateReadOnlyFuncs` / `ValidateCatalog`，违规 panic |

关键约束：白名单在 `agent` 包，而 prompt 生成在 `tool` 包（`WorkerCapabilityCatalog`）与 `promptbuilder`。要让「请求体函数集」和「prompt 里说的可直接调用函数」同一事实源，**部分函数白名单必须放在 `tool` 包**（同 `WorkerGroupMetas` 的做法）。

### 3.2 函数级白名单（新 `tool/main_loop.go`）

```go
// MainLoopPartialFuncs — 主循环直接下发、但只开放部分函数的工具（工具仍属 worker 组）。
// 函数顺序以本表为准（请求体与 prompt 目录行共用）。
var MainLoopPartialFuncs = map[string][]string{
    "document": {"query_documents", "list_documents", "list_tags"},
    "html":     {"list", "list_tags"},
    "image":    {"list_images", "search_images"},
}
```

- `image` 的两个函数都在表里：仍走同一机制（不把 `image` 塞回 `mainLoopServerTools`），避免两套写法；若以后给 `image` 加写函数，天然不会漏进主循环。
- **唯一过滤 helper**：`mainLoopPartialEntries(r *Registry)` 产出每个已注册工具「可下发的白名单函数列表」= 白名单 ∩ `Functions()` ∩ `ReadOnlyFuncs()==true`，按工具名排序、函数按白名单顺序；函数集为空 / 工具未注册 / 未实现 `CatalogProvider` / `Catalog()` 返回 `visible=false` 的工具不产出（与 `WorkerCapabilityCatalog` 组内渲染口径一致）。请求体 `PartialMainLoopToolDefs` 与能力目录行 `WorkerCapabilityCatalog` 都只调它，杜绝两处口径漂移（测试 stub 缺函数时两边同时不显示，不会出现 prompt 列了请求体没有的函数）。
- 权限边界（**启动强校验，不做静默跳过**）：`ValidateMainLoopPartialFuncs()` 加入 `ValidateAll`：对表里每个已注册工具，逐个函数校验「存在于 `Functions()`」且「`ReadOnlyFuncs()[f] == true`」，否则 panic（防止以后把写函数或拼错的函数名写进白名单）；未注册的工具跳过，与 `GetLLMToolsFiltered` 语义一致。生产路径三个工具无条件注册，校验必然实际生效；因 `ValidateAll` 在启动时 panic，helper 的「缺失即跳过」只在未走 `ValidateAll` 的单测 stub 里生效。
- 表里函数顺序即请求体函数顺序与目录行顺序（同一顺序，不再一处 `Functions()` 原序一处白名单序）。

Registry 新增方法（同文件）：

```go
// PartialMainLoopToolDefs 返回 MainLoopPartialFuncs 的函数级过滤定义。
// 工具按名排序；由 mainLoopPartialEntries 派生；工具 Description 用 Catalog().ShortDesc + 固定说明。
func (r *Registry) PartialMainLoopToolDefs() []llm.ToolDefinition
// MainLoopAllowsServerFunc 执行层白名单：tool 在 MainLoopPartialFuncs 中且 func 命中其函数表。
func MainLoopAllowsServerFunc(toolName, funcName string) bool
```

- `PartialMainLoopToolDefs` 每个工具只保留白名单里的 `llm.FuncDef`（按白名单顺序）；工具级 `Description` = `Catalog().ShortDesc + "（主循环仅开放列表/查询函数，正文读写与其余操作通过 task 工具组调用）"`。跳未注册 / 未实现 `CatalogProvider` 的工具（后者启动校验已 panic）。
- 字节稳定：工具按名排序，函数按白名单顺序，`ShortDesc` 恒定；输出与 map 遍历顺序无关（测试钉死）。

### 3.3 请求体组装（`agent/orchestrator_react.go::mkLlmChatReq`）

```go
tools = filterToolDefs(o.registry.GetLLMToolsFiltered(mainLoopServerTools), excludes)
tools = append(tools, filterToolDefs(o.registry.PartialMainLoopToolDefs(), excludes)...)
mainClient := mainLoopClientTools(nil, o.subAgentOnlyClientTools)
clientDefs := buildClientToolDefs(mainClient, o.registry)
tools = append(tools, filterToolDefs(clientDefs, excludes)...)
```

- 顺序：固定服务端整工具（保持原顺序）→ 部分工具（按名排序：`document`、`html`、`image`）→ client 工具（沿用现有顺序）；部分工具追加在固定服务端工具之后、client 工具之前，不额外抖一次前缀缓存。字节稳定测试钉住该顺序。
- `filterToolDefs` 按工具名剔除 `tool_excludes`，部分工具同样受配置约束。
- plan / work 共用本函数，tools 字节仍一致；新增函数都只读，plan 执行层校验放行。

### 3.4 执行层 guard（`agent/orchestrator_tools.go`）

- `mainLoopAllowsServerTool(name)` 改为 `mainLoopAllowsServerTool(tool, func)`，内部：`slices.Contains(mainLoopServerTools, tool)` 或 `tool.MainLoopAllowsServerFunc(tool, func)`。
- 调用点传入 `tc.Tool, tc.Function`；拒绝文案沿用「主循环无权调用工具 'x__y'（重内容工具必须通过 task worker）」。
- 既有测试调用点同步改签名：`agent/raw_content_access_test.go:21`（`raw_content` 整工具）、`agent/context_cache_tools_test.go:191`（`event` 整工具）。
- 只改请求体不改 guard 等于没改：这是防幻觉 / 旧历史里 `document.create_document`、`html.get` 等越权调用的执行层兜底。

### 3.5 能力目录补一行（`tool/worker_groups.go::WorkerCapabilityCatalog`）

现状介绍句写死「主循环请求体里已直接提供的工具（如 event）可直接调用，不必派 task」，而目录把 `document` / `html` / `image` 全列在「通过 task 使用的工具组」下。若不同步，prompt 与请求体 schema 打架（西安会话的教训就是手写说明漂移）。

在介绍句后追加一行，由同一 helper `mainLoopPartialEntries(r)` 派生（与 §3.2 请求体同序、同过滤）：

```
主循环已直接下发（可直接调用，不必派 task）：document.query_documents、document.list_documents、document.list_tags；html.list、html.list_tags；image.list_images、image.search_images
```

- 工具按名排序、函数按白名单顺序；未注册的工具 / 无可下发函数的工具不出现；无条目时不输出空行；输出确定（与 map 遍历无关）。
- 计划模式 / work 模式 system prompt 仍共用同一份字节。
- `WorkerCapabilityCatalog` 里既有「（如 event）」保持不变（`event` 整工具下发是现状）。

### 3.6 `note` 工具下线

- `server/internal/appinit/tools.go`：删除 `reg.Register(tool.NewLoggingWrapper(tool.NewNoteTool(...), ...))` 一行（`entityPurger` 仍用于 `ToolsBundle.EntityPurger` 与别处，保留）。
- 先搬符号（§2.3）：`defaultQueryLimit` / `maxQueryLimit` → `tool/message_search.go`；`mockNoteEmbedder` → `tool/event_edges_test.go`。
- 删除 `server/internal/tool/note.go`、`note_test.go`、`note_retired_test.go`。
- 测试与配置清理：
  - `tool/tool_metadata_test.go`：元数据契约列表删 `&NoteTool{}`。
  - `tool/worker_catalog_test.go`：删 `"note": &NoteTool{}` 条目（该测试断言非 worker 组工具 `Catalog().Groups` 为空）。
  - `server/conf/config.yaml`：删除已无意义的 `tool_excludes: [note]` 及上方 note 注释（改为 `tool_excludes: []` 或删该 key；保留向量/检索的 note 域配置）。其它 `conf/config*.yaml` 无 `tool_excludes: [note]`。
- 不受影响：`unified_search` 的 `note` 检索域（旧数据只读）、`record_memory`、`record_loop_tools.go` 的 legacy note 后台流程、`service.NoteRepo` / `/api/notes` 相关接口、批注回复后台（它通过 `ReadOnlyToolDefinitions()` 取只读函数，少掉 note 的只读函数符合下线预期）。

### 3.7 接入 `ValidateMainLoopPartialFuncs` 后的既有测试 fixture 调整

`ValidateAll` 新增强校验后，现有测试 stub 需要补齐白名单函数与只读声明，否则既有 `ValidateAll` 用例会 panic：

- `tool/worker_catalog_test.go`：
  - `expectedProductionEntries` **保持与真实 `Tool.Catalog()` 一致不改**（`TestRealToolCatalogWorkerGroups` 拿真实 `DocumentTool` / `HTMLArtifactTool` 的 `Catalog().Funcs` 做等值比较，真实 Catalog 的 `Functions()` 本就含白名单函数，只是 `Funcs` 列表不含它们）；golden 渲染只用 `ShortDesc`，不受影响。
  - `productionLikeRegistry` 注册时把 stub 的 `fns` 取为 `entry.Funcs` 加上该工具的白名单函数（stub 的「全部函数定义」与 `CatalogEntry.Funcs` 解耦，后者仍等于 mirror），并为白名单函数设置 `ro: map[string]bool{...: true}`。
  - `expectedWorkerCatalogGolden` 加入 §3.5 的新直接调用行。
  - 新增 `ValidateMainLoopPartialFuncs` 用例：白名单函数缺失 panic、非只读 panic、未注册工具跳过。
- `agent/worker_test.go`：`TestMkLlmChatReq_WorkMode_FixedToolSet` 当前把 `document` / `html` / `image` 注册成 `fns: ["fn"]`、无只读映射且无 `catalog`（`Catalog()` 返回 `visible=false`），新 helper 会按规则跳过它们导致旧断言假性通过。改为给这三个 stub 补白名单函数 + `readOnly` + `catalog: &tool.CatalogEntry{ShortDesc: ...}`，断言改为「`document` / `html` / `image` 进请求体且只含各自白名单函数，不含非白名单函数」，其余 `web` / `unified_search` / `message_search` / `get_summary` / `expose_tools` 仍不出现；`TestMainLoopToolSet` 的结构回归见下条。
- `agent/promptbuilder/tool_catalog_test.go`：`newCatalogTestRegistry` 给 stub 补白名单函数 + `ReadOnlyFuncs` 实现（`catalogFakeTool` 目前恒返回 nil），`expectedToolSection` golden 加入新行；「不泄漏非白名单函数」的断言同时覆盖新行只列白名单函数。
- `agent/tool_catalog_request_test.go`：`newRequestCatalogRegistry` 给 `document` / `html` / `image` stub 补白名单函数与 `readOnly` 映射；断言改为——请求体含 `document`（仅 3 个白名单函数）/ `html`（仅 2 个）/ `image`（仅 2 个），仍不含 `web` / `unified_search` / `message_search` / `get_summary` / `profile` / `expose_tools`，`defsJSON` 禁词保留 `create` / `get_document` 等非白名单函数；plan/work 字节一致断言保留。
- `agent/worker_test.go::TestMainLoopToolSet`（及 `TestMkLlmChatReq_WorkMode_FixedToolSet`）：保留整工具集断言，并新增部分白名单结构回归——`tool.MainLoopPartialFuncs` 键集恰为 `document/html/image`、每个函数在该工具 `ReadOnlyFuncs` 为 true（防回流 + 防写函数混入）；`TestMkLlmChatReq_WorkMode_FixedToolSet` 断言改为白名单函数级。

## 4. 改动文件清单

| 文件 | 改动 |
|---|---|
| `server/internal/tool/main_loop.go`（新） | `MainLoopPartialFuncs`、`mainLoopPartialEntries`（唯一过滤 helper）、`ValidateMainLoopPartialFuncs`、`Registry.PartialMainLoopToolDefs`、`MainLoopAllowsServerFunc`、目录行渲染 helper |
| `server/internal/tool/main_loop_test.go`（新） | 白名单过滤 / 字节稳定 / 启动校验 / 目录行 / `note` 移除单测 |
| `server/internal/agent/main_loop_tools_test.go`（新） | 主循环白名单表与 `executeConcurrently` guard 单测 |
| `server/internal/tool/catalog.go` | `ValidateAll` 增加 `ValidateMainLoopPartialFuncs` |
| `server/internal/tool/worker_groups.go` | `WorkerCapabilityCatalog` 追加由 `mainLoopPartialEntries` 派生的直接调用行 |
| `server/internal/agent/main_loop_tools.go` | `mainLoopAllowsServerTool(tool, func)` 支持 `(tool, func)`；注释更新 |
| `server/internal/agent/orchestrator_react.go` | `mkLlmChatReq` 追加 `PartialMainLoopToolDefs()` |
| `server/internal/agent/orchestrator_tools.go` | guard 调用传 `tc.Tool, tc.Function` |
| `server/internal/agent/raw_content_access_test.go` | `mainLoopAllowsServerTool` 调用改新签名（`"raw_content", ""` 或所选函数名） |
| `server/internal/agent/context_cache_tools_test.go` | 同上（`event`） |
| `server/internal/agent/worker_test.go` | `TestMainLoopToolSet` 增加部分白名单表键集 + 只读性断言；`TestMkLlmChatReq_WorkMode_FixedToolSet` 三个 stub 补白名单函数 + `readOnly` + `catalog`，断言改白名单函数级 |
| `server/internal/appinit/tools.go` | 删 `note` 注册（保留 `entityPurger`） |
| `server/internal/tool/note.go` / `note_test.go` / `note_retired_test.go` | 删除 |
| `server/internal/tool/message_search.go` | 接收 `defaultQueryLimit` / `maxQueryLimit` 常量 |
| `server/internal/tool/event_edges_test.go` | 接收 `mockNoteEmbedder` 测试替身 |
| `server/internal/tool/tool_metadata_test.go` | 删 `&NoteTool{}` 条目 |
| `server/internal/tool/worker_catalog_test.go` | 删 note 条目；补白名单函数/`ro`/golden 新行；新增部分白名单校验用例 |
| `server/internal/agent/promptbuilder/tool_catalog_test.go` | stub 补白名单函数 + 只读映射；golden 加新行 |
| `server/internal/agent/tool_catalog_request_test.go` | stub 补白名单函数 + 只读映射；断言改为白名单函数级 |
| `server/conf/config.yaml` | 清 `tool_excludes: [note]` 及 note 注释 |
| `docs/design/worker-subagent/design.md` | 尾部追加「后续变更（2026-12-22）」 |
| `docs/design/tool-capability-catalog/design.md` | 尾部追加「后续变更（2026-12-22）」 |
| `docs/design/plan-mode-readonly.md` | 尾部追加「后续变更（2026-12-22）」（plan 可直接调用三工具白名单只读函数，修正「document/html 只在 worker」旧描述） |
| `docs/design/html-artifact/design.md` | 尾部追加「后续变更（2026-12-22）」（`note` 工具下线 + `conf/config.yaml` 的 `tool_excludes: [note]` 清理） |
| `docs/code-review/main-loop-list-tools/2026-12-22.md` | 本轮评审记录（设计评审 + 实现评审） |

## 5. 测试计划

| 测什么 | 断言 |
|---|---|
| `PartialMainLoopToolDefs` 过滤 | 仅含白名单函数（`document` 3 / `html` 2 / `image` 2），不含 `create_document` / `get_document` / `html.get` 等；工具按名排序、函数按白名单顺序；未注册工具跳过 |
| 字节稳定 | 连续两次调用序列化结果一致；与白名单 map 遍历顺序无关；请求体函数顺序 == 目录行函数顺序；请求体 tools 顺序为固定服务端工具 → 部分工具 → client 工具 |
| 启动校验 | 白名单含不存在函数 → panic；含非只读函数 → panic；未注册工具不 panic |
| 主循环 guard | `document.query_documents` / `html.list` / `image.list_images` 放行；`document.get_document` / `document.create_document` / `html.get` / `web.search` 拒绝 |
| 请求体组装 | `mkLlmChatReq` 的 tools 含 11 个整工具 + 3 个部分工具；`document` 只有白名单 3 个函数、`html` 2 个、`image` 2 个；其余 worker 工具与 `expose_tools` 不出现；`tool_excludes` 仍能按工具名剔除部分工具；plan/work 工具字节一致 |
| 能力目录 | `WorkerCapabilityCatalog` 含派生的直接调用行（与请求体同函数集同序）；未注册工具不出现；两次渲染一致；`toolCatalogProvider` 输出含该行；测试 stub 缺白名单函数时目录行不列该函数（与请求体同步） |
| 主循环集成 | mock LLM 首轮调 `document.list_documents` → 工具执行放行 → 结果回填；伪造 `document.create_document` → 被 guard 拒绝且错误信息提示走 task |
| 结构回归 | `TestMainLoopToolSet` 钉 `MainLoopPartialFuncs` 键集恰为 `document/html/image`，且每个函数只读 |
| `note` 下线 | `InitTools` 后 registry 无 `note`；`ReadOnlyToolDefinitions` / 目录不含 note；`ValidateAll` 不炸；`tool` 包与 `agent` 包全编译（含搬走的常量/替身） |
| `make ci` | 全绿，覆盖率 ≥ `COVER_MIN`（主流程新增逻辑 ≥90%） |

真机 / dev 冒烟（缝）：真 LLM 跑一次对话——「最近写过哪些文档」→ 主循环直接调 `document.query_documents` 回答；「把那篇改一下」→ 先查列表拿 id 再 `task(content, known_context=[doc_id])`；「用我发的图改一下」→ `image.list_images(scope=turn)` 拿 id 调 `edit_image`；日志无越权拦截报错、无 `[post_chat_group]` 报错。

## 6. 风险与取舍

| 风险 | 说明 | 应对 |
|---|---|---|
| 请求体 token 增加 | 7 个函数 schema（中文描述）每轮随 tools 下发，预估约 1–2k token（实现后实测序列化长度并记录到实现记录）；前缀缓存命中后增量小 | 只放路由必需的 7 个；不放 `get_*` / 检索类；不新增配置开关 |
| 模型在主循环多用列表函数 | 结果有分页上限，最坏 `html.list(limit=30)` 约 6k 字符被通用投影 10k 兜底存 `raw_id` | 可接受；若实测膨胀明显，再收紧上限或函数集 |
| 白名单漂移 | 以后在部分工具里加写函数或改函数名，prompt/请求体/guard 不同步 | 启动校验（存在 + 只读）+ 单测钉死函数集；请求体与目录行共用同一 helper 和顺序 |
| `note` 删除影响批注回复后台 | 后台只读工具集少了 note 只读函数 | 笔记已停写；真机冒烟确认批注回复链路无报错 |
| `note` 删除连带的编译断裂 | 常量在 note.go、测试替身混在 note_test.go | §2.3 先搬再删；`make ci` 覆盖 `tool` 包全编译 |
| 测试 fixture 大量补 stub | 新增启动校验 + 目录行让多处 golden/stub 需要补齐 | §3.7 已逐文件列清，避免实现时边跑边猜 |
| `image_gen.edit_image` 文案与 schema 一致 | 删 `note` 同时确保 `image.list_images` / `search_images` 进了主循环，文案不再指向不存在的工具 | 集成测试 + 真机冒烟覆盖改图路径 |

## 7. 不做（YAGNI）

- 不放 `document.get_document` / `html.get` / `list_annotations`（正文级读取仍走 worker）。
- 不把 `image` 塞回 `mainLoopServerTools` 走整工具特例（统一走函数级表）。
- 不顺手收窄 `event` 的主循环全量暴露（另开）。
- 不引入请求体 token 预算、动态裁函数、配置化的主循环工具开关。
- 不改 worker 侧重复的列表函数定义（共享同一实现，无重复代码）。

## 8. AGENTS.md 影响（release 收口）

- Tool 表：删除 `note` 行（`note` 工具已下线；`Note` 数据模型与 `/api/notes`、`unified_search` 的 note 域仍在）。
- 「主循环固定工具集 + worker 工具组」段：主循环请求体除固定小工具集外，还直接下发 `document`（`query_documents`/`list_documents`/`list_tags`）、`html`（`list`/`list_tags`）、`image`（`list_images`/`search_images`）的函数级白名单；执行层白名单按 `(tool, func)` 放行。
- 「Tool 系统」校验句：补 `ValidateMainLoopPartialFuncs`（白名单函数存在 + 只读，违规 panic）。
- 配置说明：`tool_excludes` 不再含 `note`。

## 9. 实现记录

- 2026-12-22：按本稿实现。`tool/main_loop.go`（白名单 + `mainLoopPartialEntries` 单一 helper + `ValidateMainLoopPartialFuncs` + `PartialMainLoopToolDefs` + `MainLoopAllowsServerFunc` + 目录行），请求体/执行层/目录行接线完成；`note` 注册与 `tool/note*.go` 删除，`defaultQueryLimit`/`maxQueryLimit` 搬至 `message_search.go`、`mockNoteEmbedder` 搬至 `event_edges_test.go`，`conf/config.yaml` 的 `tool_excludes` 清空。
- 序列化长度实测：7 个部分函数定义 JSON 共 **5865 字节**（约 1.5k token）。
- 覆盖：`main_loop.go` 各函数 100%，`WorkerCapabilityCatalog` 91.7%（既有其余分支）；`make ci` 全绿，总覆盖率 85.89%（≥ 80%）。
- 设计评审：4 轮，最终 `VERDICT: PASS`（记录见 `docs/code-review/main-loop-list-tools/2026-12-22.md`）。
- 未验：真机/真 LLM 冒烟（需用户执行）。
- 实现评审：1 轮 MINOR（2 P3：状态/§4 补新测试文件；`tool_excludes` 部分工具断言），已修复。

## 9. 后续变更（2026-12-22）：push_card 加入主循环部分函数

- 主循环部分白名单追加 `document.push_card`、`html.push_card`（`tool.MainLoopPartialFuncs`）；`PartialMainLoopToolDefs` 工具描述改为通用措辞「主循环仅开放只读函数，正文读写与其余操作通过 task 工具组调用」。
- 能力目录「主循环已直接下发」行自动派生两个新函数；请求体/执行层/校验沿用同一 helper，plan/work tools 字节仍一致。详见 `docs/design/push-card/design.md`。
