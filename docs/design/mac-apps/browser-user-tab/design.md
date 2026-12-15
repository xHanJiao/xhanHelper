# 浏览器 Agent 用用户自己的标签 + browser 组搜索能力

> 日期：2026-12-15
> 分支：`feat/browser-user-tab`
> 状态：方案定稿（1–4 已确认；5 已收敛为「不新增 web 组、browser 组挂 web」）· 待实现
> 范围：服务端（`server/internal/agent/main_loop_tools.go`、`promptbuilder/static.go`、`worker.go`、相关测试）与 macOS 客户端（`BrowserToolProvider.swift`、`ChatViewModel+ClientTools.swift`、`BrowserActivityCenter.swift`、`Package.swift` + 单测）；CEF 控制层、前端、服务端工具实现不动。
> 关联：`docs/design/mac-apps/browser-main-session.md`、`browser-agent-workspace.md`、`browser-agent-hardening/design.md`、`docs/design/worker-subagent/design.md`、`docs/design/mac-apps/browser-cdp-control/design.md`
> 估算（开工）：8 面 / 1 缝 / 1 次真机往返 / 5 个待拍问题 · ~5–9h
> 估算（定稿）：7 面 / 1 缝（真机确认条与 LLM 路由需真机验收）/ 1 次真机往返 / 0 个待拍决定 · ~3–5h

## 一、要解决什么

用户反馈两件事连在一起：

1. **「我说了用我打开的 tab，agent 还是另开新页」**——浏览器调研总是落到 agent 工作区里新建的标签，用户已经开好、已登录、已过验证码的页用不上。
2. **「agent 用浏览器搜索经常被挡/出验证码」**——浏览器 worker 只能靠打开 Bing / DDG 等结果页来搜，和搜索站风控硬碰。

> 说明：`main` 上 2026-12-14 的 `6ac8f96c merge: 拆除 taint 写门控` 已移除 `client_tool_call` 的 `tainted` 字段与客户端 taint 确认；本方案基于该最新 main 设计，不依赖 taint。保留的边界是**用户标签写确认**（`mandatory` 优先于 fullTrust）。

当前机制上的 5 个卡点：

| # | 卡点 | 位置 |
|---|---|---|
| 1 | 主循环没有 browser 工具：`mainLoopClientWhitelist` 只剩 `fs` 只读三函数 + `shell.run`，不能 `list_tabs`，也无法把用户 tab 交给 worker | `server/internal/agent/main_loop_tools.go`、`promptbuilder/static.go` |
| 2 | browser worker 的 playbook 第一句就是「只操作 owner 为自己的标签」，与工具描述「优先接管 owner=user 的页」矛盾；模型通常听 system/playbook → 另开新页 | `server/internal/agent/worker.go::browserPlaybook` |
| 3 | 归属无法分辨：`list_tabs` 返回 `owner: "subagent:<workerConvID>"`，worker 不知道自己的 convID，分不清自己的标签/别的任务标签；读工具描述写「不传则读当前激活页」，实际 `sessionForAgent` 只落到本 owner 最近 agent 标签 | `BrowserToolProvider.swift::tabInfoList`、`sessionForAgent`、各读工具描述 |
| 4 | 用户标签写授权按 owner（`subagent:<workerConvID>`）缓存：每个新 task 都是新 worker 会话 → 重新弹确认条并卡住 worker（180s 超时视为拒绝）；聊天里说「用我的 tab」不算授权 | `BrowserToolProvider.swift::userTabGrants`、`ChatViewModel+ClientTools.swift` |
| 5 | `browser` 组只有 `browser` + `ui.ask_user`，没有 `web.search/fetch`（在 `content` 组）；browser worker 搜索只能开搜索页 | `server/internal/agent/worker.go::workerGroupSpecs`、`browserPlaybook` |

## 二、关键决策（已拍板）

| # | 决定 |
|---|---|
| 1 | 主循环**函数级**放开：只多一个 `agent_browser_list_tabs`，其余 browser 函数仍不可见、不可执行（复用现有 `mainLoopClientWhitelist` 函数级白名单） |
| 2 | `browserPlaybook` 放开：默认只操作本任务自己的标签；**用户明确要求 / brief 指定了用户 tabId** 时可以用用户的标签（读免费、写/交互首次确认、不关闭用户标签） |
| 3 | 让 worker 知道哪个是哪个：`list_tabs` 每项加相对归属 `ownerKind: "user" / "mine" / "other"`；修正读工具描述；主循环把用户 tabId 写进 `task.known_context` |
| 4 | 用户标签写授权改为按 **(父对话 conversationId, tabId)** 缓存：同对话同一标签页首次确认后，换新 task 不再弹；换对话 / 换标签 / 重启 App 重新确认。首次确认仍 mandatory（全信任也弹），**不把聊天文字当授权** |
| 5 | **不新增 `web` 组**（用户拍板干掉）：保持现有 5 个组；`browser` 组 = `browser`（26 个函数）+ `ui.ask_user` + `web`（search / fetch）；`content` 组保持含 `web` 不动 |

## 三、实现

### 3.1 服务端：主循环函数级可见度

`server/internal/agent/main_loop_tools.go`：

```go
// mainLoopClientWhitelist — 主循环可见的客户端函数：只读 fs + shell + 浏览器标签列表。
// 客户端工具按函数粒度下发，未列出的 browser 写/交互函数与 fs.write/edit 一律不可见。
var mainLoopClientWhitelist = map[string][]string{
	"fs":      {"glob", "grep", "read"},
	"shell":   {"run"},
	"browser": {"agent_browser_list_tabs"},
}
```

- 同一个表已同时管请求体 `client_tools` 过滤（`mainLoopClientTools` → `filterClientToolsByWhitelist`）和执行层拦截（`mainLoopAllowsClientToolFor`），不需要新机制；plan 模式仍走 `planAllowedClientTools`（只放行 fs 只读），不受影响。
- `server/internal/agent/client_tools.go` 的 `filterClientToolsByWhitelist` 已支持按 `server_name → 函数名` 过滤：客户端上报 26 个 browser 函数，主循环请求里只会出现 `browser` 组下的 `agent_browser_list_tabs` 一个函数定义。
- `list_tabs` 结果里 title/url 属于页面可控文本，`tool_provenance.go` 的 `untrustedBrowserContentFuncs` 仍会给它包 untrusted 信封（LLM 上下文/落库用）；taint 门控已拆除，不额外触发确认。

`server/internal/agent/promptbuilder/static.go` 的 `subagentPriorityRule` 补一条主循环规则：

> 用户要求使用其已打开的页面（如「用我打开的 tab 搜」「帮我操作我打开的这个页」）时：先调用 `browser.list_tabs`，取 `ownerKind=user` 的 tabId（或 `activeTabId`），把「用户当前标签页: tabId=…、url=…、title=…」写进 `task` 的 `known_context` 并注明「用户明确要求使用该标签页」，再派 `task(tools=["browser"])`；不要在 brief 里省略 tabId。

`task.known_context` 单条上限 500 字、最多 10 条，放一行足够。

### 3.2 服务端：browserPlaybook 放开 + browser 组挂 web

`server/internal/agent/worker.go`：

- `workerGroupSpecs[workerGroupBrowser]` 增加服务端工具 `web`：

```go
workerGroupBrowser: {
	serverTools:    []string{"web"},
	clientWhitelist: map[string][]string{"browser": nil, "ui": nil},
	requiresClient: true,
	playbook:       browserPlaybook,
},
```

- 不新增组；`workerGroupOrder`、`task.go` 的 5 组校验、`expose_tools` 组枚举保持不变。
- `content` 组仍含 `web`（不改）；`buildWorkerToolset` 的 `serverSet` 已按工具名去重，`mergeToolDefs` 也按工具名合并函数，未来同时启用 content + browser 不会出现两份 `web` 定义（测试钉住）。

`browserPlaybook` 改为：

```go
const browserPlaybook = `## browser
可用：browser / ui.ask_user / web（search / fetch）。
- 默认只操作本任务自己的标签（list_tabs 的 ownerKind=mine），默认 background 打开，读完 close_tab；同一时刻活跃标签不超过 3 个。
- 用户明确要求使用其标签，或 task_brief 指定了用户标签页的 tabId：直接用该 tabId 读取/交互，不要另开新页；读取免费，首次写/交互会弹一次用户授权确认（允许后同一对话内操作该标签页免再确认）；不要关闭用户标签。
- 需要搜索/查资料先用 web.search（需要正文再用 web.fetch），拿到目标 URL 后，只有需要 JS 渲染、登录态或点击交互时才 browser.open；不要默认打开搜索引擎结果页。
- 先规划来源，优先汇总页/官方页；同一域名失败 2 次换源，累计 4 次网络失败停止开页。
- 验证码/登录墙用 ui.ask_user，一次只请求一个动作，message 指明页面与原因；用户跳过就换源，不得重复请求同一动作。
- 记录每个页面的实际结果（成功/超时/403/验证码），不要把计划写成结果。
- 返回 key_facts（事实 — 来源 URL/标题）；失败尝试写进 failed。`
```

### 3.3 客户端：list_tabs 相对归属 + 工具描述对齐

`client/xHelper/xHelper/Shared/Tools/BrowserToolProvider.swift`：

- `agent_browser_list_tabs` 分支把 `context.owner` 传进 `handleListTabs(owner:)`；`tabInfoList(callerOwner:)` 每个 tab 增加：
  - `ownerKind`: `session.owner == nil ? "user" : (session.owner == callerOwner ? "mine" : "other")`
  - 保留现有 `id` / `url` / `title` / `isAgentTab` / `engine` / `owner`（原始 owner 字符串），`activeTabId` 仍表示用户当前激活页。
- 工具描述更新：
  - `agent_browser_list_tabs`：说明 `ownerKind` 三值、`activeTabId`、「用户明确要求操作其页/brief 指定 tabId 时直接使用 `ownerKind=user` 的 tabId；读免费，首次写/交互弹一次授权确认，允许后同一对话内本标签页免再确认」。
  - 6 个读工具（`snapshot` / `read` / `get_text` / `get_value` / `get_url` / `get_title`）的 `tabId` 描述把「不传则读当前激活页」改成真实语义：「agent 调用不传 tabId 时读本任务最近操作的 agent 标签（不会落到用户页）；要读用户打开的页必须显式传 `list_tabs` 返回的 tabId」。
  - `close_tab` 报错文案「只操作标注为你自己的标签」相应改成「只能关闭自己的标签或已授权的用户标签」。
- `sessionForAgent` 的隔离行为本身不改：无 tabId 的读工具仍不会落到用户激活页。

### 3.4 客户端：用户标签写授权改为 (conversationId, tabId)

现状三层判定都用 `owner` 作 key（`Set<String>`）：

1. `ChatViewModel+ClientTools.swift`：`needsUserTabGrant(tool:arguments:owner:)` → 升 L3 + `mandatory` 确认 → 允许后 `grantUserTabOps(owner:)`；
2. `BrowserToolProvider.runExecute` 默认分支执行兜底（`!userTabGrants.contains(owner)`）；
3. `handleCloseTab` 单独的用户标签关闭兜底。

改法：

- 新增一个纯逻辑 key 构造（可镜像进 SwiftPM 单测，如 `Tools/BrowserUserTabGrant.swift`，target `BrowserUserTabGrantCore`）：
  - `key(conversationId:tabId:fallbackOwner:)`：`conversationId` 与 `tabId` 均非空时返回 `"\(conversationId)#\(tabId)"`；缺 `conversationId` 时退回 `"\(fallbackOwner)#\(tabId)"`（兼容极端旧 payload，正常流程不会走）；都缺返回 nil（拒绝授权判定）。
- `BrowserToolProvider`：`userTabGrants` 存上述 key；`grantUserTabOps(conversationId:tabId:fallbackOwner:)`；`needsUserTabGrant(tool:arguments:owner:conversationId:)`；`runExecute` 与 `handleCloseTab` 用 `context.conversationId` / 传入的 `conversationId` 做兜底检查。
- `conversationId` 来源已验证：客户端 `client_tool_call` payload 的 `conversation_id` 走 `clientToolCaller.Call(..., convID, ...)`，worker 传的是 `m.subAgent.TurnConvID = opts.ParentConvID`（父对话 ID），主循环传主对话 ID；`ExecuteContext.conversationId` 已有。`owner`（`subagent:<workerConvID>` / `main:<convID>`）继续用于 agent 标签归属与并发隔离，不参与用户标签授权缓存。
- 文案同步：
  - `ChatViewModel+ClientTools.swift` `securityNote`：「⚠ 作用于你自己的标签页；允许后本对话内操作此标签页不再重复确认。」
  - `BrowserActivityCenter.swift` 确认条说明行同义更新；
  - `BrowserToolProvider` 错误文案「确认条允许后同一任务/会话内可继续」→「确认条允许后同一对话内操作该标签页可继续」。
- 安全边界不变：
  - 首次写/交互仍必须用户点确认；`ToolConfirmPolicy.requirement(mandatory:)` 优先于 fullTrust，全信任下也弹；
  - `userTabWriteTools` 列表不变（click/click_text/fill/type/select/check/uncheck/press/go_back/go_forward/close_tab），读工具仍免费；
  - 聊天文字不作为授权（不判断「用户说过」自动 grant），授权只能来自确认条点击；
  - agent 标签之间的 owner 隔离、配额、TTL、手递手流程、plan 模式硬拦截全部不变；
  - `userTabGrants` 仍是 App 运行期内存态，重启清空；key 含 tabId，旧标签关闭后的残留项随会话数/标签数有界（关闭标签时可顺手清理，非必须）。

### 3.5 客户端：授权判定调用点

`ChatViewModel+ClientTools.swift`：

```swift
let needsUserTabGrant = isBrowser
    && BrowserToolProvider.shared.needsUserTabGrant(
        tool: toolName, arguments: args, owner: owner, conversationId: conversationID)
...
if needsUserTabGrant {
    BrowserToolProvider.shared.grantUserTabOps(
        conversationId: conversationID,
        tabId: args["tabId"] as? String,
        fallbackOwner: owner)
}
```

### 3.6 同步更新的已有文档（实现时同一次改动）

- `docs/design/mac-apps/browser-main-session.md`：主循环重新只有 `list_tabs` 可见（不是整套 browser 回主循环）、worker 路径与 brief 传 tabId；尾部追加「后续变更」。
- `docs/design/mac-apps/browser-agent-workspace.md`：用户标签授权缓存生命周期从 owner 任务级改为 `(conversationId, tabId)` 对话级；`close_tab`/写工具说明；尾部追加「后续变更」。
- `docs/design/worker-subagent/design.md`：browser 组工具表补 `web`（search/fetch）；playbook 允许用户明确要求时操作用户标签；主循环客户端白名单含 `list_tabs`；尾部追加「后续变更」。
- `docs/design/browser-agent-hardening/design.md`：taint 拆除已记；补一句用户标签首次确认仍是保留边界（不变）。
- `AGENTS.md`（release 收口时）：Tool 系统/主循环固定工具说明（主循环客户端白名单含 `browser.list_tabs` 只读）、`browser` worker 组含 `web`、用户标签写授权按对话+标签缓存、browser playbook 允许用户明确要求时操作用户标签。

## 四、测试与验收

### 4.1 自动可判（服务端 Go 单测，`make ci`）

- `mainLoopClientWhitelist["browser"]` 只有 `agent_browser_list_tabs`；`mainLoopClientTools` 对含 26 个 browser 函数的客户端工具集只返回 `list_tabs` 一个函数定义；`mainLoopAllowsClientTool("browser", "agent_browser_list_tabs")` 为 true，`click` / `fill` / `open` 为 false，plan 模式仍拦 `list_tabs`。
- `buildWorkerToolset([]string{"browser"}, client, registry)`：服务端 defs 含 `web`（search/fetch）、客户端 defs 含 `browser`（26 函数）+ `ui`（ask_user）；`content` 组仍含 `web`；`["content","browser"]` 同时启用时 `web` 工具定义只出现一份（`mergeToolDefs` 去重）；`expose_tools` 组枚举仍是 5 组。
- `buildWorkerSystemPrompt([]string{"browser"})` 含新 playbook 关键约束（`web.search`、用户明确要求/brief tabId 可用用户标签、不关闭用户标签）。
- 既有 `task.go` 校验测试保持 5 组不变。

### 4.2 客户端纯逻辑单测（`swift test`）

- 新增 `BrowserUserTabGrantCore` target + 测试：
  - key 由 `(conversationId, tabId)` 决定：同对话同 tab 相同；同对话不同 tab 不同；不同对话同 tab 不同；
  - `conversationId` 缺失时退回 `fallbackOwner#tabId`；都缺失返回 nil（不授权）；
  - 旧 owner key（`subagent:xxx`）不会再误命中新 key。

### 4.3 真机人工验收（需要你 ⌘B 编译）

1. **默认不回归**：普通浏览器调研（用户没提自己的 tab）仍全部在 agent 工作区后台标签进行，不抢前台、不碰用户标签。
2. **用用户 tab**：用户先打开已登录页 → 聊天「用我打开的 XX 页……」→ 日志可见主循环先调 `browser.list_tabs` 拿到 `ownerKind=user` 的 tabId → 派 `task(tools=["browser"])`，brief 的 `known_context` 带 tabId → worker 直接 `snapshot/read(tabId)` 成功、不新开页；首次 `click/fill` 弹确认条（说明「本对话内此标签页不再重复确认」），允许后：
   - 同一对话再派新 task 操作同一标签 → 不再弹确认；
   - 换新对话，或操作另一个用户标签 → 重新弹；
   - 重启 App 后重新弹。
3. **授权安全**：开启完全信任后，用户标签首次写仍弹确认（`mandatory`）；拒绝后该工具返回明确错误；未授权时 agent 不能改/关用户标签；读用户标签仍免费；agent 自己的标签操作不需要用户标签授权。
4. **browser 组搜索**：让 browser worker 搜索 → 工具调用应先 `web.search`（必要时 `web.fetch`），不再默认打开 Bing/DDG 搜索结果页；需要 JS/交互才 `browser.open`；验证码/登录墙的 `ui.ask_user` 手递手不变。
5. **归属标注**：`list_tabs` 返回的 `ownerKind` 正确：user 标签 = user、本任务标签 = mine、其它并发任务标签 = other；`activeTabId` 仍为用户当前激活页。
6. **旁路不回归**：主循环工具定义只多 `list_tabs` 一个函数（token 增量可接受）；plan 模式仍看不到 browser；`cef-regression.sh` 不受影响（本方案不动 CEF 控制层）。

### 4.4 既有门禁

- `make ci`（Go build / vet / 覆盖率 ≥ COVER_MIN，新逻辑带测试）；
- `swift test`（新增 grant key 测试 + 既有 target 全绿）；
- `make ci-frontend`（前端无改动仍跑，pre-push 硬门）；
- `swiftc -typecheck` 只算本地自检（漏 `import Combine` / `@main` 入口盲区，最终需真机 ⌘B）；
- UI 测试：本方案不改 UI 布局（仅确认条/工具描述文案），按 AGENTS.md 在场不跑 UI 套件、交付手工清单并标「UI 未验（你在场）」；
- 提交前 `gitleaks git --pre-commit`。

## 五、风险与不做

**风险**

- **授权粒度变宽**：同对话同用户标签首次确认后，后续新 worker 任务不再弹；不同标签/对话/重启仍需确认。taint 门控已拆除后没有第二层「网页内容」确认，安全依赖：system prompt 不可信内容规则 + 首次 mandatory 确认 + 服务端 plan/写拦截 + 客户端执行兜底。这是用户拍板的权衡。
- **LLM 遵循度**：是否真的先调 `list_tabs`、把 tabId 写进 brief、worker 是否按 playbook 用用户 tab / 先 `web.search`，只能真机看日志验收；不达预期时先查主循环是否调了 `list_tabs`、brief 是否带 tabId，再调提示词。
- **token 小增**：主循环多 `list_tabs` 一个函数 schema；browser worker 多 `web`（2 个函数）定义；`browser` 组仍 `requiresClient=true`（只做纯联网调研仍应走 `content` 组，不依赖客户端）。
- **`list_tabs` 含页面可控文本**：主循环结果会带 untrusted 信封（既有 provenance 逻辑），只增提示文本不改权限。
- **旧兼容**：client_tool_call 的 `conversation_id` 已存在；极端缺字段时 grant key 退回 `owner#tabId`，行为同旧版（每任务一次确认）。

**不做（本轮之外）**

- 不新增 `web` 工具组，不改现有 5 组划分（`browser` 直接挂 `web`，`content` 保持含 `web`）；
- 不把聊天文字当作授权，不做「用户说过了就免确认」；
- 不给主循环其它 browser 函数（只放 `list_tabs`）；
- 不改 `sessionForAgent` 无 tabId 的隔离语义、不改 agent 标签 owner 隔离/配额/TTL/手递手；
- 不改 CEF 控制通道（属于第一问题方案 `docs/design/mac-apps/browser-cdp-control/design.md`）；
- 不做更深指纹伪装/反爬（验证码风控另算）。

## 六、待拍决定

无（1–4 已同意；5 已拍板：干掉 web 组、browser 组挂 web）。

## 七、AGENTS.md 影响（实现完成后回填）

- 「Tool 系统」段：主循环客户端白名单增加只读 `browser.list_tabs`（主循环可见/可执行）；`browser` worker 工具组补 `web.search` / `web.fetch`（服务端工具，组仍为 5 个）；用户标签写授权按 `(conversationId, tabId)` 对话级缓存、首次 mandatory 确认；`browserPlaybook` 允许用户明确要求时操作用户标签。
- 如验收/测试入口有新增（`BrowserUserTabGrantCore` target），补对应测试说明。
