package agent

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"go.uber.org/zap"

	"xhan-helper/internal/config"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// PersonSummaryRecomputer — 隐私清理后摘要重算能力（EphemeralDestroyer 注入的窄接口）。
type PersonSummaryRecomputer interface {
	RecomputeAfterPurge(ctx context.Context, userID string, personIDs []string)
}

// PersonSummaryInput — 摘要生成输入（三处共用同一模板：决策循环 update_summary / 兜底 / build / 隐私变体）。
type PersonSummaryInput struct {
	Person         model.Person
	Facts          []model.PersonFact
	ChangedNotes   []string
	Changed        bool
	Privacy        bool
	MaxFacts       int // 0 = 不限（隐私清理/调用方已截断）
	MaxInputRunes  int
	CurrentSummary string
}

// BuildPersonSummaryInput 按上限裁 facts（最近 N 条、总 rune ≤ 上限，从最旧丢）并生成 XML 输入。
// 调用方传入的 facts 应为查询结果（通常 DESC），内部排序为时间正序。
func BuildPersonSummaryInput(in PersonSummaryInput) string {
	facts := append([]model.PersonFact(nil), in.Facts...)
	sortFactsAsc(facts)
	if len(facts) == 0 && in.MaxFacts <= 0 && in.MaxInputRunes <= 0 {
		// nothing
	}
	// 总 rune 上限：从最旧（前面）丢。
	if in.MaxInputRunes > 0 {
		total := 0
		lines := make([]string, len(facts))
		for i := range facts {
			lines[i] = fmt.Sprintf("- [%s] [%s]: %s", facts[i].SaidAt.UTC().Format("2006-01-02"), facts[i].Topic, facts[i].Quote)
			total += utf8.RuneCountInString(lines[i])
		}
		for len(lines) > 0 && total > in.MaxInputRunes {
			total -= utf8.RuneCountInString(lines[0])
			lines = lines[1:]
		}
		facts = facts[len(facts)-len(lines):]
	}
	aliases, aerr := service.DecodePersonAliases(in.Person.Aliases)
	if aerr != nil {
		logging.L().Warn("[person_loop] decode summary input aliases failed", zap.String("person_id", in.Person.ID), zap.Error(aerr))
	}
	var b strings.Builder
	b.WriteString("<current_summary>")
	b.WriteString(xmlEscape(in.CurrentSummary))
	b.WriteString("</current_summary>\n")
	b.WriteString(fmt.Sprintf(`<person_meta name="%s" circle="%s" relation="%s" aliases="%s" is_core="%v" changed="%v" />`+"\n",
		xmlEscape(in.Person.Name), xmlEscape(in.Person.Circle), xmlEscape(in.Person.Relation),
		xmlEscape(strings.Join(aliases, " / ")), in.Person.IsCore, in.Changed))
	b.WriteString("<facts>\n")
	for i := range facts {
		f := facts[i]
		b.WriteString(fmt.Sprintf("- [%s] [%s]: %s\n", f.SaidAt.UTC().Format("2006-01-02"), xmlEscape(f.Topic), xmlEscape(f.Quote)))
	}
	b.WriteString("</facts>\n")
	b.WriteString("<changed>\n")
	for _, n := range in.ChangedNotes {
		b.WriteString("- " + xmlEscape(n) + "\n")
	}
	b.WriteString("</changed>")
	return b.String()
}

func personSummarySystemPrompt(privacy bool) string {
	if privacy {
		return personSummaryTemplate + "\n" + personSummaryPrivacySuffix
	}
	return personSummaryTemplate
}

// callPersonSummaryLLM 单发摘要 LLM 调用（不重试）。
func callPersonSummaryLLM(ctx context.Context, client llm.LLMClient, userID, input string, privacy bool) (string, error) {
	if client == nil {
		return "", fmt.Errorf("summary llm client is nil")
	}
	resp, err := client.ChatSync(ctx, &llm.ChatRequest{
		SystemPrompt: personSummarySystemPrompt(privacy),
		Messages:     []llm.Message{{Role: "user", Content: input}},
		UserID:       userID,
	})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(resp.Content), nil
}

// validatePersonSummaryOutput 校验摘要输出：≤ max_runes；空白仅当无 active facts 且 relation 为空。
func validatePersonSummaryOutput(summary string, maxRunes int, activeFactCount int, relation string) error {
	if utf8.RuneCountInString(summary) > maxRunes {
		return fmt.Errorf("summary too long: %d > %d", utf8.RuneCountInString(summary), maxRunes)
	}
	if strings.TrimSpace(summary) == "" && (activeFactCount > 0 || strings.TrimSpace(relation) != "") {
		return fmt.Errorf("summary is empty while card has facts/relation")
	}
	return nil
}

func loadPersonSummaryFacts(ctx context.Context, deps *PersonLoopDeps, cfg config.PersonConfig, userID, personID string, privacy bool) ([]model.PersonFact, error) {
	if privacy {
		return deps.Facts.ListActiveAll(ctx, userID, personID)
	}
	recent, err := deps.Facts.ListActiveRecent(ctx, userID, personID, cfg.SummaryInputFacts)
	if err != nil {
		return nil, err
	}
	return recent, nil
}

// fallbackSummary 循环未调 update_summary 时的单发兜底重写（有实质变化/用户纠正强制）。
func (p *PersonLoop) fallbackSummary(ctx context.Context, state *personLoopState, personID string) error {
	person, err := p.deps.People.FindActiveByID(ctx, state.userID, personID)
	if err != nil {
		return err
	}
	if person == nil {
		return nil
	}
	facts, err := loadPersonSummaryFacts(ctx, p.deps, p.cfg, state.userID, personID, false)
	if err != nil {
		return err
	}
	// 只有名字无关系无事实的新卡不生成摘要（保持空串）。
	if state.createdThisCall[personID] && len(facts) == 0 && strings.TrimSpace(person.Relation) == "" {
		return nil
	}
	input := BuildPersonSummaryInput(PersonSummaryInput{
		Person: *person, Facts: facts, ChangedNotes: state.changedNotes[personID], Changed: true,
		MaxInputRunes: p.cfg.SummaryInputMaxRunes, CurrentSummary: person.Summary,
	})
	out, err := callPersonSummaryLLM(ctx, p.deps.FlashLLM, state.userID, input, false)
	if err != nil {
		return fmt.Errorf("summary llm: %w", err)
	}
	activeCount, err := p.deps.Facts.CountActive(ctx, state.userID, personID)
	if err != nil {
		return err
	}
	if err := validatePersonSummaryOutput(out, p.cfg.SummaryMaxRunes, int(activeCount), person.Relation); err != nil {
		return err
	}
	err = service.WithPersonUserLock(ctx, p.deps.People.DB(), state.userID, func() error {
		cur, err := p.deps.People.FindActiveByID(ctx, state.userID, personID)
		if err != nil {
			return err
		}
		if cur == nil {
			return nil
		}
		_, err = p.deps.People.UpdateFields(ctx, state.userID, personID, map[string]any{
			"summary": out, "updated_at": time.Now(),
		})
		return err
	})
	return err
}

func personFactsSignature(facts []model.PersonFact) string {
	ids := make([]string, 0, len(facts))
	for i := range facts {
		ids = append(ids, facts[i].ID)
	}
	sort.Strings(ids)
	return strings.Join(ids, ",")
}

// RecomputeAfterPurge 隐私清理后的同步 best-effort 摘要重算（失败保留旧 summary、不清空整卡）。
// 每张受影响 active 卡独立；merged/forgotten 跳过；拿锁重读最新卡与剩余全量 active facts；
// 不把被删 quote 喂给 LLM；写入前复查 facts 未变化（避免用旧快照覆盖在线新增）。
func (p *PersonLoop) RecomputeAfterPurge(ctx context.Context, userID string, personIDs []string) {
	seen := make(map[string]bool, len(personIDs))
	for _, pid := range personIDs {
		if pid == "" || seen[pid] {
			continue
		}
		seen[pid] = true
		if err := p.recomputeOneAfterPurge(ctx, userID, pid); err != nil {
			logging.L().Warn("[person_loop] purge summary recompute failed (keep old summary)",
				zap.String("person_id", pid), zap.Error(err))
		}
	}
}

func (p *PersonLoop) recomputeOneAfterPurge(ctx context.Context, userID, personID string) error {
	var person *model.Person
	var facts []model.PersonFact
	var sig string
	err := service.WithPersonUserLock(ctx, p.deps.People.DB(), userID, func() error {
		cur, err := p.deps.People.FindActiveByID(ctx, userID, personID)
		if err != nil {
			return err
		}
		person = cur
		if cur == nil {
			return nil // merged/forgotten/不存在：跳过
		}
		all, err := p.deps.Facts.ListActiveAll(ctx, userID, personID)
		if err != nil {
			return err
		}
		facts = all
		sig = personFactsSignature(all)
		return nil
	})
	if err != nil {
		return err
	}
	if person == nil {
		return nil
	}
	input := BuildPersonSummaryInput(PersonSummaryInput{
		Person: *person, Facts: facts, CurrentSummary: person.Summary,
		Privacy: true, MaxInputRunes: p.cfg.SummaryInputMaxRunes,
	})
	if len(facts) > 0 {
		// 极端大时按总 rune 上限截断并 Warn（隐私变体不按 summary_input_facts 条数限制）。
		var total int
		for i := range facts {
			total += utf8.RuneCountInString(facts[i].Quote)
		}
		if p.cfg.SummaryInputMaxRunes > 0 && total > p.cfg.SummaryInputMaxRunes {
			logging.L().Warn("[person_loop] purge summary facts truncated by rune budget", zap.Int("facts", len(facts)), zap.Int("runes", total))
		}
	}
	out, err := callPersonSummaryLLM(ctx, p.deps.FlashLLM, userID, input, true)
	if err != nil {
		return fmt.Errorf("summary llm: %w", err)
	}
	if err := validatePersonSummaryOutput(out, p.cfg.SummaryMaxRunes, len(facts), person.Relation); err != nil {
		return err
	}
	return service.WithPersonUserLock(ctx, p.deps.People.DB(), userID, func() error {
		cur, err := p.deps.People.FindActiveByID(ctx, userID, personID)
		if err != nil {
			return err
		}
		if cur == nil {
			return nil
		}
		latest, err := p.deps.Facts.ListActiveAll(ctx, userID, personID)
		if err != nil {
			return err
		}
		if personFactsSignature(latest) != sig {
			return fmt.Errorf("facts changed during purge summary recompute; keep old summary")
		}
		_, err = p.deps.People.UpdateFields(ctx, userID, personID, map[string]any{
			"summary": out, "updated_at": time.Now(),
		})
		return err
	})
}
