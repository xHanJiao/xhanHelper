package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"go.uber.org/zap"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/llmcost"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// v2 --discover（report-only v1）：从长期记忆里发现尚未建卡的人物候选，默认只报告不写库。
const (
	discoverChunkSize        = 40
	discoverMemoryMaxRunes   = 500
	discoverQuoteMaxRunes    = 200
	discoverRelationMaxRunes = 40
	discoverEvidenceMax      = 12
	discoverAliasMax         = 8
	discoverExistingMaxRunes = 2000
)

// discoverGenericNames 常见泛称/角色（发现阶段机械过滤，防 LLM 把路人角色当人物候选）。
var discoverGenericNames = map[string]bool{}

func init() {
	for _, w := range []string{
		"医生", "大夫", "护士", "律师", "房东", "中介", "保姆", "月嫂", "司机", "快递员", "快递", "外卖员", "骑手",
		"收银员", "店员", "服务员", "理发师", "教练", "保安", "保洁", "物业", "路人", "陌生人", "用户", "本人",
		"班长", "学长", "学姐", "师兄", "师姐", "上级", "下属",
	} {
		discoverGenericNames[service.NormalizePersonText(w)] = true
	}
}

const personBuildDiscoverPrompt = `你从用户的长期记忆条目里发现「尚未建人物卡」的人物候选。
输入：一行 <self> 列出用户本人称呼/账号，一行 <existing> 列出已有卡片的人名/别名；随后若干 <m id="..." date="YYYY-MM-DD" topic="...">记忆原文</m>。
规则：
- 只报原文中逐字出现的具体人名或稳定的个人称呼；不要根据称谓推测姓名，不要编造或改写。
- 与 <self> 相同的用户本人称呼不要报；记账归属人里的本人简称（如 hx）也不算独立人物。
- 与 <existing> 中姓名/别名相同的人不要报，已建卡人物的别名也不要单独报。
- 不要报：泛称或角色（朋友、同事、班长、医生、房东、宝宝、大家等）、地名/机构/品牌/产品/宠物/影视游戏角色、公众人物/作者/名人（只在读书/新闻里提到的），以及只出现一次且没有关系/身份线索的路人。
- 同一个人合并为一条；aliases 只收原文里出现过的其他叫法；语音识别错字、同音误记不要当作别名。
- quotes 给 1–3 条：从对应记忆里逐字复制的连续片段（≤80 字），必须包含 name 或某个 alias；memory_id 必须是该记忆行的 id。
- relation 写与用户的具体关系或身份（≤20 字，如「CJ 的姐姐」「朋友静雯的丈夫」；避免把不同的人写成同一种泛称「同席者/朋友」；不知道可留空）。
只输出 JSON，不要解释：
{"candidates":[{"name":"主名","aliases":["别名"],"relation":"与用户关系","quotes":[{"memory_id":"id","quote":"原文片段"}]}]}`

type discoverRawQuote struct {
	MemoryID string `json:"memory_id"`
	Quote    string `json:"quote"`
}

type discoverRawCandidate struct {
	Name     string             `json:"name"`
	Aliases  []string           `json:"aliases"`
	Relation string             `json:"relation"`
	Quotes   []discoverRawQuote `json:"quotes"`
}

// DiscoverEvidence 单条证据（内存 memory 中逐字命中的片段）；convID 只用于聚合去重，不进报告。
type DiscoverEvidence struct {
	MemoryID string `json:"memory_id"`
	Date     string `json:"date"`
	Topic    string `json:"topic,omitempty"`
	Quote    string `json:"quote"`
	convID   string
}

// DiscoverCandidate 一个待人工确认的候选人物（class: strong | conflict | weak）。
type DiscoverCandidate struct {
	Name         string             `json:"name"`
	Aliases      []string           `json:"aliases,omitempty"`
	Relation     string             `json:"relation,omitempty"`
	Class        string             `json:"class"`
	MentionRows  int                `json:"mention_rows"`
	DistinctConv int                `json:"distinct_convs"`
	DistinctDays int                `json:"distinct_days"`
	Evidence     []DiscoverEvidence `json:"evidence"`
	Conflicts    []string           `json:"conflicts,omitempty"`
	Notes        []string           `json:"notes,omitempty"`
}

// DiscoverResult 单用户 discover 报告（只读）。
type DiscoverFolded struct {
	From        string             `json:"from"`
	To          string             `json:"to"`
	Kind        string             `json:"kind"` // existing | candidate
	Rule        string             `json:"rule"` // prefix_nickname | similar_token_llm | llm_same
	Reason      string             `json:"reason,omitempty"`
	MentionRows int                `json:"mention_rows,omitempty"`
	Evidence    []DiscoverEvidence `json:"evidence,omitempty"`
}

type DiscoverResult struct {
	MemoriesScanned  int                 `json:"memories_scanned"`
	ExistingCards    int                 `json:"existing_cards"`
	ExistingSkipped  int                 `json:"existing_skipped"`
	SelfSkipped      int                 `json:"self_skipped"`
	Rejected         int                 `json:"rejected"`
	InvalidQuotes    int                 `json:"invalid_quotes"`
	StrongCount      int                 `json:"strong"`
	ConflictCount    int                 `json:"conflict"`
	WeakCount        int                 `json:"weak"`
	Candidates       []DiscoverCandidate `json:"candidates,omitempty"`
	FoldedExisting   []DiscoverFolded    `json:"folded_existing,omitempty"`
	FoldedCandidates []DiscoverFolded    `json:"folded_candidates,omitempty"`
}

type discoverParsed struct {
	name     string
	nrm      string
	aliases  []string
	aliasNrm map[string]bool
	relation string
	evidence map[string]DiscoverEvidence
}

type discoverGroup struct {
	name      string
	nrm       string
	aliases   []string
	aliasNrm  map[string]bool
	relation  string
	summary   string
	evidence  map[string]DiscoverEvidence
	notes     []string
	conflicts []string
}

// Discover v2：从 user_memories 发现未建卡人物候选；只读 + LLM 抽取，不写任何业务表。
// events 由 memories 拼装，不作为独立证据重复计数；messages 噪声大，v1 不扫。
// extraSelfNames 由 CLI 传入用户账号等（profile 的称呼字段会自动并入，防给用户本人建卡）。
func (b *PersonBuilder) Discover(ctx context.Context, userID string, extraSelfNames ...string) (*DiscoverResult, error) {
	ctx = llmcost.WithScenario(ctx, llmcost.SubPersonBuild, llmcost.ScenarioSpec{UserID: userID, RefType: "person_build", RefID: "discover"})
	memories, err := b.loadAllUserMemories(ctx, userID)
	if err != nil {
		return nil, err
	}
	selfSet := map[string]bool{}
	var selfParts []string
	addSelf := func(v string) {
		nrm := service.NormalizePersonText(v)
		if nrm == "" || selfSet[nrm] {
			return
		}
		selfSet[nrm] = true
		selfParts = append(selfParts, strings.TrimSpace(v))
	}
	profileRows, err := b.deps.Profile.ListAllByUser(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("list profile facts for discover self: %w", err)
	}
	for _, f := range profileRows {
		if f.Status != model.FactStatusActive {
			continue
		}
		switch f.Field {
		case "称呼", "姓名", "昵称":
			addSelf(f.Value)
		}
	}
	for _, n := range extraSelfNames {
		addSelf(n)
	}
	selfLine := truncateBuildText(strings.Join(selfParts, "、"), 500)
	people, err := b.deps.People.ListAllActive(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("list active people: %w", err)
	}
	existingTokens := map[string][]discoverExistingCard{}
	existingCards := map[string]*discoverGroup{}
	var existingParts []string
	for _, p := range people {
		aliases, aerr := service.DecodePersonAliases(p.Aliases)
		if aerr != nil {
			return nil, fmt.Errorf("person %s decode aliases: %w", p.ID, aerr)
		}
		card := &discoverGroup{
			name: p.Name, nrm: service.NormalizePersonText(p.Name), aliases: aliases, aliasNrm: map[string]bool{},
			relation: p.Relation, summary: truncateBuildText(strings.TrimSpace(p.Summary), 200),
		}
		for _, a := range aliases {
			if nrm := service.NormalizePersonText(a); nrm != "" {
				card.aliasNrm[nrm] = true
			}
		}
		existingCards[p.ID] = card
		appendExisting := func(v string) {
			nrm := service.NormalizePersonText(v)
			if nrm == "" {
				return
			}
			dup := false
			for _, c := range existingTokens[nrm] {
				if c.id == p.ID {
					dup = true
					break
				}
			}
			if !dup {
				existingTokens[nrm] = append(existingTokens[nrm], discoverExistingCard{id: p.ID, name: p.Name})
			}
			existingParts = append(existingParts, strings.TrimSpace(v))
		}
		appendExisting(p.Name)
		for _, a := range aliases {
			appendExisting(a)
		}
	}
	existingIndex := newDiscoverExistingIndex(existingTokens)
	res := &DiscoverResult{MemoriesScanned: len(memories), ExistingCards: len(people)}
	if len(memories) == 0 {
		return res, nil
	}
	existingLine := truncateBuildText(strings.Join(existingParts, "、"), discoverExistingMaxRunes)

	var groups []*discoverGroup
	for start := 0; start < len(memories); start += discoverChunkSize {
		end := start + discoverChunkSize
		if end > len(memories) {
			end = len(memories)
		}
		chunk := memories[start:end]
		raws, err := b.extractDiscoverChunk(ctx, userID, chunk, selfLine, existingLine)
		if err != nil {
			return nil, err
		}
		chunkByID := make(map[string]model.UserMemory, len(chunk))
		for _, m := range chunk {
			chunkByID[m.ID] = m
		}
		for _, raw := range raws {
			parsed, ok := validateDiscoverRaw(raw, chunkByID, selfSet, res)
			if !ok {
				continue
			}
			merged := false
			for _, g := range groups {
				if g.matches(parsed) {
					g.merge(parsed)
					merged = true
					break
				}
			}
			if !merged {
				g := &discoverGroup{
					name:     parsed.name,
					nrm:      parsed.nrm,
					aliases:  append([]string(nil), parsed.aliases...),
					aliasNrm: map[string]bool{},
					relation: parsed.relation,
					evidence: map[string]DiscoverEvidence{},
				}
				for k, v := range parsed.aliasNrm {
					g.aliasNrm[k] = v
				}
				for id, ev := range parsed.evidence {
					g.evidence[id] = ev
				}
				groups = append(groups, g)
			}
		}
	}

	groups = coalesceDiscoverGroups(groups)
	groups, foldedNick := mergeDiscoverNicknameGroups(groups)
	res.FoldedCandidates = append(res.FoldedCandidates, foldedNick...)

	kept := make([]*discoverGroup, 0, len(groups))
	for _, g := range groups {
		if card, rule, hit := existingIndex.match(g); hit {
			res.ExistingSkipped++
			res.FoldedExisting = append(res.FoldedExisting, DiscoverFolded{
				From: g.name, To: card, Kind: "existing", Rule: rule, MentionRows: len(g.evidence),
				Evidence: discoverGroupEvidenceList(g, 2),
			})
			continue
		}
		if cardID, hit := existingIndex.matchSimilarCard(g); hit {
			existingGroup := existingCards[cardID]
			if existingGroup == nil {
				return nil, fmt.Errorf("discover existing card %s missing", cardID)
			}
			card := existingGroup.name
			dec, derr := b.adjudicateDiscoverPair(ctx, userID, g, existingGroup)
			if derr != nil {
				return nil, derr
			}
			if dec.Same {
				res.ExistingSkipped++
				reason := dec.Reason
				if reason == "" {
					reason = "LLM 判定与已有卡同一人"
				}
				res.FoldedExisting = append(res.FoldedExisting, DiscoverFolded{
					From: g.name, To: card, Kind: "existing", Rule: "similar_token_llm", Reason: reason,
					MentionRows: len(g.evidence), Evidence: discoverGroupEvidenceList(g, 2),
				})
				continue
			}
			g.addNoteOnce(fmt.Sprintf("与已有卡「%s」名字相近，LLM 判定不同人", card))
		}
		kept = append(kept, g)
	}
	groups, foldedAdj, aerr := b.adjudicateSimilarGroups(ctx, userID, kept)
	if aerr != nil {
		return nil, aerr
	}
	res.FoldedCandidates = append(res.FoldedCandidates, foldedAdj...)
	cleanupDiscoverConflicts(groups)

	candidates := make([]DiscoverCandidate, 0, len(groups))
	for _, g := range groups {
		evs := make([]DiscoverEvidence, 0, len(g.evidence))
		for _, ev := range g.evidence {
			evs = append(evs, ev)
		}
		sort.Slice(evs, func(i, j int) bool {
			if evs[i].Date != evs[j].Date {
				return evs[i].Date < evs[j].Date
			}
			return evs[i].MemoryID < evs[j].MemoryID
		})
		convs := map[string]bool{}
		days := map[string]bool{}
		for _, ev := range evs {
			if ev.convID != "" {
				convs[ev.convID] = true
			}
			if ev.Date != "" {
				days[ev.Date] = true
			}
		}
		fullEvidence := len(evs)
		if len(evs) > discoverEvidenceMax {
			evs = selectDiscoverEvidence(evs, g.name)
		}
		cand := DiscoverCandidate{
			Name:         g.name,
			Aliases:      append([]string(nil), g.aliases...),
			Relation:     g.relation,
			MentionRows:  len(g.evidence),
			DistinctConv: len(convs),
			DistinctDays: len(days),
			Evidence:     evs,
			Conflicts:    append([]string(nil), g.conflicts...),
		}
		if len(g.evidence) > discoverEvidenceMax {
			cand.Notes = append(cand.Notes, fmt.Sprintf("证据仅展示 %d 条（共 %d 条）", discoverEvidenceMax, fullEvidence))
		}
		cand.Notes = append(cand.Notes, g.notes...)
		candidates = append(candidates, cand)
	}

	for i := range candidates {
		c := &candidates[i]
		switch {
		case len(c.Conflicts) > 0:
			c.Class = "conflict"
			res.ConflictCount++
		case c.MentionRows >= 2:
			c.Class = "strong"
			res.StrongCount++
		default:
			c.Class = "weak"
			res.WeakCount++
		}
	}
	// 稳定排序：strong → conflict → weak；同类按提及行数降序、再按名字。
	classRank := func(class string) int {
		switch class {
		case "strong":
			return 0
		case "conflict":
			return 1
		default:
			return 2
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		ri, rj := classRank(candidates[i].Class), classRank(candidates[j].Class)
		if ri != rj {
			return ri < rj
		}
		if candidates[i].MentionRows != candidates[j].MentionRows {
			return candidates[i].MentionRows > candidates[j].MentionRows
		}
		return candidates[i].Name < candidates[j].Name
	})
	res.Candidates = candidates
	return res, nil
}

func (b *PersonBuilder) loadAllUserMemories(ctx context.Context, userID string) ([]model.UserMemory, error) {
	const pageSize = 500
	var all []model.UserMemory
	for offset := 0; ; offset += pageSize {
		page, total, err := b.deps.Memories.ListByUserForDiscover(ctx, userID, pageSize, offset)
		if err != nil {
			return nil, fmt.Errorf("list user memories: %w", err)
		}
		all = append(all, page...)
		if len(page) == 0 || int64(offset+len(page)) >= total {
			return all, nil
		}
	}
}

func (b *PersonBuilder) extractDiscoverChunk(ctx context.Context, userID string, chunk []model.UserMemory, selfLine, existingLine string) ([]discoverRawCandidate, error) {
	raws, err := b.callDiscoverLLM(ctx, userID, chunk, selfLine, existingLine, "")
	if err == nil {
		return raws, nil
	}
	if errors.Is(err, ErrBudgetExhausted) {
		return nil, err
	}
	logging.L().Warn("[person_build] discover chunk first attempt failed, retry once",
		zap.Int("chunk_size", len(chunk)), zap.Error(err))
	raws, retryErr := b.callDiscoverLLM(ctx, userID, chunk, selfLine, existingLine, err.Error())
	if retryErr != nil {
		if errors.Is(retryErr, ErrBudgetExhausted) {
			return nil, retryErr
		}
		return nil, fmt.Errorf("discover chunk (%d memories): %w", len(chunk), retryErr)
	}
	return raws, nil
}

func trimJSONCodeFence(content string) string {
	content = strings.TrimSpace(content)
	content = strings.TrimPrefix(content, "```json")
	content = strings.TrimPrefix(content, "```")
	content = strings.TrimSuffix(content, "```")
	return strings.TrimSpace(content)
}

func (b *PersonBuilder) callDiscoverLLM(ctx context.Context, userID string, chunk []model.UserMemory, selfLine, existingLine, retryHint string) ([]discoverRawCandidate, error) {
	var in strings.Builder
	if selfLine != "" {
		in.WriteString("<self>" + xmlEscape(selfLine) + "</self>\n")
	}
	if existingLine != "" {
		in.WriteString("<existing>" + xmlEscape(existingLine) + "</existing>\n")
	}
	for _, m := range chunk {
		in.WriteString(fmt.Sprintf(`<m id="%s" date="%s" topic="%s">%s</m>`+"\n",
			m.ID, m.CreatedAt.Format("2006-01-02"), xmlEscape(m.Topic), xmlEscape(truncateBuildText(m.MemoryValue, discoverMemoryMaxRunes))))
	}
	if retryHint != "" {
		in.WriteString("\n上次输出无法解析：" + retryHint + "\n请重新输出严格 JSON。")
	}
	resp, err := b.deps.FlashLLM.ChatSync(ctx, &llm.ChatRequest{
		SystemPrompt: personBuildDiscoverPrompt,
		Messages:     []llm.Message{{Role: "user", Content: in.String()}},
		UserID:       userID,
	})
	if err != nil {
		return nil, err
	}
	content := trimJSONCodeFence(resp.Content)
	var parsed struct {
		Candidates []discoverRawCandidate `json:"candidates"`
	}
	if err := json.NewDecoder(strings.NewReader(content)).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("parse discover json: %w", err)
	}
	return parsed.Candidates, nil
}

func validateDiscoverRaw(raw discoverRawCandidate, chunkByID map[string]model.UserMemory, selfSet map[string]bool, res *DiscoverResult) (discoverParsed, bool) {
	name := strings.TrimSpace(raw.Name)
	if err := service.ValidatePersonName(name); err != nil || service.IsPersonAliasStopWord(name) ||
		discoverGenericNames[strings.ReplaceAll(service.NormalizePersonText(name), " ", "")] {
		res.Rejected++
		return discoverParsed{}, false
	}
	nrm := service.NormalizePersonText(name)
	if selfSet[nrm] {
		res.SelfSkipped++
		return discoverParsed{}, false
	}
	parsed := discoverParsed{name: name, nrm: nrm, aliasNrm: map[string]bool{}, evidence: map[string]DiscoverEvidence{}}
	seenAlias := map[string]bool{}
	for _, a := range raw.Aliases {
		a = strings.TrimSpace(a)
		if a == "" {
			continue
		}
		if err := service.ValidatePersonAlias(a); err != nil {
			continue
		}
		anrm := service.NormalizePersonText(a)
		if anrm == "" || anrm == nrm || seenAlias[anrm] || selfSet[anrm] ||
			discoverGenericNames[strings.ReplaceAll(anrm, " ", "")] {
			continue
		}
		seenAlias[anrm] = true
		parsed.aliases = append(parsed.aliases, a)
		parsed.aliasNrm[anrm] = true
		if len(parsed.aliases) >= discoverAliasMax {
			break
		}
	}
	relation := strings.TrimSpace(raw.Relation)
	if utf8.RuneCountInString(relation) > discoverRelationMaxRunes {
		relation = strings.TrimSpace(string([]rune(relation)[:discoverRelationMaxRunes]))
	}
	parsed.relation = relation

	nameInEvidence := false
	for _, rq := range raw.Quotes {
		mem, ok := chunkByID[strings.TrimSpace(rq.MemoryID)]
		if !ok {
			res.InvalidQuotes++
			continue
		}
		q := strings.TrimSpace(rq.Quote)
		if q == "" {
			res.InvalidQuotes++
			continue
		}
		if qr := []rune(q); len(qr) > discoverQuoteMaxRunes {
			q = strings.TrimSpace(string(qr[:discoverQuoteMaxRunes]))
		}
		if q == "" || !strings.Contains(mem.MemoryValue, q) {
			res.InvalidQuotes++
			continue
		}
		containsName := service.ContainsAliasToken(q, name)
		containsAlias := discoverQuoteContainsAny(q, parsed.aliases...)
		if !containsName && !containsAlias {
			res.InvalidQuotes++
			continue
		}
		if containsName {
			nameInEvidence = true
		}
		convID := ""
		if mem.SourceConvID != nil {
			convID = *mem.SourceConvID
		}
		ev := DiscoverEvidence{
			MemoryID: mem.ID,
			Date:     mem.CreatedAt.Format("2006-01-02"),
			Topic:    mem.Topic,
			Quote:    q,
			convID:   convID,
		}
		if old, exists := parsed.evidence[mem.ID]; !exists || (containsName && !service.ContainsAliasToken(old.Quote, name)) {
			parsed.evidence[mem.ID] = ev
		}
	}
	if len(parsed.evidence) == 0 || !nameInEvidence {
		res.Rejected++
		return discoverParsed{}, false
	}
	return parsed, true
}

func (g *discoverGroup) matches(p discoverParsed) bool {
	if g.nrm == p.nrm || g.aliasNrm[p.nrm] {
		return true
	}
	for a := range p.aliasNrm {
		if g.nrm == a || g.aliasNrm[a] {
			return true
		}
	}
	return false
}

func (g *discoverGroup) addNoteOnce(note string) {
	if note == "" {
		return
	}
	for _, n := range g.notes {
		if n == note {
			return
		}
	}
	g.notes = append(g.notes, note)
}

func (g *discoverGroup) merge(p discoverParsed) {
	for _, a := range p.aliases {
		if a == "" {
			continue
		}
		anrm := service.NormalizePersonText(a)
		if anrm == g.nrm || g.aliasNrm[anrm] {
			continue
		}
		if len(g.aliases) >= discoverAliasMax {
			g.addNoteOnce("别名达到上限，部分同人叫法未保留")
			break
		}
		g.aliases = append(g.aliases, a)
		g.aliasNrm[anrm] = true
	}
	if p.nrm != "" && p.nrm != g.nrm && !g.aliasNrm[p.nrm] {
		if len(g.aliases) < discoverAliasMax {
			g.aliases = append(g.aliases, p.name)
			g.aliasNrm[p.nrm] = true
		} else {
			g.addNoteOnce("别名达到上限，部分同人叫法未保留")
		}
	}
	if g.relation == "" {
		g.relation = p.relation
	}
	for id, ev := range p.evidence {
		if _, exists := g.evidence[id]; !exists {
			g.evidence[id] = ev
		}
	}
}

func discoverRunesOneDiff(a, b string) bool {
	ra, rb := []rune(a), []rune(b)
	if len(ra) == 0 || len(ra) != len(rb) {
		return false
	}
	diff := 0
	for i := range ra {
		if ra[i] != rb[i] {
			diff++
			if diff > 1 {
				return false
			}
		}
	}
	return diff == 1
}

// discoverSimilarNames 返回同长单字差异的类型（当前只用于单字差近似名）。
func discoverSimilarNames(a, b string) (string, bool) {
	if len([]rune(a)) >= 2 && discoverRunesOneDiff(a, b) {
		return "相似", true
	}
	return "", false
}

// stripDiscoverNicknamePrefix 去掉小/老/阿/大前缀，返回剩余部分（至少 2 rune）。
func stripDiscoverNicknamePrefix(tok string) (string, bool) {
	r := []rune(service.NormalizePersonText(tok))
	if len(r) < 3 {
		return "", false
	}
	switch r[0] {
	case '小', '老', '阿', '大':
		base := service.NormalizePersonText(string(r[1:]))
		if len([]rune(base)) >= 2 {
			return base, true
		}
	}
	return "", false
}

// discoverSimilarExistingToken 已有卡同长单字差候选（≥3 字，如 任恒远/任恒飞、常龙老弟/常勇老弟）；是否同一人交 LLM 裁决。
func discoverSimilarExistingToken(a, b string) bool {
	ra, rb := []rune(a), []rune(b)
	return len(ra) >= 3 && len(ra) == len(rb) && discoverRunesOneDiff(a, b)
}

type discoverExistingCard struct {
	id   string
	name string
}

type discoverExistingToken struct {
	token  string
	cardID string
	card   string
}

type discoverExistingIndex struct {
	tokens  map[string]discoverExistingToken
	ordered []discoverExistingToken
}

func newDiscoverExistingIndex(tokens map[string][]discoverExistingCard) discoverExistingIndex {
	ix := discoverExistingIndex{tokens: map[string]discoverExistingToken{}}
	for tok, cards := range tokens {
		// 多张 active 卡同名/同别名时不自动折叠（避免折叠到错卡）。
		if len(cards) != 1 {
			continue
		}
		ix.tokens[tok] = discoverExistingToken{token: tok, cardID: cards[0].id, card: cards[0].name}
		ix.ordered = append(ix.ordered, ix.tokens[tok])
	}
	sort.Slice(ix.ordered, func(i, j int) bool { return ix.ordered[i].token < ix.ordered[j].token })
	return ix
}

func discoverGroupTokens(g *discoverGroup) []string {
	seen := map[string]bool{}
	out := make([]string, 0, 1+len(g.aliases))
	for _, t := range append([]string{g.name}, g.aliases...) {
		n := service.NormalizePersonText(t)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	return out
}

// match 已有卡确定性匹配：精确 -> 小/老/阿/大 前缀昵称。
func (ix discoverExistingIndex) match(g *discoverGroup) (card, rule string, ok bool) {
	tokens := discoverGroupTokens(g)
	for _, n := range tokens {
		if c, hit := ix.tokens[n]; hit {
			return c.card, "exact", true
		}
	}
	for _, n := range tokens {
		if base, okp := stripDiscoverNicknamePrefix(n); okp {
			if c, hit := ix.tokens[base]; hit {
				return c.card, "prefix_nickname", true
			}
		}
	}
	return "", "", false
}

// matchSimilarCard 返回同长单字差（≥3 字）已有卡 ID；不直接折叠，由调用方走 LLM 裁决。
func (ix discoverExistingIndex) matchSimilarCard(g *discoverGroup) (string, bool) {
	tokens := discoverGroupTokens(g)
	for _, n := range tokens {
		if len([]rune(n)) < 3 {
			continue
		}
		for _, e := range ix.ordered {
			if discoverSimilarExistingToken(n, e.token) {
				return e.cardID, true
			}
		}
	}
	return "", false
}

func appendUniqueString(list []string, v string) []string {
	if v == "" {
		return list
	}
	for _, x := range list {
		if x == v {
			return list
		}
	}
	return append(list, v)
}

// mergeDiscoverNicknameGroups 候选间前缀昵称确定性合并（小任幸 -> 任幸）；证据多的组保留为主（同名 base 优先）。
func mergeDiscoverNicknameGroups(groups []*discoverGroup) ([]*discoverGroup, []DiscoverFolded) {
	out := append([]*discoverGroup(nil), groups...)
	var folded []DiscoverFolded
	for {
		merged := false
		for i := 0; i < len(out) && !merged; i++ {
			for j := 0; j < len(out); j++ {
				if i == j || len([]rune(out[i].nrm)) < 3 {
					continue
				}
				base, ok := stripDiscoverNicknamePrefix(out[i].nrm)
				if !ok || base != out[j].nrm {
					continue
				}
				rows := len(out[i].evidence)
				from := out[i].name
				to := out[j].name
				ev := discoverGroupEvidenceList(out[i], 2)
				mergeDiscoverGroup(out[j], out[i])
				folded = append(folded, DiscoverFolded{From: from, To: to, Kind: "candidate", Rule: "prefix_nickname", MentionRows: rows, Evidence: ev})
				out = append(out[:i], out[i+1:]...)
				merged = true
				break
			}
		}
		if !merged {
			return out, folded
		}
	}
}

func discoverGroupsOverlap(a, b *discoverGroup) bool {
	if a.nrm == b.nrm || a.aliasNrm[b.nrm] || b.aliasNrm[a.nrm] {
		return true
	}
	for k := range a.aliasNrm {
		if b.aliasNrm[k] {
			return true
		}
	}
	return false
}

func mergeDiscoverGroup(dst, src *discoverGroup) {
	for _, a := range src.aliases {
		anrm := service.NormalizePersonText(a)
		if anrm == dst.nrm || dst.aliasNrm[anrm] {
			continue
		}
		if len(dst.aliases) >= discoverAliasMax {
			dst.addNoteOnce("别名达到上限，部分同人叫法未保留")
			break
		}
		dst.aliases = append(dst.aliases, a)
		dst.aliasNrm[anrm] = true
	}
	if src.nrm != dst.nrm && !dst.aliasNrm[src.nrm] {
		if len(dst.aliases) < discoverAliasMax {
			dst.aliases = append(dst.aliases, src.name)
			dst.aliasNrm[src.nrm] = true
		} else {
			dst.addNoteOnce("别名达到上限，部分同人叫法未保留")
		}
	}
	for _, n := range src.notes {
		dst.addNoteOnce(n)
	}
	for _, c := range src.conflicts {
		dst.conflicts = appendUniqueString(dst.conflicts, c)
	}
	if dst.relation == "" {
		dst.relation = src.relation
	}
	for id, ev := range src.evidence {
		if _, exists := dst.evidence[id]; !exists {
			dst.evidence[id] = ev
		}
	}
}

// coalesceDiscoverGroups 兜底合并别名/主名重叠的候选组（证据多者为主名），循环到无合并（链式重叠也并尽）。
func coalesceDiscoverGroups(groups []*discoverGroup) []*discoverGroup {
	out := append([]*discoverGroup(nil), groups...)
	for {
		merged := false
		for i := 0; i < len(out) && !merged; i++ {
			for j := i + 1; j < len(out); j++ {
				if !discoverGroupsOverlap(out[i], out[j]) {
					continue
				}
				if len(out[j].evidence) > len(out[i].evidence) {
					mergeDiscoverGroup(out[j], out[i])
					out = append(out[:i], out[i+1:]...)
				} else {
					mergeDiscoverGroup(out[i], out[j])
					out = append(out[:j], out[j+1:]...)
				}
				merged = true
				break
			}
		}
		if !merged {
			return out
		}
	}
}

func discoverQuoteContainsAny(q string, tokens ...string) bool {
	for _, t := range tokens {
		if t != "" && service.ContainsAliasToken(q, t) {
			return true
		}
	}
	return false
}

// selectDiscoverEvidence 截断证据时优先保留含 name 的引文，再按日期/memory id 排序。
func selectDiscoverEvidence(evs []DiscoverEvidence, name string) []DiscoverEvidence {
	if len(evs) <= discoverEvidenceMax {
		return evs
	}
	chosen := make([]DiscoverEvidence, 0, discoverEvidenceMax)
	rest := make([]DiscoverEvidence, 0, len(evs))
	for _, ev := range evs {
		if len(chosen) < discoverEvidenceMax && service.ContainsAliasToken(ev.Quote, name) {
			chosen = append(chosen, ev)
		} else {
			rest = append(rest, ev)
		}
	}
	for _, ev := range rest {
		if len(chosen) >= discoverEvidenceMax {
			break
		}
		chosen = append(chosen, ev)
	}
	sort.Slice(chosen, func(i, j int) bool {
		if chosen[i].Date != chosen[j].Date {
			return chosen[i].Date < chosen[j].Date
		}
		return chosen[i].MemoryID < chosen[j].MemoryID
	})
	return chosen
}

// 同长单字差候选对（如 任幸 vs 任星）由一次轻量 LLM 裁决是否同人（用户拍板 B 方案）。
const discoverAdjudicateSystemPrompt = `你判断两个人物候选是否指同一个真实人物。
可能情况：同一个人的不同写法（语音识别错字/同音误记/简称昵称），或恰好名字相近的两个不同人（兄弟姐妹、同学等）。
输入包含两个候选的姓名、别名、与用户的关系及原文证据片段。
规则：
- 证据显示是同一人（同一关系角色/同一家庭位置/同一事件里只出现一个对应人）→ same=true，canonical 选更可靠/更完整的 name（必须与 A 或 B 的 name 原文完全一致）；
- 有明确不同身份线索或是两个独立人物 → same=false；
- 不确定 → same=false（宁可不合并，交给人看）。
只输出 JSON，不要解释：
{"same":true,"canonical":"A 或 B 的 name 原文","reason":"≤30字中文理由"}`

const (
	discoverAdjudicateEvidenceMax = 3
	discoverAdjudicateQuoteRunes  = 120
)

type discoverAdjudication struct {
	Same      bool   `json:"same"`
	Canonical string `json:"canonical"`
	Reason    string `json:"reason"`
}

func discoverGroupEvidenceList(g *discoverGroup, max int) []DiscoverEvidence {
	evs := make([]DiscoverEvidence, 0, len(g.evidence))
	for _, ev := range g.evidence {
		evs = append(evs, ev)
	}
	sort.Slice(evs, func(i, j int) bool {
		if evs[i].Date != evs[j].Date {
			return evs[i].Date < evs[j].Date
		}
		return evs[i].MemoryID < evs[j].MemoryID
	})
	if len(evs) > max {
		evs = evs[:max]
	}
	return evs
}

func discoverGroupXML(g *discoverGroup, tag string) string {
	var b strings.Builder
	b.WriteString("<" + tag + ">\n")
	b.WriteString("name: " + xmlEscape(g.name) + "\n")
	b.WriteString("aliases: " + xmlEscape(strings.Join(g.aliases, " / ")) + "\n")
	b.WriteString("relation: " + xmlEscape(g.relation) + "\n")
	if g.summary != "" {
		b.WriteString("summary: " + xmlEscape(g.summary) + "\n")
	}
	b.WriteString(fmt.Sprintf("mention_rows: %d\n", len(g.evidence)))
	b.WriteString("evidence:\n")
	for _, ev := range discoverGroupEvidenceList(g, discoverAdjudicateEvidenceMax) {
		b.WriteString(fmt.Sprintf("- %s [%s] %s\n", ev.Date, xmlEscape(ev.Topic),
			xmlEscape(truncateBuildText(ev.Quote, discoverAdjudicateQuoteRunes))))
	}
	b.WriteString("</" + tag + ">\n")
	return b.String()
}

func (b *PersonBuilder) callDiscoverAdjudicateLLM(ctx context.Context, userID string, a, bGroup *discoverGroup, retryHint string) (discoverAdjudication, error) {
	input := discoverGroupXML(a, "candidate_a") + discoverGroupXML(bGroup, "candidate_b")
	if retryHint != "" {
		input += "\n上次输出无法解析：" + retryHint + "\n请重新输出严格 JSON。"
	}
	resp, err := b.deps.FlashLLM.ChatSync(ctx, &llm.ChatRequest{
		SystemPrompt: discoverAdjudicateSystemPrompt,
		Messages:     []llm.Message{{Role: "user", Content: input}},
		UserID:       userID,
	})
	if err != nil {
		return discoverAdjudication{}, err
	}
	content := trimJSONCodeFence(resp.Content)
	var dec discoverAdjudication
	if err := json.NewDecoder(strings.NewReader(content)).Decode(&dec); err != nil {
		return discoverAdjudication{}, fmt.Errorf("parse discover adjudicate json: %w", err)
	}
	dec.Reason = strings.TrimSpace(truncateBuildText(strings.TrimSpace(dec.Reason), 60))
	return dec, nil
}

func (b *PersonBuilder) adjudicateDiscoverPair(ctx context.Context, userID string, a, bGroup *discoverGroup) (discoverAdjudication, error) {
	dec, err := b.callDiscoverAdjudicateLLM(ctx, userID, a, bGroup, "")
	if err == nil {
		return dec, nil
	}
	if errors.Is(err, ErrBudgetExhausted) {
		return discoverAdjudication{}, err
	}
	logging.L().Warn("[person_build] discover adjudicate first attempt failed, retry once", zap.Error(err))
	dec, retryErr := b.callDiscoverAdjudicateLLM(ctx, userID, a, bGroup, err.Error())
	if retryErr != nil {
		if errors.Is(retryErr, ErrBudgetExhausted) {
			return discoverAdjudication{}, retryErr
		}
		return discoverAdjudication{}, fmt.Errorf("discover adjudicate: %w", retryErr)
	}
	return dec, nil
}

// adjudicateSimilarGroups 对候选组中「同长且只差一个字」的名字对做 LLM 裁决：
// same=true 合并为同组（canonical 主名优先，证据/别名合并，记录 folded）；same=false 双方标 conflict 保留。
func (b *PersonBuilder) adjudicateSimilarGroups(ctx context.Context, userID string, groups []*discoverGroup) ([]*discoverGroup, []DiscoverFolded, error) {
	out := append([]*discoverGroup(nil), groups...)
	var folded []DiscoverFolded
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if _, similar := discoverSimilarNames(out[i].nrm, out[j].nrm); !similar {
				continue
			}
			dec, err := b.adjudicateDiscoverPair(ctx, userID, out[i], out[j])
			if err != nil {
				return nil, nil, err
			}
			if !dec.Same {
				out[i].conflicts = appendUniqueString(out[i].conflicts, out[j].name)
				out[j].conflicts = appendUniqueString(out[j].conflicts, out[i].name)
				continue
			}
			canon := service.NormalizePersonText(dec.Canonical)
			keepI := true
			switch {
			case canon == out[j].nrm:
				keepI = false
			case canon == out[i].nrm:
				keepI = true
			default:
				keepI = len(out[i].evidence) >= len(out[j].evidence)
			}
			reason := dec.Reason
			if reason == "" {
				reason = "LLM 判定同一人"
			}
			if keepI {
				rows := len(out[j].evidence)
				from := out[j].name
				ev := discoverGroupEvidenceList(out[j], 2)
				mergeDiscoverGroup(out[i], out[j])
				removeDiscoverAlias(out[i], from) // 错字变体只进 folded，不进别名
				folded = append(folded, DiscoverFolded{From: from, To: out[i].name, Kind: "candidate", Rule: "llm_same", Reason: reason, MentionRows: rows, Evidence: ev})
				out = append(out[:j], out[j+1:]...)
				j--
			} else {
				rows := len(out[i].evidence)
				from := out[i].name
				ev := discoverGroupEvidenceList(out[i], 2)
				mergeDiscoverGroup(out[j], out[i])
				removeDiscoverAlias(out[j], from)
				folded = append(folded, DiscoverFolded{From: from, To: out[j].name, Kind: "candidate", Rule: "llm_same", Reason: reason, MentionRows: rows, Evidence: ev})
				out = append(out[:i], out[i+1:]...)
				i--
				break
			}
		}
	}
	return out, folded, nil
}

func removeDiscoverAlias(g *discoverGroup, alias string) {
	nrm := service.NormalizePersonText(alias)
	if nrm == "" || !g.aliasNrm[nrm] {
		return
	}
	delete(g.aliasNrm, nrm)
	kept := g.aliases[:0]
	for _, a := range g.aliases {
		if service.NormalizePersonText(a) != nrm {
			kept = append(kept, a)
		}
	}
	g.aliases = kept
}

// cleanupDiscoverConflicts 清理指向自身/已被折叠名字的 conflict，只保留仍存在于最终候选中的其他组名。
func cleanupDiscoverConflicts(groups []*discoverGroup) {
	final := map[string]bool{}
	for _, g := range groups {
		final[g.nrm] = true
	}
	for _, g := range groups {
		self := map[string]bool{g.nrm: true}
		for k := range g.aliasNrm {
			self[k] = true
		}
		out := make([]string, 0, len(g.conflicts))
		for _, cname := range g.conflicts {
			n := service.NormalizePersonText(cname)
			if n == "" || self[n] || !final[n] {
				continue
			}
			out = appendUniqueString(out, cname)
		}
		g.conflicts = out
	}
}
