# 095 · macOS Debug 启动后没有主窗口（点 Dock 也出不来）

- 发现：2026-12-16
- 影响：macOS 客户端（单窗口 `Window` 场景）；上次退出时主窗处于关闭态时触发

## 表现

启动 Debug App 后 Dock 有图标和运行点，但进程没有任何主窗口（`CGWindowList` 无主窗、`System Events` 数窗为 0），
点 Dock 图标也不出现；截屏时 Dock 的 hover 提示还会错位到屏幕左上角。

## 根因

1. App 用 SwiftUI 单窗口 `Window("xhanHelper", id: "main")`。主窗口被红 X 关闭（驻留）后退出 App 时，
   系统把「零窗口」持久化状态保存下来；下次启动 `hasPersistentStateToRestore=1` 照搬这份空集合，
   SwiftUI 默认的 `automatic` 启动行为不会创建主窗（主线程停在 `NSApplicationMain` 事件循环，进程看起来正常）。
2. `applicationShouldHandleReopen` 在 `primaryWindow == nil` 时直接 `return false`，不会主动建窗；
   窗口从未创建时 `primaryWindow` 一直是 nil，所以点 Dock 也没有反应。
3. 之前 `-ApplePersistenceIgnoreState YES` 启动可恢复出窗口，确认是窗口持久化状态问题而非构建/新功能回归。

## 最终方案

主 `Window` scene 加 macOS 15+ 的两个场景修饰符：

- `.restorationBehavior(.disabled)`：不恢复上次运行保存的「零窗口」场景状态；
- `.defaultLaunchBehavior(.presented)`：启动时（以及运行中无可见窗口时点 Dock）都呈现主窗。

因为禁用场景恢复同时会让 SwiftUI 不再自动保存 `NSWindow Frame main`，在 `AppDelegate.configureWindow`
里显式 `window.setFrameAutosaveName("main")`（探针实测：禁用恢复 + 显式 autosave 后窗口位置/尺寸照旧跨启动恢复）。
保留原 `applicationShouldHandleReopen`（管关窗驻留后 `primaryWindow` 还在的唤回），也不改 CEF 停车窗。

## 复发自查

- 关主窗（红 X，App 驻留）→ 退出 → 重新启动：应直接出现主窗口。
- 启动后 `CGWindowList` 里该进程应有 onscreen 主窗（约 1180×800 或上次尺寸），不是只有 4 个 1440×30 的菜单栏辅助窗。
- 在已出现主窗时点 Dock：不出现第二份主窗（守 docs/bugs/038）。

## 后续变更

- 2026-12-25：`.restorationBehavior(.disabled)` 仍可能读到旧的零窗口恢复状态（Debug 启动复现无主窗，`-ApplePersistenceIgnoreState YES` 可出窗，删除 `T/xhanx.cn.xHelperMac.dev.savedState` 后正常）。补双保险：`AppDelegate` 实现 `application(_:shouldRestoreApplicationState:)` / `shouldSaveApplicationState` 均返回 `false`，并在 `xhanHelperLauncher.main()` 启动前设 `NSQuitAlwaysKeepsWindows = false`（影响文件：`client/xHelper/xHelperMac/App.swift`）。
- 2026-12-27：12-25 的两个 delegate 方法在 macOS 27 SDK 的 `NSApplicationDelegate` 里并不存在，编译器没有暴露成 ObjC selector，从未被 AppKit 调用（死代码）——旧持久化状态仍在，Xcode 以 `dontMakeFrontmost=1`（后台、不激活）启动时 SwiftUI 照搬零窗口状态，主窗永久不出现，点 Dock 也唤不回（该 bundle 域 `hasPersistentStateToRestore=1`；换新 bundle id 或 `open -n -g` 新域正常）。根治：`xhanHelperLauncher.main()` 里设 `UserDefaults.standard.set(true, forKey: "ApplePersistenceIgnoreState")`，让 AppKit 在启动时直接忽略历史持久化状态（实测同 bundle 后台启动 `hasPersistentStateToRestore=0` 且主窗出现）；删除两个无效的 delegate 方法（影响文件：`client/xHelper/xHelperMac/App.swift`）。
