# 088 · CEF 一个 tab 建出两个 browser（全屏里 Esc / 空格落到隐藏页面）（2026-12-07）

## 问题表现

- macOS 右栏 CEF（Chromium 156）打开视频页，点全屏能进原生全屏 Space；但全屏里按 Esc
  退不回来，按空格视频不暂停。
- 同一个 tab 在 CDP 里能看到 **2 个 page**；lldb 看一个 `XHCefBrowserView` 下挂着两个
  `CefBrowserHostView` / `RenderWidgetHostViewCocoa`。全新数据目录的测试实例也能复现，
  不是旧 tab 残留。
- 可见的是后建的那个 browser；键盘 firstResponder 却留在先建的那个隐藏 browser：
  - 在可见页面里按 `a` / Esc，keydown 全落在隐藏页；
  - 隐藏页的 `document.fullscreenElement` 是 false，`XHCefClient::OnPreKeyEvent` 的
    `browser->GetHost()->IsFullscreen()` 不成立，Esc 被原样放行，可见页面收不到；
  - 空格同理，键根本没到可见的视频页，站点自然不暂停。
- 每个新 tab 多一个 renderer（内存翻倍）；关闭时只关 `_browser` 指向的那个，另一个
  留在视图里，属于泄漏。

## 根因

`XHCefBrowserView.createBrowserIfNeeded` 原顺序：

```objc
if (_browserRequested || ...) return;
[self parkInHiddenWindowIfNeeded];   // 没有窗口时 addSubview 到停车窗
_browserRequested = YES;
```

`parkInHiddenWindowIfNeeded` 里的 `[parking addSubview:self]` 会**同步**触发
`viewDidMoveToWindow`，而它在 `self.window` 非 nil 时又调 `createBrowserIfNeeded`。
此时 `_browserRequested` 还是 NO，内层创建了一个 browser 并置位；外层回到原栈后
不再检查标志，又创建了第二个。新 tab 在视图进窗口前 `load`（`loadURLString` 主动创建）
就会走这条路。

## 最终方案

把 `_browserRequested = YES` 提到 `parkInHiddenWindowIfNeeded` **之前**（创建失败仍复位）。
一行重排，不改变后台 tab 停车行为：重入的 `viewDidMoveToWindow` 会看到标志已置位而直接返回，
外层只创建一个 browser。

## 验证

测试实例（全新数据目录，slug `fscheck`）实测：

- 打开 `https://example.com` 后 CDP `/json` 只有 **1 个 page**（修复前是 2 个）。
- 全屏后页面铺满 1440×900；向进程投递真实按键：可见页 keydown 收到 `a`、空格。
- Esc 被 `OnPreKeyEvent` 消费（页面 keydown 列表里没有 Escape），窗口退出 Space 回到
  1180×800，页面挂回右栏，无崩溃、无重影。
- 修复前的对照：同一个测试里 page 0（隐藏）收到按键，可见 page 1 收不到，Esc 留在全屏。

## 回归 / 复发防线

- 这段是 ObjC++ + AppKit + CEF 回调，没有可自动化的单测；防线是 UI 门 + 手工验证：
  1. `tests/test_browser_bridge.py::test_02`（`--ship`）：打开唯一 URL 后 CDP `/json` 里该 URL 的
     page 必须恰好 1 个（多出来就是重复创建；关闭后的短暂残留按 URL 过滤掉）；
  2. lldb 看 `XHCefBrowserView` 下只有一个 `CefBrowserHostView`；
  3. `tests/test_native_ui.py::test_native_06_page_fullscreen`（`--regress`）：全屏后真实 Esc 能退出；
     手工补一条：按普通键时 keydown 必须落在可见页。
- **约束**：`createBrowserIfNeeded` 里在 `parkInHiddenWindowIfNeeded` 之前不能再有会触发
  `viewDidMoveToWindow` 的调用；以后把停车/建浏览器顺序再改，必须保留"先置位"。
