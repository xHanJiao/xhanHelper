# 聊天卡片接入账单与记忆（chat-card-bills-memory）

> 状态：已实现（2026-12-09）。
>
> 估算（开工）：7 面 / 2 缝（1 条需先建探针）/ 1–2 次真机往返 / 3 个待拍决定 · ~4–8h
>
> 估算（定稿）：7 面 / 2 缝（1 条需先建探针）/ 1–2 次真机往返 / 0 个待拍决定 · ~5–7h

## 一、要解决什么

聊天卡片目前只有三类（文档 / 灵阅 HTML / 生成图片）。账单与记忆由 agent 写入后只在工具 pill 里留一句「已完成」，用户想回看还得自己开右栏翻。本需求把这两类记录接进同一套分栏卡：

- 外观严格复用 `ChatRefCard`（左栏 `sidebar_*` 插画 + 右栏 title/正文），不新造卡片语言。
- 点账单卡 → 右栏账单列表；点记忆卡 → 右栏记忆列表 + 该条 `MemoryDetailOverlay`（等同列表里点开这一条）。

用户已拍板（2026-12-09）：仅 macOS；只对写操作出卡；账单标题用「一级/二级」。

## 二、最终口径

### 2.1 出卡范围

| 工具 | 出卡 | 不出卡 |
|---|---|---|
| `bookkeeping` | `create_bill`、`update_bill` 成功 | `query_bills`、`batch_update_bills`、`cancel_bill`、统计/选项 |
| `record_memory` | `action = add`、`update` 成功 | `action = confirm`、`none`、`delete` |

- 与文档卡同口径：卡是「agent 操作过的记录」的入口，不是查询结果集合。
- 同一 id 在一轮内被多次写：沿用 `ChatCardDedupe.lastOwner`，只显示最新那张；旧卡不渲染。

### 2.2 卡片内容

| | 账单卡 | 记忆卡 |
|---|---|---|
| 左栏 | `sidebar_bills` | `sidebar_memory` |
| title | `category1/category2`（缺一级只显示二级，反之亦然；都空「未分类」） | 最终 `topic`（空则「记忆」） |
| 正文 | `项目 · ¥金额` | `memory_value` |
| 尺寸/圆角/chevron | 与文档卡共用 `ChatRefCard` + `ArtifactCardMetrics` | 同左 |

- 金额按原值显示：最多两位小数、去掉尾随 `.00`、千分位；不复用首页卡的整数舍入（`SidebarHomeFormat.money` 会把 ¥28.50 显示成 ¥29）。
- 正文字数交给 `ChatCardText` 的 `lineLimit`（统一 2 行），producer 不按字数硬截。

### 2.3 点击行为

- 账单卡：`RightSidebarManager.openPanel(.bills)`，展示账单列表面板；不自动筛选、不定位某一行（保留用户已有筛选）。
- 记忆卡：
  1. 用 `POST /api/memories/batch` 按 id 拉最新记录（`APIClient.batchGetMemories` 已存在）。
  2. 写 `MemoryViewModel.pendingOpenMemory`，再 `openPanel(.memories)`。
  3. `MemoryListView` 消费 pending：清空 pending、切回列表模式（`showCloudMode = false`）、设置本地 `selectedMemory`，弹出现有 `MemoryDetailOverlay`。
  4. 查不到（已被合并/删除）→ Toast「这条记忆已被合并或删除」，不开面板。
  - 用 pending 一次性事件而不是把 `selectedMemory` 放进 VM：切走 tab 再回来不会自动重弹详情。

### 2.4 数据来源

账单：`tool_result.data` 就是完整 `model.Bill` JSON（`id/item/amount/category1/category2/...`），客户端直接解析。

记忆：`record_memory` 现在只返回 `{action, id, summary}`，而最终 topic 会被 `nameTopic` / `reuseTopic` 改写，update 的入参 topic 也未必是目标记忆的 topic。因此 `RecordInline` 写成功后按 id 回查一次记忆，返回追加：

```json
{"action":"add","id":"...","summary":"...","topic":"旅行","memory_value":"计划十月去杭州"}
```

- 回查失败只 `log.Printf` 并返回原字段（`topic`/`memory_value` 省略），不影响写入结果，不让主 LLM 误以为没记住。
- 客户端兼容旧服务端：`topic` 缺失退回入参 topic，`memory_value` 缺失退回入参 summary；两者都空则不出卡。

## 三、实现要点

- `LocalArtifact` 新增 `.bill(BillRef)` / `.memory(MemoryRef)`；`LocalToolResultType` 加 `bill` / `memory`；两者 `isCardArtifact = true`，沿用 `local_tool_result` 消息与本地落盘。
- 新增纯逻辑 producer（放 `LocalArtifacts/`，自动进 SwiftPM `LocalArtifactsCore`）：
  - `BillArtifactProducer.ref(function:args:data:)`：只认 create/update，data 优先、args 兜底，无 id 返回 nil。
  - `MemoryArtifactProducer.ref(action:args:data:)`：只认 add/update，data 优先、args 兜底，无 id 或无正文返回 nil。
- `MessageListView.ChatCard` 加 `.bill` / `.memory`，补 `id` / `cards(from:)` / `lastCardOwner` / 卡片渲染 / `localArtifactView`；macOS 卡片槽自动收进本轮。
- 导航：`ChatViewModel` 加 `onOpenBills` / `onOpenMemory` 可选回调，`ChatTabManager` 两处建 VM 时接到新增的 `SidebarEntryCoordinator`；`SidebarEntryCoordinator` 由 `ContentView.onAppear` 注入 rightSidebar / memoryVM / baseURL / token。
- 卡片点击仅在 macOS 渲染；iOS 不显示这两类卡（与文档卡一致）。

## 四、UI 样例

原生 SwiftUI 不做 HTML 预览。样例就是真视图：

- `BillRefCard.swift` / `MemoryRefCard.swift` 各带 `#Preview("单张")`（2026-12-09 起单张与条内同尺寸，不再分两套预览）。
- `client/xHelper/scripts/snapshot-cardstrip.swift` 增加账单卡与记忆卡假数据，`snapshot-cardstrip.sh` 编译后出浅/深两套 PNG；截图只信布局与 token，材质观感以真机为准。

## 五、验收

- `make ci` 绿；`swift test` 绿；macOS / iOS `swiftc -typecheck` 通过。
- `snapshot-cardstrip.sh` 渲出账单卡、记忆卡与混合卡片条，形态与文档卡一致。
- 真机：让 agent 记一笔账、记一条记忆 → 本轮出现两张卡；点账单开账单列表，点记忆开记忆面板并弹该条详情；刷新会话卡片仍在。
- 旧服务端（无 `topic`/`memory_value`）仍能出记忆卡（入参兜底）。
- 记忆被删/合并后点旧卡 → Toast，不打开空详情。

## 六、不做

- 不做 Web / iOS 卡片（Web 无左栏插画且路由体系不同；iOS 无记忆页）。
- 不把卡片写进服务端消息字段（沿用本地产物，跨设备不同步）。
- 不做查询结果逐条出卡、不做账单卡定位/筛选。
- 不改现有三类卡片的插画语言与卡片槽规则；卡片尺寸另行统一成 240×96（见 §八）。

## 七、影响文件

服务端：

- `server/internal/agent/record_loop.go`（RecordInline 回查补 `topic`/`memory_value`）
- `server/internal/agent/record_loop_decide_test.go`（新增/更新返回字段、delete/confirm 不出、回查失败降级）

客户端：

- `client/xHelper/xHelper/Shared/LocalArtifacts/BillRef.swift`、`MemoryRef.swift`（新）
- `client/xHelper/xHelper/Shared/LocalArtifacts/LocalArtifact.swift`
- `client/xHelper/xHelper/Shared/Models/LocalToolResultData.swift`
- `client/xHelper/xHelper/Shared/Views/BillRefCard.swift`、`MemoryRefCard.swift`（新）
- `client/xHelper/xHelper/Shared/Views/MessageListView.swift`
- `client/xHelper/xHelper/Shared/ViewModels/ChatViewModel.swift`
- `client/xHelper/xHelper/Shared/ViewModels/ChatTabManager.swift`
- `client/xHelper/xHelper/Shared/Views/ChatView.swift`、`ContentView.swift`
- `client/xHelper/xHelper/Shared/Services/SidebarEntryCoordinator.swift`（新）
- `client/xHelper/xHelper/Shared/ViewModels/MemoryViewModel.swift`、`Views/MemoryListView.swift`
- `client/xHelper/scripts/snapshot-cardstrip.swift` / `.sh`
- `client/xHelper/Package.swift`（若新纯逻辑文件需要单独列 sources；`LocalArtifacts/` 目录已整体纳入则不动）

文档：

- `docs/design/memory-note-rework/design.md` §4.3（返回契约）
- `docs/design/chat-card-split/design.md`（后续变更）

## 八、后续变更

### 2026-12-09 · 实现落地

- `RecordInline` 抽取 `addCardFields` 回查补最终 `topic` / `memory_value`；回查失败/不存在只记日志降级，单元测试钉住 add/update 成功、none/confirm/delete 跳过、回查报错不改动原字段。
- 客户端 producer / 卡片视图 / 卡片槽 / 导航协调器按 §三 落地；金额格式化固定 `en_US_POSIX` 的千分位与小数点，避免系统 Region 影响。
- UI 用例：`tests/test_journeys.py::test_journey_05_bill_and_memory_cards`（`regress`，真实 LLM）覆盖真实写库 → 两张卡 → 点账单开列表 → 点记忆弹详情；已在 worktree 单跑通过（`1 passed, 79 deselected`，14.44s），全量 `--regress` 仍留 release。
- 验证：`make ci`（83.80%）、`make ci-frontend`、`swift test`、macOS/iOS `swiftc -typecheck`、`snapshot-cardstrip.sh` 浅/深、collect-only（80 条）均通过。

### 2026-12-09 · 聊天卡片统一尺寸

- 用户反馈单张卡明显大于同轮多张时的条内卡。口径：不论一轮出几张，聊天卡片统一 240×96（单张不再放大）。
- `ChatRefCard` 收敛成一档尺寸并自己钉死宽高；卡片视图删掉 `width`/`height` 与 `compact` 分支；单张/条内共用同一条渲染路径。
- UI 约束：`tests/test_journeys.py::test_journey_06_card_size_uniform`（`regress`，真实 LLM）分别造「单张一轮」与「同轮两张」，按 AX bounds 断言宽高完全一致。

## AGENTS.md 影响

- 「Tool 系统」：`record_memory` 返回字段新增 `topic`/`memory_value`（行为契约变化，release 统一对账）。
- 「客户端」：新增 `Shared/Services/SidebarEntryCoordinator.swift`（非目录级变化，暂不触发目录树对账）。

### 2026-12-22 · push_card 主动推送账单/记忆卡

- `bookkeeping.push_card` 返回 `{id,category1,category2,item,amount}`，`record_memory.push_card` 返回 `{id,topic,memory_value}`（复用无痕闸口）；客户端 `BillArtifactProducer.ref`、`MemoryArtifactProducer.ref(function:args:data:)` 识别 `push_card` 出卡。详见 `docs/design/push-card/design.md`。
