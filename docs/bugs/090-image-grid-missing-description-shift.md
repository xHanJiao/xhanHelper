# 090 · 图片库无描述卡片整张下沉（2026-12-08）

## 问题表现

图片库（右栏「图片」页）同一行里，部分卡片整体比邻居低约 16pt：图片、来源/体积行、描述一起下移，
但卡片高度看起来和邻居差不多。有描述和没描述的图混排时最明显。

## 根因

`ImageListView.tile` 的描述块是条件渲染：

```swift
if let desc = item.description, !desc.isEmpty {
    Text(desc)...
        .lineLimit(2)
        .padding(.horizontal, 6)
        .padding(.bottom, 6)
}
```

没有描述（`description` 为空，生成图常见）时整格矮 `26 + 6 = 32pt`。
`LazyVGrid` 在同一行内把较矮的格子垂直居中，于是该卡片顶部下沉 `32 / 2 = 16pt`，
看起来像跟邻居错位。

真机 AX 实测（`/tmp/ax_after_fix.json`）：

- 有描述（城堡，description 187 字）：删除按钮 y=132，体积行 y=241；
- 无描述（城市素描，description 空）：删除按钮 y=148，体积行 y=257；
- 差值 16pt，且两张卡标题/描述的内部间距完全一致。

DB 核对：下沉的图（素描 058779c8、动漫 4917c037 / 85c0c6cf、海边 dbac0614）
`CHAR_LENGTH(description) = 0`；对齐的图（37fbf797、6673271e）都有描述。

## 最终方案

描述块改为恒渲染，并固定两行高度（10pt 字号两行 = 26pt），空描述只占位不显示文字：

```swift
Text(item.description ?? "")
    .font(.system(size: 10))
    .lineLimit(2)
    .frame(maxWidth: .infinity, alignment: .leading)
    .frame(height: 26, alignment: .topLeading)
    .padding(.horizontal, 6)
    .padding(.bottom, 6)
```

格子内所有影响高度的块都是固定值：图片 110、标题行 1 行、描述 2 行。

## 验证

- 离屏 `ImageRenderer`：有/无描述混排，修前矮格在行内居中下沉，修后所有图片顶边对齐。
- 真机：用户 Xcode 重编后，图片库首行无描述的卡片与邻居齐平。
- UI 门新增 `tests/test_images.py::test_images_row_top_aligned`：上传两张图，只给其中一张补
  `description`，比较两张卡 `image.tile.*` 的 AX y 坐标。撤掉修复跑 → 红（y 差 9.5pt）；
  修复版跑 → 绿。报告：`.opencode/html/uitest-p0b/20261208-161430/report.html`（红）/
  `20261208-161007/report.html`（绿）。

## 回归 / 复发防线

- `ImageListView.tile` 里不要再**条件渲染**会改变高度的块（描述、标签行）；没有内容也要留固定占位。
- `tests/test_images.py::test_images_row_top_aligned` 已进 `--ship`，改图片格子布局必须让它保持绿。
