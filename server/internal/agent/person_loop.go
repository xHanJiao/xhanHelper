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

// RecordInline — record_person 工具入口：验证原话 → 确定性预查候选 → MiniReAct 决策 → 摘要兜底。
// 整条链路不向用户发确认、不暂停主对话；返回 `{action, person_id, name}` JSON（不含 summary）。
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
	candidates, err := p.precandidates(ctx, userID, cand)
	if err != nil {
		return nil, fmt.Errorf("person loop precandidates: %w", err)
	}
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
	out := map[string]string{
		"action":    action,
		"person_id": state.resultPersonID,
		"name":      state.resultName,
	}
	return json.Marshal(out)
}

// precandidates 确定性预查：规范化主名/别名精确匹配 + 对 name/note 关键词子串匹配。
func (p *PersonLoop) precandidates(ctx context.Context, userID string, cand tool.PersonCandidate) ([]model.Person, error) {
	all, err := p.deps.People.ListActive(ctx, userID, 500, 0)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	var out []model.Person
	add := func(c model.Person) {
		if c.ID == "" || seen[c.ID] {
			return
		}
		seen[c.ID] = true
		out = append(out, c)
	}
	// 精确匹配主名/别名
	nrmName := service.NormalizePersonText(cand.Name)
	for i := range all {
		if service.PersonHasNameOrAlias(&all[i], nrmName) {
			add(all[i])
			continue
		}
		for _, al := range cand.Aliases {
			if service.PersonHasNameOrAlias(&all[i], service.NormalizePersonText(al)) {
				add(all[i])
				break
			}
		}
	}
	// 关键词子串匹配（name + note 分词）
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
		if strings.TrimSpace(kw) == "" {
			continue
		}
		rows, err := p.deps.People.SearchActive(ctx, userID, kw, 10)
		if err != nil {
			logging.L().Warn("[person_loop] precandidate search failed", zap.Error(err))
			continue
		}
		for i := range rows {
			add(rows[i])
		}
	}
	if len(out) > 20 {
		out = out[:20]
	}
	return out, nil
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
			b.WriteString(fmt.Sprintf(`<card id="%s" name="%s" aliases="%s" circle="%s" relation="%s" is_core="%v">`+"\n",
				xmlEscape(c.ID), xmlEscape(c.Name), xmlEscape(strings.Join(aliases, " / ")),
				xmlEscape(c.Circle), xmlEscape(c.Relation), c.IsCore))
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
