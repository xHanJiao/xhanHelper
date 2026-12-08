# 089 · 图片库宽截图缩略图盖住邻居（2026-12-08）

## 问题表现

- 图片库（右栏「图片」页）里有宽截图时，缩略图按高度 110pt 缩放后横向溢出格子，
  以格子中心为轴向左右盖住邻居；竖图正常（溢出的是上下方向，被裁掉了）。
- 真机 AX 实测：出问题的缩略图视图宽 612pt，所在格子只有 168pt；同一格的来源/体积/描述行
  仍按 168pt 正常排版，说明溢出只发生在图片绘制层。

## 根因

`ImageListView.tile` 把缩略图作为 `ZStack` 的直接子视图：

```swift
ZStack {
    Image(platformImage: thumb).resizable().aspectRatio(contentMode: .fill)
}
.frame(height: 110)
.frame(maxWidth: .infinity)
.clipped()
```

在当前 SwiftUI（macOS 27.2）上，`aspectRatio(.fill)` 的宽图会先按高度缩放、宽度超出格子，
而 `.clipped()` 没有裁掉这层横向溢出（竖图的纵向溢出则会正常裁剪）。已用 4.8:1 宽图
在离屏 SwiftUI 里复现；换成 `Color.clear` 容器 + `overlay` 后裁剪正常。

## 最终方案

缩略图容器改为「`Color.clear` 定住格子尺寸，图片只作 `.overlay`（不参与布局），再 `.clipped()`」。
图片不再影响 ZStack/格子的尺寸，宽出来的部分一定会被裁掉。

## 验证

- 离屏对照：同一组 3000×620 宽图，旧写法缩略图互相覆盖；overlay 写法每个格子只显示自己的图。
- 真机：图片库第一行的宽截图不再盖住左右邻居（`ImageListView.tile`）。

## 回归 / 复发防线

- 图片格子不要再用「图片直接当 ZStack 子视图 + `.clipped()`」的写法；宽图必须走
  `Color.clear` / 固定尺寸容器 + overlay。
- UI 门目前没有宽图夹具，这条靠真机人工验证：图片库有宽截图时，缩略图不得越过自己的格子。
