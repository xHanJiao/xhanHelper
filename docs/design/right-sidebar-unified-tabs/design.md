# 右栏统一 tab（macOS）

> 状态：实现中（2026-11-18）
> 样张：`client/xHelper/scripts/snapshot-righttabs.swift`（真 SwiftUI 离屏渲染，出图见会话）

估算（开工）：6 面 / 3 缝 / 3 次真机往返 / 2 个待拍决定 → 14–24h

## 1. 背景

macOS 右栏有两套壳并存：

- **面板壳**：`browsePanelSelection` + `BrowsePanelView`，每个域自带「返回｜面板名｜搜索/刷新/模式」页头，不参与 tab 条；
- **浏览器壳**：`RightSidebarManager.tabs` + `activeTabId`，tab 条只在浏览器态出现。

结果是同一个右栏有两套导航心智（「返回上一层」vs「切 tab」），且内容区页头重复造轮子。

## 2. 决策（2026-11-18 用户拍板，全部按推荐项）

| # | 决策 |
|---|---|
| D1 | 一套 tab：右栏所有内容都在 tab 里；**首页 = 没有 tab**（tab 条上有一枚常驻「首页」chip 兜底可达） |
| D2 | tab 条放**右栏顶部**做胶囊条（不进顶栏）；每个 tab 的动作按钮上移到顶栏 center 槽 |
| D3 | 列表页是**单例 tab**；详情（文档/书/灵阅页/网页）是**独立 tab**，按对象 id 去重 |
| D4 | 详情 tab 排在父列表 tab 右边；详情里的「返回」= 激活父列表 tab，详情 tab 保留 |
| D5 | 词云是列表 tab 的 **mode**，不单开 tab |
| D6 | 切 tab 保活：当前 tab + 媒体保活网页 + **最近 3 个详情 tab** |
| D7 | 分屏语义不变：仍只允许网页 tab 进右窗格 |
| D8 | 不做跨启动持久化；iOS 不动 |
| D9 | 从某网页 tab 产生的新网页 tab（页内链接 `target=_blank` / `window.open` / noopener 导航）排在源 tab 右边，源 tab 已关才退回追加末尾 |

## 3. 落地要点

- `RightSidebarTab.kind`：`home / panel(BrowsePanel) / document / book / artifact / web / tool`；
  所有「这是不是网页」的判断收成 `isWebTab(id)`，替掉散落的 `specialTabIDs.contains` + `isArtifactTab`。
- 内容由 `RightSidebarContentFactory` 注入（`ContentView` 里接线，VMs 在那一层）：
  `home / panel(_) / document(_) / book(_)` 四个闭包；manager 只存 `AnyView`。
- 关 tab 的收尾放 `RightSidebarTab.onClose`：书（`openBook = nil` + 重扫书架）、文档（清选中 + 协调器 deselect）、
  列表（退出多选/搜索态）、工具页（无）、网页（provider session teardown，沿用原路径）。
- 顶栏：
  - `document-actions` 补「划线与批注」「查找」（读写 `@AppStorage` 同两个 key）；
  - 新增 `tab-actions`（priority 7，低于浏览器 10 / 详情 8）承载列表页动作：刷新、多选、导入、导出（回收站批量留在模式行，稀有且有二次确认）。
- 模式控件（列表/词云/回收站 + 读者层级 + 搜索图标）留在内容区一条 40pt 细行：
  搜索是「就地展开输入框」的视图内状态，塞进顶栏需要额外共享状态，V1 不动。
- 书中阅读页（`BookReaderView`）自带常驻 chrome（章号/目录/Aa）**本轮不动**，其「返回书架」= 激活书架 tab。
  （2026-11-18 已按后续项上移应用顶栏，见 §6 最后一条。）
- 首页 chip 常驻 tab 条最左（`house` 图标），点它回首页。新空白页走 ⌘T / 首页「浏览器」卡 / 顶栏浏览器组 `+`。
- 首页 chip 右边一颗「全部关闭」（圆底 + 纯叉 `xmark` 13pt，没有 tab 时不显示）：网页/灵阅/工具页走 `exitBrowser()`，
  列表/文档/书走各自 `onClose`，然后回首页。**不保留 ⌘⇧T 恢复栈**，**不关 Agent 工作区标签**。

## 4. 入口映射

| 入口 | 行为 |
|---|---|
| 首页卡片 / 问候行 | `openPanel(...)`（不存在则建，存在则激活） |
| ⌘1–6（顶栏导航组，与右栏首页入口 1:1） | 同上 |
| 首页「更多」菜单 | 同上；sheet 项（已归档会话 / 诊断日志 / 快捷键 / 我的画像）走主窗 sheet |
| 聊天文档卡片 / `xhanhelper://document/<id>` | `openDocument(id:)` → 文档详情 tab |
| 灵阅卡片 / 抽屉 | 已有 `artifact:<id>` tab，不变 |
| 书架卡片 | 书详情 tab |
| ⌘W | 侧栏展开且无分屏：关当前 tab。**不看键盘焦点**；统一走 `provider.closeTab`（网页 teardown + 恢复栈 / 灵阅恢复栈 / 其余 `onClose`） |
| ⌘⇧[ / ] | 在原窗格内切 tab（含非网页）；**仅侧栏打开时生效** |
| ⌃1–9 | 跳第 N 个 tab（首页算第 1 位），⌃9 = 最后一个；仅侧栏打开时生效 |

## 5. 验收

1. 右栏所有内容只在 tab 里出现，没有「返回｜面板名」页头；
2. 首页 ↔ 各 tab、文档列表 ↔ 文档详情、书架 ↔ 书详情都能来回；
3. 关 tab 收尾正确（书进度落盘、文档选中清掉、多选退出、网页 session 释放）；
4. 深色/浅色、840 / 424 宽下 tab 条可横向滚动、不撑破布局；
5. `swiftc -typecheck` 两个 target 通过；真机点一遍不崩。

## 6. 后续变更

- 2026-11-23 从网页 tab 产生的新 tab 插在源 tab 右边（D9）：
  原先网页里点 `target=_blank` / `window.open` / noopener 导航开出的新 tab 一律追加到 tab 条末尾，
  源页与结果页离得很远。现三条弹窗路径都把源 tab id 传下去（`openURL` / `presentTab` / `openPopupTab` 的
  `after:` → `RightSidebarManager.openTab(after:)`），命中就 `insert(at: i+1)`，源 tab 不在条上（或未传）
  照旧追加。有意不动：⌘T 空白页、收藏夹/历史/首页卡片点开、换引擎重开（仍追加，与 Chrome 一致）、
  agent 弹窗（走工作区 `agentTabs`，不参与 tab 条排序）。
  影响：`Shared/Views/RightSidebarManager.swift` / `Shared/Tools/BrowserToolProvider.swift`。

- 2026-11-18 实现落地，与定稿的五处偏离：
  1. **模式/搜索控件留在内容区**：列表/词云/回收站分段、读者层级、搜索图标与就地展开的输入框仍是内容区一条 40pt 细行
     （搜索是视图内状态，塞顶栏要额外共享状态，V1 不动）。刷新/多选/导入/导出已上顶栏 `tab-actions`。
  2. **书阅读页 chrome 不动**：`BookReaderView` 自带常驻 chrome（章号/目录/Aa/查找）仍留在页内；
     其「返回书架」= 激活书架 tab。动作上顶栏留作后续（→ 见下面 2026-11-18 那条）。
  3. **tab 条用横向滚动**，没有 `⋯` 溢出菜单（省掉测量与变宽计算）；首页 chip 固定在左端。
  4. **⌘1–6 的空间关系未变**：导航组在顶栏 `right` 槽（priority 5），`tab-actions` 在 `center` 槽（priority 7），
     两槽互不挤占，`TopBarLayout` 只降级 `center`。所以列表 tab 里 ⌘1–6 理论上仍可用（真机未复核）。
  5. 首页 tab 在最左常驻（`house` chip，不可关），用来兜底"tab 条打开着怎么回入口网格"。
  影响：`RightSidebarManager` / `RightSidebarView` / `RightSidebarTabStrip`(新) / `SidebarHomeView`(新) /
  `BrowsePanelView`（改为 `PanelTabView`）/ `DocumentTabView`(新) / `RightSidebarTabActions`(新) /
  `DocumentListView` / `BookshelfView` / `PageHolders` / `DocumentSelectionCoordinator` / `ArtifactOpenCoordinator` /
  `BrowserToolProvider` / `BrowserFocus` / `TopBarView` / `ContentView` / `xHelperMac/App.swift`
- 2026-11-18 修补（评审后 + 真机反馈）：
  1. **tab 条尾部 `+` 删除**：新空白页仍有三个入口（⌘T / 首页「浏览器」卡 / 顶栏 `browser-actions` 的 `+`）；
     分屏右窗格那颗 `+` 保留（窗格内唯一入口）。
  2. **`PanelTabView` / `SidebarHomeView` 不再持有 `baseURL`/`token` 字符串**：tab 内容只建一次，
     本地后端重启会换 token（`DeviceManager.token` 是 `@Published`），改成持 `DeviceManager` 并实时取。
  3. `tab-actions` 的多选按钮按面板补回 `disabled`（空列表不可点），书架导入中显示沙漏并禁用。
     （顶栏按钮状态随注册表刷新，导入中的图标切换可能有几十 ms 延迟。）
  4. **tab 条加「全部关闭」**（首页 chip 右边，无 tab 时不显示）：关掉网页/灵阅/工具/列表/文档/书并回首页。
     有意不做两件事——不保留 ⌘⇧T 恢复栈（重置语义）；不碰 Agent 工作区标签
     （走 `BrowserToolProvider.closeAllUserTabs`，`performCloseAll(skipAgentTabs:)` 过滤 agent session）。
     有下载进行中时先弹一次确认条：确认后才关并回首页，取消则什么都不关（收尾都在 completion 里）。
- 2026-11-23 tab 拖拽命中区改为整条 + 插入线（单栏与分屏两条窗格 tab 条一致）：
  原先 `.dropDestination` 挂在每颗胶囊上，tab 之间的缝和末尾空白都是死区，系统高亮只在压中胶囊那一下出现，
  看起来“时灵时不灵”。现改为整条 `ScrollView` 一个 drop 区，按指针 x 与每颗 chip 中线算插入槽（0 = 最前），
  拖拽中画 2pt `appAccent` 插入线；首页 / 全部关闭两颗按钮不接 drop。重排改为插槽语义
  （`moveTab(from:toSlot:)` / `moveTabInLeftPane` / `moveTabInRightPane`），同时修掉旧实现“向右拖多走一位”的偏移。
  分屏两条窗格 tab 条共用同一套修饰器（`TabStripDropTarget.swift`），左窗格只重排左组、右窗格只重排 `splitTabIds`。
  有意不做：跨窗格拖拽（仍走右键「移到右/左窗格」）、拖拽中自动横向滚动。
  影响：`Shared/Views/TabStripDropTarget.swift`(新) / `RightSidebarTabReorder.swift`(新) /
  `RightSidebarTabStrip.swift` / `RightSidebarView.swift` / `RightSidebarManager.swift` /
  `client/xHelper/Package.swift` + `Tests/RightSidebarTabReorderCoreTests`。
- 2026-11-23 tab 条右键末条按被右键的 tab 分流：
  原条件看的是「侧栏里有没有任意网页 tab」（`tabs.contains(where: { $0.kind == .web })`），
  于是在账单/灵阅/文档这种 tab 上右键也会冒出「退出浏览器（关闭全部标签）」，且点了会把 Agent 工作区标签一起关掉。
  现改为：网页 tab 保留「退出浏览器（关闭全部标签）」走 `exitBrowser`
  （语义见 `html-artifact/design.md` 2026-10-31 那条：连灵阅/工具页一起关）；其余 tab 显示「关闭全部标签」走
  `manager.closeAllTabs()`（与 tab 条左端 ✕ 同一入口，关掉文档/书/列表，保留 Agent 标签，有下载时走确认条）。
  那条旧条件一并删掉 —— 末条不再依赖「有没有网页 tab」；菜单只能从非首页 chip 打开，所以不另补空集守卫。
  影响：`Shared/Views/RightSidebarTabStrip.swift`。
- 已知遗留：`manager → tabs → AnyView → 视图 → manager` 存在强引用环（manager 生命周期 = 登录会话，
  登出时少回收一次，量级几 MB）；删除文档时其详情 tab 不会自动关（再激活会拉到 404）。
- 2026-11-18 面板挂载闸门：`PanelTabView` 加 210ms 稳定期（`isSettled`，比 200ms 的连点间隔多一帧余量），切到面板后 210ms 内被切走就
  一个请求都不发（内容里的 `.task` 根本不跑）。快速连点面板不再把每个中间面板的列表/标签/统计请求打到服务器；
  代价是单进面板首屏多等 ≤210ms（期间显示小转圈）。数据还在 30s 缓存期内的面板（灵阅/文档/账单）直接放行，不等闸门。
  `.onReceive(.sidebarPanelAction)` 挂在闸门外面：闸门窗口里点顶栏刷新/多选不能把事件丢掉。首页/其它 tab 不受影响。
- 2026-11-18 书阅读页动作上移顶栏（上面第 2 条偏离的后续）：
  `BookReaderView` 删掉内容区页头行（`‹书架 / 书名·节标题`），回书架 = 点 tab 条上的「书架」tab；
  上一节/下一节/目录/书签/查找/批注/设置注册成 `book-actions-<bookId>` 组（`center` 槽，priority 8，
  `visible` = 右栏前台正停在这本书的 tab，保活的其它书 tab 不露按钮），排不下自动进 `⋯`。
  内容区只留界面本身：查找栏、Aa 弹层仍画在内容区，开关改成 `BookReaderController.findOpen` / `settingsOpen`。
  ⌘D / ⌘F / ⌘⇧A / ⌥⌘←→↑↓ 全部挂内容区隐形按钮（只有本书 tab 前台时挂载）——
  顶栏按钮上的快捷键在窄窗降级进 `⋯` 时会丢，且保活的多本书 tab 会重复注册同一组键。
  影响：`Shared/Views/Books/BookReaderView.swift` / `Shared/ViewModels/BookReaderController.swift` /
  `Shared/Views/ContentView.swift`（内容工厂传 `manager`、去掉 `onBack`）。
  影响：`BrowsePanelView.swift`（`PanelTabView`）、`PageHolders.swift`（去掉与子列表重复的入口 `.task`）、
  `ArtifactListView.swift` / `BillListView.swift`（入口改 `loadIfStale()`）、
  `ArtifactViewModel.swift` / `BillViewModel.swift` / `DocumentViewModel.swift`（30s 面板缓存，见 `right-sidebar-home` 同日条目）。
- 2026-11-18 tab 快捷键（⌃1–9）+ ⌘W 回归修复：
  - 新增 ⌃1–8 跳第 N 个 tab（首页算第 1 位）、⌃9 = 最后一个，越界不动；`⌘⇧[ / ]` 与它一起加
    `rightSidebar.isOpen` 门槛（侧栏收起时不再盲切看不见的 tab）。跳转后 tab 条用 `ScrollViewReader`
    把激活 chip 滚进视野（`anchor` 不指定 = 只在需要时最小滚动，已可见则不动）。
  - **⌘W 不再看键盘焦点**：`89b4386d` 加的 `!ChatInputFocus.shared.isFocused` 会在焦点落到非 SwiftUI
    视图后永久为真，把非网页 tab 的关闭路径堵死；同时删掉网页分支里的 `BrowserFocus.isFocused()` 内层判定，
    统一走 `BrowserToolProvider.closeTab(id)`。见 `docs/bugs/070`。
  - 有意不加的两套：⌘⇧←/→（会吞掉文本框「选中到行首/行尾」）、⌘⌥←/→ 与 ⌃⇥（书阅读页 `⌘⌥←→↑↓` 翻章冲突；
    ⌃⇥ 只是第三组同义键，且 `Tab` 还被 L3 工具确认无条件占用）。
  - 影响：`xHelperMac/App.swift` / `xHelperMac/ShortcutGuideView.swift` / `Shared/Views/RightSidebarManager.swift` /
    `Shared/Views/RightSidebarTabStrip.swift` / `Shared/Services/BrowserFocus.swift`（诊断加 `chatInput=`）/
    `Shared/Services/AppShortcutBridge.swift`（注释清单）。
- 2026-11-24 tab chip 的关闭叉改为常驻：`TabChipView` 的 × 原来按 `hovering` 插入/移除，
  按钮 14pt + 尾内边距 5↔9 一起变，chip 又靠 `fixedSize` 自适应 → 悬停时整颗 chip 变宽、右边所有 tab 跟着移。
  现改为 `canClose` 时恒显示、尾内边距恒为 5，并删掉 `hovering` 状态与 `.onHover`（不再需要悬停态）。
  `canClose == false`（下载中锁定的唯一 tab）仍不显示叉、不占位。影响：`Shared/Views/RightSidebarTabStrip.swift`。

- 2026-12-06：设置页「内容与工具」删除，功能入口改为右栏首页右下角「更多」菜单；
  `HomeMoreMenu` 统一处理面板（记忆/事件/智能体/看板/备忘）与 sheet（归档/诊断/快捷键/画像）。

- 2027-01-02：服务端详情 tab 激活回源约定（见 `docs/design/right-sidebar-detail-refresh/design.md`）——文档 / 灵阅详情 tab 在可见 / 激活（含重挂载）时按自己的 id 回源一次（共享 `onTabActivated` + `RightSidebarManager.isTabDisplayed`）；书阅读 / 网页 / 列表面板不接（书是本地文件无聊天写路径、网页状态归浏览器会话、列表沿用 30s TTL + stale pill）。**新增服务端详情 tab 必须接入激活回源**，防止统一 tab 重构后非激活清 `openDocument` 导致切回永不刷新。影响：`Shared/Views/{RightSidebarTabActivation,RightSidebarRefreshCore,RightSidebarManager,DocumentTabView,DocumentListView,ArtifactDetailView}.swift`、`Shared/ViewModels/DocumentViewModel.swift`、`Shared/Services/ArtifactOpenCoordinator.swift`。
