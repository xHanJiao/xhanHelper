# 085 · macOS 草稿托盘：上传中的缩略图被撑宽、角标跑到图外

<!-- layout -->
> 回归样例：`tests/test_layout.py::test_bug_085_tray_cells`（自动化；DEBUG 桥注入两态）。

## 问题表现

2026-12-05，macOS 聊天输入栏选两张图待发（选图即传）。截图里：

- 第二张图（还在上传）被推到格子的右边，左侧空出一段；
- 上传转圈角标没有贴在图上，而是悬在两张图之间的空档里；
- 「+」「清空」两格跟着整体右移，压到下面发送按钮上方，看起来像整行错位。

上传完成后（角标消失）格子又缩回正常宽度，整排跳一下。

## 根因

`AttachmentViews.swift` 的 `AttachmentTray.thumbCell` 里，上传状态角标用
`.frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .bottomLeading)` 撑满格子来贴角。
这个「无限大」让**整个 ZStack 格子变成可伸缩**：

1. 折叠行是 `HStack { thumb…; +; 清空; Spacer }`，剩余宽度会分给弹性子视图；
2. 正在上传的那一格被撑宽（实测 56pt → 约 80pt），其余格子尺寸不变；
3. ZStack 是 `alignment: .topTrailing`，56pt 的图被摆到撑宽后格子的右缘；
4. 角标按 `.bottomLeading` 落在格子左下角 —— 也就是图左边的空档里。

已传完的格子走 `case .uploaded: EmptyView()`，没有弹性子视图，所以尺寸正常。
这就是「只有上传中的那张错位」的原因。角标是 1b8bab89（选图即传）引入的。

截图为 2x（56pt = 112px），像素量与上述机制完全吻合：

| 元素 | 实测 x（px） |
|---|---|
| 图 1 | 78–190 |
| 图 2 的**格子** | 206–366（160px = 80pt） |
| 图 2 的**图片** | 254–366（贴格子右缘） |
| 转圈角标 | ~210–245（格子左下角空档） |
| 「+」 | 382–494 |
| 「清空」 | 510–622 |

整行按 `56 + 8 + 80 + 8 + 56 + 8 + 56` 排布，与实测一致。

## 修复方案

给 `thumbCell` 的 ZStack 钉死缩略图尺寸，格子不再参与弹性分配：

```swift
ZStack(alignment: .topTrailing) { … }
    .frame(width: thumbSize, height: thumbSize)
```

角标里的 `maxWidth/maxHeight: .infinity` 保留（它只负责把角标贴到格子左下角），
格子固定后 `.pending / .uploading / .failed` 各态都不再撑宽。

影响面只有草稿托盘：消息图片条、展开网格、折叠「+N」格都用固定尺寸，不受影响。

## 验证

- 离屏自检（临时 ImageRenderer 靶，不入库）：用两张图（一张 `.uploaded`、一张 `.uploading`）渲染 `AttachmentTray`：
  - 修前：第二格被撑宽、图贴格子右缘、角标悬在两张图之间，与原截图一致；
  - 修后：四格等宽，角标贴在缩略图左下角。
- 真机：⌘B 后一次选 6 张图（并发上限 4，后面的会长时间停在 pending），
  或限速网络选 2 张，确认格子不被撑宽、转圈贴在缩略图左下角，上传完成后不跳。
  离屏渲染把 `ProgressView` 画成禁止符号，角标观感以真机为准。

## 后续（若需求变化）

如果以后希望角标始终贴着**图片**而不是格子（例如格子再引入别的弹性元素），
应改成 `.overlay(alignment: .bottomLeading)` 挂在缩略图本身上，而不是继续放宽 frame。
