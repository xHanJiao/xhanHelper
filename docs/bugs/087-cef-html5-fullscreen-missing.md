# 087 · CEF 看抖音点全屏没反应（Alloy 宿主没接 HTML5 全屏）（2026-12-07）

## 问题表现

- macOS 右栏浏览器默认 CEF（Chromium 156）时，抖音 / B站播放器的全屏按钮点了没反应。
- 视频最多铺满右栏那块浏览器视图；主窗口、侧栏、菜单栏都不动。
- 同一页面在 WK 兼容 tab 里全屏正常（WK 自己处理了窗口过渡）。

## 根因

不是抖音、也不是 CEF 内核放不了全屏。我们用的是 **Alloy runtime style + `CefWindowInfo::SetAsChild`**
（`client/xHelper/xHelperMac/CEF/CefBridge.mm`，`CefBridge.mm` 里 `windowless_rendering_enabled = false`），
浏览器只是右栏里的一个 NSView。

Alloy 风格下，页面调 `requestFullscreen()` 时 CEF 只通过
`CefDisplayHandler::OnFullscreenModeChange` 通知宿主；**窗口过渡（放大 / 进原生全屏 Space）必须由宿主自己做**
（CEF 头文件原文：With Alloy style the client is responsible for triggering the fullscreen transition）。
`XHCefClient` 之前没有实现这个回调，所以页面内容只会铺满当前 browser 视图——也就是右栏那一小块。

这个缺口一直登记在：
- `docs/design/mac-apps/browser-host-parity/design.md` 后续路线图第 6 项「HTML5 全屏 | 待做」；
- `docs/design/mac-apps/browser-chromium-migration.md` §9.2.4「CEF 侧要自己实现」。

另外 migration 文档 2026-11-27 的验收行写着视频站「全屏」已验，实际当时只验了播放/拖动/弹幕；
这次一并修正，不再沿用那个错误结论。

## 最终方案（用户拍板 B：原生全屏 Space）

**行为**

- 播放器点全屏 → 主窗口进 macOS 原生全屏 Space，CEF 视图临时铺满窗口，聊天/侧栏/顶栏在覆盖层后面。
- Esc / 播放器退出全屏 / `⌘⌃F` 退出 Space → 页面退出 HTML 全屏，视图挂回右栏。
- 只有「这次全屏是宿主替页面进的」才退 Space；用户本来就在系统全屏时只退视频全屏、留在系统全屏。
- 全屏中关 tab / 页面崩溃 / 主框架加载失败 → 先拆全屏 overlay，再走原关 tab / 错误页路径。
- 后台停车 tab 发起的全屏直接拒；同一时间只允许一个页面全屏。

**实现**

1. `xHelperMac/CEF/CefBridge.mm`
   - `XHCefClient` 实现 `OnFullscreenModeChange`；添加 `CefKeyboardHandler`，**只在
     `browser->GetHost()->IsFullscreen()` 时消费 Esc**，其他键原样放行。
   - `XHCefBrowserView` 进入全屏时保存原 superview / frame，把视图移到主窗口 `contentView`
     最上层并铺满；窗口原本不在系统全屏时 `toggleFullScreen` 进 Space。退出时按需挂回、恢复 frame、
     退 Space。
   - 监听 `NSWindowDidExitFullScreenNotification`：用户用 `⌘⌃F` / 菜单退出 Space 时同步
     `ExitFullscreen(true)` 并恢复视图；`NSWindowDidEnterFullScreenNotification` 补 CEF 焦点。
   - 过渡期状态机：进入 Space 的 toggle 已发出但还没进完时页面退出 → 记 pending，`DidEnter`
     后立刻退 Space；退 Space 动画中页面又进全屏 → 记 pending，`DidExit` 后重新进 Space。
   - 进入动画中关 tab 时视图可能先析构：pending 退 Space 交给一个只持有 window 的一次性
     观察者（`XHCefPendingSpaceExit`），DidEnter 后照常退 Space；AppKit 没有
     `DidFailToEnter/ExitFullScreen` 通知，用 3s 看门狗兜住通知丢失 / toggle 被拒。
   - Esc 除了 `CefKeyboardHandler` 还要把 CEF 渲染子视图设成窗口 first responder（`SetFocus`
     不保证 AppKit 首响应者跟着搬），否则搬过 superview 后 Esc 收不到；只吃无修饰 Esc，
     ⌘/⌥/⌃+Esc 原样放行。
   - `closeBrowser` / `cefBrowserShouldClose` / `cefBrowserDidClose` / `cefRendererTerminated` /
     `OnLoadError` 都先收全屏；后台停车窗 / 第二个全屏请求会被拒绝。
2. `Shared/Views/BrowserTabView.swift`（仅 macOS）
   - CEF 的 `BrowserWebView` 改成「普通 NSView 容器 + frame-based CEF 视图」：SwiftUI 的
     AutoLayout 约束只绑容器，临时搬 CEF 视图时不会被祖先约束压成 0 尺寸（WK 在
     SwiftUI 里全屏踩过同类坑）。WK 兼容页保持原返回。
3. `Shared/Services/BrowserPage.swift`
   - `CefPage` 增加 `isPageFullscreen`，由 `XHCefBrowserView.fullscreenDidChange` 驱动并触发
     `stateObservers`；容器重建时能据此把视图挂回，不抢全屏中的视图。
4. 文档
   - 更新 `browser-host-parity/design.md` 第 6 项与 `browser-chromium-migration.md` 的旧结论。

## 回归 / 复发防线

- **没有可自动化的单测**：这段是 ObjC++ + AppKit 窗口 / CEF 回调，UI 测试门又会抢前台进全屏 Space，
  不适合在后台跑。豁免理由写在这里；防线是：
  - `clang++ -fsyntax-only`（CEF 头 + 项目 ARC 设置）；
  - `swiftc -typecheck`（macOS 真实参数）；
  - `run_uitest.sh --ship` 覆盖普通 CEF tab / 侧栏容器回归；2026-12-07 实跑 **53 passed / 0 failed**（报告 `.opencode/html/uitest-p0b/20261207-085926/report.html`）；
  - 真机清单（必须由用户点）：
    1. 抖音进全屏，视频铺满、菜单栏/Dock 隐藏；Esc、播放器退出、`⌘⌃F` 三种退出都正常。
    2. 主窗口本来就在系统全屏时，只退视频全屏；退出后仍留在系统全屏。
    3. 全屏中关 tab / 页面崩溃 / 加载失败，不残留全屏 Space 或空窗口；
       重点补一条：**点全屏后进入动画还没完就关 tab**（pending 退出交给 window 观察者）。
    4. 副屏全屏、切 Space / Cmd+Tab、睡眠唤醒后回来仍可退出。
    5. WK 兼容 tab、普通 CEF tab 的侧栏宽度和焦点不回归。

## 后续变更

- 2026-12-07：首版实现（原生全屏 Space + 容器隔离）。补了进入/退出过渡期的 pending 状态、
  关 tab 时的 `XHCefPendingSpaceExit`、3s 过渡看门狗、无修饰 Esc 与 CEF 视图 first responder 兜底。
  UI 门 53 passed；真机验收结果待补。
- 取舍：关 tab / 页面自关路径不额外调 `ExitFullscreen`，靠浏览器销毁收尾（这条路径不要求页面
  继续存活）；加载失败 / renderer 崩溃走 `cefExitPageFullscreenIfNeeded`，会显式退出 HTML 全屏。
- 2026-12-07（真机反馈：全屏后只看到 App 外框、视频不可见）：SwiftUI 窗口的 `contentView`
  是 `NSHostingView`，全屏过渡后它自己的内容层会盖在子视图上，CEF 视图加进 `contentView`
  会被整个 App 界面挡住。修复：全屏 overlay 改挂 `contentView.superview`（NSThemeFrame）
  并排在 `contentView` 之上（`-enterPageFullscreen`），退出路径不变。测试实例用 CDP 触发
  `requestFullscreen` 复验：全屏后整屏是页面，`document.exitFullscreen()` 后正常挂回右栏；
  Esc / `⌘⌃F` 路径待真机。
- 2026-12-07（真机反馈：退出全屏"缩放回来很卡"）：探针实测宿主在退出回调里的工作只有 ~3ms，
  `toggleFullScreen` 本身 ~60ms，其余时间都是 macOS 的 Space 过渡（系统对窗口拍快照后缩放，
  窗口尺寸在动画结束才落位）。可改的是**快照内容**：原顺序先挂回侧栏再 `toggleFullScreen`，
  系统拍到的快照是"整套 App 界面"，动画里叠出两层窗口重影；改为页面还铺满时先 `toggleFullScreen`、
  再挂回侧栏，动画变成"全屏页面缩回右栏"。录屏抽帧对比已确认两种形态；Esc / `⌘⌃F` 路径待真机。
- 2026-12-07（真机反馈：Esc 不能缩放回来、空格不能暂停）：根因不在全屏接线，而是 CEF 新 tab
  在视图进窗口前 `load` 时重复创建了两个 browser，键盘焦点留在隐藏的那个（见 `docs/bugs/088`）。
  修复后测试实例里全屏 Space 落在可见页、Esc 退出 Space 并回原尺寸；真机待复验。
- 2026-12-07（回归防线）：`test_native_06_page_fullscreen`（`--regress`，intrusive）覆盖
  「CDP 触发全屏 → 窗口铺满屏幕 → 真实 Esc 退出并回原尺寸」；`test_02` 顺带钉住一个 tab
  只有一个 CDP page（088）。真机 B站/抖音仍待复验。
