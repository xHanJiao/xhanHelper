# 客户端 MCP 管理（UI + 元工具网关 + 自动生命周期）设计

> 2026-12-25 · 状态：**方案定稿（设计评审 VERDICT: PASS），待实现（未开工）** · 范围：macOS 客户端 + Go 后端（worker 工具组 / 校验 / 测试），不含 Web 前端与 iOS
> 前序文档：`docs/design/mac-apps/client-side-mcp.md`（2026-07-18，客户端 MCP 基础架构；本方案在其骨架上改造并重新启用）

估算（开工）：9 面 / 2 缝（2 条需先建探针）/ 2 次真机往返 / 5 个待拍决定 · ~10–16h
估算（定稿）：9 面 / 2 缝（2 需探针）/ 2 次真机往返 / 0 个待拍决定 · ~14–20h

---

## 1. 背景

客户端 MCP 的代码骨架一直在（`Shared/MCP/{JSONRPC,MCPConfig,MCPServer,MCPManager}.swift`、`MCPProviderWrapper`、`App.swift` 启动时的 `refreshToolCache()` 与注册），但从未真正启用：

- `MCPManagerConfig.default.servers = []`，全仓没有一处 `MCPServerConfig(...)` 构造，也没有设置页或配置文件入口；`MCPManager.swift:95,111` 的 `isReadOnly` 注释写明「当前无 MCP 使用，全部按写保守标注」。
- 服务端只放行内置客户端工具：主循环 `mainLoopClientWhitelist = {fs: glob/grep/read, shell: run, browser: agent_browser_list_tabs}`（`agent/main_loop_tools.go`），worker 只有 `files`（fs/shell）和 `browser`（browser/ui）两组有 `ClientWhitelist`（`tool/worker_groups.go`）。**客户端上报的任意新 namespace（如 5 个 `kc_*` 工具）会被服务端白名单静默过滤，模型看不到。**
- `MCPManager.clientToolsPayload()` 会把每个 server 的全部工具定义都塞进请求，受服务端 `maxClientTools = 50` 静默截断；任意 MCP 工具名（含 `.` `/` 或超长）直接作为 FC 函数名有 400 风险。
- 没有任何用户可见的管理界面、状态反馈和配置持久化。

本方案把「用户安装/管理本机 MCP → 模型按需发现并调用」做成完整闭环。

## 2. 目标与非目标

**目标**

1. 用户在 Mac 客户端通过 UI 手动添加、编辑、移除、启用/停用本机 MCP 服务，查看服务状态（是否可用及原因）。
2. 生命周期全自动：添加即自动检测、用到才起、空闲自动退、失败自动重试（带冷却）；用户只需管理「配置」，不需要管「进程」。
3. 模型可通过新的 worker 工具组 `mcp`，用 4 个固定元工具（`list_tools / search_tools / describe_tool / call_tool`）发现并调用任意数量 MCP 服务的工具；工具数不设上限、请求体字节恒定。
4. 工具检索用固定版本 SQLite FTS5（`bm25()`）本地实现，不依赖系统 SQLite、不手写 BM25、不引入向量。
5. 默认安全：第三方工具调用默认每次红色确认（可按服务信任免确认）、工具白名单、只读/确认与 plan 模式约束、密钥仅本机且打码、不写日志/备份。

**非目标**

- 不把 MCP 工具挂到主循环（仍走 `task(tools:["mcp"])` 或 worker 内 `expose_tools` 追加）；不改 `mainLoopServerTools` / `mainLoopClientWhitelist` / plan 模式白名单的内置部分。
- 不做 iOS / Web 端 MCP；不做配置云同步/多用户共享；不做 MCP resources / prompts / sampling（只用 `tools/list` + `tools/call`）。
- 不做每服务手动启停/重启按钮（面板只有「启用」开关）；不做服务自动发现、市场/一键安装。
- 不做语义检索 / embedding；不做 per-tool 原生 schema 透出与「常用工具加速」混合模式（首版不做）。
- 不改现有后端记忆/事件/文档检索，不替换任何已有工具。

## 3. 已拍板决策（2026-12-25 讨论结果）

| # | 决策 |
|---|---|
| D1 | 入口放右栏首页右下角「更多」菜单 →「工具」分组 →「MCP 服务」，以 sheet 打开（`settings-sheet-style.md`：2026-12-06 起子页面统一从「更多」菜单进，设置页不再承载子页面）；只在 macOS。 |
| D2 | 用户配置只存本机 `Application Support/<ToolsDataRoot.name>/mcp/`（JSON，0600）；不上传服务器、不跨设备、不进本地备份；服务名创建后只读。 |
| D3 | 生命周期全自动：保存即自动握手检测；之后聊天不启进程、用缓存工具清单；`list_tools`/`search_tools` **永不启动进程**；`call_tool` 首次真正调用才懒启动；`describe_tool`/`call_tool` 在缓存缺失或缺 schema 时可按需懒启动拉取（`ensureCatalog`）；空闲 300s 自动退出；并发超限 LRU；失败自动重试（带冷却）；同一服务并发启动单飞。 |
| D4 | 失败控制：握手 15s 超时；同一服务连续启动失败 ≥2 次 → 60s 冷却（期间调用快速失败）；编辑配置/开关启用/「重新检测」立即清冷却；工具调用超时 → 杀实例，下一轮自动重启。 |
| D5 | 模型可见面：客户端只上报 **4 个固定元工具**（namespace `mcp`：`list_tools`、`search_tools`、`describe_tool`、`call_tool`）+ 现有分页虚拟工具 `result_read_more`，**每个 MCP 工具本身不作为 FC 工具上报** → 工具数无上限、请求字节恒定、不受 `maxClientTools=50` 截断、任意工具名不触发 provider 校验。 |
| D6 | 服务端新增第 6 个 worker 工具组 `mcp`（`ClientWhitelist: {"mcp": nil}` 整组放行，含 `result_read_more`）；`task.tools` 从 1–5 放宽到 **1–6**；角色 groups 上限同步 5→6；主循环不放开。 |
| D7 | 确认策略：第三方 MCP 工具默认 **L4 每次红色确认**，且走 `mandatory` 路径——全局「完全信任」也不能跳过未信任 MCP 的确认；每服务一个「信任此服务，调用不再确认」开关（默认关）；每服务可有工具白名单（默认全选，未勾选工具在 list/search/describe/call 四处都不可见）；plan 模式一律不可用。 |
| D8 | 检索：固定版本 SQLite（官方 amalgamation **3.54.0**，源码入库，公有领域）自编译开 `SQLITE_ENABLE_FTS5`，不链系统 `libsqlite3`；`MCPToolIndex` 内存 FTS5 表 `tokenize='trigram'` + `bm25(tools, 10.0, 3.0, 1.0)`；查询 <3 字符走 contains 扫描兜底；零命中回服务目录摘要。 |
| D9 | 列举：`list_tools()` 无参只回服务目录；`list_tools(server)` 回该服务工具页（默认 25 / 上限 50 / 单页 ≤6KB）；`describe_tool` 返回 schema，>4KB 降级精简版；`call_tool` 走现有结果 slim/分页（200KB 触发 / 20KB 分页）。 |
| D10 | schema 工具清单持久化到本地缓存文件，重启后无需启动进程即可上报元工具并响应 list/search（缓存有 schema 时 describe 也不启进程）；服务升级/下次启动时刷新覆盖；单服务缓存 >1MB 只存名字+描述（schema 由 `describe_tool`/`call_tool` 经 `ensureCatalog` 现场拉取）。 |
| D11 | 默认值：`maxConcurrent` 2→**3**；握手超时 15s、空闲回收 300s、reaper tick 30s 参数可注入（生产默认不变）。 |
| D12 | 删除服务需二次确认；停用保留配置与缓存；删除会停进程、删配置与缓存；对进行中的调用回可读错误不挂起。 |

## 4. 架构总览

```
┌─────────────────────────────── macOS 客户端 (Swift) ───────────────────────────────┐
│                                                                                     │
│  HomeMoreMenu ──▶ MCPSettingsView (sheet 620×640) ──▶ MCPSettingsModel (@MainActor)  │
│                                                          │ 读/写                     │
│                                                          ▼                           │
│   MCPConfigStore  serv.json (0600, version, .bak)   MCPManager (actor)               │
│      │ 校验/导入/持久化                               ├─ 配置：entries[]               │
│      └──────────────────────────────────────────────▶├─ 进程表 / 状态 / 冷却 / LRU   │
│                                                       ├─ 持久化 schema 缓存          │
│  LocalToolRegistry ◀── MCPMetaToolProvider (ns "mcp") ├─ MCPToolIndex (SQLite FTS5)   │
│      │                  4 元工具 + result_read_more   └─ MCPServer (stdio JSON-RPC)   │
│      │                        │                              └─ 用户 MCP 子进程        │
│      ▼                        ▼ call_tool 执行 + 风险解析                             │
│  ChatViewModel+ClientTools（chat 请求上报 4 元工具 / SSE client_tool_call 执行 / 确认）│
└──────────────────────────────────────────┬──────────────────────────────────────────┘
                                           │ POST /api/chat (client_tools) / SSE client_tool_call / tool-result
                                           ▼
┌──────────────────────────────── Go 后端 (现状 + 小改) ──────────────────────────────┐
│  buildClientToolDefs: group "mcp"（校验/排序/字节稳定，既有逻辑）                       │
│  WorkerGroupMetas + workerGroupSpecs + WorkerRoleGroupOrder：新增第 6 组 "mcp"        │
│    ClientWhitelist {"mcp": nil}，ClientTools 4 条展示元数据，playbook 说明用法          │
│  task.tools 1–6；normalizeWorkerGroups / NormalizeWorkerRoleGroups / taskToolsMax 同步 │
│  worker LLM → mcp__list_tools / mcp__search_tools / mcp__describe_tool / mcp__call_tool │
│             → SSE client_tool_call → Mac 执行 → tool_result 回填                       │
│  主循环：不动（看不到 mcp 组工具，只在能力目录由 WorkerGroupMetas 自动多出 mcp 组段落）     │
└────────────────────────────────────────────────────────────────────────────────────┘
```

## 5. 客户端设计

### 5.1 配置文件与模型

所有 `Shared/MCP/*.swift`（含新增的 `MCPConfigStore/MCPToolIndex/MCPMetaTools/MCPMetaToolProvider`）沿用 `#if os(macOS)` 整个文件包裹（或仅加入 macOS target）；iOS target 不编译 MCP 代码。`MCPRiskPolicy.swift` 位于 `Shared/Tools/`（§5.9），同样 `#if os(macOS)` 包裹。

**路径**：`~/Library/Application Support/<ToolsDataRoot.name>/mcp/`（dev = `xhanHelper-dev`，prod = `xhanHelper`；复用 `ToolsDataRoot`，UITest 覆盖 `XHAN_UITEST_DATA_ROOT_NAME` 时一致）

- `servers.json`：用户配置（0600，目录 0700）。
- `servers.json.bak`：最近一次成功保存前的备份。
- `cache/<server-name>.json`：每服务工具 schema 快照（0600；与配置分片，单服务损坏只丢该服务）。

**`servers.json` schema**（`version: 1`，普通 JSON）：

```json
{
  "version": 1,
  "servers": [
    {
      "name": "knowledge-compiler",
      "command": "python3",
      "args": ["/path/to/knowledge-compiler/scripts/mcp_stdio.py"],
      "env": { "KC_VAULT_PATH": "/Users/me/KnowledgeVault" },
      "description": "本地 OKF 知识库",
      "enabled": true,
      "trusted": false,
      "tool_allowlist": null
    }
  ]
}
```

- `description` 用户可空；为空时展示/发给模型的目录摘要自动派生：`"{tool_count} 个工具：a, b, c"`（前 3 个排序后的工具名）。
- `enabled` 缺省 `true`；`trusted` 缺省 `false`；`tool_allowlist` 缺省 `null`（全部允许），非 nil 时只允许列出的工具名。
- 其余既有的 `MCPServerConfig` 运行期字段（`idleTimeoutSecs=300`、`recoverPatterns`、`resultNoiseKeys`、`schemaNoiseParams`、`pageTextSource=.rawJSON`、`clearActivityTools`、`externalResourceName=nil`、`cleanupCommand=nil`）由程序提供默认值，不进用户配置。
- **载入失败**（JSON 损坏/非对象）：不崩、不覆盖文件；runtime 以空配置启动，记录 `loadError`，面板顶部横幅显示原因 + 「用 .bak 恢复」按钮；之后任何保存先把坏文件备份为 `servers.json.bak`（若 `.bak` 已是上一份好文件，则坏文件另存 `servers.json.corrupt-<ts>`）。
- **`version` 高于当前支持**：只读模式，忽略写操作，面板横幅提示升级 App；不覆盖文件。
- **未知字段**保留（读时存入 raw map、写时原样保留）；单条非法条目（缺 name/command、格式不合法）跳过并在面板标出该条原因，不阻塞其他条目。
- **保存**：写临时文件 → fsync/rename 原子替换；保存前把当前好文件复制为 `.bak`。
- 配置读写只在 `MCPConfigStore`；其他模块只拿不可变快照。`MCPConfigStore` 为 **actor**（或独立串行队列）承担全部磁盘读写/校验/导入/配置与缓存的原子写（不占主线程）；只把 `trustSnapshot: [String: Bool]` 与 `loadError` 镜像到 `@MainActor` 供 UI/风险判定同步读取。

**校验规则**（表单与导入共用）：

- `name`：非空，匹配 `^(?!.*__)[a-zA-Z0-9_-]{1,32}$`（1–32 位 ASCII 字母/数字/`-`/`_`，**不含连续 `__`**），配置内唯一；**创建后不可改名**（改名 = 新增 + 删除）。
- `command`：必填、非空；不展开 `~`/变量（提示用户填绝对路径或 PATH 中命令名）。
- `args`：字符串数组；`env`：字符串键值对（键非空）。
- `description`：≤ 40 字符（换行归一为空格）。
- 与客户端内置命名空间（`fs/shell/shell_peek/browser/calendar/chart/ui/mcp`）冲突的名字拒绝（`mcp` 是元工具命名空间；用户服务名只作为参数值，不再作为 server_name 上报）。

**JSON 导入**（兼容 Claude/Cursor/Cline 的 `mcpServers` 片段，也接受单个 server 对象）：

```json
{"mcpServers":{"knowledge-compiler":{"command":"python3","args":["...mcp_stdio.py"],"env":{"KC_VAULT_PATH":"..."}}}}
```

- 解析出草稿条目列表 → 预览（每条显示可导入/错误原因）→ 用户确认后批量加入；已存在的同名跳过并标注；未知字段忽略；不自动写入配置直到确认。
- 导入同样跑校验；支持一次多个 server。

### 5.2 元工具契约（namespace `mcp`）

客户端 `LocalToolRegistry` 注册 `MCPMetaToolProvider`（namespace `mcp`）。**当且仅当配置中至少有一个 `enabled` 的服务时**上报以下 4 个工具 + `result_read_more`（由 provider 统一追加一次，分页 source 绑 `mcp`）。无启用服务时不上报任何 `mcp` 工具（worker 用 `mcp` 组会走既有「需 Mac 客户端在线/未上报」错误）。

所有参数 schema 固定、字节稳定，不随服务/工具数量变化。所有工具 description 明确写：**不确定工具名时先 `list_tools` 或 `search_tools`，搜索用英文工具名/描述关键词；调用前可用 `describe_tool` 看参数**。

#### `list_tools({server?: string, cursor?: string})`

- **无 `server`** → 服务目录：
  ```json
  {"servers":[{"server":"knowledge-compiler","desc":"本地 OKF 知识库","tool_count":5,"top_tools":["kc_get_graph_summary","kc_list_notes","kc_query_vault"]}],
   "hint":"传 server 查看该服务的工具；工具很多时用 search_tools 按关键词找"}
  ```
  - 只列 `enabled` 的服务：有缓存 → `tool_count/top_tools`；无缓存（首次探测失败/缓存损坏）→ `tool_count: 0, "uncached": true`（hint 提示先「重新检测」）；无启用服务 → `servers: []` + hint。
  - 单服务一条 ≤ 约 30 token（`desc` ≤80 字、`top_tools` ≤3）；>50 服务时按 50 分页（`cursor`/`next_cursor`）。
- **带 `server`** → 该服务当前允许（`enabled` + `tool_allowlist` 过滤）的工具页；若该服务 `enabled` 但无缓存 → `{"server":…,"total":0,"tools":[],"uncached":true,"hint":"尚未检测成功，请在面板重新检测"}`：
  ```json
  {"server":"github","total":92,"tools":[{"tool":"create_issue","desc":"Create a new issue…"}],"next_cursor":"25"}
  ```
  - 每页默认 **25**、上限 **50**，并按序列化字节预算 **≤6KB/页**提前截断（两者先到为准）；`next_cursor` 为不透明字符串 `v1:<offset>`（偏移式、无 TTL，按当前缓存目录排序解释；解析失败/越界 → `{error:"invalid_cursor"}` 并提示从第一页重新列举）。
  - 每条：`tool` + `desc`（换行归一，**截 80 字**）；不含 schema、不重复 server 字段。
  - 未知/停用 server → `{error:"unknown_server", available_servers:[...]}`（可读）。

#### `search_tools({query: string, server?: string, limit?: integer})`

- `limit` 1–10，默认 5。
- `query` 为空字符串：等价于 `list_tools`（带 `server` 列该服务首页；不带则服务目录）。
- **索引**：`MCPToolIndex` 内存 FTS5：
  ```sql
  CREATE VIRTUAL TABLE tools USING fts5(name, server, desc, tokenize='trigram');
  ```
  每行 = 一个可调用工具（`enabled` + allowlist 过滤后的缓存工具；`desc` 用原始 description 截断到 400 字入库）。目录变化（增删服务/编辑/新握手/开关启用）时在 actor 内全量重建（`DELETE FROM tools` + 事务批量 `INSERT`）。
- **查询**：先做**精确名前置**（query 归一化后等于/是某工具名的前缀/子串 → 按 `server asc, tool asc` 排最前，这些项不再参与 BM25 排序）；其余走 FTS5：`WHERE tools MATCH ? ORDER BY bm25(tools, 10.0, 3.0, 1.0)`（行参数绑定；查询串按 FTS5 phrase 规则转义/双引号包裹，避免语法注入/报错）。合并去重后取前 `limit`。
- **短查询兜底**：query 去空白后长度 < 3（trigram 最小匹配长度）→ 不查 FTS5，改为对全部缓存工具做大小写不敏感 `contains`（name/server/desc）线性扫描，命中按 name 命中 > desc 命中排序（≤数千工具，耗时毫秒级）。
- 返回：
  ```json
  {"total_matches":3,"tools":[{"server":"knowledge-compiler","tool":"kc_query_vault","desc":"…"}]}
  ```
  零命中：
  ```json
  {"total_matches":0,"tools":[],"available_servers":[{"server":"knowledge-compiler","tool_count":5}],
   "hint":"换个更宽的关键词重试，或用 list_tools 查看某个服务的全部工具"}
  ```
- 合并与排序：前置命中优先（`server asc` → `tool asc`）→ 再从 FTS5 结果里剔除已出现项按 `score（bm25，越小越前）→ server asc → tool asc` 追加，总条数截到 `limit`；同样目录+同一查询结果字节一致。

#### `describe_tool({server: string, tool: string})`

- 命中缓存 → `{"server":…,"tool":…,"input_schema":{…}}`（紧凑 JSON，无缩进）。
- 序列化后 > **4KB** → 降级：
  `{"server":…,"tool":…,"degraded":true,"required":[…],"properties":{"arg":"type"}, "hint":"schema 较大，已省略描述/示例；尽量只传必要参数"}`（保留属性名、类型、`required`；去掉长 description/examples/default/嵌套细节）。
- 未知 server/tool（或不在 allowlist）→ 可读错误 + 提示 `list_tools/search_tools`。
- 缓存缺 schema（缓存缺失/损坏，或 >1MB 降级为「仅名字+描述」，见 5.4）→ 按需走 `ensureCatalog(server)`：进程已在跑则直接 `tools/list`，否则懒启动一次拉取并回填缓存（进程保留至空闲回收）；仍失败回 `{error:"server_unavailable","message":<原因>}`（若因该服务处于冷却期 → `{error:"server_cooldown","message":…}` 含上次原因）。这是 `list/search` 之外唯一允许启动进程的查询路径。

#### `call_tool({server: string, tool: string, arguments: object})`

- 校验：`server` 存在且 `enabled`；`tool` 在 allowlist 内。**无缓存时**（从未探测成功/缓存损坏）先走 `ensureCatalog(server)` 刷新；刷新后仍不在工具清单（未上报/幻觉/停用/allowlist 外）→ `{error:"tool_not_available"}` 可读提示，不执行。
- **风险解析**（客户端 `LocalToolRegistry`，见 5.6）：`server.trusted ? L2 免确认 : L4 红色必确认（mandatory，全局「完全信任」不能绕过）`；确认条标题含 `MCP · <server> · <tool>` 与参数摘要。
- 执行：`MCPManager.callTool(server:tool:arguments:budgetBytes:deadlineSecs:)`（落为 `ensureRunning` 懒启动 + 超时杀实例 + 冷却判断）→ 结果仍走现有 `slimResult`（按配置）+ `paginateIfNeeded`（>200KB 触发，页 ≤20KB，`result_read_more`）→ 与现有客户端工具结果同一通道回传（服务端投影/落 `raw_contents` 不变）。
- 错误一律以**正常 JSON 文本结果**返回（不抛到 transport 层）：`{error:"<code>", "message":"<中文原因>", …}`；code 集合：`unknown_server` / `tool_not_available` / `server_disabled` / `server_removed` / `server_cooldown`（含上次原因）/ `server_unavailable`（启动或拉取失败，含原因；冷却中一律 `server_cooldown`）/ `call_timeout`（含超时秒数）/ `call_failed`（MCP error message）/ `invalid_arguments` / `invalid_cursor`。未知函数名（不在 4+1 内）直接抛错误走客户端工具错误通道，不触碰任何 MCP 子进程。
- `result_read_more`：由 provider 在 `mcp` namespace 下提供（`readMoreChunk`，行为同现有实现，token 绑定 `mcp` namespace 单槽缓存）。

### 5.3 固定 SQLite 依赖（FTS5）

- **版本与文件**：官方 SQLite amalgamation **3.54.0**，入库到 `client/xHelper/third_party/sqlite/3.54.0/`：
  - `sqlite3.c`、`sqlite3.h`（公有领域）
  - `SQLITE_VERSION`：版本号 + sqlite.org 官方下载页 URL + 官方公布的 SHA3-256
  - 升级 = 有意替换这三个文件并重跑 `MCPToolIndex` 单测；替换记录写进本文件「后续变更」。
- **编译开关**（只编我们这份，不链系统 `-lsqlite3`）：
  `-DSQLITE_ENABLE_FTS5 -DSQLITE_THREADSAFE=1 -DSQLITE_OMIT_LOAD_EXTENSION`
- **接入**：
  - Xcode：`sqlite3.c` 加入 **macOS target** Compile Sources + `-DSQLITE_ENABLE_FTS5` 等预定义；`xHelperMac-Bridging-Header.h` 在 macOS 侧 `#include "sqlite3.h"`；iOS target 不编 MCP / SQLite（`Shared/MCP` 全部 `#if os(macOS)`，现有即如此）。确认工程不新增 `libsqlite3.tbd`。
  - SwiftPM（`client/xHelper/Package.swift`）：新增 `.target(name: "SQLiteFTS", path: "third_party/sqlite/3.54.0", sources: ["sqlite3.c"], cSettings: [.define("SQLITE_ENABLE_FTS5"), .define("SQLITE_THREADSAFE", to: "1"), .define("SQLITE_OMIT_LOAD_EXTENSION")], publicHeadersPath: ".")`；`MCPCore` target 依赖 `SQLiteFTS`。Swift 调用约定：`#if canImport(SQLiteFTS) import SQLiteFTS #endif`（SwiftPM 走 vendored C 模块；Xcode 走桥接头 `sqlite3.h`；**不得** `import SQLite3` 链系统库）。测试断言 `sqlite3_libversion() == "3.54.0"` 且 compile_options 含 `ENABLE_FTS5`。
  - 不引入 GRDB 或其他封装（默认都链系统 SQLite，且我们只用到 4 条 SQL）。
- **`MCPToolIndex`**（`Shared/MCP/MCPToolIndex.swift`，`#if os(macOS)`，Foundation + SQLite3）：
  - 每个实例一个 `:memory:` 连接（`sqlite3_open(":memory:")`），只在 `MCPManager` actor 内使用，无并发问题；`deinit`/`close()` 释放。
  - 初始化时 `PRAGMA compile_options` 自检 `ENABLE_FTS5`；缺失（理论上不会发生）→ 记录日志并进入 `unavailable` 模式，`search` 退化为 contains 扫描（与短查询兜底同一实现）。
  - `rebuild(tools:)`、`search(query:server:limit:)`、`count`。
  - SQL 全参数绑定；所有 `sqlite3_step/finalize` 错误检查并返回 `Result`/`throw`，不静默吞。
- **性能预期**（测试门槛）：1000 工具重建 < 100ms，单次 search < 20ms（本机实测）。

### 5.4 生命周期（MCPManager 改造）

用户只控制「添加/删除/启停」；进程全部自动。状态机（每服务）：

```
disabled（停用：进程停、不进索引/列表；保留配置+缓存）
   │ 启用
   ▼
idle（已缓存可用，进程未运行；首次调用/重新检测触发启动）
   │ ensureRunning / probe
   ▼
starting ──成功握手+tools/list──▶ ready（进程运行中，inFlight 计数）
   ▲                               │ 空闲 300s（reaper tick 30s，inFlight==0）
   │ 调用/重启                      ▼
   └────────────────────────── idle
   ▲
error(原因, lastError, consecutiveFailures, cooldownUntil?) ── 下次调用（非冷却）自动重试
```

- **配置变更**：`MCPManager.reload(entries:)`。依赖方向单向：`MCPManager.configure(store:)` 只在启动时从 store 读初始快照（manager→store 只读）；所有写入由 `MCPSettingsModel`/操作编排层发起：`store.save(...)` 成功 → `await manager.reload(entries:)`。store 不持有/不调用 manager：
  - 新增/编辑：先把旧实例 stop（in-flight 调用立即以 `server_removed`/`configuration_changed` 失败）；清冷却与失败计数；**自动执行一次探测**：用**独立临时实例**（不放进 `servers` 表、不占并发槽、不参与 LRU）启动 → initialize → tools/list → 写 schema 缓存 → **停止实例**（不常驻；成功状态回 `idle`，失败 `error` + `lastError`）。仅探测被改的那个服务（不做全量探测）。**探测失败不累加 `consecutiveFailures`、不触发冷却**。
  - 停用：stop 实例、**清冷却 + 失败计数清零**；从索引/元工具结果中排除；保留缓存文件。重新启用不自动启动（等首次调用或手动重新检测），状态 `idle`（有缓存）或未检测。
  - 删除：stop 实例（pending 以 `server_removed` fail）→ 删配置 + 删 `cache/<name>.json` + 从索引移除。
  - 「重新检测」（UI ⋯ 菜单）：**仅 `enabled` 服务可用（禁用项菜单置灰）**；清冷却 + 失败计数清零 + 走一次独立临时实例探测（同上）。
- **懒启动 / 单飞**：
  - `servers` 表**只存 `starting`/`ready` 实例**；进入 `error`、stop、进程退出即从表移除（避免计入并发上限/LRU）；pending 调用在移除时以对应错误失败。
  - `ensureRunning(name)` 若已有 `starting` 的 Task → **同一 Task 上 await**（不再抛「正在启动，请稍后重试」）；`ready` 直接返回；`error/idle` 走启动。
  - 并发上限只计 `servers.count`（`starting + ready`）；达到 `maxConcurrent`（默认 **3**）时，LRU **只从 `ready && inFlight == 0`** 中选最久未用实例淘汰（stop 后置 `idle`）；没有可淘汰对象（全在 busy/starting）→ 返回可读错误「MCP 并发已满（3 个都在执行中），请稍后重试」。
  - **失败冷却**：仅 `ensureRunning` 启动失败（spawn 失败/握手超时/initialize 或 tools/list 报错/启动过程中退出）→ 记 `consecutiveFailures += 1`、`lastError`。`consecutiveFailures >= 2` → `cooldownUntil = now + 60s`；冷却内调用直接返回 `server_cooldown`（不 spawn）。成功握手 → 清零 + 清冷却。配置编辑保存 / 启用开关 / 「重新检测」→ 立即清零 + 清冷却。
  - `ensureCatalog(name)`：仅在缓存缺失/缺 schema 时由 `describe_tool`/`call_tool` 触发；进程已在跑则复用，否则走 `ensureRunning` → `tools/list` → 回填缓存；失败计入失败冷却规则（同 `ensureRunning`）。返回码：冷却中 → `server_cooldown`（含上次原因），其它失败 → `server_unavailable`（含原因）。
  - 握手超时 15s（`startTimeout` 可注入，测试用 0.3s）。
- **空闲回收**：沿用 30s tick + `idleTimeoutSecs`（默认 300s，可在测试里注入短值并直接调 `reapIdle()`）；仅停 `ready && inFlight==0` 的实例；状态回 `idle`，缓存保留；reaper 仅在存在 running 实例时运行。
- **调用超时**：`callTool` 的 `timeoutSecs = min(deadlineSecs, 55)`（服务端下发 `timeout_secs` 默认 54）。**超时后杀掉该实例**（SIGTERM→5s SIGKILL），pending 以超时错误 fail；返回 `call_timeout`；下次调用重新懒启动。**不再让挂死进程留着。**
- **进程退出/EOF/崩溃**：`terminationHandler`/`handleEOF` → 从 `servers` 移除 + 状态 `error` + 原因；所有 pending 失败；下次调用自动重试（除非冷却中）。
- **stderr / stdout**：
  - `standardError` 由 `/dev/null` 改为 pipe，逐行收集到每服务**环形缓冲最后 20 行**（截每行 500 字节），并保留 `exitCode/lastError`；供面板「查看错误」。
  - stdout 逐行 NDJSON：无法解析的行不再完全静默——计入 `invalidLines`（并在日志写一次节流告警）；**单行/缓冲上限 1MB**，超限丢弃该缓冲并记错误（避免内存膨胀）。
  - **线程安全**：`state`、`stderrTail`、`invalidLines`、`lastError` 等会被回调线程写、actor 读的字段统一在 `MCPServer.lock` 下读写（或回调 hop 回 manager actor），不得无锁访问。
- **停止/退出**：App 退出（所有退出路径）/登出切换账号 → `shutdown()` 停全部实例（SIGTERM→5s SIGKILL）。用户服务 `externalResourceName = nil`，不走外部资源退出确认弹窗。进程组清理见 §8 探针 P1。
- **schema 缓存持久化**：
  - 每次成功握手（探测、`ensureCatalog` 或懒启动）后，若 tools/list 与缓存不同 → 写 `cache/<name>.json`（`{version:1, name, tools:[{name, description, input_schema}], fetched_at}`，原子写，0600）。
  - App 启动：只加载 `servers.json` + 各 `cache/*.json`，**不再调用 `refreshToolCache()` 预热**（不再启动任何进程）；`MCPMetaToolProvider` 依据缓存回答 list/search（缓存有 schema 时 describe 也不启进程），无缓存走 `ensureCatalog`。
  - 缓存 > **1MB**（紧凑 JSON 序列化后）：只存 `name + description`（`schemas_omitted: true`），`describe_tool`/`call_tool` 时经 `ensureCatalog` live 拉取（见 5.2）。
  - 删除服务清缓存；孤儿缓存（配置里不存在的 `<name>.json`）启动时忽略不加载，每次配置保存/删除成功后扫描 `cache/` 删除配置外的文件。
- **可注入项（确定性测试前提，生产默认不变）**：`MCPManager` 注入 `now: () -> Date`（冷却/空闲计时）、`sleep`（reaper 间隔，默认 30s）、`maxConcurrent`（默认 3）、`cooldownSecs`（默认 60）、`idleTimeoutSecs`（默认 300）；`MCPServer` 注入 `startTimeout`（默认 15s）、`killGrace`（默认 5s）；`reapIdle()` 由 `private` 改 `internal`（测试直接调用，不睡 30s）。
- **孤儿缓存清理**：启动加载时忽略配置里不存在的 `cache/<name>.json`；每次配置保存/删除成功后扫描 `cache/` 删除不在配置中的文件（只删缓存，不动其他目录）。
- **状态视图**：`MCPManager` 暴露快照（`await manager.snapshots()` / AsyncStream 或 `MCPSettingsModel` 定时刷新 + 操作后显式刷新）：每服务 `{name, enabled, trusted, description, command/args/env?, state, toolCount, lastError, stderrTail, tools}`。面板只读快照，不直接驱动进程。

### 5.5 元工具提供者（MCPMetaToolProvider）

- 新增 `Shared/MCP/MCPMetaToolProvider.swift`（class `MCPMetaToolProvider: LocalToolProvider`，namespace `mcp`），旧 `MCPProviderWrapper.swift` **删除**（迁入的只是 `result_read_more` 的 schema 上报与调用转发；分页槽 `paginateIfNeeded`/`readMoreChunk` 本来就在 `MCPManager.swift`，留在原位）。`MCPMetaTools.swift` 只放 Foundation-only 纯逻辑 helper（4 元工具 schema/描述常量、参数解析与校验、响应 JSON 编码、enabled/allowlist 过滤、错误形状，以及确认条摘要/打码 `MCPConfirmSummary`）；provider 本身只做 `LocalToolProvider` 适配与分发（`toolSchemas`/`execute`/`groupDescription`）。
- `toolSchemas()`：4 个元工具（固定顺序：`list_tools, search_tools, describe_tool, call_tool`）+ `result_read_more`；`isReadOnly`：前三个 true、`call_tool` false（`result_read_more` false 按现有标注）。
- `execute(tool:arguments:context:)`：
  - `list_tools / search_tools` → 调 `MCPManager` 查询 API（只读缓存 + `MCPToolIndex`，**永不启动进程**）。
  - `describe_tool` → 读缓存；缓存缺 schema 时按需 `ensureCatalog`（可启动进程，见 5.2）。
  - `call_tool` → 调 `MCPManager.callTool(server:tool:args:budget:deadline:)`；分页/裁剪已在该层。
  - `result_read_more` → `readMoreChunk`。
  - 其它任何函数名（如 `mcp__eval`）→ 直接抛 `MCPError("未知工具函数 …")`（走客户端工具错误通道回传），不转发、不触碰任何 MCP 子进程。
  - 业务错误一律返回正常 JSON 文本（`{"error":"<code>","message":"…"}`，见 5.2），不抛异常。
- **`groupDescription`**：固定 `"Mac 客户端本机 MCP 服务（按需检索与调用，需 Mac 在线）"`（≤200 字符、字节稳定；上报为 `server_description`，服务端进目录/组描述）。
- Provider 只在「配置里存在至少一个 `enabled` 服务」时上报（`toolSchemas` 返回空数组即可让 `clientToolsPayload` 不含它）；内部数据变化后下次请求自然更新（`clientToolsPayload` 每请求重建，字节稳定由服务端排序保证）。

### 5.6 风险与确认（客户端）

- 现状：`LocalToolRegistry.riskLevel(for:arguments:)`（`@MainActor` 同步）对 `fs/shell` 做动态定级，其余查 `ToolRiskLevels.byTool`，未知默认 **L2 免确认**；`ChatViewModel+ClientTools.handleClientToolCall` 据等级走确认。
- 新增动态分支：`flatName == "mcp__call_tool"` → 解析 `arguments.server`，查 `MCPConfigStore` 的**同步信任快照** `trustSnapshot: [String: Bool]`（`@MainActor`，载入/保存/删除/开关变更时更新；`LocalToolRegistry` 同为 `@MainActor`，直接同步读取，不需要 await actor）：
  - `trusted == false` → **L4**，且 `ChatViewModel+ClientTools` 传 `mandatory: needsUserTabGrant || (mcpCall && !trusted)` —— `ToolConfirmPolicy.requirement` 中 `mandatory` 优先于 `fullTrust`，**全局「完全信任」不能跳过未信任 MCP 的红色确认条**；
  - `trusted == true` → **L2**（免确认，直接执行）；
  - `server` 解析不了 → 按 L4 + mandatory（保守）。
- 确认条展示（纯逻辑 `MCPConfirmSummary` 放 `MCPMetaTools.swift`，Foundation-only 可单测；`ChatViewModel.awaitToolConfirmation` 增加 `mcp__call_tool` 专用分支调用它）：标题 `MCP · <server> · <tool>`；正文为 `arguments` 键值摘要（递归遍历 `arguments`；大小写不敏感键名匹配 `token|secret|password|key|auth|bearer|credential|cookie|session` 的值打码 `•••`；嵌套对象/数组只显示类型与长度，如 `object(3 keys)`/`array(12)`；单字段 ≤80 字）；说明「由本机 MCP 服务执行」。`LocalToolRegistry.shortNames["mcp__call_tool"] = "调用 MCP 工具"` 仅用于列表/日志展示。
- `MCPMetaToolProvider` 的 `list/search/describe` 标只读但 **plan 模式仍不可用**：`planModeClientToolFuncs` 只有 `fs:{glob,grep,read}`，`mcp` 不放行；执行层 `planAllowsClientTool("mcp", …) == false`。
- 主循环 `mainLoopClientWhitelist` 不加 `mcp`；`canonicalMainLoopClientTools` 不加 `mcp`；只在 `task(tools:["mcp"])` 或 worker 内 `expose_tools` 之后对 worker 可见。
- 信任开关只改客户端确认策略，不改服务端可见性；工具白名单在 `MCPMetaToolProvider` 内统一过滤（list/search/describe/call 同一过滤函数）。

### 5.7 UI / UX

**入口**：`SidebarHomeView.swift` 的 `HomeMoreMenu` → `Section("工具")` 在「诊断日志」上方加：

```swift
Button { present(.mcp) } label: { Label("MCP 服务", systemImage: "puzzlepiece.extension") }
```

- `MoreSheet` 加 `case mcp`，`size` = **620 × 640**；`.sheet` 外壳沿用现有（`.cancellationAction`「关闭」）。
- 页面文件：`client/xHelper/xHelperMac/MCPSettingsView.swift`（用 `SettingsCard` 等 `SettingsStyle.swift` 组件；`#if os(macOS)`）。内容 `ScrollView`，不写 frame。

**卡片 1 · 已配置的服务**

- 卡片头：`SettingsCard(icon: "puzzlepiece.extension", title: "MCP 服务", hint: "仅本机 · 仅 Mac")`，头部右侧或卡片下方放 `＋ 添加 MCP` 按钮（不破坏 `SettingsCard` 结构可用独立一行按钮）。
- 顶部条件横幅：配置读取失败 / 版本过高 / `.bak` 恢复。
- 服务数 > 8 时显示筛选输入框（按 name/command 过滤）。
- 每行（`ForEach`，按配置顺序或 name 排序——**按 name 升序**，字节稳定）：
  - 左：状态圆点（绿 `就绪`(ready) / 灰蓝 `空闲`(idle，有缓存) / 黄 `启动中`(starting，瞬时) / 红 `不可用`(error) / 灰 `已停用`(disabled)）。
  - 中：name（等宽 13pt）；副行：`N 个工具 · 就绪` / `空闲 · 用到时自动启动` / `不可用：<lastError 摘要>` / `已停用`。
  - 右：`启用` Toggle（点击即保存 + stop/report 更新）；`⋯` Menu：
    - `重新检测`（启用项可用；清冷却 + 探测）
    - `查看工具`（展开详情，同点行）
    - `编辑`（打开表单）
    - 分隔线 + `移除`（红色，弹确认）
  - 行可点/DisclosureGroup 展开详情：`命令` + `参数`（逐行、等宽、可换行截断 + tooltip）、`环境变量`（键显示，值默认 `•••`，眼睛按钮切换，只读展示）、`工具`（名字列表，allowlist 未选中的置灰/标注）、`错误详情`（`lastError` + stderr 末尾 20 行等宽滚动框，空则显示「无」）。
- 空态：`还没有 MCP 服务。添加后，agent 可以在任务里调用本机工具。` + 主按钮 `＋ 添加 MCP` + 次按钮 `粘贴 JSON 配置`。

**卡片 2 / 表单（添加 / 编辑，sheet 内 sheet，520 × 480）**

- 字段：
  1. `名称`（创建后只读；编辑时显示为静态文本）：内联校验错误（格式、重名、保留名）。
  2. `命令`（单行）+ `参数`（每行一个参数的值，忽略空行；或用一行数组？——用多行文本每行一个，最接近 `args` 语义）。
  3. `环境变量`（键/值行，可增删；值 `SecureField`；行尾可选显示按钮）。
  4. `说明`（单行，≤40 字，可选；占位「例如：本地知识库」）。
  5. `工具白名单`（可选 DisclosureGroup「高级」内；勾选列表来自最近一次探测的工具；默认全选；未做过检测时提示「保存检测后可选择」）。
  6. 信任开关：`信任此服务，调用时不再确认`（默认关；表单内一句话说明「开启后 agent 调用该服务工具将直接执行，不再弹确认条」）。
  7. 针对 `命令`/`参数`/环境变量的提示一句话：`命令、参数与环境变量都以明文保存在本机配置文件（权限 0600，不加密）并会在面板展示；长期密钥请勿写在参数里（环境变量同样明文，仅限本机，请知悉）`。
- 底部：`保存并检测`（主按钮，进行中转菊花并禁止重复点；结果在当前 sheet 内联显示 `可用 · N 个工具` 或 `不可用：原因`，失败时允许关闭/仍保存——**保存本身总会落盘**，检测结果不阻塞保存）+ `取消`。
- 粘贴 JSON 导入入口：表单顶部/空态 → 弹粘贴 sheet（多行 TextEditor）→ `解析` → 预览列表（逐条可导入/错误原因/已存在）→ `导入 X 个` 写入配置（导入的条目按规则保存、各自动检测）。

**移除确认**：`.confirmationDialog`/alert ——「移除 MCP 服务 `<name>`？agent 将无法再调用它的工具，本机配置与缓存（含环境变量）会一并删除。」按钮 `移除`（destructive）/ `取消`。

**文案与样式**：中文；只用 `SettingsCard` / 系统 material / `appAccent` / hierarchical style（遵守 `settings-sheet-style.md`）；不硬编码颜色；长文本截断 + help tooltip。

### 5.8 App 接线

`xHelperMac/App.swift`（启动 `.task`）：

- 删除 `await MCPManager.shared.refreshToolCache()` 与按 `configuredNamespaces()` 逐个注册 `MCPProviderWrapper` 的代码。
- 改为：创建/注入 `MCPConfigStore`（路径基于 `ToolsDataRoot`）→ 载入配置与缓存 → `await MCPManager.shared.configure(store:)`（只读初始快照，不启动进程、不预热；写入由 `MCPSettingsModel` 调 `store.save → manager.reload`）→ `LocalToolRegistry.shared.register(MCPMetaToolProvider(manager: .shared))`。
- 现有退出路径（`shutdown(closeExternal:)`，App.swift 519–542、581 等）保持调用 `MCPManager.shared.shutdown(...)`（现在必须对所有用户 MCP 生效；`activeExternalResources()` 对用户服务为 nil 不弹确认）。
- 登出/切账号/会话失效：`Shared/Services/DeviceManager.swift` 的 `clearAuthState()`（被 `logout()` 以及 401、refresh 失败、verifyToken 失败路径共用：`DeviceManager.swift:203,248,458`）返回 `Task<Void, Never>?`（或用一个可 await 的 `shutdownTask`）来触发 `MCPManager.shared.shutdown(closeExternal: false)`：`logout()` **await 该 Task** 后再返回；401/refresh 失败路径 fire-and-forget 不阻塞；`shutdown` 幂等，重复调用安全。本地模式 `LocalBackendManager.isActive` 早退分支也走同一入口。

### 5.9 可测试性与模块边界（Foundation-only 约束）

- `MCPCore` SwiftPM target 镜像源（全部 `#if os(macOS)` + Foundation-only）：`Shared/MCP/{JSONRPC,MCPConfig,MCPServer,MCPManager,MCPConfigStore,MCPToolIndex,MCPMetaTools,MCPMetaToolProvider}.swift`、`Shared/Tools/LocalToolProvider.swift`（`LocalToolProvider` 协议与 `LocalToolSchema`），以及新增纯逻辑 `Shared/Tools/MCPRiskPolicy.swift`。
- `MCPLog`（现位于 `JSONRPC.swift:84-93`）当前直接引用 `LogBuffer`（`@MainActor`，`import SwiftUI/Combine`）→ 改为可注入 sink（`MCPLog.sink`）；App 启动注入写 `LogBuffer`，SwiftPM 测试默认 stderr/no-op（不把 `LogBuffer` 拉进 target）。
- `MCPConfigStore` 的根目录由 `init(rootDirectory:)` 注入：App 启动传 `ToolsDataRoot` 对应目录，测试传临时目录。**不镜像 `ToolsDataRoot.swift`**（它已在 `FsCore` target，重复进 target 会 overlapping sources）。
- 风险判定抽为纯函数 `MCPRiskPolicy`：`level(trusted: Bool?)` / `requiresMandatory(trusted: Bool?)`（`nil` = `arguments.server` 解析不出/查不到配置 → L4 + mandatory；`true` → L2 / 不强制；`false` → L4 + 强制），`LocalToolRegistry.riskLevel` 负责从参数解析 `trusted` 并委托它；`LocalToolRegistry`/`ChatViewModel` 纯 UI 侧不进 SwiftPM。
- 不在 `MCPCore` 的文件：`MCPSettingsView.swift`、`ChatViewModel.swift`、`ChatViewModel+ClientTools.swift`、`DeviceManager.swift`、`App.swift`、`SettingsStyle.swift`（SwiftUI）。

## 6. 服务端设计（Go）

### 6.1 新增 worker 工具组 `mcp`

- `server/internal/model/worker_role.go`：
  - 新增 `WorkerRoleGroupMCP = "mcp"`；`WorkerRoleGroupOrder` 末尾追加 `WorkerRoleGroupMCP`；`WorkerRoleGroupsMax` 5 → **6**（角色也可选 mcp 组）。
- `server/internal/tool/worker_groups.go`：`WorkerGroupMetas[WorkerGroupMCP]`：
  ```go
  WorkerGroupMCP: {
      ID:             WorkerGroupMCP,
      Label:          "mcp（本机 MCP 服务：按需检索与调用，需 Mac 客户端在线）",
      RequiresClient: true,
      ClientWhitelist: map[string][]string{"mcp": nil}, // nil = 整组放行（含 result_read_more）
      ClientTools: []WorkerClientToolMeta{
          {ServerName: "mcp", Name: "mcp.list_tools", ShortDesc: "列出本机 MCP 服务/某服务的工具（分页）"},
          {ServerName: "mcp", Name: "mcp.search_tools", ShortDesc: "按关键词检索本机 MCP 工具（多服务）"},
          {ServerName: "mcp", Name: "mcp.describe_tool", ShortDesc: "查看某个 MCP 工具的参数 schema"},
          {ServerName: "mcp", Name: "mcp.call_tool", ShortDesc: "调用某个 MCP 工具（默认需用户确认）"},
      },
  },
  ```
  - 满足 `validateWorkerGroupMetas`：`RequiresClient=true` 与 whitelist 一致；每个 whitelist server_name（`mcp`）有展示条目；`ServerFuncWhitelist` 不设（无服务端工具属于该组）。
- `server/internal/agent/worker.go`：
  - `workerGroupOrder` 复用 `tool.WorkerGroupOrder`（自动含 mcp，在末尾）。
  - `workerGroupSpecs[mcp] = {playbook: mcpPlaybook}`：写明用法（先用 `mcp__list_tools()` 看服务目录，或 `mcp__search_tools(query)` 搜；用 `mcp__describe_tool(server, tool)` 看参数；`mcp__call_tool(server, tool, arguments)` 执行；搜索用英文关键词；工具多先搜后列；调用默认会等用户确认；失败按错误提示换词/换工具）。
  - `buildWorkerToolset` 既有逻辑自然生效：`groups: ["mcp"]` → 客户端白名单 `{"mcp": nil}` 整组放行（含 provider 上报的 4 元工具 + `result_read_more`）；客户端不在线/未上报 → 既有「需 Mac 客户端在线」报错。
  - 通用 worker 的 `expose_tools` 动态组枚举来自 `workerGroupOrder`，自动可启 `mcp`；角色 worker 不下发 `expose_tools`（现状），若角色 groups 含 `mcp` 则由角色白名单生效（`roleWhitelist` 若显式列出客户端 server 名则按其交集；现有语义不变）。
- 硬编码组清单 /「1–5」文案位置（**不止 task.go**，逐处改）：
  - `server/internal/tool/task.go`：`taskToolsMax = 5` → **6**（:167）；`taskWorkerGroups` map 加 `mcp`（:170）；`Description` 里 `tools 参数 1–5 个组：content / ... / bookkeeping` 与 **`files / browser 需要 macOS 客户端在线；其余纯服务端`** 两句（:67–68，加 mcp 后「其余纯服务端」变错，改为「`files / browser / mcp` 需要 macOS 客户端在线」）；`Catalog().ShortDesc` 的组名列表（:94）；`tools` 参数的 description「1–5 个」与 **`enum` 字面量数组**（:136–139，不是从 order 拼接，必须手加 `"mcp"`）；校验错误文案「选 1–5 个组」（:243）。brief 预声明示例可不动。
  - `server/internal/tool/worker_role.go`（工具 schema 文案，**不是** `model/worker_role.go`）：`whitelistDesc` 的客户端 server_name 列表「fs/shell/browser/ui」（:65）→ 加 `mcp`；`create_role`/`update_role` 的 `groups` 描述「1–5 个：content / ... / bookkeeping」（:98/:118）与 `inspect_tools` 的 groups 描述（:147）→ 1–6 并加 mcp。
  - `server/internal/agent/promptbuilder/static.go:46`：`subagentPriorityRule` 的「tools（1–5 个，role 与 tools 互斥）」→「1–6 个」。
  - `server/internal/agent/worker.go:123` 注释「限制 1–5 个」→ 1–6；`server/internal/tool/subagent.go:26` 注释组名列表、`server/internal/model/worker_role.go:110` 注释「1–5 个」同步（注释级，不影响运行）。
- `server/internal/tool/catalog.go`：`validateWorkerGroupMetas`/`validateWorkerGroupServerWhitelists` 既有逻辑对新组自动校验（不通过则启动 panic）；主循环工具能力目录由 `WorkerGroupMetas` + `ClientTools` 自动多出 `mcp` 一段（4 行 + Label），**不手写 prompt**。目录来自静态 `WorkerGroupMetas`，**plan/work 共用同一份字节，plan 模式提示词里同样会出现 `mcp` 段**（现有 `promptbuilder/tool_catalog_test.go` 的 plan/work 字节一致契约不变）；plan 的禁止落在执行层（`planAllowsClientTool("mcp", …)==false`、`planModeClientToolFuncs` 不含 mcp），不靠隐藏目录。
- `server/internal/agent/main_loop_tools.go`：**不改**。`planModeClientToolFuncs`（`client_tools.go`）**不改**。`maxClientTools=50` **不改**（固定 4 + 1）。
- `normalizeWorkerGroups` 本身没有个数上限校验（只去重/排序/校验成员）；真正的上限是 `taskToolsMax` 与 `model.WorkerRoleGroupsMax`，两处都 5 → 6。

### 6.2 与客户端协议/兼容性

- 客户端上报 `client_tools` 形如 `{server_name:"mcp", name:"list_tools", is_read_only:true, …}` 等；`buildClientToolDefs` 既有规则（server_name/name 非空、不含 `__`、不与 registry 冲突、去重、≤50）通过；排序稳定（按 server_name，再组内函数名）。
- 旧客户端（不上报 `mcp`）：新服务端 `mcp` 组存在但不被调用；若模型/历史调用 `task(tools:["mcp"])`，服务端按既有「需要客户端上报该组工具」报可读错误，不影响其他组。
- 新客户端 + 旧服务端：服务端不认识 `mcp` 组（`task` 枚举无 mcp），上报的 `mcp` 工具被主循环/worker 白名单自然忽略，无崩溃；`/api` 版本号不递增（无接口不兼容）。
- 历史消息里若已有 `mcp__*` 调用（设计外，不会出现）；无迁移。

## 7. 错误与边界（已定默认处理）

| 场景 | 行为 |
|---|---|
| 配置 JSON 损坏/截断 | 不崩；空配置 + `loadError` 横幅 + `.bak` 恢复；不覆盖原文件直到用户保存（先另存 corrupt 副本） |
| `version` 更高 / 未知字段 | 高版本只读 + 横幅；未知字段保留 |
| 重名 / 非法名 / 内置命名空间冲突 / 改名 | 表单内联拒绝；名字创建后只读 |
| 导入 JSON 字段缺失 / 多条 / 已存在同名 | 预览逐条标注；合法条导入；同名跳过 |
| 命令不存在 / 权限不足 / 立即退出 | `error` + 原因（含 stderr 末尾）；配置保留；修好保存或重新检测即恢复 |
| 握手挂死 | 探测（保存/重新检测，独立临时实例）15s 超时 → `error` + 原因，不计失败冷却；`ensureRunning` 启动路径超时 → 失败计数 +1 |
| `ensureRunning` 连续启动失败 ≥2 | 60s 冷却，期间调用快速失败 `server_cooldown` + 上次原因；编辑保存 / 启用开关 / 重新检测立即清；探测失败不累计 |
| 同一冷服务并发多次调用 | 单飞：共享一次启动，全部成功/全部同一错误 |
| 并发服务 > `maxConcurrent`(3) | 淘汰最久未用且空闲的；全在 busy → 可读错误 |
| 调用超时（54/55s） | 杀实例 + `call_timeout` 错误；下次自动重启 |
| 进程被外部 kill / stdout EOF | 状态 error + pending 立即失败；下次自动重启 |
| 结果 250KB | 首页截断 + `result_read_more` 分页（20KB/页），token 绑定 |
| stdout 垃圾行 / stderr 有内容 | 垃圾行跳过 + `invalidLines` 计数；stderr 环形 20 行进错误详情；单行/缓冲 1MB 上限 |
| 模型幻觉调用未启用/未上报/白名单外工具 | `tool_not_available`/`unknown_server` 可读错误，不执行；对话继续 |
| 调用进行中删除/编辑服务 | pending 立刻失败 `server_removed`/`configuration_changed`；worker 正常收敛；UI 立即移除/重载 |
| 删除/停用服务后其它会话再调 | `unknown_server`/`server_disabled` 可读错误 |
| 退出 App（含在跑调用） | 所有进程 SIGTERM→5s SIGKILL；pending fail；下次启动无残留状态（缓存仍在） |
| 孤儿进程（MCP 子进程自己再拉子进程） | 见 §8 探针 P1；至少 SIGTERM 直接子进程，探针决定是否进程组 kill |
| 登出/切换账号 | 调 `shutdown()` 停所有用户 MCP |
| iPhone / 无 Mac 客户端在线 | worker `mcp` 组报既有「需 Mac 客户端在线 / 未上报」同 files/browser |
| plan 模式 | `mcp` 不在 `planModeClientToolFuncs`；客户端执行层 `planAllowsClientTool` 一律拒；主循环能力目录为静态条目（plan/work 字节一致，仍含 mcp 段），禁止只看执行层 |
| 主循环直接调用 `mcp__*` | 主循环白名单拒绝（与现有越权调用同一路径） |
| 密钥/隐私 | 配置/缓存/`.bak`/`.corrupt-*` 均 0600；env 值 UI 打码；日志/诊断不输出 env 值；`args`/env 明文有提示；**本地备份排除 `mcp/` 目录**（`server/internal/backup/backup.go` 的 `copyTree` 对数据根下 `mcp` 目录 `SkipDir`，`backup_test.go` 覆盖） |
| 无启用服务 | 不上报 `mcp` 元工具；worker 用 mcp 组走未上报错误 |
| 工具缓存缺失/超大 | 无缓存：目录显示 `uncached:true`、不列工具；`describe_tool`/`call_tool` 走 `ensureCatalog` 现场拉取（冷却中 `server_cooldown`，其它失败 `server_unavailable`）；>1MB：只存名+描述，schema 由 `ensureCatalog` 现场取 |
| 全局「完全信任」 | 未信任 MCP 的 `call_tool` 走 `mandatory`，仍然弹红色确认条；已信任服务照常免确认 |
| 本地备份与恢复 | 归档排除 `mcp/`（配置与缓存不进备份）；`LocalBackup.restore()` 解包后把当前 `mcp/` 目录从安全副本还原回新数据根（恢复不会清空本机 MCP 配置）；旧归档自带的 `mcp/` 不覆盖当前配置；失败回滚路径不变 |
| 未知元工具函数名（`mcp__eval`） | provider 直接抛错走客户端工具错误通道，不转给任何 MCP 子进程 |

## 8. 探针（实现前先验证的两条缝）

- **P1 进程组/孤儿进程**：MCP 子进程可能再拉子进程（python 起 node 等）。`Process.terminate()` 只杀直接子进程。先用假服务（FakeMCP 的 `child-spawner` 模式）验证：纯 SIGTERM 是否残留孙进程；决定是否在 spawn 时 `setpgid`/`kill(-pid, SIGTERM)` 或依赖应用的清理命令。探针结果写入实现 PR 描述与 `docs/bugs/`（若踩坑）。
  - **结论（2026-12-25，L1/真机探针）**：Foundation `Process` 派生的孙进程会另起进程组（PGID=自身 PID），只 `kill(-pid)` 不够；改为 `posix_spawn` + `POSIX_SPAWN_SETPGROUP`（子进程为组长）+ 重置信号处置/掩码，stopping 时用 libproc（`proc_listallpids` / `proc_pidinfo(PROC_PIDTBSDINFO)` 的 ppid + start time 校验）收集全部后代，SIGTERM→`killGrace` 后 SIGKILL；SIGKILL 闭包不捕获 `MCPServer` 实例，避免实例释放后兜底失效。stdout 由串行 `writeQueue` 写入并设置 `F_SETNOSIGPIPE`，超时定时器先于写入注册，`stop()` 不等待阻塞写。见 §后续变更。
- **P2 Xcode + SwiftPM 双端链接固定 SQLite**：验证 macOS target 编译 `sqlite3.c`（含 `SQLITE_ENABLE_FTS5`）与 SwiftPM `SQLiteFTS` 都能 `PRAGMA compile_options` 看到 `ENABLE_FTS5`；确认产物**没有**额外链接系统 `libsqlite3`（`otool -L`）、无符号重复；记录 iOS target 不受影响。
  - **结论（2026-12-25）**：SwiftPM `SQLiteFTS` 验 `sqlite3_libversion()=="3.54.0"` 且 `compile_options` 含 `ENABLE_FTS5`、`otool -L MCPCoreTests` 无系统 libsqlite3；Xcode `xcodebuild` macOS（Debug arm64）与 iOS Simulator 均通过，macOS App 产物 `otool -L` 无系统 libsqlite3、`strings` 含 `3.54.0`；iOS target 不编译 `sqlite3.c` / MCP 文件（`#if os(macOS)`）。

## 9. 改动文件清单

**客户端（macOS）**

| 文件 | 改动 |
|---|---|
| `client/xHelper/third_party/sqlite/3.54.0/{sqlite3.c,sqlite3.h,SQLITE_VERSION}` | 新增（固定版本 amalgamation） |
| `client/xHelper/Package.swift` | 新增 `SQLiteFTS` C target、`MCPCore` target、`FakeMCP` executable fixture、`MCPCoreTests`；镜像 MCP 纯逻辑文件 |
| `client/xHelper/xHelper.xcodeproj/project.pbxproj` | 加 sqlite3.c 到 macOS target sources / 预定义宏 / 新 Swift 文件引用 |
| `client/xHelper/xHelperMac/xHelperMac-Bridging-Header.h` | `#include "sqlite3.h"` |
| `client/xHelper/xHelper/Shared/MCP/MCPConfig.swift` | 拆出用户配置模型 `MCPServerEntry`（Codable）/ runtime 配置默认值；`MCPManagerConfig.default` 仍空但运行时由 store 注入 |
| `client/xHelper/xHelper/Shared/MCP/JSONRPC.swift` | `MCPLog` 改为可注入 sink（默认 stderr/no-op；App 接 `LogBuffer`），去掉 `LogBuffer` 依赖 |
| `client/xHelper/xHelper/Shared/Tools/MCPRiskPolicy.swift`（新） | Foundation-only 纯函数：`level(trusted: Bool?)` / `requiresMandatory(trusted: Bool?)`（nil→L4+mandatory）；纳入 `MCPCore` 源 |
| `client/xHelper/xHelper/Shared/MCP/MCPConfigStore.swift`（新，`#if os(macOS)`） | 路径/读写/原子保存/`.bak`/`.corrupt-*`/损坏处理/版本/校验/JSON 导入/未知字段保留/权限 0600/同步信任快照 `trustSnapshot` |
| `client/xHelper/xHelper/Shared/MCP/MCPToolIndex.swift`（新，`#if os(macOS)`） | FTS5 内存索引、重建、bm25 搜索、精确名前置合并、短查询 contains 兜底、编译自检 |
| `client/xHelper/xHelper/Shared/MCP/MCPMetaTools.swift`（新，`#if os(macOS)`） | Foundation-only 纯逻辑：4 元工具 schema/描述常量、参数解析校验、响应 JSON 编码、统一错误形状、enabled/allowlist 过滤、未知函数判断、`MCPConfirmSummary`（确认条递归摘要/打码） |
| `client/xHelper/xHelper/Shared/MCP/MCPMetaToolProvider.swift`（新） | `class MCPMetaToolProvider: LocalToolProvider`（namespace `mcp`，`#if os(macOS)`；`toolSchemas`/`execute`/`groupDescription`/`result_read_more` 协议适配与分发） |
| `client/xHelper/xHelper/Shared/Tools/MCPProviderWrapper.swift` | 删除（实际路径在 `Shared/Tools/`；由 `MCPMetaToolProvider.swift` 取代） |
| `client/xHelper/xHelper/Shared/MCP/MCPServer.swift` | stderr 环形缓冲、stdout 非法行计数与缓冲上限、可注入超时、进程组清理（按探针） |
| `client/xHelper/xHelper/Shared/MCP/MCPManager.swift` | 动态配置/reload、探测、单飞启动、冷却、maxConcurrent=3、超时杀实例、缓存持久化、状态快照、remove/disable/edit、静态/动态 API 分离、reaper 可注入 |
| `client/xHelper/xHelper/Shared/Tools/LocalToolRegistry.swift` | `mcp__call_tool` 动态定级委托 `MCPRiskPolicy`（读 `MCPConfigStore.trustSnapshot`）；`shortNames` 展示名、`mcp.*` schema 描述缓存 |
| `client/xHelper/xHelper/Shared/ViewModels/ChatViewModel+ClientTools.swift` | `handleClientToolCall` 的 `mandatory` 参数加「未信任 `mcp__call_tool`」（`needsUserTabGrant || (mcpCall && !trusted)`） |
| `client/xHelper/xHelper/Shared/ViewModels/ChatViewModel.swift` | `awaitToolConfirmation`（:629-685）加 `mcp__call_tool` 专用标题（`MCP · server · tool`）分支，摘要/打码**委托 `MCPConfirmSummary`**（不在此处手写逻辑）；`ToolConfirmation`（:24-43）如需承载副标题字段同步加 |
| `client/xHelper/xHelper/Shared/Services/DeviceManager.swift` | `clearAuthState()` 返回/保存 `shutdownTask`（调 `MCPManager.shared.shutdown(closeExternal: false)`，幂等）；`logout()` await 完成后返回；401/refresh 失败/verifyToken 失败路径不阻塞；本地早退分支同入口 |
| `client/xHelper/xHelper/Shared/Services/LocalBackup.swift` | `restore()` 解包后从安全副本还原当前 `mcp/` 目录（不让恢复清空/覆盖本机 MCP 配置）；失败回滚路径不变 |
| `client/xHelper/xHelperMac/MCPSettingsView.swift`（新） | Sheet UI（列表/状态/展开/表单/导入/移除确认/筛选/横幅）+ `MCPSettingsModel`（@MainActor ObservableObject） |
| `client/xHelper/xHelper/Shared/Views/SidebarHomeView.swift` | `HomeMoreMenu` 加「MCP 服务」菜单项 + `MoreSheet.mcp`（620×640）+ `sheetView` 路由 |
| `client/xHelper/xHelperMac/App.swift` | 启动接线（不再预热/逐个注册旧 wrapper）；**仅 App 退出路径**调 `shutdown`（`App.swift:519-542,581`；登出/401 见 `DeviceManager`，不重复实现） |

**服务端（Go）**

| 文件 | 改动 |
|---|---|
| `server/internal/model/worker_role.go` | `WorkerRoleGroupMCP` + `WorkerRoleGroupOrder` 追加 + `WorkerRoleGroupsMax` 6 |
| `server/internal/tool/worker_groups.go` | `WorkerGroupMetas[WorkerGroupMCP]`（Label/RequiresClient/ClientWhitelist/ClientTools 4 条） |
| `server/internal/agent/worker.go` | `workerGroupSpecs[mcp]` + `mcpPlaybook`；注释 1–5→1–6（如 `normalizeWorkerGroups` 注释） |
| `server/internal/tool/task.go` | `taskToolsMax`=6、`taskWorkerGroups` 加 mcp、Description/Catalog/`:136-139` schema description+enum 字面量、错误文案（见 §6.1） |
| `server/internal/tool/worker_role.go` | 工具 schema 文案 `groups` 1–5 → 1–6 并加 mcp（create_role/update_role/inspect_tools） |
| `server/internal/agent/promptbuilder/static.go` | `subagentPriorityRule` 的 `1–5 个` → `1–6 个`（:46） |
| `server/internal/backup/backup.go` | `copyTree` 对数据根下 `mcp` 目录 `SkipDir`（不按 base name 误伤同名文件；按相对路径首段判断）；`backup_test.go` 加排除用例 |
| 测试文件（新增/适配） | 新增：`tool/worker_mcp_group_test.go`（或并入 `worker_catalog_test.go`）、`agent/worker_mcp_group_test.go`；必须同步适配：`agent/browser_user_tab_test.go`（组规格/白名单断言 :143-147）、`agent/subagent_test.go`（:555-559）、`tool/worker_role_test.go`（:403 等）、`tool/task_role_test.go`（:32/:68/:104）、`tool/worker_catalog_test.go`（:221/:224/:522 的 order/len/golden 目录）、`tool/task_test.go`、`model/worker_role_test.go`、`agent/tool_catalog_request_test.go`、`agent/client_tools_test.go`、`backup/backup_test.go` |

**文档**

- 本文件 + `test-plan.md`；实现完成后在 `docs/design/mac-apps/client-side-mcp.md` 头部标注「已被 `client-mcp/` 取代（2026-12-25）」或追加引用（不改历史内容）。
- 同一次改动里更新受组数/上限变化影响的既有设计文档尾部「后续变更」：`docs/design/worker-roles/design.md`、`docs/design/worker-subagent/design.md`（5 组 → 6 组、tools/groups 上限 6、新增 mcp 组说明）。
- `AGENTS.md` 仅在 release 收口时更新（见 §11）。

## 10. 实施顺序（建议）

1. 探针 P2（SQLite 接入）→ `MCPToolIndex` + 单测。
2. `MCPConfigStore` + 单测。
3. `MCPServer`/`MCPManager` 生命周期改造 + `FakeMCP` + 单测（单飞/冷却/超时/缓存/分页）。
4. `MCPMetaToolProvider` 4 元工具 + 单测/golden 查询。
5. Go：组 `mcp` + `task` 1–6 + 测试。
6. `MCPSettingsView` + `App.swift` + 确认风险解析 + 真机联调（P1 探针在真机前做）。
7. 文档收口（含 `AGENTS.md` 影响；release 时落笔）。

## 11. AGENTS.md 影响（release 收口时更新）

- 目录树：新增 `client/xHelper/third_party/sqlite/`（固定版 SQLite amalgamation）与 `Shared/MCP/` 新文件、`xHelperMac/MCPSettingsView.swift`。
- 工具/worker 组：主循环固定客户端工具集不变；worker **5 个工具组 → 6 个**（新增 `mcp`），`task.tools` 上限 **1–6**；角色 groups 上限 6。
- 配置/路径：客户端本地 MCP 配置目录 `Application Support/<ToolsDataRoot>/mcp/`（`servers.json` 0600 + `cache/`）。
- 密钥/敏感：MCP 配置含用户环境变量（可能含密钥），只存本机（0600、不加密）、服务端本地备份排除 `mcp/` 目录、不进日志。
- 模型/数据：无 DB 模型、无接口契约变化（不递增 `X-API-Version`）。

## 12. 风险

- **P1/P2 探针不通过**：P2 若 Xcode 链接符号冲突/构建时间不可接受，备选是把 `MCPCore` 全部逻辑留在本地 Swift 包由测试覆盖、App 只薄接 provider（仍需编 sqlite）；P1 若孤儿进程无法可靠清理，需要约定退出时调用各服务 `cleanupCommand` 或限制支持的服务类型。
- **检索/调用质量**：第三方 MCP 工具描述差、模型用中文写查询可能降命中；靠零命中兜底（服务目录 + hint）、`server` 过滤和 `list_tools` 全量路径保底；真机 L4 验证后可能需要补 description 文案或给坏描述工具加固定关键词提示（不引入 embedding）。
- **请求前缀缓存**：新增 4 元工具是固定字节，不随配置变化；但服务端新增 `mcp` 组会在主循环能力目录和 worker playbook 多出固定文本（一次性，不改缓存稳定性）。
- **仓库体积/编译**：+~10MB 文本、两处编译 `sqlite3.c` 的增量成本；升级 SQLite 是有意动作。
- **旧客户端/旧服务端混用**：互不报错但 `mcp` 组功能不可用（自然降级）；不做版本协商。

## 后续变更

### 2026-12-25 实现落地 + 评审修复

- **实现范围**：按本设计落地客户端 MCP 管理（配置/缓存/生命周期/固定元工具/风险确认/UI/备份恢复保留）与服务端 `mcp` worker 组（6 组、`task.tools` 1–6、角色 groups 上限 6），无 DB 模型/接口版本变化。
- **新增客户端文件**：`client/xHelper/xHelper/Shared/MCP/{MCPConfigStore,MCPToolIndex,MCPMetaTools,MCPMetaToolProvider}.swift`、`client/xHelper/xHelper/Shared/Tools/MCPRiskPolicy.swift`、`client/xHelper/xHelperMac/MCPSettingsView.swift`、`client/xHelper/third_party/sqlite/3.54.0/{sqlite3.c,sqlite3.h,SQLITE_VERSION}`、`client/xHelper/Tests/FakeMCP/main.swift`、`client/xHelper/Tests/MCPCoreTests/*`（含 golden fixture `tool_search_queries.json`）；删除 `Shared/Tools/MCPProviderWrapper.swift`。
- **修改客户端文件**：`Shared/MCP/{JSONRPC,MCPConfig,MCPServer,MCPManager}.swift`、`Shared/Tools/LocalToolRegistry.swift`、`Shared/ViewModels/{ChatViewModel,ChatViewModel+ClientTools}.swift`、`Shared/Services/{DeviceManager,LocalBackup}.swift`、`Shared/Views/SidebarHomeView.swift`、`xHelperMac/App.swift`、`xHelperMac/xHelperMac-Bridging-Header.h`、`client/xHelper/Package.swift`、`client/xHelper/xHelper.xcodeproj/project.pbxproj`。
- **修改服务端文件**：`server/internal/model/worker_role.go`、`server/internal/tool/{worker_groups,task,worker_role,subagent}.go`、`server/internal/agent/{worker.go,promptbuilder/static.go}`、`server/internal/backup/backup.go` 及对应测试；新增 `worker_mcp_group_test.go` / `agent/worker_mcp_group_test.go` / `model/worker_role_mcp_test.go` / `backup/backup_mcp_test.go` / `agent/client_tools_mcp_test.go`。
- **评审修复要点（第 1–3 轮）**：
  - SIGTERM 忽略进程的 SIGKILL 兜底不再弱引用实例；`FakeMCP` 加 `ignore-term` 模式。
  - stdin 写入改为串行 `writeQueue` + 超时先注册；`stop()` 不等待阻塞写，`F_SETNOSIGPIPE` 防止子进程退出时 SIGPIPE 终止宿主。
  - 子进程环境改为宿主最小白名单（HOME/PATH/LANG/LC_*/TMPDIR 等）+ `config.env`，避免泄露宿主密钥；新增 `env-probe` 测试。
  - `MCPManager` 增加线程安全配置代次（`MCPRevisionTracker`）：`probe`/`didStartServer`/`ensureCatalog`/`callTool` 跨 await 校验代次；`MCPConfigStore.saveCache` 落盘前同步校验 `isCurrent`，过期 schema 不落盘/不覆盖新缓存。
  - `atomicWrite`：临时文件 open 失败抛错、rename 后 fsync 父目录（失败记日志）、权限设置失败记日志；`createDirectories` 失败上抛，`loadCaches`/`cleanOrphanCaches` 读目录失败记录原因。
  - `MCPTrustMirror` 快照带单调序号防乱序覆盖；`MCPSettingsView` 停用服务保存返回「已停用，保存未检测」、面板 2s 轮询自动刷新且错误横幅用 `transientBanner` 保留；`searchTools` 空 query 先校验 `limit`；分页 `contentBudget=max(4,…)` 且至少推进一个完整字符。
- **测试与覆盖率（2026-12-25 实测）**：
  - Swift：`swift test --enable-code-coverage` 全绿；MCP 相关文件合计行覆盖 **2773/3031 = 91.49%**（JSONRPC/Config/MCPRiskPolicy 100%，MetaTools 98.9%，Provider 98.9%，ConfigStore 94.1%，MCPServer 90.7%，Manager 88.3%，LocalToolProvider 85.7%，ToolIndex 79.6% 主要为 SQLite 编译必可用导致的不可达/降级防御分支）。
  - 性能：`swift test -c release -Xswiftc -DDEBUG --filter MCPPerformanceTests` 通过（rebuild < 100ms / search < 20ms 断言）。
  - Go：`go test ./...` 全绿、`go vet ./...` 通过、`cover-diff.py data/coverage.out main` 改动块 **100.00%（9/9）**。
  - Xcode：macOS Debug 与 iOS Simulator `xcodebuild` 全绿；`otool -L` 确认 App 未链接系统 `libsqlite3`，`strings` 含 `3.54.0`。
  - 未验：L3 真机手工清单（§7）与 L4 模型在环（§8）需用户在真机/真实服务执行，见 `test-plan.md` 后续变更。
- **其它**：新增 `.gitleaksignore`（仅屏蔽 vendored `sqlite3.c` 4 条 generic-api-key 误报）与 `.gitignore` `*.profraw`。
