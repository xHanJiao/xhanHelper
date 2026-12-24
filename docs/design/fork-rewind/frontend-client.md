# Fork & Rewind — 前端 / Swift 客户端 UX 与实现方案（草稿）

> 日期：2026-12-24 · 状态：UX 已定稿（2026-12-24 按推荐确认），待实现 · 依赖：后端 `docs/design/fork-rewind/design.md` 的 `POST /api/conversations/:id/fork` / `rewind`

## 1. 范围

在 Web 前端（Vue 3）与 Swift 客户端（macOS / iOS）**现有用户消息唤出菜单**里增加两项：

- **从此消息分叉**（Fork）：以当前用户消息为边界创建新会话，新会话包含源会话这条消息及之前的完整可见历史；源会话不变。
- **回退到此消息**（Rewind）：当前会话保留这条用户消息及之前的可见历史，隐藏其后的消息；清空当前会话计划；不可撤销。

不在范围：后端接口实现（另一份设计）、跨会话合并/撤销 UI、会话列表显示分叉关系树、消息编辑/删除、分叉时选择标题弹窗（除非拍板改）。

## 2. UX 方案（UX 已定稿，决策记录见 §7）

### 2.1 菜单入口与文案

只在**用户消息**（`role == "user"`）上增加，仅对已落库且有真实服务端 ID 的消息生效；流式中的临时/本地 ID 不出现。文案两端与 Web 统一：

| 顺序 | 菜单项 | 样式 | 说明 |
|---|---|---|---|
| 1 | 复制内容 | 普通 | 既有 |
| 2 | 调试此消息 | 普通 | 既有（仅管理员/桌面，Web 与 macOS；iOS 保持无） |
| 3 | 分隔线 | — | 仅当下面有可用项时显示 |
| 4 | 从此消息分叉 | 普通 | 非破坏性，无二次确认 |
| 5 | 回退到此消息 | 破坏性（错误色/红） | 点击先弹确认；确认按钮为破坏性样式 |

- **语义提示**：文案避免裸 "Fork/Rewind"；"从此消息分叉"含所选消息本身（inclusive）；"回退到此消息"保留所选消息本身，隐藏其后消息。
- 不可用态：
  - **生成中/忙碌**（Web `chat.isStreaming`；Swift `isTurnActive` 或正在压缩/已有动作请求）：两项都**禁用**。后端要求无运行中 chat；不让点击去撞 409，也不在菜单点击时偷偷停止生成。
  - **动作进行中**（正在 fork/rewind）：两项禁用，关闭菜单并显示轻量 busy 反馈（toast/loading 状态），防止重复提交。
  - **无痕会话**：`从此消息分叉` **隐藏**（后端 409 禁止）；`回退到此消息` 保留可用（后端支持）。
  - **归档会话**：归档列表只有恢复按钮、不进入聊天页；若 API 直接打归档会话由后端 409 兜底（前端不保留不可达的 archived 分支）。
  - **worker 子会话**：列表/聊天 UI 本来不展示，无需额外处理。
  - **已是最后一条可见消息**：`回退到此消息` 仍显示；确认后成功为合法 no-op/仅清理计划（前端不猜测后端状态，避免误隐藏）。
- 已有菜单能力不改：复制内容、调试此消息的可用性与行为保持原样；管理员调试项优先级不变。

### 2.2 Fork 交互

1. 点击 `从此消息分叉` → 立即关闭菜单，不弹确认（源会话完全不变，无破坏性）。
2. 请求 `POST /api/conversations/:id/fork`，body `{"message_id": <selected user msg id>, "title": <自动生成>}`：
   - 标题自动取 `${源会话标题}（分叉）`（按 rune 截断到 ≤200；源标题为空/默认则用默认标题 + `（分叉）`）；用户可事后重命名。若拍板改弹窗，则打开标题输入框再请求。
3. 成功：
   - 将返回的新会话摘要加入会话列表（Web `convs.prepend`；Swift 刷新/插入列表）。
   - **直接切到新会话**（推荐）：Web `router.push('/chat/:newId')`；macOS 打开新 tab；iOS 切换当前会话/默认会话到新会话。新会话已含截至目标的完整历史，滚到底部，输入框为空，不带源会话草稿/待发送队列。
   - 源会话 tab/历史/草稿保持不变（Web 可用返回回到源会话；macOS 保留源 tab）。
   - 可选轻提示 `已分叉到新会话`（导航本身也是反馈，避免 toast 噪声）。
4. 失败：停留在源会话，菜单恢复可用，轻 toast 显示服务端/归一错误文案（如 `无痕会话不支持分叉`、`正在生成，请先停止`、`归档会话需先恢复`、网络错误）。

### 2.3 Rewind 交互

1. 点击 `回退到此消息` → 关闭菜单，弹确认框（破坏性操作）：
   - 标题：`回退到此消息？`
   - 正文：`将保留这条消息及之前的内容，之后的消息会被隐藏；当前会话的计划会被清空。此操作无法撤销。`
   - 按钮：`取消`（默认焦点）/ `回退`（破坏性色）。
   - Web：轻量确认弹窗（项目内一致的 Naive UI `NModal`/确认组件，破坏性按钮，不用 `window.confirm`）；macOS / iOS：SwiftUI 原生 `.confirmationDialog`（复用 `ChatView.swift` 既有确认模式）配 `Button("回退", role: .destructive)` + `Button("取消", role: .cancel)`；三端标题/正文/按钮文案一致。
2. 确认后请求 `POST /api/conversations/:id/rewind`，body `{"message_id": <selected user msg id>}`：关闭确认框，进入 busy 态。
3. 成功：
   - 刷新当前会话：Web 清空 `pendingSends`/错误/旧 `planNodes/planEdges` 后重新 `loadHistory(conversationId)`（复用 `loadSeq` 防串），滚到底部（目标消息现在是最后一条）；Swift 重新 `loadConversation`（含消息与状态重置）并重拉 `loadPlanTodo`、刷新 usage。
   - 清空本地待发送队列（避免旧队列在截断后的历史里自动发出）；输入框草稿建议保留（未发送文本不丢），用户可自行修改。
   - 轻提示 `已回退到此消息`。
   - 计划区不再显示旧计划步骤（后端已删 `conversation_plans`，前端必须同步清本地展示状态）。
4. 取消：无变化，不发请求。
5. 失败（含并发 409 运行中/归档/权限/网络）：保持当前界面与消息不变，恢复菜单/按钮，轻 toast 展示归一错误；必要时提示 `正在生成，请先停止`。

### 2.4 结果反馈摘要

| 操作 | 破坏性 | 确认 | 成功后 | 失败后 |
|---|---|---|---|---|
| Fork | 否 | 否 | 新会话入列表并直接切换 | 留在原会话 + toast |
| Rewind | 是 | 是 | 当前会话重载消息/计划 + 滚底 + toast | 界面不变 + toast |

## 3. Web 前端实现落点

- `front-end/src/components/MessageBubble.vue`
  - `message.role === 'user'` 的 `NDropdown` 选项（`:106-113`）扩展：复制/调试不变，加分隔线与 `从此消息分叉`/`回退到此消息`；`disabled` 由父传入的状态控制；菜单选择事件 `handleDropdownSelect` 对两项只 `emit('fork-message', message)` / `emit('rewind-message', message)`，不在气泡内调 API、不弹确认。
  - 临时/流式消息（无真实 id、`isHistory=false` 的流式项、`local-*`/纯数字临时 id）不显示两项。
  - 移动端长按/右键配置与关闭逻辑保持不变。
- `front-end/src/views/ChatView.vue`
  - 接收 `MessageBubble` 的两个事件，成为唯一动作协调者：维护 `messageActionBusy`（fork/rewind 共用）、校验运行态/无痕/归档，弹确认（rewind），调 API，处理成功后的导航/重载与失败 toast。
  - Fork 成功：`convs.prepend(newConv)` → `router.push('/chat/' + newConv.id)`（复用现有路由 watcher 的 `loadHistory` 分支）；不手改源会话 `chat` store。
  - Rewind 成功：清 `chat.pendingSends`/`chat.error`/计划展示状态，`await loadHistory(chat.conversationId)`（沿用 `loadSeq` 防竞态）；保留输入框草稿。
  - 错误统一走 `errorMessage(e, fallback)` + naive `useMessage()` toast；禁止吞错。
- `front-end/src/stores/conversations.js`
  - 增加 `fork(conversationId, messageId, title)`：`api.post('/api/conversations/' + id + '/fork', {...})` → 归一错误 → 返回会话对象；视图层 `prepend`（或方法内按现有 `create()` 风格 `prepend` 并返回，二选一保持 store 风格一致）。
  - Rewind 返回值非会话对象：作为视图层/轻量 API helper 调用 `api.post('/api/conversations/' + id + '/rewind', {message_id})`，无需改会话列表。
  - 新增纯逻辑 helper（可放 `utils/` 或 store 导出并用 `node --test` 覆盖）：标题生成（`${title}（分叉）` 截断 200 rune）、菜单项可用性/选项构建、服务端错误映射。
- 测试：现有 `node --test "src/**/*.test.js"` 无组件测试，新增纯逻辑测试覆盖菜单选项状态（流式/无痕/临时 id 隐藏禁用）、标题截断、错误文案；`make ci-frontend`（`node --test` + vite build）。UI 交互手工验收 + 可选浏览器/截图验证。
- 不改：既有会话创建/删除/切换流程、SSE 协议、`MessageBubble` 的复制/调试项。

## 4. Swift 客户端实现落点

- `Shared/Services/APIClient.swift`
  - 新增 `forkConversation(conversationId: String, messageId: String, title: String? = nil) async throws -> Conversation`（`POST /api/conversations/:id/fork`）。
  - 新增 `rewindConversation(conversationId: String, messageId: String) async throws -> RewindResponse`（`POST /api/conversations/:id/rewind`；`RewindResponse { status, conversationId, messageId }` snake_case `CodingKeys`）。
  - 复用 `APIRequest.makeRequest`（带 `X-API-Version` 等头）与 `apiErrorMessage`；不改认证/错误基础层。
- `Shared/Models/Conversation.swift` / `Message.swift`
  - `Conversation` 增加 `var forkedFromConversationId: String?` / `var forkedFromMessageId: String?`（**必须 Optional + var**，合成 Codable + `CodingKeys` 映射 `forked_from_conversation_id` / `forked_from_message_id`；`let` 带默认值不会解码的坑见模型注释）。`Message` 字段不变（后端消息结构未改）。
  - 其它响应模型不回归；需要时加 `RewindResponse`。
- `Shared/Views/MessageListView.swift`
  - `ChatView` 向 `MessageListView` 注入闭包/props：`onForkMessage: (Message) -> Void`、`onRewindMessage: (Message) -> Void`、`isMessageActionBusy: Bool`、`canFork: Bool`（无痕/归档/运行态由父计算并传入），保持视图不做网络请求。
  - **macOS** `.contextMenu`（`:460-474`）在复制/调试之间加 Divider 与两项；`回退到此消息` 用 `.destructive` role/系统红；禁用态由 `canFork`/`isMessageActionBusy`/`isTurnActive` 控制。
  - **iOS** 保留现有 500ms 长按 + 自绘 `menuOverlay`（`:149-177`）交互壳，扩展为多行菜单（复制/从此消息分叉/回退到此消息），支持 destructive 红色、分隔线、动态高度/宽度与 `menuFrames` 定位；不可用项置灰不触发；20s 自动收起、滚动/切消息关闭逻辑保留。**不改成系统 `.contextMenu`**，避免改动既有长按/浮层行为与 UI 测试假设。
- `Shared/ViewModels/ChatViewModel.swift`
  - 新增 `@Published isMessageActionBusy`/`isForking`/`isRewinding`（或统一枚举状态），动作前检查 `!isTurnActive`；`forkFromMessage(_ message: Message, ...)`：生成标题、调 API；成功回调 `onConversationCreated`/新回调 `onForkedConversation(Conversation)` 交给 tab/根视图切换，不直接依赖导航；失败 `ToastCenter` 报错并恢复状态。
  - `rewindToMessage(_ message: Message)`：调 API → 成功后重载当前会话（`loadConversation(id:title:mode:preserveTransientState:)`，确保清空 `pendingSends`/本地错误/旧消息与 `mergeLocalToolResults` 缓存）→ `loadPlanTodo` → `refreshUsage` → 滚到底部；保留输入框草稿；失败 toast 且消息不变。
  - 运行态闸门：`turnPhase != .idle`/`isCompacting` 时菜单项禁用，与后端 409 语义一致。
- `ChatTabManager.swift`（macOS）/ `ContentView.swift`（iOS）
  - macOS：fork 成功后用 `openConversation(id: new.id, title: new.title, pushHistory: false, mode: new.mode, ephemeral: false)` 打开新 tab；刷新会话列表（`ConversationListViewModel.load` 或通知 `.conversationListNeedsRefresh`），保留源 tab。
  - iOS：无 tab/会话列表；fork 成功后把 `deviceManager.defaultConversation`/当前会话切到新 `id`，让 `chatViewModel` 切到新会话并加载；源会话仍在会话列表可切回。rewind 当前会话直接留在原会话刷新。
  - 归档会话/无痕状态从当前会话模型传给菜单可用性；不新增页面。
- 测试与验收：
  - SwiftPM 纯逻辑：`APIClient` 请求体/路径、`Conversation` 新增 Optional 字段解码（含缺少 `forked_from_*` 的旧响应）、`RewindResponse` 解码、标题生成/动作可用性 helper（建议抽 `ForkRewindCore.swift` 纯逻辑文件，加入 `Package.swift` 既有/新纯逻辑 target 及 `Tests/`；避免把 SwiftUI VM 塞进 SwiftPM target）。
  - 类型检查按仓库约定分批 `swiftc -typecheck`（macOS / iOS 真实设置，iOS 不传 `-import-objc-header`）；`swift test`。
  - UI 验收走设备队列 `uitestd submit --worktree . --only <相关用例> --wait --json`（选消息菜单/会话切换相关既有用例 + 新增用例）；手工检查 macOS 右键、iOS 长按、确认取消/确认、无痕/生成中禁用、fork 后新 tab/会话切换、rewind 后计划清空与滚底。

## 5. 错误与边界映射（两端统一）

| 场景 | HTTP/来源 | UI 表现 |
|---|---|---|
| 非属主 | 403 | toast 服务端/归一文案，无界面变化 |
| 会话/消息不存在或不在本会话 | 404 | toast，无界面变化 |
| 参数非法/title 超长/不可见/内部/带 tool_calls 的 assistant | 400 | 正常入口只会传真实 user 消息；出现即 toast + 记日志 |
| 运行中 chat | 409 | 菜单本应禁用；竞态仍 409 时提示 `正在生成，请先停止` |
| 无痕会话 fork | 409 | Fork 已隐藏；竞态 409 提示 `无痕会话不支持分叉` |
| 归档会话 | 409 | 归档列表不可进入聊天页；API 直调归档会话提示先恢复（前端不保留隐藏分支） |
| worker 子会话 rewind | 409 | UI 不展示子会话；出现即 toast |
| 网络/未知错误 | — | `errorMessage`/`ToastCenter.friendlyErrorText` 归一；恢复控件；不导航/不重载 |

## 6. 测试与验收

- **Web**：纯逻辑 `node --test`（菜单状态/标题/错误映射）+ `make ci-frontend`；手工/浏览器验证右键、移动端长按、确认框取消/确认、流式中禁用、无痕隐藏 Fork、Fork 后路由切换与源会话不变、Rewind 后历史/计划/待发送队列清理。
- **Swift**：`swift test`（解码/请求/纯逻辑）+ `swiftc -typecheck`（macOS/iOS 分目标）+ UI 设备队列相关用例（`uitestd`）+ 真机人工验证 macOS 右键/iOS 长按菜单、确认框、Fork tab/会话切换、Rewind 计划清空与滚动。
- **跨端一致性**：菜单文案、顺序、破坏性色、确认正文、成功 toast 文案一致；错误映射一致。
- **依赖顺序**：先后端实现并部署 fork/rewind API（当前设计未实现），再 Web/Swift 联调；在 API 未上线前不发布前端/客户端菜单（或隐藏入口，默认不做 feature flag 开关）。

## 7. 已确认的 UX 选择（2026-12-24）

| # | 决策 | 确认结果 |
|---|---|---|
| 1 | Fork 成功后去哪 | 直接切到新会话（新 tab/新会话） |
| 2 | Fork 标题 | 自动 `${源标题}（分叉）`（截断 200 rune），可事后改名 |
| 3 | 不可用态呈现 | 生成中/动作进行中禁用；无痕隐藏 Fork、保留 Rewind；归档会话不可达（API 409） |
| 4 | Rewind 确认样式 | Web 轻量确认弹窗；macOS / iOS SwiftUI 原生 `.confirmationDialog`（destructive 按钮） |

## 8. 已知风险

- Web 本地临时消息 ID（时间戳/`local-*`）与服务端真实 ID 交替，动作入口必须等真实 ID，避免把临时 ID 传给后端。
- Web 当前未接 `/plans` 与 `deleteMessage`，Rewind 后计划展示必须显式清理 `chat.planNodes/planEdges`（不能只依赖后端删库）。
- Swift 双端菜单实现分离（macOS `.contextMenu` vs iOS 自绘 `menuOverlay`），需两端同步改并回归长按浮层/滚动关闭/UI 测试；新增 `Conversation` Optional 字段必须 var+Optional 否则旧响应解码失败。
- Swift `loadConversation` 在 `isTurnActive` 时会跳过，fork/rewind 必须在运行态结束后调用；`loadPlanTodo`/`refreshUsage` 失败仅降级打日志，需要显式触发验证。
- Fork 长事务/长历史时请求可能较慢，busy 态与重复点击保护必须覆盖。
