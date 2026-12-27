# 主动任务 / 主动发现通知卡片文案（摘要 + 入口）— 方案

> 2026-12-27 · 状态：**已实现（三轮评审通过，无 P0/P1/P2；代码与单测已补齐，见 §6）**
> 关联：[`docs/design/proactive/design.md`](../proactive/design.md)、[`tech-design.md`](../proactive/tech-design.md)、[`proactive-reflection/tech-design.md`](../proactive-reflection/tech-design.md)
> 范围：只改服务端 `proactive_finish` 协议 / 投递存储 / `pending-deliveries` 展示映射与相应测试；不改会话消息正文、不改客户端模型。

## 0. 一句话

通知卡片不再复用助手消息正文的缩略，而是任务在 `proactive_finish` 里**顺手生成一组独立的卡片文案（`card_title` + `card_body`）**；卡片与系统通知展示这组短文案，点开后会话里仍是完整助手消息；模型没给或给空时回退旧文案。

## 1. 现状与问题

- 普通主动任务：`decideProactiveFinish` 把 `summary`（+ artifacts 列表）存进 `ProactiveDelivery.Body`，`Title` 取任务名。
- 主动发现（reflection）：`decideProactiveReflectionFinish` 把 `summary`（+ 来源 URL 或追问 question）存进 `ProactiveDelivery.Body`，`Title` 取 `title`（默认「主动发现」）。
- 点卡片：`ProactiveRepo.OpenDeliveries` 直接把 `d.Body` 作为新会话首条 assistant 消息 `Content`。
- 卡片与系统通知：`GET /api/proactive/pending-deliveries` 返回 `d.Title` / `d.Body`；客户端 `inAppPreviewBody` 只做 180 字截断 + 3 行 `lineLimit`，系统通知再截 120 字。

结果：卡片正文就是点开后会看到的那条助手消息的缩略复读，既没有“摘要 + 入口”的层次，也会把“来源：https://...”或长总结直接塞进卡片。

## 2. 目标与非目标

**目标**

1. 卡片文案与助手消息**同源但不同文**：同一任务结果，卡片是面向用户的短摘要 + 入口提示；会话消息保留完整内容。
2. 由任务自己在 `proactive_finish` 里生成，**不新增额外 LLM 调用**（无额外延迟/成本/服务端失败面）。
3. 模型漏传、输出为空或超长时有确定行为：清洗/截断，空则回退旧文案，不让任务因卡片文案缺失/格式问题失败。
4. 普通主动任务与主动发现（reflection）都生效；App 内卡片和系统通知共用这份卡片文案。

**非目标 / 不做**

- 不改会话首条助手消息 `Content`、会话标题生成规则。
- 不改 `proactive_history` 的完整 `Body` 返回（reflection 去重仍需完整历史正文）。
- 不新增“完成后单独调 flash 不 thinking 生成文案”的 LLM 调用（作为后续备选，见 §8）。
- 不做卡片富文本/多行 Markdown/图片/按钮；不改变卡片 UI。
- 不保留旧 App / 旧客户端兼容（该卡片功能未上线）；仅保留**旧数据/模型缺省**的文案回退。
- 不改变合并系统通知的标题规则（合并总标题固定为「主动任务有 N 条更新」；每条前缀仍取 `task_name`；单条系统通知/App 卡片标题用卡片标题）。

## 3. 方案决策

| # | 决策 |
|---|---|
| D1 | **任务自己在 `proactive_finish` 里生成**：普通任务新增 `card_title` / `card_body`；reflection 沿用现有 `title` 当卡片标题，新增 `card_body`。不另起 LLM 调用。 |
| D2 | `card_title`：面向用户的结果/行动标题（≤ 24 字）；普通任务写入 `CardTitle`；reflection 的 `CardTitle = title` 截断到 24 rune（`Title` 仍保留 ≤ 100 语义）。 |
| D3 | `card_body`：一句话摘要 + 入口（≤ 60 字）；不截取/复述 `summary` 开头，不写 Markdown / URL / 换行；`need_user` 写清需要用户做什么；不编造 summary 以外的事实。 |
| D4 | `ProactiveDelivery` 新增 `CardTitle` / `CardBody` 两列（可空列，见 §4.3）；`Title` / `Body` 语义不变（会话/历史完整内容）。 |
| D5 | `pending-deliveries` 返回**展示文案**：`title = 非空 CardTitle ? CardTitle : Title`，`body = 非空 CardBody ? CardBody : Body`；客户端不改字段，App 内卡片与系统通知自动用上。 |
| D6 | 缺省回退旧文案：`CardTitle` / `CardBody` 为空（模型漏传/旧行）时分别回退 `Title` / `Body`。**字符串内容**（缺失、null、空串、超长、换行/多空白）容错，不判 `finish_invalid`；非字符串类型（数字/数组/对象）沿用现有严格 JSON 解码规则（同 `summary` 等字段）判 `finish_invalid` / reflection failed。 |

## 4. 详细设计

### 4.1 `proactive_finish` 协议与提示词

**普通任务**（`server/internal/tool/proactive_finish.go` + `server/internal/agent/proactive_prompt.go`）：

- 在 `Functions()[0].Parameters.properties` 新增：
  - `card_title` (string)：`done/need_user` 使用的卡片标题（≤ 24 字）：一句话结果标题或行动提示（如「昨晚睡了 7h20m」「需要你确认授权」）；不要照抄任务名或 summary 开头，不带 Markdown/换行。
  - `card_body` (string)：`done/need_user` 使用的卡片摘要（≤ 60 字）：用你自己的话写一句结果要点 + 入口（如「深睡 1h50m，已写入睡眠台账」）；不要截取或复述 summary；`need_user` 写清用户要做什么；不要 URL/Markdown/换行；不要编造 summary 以外的事实。
- `proactiveBasePrompt` 的 `done` / `need_user` 条目补上这两个字段要求（`done` 的 `summary` 仍 ≤ 2000 字完整写入会话；`card_*` 只用于卡片）。
- 强制收尾轮 `proactiveForcedFinishPrompt` 补一句：`done/need_user 同时带上 card_title 与 card_body`。
- `retry` / `failed` / `silent` 不要求带卡片字段；带上的合法字符串内容也被忽略（非字符串类型仍按严格解码失败，见 §4.2）。

**普通任务严格解码 struct**（`decideProactiveFinish`，`proactive_runner.go`）必须同步新增字段，否则 `DisallowUnknownFields()` 会把带卡片字段的 finish 判为 `finish_invalid`：

```go
CardTitle string `json:"card_title"`
CardBody  string `json:"card_body"`
```

**reflection**（`server/internal/agent/proactive_reflection_finish.go` + `server/internal/agent/proactive_reflection_prompt.go`）：

- reflection 的 `title` 仍是面向用户的标题（沿用现在 `Title` → 会话标题/历史标题，上限 100）；`CardTitle` 由 `title` 截断到 24 rune 得到（提示词与 schema 描述同步说明：卡片显示最多 24 字，建议 ≤ 24 字）。
- `proactive_finish` reflection 变体 schema 新增 `card_body`（≤ 60 字），要求同 D3；`done` 的来源 URL 仍只进完整 `Body`，不进 `card_body`；`need_user` 的 `card_body` 写清追问/行动提示。
- reflection 基础 prompt 与 `proactiveReflectionForcedFinishPrompt` 补 `card_body` 要求。
- 裁决时 `deliveryCardTitle = truncateRunesStr(cleanCardTitle(title), 24)`，`deliveryCardBody = card_body`；`deliveryTitle` 保持现有的 `truncateRunesStr(title, 100)` / 默认「主动发现」语义。
- reflection 的严格解码 struct 同步新增 `CardBody string \`json:"card_body"\``；同时声明并忽略 `CardTitle string \`json:"card_title"\``（防止模型把普通任务的 `card_title` 带进 reflection finish 时被 `DisallowUnknownFields()` 判 failed；reflection 卡片标题仍取 `title`）。

**重要：字段为“选项 + 推荐必填”，不出现在 JSON Schema 顶层 `required`**（顶层 required 仍只有 `outcome`，因为 retry/failed/silent 不需要它）；由 prompt 引导模型在 `done`/`need_user` 填写；服务端不因卡片文案缺失/为空判 `finish_invalid`（见 §4.2）。

### 4.2 裁决、清洗与兜底

在普通与 reflection 裁决中统一处理卡片文案（建议抽公共 helper，如 `cleanCardCopy`）：

1. 读取 `card_title` / `card_body` 原始字符串，`strings.TrimSpace`；JSON `null` 解码到 string 即零值空串。
2. 折叠空白：把连续空白（含换行/制表/多个空格）折成单个空格，保证卡片是单段短文案。
3. 截断：`card_title` 最多 24 rune，`card_body` 最多 80 rune（提示词要求 ≤24 / ≤60，服务端上限留一点余量）；超长静默截断，不判错。
4. 空串保持空串，交给展示层回退；非字符串类型（数字/数组/对象）按现有严格解码失败处理。
5. `proactiveDecision` 新增 `deliveryCardTitle` / `deliveryCardBody`；现有 `deliveryTitle` / `deliveryBody` 含义不变（`deliveryBody` 仍是完整助手消息正文，`deliveryTitle` 仍是任务名/reflection title）。
6. 普通 `need_user(permission)` 等若缺 `card_body`：保持空，展示层回退旧 `Body`（包含 summary + question + 权限清单）；不单独拼特殊 fallback。

### 4.3 存储

- `server/internal/model/proactive.go` `ProactiveDelivery` 新增两列，**必须可空**（参照 `model/artifact.go` 的 `SourceHTML`/`Tags` 注释：SQLite `ALTER TABLE ADD COLUMN` 不接受无默认值的 `NOT NULL` 列，老库升级会让 `AutoMigrate` 失败、本地版启动 Fatal；旧行读出来 NULL 时 GORM 落到 string 为 `""`）：
  ```go
  CardTitle string `gorm:"size:200" json:"-"`
  CardBody  string `gorm:"type:text" json:"-"`
  ```
  - `json:"-"`：这两个字段只供 `PendingDeliveries` 展示映射读取，与 `Question` / `PermissionDeniedJSON` 等内部列一致；不直接序列化 model。
  - `CardBody` 服务端最多 80 rune，`type:text` 可容纳；不给 `not null` 也不给 `default`，避免 SQLite/MySQL 加列差异。
- 由现有 `AutoMigrate(AllModels()...)` 自动加列（不写手工迁移文件）。
- `server/internal/service/proactive_repo.go` `FinalizeOpts` 新增 `DeliveryCardTitle` / `DeliveryCardBody`；`FinalizeRun` 创建 `model.ProactiveDelivery` 时写入 `CardTitle` / `CardBody`。
- `applyProactiveDecision` 把 `dec.deliveryCardTitle` / `dec.deliveryCardBody` 透传进 `FinalizeOpts`（仅 done/need_user 的 delivery 分支）。
- **`OpenDeliveries` 不改**：会话标题（普通任务 `TaskName · 日期` / reflection `title` 或默认标题）与首条 assistant 消息 `Content = d.Body`（summary + artifacts / question / sources）保持现状；多卡片合并 open 仍拼接各条 `d.Body`。
- `proactive_history` 与 `GetDeliveryForUser` 不改：仍返回 `d.Title` / `d.Body` 完整内容。

### 4.4 展示读取

`server/internal/controller/proactive.go` `PendingDeliveries` 返回映射调整为：

```go
title := strings.TrimSpace(d.CardTitle)
if title == "" { title = d.Title }
body := strings.TrimSpace(d.CardBody)
if body == "" { body = d.Body }
// 响应字段名保持 "title" / "body"（卡片/通知展示契约）；不返回 card_* 键
```

- 客户端 `ProactiveDeliveryItem` 不需要改字段：`inAppDisplayTitle` 读 `title`，`inAppPreviewBody` 读 `body`（仍保留客户端 sanitize/180 字截断作为最后防线）。
- 系统通知 `ProactiveNotificationPlanner.plan` 复用 `title` / `body`：
  - 单条系统通知：标题/正文自动换成卡片文案（`title = card_title`，`body = card_body` 截 120 字）。
  - 合并系统通知：**总标题固定为「主动任务有 N 条更新」（现有规则，不改客户端）**；每条前缀名仍取 `task_name`（空时回退 `title`）；每条正文摘要自动用 `body`（即 `card_body`）截 36 字。
- `pending-deliveries` 不新增 `card_*` 响应键（没有旧客户端要兼容，也没必要把两套字段都暴露给展示层）。

### 4.5 端到端链路

```
proactive_finish(done/need_user)
  ├─ summary (+artifacts/question/sources) ──► Delivery.Body ──► OpenDeliveries 首条 assistant 消息
  ├─ title (reflection) / taskName (普通) ───► Delivery.Title ──► 回退标题 / 会话标题
  ├─ card_title (普通) / title 截 24 (reflection) ─► Delivery.CardTitle
  └─ card_body ──────────────────────────────► Delivery.CardBody
                                                    │
GET /api/proactive/pending-deliveries               ▼
  title = CardTitle || Title        ───────► App 内通知卡片 / 单条系统通知
  body  = CardBody  || Body         ───────► App 内通知卡片 / 系统通知（合并时截断）
```

## 5. 边界与失败兜底

| 场景 | 行为 |
|---|---|
| 模型只给 `summary`，不给 `card_*` | `CardTitle`/`CardBody` 为空；展示回退 `Title`/`Body`（旧行为），任务正常完成 |
| `card_body` 给空串/纯空白/null | trim 后为空 → 回退 `Body` |
| `card_*` 超长 | 截断到上限（标题 24 rune / 正文 80 rune），不报错 |
| `card_*` 带换行/Markdown | 折叠为单行；Markdown/URL 依赖 prompt 约束（客户端 sanitize 仍兜底脱敏/截断） |
| `card_*` 为数字/数组/对象 | 按现有严格解码判 `finish_invalid` / reflection failed（与 summary 类型错误一致） |
| `need_user`（普通 / reflection） | 模型在 `card_body` 写行动/追问提示；缺失时回退旧 `Body`（summary + question；permission 时含权限清单） |
| `retry` / `failed` / `silent` | 不创建 delivery，带上的合法字符串卡片字段被忽略；非字符串类型仍按严格解码失败 |
| 旧投递行（CardTitle/CardBody 为 NULL/空） | 展示层回退 `Title`/`Body` |
| 只填 `card_title` 或只填 `card_body` | 逐字段回退：填了的用新的，空的那项回退旧字段 |
| 点开卡片 | 仍是完整 `d.Body`；多卡片合并 `open` 时仍按原逻辑拼接各 `d.Body` |

## 6. 测试计划（实现时补）

服务端单测（Go）：

1. `server/internal/agent/proactive_test.go`（普通主动任务）
   - 普通 `done` 带 `card_title` / `card_body`：`dec.deliveryCardTitle` / `deliveryCardBody` 正确；`dec.deliveryBody` 仍完整 summary + artifacts（互不污染）；**带卡片字段的 finish 不触发 `DisallowUnknownFields` 失败**。
   - `need_user`（info / permission）带/不带 `card_*`：带上时正确落 decision；不带时字段为空且不返回 `finish_invalid`；permission 缺失 `card_body` 时展示回退旧 Body（含 question/权限清单）。
   - `retry` / `failed` 带合法字符串 `card_*`：字段被忽略、不判 invalid；带非字符串类型仍按严格解码失败。
   - 缺省 / 空白 / null / 只填一个字段 / 超长 / 多行 `card_*`：清洗、截断上限与逐字段回退符合 §4.2；非字符串类型（如数字/数组）按严格解码失败。
   - prompt 断言（参考 `reflection_test.go:800-808` 既有先例）：普通任务 system prompt 与 `proactiveForcedFinishPrompt` 均包含 `card_title` / `card_body` 要求。
2. `server/internal/agent/reflection_test.go`（reflection）
   - reflection `done` 带 `card_body`：`deliveryCardBody` 正确，来源 URL 不进 `card_body`；`deliveryTitle` 保持 ≤100 原值、`deliveryCardTitle` 截 24；`need_user` 同理；缺省为空不 silent。
   - `silent` / `failed` 带合法字符串 `card_*`：忽略且不判 invalid；带非字符串类型按严格解码失败；带 `card_title` 时被忽略，不判 failed。
   - prompt 断言：reflection system prompt 与 `proactiveReflectionForcedFinishPrompt` 均包含 `card_body` 要求（`card_title` 不要求）。
3. `server/internal/service/proactive_repo_test.go`
   - `FinalizeRun` 将 `CardTitle`/`CardBody` 写入 `proactive_deliveries`。
   - `OpenDeliveries` 单卡片与多卡片合并：首条 assistant 消息仍是 `d.Body` 拼接（不等于 `CardBody` 也能验证未被替换）。
4. `server/internal/controller/proactive_test.go` / `reflection_test.go`
   - `pending-deliveries` 有 `CardTitle`/`CardBody` 时返回 `title = CardTitle`、`body = CardBody`；分别只缺一个时逐字段回退 `Title`/`Body`；响应 JSON 不含 `card_title`/`card_body` 键。
   - reflection 用例更新：pending-deliveries 的卡片 body 是摘要文案，来源 URL 只在 open 后的会话消息里。
5. `server/internal/tool/reflection_tools_test.go` 的 `TestReflectionFinishSchemaAndPolicy`（普通 finish schema 断言也在该测试内）
   - `proactive_finish` 普通/reflection 变体包含新增字段、类型为 string、描述正确且顶层 required 仍只有 `outcome`。
6. `server/internal/app/proactive_migration_test.go`（P0/P1 必补）
   - 现有测试只从空库重复 AutoMigrate，抓不到老表升级问题：新增用例先手工建一份**旧版** `proactive_deliveries` 表（不含 `card_title`/`card_body`）并插入旧行，再执行 `AutoMigrate(AllModels())`，断言新列存在、旧行可读且 `CardTitle`/`CardBody` 为空串（回退路径成立）、不报 `Cannot add a NOT NULL column`。夹具可按 `init_db_test.go` 的 `legacyLlmCostDetail` 模式：旧 struct + `TableName() = "proactive_deliveries"`。
   - L4 MySQL 加列迁移用例落到 `server/internal/service/proactive_repo_mysql_l4_test.go`（`testutil.OpenL4MySQL(t)`，未设 `XHAN_MYSQL_TEST_DSN` 自动 Skip；无 `t.Parallel`、同包顺序执行）：**先注册 `t.Cleanup`**（`AutoMigrate(&model.ProactiveDelivery{})` 恢复新 schema + 删除测试旧行），再 `DropTable(&model.ProactiveDelivery{})`，用旧版 struct（`TableName() = "proactive_deliveries"`，不含 `card_title`/`card_body`）建旧表并插入旧行，再 `AutoMigrate(&model.ProactiveDelivery{})`，断言两列存在、旧行可读且 `CardTitle`/`CardBody` 为空串。cleanup 必须在 `DropTable` 之前注册，保证中途 `t.Fatal` 也不会把共享 `xhan_helper_test.proactive_deliveries` 留在缺失状态（否则同包后续 `reflection_repo_mysql_l4_test.go` 会受影响）。

客户端不需要改代码；实现后跑现有 `ProactiveCoreTests` 确认未受影响。

## 7. 影响文件（实现时）

- `server/internal/model/proactive.go`（`ProactiveDelivery` 新列，可空）
- `server/internal/tool/proactive_finish.go`（普通与 reflection schema）
- `server/internal/agent/proactive_prompt.go`、`proactive_reflection_prompt.go`（提示词）
- `server/internal/agent/proactive_runner.go`（严格解码 struct、裁决清洗/透传）
- `server/internal/agent/proactive_reflection_finish.go`（严格解码 struct、reflection 裁决）
- `server/internal/service/proactive_repo.go`（`FinalizeOpts` / `FinalizeRun`）
- `server/internal/controller/proactive.go`（`PendingDeliveries` 展示映射）
- 对应 `_test.go`（含 `app/proactive_migration_test.go`、`tool/reflection_tools_test.go`）
- 实现完成后同步 `docs/design/proactive/tech-design.md` / `docs/design/proactive-reflection/tech-design.md` 的后续变更记录

## 8. 风险与备选

1. **模型遵循率**：同一次 `proactive_finish` 里写 `summary` + `card_body`，模型可能仍照抄 summary 开头或漏填。已用 prompt 明确“不要截取/复述 summary”+ schema 描述；无法在服务端判断语义相似度，只做长度/空白清洗。若真机抽样发现遵循率差，再改为“完成后用 flash 非 thinking 调用基于 summary/question 生成卡片文案 + 校验不与 summary 相同 + 最多重试一次 + 失败回退旧文案”（与 reminder 的 `generateContent` 形态一致），不影响本次存储与展示结构。
2. **reflection 标题**：`Title` 仍 ≤100（会话/历史语义不变），`CardTitle` 单独截 24 rune；若用户想要卡片标题更长，只调 `CardTitle` 截断常量即可。
3. **`pending-deliveries` 字段语义变化**：`body` 从“完整正文”变为“卡片展示正文”；没有旧 App/旧调用方依赖完整正文（完整正文只在 open 后服务端使用），`proactive_history` 仍返回完整正文。
4. **不新增 LLM 调用**：省成本/延迟；代价是卡片文案质量绑定任务模型收尾轮的遵循度。

## 9. Review 意见回填（2026-12-27）

| 级别 | 意见 | 处理 |
|---|---|---|
| P0 | 新列 `not null` 无默认值会让 SQLite 老库 AutoMigrate 失败、本地版 Fatal | 已改 §3 D4 / §4.3：两列可空（`gorm:"size:200"` / `gorm:"type:text"`），不写 not null/default；注明 NULL→string `""` |
| P1 | 现有迁移测试只跑空库，抓不到老表升级；需补旧表升级测试与 L4 MySQL 用例 | 已补 §6.5：旧版 `proactive_deliveries` 表 + 旧行 → AutoMigrate 断言新列与旧行回退；L4 MySQL 补用例 |
| P2 | 严格解码 struct 未写明加字段，带卡片字段会 `finish_invalid` | 已补 §4.1：普通 struct 加 `CardTitle`/`CardBody`，reflection struct 加 `CardBody`；§6 补带字段成功用例 |
| P2 | D6 与严格解码对非字符串类型的矛盾 | 已改 D6 / §5：仅对字符串内容容错（缺失/null/空/超长/换行），非字符串类型沿用严格解码失败；补类型错误/null 用例 |
| P2 | reflection 卡片标题 24 vs 100 自相矛盾 | 已改 D2 / §4.1 / §8.2：`deliveryTitle` 保持 ≤100，`deliveryCardTitle = title 截 24`，schema/prompt 同步说明 |
| P2 | 测试计划缺 retry/failed/silent 忽略、逐字段回退、多卡片 open、响应无 card_*、permission 回退、schema 断言 | 已补 §6 各条（含 `tool/reflection_tools_test.go`） |
| P3 | 合并系统通知标题仍取 taskName，只有正文换成 card_body | 已在 §2 / §4.4 明确：合并标题保持任务名，客户端不改；单条通知/App 卡片用卡片标题 |
| P3 | 新列 JSON tag `omitempty` 暴露内部字段 | 已改 §4.3：两列 `json:"-"`，展示只走 `PendingDeliveries` 映射 |
| 二轮 P2 | L4 MySQL 用例写成条件句未落计划 | 已改 §6.6：明确落 `service/proactive_repo_mysql_l4_test.go`，旧表 drop/建/插旧行 → AutoMigrate → 断言新列与旧行回退，`t.Cleanup` 恢复 schema；同包顺序执行、不并行 |
| 二轮 P3 | 合并通知标题描述不准确（实际总标题固定「主动任务有 N 条更新」、每条前缀取 task_name） | 已改 §2 / §4.4 为准确描述 |
| 二轮 P3 | reflection 裁决用例位置误写为 `agent/proactive_test.go` | 已改 §6.2 指向 `agent/reflection_test.go` |
| 二轮 P3 | `retry/failed/silent` 忽略卡片字段与非字符串类型严格失败有张力 | 已在 §4.1 / §5 / §6 明确：忽略仅指合法字符串内容，非字符串类型仍严格解码失败 |
| 三轮 P3 | L4 cleanup 注册顺序未写明，中途失败会留缺表 | 已改 §6.6：明确先注册 `t.Cleanup`（恢复 AutoMigrate + 删旧行）再 DropTable |
| 三轮 P3 | 测试计划缺 prompt 新增要求断言 | 已补 §6.1 / §6.2 prompt/强制收尾 prompt 断言 |
| 三轮 P3 | reflection struct 只加 CardBody，模型带 card_title 会 failed | 已改 §4.1：reflection struct 声明并忽略 `CardTitle`，补 §6.2 用例 |
| 三轮 P3 | §6.5 schema 断言位置含糊 | 已明确 `tool/reflection_tools_test.go` 的 `TestReflectionFinishSchemaAndPolicy` |
