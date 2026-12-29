# 人物面板（macOS 右栏）+ 聊天人物卡 + 专属插画

估算（粗）：3 面（后端只读 API / Mac 面板 / 聊天卡片+插画）· 2 缝（record_person 结果字段→客户端卡片；卡片点击→右栏定位详情）· 1 次真机往返（Xcode 编译与真机点开验证）· 0 个待拍决定 · 2–4 小时。

> 目标：在 macOS 右栏「更多」里提供人物卡只读浏览（简卡网格 + 点开详情），并让对话里 `record_person` 创建/修改人物卡时像记忆一样在聊天流推卡片，卡片左栏用独立的人物卡插图。

## 1. 范围

做：
- 后端：`GET /api/persons`、`GET /api/persons/:id` 两个只读接口；`record_person` 结果补轻量展示字段（relation/circle/is_core）。
- macOS：`BrowsePanel` 新增「人物」入口（右下角「更多 → 内容」，与事件/记忆并列），右栏二级 tab：人物简卡列表 + 点击弹详情。
- macOS 聊天流：`record_person` 成功写卡后生成 `LocalArtifact.person` 卡片，点击打开右栏人物面板并弹该人详情；左插画新增独立 `sidebar_person` 矢量图。
- 真 SwiftUI 预览：新增 `snapshot-persons.sh/.swift`，用 `NSHostingView` 把无网络的真叶子视图（简卡/详情内容/聊天卡）渲成浅/深色 PNG。

不做：
- 人物卡在线编辑/删除/合并（写路径仍只走聊天 `record_person`）。
- 事件卡推送（`event` 工具目前没有卡片，另开需求）。
- 不改 SSE 协议、不加新事件类型、不升 `APIVersion`（仅新增只读接口 + 工具结果加字段）。

## 2. 后端

### 2.1 只读 API（`controller/person.go` + `router.go` 注册 + `appinit/router.go` 接线）

`GET /api/persons?limit=50&offset=0`（auth）：
- 只返当前用户 `status=active`；`limit` 走 `parseListLimit(c, 50)`，`offset >= 0`。
- 排序：`is_core DESC, COALESCE(last_mentioned_at, updated_at) DESC, id DESC`（核心关系在前，最近提及优先）。
- `PersonRepo` 新增 `ListActiveForPanel(ctx, userID, limit, offset)` 与 `CountActive(ctx, userID)`（带 repo 单测：排序、active 过滤、分页、用户隔离、count）；不改既有 `ListActive`（id 升序，build 用）。
- `fact_count` 用现有 `PersonFactRepo.CountAllByPersonIDs(ctx, userID, ids)` 批量取（空 ids 不查）。
- `aliases`：`DecodePersonAliases` 空串返回 `nil,nil`，必须归一成 `[]string{}` 再返回（JSON `[]` 不返 `null`，否则 Swift `[String]` 解码整包失败）；脏 JSON 记 `Warn` 后按空数组返回；空字符串场景也要测，断言 `"aliases":[]`。
- 错误处理：`ListActiveForPanel` / `CountActive` / `CountAllByPersonIDs` 失败 → `logging.L().Error(...)` + `view.JSONError(c, 500, "查询人物失败")`，不继续拼响应；补 500 路径测试。
- 响应：`{items: [{id,name,aliases,circle,relation,is_core,summary,fact_count,last_mentioned_at?,updated_at}], total}`。

`GET /api/persons/:id?facts_limit=50&facts_offset=0`（auth）：
- `FindActiveByID`；nil / merged / forgotten / 别人的卡 → 404「人物不存在」（不泄露存在性）；repo 报错 → Error 日志 + 500。
- facts 用现有 `PersonFactRepo.ListActiveByPerson` + `CountActive`；`facts_limit` **单独解析 query `facts_limit`**（不要用读 `limit` 的 `parseListLimit`），默认 50、用 `clampListLimit` 钳到上限 200；`facts_offset >= 0`。repo 失败记 Error + 500。
- 按 repo 既有 `said_at DESC, id DESC` 排序；`aliases` 同上归一 `[]`。
- 响应：`{id,name,aliases,circle,relation,is_core,summary,fact_total,facts:[{id,quote,topic,said_at,source_type,event_id?}],last_mentioned_at?,updated_at}`；空 facts 返回 `[]` 不返 `null`。

路由 golden：新增两条 auth 路由后跑 `go test ./internal/controller -run TestRouteInventory -update-routes` 更新 `internal/controller/testdata/routes.golden`，diff 随本次提交。

### 2.2 `record_person` 结果补卡片展示字段

- 现状 `PersonLoop.RecordInline` 返回 `map[string]string` 的 `{action, person_id, name}`；改为 `map[string]any`：`{action, person_id, name, relation?, circle?, is_core?}`。
- **取卡白名单**：仅 `action ∈ {created, updated, facts_added, summary_updated, merged}` 且 `person_id` 非空时 `FindByID` 取最终卡（merged 取保留卡）；`none` 与 `forgotten` **不查库也不带新字段**（forgotten 行虽仍在，但已清空语义上不展示）。查库失败或 nil 记 `Warn` 后仍返回基础三字段（客户端回退 args）。**仍不含 summary**（避免摘要回流模型）。
- 更新 `person_loop_test.go` 的 `map[string]string` 解码与 `len(out)!=3` 断言为按 key 断言：created/updated/merged 带新字段、none/forgotten 不带、含不含 summary 断言、FindByID 失败降级测试。
- 同步注释：`internal/tool/record_person.go` 与 `internal/agent/person_loop.go` 的结果形状注释；`docs/design/people-entity/design.md` 尾部追加后续变更（v1「不做 UI/不改客户端」被本需求取代）。

## 3. macOS 客户端

### 3.1 入口与接线

- `BrowsePanel` 新增 `case people = "人物"`，icon `person.2`，help「人物卡与关系记忆」；`SidebarHomeView` 的 `HomeMoreMenu`「内容」组加入「人物」（排在事件之后）。
- `SidebarHomeView` 其他穷尽 `BrowsePanel` 的 switch 一并补 `.people`：`entryCard`（人物不在首页网格，归入 events/memories 同款空态兜底分支，显式注释仅编译兜底）、`infoRows(for:)`（并入 events/memories 的兜底分组）、`tint(for:)`（appAccent）；`BrowsePanelView` 的 `chatFreshnessPolicy`（`.stalePill`）、`hasFreshData`（同 events）、`isBusyForFreshness`（false）、`panelContent`（`PersonPage`）、`refreshCurrentPanel`（`personVM.load()`）全部补 `.people`。
- `ContentView`：新增 `@StateObject private var personVM`（与 `eventVM` 同构，用同一 `api` 构造）；`onAppear` 里赋值 `SidebarEntryCoordinator.shared.personVM = personVM`（紧邻现有 memoryVM 赋值）；面板工厂闭包/`PanelTabView` 新增 `personVM` 参数并传入。
- `SidebarEntryCoordinator` 增 `weak var personVM`、`openPerson(id:)`：guard 未注入则日志 + `assertionFailure`；成功设 `personVM.pendingOpenPerson = id`、`rightSidebar.isOpen = true`、`openPanel(.people)`（只走 id，不发网络，详情由页面拉）。
- `PageHolders` 增 `PersonPage`（`PersonListView` 自己 `.task` 加载，和 `EventPage` 同构）。
- `APIClient` 增 `listPersons(limit:offset:)`、`getPerson(id:factsLimit:factsOffset:)`；模型放独立 `Models/PersonModels.swift`（不跟 `APIClient.swift` 耦合，供快照脚本只编模型文件）：`AppPerson` / `AppPersonListResponse` / `AppPersonDetail` / `AppPersonFact`（snake_case CodingKeys）。
- `PersonViewModel`（仿 `EventViewModel`）：
  - `load()` 重置分页，`hasMore = items.count < total`（用 `total` 而非整页倍数）。
  - `loadMore()` 只列表追加，失败只记日志不砸列表。
  - `loadDetail(id:)` 换人：清空 `detail` / `detailErrorMessage` / `factsLoading` / `factsMoreError` / `isLoadingMoreFacts`，拉第一页 facts；失败记 `detailErrorMessage`。
  - `loadMoreFacts(id:)` 追加：仅当 `detail?.id == id`（防旧人物请求晚到追加到新人物）、`detail.fact_total > detail.facts.count`、未在加载时执行（防双击）；失败写独立 `factsMoreError` 记日志，不重置已加载内容。
  - `pendingOpenPerson: String?` 只由列表页消费。

### 3.2 人物列表页 `PersonListView`

- `PageContainer`（title「人物」、icon `person.2`、空态「还没有人物卡，在聊天里介绍一个人试试」、错误+重试）+ `CardGridView(maxColumns: 3, minCardWidth: 260, onLoadMore)`。
- 叶子视图 `PersonCardView(person: AppPerson)`：纯展示、无 VM/网络，接收简卡数据渲染卡片（列表和快照脚本共用）。
- 简卡（`CardConfig`，复用 `CardStyle.event` 观感）：
  - title：主名；`is_core` 时加 headerBadge「核心」（appAccent 淡底）。
  - subtitle：`summary`（3 行截断）。
  - tags：`circle`、`relation` 各自一枚 TagBadge（空则省略）；两者都空时用 `aliases` 前两个拼「别名：…」。
  - footer：`N 条事实` + 有 `last_mentioned_at` 时 `· 最近提及 MM-dd`（否则 `updated_at`）。
  - onTap：设 `selectedPersonID`。
- `.task { await viewModel.load() }`；`.onChange(of: viewModel.pendingOpenPerson, initial: true)` 消费 id → `selectedPersonID = id` 并清空 pending（**必须 `initial: true`**，覆盖面板视图后挂载/点击前已写入的场景；`.task` 里也调一次消费作为兜底）。
- 选中态：`.overlay { if let id = selectedPersonID { PersonDetailOverlay(personID: id, viewModel: viewModel, onClose: { selectedPersonID = nil }) } }`。

### 3.3 人物详情弹层 `PersonDetailOverlay`

- 结构同 `EventDetailOverlay`：半透明遮罩 + `DetailSheet`；`.task(id: personID) { await viewModel.loadDetail(id: personID) }`，换人自动重拉；关闭不重复请求。
- 内容（加载中 `ProgressView`；失败显示错误+重试；成功后）：
  - 标题：主名 + 徽标（核心/圈层/关系）。
  - 别名行：「别名：阿勇、小勇」（空则整行省略）。
  - 摘要：完整正文（空则省略）。
  - `Divider` +「事实 (N)」：最近在前，每条 = 主题胶囊（`topic`，空省略）+ 日期（`said_at`）+ 下方 `quote` 原文；空态「还没有人物事实」。
  - `fact_total > facts.count` 时底部「加载更多事实」按钮（`loadMoreFacts`，加载中禁用/`ProgressView`，追加失败就地显示重试）。

### 3.4 聊天人物卡（`record_person` 推送）

- 新增 `PersonRef`（`LocalArtifacts/PersonRef.swift`，进 `LocalArtifactsCore` 目录自动编译）：`id/name/relation/circle/action`，`title = name`，`subtitle = [circle, relation] 非空则 join(" · ") 否则 actionLabel`（created→已记录人物, updated→已更新人物, facts_added→新增人物事实, summary_updated→更新人物摘要, merged→已合并人物卡）。
- `PersonArtifactProducer.ref(function:args:data:)`：仅 `function == "record_person"`；action 为上述白名单且 `person_id` 非空才返 ref；`name/relation/circle` 按 **data 的 key 是否存在** 决定是否回退 args（data 明确返回空串表示已清空，不回退，避免把旧 relation 带回来）。
- `LocalToolResultType` 加 `person`；`LocalArtifact` 加 `.person(PersonRef)`（decode/type/payload/isCardArtifact 四处 switch）。
- `ChatViewModel` tool_result 分支：`pending.tool == "record_person" && tr.success` 时插入/更新卡片；同一轮同一 person 只保留最新一张：`roundPersonCardMessageID[personID]` 就地更新 artifact/payload/落盘，仿 `upsertRoundDocumentRef`（含空 conversationId 只留内存、`currentRoundUserID` 锚点、落盘失败只记日志）；**在 `loadConversation`（现 roundDocRefs 重置处约 1306）和 `beginStreamingTurn`（约 2042）两处与 `roundDocRefMessageID` 一起重置** `roundPersonCardMessageID`。
- 接线：`ChatViewModel` 加 `onOpenPerson: ((String) -> Void)?`；`ChatTabManager` 两处（与 `onOpenMemory` 并列）设 `vm.onOpenPerson = { SidebarEntryCoordinator.shared.openPerson(id: $0) }`；`ChatView` → `MessageListView` 透传。
- `MessageListView`：`ChatCard.person(PersonRef)`（id `person:<id>`）、`cards(from:)`、`stripCard`/`localArtifactView` 分支**用 `#if os(macOS)` 包住渲染**（iOS 与 memory/bill 一样不显示）。
- `PersonRefCard`：复用 `ChatRefCard(asset: "sidebar_person", showsChevron: true)` + `ChatCardText(title: ref.title, subtitle: ref.subtitle)`，整卡可点打开人物详情，`accessibilityIdentifier("chat.person-card")`，help「查看人物卡」。

### 3.5 专属插画

- 新增 `client/xHelper/xHelperMac/Assets.xcassets/sidebar_person.imageset`（`Contents.json` + `sidebar_person.svg`，`preserves-vector-representation: true`）。
- 画面：与 `sidebar_memory` / `sidebar_events` 同风格（viewBox 140×120、appAccent 淡圆底、白卡面、绿/青点缀），画两张错叠的人物卡 + 简化人像轮廓（避免与记忆/事件图形相似）。

## 4. 测试与自查

- 后端：`make ci` 全绿且总覆盖率 ≥ `COVER_MIN=80`；新增 `controller/person.go` 核心逻辑 ≥90%；`PersonRepo.ListActiveForPanel/CountActive` repo 单测；controller 测试覆盖列表（active 过滤、跨用户隔离、核心+最近排序、分页/total、fact_count、空 aliases→`[]`、脏 aliases 降级、repo 500）与详情（404 三类、facts 分页/排序、limit 钳制、空 facts `[]`、500）；`person_loop` 结果字段测试（created/updated/facts_added/summary_updated/merged 带字段，none/forgotten 不带，无 summary，查库失败降级）。
- Swift：`swift test` 覆盖 `PersonArtifactProducer`（created/updated/facts_added/summary_updated/merged、none/forgotten/unknown、缺 person_id、data key 存在空串不回退、args 回退）与 `PersonRef` subtitle、`LocalArtifact.person` 编解码/isCardArtifact；`xcrun swiftc -typecheck` 共享源两个目标（macOS / iOS）；macOS 编译由用户 Xcode 真机确认（agent 不跑 xcodebuild）。
- UI 真渲染：`client/xHelper/scripts/snapshot-persons.sh`（复用 `snapshot-cardstrip.sh` 的 actool + 最小编译 + NSHostingView 方案）**只编译无网络叶子视图与依赖**：`PersonCardView`（接收 `AppPerson` mock）、`PersonDetailContent`（接收 `AppPersonDetail` mock）、`PersonRefCard` + `Models/PersonModels.swift` + `LocalArtifacts/PersonRef.swift` + `ChatRefCard` + `ArtifactCardStrip`（ArtifactCardMetrics 常量，或内联同值常量避免引入整条条子依赖）+ `CardStyle` + `CardGridView` + `DetailSheet` + `DesignTokens`（XHColor）+ `FontSizeManager` + `formatConversationDate` 所在工具文件（如依赖过重则在叶子视图中不调用它，日期格式在视图内联）；不编 `PersonViewModel`/`APIClient`/`PersonListView`（避免 `.task` 覆盖 mock 或引入网络依赖）。实现时以实际编译报错补齐最小清单，不编无关文件。输出 PNG：人物简卡网格、详情内容、聊天人物卡（含 `sidebar_person` 插画），浅/深色。
- 文档同步：`docs/design/people-entity/design.md` 追加后续变更；`AGENTS.md` 不改（功能 worktree 规则）。

## 5. 风险

- `record_person` 结果多 3 个小字段会进 LLM tool_result 上下文（不含 summary，增量很小）；none/forgotten 不带、merged 取保留卡。
- 引入新 `BrowsePanel` case 触发多处穷尽 switch 编译检查，编译不过会立即暴露漏接。
- 聊天卡片新增 `LocalArtifact` 类型：新客户端读旧数据兼容；旧客户端读到含 `LocalToolResultType.person` 的会话文件可能整条解码失败（单向兼容，本地会话文件按条容错；如需回滚版本需接受该卡片丢失）。
- 插画为新增 SVG，离屏快照只验证布局/token；真机 Xcode 编译与点击联动仍需用户确认。

## 6. 实现备注（2026-12-28）

- 叶子视图拆独立文件：`Views/PersonCardView.swift`（含 `personShortDate`）、`Views/PersonDetailContent.swift`（配 `PersonDetailOverlay`）；`PersonListView` 只依赖 `PersonViewModel`，快照脚本不编 VM/APIClient。
- `PersonViewModel` 用递增 `detailRequestToken` 防护旧详情/旧加载更多请求晚到覆盖新人物；`loadDetail` 清空全部详情/事实状态，`loadMoreFacts` 仅在 token 与 `detail.id` 均匹配时追加。列表侧 `load`/`loadMore` 也用 `listRequestToken`/`loadMoreToken` 防刷新与分页并发乱序；`load` 会作废在飞分页。
- 人物列表消费 pending 打开详情时换 `detailRefreshToken` 强制重挂弹层，同一人已打开时点聊天卡也会重拉详情。
- `record_person` 返回 `forgotten` 时，`ChatViewModel` 移除该人已推送的全部人物卡（含同轮与历史轮；内存消息 + `LocalToolResultStore.removePersonCards` 落盘），避免留下点击 404 的旧卡。
- `person_loop` 最终卡查库失败或 nil 均记 `Warn` 后降级为基础三字段。
- 实现与方案其余字段/排序/接口/卡片文案一致。
