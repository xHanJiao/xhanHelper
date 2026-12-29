# 人物实体（People）— 需求与方案

> 2026-12-27 · 状态：**方案已按 review 修订（待确认实现）**
> 关联：[`docs/design/profile-fact-structure.md`](../profile-fact-structure.md)、[`docs/design/user-profile-v2/design.md`](../user-profile-v2/design.md)、[`docs/design/context-cache-layout/design.md`](../context-cache-layout/design.md)、[`docs/design/memory-facts-verbatim/design.md`](../memory-facts-verbatim/design.md)
> 事故依据：2026-12-27 线上「常勇」bad case（会话 `6a94e7e1-bc66-42bc-8786-bfc519497b8e`）
> 估算（初稿）：约 14 面 / 5 缝（profile 迁移、facts 逐字校验、免 embedding 源接线、当前消息注入渲染、合并确认）/ 1 次真机往返 · ~16–22h

---

## 0. 一句话

给上下文系统补**人物实体层**：像记忆一样在主循环 inline 记录关于某人的碎片信息（主名、别名、关系、原话事实、摘要），聊天时当前用户消息**按名字/别名精确命中**就把精简人物卡注入当前 user 消息上下文；没命中的人名提示模型先查再答，不得再出现「没记过」式断言。

---

## 1. 背景与事故复盘

系统现有两层知识：
- **事件层**（事件 = 记忆聚合，标题 + summary + 聚合记忆，14 天窗口内展开、更老只给标题）：覆盖「发生过什么事」，已经比较好；
- **用户画像**（`user_profile_facts` 白名单字段）：覆盖「用户自己的稳定事实」，人物只在 `重要关系` / `家庭结构` 里有一小部分。

缺的是**人物层**：「这个人是谁、和我什么关系、怎么称呼、有哪些可引用的事实」。

事故复盘（数字）：
- 用户聊到「常勇」，助手回「常勇是 CJ 的弟弟吗？我这边还没记过他」；追问「真的没记吗」后 `event__search(keyword="常勇")` 一次命中；
- 自动召回全没进上下文：自由记忆分 0.451 < 0.5、事件命中分 0.389 < 0.5、事件归属记忆 `EventID != nil` 被普通记忆检索排除；事件上次活跃已出 14 天窗口只显示 `#id 标题`（标题不含「常勇」）；画像当时也没有「常勇」。
- 根因：**人名是罕见词，向量阈值天然召不回** + **模型没检索就下结论**。

调研（Zep/Graphiti、Mem0、Letta、Sara、Yaven 等）的共同点：人物是「规范名 + 别名」的独立对象；事实条目带原话与来源；摘要随新事实更新；用户原话优先、歧义不硬猜；结构化字段只用固定本体，不给 LLM 自由发明属性键。本方案据此取舍。

---

## 2. 目标与非目标

### 目标

1. 建立 `people` + `person_facts`（+ `person_topics`）人物实体数据（别名、关系、分组、可溯源原话事实、人物词条式摘要）；
2. 写入与 `record_memory` 同构：主循环只调 `record_person`，由 agent 层「人物决策循环」（MiniReAct）负责查重、建卡、合并别名、追加/改写事实、重写摘要；
3. 新增 `PersonSource`（`retrieval.ContextSource`）：当前 user 消息按主名/别名规范化精确命中就注入当前 user 消息上下文；歧义注入多候选并提示模型结合上下文判断；命中的卡接入 compaction 集中资源快照（§6.6），压缩后不靠重复提名字也能保留；
4. 提示词：提到上下文无解释的人名先查（`person.search/get` 或 `event.search(keyword=...)`）再回答；未检索不得断言「没记过/不认识」；
- 统一构建工具 `cmd/person-build`：以 profile 为种子人物，逐人 MiniReAct 查 memory / events / 对话补全，支持 `profile-only` 基线与 `enrich` 对比、零遗漏覆盖校验、可回滚（§8）；
6. 核心逻辑单测覆盖 ≥ 90%，`make ci` 绿。

### 非目标（v1 不做）

- 不做通用知识图谱：不做人物之间的关系边、不做图数据库、不做时序边失效；
- 不做自由 KV 属性表；人物属性只走 `facts`（原话）+ 受控 `topic` + `summary`；
- 不做「待审核/`proposed`」状态：建卡即生效，和记忆一样；
- 不做人物卡删除/逐出（无 `delete_person`/`deleted` 状态）：人物卡只增不删，合并走 `merged`；说错的是事实，用 `replace_fact` / `remove_fact` 纠正；
- 不做跨语言名字匹配；不做生日/电话/住址/邮箱等结构化字段、不做通讯录导入、不做提醒/礼物/保持联系；
- **v1 不记录、不注入人与事件的关系**；只保留 `person_facts.event_id` 口子（见 §11）；
- 不做人物向量检索：人物预查与 `PersonSource` 都用**确定性名字/别名/子串匹配**，`people` 不存 embedding、不进 VectorStore；
- 不改检索阈值（`retrieval.memory/event.threshold` 不动），不动事件注入结构；
- 不做人物卡设置页 UI；不改客户端（Swift）；前端只动消息 debug 的 system `<people>` 与 `<resource_zone>` 展示（§9），其他页面不动；（2026-12-28 后续变更：macOS 只读人物面板 + 聊天人物卡已补上，见 `docs/design/people-panel/design.md` 与 §25）
- 不给 worker 开放人物工具（v1）；`person` 只读工具因 `ReadOnlyToolDefinitions()` 自动暴露给批注回复与 plan 请求体，属预期行为（见 §6.5）。

---

## 3. 已拍板的决策

| # | 决策 |
|---|---|
| D1 | 只做「人」这一种实体，不做通用知识图谱；不做自由 KV 属性表。 |
| D2 | 数据三张表：`people`（主名/别名/分组/关系/summary/状态）+ `person_facts`（quote/topic/said_at/source_type+source_id/event_id/memory_id/quote_hash/status）+ `person_topics`（topic 归并）。 |
| D3 | 事实以用户原话为准：`quote` 逐字校验（复用 `record_memory` 的校验口径），构建工具来源（`source_type=memory/profile/message`）按来源文本子串校验，不走对话逐字入口；用户纠正优先，旧事实 `replaced`/`removed` 保留历史。 |
| D4 | 状态三态 `active / merged / forgotten`：建卡即生效；人物卡**不物理删**、不做 `delete_person`/`deleted`（说错的**事实**用 `replace_fact/remove_fact` 纠正）；`forgotten` 是用户要求「忘掉某人」时的软状态——不注入、不参与查重/合并、facts 全标 `removed`、`aliases/relation/circle/summary` 清空，行保留审计（以后提到名字按无卡处理，可重新建 active 卡）。 |
| D5 | 写入走主循环 `record_person` → agent 层人物决策循环（MiniReAct + 闭包工具，同 `record_memory` 的 `record_loop_*` 形态）；inline 同步，不新起 post-chat worker；复用 `EphemeralChecker` 无痕闸口。`person_facts.source_conv_id` 记录写入来源会话（在线写当前会话；build memory 来源取来源记忆的 `source_conv_id`，profile/message 来源为空）：无痕会话**允许读/注入已有 active 卡**（只拒写 + 隐藏工具）；**普通会话事后转无痕并销毁**时按 scope 硬删本会话产生的事实，受影响 active 卡摘要走**同步 best-effort 保守重算**（失败保留旧摘要 + `Warn`，不清空整卡、不建延迟任务）。 |
| D6 | 人物闭包函数（与 §5.2 表同名）：`search_person / get_person / create_person / update_person / add_fact / replace_fact / remove_fact / update_summary / merge_person`（闭包注册给决策循环，adapter 拼前缀）；主循环暴露只读 `person` 工具（`search / get / facts`）+ 写入口 `record_person`；plan 只放行只读函数。 |
| D7 | 注入走新 `PersonSource`（`ContextSource`），**不用向量、无阈值**；只拿 `opts.Query`（当前用户消息原文）做名字/别名规范化精确匹配，最长优先；结果注入**当前 user 消息上下文**（不动 system prompt，保前缀缓存）；`PersonSource` 是免 embedding 源，embedding 为空或 `SkipRetrieval`（短输入）时仍要执行。 |
| D8 | 同名/别名撞多张卡时不丢弃：歧义候选也作为 `KindPerson` 条目写 `resource_inject` 并渲染（带 `ambiguous_via="<别名>"`），提示模型结合当前消息限定词与最近上下文判断；判不了反问或调 `person.search`。**唯一命中优先于歧义候选**：先装唯一命中的卡（首次出现顺序），再用剩余 `max_cards` 槽位放歧义组（组内按最近提及/更新排序，排除已唯一命中的卡；每张候选卡都占 1 个 `max_cards` 槽，每组上限 `max_candidates`；放不下的记 trace `NearMiss`）。 |
| D9 | 注入只带最新 N 条 facts（默认 3）+ summary；facts 全量入库；`person.facts(person_id, cursor, limit)` 游标分页读取。 |
| D10 | summary 按人物词条体增量重写（第三人称词条体：首句定位 + 主题化短句 + 尾段近况、目标 200–400 字、**硬上限 `person.summary_max_runes`（默认 1200）**，不设字数下限；只归纳不造事实、`replaced/removed` 旧事实不再出现、旧摘要不回灌成事实；有实质变化才重写、用户纠正强制重写、无变化不重写；失败保留旧值记一次日志；一个摘要模板常量三处共用，见 §5.2/§5.3；相关数字均为可调配置，见 §6.3）。 |
| D11 | topic 初始枚举：`家庭 / 社交 / 工作 / 住址 / 兴趣 / 饮食 / 健康 / 金钱 / 习惯 / 偏好 / 经历 / 其它`；允许模型自造，但用 embedding 余弦 ≥ 0.85 归并到已有/种子 topic（`person_topics`）；embed 失败保留原词 + warn。 |
| D12 | 同人合并自动判定（**不设用户确认**）：决策循环按确定性候选 + LLM 判断直接写（update / merge / create）；仅证据明确才 `merge_person`（同名/别名归一相等，或用户原话明确说同一人）；有区分线索（用户明确否认同一人/不同 relation 或 aliases）→ `create_person` 建第二张同名卡；证据不足且无区分线索 → 本轮不写（`none` + `Warn`，不猜、不合并、不追问用户）；合并仍软合并（`status=merged`/`merged_into`）可追溯；写后自查/推卡片/确认卡留给未来 UI；v1 不做 split（误合并靠 `remove_fact` + 新建区分卡，彻底恢复靠 DB 备份）。 |
| D13 | 迁移：`重要关系` 全部迁人物卡并从 `ProfileFields` 退役（API/注入/抽取/周整合自动不认；启动 `MigrateLegacyFields` 自动把残留 active 行置 `outdated`；build 按字段名直读不依赖白名单）；`家庭结构` 保留、收窄为**只写不具名亲戚骨架**（「有妻子」「父母在西安」「有个弟弟」「外婆同住」；不写人名；设置页仍可手工增改不拦）；核心具名关系不在 profile 双写，改为 `people.is_core` 派生常驻注入（D18）。 |
| D14 | 统一工具 `cmd/person-build`（一个命令）：**种子只来自 profile（`重要关系`/`家庭结构` 含 outdated/pending）**并**零遗漏校验**；不从历史对话/记忆里发现新人物、不建卡、不报告候选（v1，后续 v2 `--discover` 再做）；对每个种子人物用 MiniReAct 在 memory / events / 消息里按名字/别名确定性检索补全候选 facts；支持 `profile-only` 基线与 `enrich` 对比（默认 dry-run 打印差异，`--write` 需显式 `--mode profile-only` 或 `enrich`）；所有写入经 run manifest 可 `--rollback`（§8）。 |
| D15 | 未来（事件改按需注入后）再打通人↔事；v1 只在 `person_facts.event_id` / `memory_id` 留关联口子。 |
| D16 | 所有人物写入口（在线决策循环与 `person-build` 共用 service）按用户串行：进程内 per-user mutex + MySQL 连接级 `GET_LOCK('person:<user_id>', 5)` 兜底（固定单条 `*sql.Conn` 执行加锁/解锁，见 §4.5）；所有 repo 查询/更新强制 `user_id` 作用域。 |
| D17 | 人物卡接入 compaction 的集中资源快照：当轮命中的卡同时写入 `message.extra.resource_inject` 的 `kind=person` 条目；compaction 扫描合并进 `checkpoint.resource_extra` 的 `People`（按 `person_id` 去重、last-seen 覆盖）；压缩后随 system 资源前缀渲染回后续轮，代词「他/她」仍能看到此前聊过的人（见 §6.6）。 |
| D19 | v2 `--discover`（v1 只读只报告）：从 `user_memories` 全历史分块调 LLM 抽未建卡人物候选；代码机械校验 quote 原文子串 + 含名、名字/别名合法性、过滤用户本人、泛称角色与公众人物/作者、跳过已有 active 卡主名/别名；按主名/别名归一合并（别名重叠兜底再并）；已有卡近似匹配（候选聚合/昵称合并后、候选间裁决前；§22 共享身份消解层：exact / `prefix_nickname` 仅在命中卡 ID 唯一时确定性折叠；其余信号（edit/pinyin/short_nickname/initials）与 2 字名单字差/同音均进入 LLM 裁决，same 折叠 rule=`identity_llm`、不同人保留并加 note，不标 conflict；`existing_skipped` 按折叠后的组计）；候选间前缀昵称确定性合并；剩余疑似候选对由轻量 LLM 裁决同人（同人合并、不同人双方保留不折叠；见 §8.6、§22）；折叠记录（`folded_existing`/`folded_candidates`）随报告输出；分 `strong`（≥2 条独立记忆）/`conflict`/`weak`（1 条）；`--discover` 本身**只写 JSON/stdout 报告（0600），不写任何业务表、无 `--write`/`--accept`**；`--mode/--write/--rollback*/--list-runs` 互斥；人工看报告后另用 `--accept-from <report.json> --accept 名字,... [--write]` 只写选中的 strong 候选（§23；默认 dry-run，`--write` 走 build 写路径可回滚）；discover 抽取新增 `is_core` 字段（旧报告缺省 false）。 |
| D18 | 核心关系常驻注入：`people.is_core`（bool，默认 false；决策循环 `create_person`/`update_person` 按「配偶/恋人/父母/子女/兄弟姐妹及配偶直系近亲」标注，build 两类 seed 统一按关系语义标注，`merge_person` 取 OR，`forget_person`/改关系同步）；每次请求 `PromptResourceProvider.BuildDefault` 查当前用户 `is_core=1 AND status=active`（上限取 `person.core_relations_max`（默认 12），按 `COALESCE(last_mentioned_at, updated_at) DESC, id DESC`）写入 `Snapshot.CoreRelations`，`RenderSystemResources` 在 `</profile>` 后渲染 `<core_relations>` 极简行 `p:<id> <name>[<circle>] <relation>`（无 summary/facts；细节用 `person.get(id)`）；不进 checkpoint `resource_extra`，每轮 fresh 派生、`MergeSnapshotsForSystem` fresh 优先；空时输出字节不变；**不新增按关系词 search 的 prompt 规则**；`家庭结构` 只写无名骨架（见 §6.7）。 |

---

## 4. 数据模型

模型文件 `server/internal/model/person.go`；DB 操作在 `server/internal/service/person_repo.go` / `person_fact_repo.go` / `person_topic_repo.go`（model 只放结构体）。

### 4.1 `people`

| 字段 | 类型 | 说明 |
|---|---|---|
| `id` | varchar(36) PK | 雪花 ID |
| `user_id` | varchar(36) | 归属用户 |
| `name` | varchar(64) | 主名（用户最常用叫法） |
| `aliases` | text (JSON []string) | 其他叫法：全名、小名、称谓、英文名；不存泛称/单字 |
| `circle` | varchar(16) | `家人/伴侣/朋友/同事/邻居/其他`（可空） |
| `relation` | varchar(128) | 与用户关系一句话（用户原话优先） |
| `is_core` | tinyint(1) | 是否核心关系（配偶/恋人/父母/子女/兄弟姐妹及配偶直系近亲）；常驻注入 `<core_relations>`；默认 0 |
| `summary` | text | 人物词条式增量摘要（目标 200–400 字，硬上限 `person.summary_max_runes`（默认 1200）；无信息时可为空） |
| `status` | varchar(16) | `active` / `merged` / `forgotten` |
| `merged_into` | varchar(36) nullable | `merged` 时指向保留卡 id |
| `last_mentioned_at` | datetime(3) nullable | 最近一次**写入/更新**时间（不在注入热路径写库；UTC 毫秒） |
| `created_at` / `updated_at` | datetime(3) | UTC 毫秒精度（与 `resource_inject.Person.UpdatedAt` / canonical hash 对齐） |

索引：`(user_id, status)`、`(user_id, status, is_core)`。**不设 name 唯一约束**（允许同名多卡：用户否认同一人时按区分线索建第二张卡）；查重/合并由写入口在用户级互斥下按规范化名字/别名判定。

`forgotten` 卡：`PersonSource`/候选查重/合并/`person.search` 只认 `active`（forgotten/merged 一律当不存在）；`person.get/facts` 对 `forgotten` 与 `merged` 均按「不存在」返回（合并关系只在保留卡呈现，链仅在 DB/审计/未来 UI）。行保留供审计/备份；`merged` 行只作为合并记录保留。

### 4.2 `person_facts`

| 字段 | 类型 | 说明 |
|---|---|---|
| `id` | varchar(36) PK | 雪花 |
| `user_id` | varchar(36) | 归属用户 |
| `person_id` | varchar(36) | 所属卡 |
| `quote` | text | 用户原话（或 memory/profile 原文，按 source_type 区分） |
| `quote_hash` | char(64) | `sha256(quote)`，幂等去重用 |
| `topic` | varchar(32) | 归并后的 topic 名（≤32 rune） |
| `said_at` | datetime | 用户说的时间（消息时间；构建工具取来源时间） |
| `source_type` | varchar(16) | `message` / `memory` / `profile` |
| `source_id` | varchar(64) NOT NULL DEFAULT '' | message id / memory id / profile fact id |
| `source_conv_id` | varchar(36) nullable | 在线 `add_fact`/`replace_fact`/`create_person` 写入时记当前会话（`ExecuteContext.ConvID`）；build memory 来源取该记忆的 `source_conv_id`；profile/message 来源与无会话为空 |
| `event_id` | varchar(36) nullable | 关联事件 |
| `memory_id` | varchar(36) nullable | 关联记忆 |
| `status` | varchar(16) | `active` / `replaced` / `removed` |
| `created_at` / `updated_at` | datetime | |

索引：`(person_id, status, said_at, id)`、`(user_id, status)`、`(source_type, source_id)`、`(source_conv_id)`；唯一键 `(person_id, source_type, source_id, quote_hash)`（防重复写入；`source_id` 空串非 NULL 保证唯一键生效）。

`source_conv_id` 用途：无痕会话在入口直接拒写；但**普通会话事后转无痕并销毁**时，`EphemeralDestroyer.BeginDestroy` 按 scope（本会话 + 子会话/fork，同 `user_memories.source_conv_id` 清理口径）把 `source_conv_id IN scope` 的事实**硬删**（无痕承诺物理销毁，不标 `removed`），并对受影响 active 卡做同步 best-effort 摘要重算（见 §6.5）。普通会话删除仍不联动删人物事实；profile/message 来源与历史无 `source_conv_id` 行不在清理范围（build memory 来源已带来源记忆的 `source_conv_id`，与记忆 forward-only 口径一致）。

### 4.3 `person_topics`

| 字段 | 类型 | 说明 |
|---|---|---|
| `id` | varchar(36) PK | |
| `user_id` | varchar(36) | 每用户独立词表 |
| `name` | varchar(32) | 归并后 topic 名 |
| `embedding` | blob / text | 复用现有 embedding 序列化约定 |
| `is_seed` | tinyint(1) | 是否种子枚举 |
| `created_at` | datetime | |

唯一键 `(user_id, name)`。种子初始化用 upsert / `ON CONFLICT DO NOTHING` 幂等插入（首写某用户时惰性补全缺失种子）。

### 4.4 写入长度/数量常量（`service/person_limits.go`，工具层校验并返回可改写错误）

- `name`：**2–64 rune**，非空（规范化后 ≥2，单字主名永不命中自动注入，拒绝）；`aliases`：≤20 项，每项 2–32 rune，规范化后非空；**ASCII/拉丁别名最短 2 字母**（`Al`/`Jo`/`CJ` 这类 2 字母可参与自动匹配，仍受两侧 ASCII 边界约束）；拒绝泛称与停用表词——亲属称谓/通用角色（爸、妈、老婆、老公、对象、爸妈、老板、领导、老师、同事、朋友等）与高频功能词（今天、昨天、我们、他们、什么、怎么、这个、那个等），ASCII 停用词（the/and/for/not 等）；
- `relation` ≤128 rune；`circle` 必须在枚举内或空；
- `summary` DB 为 text 无硬上限，但写校验 **≤ `person.summary_max_runes`**（默认 1200；由调用方从 `config.PersonConfig` 传入，与注入/extra 渲染截断同源；LLM 提示目标 200–400 字；空串允许——只有名字无信息的新卡不生成摘要）；
- 摘要输入上限走配置（默认值）：最多带最近 `person.summary_input_facts`（默认 30）条 active facts（含刚写入），输入总长超 `person.summary_input_max_runes`（默认 8000）时从最旧 facts 丢；更早信息靠现有 summary 保留；`replaced/removed` facts 不进 `<facts>`、只在 `<changed>` 标出需移除；
- 渲染/extra 里的 fact quote 按 `person.fact_quote_max_chars`（默认 200）截断（完整原话≤2000 存在 DB，经 `person.facts` 分页读）；
- `quote` ≤2000 rune；`topic` ≤32 rune；
- facts 不设条数硬上限（分页读），但同一人每轮决策最多新增 ≤8 条、单条 `quote` 去重。

### 4.5 跨用户隔离与并发

- 所有 repo 方法签名都带 `userID`，SQL 一律 `WHERE user_id = ? AND id = ?`（列表/分页同理）；`merge_person` 校验保留卡与被合并卡同属一个 `user_id`；
- 决策循环 prompt 里列的候选 id 仅来自当前用户；工具执行再经 repo 作用域兜底（越权 id 返回「不存在」，补跨用户测试）；
- 写入口统一经 `withPersonUserLock(ctx, userID, fn)`：
  - 进程内 per-user mutex；
  - MySQL 兜底：`GET_LOCK`/`RELEASE_LOCK` 是**连接级**锁，GORM 连接池不保证两次调用同一连接——必须 `sqlConn, err := db.DB().Conn(ctx)` 固定一条 `*sql.Conn`，在它上面 `SELECT GET_LOCK('person:<userID>', 5)`；`defer` 里同一条 `sqlConn` 执行 `SELECT RELEASE_LOCK(...)` 再 `sqlConn.Close()` 回池；拿不到锁返回可重试错误、不静默；
  - SQLite（test/local）只有进程内互斥锁；
  - 单测覆盖：同用户并发写串行化、拿锁超时返回错误、释放后下一位可获取、连接复用不残留锁（断言释放后连接池可再取锁）。

### 4.6 `person_build_runs`（构建/回滚记录）

| 字段 | 类型 | 说明 |
|---|---|---|
| `id` | varchar(36) PK | 单用户 run id（雪花），CLI 报告输出 |
| `batch_id` | varchar(36) | 一次 CLI 调用跨用户的批次 id（同批一致） |
| `user_id` | varchar(36) | 归属用户 |
| `mode` | varchar(16) | `profile-only` / `enrich` |
| `status` | varchar(16) | `applied` / `rolled_back` |
| `manifest_json` | longtext | 本次改动清单与修改前/后**完整行**快照（回滚依据，见 §8.5）；created 行也记 after 快照 |
| `created_at` / `rolled_back_at` | datetime | |

索引：`(user_id, created_at)`、`(batch_id)`。run 行与数据写入在**同一用户事务**内原子提交（§8.5）；种子 `person_topics(is_seed=1)` 不进回滚删除清单；回滚只改人物相关表与 `user_profile_facts`，不动历史消息/记忆/事件。

---

## 5. 工具与写入流程

### 5.1 主循环工具

| 工具 | 函数 | 说明 |
|---|---|---|
| `record_person`（写入口，同 `record_memory`） | `record_person` | 参数：`name`（必填）、`aliases`（可选，须在近期用户消息原话中出现）、`relation`（可选）、`circle`（可选枚举）、`facts`（可选原话数组）、`note`（可选一句话上下文，含用户纠正/改名/否认同一人/要求忘掉的说明）。**无 `merge_into_id`/`create_new` 参数，不等用户确认**；一次调用直接自动落库。返回 `{action: created / updated / merged / forgotten / facts_added / summary_updated / none, person_id?, name?, relation?, circle?, is_core?}`（不含 summary，避免把大段摘要重复塞回工具结果；展示字段仅写成功动作附带，见 §25）。 |
| `person`（只读查询） | `search` / `get` / `facts` | `search(keyword, limit?)`：名字/别名/关系/quote 精确或子串匹配；`get(person_id, cursor?, limit?)`：整卡 + facts **第一页**（默认 `facts_page_size` 条，带 `next_cursor`）；`facts(person_id, cursor?, limit?)`：游标分页读全部 active facts。`get_person`（决策循环）与 `person.get` 共用同一实现与返回口径。`ReadOnlyFuncs` 全为 true。 |

- `facts` 游标为 `(said_at, id)` 的 base64 编码，排序 `said_at DESC, id DESC`，同一 `said_at` 用 `id` 做 tie-breaker；默认每页 20（`person.facts_page_size`），返回 `next_cursor`（空=末页）。实现/测试需覆盖同 `said_at` 多条稳定翻页。
- `person` / `record_person` 都实现 `CatalogProvider`（`ShortDesc`/`Funcs`/`Groups`）与 `ValidateAll` 要求的 `ReadOnlyFuncs`；注册进主循环工具与 `mainLoopServerTools`（执行级白名单）；无痕会话 `ephemeralToolExcludes` 追加 `record_person`（与 `record_memory` 一致，`person` 只读保留）。
- 写入口参数校验：`name/aliases/relation/circle` 按 §4.4；`aliases` 仅保留在近期用户消息原文里逐字出现的片段，不合法丢弃并 `Warn`（不阻断；记录丢弃数）；`facts` 走逐字校验（见 §5.2）。
- 无痕会话：`record_person` 复用 `EphemeralChecker` 拒绝；**允许读取/注入已有 active 人物卡**（`PersonSource` 照常执行，对齐现有 memory/profile/events 注入现状——无痕只保证本会话不留下新痕迹）；`forgotten` 卡不注入/不返回；普通会话转无痕后的销毁清理见 §6.5。
- `person` 只读工具不直接写任何数据。

### 5.2 人物决策循环（MiniReAct）

新文件 `internal/agent/person_loop*.go`，结构照 `record_loop*.go`：

1. **入口**：`PersonLoop.RecordInline(ctx, userID, convID, userMsgID, candidate)`。`candidate` 含 `Name/Aliases/Relation/Circle/Facts/Note`；`userMsgID` 来自 `ExecuteContext.UserMsgID`（新增字段，见 §6.4），用于 `add_fact` 的 `source_id` 与 `said_at`（空时降级 `source_id=""`、`said_at=当前时间`，不阻断但记 `Warn`）。**整条链路不向用户发确认、不暂停主对话**：一次调用内完成判定与写入。
   - facts 先过公共 `verifyInlineFacts`（把 `record_loop` 现有校验抽成共享函数，口径不变：convID 为空或查消息失败 → 丢弃全部 facts 并 `Warn`）；`person-build` 的 `source_type=memory/profile/message` 来源不走该入口（走源文本子串校验，见 §8.3）；
   - 上下文标注 `llmcost.WithScenario(ctx, llmcost.SubRecordPerson, spec)`（新子分类常量，继承 UserID/ConvID/Ref/Meta），成本中心不落「未标注」；
   - `verifyInlineFacts` 结果存入 `state.candFacts`；**写入侧二次收口**：闭包 `add_fact` / `replace_fact` 落库前用 `filterWrittenFacts` 口径（同 `record_loop_write.go`）再核一次「quote ∈ candFacts」，非原话丢弃并 `Warn`。
2. **预查（确定性，不用向量）**：
   - 按主名/别名规范化精确匹配（同 `PersonSource` 的 normalize）；
   - 再用 `person__search` 对 `name`、`note` 里的人名做 SQL `LIKE` 子串匹配（匹配 `name` / `aliases` JSON 文本 / `relation`）；
   - 命中多张或别名撞卡 → 候选全部带入 prompt（`idSet` 限制 `target_id` 合法取值范围，防幻觉 id，同 `record_loop` 的 `checkTarget`）；
   - 「疑似同一人」判据只基于上述确定性匹配（同名/同别名/别名冲突）；不做语义相似判断；最终 create/update/merge 由循环 LLM 对照候选卡决定（见步骤 7）。
3. **MiniReAct**：临时 registry 注册闭包工具（组名 `person`），LLM 选型同 `record_loop`（`FlashLLM`，`LLMBG` 可用时优先 `LLMBG`）；最大轮数 `person.loop_max_iterations`（默认 8）；临时 registry 接 `Projector`（`RawContent` 必需依赖）并注册 `raw_content` 工具（同 `record_loop`），缺失依赖 panic。
4. **闭包函数（函数名与 D6 一致，adapter 给临时 registry 拼组名前缀）**：

| 函数 | 行为 |
|---|---|
| `search_person(keyword)` | 当前用户内名字/别名/关系子串搜索，返回候选卡摘要 |
| `get_person(person_id, cursor?, limit?)` | 与主循环 `person.get` 同一实现：卡 + summary + facts 第一页（`facts_page_size`，带 `next_cursor`）；越权即「不存在」 |
| `create_person(name, circle?, relation?, aliases?, is_core?)` | 规范化后与现有 active 卡同名/撞别名 → **拒绝并把候选返回给循环纠错**（不向外冒 `needs_confirm`）；若带非空 `relation` 或 `aliases` 且至少一项与冲突卡不同（过原话校验）→ 允许同名建第二张卡（别名仍须全局唯一）；`aliases` 只能来自本次已校验 aliases；`is_core` 由循环按关系语义标注（配偶/恋人/父母/子女/兄弟姐妹及配偶直系近亲）；否则建卡；**首条 fact（若有）走与 `add_fact` 相同的来源字段与收口**（`candFacts` 校验、`source_type=message`、`source_id=本次 userMsgID`、`source_conv_id=当前 ExecuteContext.ConvID`、`said_at` 取消息时间，空降级 + `Warn`），保证可被无痕硬删/回滚 |
| `update_person(person_id, relation?, circle?, new_name?, add_aliases?, remove_aliases?, is_core?)` | 改字段/改名/增删别名/改核心标记；`new_name` 过规范化/泛称/撞名检查（撞别人 → 拒绝返回候选），旧主名自动并入 `aliases`（若同时 `remove_aliases=[旧名]` 则移除）；`remove_aliases` 只校验别名当前在卡上（不要求本轮原话）；新增别名过 §4.4 校验与全局撞名检查，撞别人 → 拒绝返回候选；改 `relation` 时循环同时重判并传 `is_core` |
| `add_fact(person_id, quote, topic?, said_at?)` | quote 再经 `candFacts` 收口；topic 走 §7 归一；写 `source_type=message, source_id=本次 userMsgID`、`source_conv_id=当前 ExecuteContext.ConvID`（空 NULL）；`quote_hash` 去重 |
| `replace_fact(fact_id, new_quote?, new_topic?)` | 旧 fact 标 `replaced`，新 quote 须过 `candFacts` 收口、写当前 `source_conv_id`，新增行并保留历史 |
| `remove_fact(fact_id)` | 标 `removed`，不物理删 |
| `update_summary(person_id, summary)` | 写新 summary（≤`person.summary_max_runes`（默认 1200）；允许空串仅当该卡无 active facts 且 `relation` 为空——供删光事实后清空；其余空白/超长返回可纠错文案「摘要超 N 字，请压缩重写」；同轮多次调用最后一次生效） |
| `merge_person(keep_id, merge_id)` | 循环内可直接调（**不再要求入口带 `merge_into_id`**）；两端同用户且均 active 校验；仅证据明确时使用（prompt 约束 + 循环判定，见步骤 7）；`is_core` 取两端 OR |
| `forget_person(person_id)` | 用户明确要求「忘掉某人/别再记这个人」时由循环调用：仅当前用户 active 卡；facts 全标 `removed`、`aliases=[]`、`relation/circle/summary` 清空、`is_core=0`、`status=forgotten`；不物理删；返回 `forgotten`（以后同名再来按新卡建） |
| （无动作） | 直接结束，返回 `none` |

5. **落库与返回**：每个 candidate 最多新建 1 张卡（`saved` 语义同 `record_loop`）；返回 `{action: created / updated / merged / forgotten / facts_added / summary_updated / none, person_id?, name?}`（不含 summary）；**没有 `needs_confirm`、不暂停等用户**。循环轮数耗尽或无法判定 → 本轮 `none` 并记 `Warn`（不拦主对话、不追问用户，下次再记）；返回文案只描述已写动作，不要求模型向用户反问确认。
6. **摘要（生成口径见 §5.3 第 4 条）**：用**同一摘要模板常量**三处共用（决策循环 `update_summary`、runner 兜底单发重写、`person-build` 摘要）。输入 `<current_summary>` + `<person_meta>`（主名/别名/关系/分组，标本次变化）+ `<facts>`（最近 `person.summary_input_facts`（默认 30）条 active facts 按时间正序，超 `person.summary_input_max_runes`（默认 8000）从最旧丢）+ `<changed>`（本次新增/替换/移除的 facts 与字段变化）。
   - **触发**：有实质变化（facts/aliases/relation/circle/name）时循环 LLM 调 `update_summary`；若循环未调，runner 追加一次单发 LLM 兜底重写；用户纠正（`replace_fact`/`remove_fact`/改 relation）**强制重写**（走上述任一，兜底必触发）；无实质变化的命中/去重轮不触发（兜底不调 LLM）。
   - **失败处理**：兜底输出为空、超 `person.summary_max_runes` 或 LLM 失败 → 只 `logging.L().Warn` 一次并保留旧 summary，不重试本轮、不回滚已写数据，下次更新再带过。
7. **自动判定、合并与纠正**：
   - **自动判定**：循环 LLM 看确定性候选卡（name/aliases/relation/summary）与本次 candidate 决定——判为同一人 → `update_person` / `add_fact` / `replace_fact`（必要时 `merge_person`）；用户明确说是另一个人或有区分线索（不同 relation/别名）→ `create_person` 建第二张同名卡；无命中 → `create_person`；**证据不足且无区分线索 → 本轮不写（`none` + `Warn`）**。`create_person` 撞名被拒时候选回到循环内纠错，轮数内没决定则 `none` + `Warn`。
   - **合并门槛保守**：仅证据明确时 `merge_person`（同名/别名归一相等，或用户原话明确说「就是同一个人」）；证据不足宁可不合并、各留一张卡（错合比多一张卡更难修）。
   - **合并（循环内自动）**：`merge_person(keep_id, merge_id)`：facts 迁到保留卡（`person_id` 改为保留卡）；唯一键 `(person_id, source_type, source_id, quote_hash)` 冲突时**保留卡原有行不动，被合并卡上的重复 fact 标 `removed` 并记日志**（不物理删，可回滚）；aliases 取并集（被合并卡主名加入保留卡 aliases，唯一性冲突则保留原名并在 summary 说明），summary 合并重写，被合并卡 `status=merged, merged_into=保留卡`；只软合并，保留 `merged_into` 供未来 UI/拆分。
   - **事后纠正全走同一个 `record_person`**（不新增主循环工具）：
     - 用户说「不是弟弟是表弟」→ `record_person(note=..., facts=[原话])` → 循环 `update_person(relation)` + `replace_fact`/`remove_fact` + `update_summary`；旧 fact 留历史；
     - 改名（「以后叫大名常勇」）→ `update_person(new_name=...)`，旧主名自动并入 aliases；用户说「别再叫 X」→ `update_person(remove_aliases=[X])`；
     - 删某条 fact（「那条记错了/忘了吧」）→ 循环 `get_person` 找到 fact id → `remove_fact`（标 `removed` 不物理删）+ `update_summary`；
     - 用户说「那是两个人/不是同一个人」→ 循环按纠正处理：`create_person` 带区分性 `relation`/`aliases` 建第二张卡，或 `update_person` 删误并别名/改关系，误归属 fact 用 `remove_fact` 清掉；**v1 不做 split**：已合并卡的旧 fact 不搬（逐字校验过不了），彻底恢复靠 DB 备份；`merged_into` 留给未来拆分/UI。
     - 用户明确要求「忘掉某人/别再记这个人」→ `record_person(name=..., note="用户要求忘掉")` → 循环 `forget_person(person_id)`：facts 标 `removed`、`aliases=[]`、`relation/circle/summary` 清空、`status=forgotten`（行保留，`person.search`/注入/合并均不再认；之后用户重新提到可按新卡记录）；返回 `action=forgotten`。
   - **推断/冲突内部收口**：不确定的别名/关系归属不写（只写确定部分，不覆盖旧值、不向用户确认），在线决策循环不产出面向用户的 `needs_review`（该概念仅 build 报告用）。
   - **核心关系标注**：`create_person`/`update_person` 时循环按关系语义标 `is_core`（配偶/恋人/父母/子女/兄弟姐妹及配偶直系近亲；prompt 给示例、不硬编码词表）；`merge_person` 取 OR、`forget_person` 置 0；供 §6.7 常驻注入。
   - **敏感信息**：v1 不加敏感分类/标记、不自动拦截（与记忆现状一致）；靠 quote 仅取用户原话 + 纠正/忘掉机制；用户明确说「这个别记/别写进记忆」时不调用 `record_person`/`record_memory`（prompt 约束）。

### 5.3 提示词工程（落点与约束）

提示词按「发给模型的字节」拆成 5 个落点，各自单点定义、单测钉约束；校验/权限/合并门槛全在代码层兜底，提示词只负责触发、选工具、解释规则。

1. **主循环静态规则：`promptbuilder/person_rule.go`（新文件）→ `builder.go` 的 `toolRules`**
   - 照 `memory_definition.go` 的单点常量风格写 `personRule` + provider，在 `toolRules` 里挨着 `eventOverviewProvider` 注册；work/plan 共用同一份字节（plan 只读限制在执行层）。
   - **不写进 `corePrinciples`**（那里只放人格准则、每项单段，`builder_test` 有硬断言；工具操作规则不回写）。
   - 内容压成两条可判定规则 + 一句来源口径（细节交给工具 description）：
     - **回答前**：当前消息提到上下文没解释的人名/称呼 → 先 `person` 查（必要时 `event.search(keyword=...)`），查不到再说不知；**没检索过不得断言「没记过」「不认识」「不是你记的」**；`- p:` 行带 `ambiguous_via` 时结合当前消息限定词（「公司的」「我弟」）与最近对话上下文判断是谁，判不了就反问或查详情，不硬选；
     - **记录时**（§14 #1 边界）：第三人称的稳定人物信息（关系/别名/称谓/稳定属性）→ `record_person`；用户自己的长期信息 → `record_memory`；路过提到不记；
     - **禁止记录**：用户明确说「这个别记/别写进记忆/忘掉某人」时不调用 `record_person`/`record_memory`，已有卡要求忘掉时调 `record_person(name=..., note="用户要求忘掉")`；
     - **来源口径**：system 前缀 `<core_relations>` 是常驻核心关系行（`p:<id> 名字[circle] 关系`，无 summary/facts；要细节用 `person.get(id)`，不用额外按关系词搜索）；system `<people>` 是此前压缩保留的旧快照（不带 facts）；当轮 `<resource_zone>` 的 `- p:` 行是本轮名字命中且未被快照去重的人（带 summary + 最近 facts）；冲突或需细节以当轮行/`person.get` 为准。
   - 固定文本约 +200–300 字，静态不随轮变，不破前缀缓存。

2. **现有「人物关系」文案同步改（防双触发/误导，共六处）**：①`corePrinciples` 第 4 条、②`memory_definition.go` 的 `MemoryDefinition`、③`record_memory` 的 `Description`/`Functions`、④`record_memory.Catalog().ShortDesc`（「…状态/关系」）、⑤`internal/tool/profile.go` 的 `ShortDesc`/`Description`（「重要关系」；改说明 `家庭结构` 只写无名骨架）以及 `unified_search` 描述所在 `retrieval` 文案里的「人物关系」——去掉「人物关系/关系/重要关系」并注明「关于他人的人物信息走 `record_person`」；补 grep 单测断言这些字符串不再出现并更新 golden（`tool/profile_test.go`、`worker_catalog_test.go`）。

3. **工具 description + 参数 schema（native FC 下实际权重最大）**
   - `record_person`：`Description`/`Catalog.ShortDesc` 写清触发条件与不做什么，并列出纠正场景（关系纠正/改名/要求别这么叫/某条记错要删/用户要求忘掉某人）；参数 description 定死——`facts` 只抄用户原话连续片段（改写/拼接会被丢弃）、`aliases` 必须是近期用户消息原话里说过的叫法；**没有合并确认参数**，写后也不要求模型向用户反问确认（`action` 直接描述已完成的写入）。
   - `person`：search/get/facts 各何时用、结果多了怎么翻页、查不到怎么办。
   - 仍由 registry 的 `Catalog()` 自动汇总进「工具使用」目录，不手写第二份清单。

4. **决策循环 / build 的内部 system prompt（独立常量 + 单测）**
   - `person_loop` 的 MiniReAct system prompt（仿 `record_loop_types.go`）：输入格式、闭包工具清单、决策规则（何时 create/update/add_fact/replace_fact/remove_fact/merge/forget_person、`is_core` 按关系语义标注、**不向用户发问确认**、**不确定/证据不足不合并、不写无依据字段**——有区分线索可建第二张卡、无区分线索本轮 `none`、同名撞卡返候选后如何纠正、不编造）、输出 JSON（**不出现 `needs_review` 产出**）；
   - **隐私清理摘要变体（同一摘要模板常量，参数切换）**：普通转无痕销毁硬删事实后重算用——输入当前 summary + 剩余全部 active facts（不受 `summary_input_facts`/`summary_input_max_runes` 限制，默认 30/8000；极端大按总 rune 上限截断并 `Warn`）+ `person_meta`，**不传被删的 quote**；指令「只保留现有 facts 能支持的内容，旧 summary 中无法由现有 facts 支撑的细节一律删掉」，并显式**优先覆盖前文「保留旧摘要稳定信息」**（看似稳定的身份/关系/偏好细节若无法由现有 facts 支撑或已被 replaced/removed 一律不得保留）；允许输出空（无 facts 且无 relation）；输出 ≤`person.summary_max_runes`；
   - **summary 模板（单独一个 prompt 常量，决策循环 / runner 兜底 / `person-build` 三处共用；不与检索/事实抽取混写）**：
     - 输出：第三人称人物词条体（百科词条导语 + 主题化短句）；**不是字段清单/不是 facts 复述/不是按时间铺开的流水账**——不用 bullet、不加标题、不写「别名：X；关系：Y」式字段行；首句定位（主名 + 关系/身份 + 最基本稳定属性；别名只用于识别、不罗列/不写「又称…」，明显语音识别错字/同音误记不写进摘要，仅真实常用昵称/正式称呼可自然带出），中段按主题归并（家庭与关系网、习惯/偏好/性格、长期状态，短句加分号、电报式压缩、不按日期铺），尾段只留持续近况（长期状态/进行中的计划/关系变化/重要经历；一次性消费、单顿饭局、临时动作（装东西/取快递）、家具布置等日常琐事、某天行程、金额结算、聊天/文档操作过程细节不写）；优先稳定可复用信息（判断标准：以后还可能被问到、能帮助认出这个人或接上话；例：不要写某次聚餐吃了什么/送了什么东西/某天去了哪里/代垫了多少钱）；目标 200–400 字、硬上限 `person.summary_max_runes`（默认 1200；`update_summary` 校验超限拒绝并返回可纠错文案）；信息少就写短（1–2 句），只有名字无关系无事实的新卡不生成摘要（保持空串）；
     - 约束：只写输入里出现的事实，不编造动机/评价/细节，不写「据记录」「暂时」等元话术或时间戳；`replaced/removed` 的旧事实不得继续出现；与旧 summary 冲突时以最新 active facts 为准（旧 summary 只作为未冲突信息的压缩记忆）；已有 summary 中的稳定信息继续保留，除非被新事实覆盖或属于已被 `replaced/removed` 的旧事实（隐私清理变体除外）；无新增不重写、失败保旧值写成硬约束；
     - 输入段：`<current_summary>` / `<person_meta>`（标本次变化）/ `<facts>`（最近 ≤`person.summary_input_facts`（默认 30）条 active、时间正序、总长 ≤`person.summary_input_max_runes`（默认 8000）rune、从最旧裁）/ `<changed>`（本次增删改）；
   - `person-build` Phase B/C prompt：按 seed 出目标 + 允许工具（只认白名单原文）+ 禁止推测 + accepted/needs_review 输出格式；语境不同，不与主循环共享常量，但沿用单点常量 + 单测写法。

5. **运行时返回文案与渲染结果也是 prompt**
   - 校验失败 / 查空要返回**下一步可执行**的句子（例：「`fact` 不是用户原话，请从本轮用户消息中逐字重摘」），不是干巴巴「失败」——这是模型下一轮的输入；
   - `- p:` 行、缩进 fact 行、`ambiguous_via`、system `<people>` 纯行：格式固定、空字段省略、空块不输出、不塞随时间漂移的文本（保字节稳定/前缀缓存）。

**原则**：提示词只负责触发/选工具/解释规则；原话子串、别名校验、合并门槛、同用户校验、权限全在代码兜底；错误文案回传模型；不维护第二份工具清单；不堆 few-shot（最多一句反例「没查就说『我没记过』是错的」）；写漏不靠 prompt 保证 100%，由后续纠正/build 兜底。

**闭环**：
- 提示词单测：`builder_test` 断言 `personRule` 关键约束、不进 `corePrinciples`、plan/work 字节一致、同输入 Build 两次一致；断言各处旧「人物关系/关系/重要关系」文案已移除（含 `record_memory.Catalog().ShortDesc`、`tool/profile.go`、`unified_search` 描述）；`record_person`/`person` schema 金标/contains 断言；决策循环与 build prompt 常量约束断言。
- 行为回归（真机 + LLM IO/trace，不靠目测）：常勇场景（含短输入/embed 失败路径）必须先看到 `person.search`/`event.search`；歧义 → 反问或查详情；「我弟常勇」→ `record_person`；「我决定下月换工作」→ `record_memory` 且不调 `record_person`；路过提人名不写。

---

## 6. 注入：`PersonSource`

### 6.1 匹配算法

新文件 `internal/agent/retrieval/person_source.go`，实现 `ContextSource`：
- `Name() = "person"`；`Warmup` 空实现；`EmbeddingFree() bool { return true }`（新增可选接口，见 §6.4）；`Fetch(ctx, opts)` 只读 `opts.Query`，不用 embedding、不看阈值；
- **规范化**：Unicode NFKC（全角→半角）、英文小写、连续空白折叠为单空格、trim；**v1 不做简繁/异体字映射**（无内置转换表，不引重依赖；繁体写法不命中注入，列残留；`person.search` 与注入共用同一 `normalize`）；
- **候选别名**：每用户 active 卡的主名 + `aliases`（`forgotten`/`merged` 不参与），去重；规范化后长度（rune）≥2，**纯 ASCII/拉丁别名最短 2 字母**；英文别名要求两侧不是 ASCII 字母/数字；
- **全局最长优先**：所有别名按 rune 长度降序（同长按 person id、规范化别名稳定排序）在 query 上扫描；命中后**吃掉该 span**（防「小安泽」里的「安泽」、「常姣姣」里的「常姣」二次命中，及别名互相包含）；
- **别名 → 多张卡**：标记为歧义组（`ambiguous_via=该别名`），消费 span，记录候选（组内按 `COALESCE(last_mentioned_at, updated_at) DESC, id DESC` 排序，每组上限 `max_candidates`，默认 3）；
- **同人多个别名命中**只保留一张（首次出现位置）；若一处唯一命中、另一处属于歧义组，以唯一命中为准（不重复列、不标 `ambiguous_via`）；
- **两段式发射**：① 先收所有唯一命中的卡（按首次出现顺序）；② 再用剩余槽位放歧义组候选（按首次出现顺序；组内排序如上；排除已唯一命中的卡）。`max_cards`（默认 5）**含歧义候选**——每张卡占 1 槽；组先按 `max_candidates` 截断再受剩余槽位限制，放不下的丢弃并记 trace `NearMiss(ambiguous_alias)`，不挤掉唯一命中；
- 只匹配**当前用户消息原文**：不做语义推断、不看历史轮/代词；
- **不做任何 DB 写**：`last_mentioned_at` 只在写入路径更新，不在 `Fetch` 热路径写库；
- 批量加载（禁止 N+1）：一次 `WHERE user_id=? AND status='active'` 取卡；匹配出的 person id 集合一次 `WHERE user_id=? AND person_id IN (?) AND status='active' ORDER BY person_id, said_at DESC, id DESC` 取 facts，再内存按人取前 `inject_facts` 条。

### 6.2 渲染（改为标准小资源区条目，不再有单独 `<people>` formatter 块）

- `retrieval/types.go` 新增 `PersonMeta`（`PersonID/Name/Aliases/Circle/Relation/Summary/Facts []PersonFactBrief/AmbiguousVia/UpdatedAt`）实现 `PacketMeta`；`ContextPacket{Type:"person", Score:0}`；**`ctxflow` 新增 `TypePerson = "person"` 常量**（放现有常量同文件 `ctxflow/blocks.go` 常量区或新文件 `ctxflow/person_type.go`，仅常量，不加 `peopleBlock`、不进 `typeOrder`、不经过 `formatter.FormatUserMessage`）；`ctxflow/retriever.go` 组内排序跳过 `TypePerson`（同 `TypeEvent` 特例，保留 `PersonSource` 返回顺序，不再引入 `Order`/formatter 排序）；
- **人物卡作为标准小资源条目进 `resource_inject`**：`buildResourceInject` 取 `retrieveResult.Packets[ctxflow.TypePerson]`（与 event/memory 同路），按 `config.PersonConfig` 的预算/截断值裁剪后转成 `ctxresource.InjectEntry{Kind: KindPerson, Reason: ReasonPersonMatch, Person: &Person{ID,Name,Circle,Relation,Summary(≤summary_max_runes),UpdatedAt,AmbiguousVia}, PersonFacts: 最新 inject_facts 条（quote ≤ fact_quote_max_chars）}`；**歧义候选同样写 `resource_inject`（带 `ambiguous_via`）**，不是 near-miss；`ApplyResourceInject` 照旧 Validate → RenderInject → SetResourceInject（**person 与 event/memory 走完全相同的持久化/渲染/整包校验流程，无特判**）；
- `ctxresource` 新增 `KindPerson = "person"`、`ReasonPersonMatch = "person_match"`、`Person{ID,Name,Circle,Relation,Summary,UpdatedAt,AmbiguousVia}`、`PersonFactBrief{Date,Topic,Quote}`；`InjectEntry` 加 `Person *Person`、`PersonFacts []PersonFactBrief`；`NormalizeInject`/`CloneInject`/`ValidateInject` 加 person 分支（同 id 去重、深拷贝、字段长度/枚举校验、`AmbiguousVia` ≤32 rune 可选）；
- `RenderInject` 增加 person 分支并改签名接 `limits`（`summary_max_runes`/`fact_quote_max_chars` 当前配置做渲染期防御截断；调用点 `applyResourceInject` 传入 `PersonConfig`），在 `<resource_zone>` 内按现有紧凑行风格渲染（不新开顶层 `<people>` 块）：

```xml
<resource_zone>
- p:p_… 常勇 [家人] CJ（常姣）的弟弟: 常勇是 CJ（常姣）的弟弟，乐乐的爱人、小安泽的爸爸。…
  - 2026-11-29 · 家庭: 常勇是常姣（CJ）的弟弟…
  - 2026-11-28 · 社交: …下午和常勇一起彻底打扫…
</resource_zone>
<current_datetime>…</current_datetime>
<user_query>…</user_query>
```

  （歧义候选行同样渲染，但**降级为紧凑行**，只带 `p:<id> <name>[<circle>] <relation> ambiguous_via=小吴`，**不带 summary/缩进 facts**——细节用 `person.get(id)`；正常命中的卡才渲染 summary + 最新 `inject_facts` 条，`quote` 每条截断到 `fact_quote_max_chars`；`summary` 在 extra 截断到 `summary_max_runes`，完整 facts 用 `person.facts` 分页读）；
- **人物小资源区预算与裁剪（数字全部来自 `person.*` 配置，默认见 §6.3）**：在 `buildResourceInject` 落地（裁完才写 extra，保证 `extra == 渲染`），只约束 person 条目、不动 event/memory 预算：
  1. 上限：`inject_budget_chars`（默认 6000 rune）、`max_cards`（5）、`inject_facts`（3）、`summary_max_runes`（1200）、`fact_quote_max_chars`（200）。
  2. 歧义候选始终只渲染紧凑行（不占 summary/facts 预算），resolved 卡带 summary + facts。
  3. 超 `inject_budget_chars` 的确定性裁剪顺序：① 每卡 facts 从最旧删起（优先保最新 1 条 → 0 条）→ ② 各卡 summary 从尾部截断（保留至少 `summary_min_chars`（默认 200）头部 + `…`）→ ③ 仍超则从数组末尾整卡丢弃 resolved 卡并记 trace/debug `person_budget_dropped`；④ 歧义紧凑行放最后清：每清一条记 trace `NearMiss`（`Reason="person_budget_dropped"`、`ID=规范化别名`、`Text=person id/name` 截断）并计入 `person_budget_dropped`；预算按**渲染后 rune** 计（含 `- p:` 行头、缩进 fact 行、歧义紧凑行与 `ambiguous_via`、换行）。预算内正常路径不裁剪。
  4. 日志/trace/debug 输出本轮上限与被裁计数（`NearMiss`、`person_budget_dropped`、facts/summary/ambiguous 被裁数），供后续调 UX 有数据依据；改配置重启生效。
- **trace 文本**：`ContextPacket.Text` 填可读摘要（如 `常勇 · 家人 · CJ 的弟弟 · <summary 前若干字>`），供 `buildTraceItems` 与消息 debug「资源取舍明细」选中项展示；`ID` 用 `person_id`；
- 歧义多候选：每张卡带 `ambiguous_via="小吴"`（写 extra 并渲染）；放不下/超 `max_candidates` 被截的候选记 `NearMiss`（不改结构）：`Reason="ambiguous_alias"`、`ID=规范化别名`、`Text=候选 id/名字的截断 JSON`，供 trace 与 debug 排查；补 trace 测试。

### 6.3 配置（统一到顶层 `person:`，不新增 `retrieval.person`）

```yaml
person:
  loop_max_iterations: 8   # 人物决策循环最大轮数
  topic_dedupe_sim: 0.85   # 自造 topic 与已有 topic 余弦≥此值归并
  max_cards: 5             # 单条消息最多注入人物卡（含歧义候选）
  max_candidates: 3        # 单个别名歧义时最多候选数
  inject_facts: 3          # 注入的最近 facts 条数
  inject_budget_chars: 6000        # 小资源区 person 块总预算（rune）；超限按 §6.2 顺序裁剪
  fact_quote_max_chars: 200        # 注入/extra 里 fact quote 截断长度（rune；完整原文用 person.facts）
  summary_max_runes: 1200          # summary 硬上限（写入校验 + 注入/extra 渲染截断同源）
  summary_min_chars: 200           # 超预算裁剪 summary 时头部最小保留
  summary_input_facts: 30          # 摘要重写输入最多带最近 N 条 active facts
  summary_input_max_runes: 8000    # 摘要重写输入总长上限（rune，超限从最旧 facts 丢）
  core_relations_max: 12           # system 前缀 <core_relations> 最多行数
  facts_page_size: 20      # person.facts 默认分页大小（上限 50）
  max_snapshot_people: 8   # checkpoint resource_extra 里最多保留多少人（最久未注入先淘汰）
```

> **这些数字是用户体验旋钮**：注入人和事是核心体验，默认值只是起点，后续可按 trace/报告调整；全部走 `person.*` 配置，不散落硬编码。schema 校验边界（`name≤64`、别名 2–32、`relation≤128`、存储 `quote≤2000`、`facts_page_size` 上限 50）保留为代码常量。`config.PersonConfig` 由调用方传入 `PersonSource` / `buildResourceInject` / `PersonRepo.ListCoreActive` / 摘要逻辑 / `person` 工具；`ctxresource` 的 `ValidateInject`/`ValidateSnapshot` 用固定 schema 常量校验（不读配置），仅 `RenderInject` 的防御性截断由调用方传入 `summary_max_runes`/`fact_quote_max_chars` 当前值。

`internal/config/config.go` 新 `PersonConfig`：`merge()` 合并、默认值段补全、`validate()` 校验（>0 / 0<sim≤1 / `summary_min_chars ≤ summary_max_runes` / **`summary_max_runes ≤ SchemaSummaryMaxRunes(4000)`、`fact_quote_max_chars ≤ SchemaFactQuoteMaxRunes(2000)`、`facts_page_size ≤ 50`**，超 schema 硬上限报错避免写路径生成 ValidateInject 必拒的条目）；`conf/config.yaml` 补默认值；`config_test` 补每个 key 的默认值/越界/merge 断言。

### 6.4 与检索/主循环的接线（关键）

现状两处会让 `PersonSource` 不生效，必须一并改：

1. **`ctxflow/retriever.go`**：现在 `opts.Embedding` 为空直接 `return &RetrieveResult{}, nil`。改为新增可选接口 `type EmbeddingFreeSource interface{ EmbeddingFree() bool }`；`Retrieve` 不再整体早退——当 `len(opts.Embedding)==0` 时只跑 `EmbeddingFree` 源（其余源跳过），并照常汇总 trace / NearMiss；有 embedding 时全部跑。
2. **`orchestrator.go` / `orchestrator_context.go` / `resource_inject.go`**：
   - `SkipRetrieval`（短输入等）或 embed 失败（`queryVec` 为空）时，仍以 `Embedding=nil` 调 `ctxflow.Retrieve`（因此只跑 `PersonSource`）；
   - `buildUserMessage` 保持现状（formatter 只收 datetime/notice，小资源区统一由 `buildResourceInject` + `applyResourceInject` 产出）；**`buildResourceInject` 增加 person 分支**：从 `retrieveResult.Packets[ctxflow.TypePerson]` 生成 `KindPerson` entries，和 events/memories 一起经过 `filterInjectAgainstSnapshot`（§6.6.5）→ `NormalizeInject`；`applyResourceInject` / `RenderInject` 无需特判（person 行渲染后 `<resource_zone>` 非空，extra 照常落库）；
   - 不再把 `TypePerson` 合入 formatter `packets`；`PersonMeta` 不再有 `Order`；补 `buildResourceInject`/`applyResourceInject` 测试：person-only、person+memory 混合、checkpoint 快照去重（过滤后不落 extra）、embed 失败/SkipRetrieval 时仍注入、system prompt 字节不变；
3. **`main_loop_tools.go`**：`mainLoopServerTools` 加 `"record_person"`、`"person"`（请求体下发 + 执行级 `mainLoopAllowsServerTool` 放行）；
4. **`orchestrator_react.go`**：无痕 `ephemeralToolExcludes` 追加 `"record_person"`（`person` 只读保留）；
5. **消息 id 透传**：`tool.ExecuteContext`（`internal/tool/tool.go`）新增 `UserMsgID string`，在 `orchestrator_tools.go` 构造工具执行上下文时从 `state.userMsgID` 填入；`record_person` 把它放进 `RecordInline(..., userMsgID, candidate)`，`add_fact`/`replace_fact` 落 `source_id` 与 `said_at`（后台/回放无此值即空串 + `Warn`）；
6. 补测试：`main_loop_tools_test.go` 断言两工具在白名单与执行级放行；`orchestrator_ephemeral_test.go` 断言无痕隐藏 `record_person`；`orchestrator_tools` 测试 `ExecuteContext.UserMsgID` 透传到 `ExecuteContext`（`record_person` 落库 `source_id` 等于当前 user 消息 id）。

### 6.5 重放、compaction 摘要、批注回复的预期行为

- 当前 user 消息的小资源区（含 person 行）写入 `XMLContext` 并随 `envelope_v=1` 冻结：历史重放保留发送时字节，不重算 `PersonSource`；
- compaction **摘要输入**走现有归一化（`BuildMessagesForSummary` / `normalizeCompactionSnapshotUser`）：`<resource_zone>`（含 person 行）只属当前 user 消息注入，**不抄进摘要正文**（归一化只取用户原文）；补 compaction golden 测试确认 person 内容不泄漏进摘要；但人物卡会经 `resource_inject(kind=person)` 进入 checkpoint 的集中资源快照（§6.6），压缩后仍可用（不依赖摘要正文）；
- 压缩后 system 资源前缀出现 `<people>` 块（由 `RenderSystemResources` 渲染快照 `People`），当前 user 小资源区仍是 `<resource_zone>` 的 `- p:` 行；两处并存但来源单一：前者是快照 `People`，后者是本轮命中且未被快照去重的 `InjectEntry(KindPerson)`；
- `person` 只读工具注册后会被 `ReadOnlyToolDefinitions()` 自动带入批注回复（`annotation_reply.go`）与 plan 请求体：这是预期（只读无副作用、同用户作用域、只认 active 卡）；`record_person` 不进只读集，plan 写被拦截；`person` 不下发给客户端 tool。若后续要屏蔽批注回复再按 `stripToolsPushCard` 同类处理，v1 不加；**worker retrieval 组不给 `person`，`unified_search` 不加 person 域**（v1 简单快速版，人物走名字精确命中注入 + 专用 `person` 工具）。
- **代词 / 跨轮边界（v1 明确不做指代解析）**：`PersonSource` 只匹配当前 user 消息原文里的名字/别名，不解析「他/她/那人/我弟」等代词；纯代词且从未命中过的人**不注入**（预期行为，不是 bug）。代词轮依赖：① 最近未压缩历史消息里的名字/别名；② compaction 后 checkpoint `<people>` 快照（只含压缩时命中过的人，下次压缩前不刷新/不新增；无法提供 facts，细节用 `person.get/facts`）。不为此新增 prompt 规则（`ambiguous_via` 已有「判不了就反问/查详情」口径）；精细指代/精细化留后续版本。

**核心关系常驻块接线**：`PromptResourceProvider` 构造补 `CoreRelationLoader`；`appinit` 把 `PersonRepo` 传入；`MergeSnapshotsForSystem` fresh 优先；主 `Build` 资源加载失败走现有降级（Warn + 跳过资源），不阻断聊天。

**无痕会话与「普通转无痕」清理**
- **无痕会话读/注入**：允许 `PersonSource` 注入已有 active 人物卡（对齐现有 memory/profile/events 注入现状）；写入口照旧拒 + 隐藏 `record_person`；`forgotten`/`merged` 卡不注入。
- **销毁清理（`EphemeralDestroyer.BeginDestroy`）**：抽 `purgePersonFacts(scope)` 在 `BeginDestroy` 与 Stage B `RunPurge`（`FinishPurge` 删会话行之前）**各调一次**；在现有 scope（本会话 + 子会话/fork）内按 `person_facts.source_conv_id IN scope` **硬删**该会话产生的事实（不标 `removed`；profile/message 来源/无 `source_conv_id` 的不在范围，build memory 来源已带 `source_conv_id`，旧数据残留同记忆 forward-only 口径）；**失败处理**：DB 错误或 `withPersonUserLock` 拿锁超时 → `Warn` 并在 Stage B 重试（同 `purgeMemories` 口径），重试耗尽才 `Error` 列残留（Stage B 在删会话行前仍能按 scope 回溯）；**顺序**：先完成硬删并 `SchedulePurge` 入队确保 Stage B 重试兜底，再做摘要 best-effort 重算；删除成功后收集 `distinct person_id`，对仍 `active` 的受影响卡做**同步 best-effort 摘要重算**（显式 `context.WithTimeout` 30s、不建延迟任务、不重试队列；硬删失败未完成前不触发）：
  - 拿 `withPersonUserLock`，**重读最新卡与剩余 active facts**（不信任销毁前快照；facts 上限放宽到全量，极端大按总 rune 截断并 `Warn`）；用 §5.3 隐私清理摘要变体；不把被删 quote 喂给 LLM；
  - 成功 → 覆盖 summary（校验非空或合法空、≤`person.summary_max_runes`）；失败/超时/超限/输出坏 → 只 `Warn` 一次、**保留旧 summary、不清空整卡**、重算流程不重试、销毁流程不因它失败；峰算前/失败后旧摘要可能仍带被删事实片段，列为已知残留；
  - `merged`/`forgotten` 卡跳过；多张受影响卡逐卡处理（按 `person_id` 去重），一张失败不影响其它；
  - aliases/主名以及该会话新建整卡的 `relation/is_core` 等字段不由该会话逐字段溯源（v1 残留，同记忆残留口径）；`source_conv_id` 在 `add_fact`/`replace_fact`/`create_person` 落当前 `ExecuteContext.ConvID`（空则 NULL）；build memory 来源落来源记忆的 `source_conv_id`。

### 6.6 压缩与集中资源快照（`resource_extra` 接入 `kind=person`）

目的：压缩会丢掉旧消息（包括旧消息小资源区里的 `- p:` 行），但聊过的人不能丢——否则压缩后用户只说「他/她」就接不上。

1. **写入与 schema**：命中的 active 卡（含歧义候选，带 `ambiguous_via`）作为 `KindPerson` 条目写入该条消息 `message.extra.resource_inject`（与 event/memory 同一份 extra）：
   ```json
   {"kind":"person","reason":"person_match","person":{"id":"p_…","name":"常勇","circle":"家人","relation":"CJ（常姣）的弟弟","summary":"…","updated_at":"2026-12-27T05:16:42.000Z","ambiguous_via":"小吴"},"person_facts":[{"date":"…","topic":"家庭","quote":"…"}]}
   ```
   - **`NormalizeInject` 增加 person 分支**（深拷贝 + 同 id 去重）、**`CloneInject` 拷贝 `Person`/`PersonFacts`**——落库链路 `buildResourceInject → SetResourceInject → ParseInject` 全走 `NormalizeInject`，漏了会被静默丢掉；
   - `ValidateInject`（读/写路径）按**固定 schema 硬上限常量**校验，不读运行配置：kind/reason 白名单、`Person.ID/Name` 非空、字段长度（name≤64/relation≤128/circle 枚举/`summary≤SchemaSummaryMaxRunes=4000`/`ambiguous_via≤32 rune 可选`/`PersonFactBrief.Quote≤SchemaFactQuoteMaxRunes=2000`）、`PersonFacts` 条目 date/topic/quote 非空；**`NormalizeInject` 先于 `ValidateInject`**（入口统一 Normalize → Validate，重复 person id 在 Normalize 去重、Validate 不因重复报错）；调用方清单补 `ParseInject`/`GetResourceInject`（`msg_extra.go` `ReadMsgExtra`/`SetResourceInject`）/`orchestrator_context.go`/`RenderInject`/`ValidateSnapshot`；
   - **配置上限只在写路径与渲染侧生效**：`buildResourceInject` 写 extra 前按 `person.summary_max_runes` / `person.fact_quote_max_chars` 截断（写路径超 schema 硬上限才拒绝）；`RenderInject` 渲染时按调用方传入的当前配置值做防御性截断（只影响渲染文本，不改已存 extra，避免调小配置让历史消息解析失败→compaction 跳过整条丢 event/memory）；`UpdatedAt` 用 **UTC RFC3339 毫秒**（`2006-01-02T15:04:05.000Z`，与 `people.updated_at` datetime(3) 对齐，不用秒精度）；
2. **合并进快照**：`Snapshot` 加 `People []Person`；`MergeInjectIntoSnapshot` 增加 person 分支：按 `person_id` upsert——同 id 已有条目**移出旧位置并追加到末尾**（move-to-end，数组顺序即「最近提及顺序」，不另存 Seq）；`PersonFacts` 不进快照（快照只存 `Person` 本体）；**`AmbiguousVia` 进快照时清空**（仅当轮提示）；`CloneSnapshot` 深拷贝 `People`；**`MergeSnapshotsForSystem` 合并 `People`**（`promptbuilder/builder.go` 用 fresh + checkpoint 合并；不合并则 checkpoint 的 People 永远进不了 system 前缀）；`SortSnapshot` **不对 People 排序**（保持数组顺序）；`ValidateSnapshot` 校验 People 非空/长度/重复 id。
3. **裁剪**：`CapSnapshot` 增加人物配额 `person.max_snapshot_people`（默认 8，**淘汰数组头部最久未提及的条目**，由 `compaction_resource.go` 传入 `CapConfig`）并计入 `MaxRunes` 总预算；`CapStats`（非 `Stats`）加 `PeopleDropped`；`trimOnceForRunes` 加 People 分支——预算超限时在 events/memories 之后、profile 之前从数组头部逐条淘汰 People 直到满足预算（不提前 break 保留全部 People）；裁剪/合并日志补 `people=` 与 `people_dropped=`。
4. **渲染回后续轮**：`RenderSystemResources` 在 profile/events/memories 之后追加 `<people>` 块（**固定纯行格式，无属性/子标签**：每行 `p:<id> <name>[<circle>] <relation>: <summary>`，各字段过 `compactLine`（`& < >` 转义、换行折空格），空 circle/relation/summary 省略对应段；`People` 为空时不输出该块）；只渲染 `name/circle/relation/summary`，不带 facts/aliases（facts 用 `person.get/facts` 查）；compaction 后 checkpoint `resource_extra` 随 system 资源前缀渲染，后续轮不依赖再提名字；`People` 为空时渲染结果与现在逐字节一致（不改老 snapshot/golden 输出）；两次压缩之间 system 前缀保持字节稳定。例：
   ```xml
   <people>
   p:p_常勇 常勇[家人] CJ（常姣）的弟弟: 常勇是 CJ（常姣）的弟弟，乐乐的爱人、小安泽的爸爸。…
   </people>
   ```
5. **当前消息去重（统一在 `filterInjectAgainstSnapshot` 一个地方）**：
   - `filterInjectAgainstSnapshot` 增加 person 分支：checkpoint 快照 `People` 有同 `person_id` 且快照 `UpdatedAt` **不早于**当前卡 `updated_at`（两侧都按 UTC 毫秒 `2006-01-02T15:04:05.000Z` 解析比较，不用字符串字典序；相等算不旧）→ 从 inject 条目中**过滤掉该 person 条目**（不写 extra、不渲染）；若卡在压缩后更新（当前卡更新）→ 保留条目，当轮照常渲染/写 extra，下一次压缩刷新快照；快照只有 People 时也要执行判断（修正原 `len(visible)==0` 早退，不能因无 event/memory 可见就跳过）；
   - **`UpdatedAt` 空串/解析失败/精度不足**：按「不旧」处理——**保留注入**（宁可重复展示也不误删）并记一次 `Warn`；毫秒精度对齐 `people.updated_at datetime(3)`，同毫秒更新视为未更新（单次写入串行，可接受）；补坏值/空串/时区/毫秒边界单测；
   - **不需要任何「透传刷新条目」或 packets 过滤 helper**：小资源区的 XML 与 extra 都来自过滤后的同一个 `Inject`；被快照去重的人不写 extra；若它某天被淘汰出快照，下次提到名字会重新命中并重新进 extra；歧义候选与其它命中一样写 extra，去重同样只按 person id/`UpdatedAt` 判断；
   - **顺序/淘汰口径随之修正**：`People` 数组顺序是「最近一次**未被去重**地写入快照的顺序」，被去重轮不刷新位置（可能比其它卡更早被淘汰，之后再命中重新写入）；被去重轮当轮 model 只从 system `<people>` 看到 summary（无 facts），需要细节用 `person.get/facts`；
   - `ctxflow`/formatter/`peopleBlock`/`buildUserMessage` 均无 person 特判。
6. **持久化与可见渲染不拆**：`RenderInject` 增加 person 行分支后，person-only 消息也会产出非空 `<resource_zone>`，`applyResourceInject` 的现有 Validate→RenderInject→SetResourceInject 流程原样工作（不再有 §6.6 旧版「person-only 提前 return」问题）。
7. **兼容与发布**：`Snapshot.V` 仍为 v1，可选字段 `People`（`omitempty`），新版本能解析无 `People` 的旧快照；**但旧二进制对 `ValidateInject` 未知 kind 是整包报错、旧 `Snapshot` 重写会丢 `People`，不支持滚动发布**——发布方式沿用现有单实例停机重启（停旧起新，确认无旧实例跑 compaction/处理请求），不承诺新旧二进制并存；发布说明写明。
8. **纯扫描不查 DB 补齐（但 system 注入前按 active 过滤）**：`buildCompactionResourceSnapshot` 继续只扫 `message.extra.resource_inject`（person 条目已随消息落 extra），不按消息查 DB；但 **`forgotten`/`merged`/已删卡不得经旧 checkpoint 的 `People` 继续渲染**：
   - `PromptResourceProvider.BuildDefault` 每轮加载当前用户 active person id 集合（`PersonRepo.ListActivePersonIDs(ctx,userID)`，轻查询）放进 fresh `Snapshot.ActivePersonIDs`（`json:"-"` 仅内存字段，不落 checkpoint）并置 `ActivePersonIDsLoaded=true`（**nil/未加载语义 = 跳过过滤；非 nil 已加载（含空集）= 严格过滤**，空集会把全部 People 滤掉——不得用 nil 代表空集）；
   - **过滤唯一落点 = `ctxresource.MergeSnapshotsForSystem`**（内部用纯函数 `FilterActivePeople`）：fresh 已加载 active 集合→过滤 checkpoint `People` 非 active（forgotten/merged/缺失）并记 `people_hidden_dropped`；`ActivePersonIDsLoaded=false`（nil/未加载：测试 stub/降级）→ 跳过过滤、保留 People；`CoreRelations` 仍 fresh 优先；
   - compaction 的 `inherit=true` 路径基线来自 `ParseSnapshot(prev)`（`json:"-"` 无 active 集合）：`compaction_resource.go` 在合并/裁剪/落盘前显式调 `PersonRepo.ListActivePersonIDs(ctx,userID)` 设置 `ActivePersonIDs`+`ActivePersonIDsLoaded=true`，再调同一 `FilterActivePeople`；落盘前 `CoreRelations=nil`；
   - 补测试：`ActivePersonIDsLoaded=false` 跳过过滤；空集已加载滤光所有 People；子集只保留 active；卡 `forget_person`/`merge_person` 后旧会话 checkpoint 的 `People` 不再出现在 system `<people>`（同名重新建 active 卡按新 id）；`inherit=true` 压缩路径同样过滤。

---

### 6.7 核心关系常驻注入（`<core_relations>`）

1. **来源与标记**：`people.is_core=1 AND status=active`（`forgotten`/`merged` 排除）；`is_core` 在 `create_person`/`update_person` 由决策循环按关系语义标注（配偶/恋人/父母/子女/兄弟姐妹及配偶直系近亲），build 两类 seed 统一按关系语义标注，`merge_person` 取 OR、`forget_person` 置 0、改 relation 重判；同一行内字段，无第二份存储（不做 profile 双写）。
2. **每轮加载**：`PromptResourceProvider` 注入窄接口 `CoreRelationLoader`（`ListCoreActive(ctx, userID, limit)`，由 `*service.PersonRepo` 实现；必需依赖为 nil 直接 panic，`appinit` 装配传入）；上限取 `person.core_relations_max`（默认 12）；`BuildDefault` 在 profile 之后加载，排序 `COALESCE(last_mentioned_at, updated_at) DESC, id DESC`；错误按 profile 同口径 `fmt.Errorf` 返回（主 `Build` 降级跳过资源并 `Warn`，`BuildDefault` 严格返回错误）。
3. **schema 与渲染**：`ctxresource.Snapshot` 新增 `CoreRelations []CoreRelation{ID,Name,Circle,Relation}`（`omitempty`；`CloneSnapshot` 深拷贝、`ValidateSnapshot` 校验 ID/Name 非空与长度上限，`SortSnapshot` 保持数组顺序不重排）；`MergeSnapshotsForSystem` 的 `CoreRelations` **一律取 fresh**（忽略 checkpoint 旧值）；`RenderSystemResources` 在 `</profile>` 后、`<events>` 前渲染：
   ```xml
   <core_relations>
   p:p_cj CJ[伴侣] 用户的妻子
   </core_relations>
   ```
   每行 `p:<id> <name>[<circle>] <relation>`（过 `compactLine` 转义 `& < >`，空 circle/relation 省略对应段；不带 summary/facts/aliases）；`CoreRelations` 为空时不输出该块、与原输出逐字节一致；**绝不进 checkpoint `resource_extra`**：compaction 的所有路径（`DefaultResourceSnapshotForCompaction` 取基线后、`buildCompactionResourceSnapshot` 合并后）在 `CapSnapshot`/`MarshalSnapshot` 写入前强制 `CoreRelations=nil`，`CapSnapshot` 的 rune 统计/裁剪不计 `CoreRelations`（它只属 system 前缀实时渲染）；golden 断言 `resource_extra` JSON 无 `core_relations` 键；`Snapshot.ActivePersonIDs` 也 `json:"-"` 不持久化。
4. **缓存与成本**：核心关系改动（改 relation/is_core、忘掉、合并）会使 system 前缀变化并失效该会话前缀缓存——低频可接受；上限 12 行固定小开销。
5. **提示词**：`personRule` 来源口径说明 `<core_relations>` 常驻行（`id` 可直接 `person.get`）；**不新增**按关系词（老婆/爸妈等）`person.search` 的规则。

---

## 7. topic 机制

- 种子枚举（D11）落库时写 `person_topics(is_seed=1)` + embedding；首写某用户时惰性补齐，`ON CONFLICT DO NOTHING`；
- 写入 fact 时模型可给枚举值或自造词；保存前 `normalizePersonTopic(ctx, userID, raw)`：
  1. 规范化文本（trim/小写比较），与已有 topic 名完全相等 → 直接用；
  2. 否则 embed（复用现有 embedder）；**embed 失败 → 保留原词（截断到 32 rune，空则 `其它`）+ 打一次 `Warn`**，不阻断 fact 写入；与用户 `person_topics` 全部条目算余弦，最大相似度 ≥ `person.topic_dedupe_sim`（默认 0.85）→ 复用该 topic 名；
  3. 否则新建 `person_topics` 行（raw 归一名作新 topic 名，限制 ≤32 rune，超长截断）；
- 空 topic → `其它`；fact 上只存归并后的 `topic` 字符串；
- 测试：同义 topic 归并、阈值边界、空 topic、超长截断、embed 失败降级、种子初始化幂等。

---

## 8. 统一构建工具 `cmd/person-build`（profile 种子 + MiniReAct 补全 + 对比 + 可回滚）

> 一个命令覆盖原「迁移 + 回填」两件事：profile 出种子人物（**机械可校验的零遗漏**），逐人 MiniReAct 在 memory / events / 消息里补全，支持 profile-only 基线与 enrich 对比，所有写入带 manifest 可回滚。

### 8.1 命令、模式矩阵与护栏

```
APP_ENV=prod go run ./cmd/person-build                                    # 默认 compare dry-run
APP_ENV=prod go run ./cmd/person-build --mode profile-only                # dry-run 基线
APP_ENV=prod go run ./cmd/person-build --mode enrich                      # dry-run 补全结果
APP_ENV=prod go run ./cmd/person-build --mode profile-only --write        # 写基线
APP_ENV=prod go run ./cmd/person-build --mode enrich --write              # 写补全版
    [--user <user_id>] [--budget-tokens N] [--report <path>]   # --budget-tokens 默认 1,000,000，必须 >0
APP_ENV=prod go run ./cmd/person-build --list-runs
APP_ENV=prod go run ./cmd/person-build --rollback <run-id>                # 或 --rollback-batch <batch-id>
APP_ENV=prod go run ./cmd/person-build --discover [--user <id>] [--budget-tokens N] [--report <path>]  # v2 发现报告（只读只报告）
```

| 参数组合 | 行为 |
|---|---|
| 无 `--write`、无 `--mode` | 默认 `compare` dry-run：跑 A/B/C，输出 profile-only vs enrich 差异；**零写库** |
| `--mode profile-only`（无 `--write`） | 只跑 A + profile-only 摘要；不跑 Phase B；只打报告 |
| `--mode enrich`（无 `--write`） | 跑 A/B/C；输出 enrich 结果 + `needs_review` 清单 |
| `--mode profile-only --write` | 写基线卡（不跑 Phase B） |
| `--mode enrich --write` | 写 enrich（只写 `accepted` facts，`needs_review` 不写） |
| `--write` 无合法 `--mode` / `--mode compare --write` / 与 `--rollback*` 混用 | 报错退出（非 0），不做任何写 |
| `--rollback <run-id>` / `--rollback-batch <batch-id>` | 仅回滚；与 `--mode/--write/--budget-tokens/--user/--list-runs` 互斥；可带 `--report` |
| `--list-runs` | 只列 run；与 `--mode/--write/--budget-tokens/--user/--rollback*/--discover` 互斥；可带 `--report` |
| `--discover` | v2 发现报告（只读）；可与 `--user/--budget-tokens/--report` 搭配；与 `--mode/--write`、`--rollback*`、`--list-runs` 互斥；prod 不做写保护（无写入，只调用 LLM + 读库）；报告 0600 |
| `--accept-from <report.json>` + `--accept <名字,...>` | 从 `--discover --report` 报告写卡；只接受 `class=strong` 候选，默认 dry-run，`--write` 才写（prod 需 `CONFIRM_PROD=yes`，走 build 写路径可 `--rollback`）；与 `--mode/--discover/--rollback*/--list-runs` 互斥，可与 `--user/--budget-tokens/--report/--write` 搭配；报告 0600；详见 §23 |
| `--report <path>` | 可与上述任一单模式搭配（0600 写 JSON）；`--report` 自身不改变行为 |

- **发布默认走 `--mode enrich --write`**：profile-only 只有姓名/关系/别名骨架（每人一两句），仅作 dry-run 对比基线、演练或极端预算受限时的显式选择；enrich 才去 memory/events/消息里补原话事实、摘要才够用（见 §8.3/§8.5）。
- **`GuardProdWrite` 覆盖 `--write`、`--rollback`、`--rollback-batch`**（prod 需 `CONFIRM_PROD=yes`），同 `cmd/profile-rebuild`；补测试；
- **用户选择**：`--user <id>` 显式；不带 `--user` 遍历 `UserRepo.ListAll` 中**至少有一条源 profile fact（`重要关系`/`家庭结构`）的用户**（报告打 user id，不硬编码账号）；`--rollback-batch` 按 batch_id 的 run 行逐用户处理；
- **报告**：stdout 人读；`--report <path>` 写 JSON，文件权限 **0600**（内容是原话/摘要等个人数据，文档注明不得放仓库或提交）；`--list-runs` 列 run id / batch_id / user / mode / status / 时间；
- **CLI 初始化**：`logging.Init` → `config.Load` → `idgen.Init` → DB → repos → `app.InitLLM`（`BgFlash`）→ embedder（topic 归并）→ `GuardProdWrite`；不启 server/cron/worker。

### 8.2 Phase A：profile 种子抽取（机械可校验的零遗漏门）

- 读源**直读 DB 字段名（不依赖 `ProfileFields`）**，并加载该用户源行映射 `{id, field, status, value}`；**种子只来自 profile，不从历史对话/记忆扫描新人物、不建卡、不报告候选**（历史的缺口靠后续聊天 `record_person` 自然补；v2 再做 `--discover`）：
  ```sql
  WHERE user_id = ? AND field IN ('重要关系','家庭结构')
    AND status IN ('active','outdated','pending') AND value <> ''
  ORDER BY field, created_at, id
  ```
- LLM 拆条目为 seed（`name`/`aliases`/`relation`/`circle`/`is_core`/`source_fact_ids`）；**拆名契约（代码机械校验，不靠模型自觉）**：
  - **别名只收真实叫法**：明显语音识别错字、同音误记、单次错别字不收（`add_candidate_alias` / seed 拆名均适用）；
  - **匹配口径**：token 规范化后与 seed 主名/alias 归一值**相等**（不是任意子串；如「CJ」不因「CJ的弟弟」子串误判）；匹配基准是 `source_fact_id` 对应 `value` 的原文；
  - `重要关系` 每条 fact：
    - 拆出 seed 时标 `is_core`：**两类 seed（`重要关系` 与 `家庭结构`）统一由 seed LLM 按关系语义判断 `is_core`，不再按字段固定**：配偶/恋人/父母/子女/兄弟姐妹及配偶直系近亲为 true；朋友/同事/前同事/一般熟人/朋友配偶等为 false；命中已有 active 卡时 `is_core = existing.is_core OR seed.is_core`（写入 `create_person(..., is_core)`/`update_person(..., is_core)`，变更记 `updated_people`）；非核心的泛关系不进 seed/仅报告；
    - 正常格式（含 `：`/`:`）：取前缀按 `、` / `，` / `,` 拆出姓名 token；姓名 token 括号内（全/半角）作为别名 token；每个姓名 token 必须匹配到恰好一个 seed；括号别名 token 未命中任何 seed 别名时，**仅当同一行已有姓名/别名 token 命中 seed**（说明该别名只是可选补充）才忽略（ASR 错字别名可不收录，不算 `coverage_missing`）；若整行没有任何可匹配 token、名字只写在括号里，仍按 `coverage_missing` 处理；
    - **无冒号/异常格式**（含无 `：` 的前缀描述如「我的老婆CJ」「CJ是妻子」等）：同样跑「称谓词 + 姓名」确定性扫描（见下）辅助；LLM 抽取后若仍无法唯一映射 → `unresolved` 进报告并阻断该用户**本次**写入（修正数据/别名后重跑，不硬猜、不永久阻塞）；
  - `家庭结构` 必须有**独立于 seed 的**机械扫描（防「LLM 漏抽具名 → `left_in_profile` 因不含已抽 seed 名而误放行」）：
    - 按标点切分句；称谓/角色词表（妻子、丈夫、老公、老婆、伴侣、爸爸、妈妈、父母、父亲、母亲、哥、弟、姐、妹、哥哥、弟弟、姐姐、妹妹、儿子、女儿、外婆、外公、爷爷、奶奶、朋友、同事、同学、老板等）后紧跟 1–4 个中英文字符 token（如「弟弟常勇」→「常勇」），或姓名 token 后跟称谓/亲属词（「CJ父母」「CJ的外婆」→「CJ」），以及括号内别名 token；
    - **非人名停用词过滤（防误拦纯无名结构）**：候选 token 命中停用词表（同住、在家、家里、一起、他们、自己、身体、那边、这边…）或含功能字/动词字（在/的/了/和/来/去/住/有/是/等/到/与/跟…）时不作为人名候选（如「CJ的外婆同住」中「外婆」后的「同住」被过滤，不抽 token）；停用词表放 `service` 常量并有单测；其余抽出的姓名/别名 token 必须匹配到 seed（归一值相等），否则 `coverage_missing`；
    - 每个 seed 的 `source_fact_ids` 必须全部存在于 loaded map，且 seed 主名/至少一个 alias 必须是其任一 `source_fact_id` 对应 `value` 的字面子串；否则 `unresolved`；
    - `left_in_profile` 只允许同时满足：不包含任何机械扫描出的姓名/别名 token、不含 `：`、不含括号别名、且不含「seed 名/alias」；否则 `coverage_missing`；**文档列举的三条纯无名样例（`CJ的外婆同住`、`CJ父母在西安东郊`、`有丈夫`）必须通过为 `left_in_profile` 不阻塞**；
  - **任何 `coverage_missing`/`unresolved` → dry-run 高亮；`--write` 对该用户整轮中止不写**（绝不因迁移丢人）；测试必须含反例「CJ父母在西安东郊，家中重心在其弟弟常勇」漏抽常勇 → 被机械扫描抓到并拦，以及上述三条纯无名样例放行；
- `家庭结构` 迁移：具名部分进 seed；混合条：新写一条无名 active fact（manifest 记 `created_profile_facts`）+ 原行置 `outdated`（manifest 记 `updated_profile_facts` before/after）；整条具名 → 原行 `outdated`（`updated_profile_facts`）；纯无名（CJ 的外婆同住 / CJ 父母在西安东郊 / 有丈夫）→ `left_in_profile` 不动；
- **outdated 重复折叠**：同 field + 归一化 value 相同的行折叠为同一 seed 簇、保留全部 `source_fact_ids` 并全部记为已覆盖；只迁一次 fact（`quote_hash` 去重）；仅有 outdated 代表行也迁；
- `pending` 行同样产 seed（不丢人），dry-run 报告标 `source_status=pending`；v1 不加置信度字段，用户后续可用纠正改；
- LLM 输出 schema 不合法/覆盖率不过 → 重试 1 次仍失败 → 该用户 `unresolved` 不写；发布窗口内避免 `profile_consolidate` 改写（§8.5 发布顺序）。
- **真实 dump 只读 dry-run 校准流程（词表/规则定稿前不开放 `--write`）**：
  - 先实现 Phase A + `--mode profile-only`（无 `--write`）；在 **dev MySQL 当前数据**上只读 dry-run（不连 prod、不写任何表）；报告 `--report` 写临时目录（0600，不入 git）；日志只打计数/原因，不写原话正文；
  - 报告给：源 fact 总数（`重要关系` / `家庭结构` 分开）、seed 数、`coverage_missing` / `unresolved` 数量与列表（`fact_id`、字段、原因、失败规则名；本地报告可带截断片段供人工看）、括号别名/称谓/前缀格式分布；同时跑反例回归（三条纯无名样例放行、常勇反例被抓）；
  - 迭代闭环：dry-run → 看 unresolved/coverage_missing → 补拆名规则/称谓词表/非人名停用词表 → 重跑；**每补一类真实形态就补一条脱敏合成 fixture 单测**（真实人名/原话不进仓库）；
  - **门槛**：当前 dump 上 `unresolved = 0` 且 `coverage_missing = 0` 后才启用 `--write`；遇到确实拆不了的异常条 → 列清单人工拍（设置页改/删该条，默认维持阻断不绕过）；
  - 校准后的词表/规则清单与最终数字（源 fact 数/seed 数）记进 `design.md` 尾部「校准记录」；只覆盖 Phase A profile 种子机械抽取（enrich 的检索窗口/上限归后续题）。

### 8.3 Phase B：逐人 MiniReAct 补全（仅 `enrich` 模式）

对每个 seed 跑小循环（按预扫描分档、每轮工具调用受限、受 `--budget-tokens` 全局约束），**只读检索 + 只写候选（不落库）**；工具输出在代码里截断（top K + 每项字符上限），不引入 `RawContent/Projector` 依赖：

- **数据偏斜应对（有人几十条事实、有人就一句）**：
  - **预扫描分档（确定性，不调 LLM）**：对每个 seed 用主名/别名在各源做一次计数（仅 count/取 top），标 `light`（≤5 命中）/`normal`/`heavy`（>30 命中，如 CJ）；
  - **公平顺序**：用户内 seeds 按预扫描命中数**从少到多**跑（先轻后重），全局预算耗尽不会饿死一堆轻卡；重卡吃不完留到加大预算重跑；
  - **分档上限**：`light` 自然早停（1–2 轮，不额外造事实/不凑字数）；`normal` 6 轮 / accepted ≤20；`heavy` 轮数上限 12 / accepted ≤60，优先「最新 20 条 + `before` 翻页补旧」；达上限报告标 `hit_limit`；
  - 稀疏卡（无命中/仅 profile 一句）summary 保持 1–2 句不硬凑；重度卡见下「滚动增量摘要」；
  - 报告按 seed 输出：预扫描命中估计、轮数、accepted facts 数、summary 长度、`hit_limit`/`budget_exhausted`、token 花费；
- **滚动增量摘要（重卡专用，模板不变）**：build 里活跃 facts 超过输入上限（`summary_input_facts` 默认 30 / `summary_input_max_runes` 默认 8000）时按时间分片滚动——每批 ≤`summary_input_facts` 条 / ≤`summary_input_max_runes` rune（默认 30/8000），`当前 summary + 该批 facts → 新 summary`（≤`summary_max_runes`），按旧→新顺序跑、最后一批保证近况最新；轻卡只有一批照旧一次生成；任一批失败保上一版 + `Warn`；受 `--budget-tokens` 硬中止。
- **范围与上限（v1 build 内部常量，后续可按需加 CLI flag）**：
  - **全历史检索，不设时间窗口**（人物事实跨多年，窗口会漏）；只做规范化名字/别名确定性关键词检索，不做向量/语义；
  - 全部**新→旧**排序（`said_at/created_at DESC, id DESC`），同人旧事实多轮查询/翻页补；
  - 单次工具返回上限：`search_memories` 默认/上限 20 条；`search_events` 默认/上限 20 条；`search_messages` 默认 20、上限 30 条（`before` 翻页）；`get_event` 摘要 + 关联 memories 最多 20 条；单条 quote/value 截断 **500 rune**、单次工具输出总字符 ≤**4000 rune**（超出截断 + 标记，计入工具返回文本）；
  - 每 seed：轮数/accepted 按上条分档上限；`needs_review` 候选最多 20 条；全局仍受 `--budget-tokens` 硬中止约束；
  - **`needs_review` v1 无人工复核工具/UI**：只出现在 `--report` JSON（0600）与 dry-run stdout，不落库；后续聊天纠正走在线 `record_person`；`--accept` 批量导入留 v2；
- 循环内工具：
  - `search_memories(keyword)`：名字/别名关键词 OR 检索（复用 `SearchMemoriesByCursor`，不走向量阈值）；**无痕排除下沉到共享 repo 查询**：`user_memories.source_conv_id` 非空且对应 `conversations.is_ephemeral=1` 的记忆在 SQL 层排除（`NOT EXISTS`/子查询，MySQL/SQLite 通用），`unified_search` 记忆域与 build 同时生效、不影响分页满页；
  - `search_events(keyword)`：**把 `internal/tool/event_query.go` 的未导出 `searchEventsByKeyword` 抽到 service/agent 共享函数并导出**，`event__search` 工具与 build 共用；不依赖 EventTool 的 embedder/pin 依赖；归属记忆/事件 keyword 检索同样在共享查询里排除无痕会话来源记忆，无任何非无痕记忆的事件跳过（无痕会话按现有契约不参与事件拼装）；`eventHitsFromModels`/`eventMemoryCounts`（`memory_count`）一并按同一口径排除无痕来源记忆（需同步改 `UserMemoryRepo.CountByEventIDs` 共享 count 层，补测试）；**只改 keyword 检索与 `memory_count` 计数口径，不改默认事件列表/unified_search 事件列表现有行为**（在测试与工具说明中写明范围）；
  - `get_event(event_id)`：`EventRepo.GetByID` + `MemRepo.ListByEventIDs`（组合、带上限、user 作用域）；`ListByEventIDs` 同样在共享查询层排除 `is_ephemeral=1` 会话来源记忆；
  - `search_messages(keyword, before?, limit?)`：**扩展现有 `MessageRepo.SearchMessagesByCursor`**：搜 `content OR original_content`、`role=user`、`is_sub_agent=0`、导出 before/cursor；**无痕排除做进共享 `buildMessageFilterQuery`**：新增 `conversations.is_ephemeral` 列（tinyint；AutoMigrate 加列，旧行由 `cmd/conversation-ephemeral-backfill` 按 Go 逐行解析 `extra` 回填，MySQL/SQLite 同一 backfill 逻辑；`UpdateEphemeral`/创建/无痕与普通互转时由单一 helper 用 `UpdateColumn`/map 显式写入含 false）并 `NOT EXISTS (SELECT 1 FROM conversations c WHERE c.id = messages.conversation_id AND c.is_ephemeral = 1)`；`unified_search` history、`message_search`、`person-build` 全部生效，同步更新工具说明与测试；活跃无痕会话 normal 消息也不得读到；
  - **无痕会话标记单一来源**：`conversations.is_ephemeral` 只由 `ConversationRepo` 的单一写 helper 从 `extra.Ephemeral` 派生（Create / Updates / SaveExtra / UpdateExtraField / UpdateEphemeral / fork 复制会话等所有写 `extra` 路径统一走 helper，**用 `UpdateColumn`/map 写确保 false 也落库**，禁止其它路径直接改 `extra.Ephemeral`）；历史行回填入口 `cmd/conversation-ephemeral-backfill`（幂等：按 Go 逐行解析 `extra`，与列不一致才更新；发布前先执行 + 部署后再跑一次），启动自检发现不一致打 `Error` 告警日志（不静默）；
  - `search_messages` 共享 `buildMessageFilterQuery` 用 `conversations.is_ephemeral` 过滤（见上）；测试覆盖全部写路径与两驱动；
  - `add_candidate_fact(quote, source_type, source_id, topic, said_at, event_id?)`：只进候选集；`quote` 白名单来源 = 用户消息原文（`original_content` 回退 `content`）/ `user_memories.memory_value` / profile fact value；**event summary 不得当 quote**（event 只用于带 `event_id` 或定位其归属 memory/消息）；`quote` 必须是该 `source_type+source_id` 源文本的连续子串，否则拒绝；源文本按 `(source_type,source_id)` 缓存批量取一次，禁止循环内逐条查库；
  - `add_candidate_alias(alias, source_type, source_id)`：仅允许来自用户消息原文（`source_type=message`）；`alias` 必须是该消息连续子串、**复用在线写入的同一个别名校验函数（§4.4：2–32 rune/泛称/停用表词/ASCII≥2 字母/规范化后 ≥2）**，且**同一消息内同时出现该 seed 的主名或已知 alias** → `accepted`，否则 `needs_review`；与其他卡别名冲突同样 `needs_review`；写卡时并入目标卡 `aliases`（记入 manifest `updated_people` before/after 可回滚）；
  - 结束（无更多证据）。
- 别名只取用户原文出现过的叫法；与 seed `relation` 冲突的只进 `needs_review`，不覆盖 seed；
- **防补错**：只用规范化名字/别名做确定性关键词检索（不做语义/代词推测）；`quote` 不含人名/别名的片段默认不采纳（除非同条含明确关系陈述 → `needs_review`）；每条候选带 `source_type/source_id/said_at/event_id` 进报告；
- 跳过无痕会话来源（按现有无痕判断），不采其消息/记忆。

### 8.4 Phase C：候选接收、摘要与对比

- **候选分类**：Phase B 每条候选（facts 与 aliases）标记：
  - `accepted`：quote/alias 命中该 seed 主名/别名（规范化）、来源在白名单、子串校验通过、不与 seed `relation` 冲突（alias 同消息共现且无别名冲突）；
  - `needs_review`：不含名字 token、与 seed 冲突、别名/人物归属歧义；
  - **`--write --mode enrich` 只写 `accepted`；`needs_review` 永不自动写入**（仅报告展示；v1 不提供 `--accept` 批量导入）；
- 种子按别名匹配现有卡：**命中多张卡 → 标 `needs_review` 并跳过该人写入**，不自动选卡/合并（构建工具比在线写入更保守；在线决策循环按 D12 自动判定）；命中单卡只追加事实，不改 relation；
- 两份卡对比：
  - `profile-only` = seed 字段 + profile 原文 quotes；
  - `enrich` = seed + `accepted` facts/别名（`quote_hash` 去重）；
- 两份各自生成人物词条式 `summary`（LLM，共用 §5.3 摘要模板：目标 200–400 字、硬上限 `person.summary_max_runes`（默认 1200）；失败/空/超限则该人跳过并报告，不写）；**命中已有卡时**：summary 输入必须包含现有卡 `summary` + 现有 active facts（按 §4.4 上限：最近 `summary_input_facts`（默认 30）条 / `summary_input_max_runes`（默认 8000）rune）+ 本轮 accepted 新增（叠加 seed 字段）；若本轮无新增 accepted fact/alias 且字段无变化 → **不重写已有 summary**（避免把旧信息洗掉）；重写则在报告标 `summary_overwritten`，manifest 记 `updated_people` before/after 可回滚；
- 报告按人展示：baseline 字段/facts 数、enriched 新增 facts（来源分布）、别名变化、summary diff、`needs_review`；可先 `--mode profile-only --write` 落基线，之后 `--mode enrich --write` 补全或回滚重来。

### 8.5 Phase D：落库、manifest、rollback、预算、发布顺序

**单用户事务边界（写死）**
1. 先把该用户 Phase A/B/C 计划与所有新 id（people/facts/run id）算完（LLM 调用在锁外）；
2. **获取 `withPersonUserLock` 后**：加载 before 快照（people/facts/topics/profile facts 完整行）；**在锁内重跑 seed→现有卡的别名匹配/冲突判定与落库计划**：若锁外期间线上 `record_person` 新建了同名/同别名卡，或目标卡命中状态与锁外计划不一致（新建→命中已有、命中已有→撞多卡等），**该人标 `needs_review` 并跳过写入，不写锁外基于旧计划生成的 summary/卡**（锁内不调 LLM；既有卡 summary 保持不动）；仅当重解析结果与计划一致才继续写；生成 manifest 的 before 部分；
3. 持有锁期间写备份文件（`ProfileBackupDir` 风格，JSON 含受影响表快照；失败整用户中止）；
4. **单用户单事务**：事务内先重读受影响行校验**当前 == before（canonical hash）**（不一致中止该用户，不覆盖在线修改）；插入 `person_build_runs`（status=`applied`）+ 写入全部数据（卡/事实/别名/summary/非种子 topic/profile 状态与重写 fact）；**写入后事务内回读受影响行生成 after 快照与 canonical hash** 并更新 run.manifest_json（同事务提交）；任何一步失败整用户回滚（含 run 行不落）；
5. 多用户逐个事务：成功用户各有 run 记录可单独回滚；失败用户继续其余用户，最终退出码非 0。

**canonical 行比较（避免 MySQL/SQLite 时间精度/时区误报）**
- 每张表固定字段清单（`people`/`person_facts`/`person_topics`/`user_profile_facts`）；`canonicalRowHash(row)` = sha256(按字段清单顺序序列化的 canonical JSON)：时间一律 `.UTC().Format("2006-01-02T15:04:05.000Z")`（毫秒精度，与 DATETIME(3) 对齐），nullable/空串归一为 null，JSON 字段（aliases）解析后归一序列化；
- manifest 存完整行快照（恢复用）+ after canonical hash（一致性检查用）；before hash 在锁内加载后计算；after hash 在事务内写入后**从 DB 回读**计算（吸掉驱动精度差异）；测试覆盖 MySQL/SQLite 两驱动与时间精度边界。

**写入规则**
- seed 按规范化主名/别名合并为卡；`profile-only` 只写 `source_type=profile`；`enrich` 写 profile + `accepted` memory/message facts（带 `memory_id/event_id`、`source_id`、`said_at`）；
- 幂等键 `(person_id, source_type, source_id, quote_hash)`；`person_facts` 冲突跳过；
- profile 变更：按 §8.2；新增/修改 `user_profile_facts` 走 repo（设 batch_id/source 等），恢复/直插走新增 `RestoreFactSnapshot`/`InsertFactSnapshot`（全字段快照，不走 reconcile）。

**manifest 内容（全部行完整 before/after 快照）**
- `created_people` / `created_facts`：id + 完整 after 行；`updated_people` / `updated_facts`：id + 完整 before/after；
- `created_person_topics`：仅 `is_seed=0` 的本次新建（**种子 topic 不记、不删**）；`created_profile_facts`：新增的无名重写 fact 完整 after；`updated_profile_facts`：完整 before/after（全字段：`batch_id/observed_at/last_seen_at/evidence_count/source_msg_id/source/invalidated_at/...`）；
- `source_important_relations`：build 读取的 `重要关系` 源行完整 before 快照（状态/字段；用于部署后启动 `MigrateLegacyFields` 把残留 active 行置 `outdated` 时的核对与恢复——`--rollback` 恢复这些行到 before 状态；**但部署后字段已从 `ProfileFields` 退役，API/注入按白名单不展示**，恢复可见需同时回退版本或临时把字段加回白名单；为防下次启动再次自动 retire，`MigrateLegacyFields` 按该用户**最近一条** `person_build_runs`（`created_at DESC`）状态判断：为 `rolled_back` 时跳过 `重要关系` 自动置 outdated（仅恢复的源行保持 before 状态）；之后有新 run `applied` 则恢复常规迁移；判定有单测）。

**`--rollback <run-id>` / `--rollback-batch <batch-id>`**
- 逐用户加锁 + 单用户事务；**一致性检查（任一冲突则该用户拒绝回滚并列冲突行，不静默跳过）**：
  - created person：当前 `status=active`、`merged_into` 为空、字段 == after；**不存在 manifest 之外的 `person_facts` 引用该 person_id**；**也不存在 manifest 之外的 `people` 行（任意状态）`merged_into = created_id`**（run 后别的卡被合并进它也会留悬挂引用 → 冲突）；
  - created/updated people/facts/profile facts：当前 canonical hash 必须 == manifest after hash（时间/空值按 §8.5 canonical 规则归一）；**目标行缺失（如被清理）判冲突，不重建**；
- 通过则逆操作：删本次 created facts → 删 created people；`created_person_topics`（仅 `is_seed=0`）**仅当用户表内无任何 `person_facts.topic` 仍引用该 topic 名时删除**（有引用则保留，幂等无害）；updated 行恢复 before 快照；profile 行恢复 before/删除 created 重写 fact；`source_important_relations` 行恢复 before 状态（若已被启动迁移置 `outdated` 则恢复 active 等原状态）；run 标 `rolled_back` + `rolled_back_at`；
- **部署后回滚语义**：`--rollback` 只恢复数据；`重要关系` 行虽可恢复 active，但新版本 `ProfileFields` 已删除该字段，API/注入仍不展示（白名单过滤）——要恢复线上可见必须同时回退新版本代码（旧版白名单含该字段）或临时加回白名单；文档写明此顺序；
- **`--rollback-batch`**：逐用户独立事务；冲突用户跳过列出，其余照滚，退出码非 0；重复 rollback 幂等（已 rolled_back 提示无操作）。

**预算与 Token 口径**
- **`--budget-tokens` 只作用于 `cmd/person-build` 这次一次性填充/补全命令**（不影响在线聊天/在线 `record_person` 成本）；默认 **1,000,000** tokens 安全帽（防循环/异常跑飞，可 `--budget-tokens N` 覆盖，必须 >0，非法报错退出；`--rollback*`/`--list-runs` 不接受 `--budget-tokens`）；覆盖整次调用的全部 LLM 调用（A 拆分 / B 逐人循环 / C 摘要，波谷跑 Flash 成本低，不细抠），token 取响应 usage（缺失用估算），每次 LLM 调用前检查剩余预算不足即停；报告分阶段 / 每 seed / 总量 token 与估算所需预算（dry-run 实测供参考；dry-run 本身也计预算）；
- 耗尽即硬中止：该用户尚未开事务则零写库；**dry-run 永远零写库，不持久化断点**；重跑用更大预算（`--write` 但尚未写入的同样重算；写入有幂等唯一键不重复落库，只是 token 重花；可用 `--user` 分批减小重跑粒度）；v1 不做断点续跑（§12 风险）；
- 预算耗尽前已完成的用户保留 run；未完成用户无 run/无写入；退出码非 0。

**发布顺序（规避 `profile_consolidate` 周重写竞态；`is_ephemeral` 回填在 build 前）**
1. 维护窗口：**停后台任务**（prod `server.disable_background_tasks: true` 重启或停服）并暂停/停止旧实例写入（或接受极短窗口、第 6 步收敛）；
2. 加列迁移：`conversations.is_ephemeral`（默认 0）+ 建人物表（迁移/AutoMigrate；旧代码不认新列无影响）；
3. 跑 `cmd/conversation-ephemeral-backfill`（幂等，从旧 `extra` 回填）——**必须在 `person-build` 之前完成**（build 的 `search_messages`/记忆/事件无痕排除依赖该列；build CLI 自检列存在且有 `extra` 不一致/未回填时直接报错退出，不静默按非无痕放行）；
4. 跑 `person-build`（默认 compare dry-run）→ 看报告 → **`person-build --mode enrich --write`**（发布默认；`profile-only --write` 仅显式选择）；enrich 才会补原话事实，profile-only 只有骨架；
5. 部署新版本：`重要关系` 从 `ProfileFields` 删除；`家庭结构` 的 `ExtractDesc/BriefDesc` 收窄为仅无名；`profile_consolidate.go` 的 `rewriteSkipFields` **永久**同时设 `"重要关系": true` 与 `"家庭结构": true`（有意取舍：周整合不再改写这两字段，防覆盖 build 结果/复活具名；`家庭结构` 的无名结构以后仅由增量提取维护；若未来恢复重写需先加具名保护逻辑）；`profilefield_test`/`profile_consolidate_test` 补断言；启动自检发现 `is_ephemeral` 与 `extra` 不一致打 `Error`；
6. 部署后**再跑一次 `cmd/conversation-ephemeral-backfill`**（幂等收敛旧代码窗口内切换无痕的差异）→ 再跑一次 `person-build --mode enrich --write`（幂等收敛窗口内新增具名条目）→ 恢复流量/后台任务；
- 窗口内若无法停后台：安排在周整合刚跑完后执行、部署后重跑兜底；build 写完后行又被整合改过时，旧 run 回滚按冲突处理（见上）；
- 未迁移无名结构继续留 profile；示例账号名仅文档说明，代码按查询到的 user 列表通用执行，不硬编码。

**运维约束（#12）**
- **`person_build_runs` 保留**：v1 不自动清理（runs 少，`--rollback` 依赖 manifest 完整 before/after 行快照；回滚后 run 行保留、status=`rolled_back`）；文档注明 manifest/报告是个人数据（0600），确认不再需要回滚后只能人工清理，v1 不加 prune 命令；
- **并发与锁**：MySQL `withPersonUserLock` 的 `GET_LOCK('person:<user_id>', 5)` 跨进程有效；第二个 CLI 拿锁超时 → 该用户标 `skipped_locked` 进报告、不写库，整次调用退出码非 0（其余用户照常跑完）；SQLite（test/local）只有进程内互斥，v1 仅单进程测试用，不支持两个 CLI 同时写本地库；
- **rollback 冲突手工指引（v1 不自动修）**：冲突用户拒绝覆盖并列出冲突清单（类型/表/行 id/期望 after hash/当前 hash/来源），其余用户照滚、退出码非 0；处理：① 先消除冲突来源——新 fact 引用 created person 的走聊天纠正/`remove_fact`；别的卡 `merged_into` 指向 created person 的先解决合并（v1 无 split，走运维/备份）；字段被改/行缺失用 DB 备份核对；② 处理完重跑同一 `--rollback <run-id>`（幂等）；③ 或放弃该用户回滚，用备份文件恢复；错误信息附文档路径。

### 8.6 v2 `--discover`（人物发现报告；v1 只读、只报告；写卡见 §23 `--accept-from/--accept`）

- **目标**：rollout 前历史补齐——找出反复出现、关系明确但从没进过规范 profile 种子的人（如常珍、任恒飞）；不追求全面召回，不建长期后台发现。后续长期入口仍是聊天 `record_person`。
- **源与分块**：只读 `user_memories`（按货真价实全历史分页，40 条/块）；events 由 memories 拼装，不作为独立证据重复计数；messages 噪声大 v1 不扫。用户选择：`--user` 显式；否则遍历至少 1 条记忆的用户。
- **LLM 抽取 + 机械校验**：prompt 输入 `<self>`（用户本人称呼/账号）、`<existing>`（active 卡姓名/别名）、若干 `<m id date topic>` 记忆原文；要求输出候选 `name/aliases/relation/quotes[{memory_id,quote}]`。代码校验：
  - quote 必须是对应本块记忆的逐字子串（≤`discoverQuoteMaxRunes` 截断后再校验）且含 name 或某 alias；每条候选至少 1 条 quote 含 name；同 memory 只留一条证据；
  - name 过 `ValidatePersonName` + 非 `IsPersonAliasStopWord` + 非 discover 泛称/角色表（医生/房东/班长/师兄/用户本人等）；alias 过 `ValidatePersonAlias`，主名/别名去重封顶；
  - 用户本人：profile `称呼/姓名/昵称` + CLI 传 username 进 `<self>` 并机械跳过（`self_skipped`）；已有 active 卡主名/别名机械跳过（`existing_skipped`）；
  - 跨块合并：主名/别名归一相等（或别名集有交集）合并同组，证据按 memory_id 去重，relation 取首个非空；聚合后 `coalesceDiscoverGroups` 兜底再并别名/主名重叠的组（证据多者为主名，别名并入）；
  - JSON 解析/调用失败重试 1 次，仍失败返回错误不静默；token 预算沿用 `budgetLLM`，耗尽保留 `ErrBudgetExhausted` 传播并退出非 0。
- **归并与裁决**（只读，不写业务表；无 `--write`/`--accept`）：
  - 已有卡近似匹配（候选聚合合并后、候选间昵称合并之后、候选间裁决之前；`existing_skipped` 按折叠后的组计；§22 起扩展为共享身份消解层）：exact（主名/别名归一相等）与 `prefix_nickname`（`小/老/阿/大` 完整前缀昵称如 老cj→CJ、称呼后缀如 常勇哥→常勇）**仅在命中卡 ID 唯一时确定性折叠**，多张卡共享同名/同 base 时保留候选 + note 不自动折；其余信号（edit_same_len / pinyin_same / short_nickname / edit_near / pinyin_near / pinyin_initials）生成疑似卡后**走 LLM 裁决**（按信号优先级→卡 ID 排序；same → 折叠，rule=`identity_llm` + signals；全部 false → 保留候选并对最多 3 张相似卡加 note；2 字名单字差/同音也进入疑似交 LLM，不再机械排除；不同人不再标 `conflict`）；命中折叠不再进候选，记 `folded_existing`（from/to/rule/signals/reason/mention_rows/evidence 摘要）；详见 `docs/design/people-identity-resolution/design.md`。
  - 候选间：主名/别名重叠先并（含 `merge` 补 `p.name`、`coalesceDiscoverGroups` 循环并尽）；前缀昵称确定性合并（小任幸→任幸，记 `folded_candidates` rule=`prefix_nickname`，别名/证据并入）；
  - 剩余疑似候选对（§22 起用共享身份消解层信号：拼音/编辑距离/昵称/首字母弱 hint；如 任星/任幸）由一次轻量 LLM 裁决（输入双方 name/aliases/relation/证据片段/已有卡 summary/identity_signals，输出 `{same,canonical,reason}`；解析失败重试 1 次、预算 sentinel 传播）：同人按 canonical/证据多者合并、错字变体不写进 aliases（记 `folded_candidates` rule=`identity_llm` + signals + reason）；不同人双方保留不折叠、不标 `conflict`（高召回疑似对多为无关近名；见 §22）；
  - 报告 JSON（stdout 摘要 + `--report` 0600）含每候选 `mentions/convs/days/aliases/relation/evidence/notes/conflicts`、`folded_existing`/`folded_candidates` 与过滤计数；排序 strong → conflict → weak，同类按证据数降序。
- **成功标准**：在当前 dump 上人工看报告——应覆盖已知缺口人物（常珍、任恒飞、任幸、刘思嘉、蔡明玉、赵培栋、乐乐、小安泽等），不出现用户本人/泛称角色/已有卡重复；强候选误报 0；token 成本明显低于 enrich 预算（实测见 §20）。是否把候选写入建卡另开一轮决定（v1 不接收写入）。

---

## 9. 改动面清单

| 区域 | 文件（新增/修改） |
|---|---|
| 模型 | `internal/model/person.go`（新：Person（含 `IsCore`）/PersonFact（含 `SourceConvID`）/PersonTopic/PersonBuildRun）；`internal/model/conversation.go` 加 `IsEphemeral` 列（AutoMigrate 加列；旧数据由 `cmd/conversation-ephemeral-backfill` 按 Go 逐行解析 `extra` 回填，MySQL/SQLite 同一 backfill 逻辑，不写迁移 SQL 文件） |
| Repo/Service | `internal/service/person_repo.go`（含 `forget_person` 落库：facts 标 removed + 清空 aliases/relation/circle/summary + is_core=0 + status=forgotten；`ListCoreActive(ctx,userID,limit)` 按 `is_core=1 AND status=active` 排序取前 N；`ListActivePersonIDs(ctx,userID)` 返回 active id 集合供快照过滤）、`person_fact_repo.go`（含 `DeleteBySourceConvs` 硬删并返回受影响 `distinct person_id`、按 `source_conv_id` 索引清理）、`person_topic_repo.go`、`person_limits.go`、`person_lock.go`、`person_build_run_repo.go`（新）+ 测试；`person_build.go`（种子拆分/契约覆盖校验/称谓停用词表/MiniReAct 编排/锁内重解析/canonicalRowHash/落库/rollback manifest/Guard 校验可测逻辑）；`internal/service/event_search.go`（新：从 `tool/event_query.go` 抽 `searchEventsByKeyword` 导出，tool 与 build 共用，测试结果一致）；`message_repo.go` 扩展 `SearchMessagesByCursor` 与共享 `buildMessageFilterQuery`（`content OR original_content`、role=user、is_sub_agent=0、before/cursor、**按 `conversations.is_ephemeral` 排除无痕会话**）+ 现有调用方 `unified_search_sources.go`/`message_search.go` 回归测试与工具说明更新；`user_memory_repo.go`/`event_repo.go`/`event_search.go` 共享查询层排除 `is_ephemeral=1` 会话来源记忆（`SearchMemoriesByCursor`/`ListByEventIDs`/`CountByEventIDs`/event keyword 检索，MySQL/SQLite 同 SQL）+ 测试；`conversation_repo.go`（单一写 helper 从 `extra` 派生 `is_ephemeral`：**用 `UpdateColumn`/map 显式写入（含 false 零值，禁止 `Updates(struct)` 跳过 false）**，覆盖 Create/Updates/SaveExtra/UpdateExtraField/UpdateEphemeral/fork；启动自检告警不一致）+ 测试；`cmd/conversation-ephemeral-backfill/`（幂等回填既有行，发布前执行 + 部署后收敛）；`user_profile_fact_repo.go` 增 `RestoreFactSnapshot`/`InsertFactSnapshot`（整行快照恢复/直插）+ 测试 |
| 工具 | `internal/tool/person.go`（只读 `person`，search/get/facts 委托 PersonRepo）、`record_person.go`（新，`RecordPersonRunner` 窄接口 + `SetRunner` 延迟接线，同 `record_memory`）、`record_memory.go`（`Description`/`Functions`/`Catalog().ShortDesc` 去掉「人物关系/关系」并指向 `record_person`）、`internal/tool/profile.go`（`Description`/`Catalog().ShortDesc` 去掉「重要关系」并同步说明 `家庭结构` 只写无名骨架；`tool/profile_test.go`、`worker_catalog_test.go` golden 更新）+ 测试；`internal/agent/retrieval/types.go`（`DescNotes`，`unified_search` 描述里的「人物关系」去掉并加 grep 断言） |
| 决策循环 | `internal/agent/person_loop*.go`（新，照 `record_loop*`，含 MiniReAct system prompt 与 summary 重写子 prompt 常量）；`record_loop*.go` 抽公共 `verifyInlineFacts`/`filterWrittenFacts`；`llmcost` 增 `SubRecordPerson` 子分类 + 测试 |
| 注入 | `internal/agent/retrieval/types.go`（`PersonMeta` 无 Order，含 `UpdatedAt`；`DescNotes` 去「人物关系」）、`person_source.go`（新）+ 测试；**`ctxflow` 新增 `TypePerson = "person"` 常量，定死新文件 `ctxflow/person_type.go`（仅常量，不加 `peopleBlock`、不进 `typeOrder`、不经过 `formatter.FormatUserMessage`；不动 `blocks.go`/`formatter.go` 分支）**；`ctxflow/retriever.go`（`EmbeddingFreeSource` + 组内排序跳过 TypePerson 保留顺序）+ 测试；`internal/agent/resource_provider.go`（`PromptResourceProvider` 注入 `CoreRelationLoader` 窄接口 + `PersonActiveLoader.ListActivePersonIDs` + `PersonConfig`，`BuildDefault` 在 profile 后加载 `ListCoreActive` 写 `Snapshot.CoreRelations`、写 `Snapshot.ActivePersonIDs`+`ActivePersonIDsLoaded=true`（均 `json:"-"`），错误按 profile 口径返回；签名变更连带 `context_cache_layout_test.go`/`sticky_resource_zone_test.go`/`compaction_resource_test.go` 构造点）+ 测试 |
| 主循环接线 | `internal/agent/orchestrator.go`（SkipRetrieval/embed 失败仍跑免 embed 源；`OrchestratorConfig`/`NewOrchestrator` 注入 `config.PersonConfig` 供 `buildResourceInject` 预算裁剪）、`orchestrator_context.go`（`buildResourceInject` 传入 `PersonConfig`；`applyResourceInject` 调 `RenderInject(inj, limits)` 传入当前 `summary_max_runes`/`fact_quote_max_chars` 截断值；`ParseInject`/`ReadMsgExtra` 走固定 schema 校验）、`resource_inject.go`（`buildResourceInject` 消费 Person packets 转 `KindPerson` entries + 预算裁剪/截断；`filterInjectAgainstSnapshot` 增加 person 分支、修正 `len(visible)==0` 早退）、`ctxresource/resource.go` 的 `RenderInject` 增加 person 行分支并改签名接 limits、`MergeSnapshotsForSystem` 内调 `FilterActivePeople` + `orchestrator_react.go`（`ephemeralToolExcludes` 加 `record_person`）、`main_loop_tools.go`（`mainLoopServerTools` 加 `person`/`record_person`）、`orchestrator_tools.go`（工具执行上下文填 `UserMsgID`）；`internal/tool/tool.go`（`ExecuteContext.UserMsgID` 字段）+ 对应测试 |
| 压缩资源快照 | `internal/agent/ctxresource/resource.go`（`KindPerson`/`ReasonPersonMatch`/`Person`/`PersonFactBrief`/`InjectEntry.Person`/`PersonFacts`/`Snapshot.People`/`CoreRelation`/`Snapshot.CoreRelations`/`Snapshot.ActivePersonIDs`+`ActivePersonIDsLoaded`(json:"-")/`ValidateInject`/`ValidateSnapshot`/`NormalizeInject`/`CloneInject`/`CloneSnapshot`/`MergeInjectIntoSnapshot`(忽略 PersonFacts)/`MergeSnapshotsForSystem`(People 合并+active 过滤；CoreRelations 一律 fresh 优先)/`CapSnapshot`/`trimOnceForRunes`/`CapStats.PeopleDropped`/`SortSnapshot`/`RenderSystemResources`(增加 `<people>` 与 `</profile>` 后 `<core_relations>` 块；CapSnapshot 排除 CoreRelations)/`RenderInject` 增加 person 行分支）+ `ctxresource/resource_test.go`；`internal/agent/compaction_resource.go`（传 `max_snapshot_people`/日志；`inherit=true` 路径显式调 `PersonRepo.ListActivePersonIDs` 设置 active 过滤、落盘前 `CoreRelations=nil`）+ `compaction_resource_test.go`；`internal/agent/orchestrator.go`/`orchestrator_context.go`（构造/持有 `PersonRepo` 以给 compaction 与 promptbuilder 提供 active ids） |
| 工具/装配 | `internal/appinit/agents.go`（PersonSource + PersonLoop runner 接线；`NewPromptResourceProvider` 传入 `PersonRepo` 作 `CoreRelationLoader`/`PersonActiveLoader` + `PersonConfig`；`EphemeralDestroyer` 注入新依赖 + 摘要重算器装配）、`tools.go`/`InitTools`（注册 `person`/`record_person`）；`internal/agent/ephemeral_destroyer.go`（注入 `PersonRepo`/`PersonFactRepo` + 窄摘要重算接口，必需依赖 nil panic；抽 `purgePersonFacts(scope)` 在 `BeginDestroy` 与 Stage B `RunPurge`（`FinishPurge` 删会话行之前）**各调一次**，失败 `Warn` 并在 Stage B 重试；`BeginDestroy` 内先硬删、`SchedulePurge` 之后再同步 best-effort 重算摘要（显式 `context.WithTimeout` 30s）：拿 `withPersonUserLock` 重读最新、放宽 facts 上限、隐私清理摘要变体、失败 `Warn` 保留旧值不清空、merged/forgotten 跳过）+ 测试 |
| 配置 | `internal/config/config.go`（`PersonConfig` merge/默认/校验）、`conf/config.yaml`（`person:` 段）+ `config_test` |
| Prompt | `internal/agent/promptbuilder/person_rule.go`（新：`personRule` + provider）、`builder.go`（`toolRules` 注册；Build 合并 `MergeSnapshotsForSystem`（内含 `FilterActivePeople`）+ 传配置截断；不另写 People 过滤）、`static.go`（`corePrinciples` 第 4 条去「人物关系」指向 `record_person`）、`memory_definition.go`（`MemoryDefinition` 去「人物关系」指向 `record_person`）、`builder_test.go`（含全仓 grep 断言旧文案残留在 `tool/record_memory.go`、`tool/profile.go`、`retrieval` 描述中均清除） |
| Profile | `internal/profilefield/profilefield.go`（`重要关系` 退役、`家庭结构` 改指引）+ `profilefield_test.go`；`internal/agent/profile_consolidate.go`（`rewriteSkipFields` **永久**跳过 `重要关系` 与 `家庭结构`，有意取舍见 §8.5）+ `profile_consolidate_test.go`；`internal/service/user_profile_fact_repo.go`（`MigrateLegacyFields` 按用户**最近一条** `person_build_runs` 为 `rolled_back` 时跳过 `重要关系` 重退，有新 `applied` run 则恢复常规迁移；**`person_build_runs` 表不存在/查询失败 → 按无 `rolled_back` 继续常规迁移并记 `Warn`（不阻断启动；现有只 AutoMigrate `UserProfileFact` 的测试不因缺表变红）**）+ 测试；`internal/tool/profile.go` 描述/ShortDesc 去「重要关系」+ golden |
| 构建/迁移 | `cmd/person-build/`（单命令薄入口：`--mode profile-only|enrich|compare`、`--write`、`--list-runs`、`--rollback`/`--rollback-batch`、`--budget-tokens`、`--report`（0600）、`--user`；初始化 logging/config/idgen/DB/repos/LLM(BgFlash)/embedder/GuardProdWrite（write+rollback+rollback-batch）；不启 server/cron/worker）；`internal/agent/person_build_enrich*.go`（逐人 MiniReAct 补全循环，闭包工具 `search_memories/search_events/get_event/search_messages/add_candidate_fact/add_candidate_alias`，工具输出代码截断不引入 RawContent/Projector）+ 测试；`llmcost` 增 `SubPersonBuild` 子分类（A/B/C 全部 LLM 调用标注） |
| 消息 debug（管理端） | 后端 `internal/controller/message_debug_handler.go`（`MessageDebugHandler` 注入 `*service.PersonRepo`，`lookupContent` 加 `case "person"`：**请求必须带 `message_id`（前端当前消息/选中项所属消息 id，`LookupResource`/`LookupResourcesBatch` person 项必填）；handler 按 `message_id` 查消息所属 `user_id`（不用 admin ctx 的 `user_id`，缺 `message_id` 返 400/不存在）、只认 `status=active`**（forgotten/merged 返回不存在）；先按 person id 查卡摘要，未命中按规范化别名搜 active 候选返摘要列表；`appinit/router.go` 构造接线）+ `handlers_batch2_test.go`/`message_debug_handler_test.go`；前端 `front-end/src/components/PromptXmlBlocks.vue`：**① 新增 `resource_zone` known branch**（行级解析 `#...` 事件行、`- m:` 记忆行、`- p:` 人物行 + 缩进 `- <date> · <topic>: <quote>` fact 行，配 block label/icon/tint；解析失败回落 generic 不丢内容）；**② 新增 `people` branch** 解析 system 快照纯行格式 `p:<id> <name>[<circle>] <relation>: <summary>`；`front-end/src/views/MessageDebugView.vue` 原始 XML 高亮正则白名单补 `resource_zone|people|person`；选中项展示 trace `ContextPacket.Text`（不额外查详情，120 字摘要可接受），丢弃项歧义 person 走 batch lookup |
| 文档 | 本文件；实施完在尾部追加 `## AGENTS.md 影响`（数据模型/工具表/配置 key，release 时统一写入 AGENTS.md）；**新规范（小资源区 → 压缩集中资源区）在 release 时补进 AGENTS.md「上下文治理」段**（见 §13） |

不触碰：`llm/` 适配层、客户端（Swift）、前端除消息 debug 外的页面、事件注入结构、检索阈值、`record_memory` 现有行为（仅抽公共校验函数）。

---

## 10. 测试与验收

- 单测：
  - repo CRUD/索引查询/幂等（唯一键冲突）、跨用户越权（get/update/add_fact/replace/remove/delete/merge 传别人 id 均不可见/拒绝）、用户锁（并发串行、超时、释放后可获取、连接复用不残留）；`merge_person` 唯一键冲突时保留卡行不动、被合并卡重复 fact 标 `removed`；`ExecuteContext.UserMsgID` 透传到 `source_id`/`said_at`；
  - 别名规范化与唯一性、泛称/单字/超长拒绝、aliases 原话子串校验；长度/数量常量边界；`person.facts` 游标分页（同 `said_at` tie-break）；
  - topic 归一（同义归并、阈值边界、空/超长、embed 失败降级、种子初始化幂等）；
  - facts 逐字校验（原话保留/非原话丢弃/convID 空丢弃）+ 决策循环写入侧 `filterWrittenFacts` 二次收口；
  - 摘要生成口径：同一模板常量三处共用（决策循环 / runner 兜底 / build）；`update_summary` 拒绝空白（**仅允许无 active facts 且无 relation 时写空串**）与 >`person.summary_max_runes`（默认 1200）并返回可纠错文案；同轮多次 last-write-wins；兜底触发条件（有实质变化且循环未调才调 LLM、无实质变化 0 次调用、用户纠正强制重写）；兜底输出空/超限/失败保旧 + Warn 一次不回滚；只有名字无信息的新卡不生成摘要；输入上限（`summary_input_facts` 默认 30 条 active facts、`summary_input_max_runes` 默认 8000 从最旧裁、`replaced/removed` 不进 facts）；summary 截断按配置值且多字节安全（测试改配置值参数化）；build enrich 输入含旧 summary+active facts、无新增不重写；summary 不回流成 fact；模板硬约束断言（第三人称/人物词条体/不字段复述/不编造/元话术禁止）；
  - 核心关系常驻（`§6.7`）：`PromptResourceProvider.BuildDefault` 加载 `is_core=1 AND status=active` 核心卡（`forgotten`/`merged`/非核心排除）、排序与 `core_relations_max`（默认 12）截断、错误按 profile 口径返回；`RenderSystemResources` 在 `</profile>` 后渲染 `<core_relations>` 纯行 `p:<id> <name>[<circle>] <relation>`（`compactLine` 转义、空字段省略、不含 summary/facts/aliases；空列表不输出块且旧 golden 字节不变）；`MergeSnapshotsForSystem` 的 `CoreRelations` 一律 fresh 优先（checkpoint 旧值不覆盖也不清空 fresh）；**compaction 基线/扫描写 checkpoint 前强制 `CoreRelations=nil`，`resource_extra` JSON 无 core_relations、CapSnapshot rune 不计它**；`SortSnapshot` 不重排、`CloneSnapshot` 深拷贝、`ValidateSnapshot` 校验 ID/Name/长度；`Snapshot.ActivePersonIDs` 仅内存 `json:"-"` + `ActivePersonIDsLoaded`（nil=跳过过滤、loaded 空集=滤光全部）；**checkpoint 旧 `People` 按 fresh active ids 过滤（forgotten/merged 剔除）且不落回 checkpoint（含 `inherit=true` 压缩路径显式加载 active）**；`is_core` 生命周期：`create_person`/`update_person` 标注、`merge_person` OR、`forget_person` 置 0、改 relation 重判；无核心关系时 system prompt 与旧版字节一致；`personRegistry`/装配传 nil 依赖 panic；
  - profile 退役落地、核心关系标注：`profilefield_test`：`重要关系` 不在白名单、`家庭结构` 保留且 `ExtractDesc/BriefDesc` 为只写无名骨架指引；`profile_test`：`GetProfile` 不返回 `重要关系` 且过滤其 active 行、`CreateFact` 对 `重要关系` 返回 400「未知画像字段」、`家庭结构` 手工增改放行；`MigrateLegacyFields`：`重要关系` active 行置 `outdated`（不物理删）、**用户最近一条 run 为 `rolled_back` 时跳过重退，之后有新 `applied` run 恢复常规迁移**、**`person_build_runs` 表缺失/查询错误按无 rolled_back 继续 + `Warn`（现有只迁 UserProfileFact 的测试不红）**；`profile_consolidate_test`：`rewriteSkipFields` 永久跳过 `重要关系` 与 `家庭结构`；build 读取按字段名直读不依赖白名单（含已置 outdated 行）；build 写卡两类 seed 统一按关系语义判定 `is_core`（不按字段固定）、命中已有卡 `is_core OR` 更新；`personRule` 来源口径断言含 `<core_relations>` 且**不含**按关系词 `person.search` 的规则；`tool/profile.go`/`record_memory.go`/`retrieval` 描述去旧词 golden 更新（grep 断言无残留「人物关系」）；
  - 决策循环动作（新建/追加/替换/删除事实/自动合并（证据明确）/证据不足不合并各留卡/同名带区分信息建第二张卡/撞名返候选循环纠错/轮数耗尽 `none` 不写/推断冲突内部收口不向用户确认）与 `llmcost` 子分类、RawContent 依赖；无 `needs_confirm` 返回值；改名 `new_name` 旧名入 aliases+撞名拒绝、`remove_aliases` 只校验在卡上、`remove_fact` 标 removed 并触发摘要兜底；用户事后纠正/否认合并的路径；
  - `PersonSource` 匹配（最长优先/span 消费/别名互相包含/ASCII 边界/2 字母 ASCII 匹配（1 字母不匹配）/全角小写/简繁不映射（残留用例）/停用表拒写别名/同人多别名去重且取首次位置/多处别名/唯一命中优先于歧义组/歧义组内排序（最近提及→更新→id）且排除已唯一命中的卡/max_candidates 与 max_cards 截断（每张歧义候选占 1 槽，放不下记 trace NearMiss 不挤掉唯一命中）/`person.search` 与注入共用 normalize/不写库/批量加载）；`EmbeddingFreeSource` 在 embedding 为空时仍执行；`SkipRetrieval`/embed 失败注入；单字主名被写入校验拒绝（`name` 2–64）；
  - 注入预算与裁剪（数字全部来自 `config.PersonConfig`，测试用不同配置值参数化证明无硬编码）：预算内不裁剪；超 `inject_budget_chars` 裁剪顺序（per-card facts 从最旧删起→summary 尾部截断保 `summary_min_chars` 头部→末尾整卡丢弃 resolved 卡 + `person_budget_dropped` 计数→歧义紧凑行最后清并记 NearMiss `person_budget_dropped`；预算按渲染后 rune 含 `- p:` 行/缩进 fact/歧义紧凑行/换行计）；`fact_quote_max_chars` 多字节安全截断且 extra 与渲染一致（写路径按配置截断；读路径 `ParseInject`/`GetResourceInject` 用固定 schema 常量校验，调小配置不使旧 extra 非法）；summary 截断按 `summary_max_runes`（渲染侧配置截断）；歧义候选紧凑行不带 summary/facts；`person.get`/`person.facts` 超 `tool.Projector` 阈值（默认 10000）存 `raw_contents` 返 `raw_id` 可 `raw_content.read` 分页（复用现有 Projector 测试模式）；`core_relations_max` 截断与排序；日志/trace/报告输出被裁计数；
  - 当前 user 小资源区：`buildResourceInject` 消费 Person packets 转 `KindPerson` entries（常量 `ctxflow.TypePerson`；含歧义候选带 `ambiguous_via` 写 extra）；`RenderInject` 在 `<resource_zone>` 内渲染 `- p:` 行与缩进 fact 行（person-only、person+memory 混合、歧义 `ambiguous_via` 行）；`ApplyResourceInject` 正常 Normalize→Validate→RenderInject→SetResourceInject（无特判）；`filterInjectAgainstSnapshot` person 分支（快照同 id 且 UpdatedAt 不旧 → 过滤掉、不写 extra；卡更新 → 保留；快照仅有 People 时早退不误放；`UpdatedAt` UTC 毫秒解析比较/相等/时区/空串或坏值按不旧保留+Warn）；trace 的 `ambiguous_alias`（被截候选）与 `ContextPacket.Text`；system prompt 字节不变（无核心关系时）；历史重放字节稳定；compaction 摘要不泄漏资源区 person 内容；被去重轮不刷新顺序且只从 system `<people>` 看到 summary 的口径；
  - compaction 集中资源快照（`ctxresource/resource_test.go` + `compaction_resource_test.go`）：`kind=person` 的 `NormalizeInject`（落库前不丢、PersonFacts 处理）/`CloneInject`/`ValidateInject`/旧快照（无 People）解析与 `RenderSystemResources` 字节不变 golden；`MergeInjectIntoSnapshot` 按 person_id upsert 且 move-to-end、忽略 `PersonFacts`；`MergeSnapshotsForSystem` 合并 People；`SortSnapshot` 不重排 People；`CapSnapshot`/`trimOnceForRunes` 按 `max_snapshot_people` 与总 runes 淘汰数组头部并记 `CapStats.PeopleDropped`；`RenderSystemResources` 输出 `<people>` 块（固定纯行格式 `p:<id> <name>[<circle>] <relation>: <summary>`、compactLine 转义 `& < >`、空字段省略、空 People 不输出块、golden 字节不变）；compaction 跨范围扫描 person 并入 checkpoint `resource_extra`；压缩后 system 前缀出现 `<people>` 且代词轮可见；两次压缩间 system 前缀字节稳定；summary 截断按配置（默认 1200）；`DefaultResourceSnapshotForCompaction`/`buildCompactionResourceSnapshot` 落 checkpoint 前 `CoreRelations=nil`、`resource_extra` 不含 core_relations；
  - **隐私 / 无痕 / 忘掉**：无痕会话允许读/注入已有 active 卡（含短输入/embed 失败路径）、`record_person` 入口拒写 + `ephemeralToolExcludes` 隐藏 + `person` 只读保留；`forgotten`/`merged` 不注入不返回；`add_fact`/`replace_fact`/`create_person` 写 `source_conv_id=ExecuteContext.ConvID`（空则 NULL；build memory 来源写来源记忆的 `source_conv_id`，profile/message 来源 NULL）；**`create_person` 首条 fact 同样写 source_id/userMsgID/source_conv_id/said_at**；`purgePersonFacts(scope)` 在 `BeginDestroy` 与 Stage B `RunPurge`（`FinishPurge` 前）各调一次：Stage A 失败 `Warn` 后由 Stage B 重试（DB 错/锁超时同口径），重试耗尽才 Error 残留；硬删按 scope 且 scope 外/无 `source_conv_id` 不动；best-effort 重算在 `SchedulePurge` 后跑、显式 30s 超时 ctx：成功覆盖、失败/超时/超限/空坏输出保留旧 summary + `Warn` 一次不清空、销毁流程不因重算失败而失败、已硬删的事实不参与重算、重算拿锁重读最新（销毁后又写入不丢新 facts）、merged/forgotten 跳过、多卡按 person_id 去重互不影响、输入不含被删 quote 且 facts 上限放宽、无 facts 输出身份句/空；**旧 checkpoint People 过滤**：卡 forget/merge 后 system `<people>` 不再渲染旧卡（active ids 过滤），active 重新建卡按新 id；`forget_person`：facts 标 removed、aliases=[]、relation/circle/summary 清空、is_core=0、`status=forgotten`、行保留、不参与注入/查重/合并/`person.search`/`person.get/facts`、之后 `record_person` 同名新建 active 卡；`merged` 卡 `person.get/facts` 按不存在；`record_person` action 含 `forgotten`；多账号隔离（既有跨用户测试）；`record_person`/`person` 白名单与 `CatalogProvider`/`ValidateAll`；
  - config 默认/merge/校验（覆盖 `person.*` 全部 key：`loop_max_iterations`/`topic_dedupe_sim`/`max_cards`/`max_candidates`/`inject_facts`/`inject_budget_chars`/`fact_quote_max_chars`/`summary_max_runes`/`summary_min_chars`/`summary_input_facts`/`summary_input_max_runes`/`core_relations_max`/`facts_page_size`/`max_snapshot_people`，含 `summary_min_chars ≤ summary_max_runes`、`summary_max_runes ≤ 4000`、`fact_quote_max_chars ≤ 2000`、`facts_page_size ≤ 50` 等越界）；提示词单测：`personRule` 关键约束（先查再答、不得断言没记过、`ambiguous_via` 处理、两处来源说明、`record_person`/`record_memory` 触发边界、用户说别记时不要调两工具）、不进 `corePrinciples`、plan/work 同字节、同输入 Build 字节一致；三处旧「人物关系」文案已移除（`corePrinciples` 4 / `MemoryDefinition` / `record_memory` description）并指向 `record_person`，**其余各处补齐**：`record_memory.Catalog().ShortDesc`、`tool/profile.go` `ShortDesc/Description`、`unified_search` 描述（`retrieval.DescNotes`）去「人物关系/关系/重要关系」并更新 `tool/profile_test.go`/`worker_catalog_test.go` golden；`record_person`/`person` schema 关键 description 断言（含纠正/忘掉场景、无确认反问）；决策循环与 `person-build` prompt 常量约束断言（含忘掉规则、隐私清理摘要变体）；校验失败/查空返回文案含可执行下一步；`record_person` 描述含纠正场景且无确认反问指令；`person` 的 `ReadOnlyToolDefinitions` 暴露行为（批注回复/plan）；
  - 代词/跨轮与工具面：`PersonSource` 不匹配纯代词（无名字/别名不命中）；压缩后 checkpoint `<people>` 快照在后续纯代词轮经 system 前缀可见（无 facts，细节 `person.get`）；压缩前未命中过的人 + 纯代词不注入（预期）；`unified_search` 域列表不含 person；worker retrieval 组工具面不含 `person`；批注回复/plan 的只读工具含 `person.search/get/facts` 且 plan 拦截 `record_person`；客户端 tool 列表不含 `person`；
  - 消息 debug：`lookupContent("person", id)` 命中卡摘要、`lookupContent("person", 别名)` 返回候选摘要、未知返回错误；**请求必须带 `message_id`，按消息所属 `user_id` 查（admin 跨账号越权不可见）、缺 `message_id` 报 400、只返回 active**（forgotten/merged 返回不存在）；batch lookup 含 person 项；`PersonSource` 选中项 trace Text 非空、歧义 near-miss `ambiguous_alias` 展示（选中项只展示 trace Text，不额外 lookup）；`PromptXmlBlocks` 解析 system `<people>` 纯行格式 与 `<resource_zone>` known branch（`#event`/`- m:`/`- p:` + 缩进 fact 行解析、解析失败回落 generic 不丢内容）；原始 XML 高亮白名单覆盖 `resource_zone` 与 `people|person`（构建通过 + 自查截图）；
  - `person-build` 构建/迁移/回滚：profile 种子拆分（多名字/括号别名/混合家庭结构/纯无名/outdated/pending/outdated 重复折叠）；**enrich 范围/上限**：全历史无时间窗查询、新→旧排序、`search_memories/search_events` 默认/上限 20、`search_messages` 默认 20/上限 30（`before` 翻页）、`get_event` 关联 memories≤20、单条截断 500 rune、单次输出≤4000 rune（超限截断+标记）、每 seed accepted 按分档上限（normal≤20/heavy≤60，达上限 `add_candidate_fact` 拒绝）、needs_review≤20、`needs_review` 仅报告不落库、预算耗尽中止；**拆名契约覆盖门**：多名字 fact 漏拆第二人、括号别名未认领、`source_fact_id` 不存在、主名/alias 非源文本子串、`left_in_profile` 含人名、**反例反例「CJ父母在西安东郊，家中重心在其弟弟常勇」漏抽常勇 → 机械称谓扫描抓到并拦；**三条纯无名样例 `CJ的外婆同住`、`CJ父母在西安东郊`、`有丈夫` 经停用词表过滤后 `left_in_profile` 放行不阻塞**；无冒号/异常前缀 `重要关系` 归 `unresolved` 并阻断本次写入 → 全部 `coverage_missing`/`unresolved`，`--write` 中止、dry-run 高亮；LLM schema 失败重试/不写；两类 seed 统一按关系语义判定 `is_core`（不按字段固定）、命中已有卡 `is_core OR` 更新；`add_candidate_alias` 复用 §4.4 别名校验（停用表/ASCII≥2 等）；enrich 逐人 loop：`add_candidate_fact` 拒绝 event summary quote、quote 子串校验、源文本批量缓存无 N+1、非人名片段进 `needs_review` 不落库、`add_candidate_alias` 同消息共现校验/长度泛称拒/冲突→`needs_review`/写入更新 `updated_people` 可回滚、别名撞多卡跳过该人写入、冲突进 `needs_review`、既有卡 summary 输入含现有 summary+facts、无新增不重写 summary、轮数/预算上限、跳过无痕来源；`search_messages` 命中 `original_content`、`conversations.is_ephemeral` 排除无痕会话与子 agent（`unified_search`/`message_search` 回归、MySQL/SQLite 两驱动）、before/cursor；`search_memories`/`search_events`/`get_event` 在共享 repo 查询层排除无痕来源记忆（MySQL/SQLite、分页满页）；`is_ephemeral` 单一写 helper 覆盖 Create/Updates/SaveExtra/UpdateExtraField/UpdateEphemeral/fork 且 false 也写入（UpdateColumn/map）；`eventMemoryCounts`/`memory_count` 排除无痕来源；`conversation-ephemeral-backfill` 幂等回填（Go 解析）与启动自检告警；`searchEventsByKeyword` 抽出后与 tool 结果一致；`get_event` 组合查询带上限；profile-only vs enrich 对比报告；预算口径：分阶段 token、耗尽硬中止零写库（已写用户保留 run）、dry-run 零写；`--write` 单用户事务（先拿用户锁再读 before/**锁内重解析别名匹配与计划；与计划不一致标 `needs_review` 跳过该人、不写旧 summary**/写备份；事务内重读校验当前==before hash；写入后回读生成 after hash 同事务更新 manifest；run 行+数据同事务失败全回滚；**锁外规划期间在线新建同名卡 → 锁内不重复建卡且不写旧 summary**）、用户锁、幂等唯一键、备份失败不写、canonicalRowHash（UTC 毫秒/空值/JSON 归一，MySQL+SQLite 精度测试）、模式×write 矩阵/非法组合报错（含 `--list-runs`/`--rollback*` 互斥与 `--report` 可配）、`GuardProdWrite` 覆盖 `--write`/`--rollback`/`--rollback-batch`、`--report` 0600；manifest 完整 before/after 行快照（含 `source_important_relations` 源行 before）与 `--rollback` 逆操作（恢复 people/person_facts/person_topics(非种子)/user_profile_facts/重要关系源行全字段：batch_id/observed_at/证据计数等；**种子 topic 不随回滚删除**；非种子 topic 仍被其它 fact 引用时保留；run 后在线新增 fact 引用 created person、**别的卡 `merged_into` 指向 created person**、卡被 merge/改字段、行缺失、当前 hash != after 均拒绝回滚并列冲突；重复 rollback 幂等；`--rollback-batch` 部分用户冲突跳过其余照滚且退出码非 0；`MigrateLegacyFields` 仅当用户最近一条 run 为 `rolled_back` 时跳过重退）；**ActivePersonIDs nil=跳过过滤、loaded 空集=滤光、inherit 压缩显式加载 active ids**；dry-run 零写入；
- 预算与运维（#12/#13）：`--budget-tokens` 默认 1,000,000、覆盖 A/B/C、非法值报错退出、耗尽硬中止零写库、分阶段/每 seed/token 报告字段齐全；`person_build_runs` 不自动清理、回滚后保留；`--rollback` 冲突列出清单 + 手工指引文案、重复幂等；并发：`GET_LOCK` 拿锁超时 → 该用户 `skipped_locked` 不写库 + 退出码非 0、其余用户照常；build CLI 自检 `is_ephemeral` 列缺失/与 `extra` 不一致时直接报错退出；发布顺序测试/步骤：加列+backfill 必须在 build 前、部署后再次幂等 backfill；
- 数据偏斜（enrich）：预扫描计数分档（light/normal/heavy）、按命中数少→多排序（轻卡先跑不被饿死）、light 早停不凑字数、heavy 轮数 12/accepted 60 上限与 `hit_limit`、滚动增量摘要按批 `当前 summary + 批 facts → 新 summary`（旧→新、≤`summary_max_runes`、失败保上一版）、稀疏 seed summary 1–2 句不编造、报告中 `hit_limit`/`budget_exhausted`/token/条数字段；
- 量化验收（#14）：常勇 badcase 合成脱敏回归 `person_regression_test.go`（memory/event 都有记录但向量低于阈值 + 短输入/embed 为空/SkipRetrieval → `PersonSource` 仍命中、`RenderInject` 产出 `- p:`、extra 写入、prompt 含先查再答/不得断言没记过、event 源仍在；压缩后纯代词轮 system 含 `<people>` 快照；同句触发 `record_person` 链路）；结构化日志字段断言（每轮注入 cards/ambiguous/dropped/trimmed 计数、决策循环 action 计数、merge/forget 审计日志——不记姓名/原话）；`llmcost` `SubRecordPerson`/`SubPersonBuild` 子分类记账断言；trace 的选中/丢弃/NearMiss/`person_budget_dropped` 计数断言；v1 不建指标表/看板（命中率/误合并率靠 action 日志 + trace/debug 抽样人工看）；build 报告数字直接作为验收数据（校准 0 unresolved/0 coverage_missing、accepted 分布、hit_limit、分阶段 token 基线）；
- `make ci` 全绿，新增核心逻辑覆盖率 ≥ 90%，总覆盖率不低于 `COVER_MIN`。
- 验收（真机）：模拟「常勇」场景发言（含短输入/embed 失败路径）验证当前 user 小资源区 `<resource_zone>` 内 `- p:` 人物行命中注入且模型不再说没记过（LLM IO/trace 确认真先调 `person.search`/`event.search`）；提示词行为回归：「我弟常勇」→ `record_person`、「我决定下月换工作」→ `record_memory` 且不调 `record_person`、路过提人名不写、歧义 `- p:` 行反问或查详情；`record_person` 新增/自动更新/自动合并/证据不足无区分线索时 `none` 不写/用户否认后新建区分卡/事后纠正各跑一遍；`person.facts` 分页；打开消息 debug 查看 user message 美化/原始 XML 中 `<resource_zone>` 的 `- p:` 行与 system 快照 `<people>` 正常展示、资源取舍明细里 `person` 选中项与歧义丢弃项可读（不显示 `(未找到)`）；`person-build` 在 dump 数据副本上 `dry-run` 对比 profile-only/enrich 报告、`--write --mode profile-only` 后 `--rollback` 验证恢复、再 `--write --mode enrich` 幂等重跑；**Phase A 校准**：在 dev MySQL 当前数据只读 dry-run `--mode profile-only` 到 `unresolved=0`/`coverage_missing=0` 后才执行 `--write`，真实形态均补脱敏 fixture（真实报告/原话不入仓库）。

---

## 11. 未来方向（v1 不做但留口子）

- **人 ↔ 事打通**：事件改按需注入后再做——人命中时用 `person_facts.event_id` 反查/带出该人相关事件摘要，事件命中时带出涉及的人物卡；
- 人物关系边（人物↔人物）、跨语言别名匹配、人物卡设置页 UI、worker 只读人物检索、生日/提醒等衍生能力；
- **写后自查 UI**：人物卡设置页 UI（含写后推卡片/确认卡、展示 `people/person_facts/status/merged_into` 供用户自查与批量纠错）；未来可再把确认前置为「推确认卡」（当前不阻塞写入）；
- **离线新人物发现（v2）**：`person-build --discover` 已实现**只读只报告版**（§8.6 / D19），从 `user_memories` 抽候选并分类/给证据；写入建卡与 `--accept` 尚未做（需人工看报告后决定）；
- 构建报告人工确认队列（若后续误合并较多再补 UI/确认流）；`--accept` 批量导入 `needs_review` 候选（v1 只报告不写）。

---

## 12. 风险与未决

- **enrich 只读全历史关键词检索 + 数据偏斜**：不做语义/代词推测，只补“包含名字/别名”的事实；预扫描分档（light/normal/heavy）+ 轻卡先跑 + heavy 上限 12 轮/60 facts + 滚动增量摘要，避免重卡（如 CJ）饿死轻卡、也避免稀疏卡凑字数；`hit_limit`/`budget_exhausted` 进报告，加大预算重跑；`needs_review` 仅报告 JSON，无人工复核 UI（后续聊天纠正/ v2 `--accept`）。
- **构建运行/运维边界**：MySQL 用户锁跨进程、拿锁超时用户跳过（`skipped_locked`）不写；SQLite 仅单进程测试；runs 不自动清理（依赖其回滚）；rollback 冲突只列清单不自动修，需先消除冲突或改用备份；**部署后回滚只恢复数据，`重要关系` 已退役（API/注入按白名单不展示），要恢复线上可见需同时回退版本/临时加回白名单；最近一条 run 为 `rolled_back` 的用户启动迁移跳过重退**；`is_ephemeral` 列与回填必须在 build 前完成且部署后再跑一次（build 自检不一致直接报错，不静默按非无痕放行）；**checkpoint 旧 `People` 按 fresh active ids 过滤，避免 forgotten/merged 卡经 system `<people>` 残留**；无痕硬删在 Stage B `RunPurge` 重试兜底、摘要重算 30s 超时 best-effort。
- **Phase A 机械词表基于当前 dump 校准**：称谓词表/非人名停用词表/拆名规则只保证当前真实数据 `unresolved=0`/`coverage_missing=0`；未来出现新写法会落 `unresolved` 并阻断该用户 `--write`（安全失败，补词表+脱敏 fixture 后再写）；真实校准报告/原话只落临时目录 0600，不入仓库。
- **v1 不做线上指标表/看板**：注入命中率、误合并率不建埋点存储，靠决策循环 `action` 结构化日志计数 + trace/message debug 抽样人工看 + build 报告/`llmcost` 子分类；以后需要再开埋点。
- **v1 简单鲁棒快速版，精细化留后续**：代词/指代不做解析（纯代词且无历史/快照不注入）；不做简繁/异体字映射；不做 split/跨账号共享/敏感自动分类；`unified_search` 不加 person 域、worker 不给 `person`；build 只从 profile 种子出发（不发现新人物/不扫描/不报告）；以上均有明确边界/残留，v1 跑稳后再按实际 badcase 精细化。
- **summary 漂移**：摘要只归纳不造事实、`replaced/removed` 不残留、矛盾以 facts 原话为准，注入时摘要与原话并排展示；硬上限 `person.summary_max_runes`（默认 1200）+ 用户纠正强制重写；单测覆盖「旧摘要不回流成 fact」。
- **别名误匹配 / 字形缺口**：短英文别名撞缩写——ASCII 别名最短 2 字母 + 两侧 ASCII 边界 + 撞别名不猜测；停用表拒写亲属称谓/通用角色/高频功能词；2 字常见中文词作为别名仍有误命中可能（注入是上下文提示、模型结合限定词判断，且可删 alias 纠正）；**v1 不做简繁/异体字映射**，繁体写法不命中注入（可由用户改用常见写法或后续加小映射表）。
- **同名不同人 / 无确认屏障**：在线写入不向用户确认、不阻塞对话（像记忆一样直接写）；自动合并设保守门槛（仅证据明确才合并，证据不足各留一张卡），合并仍是软合并保留 `merged_into`；误合并 v1 无 split，靠 `remove_fact` + 新建区分卡补救，彻底恢复靠 DB 备份；写后推卡片/确认卡 UI 放未来做，让用户自己查。
- **构建工具成本与并发**：硬预算 + 用户锁 + 幂等唯一键 + manifest 可回滚；默认不写库；补全候选可能把同名不同人混入，靠确定性关键词检索、quote 可溯源、`needs_review` 永不自动写、dry-run 人工确认与 rollback 兜底。
- **预算中止不做断点续跑（v1 明确限制）**：`--budget-tokens` 耗尽即中止（未开事务的用户零写库；dry-run 永远零写库，不存断点表），重跑需增大预算并重算已处理人物；报告给分阶段 token/每 seed token 供估算；若实际成本成为问题再加 cursor/缓存表。
- **发布窗口与周整合**：`person-build --mode profile-only|enrich --write` 期间必须停后台任务（或安排在周整合刚跑完后 + 部署后再跑一次幂等收敛）；新版本 `rewriteSkipFields` **永久**同时跳过 `重要关系` 与 `家庭结构`，周整合不再改写这两字段（有意取舍：防覆盖 build 写入的无名事实/复活具名条目；`家庭结构` 的无名结构以后仅由增量提取维护）；
- **回滚冲突**：`--rollback` 只回滚 run 之后未被改动的行，遇后续修改（含在线新增 fact 引用本次新建卡、别的卡 `merged_into` 指向本次新建卡、行缺失）拒绝覆盖并列出冲突；备份文件作为第二层保险；删除新建的 topic 前检查是否仍被其它事实引用。
- **核心关系常驻行的缓存影响**：`<core_relations>` 随 `people.is_core/relation` 变化，改动核心关系卡会改变 system 前缀并使该会话前缀缓存失效一次（低频，与 profile 字段更新同性质）；上限 12 行、只带 id/名字/关系不带 summary/facts，token 开销固定小；`is_core` 由 LLM 按语义标注，可能漏标/误标（模型可改、用户纠正时改 relation 重判；bounded 影响：漏标只是少一行常驻，不会丢卡——名字命中仍注入）。
- **无痕与「忘掉」残留**：无痕会话允许注入已有卡、只拦写；普通转无痕销毁时 hard-delete 会话产生的事实（`source_conv_id`），受影响卡摘要同步 best-effort 保守重算——重算前/失败后旧 summary 可能仍带被删事实的片段（`Warn` + 残留），无 `source_conv_id` 的旧数据与 aliases/主名不逐条溯源；`forgotten` 为软状态（行保留审计、不注入不查重），不是物理删除；敏感信息 v1 无自动标记/拦截。
- **集中资源快照冻结旧摘要**：checkpoint `resource_extra` 里的 `People` 是压缩时点的副本；卡片之后更新，当轮命中会用新卡覆盖显示，但若后续只提代词，模型看到的是快照旧摘要直到下次压缩刷新（与 events/memories 快照同性质）；单测覆盖「旧摘要不回流成 fact」。
- **不支持滚动发布，旧版本回滚会降级**：旧二进制 `ReadMsgExtra`/`ValidateInject` 遇未知 `kind=person` 是**整包报错**——`compaction_resource.go` 记 warn 后**跳过整条消息**（同消息里的 event/memory 条目也会丢出快照），旧 `CloneSnapshot`/`MarshalSnapshot` 重写时静默丢弃 `People`（不会 fail-fast）。发布必须按现有方式单实例停机重启（停旧起新，确认无旧实例跑 compaction/处理请求），发布说明写明；**若需回滚旧版本**：先停后台 compaction，清理/迁移新版本产生的 `resource_inject` 中 `kind=person` 条目与 checkpoint `resource_extra` 里的 `People`（或接受上述降级：含 person 条目消息的 event/memory 快照会丢、People 会被清空），再启旧版本。schema 不升版本，新版本能读无 `People` 的旧快照。
- **`conversations.is_ephemeral` 迁移与写路径**：新增列需由 `conversation-ephemeral-backfill` 从旧 `extra` 回填（幂等、按 Go 解析）并在发布前执行；线上写 `extra` 全部路径（Create/Updates/SaveExtra/UpdateExtraField/UpdateEphemeral/fork）统一由单一 helper 派生该列，启动自检发现不一致打 Error 告警；漏同步会让无痕消息被 `search_messages`/记忆/事件检索读到，测试覆盖各写路径与两驱动。
- **未决默认值**：已全部收进 `person.*` 配置（默认值见 §6.3：`loop_max_iterations=8`、`topic_dedupe_sim=0.85`、`max_cards=5`、`max_candidates=3`、`inject_facts=3`、`inject_budget_chars=6000`、`fact_quote_max_chars=200`、`summary_max_runes=1200`、`summary_min_chars=200`、`summary_input_facts=30`、`summary_input_max_runes=8000`、`core_relations_max=12`、`facts_page_size=20`、`max_snapshot_people=8`），后续按 trace/报告调配置不改代码；`person` 只读是否给 worker（v1 不给）。

---

## 13. AGENTS.md 影响

- 数据模型：新增 `Person`（status `active/merged/forgotten`、`is_core`）/ `PersonFact`（含 `source_conv_id`）/ `PersonTopic` / `PersonBuildRun`（`server/internal/model/person.go`）；`Conversation.IsEphemeral` 新列（会话模型/迁移）；
- 工具表：新增 `person`（只读 search/get/facts）、`record_person`（写入口）；无 worker 工具组变更；
- 配置 key：`person.*`（`loop_max_iterations` / `topic_dedupe_sim` / `max_cards` / `max_candidates` / `inject_facts` / `inject_budget_chars` / `fact_quote_max_chars` / `summary_max_runes` / `summary_min_chars` / `summary_input_facts` / `summary_input_max_runes` / `core_relations_max` / `facts_page_size` / `max_snapshot_people`）；
- 行为契约：`<resource_zone>` 小资源区新增 `- p:` person 行（`resource_inject` `kind=person`；歧义候选同样写 extra 并带 `ambiguous_via`）→ compaction 合并 checkpoint `resource_extra.people` → system 资源前缀 `<people>` 块；**system 资源前缀 `<profile>` 后常驻 `<core_relations>` 块（`people.is_core=1 AND active`，上限 12 行，`p:<id> <name>[<circle>] <relation>`，每轮 fresh、不进 checkpoint）**；`PersonSource` 别名匹配口径（NFKC+小写、不做简繁、ASCII≥2 字母+ASCII 边界、最长优先消费 span、唯一命中优先、`max_cards` 含歧义候选、超限记 trace `NearMiss`）；prompt 规则「人名先查再答」；profile `重要关系` 退役、`家庭结构` 收窄为只写无名骨架（设置页手工可改）；`EmbeddingFreeSource` 免向量检索源约定；`conversations.is_ephemeral` 列与新检索过滤口径；无痕会话允许读/注入已有 active 人物卡、只拒写；普通会话转无痕销毁时按 `person_facts.source_conv_id` 硬删并同步 best-effort 重算受影响卡 summary（失败保旧 + 残留）；`forgotten` 软状态（忘掉某人不物理删、不注入不查重）；v1 不做代词解析；`unified_search` 不加 person 域、worker 不给 `person`、批注回复/plan 保留只读 `person`；
- **新增「上下文注入流程规范」段（release 收口时写入 AGENTS.md，本次先在设计文档约定）**：
  - **顺序规范：先注入用户当前消息的小资源区（`message.extra.resource_inject` → `RenderInject` 渲染 `<resource_zone>` 紧凑行），压缩时再经 `buildCompactionResourceSnapshot` 扫描 `resource_inject` → `MergeInjectIntoSnapshot` 合并进 checkpoint `resource_extra` 大资源区（system 资源前缀渲染）**；
  - **小资源区接入方式**：新注入内容统一做成 `ctxresource.InjectEntry` 的新 `Kind`（加进 `ValidateInject`/`NormalizeInject`/`CloneInject`/`RenderInject`/`MergeInjectIntoSnapshot`/快照裁剪与 `RenderSystemResources` 渲染），由 `buildResourceInject` 从检索 packets 生成、`filterInjectAgainstSnapshot` 去重、`ValidateInject` 整包校验后写入 `message.extra.resource_inject`；**当前 user 消息的按轮增量检索注入**统一走 `resource_inject`（`resource_inject` 是该增量注入的唯一事实源，小资源区 XML 与压缩快照都必须从它派生），**不要**为该增量另走 ctxflow formatter 块或单独存 extra 字段；**例外保持现有路径**：system 常驻资源（`profile`/无条件 `events`）仍由 `PromptResourceProvider` 的 `RenderSystemResources` 提供，基础块（`current_datetime`/`notice`/`user_query`）仍走 formatter；
  - 新 kind 需补 `ctxresource` 全链路单测、`filterInjectAgainstSnapshot` 去重测试、旧快照兼容与 `RenderSystemResources` golden；rolling 发布限制（旧二进制遇未知 kind 整包报错）照 §6.6.7。
- 本节在实现完成的 release 收口时按 `check-agents-md.py` 与对照清单统一落笔到 `AGENTS.md`。

---

## 14. 待讨论问题清单（逐条讨论后回填本节状态）

> 状态标记：`待讨论` / `已定（简述）`
>
> **2026-12-27：15 题已全部拍板（1–15）。** 收口后先发 reviewer 复核，等用户点头再进入实现（实现前按 §14 #15 顺序）。

### 实现语义

1. **`record_person` 与 `record_memory` 的边界** — **已定**：按主语分——第三人称的稳定人物信息（关系/别名/称谓/稳定属性）只走 `record_person`；用户自己的长期信息（决定/偏好/状态/计划/经历）走 `record_memory`；同句两类可各记各的（各管一个主语，不算重复）；路过提人名不记人物事实。冲突口径：「这人是谁/什么关系」以人物卡为准，「发生了什么事/什么时候」以事件与记忆为准；v1 不做 memory ↔ person 自动双向关联（只留 `person_facts.memory_id` 来源字段）。落地（含提示词工程）见 §5.3：`personRule` 两条规则挂 `toolRules`、`record_person` description/schema 写定边界、六处旧「人物关系」文案改指向 `record_person`。
2. **合并/纠正的跨轮流程** — **已定**：去掉所有用户确认（不返回 `needs_confirm`、无 `merge_into_id`/`create_new`），`record_person` 一次调用直接自动写（`created/updated/merged/forgotten/facts_added/summary_updated/none`），决策循环自动判定 update/merge/create；仅证据明确才自动合并；有区分线索/用户明确否认 → 建第二张同名卡；证据不足且无区分线索 → 本轮不写（`none`+`Warn`）；`create_person` 撞名把候选回给循环纠错（带区分性 `relation`/`aliases` 可建第二张同名卡），轮数耗尽 `none` + `Warn`；纠正全走 `record_person`（`update_person` 加 `new_name` 旧名入 aliases、`remove_aliases`、`replace_fact`/`remove_fact`、`update_summary`）；v1 不做 split（误合并只能 `remove_fact` + 新建区分卡，彻底恢复靠 DB 备份，`merged_into` 留给未来 UI/拆分）；写后推卡片/确认卡为未来 UI。见 D12、§5.1/5.2/5.3。
3. **`summary` 具体生成口径** — **已定**：第三人称人物词条体（非字段清单/facts 复述/流水账，无 bullet/标题/元话术），目标 200–400 字、硬上限 `person.summary_max_runes`（默认 1200，写入校验与注入/extra 截断同源配置；`ValidateInject` 用固定 schema 常量、`RenderInject` 截断用调用方传入当前配置值），只写输入事实、`replaced/removed` 不出现、冲突以最新 active facts 为准，只有名字无信息不生成；输入 `<current_summary>/<person_meta>/<facts>（≤`summary_input_facts` 默认 30 条 active、≤`summary_input_max_runes` 默认 8000 从最旧裁）/ <changed>`，同一模板常量三处共用（决策循环 / runner 兜底 / build enrich）；有实质变化才重写（兜底仅在循环未调时）、用户纠正强制重写、无变化不重写；`update_summary` 空/超限返回可纠错文案、同轮 last-write-wins；兜底失败保旧 + Warn 一次。见 §4.4、§5.2、§5.3、§6.2/6.4、§8.4。
4. **隐私与多账号** — **已定**：① 无痕会话**允许** `PersonSource` 读/注入已有 active 卡（对齐现有 memory/events 注入现状），写照旧拒 + 隐藏 `record_person`；补 `person_facts.source_conv_id`（`add_fact`/`replace_fact`/`create_person` 写 `ExecuteContext.ConvID`，build memory 来源写来源记忆 `source_conv_id`，profile/message 来源为空），普通会话转无痕销毁时 `EphemeralDestroyer.BeginDestroy` 按 scope **硬删**该会话产生的事实，受影响 active 卡摘要走**同步 best-effort 保守重算**（拿锁重读最新、全量剩余 facts、隐私清理变体、不传被删 quote；失败/超时/超限保留旧 summary + `Warn`、不清空整卡、不建延迟任务；merged/forgotten 跳过；aliases/主名与无 `source_conv_id` 旧数据列残留）；② 敏感人物信息 v1 不加标记/不自动拦截，prompt 补「用户说别记就不调 `record_person`/`record_memory`」；③ 多账号按 `user_id` 严格隔离，v1 不做跨账号共享/合并；④ 用户要求「忘掉某人」走 `record_person(note=...)` → 新闭包 `forget_person`：facts 标 `removed`、aliases/relation/circle/summary 清空、`status=forgotten`（D4 扩为 active/merged/forgotten；不物理删、不注入/不查重/不合并，行保留；之后同名可新建 active 卡）；`record_person` action 加 `forgotten`。见 D4/D5、§4.1/4.2、§5.1/5.2/5.3、§6.5、§10、§12。
5. **profile 退役落地** — **已定**：① `重要关系` 从 `ProfileFields` 删除即自动收口——启动 `MigrateLegacyFields` 把非白名单 active 行置 `outdated`、`GET /api/profile` 按白名单过滤（客户端动态渲染无硬编码，设置页自动不显示）、`CreateFact` 返 400、注入/抽取/周整合不再走；旧行不物理删；无画像导出/导入 API（仅账单 CSV），备份恢复受白名单+迁移约束；`person-build` 按字段名直读含 outdated/pending。② `家庭结构` 保留并收窄为**只写不具名亲戚骨架**（不写人名、`ExtractDesc/BriefDesc` 改指引），设置页仍可手工增改不拦（手填具名不拦也不自动迁人物卡）；周整合 `rewriteSkipFields` 永久跳过 `重要关系`+`家庭结构`。③ 核心具名关系（夫妻/恋人/父母/子女等）不在 profile 双写：改为 `people.is_core` 派生**常驻 system 前缀 `<core_relations>`**（`PromptResourceProvider.BuildDefault` 每轮加载 `is_core=1 AND active`、上限 12、按最近提及排序；行 `p:<id> <name>[<circle>] <relation>`，不带 summary/facts，细节用 `person.get(id)`；不进 checkpoint，`MergeSnapshotsForSystem` fresh 优先；空时字节不变；不加按关系词 search 的 prompt 规则）。见 D13/D18、§6.7、§9、§10。
6. **别名匹配边界** — **已定**：① 规范化 NFKC+英文小写+空白折叠，**v1 不做简繁/异体字映射**（列残留）；`person.search` 与注入共用同一 normalize。② 写入拒写：2–32 rune 外/泛称/亲属称谓与通用角色/高频功能词/ASCII 停用词；**ASCII 别名最短 2 字母**+两侧非 ASCII 字母数字；别名须近期原话子串。③ 匹配：全局按 rune 长度降序（同长 person id+规范化别名稳定排序），命中消费 span（解互相包含）；同人多别名只留一张取首次出现；唯一命中与歧义冲突时唯一命中优先。④ **两段式发射**：先唯一命中（首次出现顺序），再用剩余 `max_cards` 槽放歧义组（组内 `COALESCE(last_mentioned_at, updated_at) DESC, id DESC`，排除已唯一命中卡；每组上限 `max_candidates=3`）；**每张歧义候选占 1 个 `max_cards` 槽**，放不下的丢弃并记 trace `NearMiss(ambiguous_alias)`，不挤掉唯一命中。⑤ **歧义候选同样作为 `KindPerson` 写 `resource_inject` 并渲染**（`ctxresource.Person.AmbiguousVia`≤32 rune；进快照时清空）——修掉原「歧义候选不写 extra」矛盾；`filterInjectAgainstSnapshot` 照常按 id/UpdatedAt 去重。见 D8、§4.4、§6.1/6.2/6.6、§10。
7. **注入 token 总预算** — **已定**：注入数字全部收进 `person.*` 配置（默认只是起点，标签 UX 旋钮，后续按 trace/报告调配置重启生效，不硬编码）：`inject_budget_chars=6000`（小资源区 person 块总预算，不动 event/memory 预算）、`fact_quote_max_chars=200`（渲染/extra 里 quote 截断，完整经 `person.facts`）、`summary_max_runes=1200`（写入/渲染同源）、`summary_min_chars=200`、`summary_input_facts=30`、`summary_input_max_runes=8000`、`core_relations_max=12`、`inject_facts=3`、`max_cards=5`、`max_candidates=3`、`facts_page_size=20`、`max_snapshot_people=8`。超预算裁剪在 `buildResourceInject` 落地（extra==渲染）：① facts 从最旧删起 → ② summary 尾部截断保 `summary_min_chars` 头部 → ③ 末尾整卡丢弃 resolved 卡记 `person_budget_dropped`，歧义紧凑行最后清；**歧义候选降级紧凑行**（只 `p:` 行 + `ambiguous_via`，不带 summary/facts，细节 `person.get`）；`person.get/facts` 分页（默认 20/上限 50）且大结果走现有 `tool.Projector`（>10000 存 `raw_contents` 返 `raw_id`，`raw_content.read` 分页），不自造专用截断；日志/trace/报告输出上限与被裁计数；schema 校验边界保留常量。见 §4.4、§5.2、§6.2/6.3/6.4/6.6/6.7、§10。
8. **代词/跨轮与工具面** — **已定**：v1 简单鲁棒快速版，**不做代词/指代解析**（`PersonSource` 只匹配当前 user 消息原文名字/别名；纯代词且从未命中过的人不注入是预期；代词轮靠最近历史名字 + compaction `<people>` 快照（仅压缩时命中过的人、不刷新、无 facts，细节 `person.get/facts`）；不新增 prompt 规则，`ambiguous_via` 已有反问/查详情口径）；**`unified_search` 不加 person 域**；**worker retrieval 组不给 `person`**；**批注回复/plan 保留只读 `person`**（`ReadOnlyToolDefinitions` 自动带入、同用户只认 active；`record_person` 不进只读/plan 拦写；客户端 tool 不含 person）；精细化留后续版本。见 §6.5、§10、§12。
9. **真实 dump 试跑校准机械规则** — **已定**：实现 Phase A + `person-build --mode profile-only` 后在 **dev MySQL 当前数据**只读 dry-run（不连 prod/不写表；`--report` 临时目录 0600 不入 git；日志只打计数）迭代补拆名规则/称谓词表/非人名停用词表/停用词，报告含源 fact 数（两字段分开）/seed 数/`unresolved`/`coverage_missing` 列表与格式分布并跑反例回归（三条无名放行 + 常勇反例抓拦）；每类真实形态补脱敏合成 fixture；**当前 dump `unresolved=0` 且 `coverage_missing=0` 后才开放 `--write`**；拆不了的异常条列清单人工拍（默认维持阻断不绕过）；最终词表/数字记入 `design.md` 尾部「校准记录」；只覆盖 Phase A，不含 enrich 检索窗口/上限。见 §8.2/§10/§12。
10. **build 只从 profile 种子出发** — **已定**：v1 **不建卡、不扫描、不报告**——build 职责仅是 profile 已有具名关系（`重要关系`/`家庭结构` 含 outdated/pending）零遗漏迁卡，不从历史对话/记忆做实体发现（噪声/成本/泛称误判）；历史缺口靠后续聊天 `record_person` 自然补；v2 如需再加 `--discover` 只报告候选。见 D14、§8.2、§11、§12。
11. **enrich 检索范围/上限** — **已定**：**全历史无时间窗**、只做名字/别名确定性关键词检索（非向量）；全部新→旧排序（`said_at/created_at DESC, id DESC`）；单次返回：`search_memories` 20、`search_events` 20、`search_messages` 默认 20/上限 30（`before` 翻页）、`get_event` 关联 memories≤20；单条截断 500 rune、单次工具输出≤4000 rune；**发布默认 `--mode enrich --write`（profile-only 仅骨架/基线对比）**；**偏斜应对**：预扫描确定性计数分档 `light`（≤5 命中，自然早停 1–2 轮不凑字数）/`normal`（6 轮、accepted≤20）/`heavy`（>30 命中，12 轮、accepted≤60，最新 20+翻页补旧，标 `hit_limit`），seeds 按命中少→多排序（轻卡不被饿死）；重度卡活跃 facts 超输入上限用**滚动增量摘要**（每批 ≤`summary_input_facts`/`summary_input_max_runes` 默认 30 条/8000 rune，当前 summary+批 facts→新 summary ≤`summary_max_runes`，旧→新，失败保上一版）；报告含预扫描估计/轮数/accepted/summary 长/`hit_limit`/`budget_exhausted`/token；每 seed needs_review≤20、全局 budget 硬中止；**`needs_review` v1 无人工复核入口**，只进 `--report`（0600）与 dry-run stdout 不写库，后续靠聊天纠正（`--accept` 留 v2）。均为 build 内部常量，后续有需要再加 CLI flag。见 §8.3、§10、§12。
12. **build/rollback 运维** — **已定**：① `person_build_runs` v1 不自动清理（回滚依赖完整 manifest；回滚后行保留 `rolled_back`；个人数据 0600，确认不需要回滚后仅人工清理，无 prune 命令）；② MySQL `GET_LOCK` 跨进程串行，第二个 CLI 拿锁超时 → 该用户 `skipped_locked` 不写库、整次退出码非 0（其余用户照跑）；SQLite 仅单进程测试/本地，不支持双 CLI 同写；③ `--rollback` 冲突拒绝覆盖并列出冲突清单（类型/表/行 id/期望 after hash/当前 hash/来源），其余用户照滚；手工指引：先消除冲突来源（新 fact 引用→聊天纠正/`remove_fact`；别卡 `merged_into`→先解决合并 v1 走运维/备份；字段改动/行缺失→备份核对）→ 重跑同一 `--rollback`（幂等），或放弃该用户回滚用备份恢复；④ 发布顺序：停后台/窗口 → 加 `conversations.is_ephemeral` 列 + 建人物表 → `conversation-ephemeral-backfill`（**必须在 build 前**）→ `person-build` dry-run → **`--mode enrich --write`**（默认；profile-only 仅显式选择）→ 部署新版本（单一 helper 维护列 + 启动自检）→ **部署后再跑一次幂等 backfill** → 再跑 `enrich --write` 收敛 → 恢复流量；build CLI 自检列缺失/不一致直接报错退出。见 §8.1/8.5、§12。
13. **预算与成本默认值** — **已定**：`--budget-tokens` 只作用于 `cmd/person-build`（不影响在线聊天/在线 `record_person`）；默认 **1,000,000** tokens 安全帽（可覆盖、必须 >0、非法报错退出），覆盖 A/B/C 全部 LLM 调用；波谷跑 Flash 成本低不细抠，报告给分阶段/每 seed/总量 token 实测与估算；耗尽硬中止、未完成用户零写库、dry-run 零写库、不做断点续跑（加大预算或 `--user` 分批重跑，写入幂等不重复落库只重花 token）。见 §8.1/8.5、§10、§12。
14. **量化验收** — **已定**：不建新指标表/看板；① `person_regression_test.go` 常勇 badcase 脱敏合成回归（memory/event 存在但向量低于阈值 + 短输入/embed 为空/SkipRetrieval 仍命中注入、extra 写入、prompt 规则断言、event 仍在；压缩后代词轮 `<people>` 快照；同句 `record_person`）② 现有 trace（选中/丢弃/NearMiss/`person_budget_dropped`）+ 结构化日志计数（每轮注入计数、决策 action 计数、merge/forget 审计；不记姓名/原话）+ `llmcost` `SubRecordPerson`/`SubPersonBuild` + build 报告数字；③ 门槛：新增核心逻辑覆盖率 ≥90%、`make ci` 全绿、总覆盖率 ≥`COVER_MIN`、badcase 回归全绿、Phase A 校准 `unresolved=0`/`coverage_missing=0`；误合并率/命中率 v1 人工抽样靠日志/trace，token 成本记首轮实测基线不设硬阈值。见 §10、§12。
15. **流程规范落笔与实现顺序** — **已定**：project `AGENTS.md` 实现期不改，release 收口统一按 §13 写入（数据模型/工具表/`person.*` 配置/行为契约/「上下文注入流程规范」段）并跑 `python3 scripts/check-agents-md.py` 0 退出；`design.md` 尾部补「校准记录」与「实现记录」。实现顺序（每阶段测试通过再进下一阶段）：① 数据层与配置（4 张新表 people/person_facts/person_topics/person_build_runs + `conversations.is_ephemeral` 列迁移 + Go backfill cmd、repo/锁/limits/停用表、`config.PersonConfig`）② 注入与读工具基础（`person` 只读工具、`PersonSource`+`TypePerson`/`EmbeddingFreeSource`、`ctxresource KindPerson`/`CoreRelation` 全链路、`buildResourceInject`/`filterInjectAgainstSnapshot`/裁剪、`PromptResourceProvider` `<core_relations>`、`promptbuilder personRule`+各处旧文案）③ 写入链路（`record_person` + `person_loop` 决策循环/闭包/摘要滚动/`forget_person`/改名等/`SubRecordPerson`/`UserMsgID`/无痕闸口/白名单注册）④ compaction 快照（`MergeInjectIntoSnapshot`/`MergeSnapshotsForSystem`/`CapSnapshot`/`RenderSystemResources` `<people>`+golden）⑤ 消息 debug（后端 lookup + 前端 `PromptXmlBlocks`/`MessageDebugView`）⑥ `cmd/person-build`（Phase A 校准到 0/0 后补 B/C/D、manifest/rollback/默认 1M）+ 脱敏 fixture ⑦ 收尾（`make ci` 绿、核心 ≥90% 覆盖率、真机行为回归、release 按 §8.5 顺序并写 `AGENTS.md`）。**收口后先发 reviewer 复核，用户点头前不进入实现。**

---

## 15. 校准记录（2026-12-27，dev MySQL 只读 dry-run）

- 环境与边界：仅连 dev MySQL（`APP_ENV=dev`，本地 `xhan_helper_test`，非 prod）；只读 `person-build --mode profile-only --report <临时目录>/person-build-profile-dry.json`，报告 0600、未入仓库；不写任何业务表（dry-run `write=false`），日志只打计数/原因不落原话。
- 前置：dev 库 `conversations.is_ephemeral` 列与 4 张人物表已由迁移建立；`cmd/conversation-ephemeral-backfill` 在 dev 库 `scanned=1822 updated=0`（当前库 `extra.ephemeral=true` 行数为 0），build 自检一致通过。
- 结果（全用户，校准后连续两次 dry-run exit 0）：源 fact 14 条（`重要关系` 9 / `家庭结构` 5，含 active/outdated/pending），seed 15–16 个（LLM 拆分合并存在轻微波动），`unresolved=0`、`coverage_missing=0`；`tokens_used` 20,623 / 15,462（预算上限 1,000,000，A+B+C 口径）。
- 校准修正（每类真实形态均补脱敏合成 fixture 单测，真实人名/原话不进仓库）：
  1. 机械候选 token 最短 `PersonNameMinRunes`（2 rune）：过滤括号注记产生的单字「女」、称谓词前缀产生的单字「奥」（人物主名/别名本身 ≥2 字，单字候选不可能匹配 seed）；
  2. `buildFunctionChars` 补 `前`、`兼`：过滤关系前缀/连接词产生的假 token（如「字节时期前同事」的「节时期前」、「朋友兼前同事」的「兼前同事」「朋友兼前」）；
  3. Phase A seed prompt 明确：原文里每个具名人物（包括关系描述中提到的第三方，如「爱人某某」「其弟弟某某」）都要拆成 seed，无名角色（「外婆」「朋友」等）不要造人；
  4. `ExtractSeeds` 覆盖率校验不通过时，把 issues 反馈给 LLM 重试 1 次；重试仍不过（或重试 schema 失败）则 issue 统一转 `unresolved` 并带前缀「重试 1 次后仍未通过覆盖校验」，按 §8.2 阻断该用户写入；
  5. 反例回归保持：漏抽具名第三人（如「…家中重心在其弟弟某某」漏抽）仍被机械扫描抓到并阻断；三条纯无名样例（`CJ的外婆同住`、`CJ父母在西安东郊`、`有丈夫`）经停用词/功能字表过滤后 `left_in_profile` 放行不阻塞。
- 门槛：当前 dev 数据 dry-run 达到 `unresolved=0` 且 `coverage_missing=0`，满足开启 `--write` 的前置门槛；本任务只在 dev 做只读校准，未执行 `person-build --write`，未触碰 prod。

---

## 16. 实现记录（2026-12-27）

- 分支：`feat/people-entity`（基于 `main`；设计定稿 commit `3b73bc4a`）。
- 数据层：`server/internal/model/person.go`（`Person`/`PersonFact`/`PersonTopic`/`PersonBuildRun`，`PersonFact` 唯一键 `(person_id, source_type, source_id, quote_hash)`）；`Conversation.IsEphemeral` 新列；`ConversationRepo` 单一 helper 派生 `is_ephemeral`（Create/Update/SaveExtra/UpdateExtraField/UpdateEphemeral/Fork 全部显式写含 false）；`BackfillIsEphemeral` + `CountEphemeralInconsistent` + `cmd/conversation-ephemeral-backfill`；`person_repo` / `person_fact_repo` / `person_topic_repo` / `person_build_run_repo` / `person_limits` / `person_lock`（进程内 mutex + MySQL `GET_LOCK`）；无痕排除 SQL 统一进 `buildMessageFilterQuery` 与 memory/event 查询层；`event_search.go` 抽出 `SearchEventsByKeyword`/`ListAllEvents`。
- 工具与注入：`person` 只读工具（search/get/facts，分页+游标）、`record_person` 写入口（无痕闸口 + 原话别名过滤 + `RecordPersonRunner`）；`proactiveForbiddenTools` 增 `person`/`record_person`；plan/批注只读自动暴露 `person`，`record_person` 受执行层拦截；`ctxresource` 增 `KindPerson`/`People`/`CoreRelations`/`People` 快照字段与渲染校验/cap/merge；`PromptResourceProvider` 必填 `CoreRelationLoader`/`PersonActiveLoader`（nil panic）并每轮加载核心关系 + active ids；`PromptBuilder` 增 `personRule`（toolRules，不进 `corePrinciples`）；`PersonSource`（`EmbeddingFreeSource`）实现别名匹配/最长消费/歧义组/两段式发射；`ctxflow.ContextRetriever` 在 embedding 为空/SkipRetrieval 时仍跑免 embedding 源；compaction `inherit` 路径显式过滤旧 `People` 且 `CoreRelations` 永不进 checkpoint；`resource_inject`/快照合并/预算裁剪/trace 已接。
- 写入/构建：`PersonLoop`（MiniReAct + 10 个闭包函数：search/get/create/update/add_fact/replace_fact/remove_fact/update_summary/merge/forget）与摘要生成/兜底/隐私重算；`EphemeralDestroyer` Stage A/B 按 `source_conv_id` 硬删事实 + best-effort 30s 摘要重算；`cmd/person-build` Phase A（LLM 拆种子 + 机械覆盖校验 + 覆盖失败重试 1 次→unresolved）+ Phase B enrich（分档 light/normal/heavy、工具输出截断≤4000、accepted 20/60、needs_review不退库）+ Phase C 摘要 + Phase D 单用户事务写入（锁内重解析、canonical hash、manifest 全量 before/after、备份 0600、rollback/rollback-batch 冲突清单、幂等）；`llmcost` 增 `SubRecordPerson`（turnScoped）/`SubPersonBuild`。
- Profile 退役：`重要关系` 移出 `ProfileFields`，`家庭结构` 收窄为只写无名骨架；`MigrateLegacyFields` 对最近 run=`rolled_back` 的用户跳过重退（表缺失/查询失败 Warn 继续）；`profile_consolidate` `rewriteSkipFields` 永久跳过两字段。
- 前端/消息 debug：`MessageDebugHandler` 按 `message_id` 解析归属用户并只认 active 卡（缺 `message_id` 400/越权 404/批量缓存）；`PromptXmlBlocks` 新增 `resource_zone` / `people` / `core_relations` 分支；`MessageDebugView` 高亮白名单补 person 标签；纯解析抽到 `front-end/src/utils/promptPerson.js`、`messageDebug.js` 并补 `node --test`。
- 实现/测出并修复的真实问题：
  1. `model.Person` 等曾用 `gorm:"type:datetime(3)"` 导致 SQLite 扫描 `time.Time` 失败 → 去掉显式 type（MySQL 默认仍毫秒）；
  2. `PersonFact` 唯一索引漏 `person_id` → 按设计 §4.2 修正并同步 dev 库索引；
  3. `person_source` 同人多歧义别名同句重复发射 packet → `uniqueSeen` 去重；`validMatchAlias` 先 TrimSpace 再计长；
  4. `ephemeral_destroyer` 日志短 convID 切片越界 panic → `shortID`；
  5. Phase A 校准补候选 token 最短 2 rune、功能字 `前`/`兼`、seed prompt 明确第三方具名人物、覆盖失败反馈重试 1 次；
  6. `person_topic_repo` embedding marshal 失败改 Warn 保留空值；`replace_fact` 事务内改 `TxUpdateFields`；`update_person` 支持同时改名+移除旧名；`merge_person` 先别名去重封顶 20；`stripSeedNames` 全角括号按字节移除；`message_debug_handler` `message_id` 统一 TrimSpace；`cmd/person-build` 报告写后 Chmod(0600)；`parsePersonLine` 空 id 非法行返回 null；`Config.DefaultPersonConfig` 默认非法直接 panic 不吞错；
  7. 实现期全面收口忽略错误：`json.Marshal/Unmarshal`、`DecodePersonAliases`/`EncodePersonAliases`、`ValidatePersonAliases` 失败均传播或 `Warn` 后有意降级（无静默吞错）。
- 测试与门禁结果：
  - `make ci`（build + vet + cover，TZ=UTC）通过；全仓总覆盖率 **87.68%**（31869/36345）≥ `COVER_MIN=80`；全包 `go test ./...` 全绿（38 个包）。
  - 新增产品文件（`person_*.go` / `person_source.go` / `person_rule.go` / `record_person.go` / `person.go` 等）语句覆盖合计约 **96.5%**（3383/3504，model 常量 helper 除外）；`service` 新文件 95.9–100%，`agent` 新文件 92.5–100%，`retrieval/person_source.go` 99.5%，`promptbuilder/person_rule.go` 100%，`tool/person.go`/`record_person.go` 100%，`controller/message_debug_handler.go` 95.2%，`conversation_repo.go` 94.9%，`ephemeral_destroyer.go` 96.0%，`ctxresource/resource.go` 97.5%，`resource_inject.go` 98.1%。
  - 豁免（按仓库测试约定）：`cmd/conversation-ephemeral-backfill` 薄入口无纯逻辑（逻辑在 `service.BackfillIsEphemeral` 100% 覆盖）；`cmd/person-build` 主函数 flag/装配入口未全测（`budgetLLM`/报告 0600/`writeLabel` 等纯逻辑有测）；`appinit` 纯接线由既有装配测试覆盖，不追求高覆盖；`internal/model/person.go` 的 `PersonCircleValues` 由 service 测试经包外调用覆盖（包内覆盖 0% 属跨包口径）。
  - 前端：`make ci-frontend` 通过（design-tokens 校验 + node --test 212 项全绿 + vite build 成功，构建产物已清理）；Swift `swift test` 通过（34 个 xctest target/0 failures）；UI `pytest --collect-only` 333 项正常收集（本 worktree 不跑 UI 套件，留 release `--regress`）。
  - Phase A 校准见 §15（两次 dry-run 0/0；仅 dev MySQL，未写 prod、未落报告入库）。
- 未验 / 留 release：真机聊天行为回归（常勇 badcase、record_person 新建/合并/忘掉/纠正、提示词行为、person.facts 分页、真实消息 debug 页面截图）、`person-build --mode enrich --write`/`--rollback` 真实数据演练、UI `--regress` 留 release；`AGENTS.md` 按约定本 worktree 未改（§13 待 release 收口写入；`scripts/check-agents-md.py` 当前会报 `person` 配置 key 与 `person`/`record_person` 工具表 3 项 MISSING，属预期）。

---

## 17. 评审修复记录（2026-12-28）

reviewer 复核 `3b73bc4a..e32c1a9e` 后修复的缺陷（全部带回归单测；`make ci` 总覆盖率 87.68%）：

- **写路径一致性**：`WriteUser` 在锁内事务按 `PlanUser` 快照的 `BeforeHash`（canonical row hash）复验目标卡，不一致/缺失即 `needs_review` 跳过且不覆盖在线修改；`SourceRows` 中关联计划被跳过时保留来源行；`重要关系` 源行快照查询区分 not-found 与 DB 错误（后者中止事务）。
- **预算硬中止**：新增共享 sentinel `agent.ErrBudgetExhausted`（cmd `budgetLLM` 复用）；`ExtractSeeds` 首试/重试/覆盖重试与 `PlanUser` 两条摘要失败路径遇到预算耗尽直接传播，不再吞成 `SkipReason`/`unresolved`，`main` 立即置 `BudgetExhausted` 且零写库。
- **无痕与列一致性**：`ConversationRepo.Update` 仅当本次显式带 `Extra` 时派生 `is_ephemeral`（部分更新保留原值）；`conversationExtraIsEphemeral` 损坏 JSON 改为返回错误，backfill/审计直接失败、`ListScopeRefsAfter` 记 Error 并跳过该行；backfill 更新改逐行 CAS（`WHERE id=? AND extra=?`）；`cmd/conversation-ephemeral-backfill` 写前调 `config.GuardProdWrite`。
- **Stage B 人物事实清理**：`RunPurge` 合并「会话引用行 + `person_facts.source_conv_id` 自身」解析归属用户（含空 `user_id` 历史异常行直接按 scope 硬删），会话行已缺失时不再静默跳过残留事实。
- **topic 写入**：`ResolveTopicForWrite` 在锁外完成 embedding/余弦归并预计算（无网络持锁），需新建的 pending topic 在写事务内 `CreateResolvedTopicTx` 落库并记入 manifest；损坏 embedding JSON 记 Warn 跳过；`EnsureSeeds` 仅惰性建静态种子词（不进 manifest/回滚）。
- **家庭结构迁移判定**：具名判定不再按「seed 主名子串」误伤纯无名行（`CJ的外婆同住` 不动），改为冒号/括号或 seed `source_fact_ids` 显式认领；计划被跳过时不弃用其来源行。
- **工具/查询语义**：`replace_fact` 支持只传 `new_topic`（原地更新 topic，不新增行/不触发唯一键冲突），`new_quote` 变可选；`add_candidate_alias` 非法别名也记入 `NeedsReview`；`person.search` 说明与 `personRule` 统一；`profile`/`unified_search` 描述说明 worker 工具组不含 `person`；`record_person` 失败不再把内部错误文本回传模型；`person_source`/`person_repo`/`person_topic_repo` 解析失败统一 Warn；`ListByEventIDs` 明确按 `created_at DESC, id DESC`；`ListAllActive` 分页遍历替代 500 条静默截断（查重/冲突/搜索/debug）；`message_debug_handler` 批量 person 缺 `message_id` 返回 400、nil 依赖记 Error；日志不记人物主名/别名。
- **CLI/报告**：`compare` 已实现 profile-only 基线 vs enrich 的差异输出（摘要/facts/别名计数）；`WriteUser` 遇 `ErrPersonLockBusy` 记 `skipped_locked` 且退出码非 0；报告写入失败计入非零退出码，报告改 0600 临时文件 + 原子替换。
- **未修 P3（记录）**：`getEvent` 输出总预算未把事件头计入 4000 rune；前端 `promptPerson.js` 仍按首个 `:` 切 relation/summary（relation 含冒号会错位）；`RenderSystemResources` 的 `<people>` 未传 limits 截断；等长别名并列排序未加 person id tie-break；`RestoreFactSnapshotTx`/`DeleteFactSnapshotTx` 仅按 `id` 未带 `user_id`；`PromptXmlBlocks` 非法行直接丢弃无 raw 回落。
- **新增回归测试**：`TestPersonBuildWrite_ReviewRegressionGuards`（纯无名行/跳过计划保留来源行/hash 不一致跳过）、`TestPersonBuild_BudgetErrorsPropagate`、`TestPersonRepo_ListAllActivePaginatesBeyond500`、`TestPersonTopicRepo_CreateResolvedTopicAndCorruptEmbedding`、Stage B 孤儿/空用户事实清理、`ConversationRepo.Update` 部分更新保留无痕、backfill 损坏 extra 报错、`replace_fact` topic-only、批量 debug 400 等。P3 未修项不扩范围。

## 18. 后续变更（2026-12-28）：人物摘要改人物词条体

- 决定：人物摘要从「第三人称事件式小传 2–3 段、按时间/重要度铺、目标 300–600 字」改为「人物词条体」：首句定位（主名/别名、关系/身份、最基本稳定属性）+ 中段主题化短句（家庭与关系网、习惯/偏好/性格、长期状态；分号压缩、不按日期铺）+ 尾段只留持续近况（一次性消费、单顿饭局、临时动作、家具布置等日常琐事、某天行程、金额结算、聊天/文档操作过程细节不写；长期状态、进行中的计划、关系变化、重要经历保留），优先稳定可复用信息；目标 200–400 字，硬上限仍取 `person.summary_max_runes`（默认 1200），信息少仍可 1–2 句或空串。旧摘要稳定信息保留句限定「除非被新事实覆盖或属于已被 replaced/removed 的旧事实（隐私清理变体除外）」。
- 影响文件：`server/internal/agent/person_loop_types.go`（`personSummaryTemplate` 文案与注释；`personSummaryPrivacySuffix` 增加优先覆盖保留旧摘要稳定信息，防无痕清理后隐私残留）；复用同一模板的 `person_loop` 决策循环、兜底重写、`person-build` 与隐私重算口径自动生效；`server/internal/agent/person_loop_test.go` 补新口径/反例正则断言（防旧文案回退）；`server/internal/agent/person_loop_summary_test.go` 补隐私变体覆盖普通保留约束的断言。
- 未改：`summary_max_runes`/`summary_input_facts`/`summary_input_max_runes` 等配置与输入裁剪逻辑、`update_summary` 校验文案。

## 19. 后续变更（2026-12-28）：去 ASR 别名与 core 语义统一

- 摘要模板：别名只用于识别，不罗列别名清单或写「又称…」；明显语音识别错字/同音误记不写进摘要（仅真实常用昵称/正式称呼可自然带出）；seed/enrich 的别名规则同步拒收 ASR 错字/同音误记/单次错别字。
- `is_core`：去掉「`重要关系` seed 固定 true」；两类 seed 统一由 seed LLM 按关系语义判定（核心 = 配偶/恋人/父母/子女/兄弟姐妹及配偶直系近亲；朋友/同事/前同事/一般熟人/朋友配偶等为非核心），决策循环 `personLoopInstruction` 同步口径；命中已有 active 卡仍 `is_core OR`。
- 影响文件：`server/internal/agent/person_build.go`（seed/enrich prompt 与 `add_candidate_alias` 工具说明）、`server/internal/service/person_build.go`（移除字段强制 `IsCore=true`，保留 `FieldOrigin`）、`server/internal/agent/person_loop_types.go`（摘要模板与核心关系标注说明）、`person_loop_test.go`/`person_build_test.go`/`service/person_build_test.go`（断言更新）；本地 dump 重跑后清理历史 ASR 别名（如「长交」）。
- 覆盖校验：括号别名 token 未命中任何 seed 时，仅当同一行已有姓名/别名 token 命中 seed 才忽略（别名可选，ASR 错字别名可不收录，不报 `coverage_missing`）；整行无任何匹配（名字只在括号里）仍报 `coverage_missing`；seed 漏收别名不再触发重试逼回错字别名。摘要隐私变体引用的「保留旧摘要稳定信息」改成前文条目原名，避免引用悬空。决策循环 `is_core` schema 与 D18/§5.1/§5.2/§6.7 统一到完整核心关系口径。
- 已知 P3（记录未修）：豁免按行判定，同行多个括号名且其中一个有效 seed 时（如 `阿明（明哥）、（常勇）: 兄弟` 仅有阿明 seed），其余仅括号名会被一并豁免；属极低概率非规范格式。
- 不做：v1 自动发现常珍/任恒飞等未在 profile 种子里的新人物（留 v2 `--discover`）；拼音同音匹配注入（留 v2/v3）。

## 20. 后续变更（2026-12-28）：v2 `--discover` 只读报告版实现与校准

- 决定：用户拍板走 B 方案，第一版只出报告看候选，不写人物表、不提供 `--write`/`--accept`；实现见 §8.6 / D19。
- 实现落点：
  - `server/internal/agent/person_build_discover.go`：`Discover(ctx, userID, extraSelfNames...)` —— 全历史分页（`ListByUserForDiscover`，排除无痕来源、稳定 `created_at DESC, id DESC`）、40 条/块、LLM 抽取候选、机械校验（quote 原文子串 + `ContainsAliasToken` 含名/别名、统一大小写/ASCII 词界、每 memory 只留一条且优先含名引文、证据截断优先保留含名证据）、主名/别名合法性 + 泛称/角色/self 过滤、已有卡跳过（主名/别名）、跨块合并（主名/别名 + `p.name` 补别名 + `coalesceDiscoverGroups` 循环并重叠组）、相似名按证据量判 note/conflict（不再用 relation 文案判冲突）、`strong/weak/conflict` 分类与排序、JSON 解析失败重试 1 次、预算 sentinel 传播。
  - `server/cmd/person-build/main.go` / `discover.go`：`--discover` flag；互斥校验抽为纯函数 `validateCLIFlags`（表驱动测试）；只读流程不触发 `--write`/`GuardProdWrite`/ephemeral 构建自检；用户选择 `--user` 或至少 1 条非无痕记忆的用户；用户计数失败按顺序写报告条目并继续其余用户；stdout 摘要 + `--report` 0600 JSON（含每候选证据与过滤计数）。
  - `server/internal/service/user_memory_repo.go`：`ListByUser` 排序补 `id DESC` tie-breaker；新增 `ListByUserForDiscover`（同一排序 + `ephemeralMemoryExclusion`）。
  - `server/internal/llmcost/scenario_scan_test.go`：登记 `callDiscoverLLM ChatSync background`。
- 本地 dump 校准（`xhan_helper_test`，非 prod；只读；报告在临时目录 0600 不入库）：多轮调 prompt/机械规则（去用户本人 `hx`、泛称角色/公众人物/作者排除、rm 关系文案冲突、相似名按证据量给弱方 note）后，最终跑 v5：xhan 1,393 条记忆 → **26 候选（strong 13 / conflict 0 / weak 13）**、tokens **163,781**（预算 1,000,000）；xchang 15 条记忆 → 0 候选。强候选含 志菲、赵培栋（`大哥` 合并为别名）、常珍、杨勇（`嫂子`）、任恒飞（`恒飞哥`）、小安泽、蔡明玉、CJ妈妈、任幸、刘思嘉、泽楷、王兰、老cj；弱候选含 乐乐（本轮仅 1 条）、任星/小任幸/常龙（带与强候选近似名 note）、严启钊、余忠伟、冰块、小平菇、小胡、开心、惠茜、潘晨曦、笑姐；已有卡/用户本人/作者名人未进候选。LLM 输出有波动（同名候选强/弱行数每轮略变），报告只读不落库，用户按报告人工挑选。
- 评审：reviewer 首轮 1 P1（merge 丢 `p.name` 别名）+ 5 P2（用户计数失败阻断其他用户、分页不稳定、无痕记忆未排除、引文大小写/ASCII 边界、聚合测试缺口）+ 4 P3；P1/P2 全部修复并补单测，P3 也全部处理（note 去重、报告顺序与用户顺序一致、repo 分页/无痕单测、self 测试断言可读性、CLI 校验纯函数测试）；复核无 P0/P1。最终 `make ci` 通过、覆盖率 ≥ `COVER_MIN`。
- 产出阅读页（不进 git，`.opencode` ignore）：`.opencode/html/people-entity-discover/report.html`（由临时 JSON 生成，含边界/强/弱候选证据表与主题/字号控制条）。
- 未做 / 留后续：`--accept`/写卡与人工确认、扫 messages/events、拼音/同音注入、候选写后复核；规范说明：报告含个人姓名/记忆片段，只放 0600 临时目录或 `.opencode`，不入仓库。


## 21. 后续变更（2026-12-28）：discover 已有卡近似折叠与同人裁决

- 反馈：v5 报告里 `老cj`（实为已有卡 CJ/常姣）、`常龙`（实为已有卡 常勇，别名「常勇老弟」）、`任星`/`小任幸`（实为 任幸）被错列为新候选/弱候选。
- 改动（用户拍板 B：同长单字差走轻量 LLM 裁决）：
  - `person_build_discover.go`：新增 `discoverExistingIndex.match`（exact → 前缀昵称 → 同长 ≥3 单字差 token；2 字名不猜）折叠已有卡并记 `FoldedExisting`；`mergeDiscoverNicknameGroups` 确定性合并候选间前缀昵称（小任幸→任幸）记 `FoldedCandidates` rule=`prefix_nickname`；`adjudicateSimilarGroups` + `callDiscoverAdjudicateLLM` 对剩余同长单字差候选对 LLM 裁决（`{same,canonical,reason}`；same=true 合并、错字变体不进别名、记 rule=`llm_same`；same=false 双方标 conflict；解析失败重试 1 次，预算耗尽传播）；删除旧「证据量不等只加 note」后处理；`scenario_scan_test` 登记 `callDiscoverAdjudicateLLM`。
  - `cmd/person-build/discover.go`：报告/ stdout 增加 folded_existing/folded_candidates。
  - 测试：`TestPersonBuildDiscover_FoldsExistingAndNickname`、`TestDiscoverAdjudicationRetryAndBudget`、helper/index/nickname 断言；EndToEnd/EvidenceCap 按裁决同人/不同人分支更新。
  - 本地 dump v6：1,393 条记忆 → 25 候选（strong 13 / conflict 0 / weak 12），tokens 162,732；`folded_existing`：常龙→常勇（similar_token）、老cj→CJ（prefix_nickname）；`folded_candidates`：小任幸→任幸（prefix_nickname）、任星→任幸（llm_same，reason「均为常珍与任恒飞之女，姓名同音误记，同一家庭位置」）。强候选 任幸 4 条证据、别名「任幸宝宝、小任幸」；`大哥`/`赵培栋` 本轮 LLM 未给 大哥 别名仍分列（留后续可加括号别名机械合并，未做）。
- 用户确认（2026-12-28）：**弱候选（只命中 1 条记忆）不处理**，后续靠在线聊天 `record_person` 自然生长；本报告只关注强候选与折叠记录，后续 `--accept`/写卡也只考虑强候选。
- 未做：`--accept`/写卡、括号别名机械合并、messages/events 扫描。

- 复核修复（2026-12-28）：`FoldedExisting/FoldedCandidates` 带 evidence 摘要；同 token 多张 active 卡（按卡 ID 去重）时不自动折叠；裁决后 `cleanupDiscoverConflicts` 清掉指向自身/已折叠名字的 conflict；`stripDiscoverNicknamePrefix` 结果再 normalize（老 cj）；相似名比较统一用 nrm；`runDiscover` 用户筛选/结果组装抽纯函数 `selectDiscoverUsers`/`discoverOutcome` 并补表驱动测试（count 失败继续、预算中止 stop、report 字段透传）。
- 用户更正（2026-12-28）：`任恒飞/任恒远` 确实是同一个人（ASR/输入变体），不能用「≥2 字相同后缀」把同长单字差排除；已改为 **同长 ≥3 单字差 token 也走 LLM 裁决**（同人折叠 rule=`similar_token_llm`，不同人保留候选并加 note），不再要求后缀；2 字名仍不猜（防 常珍 误中 常勇）。下一步把拼音/模糊候选生成抽为 discover 与 record_person 共用的身份消解层（见新设计文档）。
- 复核 P3（2026-12-28）：已有卡索引按卡 ID 存/返回（`existingCards[id]`，同名多卡时裁决不会取错卡）；补已有卡 `same=false` 保留候选+note、`Folded.Evidence`、已有卡 summary 进入裁决 prompt 的断言。

- 后续（2026-12-28）：discover 与在线 `record_person` 的身份消解已抽为 `service/person_identity.go` 共享层（拼音默认首读音+小多音字表、编辑距离、昵称、initials 弱 hint），discover 改 pre-generate 按信号优先级排序疑似对并加每用户 100 对上限；`record_person` precandidates 加疑似卡 hint、prompt 增加近似名核对规则、create/update/merge/alias 加模糊护栏与 ASR 别名过滤；LLM 判不同人不再降级 conflict；详见 `docs/design/people-identity-resolution/design.md`。

## 22. 后续变更（2026-12-28）：共享身份消解（ASR/模糊姓名）接入 discover 与 record_person

- 方案与实现记录见 [`docs/design/people-identity-resolution/design.md`](../people-identity-resolution/design.md)。
- 共享层 `server/internal/service/person_identity.go`（纯函数、无 DB/LLM）：`PersonIdentitySignals`（exact / prefix_nickname / edit_same_len / pinyin_same / short_nickname / edit_near / pinyin_near / pinyin_initials，按强到弱）、`IsPersonIdentityASRVariant`、`FilterPersonASRVariantAliases`、`PersonIdentityTokens`、`IsPersonIdentityNicknameOf`；拼音用 `github.com/mozillazg/go-pinyin` 默认首读音 + 小补充多音字表。
- discover：已有卡 exact/prefix 仅唯一卡 ID 折叠、多卡歧义保留+note 不折；其余信号预生成疑似对按信号优先级→既有卡→名称/ID 排序，每用户最多 100 对 LLM 裁决，超出记 `adjudication_skipped` + note；`DiscoverFolded` 增 `Signals`，确定性折叠填对应信号（`exact` 或 `prefix_nickname`）；LLM 判不同人不再标 `conflict`（保留原候选，不降级 strong）；合并候选时清理 ASR 别名与被折错字主名的派生昵称；prompt 增同字后缀昵称/同学关系等正例与张伟/张玮反例，强调名字相似不是唯一证据但同角色无冲突可判同人。
- record_person：`precandidates` 增 exact→强模糊(≤8,按信号优先级)→关键词→initials(≤3) 且总 20，命中卡带 `identity_hint` 渲染；prompt 增名字近似核对规则（同人 update、不同人 create 带区分性 relation、证据不足 none；区分性 relation 只能来自用户原话，禁止编造扩写；不写 ASR 别名）；`create_person` 名字模糊撞卡要求新 relation 非空且与每张命中卡（relation 非空）不同，拒绝时把命中卡加入 idSet 并返回 id/relation/信号；`create_person`/`update_person` 别名护栏拒绝自身 ASR 变体（昵称豁免）与其它卡 Name+Aliases 硬信号近似；`update_person(new_name)` 走同一模糊护栏（用本次生效后 relation 判定），旧 ASR 主名/现有 ASR 别名过滤、昵称保留；`merge_person` keep/merge 主名互为 ASR 变体双向拒绝并引导交换/先改名，合并别名按 keep 完整 tokens 过滤 ASR 变体（昵称保留）；`personAliasConflictWithOthers` 改为返回 error（其它卡别名 JSON 损坏 fail closed）；`tool/record_person.go` 文案提示 ASR 错字/同音变体不要作别名。
- 真实 LLM 校准（本地 dump 只读 + 定向正反例）：discover v8 12 strong / 0 conflict / 11 weak，tokens 179,210，folded：常龙→常勇、老cj→CJ、小任幸→任幸、任星→任幸；v9 12 strong / 0 conflict / 8 weak，tokens 172,189，folded：老cj→CJ、小任幸→任幸、任星→任幸（本轮流式抽取未产出常龙候选，v8/定向校准已确认折叠）；定向 discover 正例常龙→常勇、任恒远→任恒飞折叠，负例常珍↛常勇、张伟↛张玮不折叠；record_person 正例任恒远→更新已有任恒飞（facts_added，不新建/不写别名）、负例张伟 vs 已有张玮（同事）→新建张伟。
- 验收：`make ci` 全绿，覆盖率 87.81%；新改动工作区未提交（等用户确认后提交）。

## 23. 后续变更（2026-12-28）：discover `--accept` 报告驱动写卡

- 决定：人工看过 `--discover --report` 后按主名显式接受 `strong` 候选；从报告 JSON 写卡、不重跑 discover LLM（省 token 且写的就是人工审过的那份报告，避免每轮抽取波动）。`is_core` 按方案 A 在 discover 抽取时由 LLM 按 D18 语义给出（旧报告缺字段按 `false`）；默认 dry-run，`--write` 才写（prod 仍受 `CONFIRM_PROD=yes` 保护），复用 build 写路径（用户锁/备份 0600/单事务/manifest/manifest 回滚/摘要模板）。
- CLI：`person-build --accept-from <report.json> --accept 名字1,名字2 [--user <uid>] [--budget-tokens N] [--report <out>] [--write]`；`--accept-from` 与 `--accept` 必须同时提供，与 `--mode/--discover/--rollback*/--list-runs` 互斥；`--accept` 支持逗号/中文逗号/顿号/空白分隔，名字按 `NormalizePersonText` 匹配；报告多用户须 `--user` 指定；未知候选/非 strong/报告用户有错误或预算中止 → 直接失败零写；有候选 skipped 或错误退出码非 0；输出报告 0600。
- discover：`personBuildDiscoverPrompt` 增 `is_core` 规则（配偶/恋人/父母/子女/兄弟姐妹及配偶直系近亲为 true，朋友/同事等 false，不确定 false）；`discoverRawCandidate`/`discoverParsed`/`discoverGroup`/`DiscoverCandidate` 增 `IsCore bool`（`json:"is_core,omitempty"`），合并取 OR，报告 JSON 透传。
- accept 计划 `server/internal/agent/person_build_discover_accept.go::PlanDiscoverAccept`：
  - 只接受 strong；主名 `ValidatePersonName`；relation 截断到 `discoverRelationMaxRunes`（40）；批量按 user_id 重读报告 evidence 的记忆（`GetByIDsAndUser`，不允许跨用户/已删），并按记忆 `SourceConvID` 调 `Conversations.IsEphemeral` 排除当前无痕来源记忆（查询错误向上抛；旧报告重放也不会把无痕记忆写成 fact）；要求 quote 通过 `ValidatePersonQuote`（≤2000）、仍是当前记忆原文逐字子串且含主名/别名，构造 `BuildCandidateFact`（`source_type=memory`、`source_id/memory_id=记忆 id`、`source_conv_id=记忆 SourceConvID`、`topic=memory.Topic`、`said_at=memory.CreatedAt`），quote hash 去重；`BuildCandidateFact`/写库/`buildCandidateFactToModel` 统一带 `SourceConvID`（后续会话转无痕可按 scope 清理）；无有效证据跳过；
  - 别名按主名做 `FilterPersonASRVariantAliases` 过滤 ASR 变体（保留昵称）；与已有 active 卡按共享身份信号 exact/prefix_nickname 命中跳过（只建新卡，不自动 update），已有卡别名 JSON 损坏向上报错（fail closed）；
  - 逐个候选调用 `planUserWithActive(mode="discover")`（复用入口已加载的 active 快照，避免逐候选 `ListAllActive` N+1；`PlanUser` 入口也只查一次 active 后复用；接受事实走 enrich 注入、摘要走现有词条模板）；`PlanUser` 在 discover 模式命中已有卡时直接 skip（不进入 update/摘要 LLM，防竞态消耗 token）；批内候选中只有确认可写（`Create=true` 且无 SkipReason）的才把其 token 计入后续 exact/prefix_nickname 冲突检查（前一个摘要失败不误伤后一个）；`WriteUser(mode="discover")` 锁内再查已有卡/别名冲突，manifest 记全量行可 `--rollback <run-id>`。
- 输出：stdout 逐候选 action（planned/created/skipped）、aliases/relation/is_core/facts/summary_runes、跳过原因；`--report` 的 `accept` 数组含 `user_id/write/run_id/created/updated/skipped/candidates`。`--write` 且全部候选预先跳过时不产生空 run。
- 测试：`agent/person_build_discover_accept_test.go`（计划/ASR 别名过滤/证据重验/无痕来源过滤与查询错误传播/quote 超限/relation 截断/批内冲突不误伤/is_core 缺省 false/写卡+回滚/错误与空候选/摘要失败）、`agent/person_build_discover_test.go`（is_core 解析、prompt 规则、合并 OR）、`agent/person_build_discover_accept_test.go` 的 `TestPersonBuildWrite_PlanUserDiscoverSkipsExistingWithoutLLM`（`PlanUser(discover)` 命中已有卡不调摘要）、`agent/person_build_test.go`（enrich memory 来源透传 `SourceConvID` 与无来源保持 nil）；`cmd/person-build/accept_test.go`（报告读取/选人/validateCLIFlags/dry-run+write 集成/旧报告缺 is_core/plan/write 错误与锁忙/全部跳过不产生空 run/accept 报告 JSON 回读）；`make ci` 全绿，总覆盖率 87.83%（评审修复后重跑；accept 逻辑覆盖率 PlanDiscoverAccept 94.3% / runAccept 97.1% / select 100%）。
- 真实干跑（只读）：v9 报告 `--accept 任幸` dry-run（dev MySQL `xhan_helper_test`，真实 FlashLLM 摘要 1,495 tokens）：planned，aliases=任幸宝宝/小任幸，facts=3，summary_runes=86；未写库。
- 未做/边界：弱候选/conflict 不写；不扫 messages/events；不自动重跑 discover；旧报告无 `is_core` 写 false；`--accept` 不更新已有卡（撞名/确定性昵称跳过）。

## 24. 后续变更（2026-12-28）：资源区渲染可读化（去 memory id / events 分组）

- 决定：system `<events>` 近期（含摘要）在前、更早 index 在后分组；事件行 `- 标题 [event:<id>]`、`摘要：…`、缩进 `- 主题：正文`。memory id 不再渲染进 prompt（无模型消费方；snapshot / `resource_inject` JSON 仍保留完整 id）。`<resource_zone>` / `<memories>` 同步统一为无 id 记忆行，兼容旧 `- m:` 解析。详见 `docs/design/context-cache-layout/design.md` §4.3 / 后续变更。
- 影响文件：`server/internal/agent/ctxresource/resource.go`、`front-end/src/utils/promptPerson.js`、`front-end/src/utils/promptSections.js`、`front-end/src/components/PromptViewer.vue`、`front-end/src/components/PromptXmlBlocks.vue` 及对应测试；本文 §17 消息 debug 里的 `- m:` 描述按“旧格式兼容，新渲染为 `- 主题：正文`”理解。

## 25. 后续变更（2026-12-28）：macOS 只读人物面板 + 聊天人物卡 + 专属插画

- 详见 [`docs/design/people-panel/design.md`](../people-panel/design.md)。取代 §2 非目标里的「不改客户端（Swift）」和 §5.1 的结果形状：`record_person` 写成功动作（`created/updated/facts_added/summary_updated/merged`）结果补 `relation/circle/is_core` 展示字段（`none/forgotten` 不查库也不带；仍不含 summary；查库失败 `Warn` 后降级为基础三字段）。
- 后端新增只读接口：`GET /api/persons`（active 列表，核心优先 + 最近提及/更新倒序，含 `fact_count`/`total`）与 `GET /api/persons/:id`（详情 + facts 分页 `facts_limit/facts_offset`，空 aliases/facts 归一 `[]`，非 active/他人的卡一律 404）。`PersonRepo` 增 `ListActiveForPanel/CountActive`。
- macOS：`BrowsePanel` 新增 `人物`（「更多 → 内容」入口）；`PersonViewModel` + `PersonListView`（简卡网格）+ `PersonDetailOverlay`（详情弹层，facts 分页加载）；新模型 `Models/PersonModels.swift`。
- 聊天卡片：`LocalArtifact.person(PersonRef)`（`PersonArtifactProducer` 白名单动作 + data key 存在性回退 args），`record_person` 写成功推卡；同轮同一人只保留最新一张；点击走 `SidebarEntryCoordinator.openPerson` 打开右栏人物面板并弹详情。`LocalToolResultType` 新增 `person`（单向兼容：旧客户端读含该类型会话文件可能整条解码失败）。
- 插画：新增 `sidebar_person`（viewBox 140×120，两张错叠人物卡 + 人像轮廓），不复用记忆/事件图。
- 真视图预览：`client/xHelper/scripts/snapshot-persons.sh` 只编无网络叶子视图（`PersonCardView` / `PersonDetailContent` / `PersonRefCard`），NSHostingView 出浅/深色 PNG。
- 写路径仍只走聊天 `record_person`，面板只读；事件卡推送不在本次范围。

## 26. 后续变更（2026-12-29）：2 字母 ASCII 别名放开 + 否定谓语伪 token 过滤

- 决定：用户拍板 2 字母 ASCII 别名合法（与主名 2 rune 门槛一致，`CJ` 等可写可匹配；1 字母仍拒；两侧 ASCII 边界不变）。`ValidatePersonAlias`、`PersonSource.validMatchAlias`、`record_person` 描述与测试同步放开到 2 字母；ASCII 停用词补 2 字母常见英文词（is/to/an/he 等）防误命中；身份消解编辑距离信号只对纯汉字 token 启用，避免 `CJ`/`CQ`、`CJ`/`CJX` 被 ASR 硬拦。
- Phase A 机械称谓扫描对 kin token 过滤否定/谓语开头（不/没/未/完/关系/相处/感情等，`isBuildPredicateToken`），避免「和CJ丈夫完全不认识」截出「完全不认」伪 token；不把 `不` 放进全局 `buildFunctionChars`，保留「阿不都」等音译名。补端到端回归（`妻子CJ（常姣）`（2 字母别名）+ `CJ外婆/父母` + `和CJ丈夫完全不认识`）。
- 影响文件：`server/internal/service/person_limits.go`、`server/internal/service/person_identity.go`、`server/internal/agent/retrieval/person_source.go`、`server/internal/service/person_build.go`、`server/internal/tool/record_person.go` 及对应单测；prod dry-run 首次因 `CJ` 别名和 `完全不认` 阻断 `49a9…`，修复后重跑通过。
