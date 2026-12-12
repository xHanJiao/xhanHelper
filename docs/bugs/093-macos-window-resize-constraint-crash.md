# 093 macOS 窗口缩放触发 AppKit constraint-update guard 崩溃

- 状态：**已修复（已验证）**（第一次修复未覆盖全部路径，2026-12-12 21:31 复发；第二次修复后又修了顶栏/PiP 两处时序）
- 发现：2026-12-12，`run_parallel.sh --fast --slots 3` 第 2 轮（`safe-1`）
- 崩溃报告：`~/Library/Logs/DiagnosticReports/xhanHelper-2026-12-12-184551.ips`

## 问题表现

`test_browser_bridge.py::test_07_resize_window` 把窗口缩到 1100×760 后还原时，
测试实例直接消失：

- 崩溃报告：`EXC_BREAKPOINT (SIGTRAP)`，触发线程 `CrBrowserMain`（主线程）；
- 上一行栈顶是 `+[NSApplication _crashOnException:]`，异常在
  `-[NSWindow(NSDisplayCycle) _postWindowNeedsUpdateConstraints]` 抛出；
- 同一轮后续 24 条用例全部 `Connection refused`（桥已死），重跑另起实例后全过，
  按 flaky 口径记红；
- 崩溃时间 18:44:43.598，测试失败现场 18:44:44；`windows.json` 是空数组，
  说明进程在截图前已经退出。

复现环境：macOS 27.2.1（26B131），Debug 构建，CEF 156，3 个 App slot 并行。

## 崩溃栈（关键帧）

```
+[NSApplication _crashOnException:]
-[NSView _updateConstraintsForSubtreeIfNeededCollectingViewsWithInvalidBaselines:]
-[NSWindow(NSConstraintBasedLayoutInternal) updateConstraintsIfNeeded]
__NSWindowGetDisplayCycleObserverForUpdateConstraints_block_invoke
NSDisplayCycleObserverInvoke / NSDisplayCycleFlush
CA::Transaction::commit

异常抛出点（asiBacktraces）：
-[NSWindow(NSDisplayCycle) _postWindowNeedsUpdateConstraints] + 1716
  ← NSHostingView.setNeedsUpdate
  ← ViewGraphRootValueUpdater.graphDidChange
  ← NSHostingView.updateTransform
  ← ViewGraphRootValueUpdater._sizeThatFits
  ← NSHostingView.minSize
  ← NSHostingView.updateWindowContentSizeExtremaIfNecessary
  ← NSHostingView.updateConstraints
```

这是 AppKit 的 display-cycle 防重入保护：同一个窗口在一次 display cycle 里
被要求做「Update Constraints in Window」的次数超过了窗口里的视图数，AppKit
判定布局自激并主动 `NSException`（同类问题可搜到固定日志：
`The window has been marked as needing another Update Constraints in Window pass ...`）。
它不是内存错误，也不是 CEF 崩溃；是 SwiftUI `NSHostingView` 在
`updateConstraints` 内部又触发了 view graph 更新（min size 变化），
导致约束更新自我嵌套。

## 根因

三个条件叠加：

1. **SwiftUI 在算窗口最小尺寸时会改图**
   `NSHostingView.updateConstraints()` 调
   `updateWindowContentSizeExtremaIfNecessary()` → `minSize()` →
   `_sizeThatFits()` → `graphDidChange()` → `setNeedsUpdateConstraints()`。
   如果图在这一次测量里发生变化，就会在当前约束更新内再请求一次更新。

2. **本 App 的窗口最小宽是动态的，且随窗口宽变化**
   - `ContentView.updateWindowMinWidth()` 用
     `max(bottomRowMin, topBarMinWidth, Layout.minWindowContentWidth)` 写
     `WindowMinWidthStore`；
   - `topBarMinWidth` 来自顶栏隐藏探针，探针量的是**当前降级档**，
     而降级档由窗口内容宽算出（`TopBarLayout.plan(available:)`）；
   - 根视图 `.frame(minWidth: windowMinWidth.width)` 再把 store 落到
     `NSWindow.contentMinSize`。

   实测同一台机器、同一个测试实例：

   | 窗口内容宽 | `min_width`（store） | `content_min_width`（AppKit） |
   |---:|---:|---:|
   | 1377 | 914 | 914 |
   | 1100 | 878 | 879 |
   | 1377 | 914 | 914 |

   也就是说，`test_07_resize_window` 从 1377 缩到 1100、再还原到 1377，
   必然跨过一次最小宽变化（914 ↔ 878）。914 比 878 多出的 36pt 最符合顶栏
   隐藏探针在宽档下的内在宽；具体是 `topBarMinWidth` 还是其他项在驱动，
   需要在 store 更新处加一次日志才能钉死（本次未加）。`updateWindowMinWidth()`
   还可能在同一个调用里 `window.setFrame(...)` 主动补宽。

3. **时序**
   `updateWindowMinWidth()` 由 `onPreferenceChange(TopBarMinWidthKey)`、
   `onChange(of: geo.size.width)`、侧栏开合等回调触发；这些回调可能落在
   display cycle 的约束更新中。一次或多次 store 变更叠加窗口缩放，
   就可能把「Update Constraints」pass 数推过窗口视图数上限。

`test_browser_bridge` 序列里，`test_07` 是唯一会程序化改变窗口尺寸、并跨过
顶栏降级阈值的用例（`test_bug_033` 也会 resize，但通常没有 CEF 浏览器 tab），
所以只在它附近触发；但最小宽逻辑是产品代码，用户手动缩放/系统平铺在同样
时序下也有风险。

## 证据

- 崩溃栈与已知 SwiftUI/AppKit 问题同栈（例如 moonleaf #6，窗口极小、视图数少时
  更容易触发）；不是本仓库独有的栈。
- 崩溃时间、`test_07` 失败时间、测试实例 `windows.json=[]`、桥 `Connection refused`
  互相对上。
- 删除顶栏/侧栏状态后单跑 `test_07` 无法复现；把 1100↔1377 连续缩放 50 次
  （同一会话，浏览器 tab 打开）也没有复现。说明是**时序竞态**，不是每次必现。
- 最小宽实测值来自 bridge `state()["window"]`（`min_width` / `content_min_width`），
  代码路径见 `ContentView.updateWindowMinWidth()` 与 `TopBarView.intrinsicWidthProbe`。

## 复发（2026-12-12 21:31）

第一次修复后，`run_parallel.sh --fast --slots 3` 第 2 轮 `safe-2` 在
`test_07_resize_window` 再次触发同一个 AppKit guard：

- 崩溃报告：`~/Library/Logs/DiagnosticReports/xhanHelper-2026-12-12-213257.ips`
  （bundle `xhanx.cn.xHelperMac.dev.uitest-p21305889-2`，21:31:47）；
- 栈仍是 `_postWindowNeedsUpdateConstraints` → `NSHostingView.updateConstraints`
  → `updateWindowContentSizeExtremaIfNecessary` → `minSize` → `_sizeThatFits`
  → `updateTransform` → `ViewGraph.invalidateTransform` → `graphDidChange`
  → `setNeedsUpdate`；
- 同 slot 后续 27 条 setup 失败、4 条断言失败（桥已死），重跑仍会冒同样的风险。

结论：第一次只把 **最小宽 store / setFrame** 延后了，但 resize 期间仍有别的
SwiftUI 状态在布局回调里同步失效：

- `SeamMarker` 每次 geometry 变化写 `rightSeamX`（`@State`）；
- `onChange(of: geo.size.width)` 写 `windowWidth`（`@State`）；
- `onPreferenceChange(TopBarMinWidthKey)` 写 `topBarMinWidth`（`@State`）；
- `scheduleWindowMinWidthUpdate()` 写 `pendingWindowMinWidth` /
  `windowMinWidthUpdateScheduled`（`@State`）；
- `clampRightSidebarWidth()` 在布局回调里同步改 `rightSidebar.width`；
- `updateWindowForRightSidebarOpen()` / `enterPipEffects()` 同步 `setFrame`。

第二次修复把这些布局副作用挪进非观察的 `WindowLayoutState` 引用盒，并把
宽度/窗口帧/顶栏组刷新延后到下一拍；目标仍是让 `NSHostingView.updateConstraints`
执行期间不改 view graph。

## 已实施的修法（第一次）

只改了产品的最小宽落点，不动测试 bridge 的缩放节奏：

- `ContentView.updateWindowMinWidth()` 不再同步写 `WindowMinWidthStore` / `setFrame`，
  改为 `scheduleWindowMinWidthUpdate()`：
  - 用 `pendingWindowMinWidth` 合并同一轮的多次请求（最新值生效）；
  - 用 `Task { @MainActor in ... }` 延后到下一次主线程 runloop，再落 store / 补宽；
  - 调度时就捕获主窗口，避免延后一拍期间用户切到设置窗被误撑宽；
  - `resetWindowMinWidth()` 清 pending，离开主界面时不会被延迟任务覆盖。
- 目标就是让 `NSHostingView.updateConstraints()` 执行期间不再改 view graph。

**第一次的残余路径**（第二次已一并处理）：

- `updateWindowForRightSidebarOpen()` / `enterPipEffects()` 的同步 `setFrame`；
- `clampRightSidebarWidth()` 的同步 `rightSidebar.width`；
- `SeamMarker` / `windowWidth` / `topBarMinWidth` / pending 最小宽的 `@State` 写入。

### 回归用例

`test_browser_bridge.py::test_07b_resize_across_topbar_threshold`（slow + regress）：
打开 CEF tab 后先用 1377 / 1100 两档等 `min_width` 收敛，断言两档最小宽确实不同
（否则说明没跨过顶栏降级阈值），再 1377↔1100 连续缩放 100 次，最后恢复原尺寸并
断言 `content_min_width >= min_width - 2`。

### 验证

- macOS / iOS `swiftc -typecheck`：0 error。
- 单跑 `test_07b`：连跑 3 次全过（5.0–5.9s，含 100 次循环与阈值差异断言）；
  单跑 `test_bug_033_window_min_width`：通过。
- 3 slot `--fast`：**199 条全绿，229s，0 重跑 / 0 flaky**
  （`.opencode/html/uitest-p0b/20261212-201809-parallel/report.html`）。

## 已实施的修法（第二次）

- 新增 `WindowLayoutState`（非观察的 `@StateObject` 引用盒），承载
  `windowWidth` / `topBarMinWidth` / `pendingMinWidth` / `minWidthScheduled` /
  `prePipSidebarWidth` / `pipExitReason` / `seamX` / `pendingSidebarWidth` /
  `sidebarWidthScheduled`；在布局回调里写这些值不再让 view graph 同步失效。
- `SeamMarker` / `ResizableDivider` 改读同一个 `Binding`，seam 坐标不再触发整窗
  更新。
- `clampRightSidebarWidth()` 只算目标值，`rightSidebar.width` 延后到下一拍合并落点。
- `updateWindowForRightSidebarOpen()` / `enterPipEffects()` 的 `setFrame`、PiP
  宽度、`pipCollapsed` 延后到下一拍；`exitPipEffects()` 的恢复宽度同样延后。
- `BrowserToolProvider.refreshBrowserGroup()` 在侧栏/PiP/tab 变化时延后刷新，
  避免在布局回调里改顶栏组。
- 窗口宽度 / 顶栏内在宽 / pending 最小宽都不再是 `@State`。

**这次改动引出的回归（已修）**：`availableWidth` 是 `ContentView` body 求值时算好
传给顶栏的，父视图不再因 resize 重算后，顶栏一直拿旧值，降级计划不更新
（`test_07b` 两档 `min_width` 都是 913.5）。修法是顶栏用 `onGeometryChange`
监听自身宽变化，读真实窗口内容宽驱动自身重渲染，只失效顶栏子树，不波及整窗。

**第二次复发（2026-12-12 23:05，`uitest-p23034861-2`）**：3 slot `--fast` 第 1 轮
`safe-2` 在启动后约 14 秒再次触发同一 guard（`xhanHelper-2026-12-12-230531.ips`）。
当时顶栏的 `onGeometryChange` 是**同步写 @State**，正好落在
`updateConstraints → minSize → _sizeThatFits → graphDidChange → setNeedsUpdate`
这条路径上；已改为 `Task { @MainActor in ... }` 延后一拍再写。

**测试时序修正**：`test_layout_pip_roundtrip` 原先在「探针出现」时立刻断言
`sidebar.width == 500`，但退出 PiP 的宽度恢复现在是延后一拍写；改为等宽度也恢复
再断言（不是放宽产品行为）。

验证：

- macOS / iOS `swiftc -typecheck`：**0 error**。
- 单跑 `test_07_resize_window` / `test_07b_resize_across_topbar_threshold` /
  `test_bug_033_window_min_width`：全过（`20261212-230241-resize-verify`）。
- 最终构建 3 轮 `run_parallel.sh --fast --slots 3`：**全绿，208 条/轮，0 重跑 /
  0 flaky，189–207s**（`20261212-233837/234259/234651-parallel`）。
- `DiagnosticReports` 无 23:05 之后的新 `xhanHelper-*.ips`；最后一次崩溃
  `xhanHelper-2026-12-12-230531.ips` 来自「顶栏同步写 @State」那一版。

**附带修复**：退出 PiP 的恢复宽度改为走统一的延后落地口；同一轮
`clampRightSidebarWidth()` 以 `pendingSidebarWidth` 为基准，不再把 PiP 填满值
（986）排回来覆盖恢复值（500）。`test_layout_pip_roundtrip` 改为等宽度真正恢复
再断言。

## 后续回归约定

- 单跑 `test_browser_bridge.py` 中 01–08（含浏览器 tab + resize）多轮；
- 跨 1100/1377 阈值的 resize 压测（至少 100 次，浏览器 tab 打开）；
- 3 slot `--fast` 连跑 5 次，确认不再出现 `_postWindowNeedsUpdateConstraints`；
- 如改了最小宽来源，补 `test_bug_033_window_min_width` 与顶栏降级断言。

## 未做

- 未做 `topBarMinWidth` 解耦（方案 2）；最小宽仍随顶栏降级档变化。
- 未做确定性复现脚本：旧代码下 50 次连续缩放未复现，靠 3 slot fast 的时序复现。
