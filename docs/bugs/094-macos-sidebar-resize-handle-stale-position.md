# 094 分隔线拖拽手柄在窗口/侧栏变化后停在旧坐标

- 状态：**已修**（2026-12-13）；单跑两条分隔线用例 2 轮全绿
- 发现：2026-12-13，`run_parallel.sh --regress` 独占档；
  `test_bug_resize_seam_drag` / `test_bug_resize_seam_drag_limits` 首跑落空、coordinator 重跑通过
- 关联：`docs/design/mac-apps/browser-uitest-harness/state-map.md`、
  `client/xHelper/scripts/uitest/tests/xhan_helper/test_layout.py`

## 问题表现

测试把窗口设到 1200×870、右栏宽度设到 424 后，按布局探针的 seam
（content x=766.5 → screen x≈897）从视觉缝向左拖 120pt，宽度不变（424 → 424）。
同一实例内 `_drag_seam` 的两次尝试都落空；coordinator 重跑（新实例、只跑这两条）通过。

失败现场（`.opencode/html/uitest-p0b/20261213-094829-parallel/exclusive/artifacts/`）：

- `layout.right_seam.x = 766.5`（新位置，对应 1200 宽 + 424 侧栏）；
- AX `layout.seam.right` 手柄 bounds `x=511, width=15`（屏幕坐标；窗口内容原点 x=130，
  即手柄停在 content x≈381 —— 会话基线 1180 宽 + 787 侧栏时的旧位置，偏左约 386pt）；
- 鼠标落点正确（drag 终点 x=777，等于 897−120），说明不是注入坐标算错，而是手柄真的不在缝上。

## 根因

`ResizableDivider.swift` 的 `SeamMarker` 用 `GeometryReader + onChange(of: proxy.frame(...).minX)`
把缝的位置回写给 `seamX`。`GeometryReader` 只在**自身尺寸变化**时重算；缝宽恒为 1pt，
**纯位置变化（只改窗口/侧栏宽度、高度不变）时 `onChange` 的表达式不会被重新求值**，
`seamX` 停在旧值，手柄 `.offset(x: seamX - 7.5)` 跟着停在旧缝。

高度一变就碰巧刷新 —— 这解释了全部复现规律：

- 单跑/新实例：窗口从别的高度 resize 到 870，高度变化触发重算 → 通过；
- 完整独占档：前面的用例已把窗口定在 870 高，本条只改宽 → `seamX` 不刷新 → 首跑落空；
- coordinator 重跑：新实例、起始尺寸不同 → 又通过。

同一位置的 A/B 对照：ContentView 上挂的 `.onGeometryChange` 探针读到新值 766.5，而绑定仍是旧值。

## 测试工具的误读（已一并修掉）

`layout.right_handle` 探针当时读数为 `x=0`，曾被当成“手柄也没跟上”的证据。
实际是 `onGeometryChange` **读不到 `.offset`**（offset 是渲染变换，不参与布局几何），
这个探针从上线起就恒为布局原点，没有任何信息量。已删除该探针（含 `LayoutProbe.Key.rightHandle`）。

## 修复

`client/xHelper/xHelper/Shared/Views/ResizableDivider.swift`：

- `SeamMarker` 改用 `.onGeometryChange(for: CGFloat.self)`（对位置变化敏感），并把缝的 x
  写进 `ResizeGhostState.seams`（手柄专用的 ObservableObject），不再写 `ContentView` 的
  `WindowLayoutState`。原因：`WindowLayoutState` 是**故意不发布**的“非观察盒子”
  （093 的纪律），写进去不会触发手柄重算，深序列里就停在旧缝；
  写到 `ghost` 只会让 `ResizableDivider` 重算，不重渲染整窗。
- 写入延迟到下一拍（`DispatchQueue.main.async`）：布局回调里同步发布会被 SwiftUI 丢弃。
- 删除 `right_handle` 探针（测不到 offset，只会误导）。

`client/xHelper/scripts/uitest/tests/xhan_helper/test_layout.py`：

- `test_bug_resize_seam_drag` 增加 094 回归步骤：先把窗口/侧栏设到目标值，再关/开右栏
  让 `SeamMarker` 重建（重建时位置不变），然后重新设置同样的值再拖拽。这正好复现
  “只改宽不改高 + 重插后无变化”的失败路径；
- `_drag_seam` 两次都落空时，抓 AX 手柄中心与视觉缝的屏幕坐标差写进日志，
  下次再出同类问题直接看到“手柄偏了多少”，不用事后翻 artifact。

## 验证

- 2026-12-13 首版修复（只换 API）单跑两轮通过，但完整 `--deep` 序列里首跑仍失败
  （`-- 20261213-123319`）：AX 手柄在 content x=403.5、视觉缝 766.5。定位到“布局回调里
  同步写 `@Published` 被丢弃”，补上延迟写。
- 2026-12-13 复验（`20261213-deepfix`）：跑
  `journey_05 → 033[False/True] → resize_seam_drag → _limits` 共 6 条全过；
  其中 `test_bug_resize_seam_drag` 已包含「关/开右栏让 SeamMarker 重建、位置不变」的
  094 回归步骤。中途真实触发一次「用户操作 → 暂停 → 重跑」并通过。

## 后续变更

- 2026-12-26（`docs/bugs/104`）：`SeamMarker` 的异步写入改走 `ResizeGhostState.reportSeam` + `SeamReportGate`（最新上报才允许落地），修掉「最终坐标因与已发布旧值相等被跳过、先前排队的过渡坐标随后覆盖」的竞态；094 的 `onGeometryChange` + 延后写结论不变。

## 下一步

- 完整门回归时确认两条拖拽仍在 `--deep` / `--regress` 首跑绿；
  若再落空，日志里的 `diagnostic: AX 手柄中心屏幕 x=…，视觉缝屏幕 x=…` 可直接定位。
- 不是 093 的 AppKit 约束崩溃：没有新增 `xhanHelper-*.ips`。
