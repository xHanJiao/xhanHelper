# 右栏服务端详情 tab 激活回源（文档 / 灵阅）

- 日期：2027-01-02
- 范围：macOS 右栏详情 tab（`DocumentTabView` / `ArtifactDetailView`）；服务端 / API 零改动
- 状态：已实现（2027-01-02）
- 关联 bug：`docs/bugs/107-macos-detail-tab-stale-after-switch.md`

## 1. 问题与根因

**现象**：右栏打开一篇文档（tab A）→ 切到别的 tab（或聊天里 agent 改了这篇）→ 再切回文档 tab A，正文仍是打开时的旧内容，必须关掉 tab 重开。

**根因**（统一 tab 重构 `5bae4d26` 留下的缺口）：

1. `DocumentTabView` 把打开时的 `Document` 快照存在自己的 `@State document`（`Shared/Views/DocumentTabView.swift:12-17`）。
2. 切走时 `syncActivation(false)` 把共享的 `viewModel.openDocument` 清成 nil（同文件 `:49`）。
3. 轮末刷新挂在 `DocumentFullView` 上（`Shared/Views/DocumentListView.swift:541`），调 `DocumentViewModel.reloadOpenDocument()`；后者只看 `openDocument?.id`，为 nil 直接 return（`Shared/ViewModels/DocumentViewModel.swift:348-349`）。
4. 切回来时 `syncActivation(true)` 只是把**本地旧快照**写回 `openDocument`（`DocumentTabView.swift:46`），没有任何网络请求；`.onChange(of: viewModel.openDocument)` 只做同 id 覆盖（`:38-41`）。

**为什么内容治理漏了**：

- 面板级治理管的是**列表**（30s TTL + stale pill + 轮末 `invalidateCache`），不管详情正文。
- 详情正文刷新是划线批注 D19（轮末 / 回前台 / 划线发现过旧），绑在旧单 `openDocument` 模型上；统一 tab 后一篇文档一个详情视图，非激活时 `openDocument == nil`，通知到达空转，再激活又只写回旧快照。

**灵阅同类缺口**（较轻）：

- `ChatViewModel` 在 `html` 工具 `create/patch` 的 `tool_result` 时调 `ArtifactOpenCoordinator.reloadIfOpen(id:title:)`（`Shared/ViewModels/ChatViewModel.swift:2423/2445`），不管 tab 是否激活都会重拉并替换 `tab.content`，正常聊天改版能即时更新。
- 但 `ArtifactOpenCoordinator.open()` 对已存在 tab 直接切过去、不拉取（`Shared/Services/ArtifactOpenCoordinator.swift:108-112`）；SSE 漏事件、App 后台、跨端改动、从列表/首页点开旧 tab 时，切回仍是旧页面。

### 现有机制盘点（决定范围）

| 右栏类型 | 现有机制 | 本次处理 |
|---|---|---|
| 文档详情 | 仅在激活态经 `openDocument` 走三条 reload | **接入激活回源** |
| 灵阅详情 | `tool_result` 事件驱动 `reloadIfOpen`；无激活回源 | **接入激活回源**，保留即时重拉 |
| 列表面板 | 30s TTL + 「有更新 · 刷新」pill + 轮末 `invalidateCache` | 不动 |
| 书阅读 | 本地 EPUB，无聊天写路径（freshness policy `.ignore`） | 不接 |
| 网页 tab | 页面状态归浏览器会话，切回不重载才符合浏览器语义 | 不接 |
| 首页 | 右栏开着且加载过，轮末强制 refresh；否则 invalidate | 不动 |

## 2. 设计

不建刷新总线/协议体系；只立一条约定：**服务端详情 tab 可见/激活（含首次挂载）时按自己的 id 回源一次**。拆成一个小共享触发 + 两个 feature 各自的回源实现。

### 2.1 共享触发：`onTabActivated` + 统一“可见”判定

**`RightSidebarManager` 增加统一可见判定**（分屏语义与单栏一致）：

- 纯逻辑 `RightSidebarDisplay.isDisplayed(tabID:isSplit:activeTabID:leftDisplayID:rightDisplayID:)`（放进 `RightSidebarRefreshCore`，可单测）：
  - 单栏：`activeTabID == tabID`；
  - 分屏：`leftDisplayID == tabID || rightDisplayID == tabID`。
- `RightSidebarManager.isTabDisplayed(_ id:)` 委托该纯函数（读现有 `activeTabId / splitTabIds / leftDisplayTabId / rightDisplayTabId`）。
- `DocumentTabView.syncActivation` 改用同一判定（原来只看 `activeTabId`，分屏左窗格可见文档会被当成失活清掉 `openDocument`、漏轮末刷新）。

**新增 `Shared/Views/RightSidebarTabActivation.swift`**：

- `View` 扩展 `onTabActivated(manager: RightSidebarManager, tabID: String, perform action: @escaping () -> Void)`。
- 内部 ViewModifier 持 `@ObservedObject var manager`，用 `.onChange(of: manager.isTabDisplayed(tabID), initial: true) { _, visible in if visible { action() } }`，只在从不可见变可见（含首次挂载已可见）时触发一次。
- 覆盖：保活在层级里的详情 tab 切换回 → 可见性变化触发；被摘掉后重新挂载 → `initial: true` 触发；分屏任一侧可见都算。
- 只负责「何时触发」，不负责请求去重 / 节流 / 错误处理（各 feature 自己的 loader 管）。
- 不接书、网页、列表面板。

### 2.2 文档激活回源

**`DocumentViewModel`：**

- 新增 `refreshDocument(id:) async -> DocumentRefreshOutcome`（**只做请求与 token 判定，不直接 toast、不改 `openDocument`**）：
  - 每次调用先经 `DocumentRefreshGate.begin(id:)` 取单调递增 token（按 id 记最新 token）；请求结束后交纯逻辑 `gate.resolve(token:rawOutcome:)` 裁决（**纯逻辑 verdict 不携带 `Document` 等 APIClient 类型**，只返回 `.updated/.deleted/.failed/.superseded` 枚举标识）：
    - `.updated`：GET `getDocument(id:)` 成功；
    - `.deleted`：404；
    - `.failed`：其它错误（记日志）；
    - `.superseded`：token 不是该 id 最新（旧响应 / 被更晚请求顶掉），不落地、不提示。
  - VM 在拿到 verdict 后于 VM 层装配返回给调用方的 `DocumentRefreshOutcome`：`.updated(Document)`（附带 fetch 到的文档）、`.deleted`、`.failed(message: String)`（message = `error.localizedDescription`，供调用方拼「刷新失败：…」）、`.superseded`。`DocumentRefreshGate` / `DocumentRefreshVerdict` 不依赖 `Document` / APIClient，可单文件挂 SwiftPM target。
- 提示由**调用方**在通过守卫/可见性检查后，统一走 `DocumentViewModel.presentRefreshNotice(id:kind:message:)`：内部 `DocumentNoticeGate` 保证同 id 同 kind 只 toast 一次（`.deleted` →「文档不存在或已删除」；`.failed` →用 message 拼「刷新失败：…」），成功 `.updated` 后调 `DocumentViewModel.clearRefreshNotice(id:)` 重置。被守卫丢弃的旧响应、或已切走/不可见的 tab 不调用，因此不会误弹；反复切走切回也只弹一次。
- **取消全局 `isDetailLoading` 单飞闸门**（已确认只在本文件使用，删除无外部消费者）：它会让 A 在飞时 B 的刷新被吞、激活回源被吞。改为允许多个请求并发，靠 token「最后发起的响应胜出」防乱序；同一时刻多触发允许发多次 GET（见下一条收窄来源），不引入共享去重，代价可接受。
- **收窄保活视图的重复触发**：`DocumentListView.swift:533-543` 的三个触发（`chatTurnEnded` / `didBecomeActive` / `staleContentTick`）挂在每个挂载中的 `DocumentFullView` 上，`recentTabIds` 最多保活 3 个文档详情（opacity 0 仍在层级里）。取消全局单飞后，一次轮末本会对同一个 `openDocument.id` 发最多 3 次全量 GET。现在这三个触发调 `reloadOpenDocument()` 前先加 `viewModel.openDocument?.id == document.id` 守卫（只有当前权威文档的那个视图发，保活的其它文档视图跳过）；`DocumentTabView` 的激活回源仍按各自 id 独立。这样单视图同刻多通知（三条触发同时到达）最多 3 个 GET，加上可能的激活回源 1 个，同刻最多 4 个并发请求，由 token 裁决（后发起者胜出）。
- `reloadOpenDocument()` 改用它：发起时记下 `id`；返回后按 `DocumentReloadGuard.shouldApply(requestedID: id, currentID: openDocument?.id)`：
  - `.updated(fresh)`：允许则 `openDocument = fresh` 并无条件 `clearRefreshNotice(id)`；
  - `.deleted`：允许则 `presentRefreshNotice(id: .deleted, message: "")` + `openDocument = nil`（不再 `await load()`，列表靠既有 30s TTL / stale pill 刷新）；不允许则丢弃（不提示、不误清）；
  - `.failed(message)`：允许则 `presentRefreshNotice(id: .failed, message: message)`；不允许丢弃；`.superseded` 一律忽略。
- 纯逻辑 `DocumentReloadGuard.shouldApply(requestedID:currentID:)`：`currentID == requestedID` 才允许写回（防切到另一篇后旧响应误写 / 旧 404 误清）。
- **已知取舍**：同 id 更晚发起的请求 R2 若失败，会顶掉尚未返回的 R1 成功结果（R1 变 `.superseded`），内容停在更旧快照，等下一次激活/通知触发自愈；不实现“最新失败回退接受上一成功”。L1 用用例钉住该选择。

**`DocumentTabView`：**

- 接入 `.onTabActivated(manager: manager, tabID: tabID) { Task { await revalidate() } }`。
- `revalidate()`：按自己 `document.id` 调 `refreshDocument(id:)`：
  - `.updated(fresh)`：**无论本 tab 当前是否可见**，一律更新本地 `document = fresh` 并 `clearRefreshNotice(id)`（成功刷新必须清掉旧失败提示记录，不能因在飞期间切走而保留）；**若返回时本 tab 可见（`manager.isTabDisplayed(tabID)`）**，无条件写回 `viewModel.openDocument = fresh` 并 `DocumentSelectionCoordinator.shared.select(fresh)`（不再要求 `openDocument?.id == fresh.id`：修复 `reloadOpenDocument` 404 后 `openDocument = nil`、tab 保留，再切回时永久失去轮末刷新的问题；分屏右窗格只允许 web tab，同一时刻不会有两个非 web 详情 tab 同时可见，因此无需 id 冲突保护）。
  - `.deleted`：保留本地旧快照；仅当返回时本 tab 可见时调 `presentRefreshNotice(id: .deleted, message: "")`，并统一清掉 `viewModel.openDocument`（若其 id 是本篇，避免删除后轮末继续无意义重试；与 `reloadOpenDocument` 的 404 口径一致：提示一次 + 清 openDocument + 不自动关 tab + 不再 `load()` 列表）；不可见时不提示、不消费提示记录、不动 `openDocument`，等下次切回再提示。
  - `.failed(message)`：保留本地旧快照；仅当返回时本 tab 可见时调 `presentRefreshNotice(id: .failed, message:)`（不可见不提示/不消费）；`.superseded` 忽略。
  - 404 两条入口（激活回源与轮末 `reloadOpenDocument`）统一为上述口径，避免同一 404 因谁后发起而表现不同（列表重不重拉、顶栏组掉不掉一致）。
- 现有 `.onChange(of: viewModel.openDocument)`：同 id 更新本地 `document`，并在本 tab 可见时同步 `DocumentSelectionCoordinator.shared.select(new)`（修复 `reloadOpenDocument` 路径下顶栏按钮拿旧快照）。
- **修掉“左侧换篇列表点行写 `openDocument = doc`”的不变量破坏**：`DocumentFullView` 左侧 `documentNavRow` 现在写 `viewModel.openDocument = doc`（`DocumentListView.swift:942`，统一 tab 前的单栏语义），在文档 tab 里点另一篇会把 `openDocument` 改成 B 而可见 tab 仍是 A，导致本方案的 `openDocument?.id == document.id` 守卫静默跳过 A、`syncActivation` 也清不掉残留。给 `DocumentFullView` 加可选 `onSelectDocument: ((Document) -> Void)? = nil`：`DocumentTabView` 传入 `{ rightSidebar.openDocumentTab($0) }`（点行 = 打开/激活对应文档 tab，符合统一 tab 语义）；`documentNavRow` 有回调时走回调，nil（旧单栏内嵌路径）保持 `viewModel.openDocument = doc` 不变。
- `syncActivation` 的观察键也改为 `manager.isTabDisplayed(tabID)`：`.onChange(of: manager.isTabDisplayed(tabID), initial: true) { _, visible in syncActivation(visible) }`（与 `onTabActivated` 同源；不能只改内部判断而仍观察 `activeTabId`，否则分屏退出 `clearSplit()` 只清 `splitTabIds/rightActiveTabId`、`activeTabId` 仍指向右窗格 web tab 时，文档从“左窗格可见”变“不可见”不会触发失活，`openDocument/selectedDocument` 残留、隐藏文档继续被轮末刷新）。
- **分屏口径（有意保留现状）**：`DocumentSelectionCoordinator.isDocumentDetailVisible` 仍按焦点 `rs.activeTab?.kind == .document` 判顶栏文档组显隐；分屏左窗格可见文档、焦点在右窗格 web tab 时，`openDocument` / `selectedDocument` 被保留用于续刷，但顶栏文档组不显示（避免与浏览器组冲突）。本次不改该判定。
- 保留现有三条刷新触发（轮末 `chatTurnEnded`、`didBecomeActive`、划线 `staleContentTick`）不变。
- 不顺手改：agent 改标题时 tab 条标题同步仍滞后（已知残留，另开）。

**纯逻辑**（`Shared/Views/RightSidebarRefreshCore.swift`）：

- `DocumentRefreshGate`：`begin(id:) -> Token`（`seq` 单调递增 + id）、`isLatest(token) -> Bool`（按 id 比较最新 seq）、`resolve(token:rawOutcome:) -> DocumentRefreshVerdict`（**不带载荷**：`.updated/.deleted/.failed/.superseded`；token 非最新一律 `.superseded`，否则按 rawOutcome 映射；rawOutcome 只用纯枚举 `.success/.notFound/.failure`，不引入 `Document` / APIClient 依赖）。
- `DocumentReloadGuard.shouldApply(requestedID:currentID:)`。
- `DocumentNoticeGate`：`shouldNotify(id:kind:) -> Bool`（同 id 同 kind 只返回一次 true）、`clear(id:)`（`.updated` 时重置）。
- 抽出来不带 SwiftUI 依赖，挂 SwiftPM target 给 `swift test` 覆盖（同 `DocumentStaleGate` 的模式）。

### 2.3 灵阅激活回源

**`ArtifactOpenCoordinator` 统一 per-id 装载入口**（首次打开 / 事件重拉 / 激活回源共用）：

- 私有状态：`ReloadCoalescer<String>`（每 id 当前 run 的**代际 token** + pending）、`ReloadTitleStore<String>`（仅打开 / 事件 `set` 标题，激活回源不写；每轮 `take` 消费）、`lastSpecIdentityByID: [String: String]`（`show()` 成功时记 `spec.viewIdentity`，供只读测试探针读取；`cancelReload(id)` 必清）。
- **入口决定首轮 mode**（不是按 round 推）：
  - `open()` 新开 tab → 本 run 首轮 `.initial`，之后续跑轮 `.reload`；
  - `reloadIfOpen(id:title:)`（`ChatViewModel` 事件入口）→ 首轮及续跑轮**恒 `.reload`**（已开着 tab，不能因缓存被清/非 404 失败关 tab）；
  - `revalidateIfOpen(id:)`（`ArtifactDetailView` 激活入口）→ 恒 `.reload`。
- `open()` 新开 tab（macOS）：
  - 同步登记 reload：`request(id, rerunIfBusy: true)` 返回本 run 的 `token` + `titles.set(id, title)`，再 `Task` 跑循环；同一同步段内 `openTab` 先触发 SwiftUI 首次挂载激活回源，后到的 `revalidateIfOpen` 看到「已在飞」且 `rerunIfBusy: false` 被吸收，**不会双重拉取**；
  - `openTab` 传 `onClose` 调 `cancelReload(id:)`（`coalescer.cancel(id)` 使旧 token 失效 + `titles.clear(id)` + **必清 `lastSpecIdentityByID[id]`**），关 tab 后同 id 立刻重开不会被旧在飞吸收；**旧 loop 仍可能在 `await` 里，但它的 token 已失效**，返回后会先校验 token 再行动（见循环），不会碰新 run 的 coalescer 状态、也不会用旧响应 `show()` 覆盖新 tab / 写缓存；
  - 首轮 `mode = .initial`，之后所有续跑轮 `mode = .reload`。
- `open()` 已存在 tab 分支保持「直接切过去不重建」；切到前台由激活回源负责；已处于激活态再点同一卡片不额外重拉（与现状一致，非目标）。
- `reloadIfOpen(id:title:)`（`ChatViewModel` 事件入口）：`rerunIfBusy: true`，`titles.set(id, title)`（事件里带最新标题）。
- 新增 `revalidateIfOpen(id:)`（`ArtifactDetailView` 激活入口）：
  - tab 不存在直接 no-op；
  - `rerunIfBusy: false`（在飞就吸收，不排队重跑），**不写 `titles` / 不改标题**，用当前 tab 标题构造内容；失败保留当前 spec。
- 每 id 的循环（由 `ReloadCoalescer` 的 run token 驱动；token 用于隔离「关 tab 后旧 loop 返回」与「取消后立刻重开的新 loop」）；`fetch` 只做网络与只读缓存，**所有副作用（写缓存 / show / 关 tab / toast / cancel）都放在 post-await token 守卫之后**：

  ```text
  request(id, rerunIfBusy:, firstMode) -> token?   // 未在飞：生成新 run token 并返回；在飞：按 rerunIfBusy 决定是否记 pending，返回 nil
  round = 0
  loop:
    guard coalescer.isActive(token) else: break              // 已取消 / 被新 run 顶替：不碰状态直接退出
    guard tab 仍存在 else:
      coalescer.cancel(token); titles.clear(id); break       // 仍 active 但 tab 没了：release run，避免永久占着 in-flight
    mode = (round == 0) ? firstMode : .reload   // open=.initial；事件/激活 firstMode=.reload；续跑恒 .reload
    explicitTitle = titles.take(id)             // 纯逻辑 ReloadTitleStore：取走并清掉本 id 待用标题；nil = 激活回源，不改标题
    displayTitle = explicitTitle ?? tab.title
    raw = await fetch(id, cached: readCache(id), mode)      // 只网络 + 只读缓存，不写盘、不 show、不关 tab、不 toast
    guard coalescer.isActive(token) else: break              // 被 cancel / 新 run 顶替：丢弃响应，不写缓存、不 show、不 cancel、不 finish、不 toast
    guard tab 仍存在 else:
      coalescer.cancel(token); titles.clear(id); break       // 仍 active 但 tab 在飞期间关了：丢弃响应 + release run
    terminal = false
    switch raw:
      case .notModified(let cached, let meta):
        storeOrTouchCache(id, cached, meta)                 // 守卫后才写盘
        applyShow(buildSpec(cached.html, meta), explicitTitle)
      case .success(let html, let meta):
        storeCache(id, html, meta)                          // 守卫后才写盘；失败只记日志
        applyShow(buildSpec(html, meta), explicitTitle)
      case .deleted:
        coalescer.cancel(token); titles.clear(id); clearCache(id); closeTab(id); toast("该页面已被删除")
        terminal = true
      case .failed:
        if mode == .initial && cached == nil:
          coalescer.cancel(token); titles.clear(id); closeTab(id); toast("无法打开页面：…")
          terminal = true
        else:
          logOnly()                                         // 保留当前 spec / 缓存页面，不 show、不改标题、不关 tab、不 toast
          // 注意：不 break，继续走下面的 finish(token) 释放 run / 消费 pending
    if terminal: break
    if coalescer.finish(token):
      round += 1; continue                     // 有 pending 时同一 run 补跑一轮（explicitTitle 可能被事件刷新，mode 恒 .reload）
    else:
      break                                    // 无 pending：finish 已清 active，run 正常结束
  ```

  **invariant**：循环只允许两条出口——`coalescer.finish(token)`（成功/失败非终止，正常结束或续跑）或 `coalescer.cancel(token)`（deleted / 首次无缓存失败 / tab 消失，顺带清 active+pending）。除 `isActive(token) == false`（已由别人 cancel/顶替，绝不碰状态）之外，任何 `break` 都必须先释放当前 token 的 active/pending，不得让 `active[id]` 停在无 loop 运行的状态（否则同 id 之后所有 reload 都被“已在飞”吸收）。`.failed` 的非终止分支也落到 `finish(token)`，不是裸 break。

- `ReloadCoalescer<ID>` 纯逻辑（token 化；epoch 独立计数、永不重置）：
  - 内部维护独立单调递增的 `epochCounter`（每 id 发新 run 时取新值）与 `active: [ID: Int]`；**`request` 递增计数，`cancel` 只清 `active` / `pending`、不回拨也不清计数**，保证 cancel 后立刻重开的新 run 拿到严格更大的 epoch，旧 token `isActive == false`；
  - `request(id, rerunIfBusy:, firstMode) -> Token?`：无在飞则取新 epoch、记为 active 并返回 token；在飞时按 `rerunIfBusy` 决定是否加 pending，返回 nil；
  - `isActive(token) -> Bool`：`active[id] == token.epoch`；
  - `finish(token) -> Bool`：token 不匹配（已 cancel / 被新 run 顶替）直接返回 false 且不改状态；匹配时有 pending 则消费并返回 true（同一 run 续跑），否则清 active 返回 false；
  - `cancel(id)` / `cancel(token)`：`cancel(id)` 清 active + pending 使旧 token 失效（不清 epochCounter）；`cancel(token)` 仅当 token 仍 active 时清并返回是否生效（loop 内 404 / tab 消失用，防止旧 loop 误删新 run 状态）；
  - 循环每轮 `await` 前后都校验 `isActive(token)` 与 tab 存在。
- `ReloadTitleStore<ID>` 纯逻辑：`set(id, title)`（打开/事件）、`take(id) -> String?`（取走并清除，供每轮消费）、`clear(id)`（取消/终止）。激活回源不调用 `set`，因此不会让下一轮误 `updateTabTitle`。
- `fetch` 只做网络/缓存读取与错误分类（不写缓存、不 show、不关 tab、不 toast）：`.notModified(cached, meta)` / `.success(html, meta)` / `.deleted`（404）/ `.failed`（其他错误）。**保留现有兜底**：若收到 304 但此刻本地 `cached == nil`（请求期间缓存刚被清/淘汰），`fetch` 内用无 etag 再完整拉一次并返回 `.success`（不把 nil 直接解包）。缓存 `store` / `touch` / `remove` 全部在守卫后的循环体执行；`.failed` 的失败语义按上表 `mode` 区分：`.initial` 且无缓存才关骨架 + toast；`.reload` 与事件重拉/激活回源/续跑恒保留当前 spec、只记日志，并继续走 `finish(token)` 释放/续跑。`.deleted` 无论 mode 都取消 run、清缓存、关 tab、toast 一次，且 `cancel(token)` 后无续跑。
- `show(...)`：内容替换沿用 `updateTabContent`；`updateTabTitle` 只在 `explicitTitle != nil`（打开/事件重拉）时调用 `updateTabTitle(displayTitle)`；`explicitTitle == nil`（激活回源）不调、`displayTitle` 用当前 tab 标题构造内容；记录 `lastSpecIdentityByID[id] = spec.viewIdentity`。
- **iOS 分支**：`open()` / `fetch()` / `reloadIfOpen()` 与 macOS 共用文件；iOS 无右栏 tab，保留现有 `presented` sheet 语义——`open()` 缓存命中先弹 sheet（无缓存不设 `presented`、无骨架，等拉取后展示），`reloadIfOpen` 仅当 `presented?.id == id` 时直接重拉一次；不进 macOS 的 per-id 循环，不新增 coalescer/回源/探针行为。本次 iOS 行为不变，仅做 L2 编译自检。
- 304 路径与 200 路径一样在守卫后 `show`，`spec.viewIdentity` 未变时视图层不重建（`HTMLArtifactView.swift:191`），内容未改不闪；文档侧 `DocumentReaderView` 的 `signature`（不含 `updated_at`）相同也不重载（`DocumentReaderView.swift:499-523`），滚动位置保留。
- 404 / 网络失败口径见上；`open()` 首次加载与激活回源共用上述状态与循环。

**`ArtifactDetailView`：**

- 增加 `RightSidebarManager` 注入（`ArtifactOpenCoordinator.tabContent` 已有 `rightSidebar`，传进来；调用点同步更新）。
- 接入 `.onTabActivated(manager: manager, tabID: RightSidebarManager.artifactTabPrefix + id) { ArtifactOpenCoordinator.shared.revalidateIfOpen(id: id) }`。
- 左侧换篇栏 `onSelectCurrent` 仍走 `open`（不额外重拉）。
- **只读测试探针**：`XHTestBridge` 新增 `artifact_identity` 命令（入 `commandNames` 白名单，需同步 `test_browser_bridge.py` 的 `caps["commands"]` 精确集合断言）：入参 `artifact_id`，返回 coordinator 的 `lastSpecIdentityByID[id]`（tab 不存在 / 无记录返回 404）；数据源只由 `show()` 成功时写入，不读 `AnyView`。

### 2.4 错误与竞态口径

| 场景 | 文档 | 灵阅 |
|---|---|---|
| 请求在飞又切到别的 id | `DocumentReloadGuard` 阻止写 `openDocument`；本 tab 本地可按 token 接受（同 id latest） | coalescer 按 id 独立，互不阻塞 |
| 同 id 并发（激活 + 轮末 + 回前台等） | `DocumentRefreshGate` 后发起者胜出，旧响应 `.superseded` 丢弃 | `ReloadCoalescer` 合并：激活吸收、事件 pending 补跑一轮 |
| 最新请求失败、较早成功被顶掉 | 接受该取舍：保留旧快照，下一次激活/通知自愈（L1 钉住） | 不存在（合并时只有一轮） |
| 404 | 同一 id 只 toast 一次，保留旧快照（不自动关 tab） | 清缓存 + 关 tab + toast 一次（`cancel` 后不再补跑） |
| 非 404 失败 | 同一 id 只 toast 一次，保留旧快照；仅在可见/通过守卫时提示 | 已开 tab 保留当前 spec，只记日志不关 tab；仅 `.initial` 无缓存关骨架 |
| 首次打开 | 列表/卡片快照实际已带正文（列表接口返回完整 `Document`），首次挂载激活回源仍会多拉一次全量 GET（已知冗余，换一致性；L3 首次打开步骤不用于证明回源） | `open()` 初始 load 登记在飞，首次激活被吸收，不双拉 |
| 视图摘掉后重挂（最近 tab 被淘汰） | `onTabActivated(initial: true)` 触发回源 | 同左 |
| 分屏左窗格文档可见、焦点在右窗格 web tab | `openDocument` / `selectedDocument` 保留用于续刷；顶栏文档组按焦点不显示（有意保留现状） | 灵阅只能在左窗格，同规则 |

### 2.5 非目标

- 不改服务端 / API / 模型 / ETag 算法。
- 不改列表 TTL / stale pill / 首页刷新。
- 不接书阅读、网页 tab。
- 不处理 tab 条标题同步滞后（文档、灵阅一致：激活回源不改标题；灵阅标题仅由打开/事件重拉带最新 title 更新）。
- 不新增「404 自动关文档 tab」（沿用现有提示口径；`right-sidebar-unified-tabs` 已知遗留照旧）。
- 不改分屏下顶栏文档按钮组的显隐口径（`DocumentSelectionCoordinator.isDocumentDetailVisible` 继续只看焦点 `activeTabId`）。
- 不改 iOS 灵阅 sheet 行为（只做编译自检）。

## 3. 影响文件

- 新增：`client/xHelper/xHelper/Shared/Views/RightSidebarTabActivation.swift`（共享 modifier）
- 新增：`client/xHelper/xHelper/Shared/Views/RightSidebarRefreshCore.swift`（纯逻辑：`RightSidebarDisplay` / `DocumentRefreshGate`（含 `resolve`，不带 Document 载荷）/ `DocumentReloadGuard` / `DocumentNoticeGate` / `ReloadCoalescer`（token/epoch）/ 灵阅入口首轮与续跑 mode 规则）
- 新增：`client/xHelper/Tests/RightSidebarRefreshCoreTests/`（单测）
- 修改：`client/xHelper/Package.swift`（`RightSidebarRefreshCore` target + 测试 target）
- 修改：`client/xHelper/xHelper/Shared/Views/RightSidebarManager.swift`（`isTabDisplayed` 委托纯逻辑）
- 修改：`client/xHelper/xHelper/Shared/ViewModels/DocumentViewModel.swift`
- 修改：`client/xHelper/xHelper/Shared/Views/DocumentTabView.swift`
- 修改：`client/xHelper/xHelper/Shared/Views/DocumentListView.swift`（`DocumentFullView` 三个 macOS 刷新触发前加 `viewModel.openDocument?.id == document.id` 守卫；新增可选 `onSelectDocument`，`documentNavRow` 有回调时走回调）
- 修改：`client/xHelper/xHelper/Shared/Views/ArtifactDetailView.swift`
- 修改：`client/xHelper/xHelper/Shared/Services/ArtifactOpenCoordinator.swift`（macOS 侧新入口/循环/探针记录；iOS `presented` 分支行为不变）
- 修改：`client/xHelper/xHelper/Shared/Services/XHTestBridge.swift`（只读测试探针 `artifact_identity`，数据源 `lastSpecIdentityByID`；同步文件顶部命令清单注释）
- 修改：`client/xHelper/scripts/uitest/tests/xhan_helper/test_browser_bridge.py`（`caps["commands"]` 精确集合断言同步加 `artifact_identity`）
- 修改/新增：`client/xHelper/scripts/uitest/tests/xhan_helper/test_tab_refresh.py`（新增；或并入 test_panels.py）
- 修改：`client/xHelper/scripts/uitest/targets/xhan_helper/baseline/suite.json`（新增用例 nodeid 对账）
- 修改：`client/xHelper/scripts/uitest/CASES.md`（`cd client/xHelper/scripts && python3 -m uitest.drivers.catalog --write` 重新生成）
- 文档同步（实现时）：
  - `docs/design/right-sidebar-unified-tabs/design.md` 尾部「后续变更」补约定：新增服务端详情 tab 必须接入激活回源；书/网页不接及原因。
  - `docs/design/document-highlight-annotation/design.md` D19 段补一句：激活态另有激活回源兜底。
  - `docs/design/html-artifact/design.md` 尾部补一条：灵阅激活回源入口 `revalidateIfOpen`、合并/失败不关已开 tab / 激活不更新标题的后续口径。

## 4. 测试方案

### L1 纯逻辑单测（`swift test`，不碰 Xcode）

新增 `Tests/RightSidebarRefreshCoreTests`，覆盖 `RightSidebarRefreshCore.swift` 的全部纯决策。**边界说明**：L1 只测纯逻辑状态与决策函数；`DocumentViewModel` / `ArtifactOpenCoordinator` 里的异步编排顺序（谁先守卫再调用 gate/finish/apply、缓存写盘放在守卫后等）不在 SwiftPM 覆盖范围，由 `reviewer` 代码评审 + L3 验证，不在本条中虚报覆盖：

**`RightSidebarDisplay`**

1. 单栏：`activeTabID == tabID` 才显示；否则不显示。
2. 分屏：左窗格可见 / 右窗格可见均返回 true；两窗格都不是它返回 false；分屏左窗格可见但全局 `activeTabID` 指向右窗格仍算显示。

**`DocumentRefreshGate`**

1. 同 id 后发起覆盖：`begin` 两次，旧 token `isLatest == false`，新 token true。
2. 不同 id 独立：A、B 各自最新，互不使对方失效。
3. A→B→A：两次 A 中旧 token 失效。
4. `resolve(token:rawOutcome:)` 映射矩阵：最新 token × `.success/.notFound/.failure` → `.updated/.deleted/.failed`；非最新 token 无论 rawOutcome 一律 `.superseded`。
5. 旧响应晚到（同 id）返回 `.superseded` 语义。
6. 最新请求失败、较早成功被顶掉：R1 先 begin、R2 后 begin；R1 `.success` → `.superseded`（丢弃），R2 `.failure` → `.failed`（保留旧快照），钉住“不回退接受上一成功”的取舍。

**`DocumentReloadGuard`**

1. 发起 id 与当前 `openDocument.id` 相同 → 允许写回。
2. 请求在飞期间 `openDocument` 已切到另一篇 → 丢弃。
3. `openDocument == nil` → 丢弃（旧 404 不误清）。

**`DocumentNoticeGate`**

1. 同 id 同 kind 只提示一次；不同 id / 不同 kind 各自一次。
2. `.updated` 后 `clear(id)` 可再次提示。
3. 组合模拟（纯逻辑）：`DocumentReloadGuard` 拒绝旧 404 → 不消费 `DocumentNoticeGate`，同 id 再次通过守卫仍能提示一次；真实调用顺序（`refreshDocument` 不 toast、调用方守卫/可见性后才调 `presentRefreshNotice`）由 `reviewer` 评审 + L3 验证。

**`ReloadCoalescer` + 灵阅续跑 mode 规则**

1. 首次 `request(id, rerunIfBusy: false/true)` 返回 token；在飞期间：
   - `rerunIfBusy: false` 返回 nil 且不记 pending（激活吸收，首次打开不双拉）；
   - `rerunIfBusy: true` 返回 nil 且记 pending（事件补跑）。
2. 无 pending 时 `finish(token)` 返回 false 并清 in-flight，之后可再次 `request` 得到新 token。
3. 有 pending 时 `finish(token)` 返回 true 且留在 in-flight，补跑完成后再 `finish` 返回 false。
4. 在飞期间多次事件 request 只额外补跑一次。
5. 不同 id 互不阻塞。
6. `cancel(id)` 清 in-flight + pending：旧 token `isActive == false`；旧 loop 后续 `finish(oldToken)` 返回 false 且不改状态；之后同一 id 可重新 `request` 得到新 token。
7. **cancel 期间旧 loop 晚返回**：旧 token 在飞 → `cancel(id)` → 立刻重开同 id 拿到新 token；旧 loop 返回后 `isActive(oldToken) == false` 直接退出、不 show、不调用 `finish/cancel`；新 run 的 in-flight/pending 不受影响，可正常完成。`cancel(oldToken)` 也不得清掉新 run 的状态。
8. **入口首轮 mode 规则（纯函数）**：`open` 入口首轮 `.initial`；`reloadIfOpen` 事件入口首轮 `.reload`；`revalidateIfOpen` 激活入口首轮 `.reload`；三者所有续跑轮恒 `.reload`；`cancel` 后不产生下一轮。
9. epoch 永不回拨：`request` 拿到 token1 → `cancel(id)` → 立刻 `request` 拿到 token2，`token2.epoch > token1.epoch`、`isActive(token1) == false`、`isActive(token2) == true`；旧 token `finish/cancel(token)` 不影响 token2。
10. 失败/终止释放协议：无 pending 的 `finish(token)` 释放 active（`isActive == false`），之后同 id 可新 `request` 拿新 token；有 pending 时 `finish(token)` 返回 true 续跑；`cancel(token)` 清 active + pending。协调器必须保证 `.failed` 非终止分支也走到 `finish(token)`、tab 消失/终止走 `cancel(token)`（由代码评审确认，L1 测 coalescer 协议本身）。

**`ReloadTitleStore`**

1. `set(id, title)` → `take(id)` 返回该 title 且随后 `take(id) == nil`（每轮消费一次）。
2. 在飞期间事件二次 `set` 覆盖为最新 title，下一轮 `take` 得最新值。
3. 激活回源不调用 `set`：若上一轮已 `take`，下一轮 `take == nil`（不触发 `updateTabTitle`）。
4. `clear(id)` 后 `take(id) == nil`，不影响其它 id。
5. `explicitTitle == nil` 时显示标题回落到 `tab.title`（纯决策函数 `displayTitle(explicit:tabTitle:)` 测试）。

跑：`swift test --filter RightSidebarRefreshCoreTests`。

### L2 编译自检（macOS + iOS 双 target）

改动落在 `Shared/`，两个 target 都编：

- macOS：`xcrun swiftc -typecheck`（带 `-default-isolation MainActor -D DEBUG`、桥接头、项目真实部署目标）。
- iOS：同批 source list 换 iOS 参数，不带桥接头。
- 预期 0 error；只能证明编译过，激活时机靠 L3。

### L3 UI 集成测试（uitestd + 自起测试后端）

新增用例放 `scripts/uitest/tests/xhan_helper/test_tab_refresh.py`（`pytest.mark.regress`，每条带中文 docstring，复用 `fixtures.connect()` / `seed_documents` / `seed_artifacts`、`native`、`bridge`；`autouse` 收尾 `close_all_tabs`）。夹具统一显式参数：`seed_documents(conn, user_id, finished=N, internal=0, trash=0)`（否则默认带底稿/回收站）、`seed_artifacts(conn, user_id, count=1)`；改正文时把新 marker 放在正文顶部，保证 `native.wait_text` 静态文本可见匹配。

切 tab 口径：**不用** `bridge.call("select_tab")`（只认网页会话 tab）；也**不用** `click_native("browser.tab.<tab_id>")`（该 identifier 挂在 TabChip 的 `Text` 上，driver 对 Text 常拿不到可点 ref，现有用例只拿它做 `wait_native` / `right_click_native`）。统一：切走用原生点 `topbar.open-文档` / `topbar.open-灵阅` / `topbar.open-browser`（顶栏入口），或点首页 chip `browser.home`（首页不是 `topbar.open-*` 入口）；切回用「进对应面板 → 点列表行」（`openDocumentTab` / `open` 会激活并滚 chip 进视野）；切后 `wait_for` 校验 `sidebar.active_tab_id`。同步 `test_browser_bridge.py` 的 `caps["commands"]` 精确集合（加 `artifact_identity`）。iOS 分支不做 UI 用例（行为不变，仅 L2 编译）。

**`test_document_tab_refreshes_after_inactive_edit`**

1. 种一篇文档 → 从文档面板点行打开详情 tab → 断言 active tab == `document:<id>`，`native.wait_text(旧 body marker)`。
2. 原生点 `topbar.open-文档`（或首页 chip `browser.home`）切到别的 tab。
3. 直接 `UPDATE documents SET content=..., updated_at=...` 写入**新唯一 marker**（模拟非激活期间被改：SSE 漏掉 / 跨端）。
4. 切回原 tab（不关重开）：原生点 `topbar.open-文档` 进面板后点该文档行（`openDocumentTab` 激活并滚进视野，避免 chip 在横向滚动区外），等 `sidebar.active_tab_id == document:<id>` → `native.wait_text(新 marker)`；断言 `sidebar.tabs` 里 `document:<id>` 仍在、数量未变（证明原地刷新而非新建 tab）。
5. 激活态回归：文档在前台时改库并 `bridge.call("refresh_home")`（会 post `.chatTurnEnded`）→ 断言正文也更新（现有轮末路径不退化）。
6. 存活检查：切走切回一次不改库 → 无错误提示 / 崩溃、旧 marker 仍在。**不声称证明未重载**：内容未变不重建由既有 `DocumentReaderView.signature` 逻辑保证，本次不改模板。

**`test_document_tab_refreshes_after_remount`**

1. 种 4 篇文档，依次打开 4 个文档详情 tab（最近 tab 保活只留 3 个，第 1 篇被摘掉视图）。
2. 切到文档面板（`topbar.open-文档`）→ 改第 1 篇正文为新 marker → 点第 1 篇的列表行激活其 tab（`openDocumentTab` 会把 chip 滚进视野，避免第 1 篇 chip 在滚动区外直接点不到）。
3. 断言新 marker 可见（覆盖视图重新挂载 `initial: true` 的激活回源路径）。

**`test_artifact_tab_refreshes_after_inactive_edit`**

1. 种一页灵阅 → 灵阅面板点行打开 tab → 断言 active tab == `artifact:<id>`；先 `native.wait_native(f"browser.tab.artifact:{id}")`，再用 `wait_for` 轮询只读测试探针 `artifact_identity`（`show()` 首轮返回后才写 identity），**predicate 内 `try/except BridgeError: return None`**（`bridge.call` 对 404 抛异常，`wait_for` 不吞异常），直到拿到非 404 的初始 viewIdentity 再记录。
2. 原生点 `topbar.open-灵阅`（或首页 chip `browser.home`）切到别的 tab。
3. `UPDATE artifacts SET html=..., title=...` 写新正文 marker 和新标题（服务端 ETag 是正文哈希，必变 200）。
4. 切回原 tab：统一走「原生点 `topbar.open-灵阅` 进面板 → 点该灵阅行」（`open()` 已存在 tab 分支只 `activateTab`，会把 chip 滚进视野，避免 chip 在横向滚动区外点不到）→ 等 `sidebar.active_tab_id == artifact:<id>` → 断言 `artifact_identity` 变化为新 spec identity；可选的 AX 辅助断言正文新 marker（若 AX 不稳定以 identity 为准）；断言同一 tab id、tab 数量未变。不断言 tab 标题变化（激活回源不更新标题，已知残留）。
5. 再切走切回不改内容一次 → 断言 `artifact_identity` 不变（304 路径，未重建内容）、无异常 / tab 仍在。
6. 事件重拉不退化：现有 html tool_result 路径本次不改，由真机冒烟覆盖，不新增自动化。

**清单维护**：新增用例后更新 `targets/xhan_helper/baseline/suite.json`，并运行：

```bash
cd client/xHelper/scripts && python3 -m uitest.drivers.catalog --write
```

执行（只跑新增 nodeid，不跑 `--regress` 全量）：

```bash
client/xHelper/scripts/uitest/uitestd submit --worktree . --only <新nodeid> --only <新nodeid> --wait --json
```

前置：worktree 含 `QUEUE_CONTRACT.json` 与 `server/.env`（自起后端所需 `LLM_API_KEY` / `EMBEDDING_API_KEY`）；用例依赖自起测试 SQLite（`regress` 档环境）。

**验收结果**（2027-01-02）：3 条新用例经 `uitestd` 真机执行 3 passed / 0 failed（job `job-20270102-215234-2356`，targeted 147s + 构建 706s）；`--regress` 全量未跑。

### L4 评审与未覆盖面

- 改动交付前发 `reviewer` 子代理评审，P0/P1 清零。
- 未覆盖：窗口 `didBecomeActive` 与真实 SSE 断线重连只靠代码路径与真机冒烟；分屏双窗格只做 L1 纯逻辑覆盖 + 真机冒烟，不做 UI 自动用例。

## 5. 风险与已知残留

- 激活回源每次切回一次 GET：文档无 ETag 是全量 GET，个人规模可接受；灵阅走 ETag 条件请求，未改 304。
- 文档取消全局单飞后，保活视图的三条通知触发已用 `openDocument?.id == document.id` 收窄到当前权威文档那一个视图；但单视图同刻多通知（`chatTurnEnded` / `didBecomeActive` / `staleContentTick` 同时到达）仍最多发 3 次 GET，加上激活回源 1 次，同刻最多 4 个并发请求；靠 `DocumentRefreshGate` 保证后发起者胜出、旧响应不回滚。接受“最新请求失败时较早成功被丢弃、保留旧快照、下一次触发自愈”的取舍。灵阅靠 coalescer 合并。
- 文档首次打开时列表/卡片快照已含正文，首次挂载激活回源会多一次全量 GET（已知冗余，换取跨端/列表陈旧的一致性）。
- 文档 404 保留旧快照 + 只提示一次（不自动关 tab），与现有口径一致。
- 分屏下左窗格文档可见但焦点在右窗格时，`openDocument` / `selectedDocument` 继续刷新，但顶栏文档按钮组不显示（沿用焦点口径，本次不改）。
- 文档与灵阅的 tab 条标题在激活回源时不更新（需重新打开或事件带 title 才更新）——统一列为已知残留，不在本次范围。
- 新增详情 tab 不接 `onTabActivated` 仍会重蹈覆辙——靠设计文档约定约束，无编译期强制。

## AGENTS.md 影响

- 客户端（`client/` 约定）：右栏文档 / 灵阅详情 tab 可见或激活（含重挂载）时按 id 回源一次（`onTabActivated` + `RightSidebarManager.isTabDisplayed`）；新增服务端详情 tab 必须接入，书 / 网页 / 列表不接。
- 测试桥（测试 / UI 门）：`XHTestBridge` 新增只读探针 `artifact_identity`（入 `commandNames` 与 `test_browser_bridge.py` 精确集合）。
