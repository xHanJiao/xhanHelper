# 记忆质量 · 第一轮（补漏指令 + 收窄门槛 + 主题视野）

> 版本：v1｜日期：2026-10-13｜状态：已实现并真机验收（三个提交：`7fcca28c` / `ab05c824` / `63d86c68`）
>
> 上位：《记忆 / 笔记改造 · 设计文档》（`docs/design/memory-note-rework/design.md`）、
> 《记忆命中计数重定义 + 资源区配额调整》（`docs/design/memory-audit/design.md`）
> 参照：`docs/design/memory-note-rework/record-loop-prompt.md`（决策循环 prompt 契约）、
> `docs/design/memory-note-rework/topic-5char.md`（topic ≤5 字）
> 估算（开工）：7 面 / 2 缝（2 需真机探针）/ 1 次真机往返 / 2 个待拍决定 · ~1–2h
> 估算（定稿）：8 面 / 2 缝（2 需真机探针）/ 1 次真机往返 / 0 个待拍决定 · ~1.5–2h
>
> 备注：开工粗估那行是回填的——本票前半程（数据回收 + 定方向）没有单列粗估，范围与定稿时一致，
> 故按同一批面/缝回填，只把当时未拍的两项记为 2 个待拍决定（「post_chat 是否直接下掉」「循环本身动不动」）。

---

## 一、缘起：一次真实数据回收

记忆系统（`user_memories` 上那套「抽取 + 逐候选决策循环」）2026-09-24 上线后跑了一个月，
本轮拿线上数据做了一次只读回收。数据源：本地 MySQL `xhan_helper_test`
（云端 dump `server/data/mysqldumps/xhan_helper_cloud-20261013-203146.sql`），时间窗 09-24 ~ 10-13。

### 1.1 基座

| 项 | 值 |
|---|---|
| `user_memories` | 1069 = 存量 777（`conversation`）+ 新链路 **292**（`inline` 137 / `post_chat` 155） |
| 评分（`rating`） | 👍 39 / 👎 34 / 未评 996 —— 新链路覆盖 **73/292 = 25%** |
| `notes` | 795 条仍在用（闸门顺带只软删 7 条） |
| 向量 | 新记忆 292/292 都有向量，无脱同步 |

### 1.2 结论一：噪声不是「重复」，是「本不该记」

- 292 条新记忆**内部**相似度 ≥0.80 的只有 **2 对**，≥0.85 = **0**；
- 与 795 条旧笔记**跨域** ≥0.85 = **0**。

去重机制是干净的。问题在**判据/门槛**——很多内容压根不该进库。

### 1.3 结论二：两个入口质量差得很明显

| 入口 | 👍 | 👎 | 好评率 |
|---|---|---|---|
| `inline` | 18 | 7 | **72%** |
| `post_chat` | 21 | 27 | **44%** |

post_chat 更碎（👎 平均 68 字 < 👍 78 字），产量还比 inline 多（10 月 inline 60 / post_chat 110），
**与「查漏补缺」的定位正好相反**。

### 1.4 结论三：产量与满意度是反着的

按 topic 粗分四族（手工归类）：

| 族 | 条数 | 👍 | 👎 | 好评率 |
|---|---|---|---|---|
| 生活 / 背景 | 89 | 18 | 7 | **72%** |
| 项目决策与调研 | 103 | 10 | 8 | 56% |
| 工作过程与交付 | 57 | 8 | 12 | **40%** |
| 记账流水 | 28 | 3 | 7 | **30%** |

**55% 的产量压在项目工作流上，而那正是满意度最低的两族。**

再按入口拆开（`条数 / 好评率`），指向三个不同的病因：

| 族 | inline | post_chat |
|---|---|---|
| 生活/其它 | 48 / 86% | 56 / 55% |
| 工作过程 | 23 / **80%** | 34 / **27%** |
| 记账流水 | 7 / 50% | **21 / 25%** |
| 项目决策 | **59 / 25%** | 44 / 64% |

1. **post_chat 在每一族都更松**（同一个「工作过程」族：inline 80% / post_chat 27%）——差的是**门**，不是内容；
2. **记账流水是 post_chat 的主责**（21 : 7），且规则**已经写了**（`MemoryDefinition` 末句、准则 4 都写了"逐日流水/台账不记，走 document"）——是**说了没做到**；
3. **inline 自己的坑是"项目决策"族**（59 条 / 25%）：主 LLM 在开发类对话里高频触发，把每次技术讨论都当成"决定/结论"（`技术调研` 27、`技术决策` 21、`AI开发` 17、`系统设计` 10）。

### 1.5 结论四：召回 ≠ 有用

| 评分 | 被召回（`confirm_count` ≥1） | 从未召回 |
|---|---|---|
| 👍 | 12 | 27 |
| 👎 | 10 | **24** |

召回率两条一样（31% / 29%），且 👎 里 71% 从未被召回——**记了也没人看**，白花抽取与决策的算力。

### 1.6 结论五：碎片化来自视野盲区 + 判据边界没划

`旅行计划` 一个 topic **32 条**，全是同一趟日本行程的逐次微调；`活动埋点系统` 每个 6.x 节一条。
这些记录向量各不相同（所以去重抓不到），但**本质是一件事的连续版本**。

两个成因（注意：行程微调**不是「观点」**，所以不能归因到「观点/看法变了 → 新增」那条判据——那一句
是同一个循环里另一条规则，本轮的 §3.1 顺手给两者补了分界）：

1. **视野盲区**：循环只看语义 top_k 近邻，看不到「这个 topic 已经挂了多少条」；
2. **判据边界没划**：指令里「多了一件无关的新事 → `save_memory`」与「同一件事变了 → `update_memory`」
   之间的界，全交给模型自己划——它把每次行程微调都当成「新事」。

---

## 二、关键发现：决策循环的指令从未进代码

`record-loop-prompt.md` §2 有一大段完整指令（**动作定义 / 「同一件事」的判据 / delete 是最后手段 / 旧笔记清理 / 输出契约**）。
逐层核对后确认：**它只存在于那份 md 里，代码里没有。**

| 检查 | 结果 |
|---|---|
| `rg recordLoopInstruction`（全仓库） | 无 |
| `git log -S recordLoopInstruction` | 只有 `bb28ffd6`，该提交只改了 docs + `extractor.go` + `memory_definition.go` + `static.go`，**没碰 `record_loop*`** |
| `MiniReAct.Run(ctx, userMessage)` | `msgs = initialMessages + {user: userMessage}`，而决策循环 `InitialMessages` 为空 |
| `RecordDecisionLoop.Decide` 实际发出的 prompt | **system 只有 3 句**（"你是记忆库的写入决策助手" + `MemoryDefinition` + "你的输入是一条候选记忆…"），**user 只有 `<candidate>` + `<neighbors>`**；指令实际靠工具描述那几行（"新开一条记忆"/"覆盖近邻中某条讲同一件事的记忆"） |

**后果**：循环从来不知道"什么算同一件事"、不知道"什么都不调是合法终局"、不知道"delete 是最后手段"——
它的动作集 `save / update / delete / NONE` 里，**结构上只有"写"这一条路**。
这与 §1.2「噪声不是重复、是本不该记」完全对上：**该拦的地方（要不要记）它没有判据，它能判的地方（是否重复）判得很准。**

> 这条是**实现漏掉定稿**，不是设计缺陷——所以本票第一刀不是调策略，是**把漏做的补上**。
> （同一批发现的文档漂移：`design.md` §6 与 `record-loop-prompt.md` §3.2 仍写 topic「≤20 字」，代码早已是 5 字，
> 见 `topic-5char.md`。本票顺带对齐。）

---

## 三、本票要做的（五处改动，全部是 prompt 与视野，不动循环骨架）

### 3.1 A · 补齐决策循环指令（本票最重要）

- 新增 `recordLoopInstruction`（`agent/record_loop_types.go`），正文来自 `record-loop-prompt.md` §2，
  按当前实现校正两处：**topic 上限 20 → 5 字**（`memoryTopicMaxLen = 5`）；去掉未实现的措辞。
- **并入 system prompt**（`recordLoopSystemPrompt`）而不是拼进 user 消息：它是稳定常量，构成可命中的缓存前缀；
  变化部分（`<candidate>` / `<neighbors>` / `<topic_records>`）才进 user 消息。
- 必须进去的四节：**动作定义**（含"什么都不调"= 合法且常见的终局）、**判据**（同一件事 = 同一主体 ＋ 同一件事本身）、
  **update 优先于新增**、**delete 是最后手段**。

### 3.2 B · `MemoryDefinition` 加负清单

`agent/promptbuilder/memory_definition.go` 是「记忆是什么」的全链路唯一定义（抽取段 + 决策段共用，主循环不用）。
末句原先只有"逐日流水"一条，扩成负清单：

```
以下不属于记忆：
- 逐日流水（睡眠打卡、体重、饮酒、运动、时间日志等按天读数）——属于文档台账。
- 单笔账目的录入与归类细节（某个小票怎么拆、某件商品归哪个二级分类）——属于账单数据本身。
- 只对本次任务成立的过程性内容：本轮产出形式、推进顺序、本轮临时口径、讨论中的中间结论。
- 已经写进文档/方案/代码的内容——文档才是它的家，记忆不重复承载。

判据一句话：这件事过一个月再看，还对了解用户本人有用吗？说不出用途的，不记。
```

命中 §1.4 的三类噪声（记账 28、工作过程 57、项目决策里的过程细节）。

### 3.3 C · 两个触发门同步收窄

- `agent/promptbuilder/static.go` 准则 4：加"长期"限定 + 排除"本轮任务怎么推进 / 已进文档的"。
  受 `builder_test.go` 的结构断言约束：**列表项内不能出现空行**，且必须保留 `record_memory` / `不留旧数据` / `内部动作`。
- `tool/record_memory.go` 的 `Description` / `Catalog.ShortDesc` / `Functions[0].Description`：同一套措辞
  （主 LLM 看到的口径与决策段必须一致）。

### 3.4 D · 抽取段改「查漏」

`agent/extractor.go` 的 `buildMemoryInstructionXML`：

- task 措辞从"提取值得长期留存的记忆，最多 N 条" → **"找出尚未被记录、且将来还会用到的长期信息；这是查漏不是整理纪要；宁可少提不要凑数"**；
- 每条候选加 `reason`（为什么它一个月后还有用）；
- **硬门禁：`reason` 空的候选直接丢弃**（说不出用途的候选正是要消掉的那一批），丢弃数记日志。

`memory_max_per_session`（默认 **2**，2026-10-31 由 5 下调；见文末第四轮）与「最多 N 条」措辞保留，既有单测 `TestExtractCandidates_MultiAndTruncate` 依赖它（显式传 3，不受默认值影响）。

> **不做**（本轮明确不喂）：把"本会话 `inline` 已写过的记忆"主动喂给抽取段。理由：决策循环的预检索
> 本就能把 inline 写过的捞成近邻，重复不至于漏；先只改门槛，跑两天看数据再决定要不要加。

### 3.5 E · 视野：把「同 topic 已有记录」并入输入

- `agent/record_loop.go`：在 `cand.Topic = d.nameTopic(...)` **之后**（topic 定稿在预检索之后，顺序不能挪）
  取 `MemRepo.ListByUser(ctx, userID, "", "", cand.Topic, N, 0)`——**该方法已存在，不新增 repo 方法**；
  过滤掉已在语义近邻里的 id，并入 `state.idSet` / `state.idType`（否则模型的 update/delete 打不到它们。
  注意：同 topic 记录**不混进 `<neighbors>`**，只进独立的 `<topic_records>` 块，模型能分清两批来源）。
- `agent/record_loop_render.go`：新增并列块 `<topic_records count="N">`，前 N 条（`RecordLoopConfig.TopicNeighborLimit`，默认 8、不进 yaml）。
- **`count` 是关键**：让模型看见"这个主题我已经有 32 条了"——治碎片化最便宜的一刀。
- 取数失败**不阻断决策**：退化成只有语义近邻，记日志（可降级，不静默；单测 `TestSameTopicRecords_DegradesOnRepoError`）。

---

## 四、影响面

- **主链路**：`record_memory`（inline）同步多一次按 topic 的 DB 查询（2 条 SQL，走已有联合索引 `(user_id, topic)`）；
  每次记记忆的 prompt 变长（指令并入 system，稳定前缀，缓存友好）。
- **后台**：post_chat 抽取与决策各变长；`reason` 门禁会**降低** post_chat 产量（这是目的）。
- **不动的**：所有工具 schema 形状、落库字段、向量逻辑、API、客户端、`confirm_count` 口径、资源区配额。
- **无 DB 变更、无迁移、无新配置项**（`TopicNeighborLimit` 只给代码默认值 8，不进 yaml）。

---

## 五、验证

1. `cd server && go build ./... && go test ./...` 全绿；新增/更新单测：
   - `renderCandidateInput` 的 `<topic_records>`（良构、count、空块）；
   - 抽取段 `reason` 门禁（空 reason 丢弃、非空保留、截断仍生效）；
   - `recordLoopSystemPrompt` 含关键节（动作 / 判据 / delete 是最后手段）；
   - `sameTopicRecords`（正常路径 / 空 topic 不查 / **repo 报错降级不阻断**）；
   - `TestRecordLoopInstructionMirrorsDoc`：指令的**文档镜像必须逐字等于代码**——
     这个 bug 的成因就是文档与代码分家，所以用单测把这条一致性钉死。
2. **真机一轮**：跑一次聊天，日志确认 `[record_loop]` 正常、`<topic_records>` 有内容；
   然后**跑两天观察**，回来看（只读，不改码）：
   - 三族产量（基线：记账 28 / 工作过程 57 / 项目决策 103）；
   - `旅行计划` 是否还在涨（基线 32）；
   - 决策循环 `action` 分布（`add` 占比应下降、`none`/`update` 上升）；
   - **用户的新评分**（唯一真信号）。
3. 分支 `feat/memory-quality`。

---

## 六、明确不做（本轮）

- **给循环加"不值得记"出口**（显式 `skip(reason)` 工具）：现在只有"写"这一条路。先看补完指令 + 收窄门槛后还剩多少噪声，再决定要不要动循环骨架。
- **候选 × 源对话的幻觉核对**：抽取段说什么就记什么，目前全链路没有核对（`户外活动` 那条"又叉→又又"的更正即此类）。另起一票。
- **post_chat 决策异步化**：inline 每次记记忆同步多花 2~4 秒循环时间；若体感变差再转 `DelayedTask`。
- **下掉 post_chat**：数据不支持（10 月 110 vs inline 60，砍掉即腰斩捕获量）；本票走"换门"（§3.4）。
- **把评分喂回检索排序/淘汰**：`rating` 仍只存不用。
- **修 `post_chat/memory_extract` 的成本打标串口径**（**真 bug，建议单开票**）：这个 sub_category 实际混了
  抽取 / topic 命名 / 决策循环三段（原因见附录），导致成本看板上"记忆管线花了多少"永远算不准、
  且与 inline 侧不可比（inline 的决策循环标在 `tool/record_memory`）。本票只记录，不动口径——
  改它会牵动历史数据的可比性，要单独决定。

---

## 七、风险与回滚

- **全部改动都是文本与注入内容**：回滚 = `git revert`，无 DB 影响。
- **风险 1（缝，只能真跑）**：改完 prompt 的真实效果无法离线预判——只能靠两天后的评分验证。
- **风险 2**：`<topic_records>` 让模型看见同主题历史后，可能**变得爱删/爱 update**（update 会覆盖 summary）。
  缓解：指令里 `delete` 仍是最后手段；观察统一到两天后的回收里看。
- **风险 3**：`reason` 硬门禁可能误杀（模型偶尔漏填字段）→ post_chat 这条链路**悄悄停产**。
  实测评估：7 天 IO 审计里抽取段的 schema **形状漂移 0 次**（146 个候选键只有 `summary`+`facts`、
  可选字段都 146/146 填满），所以概率低；但门禁是全链路唯一"失败即降级、不报错"的地方，故加了
  **全丢告警**（`len(result.Memories) > 0 && len(cands) == 0` → 打 WARN，正是漂移的指纹）。
  另：抽取段历史上出现过一次"整轮落空"（HTML 实体转义，见附录），说明这条链路确实有先例。
- **已知敞口（本票不解决）**：改完仍是"没人读过代码"的状态，靠上面的单测 + 两天数据兜底。

---

## 附：读数口径与坑（存档）

- **评分是自选样本**：覆盖 25%，若只看已评会有偏；但四族覆盖率接近（34%~36%），族间对比可用。
- **`confirm_count` 有历史脏值**：口径 B 上线时只清了本地 prod、**未清云端**，云端该列可能混着旧语义
  （检索侧 +1；有一条 inline 记到 25）。「召回率」只能当量级看，不能当准数。
- **`created_at` 时区混存**：旧 MySQL 行 `+00:00`、本地 SQLite 行 `+08:00`，按天聚合边界最多差 8 小时。
- **`llm_cost_details` / `llm_call_ios` 推量级（口径已修正）**：
  - **`post_chat/memory_extract` 这个 sub_category 混了三段调用**——抽取段 + topic 命名 + 决策循环。
    因为 `agent/memory_worker.go` 设了这个场景，而 `topic_namer.go` / `mini_react.go` **不设场景、直接继承**；
    inline 侧相反，是分开的（`record_loop.go` 的 `RecordInline` 显式标 `tool/record_memory`）。
    **所以「memory_extract 2210 次」不是抽取次数，分母用错了**（见 §6 挂账）。
  - 实测（7 天 IO 审计样本，`llm_call_ios` 按输入分型）：抽取 58 / topic 命名 151 / 决策循环 522。
    抽取里 `extracted:true` 47、`false` 10；共 146 个候选；**决策循环 ≈ 3.6 轮/候选**、**topic 命名 ≈ 1.0/候选**。
  - **抽取段 schema 遵从度**（146 个候选）：出现过的键只有 `summary` + `facts`，146/146 两键齐全，
    **形状漂移 0 次**；57/58 条响应可解析。唯一的失败是 1 条响应**整体被 HTML 实体转义**（`"` → `&#34;`，
    2026-10-07）——那是既有的、挂在解析阶段的故障，与 §3.4 的 `reason` 门禁无关。
- 本轮的族划分是**按 topic 关键词手工归类**，粒度粗；「该不该记」的判定来自用户的 73 条评分，不是标注集。

---

## 后续变更

- **2026-10-13（真机验收后补两处口子）**：
  1. **抽取段 `extracted:false` 补日志**（`agent/extractor.go`）。原先这条路径在日志行之前就 `return`，
     导致「模型判定无可记」与「抽取压根没跑」在日志里长得一样——验收时只能去翻 `llm_call_ios` 才敢确认。
  2. **孤儿概念行自愈 + 日志文案改正**（`agent/concept_embedder.go`、`agent/record_loop_persist.go`）。
     真机跑一晚发现 `embed existing topic "房产投资" error: <nil> (skip)` 触发 6 次——`GetOrEmbed`
     在「概念行在、向量行不在」时返回 `(nil, nil)` 且**不自愈**，那条 topic 永久失效，日志还把 nil 打成 `<nil>`。
     详见 `docs/bugs/037-orphan-concept-vector-never-healed.md`。
- **真机验收结论（2026-10-13 晚，`make dev`）**：七组测试全部符合预期——
  负清单三条（记账流水 / 本轮任务过程 / 纯闲聊）记忆产量均为 0；同一事实改期两次都走 `update`，
  `旅行计划` 未长碎片；post_chat 抽 3 条候选全部判无操作（`none`/`confirm`/`none`），**产量 0**，
  正是「查漏补缺」的定位。两点与预期不同/未覆盖，记录如下：
  - **「观点改口」被判成 `update`**（模型把优先级排序归为「决定的最新状态」）。规则可辩，若要"每次改主意留痕"需再收紧。
  - **`<topic_records count="0">`（全新主题）未验到**——当晚所有决策看到的 count 都是 6~15。
- **2026-10-13（第三轮 review 收口）**：① 决策循环指令里 `<topic_records>` 的 count 口径改正——
  它只数记忆（`sameTopicRecords` 走 `MemRepo`），原先 prompt 写「这个主题下的**总条数**」会把
  「主题下压着 N 条旧笔记、0 条新记忆」误报成 count=0，正在治的碎片化信号被抹平；改为明说「记忆条数」。
  ② 孤儿自愈的**空向量缺口**补上（`embedAndSave` / `ensureEmbedded` 都拦 `len(vec)==0`）：
  `Embedder.Embed` 在 API 无向量时返回 `([]，nil)` 不报错，写回 `"[]"` 会让自愈退化成每次重嵌。
  详见 `docs/bugs/037`。③ 三处过期注释/状态行改齐。
- **2026-10-16（第二轮回收：真机跑 3 天后的只读验收）**：窗口 10-13 22:17 → 10-16 08:13（2.8 天），
  数据源 MySQL `xhan_helper_test`（云端 dump 副本），**只读**。结论——**改动只治住了 inline**：

  | 指标 | 改动前（09-24→10-13，19.5 天） | 改动后（2.8 天） |
  |---|---|---|
  | inline 产量 | 7.0 条/天 | **3.6 条/天**（腰斩） |
  | post_chat 产量 | 8.1 条/天 | 9.1 条/天（没动） |
  | inline 好评率 | 18👍/8👎 = 69% | 10👍/0👎 = **100%** |
  | post_chat 好评率 | 25👍/28👎 = 47% | 9👍/7👎 = 56%（n=16，不显著） |

  - **挂账项闭合**：`dropped: 0 no-reason`（reason 门禁零误伤，13 次抽取）；`[embed] dim=0` 0 次；
    孤儿自愈 11 次（一次性）；`[memory] WARN` 0 条。上一轮挂的 **`count="0"`（全新主题）已验到**——
    4 次调用全部是同一候选「日语学习」，正常新增一条、未诱发乱造。
  - **post_chat 的 👎 画像**：会话过程 / 行程细节 / 助手自己的事（「cut-e 测评后情绪不好」、
    「浏览器 tab 接管」、「Visa 卡已确认」、「行李药品」、「摄影器材」）。负清单挡不住这一类。
  - **碎片化未治好**：同一家酒店 `Rio Grande Nishi-Shinjuku` 成了 **3 条记忆**（10-14、10-16 各 `add` 一条）；
    `旅行计划` 仍是最大单元（52 条，31 条 post_chat），本周强度反升到 ~5 条/天。
  - **新发现（挂号，未修）**：`sameTopicRecords` 查 `topic = ?` **不带 source 过滤**，所以
    `<topic_records count="N">` 是「该主题全部记忆，**含 777 条存量**」。`职业规划` 现 75 条里
    61 条是旧管线产的，模型看到的却是 `count="74"`——这个为「治碎片化」设计的信号，
    数字主要来自已被放弃的旧管线。当前没观察到由此产生的「该记没记」，先不修。
- **2026-10-16（另开一票：facts 语义）**：第二轮回收同时确认 `user_memories.facts` 装的是
  **LLM 自己的措辞**（按设计就是「支持细节」），且会编（可证伪实例：`34k 是心理锚`、
  `行李和落脚点由 CJ 计划…看房签约`），又因 `mergeFacts` 只做精确字符串去重且只增不减而单调膨胀
  （inline「职业规划」一条挂了 54 条 facts、新旧矛盾并列）。**该问题与本票的「写不写」是两条正交的轴**，
  另开一票：`docs/design/memory-facts-verbatim/design.md`（facts 改用户原话逐字摘录 + 硬校验 +
  update 改覆盖 + 单条上限 200 + 抽取段温度 0）。
- **2026-10-26（第三轮回收：7 天后 · A 档）**：窗口 `2026-10-19 11:02` → `2026-10-26 17:08`（7 天，北京时）。
  **新代码首次生效于 10-19 11:02**（`llm_call_ios` 里「逐字原文片段」首现），所以这批是新管线数据。

  - **facts 这一层已达标**：42 条新记忆的 `facts[0]` 全部能在源会话 user 消息里**逐字**搜到（42/42），
    facts 为空 0 条。上一轮的逐字化生效。
  - **问题在上一层（写不写 / 写几条）**：post_chat 7 天 35 条，按「一个月后还有用吗」人工判：
    无用 **17 条（49%）**、灰色 7、有用 11（其中 4 条是记账口径，已由文档《赴日旅行记账口径》承载）。
  - **三类根因**：①「助手结论 / 用户提问」被当用户事实（`机票 10-08 已入账、此前补记属重复记账`
    实为助手自己的统计事故；`工行信用卡 Apple Pay 会受无卡锁影响吗` 整条就是一句提问）；
    ② 一次运行炸成 4~5 条碎片（`memory_worker.go` 逐候选 `Decide`，同批不合并）；
    ③ 记忆成了第二本账 / 第二份文档 / 第二个 profile（记账规则散在 4 个 topic，10-24 与 10-25
    的「未还钱」「净欠 924.92」并存矛盾）。
  - **决定（用户拍板）：A 档 —— 先关掉 post_chat，只留 inline 跑一段。**
    `memory_auto_extract: false`（prod + local）；`dev` / `local.dev` 保留 `true` 用于以后验收窄方案。
    策略取舍：与其继续加 prompt 规则，先看「只靠 inline 会不会缺」——缺了再回来做收窄（B 档）。

  **观察期判据（2 周）**：

  | 看什么 | 怎么取 | 判读 |
  |---|---|---|
  | inline 新增 | `user_memories WHERE source='inline'` 按周计 | 若接近 0，说明不依赖记忆 → 可直接下掉 |
  | 「本该记住却没记」 | `messages` 搜「之前说过」「不记得」「你忘了」 | 出现 ≥2 次具体事件 → 回滚为 `true` 并转 B 档 |
  | 检索退化 | `unified_search` 的 memory 命中 | **不作判据**（存量 800+ 条仍是主力，短期看不出增量差异） |

  **A 档观察期到此结束**（上面那套「死配置清单」已失效：`memory_extract_temperature` 与
  `memory_max_per_session` 都随第四轮恢复 post_chat 重新变活；`memory_confirm_threshold` 一直活着）。
- **2026-10-31（第四轮：A 档观察 4 天后回退，恢复 post_chat）**：窗口 `2026-10-28` → `2026-10-31`，
  数据源线上库（只读）。**A 档（只留 inline）判定不成立**：

  | 指标 | 结果 |
  |---|---|
  | 产量 | 4 天 323 条 user 消息 → **7 条**记忆（add 6 / update 1） |
  | 质量 | 其中 1 条记错（社保「12 月起落西安」，半小时后自己 update 更正），被用户 -1 |
  | 漏记 | 「手账偏好手作风、不喜欢报纸印刷风、配图不压暗」被决策循环 `none` 拒掉 |
  | 拒得对 | 喝酒量、睡眠时间线（逐日流水）两条 `none` |

  结论：**inline 既不够量，也会编**（幻觉不只在 post_chat，inline 同样有；原因是主聊天模型会把
  自己查库得到的结论写成用户事实）。

  **决定（用户拍板）：恢复 post_chat，但只喂用户消息。**

  - `memory_worker.go`：`sess.GetAllMessages()` → `sess.GetUserMessages()`。
    assistant 的结论（含工具查库结果）是幻觉主源——「机票 10-08 已入账」「此前补记属重复记账」
    都是助手说的，却被记成用户事实。只喂 user 让这类内容**物理上进不来**，不靠 prompt 约束。
    与画像 / 状态 worker 同口径，复用 `SessionSnapshot.GetUserMessages()`。
  - `memory_max_per_session: 5 → 2`：上次一次会话炸 4~5 条碎片（10-24 10:44 五条、10-25 13:26 四条），
    上限 2 逼模型只挑最该留的。
  - **代价（已知并接受）**：① 用户依赖上文的指代（「就按这个来」）失去上下文，宁可漏记；
    ② 一个会话真有 3 件值得记的事时第三件会丢；③ 产量仍可能偏低（候选更少），第一周每天 0~1 条属正常。
  - **只喂 user 只解决了一半根因**（review 提出，本轮不改代码）：
    ① **用户自己的提问 / 错误自述仍会进**——「工行信用卡 Apple Pay 会受无卡锁影响吗」这类提问，
    在只喂 user 后反而更容易被当成事实（指令说「只依据用户的消息」）；
    ② **纠正来自助手或工具时不进**——用户先说错、助手/工具纠正的情况（本轮社保那条就是），
    错的表述会如实入库；而 `update_memory` 是**覆盖写**，上下文变窄后一旦判错「同一件事」，
    会覆盖掉原本准确的旧记忆。这是「漏记」之外的第二种损失。
  - **首周观察指标**（补在上述代价之后）：`update_memory` 占比；被 -1 的条目里有多少是
    「用户自述后被纠正」的类型。若占比高，再考虑给抽取段配「用户消息 + 一句话上文」而非全量 assistant。

  **本轮明确不做**（用户砍掉，避免过度工程）：
  - 定义收窄（`MemoryDefinition` 的「状态与计划」「外部信息」先留着）
  - 数字锚点校验（summary 数字 ⊆ facts）——细碎，且只喂 user 已挡住主要来源
  - 批内合并（要额外一次 LLM 调用）
- **2026-11-05（第五轮：全环境停掉 post_chat 抽取，只留 inline）**：用户判断 post_chat 记忆没有必要，
  决定 `memory_auto_extract: false` 应用到 **prod / local / dev / local.dev 全部环境**（base 本来就是
  false，此前只有各环境文件覆盖成 true）。存量 **242 条 post_chat 记忆保留不动**（继续可检索、可注入），
  本次只停新增。

  - **对事件系统无机制影响**：`EventWorker` 只等 `MemoryPhaseDone`，而 `MemoryWorker` 关闭时会置位；
    拼装输入 `UserMemoryRepo.ListUpdatedSince` 不按 `source` 过滤，inline 记忆照旧进事件。
    新增链式单测 `TestEventWorker_ProcessesInlineMemoryWhenExtractDisabled` 锁住这条契约。
  - **影响只有产量**：prod 近 4 天（11/1–11/4）新增 inline 11 条 / post_chat 14 条，
    关掉后事件的新增与更新速度约减半；已有事件与已分配记忆不变。
  - **历史对照**：第四轮 A 档（10-28–10-31）只留 inline 的 4 天仅产出 7 条记忆，且漏记「手账偏好手作风」、
    记错社保生效日期，当时因此回退。本轮接受同样的捕获量下降，若两周内聊天出现 ≥2 次
    「之前说过 / 不记得了」，回滚 `memory_auto_extract: true` 并转收窄方案。
- **2026-11-18（第六轮：无痕会话泄漏记忆）**：用户放无痕会话的诉求就是「不落记忆」，但实现只挡住了
  post_chat（`MemoryWorker`），主循环 inline `record_memory` 完全没判断。数据面证据：

  | 项 | 结果 |
  |---|---|
  | 泄漏窗口 | `ephemeral_purge` 24 次中，最近两次 11-16 22:38、11-17 20:22 |
  | 泄漏量 | 两个窗口各留下 3 / 6 条记忆，源消息已被物理销毁（facts 无法回溯） |
  | 敏感项 | 「父亲微信 / 恨他们」「会把别人往坏处想」 |
  | 扩散 | 9 条中 5 条已挂进事件（驾照考取、小安泽来京看病），会随事件注入后续每轮对话 |

  修法（见 `docs/design/ephemeral-conversation.md` §8）：请求层隐藏 `record_memory`，
  执行层 `RecordMemoryTool` 用 `EphemeralChecker` 兜底拒写（fail-closed）。存量 9 条已人工核对后删除
  （连带 embeddings）。`MemoryDefinition`、抽取段、事件拼装均不变。
- **2026-11-18（第七轮：记忆记出处，无痕销毁按出处清理）**：遗留边界——普通会话聊出几条记忆、
  再把会话切成无痕，这些记忆既不会被拒写（写发生在切换前）也无法回溯（`user_memories` 没有 conv 关联），
  销毁后永留并继续注入。修法：
  - 新列 `UserMemory.SourceConvID`（`source_conv_id`，AutoMigrate 加列，无 SQL 迁移），
    决策循环 `Decide(ctx, userID, convID, cand)` → `newMemory` 给新建行记下会话 id；
    `update` 合并到别人的行**不改出处**。
  - `EphemeralDestroyer.BeginDestroy` 拿到 scope（会话 + 子会话）后按 `source_conv_id` 清记忆：
    `ListIDsBySourceConvs` → `EntityPurger.PurgeMany`（清派生）→ `DeleteIDs`（删行）。
    Stage A 失败时 Stage B `RunPurge` 在删会话行前重试一次（会话行删了出处键就没了）。
    只在销毁时清，切换瞬间不清（开关点回来还能反悔）。
  残留：存量行无出处（forward-only）；`action=update` 合并进旧会话的行不会被删；csv/replay 不写出处；
  已挂进事件的记忆，事件 `Summary` 仍会被注入（不重写事件摘要）。
- **2026-12-05（抽取段退役）**：post_chat 记忆抽取（`MemoryWorker` / `MemoryExtractor` / `SubMemoryExtract`）整段删除。全环境自第五轮起已 `memory_auto_extract: false`，行为不变：记忆只由主循环 inline `record_memory` 写入，`EventWorker` 直接消费 `updated_at` 有变化的记忆（不再等 `MemoryPhaseDone`）。相关配置 `memory_auto_extract` / `memory_dupe_threshold` / `memory_max_per_session` / `memory_extract_temperature` 一并删除。`verifyVerbatimFacts` 与 `memory_facts.go` 保留（inline 写入口仍用）。影响文件：`server/internal/agent/memory_worker.go`、`extractor.go`、`appinit/tools.go`、`appinit/agents.go`、`config/config.go`。
