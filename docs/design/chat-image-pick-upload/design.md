# 聊天图片：选图即传 + 乐观发送 + 服务端 file_id 单飞/并行

> 状态：**已实现，待真机验收**（2026-11-29）
> 范围：macOS 客户端（`Shared/`；iOS 只保持可编译，不做专项）+ Go 服务端。
> 关联：本文改变 `docs/design/multimodal-images.md` 里「发送时才上传」的时点，以及其风险表第 2 条
> 「不为上传延迟做乐观气泡（YAGNI）」的结论。实现时两份文档尾部各追加一条「后续变更」。
>
> 估算（开工）：2–4h（只做选图即传，不含乐观发送与服务端）。
> 估算（定稿）：7 面 / 4 缝 / 2 次真机往返 / 0 个待拍决定 · 客户端 6–8h + 服务端 2–3h ≈ 9–12h。

---

## 一、背景

### 1.1 现在点发送会发生什么

1. `ChatView.appendPickedItems` 在选图时只做压缩、去重、20 张上限和缩略图托盘；字节留在
   `DraftAttachment.data`，**不传服务端**。
2. 点发送后 `ChatViewModel.sendDraft` 先把文字和待发图一起清空，再把这一轮交给 `sendNow`。
3. `sendNow` 在 `isUploadingAttachments` 闸门内**逐张串行**调 `apiClient.uploadImage`。
4. 全部上传成功后，才 `sendMessage`：追加用户气泡、追加 assistant 占位、启动 SSE。

所以 20 张图 = 20 个串行往返。这段时间输入区已经空了，消息列表还没东西，就是用户看到的
「先卡一下，然后文字和图片再出现」。

### 1.2 服务端的隐藏瓶颈

即使客户端改成乐观显示，助手也不一定能马上开始：

- `controller/chat.go` 的 `resolveAttachments` 对每张附件**串行**调 `ImageStore.EnsureFileID`；
  首次使用时要打 DeepSeek Files API，实测 0.5–1.4s/张。20 张 = 10–28s，而且发生在 SSE 的
  meta/首个 token 之前。
- `agent/image_refs.go` 的 `AttachReplayImages` 对历史重放图片同样串行 `EnsureFileID`。
- `ImageStore.Upload` 上传成功后会启动 `describeAsync` 预热（识图需要先拿 file_id），并发 3；
  但 `EnsureFileID` **没有单飞**：发送路径和后台识图可能对同一张图各上传一次，既慢又费。
- DeepSeek Files API 没有删除接口；重复上传的 file 只能留在账号里。

### 1.3 带宽事实

阿里云服务器带宽不大，**总字节数 / 上行带宽是硬下限**。

- 「只并行发送时上传」只能省掉往返之间的空档，省不了总字节时间；图多时收益有限。
- 「选图即传」把上传挪到选图之后、用户打字/看图的时间段里，和用户操作重叠；点发送时通常已经传完。
- 「乐观发送」只解决感知：气泡立刻出现；如果用户选完立刻发，助手仍要等剩余字节到齐。
- 服务端单飞/并行解决的是 file_id 那一段；它能把 10–28s 压到几秒，或在识图已预热时接近 0。

---

## 二、目标与非目标

### 目标

1. 选完图（压缩/去重/限额后）立刻开始上传，不再等到点发送。
2. 点发送立刻出现用户气泡（文字 + 本地图），id 齐了再启动 SSE；不再出现「输入区空了、列表没东西」。
3. 切会话、进/出 PiP、切 tab、回前台、断网重连都不丢这一轮，也不发到别的会话。
4. 20 张图首次发送时，服务端不再串行解析 file_id；同一张图不多传一次。
5. 图片顺序不变；失败可恢复；旧客户端/旧服务端仍能工作。

### 非目标

- iOS 专项：iOS 客户端当前不在使用；共享代码保持可编译即可，不做 iOS 后台任务/切换加锁。
- 关窗/⌘Q 的 outbox 持久化：进程被杀后未到服务端的消息不保证恢复。
- 把图片换成公开 URL 或正文里的链接：私有图必须鉴权读，消息仍只存 `image_id`。
- PiP 固定某个会话：PiP 继续跟随当前 tab。
- 图片描述延迟到发送时：保持上传后异步识图，接受弃选图的描述成本与图库条目。
- 消息分享包含图片、图片库 UI 改版、图片反向引用查找。

---

## 三、决策记录

| 编号 | 决策 | 结论与理由 |
|---|---|---|
| CI-1 | 上传时机 | ✅ **选图即传**。云带宽有限，发送时并行上传省不了总字节；选图即传与用户打字/看图重叠。发送只交 `image_id`。 |
| CI-2 | 发送体验 | ✅ **乐观气泡**。本地消息先入列表，临时 id 显示本地图；id 齐后原地换真实 id 再开 SSE。 |
| CI-3 | 轮次归属 | ✅ **轮次与任务挂在 `ChatViewModel` / `ChatTab`**，不挂 `ChatView`。PiP、切 tab、关窗重建视图都不取消。 |
| CI-4 | 服务端 | ✅ **`EnsureFileID` 单飞 + `resolveAttachments` / `AttachReplayImages` 有界并行**（保序、失败跳过）。 |
| CI-5 | 旧/失效 id | ✅ **400「附件不存在」自动重传一次**（用轮次里保留的本地字节），失败再走现有还原草稿/排队。 |
| CI-6 | 弃选图 | ✅ 不立即删服务端图。保留现有 orphan 3 天清理；**删草稿图时不调 `DELETE /api/images/:id`**——SHA 去重可能命中历史消息正在用的同一张图。 |
| CI-7 | 图片描述 | ✅ 保持上传后异步生成。接受弃选图产生一次识图成本、进图片库、可被图片搜索搜到。 |
| CI-8 | 共享图片缓存 | ✅ 选图时**不** `seed` 进 `AttachmentImageLoader`；发送/乐观气泡出现时才 seed；patch 完真实 id 后 `forget` 临时 id。 |
| CI-9 | iOS | ✅ 不做专项；所有新逻辑放 `Shared/`，保持 iOS 可编译。 |
| CI-10 | 不做 | ❌ outbox 持久化、公开图片链接、PiP 钉会话、图片描述延迟、服务端 resolved-id 协议（本期）。 |

---

## 四、客户端设计

### 4.1 状态模型

`ChatViewModel` 增加三态轮次：

```swift
enum TurnPhase { case idle, preparing, streaming }
```

- `preparing`：乐观气泡已入列表，正在补齐 image id，尚未启动 SSE。
- `streaming`：SSE 已启动（现有 `isStreaming` 的语义）。
- `isTurnActive = phase != .idle`。这是本轮所有「清理 / 切换 / 刷新 / 发送闸门」的唯一忙碌判定。

`ActiveTurn`（VM 私有快照，点发送时一次性锁定）：

```
localMessageID          本轮用户本地消息 id（随后由 done 换成服务端 id）
text / attachments      文字 + 附件（含本地 bytes、image、filename）
resolvedIDs             已上传得到的 image_id，按附件 UUID 索引
baseURL / token
agentId
targetConversationID    点发送时的 sendConversationID 快照（空 tab 为 ""）
mode / ephemeralIntent / verifyEnabled / briefAnswer / deepMode / thinkingMode
voiceMode / speakReply
epoch                   pendingEpoch 快照
staleRetryUsed          旧 id 400 只重试一次
```

`DraftAttachment` 增加：

```swift
var imageId: String?          // 上传成功后的真实 id
var uploadState: UploadState // pending / uploading / uploaded / failed
```

另外维护：

- `draftUploadTasks: [UUID: Task<String?, Never>]`：选图期的在途上传。
- `resolvedIDs: [UUID: String]`：上传结果缓存。用于「消息先入队、稍后才发」时，`PendingSend`
  里的附件副本不会自动跟着 `DraftAttachment` 更新，必须按附件 UUID 查这张表。
- `preparingMessageID: String?`：给消息列表显示「发送中」用。

### 4.2 选图即传

`ChatView.appendPickedItems` 的压缩 / 去重 / 20 张上限 / 提示全部保留；在 append 之后调用
`viewModel.startDraftUpload(attachment, baseURL:token:)`。

- 每张图一个 Task，结果按附件 UUID 写回 `resolvedIDs` 并更新 `DraftAttachment.imageId/uploadState`。
- 并发上限 **4**：`URLSession` 默认每 host 6 条；服务端识图是 3 并发；本地 SQLite 也不适合 20 并发写。
- 选图期**不** `seed` 共享图片缓存：托盘用 `DraftAttachment.image`，共享缓存只服务已发消息/灯箱。
  这样用户选完又删掉的图不会常驻内存（`AttachmentImageLoader` 会话内不回收）。
- 失败：只记日志 + 缩略图角标；不一次弹 20 个 toast。发送时会补传一次。
- 删除单张 / 清空全部：取消该附件尚未完成的 Task；**不**调服务端删除（见 CI-6）。已上传成功的
  图在服务端保留到 orphan 清理（`image_orphan_ttl_days: 3`）。
- 切 tab / 进 PiP：Task 归 VM，上传不中断；托盘和状态随 VM 回来。tab 被 LRU 淘汰时图片会丢，
  文字仍有 `DraftAutosaveStore`（现有边界，见 §七）。

### 4.3 发送链路

#### 4.3.1 立即发送

`sendDraft` 在空闲时：

1. 快照 `ActiveTurn`；`targetConversationID = sendConversationID`（空 tab 为空串）。
2. 同一帧清空 `draftText` + `draftAttachments`，删除落盘草稿（现有逻辑）。
3. 构造乐观用户消息：
   - 有真实 id 的用真实 id；没有的用 `local-<DraftAttachment.id>` 临时 id；
   - 用本地图 `seed` 临时 id；
   - `messages.append`，记录 `preparingMessageID`。
4. `phase = .preparing`；启动 id 解析 Task；**不**追加 assistant 占位，避免假装模型已开始。

解析 Task 按附件顺序：

- 有真实 id → 直接用。
- 有在途 Task → await；失败则用本地 bytes 补传一次。
- 没有 Task → 用本地 bytes 上传一次。
- 全部失败：移除乐观气泡；若草稿仍空则还原文字+附件，否则把 item 插回 `pendingSends` 队首并暂停；
  `phase = .idle`；toast（沿用现有文案）。
- 部分失败：只保留成功的 id，toast 提示；气泡里失败的图消失。

id 齐后：

1. 原地 patch 用户消息的 `imageIdsJSON`（不重建 `Message`，保留 `localImages` 以外的字段）。
2. 用本地图 `seed` 真实 id；`forget` 临时 id；清空该消息的 `localImages`。
3. 调用 `beginStreamingTurn`：追加 assistant 占位、`phase = .streaming`、启动 SSE。
   SSE 的 `conversationOverride` 用 `ActiveTurn.targetConversationID`，模式/无痕/verify/brief/
   agent/speakReply 全部用快照，不再读当前 UI 状态。
4. 清 `preparingMessageID`。

#### 4.3.2 排队发送

流式中 / 队列非空 / 暂停中：沿用现有 `PendingSend`，在出队时创建 `ActiveTurn`，走同一条
乐观 + 解析路径。`PendingSend` 的附件副本不带最新 `imageId`，出队时按附件 UUID 查 `resolvedIDs`。

#### 4.3.3 失败、停止与切会话

- 准备期失败：移除乐观气泡 + 还原草稿/排队（见上）；`phase = .idle`。
- 用户停止 / 删除会话 / 显式切走：`stopStreaming` 或 `clearPendingQueue` 推进 `pendingEpoch`，
  取消解析 Task；若乐观气泡还没被服务端确认，按本地消息 id 移除。Tab/PiP 的自动切换不会走到这里
  （见 §4.4）。
- 断线：SSE 已有现有续传/重载逻辑；准备期没有 SSE，上传 Task 继续，回前台按 §4.4 跳过自动刷新。

### 4.4 生命周期保护

#### 4.4.1 `isTurnActive` 是全量忙碌判定

把所有原先只看 `isStreaming` 的「清理 / 重载 / 发送闸门」都改为 `isTurnActive`：

| 位置 | 现有风险 | 改动 |
|---|---|---|
| `ChatTab.isBlank` | 空白 tab 首条带图消息在 meta 前 `conversationId == nil`，被当空 tab 关掉 | `conversationId == nil && !viewModel.isTurnActive` |
| `closeBlankTab()` | `openConversation` 前会关空 tab，正在发的 tab 被 `stopStreaming` + 删除 | busy 的空白 tab 不算空，不关 |
| `newChat()` | 当前空白 tab 正在发时 `resetBlank` 清 messages/draft | busy 不复用，另建一个空 tab |
| `enforceCacheLimit()` | LRU 淘汰非当前 tab，可能淘汰正在发的 tab | 跳过 `isTurnActive`；全忙就暂时超 5 个 |
| `handleConversationCreated` | 用 `currentTab` 判断，切 tab 后新会话 id 挂到别的空 tab | 按 `viewModel === vm` 找 tab；判断 `conversationId == nil` |
| `syncActiveChat` / `onReturnedToForeground` | 只看 `isStreaming`，准备期被当空闲 → 重载覆盖消息 | `isTurnActive` 才跳过 |
| `loadConversation` | 在途加载在发送之后完成，`messages = ...` 无条件覆盖 | 加 `loadGeneration`；开始/发送时自增，await 回来对不上就丢弃 |
| `MessageListView` 分享 | `!isStreaming` 时允许分享；准备期会拿本地消息 id 去服务端 | 传 `isTurnActive`，准备期禁用分享 |
| 语音 / 全局热键 / 接力 | 直接 `sendMessage`，只判 `isStreaming` | 统一走发送闸门：准备期排队或禁用 |
| 切智能体 | 空白 tab 会先 `createConversation`，和本轮新建会话打架 | 准备期禁用；已有会话的 PATCH 也禁用 |
| plan / 无痕 / verify / brief / deep | `sendMessage`/`setupSSE` 在等待后才读当前值 | 准备期禁用开关；轮次仍做快照兜底 |

#### 4.4.2 `loadConversation` 的 generation

即使发送前没有任何「主动刷新」，也可能有一个**先开始、后完成**的加载：

- 用户在会话刚打开时发送；`loadConversation` 已经发出请求。
- 响应回来时 `messages = 服务端历史`，乐观气泡被覆盖。

`loadConversation` 增加 `loadGeneration: Int`：方法开始、开始一轮发送、切会话时自增；
`await` 回来后检查 generation、`conversationId == id`、以及这轮是否已不属于当前上下文；
不一致就把结果丢掉，不写 `messages`。`isTurnActive` 的前置闸只挡新请求，generation 挡在途请求。

#### 4.4.3 发送闸门

所有「会开新一轮」的入口统一到 `sendDraft` / `dispatchNextPending`：

- 普通输入、全屏输入、排队：已走同一路径。
- 连续语音 / 全局热键：准备期把文本放入队列，**不取消**正在准备的图片消息；流式中的现有
  「停旧轮、接新轮」行为保持不变。
- 接力：`beginHandoff` 加 `isTurnActive` 守卫；输入栏接力胶囊准备期置灰。
- 智能体 / plan / 无痕 / verify / brief：准备期禁用。无痕在**已有会话**是服务端 PATCH，客户端快照
  拦不住；所以必须禁 UI，而不是只做快照。
- ~~分享选择：准备期禁用；`done` 之前消息 id 是本地 UUID，分享服务端认不了。~~（2026-12-20 消息分享下线，分享选择态已移除）
- 发送闸门同时保护 `currentRoundUserID` / 本地产物锚点：准备期只允许这一条 user 消息，避免语音
  或接力插进来把「最后一条 user」换成另一条，导致 `done` 时的卡片锚点/附件 id 归错。
- 现有 `isUploadingAttachments` 不再表示「后台选图上传」：选图后台上传不禁用加图按钮，只有准备/
  发送阶段（`isTurnActive`）才拦队列与重复发送。

#### 4.4.4 PiP、切 tab、窗口

- 解析 Task、上传 Task、`ActiveTurn`、乐观消息全部在 `ChatViewModel`；`ChatView` 的
  `onDisappear` 只处理语音，不取消发送。
- PiP 是同一 VM 的第二个 `ChatView`：进/出/收起/拖动/缩放都只重建视图，消息和图片缓存来自 VM +
  共享 `AttachmentImageLoader`。
- PiP 继续跟随 `currentTab`：切 tab 后 PiP 显示新会话，旧 tab 的发送在后台继续；完成拿到真实
  会话 id 后，`handleConversationCreated` 按 VM 找到自己的 tab，进入会话列表。
- 关窗驻留：tab / VM 由 `ChatTabManager` 和语音桥强持有，理论上发送可继续；ContentView 重建后
  tab 是否保留需要真机验证。**不做** ⌘Q 的 outbox 持久化，明确列为已知限制。

#### 4.4.5 401 与本地字节

- 上传或 SSE 401 时，先 `preserveUnsentOnAuthFailure` 保存本轮文字 + 已解析的 image id；
  `ContentView.captureUnsentBeforeLogout` 也需要能看到 `ActiveTurn`（新增一个 VM 快照入口）。
- `ContentView.restoreUnsentDraftIfAny` 从 image id 回填草稿时，构造 `DraftAttachment` 要带上
  `imageId`，避免恢复后把已经上传过的图再传一遍。
- 未上传完的图片字节不能进 `UnsentDraftStore`（它只存 image id）；登录回来后最多保住文字和
  已传完的图。这是已知限制，不在本期扩存储格式。

#### 4.4.6 旧/失效 image id

触发场景：

- 用户在图片库删掉了选图即传的图；
- orphan 3 天清理把从未引用的图删了；
- 服务端换库/迁移导致记录缺失。

`resolveAttachments` 对任一缺失 id 返回 400「附件不存在」，整轮失败。客户端处理：

1. `SSEClient` 现在丢弃非 2xx 响应体（`SSEClient.swift` 的 `didReceive data` 分支只保留状态码）；
   改为缓存有限大小的响应体，并把解析出的 `err_msg` 放进 `NSError.userInfo`。
2. `ChatViewModel` 收到 `status == 400 && errMsg == "附件不存在"` 且本轮 `staleRetryUsed == false`：
   - 保留本地用户气泡；
   - 移除 assistant 占位、结束当前 SSE 状态，回到准备态；
   - 用 `ActiveTurn` 里的本地 bytes 重新上传全部附件（服务端 SHA 去重会让仍存在的图返回原 id，
     被删的图会新建记录）；
   - 原地 patch 消息 id，重新启动 SSE 一次。
3. 第二次仍失败 / 无本地 bytes / 错误不是「附件不存在」：走现有失败路径。还原草稿或排队时把
   这些附件的 id **清空**，下次发送重新上传，避免反复拿旧 id 撞 400。

#### 4.4.7 图片缓存与 UI

- 选图期不 seed；乐观气泡出现时 seed 临时 id；patch 后 seed 真实 id、`forget` 临时 id。
- 草稿托盘：`uploadState` 显示上传中/失败角标；「加图」按钮不因后台上传被禁用。
- 消息气泡：`preparingMessageID` 对应的消息显示轻量「发送中」；SSE 启动后消失。assistant 占位
  等 SSE 真正启动再出现，不提前假装思考。
- 准备期不显示「停止」按钮；发送按钮可把下一条排入队列。取消能力不在 v1（准备期通常很短）。

#### 4.4.8 客户端落点

- `Shared/Services/AttachmentImageLoader.swift`：`DraftAttachment` 字段、上传状态。
- `Shared/ViewModels/ChatViewModel.swift`：三态轮次、ActiveTurn、上传调度、发送拆分、闸门、
  generation、旧 id 重试。
- `Shared/Views/ChatView.swift`：`appendPickedItems` 启动上传、托盘状态、准备期 UI 禁用。
- `Shared/Views/AttachmentViews.swift`：托盘上传角标、气泡临时 id 展示（尽量不改结构）。
- `Shared/ViewModels/ChatTabManager.swift`：`isBlank`、空 tab/淘汰/回调绑定。
- `Shared/Views/MessageListView.swift`：准备期分享闸、发送中指示。
- `Shared/Services/SSEClient.swift`：非 2xx 响应体。
- `Shared/Views/ContentView.swift` / `UnsentDraftStore.swift`：401 快照入口；存储格式不变。

---

## 五、服务端设计

### 5.1 `ImageStore.EnsureFileID` 单飞

在 `ImageStore` 增加：

```
ensureMu       sync.Mutex
ensureInflight map[string]*ensureCall
ensureCall     { done chan struct{}; fileID string; err error }
```

`EnsureFileID(ctx, a)`：

1. `a.DeepSeekFileID` 非空 → 直接返回。
2. 加锁；同 id 已有在途调用 → 解锁，等 `done` 或 ctx 取消，返回共享结果。
3. 没有在途 → 登记 call，解锁，执行现有「读本地文件 → Files API 上传 → 回填 DB」。
4. 共享上传使用**独立超时**（如 90s，`context.WithoutCancel` + timeout），避免第一个调用方
   取消（用户关流）把其他等待者一起打掉。
5. 写结果、`close(done)`、从 map 删除；返回。
6. 失败结果共享给所有等待者；日志由现有调用方按图记录，避免层层重复。

效果：`describeAsync`（上传后预热）和 `resolveAttachments`（发送时）对同一张图只会有一次
DeepSeek 上传；后到的直接等结果。

### 5.2 `resolveAttachments` 有界并行

保持现有签名与安全语义（按 id 保序、任一 id 不属于该用户 → 400「附件不存在」），只替换中间的
串行循环：

1. `GetByIDsAndUser` 一次批量取记录。
2. 申请固定并发（建议 `imageFileIDConcurrency = 4`）的 worker 池；每个 id 一个 worker：
   - `EnsureFileID`；成功写回该 id 的结果槽位；
   - 失败按现有语义跳过并记一条日志（不要让整轮失败）。
3. 等全部 worker 结束，按原始 id 顺序拼接 `refs` / `ordered`（只含成功项）。
4. `MarkReferenced` / `SetImageIDs` 继续使用 `ordered`。

最坏情况从 20×1.4s ≈ 28s 降到 ceil(20/4)×1.4 ≈ 7s；识图已预热时 `EnsureFileID` 直接命中，
接近 0。并发 4 与服务端识图 3 并发、DeepSeek Files API 的承受度对齐。

### 5.3 `AttachReplayImages` 有界并行

同样保留「只重放最近 N 轮」「失败跳过」「每条消息内保序」，把逐张 `EnsureFileID` 改为：

- 先收集所有需要挂的 (message index, image id)；
- 用同一个 4 并发 worker 池解析；
- 按每条消息的原始顺序填 `msgs[i].Images`；
- 失败日志保留。

历史图的 file_id 通常已经在，收益主要在换机/导库/首次冷重放。

### 5.4 错误响应

`view.JSONError` 已经返回 `{status, error_code, err_msg}`；服务端不需要为新客户端加接口。
客户端需要解析 `err_msg` 来识别「附件不存在」。如果后续发现文案容易漂移，再加稳定的业务码
（本期不做）。

### 5.5 服务端落点与测试

- `server/internal/service/image_store.go`：单飞字段与 `EnsureFileID`。
- `server/internal/controller/chat.go`：`resolveAttachments` 并行。
- `server/internal/agent/image_refs.go`：`AttachReplayImages` 并行。
- 测试：
  - 单飞：假 uploader + 阻塞门，N 个并发 `EnsureFileID` 同一 id，断言 uploader 只调 1 次、
    所有调用拿到同一 file_id、DB 已回填。
  - 并行保序/失败跳过：用临时 SQLite + 假 uploader，构造多张图（含一张不可读），断言顺序
    与现有语义一致。
  - `go build ./... && go test ./...` 全绿。

---

## 六、兼容性与上线

- **无新接口**：客户端仍用 `POST /api/images/upload` 和 `/api/chat`；服务端改动对旧的发送时上传
  客户端透明（只是更快）。
- **旧客户端 + 新服务端**：串行上传、发送时上传，行为不变；`EnsureFileID` 单飞/并行只会减少等待。
- **新客户端 + 旧服务端**：选图即传和乐观气泡都能工作；旧服务端仍串行解析 file_id（慢），
  旧服务端的 400 错误体同样带 `err_msg`，旧 id 重试仍可用。
- **Web 前端**：不涉及聊天图片上传，不变。
- **iOS**：共享代码需要 `swiftc -typecheck` 通过；不新增 iOS 专属能力。

---

## 七、边界与已知限制

| # | 限制 | 说明 / 兜底 |
|---|---|---|
| 1 | 带宽硬下限 | 选图即传只重叠时间，不减少总字节；选完立刻发时助手仍要等剩余上传。要更快只能更狠压缩/少选图/更大带宽。 |
| 2 | 弃选图留在服务端 | 未发送的图在服务端保留到 orphan 3 天；可能已生成描述、进图片库和图片搜索。删草稿不自动 DELETE（SHA 去重可能删到已发图）。 |
| 3 | 描述成本 | 每次上传都会异步识图（并发 3），弃选也计入成本。本期不延迟描述。 |
| 4 | 草稿图不持久 | `DraftAutosaveStore` 只存文字，`UnsentDraftStore` 只存 image id；tab 淘汰/重启/401 时未上传完的图会丢。 |
| 5 | 服务端解析失败的图 | `EnsureFileID` 失败按现有语义跳过：客户端气泡会显示它，模型没看到；重载后可能消失。本期不加 done 里的 resolved ids。 |
| 6 | 本地 SQLite 并发 | 客户端上传并发 4；本地版 SQLite 未显式 busy_timeout/WAL。若实测出现 `database is locked`，把上传并发降到 2 或给 sqlite 加 busy_timeout。 |
| 7 | 模型图片上限 | 20 张是客户端上限，不代表模型一定收；需要真机压一次上限/成本。 |
| 8 | 供应商 | Files API 上传器只在 DeepSeek 主链路注入；ark/doubao 下图片送不进模型（现状），本功能不改变。 |
| 9 | 关窗/⌘Q | 关窗驻留时 VM/任务可能继续，但 ContentView 重建是否保留 tab 需真机验证；⌘Q 会丢未到服务端的消息。不做 outbox。 |
| 10 | iOS | 只保证可编译，不做专项。 |

---

## 八、验收

### 8.1 服务端

- `go build ./... && go test ./...` 全绿，新增单测覆盖单飞与并行保序/失败跳过。
- 日志：20 张图首次发送不再出现同一 id 的两次 DeepSeek 上传；`resolveAttachments` 耗时显著下降。

### 8.2 客户端

- `xcrun swiftc -typecheck`（macOS，项目真实设置）通过；共享代码 iOS 可编译。
- 真机矩阵：
  1. 新会话选 20 张，先打字再发：气泡立刻出现，助手正常回复。
  2. 新会话选 20 张，选完立刻发：气泡立刻出现；剩余上传完成后助手开始；无重复气泡。
  3. 发送后立刻切 tab / ⌘N / 进 PiP / 收起 / 切回：原消息不丢、不串会话；完成后原 tab 拿到真实会话 id。
  4. 发送中回前台、断网再恢复：不把准备期当空闲刷新掉；上传恢复。
  5. 上传/SSE 401：重新登录后至少能恢复文字 + 已传完的图。
  6. 选完图后去图片库删掉其中一张再发送：400 后自动重传一次并成功，不重复消息。
  7. 准备期点语音 / 接力 / 切智能体 / 切 plan / 切无痕：被禁用或排队，不与这轮交叉。
  8. 旧客户端 + 新服务端、新客户端 + 旧服务端各跑一轮。

### 8.3 观测

- 客户端日志：上传失败、旧 id 重试、阶段转换（idle → preparing → streaming）各一行。
- 服务端日志：单飞等待/命中、并行解析耗时、失败图片 id 前缀。
- 记录「点发送 → 气泡出现」和「点发送 → 首个 token」两个时间，便于回归。

---

## 九、影响面

### 客户端

- `Shared/Services/AttachmentImageLoader.swift`
- `Shared/ViewModels/ChatViewModel.swift`（主要）
- `Shared/Views/ChatView.swift`
- `Shared/Views/AttachmentViews.swift`
- `Shared/ViewModels/ChatTabManager.swift`
- `Shared/Views/MessageListView.swift`
- `Shared/Services/SSEClient.swift`
- `Shared/Views/ContentView.swift` / `Shared/Services/UnsentDraftStore.swift`（只加快照入口）
- `Package.swift` / `Tests/`（若抽出纯逻辑的 id 顺序/阶段辅助，加 SwiftPM 测试；`ChatViewModel` 不在 SwiftPM target）

### 服务端

- `server/internal/service/image_store.go`
- `server/internal/controller/chat.go`
- `server/internal/agent/image_refs.go`
- `server/internal/service/image_store_test.go` 等

### 文档

- 本文。
- `docs/design/multimodal-images.md` 尾部追加后续变更（选图即传 + 乐观发送 + 服务端单飞/并行，
  取代原「YAGNI」结论）。
- 若实现中改变草稿/会话生命周期行为，同步 `docs/design/chat-draft-autosave/design.md`。

---

## 十、风险

| # | 风险 | 验证 | 兜底 |
|---|---|---|---|
| 1 | 乐观气泡与在途加载/刷新打架 | 真机：加载中立刻发送 | generation + `isTurnActive` 双闸 |
| 2 | 空白 tab 首条带图消息被新会话/切 tab 关掉 | 真机：新会话 20 张立刻发后马上切 | `isBlank` + closeBlankTab + 淘汰跳过 |
| 3 | 旧 id 导致整轮 400 | 真机：图片库删图后发送 | 自动重传一次 + 清 id 还原 |
| 4 | 服务端单飞/并行引入竞态或顺序错乱 | 单测 + 真机 20 张顺序 | 保留原顺序数组；失败跳过；可回退串行 |
| 5 | 带宽下首 token 仍慢 | 真机计时 | 接受（物理下限）；后续再考虑更强压缩/更少图 |
| 6 | 描述成本/图片库污染 | 观察成本报表与图片列表 | 接受；后续可评估延迟描述 |
| 7 | 关窗/⌘Q 丢未发消息 | 真机：发送后关窗/退出 | 明确限制；本轮不做 outbox |

---

## 后续变更

- **2026-11-29 · 实施收口**
  - 服务端：`ImageStore.EnsureFileID` 按图片 id 单飞（独立 90s 超时，不跟随首个调用方取消）；`resolveAttachments` 与 `AttachReplayImages` 改为 `ImageFileIDConcurrency = 4` 有界并行，保序、失败跳过；新增单飞/并行/保序单测。
  - 客户端：选图即传（`ImageUploadLimiter` 并发 4）、乐观 user 气泡（临时 id + 本地图缓存）、id 齐后原地 patch 并启动 SSE；`isTurnActive` 覆盖 tab 空态/淘汰/加载 generation/分享/语音/接力/模式与无痕开关；`SSEClient` 保留非 2xx 响应体，400「附件不存在」用本地字节重传一次。
  - 旧 `isUploadingAttachments` 删除（选图后台上传不再拦加图；忙碌判定统一为 `isTurnActive`）。
  - 影响文件：`server/internal/service/image_store.go`、`server/internal/controller/chat.go`、`server/internal/agent/image_refs.go` 及三个单测；`client/xHelper/xHelper/Shared/Services/{AttachmentImageLoader,ImageUploadLimiter,SSEClient}.swift`、`Shared/ViewModels/{ChatViewModel,ChatTabManager}.swift`、`Shared/Views/{ChatView,AttachmentViews,MessageListView,ContentView}.swift`、`client/xHelper/Package.swift` + `Tests/ImageUploadCoreTests/`。
  - 未做（仍按 §二 非目标）：iOS 专项、关窗/⌘Q outbox、公开图片链接、PiP 钉会话、图片描述延迟、done 回传 resolved ids。
