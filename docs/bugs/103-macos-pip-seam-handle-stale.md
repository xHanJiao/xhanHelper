# 103 切换 PiP 后中缝拖拽手柄偶现停在过渡位置

- 状态：**定位中（待实现与验证）**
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

（待实现）`ResizeGhostState` 同步记录每个 id 的最新上报坐标（不发布），下一拍只落地仍是最新的值；`SeamMarker` 改走上报方法，过渡坐标不会再覆盖更新位置。

## 回归

- 扩展 `client/xHelper/scripts/uitest/tests/xhan_helper/test_layout.py::test_layout_pip_roundtrip`：多轮开关 PiP（含同宽恢复与改窗宽），退出后校验 AX 手柄中心与 `right_seam` 探针的屏幕 x 偏差。
