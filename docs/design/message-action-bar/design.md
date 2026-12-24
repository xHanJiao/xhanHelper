# 用户消息操作栏（hover / 点气泡）+ 单条消耗金额（三端统一）

估算（开工）：10 面 / 2 缝（1 条需探针：客户端老会话补管理员标记）/ 1 次真机往返 / 0 个待拍决定 · ~5–8h
估算（定稿）：12 面 / 2 缝（1 需探针）/ 1 次真机往返 / 0 个待拍决定 · ~6–8h

> 2026-12-24 · 方案待 review / 用户确认 · 范围：Web 前端、Swift 客户端（macOS / iOS）、后端（批量消息成本接口 + 认证 `is_admin` 补发）

## 一、要解决什么

用户消息目前靠右键（Web 桌面 / macOS）或长按（Web 手机 / iOS）弹菜单，操作藏得深。改为仿 opencode 的行内操作栏：在用户消息气泡下方显示复制、分叉、回退图标、时间、本条消息消耗金额，管理员多一个调试图标；移除右键 / 长按菜单。

已拍板：

1. **金额所有用户可见**（只看自己的消息）；调试图标仅管理员可见。
2. **触发方式**：Web 桌面与 macOS 走 hover（含键盘 `focus-within`）；Web 手机与 iOS 无 hover，改为**点一下用户气泡**展开/收起同一条操作栏（同一时间只展开一条；点空白 / 滚动关闭，点另一条切到那一条）。
3. **展示口径**：有计价调用显示金额；只有未定价模型显示「未定价」；旧消息（无锚点记录）不显示金额；金额在本轮结束后出现。
4. 桌面/手机判定按指针能力（`hover: hover` / `pointer: coarse`），不按窗口宽度；窄窗口但鼠标可用仍走 hover。
5. 只作用于 **user 消息**；assistant / tool 消息保持现状（assistant 的时间显示行为不变）。

非目标：

- 不改 fork / rewind / 调试页的接口语义、确认文案与错误映射。
- 不为旧消息回填成本、不缓存成本结果、不做 assistant 消息操作栏。
- 不做手机端常驻显示操作栏（已选点气泡展开）；**纯图片 user 消息例外**（无文字气泡可点，触屏下操作栏常显，见 2.2）。
- 只统一用户消息操作栏的时间格式；assistant / tool 消息现有时间显示（Web `toLocaleString`、Swift `formatCreatedAt`）保持不变，不顺手扩范围。

## 二、UX 规格

### 2.1 操作栏内容与顺序

用户气泡下方右对齐一行（替换现有用户消息时间行），从左到右：

| 顺序 | 元素 | 内容 | 可见条件 |
|---|---|---|---|
| 1 | 金额 | 文本，如 `¥0.0123` / `¥1.20` / `未定价` | 有成本数据时；无记录隐藏 |
| 2 | 时间 | 文本，如 `今天，21:06`（今天 / 昨天用相对日，更早 `MM-DD HH:mm`，跨年 `YYYY-MM-DD HH:mm`） | 有 `created_at` 时 |
| 3 | 复制 | 图标（Web 内联 SVG / Swift `doc.on.doc`），点击复制正文 | 始终 |
| 4 | 分叉 | 图标（`arrow.triangle.branch`） | 真实历史消息且非无痕；无痕隐藏（与现菜单一致） |
| 5 | 回退 | 图标（`arrow.uturn.backward`），hover/按压时错误色 | 真实历史消息 |
| 6 | 调试 | 图标（`ladybug.fill`） | 仅管理员 + 真实消息 ID |

- 文案/可用性沿用 `ForkRewindCore` / `utils/forkRewind.js` 的既有判定：生成中或动作进行中，分叉/回退禁用；无痕隐藏分叉；本地乐观 ID / `__streaming__` 等临时消息只显示复制与时间（不显示分叉/回退/调试/金额）。
- 回退仍走既有二次确认（Web `NModal`、Swift `.confirmationDialog`）；图标按钮须带 `aria-label` / accessibility label 与 tooltip。
- 触摸目标：桌面保持紧凑高度（与现 `.msg-time` 约 18–20px 的行高一致，可见/隐藏同高）；`(pointer: coarse)` / iOS 下按钮触摸目标不小于 32×32（Web）/ 36×36（Swift），同样可见/隐藏同高。
- 金额展示：`calls > 0` 显示金额（`fmtMoneyPrecise` 口径：`<¥0.0001`、1 元内 4 位、≥1 元 2 位）；`calls == 0 && unpriced_models.length > 0` 显示「未定价」；两者都有时显示金额，tooltip / accessibility 标注「含未定价模型：…」；无记录不占文本（只留图标与时间）。
- 时间格式三端统一：今天 `今天，HH:mm`、昨天 `昨天，HH:mm`、同年 `MM-DD HH:mm`、跨年 `YYYY-MM-DD HH:mm`。Web 与 Swift 各写纯函数并测。

### 2.2 触发与布局

- **行高常驻但隐藏态不拦截事件**：操作栏始终占位（可见/隐藏同高，切换不推挤消息列表）；隐藏态 Web 用 `opacity: 0; pointer-events: none`，显示时 `opacity: 1; pointer-events: auto`（**不能用 `display:none` / `visibility:hidden`**，否则 `:focus-within` 不可达）；Swift 用 `.opacity(0)` + `.allowsHitTesting(isShown)` + `.accessibilityHidden(!isShown)`。隐藏态下按钮不得拦截点击/滚动。
- **展开状态**：同一时间只展开一条。点另一条用户消息 = **切换到那一条**（不是关闭）；点空白、滚动、切换会话关闭。
- **Web 桌面**：`.msg-wrapper:hover` 或 `:focus-within` 显示；移出隐藏。`@media (hover: none), (pointer: coarse)` 下 hover 规则不生效。
- **Web 手机 / 触屏**：点用户文字气泡（`.user-bubble`）切换展开；点空白关闭；滚动关闭（`handleScroll` 里清 `activeActionMessageId`）；切换会话关闭。点击目标为 `a` / `button` / `img` / `.mem-toggle` 或存在非折叠文本选区（`window.getSelection()?.isCollapsed === false`）时不切换，避免图片灯箱、正文内链、关联记忆折叠被误触。触屏气泡恢复原生选字（移除 `user-select:none` 那组为长按菜单服务的规则）。
- **纯图片 user 消息（无文字气泡）**：旧长按挂在整行且不按 `hasVisibleContent` 门控（`MessageListView.swift:567` 注释），新方案不能丢入口。Web 手机与 iOS 下此类消息（`hasVisibleContent == false`）的操作栏**常显**（图片点击仍归灯箱），点气泡/行不再切换隐藏；`content` 为空时复制按钮隐藏（无文字可复制，不出现空复制）。Web 桌面 / macOS 仍 hover 显示。
- **macOS 客户端**：hover 包住「气泡 + 操作栏」的整个用户消息容器时显示（鼠标移到操作栏上不消失），移出隐藏；删除用户消息 `.contextMenu`。
- **iOS 客户端**：点用户气泡切换操作栏；切换手势挂到**整条用户消息行**（含附件条容器）而不是只挂 `hasVisibleContent` 的 `ChatBubble`，同时不吞图片灯箱 / 卡片按钮点击；用户操作栏用独立 `activeActionMessageId`（不自动收起，不走 assistant 的 `activeTimeBubbleId` 10 秒自动收起逻辑）；点空白 / 滚动关闭、点另一条切换到那一条；删除 500ms 长按与自绘 `menuOverlay`。列表是倒序 `.scaleEffect(y:-1)`，点空白关闭用不抢手势的容器点击（排除气泡与附件条按钮）并回归附件条/卡片点击。
- **管理员调试入口**：Web 跳 `/admin/message-debug/:id`；Swift 两端都弹 `MessageDebugPanelView` sheet（iOS 原先菜单无调试，本次按「管理员显示调试图标」补齐）。iOS 需去掉 `MessageDebugPanelView.swift:80` 的 `minWidth: 700` 固定宽度（`#if os(macOS)` 保留 700/900，iOS 用 sheet 自适应宽高），并真机核对 iPhone sheet 渲染。

### 2.3 旧交互清理

- Web：删除 `MessageBubble.vue` 的 `NDropdown`、`onContextMenu`、`onTouchStart/End/Move`、`longPressTimer`、`buildMessageMenuItems` 菜单路径；替换为操作栏纯逻辑 helper（如 `buildUserActions`）。
- Swift：删除 `MessageListView.swift` 的 macOS `.contextMenu`、iOS `menuOverlay` / `menuMessageId` / `menuPoint` / `menuFrames` / 长按手势 / 自动收起计时；新增 `MessageActionBar` 视图与显隐状态。`activeTimeBubbleId` 仅保留给 assistant 点气泡显示时间。
- 既有 fork / rewind 的动作协调（`ChatView.handleForkMessage/handleRewindMessage`、`ChatViewModel.forkFromMessage/rewindToMessage`）不改。
- UI 测试同步：`client/xHelper/scripts/uitest/tests/xhan_helper/test_fork_rewind.py::test_fork_rewind_message_menu` 现走原生右键菜单（`menu_label_list` / `wait_menu_item` / `close_menu`），改为 hover + 点 `message.action.copy/fork/rewind/debug` 标识并保留 fork / rewind 断言；同步 `client/xHelper/scripts/uitest/CASES.md` 与 `baseline/suite.json`。

## 三、数据与接口

### 3.1 批量单条消息成本接口

新增：`GET /api/conversations/:id/message-costs?ids=<id1>,<id2>,...`

- 鉴权与属主：复用 `requireConversationOwner`；`ids` 逗号分隔，trim、去重、丢弃空串；为空返回 `{"costs":{}}`；最多 100 个，超限 400。
- 归属校验：复用/扩展 `MessageRepo.GetByIDs`（`message_repo.go:762` 现按 `user_id + status=MsgStatusNormal` 过滤但没限会话/角色），新增仓库方法如 `GetUserConversationMessagesByIDs(ctx, convID, userID, ids)`，条件 `conversation_id = ? AND user_id = ? AND role = 'user' AND status = MsgStatusNormal AND id IN ?`；只对这些锚点算成本（防止拿别的会话 / 别人的消息 ID 探测，也不含软删消息）。
- 响应：

```json
{
  "costs": {
    "<message_id>": {
      "total": 0.0123,
      "calls": 3,
      "unpriced_models": ["some-model"]
    }
  }
}
```

- 只返回 `calls > 0` 或 `unpriced_models` 非空的条目；旧消息 / 无成本记录 / 零 token 行的消息不出现。
- 口径与 `AnchorCost` 完全一致（价格表按模型分组 + `effective_date` 升序 + 北京时分查价；未定价模型不计 Calls/金额、只进 `unpriced_models` 并排序去重）。抽共享取行 + 计价累加 helper，保证 `AnchorCost` 与批量摘要不漂移；两者都**只按 `anchor_msg_id` 取成本行**（不在成本查询里加 `user_id` 过滤，避免与现有 `AnchorCost` 口径分叉；越权由上面的消息归属校验兜住），并用测试断言两者 total/calls/unpriced 一致（含一条 `llm_cost_details.user_id` 为空 / 不一致行的对照用例）。
- **读放大控制**：新增 `LlmCostRepo.AnchorCostSummaries(ctx, anchorIDs, prices)`（共享取行 helper）：
  - 一条 `SELECT anchor_msg_id, date, model, created_at, prompt_cache_hit_tokens, prompt_cache_miss_tokens, completion_tokens FROM llm_cost_details WHERE anchor_msg_id IN ?`；**不读 `meta_json` / category / sub_category / conv_id**。
  - 走 `anchor_msg_id` 索引；一页默认 7 轮最多约 7 个用户消息锚点，成本行数只跟这几轮实际 LLM 调用数相关；不逐条查、不 N+1。
  - 价格表只 `priceRepo.List` 一次。
- 错误：查询失败 `log.Printf` 一次并 `view.JSONError(c, 500, "查询消息消耗失败")`；成功返回 `view.JSONOK`。
- 路由注册在 auth 组，更新 `internal/controller/testdata/routes.golden`；新增接口不改既有响应结构，**不递增 API 版本**。
- 客户端 / 前端调用失败只降级为「不显示金额」：打日志、不 toast、不阻塞消息加载。

### 3.2 管理员标记（Web / Swift）

- 后端 `/api/auth/refresh` 响应补 `is_admin`（登录/注册已有）。`refreshToken` 签名改为 `refreshToken(userRepo, adminUsers, cookieCfg)`（`auth.go:156`、`router.go:134` 同步改，`auth_test.go:118`、`auth_cookie_test.go:116/139/158`、`auth_reminders_profile_test.go:84/90/96` 三处测试调用同步补参数）。普通用户按 `isAdmin(userID, adminUsers)`；`local_auth` 分支在提前 return 前显式返回 `{"ok":true,"is_admin":true}`（本地单用户 token 视为管理员）。
- **Web auth store**：`stores/auth.js` 单独维护 `isAdmin` ref（不能只挂在 `auth.user.isAdmin`：`doRestore` 只在 `stored.user` 存在时才建 `user`，仅 Cookie 恢复 / 本地单用户时 `user` 为 null，`persistUser()` 会写入 `{"user":null}`）。`applyLoggedIn` 写 `isAdmin` 并持久化到独立 localStorage key `xhanhelper_is_admin`（无该 key 时按 `user?.isAdmin` 兜底，不改 `parseStoredAuth` 返回形状）；`clearLocalState` / `clearSession` 清掉；`MessageBubble` 改读 `auth.isAdmin`。
- 刷新响应消费：`doHeartbeat` 的 `api.post('/api/auth/refresh', {})` 返回体含 `is_admin` 时同步 `isAdmin` 并持久化；`doRestore` 里用 `res.clone().json()` 解析 `is_admin` 后同步（**不改 `refreshSession` 返回原始 Response 的形状**，`client.test.js:412-437` 钉着它）；解析失败打日志按旧值保留。
- **Swift**：`AuthResponse` 增加 `isAdmin: Bool?`（CodingKey `is_admin`，可选以兼容旧服务端）；`DeviceManager` 新增 `@Published var isAdmin: Bool`，登录 / 注册 / 续期响应更新并写 `UserDefaults`（key `xhan_is_admin`），`clearAuthState`（`DeviceManager.swift:285`）清掉；旧会话启动 `verifyToken → performTokenRefresh` 拿到新字段后自动补齐（服务端未升级时保持 `false`，不显示调试图标）。
- **Swift 本地后端模式**：不走登录 / `verifyToken`（`DeviceManager.swift:107-116` 提前 return），`onLocalBackendReady` 成功分支直接置 `isAdmin = true` 并持久化（本地单用户），否则 UI 测试实例（本地后端）看不到调试图标。

### 3.3 成本数据获取时机（Web 与 Swift 一致）

1. 历史加载（首屏 / 上滑加载更多）拿到消息后，收集其中真实 user 消息 ID 调批量接口（历史页默认 7 轮、一页最多约 7 个用户消息，不做客户端分批 helper；服务端 100 上限仅作防御），结果写入 `messageCosts: Map<id, summary>`（按会话隔离）。
2. 当前轮结束（Web：`chat.isStreaming` 由 true 变 false；Swift：`.done` 分支）后延迟约 1.5s（成本异步落库，沿用 Swift `refreshUsage` 的既有延迟）只刷新本轮 user 消息 ID；若此时仍在该会话且 ID 已是真实 ID。
3. 切换会话清空 `messageCosts` 与在途请求结果（带会话/请求序号校验，晚到响应丢弃）。
4. fork / rewind 后的重新加载自然走第 1 步；流式中的本地消息无真实 ID，不请求。

## 四、Web 前端落点

- `front-end/src/components/MessageBubble.vue`
  - 删除右键/长按菜单与 `NDropdown`；用户消息时间行替换为操作栏（图标用内联 SVG，`stroke="currentColor"`）；隐藏态 `opacity:0; pointer-events:none`，显示态恢复 auto（不要 `display:none`/`visibility:hidden`）；桌面紧凑高度，`(pointer:coarse)` 下按钮 ≥32×32，显隐同高。
  - 新 props：`actionsOpen`（触屏展开态）、`cost`（`{total,calls,unpriced_models}` 或空）；emit `toggle-actions`；复制、调试、fork、rewind 动作仍在组件内 / 沿用既有事件与 toast。
  - 触屏点用户文字气泡（`.user-bubble`）触发 `toggle-actions`，仅当 `window.matchMedia('(hover: none), (pointer: coarse)')` 匹配（可抽 composable）；桌面点击不切换。点击 `a` / `button` / `img` / `.mem-toggle` 或存在非折叠选区时跳过；纯图片 user 消息（无文字气泡）触屏操作栏常显、点气泡不切换、`content` 为空不渲染复制按钮。移除触屏 `user-select:none` 规则。
  - 金额文本与时间格式走纯函数（`utils/costLabels.js` 复用 `fmtMoneyPrecise`；新增 `formatMessageTime` 到合适 utils 并测）。
- `front-end/src/utils/forkRewind.js`
  - 用 `buildUserActions({message,isAdmin,isHistory,isEphemeral,isStreaming,busy})` 取代 `buildMessageMenuItems`（返回各动作可见/禁用状态；调试不再按 `isMobile` 隐藏）；更新 `forkRewind.test.js`。
  - 新增成本请求参数 helper（ID 过滤/去重/URL 拼装）并测；不做客户端分批（一页 ≤7 条 user 消息）。
- `front-end/src/views/ChatView.vue`
  - 维护 `messageCosts`、`activeActionMessageId`（同一时间只展开一条；点另一条**切换**；点空白 / 滚动 `handleScroll` / 切会话清空），传 `:actions-open` / `:cost` 给 `MessageBubble`。
  - 点空白关闭挂在消息容器点击（排除 `.user-bubble` / `.user-message` 与按钮/链接/图片），不覆盖既有 iOS `handleContainerClick` 顶栏点击逻辑。
  - `loadHistory` / 上滑加载成功后批量拉成本；`watch(chat.isStreaming)` 在 true→false 时取最后一条真实 user 消息 ID 延迟 1.5s 刷新；请求带会话校验，失败 `console.error` 降级。
- `front-end/src/stores/auth.js`：新增独立 `isAdmin` ref 与持久化/清理（见 3.2）；`doHeartbeat` / `doRestore` 解析刷新响应 `is_admin`（`doRestore` 用 `res.clone().json()`，不改 `refreshSession` 返回形状）；`MessageBubble` 读 `auth.isAdmin`。
- 测试：纯逻辑 `node --test`（动作可见/禁用、时间格式、成本格式化/未定价、请求参数过滤/去重）；`make ci-frontend`；dev 环境浏览器验证桌面 hover、窄桌面 hover、手机视口点气泡展开/收起/点空白关闭/滚动关闭/切另一条、纯图片消息常显、管理员调试图标、旧消息不显示金额。

## 五、Swift 客户端落点

- `Shared/Services/APIClient.swift`
  - 新增 `MessageCostSummary: Codable`（`total/calls/unpricedModels`，CodingKeys `unpriced_models`）与 `getMessageCosts(conversationId:ids:) async throws -> [String: MessageCostSummary]`（解码 `costs` 字典；走 `APIRequest.makeRequest` 带版本头；IDs 逗号拼接并 URL 编码）。
  - `refreshToken` 解析响应中的可选 `is_admin` 返回给 `DeviceManager`（旧响应无字段不报错）。
- `Shared/Services/DeviceManager.swift`：`AuthResponse` 加可选 `isAdmin`；`DeviceManager` 增加 `isAdmin` 发布属性、持久化与清理（见 3.2）。
- `Shared/ViewModels/ChatViewModel.swift`
  - `@Published var messageCosts: [String: MessageCostSummary] = [:]`；`loadConversation` 成功 / `loadMore` 成功后按真实 user 消息 ID 批量拉取（失败 `LogBuffer` 降级）；切会话清空；`.done` 后延迟 1.5s 刷新本轮 user 消息 ID；带会话 / 代次校验丢弃晚到结果。
- `Shared/Views/MessageListView.swift` + 新 `Shared/Views/MessageActionBar.swift`
  - `MessageListView` 新增显式 `isAdmin` prop（现有视图全靠显式 props，`ChatView.swift:170` 经 `deviceManager.isAdmin` 传入；也可 `@ObservedObject DeviceManager`，二选一保持现有风格）。
  - 新增 `MessageActionBar`：接收消息、成本摘要、`isAdmin`、可用性状态与动作闭包；图标用 SF Symbols，金额 / 时间文本；按钮带 accessibility label / identifier（`message.action.copy/fork/rewind/debug`）；隐藏态 `.opacity(0)` + `.allowsHitTesting(isShown)` + `.accessibilityHidden(!isShown)`；桌面紧凑高度、iOS 触摸目标 ≥36×36，显隐同高。
  - 用户消息行：气泡下方放操作栏（常驻占位）；macOS 用 `onHover` 包住气泡+栏；iOS 点气泡切换 `activeActionMessageId`（同一时间一条；点另一条**切换**；滚动 / 点空白关闭；独立状态，不自动收起），切换手势挂整条用户行（含附件条）且不吞图片灯箱/按钮点击；**纯图片 user 消息在 iOS 操作栏常显、点行不切换、`content` 为空不渲染复制按钮**；移除 `.contextMenu` 与长按 / `menuOverlay` 整套状态与视图。`activeTimeBubbleId` 仅保留给 assistant。
  - `ChatBubble` 用户消息不再渲染 `timeRow`（时间进操作栏）；assistant 保持原时间显示（macOS hover 占位 / iOS 点气泡显示，格式不变）。
  - 管理员调试：两端都打开 `MessageDebugPanelView` sheet；`isAdmin == false` 不渲染调试图标。`MessageDebugPanelView.swift:80` 的 `minWidth: 700` 改为仅 macOS 生效，iOS 用 sheet 自适应宽高（真机核对 iPhone sheet）。
- 纯逻辑（`ForkRewindCore` 或新增 `MessageActionCore.swift`，按现有 SwiftPM 纯逻辑 target 接入 `Package.swift` + `Tests/`）：动作可见/禁用判定、金额格式化（`<¥0.0001` / 4 位 / 2 位 / `未定价`）、时间格式化（今天/昨天/同年/跨年）、成本请求 ID 过滤/去重（不做分批）。
- 测试与验收：`swift test`；`swiftc -typecheck` macOS / iOS 分批（真实设置）；改写 `client/xHelper/scripts/uitest/tests/xhan_helper/test_fork_rewind.py::test_fork_rewind_message_menu`（原生右键 → hover + `message.action.*`，保留 fork/rewind 断言，补纯图片 user 消息入口），同步 `CASES.md` 与 `baseline/suite.json`；真机人工验证 macOS hover、iOS 点气泡、纯图片消息、管理员调试图标与 sheet、回退确认、金额刷新（agent 不跑 xcodebuild，编译与真机验证由用户完成）。

## 六、错误与边界

| 场景 | 表现 |
|---|---|
| 成本接口 403/404/400/500/网络错误 | 金额不显示（旧数据同款），打日志降级；不弹 toast、不影响消息/操作栏其他按钮 |
| 旧消息 / 无锚点记录 | 不显示金额 |
| 只有未定价模型 | 显示「未定价」 |
| 有计价 + 部分未定价 | 显示金额；tooltip/accessibility 标「含未定价模型」 |
| 生成中 / 动作进行中 | 分叉、回退禁用；复制、时间、管理员调试照常 |
| 无痕会话 | 分叉隐藏；回退保留 |
| 本地乐观 / 流式消息 | 只显示复制与时间；分叉/回退/调试/金额隐藏 |
| 纯图片 user 消息（无文字） | 桌面/macOS hover；Web 手机/iOS 操作栏常显，图片点击仍开灯箱 |
| 切会话 / 晚到成本响应 | 按会话与请求序号丢弃，不串会话 |
| 非管理员伪造调试图标 | 前端/客户端不渲染；调试页路由仍由服务端 admin 中间件兜底 |

## 七、测试清单

- **后端**：`AnchorCostSummaries` 单测（与 `AnchorCost` 口径一致、未定价/零 token/多锚点、`user_id` 不一致行对照、空输入、查询错误）；handler 单测（属主校验、ids 解析/去重/上限、非本会话/非 user/软删消息忽略、空结果、`costs` JSON 形状、失败 500 + 日志）；`MessageRepo.GetUserConversationMessagesByIDs` 单测；`/api/auth/refresh` 的 `is_admin` 单测（普通/管理员/本地）；路由 golden 更新；`make ci` 覆盖率不跌破 `COVER_MIN`（新逻辑 ≥90%）。
- **Web**：`node --test` 纯逻辑（动作状态、时间/金额格式、未定价、请求参数过滤/去重、展开态 reducer 如抽纯函数、auth `isAdmin` 持久化/恢复解析）；`make ci-frontend`；dev 浏览器验证桌面 hover、窄桌面 hover、手机视口点气泡展开/收起/点空白关闭/滚动关闭/切另一条、纯图片消息常显、管理员调试图标、旧消息不显示金额。
- **Swift**：`swift test` 纯逻辑；`swiftc -typecheck` macOS / iOS；UI 用例更新与 `uitestd` 相关子集；用户真机验证 hover / 点按 / 调试 sheet / 成本刷新。
- **跨端**：动作顺序、金额/时间文案、未定价文案、确认框文案一致。

## 八、文档同步与已知风险

- 同步文档：`docs/design/fork-rewind/frontend-client.md`（菜单改为操作栏、iOS 补调试入口）、`docs/design/message-debug-cost/design.md`（补充批量摘要接口与列表展示）、`docs/design/llm-cost-center.md`（新接口口径）、`docs/design/phase-11/message-debug-panel.md`（入口变更）；AGENTS.md 无新包 / 新配置 / 新工具，release 收口时按脚本对账。
- 风险：
  - 客户端老会话启动后 `is_admin` 依赖 `/api/auth/refresh` 补发；服务端未升级前管理员看不到调试图标（降级可接受），升级后下次启动 / 续期恢复。
  - iOS 操作栏常驻占位会略微增加每条用户消息的高度（换展开不跳动），且纯图片消息操作栏常显；需真机确认视觉不过空。
  - SwiftUI hover 容器必须包住操作栏本身，否则鼠标从气泡移到图标会闪隐；iOS 点气泡与图片/链接点击的冒泡顺序、倒序列表下点空白关闭不吞卡片/附件条点击需真机回归。
  - iOS 首次启用 `MessageDebugPanelView`（原先仅 macOS），`minWidth: 700` 已按平台放开，但 iPhone sheet 实际宽高与 WKWebView 渲染需真机核对。
  - 成本接口读放大受单轮调用数影响（已只读最小摘要列、不读 `meta_json`、批量一次查询）；极端多 worker 轮次的延迟仅影响金额出现，不阻塞聊天。

## 后续变更

- 2026-12-25：操作栏顺序改为「金额、时间在左，图标统一在右」（复制/分叉/回退/调试），避免金额晚到加载后图标位置跳动。影响文件：`front-end/src/components/MessageBubble.vue`、`client/xHelper/xHelper/Shared/Views/MessageActionBar.swift`。
- 2026-12-25：操作栏文字与图标尺寸对齐：macOS 文字 13pt、图标 12pt；iOS 文字 13pt、图标 13pt（触控热区不变）。Web 保持 11px 文字 + 15px SVG 不变。影响文件：`client/xHelper/xHelper/Shared/Views/MessageActionBar.swift`。
- 2026-12-25：macOS 操作栏图标组内间距改为 0（按钮热区保持 22×22），让「文字→图标」与「图标→图标」视觉间距一致；iOS / Web 不变。影响文件：`client/xHelper/xHelper/Shared/Views/MessageActionBar.swift`。
