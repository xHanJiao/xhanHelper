# 主循环工具能力目录：由工具元数据生成，替代手写组说明

> 2026-12-21 · 状态：**已实现、实现评审通过（第 2 轮 VERDICT: PASS）、非 UI 测试门与 L3 隔离 smoke 通过（开发提交 `7bf3b80a`，评审修复 `eb8145c2`；执行记录见 test-plan §9，代码评审见 `docs/code-review/tool-capability-catalog/2026-12-21.md`）**
> 配套测试计划：`docs/design/tool-capability-catalog/test-plan.md`
> 关联：`docs/design/worker-subagent/design.md`、`docs/design/context-cache-layout/design.md`、`docs/design/compaction-history-fallback/design.md`、`docs/design/context-governance/worker-cost.md`
> 事故来源：2026-12-17 会话「西安射频测试薪资调研」，主循环不知道 worker `content` 组里有 `html` 工具（灵阅页面），把任务写成写本地 `.html` 文件，见 §0。

---

## 0. 背景与用户拍板

### 0.1 现象与根因

- 会话「西安射频测试薪资调研」（主会话 `3c5bc52f-...`）里，用户要求「给我做一个 html 说明后端和全栈的薪资」。
- 主循环固定工具集只有 `task` + 轻量工具（无 `document/html/web/image/...`），重内容工具都在 worker 四组里。主循环能看到的相关文字只有：
  - `promptbuilder/static.go` 的 `subagentPriorityRule`：「改文档 / 改 HTML / 联网调研 → task(tools=["content"])」；
  - `tool/task.go` 的 `Description`：「content：文档 / HTML / 网页 / 找图」；
  - `toolCatalogProvider`：「document / html / web / unified_search / image 检索 / fs 写必须用 task」。
- 这些都是一句手写概括。真正写明「html 工具 = 灵阅、右栏 HTML 页面、产出 artifact_id」的 `Catalog().ShortDesc` 只给旧渐进式目录用，**从未进入主循环 system prompt**；worker playbook 只在 worker system prompt。
- 结果：主循环给 worker 写 brief 时明确要求「写入工作区 `xian-backend-vs-fullstack-salary.html`」，并选了 `content + files`；worker 手里有 `html__create` / `html__patch`，却按 brief 走了 `fs__write` 写本地文件（17,055 bytes）。
- 同类风险：任何工具能力变化（新增工具、改语义）都要手改 `static.go` / `task.go` 两处英文说明，极易漂移；`Catalog()` 里的事实源没有和主循环联动。

### 0.2 本轮用户拍板

1. **主循环要知道自己「到底能做什么」**，即使实际执行必须通过 `task` 子任务；不把重工具 schema 放回主循环。
2. 采用 **方案 A**：主循环 system prompt 加入**工具级短描述的能力目录**（工具组 + 工具名 + `Catalog().ShortDesc`），不列函数 schema / 参数 / 函数名。
3. 放在 system prompt 的 **「工具使用」段**，复用 `promptbuilder` 的 builder 体系；目录做成类似「tool builder」的机制，**与注册的 tool 联动**：注册/修改工具能力后目录自动同步。
4. **组归属收进 `CatalogEntry.Groups`（单一事实源）**：worker 的工具组 serverTools 不再单独手写，由 registry 按 `Groups` 推导；目录也按同一份 `Groups` + `Catalog().ShortDesc` 生成。
5. 目录用**更多层级**方便阅读：`## 工具使用` → `### 通过 task 使用的工具组` → `#### 组名（组说明）` → 每工具单独一行 `- name：ShortDesc`。
6. **本轮只出设计文档与测试文档，不开发**；文档经 subagent 评审通过后停下来等用户信号。

### 0.3 非目标

- 不把 `document` / `html` / `web` / `unified_search` / `image` 等 worker 工具定义加回主循环请求体 `tools`；主循环仍固定工具集 + 客户端 canonical 白名单。
- 不恢复主循环 `expose_tools` / 通用动态工具代理；worker 内部组级 `expose_tools` 保持原样。
- 不改 worker playbook 内容与 worker 输出契约（`worker_result`）。
- 不改工具执行逻辑/参数 schema/数据库/配置项；不改 `note` 退役、`image_gen` 条件注册、`tool_excludes` 语义。
- 不新增/删除工具组（仍是 content / retrieval / files / browser 四组）；旧会话 `logs` 组过滤保持原样。
- 不改 `mainLoopServerTools` / `mainLoopClientWhitelist` / plan 执行层只读限制。

---

## 1. 现状梳理

| 位置 | 现状 |
|---|---|
| `server/internal/tool/tool.go` | `CatalogEntry{ShortDesc, Funcs, Others}` + 可选接口 `CatalogProvider`；`ShortDesc` 已有各工具能力短描述（`html_artifact.go:105` 已写「灵阅：生成/改/读/删右栏可打开的 HTML 页面…」） |
| `server/internal/tool/catalog.go` | `ValidateCatalog()` 只遍历**非 hidden、非 expose_tools**工具，强制实现 `CatalogProvider` 且 `ShortDesc` 非空、`Funcs` 已定义 |
| `server/internal/tool/registry.go` | `Register`/`HideTool`/`VisibleToolNames`/`GetLLMToolsFiltered`；无组归属/能力目录概念 |
| `server/internal/agent/worker.go` | `workerGroupOrder` / `workerGroupSpecs`（手写 `serverTools`、`clientWhitelist`、`requiresClient`、`playbook`）；`buildWorkerToolset` 按 specs 的 `serverTools` 取定义；`workerExposeDef` 只用四个组名 |
| `server/internal/agent/promptbuilder/builder.go` | `NewPromptBuilder(basePrompt, _ *tool.Registry, ...)`：**传入的 registry 被忽略**；`postRoleStatic = [toolCatalogProvider]` |
| `server/internal/agent/promptbuilder/static.go` | `toolCatalogProvider.Render` 手写固定三句；`subagentPriorityRule` 手写组能力/工具映射 |
| `server/internal/tool/task.go` | `TaskTool.Description` 手写四组能力说明和「何时用」示例；`Catalog()` 也只写组名 |
| `server/internal/tool/profile.go` | `HideTool("profile")`，仅 worker retrieval 可见；**未实现 `Catalog()`**（因 hidden 被 `ValidateCatalog` 跳过） |
| `server/internal/appinit/tools.go` | 注册全部工具 → `HideTool("profile")` → `ValidateNativeFC` / `ValidateReadOnlyFuncs` / `ValidateCatalog` |
| 测试 | `promptbuilder/builder_test.go` 断言主循环 system prompt 含 `task`/`retrieval`、**不再注入完整工具目录**；`subagent_test.go` / `browser_user_tab_test.go` 直接断言 `workerGroupSpecs[*].serverTools`；多处 fake tool 不带 `Catalog/Groups` |

关键事实：

1. `Catalog()` 已经是「能力描述」事实源，但目前只被旧渐进式目录用（P3 后主循环不再调用）；hidden `profile` 被校验跳过且无 `Catalog()`。
2. worker 组归属有两份手写：组规格的 `serverTools`，以及 `Catalog` 的 try 目录；必须合并成一份。
3. `promptbuilder` 与 `agent` 的依赖方向是 `agent → promptbuilder → tool`；`promptbuilder` 不能 import `agent`，因此**组元数据要放在 `tool` 包**，两边共用。
4. `web` 同时属于 `content` 和 `browser` 组（`workerGroupSpecs` 现状如此）；`web` 可能因 `web_tools.enabled=false` / 缺 key 而不注册，目录与 worker 工具集都必须自然跳过它，不能 panic。

---

## 2. 方案设计

### 2.1 单一事实源：`CatalogEntry.Groups` + tool 包组元数据

#### 2.1.1 工具元数据（`server/internal/tool/tool.go`）

`CatalogEntry` 增加 `Groups []string`（无 JSON 序列化需求）：

```go
type CatalogEntry struct {
    ShortDesc string   // 工具能力短描述（主循环能力目录 + worker 文档）
    Funcs     []string // 保留既有字段（校验仍生效）
    Others    string   // 保留既有字段
    Groups    []string // worker 工具组归属；空=不经 worker 组暴露（主循环专属/基础工具）
}
```

各组归属（只填 worker 四组中的 server 工具）：

| 工具 | `Groups` | 备注 |
|---|---|---|
| `document` | `["content"]` | 保持 |
| `html` | `["content"]` | `ShortDesc` 补充「产出 artifact_id，不是本地 .html 文件」 |
| `image` | `["content"]` | 保持 |
| `web` | `["content", "browser"]` | 跨组；条件注册，未注册时自动跳过 |
| `profile` | `["retrieval"]` | **新增 `Catalog()`**（hidden 但 worker 可见） |
| `unified_search` | `["retrieval"]` | 保持 |
| `message_search` | `["retrieval"]` | 保持 |
| `get_summary` | `["retrieval"]` | 保持 |
| `event` | `["retrieval"]` | 主循环本身也有 `event` 工具 schema，同时属于 retrieval 组 |
| `note` | 空 | 不在任何 worker 组（保持现状） |
| `datetime` / `calculator` / `raw_content` | 空 | worker 常驻基础工具（`workerBaseServerTools`），非组专属；主循环已有 schema，不列目录 |

`html_artifact.go` 的 `Catalog().ShortDesc` 目标文案：

```text
灵阅：生成/改/读/删右栏可打开的 HTML 页面（对比/时间线/总结），每页带 1–5 个标签；产出 artifact_id，不是本地 .html 文件
```

`profile.go` 新增 `Catalog()`：

```go
func (t *ProfileTool) Catalog() (CatalogEntry, bool) {
    return CatalogEntry{
        ShortDesc: "用户画像。只读查询稳定层事实：称呼/出生日期/籍贯/职业/重要关系等。",
        Funcs:     []string{"get"},
        Groups:    []string{"retrieval"},
    }, true
}
```

#### 2.1.2 Worker 组元数据与展示信息（`server/internal/tool/worker_groups.go` 新文件）

```go
// 组 ID 常量（agent 复用，替代重复字符串）
const (
    WorkerGroupContent   = "content"
    WorkerGroupRetrieval = "retrieval"
    WorkerGroupFiles     = "files"
    WorkerGroupBrowser   = "browser"
)

// WorkerGroupOrder — 固定组顺序（目录排序 + worker 规范化共用，字节稳定）
var WorkerGroupOrder = []string{WorkerGroupContent, WorkerGroupRetrieval, WorkerGroupFiles, WorkerGroupBrowser}

// WorkerClientToolMeta — 客户端工具组的静态展示条目（客户端工具不在服务端 registry）
type WorkerClientToolMeta struct {
    ServerName string // 对应 ClientWhitelist 的 key，如 "fs" / "browser" / "ui"
    Name       string // 展示名，如 "fs" / "ui.ask_user"
    ShortDesc  string
}

// WorkerGroupMeta — 一个 worker 组的展示/依赖/客户端白名单元数据。
// server 工具成员由 registry.CatalogEntry.Groups 推导，不在这里重复；
// ClientWhitelist 与 ClientTools 同属这一份元数据（展示名与执行白名单不再分属两个包）。
type WorkerGroupMeta struct {
    ID              string
    Label           string                      // 展示标题：如 "content（文档 / HTML / 联网 / 找图）"
    RequiresClient  bool                        // 需 Mac 客户端在线（静态备注；须与 ClientWhitelist 非空一致）
    ClientWhitelist map[string][]string         // server_name → 允许函数（nil=整组放行），仅 files/browser 非空
    ClientTools     []WorkerClientToolMeta      // 展示条目，须覆盖 ClientWhitelist 的每个 server_name
}
```

四组元数据：

| 组 ID | Label | RequiresClient | ClientWhitelist | ClientTools（展示用静态条目） |
|---|---|---|---|---|
| `content` | `content（文档 / HTML / 联网 / 找图）` | false | — | — |
| `retrieval` | `retrieval（画像 / 记忆 / 历史 / 事件检索）` | false | — | — |
| `files` | `files（本地文件与命令，需 Mac 客户端在线）` | true | `fs: nil`、`shell: nil` | `fs`（ServerName=fs）：本地文件 glob/grep/read/write/edit；`shell`（ServerName=shell）：本地命令 run |
| `browser` | `browser（网页交互与用户介入，需 Mac 客户端在线）` | true | `browser: nil`、`ui: nil` | `browser`（ServerName=browser）：网页交互/标签页；`ui.ask_user`（ServerName=ui）：验证码/登录墙等用户介入 |

`web` 跨组去重规则：按 `WorkerGroupOrder` 遍历，首次出现的 `Groups` 含该组的 server 工具输出完整 `- name：ShortDesc`；后续组再次包含同一 server 工具时输出 `- name：同 <首次组>`（当前即 `browser` 组内 `- web：同 content`）；未注册的 `web` 两处都不输出。

组内输出顺序：**先 client 工具（`ClientTools` 元数据顺序），后 server 工具（按名称字典序；跨组重复工具在 server 位置输出「同 <首次组>」）**。只有 client 的 `files` 输出 fs→shell；`browser` 输出 browser→ui.ask_user→web（web 为「同 content」）；content/retrieval 只有 server 工具。

### 2.2 Registry 派生方法（`server/internal/tool/worker_groups.go`）

```go
// WorkerToolsForGroups 返回这些 worker 组可用的已注册 server 工具名
// （由所有工具的 CatalogEntry.Groups 与 groups 交集推导；包含 HideTool 的 profile；
//  未注册的可选工具自然缺席；结果按工具名字典序，字节稳定）。
func (r *Registry) WorkerToolsForGroups(groups []string) []string

// WorkerGroupServerTools 返回某一组当前的 server 工具名（按字典序）。
func (r *Registry) WorkerGroupServerTools(group string) []string

// WorkerCapabilityCatalog 生成主循环 prompt 的「通过 task 使用的工具组」Markdown 片段。
// 固定组顺序；组内先 client 工具（元数据顺序）后 server 工具（名称字典序）；空组（无 server 且无 client）省略。
// 输出确定：与 map 遍历顺序、注册顺序无关。nil receiver 返回空串（PromptBuilder 测试降级路径）。
func (r *Registry) WorkerCapabilityCatalog() string
```

行为细节：

- `WorkerToolsForGroups` 只返回**已注册**且 `Groups` 命中请求组的工具；不检查 `IsHidden`（`profile` 必须能被 retrieval 组拿到）；`expose_tools` 不在 registry（保持现状）。
- 组内顺序：先 `ClientTools`（元数据顺序）后 server 工具（按 `sort.Strings` 字典序；不额外维护第二份顺序表；当前 content server 为 `document, html, image, web`，retrieval 为 `event, get_summary, message_search, profile, unified_search`，browser server 为 `web` 且渲染在 browser/ui.ask_user 之后）。
- `WorkerCapabilityCatalog` 与 `WorkerGroupMeta` 的展示信息同源；空组（例如测试用空 registry 且无 client 工具的 content/retrieval）不输出标题；`files`/`browser` 有静态 client 工具，即使 server registry 为空也会输出（仅测试场景；生产 registry 全量注册）。
- `nil *Registry`：`WorkerCapabilityCatalog` 返回空串（`PromptBuilder` 测试可用 nil registry；生产 appinit 必传非 nil，见 §2.4）；其余方法（`WorkerToolsForGroups` / `WorkerGroupServerTools`）对 nil receiver **直接 panic**（必需的接线依赖，炸在明处，不在热路径静默返回空）。

### 2.3 主循环能力目录的精确输出

`Registry.WorkerCapabilityCatalog()` 输出如下（`## 工具使用` 标题与首尾固定句由 `promptbuilder` 提供；组内先 client 后 server 字典序）：

```markdown
## 工具使用

工具定义已随请求体（原生 function calling）下发，按定义直接调用。

### 通过 task 使用的工具组

以下列出的工具可通过 `task` 的 `tools` 参数按指定工具组调用：brief 写清目标、要用的工具与期望产出（如 html 页面 → artifact_id）。主循环请求体里已直接提供的工具（如 event）可直接调用，不必派 task。

#### content（文档 / HTML / 联网 / 找图）

- document：文档。写/查/改/删 Markdown 文档，看用户划的线和批注。逐日流水/台账归这里（有就追加、没有就建）；其余用户明确要求才用。创建时须声明 audience（finished=给用户读 / internal=给助手后续用）。
- html：灵阅：生成/改/读/删右栏可打开的 HTML 页面（对比/时间线/总结），每页带 1–5 个标签；产出 artifact_id，不是本地 .html 文件
- image：图片。浏览/搜索用户上传的图片（含描述），给文档或 HTML 页面配图时用来挑图。
- web：联网。搜索网页 / 抓取网页正文（DeepSeek 官方 Search/Fetch）。

#### retrieval（画像 / 记忆 / 历史 / 事件检索）

- event：事件管理。查事件全文、关注、改名、删除、合并重复事件。
- get_summary：对话摘要。按时间/ID 查过去聊了什么。
- message_search：历史消息。按时间/ID 精确查。语义/关键词检索走 unified_search。
- profile：用户画像。只读查询稳定层事实：称呼/出生日期/籍贯/职业/重要关系等。
- unified_search：统一检索。语义/关键词搜记忆、笔记、摘要、事件、历史消息；history 关键词默认最近 90 天。

#### files（本地文件与命令，需 Mac 客户端在线）

- fs：本地文件 glob/grep/read/write/edit
- shell：本地命令 run

#### browser（网页交互与用户介入，需 Mac 客户端在线）

- browser：网页交互/标签页
- ui.ask_user：验证码/登录墙等用户介入
- web：同 content

事件查询/关注可直接用 event 工具（需要多轮深挖时再派 task(tools=["retrieval"])）。
回复时直接输出纯文本即可，**严禁在文本中输出 JSON 格式内容**。如需调用工具，必须使用函数调用接口。
```

说明：

- 目录只列工具名 + `ShortDesc`，**不列函数名、参数 schema、参数说明**（A 方案；函数细节由 worker 请求体的工具定义提供）。
- `event` 同时是主循环固定工具（请求体自带 schema）和 retrieval 组成员，因此它在 retrieval 组中列出（worker 也能用），但导语与尾句都明确「主循环请求体已直接下发的工具可直接调用，不必派 task」；避免模型误以为 event 必须走 task（与 `context-cache-layout` 把 event 放回主循环的决策一致）。
- 固定句沿用现有 `toolCatalogProvider` 文案；`### 通过 task 使用的工具组` 及其后到最后一个 `####` 组内工具由 `Registry.WorkerCapabilityCatalog()` 生成；`事件查询/关注可直接用 event 工具…` 与 JSON/FC 约束保留在 provider 尾部。
- 体积：含 `## 工具使用` 标题的期望段约 **1129 字符 / 2267B**（精确统计自 §2.3 预览；旧段约 255 字符 / 475B，净增约 874 字符 / 1792B）；不随请求变化，DeepSeek 前缀缓存只需一次 miss。
- 若 `web` 未注册，content 组少 `- web` 行、browser 组少 `- web：同 content` 行，其余不变；若某组无任何可渲染条目则整组省略（生产不会）。

### 2.4 PromptBuilder 接入（复用 builder 体系）

`server/internal/agent/promptbuilder/builder.go` / `static.go`：

1. `NewPromptBuilder(basePrompt string, registry *tool.Registry, ...)` 不再忽略 registry；构造 `&toolCatalogProvider{registry: registry}`（字段名不叫 builder 新包，沿用现有 provider 机制）。
2. `toolCatalogProvider.Render` 输出固定头 + `registry.WorkerCapabilityCatalog()`（若 registry 非 nil 且返回非空）+ 固定尾；与现状一样由 `postRoleStatic` 渲染在 `## 工具使用` 段（在角色定义之后、`toolRules` 的 `## 子任务优先` 等之前）。**计划：不新增 Layer、不改其它 provider 顺序**。
3. `nil` registry 行为：`toolCatalogProvider` 只输出固定头尾（无能力目录），供现有大量单测 `NewPromptBuilder("base", nil, ...)` 保持编译/无 panic；生产由 `appinit/agents.go` 传 `tools.Registry`（非 nil，§1 现状）。在 `NewPromptBuilder` 注释写明该约定。
4. `plan` / `work` 仍调用同一份 `Build`；不按 mode 渲染差异；`BriefAnswer` / `VoiceMode` 条件不变。
5. 清理手写重复（防止继续漂移）：
   - `static.go::subagentPriorityRule`：删除手写的工具能力/组映射句式（改文档 / 改 HTML / 联网调研 → content 等），保留操作规则（轻量主循环、fs/shell 只读、`browser.list_tabs` 用户标签流程、task 拆分、`task_id` 复用、预声明工具组、`worker_result` 归纳）；改为「工具组能力见上方『工具使用』目录，按任务选 `task(tools=[...])`」。
   - `tool/task.go::Description`：删除「工具组（tools 参数，1–4 个）：- content：文档 / HTML / 网页 / 找图 …」的详细能力列表与「何时用」里的能力列举，保留：组名列表（content / retrieval / files / browser）、「各组的工具与能力见系统提示『工具使用』目录」、`files`/`browser` 需 Mac 客户端在线、预算/拆分/brief/task_id/预声明/总结规则。`Catalog()` 中 task 的 `ShortDesc` 保留组名列表（不含能力细节）。
   - `toolCatalogProvider` 不再手写「重内容工具不在主循环：document / html / web / …」名单，能力名单由目录自动提供；固定句改为上面的通用句。
6. 这是「单一事实源」的一部分：任何新工具新增/修改能力，只改该工具的 `CatalogEntry`（`ShortDesc` / `Groups`），worker 工具集与主循环目录都会联动；启动校验兜底。

### 2.5 校验：`ValidateCatalog()` 扩展 + 晚注册二次校验（`server/internal/tool/catalog.go` / `appinit`）

**必须覆盖晚注册工具**：`InitTools` 末尾只校验到内置工具；`unified_search` / `event` 在 `appinit/agents.go:88,97` 注册，`task` 在 `agents.go:305` 注册，之后原先再没有 `ValidateCatalog`。若只在 `InitTools` 调用，这些晚注册工具漏写/写错 `Groups` 不会 panic，只会静默从 worker 工具集与主循环目录消失（正是本机制要防的漂移）。

解决：新增 `Registry.ValidateAll()`（依次调 `ValidateNativeFC()` / `ValidateReadOnlyFuncs()` / `ValidateCatalog()`）：
- `InitTools` 末尾保持惰性 `ValidateAll()`（内置工具早 fail-fast）；
- **把 `task` 的二次注册从 `InitAgents` 当前末尾（`appinit/agents.go:287-306`，`cronRunner.Start` / `StartChatStreamSweeper` / profile migration goroutine 启动之后）前移到 `orch := agent.New(...)` 之后、任何后台 goroutine/服务启动之前**，注册完 `task` 立即调用 `tools.Registry.ValidateAll()`；覆盖 `unified_search` / `event` / `task` 等晚注册工具，且校验失败在任何后台副作用开始前 panic；
  - 实现时把此前已启动的后台 goroutine 也统一后移：向量预热/清理、`InitDebugJSON` 的队列与 retention 定时任务（拆为 `NewDebugJSON` 先建 sink + `start(bgCtx)` 后启动）、`InitExtraTraceCleanup`、`InitRawContentCleanup`、`cronRunner.Start`、`StartChatStreamSweeper`、profile migration 全部在 `ValidateAll()` 之后启动；`agent.New` 只拿到未启动的 debug JSON sink；
- `appinit/event_assembly.go` 的独立 registry 已有三次校验（可保留或改用 `ValidateAll()`）。

校验内容：

1. 遍历**所有已注册工具**（去掉 `r.hiddenNames[name]` 跳过；`expose_tools` 不在 registry，如存在仍跳过）；要求实现 `CatalogProvider`、`ShortDesc` 非空、`Funcs` 引用的函数存在（保留现有）；补 `ProfileTool.Catalog()` 后隐藏工具也过校验。
2. `Groups` 校验：每个非空组名必须在 `WorkerGroupOrder` 中；同一工具 `Groups` 不允许重复。
3. 抽出纯函数 `validateWorkerGroupMetas(order []string, metas map[string]WorkerGroupMeta) error`，由 `ValidateCatalog` 调用并 panic；单测直接传坏表验证，不修改全局表（避免测试并发污染）：
   - `order` 每组 `meta` 存在、`Label` 非空、ID 匹配；
   - `RequiresClient` 与 `len(ClientWhitelist) > 0` 一致（files/browser 为 true 且有白名单；content/retrieval 均为空/false）；
   - 每个 `ClientTools` 条目 `ServerName`/`Name`/`ShortDesc` 非空；
   - `ClientTools` 的 `ServerName` 集合与 `ClientWhitelist` keys 互相覆盖（`ui` ↔ `ui.ask_user`）；无白名单的组 `ClientTools` 必须为空。
4. `agent.workerGroupSpecs` 不再持有 `clientWhitelist`/`requiresClient`/`serverTools`，统一读 `tool.WorkerGroupMeta`；`workerGroupSpecs` 只保留 `playbook`（agent prompt 文本，留在 agent 包）。
5. 可选注册工具不要求必注册（`web` 可缺席）；校验只针对已注册工具及其声明的 `Groups`；不把 `web` 缺失当错误。
6. `appinit/event_assembly.go` 的独立 registry（`unified_search` + `eventReadTool` + `raw_content`）仍能通过：三者均已有 `Catalog()`；`eventReadTool` 无 `Groups` 属合法（它只给拼装循环用，不在 worker 工具组）。若后续新增 hidden tool 需 worker 使用，必须补 `Catalog()` + `Groups` 并通过校验。

### 2.6 Worker 工具集推导（`server/internal/agent/worker.go`）

1. `workerGroupSpecs` 删除 `serverTools` / `requiresClient` / `clientWhitelist`，只保留 `playbook`（组 ID/顺序/依赖/白名单全部使用 `tool.WorkerGroupOrder` 与 `tool.WorkerGroupMeta`，agent 不维护第二份成员/白名单表）。明确保留 agent 侧旧名别名指向 tool 常量，不复制字面量：
   ```go
   const (
       workerGroupContent   = tool.WorkerGroupContent
       workerGroupRetrieval = tool.WorkerGroupRetrieval
       workerGroupFiles     = tool.WorkerGroupFiles
       workerGroupBrowser   = tool.WorkerGroupBrowser
   )
   var workerGroupOrder = tool.WorkerGroupOrder
   ```
   （现有测试 `browser_user_tab_test.go:140` / `subagent_test.go:502` / `ask_user_test.go:81` 直接引用这些名字，别名保持编译与语义不变。）`playbook` 文案不改。
2. `buildWorkerToolset(groups, clientTools, registry)`：
   ```go
   serverSet := registry.WorkerToolsForGroups(groups) // 由 CatalogEntry.Groups 推导，含 hidden profile；已注册才返回
   // 继续追加 workerBaseServerTools（datetime/calculator/raw_content），排序去重后 GetLLMToolsFiltered
   ```
   `requiresClient` 与 `clientWhitelist` 均读 `tool.WorkerGroupMeta`（按组取）；`ui.ask_user` 注入逻辑不变；`expose_tools` 仍在 `len(groups) < len(WorkerGroupOrder)` 时追加。
3. `normalizeWorkerGroups` / `workerGroupsUnion` / `legacyWorkerGroups` / `buildWorkerGroupDefs` / `newWorkerEnabler` / `buildWorkerSystemPrompt` / `workerExposeDef` 的组顺序与错误文案使用统一 `WorkerGroupOrder`；旧 `logs` 过滤保持不变。
4. 组内工具变更后的行为：新增 worker 工具只需在工具自身 `Catalog()` 声明 `Groups` → `ValidateCatalog` 校验通过 → `buildWorkerToolset` 自动包含 → 主循环目录自动显示；删除工具（或未注册）自然从两者消失。

### 2.7 明确不改

- `mainLoopServerTools` / `mainLoopClientWhitelist` / `mainLoopAllows*` 白名单；`mkLlmChatReq` 主循环工具定义组装；`canonicalMainLoopClientTools` 的 5 个客户端定义与字节稳定逻辑。
- worker 的 `MiniReAct`、`SubAgentExt`、agent 子会话持久化、`ConversationExtra.WorkerTools`、worker 输出契约/预算、客户端工具白名单语义（数据移到 `tool.WorkerGroupMeta`，筛选/注入行为不变）。
- `Config` / `conf/*.yaml` / 数据库 / migration / `model` / `controller` / 前端 / Swift。
- `tool_excludes` 仅过滤主循环/plan/annotation 渲染与执行；worker 工具集与能力目录反映 worker 实际可用工具（`workerGroupSpecs` 路径本来就不读取 `tool_excludes`）。
- worker 工具组数量/名字（仍是 4 组）；`eventReadTool`/`record_memory` 等非组工具不加入目录。

---

## 3. 行为矩阵

| 场景 | worker 工具集（server） | 主循环系统提示能力目录 | 主循环请求体 tools |
|---|---|---|---|
| 生产标准注册（web 可用） | content=document,html,image,web；retrieval=event,get_summary,message_search,profile,unified_search（均按字典序）；browser 含 web；基础工具 datetime/calculator/raw_content + 组级 expose_tools | 四组完整输出（§2.3），含 html 灵阅/artifact_id、profile、客户端静态说明、`web：同 content` | 仍只有 `mainLoopServerTools` + canonical 客户端 5 函数；无 document/html/…/expose_tools schema |
| `web_tools.enabled=false` / 缺 key | content=document,html,image；browser 组无 web；其余不变 | content 无 `web` 行；browser 无 `web：同 content` 行；其余不变、无 panic | 不变 |
| `profile`（HideTool） | retrieval 仍能拿到 `profile` 定义（`GetLLMToolsFiltered` 不按 hidden 过滤） | retrieval 组列出 `profile：用户画像...` | 主循环 tools 仍无 `profile` schema |
| 某工具 `Groups` 含未知组名/重复项、或未实现 Catalog | **启动 panic**（`ValidateCatalog` / `ValidateAll`，含 `InitAgents` 中任务注册后的晚注册二次校验）；`Groups` 为空是合法值（`note`/`datetime`/`raw_content` 等），漏写只会不进 worker 组，新增 worker 工具须在 review/测试中核对 | — | — |
| 某工具 `ShortDesc` 修改 | 不变（schema 描述独立） | 下次 Build 自动更新对应行（静态字节稳定直到改动） | 不变 |
| 新增 worker 工具（注册 + Catalog+Groups） | 自动出现在对应组，无需改组 specs | 自动出现在对应 `####` 组下 | 不变 |
| 注册顺序不同 / 多次 Build | 同样的工具集合（组内先 client 后 server 字典序） | 逐字节一致；plan == work | 不变（既有排序） |
| 客户端离线 | 请求 files/browser 组时现有错误逻辑不变 | 目录仍列出 files/browser 及「需 Mac 客户端在线」静态备注（不因在线状态变字节） | 客户端 canonical 5 函数仍固定字节（既有） |
| `event`（主循环直持 + retrieval 组） | retrieval 组仍给 worker `event` 定义 | retrieval 组列出 `event`；导语/尾句明确 event 可直接调用、不必派 task | 主循环 tools 仍含 `event` schema（既有） |
| plan 模式 | 不允许启用 `task`（执行层拦截不变） | 与 work 同一份 system prompt（含目录） | 与 work 同一份 tools 字节（既有） |

---

## 4. Corner cases（设计已考虑）

1. **`web` 跨 content/browser 两组且条件注册**：`WorkerToolsForGroups` 按已注册工具过滤，`web` 缺失时 worker 工具集不含它、目录两处都不出现；`browser` 组仍有 browser/ui 客户端工具。不得在 `ValidateCatalog` 强制要求 `web` 已注册。
2. **隐藏工具 `profile`**：`HideTool` 表示「主循环请求体不直接下发」，不等于「worker 不可用」。`ValidateCatalog` 必须校验 hidden 工具；`WorkerToolsForGroups` 必须忽略 `IsHidden`；目录必须展示 `profile`。补 `ProfileTool.Catalog()`（`Funcs` 仅 `get`，与 `Functions()` 一致）。
3. **wrapper 透传**：`LoggingWrapper` / `ProjectionWrapper` / `RawContentWrapper` 的 `Catalog()` 已转发 inner；新增 `Groups` 随 struct 返回自动透传；补测试防中途丢字段/新 wrapper 忘转。
4. **空/nil registry 的 builder 测试路径**：`NewPromptBuilder("base", nil, ...)` 仍可 Build（仅无能力目录）；`tool.NewRegistry()` 空 registry 时 `WorkerCapabilityCatalog` 只渲染有静态 client 工具的组（files/browser）；不 panic、不产生空 `-` 行。
5. **组内排序**：先 client 工具（`ClientTools` 元数据顺序：files 为 fs→shell；browser 为 browser→ui.ask_user），后 server 工具（名称字典序；`web` 是 server 工具，在 browser 组中排在 client 之后并显示 `web：同 content`）。`web：同 content` 的「首个组」由 `WorkerGroupOrder` 决定（content 在 browser 前）。不得把排序依赖放到 Go map 遍历。
6. **缓存稳定性**：目录完全是静态字符串（由部署时 registry 元数据决定），不包含时间、用户、客户端在线状态、`tool_excludes` 等每请求变化信息；plan/work、连续轮次 Build 字节一致；新增 prompt 仅造成部署后首次请求的 system prompt 前缀一次失效。
7. **Prompt 重复清理后的覆盖**：`subagentPriorityRule` / `task.Description` 不再写具体能力清单（能力描述只由 `Catalog().ShortDesc` 产生）。`event` 的可直达提示：能力路由句只保留在目录尾句（「事件查询/关注可直接用 event 工具…」）；`eventOverviewProvider` 的 `eventOverviewRule` 是「谈论事件先 `event.get` 取全貌 / 持续跟进用 `event.enable`」的操作细则，不属于能力清单、继续保留（不改/不删）。
8. **既有测试 fake tool 不带 Catalog/Groups**：`buildWorkerToolset` 改为从 registry 推导后，测试中注册的 fake `unified_search`/`document`/`web` 等必须在 fake 的 `Catalog()` 里声明 `Groups`；需逐一更新测试夹具（§ test-plan 适配清单），不能在生产代码里为 fake 做豁免。
9. **`event` 既主循环直接可用又在 retrieval 组**：主循环工具 schema 里有 `event`（`main_loop_tools.go`）；目录 retrieval 组仍列 `event`（worker 也能用），不冲突，但导语不能写「主循环不直接持有这些工具」。目录导语改为「以下列出的工具可通过 task 的 tools 参数按指定工具组调用……主循环请求体里已直接提供的工具（如 event）可直接调用，不必派 task」，尾句同时保留「事件查询/关注可直接用 event 工具（需要多轮深挖时再派 task(tools=["retrieval"])）」，避免与 `context-cache-layout` 把 event 放回主循环的决策冲突。
10. **`note` 不在 worker 组**：保持现状不列目录；`tool_excludes` 配置（如 `[note]`）不影响目录/worker。
11. **无 schema 外泄**：目录只输出 `ShortDesc`，不得输出 `Funcs`/`Others`/`Functions()` 名称或 `Description`；测试断言不出现 fake 工具函数名（`read_fn`/`write_fn` 等）。
12. **`Catalog()` nil/t 包装**：`ValidateCatalog` 与 `WorkerToolsForGroups` 对未实现 `CatalogProvider` 的工具行为一致——生产由启动校验 panic 拦截；测试/未校验 registry 中该工具不进入目录与 worker 组（不 panic）。`Registry.WorkerToolsForGroups` / `WorkerGroupServerTools` 的 nil receiver **panic**（必需依赖接线错）；只有 `WorkerCapabilityCatalog` 对 nil receiver 返回空串（供 `PromptBuilder` 测试降级）。
13. **晚注册工具**：`unified_search` / `event` / `task` 在 `InitAgents` 中注册，`InitTools` 的早校验覆盖不到；把 `task` 二次注册前移到 `orch := agent.New(...)` 之后，并把向量预热/清理、debug JSON 队列与 retention、extra trace 清理、raw_contents 清理、cron/sweeper/profile migration 等所有后台 goroutine/服务启动统一放到之后的 `tools.Registry.ValidateAll()` 之后（`InitDebugJSON` 拆出延迟启动的 `NewDebugJSON` + start 回调）；注册完 task 立即校验（含 `ValidateCatalog`）；否则晚注册工具写错/漏写 `Groups` 不 panic、只会静默从目录/worker 工具集消失，且若放到后台任务启动后 panic 会留下已启动 goroutine/清理/迁移写入副作用。`ValidateAll` 自身有单测（早注册 + 晚注册坏工具均 panic）。
14. **组元数据可测试性**：`validateWorkerGroupMetas(order, metas)` 是纯函数，单测直接传坏表（缺组/Label 空/RequiresClient 与白名单不一致/ClientTools 未覆盖白名单/白名单未覆盖展示条目），不修改包级全局表；`WorkerGroupMeta.ClientWhitelist` 与 `ClientTools` 同在 tool 包且校验强制一致，agent 侧不再保留 `clientWhitelist` 第二份表。

---

## 5. 涉及文件

| 文件 | 改动 |
|---|---|
| `server/internal/tool/tool.go` | `CatalogEntry` 增加 `Groups []string` |
| `server/internal/tool/worker_groups.go`（新） | 组 ID/顺序常量、`WorkerGroupMeta`（含 `ClientWhitelist`）/`WorkerClientToolMeta` 元数据表、`WorkerToolsForGroups` / `WorkerGroupServerTools` / `WorkerCapabilityCatalog` 实现（含 client 先 server 后排序、`web：同 content` 去重、空组省略、nil receiver 约定） |
| `server/internal/tool/catalog.go` / `registry.go` | `ValidateCatalog` 覆盖所有已注册工具（含 hidden）；校验 `Groups` 合法/不重复；抽出纯函数 `validateWorkerGroupMetas(order, metas)` 校验 Label/RequiresClient/ClientWhitelist/ClientTools 互相覆盖；新增 `Registry.ValidateAll()` 封装三项启动校验；保留 ShortDesc/Funcs 校验 |
| `server/internal/appinit/tools.go` / `agents.go` / `debug_json.go` | `InitTools` 末尾用 `ValidateAll()`（等价现有三项）；`InitAgents` 把 `task` 二次注册前移到 `orch := agent.New(...)` 之后、任何后台 goroutine/服务启动之前，注册完立即调用 `tools.Registry.ValidateAll()`，覆盖晚注册的 `unified_search` / `event` / `task` 且失败无副作用；`debug_json.go` 拆出 `NewDebugJSON`（只建 sink 不启动 goroutine）+ start 回调，`InitDebugJSON` 作为兼容包装；向量预热/清理、debug JSON、extra trace、raw_contents 清理、cron/sweeper/profile migration 全在 `ValidateAll()` 之后启动 |
| `server/internal/tool/profile.go` | 新增 `Catalog()`（`ShortDesc`、`Funcs: ["get"]`、`Groups: ["retrieval"]`） |
| `server/internal/tool/html_artifact.go` | `Catalog().ShortDesc` 补「产出 artifact_id，不是本地 .html 文件」 |
| `server/internal/tool/{document,image,web,unified_search,message_search,get_summary,event}.go` | 各自 `Catalog()` 增加 `Groups` 声明（web 两组；其余按 §2.1.1） |
| `server/internal/agent/worker.go` | `workerGroupSpecs` 删除 `serverTools`/`requiresClient`/`clientWhitelist`，只保留 `playbook`；`buildWorkerToolset` 用 `registry.WorkerToolsForGroups` + `tool.WorkerGroupMeta.{RequiresClient,ClientWhitelist}`；保持 base tools/expose_tools/客户端 ui 注入行为不变 |
| `server/internal/agent/promptbuilder/builder.go` / `static.go` | `NewPromptBuilder` 使用 registry 构造 `toolCatalogProvider`；provider 渲染固定头 + `WorkerCapabilityCatalog` + 固定尾；清理 `subagentPriorityRule` 手写能力/组映射 |
| `server/internal/tool/task.go` | `Description` 删除手写组能力列表与能力示例，改为组名 + 指向系统提示目录 + 操作规则；`Catalog()` 保持组名；不改 schema/参数 |
| `server/internal/tool/catalog_test.go`（或新 `worker_catalog_test.go`）、`tool_metadata_test.go`、wrapper 测试 | 组元数据/校验/目录生成/透传/联动测试 |
| `server/internal/agent/worker_test.go`、`worker` 相关 fake 测试（`subagent_test.go`、`browser_user_tab_test.go`、`raw_content_access_test.go`、`ask_user_test.go` 等） | fake 工具补 `Catalog/Groups`；`workerGroupSpecs` 字段断言（serverTools/requiresClient/clientWhitelist）改由 registry/`tool.WorkerGroupMeta` 验证；新增推导/去重/条件注册测试 |
| `server/internal/appinit/*_test.go` / `tool/catalog_test.go` | `ValidateAll` 覆盖早/晚注册坏工具 panic 测试；`validateWorkerGroupMetas` 坏表纯函数测试；`InitAgents` 中任务注册后的 `ValidateAll`（wiring 可由代码评审/测试覆盖，至少保证 `ValidateAll` 在 `InitTools` 末尾与 `InitAgents` 任务注册/后台任务启动前被调用） |
| `server/internal/agent/promptbuilder/builder_test.go` | 更新 `TestBuild_PlanAndWorkShareSamePromptBytes`（不再依赖手写组名）；新增层次/排序/plan-work 字节/空 registry/变更联动测试 |
| `server/internal/agent/context_cache_tools_test.go`（或相邻请求捕获测试） | 请求级断言：真实 `ChatRequest.SystemPrompt` 含目录，`Tools` 仍固定集；plan/work 一致 |
| `docs/design/worker-subagent/design.md` | 后续变更：主循环改为注入由 registry 生成的能力目录（无 schema），组 serverTools 由 `CatalogEntry.Groups` 推导；非目标「不注入完整目录」细化 |
| `docs/design/context-cache-layout/design.md` | 后续变更：补充主循环 system prompt 存在紧凑生成式能力目录（仅组+工具 ShortDesc，非旧完整目录/无 schema），前缀缓存字节稳定 |
| `docs/design/compaction-history-fallback/design.md` | 尾部追加后续变更：本功能落地其 §0.4 非目标中「做 HTML 应走灵阅工具」能力提示词项 |
| `AGENTS.md` | release 收口按 §8 对账（功能分支不改） |

不改：`server/internal/config/*`、`server/conf/*`、`server/internal/model/*`、`server/internal/controller/*`、`server/internal/service/*`、`main_loop_tools.go`、`canonical_client_tools.go`、`mini_react.go`、`subagent.go` 核心协议、前端、Swift、migration；`appinit/agents.go` 将 `task` 二次注册与 `ValidateAll()` 前移到所有后台 goroutine/服务启动之前（含把原有 warmup/debug JSON/trace/raw 清理启动后移），`appinit/debug_json.go` 仅拆出延迟启动入口（`InitDebugJSON` 行为不变），`tools.Registry` 传参与其它装配逻辑不变。

---

## 6. 测试与验收（摘要）

> 详细可执行测试计划（测试 ID、夹具、既有测试适配清单、覆盖率口径、真机 LLM smoke、执行记录模板）见 `docs/design/tool-capability-catalog/test-plan.md`。

1. **L1 单测/契约**（不联网，进 `make ci`）：
   - `ValidateCatalog` / `ValidateAll`：所有注册工具（含 hidden）必须实现 Catalog、ShortDesc 非空；`Groups` 合法/不重复；`validateWorkerGroupMetas` 坏表纯函数测试（缺组/Label 空/RequiresClient 与白名单不一致/ClientTools 与白名单互不覆盖）；缺/错/空直接 panic；**晚注册坏工具在 `InitAgents` 末尾二次 `ValidateAll()` 时 panic**。
   - `WorkerToolsForGroups` / `buildWorkerToolset`：按 `Groups` 推导出的四组 server 工具与原 `workerGroupSpecs.serverTools` 集合完全一致；`clientWhitelist`/`requiresClient` 来自 `tool.WorkerGroupMeta` 行为不变；`web` 缺席不报错；`profile` hidden 仍可被 retrieval 拉到；`web` 跨组去重；base tools 与 `expose_tools` 行为不变。
   - `WorkerCapabilityCatalog`：精确层次/内容/顺序（组内先 client 后 server 字典序）；约 1129 字符 / 2267B；只含 ShortDesc 不含函数名/schema；注册顺序与调用次数不影响字节；新增/改 fake 工具自动同步目录与 worker 工具集。
   - `PromptBuilder`：`## 工具使用` 段含新目录、位于 `## 子任务优先` 前；plan == work 字节；两次 Build 字节一致；`nil` registry 降级无 panic；`toolCatalogProvider` 不泄露 fake 函数名。
   - 请求级（fake LLM 捕获 `ChatRequest`）：`SystemPrompt` 含目录；`Tools` 仍为固定主循环工具集 + canonical 客户端工具，不含 worker schema/`expose_tools`。
2. **L2/L3 真机 LLM smoke**（隔离临时环境，真实 key 可用时由 agent 执行；密钥只从 env 注入，不写盘；不可用则记录未验 + 原因）：
   - 复现事故类请求（做 HTML 看板/页面）：主循环调用 `task(tools=["content"])`，brief 明确 html/灵阅/artifact 产出；worker 调 `html.create` 并产生 artifact，不写本地 `.html`；主循环请求体仍无 html schema。
   - 同一会话第二轮：system prompt 字节与首轮一致（前缀缓存稳定）；plan 仍不执行 task。
   - 采样波动按行为分类判定（不要求逐字相同），记录实际轨迹；失败则调 prompt 后重测，不伪造通过。
3. **回归/门禁**：`make ci` 全绿；总覆盖率 ≥ `COVER_MIN`（80%）；本次新增/改动核心函数与改动行单测覆盖率 ≥90%（`ValidateCatalog`、`WorkerCapabilityCatalog`、`WorkerToolsForGroups`、`buildWorkerToolset`、`toolCatalogProvider.Render` 等，按 test-plan §2 方法统计）；`gofmt` 干净；前端/Swift 无改动不跑对应测试。
4. 验收：行为矩阵 §3 全部由单元测试钉住；§2.3 预览目录与 `Build` 实际输出一致；无表结构/配置/执行语义变更；reviewer 评审通过（P0/P1 清零）。

---

## 7. 风险与回滚

- **LLM 行为仍有不确定性**：目录只保证「信息正确送达模型」，不能保证模型 100% 遵守（仍可能写本地文件）；用真机 smoke 监控，必要时后续再微调 `html` ShortDesc/规则文案，不影响本机制。
- **Prompt 体积增加**：期望段约 1129 字符 / 2267B（旧段约 255 字符 / 475B，净增约 874 字符 / 1792B 静态文本，约几百 token，每会话只付一次前缀 miss）；`document` 的 `ShortDesc` 偏长，若监控提示过大可在后续把它们拆成主循环短版（本轮沿用现有事实源）。
- **前缀缓存**：目录必须保持逐字节稳定；实现中不得加入时间/用户/客户端在线状态/配置动态值；测试断言 plan/work 与连续 Build 字节一致。部署时 system prompt 变化会让已有会话前缀缓存一次性 miss（所有 prompt 变更的固有代价）。
- **隐藏工具语义**：`HideTool("profile")` 只隐藏主循环 schema，目录中仍显示其能力；如未来把「不告诉主循环」设为需求，应改为独立的 `MainLoopHidden`/`Groups` 语义，而不是在目录生成里临时过滤。
- **启动 panic 扩大**：新增「所有注册工具须实现 Catalog」后，任何测试/维护脚本构造 registry 时新注册的裸工具都会触发 panic；这属有意的 fail-fast，适配假工具即可（生产全量工具已实现/本次补 profile）。
- **回滚**：纯代码/prompt 改动，无数据/配置/schema 依赖；`git revert` 即恢复。若线上需临时止血，可回退 `toolCatalogProvider` 使用旧固定文案（但组能力联动修复也随之失效）。

---

## 8. AGENTS.md 影响（release 收口时更新）

- **Tool 系统**：`CatalogProvider` 成为所有注册工具（含 hidden）的强制契约；`CatalogEntry.Groups` 声明 worker 四组归属，worker 组 server 工具集与主循环能力目录均由 registry 自动推导（`workerGroupMeta` 持有 server 成员之外的 Label/RequiresClient/ClientWhitelist/ClientTools，不再有 `serverTools` 第二份表）；`ValidateAll`（`ValidateCatalog` + Groups/组元数据校验）在 `InitTools` 末尾与 `InitAgents` 中任务注册后（后台任务启动前）各调用一次，晚注册工具违规也 panic。
- **主循环 prompt / 工具暴露**：`promptbuilder` 的「工具使用」段注入由 registry 生成的层级能力目录（组 + 工具名 + `ShortDesc`，组内先 client 后 server 字典序，`web` 跨组去重，含客户端组静态说明；`event` 同时是主循环直持工具与 retrieval 成员，导语/尾句明确可直接调用）；主循环请求体工具集仍固定、`expose_tools` 仍只存在于 worker；plan/work system prompt 字节一致、目录静态稳定。
- **行为**：主循环知道 worker 各组能力（含 `html`=灵阅/artifact_id、`profile` 等 hidden worker 工具），新增/修改工具能力只改工具自身 `Catalog()`；`subagentPriorityRule` 与 `task` 描述不再维护第二份能力清单；无 schema/配置/DB 变更。

---

## 9. 评审记录

### 第 1 轮（reviewer 子智能体，2026-12-21）：VERDICT: MAJOR

无 P0；1 个 P1、3 个 P2、3 个 P3，均已修订：

- **P1**：`ValidateCatalog` 只在 `InitTools` 末尾调用，晚注册的 `unified_search` / `event`（`appinit/agents.go:88,97`）与 `task`（`agents.go:305`）漏写/写错 `Groups` 不会 panic → 新增 `Registry.ValidateAll()`；`InitTools` 早校验 + `InitAgents` 末尾注册完 `task` 后再次 `ValidateAll()`；§2.5 / §5 / 测试计划 T-GRP-02 / T-REG 同步，并补晚注册坏工具 panic 单测。
- **P2**：`event` 同时是主循环直持工具（`main_loop_tools.go`）和 retrieval 组成员，原导语「主循环不直接持有这些工具」与列出 `event` 矛盾 → §2.3 导语改为「以下列出的工具可通过 task 的 tools 参数按指定工具组调用……主循环请求体里已直接提供的工具（如 event）可直接调用，不必派 task」，尾句改为 event 可直接用、需深挖再派 retrieval；行为矩阵/corner 9/测试计划同步。
- **P2**：组内 server/client 顺序原先未定义且测试计划把 `web` 混称 client 工具 → §2.1.2/§2.2/§4.5 明确「先 client（`ClientTools` 元数据顺序）后 server（名称字典序；`web` 为 server 去重行排在 client 后）」，§2.3 样例与 T-CAT-01/02 对齐。
- **P2**：组元数据坏表测试会污染全局表，且 `clientWhitelist` 仍与 `ClientTools` 分属两包有两份信息 → 抽出纯函数 `validateWorkerGroupMetas(order, metas)` 直接单测坏表；`ClientWhitelist` 移入 `tool.WorkerGroupMeta` 并与 `ClientTools` 互相覆盖校验；`agent.workerGroupSpecs` 只保留 `playbook`；同步 §5 文件清单与测试适配。
- **P3**：体积估算偏低 → 更正为期望段约 1129 字符 / 2267B（旧段约 255 字符 / 475B，净增约 874 字符 / 1792B）。
- **P3**：测试计划事实引用小错（`TestMkLlmChatReq_WorkMode_FixedToolSet` 在 `worker_test.go:346`，`mkLlmChatReq` 是生产方法）→ 已在 test-plan §3.3/§5 更正。
- **P3**：L3 临时配置可执行性不足（需覆盖 `db.driver=sqlite`/database/registration/allowed_users，debug_json flush 轮询）→ 已在 test-plan §6 列出最小覆盖键与验证步骤、删除不准确的兜底句。
- **P3**：`WorkerToolsForGroups` / `WorkerGroupServerTools` nil receiver 行为未声明 → §2.2 明确 nil receiver panic，仅 `WorkerCapabilityCatalog` nil 返回空串。

### 第 2 轮（reviewer 子智能体，2026-12-21 复审）：VERDICT: PASS

第 1 轮 P1 / P2 / P3 均已确认修掉，无新 P0/P1/P2；仅剩 9 条 P3 文档/口径建议，已全部顺手修订：

- L3 临时配置步骤改为「先 `cp conf/config.yaml $XHAN_CONF_DIR/config.yaml` 再写 `config.l3smoke.yaml` 覆盖，且必须 `export ALLOWED_USER`」。
- 行为矩阵「`Groups` 缺失/未知」拆清：空 `Groups` 合法（不会 panic）；未知组名/重复项/未实现 Catalog 才 panic；新增 worker 工具漏写 Groups 需 review/测试核对。
- §4.7 明确：能力路由句只在目录尾句；`eventOverviewRule` 是操作细则（`event.get`/`enable`），不算重复、继续保留。
- 行为矩阵 content/retrieval 成员改为字典序（`document,html,image,web` / `event,get_summary,message_search,profile,unified_search`）。
- 测试 T-CAT-01 明确逐字节 golden 范围是 `### 通过 task 使用的工具组` 到 `- web：同 content`（整段由 T-PROMPT-01 钉）。
- 测试适配清单移除 `raw_content_access_test.go` 的 fake `unified_search` 误注（该测试只注册 `raw_content`）。
- §1 现状表测试行改为 `subagent_test.go` / `browser_user_tab_test.go` 断言 `serverTools`（`worker_test.go` 无该断言）。
- §2.5/§2.6 明确把 `task` 二次注册前移到 `orch := agent.New(...)` 之后、任何后台 goroutine/服务启动之前，再调 `ValidateAll()`（避免校验失败时后台已启动/迁移已有副作用）。
- §2.6.1 明确 agent 保留旧常量名别名指向 `tool.WorkerGroup*` 与 `workerGroupOrder = tool.WorkerGroupOrder`（不复制字面量）。

## 后续变更（2026-12-22）：能力目录追加「主循环已直接下发」行

- 主循环新增函数级白名单（`document` / `html` / `image` 的 7 个只读列表函数，见 `docs/design/main-loop-list-tools/design.md`）；`WorkerCapabilityCatalog` 在介绍句后追加一行由 `MainLoopPartialFuncs` + 注册状态派生的直接调用函数清单（`mainLoopPartialEntries` 同一 helper 产出，工具按名排序、函数按白名单顺序；无可用条目不输出）。
- 目录既有组内工具行不变（仍列全量工具与 `ShortDesc`）；`toolCatalogProvider` 测试 golden 同步更新。
