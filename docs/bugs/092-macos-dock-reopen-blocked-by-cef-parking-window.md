# 092 · macOS 关窗驻留后点 Dock 主窗口不回来（CEF 透明停车窗顶掉 reopen）

- 发现：2026-12-10
- 影响：macOS 客户端；浏览过网页（CEF 产生过后台 tab / popup 宿主）之后

## 表现

红 X 关窗 → 点 Dock 图标（等价于 `open -a`）：app 被激活、进程还在，但主窗口不出现；再点也没用。
`CGWindowList` 里主窗口还在、`onscreen=0`，frame 未变（1440×870 @0,30）——不是窗口错位，是根本没被叫回来。

## 根因

1. app 是单窗口 `Window` 场景 + 关窗驻留（`applicationShouldTerminateAfterLastWindowClosed = false`），关窗后靠 SwiftUI 默认的 reopen 恢复。
2. `XHCefParkingWindow()`（`CefBridge.mm:1002`）是 1×1、alpha=0 的 NSWindow，给没有窗口的后台 CEF tab 当宿主；它 `orderFront` 后一直 `isVisible = true`（真机 `CGWindowList`：`onscreen=1 1x1 @0,899`）。
3. 点 Dock 时 AppKit 调 `applicationShouldHandleReopen`，`hasVisibleWindows = true`；SwiftUI 认为"还有可见窗口"，跳过主窗口恢复。AppDelegate 没实现该方法，没有第二只手。

## 证据（最小探针，/tmp，未动工程）

| 探针 | 结果 |
|---|---|
| B：普通 SwiftUI `Window` + 自定义 delegate | 关窗 → `open -a` 窗口回来；日志 `shouldHandleReopen visible=false` |
| D：B + 一个 1×1 alpha=0、`orderFront` 的 NSWindow | 日志 `shouldHandleReopen visible=true`；主窗口不回来 |
| E：D + 在 reopen 里 `makeKeyAndOrderFront` | 主窗口回来，且只有一份 |

`docs/bugs/038` 当年实测能回来，是因为当时还没 CEF 停车窗（CEF 2026-11-27 才默认）；那句"别手动 `makeKeyAndOrderFront`"针对的是会多开窗口的 `WindowGroup`，现在单窗口 `Window` 下不适用。

## 最终方案

`AppDelegate` 补 `applicationShouldHandleReopen`：

```swift
func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
    guard let window = Self.primaryWindow else { return false }
    if window.isMiniaturized {
        window.deminiaturize(nil)
    } else if !window.isVisible {
        window.makeKeyAndOrderFront(nil)
    }
    return true
}
```

- `primaryWindow` 为空（被 SwiftUI 释放）时返回 false，交回 SwiftUI。
- 单窗口 `Window` 场景下不会像当年 `WindowGroup` 那样多开一个。
- **不改停车窗**：1×1 必须留在屏内（见 `docs/bugs/067`），改可见性会碰 CEF 后台渲染。

## 验法

1. 开两个 CEF tab（第二个会进 parking window）→ 红 X 关主窗 → 点 Dock：主窗口回来。
2. `CGWindowListCopyWindowInfo` 确认只有一份主窗口、`onscreen = 1`。
3. `client/xHelper/scripts/uitest/run_uitest.sh --ship` 全量回归。

## 验证（2026-12-10）

用户真机手动验证通过：新构建可正常打开；浏览过网页后关窗驻留 → 点 Dock，主窗口回来。

## 自动化回归（2026-12-10）

`tests/test_native_ui.py`：

- `native_08_close_reopen`：有 CEF 停车窗 → 红 X 关窗 → **真实点 Dock 图标**唤回，两轮 +
  已可见时再点一次（守 038 双开）；之后黄/红仍可用。
- `native_09_minimize_reopen`：黄灯最小化 → 点 Dock 恢复。
- `native_10_native_fullscreen_roundtrip`（`--regress`）：绿钮进原生全屏 → 菜单
  「显示 > 退出全屏幕」→ 回原尺寸；往返后停车窗仍在。

注意：`open -a` / `open -b` / `NSRunningApplication.activate(options: .activateAllWindows)`
都不会触发 `applicationShouldHandleReopen`（2026-12-10 实测），所以用例必须点 Dock 图标；
同路径可能同时跑用户 dev 实例与测试实例，靠 Dock 项的 `AXURL` + 运行状态定位
（`client/xHelper/scripts/uitest/drivers/dock_items.swift`）。

## 复发自查

`open -a /Applications/xhanHelper.app` 后窗口仍 `onscreen = 0`：查是否又有常驻 `isVisible = true` 的辅助 NSWindow（1×1 / alpha=0），以及 `applicationShouldHandleReopen` 是否还在。
