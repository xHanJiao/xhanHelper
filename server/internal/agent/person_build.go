package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"go.uber.org/zap"

	"xhan-helper/internal/app"
	"xhan-helper/internal/config"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/llmcost"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

// ErrBudgetExhausted — person-build 全局 token 预算耗尽（cmd 的 budgetLLM 复用同一 sentinel）。
var ErrBudgetExhausted = errors.New("person-build token budget exhausted")

// PersonBuilderDeps — person-build 依赖。
type PersonBuilderDeps struct {
	FlashLLM      llm.LLMClient
	People        *service.PersonRepo
	Facts         *service.PersonFactRepo
	Topics        *service.PersonTopicRepo
	Profile       *service.UserProfileFactRepo
	Memories      *service.UserMemoryRepo
	Events        *service.EventRepo
	Messages      *service.MessageRepo
	Conversations *service.ConversationRepo
	Runs          *service.PersonBuildRunRepo
	Embedder      app.Embedder
}

// PersonBuilder — cmd/person-build 的 A/B/C/D 全部可测逻辑。
type PersonBuilder struct {
	deps *PersonBuilderDeps
	cfg  config.PersonConfig
}

func NewPersonBuilder(deps *PersonBuilderDeps, cfg config.PersonConfig) *PersonBuilder {
	if deps == nil || deps.FlashLLM == nil || deps.People == nil || deps.Facts == nil || deps.Topics == nil ||
		deps.Profile == nil || deps.Memories == nil || deps.Events == nil || deps.Messages == nil || deps.Conversations == nil || deps.Runs == nil {
		panic("person_builder: required dependency nil (wiring bug)")
	}
	return &PersonBuilder{deps: deps, cfg: cfg.Effective()}
}

func (b *PersonBuilder) Config() config.PersonConfig { return b.cfg }

// BuildSourceRows 读取 Phase A 源行（直读字段名，不依赖白名单；含 outdated/pending）。
func (b *PersonBuilder) BuildSourceRows(ctx context.Context, userID string) ([]model.UserProfileFact, error) {
	all, err := b.deps.Profile.ListAllByUser(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("list profile facts: %w", err)
	}
	out := make([]model.UserProfileFact, 0, len(all))
	for _, f := range all {
		if f.Field != "重要关系" && f.Field != "家庭结构" {
			continue
		}
		if f.Status != model.FactStatusActive && f.Status != model.FactStatusOutdated && f.Status != model.FactStatusPending {
			continue
		}
		if strings.TrimSpace(f.Value) == "" {
			continue
		}
		out = append(out, f)
	}
	return out, nil
}

const personBuildSeedPrompt = `你从用户的「重要关系」「家庭结构」画像条目中拆出人物种子。
输入每行格式：<fact id="..." field="重要关系|家庭结构" status="...">原文</fact>。
规则：
- 只从每条的原文里拆人物；不得推测/编造原文没有的人名、关系、别名。
- 正常格式「人名: 关系, 简介」用冒号前前缀里的姓名（多个用、/，分隔）；括号里的内容是别名。
- 家庭结构只拆具名人物（如「弟常勇」→ 常勇）；无名骨架（如「有妻子」「父母在西安」「外婆同住」）不要造人。
- 每个 seed 必须有 source_fact_ids（来自输入的 fact id），且至少一个 source_fact_id 的原文包含该主名/别名。
- 两类 seed 统一按关系语义判断 is_core（不再按字段固定）：配偶/恋人/父母/子女/兄弟姐妹及配偶的直系近亲为 true；朋友/同事/前同事/一般熟人/朋友配偶等为 false。
- 同一人的多条合并成一个 seed。
- 原文里每个有名字的人物都要拆成 seed，包括关系描述里提到的第三方（如「爱人雪桐」「其弟弟常勇」）；不得漏人。无名角色（「外婆」「朋友」「同事」等没有具体名字）不要造人。
- 别名只能取原文出现过的叫法（2–32 字，非泛称/亲属称谓/停用词）；不把语音识别错字、同音误记、单次错别字当别名。
只输出 JSON，不要解释：
{"seeds":[{"name":"主名","aliases":["别名"],"relation":"与用户关系","circle":"家人|伴侣|朋友|同事|邻居|其他|","is_core":false,"source_fact_ids":["id"]}]}`

// seedIssuesRetryHint 把机械覆盖校验失败转成给 LLM 的修正提示（只用于本次重试请求，不写日志/仓库）。
func seedIssuesRetryHint(issues []service.BuildSeedIssue) string {
	var b strings.Builder
	b.WriteString("上次输出未通过覆盖校验：")
	for i, is := range issues {
		if i >= 12 {
			b.WriteString(fmt.Sprintf("；…等共 %d 条", len(issues)))
			break
		}
		if i > 0 {
			b.WriteString("；")
		}
		b.WriteString(is.Reason)
		if is.FactID != "" {
			b.WriteString(" (fact " + is.FactID + ")")
		}
	}
	b.WriteString("。请补齐所有具名人物 seed/别名（source_fact_ids 指向包含该名字的原文行），再输出严格 JSON。")
	return b.String()
}

func (b *PersonBuilder) callSeedLLM(ctx context.Context, userID string, rows []model.UserProfileFact, retryHint string) ([]service.BuildSeed, error) {
	var in strings.Builder
	for _, r := range rows {
		in.WriteString(fmt.Sprintf(`<fact id="%s" field="%s" status="%s">%s</fact>`+"\n", r.ID, r.Field, r.Status, xmlEscape(r.Value)))
	}
	if retryHint != "" {
		in.WriteString("\n上次输出无法解析：" + retryHint + "\n请重新输出严格 JSON。")
	}
	resp, err := b.deps.FlashLLM.ChatSync(ctx, &llm.ChatRequest{
		SystemPrompt: personBuildSeedPrompt,
		Messages:     []llm.Message{{Role: "user", Content: in.String()}},
		UserID:       userID,
	})
	if err != nil {
		return nil, err
	}
	content := strings.TrimSpace(resp.Content)
	// 容错 markdown 代码块包裹。
	content = strings.TrimPrefix(content, "```json")
	content = strings.TrimPrefix(content, "```")
	content = strings.TrimSuffix(content, "```")
	content = strings.TrimSpace(content)
	var parsed struct {
		Seeds []service.BuildSeed `json:"seeds"`
	}
	dec := json.NewDecoder(strings.NewReader(content))
	if err := dec.Decode(&parsed); err != nil {
		return nil, fmt.Errorf("parse seeds json: %w", err)
	}
	for i := range parsed.Seeds {
		if strings.TrimSpace(parsed.Seeds[i].Name) == "" {
			return nil, fmt.Errorf("seed[%d] has empty name", i)
		}
		if len(parsed.Seeds[i].SourceFactIDs) == 0 {
			return nil, fmt.Errorf("seed[%d] missing source_fact_ids", i)
		}
	}
	return parsed.Seeds, nil
}

// ExtractSeeds Phase A：LLM 拆种子（schema 失败重试 1 次）+ 机械覆盖校验。
func (b *PersonBuilder) ExtractSeeds(ctx context.Context, userID string) (seeds []service.BuildSeed, rows []model.UserProfileFact, issues []service.BuildSeedIssue, err error) {
	ctx = llmcost.WithScenario(ctx, llmcost.SubPersonBuild, llmcost.ScenarioSpec{UserID: userID, RefType: "person_build", RefID: "phase_a"})
	rows, err = b.BuildSourceRows(ctx, userID)
	if err != nil {
		return nil, nil, nil, err
	}
	if len(rows) == 0 {
		return nil, rows, nil, nil
	}
	raw, err := b.callSeedLLM(ctx, userID, rows, "")
	if err != nil {
		if errors.Is(err, ErrBudgetExhausted) {
			return nil, rows, nil, err
		}
		logging.L().Warn("[person_build] phase A first attempt failed, retry once", zap.Error(err))
		raw, err = b.callSeedLLM(ctx, userID, rows, err.Error())
		if err != nil {
			if errors.Is(err, ErrBudgetExhausted) {
				return nil, rows, nil, err
			}
			return nil, rows, []service.BuildSeedIssue{{Kind: "unresolved", Reason: "seed LLM schema 失败: " + err.Error()}}, nil
		}
	}
	seeds, issues = service.ValidateAndNormalizeBuildSeeds(rows, raw)
	if len(issues) > 0 {
		// 覆盖率不过同样重试 1 次（把失败 token 反馈给 LLM）；仍失败按 unresolved 阻断该用户。
		logging.L().Warn("[person_build] phase A coverage check failed, retry once", zap.Int("issues", len(issues)))
		retryRaw, retryErr := b.callSeedLLM(ctx, userID, rows, seedIssuesRetryHint(issues))
		if retryErr != nil {
			if errors.Is(retryErr, ErrBudgetExhausted) {
				return nil, rows, nil, retryErr
			}
			logging.L().Warn("[person_build] phase A coverage retry failed", zap.Error(retryErr))
		} else {
			retrySeeds, retryIssues := service.ValidateAndNormalizeBuildSeeds(rows, retryRaw)
			if len(retryIssues) == 0 {
				return retrySeeds, rows, nil, nil
			}
			seeds, issues = retrySeeds, retryIssues
		}
		for i := range issues {
			issues[i].Kind = "unresolved"
			issues[i].Reason = "重试 1 次后仍未通过覆盖校验: " + issues[i].Reason
		}
	}
	return seeds, rows, issues, nil
}

// ==================== Phase B enrich ====================

const (
	buildTierLight  = "light"
	buildTierNormal = "normal"
	buildTierHeavy  = "heavy"

	buildLightRounds  = 2
	buildNormalRounds = 6
	buildHeavyRounds  = 12

	buildNormalAcceptedCap = 20
	buildHeavyAcceptedCap  = 60
	buildNeedsReviewCap    = 20
	buildToolMaxRunes      = 4000
	buildItemMaxRunes      = 500
)

type BuildCandidateFact struct {
	Quote        string    `json:"quote"`
	Topic        string    `json:"topic,omitempty"`
	SourceType   string    `json:"source_type"`
	SourceID     string    `json:"source_id"`
	SaidAt       time.Time `json:"said_at"`
	SourceConvID *string   `json:"source_conv_id,omitempty"`
	EventID      *string   `json:"event_id,omitempty"`
	MemoryID     *string   `json:"memory_id,omitempty"`
}

type BuildCandidateAlias struct {
	Alias      string `json:"alias"`
	SourceType string `json:"source_type"`
	SourceID   string `json:"source_id"`
}

type BuildNeedsItem struct {
	Kind   string `json:"kind"` // fact | alias
	Text   string `json:"text"`
	Reason string `json:"reason"`
}

// BuildEnrichResult — 单个 seed enrich 结果。
type BuildEnrichResult struct {
	Seed            service.BuildSeed     `json:"seed"`
	PrescanHits     int                   `json:"prescan_hits"`
	Tier            string                `json:"tier"`
	Rounds          int                   `json:"rounds"`
	AcceptedFacts   []BuildCandidateFact  `json:"accepted_facts,omitempty"`
	AcceptedAliases []BuildCandidateAlias `json:"accepted_aliases,omitempty"`
	NeedsReview     []BuildNeedsItem      `json:"needs_review,omitempty"`
	HitLimit        bool                  `json:"hit_limit"`
}

// PreScan 确定性预扫描计数分档（≤5 light / 6–30 normal / >30 heavy）。
func (b *PersonBuilder) PreScan(ctx context.Context, userID string, seed service.BuildSeed) (int, string, error) {
	keywords := buildSeedKeywords(seed)
	if len(keywords) == 0 {
		return 0, buildTierLight, nil
	}
	hits := 0
	mems, memMore, err := b.deps.Memories.SearchMemoriesByCursor(ctx, userID, keywords, "", nil, nil, nil, 20)
	if err != nil {
		return 0, "", fmt.Errorf("prescan memories: %w", err)
	}
	hits += len(mems)
	if memMore {
		hits += 20
	}
	evs, err := service.SearchEventsByKeyword(ctx, b.deps.Events, b.deps.Memories, userID, keywords, 20)
	if err != nil {
		return 0, "", fmt.Errorf("prescan events: %w", err)
	}
	hits += len(evs)
	msgs, msgMore, err := b.deps.Messages.SearchMessagesByCursor(ctx, userID, keywords, "user", "", nil, nil, 20)
	if err != nil {
		return 0, "", fmt.Errorf("prescan messages: %w", err)
	}
	hits += len(msgs)
	if msgMore {
		hits += 20
	}
	tier := buildTierNormal
	switch {
	case hits <= 5:
		tier = buildTierLight
	case hits > 30:
		tier = buildTierHeavy
	}
	return hits, tier, nil
}

func buildSeedKeywords(seed service.BuildSeed) []string {
	seen := map[string]bool{}
	var out []string
	for _, k := range append([]string{seed.Name}, seed.Aliases...) {
		k = strings.TrimSpace(k)
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, k)
	}
	return out
}

func splitBuildKeywords(q string) []string {
	return splitKeywords(q)
}

func truncateBuildText(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

// marshalBuildToolItems 输出 items JSON，超总 rune 上限从尾部截断并标 truncated。
func marshalBuildToolItems(items []map[string]any, truncated bool) json.RawMessage {
	limit := buildToolMaxRunes
	for len(items) > 0 {
		payload := map[string]any{"items": items, "truncated": truncated}
		b, err := json.Marshal(payload)
		if err != nil {
			logging.L().Warn("[person_build] marshal tool items failed, fall back to empty", zap.Error(err))
			return json.RawMessage(`{"items":[],"truncated":true}`)
		}
		if utf8.RuneCount(b) <= limit {
			return b
		}
		items = items[:len(items)-1]
		truncated = true
	}
	return json.RawMessage(`{"items":[],"truncated":true}`)
}

type buildLoopState struct {
	deps         *PersonBuilderDeps
	userID       string
	seed         service.BuildSeed
	tier         string
	accepted     int
	acceptCap    int
	res          *BuildEnrichResult
	sourceCache  map[string]buildSourceCacheEntry
	knownAliases map[string]bool
	topics       map[string]string
}

type buildSourceCacheEntry struct {
	text string
	meta map[string]any
	err  error
}

func (s *buildLoopState) Name() string                   { return "build" }
func (s *buildLoopState) Description() string            { return "person-build 检索与候选收集工具" }
func (s *buildLoopState) ReadOnlyFuncs() map[string]bool { return nil }
func (s *buildLoopState) Functions() []tool.FuncSchema {
	names := []string{"search_memories", "search_events", "get_event", "search_messages", "add_candidate_fact", "add_candidate_alias"}
	out := make([]tool.FuncSchema, 0, len(names))
	for _, n := range names {
		out = append(out, tool.FuncSchema{Name: n, Description: n, Parameters: map[string]interface{}{"type": "object"}})
	}
	return out
}

func (s *buildLoopState) Execute(ec *tool.ExecuteContext, funcName string, args json.RawMessage) *tool.Result {
	ctx := ec.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	switch funcName {
	case "search_memories":
		return s.searchMemories(ctx, args)
	case "search_events":
		return s.searchEvents(ctx, args)
	case "get_event":
		return s.getEvent(ctx, args)
	case "search_messages":
		return s.searchMessages(ctx, args)
	case "add_candidate_fact":
		return s.addCandidateFact(ctx, args)
	case "add_candidate_alias":
		return s.addCandidateAlias(ctx, args)
	}
	return buildToolErr("unknown function: " + funcName)
}

func buildToolErr(msg string) *tool.Result { return &tool.Result{Success: false, Error: msg} }

func buildToolOK(data map[string]any) *tool.Result {
	b, err := json.Marshal(data)
	if err != nil {
		return &tool.Result{Success: false, Error: err.Error()}
	}
	return &tool.Result{Success: true, Data: b}
}

func decodeBuildArgs(args json.RawMessage, dst any) error {
	trimmed := strings.TrimSpace(string(args))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.DisallowUnknownFields()
	return dec.Decode(dst)
}

func (s *buildLoopState) searchMemories(ctx context.Context, args json.RawMessage) *tool.Result {
	var a struct {
		Keyword string `json:"keyword"`
		Limit   int    `json:"limit"`
	}
	if err := decodeBuildArgs(args, &a); err != nil {
		return buildToolErr(err.Error())
	}
	kws := splitBuildKeywords(a.Keyword)
	if len(kws) == 0 {
		return buildToolErr("keyword 不能为空")
	}
	limit := a.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 20 {
		limit = 20
	}
	rows, more, err := s.deps.Memories.SearchMemoriesByCursor(ctx, s.seedUserID(), kws, "", nil, nil, nil, limit)
	if err != nil {
		logging.L().Warn("[person_build] search_memories failed", zap.Error(err))
		return buildToolErr("检索记忆失败")
	}
	items := make([]map[string]any, 0, len(rows))
	for i := range rows {
		m := rows[i]
		it := map[string]any{
			"id": m.ID, "content": truncateBuildText(m.MemoryValue, buildItemMaxRunes),
			"topic": m.Topic, "created_at": m.CreatedAt.UTC().Format(time.RFC3339),
		}
		if m.EventID != nil {
			it["event_id"] = *m.EventID
		}
		if m.SourceConvID != nil {
			it["source_conv_id"] = *m.SourceConvID
		}
		items = append(items, it)
	}
	return &tool.Result{Success: true, Data: marshalBuildToolItems(items, more)}
}

func (s *buildLoopState) searchEvents(ctx context.Context, args json.RawMessage) *tool.Result {
	var a struct {
		Keyword string `json:"keyword"`
		Limit   int    `json:"limit"`
	}
	if err := decodeBuildArgs(args, &a); err != nil {
		return buildToolErr(err.Error())
	}
	kws := splitBuildKeywords(a.Keyword)
	if len(kws) == 0 {
		return buildToolErr("keyword 不能为空")
	}
	limit := a.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 20 {
		limit = 20
	}
	hits, err := service.SearchEventsByKeyword(ctx, s.deps.Events, s.deps.Memories, s.seedUserID(), kws, limit)
	if err != nil {
		logging.L().Warn("[person_build] search_events failed", zap.Error(err))
		return buildToolErr("检索事件失败")
	}
	items := make([]map[string]any, 0, len(hits))
	for _, h := range hits {
		items = append(items, map[string]any{
			"id": h.ID, "name": h.Name, "summary": truncateBuildText(h.Summary, buildItemMaxRunes),
			"memory_count": h.MemoryCount, "last_memory_at": h.LastMemoryAt,
		})
	}
	return &tool.Result{Success: true, Data: marshalBuildToolItems(items, false)}
}

func (s *buildLoopState) getEvent(ctx context.Context, args json.RawMessage) *tool.Result {
	var a struct {
		EventID string `json:"event_id"`
	}
	if err := decodeBuildArgs(args, &a); err != nil {
		return buildToolErr(err.Error())
	}
	id := strings.TrimSpace(a.EventID)
	if id == "" {
		return buildToolErr("event_id 不能为空")
	}
	ev, err := s.deps.Events.GetByID(ctx, s.seedUserID(), id)
	if err != nil {
		logging.L().Warn("[person_build] get_event failed", zap.Error(err))
		return buildToolErr("读取事件失败")
	}
	if ev == nil {
		return buildToolErr("事件不存在")
	}
	mems, err := s.deps.Memories.ListByEventIDs(ctx, s.seedUserID(), []string{id})
	if err != nil {
		logging.L().Warn("[person_build] get_event memories failed", zap.Error(err))
		return buildToolErr("读取事件关联记忆失败")
	}
	truncated := false
	if len(mems) > 20 {
		mems = mems[:20]
		truncated = true
	}
	items := make([]map[string]any, 0, len(mems))
	for i := range mems {
		m := mems[i]
		it := map[string]any{
			"id": m.ID, "content": truncateBuildText(m.MemoryValue, buildItemMaxRunes),
			"topic": m.Topic, "created_at": m.CreatedAt.UTC().Format(time.RFC3339),
		}
		if m.SourceConvID != nil {
			it["source_conv_id"] = *m.SourceConvID
		}
		items = append(items, it)
	}
	payload := map[string]any{
		"event": map[string]any{"id": ev.ID, "name": ev.Name, "summary": truncateBuildText(ev.Summary, buildItemMaxRunes)},
		"items": items, "truncated": truncated,
	}
	b, err := json.Marshal(payload)
	if err != nil {
		logging.L().Warn("[person_build] marshal get_event failed", zap.Error(err))
		return buildToolErr("结果序列化失败: " + err.Error())
	}
	if utf8.RuneCount(b) > buildToolMaxRunes {
		payload["items"] = marshalBuildToolItems(items, true) // rare; keep bounded
		if raw, ok := payload["items"].(json.RawMessage); ok {
			var wrapper struct {
				Items []map[string]any `json:"items"`
			}
			if uerr := json.Unmarshal(raw, &wrapper); uerr != nil {
				logging.L().Warn("[person_build] unmarshal get_event truncated items failed", zap.Error(uerr))
				return buildToolErr("结果解析失败: " + uerr.Error())
			}
			payload["items"] = wrapper.Items
			payload["truncated"] = true
		}
		b, err = json.Marshal(payload)
		if err != nil {
			logging.L().Warn("[person_build] re-marshal get_event failed", zap.Error(err))
			return buildToolErr("结果序列化失败: " + err.Error())
		}
	}
	return &tool.Result{Success: true, Data: b}
}

func (s *buildLoopState) searchMessages(ctx context.Context, args json.RawMessage) *tool.Result {
	var a struct {
		Keyword string `json:"keyword"`
		Before  string `json:"before"`
		Limit   int    `json:"limit"`
	}
	if err := decodeBuildArgs(args, &a); err != nil {
		return buildToolErr(err.Error())
	}
	kws := splitBuildKeywords(a.Keyword)
	if len(kws) == 0 {
		return buildToolErr("keyword 不能为空")
	}
	limit := a.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 30 {
		limit = 30
	}
	var before *time.Time
	if strings.TrimSpace(a.Before) != "" {
		t, err := time.Parse(time.RFC3339, strings.TrimSpace(a.Before))
		if err != nil {
			return buildToolErr("before 需为 RFC3339 时间")
		}
		before = &t
	}
	rows, more, err := s.deps.Messages.SearchMessagesByCursor(ctx, s.seedUserID(), kws, "user", "", nil, before, limit)
	if err != nil {
		logging.L().Warn("[person_build] search_messages failed", zap.Error(err))
		return buildToolErr("检索消息失败")
	}
	items := make([]map[string]any, 0, len(rows))
	for i := range rows {
		m := rows[i]
		content := m.Content
		if m.OriginalContent != nil && strings.TrimSpace(*m.OriginalContent) != "" {
			content = *m.OriginalContent
		}
		items = append(items, map[string]any{
			"id": m.ID, "content": truncateBuildText(content, buildItemMaxRunes),
			"created_at":      m.CreatedAt.UTC().Format(time.RFC3339),
			"conversation_id": m.ConversationID,
		})
	}
	return &tool.Result{Success: true, Data: marshalBuildToolItems(items, more)}
}

// seedUserID 由 Enrich 打包进 state 的 userID 字段（放在 res 无关处）。为简洁用独立字段补上。
// 注意：Go 不允许方法外挂；userID 存于 state 新增字段见下方 struct 扩展。

func (s *buildLoopState) loadSource(ctx context.Context, sourceType, sourceID string) (string, map[string]any, error) {
	key := sourceType + ":" + sourceID
	if e, ok := s.sourceCache[key]; ok {
		return e.text, e.meta, e.err
	}
	var text string
	var meta map[string]any
	var err error
	switch sourceType {
	case model.PersonSourceMessage:
		m, e := s.deps.Messages.GetByIDColsForUser(ctx, s.seedUserID(), sourceID, "id", "content", "original_content", "role", "conversation_id", "created_at")
		if e != nil {
			err = fmt.Errorf("读取消息失败: %w", e)
			break
		}
		if m == nil {
			err = fmt.Errorf("消息不存在: %s", sourceID)
			break
		}
		if eph, ee := s.deps.Conversations.IsEphemeral(ctx, m.ConversationID); ee != nil {
			err = fmt.Errorf("检查会话无痕失败: %w", ee)
			break
		} else if eph {
			err = fmt.Errorf("来源为无痕会话，跳过")
			break
		}
		if m.Role != "user" {
			err = fmt.Errorf("消息来源必须是用户消息")
			break
		}
		text = m.Content
		if m.OriginalContent != nil && strings.TrimSpace(*m.OriginalContent) != "" {
			text = *m.OriginalContent
		}
		meta = map[string]any{"said_at": m.CreatedAt}
	case model.PersonSourceMemory:
		m, e := s.deps.Memories.FindByID(ctx, s.seedUserID(), sourceID)
		if e != nil {
			err = fmt.Errorf("读取记忆失败: %w", e)
			break
		}
		if m == nil {
			err = fmt.Errorf("记忆不存在: %s", sourceID)
			break
		}
		if m.SourceConvID != nil && *m.SourceConvID != "" {
			if eph, ee := s.deps.Conversations.IsEphemeral(ctx, *m.SourceConvID); ee != nil {
				err = fmt.Errorf("检查记忆来源会话失败: %w", ee)
				break
			} else if eph {
				err = fmt.Errorf("来源为无痕会话记忆，跳过")
				break
			}
		}
		text = m.MemoryValue
		meta = map[string]any{"said_at": m.CreatedAt, "memory_id": m.ID, "event_id": m.EventID, "source_conv_id": m.SourceConvID}
	case model.PersonSourceProfile:
		f, e := s.deps.Profile.GetByID(ctx, s.seedUserID(), sourceID)
		if e != nil {
			err = fmt.Errorf("读取画像事实失败: %w", e)
			break
		}
		if f == nil {
			err = fmt.Errorf("画像事实不存在: %s", sourceID)
			break
		}
		text = f.Value
		meta = map[string]any{"said_at": f.CreatedAt}
	default:
		err = fmt.Errorf("source_type 非法: %q（可选 message/memory/profile）", sourceType)
	}
	s.sourceCache[key] = buildSourceCacheEntry{text: text, meta: meta, err: err}
	return text, meta, err
}

func (s *buildLoopState) quoteContainsSeedIdentity(quote string) bool {
	nq := service.NormalizePersonText(quote)
	for _, k := range buildSeedKeywords(s.seed) {
		if strings.Contains(nq, service.NormalizePersonText(k)) {
			return true
		}
	}
	return false
}

func (s *buildLoopState) addNeeds(kind, text, reason string) bool {
	if len(s.res.NeedsReview) >= buildNeedsReviewCap {
		return false
	}
	s.res.NeedsReview = append(s.res.NeedsReview, BuildNeedsItem{Kind: kind, Text: truncateBuildText(text, buildItemMaxRunes), Reason: reason})
	return true
}

func (s *buildLoopState) addCandidateFact(ctx context.Context, args json.RawMessage) *tool.Result {
	var a struct {
		Quote      string `json:"quote"`
		SourceType string `json:"source_type"`
		SourceID   string `json:"source_id"`
		Topic      string `json:"topic"`
		SaidAt     string `json:"said_at"`
		EventID    string `json:"event_id"`
	}
	if err := decodeBuildArgs(args, &a); err != nil {
		return buildToolErr(err.Error())
	}
	a.Quote = strings.TrimSpace(a.Quote)
	a.SourceType = strings.TrimSpace(a.SourceType)
	a.SourceID = strings.TrimSpace(a.SourceID)
	if a.Quote == "" || a.SourceID == "" {
		return buildToolErr("quote 和 source_id 必填")
	}
	if err := service.ValidatePersonQuote(a.Quote); err != nil {
		return buildToolErr(err.Error())
	}
	text, meta, err := s.loadSource(ctx, a.SourceType, a.SourceID)
	if err != nil {
		return buildToolErr(err.Error())
	}
	if !strings.Contains(text, a.Quote) {
		return buildToolErr("quote 不是该来源原文的连续子串（逐字校验失败），请直接摘录原文")
	}
	// 去重
	qh := service.PersonQuoteHash(a.Quote)
	for _, f := range s.res.AcceptedFacts {
		if f.SourceType == a.SourceType && f.SourceID == a.SourceID && service.PersonQuoteHash(f.Quote) == qh {
			return buildToolOK(map[string]any{"status": "duplicate", "accepted": false})
		}
	}
	if !s.quoteContainsSeedIdentity(a.Quote) {
		if s.addNeeds("fact", a.Quote, "quote 不含 seed 名字/别名") {
			return buildToolOK(map[string]any{"status": "needs_review", "accepted": false})
		}
		return buildToolOK(map[string]any{"status": "rejected", "accepted": false, "reason": "needs_review 已达上限"})
	}
	if s.accepted >= s.acceptCap {
		s.res.HitLimit = true
		return buildToolOK(map[string]any{"status": "rejected", "accepted": false, "reason": fmt.Sprintf("accepted 已达分档上限 %d", s.acceptCap)})
	}
	saidAt := time.Now()
	if t, ok := meta["said_at"].(time.Time); ok && !t.IsZero() {
		saidAt = t
	}
	if strings.TrimSpace(a.SaidAt) != "" {
		if t, perr := time.Parse(time.RFC3339, strings.TrimSpace(a.SaidAt)); perr == nil {
			saidAt = t
		}
	}
	f := BuildCandidateFact{Quote: a.Quote, Topic: strings.TrimSpace(a.Topic), SourceType: a.SourceType, SourceID: a.SourceID, SaidAt: saidAt}
	if mid, ok := meta["memory_id"].(string); ok && mid != "" {
		f.MemoryID = &mid
	}
	if cid, ok := meta["source_conv_id"].(*string); ok && cid != nil && *cid != "" {
		f.SourceConvID = cid
	}
	if eid, ok := meta["event_id"].(*string); ok && eid != nil && *eid != "" {
		f.EventID = eid
	}
	if a.EventID != "" {
		eventID := a.EventID
		f.EventID = &eventID
	}
	s.res.AcceptedFacts = append(s.res.AcceptedFacts, f)
	s.accepted++
	return buildToolOK(map[string]any{"status": "accepted", "accepted": true,
		"source_type": f.SourceType, "source_id": f.SourceID, "said_at": f.SaidAt.UTC().Format(time.RFC3339)})
}

func (s *buildLoopState) addCandidateAlias(ctx context.Context, args json.RawMessage) *tool.Result {
	var a struct {
		Alias      string `json:"alias"`
		SourceType string `json:"source_type"`
		SourceID   string `json:"source_id"`
	}
	if err := decodeBuildArgs(args, &a); err != nil {
		return buildToolErr(err.Error())
	}
	a.Alias = strings.TrimSpace(a.Alias)
	a.SourceType = strings.TrimSpace(a.SourceType)
	a.SourceID = strings.TrimSpace(a.SourceID)
	if a.Alias == "" || a.SourceID == "" {
		return buildToolErr("alias 和 source_id 必填")
	}
	if a.SourceType != model.PersonSourceMessage {
		return buildToolErr("别名只允许来自用户消息原文（source_type=message）")
	}
	if err := service.ValidatePersonAlias(a.Alias); err != nil {
		if s.addNeeds("alias", a.Alias, err.Error()) {
			return buildToolOK(map[string]any{"status": "needs_review", "accepted": false, "reason": err.Error()})
		}
		return buildToolOK(map[string]any{"status": "rejected", "accepted": false, "reason": "needs_review 已达上限"})
	}
	text, _, err := s.loadSource(ctx, a.SourceType, a.SourceID)
	if err != nil {
		return buildToolErr(err.Error())
	}
	if !strings.Contains(text, a.Alias) {
		return buildToolErr("alias 不是该消息原文的连续子串（逐字校验失败）")
	}
	// 同消息必须同时出现 seed 主名或已知别名
	ntext := service.NormalizePersonText(text)
	cooccur := false
	for _, k := range buildSeedKeywords(s.seed) {
		if strings.Contains(ntext, service.NormalizePersonText(k)) {
			cooccur = true
			break
		}
	}
	if !cooccur {
		for known := range s.knownAliases {
			if known != "" && strings.Contains(ntext, known) {
				cooccur = true
				break
			}
		}
	}
	if !cooccur {
		if s.addNeeds("alias", a.Alias, "同消息未同时出现 seed 主名/已知别名") {
			return buildToolOK(map[string]any{"status": "needs_review", "accepted": false})
		}
		return buildToolOK(map[string]any{"status": "rejected", "accepted": false, "reason": "needs_review 已达上限"})
	}
	// 与其他 active 卡别名/主名冲突 → needs_review
	all, lerr := s.deps.People.ListAllActive(ctx, s.seedUserID())
	if lerr != nil {
		return buildToolErr("检查已有卡别名冲突失败")
	}
	nrmAlias := service.NormalizePersonText(a.Alias)
	for i := range all {
		p := &all[i]
		if service.PersonHasNameOrAlias(p, nrmAlias) {
			if s.addNeeds("alias", a.Alias, "与已有卡 "+p.ID+" 别名冲突") {
				return buildToolOK(map[string]any{"status": "needs_review", "accepted": false})
			}
			return buildToolOK(map[string]any{"status": "rejected", "accepted": false, "reason": "needs_review 已达上限"})
		}
	}
	for _, ca := range s.res.AcceptedAliases {
		if service.NormalizePersonText(ca.Alias) == nrmAlias {
			return buildToolOK(map[string]any{"status": "duplicate", "accepted": false})
		}
	}
	s.res.AcceptedAliases = append(s.res.AcceptedAliases, BuildCandidateAlias{Alias: a.Alias, SourceType: a.SourceType, SourceID: a.SourceID})
	s.knownAliases[nrmAlias] = true
	return buildToolOK(map[string]any{"status": "accepted", "accepted": true})
}

// seedUserID 实现放在 buildLoopState 的方法里（state 新增 userID 字段）。
func (s *buildLoopState) seedUserID() string { return s.userID }

// buildToolDefs — Phase B 工具定义（组名 build，函数名由 MiniReAct 拼 build__<fn>）。
func buildToolDefs() []llm.ToolDefinition {
	str := func(desc string) map[string]interface{} {
		return map[string]interface{}{"type": "string", "description": desc}
	}
	return []llm.ToolDefinition{{
		Name:        "build",
		Description: "person-build 检索与候选收集（只读检索 + 只收集候选，不落库）",
		Functions: []llm.FuncDef{
			{Name: "search_memories", Description: "按关键词 OR 检索全部历史记忆（新→旧，默认/上限 20 条，每条截断 500 字）", Parameters: obj(map[string]interface{}{
				"keyword": str("名字/别名词/关键词（空格或逗号分隔，OR 语义）"), "limit": map[string]interface{}{"type": "integer", "description": "1-20"},
			}, "keyword")},
			{Name: "search_events", Description: "按关键词 OR 检索事件（名称/summary/归属记忆，默认/上限 20 条）", Parameters: obj(map[string]interface{}{
				"keyword": str("关键词（空格或逗号分隔）"), "limit": map[string]interface{}{"type": "integer", "description": "1-20"},
			}, "keyword")},
			{Name: "get_event", Description: "读取事件摘要 + 最多 20 条关联记忆（每条截断 500 字）", Parameters: obj(map[string]interface{}{
				"event_id": str("事件 id"),
			}, "event_id")},
			{Name: "search_messages", Description: "按关键词 OR 检索用户历史消息原文（全历史无时间窗，默认 20/上限 30 条，每条截断 500 字；before 翻页）", Parameters: obj(map[string]interface{}{
				"keyword": str("关键词（空格或逗号分隔）"), "before": str("可选 RFC3339 时间，只取该时间之前的消息"),
				"limit": map[string]interface{}{"type": "integer", "description": "1-30"},
			}, "keyword")},
			{Name: "add_candidate_fact", Description: "收集一条候选事实（quote 必须是来源原文的连续子串；含 seed 名字/别名才 accepted，否则 needs_review；需用 topic 归类）", Parameters: obj(map[string]interface{}{
				"quote": str("来源原文的逐字连续片段"), "source_type": str("message | memory | profile"),
				"source_id": str("来源 id（message/memory/profile fact id）"), "topic": str("可选主题词（≤32 字）"),
				"said_at": str("可选 RFC3339 时间"), "event_id": str("可选关联事件 id"),
			}, "quote", "source_type", "source_id")},
			{Name: "add_candidate_alias", Description: "收集一条候选别名（只允许来自用户消息原文，须与该消息里 seed 主名/已知别名同时出现；不收语音识别错字/同音误记/单次错别字）", Parameters: obj(map[string]interface{}{
				"alias": str("别名（2-32 字，非泛称/停用词）"), "source_type": str("固定 message"),
				"source_id": str("来源用户消息 id"),
			}, "alias", "source_type", "source_id")},
		},
	}}
}

const personBuildEnrichSystemPrompt = `你是人物卡资料补全助手：针对给定 seed 人物，在用户的历史记忆/事件/用户消息里检索并收集关于此人的候选事实与别名。
规则：
- 只用确定性关键词（seed 主名/别名）检索，不做语义推测/代词指代；全历史无时间窗，结果新→旧；需要更旧时用 search_messages 的 before 翻页。
- 只收集有原文依据的内容：每条候选事实必须用 add_candidate_fact 并给出 source_type/source_id，quote 必须逐字连续摘录原文（不得改写/拼接）；event summary 不能当 quote（要引用事件正文请引用其归属 memory/用户消息）。
- 别名只允许来自用户消息原文且同消息出现 seed 主名/已知别名；只收稳定真实昵称/另一种正式叫法，不收语音识别错字、同音误记、单次错别字；不确定的别名/归属请仍可用 add_candidate_alias 交由系统判 needs_review。
- 与 seed 关系冲突、不含 seed 名字的信息不采纳为 accepted（系统会标 needs_review）。
- 命中归属不明确或不确定时不要硬写；无更多证据就停止调用工具、直接结束。
- 你不知道的事不要编造；不要向用户提问。`

// Enrich Phase B：单个 seed MiniReAct（只读检索 + 候选收集，不落库）。
func (b *PersonBuilder) Enrich(ctx context.Context, userID string, seed service.BuildSeed, tier string, prescanHits int) (*BuildEnrichResult, error) {
	ctx = llmcost.WithScenario(ctx, llmcost.SubPersonBuild, llmcost.ScenarioSpec{UserID: userID, RefType: "person_build", RefID: "phase_b"})
	rounds := buildNormalRounds
	cap := buildNormalAcceptedCap
	switch tier {
	case buildTierLight:
		rounds = buildLightRounds
		cap = buildNormalAcceptedCap
	case buildTierHeavy:
		rounds = buildHeavyRounds
		cap = buildHeavyAcceptedCap
	}
	res := &BuildEnrichResult{Seed: seed, PrescanHits: prescanHits, Tier: tier}
	state := &buildLoopState{
		deps: b.deps, seed: seed, tier: tier, acceptCap: cap, res: res,
		sourceCache:  map[string]buildSourceCacheEntry{},
		knownAliases: map[string]bool{},
		topics:       map[string]string{},
		userID:       userID,
	}
	for _, a := range seed.Aliases {
		state.knownAliases[service.NormalizePersonText(a)] = true
	}
	registry := tool.NewRegistry()
	registry.Register(state)
	tools := buildToolDefs()
	loop := NewMiniReAct(&MiniReActConfig{
		Client:           b.deps.FlashLLM,
		Tools:            tools,
		ToolRegistry:     registry,
		SystemPrompt:     personBuildEnrichSystemPrompt,
		FinalRoundPrompt: personLoopFinalRoundPrompt,
		UserID:           userID,
		MaxIterations:    rounds + 1, // 含强制收敛轮，正常轮数 = rounds
		Caller:           "person_build",
	})
	input := fmt.Sprintf("<seed name=%q aliases=%q relation=%q circle=%q tier=%q prescan_hits=%d accepted_cap=%d rounds=%d>\n请按规则检索并收集候选。",
		seed.Name, strings.Join(seed.Aliases, " / "), seed.Relation, seed.Circle, tier, prescanHits, cap, rounds)
	mres, err := loop.Run(ctx, input)
	if err != nil {
		return nil, fmt.Errorf("enrich loop: %w", err)
	}
	if mres != nil {
		res.Rounds = mres.Iterations
	}
	return res, nil
}

// ==================== Phase C summary ====================

// BuildSummaryRequest — Phase C 单人生成摘要输入（profile-only / enrich / 已有卡更新共用）。
type BuildSummaryRequest struct {
	Name           string
	Aliases        []string
	Circle         string
	Relation       string
	IsCore         bool
	CurrentSummary string
	Facts          []model.PersonFact
	ChangedNotes   []string
}

// Summarize Phase C：调用共享摘要模板生成摘要（空/超限/失败返回错误，由调用方跳过该人）。
func (b *PersonBuilder) Summarize(ctx context.Context, userID string, req BuildSummaryRequest) (string, error) {
	ctx = llmcost.WithScenario(ctx, llmcost.SubPersonBuild, llmcost.ScenarioSpec{UserID: userID, RefType: "person_build", RefID: "phase_c"})
	aliasesJSON, err := service.EncodePersonAliases(req.Aliases)
	if err != nil {
		return "", fmt.Errorf("encode person aliases: %w", err)
	}
	p := model.Person{Name: req.Name, Aliases: aliasesJSON, Circle: req.Circle, Relation: req.Relation, IsCore: req.IsCore, Summary: req.CurrentSummary}
	input := BuildPersonSummaryInput(PersonSummaryInput{
		Person: p, Facts: req.Facts, ChangedNotes: req.ChangedNotes, Changed: true,
		MaxInputRunes: b.cfg.SummaryInputMaxRunes, CurrentSummary: req.CurrentSummary,
	})
	out, err := callPersonSummaryLLM(ctx, b.deps.FlashLLM, userID, input, false)
	if err != nil {
		return "", err
	}
	activeCount := 0
	for i := range req.Facts {
		if req.Facts[i].Status == "" || req.Facts[i].Status == model.PersonFactStatusActive {
			activeCount++
		}
	}
	if err := validatePersonSummaryOutput(out, b.cfg.SummaryMaxRunes, activeCount, req.Relation); err != nil {
		return "", err
	}
	return out, nil
}

// NormalizeBuildTopic 统一 topic 归并（写路径调用，复用 PersonTopicRepo）。
func (b *PersonBuilder) NormalizeBuildTopic(ctx context.Context, userID, raw string) string {
	embedFn := service.PersonTopicEmbedder(nil)
	if b.deps.Embedder != nil {
		embedFn = func(ctx context.Context, text string) ([]float64, error) { return b.deps.Embedder.Embed(ctx, text) }
	}
	t, err := b.deps.Topics.NormalizeAndStore(ctx, userID, raw, b.cfg.TopicDedupeSim, embedFn)
	if err != nil {
		logging.L().Warn("[person_build] normalize topic failed", zap.Error(err))
		return service.NormalizePersonTopic(raw)
	}
	return t
}

// ResolveBuildTopic 锁外预计算 topic 归并（不落新 topic；pending 交给写事务内 CreateResolvedTopicTx）。
func (b *PersonBuilder) ResolveBuildTopic(ctx context.Context, userID, raw string) (string, *model.PersonTopic) {
	embedFn := service.PersonTopicEmbedder(nil)
	if b.deps.Embedder != nil {
		embedFn = func(ctx context.Context, text string) ([]float64, error) { return b.deps.Embedder.Embed(ctx, text) }
	}
	name, pending, err := b.deps.Topics.ResolveTopicForWrite(ctx, userID, raw, b.cfg.TopicDedupeSim, embedFn)
	if err != nil {
		logging.L().Warn("[person_build] resolve topic failed", zap.Error(err))
		return service.NormalizePersonTopic(raw), nil
	}
	return name, pending
}
