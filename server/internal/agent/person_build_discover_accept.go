package agent

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// DiscoverAcceptPlan — --accept-from 报告转落库计划的批量结果（Seeds/Plans 与输入候选一一对应）。
type DiscoverAcceptPlan struct {
	Seeds []service.BuildSeed
	Plans []PersonBuildPlan
	Needs []BuildNeedsItem
}

// PlanDiscoverAccept 把人工挑中的 discover 候选转为 build 落库计划：
// 只接受 strong；按 user_id 批量重读 evidence 记忆（排除无痕来源、重验引文仍逐字命中且含名/别名）
// 并从记忆构造 facts；过滤 ASR 变体别名；已存在同名/别名/确定性昵称卡片的候选跳过（只建新卡）；
// 复用 PlanUser(mode=discover)（锁外匹配、别名校验、人物词条摘要）。
func (b *PersonBuilder) PlanDiscoverAccept(ctx context.Context, userID string, candidates []DiscoverCandidate) (*DiscoverAcceptPlan, error) {
	out := &DiscoverAcceptPlan{
		Seeds: make([]service.BuildSeed, len(candidates)),
		Plans: make([]PersonBuildPlan, len(candidates)),
	}
	if len(candidates) == 0 {
		return out, nil
	}

	memoryIDSet := map[string]bool{}
	var memoryIDs []string
	for _, c := range candidates {
		for _, ev := range c.Evidence {
			mid := strings.TrimSpace(ev.MemoryID)
			if mid != "" && !memoryIDSet[mid] {
				memoryIDSet[mid] = true
				memoryIDs = append(memoryIDs, mid)
			}
		}
	}
	memByID := map[string]model.UserMemory{}
	if len(memoryIDs) > 0 {
		mems, err := b.deps.Memories.GetByIDsAndUser(ctx, memoryIDs, userID)
		if err != nil {
			return nil, fmt.Errorf("load discover evidence memories: %w", err)
		}
		for _, m := range mems {
			memByID[m.ID] = m
		}
	}
	// 旧报告可能来自无痕开关前的记忆：按来源会话当前无痕态过滤（IsEphemeral 错误向上抛）。
	ephemeralConv := map[string]bool{}
	checkedConv := map[string]bool{}
	for _, m := range memByID {
		if m.SourceConvID == nil || *m.SourceConvID == "" || checkedConv[*m.SourceConvID] {
			continue
		}
		cid := *m.SourceConvID
		checkedConv[cid] = true
		eph, eerr := b.deps.Conversations.IsEphemeral(ctx, cid)
		if eerr != nil {
			return nil, fmt.Errorf("check memory source conversation %s ephemeral: %w", cid, eerr)
		}
		ephemeralConv[cid] = eph
	}
	active, err := b.deps.People.ListAllActive(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("list active people: %w", err)
	}

	type pendingAccept struct {
		idx    int
		seed   service.BuildSeed
		tokens []string
		facts  []BuildCandidateFact
	}
	var pending []pendingAccept
	addSkip := func(i int, seed service.BuildSeed, reason string) {
		out.Seeds[i] = seed
		out.Plans[i] = PersonBuildPlan{
			Seed: seed, Name: seed.Name, Relation: seed.Relation, IsCore: seed.IsCore, SkipReason: reason,
		}
		out.Needs = append(out.Needs, BuildNeedsItem{Kind: "person", Text: seed.Name, Reason: reason})
	}

	for i, cand := range candidates {
		seed := service.BuildSeed{
			Name:     strings.TrimSpace(cand.Name),
			Relation: truncateAcceptRunes(cand.Relation, discoverRelationMaxRunes),
			IsCore:   cand.IsCore,
		}
		skipReason := ""
		var facts []BuildCandidateFact
		var tokens []string

		if cand.Class != "strong" {
			skipReason = fmt.Sprintf("只接受 strong 候选（当前 %s）", cand.Class)
		} else if verr := service.ValidatePersonName(seed.Name); verr != nil {
			skipReason = "主名非法: " + verr.Error()
		} else {
			// ASR 变体别名按主名过滤掉（昵称保留）。
			kept, _ := service.FilterPersonASRVariantAliases(service.PersonIdentityTokens(seed.Name, nil), cand.Aliases)
			seed.Aliases = kept
			tokens = service.PersonIdentityTokens(seed.Name, seed.Aliases)

			for _, p := range active {
				aliases, derr := service.DecodePersonAliases(p.Aliases)
				if derr != nil {
					return nil, fmt.Errorf("decode active person %s aliases: %w", p.ID, derr)
				}
				pt := service.PersonIdentityTokens(p.Name, aliases)
				if hasDeterministicIdentityOverlap(tokens, pt) {
					skipReason = fmt.Sprintf("已存在同名/别名或昵称相近的人物卡「%s」，不自动更新", p.Name)
					break
				}
			}
			if skipReason == "" {
				seenHash := map[string]bool{}
				for _, ev := range cand.Evidence {
					mem, ok := memByID[strings.TrimSpace(ev.MemoryID)]
					if !ok {
						continue
					}
					if mem.SourceConvID != nil && ephemeralConv[*mem.SourceConvID] {
						continue
					}
					q := strings.TrimSpace(ev.Quote)
					if q == "" || service.ValidatePersonQuote(q) != nil || !strings.Contains(mem.MemoryValue, q) {
						continue
					}
					if !service.ContainsAliasToken(q, seed.Name) && !discoverQuoteContainsAny(q, seed.Aliases...) {
						continue
					}
					h := service.PersonQuoteHash(q)
					if seenHash[h] {
						continue
					}
					seenHash[h] = true
					mid := mem.ID
					facts = append(facts, BuildCandidateFact{
						Quote: q, Topic: mem.Topic, SourceType: model.PersonSourceMemory,
						SourceID: mem.ID, SaidAt: mem.CreatedAt, SourceConvID: mem.SourceConvID, MemoryID: &mid,
					})
				}
				if len(facts) == 0 {
					skipReason = "证据复核失败（记忆缺失、无痕来源或引文不匹配），跳过写卡"
				}
			}
		}
		if skipReason != "" {
			addSkip(i, seed, skipReason)
			continue
		}
		out.Seeds[i] = seed
		pending = append(pending, pendingAccept{idx: i, seed: seed, tokens: tokens, facts: facts})
	}

	// 逐个规划；只有确认可写的候选才计入批内名字/别名冲突（前一个摘要失败不误伤后一个）。
	acceptedTokens := make([][]string, 0, len(pending))
	for _, p := range pending {
		conflict := false
		for _, ac := range acceptedTokens {
			if hasDeterministicIdentityOverlap(p.tokens, ac) {
				conflict = true
				break
			}
		}
		if conflict {
			addSkip(p.idx, p.seed, "与本次接受的另一候选名字/别名冲突")
			continue
		}
		enrichMap := map[string]*BuildEnrichResult{
			service.NormalizePersonText(p.seed.Name): {Seed: p.seed, AcceptedFacts: p.facts},
		}
		plans, needs, perr := b.planUserWithActive(ctx, userID, "discover", []service.BuildSeed{p.seed}, nil, enrichMap, active)
		if perr != nil {
			return nil, perr
		}
		out.Needs = append(out.Needs, needs...)
		if len(plans) != 1 {
			return nil, fmt.Errorf("discover accept plan for %q: got %d plans", p.seed.Name, len(plans))
		}
		pl := plans[0]
		if pl.SkipReason == "" && pl.Create {
			acceptedTokens = append(acceptedTokens, p.tokens)
		}
		out.Plans[p.idx] = pl
	}
	return out, nil
}

func truncateAcceptRunes(s string, max int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return strings.TrimSpace(string([]rune(s)[:max]))
}

// hasDeterministicIdentityOverlap 两组 token 是否命中 exact / prefix_nickname（accept 防重只认确定性信号）。
func hasDeterministicIdentityOverlap(a, b []string) bool {
	for _, sig := range service.PersonIdentitySignals(a, b) {
		if sig == service.PersonIdentityExact || sig == service.PersonIdentityPrefixNickname {
			return true
		}
	}
	return false
}
