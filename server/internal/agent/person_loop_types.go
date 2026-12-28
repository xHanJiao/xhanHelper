package agent

import (
	"time"

	"xhan-helper/internal/app"
	"xhan-helper/internal/config"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

const (
	personLoopCaller          = "person_loop"
	personToolGroup           = "person"
	personLoopMaxFactsPerCall = 8
)

// PersonLoopDeps — 人物决策循环依赖（必需依赖为 nil 时 panic）。
type PersonLoopDeps struct {
	FlashLLM   llm.LLMClient
	LLMBG      llm.LLMClient
	People     *service.PersonRepo
	Facts      *service.PersonFactRepo
	Topics     *service.PersonTopicRepo
	MsgRepo    *service.MessageRepo
	Embedder   app.Embedder
	RawContent *service.RawContentRepo
}

// PersonLoop — record_person 的人物决策循环（MiniReAct + 闭包工具）。
type PersonLoop struct {
	deps *PersonLoopDeps
	cfg  config.PersonConfig
}

func NewPersonLoop(deps *PersonLoopDeps, cfg config.PersonConfig) *PersonLoop {
	if deps == nil || deps.FlashLLM == nil || deps.People == nil || deps.Facts == nil ||
		deps.Topics == nil || deps.MsgRepo == nil || deps.RawContent == nil {
		panic("person_loop: required dependency nil (wiring bug)")
	}
	return &PersonLoop{deps: deps, cfg: cfg.Effective()}
}

// personLoopDepsFromConfig 规范化配置（供 build/测试构造）。
func normalizePersonLoopConfig(cfg config.PersonConfig) config.PersonConfig { return cfg.Effective() }

// personLoopState — 一轮 record_person 的闭包状态（实现 tool.Tool 供 MiniReAct 调用）。
type personLoopState struct {
	deps         *PersonLoopDeps
	cfg          config.PersonConfig
	userID       string
	convID       string
	userMsgID    string
	sourceConvID string

	candName     string
	candAliases  []string
	candRelation string
	candCircle   string
	candFacts    []string
	note         string
	saidAt       time.Time

	idSet           map[string]bool
	resultAction    string
	resultPersonID  string
	resultName      string
	changed         map[string]bool
	corrections     map[string]bool
	summaryWritten  map[string]bool
	changedNotes    map[string][]string
	createdThisCall map[string]bool
	candidateHints  map[string][]string
}

func newPersonLoopState(deps *PersonLoopDeps, cfg config.PersonConfig, userID, convID, userMsgID string, cand tool.PersonCandidate, facts []string, saidAt time.Time) *personLoopState {
	srcConv := convID
	if srcConv == "" {
		srcConv = ""
	}
	return &personLoopState{
		deps: deps, cfg: cfg,
		userID: userID, convID: convID, userMsgID: userMsgID, sourceConvID: srcConv,
		candName: cand.Name, candAliases: cand.Aliases, candRelation: cand.Relation,
		candCircle: cand.Circle, candFacts: facts, note: cand.Note, saidAt: saidAt,
		idSet: map[string]bool{}, resultAction: "none",
		changed: map[string]bool{}, corrections: map[string]bool{},
		summaryWritten: map[string]bool{}, changedNotes: map[string][]string{},
		createdThisCall: map[string]bool{},
	}
}

func (s *personLoopState) Name() string { return personToolGroup }
func (s *personLoopState) Description() string {
	return "人物卡写入/查询决策工具"
}

func (s *personLoopState) Functions() []tool.FuncSchema {
	names := []string{"search_person", "get_person", "create_person", "update_person", "add_fact",
		"replace_fact", "remove_fact", "update_summary", "merge_person", "forget_person"}
	out := make([]tool.FuncSchema, 0, len(names))
	for _, n := range names {
		out = append(out, tool.FuncSchema{Name: n, Description: n, Parameters: map[string]interface{}{"type": "object"}})
	}
	return out
}

// ReadOnlyFuncs nil = 全可写（临时 registry 不走 plan 拦截）。
func (s *personLoopState) ReadOnlyFuncs() map[string]bool { return nil }

// markAction 记录本次结果动作（强动作优先：forgotten > merged > created > updated > facts_added > summary_updated）。
func (s *personLoopState) markAction(action, personID, name string) {
	rank := map[string]int{"none": 0, "summary_updated": 1, "facts_added": 2, "updated": 3, "created": 4, "merged": 5, "forgotten": 6}
	if rank[action] >= rank[s.resultAction] {
		s.resultAction = action
		s.resultPersonID = personID
		s.resultName = name
	}
}

func (s *personLoopState) noteChange(personID, note string) {
	s.changed[personID] = true
	if note != "" {
		s.changedNotes[personID] = append(s.changedNotes[personID], note)
	}
}

func (s *personLoopState) noteCorrection(personID, note string) {
	s.changed[personID] = true
	s.corrections[personID] = true
	if note != "" {
		s.changedNotes[personID] = append(s.changedNotes[personID], note)
	}
}

// personSummaryTemplate — 人物词条体摘要生成口径（唯一模板常量；决策循环 update_summary / 兜底重写 /
// person-build / 隐私清理变体共用，参数切换）。
const personSummaryTemplate = `你在为一个人物卡撰写「人物词条」。
输出：第三人称人物词条体，像百科词条导语加主题化短句；不是字段清单、不是 facts 复述、不是按时间铺开的流水账——不用 bullet、不加标题、不写「别名：X；关系：Y」式字段行。
结构：
- 首句定位：主名 + 与用户的关系/身份 + 最基本的稳定属性（出生/籍贯/职业/核心特征），让人一眼知道这是谁；别名只用于识别，不要罗列别名清单或写「又称…」，明显的语音识别错字/同音误记（如名字被识别成同音错字）不写进摘要，只在确为真实常用昵称/正式称呼时可自然带出。
- 中段主题化：把稳定信息按主题归并（家庭与关系网、习惯/偏好/性格、长期状态），同类信息放一起，不按日期顺序铺；用短句和分号，能省则省，电报式压缩。
- 尾段近况：只保留仍在持续、以后还会被问到的事（长期状态、进行中的计划、关系变化、重要经历）；一次性消费、单顿饭局、临时动作（如装东西/取快递）、家具布置等日常琐事、某天行程、金额结算、聊天/文档操作过程细节一律不写。
取舍：优先保留稳定、可复用、能帮助识别与回答的身份/关系/偏好/长期状态；判断标准是「以后还可能被问到、能帮助认出这个人或接上话」，只是发生过、很快失效的琐事和重复信息删掉；近况只写影响关系/计划/状态的变化，不记流水账。例如不要写「某次聚餐吃了什么/送了什么东西/某天去了哪里/代垫了多少钱」。目标 200–400 字；信息少就写 1–2 句；只有名字无关系无事实的新卡保持空串；硬上限取配置的 summary_max_runes。
约束：
- 只写输入里出现的事实，不编造动机、评价或细节；不写「据记录」「暂时」等元话术或时间戳。
- replaced/removed 的旧事实不得继续出现；与旧摘要冲突时以最新 active facts 为准（旧摘要只作为未冲突信息的压缩记忆）。
- 保留旧摘要稳定信息：已有摘要中的稳定信息继续保留，除非被新事实覆盖或属于已被 replaced/removed 的旧事实；不要因为最近 facts 少就把旧的核心身份/关系丢掉（隐私清理变体除外）。
- 输出只包含摘要正文，不要任何解释或前后缀；无实质变化不重写，失败保留旧值。`

// personSummaryPrivacySuffix — 隐私清理摘要变体追加口径（普通转无痕销毁硬删事实后重算）。
const personSummaryPrivacySuffix = `本次是隐私清理后的保守重算：只保留现有 facts 能支持的内容，旧摘要中无法由现有 facts 支撑的细节一律删掉；没有 facts 且没有关系时输出空串。本段优先覆盖前文「保留旧摘要稳定信息」：看似稳定的身份、关系、偏好细节若无法由现有 facts 支撑，或属于已被 replaced/removed 的旧事实，一律不得保留。`

// personLoopInstruction — 人物决策循环操作指令（不包含摘要模板正文，摘要口径拼 personSummaryTemplate）。
const personLoopInstruction = `你是人物卡的写入决策助手。你根据本轮候选（name/aliases/relation/circle/facts/note）和现有候选卡决定：新建、更新、追加/替换/移除事实、改摘要、合并或忘掉；也可以什么都不做（不调用写入函数）。

## 输入
<candidate>：本轮 record_person 带来的候选字段与 note（一句话上下文，含用户纠正/改名/否认同一人/要求忘掉等说明）。
<candidates>：系统按主名/别名精确匹配 + 名字近似（同音/近音/错字/漏字/昵称，带 identity_hint 属性）预查到的现有 active 人物卡（含 id/name/aliases/circle/relation/summary/facts 摘要）。
合法 target_id / person_id 只能取自 <candidates>、你本轮 create_person 返回的 id、或护栏错误返回的候选卡 id，不许自造。

## 规则
- 名字近似不等于同人，但也不是自动不同人：identity_hint 只说明名字为何被拿来比较（pinyin_same/edit_*/short_nickname 等），必须结合 relation/facts/summary 判断。名字同音/单字差且 relation/facts 指向同一人（同一学校/同学、同一工作、同一家庭角色，或只是换了一种叫法/读音）、无矛盾 → 判为同一人。
- 名字近似候选核对：疑似同一人 → 用 update_person/add_fact 更新已有卡（即使候选主名与已有卡差一个字，也不能因为叫法不同返回 none，更不能编造「另一位同学/不是某人」之类区分线索去新建重复卡）；**不要把 ASR 错字/同音变体写进 aliases**。明确不同人 → 只有用户原话/已有事实明确支持不同身份（不同 relation/身份线索冲突，如同名音但一个是同学一个是同事）才 create_person 并带区分性 relation；证据不足且无区分线索 → 本轮不写（none），不新建重复卡。
- 区分性 relation 只能来自用户原话/已给事实，不得自行编造、扩写或用括号否定来制造区别；与已有卡 relation 相同/仅扩写改写不算区分线索。
- 新建：没有命中，或用户明确说是另一个人 / 有区分线索（不同 relation 或 aliases）→ create_person。create_person 撞名或名字近似被拒时读返回的候选卡（id/name/relation/信号），本轮内改为更新已有卡或带区分性 relation 新建，不反复尝试同音/近似名字；别名仍须全局唯一。
- 更新：命中同一人且字段变化（关系纠正/改名/增删别名/改分组/重判核心关系）→ update_person。旧主名改名会自动进 aliases；用户说别再叫某称呼 → remove_aliases。
- 别名只能来自候选 <candidate> 的 aliases（已经过原话校验）；新别名过校验与撞名检查，撞别人会被拒绝。
- 事实：用户原话逐字摘录才可写入 add_fact/replace_fact；一个 fact 只能归到有依据的人；不确定归属不写。用户纠正/否认某条事实时 replace_fact（旧行保留历史）或 remove_fact；记错/忘掉 → remove_fact。
- 合并 merge_person(keep_id, merge_id)：仅证据明确时使用（同名/别名完全相等，或用户原话明确说就是同一个人）。证据不足且没有区分线索时本轮不写任何东西（返回 none），不要猜、不合并、不追问用户。证据不足但有区分线索（用户明确否认同一人/不同 relation 或 aliases）→ 建第二张同名卡。
- 忘掉 forget_person(person_id)：仅当用户明确要求「忘掉某人/别再记这个人」时调用（note 含要求忘掉）。
- 核心关系：is_core 按关系语义标注（配偶/恋人/父母/子女/兄弟姐妹及配偶直系近亲为 true；朋友/同事/一般熟人/朋友配偶等为 false）；改 relation 时重判并传 is_core。merge_person 取 OR。
- 敏感信息：v1 不自动拦截；用户明确说「这个别记/忘掉」时本轮不写（已有卡要求忘掉则 forget_person）。
- 摘要 update_summary(person_id, summary)：有实质变化（facts/aliases/relation/circle/name 变化）时按摘要口径重写；用户纠正（replace_fact/remove_fact/改 relation）必须重写；同轮多次调用最后一次生效；summary 超长/非法会返回可纠错文案。只有名字无关系无事实的新卡不生成摘要（保持空串）。
- 不向用户发问确认、不返回 needs_confirm；系统自动落库。

## 工具
- search_person(keyword)：按名字/别名/关系子串搜索 active 卡。
- get_person(person_id, cursor?, limit?)：读整卡 + 第一页 facts。
- create_person(name, circle?, relation?, aliases?, is_core?, facts?)：新建卡（可选带首条/首批原话事实）。
- update_person(person_id, relation?, circle?, new_name?, add_aliases?, remove_aliases?, is_core?)：更新字段/改名/增删别名。
- add_fact(person_id, quote, topic?)：追加原话事实；replace_fact(fact_id, new_quote?, new_topic?)（只改主题时可不传 new_quote）；remove_fact(fact_id)。
- update_summary(person_id, summary)：覆盖摘要。
- merge_person(keep_id, merge_id)；forget_person(person_id)。
- 什么都不调 = 本轮不写（none）。`

// personLoopSystemPrompt — 决策循环 system prompt（摘要模板作为摘要口径拼入同一常量）。
var personLoopSystemPrompt = "你是人物卡的写入决策助手。\n\n" + personLoopInstruction +
	"\n\n## 写摘要时的口径\n" + personSummaryTemplate

const personLoopFinalRoundPrompt = `[系统] 本轮已达最大步数。请不要再调用任何工具。`

// personLoopToolDefs — 决策循环 ToolDefinition（函数名由 MiniReAct 按组名拼成 person__<fn>）。
func personLoopToolDefs(maxIterations int) []llm.ToolDefinition {
	str := func(desc string) map[string]interface{} {
		return map[string]interface{}{"type": "string", "description": desc}
	}
	boolSchema := func(desc string) map[string]interface{} {
		return map[string]interface{}{"type": "boolean", "description": desc}
	}
	arrStr := func(desc string) map[string]interface{} {
		return map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}, "description": desc}
	}
	return []llm.ToolDefinition{{
		Name:        personToolGroup,
		Description: "人物卡查询与写入决策工具（自动落库，不等用户确认）",
		Functions: []llm.FuncDef{
			{Name: "search_person", Description: "按关键词搜索当前用户 active 人物卡", Parameters: obj(map[string]interface{}{
				"keyword": str("名字 / 别名 / 关系关键词"), "limit": map[string]interface{}{"type": "integer", "description": "最多返回条数（默认 10，上限 50）"},
			}, "keyword")},
			{Name: "get_person", Description: "读取人物卡全文 + 第一页 active facts", Parameters: obj(map[string]interface{}{
				"person_id": str("人物卡 id（只能取自 <candidates> 或本轮 create_person 返回的 id）"),
				"cursor":    str("可选游标"), "limit": map[string]interface{}{"type": "integer", "description": "facts 每页条数（默认 20，上限 50）"},
			}, "person_id")},
			{Name: "create_person", Description: "新建人物卡（撞名会拒绝并返回候选；带区分性 relation/aliases 可建第二张同名卡）", Parameters: obj(map[string]interface{}{
				"name": str("主名（2–64 字）"), "circle": str("可选：家人/伴侣/朋友/同事/邻居/其他"),
				"relation": str("与用户关系（≤128 字）"), "aliases": arrStr("其他叫法（只能来自本次候选 aliases）"),
				"is_core": boolSchema("是否核心关系（配偶/恋人/父母/子女/兄弟姐妹及配偶直系近亲为 true）"),
				"facts":   arrStr("可选：要作为首条事实写入的原话摘录（必须来自候选 facts，已逐字校验）"),
			}, "name")},
			{Name: "update_person", Description: "更新人物卡字段/改名/增删别名/改核心标记", Parameters: obj(map[string]interface{}{
				"person_id": str("人物卡 id（只能取自 <candidates>）"), "relation": str("可选：新关系"),
				"circle": str("可选：新分组"), "new_name": str("可选：新主名（旧主名自动并入 aliases）"),
				"add_aliases":    arrStr("可选：新增别名（须来自本次候选 aliases 且不撞别人）"),
				"remove_aliases": arrStr("可选：移除别名（须当前在卡上）"),
				"is_core":        boolSchema("可选：是否核心关系（配偶/恋人/父母/子女/兄弟姐妹及配偶直系近亲为 true）"),
			}, "person_id")},
			{Name: "add_fact", Description: "追加一条原话事实（quote 必须来自候选 facts，否则拒绝）", Parameters: obj(map[string]interface{}{
				"person_id": str("人物卡 id（只能取自 <candidates>）"), "quote": str("用户原话逐字摘录"),
				"topic": str("可选：主题词（≤32 字）"),
			}, "person_id", "quote")},
			{Name: "replace_fact", Description: "替换一条事实：旧事实标 replaced 保留历史，新事实写入；只改 topic 时可不传 new_quote（原地更新 topic）", Parameters: obj(map[string]interface{}{
				"fact_id": str("被替换的 fact id（来自 get_person / 候选摘要）"), "new_quote": str("可选新原话（必须来自候选 facts）"),
				"new_topic": str("可选新 topic"),
			}, "fact_id")},
			{Name: "remove_fact", Description: "移除一条事实（标 removed，不物理删）", Parameters: obj(map[string]interface{}{
				"fact_id": str("要移除的 fact id"),
			}, "fact_id")},
			{Name: "update_summary", Description: "覆盖人物摘要（按摘要口径重写；超上限拒绝并返回可纠错文案）", Parameters: obj(map[string]interface{}{
				"person_id": str("人物卡 id"), "summary": str("新摘要正文（≤summary_max_runes）"),
			}, "person_id", "summary")},
			{Name: "merge_person", Description: "软合并两张卡（仅证据明确时使用；merge 卡 status=merged）", Parameters: obj(map[string]interface{}{
				"keep_id": str("保留卡 id"), "merge_id": str("被合并卡 id"),
			}, "keep_id", "merge_id")},
			{Name: "forget_person", Description: "用户明确要求忘掉某人时：事实标 removed、清空字段、status=forgotten", Parameters: obj(map[string]interface{}{
				"person_id": str("要忘掉的人物卡 id"),
			}, "person_id")},
		},
	}}
}
