# 103 切换 PiP 后中缝拖拽手柄偶现停在过渡位置

- 状态：**已修**（2026-12-26）；待真机复验与 release `--regress` 跑 UI 用例
- 发现：2026-12-26，macOS 客户端偶现（多次）
- 关联：`docs/bugs/094-macos-sidebar-resize-handle-stale-position.md`（同一组件，094 修复引入的竞态）

## 问题表现

右侧栏打开时切换顶栏「最大化侧栏内容 / 还原侧栏」（PiP）开关，退出 PiP 后中间与右栏之间的中缝拖拽手柄偶现停在错误位置：真实中缝处 hover 线/可拖区域消失，无法调宽；再切一次 PiP 就能恢复。

## 根因

`ResizableDivider.swift` 的 `SeamMarker` 把中缝坐标延迟一拍写入 `ghost.seams`，但去重判断在派发时读取的 `ghost.seams` 可能还没包含更早排队的写入：

```swift
guard abs((ghost.seams[id] ?? -1) - new) > 0.5 else { return }
DispatchQueue.main.async { ghost.seams[id] = new }
```

退出 PiP 时：

1. `isPipChat` 变 false，`SeamMarker` 立刻重建；但 `rightSidebar.width` 的恢复延后一拍执行，此时右栏仍是 PiP 的满窗宽，`SeamMarker` 先上报一个过渡坐标；
2. 该过渡坐标走 `DispatchQueue.main.async` 排队；
3. 下一拍宽度恢复为进入 PiP 前的值，最终坐标恰好等于 `ghost.seams["right"]` 里的旧值，guard 判定「没变」直接跳过；
4. 先前排队的过渡坐标随后落地，把 `ghost.seams["right"]` 覆盖成过渡位置。

`ResizableDivider` 的 15pt 拖拽手柄 / hover 线按 `ghost.seams["right"]` 偏移，于是停在过渡位置。再切一次 PiP 时旧值与真实位置不再相等，最终上报通过 guard，所以能恢复。

线上日志（`~/Library/Caches/com.xhan.xhanHelper/logs/current.log`）中退出 PiP 常见 `enter: prePipWidth=787` → `exit: restoredWidth=787`，即最终坐标 = 进入前旧值，满足第 3 步条件。偶现程度取决于过渡布局回调与异步写入的先后顺序。

## 最终方案

- 新增纯逻辑 `SeamReportGate`（`Shared/Views/SeamReportGate.swift`）：`record(id:x:)` 只记最新上报，`shouldPublish(id:x:published:)` 在异步落地时复查「仍是最新」且「与已发布位置确有变化」。
- `ResizeGhostState.reportSeam(id:x:)` 改走该闸门：`SeamMarker` 的 `onGeometryChange` 只调 `record`，`DispatchQueue.main.async` 落地前过 `shouldPublish`。被更新上报取代的过渡坐标必被丢弃，不可能反超最终坐标；也不再把已发布的旧值当派发前去重基线。
- `ResizableDivider` 读取的 `ghost.seams` 与 `ContentView` 布局均不变，不触碰 093 的约束更新纪律。
- SwiftPM 单测 `Tests/SeamReportGateTests` 钉住三条：过渡坐标 400 后到最终坐标 867 → 400 不得落地；顺序上报只落最新；亚像素抖动不重复发布、不同 id 隔离。

## 回归

- 扩展 `client/xHelper/scripts/uitest/tests/xhan_helper/test_layout.py::test_layout_pip_roundtrip`：连续 4 轮开关 PiP（含同宽恢复、PiP 期间改窗宽到 1000 再回 1379），退出后校验 AX 手柄中心（`layout.seam.right`）与 `right_seam` 探针的屏幕 x 偏差 ≤ 8pt。
- 验证口径：本地 `swift test --filter SeamReportGateTests` 通过；UI 用例未打 `regress`/`intrusive` 标记，会随 safe/fast/ship/regress 执行；本 worktree 只做 collect 自检，待用 `uitestd submit --worktree . --only tests/xhan_helper/test_layout.py::test_layout_pip_roundtrip` 真机补跑回填证据。
