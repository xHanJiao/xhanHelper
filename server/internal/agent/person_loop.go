package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"go.uber.org/zap"

	"xhan-helper/internal/config"
	"xhan-helper/internal/llmcost"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

// personResultActions — record_person 结果附带卡片展示字段的动作白名单。
var personResultActions = map[string]bool{
	"created": true, "updated": true, "facts_added": true, "summary_updated": true, "merged": true,
}

// RecordInline — record_person 工具入口：验证原话 → 确定性预查候选 → MiniReAct 决策 → 摘要兜底。
// 整条链路不向用户发确认、不暂停主对话；返回 `{action, person_id, name, relation?, circle?, is_core?}` JSON（不含 summary）。
func (p *PersonLoop) RecordInline(ctx context.Context, userID, convID, userMsgID string, cand tool.PersonCandidate) ([]byte, error) {
	sc, _ := llmcost.ScenarioFromContext(ctx)
	spec := llmcost.ScenarioSpec{
		UserID: sc.UserID, ConvID: sc.ConvID, RefType: sc.RefType, RefID: sc.RefID, Meta: sc.Meta,
	}
	if spec.UserID == "" {
		spec.UserID = userID
	}
	ctx = llmcost.WithScenario(ctx, llmcost.SubRecordPerson, spec)

	keptFacts, dropped := verifyInlineFactsWithRepo(ctx, p.deps.MsgRepo, userID, convID, cand.Facts)
	if dropped > 0 {
		logging.L().Warn("[person_loop] inline facts 逐字校验：丢弃非用户原话片段", zap.Int("dropped", dropped))
	}
	if len(keptFacts) > personLoopMaxFactsPerCall {
		logging.L().Warn("[person_loop] facts 超过每轮上限，截断", zap.Int("dropped", len(keptFacts)-personLoopMaxFactsPerCall))
		keptFacts = keptFacts[:personLoopMaxFactsPerCall]
	}
	saidAt := time.Now()
	if strings.TrimSpace(userMsgID) != "" {
		if msg, err := p.deps.MsgRepo.GetByIDCols(ctx, userMsgID, "id", "created_at", "role"); err == nil && msg != nil && !msg.CreatedAt.IsZero() {
			saidAt = msg.CreatedAt
		} else if err != nil {
			logging.L().Warn("[person_loop] load user message time failed, fallback to now", zap.Error(err))
		}
	}

	state := newPersonLoopState(p.deps, p.cfg, userID, convID, userMsgID, cand, keptFacts, saidAt)
	candidates, hints, err := p.precandidates(ctx, userID, cand)
	if err != nil {
		return nil, fmt.Errorf("person loop precandidates: %w", err)
	}
	state.candidateHints = hints
	for i := range candidates {
		state.idSet[candidates[i].ID] = true
	}
	input, err := p.renderPersonInput(ctx, state, candidates)
	if err != nil {
		return nil, err
	}

	registry := tool.NewRegistry()
	registry.Register(state)
	registry.SetProjector(tool.NewProjector(p.deps.RawContent, 0))
	registry.Register(tool.NewLoggingWrapper(tool.NewRawContentTool(p.deps.RawContent), logging.L()))
	tools := personLoopToolDefs(p.cfg.LoopMaxIterations)
	tools = append(tools, registry.GetLLMToolsFiltered([]string{"raw_content"})...)
	client := p.deps.FlashLLM
	if p.deps.LLMBG != nil {
		client = p.deps.LLMBG
	}
	maxIter := p.cfg.LoopMaxIterations
	if maxIter <= 0 {
		maxIter = config.PersonDefaultLoopMaxIterations
	}
	loop := NewMiniReAct(&MiniReActConfig{
		Client:           client,
		Tools:            tools,
		ToolRegistry:     registry,
		SystemPrompt:     personLoopSystemPrompt,
		FinalRoundPrompt: personLoopFinalRoundPrompt,
		UserID:           userID,
		ConvID:           convID,
		MaxIterations:    maxIter,
		Caller:           personLoopCaller,
	})
	res, err := loop.Run(ctx, input)
	if err != nil {
		return nil, fmt.Errorf("person loop run: %w", err)
	}
	if res == nil {
		return nil, fmt.Errorf("person loop empty result")
	}

	action := state.resultAction
	if action == "" {
		action = "none"
	}
	if action == "none" {
		logging.L().Warn("[person_loop] no write decision (none): 证据不足或无动作，不追问用户", zap.Int("tool_calls", len(res.ToolCallLog)))
	} else {
		// 兜底摘要：有实质变化且循环未调 update_summary → 单发 LLM 重写（用户纠正强制）。
		for pid := range state.changed {
			if state.summaryWritten[pid] {
				continue
			}
			if state.resultAction == "forgotten" && pid == state.resultPersonID {
				continue
			}
			if err := p.fallbackSummary(ctx, state, pid); err != nil {
				logging.L().Warn("[person_loop] summary fallback failed (keep old summary)", zap.Error(err))
			}
		}
		logging.L().Info("[person_loop] decision",
			zap.String("action", action),
			zap.Int("tool_calls", len(res.ToolCallLog)),
			zap.Int("changed_cards", len(state.changed)))
	}
	out := map[string]any{
		"action":    action,
		"person_id": state.resultPersonID,
		"name":      state.resultName,
	}
	// 仅写成功动作补卡片展示字段（none/forgotten 不查库也不带）；查库失败降级为基础三字段。仍不含 summary。
	p.appendPersonResultFields(ctx, userID, action, state.resultPersonID, out)
	return json.Marshal(out)
}

// appendPersonResultFields 给 record_person 结果补卡片展示字段（relation/circle/is_core）；不含 summary。
func (p *PersonLoop) appendPersonResultFields(ctx context.Context, userID, action, personID string, out map[string]any) {
	if !personResultActions[action] || personID == "" {
		return
	}
	person, err := p.deps.People.FindByID(ctx, userID, personID)
	if err != nil {
		logging.L().Warn("[person_loop] load final card for result failed, degrade to basic fields", zap.Error(err))
		return
	}
	if person == nil {
		logging.L().Warn("[person_loop] final card missing for result, degrade to basic fields", zap.String("person_id", personID))
		return
	}
	out["relation"] = person.Relation
	out["circle"] = person.Circle
	out["is_core"] = person.IsCore
}

// precandidates 确定性预查：exact 命中 → 强模糊（prefix/ASR/short_nickname，子上限 8）→ 关键词子串 → initials 弱候选（子上限 3），总数 20。
// 返回候选卡与 personID→identity 信号 hint（exact 卡无 hint）。
func (p *PersonLoop) precandidates(ctx context.Context, userID string, cand tool.PersonCandidate) ([]model.Person, map[string][]string, error) {
	all, err := p.deps.People.ListAllActive(ctx, userID)
	if err != nil {
		return nil, nil, err
	}
	candTokens := service.PersonIdentityTokens(cand.Name, cand.Aliases)
	exactIDs := map[string]bool{}
	signalsByID := map[string][]string{}
	var exactCards, strongCards, initialsCards []model.Person
	for i := range all {
		p := all[i]
		aliases, aerr := service.DecodePersonAliases(p.Aliases)
		if aerr != nil {
			return nil, nil, fmt.Errorf("decode person %s aliases: %w", p.ID, aerr)
		}
		cardTokens := service.PersonIdentityTokens(p.Name, aliases)
		if personTokenSetsExact(candTokens, cardTokens) {
			exactIDs[p.ID] = true
			exactCards = append(exactCards, p)
			continue
		}
		sig := service.PersonIdentitySignals(candTokens, cardTokens)
		if len(sig) == 0 {
			continue
		}
		signalsByID[p.ID] = sig
		hasStrong := false
		for _, one := range sig {
			if one != service.PersonIdentityPinyinInitials {
				hasStrong = true
				break
			}
		}
		if hasStrong {
			strongCards = append(strongCards, p)
		} else {
			initialsCards = append(initialsCards, p)
		}
	}
	sort.SliceStable(strongCards, func(i, j int) bool {
		ri := service.PersonIdentitySignalRank(service.PersonIdentityStrongestSignal(signalsByID[strongCards[i].ID]))
		rj := service.PersonIdentitySignalRank(service.PersonIdentityStrongestSignal(signalsByID[strongCards[j].ID]))
		if ri != rj {
			return ri < rj
		}
		return strongCards[i].ID < strongCards[j].ID
	})
	sort.SliceStable(initialsCards, func(i, j int) bool { return initialsCards[i].ID < initialsCards[j].ID })

	seen := map[string]bool{}
	out := make([]model.Person, 0, 20)
	add := func(c model.Person) bool {
		if c.ID == "" || seen[c.ID] || len(out) >= 20 {
			return false
		}
		seen[c.ID] = true
		out = append(out, c)
		return true
	}
	hints := map[string][]string{}
	for _, c := range exactCards {
		add(c)
	}
	strongAdded := 0
	for _, c := range strongCards {
		if strongAdded >= 8 {
			break
		}
		if add(c) {
			strongAdded++
			hints[c.ID] = append([]string(nil), signalsByID[c.ID]...)
		}
	}

	// 关键词子串匹配（name + note 分词）。
	keywords := []string{cand.Name}
	keywords = append(keywords, cand.Aliases...)
	for _, tok := range strings.FieldsFunc(cand.Note, func(r rune) bool {
		return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= 0x4e00 && r <= 0x9fff)
	}) {
		if utf8.RuneCountInString(tok) >= 2 {
			keywords = append(keywords, tok)
		}
	}
	for _, kw := range keywords {
		if strings.TrimSpace(kw) == "" || len(out) >= 20 {
			continue
		}
		rows, err := p.deps.People.SearchActive(ctx, userID, kw, 10)
		if err != nil {
			logging.L().Warn("[person_loop] precandidate search failed", zap.Error(err))
			continue
		}
		for i := range rows {
			if exactIDs[rows[i].ID] {
				continue
			}
			if add(rows[i]) {
				if sig := signalsByID[rows[i].ID]; len(sig) > 0 {
					hints[rows[i].ID] = append([]string(nil), sig...)
				}
			}
		}
	}
	initialsAdded := 0
	for _, c := range initialsCards {
		if initialsAdded >= 3 || len(out) >= 20 {
			break
		}
		if add(c) {
			initialsAdded++
			hints[c.ID] = append([]string(nil), signalsByID[c.ID]...)
		}
	}
	return out, hints, nil
}

func personTokenSetsExact(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if x == y {
				return true
			}
		}
	}
	return false
}

func xmlEscape(s string) string {
	s = strings.ReplaceAll(s, "&", "&amp;")
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	return s
}

func (p *PersonLoop) renderPersonInput(ctx context.Context, state *personLoopState, candidates []model.Person) (string, error) {
	var b strings.Builder
	b.WriteString("<candidate>\n")
	b.WriteString("name: " + xmlEscape(state.candName) + "\n")
	b.WriteString("aliases: " + xmlEscape(strings.Join(state.candAliases, " / ")) + "\n")
	b.WriteString("relation: " + xmlEscape(state.candRelation) + "\n")
	b.WriteString("circle: " + xmlEscape(state.candCircle) + "\n")
	b.WriteString("facts:\n")
	for _, f := range state.candFacts {
		b.WriteString("  - " + xmlEscape(f) + "\n")
	}
	if state.note != "" {
		b.WriteString("note: " + xmlEscape(state.note) + "\n")
	}
	b.WriteString("</candidate>\n<candidates>\n")
	if len(candidates) == 0 {
		b.WriteString("（无候选卡）\n")
	} else {
		ids := make([]string, 0, len(candidates))
		for i := range candidates {
			ids = append(ids, candidates[i].ID)
		}
		factsByPerson := map[string][]model.PersonFact{}
		if p.cfg.InjectFacts > 0 {
			// 预查已拿最近若干条 facts（批量一次查询，禁止 N+1）。
			per := p.cfg.InjectFacts
			if per < 5 {
				per = 5
			}
			f, err := p.deps.Facts.ListActiveByPersonIDs(ctx, state.userID, ids, per)
			if err != nil {
				logging.L().Warn("[person_loop] load candidate facts failed", zap.Error(err))
			} else {
				factsByPerson = f
			}
		}
		for i := range candidates {
			c := &candidates[i]
			aliases, aerr := service.DecodePersonAliases(c.Aliases)
			if aerr != nil {
				logging.L().Warn("[person_loop] decode candidate aliases failed", zap.String("person_id", c.ID), zap.Error(aerr))
			}
			hintAttr := ""
			if len(state.candidateHints[c.ID]) > 0 {
				hintAttr = fmt.Sprintf(` identity_hint="%s"`, xmlEscape(strings.Join(state.candidateHints[c.ID], ",")))
			}
			b.WriteString(fmt.Sprintf(`<card id="%s" name="%s" aliases="%s" circle="%s" relation="%s" is_core="%v"%s>`+"\n",
				xmlEscape(c.ID), xmlEscape(c.Name), xmlEscape(strings.Join(aliases, " / ")),
				xmlEscape(c.Circle), xmlEscape(c.Relation), c.IsCore, hintAttr))
			if c.Summary != "" {
				b.WriteString("<summary>" + xmlEscape(c.Summary) + "</summary>\n")
			}
			for _, f := range factsByPerson[c.ID] {
				b.WriteString(fmt.Sprintf(`<fact id="%s" date="%s" topic="%s">%s</fact>`+"\n",
					xmlEscape(f.ID), f.SaidAt.UTC().Format("2006-01-02"), xmlEscape(f.Topic), xmlEscape(f.Quote)))
			}
			b.WriteString("</card>\n")
		}
	}
	b.WriteString("</candidates>")
	return b.String(), nil
}

// sortFactsAsc 时间正序（旧→新），同时间用 id 升序。
func sortFactsAsc(facts []model.PersonFact) {
	sort.SliceStable(facts, func(i, j int) bool {
		if !facts[i].SaidAt.Equal(facts[j].SaidAt) {
			return facts[i].SaidAt.Before(facts[j].SaidAt)
		}
		return facts[i].ID < facts[j].ID
	})
}
