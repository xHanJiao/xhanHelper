# 新手引导与帮助中心

## 要解决什么

第一次进入的用户，界面上的输入、发送、卡片点两下就会；猜不到的是「右侧栏每个入口是什么、
内容从哪来」。方案是**一套 7 步实拍轮播**：首次启动时自动出现一次，之后随时可从帮助重看；
帮助中心（`⇧⌘/`）里放同一套轮播，外加「更多」菜单说明与快捷键表。

## 一套轮播，两处承载

- **首启**：进入主界面约 0.7 秒后弹整窗浮层（窗口压暗 + 居中卡片），从第 1 步开始。
  不显示「跳过 / 开始使用」按钮：点击卡片以外的任意区域即退出，写 `seen` 并关闭；
  退出后浮出一条提示，说明可随时在「帮助 → 快速上手」中重看。
- **帮助 → 快速上手**：同一组件内嵌，无「跳过」，也不显示「再看一遍」按钮；重看走页面底部「重看新手引导」。
- **重看新手引导**：帮助底部按钮 → 关帮助 → 重新打开首启浮层（从第 1 步）。
- `seen` 存 `LocalPaths.scoped("xhan_onboarding_coach_seen")`，按 dev/prod 分域；直接关窗不算看过，
  下次启动还会弹。UI 测试实例（`XHAN_UITEST_SLUG` 存在）不自动弹，但「重看」可用。
- 浮层显示期间不出现「暂无消息」空态。

## 七步

| # | 主题 | 截图资产 |
|---|---|---|
| 1 | 01 · 首页 / 标签栏 | `help-tour-07-home` |
| 2 | 02 · 浏览器 | `help-tour-02-browser` |
| 3 | 03 · 文档 | `help-tour-04-document` |
| 4 | 04 · 灵阅 | `help-tour-05-artifact` |
| 5 | 05 · 记账 | `help-tour-01-bills` |
| 6 | 06 · 图片 | `help-tour-06-images` |
| 7 | 07 · 书架 | `help-tour-03-books` |

截图：浅色 / 深色两套（asset catalog 按外观自动切换）、测试实例、旅行主题演示数据（假数据），七张图串成一次杭州周末：
首页对话由用户一句「介绍一下你自己吧」触发，agent 用完整的一段话自我介绍（住在电脑里、
会记事 / 记账 / 查东西 / 做灵阅、说话直接）→ 浏览器查攻略 → 文档整理 + 划线批注 →
灵阅图文攻略 → 旅行记账 → 上传旅行照片（聊天记录里带缩略图，右栏图片页同步） → 书架。
取景为整个 app 窗口（中栏 + 右栏），轮播里按可用高度等比缩放
（首启固定 500，帮助随 sheet 高度）。

## 轮播交互

- 顶部「快速上手」+ `n / 7`；7 段进度条，当前段按 **20 秒**填满，可点击跳步。
- 自动前进：20 秒/步，最后一步停住；手动切页重置计时；不提供暂停。
- 实景图左右各一枚圆形箭头（SF Symbols `arrow.left` / `arrow.right`）：第一张左箭头置灰、
  最后一张右箭头置灰（仍吞掉方向键，避免漏给下层滚动）；左右方向键与触控板双指横滑同样切页。
- 底部：帮助与首启都不显示按钮；首启点卡片外部退出，帮助重看走页面底部「重看新手引导」。
- 首启浮层：整窗压暗 0.50（浅）/ 0.42（深），卡片宽 `min(920, 窗口宽 - 64)`、18pt 圆角、外投影；
  卡片底与帮助 sheet 同用 `AppBackdrop`（照片底图 + 白霜），不铺纯色；
  实景图高 532；窗口过矮时卡片内部滚动，不横向溢出。帮助里的轮播占内容区宽度，实景图高度为
  `sheet 高 - 192`（最小 360）。

## 帮助中心

入口：`⇧⌘/`（AppDelegate keyCode 44 兜底）与右栏首页「更多 → 帮助」。sheet 上限 1180×780，
四周留 24pt；主窗口更小时按「窗口 − 24」收缩（打开时取一次），左侧三个分区：

### 快速上手

同一套 7 步轮播；底部「重看新手引导」。

### 更多

右栏首页右下角「更多」菜单的说明，7 项，四张卡：「01 内容」全宽（3 项横排）、
「02 查看」「03 工具」并排，底部一张入口提示卡（⋯ 在右栏首页右下角）：

- **01 内容**
  - 记忆：agent 记住的长期事实、偏好与决定。
  - 事件：把相关记忆归到一起的事件线；agent 通过它了解一件事的来龙去脉。
  - 智能体：把一类工作沉淀成智能体；以后同类任务在输入栏绑定它，不用再重新描述。
- **02 查看**
  - 备忘：待办提醒，按到期时间排序。
  - 已归档会话：归档过的会话；可恢复到最近会话。
- **03 工具**
  - 我的画像：agent 在聊天过程中形成的用户画像；可以在这里查看和修正。
  - 快捷键：打开快捷键表；同帮助里的快捷键。

不介绍监控看板与诊断日志：帮助面向非管理员。菜单可见性问题见
`docs/bugs/091-more-menu-admin-items.md`。

### 快捷键

复用 `ShortcutGuideView` 的静态表，不维护第二份；含 `⇧⌘/ 打开帮助`。

### 界面地图（已删除）

原「界面地图」与快速上手重复；其中独有的首页 / 标签栏信息并入第 1 步。

## 验收标准

- 首启（非 UI 测试实例、seen=false）约 0.7 秒后出现浮层，第 1 步为「01 · 首页 / 标签栏」；
  步骤标题在「快速上手」标题行内；顺序为首页 → 浏览器 → 文档 → 灵阅 → 记账 → 图片 → 书架。
- 点实景图左右的圆形箭头、按左右方向键或双指横滑可逐页切换；点进度段可跳步；不提供暂停。
- 首启点卡片以外的任意区域关闭并写 seen，随后出现「帮助 → 快速上手」可重看的提示；再次启动不自动出现。
- 帮助「重看新手引导」关闭帮助并从第 1 步重开浮层。
- 帮助三个分区可切换；「更多」页 7 项文案与上表一致，无监控看板/诊断日志/页脚。
- 帮助 sheet 随主窗口放大，实景图左右各有圆形箭头，窗口放大后图片同步变大。
- 浮层在 1180×800 与 900×400 下完整可见或内部滚动；不横向溢出。
- UI 测试实例不自动弹引导；既有 UI 用例不受影响。

## 测试

- SwiftPM `OnboardingCoreTests`：7 页边界（1→2、6→7、7→结束、越界）、步骤数据 7 条且资产名唯一、
  首启判定（看过/测试实例）。
- UI：`test_deep_probe.py::test_deep_05_help_and_replay`（intrusive）——`⇧⌘/` 打开帮助 →
  快速上手轮播圆形箭头/左右方向键/点进度 →「重看新手引导」弹浮层 →
  点卡片外部关闭、写 seen 并出现重看提示；并用 `layout` 探针断
  中栏/输入栏铺满窗口、浮层卡片在窗口内。双指横滑由人工验证。

## 影响文件

- `client/xHelper/xHelper/Shared/Views/OnboardingCoach.swift`（7 步数据 + 页序 + 首启判定）
- `client/xHelper/xHelper/Shared/Views/OnboardingCoachView.swift`（轮播 + 首启浮层）
- `client/xHelper/xHelper/Shared/Views/ContentView.swift`（首启、重看）
- `client/xHelper/xHelper/Shared/Views/MessageListView.swift`（空态让位）
- `client/xHelper/xHelper/Shared/Views/AttachmentViews.swift`（`TrackpadSwipeMonitor` 复用）
- `client/xHelper/xHelperMac/HelpView.swift`（快速上手 / 更多 / 快捷键）
- `client/xHelper/xHelperMac/Assets.xcassets/help-tour-*`（7 张截图）
- `client/xHelper/Package.swift` + `Tests/OnboardingCoreTests/`
- `client/xHelper/scripts/uitest/tests/test_deep_probe.py` + `baseline/suite.json`

## 不做

- 不做后端改动、不做 `isAdmin` 接入（菜单可见性另见 Bug 091）。
- 不做全屏 tour、清单式 onboarding、文档站。
- 不现场打开网页/文档演示（截图代替）。
- 不承诺文档版本/回滚；不把 `⌘T` 写成通用新建标签。

## AGENTS.md 影响

- 客户端（client/xHelper）— 首次进入主界面会弹 7 步实拍轮播；帮助中心含快速上手、更多、快捷键。
- 客户端（client/xHelper）— 帮助与首启共用同一套轮播组件；新增 7 张 `help-tour-*` 截图资产（各含浅色 / 深色两张，按外观自动切换）。

## 后续变更

- 2026-12-09：自动前进 5 秒 → 20 秒；删除帮助标题副标题与 7 条步骤说明（只留 `NN · 主题` 这类标题）；删除帮助标题旁的快捷键角标；快捷键表由 `⌘?` 改为 `⇧⌘/`（实际按键 Command+Shift+/）。影响 `OnboardingCoachView.swift`、`OnboardingCoach.swift`、`HelpView.swift`、`ShortcutGuideView.swift`、`test_deep_probe.py`。
- 2026-12-09：帮助 sheet 放大到主窗口约 84%×88%；轮播去掉「上一步 / 下一步」文字按钮与暂停，改为实景图左右圆形箭头（`arrow.left/right`）；左右方向键、触控板双指横滑切页。影响 `ContentView.swift`、`HelpView.swift`、`OnboardingCoachView.swift`、`AttachmentViews.swift`、`test_deep_probe.py`。
- 2026-12-09：快速上手第 1 步改为「首页 / 标签栏」（原第 7 步提前，其余顺延重编号），并加一句布局说明（左对话 / 右功能区；`⌘⇧M` 最大化 / 还原；右上角侧栏按钮收起）。影响 `OnboardingCoach.swift`、`OnboardingCoachView.swift`、`OnboardingCoachTests.swift`、`test_deep_probe.py`。
- 2026-12-09：七步顺序改为首页 → 浏览器 → 文档 → 灵阅 → 记账 → 图片 → 书架，截图改成一次杭州周末的演示线：浏览器 Bing 图片搜索、文档结构化行程 + 3 条划线批注 + AI 回复、灵阅图文攻略、旅行记账、上传旅行照片；记账和图片不再是孤立的功能演示。影响 `OnboardingCoach.swift`、`OnboardingCoachTests.swift`、`test_deep_probe.py`、`docs/design/onboarding/design.md` 与 7 张 `help-tour-*` 截图。
- 2026-12-09：帮助 sheet 放大到主窗口约 94%×94%（四周留 24pt）；首启浮层卡片放大到 `min(920, 窗口宽 - 64)`。第 1 步截图改为「介绍一下你自己吧」触发、agent 完整自我介绍的对话。影响 `ContentView.swift`、`HelpView.swift`、`OnboardingCoachView.swift`、`help-tour-07-home` 截图与 `docs/design/onboarding/design.md`。
- 2026-12-09：删除第 1 步的布局说明，步骤标题（`01 · 首页 / 标签栏`）从截图下方移到「快速上手」标题行；轮播不再有底部说明行。实景图高度改为 `sheet 高 - 192`（最小 360），首启实景图 532。影响 `OnboardingCoach.swift`、`OnboardingCoachView.swift`、`OnboardingCoachTests.swift`、`test_deep_probe.py`、`docs/design/onboarding/design.md`。
- 2026-12-09：帮助 sheet 背景改用 `AppBackdrop`（与主窗口同一张照片底图），不再铺 `chatBackground` 纯色；配色仍用 `assistantText` / `appAccent` / `surfaceInput` 等既有 token。删除帮助轮播最后一步的「再看一遍」按钮，帮助模式不再显示底部按钮，重看只走页面底部「重看新手引导」。影响 `HelpView.swift`、`OnboardingCoachView.swift`、`test_deep_probe.py`、`README.md`、`docs/design/onboarding/design.md`。
- 2026-12-09：首启浮层删除底部「以后可在「帮助」重看」「跳过」「开始使用」两组控件；改为点击卡片以外的任意区域退出并写 seen，退出后浮出提示「新手引导已关闭，日后可随时在「帮助 → 快速上手」中重新查看」。影响 `OnboardingCoachView.swift`、`ContentView.swift`、`test_deep_probe.py`、`README.md`、`docs/design/onboarding/design.md`。
- 2026-12-09：06 图片截图补上聊天内的上传预览：演示会话的 user 消息带 `image_ids`，消息上方显示 3 张缩略图 + 「+3」，与右栏「图片 → 上传」一致。影响 `help-tour-06-images` 截图、`.opencode/tour-shots/seed.py`、`docs/design/onboarding/design.md`。
- 2026-12-09：七张截图补深色变体：每个 `help-tour-*` imageset 增加 `*-dark.png`（asset catalog luminosity dark），帮助 sheet 与首启浮层跟随当前外观自动切换；深色截图由 `.opencode/tour-shots/capture.py light|dark` 分别采集。影响 7 个 `help-tour-*` imageset、`.opencode/tour-shots/capture.py`、`docs/design/onboarding/design.md`。
- 2026-12-09：首启浮层卡片底从 `chatBackground` 纯色改为 `AppBackdrop`（照片底图 + 白霜，与帮助 sheet、主窗口同一面语言），浅色下不再出现米色底板。影响 `OnboardingCoachView.swift`、`docs/design/onboarding/design.md`。
- 2026-12-09：七张示意图按右栏 840（1400 窗口下约 60%）重拍：旧图右栏是 424 最小宽，看起来太窄；`capture.py` 启动后 `set_sidebar_width 840`。影响 7 个 `help-tour-*` imageset、`.opencode/tour-shots/capture.py`、`docs/design/onboarding/design.md`。
- 2026-12-09：轮播左右箭头圆心再外移 12pt（视觉 offset，不占布局），底从 `surfaceInput` 纯色改为 `.thinMaterial` 玻璃。影响 `OnboardingCoachView.swift`、`docs/design/onboarding/design.md`。
- 2026-12-09：帮助 sheet 改为固定上限 1180×780（主窗口更小时按「窗口 − 24」收缩），不再按 94% 随大窗口铺满；「更多」页由单张三栏卡改为「01 内容全宽 3 项 + 02/03 并排 + 入口提示卡」四卡布局。影响 `ContentView.swift`、`HelpView.swift`、`docs/design/onboarding/design.md`。
