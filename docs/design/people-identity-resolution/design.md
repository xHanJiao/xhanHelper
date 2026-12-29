# 人物身份消解（ASR / 模糊姓名）— 方案

> 2026-12-28 · 状态：**方案已按评审修订（待复核）**
> 关联：[`docs/design/people-entity/design.md`](../people-entity/design.md)（D2、D12、D19、§8.6、§20、§21）

---

## 0. 一句话

把「两个名字是不是同一个人」从零散字符串规则抽成 **service 层共享身份消解层**：高召回生成疑似对（精确、昵称、编辑距离、拼音混同、首字母弱提示），确定性信号直接折叠，其余统一交 LLM 裁决；离线 `person-build --discover` 与在线 `record_person` 共用同一套信号，ASR 错字/同音变体不写 aliases。

---

## 1. 背景与边界

- 用户大量输入来自语音识别，名字常见同音/近音错字（常珍/长征、任幸/任星）、单字差（任恒飞/任恒远）、多/漏字、小名昵称（小任幸/任幸、老cj/CJ、阿勇/常勇、常勇哥/常勇）。现有 discover 只覆盖 exact、前缀昵称和「同长 ≥3 单字差」，漏掉同音/近音（字面差 ≥2 字）与漏字/多字。
- 用户已确认：**人物实体与 `record_person` 均未上线**，无旧数据/在线兼容负担，可直接共享同一套身份层并收紧写入口；**不做新表/新列/缓存/物化**，按需现算。
- 已定口径：`任恒飞/任恒远` 是同一人（ASR 变体）；`老cj`=CJ、`小任幸`=任幸、`常龙`=常勇、`任星`=任幸；`张伟/张玮` 是不同人（校准反例，必须由裁决判 different）；弱候选（1 条记忆）不处理；ASR 变体不写 aliases。
- 不在本轮：discover `--accept`/写卡、扫 messages/events、跨语言/方言音译、人物卡 UI、客户端 Swift、线上部署。

---

## 2. 共享身份消解层（`service/person_identity.go`）

纯函数、无 DB/LLM/全局可变状态；只生成「疑似」信号，**不做最终同人判断**（确定性昵称除外）。

### 2.1 信号定义（按优先级从强到弱）

输入均为 `service.NormalizePersonText` 后的 token 对（主名/别名）；token rune 数 < 2 不参与任何信号（exact 也不参与，名字/别名本来就 ≥2）。

| 信号 | 规则 | 确定性折叠 |
|---|---|---|
| `exact` | 规范化完全相等 | 是 |
| `prefix_nickname` | 昵称（确定性）：① `小/老/阿/大` 前缀 token（len≥2），去前缀后的 base（**≥2 字**）等于另一方完整 token（老cj/CJ、小任幸/任幸）；② 称呼后缀：token = 另一方 + `哥/姐/弟/妹` 单字（常勇哥/常勇） | 是 |
| `short_nickname` | 昵称（弱）：① `小/老/阿/大` 前缀 token，base 仅 **1 字**且等于另一方后缀（小伟/张伟、阿勇/常勇、小丽/李丽；`大哥/大姐/小弟/阿姨` 等泛称 base 不算）；② 含称呼字的后缀昵称（勇哥/常勇哥） | 否 → LLM 裁决（仅 hint + 别名豁免） |
| `edit_same_len` | 仅纯汉字：等长（≥2）且仅 1 个 rune 不同（任恒飞↔任恒远、任幸↔任星、张伟↔张玮） | 否 → LLM |
| `pinyin_same` | 模糊全拼键相等（常珍↔长征、任幸↔任星、张伟↔张玮） | 否 → LLM |
| `edit_near` | 仅纯汉字：长度差 1（漏字/多字）且编辑距离 1，较短方 ≥2 字（常勇↔常勇明） | 否 → LLM |
| `pinyin_near` | 模糊全拼键编辑距离 ≤1（键长 ≥5；常龙↔常勇 changlong/chanyong） | 否 → LLM |
| `pinyin_initials` | 首字母串相等 + 等长（≥2）+ 首音节（姓氏）模糊全拼相等（弱提示） | 否 → 仅候选 hint / discover LLM 疑似对，不参与硬拦截 |

- 组级匹配：`PersonIdentitySignals(aTokens, bTokens) []string` 取两组 token 命中的并集（按上表优先级排序去重）；`PersonIdentityTokens(name string, aliases []string) []string` 规范化/去空去重（discover group 与 record_person 共用）。
- **纯汉字前提**：`edit_same_len` / `edit_near` 与 `pinyin_same` / `pinyin_near` / `pinyin_initials` 均要求双方 token **全部由汉字组成**（纯汉字 rune、len≥2、无 ASCII/空格/标点）；ASCII 名（CJ）或混合名（CJ妈妈）不产生 edit/pinyin 信号，只走 exact/prefix_nickname/short_nickname，避免定义歧义、2 字母缩写互撞（CJ/CQ）或更长缩写（CJ/CJX）被 ASR 硬拦。
- **信号集合与用途**：
  - 确定性折叠：仅 `{exact, prefix_nickname}`；`short_nickname` 不自动折叠，只作候选 hint / LLM 疑似对 / 别名昵称豁免（`小伟/王伟`、`小丽/李丽` 这类重名风险必须由 LLM 判）。
  - `nickname` 豁免集：`{prefix_nickname, short_nickname}`；**命中 nickname 时不算 ASR 变体**（小任幸/任幸按 prefix_nickname 放行；阿勇/常勇、小伟/张伟按 short_nickname 豁免别名；常勇哥/常勇按 prefix_nickname 放行；ASCII 名不再产生 edit 信号）。
  - `ASR 信号`：`{edit_same_len, edit_near, pinyin_same, pinyin_near}`；**`pinyin_initials` 与 `short_nickname` 不参与任何硬拦截/拒绝**（张伟/张婉只是 hint，不挡建卡；`short_nickname` 仅进入 discover 疑似对/record_person 候选 hint/别名豁免）。
  - 硬护栏信号 = `prefix_nickname + ASR 信号`。
  - helper `IsPersonIdentityASRVariant(signals []string) bool` = 含任一 ASR 信号且不含 `prefix_nickname`；`FilterPersonASRVariantAliases(targetTokens, aliases) (kept, dropped []string)` 逐个别名按此过滤（供 discover merge / update rename / merge_person 共用）。

### 2.2 拼音键（新增依赖 `github.com/mozillazg/go-pinyin`）

- 新依赖：`go get github.com/mozillazg/go-pinyin`（纯 Go、无 cgo，仅 server 模块）；只用本地词典，不联网、不落库。
- 仅对纯汉字 token 生成键：逐字取**默认首读音**无声调拼音（`StyleNormal`，不启用全量异读——实测 `笑/姐/楷` 等罕见异读会产生 小胡/笑姐、泽楷/珍姐 这类假 pinyin_near）；另加小表补充常见姓名多音字（长 chang/zhang、曾 zeng/ceng、单 dan/shan/chan、解 xie/jie、仇 qiu/chou、区 qu/ou、查 cha/zha、乐 le/yue、沈 shen/chen、重 zhong/chong、行 xing/hang、朝 chao/zhao），变体封顶 16；无汉字直接返回空键（不参与 pinyin_*）。
- 逐音节做 ASR 常见混淆归一（只用于生成键，不改显示名）：
  - 声母：`zh→z`、`ch→c`、`sh→s`、`n→l`；
  - 韵母：`eng→en`、`ing→in`、`ang→an`；
  - 得到模糊全拼键；首字母取每字归一后声母首字母。
- 局限明确：多音字按库默认读音，可能漏疑似对，但不会误折叠（最大代价是未进候选对）；LLM 仍是唯一裁决者。

### 2.3 共享落点与调用关系

- 离线：`agent/person_build_discover.go` 用 `service.PersonIdentitySignals`/`FilterPersonASRVariantAliases` 替换本文件内 `discoverRunesOneDiff`/`discoverSimilarExistingToken`/`discoverSimilarNames`/`stripDiscoverNicknamePrefix`；LLM 裁决函数 `callDiscoverAdjudicateLLM` 仍留在 agent（`scenario_scan_test.go` 调用点不变）。
- 在线：`agent/person_loop.go::precandidates` 用同一信号找疑似已有卡；`person_loop_tools.go` 写入口（create/update/merge/alias）用同一层过滤/护栏。在线由决策循环 LLM 裁决，无新增 LLM 调用点。

---

## 3. 离线 `person-build --discover` 接入

### 3.1 既有卡匹配

- **确定性 exact / prefix_nickname**：按 token 建索引时保留每个 token 命中的**卡 ID 集合**（同名多卡保留多 ID）。`short_nickname` 不在此列，归入下方 LLM 疑似信号。
  - 命中卡片 ID 唯一 → 折叠，记 `folded_existing`（`rule=prefix_nickname`）。
  - exact 命中多张卡 → 保留候选 + note「与多张已有卡名字相同，未自动折叠」，**不自动折、不送 LLM 既有卡裁决**；exact 无命中但 prefix 命中多张卡 → 同样保留候选 + note 不折。exact 唯一命中优先于 prefix（不再看其它卡）。
- **其余信号（ASR 信号 + short_nickname + pinyin_initials）**：对候选组 token × 每张已有 active 卡 token 计算 `PersonIdentitySignals`，收集所有疑似卡（**排除 exact/prefix 命中多卡已保留的候选**）；按「最强信号优先级 → 卡 ID 升序」排序，逐个交 LLM 裁决（输入含已有卡 name/aliases/relation/summary、候选证据、`identity_signals`）：
  - 第一个 `same=true` → 折叠到该卡，`rule=identity_llm`，记 `folded_existing`（from/to/signals/reason/mention_rows/evidence），停止该候选后续裁决；
  - 全部 `same=false` → 保留候选，加 note「与已有卡「X」名字相近，LLM 判定不同人」（最多 3 张卡）；
  - 命中的多张卡分别裁决，不因 ID 靠前直接选第一张。
- **2 字名解禁**：2 字单字差/同音（常珍/常勇、张伟/张玮）也进入疑似并交 LLM；反例必须由 prompt/校准保证判 false（不再用「2 字名不猜」规则）。

### 3.2 候选间裁决

- 保留：主名/别名重叠合并、`prefix_nickname` 确定性合并（`folded_candidates` rule=`prefix_nickname`，别名/证据并入；合并后的别名同样过 ASR 过滤）。
- LLM 疑似对：
  - **候选对预生成并排序**：扫描候选组两两 token 信号（含 short_nickname/pinyin/edit_near/initials），得到疑似对列表；每对记录最强信号优先级（`edit_same_len > pinyin_same > short_nickname > edit_near > pinyin_near > pinyin_initials`），按「信号优先级 → 是否既有卡（既有卡优先）→ 名字/卡 ID」稳定排序；合并后端点映射到当前组并去重（同一 canonical 组对不重复调用）。
  - **上限**：每个用户本次 discover 最多 **100 个不同疑似对**调用 LLM（重试 1 次不另计对数；token 预算 `ErrBudgetExhausted` 仍硬中止）。上限按排序先处理强信号，`pinyin_initials` 弱对不会挤掉强对。超出上限的对不调用 LLM：受影响候选加 note「疑似同人裁决达到上限，仍有近似名字未比较」；`DiscoverResult` 增 `AdjudicationSkipped int`（**跳过的不同疑似对数**，按用户计；0 时不输出 `adjudication_skipped`）。
  - 裁决结果：`same=true` → 按 canonical/证据多者合并，错字变体不进 aliases（`rule=identity_llm` + reason + signals）；`same=false` → 双方保留、不折叠也不标 `conflict`（高召回疑似对里大量只是名字相近的无关人，标 conflict 会把常珍这类 strong 候选降级；`conflict` 字段保留兼容/清理 helper）。
  - **合并别名过滤**：合并时 `mergeDiscoverGroup` 会把 src.aliases 并入；先快照 canonical trusted tokens，合并后 `removeDiscoverAlias(dst, src.name)`，新并入别名相对 trusted 为 ASR 变体的丢弃（保留 nickname 类昵称与无关真实别名）；若 src 主名本身是 ASR 变体，则含 src 主名的派生昵称（如 任星→小任星）一并丢弃；被折叠的 src.name 仍只进 `folded_candidates`。
- **裁决 prompt**（`discoverAdjudicateSystemPrompt`）更新：
  - 可能情况包括语音识别错字/同音近音误记（拼音相同/相近、混同发音、漏字多字）、简称昵称；
  - **`identity_signals` 只说明「名字为何被拿来比」；但同字后缀昵称/同音误记 + 证据关系家庭位置一致无冲突可判 same=true**；提示词含正例（常龙/常勇同字后缀老弟+同属常珍弟弟、长征/常珍语音误记、任恒远/任恒飞同为大学同学）与反例（常珍/CJ姐姐 vs 常勇/CJ弟弟、张伟同学 vs 张玮同事）；
  - 证据不足、不确定、独立人物 → `same=false`。

### 3.3 报告与文档

- `DiscoverFolded` 增加 `Signals []string`（`json:"signals,omitempty"`，确定性折叠也填对应信号）；`Rule` 统一为 `exact | prefix_nickname | identity_llm`（线下新功能无兼容负担）。
- `DiscoverResult` / `cmd/person-build/discover.go` 报告透传 `Signals` 与 `AdjudicationSkipped`（>0 才输出）；`AdjudicationSkipped` 为按用户累计的跳过对数。
- 同步 `docs/design/people-entity/design.md` D19/§8.6/§21 指向本方案并更新规则口径。

---

## 4. 在线 `record_person` 接入

### 4.1 预查候选（`person_loop.go::precandidates`）

- 现有确定性 exact 匹配 + name/note 关键词子串搜索保留。
- 新增模糊预查（对全部 active 卡 `ListAllActive`，读卡 `Name+Aliases` token；任一卡 `DecodePersonAliases` 失败返回 error 向上传播，不跳过、不静默），**固定顺序与子上限**（总数维持 20）：
  1. exact 命中（主名/别名规范化相等；全部保留，按卡 ID）；
  2. 强模糊命中（`prefix_nickname` + ASR 信号 + `short_nickname`，不含 initials），按最强信号优先级（prefix→edit_same_len→pinyin_same→short_nickname→edit_near→pinyin_near）再卡 ID 排序，**子上限 8**，且不挤掉 exact；
  3. 关键词子串匹配（现有行为）；
  4. 仅 `pinyin_initials` 命中的弱候选：**子上限 3**，仅在总数仍有剩余槽位时追加。
- 结果去重；记录 `candidateHints map[personID][]string`（exact 卡不放 hint）。`renderPersonInput` 仅对有 hint 的卡加属性 `identity_hint="pinyin_same,edit_near"`（无 hint 卡保持当前 `<card ...>` 字节不变）。

### 4.2 决策循环 prompt / 主循环工具文案

- `person_loop_types.go`（`personLoopInstruction` + 输入说明）补充：
  - `<candidates>` 可能包含按名字近似（同音/近音/错字/漏字/昵称，见 `identity_hint`）找到的已有卡，不是精确命中；**名字近似本身不是同人证据**，必须结合 relation/facts/summary；
  - 同人 → `update_person`/`add_fact`，**不要把 ASR 错字/同音变体写进 aliases**；
  - 明确不同人（身份/关系线索冲突）→ `create_person` 带区分性 relation；证据不足/拿不准且无区分线索 → 本轮不写（none），不新建重复卡；
  - `create_person` 因名字近似被护栏拒绝时，读返回的候选卡（id/name/relation/信号）本轮内改为更新已有卡或放弃；**合法 target_id 规则补充：可取自 `<candidates>`、本轮 create_person 返回 id、或护栏错误返回的候选卡 id**；护栏拒绝时把返回的命中卡 id 一并加入 `s.idSet`。
- `internal/tool/record_person.go` 的 `Description` 与 `aliases` 参数说明同步：「明显 ASR 错字/同音变体不要作为别名；别名只收真实昵称/正式叫法」；不改参数 schema；`tool` 单测补文案断言。

### 4.3 写入口护栏（`person_loop_tools.go`，锁内）

硬护栏只使用 `prefix_nickname + ASR 信号`（`initials` 与 `short_nickname` 不参与拦截，只作 hint/LLM 裁决/别名豁免）；relation/card 比较统一用 `service.NormalizePersonText`。

- **`create_person` 名字模糊撞卡**（在现有 exact 同名/同别名护栏之后、同一 `withLock` 内；exact 命中卡已由旧规则处理，跳过它们）：
  - `a.Name` vs 其余 active 卡 `Name+Aliases` tokens 命中硬信号 → 若非空 `relation` 且**每张命中卡的 `relation` 均非空且规范化后都不同于新 relation** 才允许建卡；否则拒绝并返回命中卡摘要（id/name/relation）+ 信号 + 指引（同一人 update/merge；不同人需与已有卡不同的 relation）。
  - 命中卡 relation 为空视为**无可区分线索**，直接拒绝（不得因新卡带 relation 就绕过）；旧 exact 同名规则保持原样（relation 或 aliases 区分）。
- **别名防护**（`create_person` 的 aliases、`update_person` 的 `add_aliases`）：
  - 与本卡**完整 tokens（更新时用改名后的主名 + 现有别名 + 同次新增别名）**命中 `IsPersonIdentityASRVariant` → 拒绝「疑似语音识别错字/同音变体，不写入别名」（如卡 任幸 aliases=[小任幸]，新增 小任星 会被 小任幸 的 edit_same_len 拦住）；`prefix_nickname`/`short_nickname` 命中优先豁免（老cj、小任幸、阿勇、常勇哥、小伟允许）。
  - 与**其它** active 卡的 `Name+Aliases` tokens 命中硬信号（非 exact；含 prefix/ASR，不含 initials/short_nickname）→ 拒绝「别名与已有卡名字相近」。
  - exact 全局别名唯一冲突沿用 `personAliasConflictWithOthers`；**同步把该 helper 改为返回 `(conflicts []string, err error)`，所有调用方（create/update/merge）遇到别名解码失败一律返回 error（fail closed），不再 Warn 后按空别名继续**；新护栏解码其它卡别名失败同样返回错误，不静默。
- **`update_person(new_name)`**：
  - `new_name` 与其它 active 卡走与 create 相同的模糊撞卡护栏：区分判断用**本次调用生效后的 relation**（`a.Relation != nil` 用新值，否则用 `p.Relation`；即改名同时传 relation 时用新 relation，不能借同时改 relation 绕过）；生效 relation 为空或任一命中卡 relation 为空则拒绝；exact 冲突沿用现有检查。
  - **旧主名落 aliases 前过滤**：相对新主名 `IsPersonIdentityASRVariant` 的旧名不入 aliases（如 常龙→常勇 不留 常龙）；`prefix_nickname`（如 小任幸→任幸 或 任幸→小任幸）仍可作别名。现有 aliases 在最终保存前整体过 `FilterPersonASRVariantAliases(新主名tokens, newAliases)`，更正值不留 ASR 别名。
- **`merge_person(keep, merge)`**：
  - **主名互为 ASR 变体时拒绝合并**（`IsPersonIdentityASRVariant` 在 keep.Name↔merge.Name 任一方成立，对称无法确定哪张是正确主名）：返回错误「两卡主名疑似同音/错字变体，保留卡主名可能为错字；请先核对并在保留卡 `update_person` 改正主名（或交换 keep_id/merge_id 指向正确主名卡）后再合并」，不写库；补双向测试（keep=常勇/merge=常龙 与 keep=常龙/merge=常勇 均拒绝，正确名不丢）。
  - 其余合并（非 ASR 主名，如 keep=常勇、merge=常勇哥）：最终 aliases 并集（keep 现有 + merge.Name + merge aliases）过 `FilterPersonASRVariantAliases(keepTokens, ...)`：相对保留卡 tokens（keep.Name + 保留 aliases）为 ASR 变体的别名丢弃，`prefix_nickname`/`short_nickname` 类（常勇哥）保留；若 merge 主名为 ASR 变体分支已被上面拒绝，不会走到丢弃正确名。
  - 过滤只影响 aliases（merge 卡 facts 照迁）；丢弃数量只记 `Warn`（person_id + 计数，不记姓名）；测试断言 merge 后 aliases 不含 ASR 变体且保留昵称。
- 所有护栏复用 `tool.Result{Success:false, Error:...}`，不新增工具/schema/表。

---

## 5. 错误处理 / 日志 / 隐私 / 成本

- 新纯函数不返回 error（空输入返回空信号）；`go-pinyin` 无汉字不生成键，未知 rune 不 panic。
- discover 裁决沿用 `ErrBudgetExhausted` 传播与解析失败重试 1 次；上限跳过记 note + `adjudication_skipped`，不静默。
- `record_person` 的 `ListAllActive` / 别名解码错误向上返回，不静默。
- 日志只打**计数、person_id、信号枚举、LLM token 计数（usage）**；**绝不打印任何姓名/别名/证据原文**；discover 报告仍只写 0600 临时目录/stdout，不进 git。
- 成本：共享层纯本地计算；discover 新增更多疑似对 LLM 裁决（小 prompt，每用户上限 100 对，全局 token 预算兜底）；`record_person` 不新增 LLM 调用（同一决策循环多看到最多 11 个模糊候选 + hint）。

---

## 6. 校准与测试

### 6.1 校准用例（单测 + 真实 LLM 校准均覆盖）

| 对 | 期望信号 | 结果 |
|---|---|---|
| 常珍 / 长征 | `pinyin_same` | 同人折叠/疑似 |
| 任幸 / 任星 | `edit_same_len` + `pinyin_same` | 同人；错字不进 aliases |
| 任恒飞 / 任恒远 | `edit_same_len` | 同人折叠/更新已有卡 |
| 常勇 / 常龙 | `edit_same_len`（+ `pinyin_near`） | 同人折叠/更新；merge/rename 不留 常龙 别名 |
| 老cj / CJ | `prefix_nickname` | 确定性折叠；别名允许 |
| 小任幸 / 任幸 | `prefix_nickname` | 确定性合并；别名允许 |
| 阿勇 / 常勇、小伟 / 王伟 | `short_nickname`（1 字后缀） | 仅 hint + 别名豁免，交 LLM 裁决；不自动折（小伟/王伟 LLM 可判 different） |
| 常勇哥 / 常勇 | `prefix_nickname`（称呼后缀） | 昵称；merge/rename 保留别名 |
| 张伟 / 张玮 | `edit_same_len` + `pinyin_same` | LLM 必须判 different（不折叠/不自动合并） |
| 张伟 / 王伟 | `edit_same_len` | 疑似对，LLM 判 different |
| 张伟明 / 张婉敏 | 仅 `pinyin_initials` | 只作 hint，不触发硬护栏 |
| 李娜 / 李纳 | `pinyin_same` | 疑似对，按证据裁决 |
| CJ / CQ、CJ / CJX | 无 edit/pinyin（ASCII 不参与） | 不硬拦，可分别建卡；混合名 CJ妈妈 也无 edit/pinyin 信号 |

### 6.2 单测清单

- `service/person_identity_test.go`（表驱动）：各信号命中/不命中、优先级与并集、单字/空串/空别名、ASCII/混合名无 pinyin、`prefix_nickname` 全分支（前缀完整/前缀后缀/称呼后缀）、拼音混淆规则（zh/z、ch/c、sh/s、n/l、en/eng、in/ing、an/ang）、`pinyin_near` 长度门槛、initials 门槛与「不算硬拦截」helper、`IsPersonIdentityASRVariant` / `FilterPersonASRVariantAliases`（保留昵称、丢 ASR）。
- discover（`agent/person_build_discover_test.go`）：
  - 同步点：删本地 helper 后旧测试直接调用 `discoverRunesOneDiff`/`stripDiscoverNicknamePrefix`/`newDiscoverExistingIndex` 等需改为共享层/新 index 测试；2 字名解禁后 `TestPersonBuildDiscover_FoldsExistingAndNickname` 的 常珍 vs 已有常勇 会进入 LLM 裁决，mock script 补 `same=false` 并断言保留+note；旧 `Rule` 断言改 `identity_llm`。
  - 新增：pinyin 信号 same→fold（signals/evidence）、same=false 保留；候选间 pinyin/edit_near 折叠/冲突；张伟/张玮 LLM false 保持两候选；小伟/王伟、小丽/李丽 short_nickname 走 LLM 判 false 不自动折；既有卡多张同名/同 base（两张任幸 + 小任幸）不自动折 + note；多张疑似卡按序裁决；合并后 aliases 不含 ASR 变体（如 merge 别名含 typo）且保留 prefix_nickname 昵称；裁决 prompt 含 `identity_signals` 且明确「名字相似不是同人证据」；上限按强信号优先、short_nickname/initials 弱对不挤占强对、`adjudication_skipped` 计对数、预算耗尽仍传播。
- record_person（`person_loop_test.go` / `person_loop_tools_test.go`）：
  - precandidates：pinyin/edit/prefix/short_nickname 疑似卡、exact 优先、强模糊子上限 8、initials 子上限 3、总数 20；alias 解码错误传播；hint 渲染（无 hint 格式不变）；张伟/张婉 initials-only 不硬拦截。
  - `RecordInline` 脚本读 hint 后更新已有卡（不新建）；prompt 含 ASR 规则/合法 id 规则；`tool/record_person.go` 文案断言。
  - create 护栏：模糊撞卡拒绝（无 relation / relation 相同 / 命中卡 relation 为空）、不同非空 relation 允许；initials-only（张伟/张婉）不拒绝；exact 同名旧规则回归；别名拒绝（自身 ASR 变体、撞其它卡 Name+Aliases 的别名/同音）与允许（老cj、小任幸、阿勇、常勇哥、无关别名）。
  - update：new_name 模糊撞卡拒绝/允许（含 new_name+relation 同传用新 relation 判定）；改名旧 ASR 主名不入 aliases、昵称可保留；现有 ASR alias 被过滤；add_aliases 护栏（含相对现有别名 tokens：卡 任幸 aliases=[小任幸]，加 小任星 拒绝；阿勇/老cj/小任幸/常勇哥/小伟 允许）；其它卡 Name+Aliases 近似拒绝；`personAliasConflictWithOthers` 解码失败 fail closed。
  - merge：keep/merge 主名互为 ASR 变体双向拒绝（常勇/常龙 与 常龙/常勇），正确名不丢；常勇+常勇哥 保留昵称；别名含 typo 的合并过滤；冲突/上限回归。
- `cmd/person-build/discover_test.go`：`Signals` / `adjudication_skipped` 透传。
- 覆盖率：新增/改动核心逻辑 ≥90%，`make ci` 全绿且总覆盖率 ≥ `COVER_MIN`（80）。

### 6.3 真实 LLM 校准结果（2026-12-28，本地临时 SQLite + 真实 FlashLLM，不写 prod）

- **discover（`xhan_helper_test` 只读全量，1,393 条记忆）**：
  - v8（默认 prompt+rules）：12 strong / 0 conflict / 11 weak，tokens 179,210；`folded_existing`：老cj→CJ（prefix_nickname）、常龙→常勇（identity_llm，signals=`edit_same_len,pinyin_near`，reason 同字后缀老弟+同属常珍弟弟）；`folded_candidates`：小任幸→任幸（prefix_nickname）、任星→任幸（identity_llm，signals=`edit_same_len,pinyin_same,pinyin_initials`）；常珍/任恒飞/任幸/任幸宝宝等 strong 保留；常珍对 CJ/常勇/奥姐是 `LLM 判定不同人` note 未折叠。
  - v9（最终 prompt+规则）：12 strong / 0 conflict / 8 weak，tokens 172,189；`folded_existing`：老cj→CJ；`folded_candidates`：小任幸→任幸、任星→任幸（identity_llm）；本轮流式抽取随机性未产出常龙候选（v8 已产出并正确折叠），其余强候选稳定；阅读页 `.opencode/html/people-entity-discover/report.html` 已更新为 v9。
  - 旧 v7 暴露并修复的实际问题：默认之外全量异读致 小胡/笑姐、泽楷/珍姐 假 pinyin_near；`大哥` 被当 1 字前缀昵称命中 恒飞哥；`same=false` 标 conflict 把常珍/任恒飞降级成 conflict 候选；2 字名解禁后 张伟/张玮 等假阳性由 LLM false 过滤且不再污染 strong。
- **定向真实 FlashLLM 校准（临时 Go 测试 + 临时 SQLite，用完删除不入库）**：
  - discover 正例：常龙（常龙老弟，证据与常珍同场）vs 已有 常勇（常勇老弟、常珍弟弟）→ `folded_existing identity_llm`；任恒远（大学同学）vs 已有 任恒飞（大学同学，常一起吃饭）→ `folded_existing identity_llm`。
  - discover 负例：常珍（CJ 姐姐）vs 已有 常勇（CJ 弟弟）→ 不折叠；张伟（同学）vs 已有 张玮（同事）→ 不折叠。
  - record_person 正例：已有 任恒飞（大学同学），用户说「任恒远是我大学同学，今天来北京找我吃饭」→ 调用 `add_fact` 归入 任恒飞（action=`facts_added`），未新建重复卡，aliases 未写入 任恒远（仍为 `["恒飞哥"]`）。首轮 prompt 不够明确时模型曾编造 relation「大学同学（另一位同学，非任恒飞）」绕过护栏新建重复卡，已补 prompt 规则「名字同音/单字差且 relation/facts 同一人无冲突→更新已有卡；区分性 relation 只能来自用户原话，不得编造/扩写」后通过。
  - record_person 负例：已有 张玮（同事），用户说「张伟是我大学同学」→ `create_person` 新建 张伟（大学同学），未误并入 张玮。

## 7. 改动文件与实施顺序

1. `server/go.mod` / `go.sum` 新增 `github.com/mozillazg/go-pinyin`；新增 `server/internal/service/person_identity.go` + `_test.go`。
2. `server/internal/agent/person_build_discover.go` + `_test.go`（共享信号、index 多卡歧义、预生成排序疑似对+上限+计数、merge 别名过滤、prompt、测试同步）；`server/cmd/person-build/discover.go` + `_test.go`（报告字段透传）。
3. `server/internal/agent/person_loop.go` / `person_loop_types.go` / `person_loop_tools.go` + 对应测试（precandidates 排序/子上限/hint、prompt、create/update/merge/alias 护栏）；`server/internal/tool/record_person.go` + tool 测试（文案）。
4. 文档：`docs/design/people-entity/design.md` D19/§8.6/§21 同步 + 本文件补「实现结果」；`make ci`；发 reviewer 代码评审（无 P0/P1 后交付）。
5. 本地真实 LLM 校准（§6.3）并回填结果；报告/临时文件不进 git。

---

## 8. 风险与取舍

- 拼音同音召回必然带来同名/同音不同人疑似对；靠 LLM 裁决 + 证据不足不合并兜底，上限按强信号排序防成本与挤出；**误折叠率要求 0**。
- 多音字默认读音可能漏疑似对（漏召回不误伤）；当前卡量小按需现算无性能问题。
- 硬护栏排除 initials 避免误挡不同人建卡；仅 initials 相似的旧卡可能不会被预查提示（弱召回，可接受）。
- `create_person` 模糊护栏可能挡住「真不同人但 relation 相同/为空」的新卡：要求 LLM 先提供不同非空 relation（用户原话有才给），否则本轮 none（符合 D12）。
- 别名过滤可能挡掉与主名同音异字的真实昵称：按用户口径 ASR 变体不写 aliases；`prefix_nickname`（老cj/小任幸/阿勇/常勇哥）仍允许，真实无关昵称保留。
- 不做 relation 文案相似 blocking（同为同事/朋友噪声大），relation/证据只交 LLM 裁决。

---

## 9. 实现结果（2026-12-28）

- 新增/修改：`server/go.mod`/`go.sum`（go-pinyin v0.21.0）；`server/internal/service/person_identity.go` + `_test.go`；`server/internal/agent/person_build_discover.go` + `_test.go`、`person_loop.go`、`person_loop_types.go`、`person_loop_tools.go` + 测试；`server/cmd/person-build/discover.go` + `_test.go`；`server/internal/tool/record_person.go` + `_test.go`；`docs/design/people-entity/design.md`、本文件。
- 最终口径：拼音默认首读音 + 小补充多音字表（不用全量异读）；`short_nickname` 仅 hint/LLM/别名豁免，不触发硬护栏与确定性折叠；`same=false` 候选对保留不折叠、不标 conflict；discover 预生成疑似对按信号优先级排序、每用户上限 100 对、`adjudication_skipped` 计数与 note；record_person 预查 exact→强模糊(≤8)→关键词→initials(≤3)、总数 20；create/update/merge/alias 护栏按 §4.3 落地，`personAliasConflictWithOthers` 改为返回 error（解码失败 fail closed）。
- 验收：`make ci` 全绿，总覆盖率 87.81%（≥80）；核心新增逻辑单测覆盖（service/agent/tool/cmd 全部通过，agent 90.9%、tool 91.8%、service 87.6%）；本地真实 LLM 校准见 §6.3。
- 未做/留后续：读 messages/events、多音字全量词典、relation/事件文案 blocking、客户端/部署；`--accept` 写卡已在后续实现（见 `docs/design/people-entity/design.md` §23）。
- 后续（2026-12-28）：discover 新增 `is_core` 抽取字段，并落地 `--accept-from <report.json> --accept <名字,...>` 报告驱动写卡（只 strong、证据重验、复用 build 写路径可回滚），详见 `docs/design/people-entity/design.md` §23。
- 后续变更（2026-12-29）：ASCII 别名最短放开到 2 字母（`CJ` 等可写可匹配；2 字母常见英文词如 is/he/an 进停用表）；`edit_same_len`/`edit_near` 改为仅纯汉字 token 启用，避免 2 字母缩写 `CJ`/`CQ`、`CJ`/`CJX` 被 ASR 硬拦；详见 `docs/design/people-entity/design.md` §26。
