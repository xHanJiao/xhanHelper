# 聊天内联卡片 · 左右分栏（chat-card-split）

> 状态：已定稿（2026-12-06）。方案主稿见 `mockup.html`（浅/深两色可切）。
>
> 估算（开工）：5 面 / 1 缝 / 1–2 次真机往返 / 1 个待拍决定 · ~2–4h
>
> 估算（定稿）：5 面 / 1 缝 / 1 次真机往返 / 0 个待拍决定 · ~2–3h

## 一、要解决什么

聊天里的三类内联卡片（灵阅 HTML 产物 / 文档 / 生成图片）各自一套长相：文档与灵阅是纯文字卡，图片卡左侧铺 64×64 实际缩略图。信息层级和视觉语言都不统一。

用户拍板：统一成**左右分栏卡**——左栏承担「这是什么」，严格复用右侧栏首页那套 `sidebar_*` 插画；右栏承担「标题 + 正文」。左栏与右栏之间**不画分隔线**，接缝用「淡染带渐隐」处理。

## 二、最终口径

### 2.1 尺寸

所有聊天卡片统一 **240 × 96**（一轮出 1 张还是多张都一样；2026-12-09 起单张不再放大）：

| | 统一尺寸 |
|---|---|
| 整卡 | 240 × 96 |
| 左栏 | 80 |
| 圆角 | 16 |
| 左栏插画留白 | 4 |

### 2.2 左栏

- 插画固定用右侧栏首页同一套 asset：
  - 文档 → `sidebar_document`
  - 灵阅 HTML → `sidebar_artifact`
  - 生成图片 → `sidebar_images`
- 插画 `scaledToFit`、垂直居中；不裁切、不换成 SF Symbol。
- 底色：`appAccent` 淡染（浅色 14% → 4%，深色 20% → 6%），从 70% 处开始向右渐隐，100% 处完全落到内容底色 `surfaceInput`。**没有描边、没有分隔线。**
- iOS 没有这套 asset（且 iOS 已基本弃用）：左栏只画淡染空底，保证 iOS target 能编译；图片/文档卡在 iOS 上仍可正常点击。

### 2.3 右栏

内边距 12/10/10/10；标题 13pt semibold、最多 2 行；正文 11pt、`assistantText` 60%、最多 2 行；标题与正文间距 4。文字块垂直居中，右侧留 14pt 给 chevron。

文档卡 / 灵阅卡右缘居中放一个 8pt 的 `chevron.right`，`assistantText` 32%，提示整卡可点。

### 2.4 图片卡

- 左栏同样用 `sidebar_images` 插画，**不铺实际缩略图**（2026-12-06 试过满铺与画框两种，均破坏插画语言，已撤销）。
- 右栏标题：ready 用**生成时的提示词**（2 行截断，同批多张图靠它区分）；老图没有提示词时退回「图片已生成」。生成中 / 失败 / 已清理仍显示状态文案。正文＝尺寸与比例（最多 1 行）。
- 底部固定行：`JPEG` 等格式标签 + 下载按钮（无障碍标识 `chat.image-card.download`）；生成中时下载按钮换成「停止」。
- 插画上叠状态：生成中显示 `ProgressView`；失败叠红色感叹号；已清理压一层半透明底色（压暗插画）。
- 卡内不加载缩略图；点卡打开灯箱看大图。下载仍走原接口。

### 2.5 卡内交互

- 文档卡 / 灵阅卡：整卡是 `Button`，点击行为不变。
- 图片卡：仍是整卡点击（`onTapGesture` + `.isButton` 无障碍 traits），只有 ready 态可打开；下载/停止按钮各自独立响应。
- `chat.image-card` 无障碍标识保留在图片卡的标题文本上（UI 回归依赖）；ready 的下载按钮带 `chat.image-card.download`。

## 三、不做什么

- 不改卡片条的分组、按宽度折叠、「＋N」、展开后自动收起。
- 不改右栏列表 `CardView`、`ChartBubble`。
- 不改后端接口与数据字段。
- 不为 iOS 补插画 asset（只保证编译）。
- 不剥摘要预览里的 `**` 标记（建议未获批准）。
- 不改 Web 前端的 `220×96` 卡片（本次只动 macOS Swift 客户端）。

## 四、影响文件

- 新增 `client/xHelper/xHelper/Shared/Views/ChatRefCard.swift`：共用分栏外壳 + 文本块。
- 新增 `client/xHelper/xHelper/Shared/Views/ImageRefCardView.swift`：图片卡的纯展示层（无网络依赖，快照靶直接复用）。
- 改造 `HTMLArtifactCard.swift` / `DocumentRefCard.swift` / `ImageRefCard.swift`（后者保留下载与 iOS 分享逻辑）。
- `ArtifactCardStrip.swift`：单张尺寸、条内尺寸、左栏宽、圆角全部收进 `ArtifactCardMetrics`；条高 92 → 96。
- `client/xHelper/scripts/snapshot-cardstrip.swift` / `.sh`：快照靶加入 HTML 卡、图片卡，更新尺寸。
- `docs/design/html-artifact/design.md`、`docs/design/local-artifacts/design.md`、`docs/design/image-generation/design.md`：同步卡片规格。

## 五、验收

- macOS / iOS `swiftc -typecheck` 通过。
- `snapshot-cardstrip.sh` 浅/深渲染出三张单卡与混合卡片条，形态与 `mockup.html` 一致。
- `run_uitest.sh --ship` exit 0；图片旅程仍能等到 `chat.image-card` 与 ready 下载按钮 `chat.image-card.download`。
- 真机点卡：文档/灵阅开右栏，图片开灯箱；图片下载按钮可用。

## 六、后续变更

### 2026-12-06 · 图片卡标题改用提示词

- 用户否掉「左栏铺实际缩略图」（满铺与缩进画框都试过）：破坏插画语言。但「图片已生成 + 尺寸比例」同批多张完全一样，分不清哪张是哪张。
- 定稿：左栏固定 `sidebar_images` 插画；右栏标题 ready 时用生成时的提示词（2 行截断），老图没有 prompt 退回「图片已生成」；尺寸比例留在正文。
- 数据：服务端 `model.ImageCard` 加 `prompt`（生成时取 `req.Prompt`，截到描述列宽 500 字；回载时用 `ImageAsset.Description` 兜底，12-06 前的生成图可能为空）。SSE `image_card` / `tool_result` / `image_cards` 三处同构。
- UI 回归契约：ready 判定从「标题文本＝图片已生成」改为等 `chat.image-card.download`。
- 影响：`server/internal/{model/image_card.go,tool/image_gen.go,controller/conversations.go}` 及测试、`Shared/Models/ImageCard.swift`（`cardTitle`）、`Shared/Views/ImageRefCardView.swift`、`scripts/uitest/tests/test_journeys.py`、`mockup.html`、`docs/design/image-generation/design.md`。

### 2026-12-06 · 卡片条高度收紧

- 用户真机反馈条内卡片偏高：条内整卡 240×120 → 240×96（单张 360×180 不变）。
- 影响：`ArtifactCardStrip.swift`、`mockup.html`；`snapshot-cardstrip.sh` 复渲确认文档/灵阅/图片三类卡仍完整。

### 2026-12-09 · 新增账单卡与记忆卡

- 卡片类型从三类扩到五类：账单（`sidebar_bills`，title=一级/二级，正文=项目·金额）与记忆（`sidebar_memory`，title=topic，正文=memory_value），外观、尺寸、圆角、chevron 全部复用 `ChatRefCard` / `ArtifactCardMetrics`。
- 出卡只认写操作：`bookkeeping.create_bill` / `update_bill`、`record_memory` 的 `add` / `update`；查询、作废、delete/confirm 不出卡。与文档卡同用「同 id 只留最新」去重。
- 点击：账单开右栏账单列表；记忆按 id 拉最新记录后开记忆面板并弹 `MemoryDetailOverlay`，被合并/删除时 Toast。
- 影响：`Shared/LocalArtifacts/{BillRef,MemoryRef,LocalArtifact}.swift`、`Models/LocalToolResultData.swift`、`Views/{BillRefCard,MemoryRefCard,MessageListView,ChatView,ContentView,MemoryListView}.swift`、`ViewModels/{ChatViewModel,ChatTabManager,MemoryViewModel}.swift`、`Services/{APIClient,SidebarEntryCoordinator}.swift`、`agent/record_loop.go`、`scripts/snapshot-cardstrip.{swift,sh}`、`docs/design/memory-note-rework/design.md`。

### 2026-12-09 · 卡片条收起态改叠卡

- 用户否掉虚线「＋N」格：不好看、没质感、不要数字；并要求叠卡不能显得比单卡高。
- 定稿：收起态最后一张可见卡背后垫两层卡背（右错 4.5/9pt、上下内缩 2/4pt、层间向下微阴影 + 渐变描边），前卡不投外阴影、右缘只描接缝；展开热区＝右缘卡背条 + 8pt 卡面（整卡高），卡面原交互不变。张数只在 tooltip / AX 文案。
- 尺寸不变：单张与条内仍是 240×96，条高不变；本次只改收起态形态与展开入口。
- 详见 `docs/design/local-artifacts/design.md` 2026-12-09 条。影响：`Views/ArtifactCardStrip.swift`、`Views/ThumbRowLayout.swift`、`CardStripLayoutTests.swift`、`scripts/uitest/*`。

### 2026-12-09 · 卡片统一尺寸

- 用户反馈：一轮只出一张卡时明显比多张时的条内卡大。口径：**不论一轮出几张，聊天卡片统一 240×96**（左栏 80、圆角 16、紧凑字号/内边距），单张不再放大。
- 实现：`ChatRefCard` 只保留一档尺寸并自己钉死 240×96；各卡片视图删掉 `width`/`height` 参数与 `compact` 分支；`MessageListView` 单张也走条内卡渲染；快照靶与预览同步。
- UI 约束：`test_journeys.py::test_journey_06_card_size_uniform`（`--regress`）在真实会话里分别制造「单张一轮」与「同轮两张」，按 AX bounds 断言宽高完全一致。
- 影响：`Views/{ArtifactCardStrip,ChatRefCard,HTMLArtifactCard,DocumentRefCard,ImageRefCard,ImageRefCardView,BillRefCard,MemoryRefCard,MessageListView}.swift`、`scripts/snapshot-cardstrip.swift`、`scripts/uitest/{native.py,tests/test_journeys.py,baseline/*}`、`docs/design/{html-artifact,local-artifacts,image-generation,chat-card-bills-memory}/design.md`。

### 2026-12-09 · 叠卡展开热区收紧到卡背条

- 用户反馈：截图里红框圈住的 `>` 是**卡面自己的「打开」箭头**（`ChatRefCard.showsChevron`），和展开热区贴在一起，两个语义打架；问过「整卡当热区」「末卡不展示内容只表示折叠」两个替代方案。
- 定稿（方案 A）：**卡片 = 打开记录，右缘卡背 = 展开**。`deckPeek` 9 → 14（两层合计 28pt），`deckTab` 只覆盖卡背露出段、不再压卡面 8pt；hover 时卡背染 `appAccent` 18% + 手型光标。
- 不做整卡热区（会吞掉前卡的打开动作，同一张卡在队首/队尾行为不一致）；不做整张空白末卡（240×96 白占一格，少露一张真卡）。
- 影响：`Views/ArtifactCardStrip.swift`、`scripts/uitest/tests/test_journeys.py`、`scripts/uitest/baseline/coverage.md`、`docs/design/local-artifacts/design.md`。

### 2026-12-10 · 叠卡层数按实际藏卡数

- 用户反馈：一轮只有两张卡时，收起态也画两层卡背，看着像三张，点开才发现只有两张。
- 定稿：卡背层数 = `min(2, 实际藏卡数)`——只藏 1 张时只垫一层；单层探出宽取 `deckPeek`（14pt），`deck` 的占宽与展开热区跟着实际卡背宽走（仅 peek 被钳到 0 时用 20pt 热区兜底，正常不压卡面）。布局算式与「卡片=打开、卡背=展开」语义不变。
- 范围不止 2 张：3 张卡里露 2 张（只藏 1 张）同样由两层变一层，快照 `04-三张-收起-620` 会变；藏 ≥2 张的形态不变。
- 实现：`ThumbRowLayout.deckLayerCount(hidden:)` / `deckWidth(peek:layerPeek:hidden:)` + `CardStripLayoutTests` 断言；快照靶新增「2 张 · 356 超窄 · 收起」镜头。
- 影响：`Views/ArtifactCardStrip.swift`、`Views/ThumbRowLayout.swift`、`Tests/ThumbRowLayoutTests/CardStripLayoutTests.swift`、`scripts/snapshot-cardstrip.swift`、`docs/design/local-artifacts/design.md`。

## AGENTS.md 影响

- 无（本次仅调整叠卡渲染层数，不新增/删除包、Tool、配置、SSE 事件或验收门）。
