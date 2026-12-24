# Fork & Rewind — 前端 / Swift 客户端 UX 与实现方案（草稿）

> 日期：2026-12-24 · 状态：UX 已定稿（2026-12-24 按推荐确认），2026-12-24 更新 user 分叉语义（exclusive + 输入框预填）与 user 回退语义（exclusive：隐藏目标本身及其后消息，不回填输入框）· 依赖：后端 `docs/design/fork-rewind/design.md` 的 `POST /api/conversations/:id/fork` / `rewind`

## 1. 范围

在 Web 前端（Vue 3）与 Swift 客户端（macOS / iOS）**现有用户消息唤出菜单**里增加两项：

- **从此消息分叉**（Fork）：以当前用户消息为边界创建新会话；新会话历史只包含**这条消息之前**的完整可见消息（这条消息之前无可见消息时分叉出空历史会话，常见于第一条 user 且无前置行），被分叉的这条用户消息不进入历史，而是预填到新会话输入框（文字 + 图片附件，用户可编辑后再发送）；源会话不变。
- **回退到此消息**（Rewind）：当前会话隐藏这条用户消息本身及其之后的全部可见历史，只保留严格早于这条消息的可见消息（目标为更早的 user 消息时即截到它的前一条；目标为可见首条时回退后为空历史）；清空当前会话计划；不回填输入框；不可撤销。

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

- **语义提示**：文案避免裸 "Fork/Rewind"；"从此消息分叉"把所选 user 消息移出历史、作为新会话的下一条待发输入（exclusive）；"回退到此消息"隐藏所选消息本身及其后消息（exclusive，不回填输入框）。
- 不可用态：
  - **生成中/忙碌**（Web `chat.isStreaming`；Swift `isTurnActive` 或正在压缩/已有动作请求）：两项都**禁用**。后端要求无运行中 chat；不让点击去撞 409，也不在菜单点击时偷偷停止生成。
  - **动作进行中**（正在 fork/rewind）：两项禁用，关闭菜单并显示轻量 busy 反馈（toast/loading 状态），防止重复提交。
  - **无痕会话**：`从此消息分叉` **隐藏**（后端 409 禁止）；`回退到此消息` 保留可用（后端支持）。
  - **归档会话**：归档列表只有恢复按钮、不进入聊天页；若 API 直接打归档会话由后端 409 兜底（前端不保留不可达的 archived 分支）。
  - **worker 子会话**：列表/聊天 UI 本来不展示，无需额外处理。
  - **已是最后一条可见消息**：`回退到此消息` 仍显示；确认后目标本身被隐藏，保留更早的可见历史（若目标已是首条可见消息则回退后为空历史），不是 no-op。
- 已有菜单能力不改：复制内容、调试此消息的可用性与行为保持原样；管理员调试项优先级不变。

### 2.2 Fork 交互

1. 点击 `从此消息分叉` → 立即关闭菜单，不弹确认（源会话完全不变，无破坏性）。
2. 请求 `POST /api/conversations/:id/fork`，body `{"message_id": <selected user msg id>, "title": <自动生成>}`（后端返回新会话；历史不复制目标 user 消息，客户端用本地选中的消息预填输入框）：
   - 标题自动取 `${源会话标题}（分叉）`（按 rune 截断到 ≤200；源标题为空/默认则用默认标题 + `（分叉）`）；用户可事后重命名。若拍板改弹窗，则打开标题输入框再请求。
3. 成功：
   - 将返回的新会话摘要加入会话列表（Web `convs.prepend`；Swift 刷新/插入列表）。
   - **直接切到新会话**（推荐）：Web `router.push('/chat/:newId')`；macOS 打开新 tab；iOS 切换当前会话/默认会话到新会话。新会话只含**目标 user 消息之前**的完整可见历史（目标之前无任何可见消息时为空会话，常见于目标为源首条 user 且无前置行），滚到底部，不带源会话草稿/待发送队列。
   - **输入框预填被分叉的 user 消息**：文字填入新会话输入框；若目标消息带图片（`image_ids`），转成已上传状态的草稿附件（直接复用已有 `imageId`，不重传；Web 预览走同源 `/api/images/:id/file`；Swift 构造 `uploaded` 状态的 `DraftAttachment` 并按需取图/预热缓存）。用户可编辑文字、增删图片后手动发送；不自动发送。
   - 源会话 tab/历史/草稿保持不变（Web 可用返回回到源会话；macOS 保留源 tab，源草稿留在源 tab；iOS 源草稿先 flush 到源会话 key 再切走）。
   - 种子归属与持久化：Web 的 fork 种子只在新会话首次加载时消费一次、归属新会话，切离新会话即清空（不污染源会话 stash/其它会话，回到新会话不恢复预填），刷新同样丢失（与现有草稿行为一致）。Swift 文字按新会话 id 写入 `DraftAutosaveStore`（macOS 新 tab 保持打开时文字与附件都在内存，tab 淘汰/重开后只恢复文字；iOS 切离种子会话时先把种子文字 flush 到该会话 key 并清内存、复位种子归属，再加载目标会话以恢复目标自己的草稿；返回新会话时恢复文字，附件仅内存态、切走不保留）。
   - 可选轻提示 `已分叉到新会话`（导航本身也是反馈，避免 toast 噪声）。
4. 失败：停留在源会话，菜单恢复可用，轻 toast 显示服务端/归一错误文案（如 `无痕会话不支持分叉`、`正在生成，请先停止`、`归档会话需先恢复`、网络错误）。

### 2.3 Rewind 交互

1. 点击 `回退到此消息` → 关闭菜单，弹确认框（破坏性操作）：
   - 标题：`回退到此消息？`
   - 正文：`将隐藏这条消息及之后的内容；当前会话的计划会被清空。此操作无法撤销。`
   - 按钮：`取消`（默认焦点）/ `回退`（破坏性色）。
   - Web：轻量确认弹窗（项目内一致的 Naive UI `NModal`/确认组件，破坏性按钮，不用 `window.confirm`）；macOS / iOS：SwiftUI 原生 `.confirmationDialog`（复用 `ChatView.swift` 既有确认模式）配 `Button("回退", role: .destructive)` + `Button("取消", role: .cancel)`；三端标题/正文/按钮文案一致。
2. 确认后请求 `POST /api/conversations/:id/rewind`，body `{"message_id": <selected user msg id>}`：关闭确认框，进入 busy 态。
3. 成功：
   - 刷新当前会话：Web 清空 `pendingSends`/错误/旧 `planNodes/planEdges` 后重新 `loadHistory(conversationId)`（复用 `loadSeq` 防串），滚到底部（目标消息已随其后消息隐藏，最后一条为更早的可见消息；若目标为可见首条则列表为空）；Swift 重新 `loadConversation`（含消息与状态重置）并重拉 `loadPlanTodo`、刷新 usage。
   - 清空本地待发送队列（避免旧队列在截断后的历史里自动发出）；输入框草稿保留（未发送文本不丢，也不回填目标消息文字/图片），用户可自行修改。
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
  - Fork 成功：`convs.prepend(newConv)` → `router.push('/chat/' + newConv.id)`（复用现有路由 watcher 的 `loadHistory` 分支）；不手改源会话 `chat` store。在 `await` 前捕获目标消息的 `content` 与解析后的 `imageIds`（数组或 JSON 字符串，解析失败记日志按空图处理）作为种子；成功后把种子以 `newConv.id` 为 key 写入 `pendingForkSeed` 并记 `activeForkSeedConvId`（当前输入框内容归属的新会话）。仅当仍停在源会话时按现有逻辑把源 composer 存入 stash 并清空 `inputValue/draftImages/pendingSends`。
  - **路由 watcher 顺序与种子归属**：离开当前会话（分支 A 切换其它会话 / 分支 C 落空）时，若 `activeForkSeedConvId` 非空且目标不是它，清空 `inputValue`、`draftImages`（清空前对 `preview` 为 `blob:` 的项逐个 `URL.revokeObjectURL`，同源 `/api/images/<id>/file` 跳过）并复位 `activeForkSeedConvId`——Web 种子切走即丢、不泄漏到下一个会话。`await loadHistory(newId)` → `restoreStashedComposer(newId)` 之后，仅当 `pendingForkSeed.get(newId)` 存在且输入框为空时应用：`inputValue = seed.text`，`draftImages = buildForkSeedDraftImages(seed.imageIds)`，消费掉 pending 并置 `activeForkSeedConvId = newId`；输入框非空（如用户在别处有未发内容）不覆盖，记日志并丢弃该种子。发送 `clearComposer()`、把 composer 存成 stash 或其它清空入口同步复位 `activeForkSeedConvId`。
  - **种子图片项**：复用已有 `imageId`、不重新上传；项字段固定为 `id`（`++draftSeq` 递增唯一）、`key: 'image:<imageId>'`、`name: '<imageId>.png'`、`preview: '/api/images/<imageId>/file'`、`status: 'done'`、`imageId`、`error: ''`、`notified: false`（无 `blob`）；不创建 `createObjectURL`、不入 `uploadQueue`。现有 `removeDraft`/`clearDrafts` 对 `preview` 调 `URL.revokeObjectURL`，对 http 同源 URL 是无害 no-op；重复 `imageId` 按 `key` 去重。源 stash 的图片（blob/preview）所有权仍归源会话，不被新会话种子影响（种子不引用/不 revoke 源 stash preview）。
  - Rewind 成功：清 `chat.pendingSends`/`chat.error`/计划展示状态，`await loadHistory(chat.conversationId)`（沿用 `loadSeq` 防竞态）；保留输入框草稿。
  - 错误统一走 `errorMessage(e, fallback)` + naive `useMessage()` toast；禁止吞错。
- `front-end/src/stores/conversations.js`
  - 增加 `fork(conversationId, messageId, title)`：`api.post('/api/conversations/' + id + '/fork', {...})` → 归一错误 → 返回会话对象；视图层 `prepend`（或方法内按现有 `create()` 风格 `prepend` 并返回，二选一保持 store 风格一致）。
  - Rewind 返回值非会话对象：作为视图层/轻量 API helper 调用 `api.post('/api/conversations/' + id + '/rewind', {message_id})`，无需改会话列表。
  - 新增纯逻辑 helper（可放 `utils/` 或 store 导出并用 `node --test` 覆盖）：标题生成（`${title}（分叉）` 截断 200 rune）、菜单项可用性/选项构建、服务端错误映射、fork 种子提取与图片项构造（`forkSeedFromMessage(message)` 解析 `content`/`imageIds`/`image_ids` → `{text, imageIds}`，非法 JSON 安全降级；`buildForkSeedDraftImages(imageIds, startSeq)` → 上述固定字段 draft 项、去重；空文本带图、目标之前无可见消息场景）、种子归属纯逻辑（按会话 id 匹配才应用、切走清空、不覆盖非空输入、消费一次；源 stash 不受影响）。
- 测试：现有 `node --test "src/**/*.test.js"` 无组件测试，新增纯逻辑测试覆盖菜单选项状态（流式/无痕/临时 id 隐藏禁用）、标题截断、错误文案、fork 种子提取/图片项字段与去重/种子归属状态转移；`make ci-frontend`（`node --test` + vite build）。UI 交互手工验收 + 可选浏览器/截图验证（代跑 P2/P2b/P4/P5 断言目标消息不在新会话历史、新会话预填输入框可编辑发送、切离新会话清空且源 stash 正常恢复）。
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
  - 新增 `@Published isMessageActionBusy`/`isForking`/`isRewinding`（或统一枚举状态），动作前检查 `!isTurnActive`；`forkFromMessage(_ message: Message, ...)`：生成标题、调 API；在请求前捕获目标消息的 `content`/`imageIds` 作为 `ForkDraftSeed { text, imageIds }`，成功回调扩展为 `onForkedConversation(Conversation, ForkDraftSeed)` 交给 tab/根视图切换并预填新会话输入框（不直接依赖导航）；失败 `ToastCenter` 报错并恢复状态。种子纯逻辑只产出 `{text, imageIds}`（不携带 `DraftAttachment`）；附件字节在 VM 加载新会话后异步取图才能构造。
  - `rewindToMessage(_ message: Message)`：调 API → 成功后重载当前会话（`loadConversation(id:title:mode:preserveTransientState:)`，确保清空 `pendingSends`/本地错误/旧消息与 `mergeLocalToolResults` 缓存；本地产物裁剪范围包含被隐藏的目标 user 消息自身及其后消息）→ `loadPlanTodo` → `refreshUsage` → 滚到底部；保留输入框草稿、不回填目标消息；失败 toast 且消息不变。
  - 运行态闸门：`turnPhase != .idle`/`isCompacting` 时菜单项禁用，与后端 409 语义一致。
- `ChatTabManager.swift`（macOS）/ `ContentView.swift`（iOS）
  - macOS：fork 成功后用 `openConversation(id: new.id, title: new.title, pushHistory: false, mode: new.mode, ephemeral: false, forkSeed: seed)` 打开新 tab：新 tab 先 `await vm.loadConversation(id: new.id, ...)`（设置 `conversationId`），随后在仍为同一会话且输入框为空时应用种子：`seed.text` 写入 `draftText`（此时 `draftKey` 已是新会话 id，防抖落 `DraftAutosaveStore`）；对每个 `imageId` 异步 `APIClient.fetchImageData(id:)` → `PlatformImage(data:)`，成功后构造 `DraftAttachment(data:image:filename:"\(imageId).png", imageId:imageId, uploadState:.uploaded)` 追加到 `draftAttachments`（复用已有 `imageId`，不重传；不从 `draftText` 同步阶段阻塞历史加载）。取图 404/网络/解码失败逐条记 `LogBuffer` 日志并跳过该图；若 `seed.text` 为空且所有图片都失败，轻 toast 提示（如 `分叉消息的图片未能加载`），不静默丢。源 tab 及其草稿保持不动；刷新会话列表（`ConversationListViewModel.load` 或通知 `.conversationListNeedsRefresh`）。
  - iOS：无 tab/会话列表；fork 成功后先把源草稿 flush 到源会话 key（`discardDraftAfterFork()`，不让空串防抖覆盖源草稿），把种子按 `new.id` 暂存 pending，再切 `deviceManager.defaultConversation`/当前会话到新 `id`。`.task(id: defaultConversation?.id)` 中 `await chatViewModel.loadConversation(id: new.id, ...)`（此时 `conversationId` 已是新 id，`draftKey` 正确、`restoreDraftIfNeeded` 不会读源 key）**成功完成**后，仅当仍为新会话且输入框为空时消费 pending 种子：文字写入 `draftText` 并落新会话 key；图片按上面同样方式异步取字节构造 `.uploaded` 的 `DraftAttachment`（失败记日志跳过，空文本且全失败轻 toast）。若 `loadConversation` 失败/404、会话被关闭/重置或用户已切离，丢弃对应 pending 种子（不重试旧种子；避免同 id 重试时意外应用），且 `loadConversation` 只有加载成功后才返回供消费的标志。
  - **iOS 切离种子会话**：`loadConversation` 在切到 `id != 当前 conversationId` 前，若当前 composer 归属 fork 种子（种子归属标记未清除），先 `flushDraft()` 把种子文字保存到当前（新）会话 key，再清空 `draftText`/`draftAttachments` 并复位种子归属，然后切到目标会话并按其 key 恢复草稿——这样源会话自己的草稿不被种子覆盖/污染；返回 fork 会话时从 `DraftAutosaveStore` 恢复文字，附件仅内存态不保留。发送 `sendDraft` / 重置空白会话时也清除种子归属。源会话仍在会话列表可切回；rewind 当前会话直接留在原会话刷新。
  - 归档会话/无痕状态从当前会话模型传给菜单可用性；不新增页面。
- 测试与验收：
  - SwiftPM 纯逻辑：`APIClient` 请求体/路径、`Conversation` 新增 Optional 字段解码（含缺少 `forked_from_*` 的旧响应）、`RewindResponse` 解码、标题生成/动作可用性 helper、fork 种子纯逻辑（`ForkDraftSeed { text, imageIds }`：文字 + imageIds、空文本带图、目标之前无可见消息场景；不涉及 `DraftAttachment` 字节构造）（建议抽 `ForkRewindCore.swift` 纯逻辑文件，加入 `Package.swift` 既有/新纯逻辑 target 及 `Tests/`；避免把 SwiftUI VM 塞进 SwiftPM target）。
  - 类型检查按仓库约定分批 `swiftc -typecheck`（macOS / iOS 真实设置，iOS 不传 `-import-objc-header`）；`swift test`。
  - UI 验收走设备队列 `uitestd submit --worktree . --only <相关用例> --wait --json`（选消息菜单/会话切换相关既有用例 + 新增用例）；手工检查 macOS 右键、iOS 长按、确认取消/确认、无痕/生成中禁用、fork 后新 tab/会话切换且新会话历史不含目标消息、输入框预填目标文字/图片可编辑发送、源会话草稿不变（macOS 切 tab / iOS 切回源再切回新会话的文字恢复与附件内存态）、rewind 后计划清空与滚底。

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

- **Web**：纯逻辑 `node --test`（菜单状态/标题/错误映射/确认文案/种子提取与图片项构造/种子归属转移）+ `make ci-frontend`；手工/浏览器验证右键、移动端长按、确认框取消/确认、流式中禁用、无痕隐藏 Fork、Fork 后路由切换与源会话不变且新会话历史不含目标消息/输入框预填目标文字与图片、切回源会话恢复源草稿且种子不泄漏、Rewind 后目标 user 消息及其后消息隐藏（更早历史保留、首条 user 回退为空）/计划/待发送队列清理且不回填输入框。
- **Swift**：`swift test`（解码/请求/纯逻辑/确认文案/种子提取）+ `swiftc -typecheck`（macOS/iOS 分目标）+ UI 设备队列相关用例（`uitestd`）+ 真机人工验证 macOS 右键/iOS 长按菜单、确认框、Fork tab/会话切换且新会话历史不含目标消息/输入框预填目标文字与图片（异步取图失败降级日志）、源会话草稿保持、Rewind 目标消息消失/保留更早历史/计划清空与滚动。
- **跨端一致性**：菜单文案、顺序、破坏性色、确认正文、成功 toast 文案一致；错误映射一致。
- **依赖顺序**：先后端实现并部署 fork/rewind API（当前设计未实现），再 Web/Swift 联调；在 API 未上线前不发布前端/客户端菜单（或隐藏入口，默认不做 feature flag 开关）。

## 7. 已确认的 UX 选择（2026-12-24）

| # | 决策 | 确认结果 |
|---|---|---|
| 1 | Fork 成功后去哪 | 直接切到新会话（新 tab/新会话） |
| 2 | Fork 标题 | 自动 `${源标题}（分叉）`（截断 200 rune），可事后改名 |
| 3 | 不可用态呈现 | 生成中/动作进行中禁用；无痕隐藏 Fork、保留 Rewind；归档会话不可达（API 409） |
| 4 | Rewind 确认样式 | Web 轻量确认弹窗；macOS / iOS SwiftUI 原生 `.confirmationDialog`（destructive 按钮） |
| 5 | 分叉目标用户消息去处（2026-12-24 更新） | 不复制进新会话历史；预填到新会话输入框（文字 + 图片附件，复用已有 imageId），用户可编辑后发送；种子归属新会话：Web 切离即清，Swift 文字按新会话 id 持久化、附件仅内存态 |

## 8. 已知风险

- Web 本地临时消息 ID（时间戳/`local-*`）与服务端真实 ID 交替，动作入口必须等真实 ID，避免把临时 ID 传给后端。
- Web 当前未接 `/plans` 与 `deleteMessage`，Rewind 后计划展示必须显式清理 `chat.planNodes/planEdges`（不能只依赖后端删库）。
- Swift 双端菜单实现分离（macOS `.contextMenu` vs iOS 自绘 `menuOverlay`），需两端同步改并回归长按浮层/滚动关闭/UI 测试；新增 `Conversation` Optional 字段必须 var+Optional 否则旧响应解码失败。
- Swift `loadConversation` 在 `isTurnActive` 时会跳过，fork/rewind 必须在运行态结束后调用；`loadPlanTodo`/`refreshUsage` 失败仅降级打日志，需要显式触发验证。
- Fork 输入框预填与路由/tab 切换存在竞态：Web 需在 `loadHistory`/`restoreStashedComposer` 后应用种子且不覆盖用户输入，离开新会话必须清空种子归属以免污染源 stash/其它会话；Swift 需在源草稿 flush 后、新会话 `conversationId` 设置完成再按新会话 id 写入种子并避免 400ms 防抖空串覆盖源草稿；iOS 切离种子会话时先 flush 种子文字到新会话 key 并清内存，防止泄漏进源会话。图片附件复用已上传 `imageId`，不重新上传；Swift `DraftAttachment` 必须带 `data/image`，字节拉取失败/404 逐条记日志并跳过、空文本且全失败轻 toast，不静默吞错。
- Fork 长事务/长历史时请求可能较慢，busy 态与重复点击保护必须覆盖。


## 9. 后续变更

- 2026-12-24（`message-action-bar`）：用户消息右键菜单 / iOS 长按菜单已替换为气泡下方操作栏（复制、分叉、回退、金额、时间、管理员调试）；Web 桌面 / macOS hover，Web 手机 / iOS 点气泡展开（纯图片消息触屏常显）；管理员调试图标按 `is_admin` 显示（iOS 首次启用 `MessageDebugPanelView`）。UI 用例 `test_fork_rewind_message_menu` 改为 hover + `message.action.*` 标识。详见 `docs/design/message-action-bar/design.md`。
