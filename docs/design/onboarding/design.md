# 新手引导与帮助中心

## 要解决什么

第一次进入的用户，界面上的输入、发送、卡片点两下就会；猜不到的是「右侧栏每个入口是什么、
内容从哪来」。方案是**一套 7 步实拍轮播**：首次启动时自动出现一次，之后随时可从帮助重看；
帮助中心（`⇧⌘/`）里放同一套轮播，外加「更多」菜单说明与快捷键表。

## 一套轮播，两处承载

- **首启**：进入主界面约 0.7 秒后弹整窗浮层（窗口压暗 + 居中卡片），从第 1 步开始。
  不显示「跳过 / 开始使用」按钮：点击卡片以外的任意区域或按 `Esc` 即退出，写 `seen` 并关闭；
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
  卡片底与帮助 sheet 同用 `AppBackdrop`（渐变底图 + 白霜），不铺纯色；
  实景图高 532；窗口过矮时卡片内部滚动，不横向溢出。帮助里的轮播占内容区宽度，实景图高度为
  `sheet 高 - 192`（最小 360）。

## 帮助中心

入口：`⇧⌘/`（AppDelegate keyCode 44 兜底）与右栏首页「更多 → 帮助」。sheet 上限 1180×780，
四周留 24pt；主窗口更小时按「窗口 − 24」收缩（打开时取一次），左侧四个分区：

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

### 小贴士

启动时在新对话的空白页展示一条；帮助里是同内容的完整列表 + 「启动时显示小贴士」开关。

- **展示时机**：与新手引导严格互斥——本次启动弹了 7 步引导就不弹小贴士；之后每次启动约
  1 秒后出现；只在启动新建的空白会话里出现（恢复草稿打开了旧会话则不弹、也不消耗这一条）；
  UI 测试实例（`XHAN_UITEST_SLUG`）不自动出现，帮助里的列表仍可看。
- **轮换**：每次随机一条、不重复，出过的 id 存 `LocalPaths.scoped("xhan_launch_tips_shown")`；
  目录里的条目全部出过后不再出现（不重置第二轮）。开关关闭期间不展示、不消耗。
- **收起**：点卡片外任意区域、点 `✕` 或按 `Esc` 都只收起本轮，不改启动开关（没有确认弹窗）；
  发第一条消息或切到已有会话也会收起。帮助里重新打开只影响下次启动。
- **卡片**：宽 `min(460, 窗口宽 - 48)`，按整个主窗口水平 / 垂直居中（不在中栏内居中）；
  16pt 圆角、玻璃底 + 0.5pt 描边 + 轻投影；顶部「小贴士 + ✕」，左侧图标块，键帽在标题上方。
  无左右箭头、圆点、横滑切条，也没有底部「全部小贴士」入口。
- **开关**：`LocalPaths.scoped("xhan_launch_tips_enabled")`，默认开；条目全部出完后开关状态
  不再影响展示。
- **帮助布局**：开关卡 + 三张分组卡「01 语音（2）」「02 界面（2）」「03 内容（2）」；
  「内容」两条没有键帽，并排两列。

| # | 分组 | 标题 | 键位 | 说明 |
|---|---|---|---|---|
| 1 | 语音 | 随时语音 | `⌘` `⌘` | 说话时会浮出语音条，说完自动发送；主窗口在后台时也可以使用。 |
| 2 | 语音 | 语音时新建会话 | `⌥` `⌘` `⌘` | 语音内容会进入一个全新的对话，当前对话不受影响。 |
| 3 | 界面 | 收起右侧栏 | `⇧` `⌘` `M` | 点击右上角的侧栏图标，收起或展开右侧栏。 |
| 4 | 界面 | 聊天悬浮球 | `⇧` `⌘` `E` | 将聊天窗口收为悬浮球，可在浏览网页时继续对话。 |
| 5 | 内容 | 书籍导入 | — | 将 EPUB 或 PDF 文件拖入书架窗口，自动完成导入。 |
| 6 | 内容 | 划线批注 | — | 在文档中选中文字并添加划线批注，选择「让 AI 回复」可继续追问。 |

`⌘N` 是普通新建空会话；`⌥ + 双 ⌘` 才是「语音另开新会话」。`双 ⌘ + N` 没有单独绑定，
按住双 ⌘ 时按 N 会触发 `⌘N` 并取消这次语音，不写成语音新会话快捷键。

### 界面地图（已删除）

原「界面地图」与快速上手重复；其中独有的首页 / 标签栏信息并入第 1 步。

## 验收标准

- 首启（非 UI 测试实例、seen=false）约 0.7 秒后出现浮层，第 1 步为「01 · 首页 / 标签栏」；
  步骤标题在「快速上手」标题行内；顺序为首页 → 浏览器 → 文档 → 灵阅 → 记账 → 图片 → 书架。
- 点实景图左右的圆形箭头、按左右方向键或双指横滑可逐页切换；点进度段可跳步；不提供暂停。
- 首启浮层、小贴士卡、帮助 sheet 都可按 `Esc` 关闭。
- 首启点卡片以外的任意区域关闭并写 seen，随后出现「帮助 → 快速上手」可重看的提示；再次启动不自动出现。
- 帮助「重看新手引导」关闭帮助并从第 1 步重开浮层。
- 帮助四个分区可切换；「更多」页 7 项文案与上表一致，无监控看板/诊断日志/页脚。
- 与新手引导互斥：首启只弹引导，不出现小贴士；之后每次启动约 1 秒后，新对话空态出现一条；发首条消息即收起。
- 小贴士每次启动随机一条、不重复，目录条目全部出过后不再出现；帮助「小贴士」页显示开关与
  语音 / 界面 / 内容三组文案；UI 测试实例不自动出现。
- 点小贴士卡外任意区域或 `✕` 都只关这次，启动开关不动；帮助「小贴士」开关可随时关闭。
- 小贴士卡单条静态展示，无左右箭头、圆点、横滑；按整个主窗口居中。
- 帮助 sheet 随主窗口放大，实景图左右各有圆形箭头，窗口放大后图片同步变大。
- 浮层在 1180×800 与 900×400 下完整可见或内部滚动；不横向溢出。
- UI 测试实例不自动弹引导；既有 UI 用例不受影响。

## 测试

- SwiftPM `OnboardingCoreTests`：7 页边界（1→2、6→7、7→结束、越界）、步骤数据 7 条且资产名唯一、
  首启判定（看过/测试实例）；小贴士目录 / 分组、随机不重复与出满返回 `nil`、文案与
  首启开关判定。`LaunchTipsStoreTests` 用临时 `UserDefaults` 覆盖：空白页/测试实例门槛、
  开关关闭、按目录条数各启动一次不重复且出满后不弹、`shown` 跨实例落盘、`consume` 同轮不再弹。
- UI：`test_deep_probe.py::test_deep_05_help_and_replay`（intrusive）——`⇧⌘/` 打开帮助 →
  快速上手轮播圆形箭头/左右方向键/点进度 →「重看新手引导」弹浮层 →
  点卡片外部/Esc 关闭、写 seen 并出现重看提示；小贴士分区显示开关与三组文案且已删说明行不再出现；
  并用 `layout` 探针断中栏/输入栏铺满窗口、浮层卡片在窗口内、小贴士卡按整窗居中。测试实例不自动弹，
  用例用 `show_launch_tip` 召卡断 Esc/点外/✕ 都只关这次；再用 `simulate_launch` 走真实启动时序，
  断「未看引导时只弹引导」、按目录条数模拟启动不重复且出满后不再出现。

## 影响文件

- `client/xHelper/xHelper/Shared/Views/OnboardingCoach.swift`（7 步数据 + 页序 + 首启判定）
- `client/xHelper/xHelper/Shared/Views/LaunchTips.swift`（内置兜底目录 + 不重复抽取 / 首启判定）
- `client/xHelper/xHelper/Shared/Services/LaunchTipsStore.swift`（启动展示状态 + 开关 + 已展示集合）
- `client/xHelper/xHelper/Shared/Services/LaunchTipsStoreApp.swift`（单例键按 dev/prod 分域）
- `client/xHelper/xHelper/Shared/Views/LaunchTipCard.swift`（窗口级居中静态小贴士卡）
- `client/xHelper/xHelper/Shared/Views/OnboardingCoachView.swift`（轮播 + 首启浮层）
- `client/xHelper/xHelper/Shared/Views/ContentView.swift`（首启、重看、启动小贴士窗口级 overlay、帮助分区）
- `client/xHelper/xHelper/Shared/Views/MessageListView.swift`（小贴士展示时空态文字让位）
- `client/xHelper/xHelper/Shared/Views/OnboardingCoachEnvironment.swift`（Esc 关闭修饰器、模拟启动通知）
- `client/xHelper/xHelper/Shared/Views/AttachmentViews.swift`（`TrackpadSwipeMonitor` 复用）
- `client/xHelper/xHelperMac/HelpView.swift`（快速上手 / 更多 / 快捷键 / 小贴士）
- `client/xHelper/xHelperMac/Assets.xcassets/help-tour-*`（7 张截图）
- `client/xHelper/Package.swift` + `Tests/OnboardingCoreTests/`
- `client/xHelper/scripts/uitest/tests/test_deep_probe.py` + `baseline/suite.json`

## 不做

- 不做后端改动、不做 `isAdmin` 接入（菜单可见性另见 Bug 091）。
- 不做全屏 tour、清单式 onboarding、文档站。
- 不现场打开网页/文档演示（截图代替）。
- 不承诺文档版本/回滚；不把 `⌘T` 写成通用新建标签。

## AGENTS.md 影响

- 客户端（client/xHelper）— 首次进入主界面会弹 7 步实拍轮播；帮助中心含快速上手、更多、快捷键、小贴士。
- 客户端（client/xHelper）— 帮助与首启共用同一套轮播组件；新增 7 张 `help-tour-*` 截图资产（各含浅色 / 深色两张，按外观自动切换）。
- 客户端（client/xHelper）— 新对话空态每次启动随机展示一条小贴士（每条各一次，出满不再出现），点卡片外只关这次、`✕` 可永久关闭；UI 测试实例不自动展示。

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
- 2026-12-09：新增「启动小贴士」：新对话空态每轮启动展示一条（7 条轮换），首次启动等新手引导关闭后出现、之后约 1 秒；帮助新增第 4 个分区「小贴士」放开关与完整列表，`全部小贴士 →` 直达该分区。文案说明 `⌥ + 双 ⌘` 语音新会话与 `⌘N` 普通新建空会话；`双 ⌘ + N` 不是独立语音热键。影响 `LaunchTips.swift`、`LaunchTipsStore.swift`、`LaunchTipCard.swift`、`ContentView.swift`、`MessageListView.swift`、`HelpView.swift`、`OnboardingCoachEnvironment.swift`、`Package.swift`、`LaunchTipsTests.swift`、`test_deep_probe.py`、`docs/design/onboarding/design.md`。
- 2026-12-09：小贴士卡改为水平 / 垂直居中；新增双指横滑、左右圆形箭头、点圆点切条（7 条循环，指针在卡内才响应横滑）；`✕` 改为确认框（「不再显示」/「只关这次」/「取消」）。影响 `LaunchTipCard.swift`、`MessageListView.swift`、`LaunchTipsStore.swift`、`AttachmentViews.swift`（`TrackpadSwipeMonitor` 增加 `onlyInsideView`）、`docs/design/onboarding/design.md`。
- 2026-12-09：UI 门补小贴士卡：DEBUG 测试桥新增 `show_launch_tip` 并在 `state` 暴露 `launch_tips`（开关 / 是否展示 / 条目），`deep_05` 覆盖圆按钮回绕、圆点跳条、关闭确认三条分支与开关状态。影响 `XHTestBridge.swift`、`LaunchTipsStore.swift`、`test_deep_probe.py`、`docs/design/onboarding/design.md`。
- 2026-12-09：小贴士改为「每次启动随机一条、7 条不重复、出满即止」，卡片静态展示（去掉左右箭头、圆点、横滑与 n/7），挂到窗口级整窗居中；点卡片外只关这次，`✕` 改「是 / 否」确认；与新手引导严格互斥（首启只弹引导）。影响 `LaunchTips.swift`、`LaunchTipsStore.swift`、`LaunchTipCard.swift`、`ContentView.swift`、`MessageListView.swift`、`AttachmentViews.swift`（回退 `onlyInsideView`）、`HelpView.swift`、`LaunchTipsTests.swift`、`test_deep_probe.py`、`README.md`、`coverage.md`、`docs/design/onboarding/design.md`。
- 2026-12-09：小贴士卡去掉底部「全部小贴士 →」与分隔线，`✕` 不再弹「是 / 否」确认框（直接只关这次；7 条出完自然不再出现）；帮助「小贴士」页删掉标题说明行与开关副标题。影响 `LaunchTipCard.swift`、`ContentView.swift`、`OnboardingCoachEnvironment.swift`（删除 `xhanShowHelpTips`）、`LaunchTipsStore.swift`（删除 `dismissAndDisable`）、`HelpView.swift`、`test_deep_probe.py`、`README.md`、`coverage.md`、`docs/design/onboarding/design.md`。
- 2026-12-09：首启浮层、小贴士卡、帮助 sheet 支持 `Esc` 关闭（不可见键盘等价物 `closeOnEscape`，不依赖焦点）。影响 `OnboardingCoachEnvironment.swift`、`OnboardingCoachView.swift`、`ContentView.swift`、`HelpView.swift`、`docs/design/onboarding/design.md`。
- 2026-12-09：补齐引导/小贴士自动化：`LaunchTipsStore` 抽出 `isBlank`/测试实例参数并加测试桥 `simulate_launch`（按真实启动时序重放，支持重置 seen），`deep_05` 增加 Esc 三处关闭、删除文案反向断言、小贴士整窗居中探针、引导互斥与 7 次模拟启动不重复/耗尽；`LaunchTipsStoreTests` 覆盖持久化、门禁与 consume。影响 `LaunchTipsStore.swift`、`LaunchTipsStoreApp.swift`（新增）、`Package.swift`、`ContentView.swift`、`OnboardingCoachEnvironment.swift`、`LayoutProbe.swift`、`XHTestBridge.swift`、`LaunchTipsStoreTests.swift`（新增）、`test_deep_probe.py`、`test_browser_bridge.py`、`README.md`、`coverage.md`、`docs/design/onboarding/design.md`。
- 2026-12-09：聊天卡片统一 240×96、收起态改叠卡后重拍七张实景图（深浅两套）；截图时临时隐藏 DEV 角标（拍完即恢复，代码不留开关）。步骤顺序、文案与取景（1400×900 / 右栏 840）不变。影响 7 个 `help-tour-*` imageset。
- 2026-12-09：UI 门的小贴士 7 连弹改为先清跨启动 `shown`（桥 `simulate_launch` 新增 `reset_shown`，store 增加测试用清空），全量回归重跑不再因上一轮出满而假失败；`deep_05` 首次模拟启动带 `reset_shown=True`。影响 `XHTestBridge.swift`、`LaunchTipsStore.swift`、`test_deep_probe.py`、`docs/design/onboarding/design.md`。
- 2026-12-10：窗口底图从照片改为程序化渐变（方案 B「云影」，上蓝下米白 + 光晕）；帮助 sheet 与首启浮层跟着换，不再依赖照片池与内置默认图。影响 `AppBackdrop.swift`、`docs/design/onboarding/design.md`。
- 2026-12-10：启动小贴士与帮助「小贴士」页改为服务端下发：目录内嵌在 `server/internal/tips/tips.json`，`GET /api/tips` 返回；客户端用稳定字符串 id（`domain.action`）、缓存优先 + 启动后台刷新、网络失败回退内置目录；帮助页分组/标题/顺序全部来自目录，两列布局改按「整组无键帽」判断。旧版 `[Int]` 已展示集合不兼容，升级后最多重看一轮。见 `docs/design/tips-remote/design.md`。影响 `LaunchTips.swift`、`LaunchTipsStore.swift`、`LaunchTipsStoreApp.swift`、`LaunchTipCard.swift`、`ContentView.swift`、`HelpView.swift`、`APIClient.swift`、`XHTestBridge.swift`、`LaunchTipsTests.swift`、`LaunchTipsStoreTests.swift`、`test_deep_probe.py`、`docs/design/onboarding/design.md`。
- 2026-12-10：小贴士七条文案改为书面表述：标题名词化（如「Command 双键语音输入」「右侧栏最大化」「书籍导入」），说明去掉口语（「松手」「更能用」「边看边聊」），服务端 `tips.json` 与客户端内置目录同步；`deep_05` 文案断言跟改。影响 `server/internal/tips/tips.json`、`LaunchTips.swift`、`test_deep_probe.py`、`docs/design/onboarding/design.md`、`docs/design/tips-remote/design.md`。
- 2026-12-10：小贴士按反馈再调：标题改「随时语音」「语音时新建会话」「收起右侧栏」，删除「空格键暂存语音」一条（目录剩 6 条）；说明补上「悬浮条出现后说话」「右上角侧栏图标」。服务端 `tips.json` 与客户端内置目录同步，`deep_05` 改为按目录条数轮换（桥 `launch_tips` 增加 `total`）。影响 `server/internal/tips/tips.json`、`LaunchTips.swift`、`LaunchTipsStore.swift`、`XHTestBridge.swift`、`LaunchTipsTests.swift`、`LaunchTipsStoreTests.swift`、`test_deep_probe.py`、`README.md`、`coverage.md`、`docs/design/onboarding/design.md`、`docs/design/tips-remote/design.md`。
- 2026-12-10：小贴士说明改为「只讲会发生什么、不提按键」：随时语音「说话时会浮出语音条，说完自动发送；主窗口在后台时也可以使用。」，语音时新建会话「语音内容会进入一个全新的对话，当前对话不受影响。」；键位交给键帽表达。影响 `server/internal/tips/tips.json`、`LaunchTips.swift`、`LaunchTipsTests.swift`、`docs/design/onboarding/design.md`、`docs/design/tips-remote/design.md`。
