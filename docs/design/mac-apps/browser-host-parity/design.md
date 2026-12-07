# 浏览器宿主能力补齐 · 第一刀（本地文件 / 清数据 / 权限）

估算（开工）：8 面 / 4 缝（0 条需先建探针）/ 2 次真机往返 / 0 个待拍决定 · ~1–2h
估算（定稿）：8 面 / 4 缝（0 条需先建探针）/ 2 次真机往返 / 0 个待拍决定 · ~1.5h

## 一、要解决什么

右栏浏览器（CEF 主引擎 + WK 兼容引擎）在宿主侧还有三类「明显不像浏览器」的地方：

1. **本地文件 / 本地 PDF 完全打不开**。不是 CEF 内核不行，是链路上三层都没接：
   - `BrowserEngineRouter.resolveEngine` 把非 http(s) 一律判给 compat（这层保留，见下）；
   - 地址栏 `navigateToURL` 给不带 `http` 前缀的输入统一补 `https://`，`file:///a.pdf` 会被改成 `https://file:///a.pdf`；
   - 没有「打开文件…」入口，agent 的 `open` 也明确拒绝 `file:`。
   另外 WK 侧用 `load(URLRequest)` 打开 `file:` 拿不到本地读权限，需要 `loadFileURL(_:allowingReadAccessTo:)`。
2. **清除浏览数据只清了 WK**。CEF 的 cookie / cache 完全没动，文案却说「退出所有登录态」。
3. **CEF 权限默认行为是「不回应」**。Alloy 模式下摄像头/麦克风默认 deny，通知/定位/剪贴板等默认 `IGNORE`——JS promise 会一直挂着，不是明确失败。

## 二、不做什么（第一刀边界）

- **不把 `file://` 交给 CEF**。CEF 包里带 PDFium 资源，但能否显示 PDF 没真机验证；WK 原生渲染 PDF 是确定可用的。第一刀固定 `file: → compat`，等真机验完 CEF PDF 再单独决定是否改路由。
- **不做拖拽打开**。CEF 的渲染子视图会先接住 OS 拖放，宿主侧要做得对需要 `CefDragHandler` / 自绘 drop 区域，且无法在本机验证；先提供「打开文件…」+ 地址栏两个确定入口。拖拽列入后续路线图。
- **不放宽 agent**。`browser open` 继续拒绝 `file:`，避免模型被网页内容诱导读取本地文件。
- **不清理 CEF 的 localStorage / IndexedDB**。CEF 没有公开清除 API，删 profile 需停掉整个 CEF，代价和风险都超出第一刀；先清 cookie + HTTP 缓存（足以让绝大多数站点退出登录），文案改成不承诺「本地存储」。
- **不实现权限允许流程**。第一刀只做「显式拒绝」，让 promise 明确失败；摄像头/麦克风按站点允许留到后续。
- **不新增设置项 / 不扩公共接口**。`BrowserPage` 协议不变。

## 三、怎么算做完（验收标准）

1. 地址栏输入 `file:///…/a.pdf` 能打开，地址栏显示原 URL（不再被隐藏成空）。
2. 顶栏浏览器操作组有「打开文件…」，选本地 HTML / PDF 能打开；本地 HTML 的相对路径资源能加载。
3. 网页（http/https）里的 `file://` 链接、302 到 `file://` 仍然被拦；只有用户主动发起的本地打开放行（WK 可能由 WebKit 在策略回调前预拦，应用日志不保证有 `blocked` 行）。
4. agent `browser open` 传 `file:` 仍然报错。
5. 「清除浏览数据」执行后：WK 与 CEF 的站点都需要重新登录（cookie 清空），CEF 的 HTTP 缓存被清；弹窗文案不再声称清除「本地存储」。
6. CEF 页面请求摄像头/麦克风/通知/定位等权限时，JS 立即收到拒绝（promise reject），不再挂起。
7. `swift test`、macOS `swiftc -typecheck`、`CefBridge.mm` 语法检查通过；真机已按第六节清单走完（2026-12-02），结果见第六节末尾。

## 四、方案

### 4.1 本地文件 / PDF

**入口（两条，都是用户主动）：**

- 顶栏 `browser-actions` 组新增 `open-file`（folder 图标，仅 macOS），点击弹 `NSOpenPanel`（单选文件），拿到 URL 后 `BrowserToolProvider.shared.openURL(url)` 开新 tab。
- 地址栏：`navigateToURL` 先判断 `URL(string: raw)?.scheme == "file"`，是则原样加载；当前 tab 是 CEF 时不在原 tab 里塞 `file:`
  （开一个新的兼容引擎 tab，见下方「渲染」）。其余逻辑不变。

**渲染：**

- 路由保持「非 http(s) → compat」（现有规则，不动）。`file:` 由 WK 打开。
- `WKPage.load(_:)` 遇到 `url.isFileURL` 改走 `webView.loadFileURL(url, allowingReadAccessTo: url.deletingLastPathComponent())`：
  - 读权限只给文件所在目录 → 本地 HTML 的同目录 CSS/JS/图片能加载；
  - 不给父目录以外，保持最小权限。
- 地址栏占位判断 `isLocalPlaceholder` 去掉 `file`——本地页要显示真实 URL；`about:` / `data:`（新标签页）继续隐藏。

**导航安全（关键）：**

WK 的 `decidePolicyFor navigationAction` 目前只放行 http/https/about。新增 file 分支，只允许两种情况：

1. **一次性闸（每个 WK 页一个实例）**：宿主主动 `page.load(fileURL)` 前 `LocalFileLoadGate.arm(url)`，policy 里 `take(for:)` 按目标路径匹配；首个主框架导航判定后无论命中与否都清空，避免旧授权一直挂着，也避免两个 tab 同时打开文件互相覆盖；
2. **本地页内后续导航**：当前已提交页面本身是 `file:`（刷新、前进后退、本地链接都算）。

其余 `file:`（http 页里的链接、302 重定向、脚本导航）继续 `.cancel`。这样既保住「网页不能探测本地文件」，又允许本地文档之间互相跳转。

**标题：** `openURL` 的 tab 标题对 `file:` 用 `lastPathComponent`（`url.host` 为 nil，否则会显示「新标签页」）。

### 4.2 清除浏览数据补 CEF

`XHCefRuntime` 新增类方法：

```objc
+ (void)clearBrowsingDataWithCompletion:(void (^)(void))completion;
```

实现：`CefCookieManager::GetGlobalManager(nullptr)->DeleteCookies("", "", cb)` 清全部 cookie；
`CefRequestContext::GetGlobalContext()->ClearHttpCache(cb)` 清 HTTP 缓存；两个异步用 `dispatch_group` 合并，
都完成后回主线程调 completion。CEF 未初始化时直接 completion；`DeleteCookies` 启动失败立即降级并继续清缓存；
5 秒超时也会先回调宿主（清理仍在后台继续），避免任一回调丢失时提示永远不出现。

Swift 侧 `clearBrowsingData()` 改成同时清 WK 与 CEF，两边都完成后 toast 一次；确认文案去掉「本地存储」。
**已知残留**：localStorage / IndexedDB 不清，部分纯前端登录态的站点可能仍保持登录——文档与文案都不掩饰这一点。

### 4.3 CEF 权限显式拒绝

在 `CefBridge.mm` 增加 `XHCefPermissionHandler`，由 `XHCefClient::GetPermissionHandler()` 返回：

- `OnRequestMediaAccessPermission`：`callback->Cancel()`，返回 `true`（明确拒绝，promise 立即失败）。
- `OnShowPermissionPrompt`：`callback->Continue(CEF_PERMISSION_RESULT_DENY)`，返回 `true`。
  Alloy 默认 `IGNORE` 会让通知/定位/剪贴板等 promise 一直不 resolve，显式 DENY 至少让页面拿到失败。

不做设备选择器（USB / HID / 串口 / 蓝牙），这些不在本 handler 覆盖面内；第一刀只保证「不会挂死」。

## 五、影响文件

- `client/xHelper/xHelper/Shared/Services/BrowserEngineRouter.swift`：新增 `LocalFileLoadGate`（值类型，`WKPage` 实例持有）。
- `client/xHelper/xHelper/Shared/Services/BrowserPage.swift`：`WKPage.load` 的 `file:` 分支 + 实例闸。
- `client/xHelper/xHelper/Shared/Views/BrowserTabView.swift`：地址栏 `file://` 识别、地址栏显示 file URL。
- `client/xHelper/xHelper/Shared/Tools/BrowserToolProvider.swift`：
  - 顶栏 `open-file` 按钮 + `openLocalFilePanel()`；
  - file 导航 policy 分支；
  - `clearBrowsingData` 双引擎 + 文案；
  - `openURL` 的 file 标题。
- `client/xHelper/xHelperMac/CEF/CefBridge.h/.mm`：`clearBrowsingDataWithCompletion:` + `XHCefPermissionHandler`。
- `client/xHelper/Tests/BrowserEngineCoreTests/BrowserEngineRouterTests.swift`：导航闸单测。
- 本文件（设计文档）。

## 六、手工测试清单（真机）

1. 构建后打开右栏浏览器 → 顶栏看到文件夹按钮 → 选一个本地 PDF：能显示、地址栏是 `file:///…`。
2. 选一个带同目录图片/CSS 的本地 HTML：样式和图片正常。
3. 打开任意 https 页，地址栏输入 `file:///…/a.pdf`：能打开。
4. 在 https 页面里构造 `file://` 链接点击 / JS 跳转：被拦（Console 有 `blocked navigation to scheme: file`）。
5. agent 调 `browser open` 传 `file:`：返回拒绝错误。
6. CEF 标签登录一个站点 → 清除浏览数据 → 刷新：需要重新登录；再打开一个已缓存的页面观察是否重新请求（缓存已清）。
7. CEF 标签打开一个请求通知/定位的页面（如地图站）：JS 立即报拒绝，不挂起；摄像头页面同理。

### 真机验收结果（2026-12-02）

- 构建：Debug 19:56（含 `CefBridge.mm` 改动）；dev 后端 8080 / 前端 5173 正常。
- 结果：清单 1–6 全过；第 6 条的「缓存确实重新请求」未验（没有网络面板/缓存日志可观测），cookie 清空用受控页面验证（WK / CEF 各一）。
- 权限实测：通知 `denied` 117ms、定位 code=1 113ms、摄像头/麦克风 `NotAllowedError` 753ms；无系统弹窗、无挂起。
- 两个与清单预期不同的现象：
  1. 当前 1440pt 窗口下 `open-file` 被 overflow 收进最左边的 `⋯`（`autoOverflow` 设计），入口可达但不常驻；窗口更宽时才会露出。
  2. http 页里的 `file://` 链接 / JS 跳转在 WK 下被 WebKit **在 `decidePolicyFor` 之前**拦掉，因此应用日志没有 `blocked navigation to scheme: file`；行为正确。CEF 同样拒绝（Chromium 自身限制）。
- 另外：首次从 NSOpenPanel 选 `~/Downloads` 里的文件会弹 TCC「想访问下载文件夹」，允许后不再弹；换目录首次也会各弹一次。

## 七、后续路线图（用户已确认：这 13 项「会挡事」都要逐步对齐）

第一刀只覆盖 1（入口）、5（清数据）、2/3（显式拒绝）。剩余按「挡事程度 + 可验证性」排：

| # | 项 | 状态 | 备注 |
|---|----|------|------|
| 1 | 本地文件 / PDF | 第一刀 | 拖拽待补；CEF PDF 待真机验证 |
| 2 | 摄像头 / 麦克风 / 屏幕共享 | 第一刀只拒绝 | 后续做按站点允许 + `NSCameraUsageDescription` + 屏幕源选择 |
| 3 | 通知 / 定位 / 剪贴板 / pointer lock / 设备类 | 第一刀只拒绝 | 后续按类型逐个接；设备 chooser 基本不做 |
| 4 | HTTP 认证 / 自签证书 | 待做 | `GetAuthCredentials` + `OnCertificateError` |
| 5 | 清除浏览数据 | 第一刀 | localStorage / IndexedDB 待 CDP 或停 CEF 删 profile |
| 6 | HTML5 全屏 | 已做（2026-12-07） | `OnFullscreenModeChange` + `CefKeyboardHandler` Esc + 主窗口原生全屏 Space；见 `docs/bugs/087` |
| 7 | 打印 / 导出 PDF | 待做 | `PrintToPDF` 优先 |
| 8 | 外部协议 mailto / zoommtg / slack | 待做 | `OnBeforeBrowse` + `NSWorkspace.open` |
| 9 | 文件上传 / 拖拽 | 待做 | 先验 `<input type=file>` 默认弹框，再补 `CefDialogHandler` / 拖拽 |
| 10 | 无障碍 / VoiceOver | 待做 | `SetAccessibilityState` |
| 11 | 弹窗拦截 | 待做 | `OnBeforePopup` 看 `user_gesture` |
| 12 | Cmd+点击 / 中键 / 右键新标签 | 待做 | `OnOpenURLFromTab` |
| 13 | beforeunload 提示 | 待做 | `OnBeforeUnloadDialog` |

顺序建议：4 → 6 → 7 → 8（都是「点了没反应」类）→ 10 → 11 → 12 → 13 → 9（拖拽/上传）→ 2/3 的允许流程 → 5 的 localStorage 收尾。

## 八、后续变更

- 2026-12-07：完成路线图第 6 项 HTML5 全屏。Alloy 下由宿主接 `OnFullscreenModeChange`：把 CEF 视图临时搬到主窗口 `contentView` 覆盖层，必要时 `toggleFullScreen` 进原生全屏 Space；Esc / `⌘⌃F` / 页面退出三条路径同步，关 tab / 崩溃 / 加载失败先拆全屏。CEF 视图在 SwiftUI 里改用普通 NSView 容器隔离 AutoLayout（SwiftUI 直接返回被搬的视图会被祖先约束压成 0 尺寸）。WK 兼容页仍走 WebKit 原生全屏。真机验收清单见 `docs/bugs/087`，验收结果待补。
- 2026-12-02：完成真机验收（16/17，仅缓存重请求未验）；记录 overflow 入口与 WebKit 预拦行为（见第六节结果）。无代码变更。

## AGENTS.md 影响

- 「macOS 浏览器（CEF）」：HTML5 全屏从待做变为已实现（主窗口原生全屏 Space；Esc / ⌘⌃F / 页面退出三条路径同步；CEF 视图在 SwiftUI 里改用容器隔离）。release 收口时在行为描述里补一句。
