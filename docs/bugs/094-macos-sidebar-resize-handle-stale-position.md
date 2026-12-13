# 094 分隔线拖拽手柄在窗口/侧栏变化后停在旧坐标

- 状态：**待复现 / 待修**（2026-12-13 完整回归首次稳定暴露）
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
- AX `layout.seam.right` 手柄 bounds `x=511, width=15`；窗口内容原点 x=130，
  即手柄停在 content x≈381 —— 正好是会话基线（1180 宽 + 787 侧栏）时的旧位置，偏左约 386pt；
- 桥 `layout.right_handle` 探针 `x=0`（同样没跟上），而 `right_seam` 已是新值；
- 鼠标落点正确（drag 终点 x=777，等于 897−120），说明不是注入坐标算错，而是按在视觉缝上时
  手柄不在那里。

## 影响

- 用户/测试在视觉缝上拖拽可能抓不到手柄；`set_sidebar_width` 或窗口缩放后，
  手柄（15pt 命中区）可能仍停在旧 seam。
- 目前只在完整门独占档（前面跑过 43 条侵入用例）稳定复现；单跑 / 新实例不复现，
  真机日常路径（用户自己拖窗口/侧栏）待复现。
- 不是 093 的 AppKit 约束崩溃：没有新增 `xhanHelper-*.ips`。

## 初步判断

`ResizableDivider` 的手柄 offset 依赖 `seamX` 绑定，而 `seamX` 由 `SeamMarker` 的
GeometryReader 回报。窗口尺寸/侧栏宽度变化后，`right_seam` 探针已更新，但手柄的
AX 位置和 `right_handle` 探针还是旧值——疑似手柄 overlay 没有随绑定重新渲染，
或读到了旧的 `seamX`。

## 下一步

1. 真机复现：缩放窗口 / 关开右栏 / 切面板后，把鼠标放到视觉缝上看光标是否变成 resize；
2. 查 `ContentView.seamXBinding` → `SeamMarker` 的 `onChange` → `ResizableDivider.offset`
   这条更新链，确认是 SwiftUI 观察/布局时序还是 bridge 改宽的路径问题；
3. 修好后让两条分隔线用例在完整门里连跑两轮，确认不再 flaky；
4. 在此之前，这两条按 known-flaky 记（首跑落空、重跑通过），不当作 093 回归。
