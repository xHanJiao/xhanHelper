# 浏览器无痕模式（macOS）

> 2026-12-27 · 状态：**已定稿**（reviewer 两轮评审 `VERDICT: 可开工`，P1 已并入本文）
> 相关：`../overflow-collapse/design.md`（顶栏溢出）、`../right-sidebar-unified-tabs/`（右栏 tab 条）、`docs/bugs/078`（CEF 消息泵）
> 本文只做 macOS 右栏浏览器。聊天里的「无痕会话（ephemeral）」是另一功能，互不影响。

估算（开工）：5 面 / 3 缝（2 条需先建 CEF 探针）/ 2 次真机往返 / 2 个待拍决定 · ~4–7h
估算（定稿）：5 面 / 3 缝（2 条探针）/ 2 次真机往返 / 0 个待拍决定 · ~5–8h（评审后补：agent 拆链、本地 fixture 探针、WK store 断言）

## 一句话

在顶栏浏览器按钮组里加一颗眼镜按钮，新开一个**与普通 tab 完全隔离、只在内存里**的无痕 tab；关掉最后一个无痕 tab 数据即消失。数据语义对标 Chrome，**不新建窗口**——无痕 tab 和普通 tab 混排在右栏 tab 条里（方案 A：无痕 tab 显示眼镜图标）。

## 已拍板的 UI 与文案

来源：`client/xHelper/scripts/snapshot-incognito.{sh,swift}` 渲染的候选（浅/深两套），用户已选：

1. **顶栏按钮**：浏览器操作组最右（`history` 之后）新增 `eyeglasses` 图标，仅 `#if os(macOS)` 注册。未激活与其它按钮一致；**当前激活 tab 是无痕时仅图标变主题色（`XHColor.appAccent`），不加底圈**。hover 仍是普通淡圈。`help` 随状态：`无痕模式` / `无痕模式（当前）`。收进 `⋯` 时菜单行同文案。
2. **右栏 tab 条（方案 A）**：无痕 tab 固定显示 `eyeglasses`（主题色）替代 favicon/地球，**不加「无痕」文字小标**；普通 tab 不变。
3. **地址栏（候选 3）**：无痕 tab 时地址栏最右（`bookmarkButton` 之后）常驻一颗 `eyeglasses` 主题色图标（22×22，`accessibilityIdentifier = browser.incognitoIndicator`，help「无痕模式」）；占位文案与锁图标不动。
4. **无痕新标签页**（真 HTML，随 `incognitoNewTabPageHTML()`）：深灰底 `#202124`（不跟浅色主题，对标 Chrome），眼镜 SVG + 标题「您已进入无痕模式」+ 三条说明 + 分隔线下一句：
   - 不会保存您的浏览记录、Cookie 和网站数据
   - 网站、您的雇主或学校以及您的互联网服务提供商仍可能看到您的活动
   - 下载的文件和收藏会保留在此设备上
   - 关闭所有无痕标签页后，此会话的 Cookie 与网站数据会被清除。
5. **「清除浏览数据」确认框**（当前激活 tab 是无痕时）：标题/按钮不变，正文换为「将清除无痕会话中的 Cookie 与网页缓存，不影响普通标签页。关闭所有无痕标签页也会自动清除。」普通 tab 下仍为原文案。

不新增其它 UI：不动窗口主题/底图/右栏卡片；历史、收藏、下载、配置面板样式不变；tab 右键菜单不加新项。

## 行为规格

### 入口与激活
- 顶栏无痕按钮每次点击都新开一个无痕 tab 并激活（不是开关）；当前 tab 为无痕时按钮图标亮主题色。
- 无痕 tab 与普通 tab 混排在右栏 tab 条；仅 macOS 有入口，iOS 无按钮、不可达。

### 会话隔离与生命周期
- 所有无痕 tab 共享**同一份内存会话**（cookie / localStorage / IndexedDB / HTTP 缓存 / 登录态 / service worker 等），彼此可共享登录态。
- 与普通 profile **双向隔离**：普通 tab 看不到无痕写入的数据，反之亦然；同一站点两边可分别登录不同账号。
- 数据只在内存：**关掉最后一个无痕 tab** 即销毁会话（App 退出同理）；再开无痕是全新会话。只关掉一部分无痕 tab 时，剩余无痕 tab 保持会话。
- 引擎兜底（WK：PDF / 本地文件 / CEF 起不来）的无痕 tab 同样走非持久 store，隔离口径一致。

### 传播：新 tab 跟随 opener
在无痕 tab 里，以下操作开出的新 tab 都是无痕（沿用同一无痕会话）；普通 tab 发出的都是普通；agent 工具开出的 tab 永远普通：
- 页内 `target=_blank` / `window.open` 弹窗（WK 与 CEF 两条链路）
- `noopener` 跳转（`onNoTargetNavigation`）
- 点击收藏夹栏、收藏面板、历史面板、浏览面板历史快捷条目
- 地址栏输入（页内导航）、地址栏 file: 兜底新 tab、视频提示条「用兼容引擎打开」
- 当前无痕上下文里点「+」：顶栏 `+`、分屏右窗格 `+`、浏览面板首页「浏览器」卡的空白页入口、Cmd+T（`App.swift` 走 `openBlankTab(incognito: preferredNewTabIncognito)`）
- 空白 tab 首次导航触发换内核（`swapBlankTabEngine`）：同一 tab 重建页面后仍是无痕
- CEF 右键「用百度搜索选中文字」
- 工具页（历史/收藏面板）激活时原网页 tab 被 `deselectTab()` 清空 `activeTabId`，用「最近一个激活网页 tab 的无痕态」作为默认（`preferredNewTabIncognito`）。**所有无具体来源页的用户入口统一用它**：顶栏 `+`、分屏 `+`、历史/收藏面板、浏览面板首页历史快捷与「浏览器」卡、本地文件面板。没有无痕 tab 残留时 `preferredNewTabIncognito` 必须归 `false`（`syncIncognitoSession` 在无痕 tab 数归零时重置 `lastActiveWebTabIncognito`）。


### 记录与数据
- 无痕 tab **不写** `HistoryStore`、不抓 favicon（不污染全局 favicon 缓存）。
- 地址栏建议在无痕 tab 下**不提示历史**，只提示收藏（对标 Chrome）。
- 新标签页用无痕说明页（静态 HTML），**不读历史推荐**。
- 下载文件、下载记录、收藏照常保留（Chrome 口径）；CEF 下载读 cookie 改为按该 browser 的 RequestContext 取（无痕下载用无痕会话 cookie，不借用普通登录态）。
- 无痕 tab **不进** Cmd+Shift+T 恢复栈（`closedStack` 条目没有无痕标记，不恢复）；用户「全部关闭 / 退出浏览器」一并关闭无痕 tab 并结束会话（与 agent 的 close 区分，见下）。
- 「清除浏览数据」：当前 tab 无痕时只清无痕会话（CEF `clearIncognitoData` + WK 非持久 store `removeData`），普通会话不动；普通 tab 仍清全局。局限与现有口径一致：不清 CEF localStorage/IndexedDB（靠关完无痕 tab 释放 context 真正清空）。历史面板的「清缓存」按钮（`HistoryPanelView.clearCache`）在无痕上下文里改为清无痕 WK store，不碰默认 store。

### Agent 隔离（推荐方案，已定）
- agent 的 `list_tabs` 不出现无痕 tab；`activeTabId` 指向无痕时返回空串；任何以无痕 tab 为目标的读/写/交互/导航工具统一拒绝。
- agent 不能 `switch_tab` / `close_tab` 到无痕 tab；`agent_browser_close` 不清无痕 tab。
- `download` 的来源页是无痕（且无显式 agent tab）时拒绝，避免借用无痕 cookie。
- 理由：agent 读到的页面内容会进入聊天/工具结果，破坏无痕承诺。

### 不改变
普通 tab 全部行为；右栏 tab 排序/分屏/保活/媒体面板；「清除浏览数据」普通模式下清两个内核；现有聊天无痕会话。

### 明确不做（不扩范围）
独立无痕窗口 UI、iOS 入口、per-site 扩展控制、把无痕下载记录与普通记录分栏、恢复已关闭无痕 tab、无痕会话跨重启。

## 技术方案

### 1. CEF 层（`client/xHelper/xHelperMac/CEF/CefBridge.{h,mm}`）

- `XHCefRuntime` 新增：
  - `+ (BOOL)beginIncognitoSession`：`g_cef_ready` 才可用；已存在直接 YES；否则 `CefRequestContextSettings s; s.cache_path = "";`（CEF 头文件：空 cache_path = incognito / in-memory，仅 installation 级数据落 `root_cache_path`），`g_incognito_context = CefRequestContext::CreateContext(s, nullptr)`。失败打日志返回 NO。
  - `+ (void)endIncognitoSession`：`g_incognito_context = nullptr`。仍存活的无痕 browser 自带引用，不会被打断；内存数据在最后一个引用释放时销毁。
  - `+ (void)clearIncognitoDataWithCompletion:`：用 `g_incognito_context->GetCookieManager(nullptr)` + context 的 `ClearHttpCache`。
  - 静态 `CefRefPtr<CefRequestContext> g_incognito_context`，**只在主线程（CEF UI 线程）读写**（Swift 侧 `@MainActor` 调用）。
- 抽出 `static void XHCefClearData(manager, context, completion)`：现有全局清数据逻辑参数化，全局/无痕共用（含 5s 兜底与只回调一次）。
- `XHCefBrowserView`：
  - 新 `- initWithFrame:URLString:incognito:`；旧 `initWithFrame:URLString:` 转发 `incognito:NO`（探针/裸窗口不受影响）；ivar `BOOL _incognito`。
  - `createBrowserIfNeeded`：`_incognito` 时取 `g_incognito_context` 传给 `CefBrowserHost::CreateBrowser(..., context)`；若 context 为空 → `NSLog` 并不创建（**绝不静默落到普通 profile**，由 Swift 侧降级 WK）。
  - 弹窗（`OnBeforePopup` 返回 false，CEF 自建）按 CEF 文档继承 opener 的 request context，无需额外传；只在 Swift 侧把 opener 的「是否无痕」传给新 tab。
  - `cookiesForURLString:`：`_browser->GetHost()->GetRequestContext()->GetCookieManager(nullptr)`，不再固定 `GetGlobalManager`（普通 tab 的 context 就是 global，等价；无痕 tab 得到无痕 cookie）。

### 2. WK 兜底（`Shared/Services/BrowserPage.swift`）

- `BrowserPage` 协议新增 `var isIncognito: Bool { get }`。
- `WKPage.isIncognito`：`!webView.configuration.websiteDataStore.isPersistent`（派生，弹窗继承 opener 的 configuration 自动一致）。
- `CefPage` 增 `let isIncognito`：`init(url:incognito:)` 透传 `XHCefBrowserView(... incognito:)`；`init(popupView:url:incognito:)`。
- provider `incognitoWKStore`：`incognitoWKDataStore()` 懒建 `WKWebsiteDataStore.nonPersistent()` 并持有一份，所有无痕 WK tab / 弹窗共用。

### 3. Tab 模型与生命周期（`Shared/Tools/BrowserToolProvider.swift`）

- `TabSession.isIncognito`（`init(page:)` 取 `page.isIncognito`）；`TabSession(engine:incognito:)` / `TabSession(engine:configuration:incognito:)`。WK 弹窗若继承来的 `configuration.websiteDataStore.isPersistent == true`（理论不该发生），在 `openPopupTab` 显式换成共享非持久 store，不靠隐式拷贝。
- `makePage(engine:configuration:incognito:)`：CEF 路径先 `initialize`，`incognito` 时再 `beginIncognitoSession()` 成功才造 `CefPage(url:nil, incognito:true)`；失败则降级 `WKPage`（configuration 已带 nonPersistent store）并打日志；`initialize` 失败沿用原逻辑（`cefInitFailed` + toast）。
- 生命周期（单点）：`BrowserToolProvider.tabs` 加 `didSet { syncIncognitoSession() }`；`syncIncognitoSession()`：还有无痕 tab → `XHCefRuntime.beginIncognitoSession()`（幂等）；没有 → `endIncognitoSession()` + `incognitoWKStore = nil` + `lastActiveWebTabIncognito = false`。创建页面时上下文/store 已提前准备好（`makePage` / `TabSession(engine:incognito:)`），didSet 只负责收尾。`swapBlankTabEngine` 是替换同一 `tabId`（单次 didSet，无痕项不短暂消失），仍需显式建 `TabSession(engine:, incognito: old.isIncognito)`。
- 默认继承上下文：`lastActiveWebTabIncognito` 在 `switchActiveTab(to:)`（`to != nil`）更新；`preferredNewTabIncognito = activeSession?.isIncognito ?? lastActiveWebTabIncognito`。
- `openURL(..., incognito: Bool = false)`；`presentTab(... incognito:)` → `RightSidebarManager.openTab(... isIncognito:)`；`openBlankTab(intoRight:incognito:)`。
- 调用点传播表：

| 入口 | 传法 |
|---|---|
| 顶栏无痕按钮 | `openBlankTab(incognito: true)` |
| 顶栏 `+`（`registerBrowserGroups`，2587）/ 分屏右窗格 `+`（`RightSidebarView.swift:205`）/ 浏览面板首页「浏览器」卡（`SidebarHomeView.swift:137`） | `openBlankTab(incognito: preferredNewTabIncognito)`（分屏传 `intoRight: true`；右窗格 `+` 优先按右窗格激活 tab 的无痕态） |
| `enterBrowser()`（无 tab 时兜底开页） | `openBlankTab()`（无 tab ⇒ `preferredNewTabIncognito == false`，普通） |
| WK `onNewWindowRequest`（三处） | `openPopupTab(..., incognito: session.isIncognito)`；弹窗直通 JS 确认回调捕获同一值 |
| CEF `adoptCefPopupPage` | `CefPage(popupView:url:incognito: opener?.isIncognito ?? false)` |
| `onNoTargetNavigation` | `openURL(..., incognito: session.isIncognito)` |
| `openBookmark(_:from:)` | 空白页就地 load；新 tab 带 page 所属 session 的无痕态（无 page 用 `preferredNewTabIncognito`）；非 http(s) 分支同 |
| 收藏面板 / 历史面板 / SidebarHomeView 历史快捷 | `openURL(url, incognito: preferredNewTabIncognito)` |
| 本地文件面板 / CEF 右键搜索 | `preferredNewTabIncognito` / `cefPage.isIncognito` |
| 地址栏 file: / 视频提示条换引擎 | `page.isIncognito` |
| `swapBlankTabEngine` | `TabSession(engine: engine, incognito: old.isIncognito)` |
| agent `handleOpen` / `restoreLastClosedTab` / `testBridgeOpenURL` | 永远普通（不传或默认 false） |
| 兼容引擎页内右键「用X搜索」（`AppBrowserWebView.swift:29`，它本身就是 compat 页的 WKWebView） | `incognito: !configuration.websiteDataStore.isPersistent`（按该页自身隔离态，精确到分屏/后台页） |

### 4. 记录与数据

- `handleNavigation`：`session.isIncognito` 时跳过 `HistoryStore.shared.record` 与 `refreshFavicon`；host/标题更新保留。
- `BrowserTabView.updateSuggestions`：`!page.isIncognito` 才合并历史建议（收藏照旧）。
- `incognitoNewTabPageHTML()` 静态 HTML（文案见上）；`openBlankTab` 按 `incognito` 选它或 `newTabPageHTML()`。
- `performCloseTab`：`!session.isIncognito` 才 `closedStack.append`；`handleCloseTab` 增 `allowIncognito: Bool = false`。**必须逐个调用点确认**：UI 路径 `closeActiveTab()`（2838）、`closeTab(_:)`（2862，覆盖侧栏 × / 右键菜单 / `pageClosedExternally`）显式传 `allowIncognito: true`；agent `runExecute` 用默认 false。漏一处会导致 Cmd+W / 页面自关关不掉无痕 tab。
- 清数据：`clearBrowsingData()` / `clearBrowsingDataNow()` 用 `preferredNewTabIncognito` 判无痕（覆盖面板激活 `activeTabId=nil` 的测试桥路径）；无痕时只清无痕——WK 用 `incognitoWKStore`（无痕会话期间随首个无痕 tab 建立，关完最后一个置 nil；若为 nil 则 WK 部分 no-op，绝不回落默认 store）+ CEF `clearIncognitoDataWithCompletion:`（`g_incognito_context == nil` 直接回调），普通保持全局。`HistoryPanelView.clearCache()` 在 `preferredNewTabIncognito` 时：`incognitoWKStore` 非 nil 清它，nil 则 no-op（别清默认 store）；否则仍清 `.default()`。

### 5. UI

- `TopBarRegistry.TopBarButton` 新增 `isActive: () -> Bool`（默认 `{ false }`）；`TopBarView` 的 `CapsuleIcon` 新增 `isActive`（accent 图标色，无底），`CapsuleButton` 透传；探针副本（`interactive == false`）也传 `button.isActive()`。`TopBarLayout` 宽度账按按钮个数算，多一颗无需改账本，只是更容易被收进 `⋯`。
- `BrowserToolProvider.registerBrowserGroups`：`#if os(macOS)` 在 `buttons` 末尾 append `incognito` 按钮（id `incognito`）。
- `RightSidebarTab` 新增 `isIncognito: Bool = false`；`openTab(... isIncognito:)`；`RightSidebarTabStrip`：`favicon(for:)` 对无痕返回 nil；`TabChipView.icon` 无痕固定眼镜（accent）。
- `BrowserTabView.addressBarRow` 末尾条件显示 incognito indicator；建议过滤见 §4。
- `RightSidebarView.faviconView(_:)`（分屏 tab 条，124 行）同样对无痕显示眼镜而不是 favicon（与 `RightSidebarTabStrip` 同款）。

### 6. Agent 隔离

- `runExecute` 目标 session 解析后统一 gate：`session.isIncognito` → `serverError`（覆盖所有读/写/交互/导航工具）。注意 `owner == nil` 时落到 `activeSession` 的路径也要经过这道 gate。
- `tabInfoList` 过滤无痕；`handleListTabs` 的 `activeTabId` 若指向无痕返回空串。
- `handleSwitchTab` 拒绝无痕目标（含 `owner != nil` 分支，别去 `touchAgentTab`）；`sessionForAgent` 排除无痕。
- `shouldElevateToL3` / ChatViewModel 确认条：目标 tab 是无痕时直接按"不需要确认"处理（执行层会拒绝，别弹无意义的确认条）。
- `handleCloseTab`：`session.isIncognito && !allowIncognito` → 拒绝；UI 路径传 `allowIncognito: true`（见 §4 调用点清单）。
- **`handleClose` 与「退出浏览器」拆链**：
  - `handleClose(owner:)` 仍是 agent 入口：`owner != nil` 只关自己 owner 的 tab（无痕 tab owner 恒 nil，天然不进）；`owner == nil` 时 **`ids` / `downloading` / `count` 三处都排除无痕**（含 2207 的下载判断与 2217/2230 的返回计数只计实际关闭数），存在无痕 tab 时下载确认回调与直达分支都走 `performCloseAll(skipIncognito: true)`，**不再调 `performCloseAll()`**。
  - `performCloseAll(skipIncognito: true)`：循环跳过无痕 → `tabs = tabs.filter { $0.value.isIncognito }` → `pendingHandoff`/`lastAgentTabByOwner` 收窄到保留的 ids → 保留 `closedStack` 已有条目 → **收尾按 `rightSidebar?.activeTabId` 调和**：`rightSidebar.closeTab` 关激活普通页时会自动选中首个 `.web`（可能是保留的无痕 tab）并 `selectTab` 写 provider 的 `activeTabId`；若它选中了保留的无痕 tab，`switchActiveTab(to: 该 id)`（保留会话、顶栏按钮保持高亮），否则 `switchActiveTab(to: nil)`（避免 browser 组显形但 `activeSession == nil`）。artifact/tool 页仍照旧关。
  - `exitBrowser()`（用户 UI「退出浏览器」）不再走 `handleClose(owner:)`：抽出 `presentCloseAllConfirmation` 公共确认后直接 `performCloseAll()`，无痕 tab 一并关闭、会话结束。
- `handleDownload`：`owner.flatMap { sessionForAgent(...) } ?? activeSession` 解析出的 `srcSession?.isIncognito == true` → 拒绝（覆盖 `owner == nil` 回落到无痕激活页）；**显式 `tabId` 指向无痕 tab 时直接拒绝**（不能因 `sessionForAgent` 返回 nil 而回落到普通 activeSession）。
- `needsUserTabGrant` / `tabIsUserOwned` 对 `isIncognito` tab 返回 `false`（无痕 tab owner 为 nil，否则 `ChatViewModel+ClientTools` 仍会先弹确认条才被执行层拒绝）。
- `handleCloseTab` 的无痕判定放在 owner / reflection 分支之前（先拒绝再谈归属）。

### 改动文件

| 文件 | 内容 |
|---|---|
| `xHelperMac/CEF/CefBridge.h/.mm` | 无痕 context 生命周期、CreateBrowser context、per-browser cookie manager、清无痕数据 |
| `Shared/Services/BrowserPage.swift` | 协议 `isIncognito`、WKPage/CefPage |
| `Shared/Tools/BrowserToolProvider.swift` | TabSession/生命周期/传播/历史/恢复栈/清数据/顶栏按钮/agent 隔离/新标签页 HTML |
| `Shared/Views/RightSidebarManager.swift` | `RightSidebarTab.isIncognito`、`openTab` 参数 |
| `Shared/Views/RightSidebarTabStrip.swift` | 无痕图标 / favicon guard |
| `Shared/Views/BrowserTabView.swift` | 地址栏眼镜、无痕建议过滤、file:/换引擎传 incognito |
| `Shared/Services/TopBarRegistry.swift`、`Shared/Views/TopBarView.swift` | `TopBarButton.isActive`、Capsule 高亮色、探针副本 |
| `Shared/Views/HistoryPanelView.swift`、`BookmarkPanelView.swift`、`SidebarHomeView.swift` | 面板/首页开新 tab 用 `preferredNewTabIncognito`；历史面板 `clearCache` 无痕态清无痕 store |
| `Shared/Views/RightSidebarView.swift` | 分屏右窗格 `+` 继承无痕；`faviconView` 无痕显示眼镜 |
| `Shared/Tools/BrowserIncognitoPolicy.swift`、`Package.swift`、`Tests/BrowserIncognitoPolicyCoreTests/` | 纯逻辑策略（历史记录/建议过滤/清缓存目标 store）+ SwiftPM 单测 |
| `Shared/Services/XHTestBridge.swift`、`scripts/uitest/targets/xhan_helper/state_adapter.py` | DEBUG 快照补 `browser.can_restore_tab` / `browser.incognito_wk_store` / tab `incognito` |
| `scripts/snapshot-incognito.{sh,swift}` | UI 候选离屏渲染 |
| `xHelperMac/CEF/CefSmokeWindow.swift` + `xHelperMac/App.swift` + `scripts/cef-regression.sh` | 新增无痕隔离探针（`--cef-incognito-probe=<url>`，本地 HTTP fixture，见测试计划） |
| `scripts/uitest/tests/xhan_helper/test_browser_incognito.py`、`targets/xhan_helper/cef_incognito.cjs`、`config.py`、`baseline/{suite.json,coverage.md}`、`CASES.md` | UITest 8 条 + CDP 探针 + 目录/基线更新 |

## 风险与取舍

1. **CEF 弹窗继承 context**：CEF 头文件明文（`cef_request_context.h:99-101`）保证 `window.open` / targeted links 与 opener 共享 request context——**已核实，不是推测**；仍由探针 T6/T7 兜底回归。`CreateBrowser` 的 `request_context` 参数位见 `cef_browser.h:299-303`，`CreateContext(settings, handler)` 见 `cef_request_context.h:121-123`。
2. **context 释放时序**：关最后一个无痕 tab 立刻 `endIncognitoSession()`；旧 browser 仍持引用直至 `OnBeforeClose`，但不再被新会话使用；立刻再开无痕会得到全新 context（符合 Chrome）。所有调用都在主线程（CEF external message pump 也在主线程 = CEF UI 线程）。`CreateContext` 头文件未标线程限制，调用点均 `@MainActor`。
3. **顶栏宽度**：`TopBarWidthModel` 按钮数是渲染时从 registry 动态数的（`TopBarView.swift` `widthModel`），`TopBarLayoutCoreTests` 只按传入 count 断言——多一颗按钮不破单测；只同步注释里「浏览器 7 键」→ 9 键。窄窗更早进 `⋯`（符合 overflow-collapse 规则）。
4. **`tabs` didSet**：所有增删都走 `tabs` 属性（主线程）；初始化期间（`= [:]`）不触发。若后续有原地修改 `tabs[id]` 不增删无痕 tab，`syncIncognitoSession` 幂等无副作用。`swapBlankTabEngine` 替换同 tab 不短暂消失（见 §3）。
5. **下载记录**：全局保留（Chrome 口径），无痕下载过的 URL 会留在下载记录里；如后续要分离另开需求。
6. **清数据局限**：复用现有「只清 cookie + HTTP 缓存」口径；无痕 context 的真正清空靠关闭会话。
7. **WK 非持久 store 的配额**：WK 只是兜底（PDF/本地文件/CEF 起不来）；CEF 是主路径。`WKWebsiteDataStore.nonPersistent()` 每次调用返回新 store，所以必须由 provider 持有一份共享（见 §2/§3）。
8. **`cookiesForURLString` 早退**：现有开头已有 `!_browser` 早退（`CefBridge.mm:2003`），取 `GetRequestContext()->GetCookieManager(nullptr)` 的代码必须放在该守卫之后。普通 tab 的 context 是 global，`GetGlobalManager` 文档等价于 global context 的 cookie manager（`cef_cookie.h:58-63`），行为不变。
9. **CEF 探针成本**：`cef-regression.sh` 现有探针依赖外网 httpbin；无痕隔离需要同源 HTTP（cookie/localStorage 在 `data:` 上不可用）→ 脚本起本地 `python3 -m http.server` + 临时 fixture 目录（见测试计划），比原估多一小步。

## 测试计划

分层：SwiftPM / UITest（`uitestd`）/ CEF 探针（`scripts/cef-regression.sh`）/ 真机手动（用户 ⌘B）。

### 用例表

| # | 用例 | 预期 | 层次 |
|---|---|---|---|
| T1 | 按钮显隐 | 激活网页 tab 时出现无痕按钮；灵阅/面板 tab 不出现；iOS 不出现 | UITest |
| T2 | 点击无痕按钮 | 新建并激活一个无痕 tab；tab 条显示眼镜图标；地址栏右端出现眼镜；页面是新标签页说明页（无历史快捷站） | UITest |
| T3 | 重复点击 | 再建一个无痕 tab，两者同一会话 | UITest + 探针 |
| T4 | 双向隔离 | 普通 tab 写 cookie/localStorage → 无痕 tab 读不到；无痕写 → 普通读不到；同站两边可不同账号 | CEF 探针 |
| T5 | 会话共享 | 无痕 A 写 cookie/localStorage → 无痕 B 可见 | CEF 探针 |
| T6 | `target=_blank` 继承 | 无痕 tab 点 `target=_blank` → 新 tab 无痕且同会话；普通 tab 点 → 普通 | CEF 探针 + UITest |
| T7 | `window.open` 继承 | 同上，且 `window.opener` 仍在 | CEF 探针 + 真机 |
| T8 | `+` 继承 | 激活无痕时点 `+` → 新 tab 无痕；普通激活 → 普通 | UITest |
| T9 | 书签/历史/地址栏继承 | 无痕上下文里点收藏夹栏/收藏面板/历史面板/历史快捷/地址栏导航 → 新 tab 无痕；普通上下文 → 普通 | UITest |
| T10 | 空白页换内核 | 无痕空白 tab 输入会触发换 WK 内核的地址 → 仍是无痕（地址栏眼镜、隔离仍成立） | UITest + 真机 |
| T11 | 关最后一个即清 | 关掉最后一个无痕 tab 再开无痕：旧 cookie/localStorage 读不到；只关部分时剩余会话保留 | CEF 探针 + UITest |
| T12 | 不写历史 / 不抓 favicon | 无痕浏览后历史面板与 history.json 无记录；普通 tab 记录照常 | UITest + 真机 |
| T13 | 地址栏建议 | 无痕 tab 输入地址：无历史建议，收藏建议仍在 | 单测（若抽纯逻辑）/ UITest |
| T14 | 不进恢复栈 | 关无痕 tab 后 Cmd+Shift+T 不恢复；「全部关闭/退出浏览器」后会话结束 | UITest |
| T15 | 下载 cookie | 需要登录的下载在无痕 tab 用无痕 cookie（普通 tab 登录态不被借用）；文件与下载记录照常 | CEF 探针 + 真机 |
| T16 | 清除浏览数据 | 无痕 tab 下只清无痕（普通 tab 登录态不受影响）；普通 tab 下仍清全局 | UITest |
| T17 | agent 隔离 | agent `list_tabs` 看不到无痕 tab；对无痕 tabId 的 read/snapshot/click/close/switch 均报错；download 不借用无痕 cookie；`agent_browser_close` 不清无痕 tab | DEBUG test bridge 直接调 provider + 真机 agent 对话 |
| T18 | 回归 | 普通模式开 tab/弹窗/书签/历史/下载/清数据/Cmd+Shift+T 与改动前一致；PDF/本地文件走 WK | `uitestd --fast` 相关子集 + `cef-regression.sh` |
| T19 | 顶栏溢出 | 顶栏浏览器组多一颗后按既有宽度档位部分收进 `⋯`（无痕按钮在最后，最先被收）；既有 `TopBarLayoutCoreTests` 仍绿 | 单测（`swift test`）+ UITest |
| T20 | 其他「+」入口继承 | 分屏右窗格 `+`、浏览面板首页「浏览器」卡新标签页：无痕上下文下开无痕、普通上下文下开普通 | UITest |
| T21 | 历史面板清缓存 | 无痕上下文里点历史面板「清缓存」清的是无痕 WK store，不碰默认 store；离开无痕后正常 | 单测（store 选择分支）/ 真机 |
| T22 | 退出浏览器 / agent close | 用户「退出浏览器」关掉含无痕的全部 tab 且结束会话；agent `close` 在有下载/无下载两种情况下都不关无痕 tab，且残留无痕 tab 仍与顶栏高亮/`activeSession` 一致 | UITest + test bridge |
| T23 | 分屏无痕 tab | 无痕 tab 放进分屏右窗格仍显示眼镜图标、可关闭、关闭最后一个无痕 tab 会话照常结束 | UITest |

### 自动化落点
- **CEF 探针**（`CefSmokeWindow.swift` 新增 `--cef-incognito-probe=<url>`，`scripts/cef-regression.sh` 调起并判 JSON）：
  - `cef-regression.sh` 在脚本内起本地 fixture server（内嵌 `python3` 的 `http.server` 子类，**能发 `Set-Cookie` 响应头**；`python3 -m http.server` 不能发，不采用；trap 退出时 kill），端口通过 `--cef-incognito-probe=http://127.0.0.1:<port>/...` 传进探针（`open -n` 不继承 shell env）。fixture 提供页面：写/读 cookie（脚本与 `document.cookie` 两种）、写/读 localStorage、按钮触发 `window.open`、需登录的下载路径。
  - `CefSmokeWindow` 探针模式需**新接 `popupPageRequested` 宿主**（现有裸窗口没接，CEF 弹窗会被 drop 见 `CefBridge.mm:598-612`），把 popup view 装进探针窗口并等其加载完成。
  - 探针用真实 `XHCefBrowserView(incognito:)` 开普通 + 无痕两页，断言：普通写→无痕读不到；无痕写→普通读不到；两个无痕页共享；`window.open` 弹窗与 opener 同会话且 `window.opener` 存在；调用 `endIncognitoSession` 再 `beginIncognitoSession`（模拟关完最后一个再开）后旧 cookie/localStorage 读不到。结果与 `cef-regression.sh` 的 python check 对接口径一致。已按此实现：`App.swift` 接 `--cef-incognito-probe=<url>` → `CefSmokeWindow.runIncognitoProbe`（新增 popup 宿主 + `cdpEval` 带 `userGesture`），`cef-regression.sh` 起内嵌 python fixture server（`/set-cookie` 发 `Set-Cookie`/HttpOnly，`/popup`），失败不写回归戳。
  - 用 fixture 的需登录 URL 验证无痕页 `cookiesForURLString` 返回无痕 cookie（不混普通 cookie）。已覆盖（探针 `cookiesForURLString` 检查）。
  - WK 侧无独立 SwiftPM 单测（`WKPage` 依赖 App target，豁免）；`incognito_wk_store` 经 DEBUG 快照由 UITest 断言（无痕时为 true、关完最后一个为 false）。
- **UITest**（`client/xHelper/scripts/uitest/tests/xhan_helper/test_browser_incognito.py`，`CASES.md` 与 `baseline/suite.json` 已重生成）：8 条，覆盖 T1/T2/T7/T8/T9（收藏面板）/T11/T12/T14/T16/T17/T20/T22/T23 的界面路径（按钮显隐、tab 图标、地址栏眼镜、新标签页标题/文案、`+`/收藏面板继承、隔离/共享/清数据/关完重开、历史无记录、恢复栈、agent 隔离、清数据文案、退出浏览器、分屏 `+` 继承、owner=nil close 保留无痕并调和激活态）。页内读写走 CDP 探针 `cef_incognito.cjs`（只认现存页面，不 `new_page()`）。**未自动化**（交付列为手工/风险）：T10 空白 tab 换内核的地址栏路径、T9 其余入口（收藏夹栏/历史面板/历史快捷/地址栏）、T6 `target=_blank` 的 UITest 侧（CEF 探针已覆盖弹窗继承）、T15 实际下载、T12 favicon 断言。
- **DEBUG test bridge**：`XHTestBridge` 快照补 `can_restore_tab` / `incognito_wk_store` / tab `incognito`；UITest 经 `browser_tool` 直接断言 agent 侧隔离（`list_tabs` 过滤、对无痕 tabId 调 read/snapshot/switch/close/download 被拒、`agent_browser_close` 不清无痕）。
- **SwiftPM 单测**：`BrowserIncognitoPolicyCore` 已抽 `recordsHistory` / `includesHistorySuggestions` / `cacheClearTarget`，`swift test --filter BrowserIncognitoPolicyTests` 3 条断言（T12/T13/T21）。T19 顶栏宽度按既有 `TopBarLayoutCoreTests` 传入 count 断言，多一颗按钮不破单测，未新增断言。
- **真机手动**（用户 ⌘B + 实际网站）：Google/银行类真实登录在无痕与普通 tab 各登录不同账号；视频/扫码登录弹窗；清数据文案；历史面板/下载；agent 对话让 `list_tabs` 确认无痕不可见。
- **验收命令**：`$UITESTD submit --worktree . --only <新用例 nodeid> --wait --json`；`client/xHelper/scripts/cef-regression.sh`；改到的 Swift 纯逻辑 `cd client/xHelper && swift test`；CEF 宿主/ObjC++ 只能用户 ⌘B 真机验。
- CEF 宿主/`.mm` 改动无法 `swiftc -typecheck` 覆盖（按 AGENTS.md：只能真机 ⌘B）；Shared 改动用 AGENTS.md 的 `xcrun swiftc -typecheck` 双端自检（macOS + iOS，iOS 不注册无痕按钮但共享代码需编过）。

## 实施顺序（评审通过后）
1. CEF 桥（context 生命周期 / CreateBrowser / cookie / clear）→ 2. BrowserPage/TabSession/生命周期/传播 → 3. 记录与恢复栈 / 新标签页 → 4. UI（顶栏按钮、tab 条、地址栏）→ 5. 清数据与 agent 隔离 → 6. 探针 / UITest / 单测 → 7. 文档收尾与 AGENTS.md 影响记录。

## 评审修订记录（2026-12-27）

reviewer 子代理只读评审后已并入本文的修订：
- `handleClose(owner:)`（agent）与 `exitBrowser()`（用户）拆链：agent close 不关无痕 tab，用户退出关全部；`performCloseAll(skipIncognito:)` 明确残留无痕 tab 时各表的处理。
- `handleDownload` / `runExecute` 的 `owner == nil` 回落门禁写明；`handleSwitchTab` 的 owner 分支与 `shouldElevateToL3` / 确认条补拒绝/短路。
- `handleCloseTab` 的 UI 调用点列全（`closeActiveTab`、`closeTab`、`pageClosedExternally` 经 `closeTab`）。
- 传播表补齐：分屏右窗格 `+`、浏览面板首页「浏览器」卡、顶栏 `+` 统一 `preferredNewTabIncognito`；`RightSidebarView.faviconView` 无痕图标；`lastActiveWebTabIncognito` 在无痕 tab 归零时重置；`enterBrowser`/`AppBrowserWebView`/`testBridgeOpenURL` 明确普通。
- WK 弹窗 configuration 若继承到持久 store 显式替换；`swapBlankTabEngine` 显式传 `old.isIncognito`。
- `cookiesForURLString` 早退顺序；CEF 头文件已确认弹窗继承 context、`GetGlobalManager` ≡ global context cookie manager。
- 顶栏宽度账/单测不受多一颗按钮影响，仅同步注释；`RightSidebarView`/`HistoryPanelView.clearCache` 纳入改动。
- 测试计划：CEF 本地 HTTP fixture server、DEBUG test bridge 断言 agent 隔离、新增 T20–T22、双端 typecheck 说明。
- `snapshot-incognito.{sh,swift}` 已随实现纳入版本库。

第二轮复审（VERDICT: 可开工）P1/P2 已并入：
- P1：`handleClose(owner: nil)` 的 `ids`/`downloading`/`count` 三处及下载确认回调全部排除无痕、确认回调走 `performCloseAll(skipIncognito: true)`；`performCloseAll(skipIncognito: true)` 收尾按 `rightSidebar?.activeTabId` 调和 provider `activeTabId`（选中保留无痕 tab 就 `switchActiveTab(to:)`，否则置 nil）。
- P2：`AppBrowserWebView` 右键搜索按自身非持久 store 派生；`needsUserTabGrant` / `tabIsUserOwned` 对无痕返回 false；`handleDownload` 显式 tabId 命中无痕直接拒；探针补 popup 宿主 + 带 `Set-Cookie` 的内嵌 python server + URL 参数传端口；`incognitoWKStore == nil` 时清缓存 no-op；`handleCloseTab` 无痕判定前置、返回计数只计实际关闭；清数据判无痕改用 `preferredNewTabIncognito`；新增 T23 分屏无痕 tab 用例与 WK store 断言。

实现后评审（2026-12-27，commit 2 之后）修订：
- P1：agent 只读工具带无痕 `tabId` 走 `sessionForAgent` 返回 nil 时改报统一「无痕标签页不开放给 agent」拒绝原因（原先误报 tabId 不存在，UITest `test_05` 必挂）。
- P2：`adoptCefPopupPage` 改按 CEF 弹窗实际继承的 `RequestContext` 判无痕（`XHCefBrowserView.isIncognito`，`OnBeforePopup` 用 `IsSame(g_incognito_context)` 设置；opener 反查失败不再把无痕弹窗当普通页）；Cmd+T 改为继承 `preferredNewTabIncognito`；DEBUG test bridge `browser_tool` 支持显式 `owner: null` 并在 `test_05` 补 owner==nil close 用例。
- 已修（P3 顺手）：`XHCefRuntime.beginIncognitoSession()` 返回值不再丢弃（失败打日志，CEF 侧未就绪也记 NSLog）；`applicationWillTerminate` 调 `endIncognitoSession()`；清数据文档措辞按实际 store 生命周期修正。

第 2 轮复审修订：
- P1：`bookmark.row.<id>` 标识回到内层 VStack（挂到含删除按钮的外层 HStack 会像 tab chip 一样盖掉子按钮 `bookmark.delete.<id>`，既有 UITest 点删除会挂）；外层保留 `.contentShape(Rectangle())` + `.onTapGesture`。
- P3：`adoptCefPopupPage` 无痕态统一取 `page.isIncognito`，不再重复读 `view.isIncognito`。

UITest 真机验证修订（`$UITESTD submit --only ...` 13 条全绿）：
- 测试 fixture 右栏宽 750 → 840（App 默认）：750 下浏览器组 9 颗按钮会把 `history`/`incognito` 收进 `⋯`（T19 预期），840 下全显。
- 分屏右窗格 `+` 改为优先按右窗格激活 tab 的无痕态继承（`manager.rightDisplayTabId` 对应 tab 的 `isIncognito`，回退 `preferredNewTabIncognito`），修掉「左窗格是普通页时右窗格 `+` 开出普通 tab」。
- 收藏面板 `bookmark.row.<id>` 内层 VStack 补 `.accessibilityElement(children: .combine)` + `.isButton` + 默认 `accessibilityAction`（抽 `openBookmark`），保持删除按钮 identifier 不被盖、可被 AX 激活。
- 起始页 CDP 探针 `cef_start_page.cjs` 改为跨所有 CEF context 按标题「新标签页」+ `newtab.title` 节点认页（无痕起始页同为 `data:text/html`，不再误选）。
- 未覆盖（交付列风险/手工）：T10 空白 tab 换内核的地址栏路径、T9 其余入口、T15 实际下载、T6 UITest 侧、有下载确认的回调分支。


## AGENTS.md 影响

release 收口时在 `AGENTS.md`「macOS 浏览器（CEF）」补一条：

- 无痕模式（`docs/design/browser-incognito/design.md`）：顶栏眼镜按钮 `topbar.incognito` 新建无痕 tab；无痕 tab 共享 CEF 进程内 off-the-record `CefRequestContext`（`cache_path=""`）与共享 `WKWebsiteDataStore.nonPersistent()`；关完最后一个无痕 tab 即 `endIncognitoSession()` 并置空 store；新 tab 跟随 opener 继承无痕（agent 开 tab/恢复栈永远普通）；无痕不写历史/favicon/建议、不进恢复栈、下载不借无痕 cookie；agent 不可见/不可操作无痕 tab，`agent close` 不清无痕，用户「退出浏览器」关全部；清数据在无痕 tab 下只清无痕、确认框换无痕文案。
