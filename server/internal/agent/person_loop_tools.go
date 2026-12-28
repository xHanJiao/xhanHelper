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
	"gorm.io/gorm"

	"xhan-helper/internal/idgen"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

func decodePersonArgs(args json.RawMessage, dst any) error {
	trimmed := strings.TrimSpace(string(args))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("参数解析失败: %w", err)
	}
	return nil
}

func personSuccess(v map[string]any) *tool.Result {
	b, err := json.Marshal(v)
	if err != nil {
		return &tool.Result{Success: false, Error: fmt.Sprintf("结果序列化失败: %v", err)}
	}
	return &tool.Result{Success: true, Data: b}
}

func personErr(msg string) *tool.Result { return &tool.Result{Success: false, Error: msg} }

// Execute 分发人物闭包函数（funcName 已是裸名）。
func (s *personLoopState) Execute(ec *tool.ExecuteContext, funcName string, args json.RawMessage) *tool.Result {
	ctx := ec.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	switch funcName {
	case "search_person":
		return s.toolSearchPerson(ctx, args)
	case "get_person":
		return s.toolGetPerson(ctx, args)
	case "create_person":
		return s.toolCreatePerson(ctx, args)
	case "update_person":
		return s.toolUpdatePerson(ctx, args)
	case "add_fact":
		return s.toolAddFact(ctx, args)
	case "replace_fact":
		return s.toolReplaceFact(ctx, args)
	case "remove_fact":
		return s.toolRemoveFact(ctx, args)
	case "update_summary":
		return s.toolUpdateSummary(ctx, args)
	case "merge_person":
		return s.toolMergePerson(ctx, args)
	case "forget_person":
		return s.toolForgetPerson(ctx, args)
	default:
		return personErr("unknown function: " + funcName)
	}
}

func (s *personLoopState) withLock(ctx context.Context, fn func() error) error {
	return service.WithPersonUserLock(ctx, s.deps.People.DB(), s.userID, fn)
}

func personCardBrief(p model.Person) map[string]any {
	aliases, err := service.DecodePersonAliases(p.Aliases)
	if err != nil {
		logging.L().Warn("[person_loop] decode card aliases failed", zap.String("person_id", p.ID), zap.Error(err))
	}
	if aliases == nil {
		aliases = []string{}
	}
	return map[string]any{
		"id": p.ID, "name": p.Name, "aliases": aliases,
		"circle": p.Circle, "relation": p.Relation, "is_core": p.IsCore,
	}
}

func personFactsBrief(facts []model.PersonFact) []map[string]any {
	out := make([]map[string]any, 0, len(facts))
	for i := range facts {
		f := facts[i]
		out = append(out, map[string]any{
			"id": f.ID, "quote": f.Quote, "topic": f.Topic,
			"said_at": f.SaidAt.UTC().Format(time.RFC3339), "source_type": f.SourceType,
		})
	}
	return out
}

func (s *personLoopState) candidateBriefs(ctx context.Context, excludeID string) []map[string]any {
	rows, err := s.deps.People.ListActive(ctx, s.userID, 200, 0)
	if err != nil {
		logging.L().Warn("[person_loop] load candidates for reject failed", zap.Error(err))
		return nil
	}
	out := make([]map[string]any, 0, len(rows))
	for i := range rows {
		if rows[i].ID == excludeID {
			continue
		}
		if rows[i].ID == s.resultPersonID {
			continue
		}
		out = append(out, personCardBrief(rows[i]))
	}
	return out
}

func (s *personLoopState) toolSearchPerson(ctx context.Context, args json.RawMessage) *tool.Result {
	var a struct {
		Keyword string `json:"keyword"`
		Limit   int    `json:"limit"`
	}
	if err := decodePersonArgs(args, &a); err != nil {
		return personErr(err.Error())
	}
	a.Keyword = strings.TrimSpace(a.Keyword)
	if a.Keyword == "" {
		return personErr("keyword 不能为空；请填名字/别名/关系关键词")
	}
	limit := a.Limit
	if limit <= 0 {
		limit = 10
	}
	if limit > 50 {
		limit = 50
	}
	rows, err := s.deps.People.SearchActive(ctx, s.userID, a.Keyword, limit)
	if err != nil {
		logging.L().Error("[person_loop] search_person failed", zap.Error(err))
		return personErr("搜索人物失败，请稍后重试")
	}
	items := make([]map[string]any, 0, len(rows))
	for i := range rows {
		s.idSet[rows[i].ID] = true
		items = append(items, personCardBrief(rows[i]))
	}
	return personSuccess(map[string]any{"people": items, "count": len(items)})
}

func (s *personLoopState) toolGetPerson(ctx context.Context, args json.RawMessage) *tool.Result {
	var a struct {
		PersonID string `json:"person_id"`
		Cursor   string `json:"cursor"`
		Limit    int    `json:"limit"`
	}
	if err := decodePersonArgs(args, &a); err != nil {
		return personErr(err.Error())
	}
	id := strings.TrimPrefix(strings.TrimSpace(a.PersonID), "p:")
	if id == "" {
		return personErr("person_id 不能为空（只能取自 <candidates>）")
	}
	p, err := s.deps.People.FindActiveByID(ctx, s.userID, id)
	if err != nil {
		logging.L().Error("[person_loop] get_person failed", zap.Error(err))
		return personErr("读取人物卡失败")
	}
	if p == nil {
		return personErr("人物卡不存在或已忘掉/合并（只能取 active 卡 id，取自 <candidates> 或本轮新建返回的 id）")
	}
	s.idSet[p.ID] = true
	limit := a.Limit
	if limit <= 0 {
		limit = s.cfg.FactsPageSize
	}
	if limit > service.PersonSchemaFactsPageSizeMax {
		limit = service.PersonSchemaFactsPageSizeMax
	}
	facts, next, err := s.deps.Facts.ListActiveByCursor(ctx, s.userID, p.ID, a.Cursor, limit)
	if err != nil {
		logging.L().Warn("[person_loop] get_person facts cursor failed", zap.Error(err))
		return personErr("读取人物事实失败：游标可能失效，请不带 cursor 重试")
	}
	out := personCardBrief(*p)
	out["summary"] = p.Summary
	out["facts"] = personFactsBrief(facts)
	out["next_cursor"] = next
	return personSuccess(out)
}

// candidateAliasAllowed 新别名必须合法且在本轮已校验候选别名里（原话出现过）。
func (s *personLoopState) candidateAliasAllowed(alias string) error {
	if err := service.ValidatePersonAlias(alias); err != nil {
		return err
	}
	nrm := service.NormalizePersonText(alias)
	for _, ca := range s.candAliases {
		if service.NormalizePersonText(ca) == nrm {
			return nil
		}
	}
	return fmt.Errorf("别名 %q 不在本轮候选 aliases 中（只能是近期用户消息原话里出现过的叫法）", alias)
}

func personAliasConflictWithOthers(cards []model.Person, selfID string, name string, aliases []string) (conflicts []string, err error) {
	nrmName := service.NormalizePersonText(name)
	normAliases := make(map[string]bool, len(aliases))
	for _, a := range aliases {
		normAliases[service.NormalizePersonText(a)] = true
	}
	for i := range cards {
		c := &cards[i]
		if c.ID == selfID || c.Status != model.PersonStatusActive {
			continue
		}
		if cName := service.NormalizePersonText(c.Name); cName != "" {
			if cName == nrmName && nrmName != "" {
				conflicts = append(conflicts, "主名与卡 "+c.ID+" 冲突")
			}
			if normAliases[cName] {
				conflicts = append(conflicts, fmt.Sprintf("别名与卡 %s 主名 %q 冲突", c.ID, c.Name))
			}
		}
		cAliases, cerr := service.DecodePersonAliases(c.Aliases)
		if cerr != nil {
			return nil, fmt.Errorf("解析卡 %s 别名失败: %w", c.ID, cerr)
		}
		for _, ca := range cAliases {
			cn := service.NormalizePersonText(ca)
			if cn == "" {
				continue
			}
			if cn == nrmName && nrmName != "" {
				conflicts = append(conflicts, fmt.Sprintf("主名与卡 %s 的别名 %q 冲突", c.ID, ca))
			}
			if normAliases[cn] {
				conflicts = append(conflicts, fmt.Sprintf("别名 %q 与卡 %s 冲突", ca, c.ID))
			}
		}
	}
	return conflicts, nil
}

type personIdentityCardMatch struct {
	person  model.Person
	signals []string
}

// personCardIdentityTokens 读卡主名+别名规范 tokens；别名损坏返回错误（fail closed，不静默按空别名处理）。
func personCardIdentityTokens(c *model.Person) ([]string, error) {
	aliases, err := service.DecodePersonAliases(c.Aliases)
	if err != nil {
		return nil, fmt.Errorf("解析卡 %s 别名失败: %w", c.ID, err)
	}
	return service.PersonIdentityTokens(c.Name, aliases), nil
}

// personIdentityHardMatches 名字 vs 其它 active 卡 tokens 的硬护栏命中（exclude 中的卡跳过；exact 由调用方单独处理）。
func personIdentityHardMatches(name string, cards []model.Person, excludeID string, excludeIDs map[string]bool) ([]personIdentityCardMatch, error) {
	tokens := service.PersonIdentityTokens(name, nil)
	var out []personIdentityCardMatch
	for i := range cards {
		c := &cards[i]
		if c.ID == excludeID || c.Status != model.PersonStatusActive || excludeIDs[c.ID] {
			continue
		}
		cTokens, err := personCardIdentityTokens(c)
		if err != nil {
			return nil, err
		}
		sig := service.PersonIdentitySignals(tokens, cTokens)
		var hard []string
		for _, one := range sig {
			if one != service.PersonIdentityExact && service.IsPersonIdentityHardSignal(one) {
				hard = append(hard, one)
			}
		}
		if len(hard) > 0 {
			out = append(out, personIdentityCardMatch{person: *c, signals: hard})
		}
	}
	return out, nil
}

func personIdentityMatchBriefs(matches []personIdentityCardMatch) string {
	parts := make([]string, 0, len(matches))
	for _, m := range matches {
		parts = append(parts, fmt.Sprintf("卡 %s 名字=%q relation=%q signals=%s",
			m.person.ID, m.person.Name, m.person.Relation, strings.Join(m.signals, ",")))
	}
	return strings.Join(parts, "；")
}

// personIdentityDistinguishingRelationOK 命中卡的区分线索检查：新 relation 非空，且每张命中卡 relation 非空并与之不同。
func personIdentityDistinguishingRelationOK(relation string, matches []personIdentityCardMatch) bool {
	nrm := service.NormalizePersonText(relation)
	if nrm == "" {
		return false
	}
	for _, m := range matches {
		cr := service.NormalizePersonText(m.person.Relation)
		if cr == "" || cr == nrm {
			return false
		}
	}
	return true
}

func personIdentityAliasesOtherCardConflict(alias string, cards []model.Person, selfID string) (string, error) {
	for i := range cards {
		c := &cards[i]
		if c.ID == selfID || c.Status != model.PersonStatusActive {
			continue
		}
		cTokens, err := personCardIdentityTokens(c)
		if err != nil {
			return "", err
		}
		sig := service.PersonIdentitySignals([]string{alias}, cTokens)
		var hard []string
		for _, one := range sig {
			if one != service.PersonIdentityExact && service.IsPersonIdentityHardSignal(one) {
				hard = append(hard, one)
			}
		}
		if len(hard) > 0 {
			return fmt.Sprintf("卡 %s(%q) signals=%s", c.ID, c.Name, strings.Join(hard, ",")), nil
		}
	}
	return "", nil
}

func personIdentityAliasSelfASR(alias, name string, allAliases []string) []string {
	aliasNrm := service.NormalizePersonText(alias)
	others := make([]string, 0, len(allAliases))
	for _, al := range allAliases {
		if service.NormalizePersonText(al) != aliasNrm {
			others = append(others, al)
		}
	}
	sig := service.PersonIdentitySignals([]string{alias}, service.PersonIdentityTokens(name, others))
	if service.IsPersonIdentityASRVariant(sig) {
		return sig
	}
	return nil
}

func (s *personLoopState) normalizeTopic(ctx context.Context, raw string) string {
	embedFn := service.PersonTopicEmbedder(nil)
	if s.deps.Embedder != nil {
		embedFn = func(ctx context.Context, text string) ([]float64, error) {
			return s.deps.Embedder.Embed(ctx, text)
		}
	}
	t, err := s.deps.Topics.NormalizeAndStore(ctx, s.userID, raw, s.cfg.TopicDedupeSim, embedFn)
	if err != nil {
		logging.L().Warn("[person_loop] normalize topic failed, fallback to raw", zap.Error(err))
		return service.NormalizePersonTopic(raw)
	}
	return t
}

func (s *personLoopState) toolCreatePerson(ctx context.Context, args json.RawMessage) *tool.Result {
	var a struct {
		Name     string   `json:"name"`
		Circle   string   `json:"circle"`
		Relation string   `json:"relation"`
		Aliases  []string `json:"aliases"`
		IsCore   bool     `json:"is_core"`
		Facts    []string `json:"facts"`
	}
	if err := decodePersonArgs(args, &a); err != nil {
		return personErr(err.Error())
	}
	a.Name = strings.TrimSpace(a.Name)
	if err := service.ValidatePersonName(a.Name); err != nil {
		return personErr(err.Error() + "；请提供 2–64 字主名")
	}
	a.Relation = strings.TrimSpace(a.Relation)
	if err := service.ValidatePersonRelation(a.Relation); err != nil {
		return personErr(err.Error())
	}
	a.Circle = strings.TrimSpace(a.Circle)
	if err := service.ValidatePersonCircle(a.Circle); err != nil {
		return personErr(err.Error())
	}
	aliases := make([]string, 0, len(a.Aliases))
	for _, al := range a.Aliases {
		if err := s.candidateAliasAllowed(strings.TrimSpace(al)); err != nil {
			return personErr(err.Error())
		}
		aliases = append(aliases, strings.TrimSpace(al))
	}
	aliases, err := service.ValidatePersonAliases(aliases)
	if err != nil {
		return personErr(err.Error())
	}
	// 候选原话收口（写路径二次验证）。
	facts := filterWrittenFactsAgainst(a.Facts, s.candFacts, "person_loop")
	if len(facts) > personLoopMaxFactsPerCall {
		facts = facts[:personLoopMaxFactsPerCall]
	}
	topics := make([]string, len(facts))
	for i, f := range facts {
		if err := service.ValidatePersonQuote(f); err != nil {
			return personErr(err.Error())
		}
		topics[i] = s.normalizeTopic(ctx, "")
	}
	var newID string
	now := time.Now()
	err = s.withLock(ctx, func() error {
		all, err := s.deps.People.ListAllActive(ctx, s.userID)
		if err != nil {
			return err
		}
		// 别名全局唯一（与任何其它 active 卡主名/别名冲突即拒绝）。
		if len(aliases) > 0 {
			conflicts, cerr := personAliasConflictWithOthers(all, "", "", aliases)
			if cerr != nil {
				return cerr
			}
			if len(conflicts) > 0 {
				return fmt.Errorf("别名冲突：%s；请改名或去掉冲突别名", strings.Join(conflicts, "；"))
			}
			for _, al := range aliases {
				if sig := personIdentityAliasSelfASR(al, a.Name, aliases); len(sig) > 0 {
					return fmt.Errorf("别名 %q 疑似语音识别错字/同音变体（%s），不写入别名；请改用 update_person 或去掉该别名", al, strings.Join(sig, ","))
				}
				if brief, cerr := personIdentityAliasesOtherCardConflict(al, all, ""); cerr != nil {
					return cerr
				} else if brief != "" {
					return fmt.Errorf("别名 %q 与已有卡名字相近（%s），请确认是否同一人（同一人请 update_person，不同人请去掉该别名）", al, brief)
				}
			}
		}
		nrmName := service.NormalizePersonText(a.Name)
		var sameName []model.Person
		for i := range all {
			if service.PersonHasNameOrAlias(&all[i], nrmName) {
				sameName = append(sameName, all[i])
			}
		}
		if len(sameName) > 0 {
			// 同名建第二张卡需要区分线索（非空 relation 或 aliases，且与每个冲突卡至少一项不同）。
			allowed := false
			for i := range sameName {
				c := &sameName[i]
				diff := false
				if a.Relation != "" && strings.TrimSpace(c.Relation) != a.Relation {
					diff = true
				}
				cAliases, cerr := service.DecodePersonAliases(c.Aliases)
				if cerr != nil {
					return fmt.Errorf("解析同名卡别名失败: %w", cerr)
				}
				have := make(map[string]bool, len(cAliases))
				for _, ca := range cAliases {
					have[service.NormalizePersonText(ca)] = true
				}
				for _, al := range aliases {
					if !have[service.NormalizePersonText(al)] {
						diff = true
					}
				}
				if !diff {
					allowed = false
					break
				}
				allowed = true
			}
			if !allowed {
				return fmt.Errorf("已存在同名/同别名卡（%s）；如需建第二张同名卡，请带区分性的 relation 或 aliases（用户原话），否则请 update_person 更新已有卡",
					joinPersonBriefs(sameName))
			}
		}
		// 名字近似撞卡护栏（exact 命中卡已由上面同名规则处理；initials/short_nickname 不硬拦）。
		exactIDs := make(map[string]bool, len(sameName))
		for i := range sameName {
			exactIDs[sameName[i].ID] = true
		}
		fuzzyMatches, ferr := personIdentityHardMatches(a.Name, all, "", exactIDs)
		if ferr != nil {
			return ferr
		}
		if len(fuzzyMatches) > 0 {
			for _, m := range fuzzyMatches {
				s.idSet[m.person.ID] = true
			}
			if !personIdentityDistinguishingRelationOK(a.Relation, fuzzyMatches) {
				return fmt.Errorf("与已有卡名字相近（疑似同一人，%s）；如为同一人请 update_person 更新已有卡（不要把错字写进 aliases），如确认是不同人需提供与已有卡不同的非空 relation",
					personIdentityMatchBriefs(fuzzyMatches))
			}
		}
		newID = idgen.Next()
		aliasesJSON, err := service.EncodePersonAliases(aliases)
		if err != nil {
			return err
		}
		last := now
		person := &model.Person{
			ID: newID, UserID: s.userID, Name: a.Name, Aliases: aliasesJSON,
			Circle: a.Circle, Relation: a.Relation, IsCore: a.IsCore, Summary: "",
			Status: model.PersonStatusActive, LastMentionedAt: &last,
		}
		if err := s.deps.People.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := s.deps.People.CreateTx(tx, person); err != nil {
				return err
			}
			for i, f := range facts {
				srcID := s.userMsgID
				convPtr := personConvPtr(s.sourceConvID)
				fact := &model.PersonFact{
					ID: idgen.Next(), UserID: s.userID, PersonID: newID,
					Quote: f, QuoteHash: service.PersonQuoteHash(f), Topic: topics[i],
					SaidAt: s.saidAt, SourceType: model.PersonSourceMessage, SourceID: srcID,
					SourceConvID: convPtr, Status: model.PersonFactStatusActive,
				}
				if _, err := s.deps.Facts.CreateFactTx(tx, fact); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
		s.idSet[newID] = true
		s.createdThisCall[newID] = true
		return nil
	})
	if err != nil {
		return personErr(err.Error() + "；请检查返回的候选卡后重试（或调 update_person / search_person）")
	}
	s.markAction("created", newID, a.Name)
	s.noteChange(newID, "新建人物卡: "+a.Name)
	if len(facts) > 0 {
		s.noteChange(newID, fmt.Sprintf("首条事实 %d 条", len(facts)))
	}
	return personSuccess(map[string]any{"action": "created", "person_id": newID, "name": a.Name})
}

func joinPersonBriefs(rows []model.Person) string {
	parts := make([]string, 0, len(rows))
	for i := range rows {
		parts = append(parts, fmt.Sprintf("%s(%s, relation=%q)", rows[i].Name, rows[i].ID, rows[i].Relation))
	}
	return strings.Join(parts, ", ")
}

func personConvPtr(convID string) *string {
	if strings.TrimSpace(convID) == "" {
		return nil
	}
	c := convID
	return &c
}

func (s *personLoopState) toolUpdatePerson(ctx context.Context, args json.RawMessage) *tool.Result {
	var a struct {
		PersonID      string   `json:"person_id"`
		Relation      *string  `json:"relation"`
		Circle        *string  `json:"circle"`
		NewName       *string  `json:"new_name"`
		AddAliases    []string `json:"add_aliases"`
		RemoveAliases []string `json:"remove_aliases"`
		IsCore        *bool    `json:"is_core"`
	}
	if err := decodePersonArgs(args, &a); err != nil {
		return personErr(err.Error())
	}
	id := strings.TrimPrefix(strings.TrimSpace(a.PersonID), "p:")
	if id == "" {
		return personErr("person_id 不能为空（只能取自 <candidates>）")
	}
	if a.Relation != nil {
		*a.Relation = strings.TrimSpace(*a.Relation)
		if err := service.ValidatePersonRelation(*a.Relation); err != nil {
			return personErr(err.Error())
		}
	}
	if a.Circle != nil {
		*a.Circle = strings.TrimSpace(*a.Circle)
		if err := service.ValidatePersonCircle(*a.Circle); err != nil {
			return personErr(err.Error())
		}
	}
	if a.NewName != nil {
		*a.NewName = strings.TrimSpace(*a.NewName)
		if err := service.ValidatePersonName(*a.NewName); err != nil {
			return personErr(err.Error())
		}
	}
	for _, al := range a.AddAliases {
		if err := s.candidateAliasAllowed(strings.TrimSpace(al)); err != nil {
			return personErr(err.Error())
		}
	}
	var updatedName string
	var relationChanged, changed bool
	err := s.withLock(ctx, func() error {
		p, err := s.deps.People.FindActiveByID(ctx, s.userID, id)
		if err != nil {
			return err
		}
		if p == nil {
			return errors.New("人物卡不存在或已忘掉/合并")
		}
		all, err := s.deps.People.ListAllActive(ctx, s.userID)
		if err != nil {
			return err
		}
		aliases, err := service.DecodePersonAliases(p.Aliases)
		if err != nil {
			return fmt.Errorf("解析现有别名失败: %w", err)
		}
		haveAlias := make(map[string]bool, len(aliases))
		for _, al := range aliases {
			haveAlias[service.NormalizePersonText(al)] = true
		}
		removeNrm := make(map[string]bool)
		for _, r := range a.RemoveAliases {
			n := service.NormalizePersonText(r)
			if n == "" {
				continue
			}
			// 允许移除当前主名：改名时旧主名本来会并入 aliases，用户同时要求移除则不并入。
			if !haveAlias[n] && n != service.NormalizePersonText(p.Name) {
				return fmt.Errorf("别名 %q 当前不在该卡上，无法移除（现有别名：%s）", r, strings.Join(aliases, "/"))
			}
			removeNrm[n] = true
		}
		newAliases := make([]string, 0, len(aliases)+len(a.AddAliases)+1)
		for _, al := range aliases {
			if !removeNrm[service.NormalizePersonText(al)] {
				newAliases = append(newAliases, al)
			}
		}
		for _, al := range a.AddAliases {
			if strings.TrimSpace(al) != "" {
				newAliases = append(newAliases, strings.TrimSpace(al))
			}
		}
		effectiveRelation := p.Relation
		if a.Relation != nil {
			effectiveRelation = *a.Relation
		}
		name := p.Name
		if a.NewName != nil && service.NormalizePersonText(*a.NewName) != service.NormalizePersonText(p.Name) {
			conflicts, cerr := personAliasConflictWithOthers(all, p.ID, *a.NewName, nil)
			if cerr != nil {
				return cerr
			}
			if len(conflicts) > 0 {
				return fmt.Errorf("新主名 %q 与其他卡冲突（%s），请改主名或先处理冲突卡", *a.NewName, strings.Join(conflicts, "；"))
			}
			fuzzyMatches, ferr := personIdentityHardMatches(*a.NewName, all, p.ID, nil)
			if ferr != nil {
				return ferr
			}
			if len(fuzzyMatches) > 0 {
				for _, m := range fuzzyMatches {
					s.idSet[m.person.ID] = true
				}
				if !personIdentityDistinguishingRelationOK(effectiveRelation, fuzzyMatches) {
					return fmt.Errorf("新主名与已有卡名字相近（疑似同一人，%s）；如为同一人请 update_person 更新已有卡，如确认是不同人需在本次提供与已有卡不同的非空 relation",
						personIdentityMatchBriefs(fuzzyMatches))
				}
			}
			// 旧主名自动并入 aliases（若用户同时要求移除旧名、无效或为 ASR 变体则不加）。
			if !removeNrm[service.NormalizePersonText(p.Name)] && service.ValidatePersonAlias(p.Name) == nil &&
				!service.IsPersonIdentityASRVariant(service.PersonIdentitySignals([]string{p.Name}, []string{*a.NewName})) {
				newAliases = append(newAliases, p.Name)
			}
			name = *a.NewName
		}
		// 新别名撞别人（不含自己）检查。
		conflicts, cerr := personAliasConflictWithOthers(all, p.ID, name, a.AddAliases)
		if cerr != nil {
			return cerr
		}
		if len(conflicts) > 0 {
			return fmt.Errorf("别名冲突：%s；请改名或去掉冲突别名", strings.Join(conflicts, "；"))
		}
		// 新增别名：相对本卡完整 tokens 的 ASR 变体拒绝（昵称豁免）；相对其它卡 Name+Aliases 硬信号拒绝。
		for _, al := range a.AddAliases {
			al = strings.TrimSpace(al)
			if al == "" {
				continue
			}
			if sig := personIdentityAliasSelfASR(al, name, newAliases); len(sig) > 0 {
				return fmt.Errorf("别名 %q 疑似语音识别错字/同音变体（%s），不写入别名", al, strings.Join(sig, ","))
			}
			if brief, cerr := personIdentityAliasesOtherCardConflict(al, all, p.ID); cerr != nil {
				return cerr
			} else if brief != "" {
				return fmt.Errorf("别名 %q 与已有卡名字相近（%s），请确认是否同一人（同一人请更新已有卡，不同人请去掉该别名）", al, brief)
			}
		}
		// 最终别名相对新主名过滤掉 ASR 变体（保留昵称）；更正值不留旧 ASR 主名/别名。
		if kept, dropped := service.FilterPersonASRVariantAliases([]string{name}, newAliases); len(dropped) > 0 {
			logging.L().Info("[person_loop] update drops ASR variant aliases", zap.String("person_id", p.ID), zap.Int("dropped", len(dropped)))
			newAliases = kept
		}
		newAliases, err = service.ValidatePersonAliases(newAliases)
		if err != nil {
			return err
		}
		if len(newAliases) > service.PersonMaxAliases {
			return fmt.Errorf("别名最多 %d 个，当前将有 %d 个；请移除多余别名", service.PersonMaxAliases, len(newAliases))
		}
		fields := map[string]any{}
		if name != p.Name {
			fields["name"] = name
			changed = true
			s.noteChange(p.ID, fmt.Sprintf("改名 %s → %s", p.Name, name))
		}
		aliasesJSON, err := service.EncodePersonAliases(newAliases)
		if err != nil {
			return err
		}
		if aliasesJSON != p.Aliases {
			fields["aliases"] = aliasesJSON
			changed = true
			s.noteChange(p.ID, fmt.Sprintf("别名更新为 [%s]", strings.Join(newAliases, "/")))
		}
		if a.Relation != nil && *a.Relation != p.Relation {
			fields["relation"] = *a.Relation
			changed = true
			relationChanged = true
			s.noteCorrection(p.ID, fmt.Sprintf("关系 %q → %q", p.Relation, *a.Relation))
		}
		if a.Circle != nil && *a.Circle != p.Circle {
			fields["circle"] = *a.Circle
			changed = true
			s.noteChange(p.ID, fmt.Sprintf("分组 %q → %q", p.Circle, *a.Circle))
		}
		if a.IsCore != nil && *a.IsCore != p.IsCore {
			fields["is_core"] = *a.IsCore
			changed = true
			s.noteChange(p.ID, fmt.Sprintf("核心关系 → %v", *a.IsCore))
		}
		if len(fields) == 0 {
			updatedName = p.Name
			return nil
		}
		now := time.Now()
		fields["last_mentioned_at"] = now
		fields["updated_at"] = now
		_, err = s.deps.People.UpdateFields(ctx, s.userID, p.ID, fields)
		if err != nil {
			return err
		}
		updatedName = name
		return nil
	})
	if err != nil {
		return personErr(err.Error() + "；请检查候选卡后重试")
	}
	if changed {
		if relationChanged {
			s.noteCorrection(id, "")
		} else {
			s.noteChange(id, "")
		}
		s.markAction("updated", id, updatedName)
	}
	return personSuccess(map[string]any{"action": "updated", "person_id": id, "name": updatedName})
}

func (s *personLoopState) resolveFactQuote(quote string) (string, error) {
	quote = strings.TrimSpace(quote)
	if quote == "" {
		return "", errors.New("quote 不能为空；请抄用户原话连续片段")
	}
	if err := service.ValidatePersonQuote(quote); err != nil {
		return "", err
	}
	kept := filterWrittenFactsAgainst([]string{quote}, s.candFacts, "person_loop")
	if len(kept) == 0 {
		return "", errors.New("quote 不是本轮用户消息的原话逐字摘录，请从本轮用户消息中逐字重摘（不得改写/拼接）")
	}
	return quote, nil
}

func (s *personLoopState) toolAddFact(ctx context.Context, args json.RawMessage) *tool.Result {
	var a struct {
		PersonID string `json:"person_id"`
		Quote    string `json:"quote"`
		Topic    string `json:"topic"`
	}
	if err := decodePersonArgs(args, &a); err != nil {
		return personErr(err.Error())
	}
	id := strings.TrimPrefix(strings.TrimSpace(a.PersonID), "p:")
	if id == "" {
		return personErr("person_id 不能为空（只能取自 <candidates>）")
	}
	quote, err := s.resolveFactQuote(a.Quote)
	if err != nil {
		return personErr(err.Error())
	}
	topic := s.normalizeTopic(ctx, a.Topic)
	inserted := false
	var personName string
	err = s.withLock(ctx, func() error {
		p, err := s.deps.People.FindActiveByID(ctx, s.userID, id)
		if err != nil {
			return err
		}
		if p == nil {
			return errors.New("人物卡不存在或已忘掉/合并")
		}
		personName = p.Name
		saidAt := s.saidAt
		if saidAt.IsZero() {
			saidAt = time.Now()
		}
		fact := &model.PersonFact{
			ID: idgen.Next(), UserID: s.userID, PersonID: id,
			Quote: quote, QuoteHash: service.PersonQuoteHash(quote), Topic: topic,
			SaidAt: saidAt, SourceType: model.PersonSourceMessage, SourceID: s.userMsgID,
			SourceConvID: personConvPtr(s.sourceConvID), Status: model.PersonFactStatusActive,
		}
		ins, err := s.deps.Facts.CreateFact(ctx, fact)
		if err != nil {
			return err
		}
		inserted = ins
		if ins {
			_, err = s.deps.People.UpdateFields(ctx, s.userID, id, map[string]any{"last_mentioned_at": time.Now(), "updated_at": time.Now()})
			return err
		}
		return nil
	})
	if err != nil {
		return personErr(err.Error())
	}
	if inserted {
		s.noteChange(id, "新增事实: "+truncateRunesForNote(quote))
		s.markAction("facts_added", id, personName)
	}
	return personSuccess(map[string]any{"action": "facts_added", "person_id": id, "name": personName, "duplicate": !inserted})
}

func truncateRunesForNote(s string) string {
	r := []rune(s)
	if len(r) > 60 {
		return string(r[:60]) + "…"
	}
	return s
}

var errDuplicatePersonFact = errors.New("相同事实已存在")

func (s *personLoopState) toolReplaceFact(ctx context.Context, args json.RawMessage) *tool.Result {
	var a struct {
		FactID   string `json:"fact_id"`
		NewQuote string `json:"new_quote"`
		NewTopic string `json:"new_topic"`
	}
	if err := decodePersonArgs(args, &a); err != nil {
		return personErr(err.Error())
	}
	factID := strings.TrimSpace(a.FactID)
	if factID == "" {
		return personErr("fact_id 不能为空（来自 get_person 或候选摘要）")
	}
	rawNewQuote := strings.TrimSpace(a.NewQuote)
	newTopic := strings.TrimSpace(a.NewTopic)
	if rawNewQuote == "" && newTopic == "" {
		return personErr("new_quote 与 new_topic 至少提供一个")
	}
	var newQuote string
	if rawNewQuote != "" {
		q, err := s.resolveFactQuote(rawNewQuote)
		if err != nil {
			return personErr(err.Error())
		}
		newQuote = q
	}
	var normalizedNewTopic string
	if newTopic != "" {
		normalizedNewTopic = s.normalizeTopic(ctx, newTopic)
	}
	var personID, personName, noteText string
	err := s.withLock(ctx, func() error {
		old, err := s.deps.Facts.FindFactByID(ctx, s.userID, factID)
		if err != nil {
			return err
		}
		if old == nil || old.Status != model.PersonFactStatusActive {
			return errors.New("事实不存在或已替换/移除")
		}
		p, err := s.deps.People.FindActiveByID(ctx, s.userID, old.PersonID)
		if err != nil {
			return err
		}
		if p == nil {
			return errors.New("事实所属人物卡不存在或已忘掉/合并")
		}
		personID, personName = p.ID, p.Name
		topic := old.Topic
		if normalizedNewTopic != "" {
			topic = normalizedNewTopic
		}
		now := time.Now()
		if newQuote == "" {
			// 仅改 topic：不新增 fact 行（避免同消息同原文触发唯一键冲突），原地更新所属行。
			return s.deps.People.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
				res := tx.Model(&model.PersonFact{}).
					Where("user_id = ? AND id = ? AND status = ?", s.userID, factID, model.PersonFactStatusActive).
					Update("topic", topic)
				if res.Error != nil {
					return res.Error
				}
				if res.RowsAffected == 0 {
					return errors.New("事实状态已变化，请重新 get_person 后重试")
				}
				return s.deps.People.TxUpdateFields(tx, s.userID, p.ID, map[string]any{"last_mentioned_at": now, "updated_at": now})
			})
		}
		noteText = "替换事实为: " + truncateRunesForNote(newQuote)
		saidAt := s.saidAt
		if saidAt.IsZero() {
			saidAt = time.Now()
		}
		return s.deps.People.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			rows, err := s.deps.Facts.SetFactStatusTx(tx, s.userID, factID, model.PersonFactStatusReplaced)
			if err != nil {
				return err
			}
			if rows == 0 {
				return errors.New("事实状态已变化，请重新 get_person 后重试")
			}
			fact := &model.PersonFact{
				ID: idgen.Next(), UserID: s.userID, PersonID: old.PersonID,
				Quote: newQuote, QuoteHash: service.PersonQuoteHash(newQuote), Topic: topic,
				SaidAt: saidAt, SourceType: model.PersonSourceMessage, SourceID: s.userMsgID,
				SourceConvID: personConvPtr(s.sourceConvID), Status: model.PersonFactStatusActive,
			}
			ins, err := s.deps.Facts.CreateFactTx(tx, fact)
			if err != nil {
				return err
			}
			if !ins {
				return errDuplicatePersonFact
			}
			return s.deps.People.TxUpdateFields(tx, s.userID, p.ID, map[string]any{"last_mentioned_at": now, "updated_at": now})
		})
	})
	if err != nil {
		if errors.Is(err, errDuplicatePersonFact) {
			return personErr("替换后的新事实与已有事实重复，已保留旧事实；请换一条原话或改用 remove_fact")
		}
		return personErr(err.Error())
	}
	if noteText == "" {
		noteText = "更新事实主题: " + normalizedNewTopic
	}
	s.noteCorrection(personID, noteText)
	s.markAction("updated", personID, personName)
	return personSuccess(map[string]any{"action": "updated", "person_id": personID, "name": personName})
}

func (s *personLoopState) toolRemoveFact(ctx context.Context, args json.RawMessage) *tool.Result {
	var a struct {
		FactID string `json:"fact_id"`
	}
	if err := decodePersonArgs(args, &a); err != nil {
		return personErr(err.Error())
	}
	factID := strings.TrimSpace(a.FactID)
	if factID == "" {
		return personErr("fact_id 不能为空（来自 get_person 或候选摘要）")
	}
	var personID, personName, oldQuote string
	err := s.withLock(ctx, func() error {
		f, err := s.deps.Facts.FindFactByID(ctx, s.userID, factID)
		if err != nil {
			return err
		}
		if f == nil || f.Status != model.PersonFactStatusActive {
			return errors.New("事实不存在或已被移除/替换")
		}
		p, err := s.deps.People.FindActiveByID(ctx, s.userID, f.PersonID)
		if err != nil {
			return err
		}
		if p == nil {
			return errors.New("事实所属人物卡不存在或已忘掉/合并")
		}
		rows, err := s.deps.Facts.SetFactStatus(ctx, s.userID, factID, model.PersonFactStatusRemoved)
		if err != nil {
			return err
		}
		if rows == 0 {
			return errors.New("事实状态已变化，请重新 get_person 后重试")
		}
		personID, personName, oldQuote = p.ID, p.Name, f.Quote
		return nil
	})
	if err != nil {
		return personErr(err.Error())
	}
	s.noteCorrection(personID, "移除事实: "+truncateRunesForNote(oldQuote))
	s.markAction("updated", personID, personName)
	return personSuccess(map[string]any{"action": "updated", "person_id": personID, "name": personName})
}

func (s *personLoopState) toolUpdateSummary(ctx context.Context, args json.RawMessage) *tool.Result {
	var a struct {
		PersonID string `json:"person_id"`
		Summary  string `json:"summary"`
	}
	if err := decodePersonArgs(args, &a); err != nil {
		return personErr(err.Error())
	}
	id := strings.TrimPrefix(strings.TrimSpace(a.PersonID), "p:")
	if id == "" {
		return personErr("person_id 不能为空（只能取自 <candidates>）")
	}
	if utf8.RuneCountInString(a.Summary) > s.cfg.SummaryMaxRunes {
		return personErr(fmt.Sprintf("摘要超 %d 字（当前 %d 字），请压缩重写到 %d 字以内", s.cfg.SummaryMaxRunes, utf8.RuneCountInString(a.Summary), s.cfg.SummaryMaxRunes))
	}
	var personName string
	err := s.withLock(ctx, func() error {
		p, err := s.deps.People.FindActiveByID(ctx, s.userID, id)
		if err != nil {
			return err
		}
		if p == nil {
			return errors.New("人物卡不存在或已忘掉/合并")
		}
		personName = p.Name
		if strings.TrimSpace(a.Summary) == "" {
			n, err := s.deps.Facts.CountActive(ctx, s.userID, id)
			if err != nil {
				return err
			}
			if n > 0 || strings.TrimSpace(p.Relation) != "" {
				return errors.New("摘要为空仅在无 active 事实且无关系时允许；请写摘要或先删除/替换事实")
			}
		}
		_, err = s.deps.People.UpdateFields(ctx, s.userID, id, map[string]any{
			"summary": a.Summary, "last_mentioned_at": time.Now(), "updated_at": time.Now(),
		})
		return err
	})
	if err != nil {
		return personErr(err.Error())
	}
	s.summaryWritten[id] = true
	s.markAction("summary_updated", id, personName)
	return personSuccess(map[string]any{"action": "summary_updated", "person_id": id, "name": personName})
}

func (s *personLoopState) toolMergePerson(ctx context.Context, args json.RawMessage) *tool.Result {
	var a struct {
		KeepID  string `json:"keep_id"`
		MergeID string `json:"merge_id"`
	}
	if err := decodePersonArgs(args, &a); err != nil {
		return personErr(err.Error())
	}
	keepID := strings.TrimPrefix(strings.TrimSpace(a.KeepID), "p:")
	mergeID := strings.TrimPrefix(strings.TrimSpace(a.MergeID), "p:")
	if keepID == "" || mergeID == "" {
		return personErr("keep_id 和 merge_id 必填")
	}
	if keepID == mergeID {
		return personErr("keep_id 与 merge_id 不能相同")
	}
	var keepName string
	var moved, conflicts int
	err := s.withLock(ctx, func() error {
		return s.deps.People.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var keep, merge model.Person
			if err := tx.Where("user_id = ? AND id = ? AND status = ?", s.userID, keepID, model.PersonStatusActive).First(&keep).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return errors.New("保留卡不存在或非 active")
				}
				return err
			}
			if err := tx.Where("user_id = ? AND id = ? AND status = ?", s.userID, mergeID, model.PersonStatusActive).First(&merge).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return errors.New("被合并卡不存在或非 active")
				}
				return err
			}
			keepName = keep.Name
			keepAliases, kerr := service.DecodePersonAliases(keep.Aliases)
			if kerr != nil {
				return fmt.Errorf("解析保留卡别名失败: %w", kerr)
			}
			mergeAliases, merr := service.DecodePersonAliases(merge.Aliases)
			if merr != nil {
				return fmt.Errorf("解析被合并卡别名失败: %w", merr)
			}
			if service.IsPersonIdentityASRVariant(service.PersonIdentitySignals([]string{keep.Name}, []string{merge.Name})) {
				return errors.New("两卡主名疑似同音/错字变体，保留卡主名可能为错字；请先核对并在保留卡 update_person 改正主名（或交换 keep_id/merge_id 指向正确主名卡）后再合并")
			}
			m, c, err := s.deps.Facts.MoveFactsToKeepTx(tx, s.userID, keepID, mergeID)
			if err != nil {
				return err
			}
			moved, conflicts = m, c
			if conflicts > 0 {
				logging.S().Infof("[person_loop] merge facts dedupe: %d moved, %d conflicts marked removed", moved, conflicts)
			}
			// aliases 取并集；与其它卡冲突/相对保留卡为 ASR 变体的别名丢弃（保留昵称）；冲突别名保留原名并在摘要说明。
			all, err := s.deps.People.ListAllActive(ctx, s.userID)
			if err != nil {
				return err
			}
			var others []model.Person
			for i := range all {
				if all[i].ID != keepID && all[i].ID != mergeID {
					others = append(others, all[i])
				}
			}
			keepTokens := service.PersonIdentityTokens(keep.Name, keepAliases)
			keepNameTokens := service.PersonIdentityTokens(keep.Name, nil)
			union := append([]string{}, keepAliases...)
			union = append(union, merge.Name)
			union = append(union, mergeAliases...)
			var finalAliases []string
			seenAliases := map[string]bool{}
			droppedASR := 0
			for idx, al := range union {
				al = strings.TrimSpace(al)
				nrmAl := service.NormalizePersonText(al)
				if al == "" || nrmAl == service.NormalizePersonText(keep.Name) || seenAliases[nrmAl] {
					continue
				}
				if service.ValidatePersonAlias(al) != nil {
					continue
				}
				targetTokens := keepTokens
				if idx < len(keepAliases) {
					// keep 既有别名只相对 keep 主名过滤；merge 侧名字/别名相对 keep 完整 tokens 过滤。
					targetTokens = keepNameTokens
				}
				if service.IsPersonIdentityASRVariant(service.PersonIdentitySignals([]string{al}, targetTokens)) {
					droppedASR++
					continue
				}
				aliasConflicts, aerr := personAliasConflictWithOthers(others, keepID, "", []string{al})
				if aerr != nil {
					return aerr
				}
				if len(aliasConflicts) > 0 {
					logging.S().Warn("[person_loop] merge drops conflicting alias", zap.String("person_id", keepID))
					continue
				}
				if len(finalAliases) >= service.PersonMaxAliases {
					continue
				}
				seenAliases[nrmAl] = true
				finalAliases = append(finalAliases, al)
			}
			if droppedASR > 0 {
				logging.L().Info("[person_loop] merge drops ASR variant aliases", zap.String("person_id", keepID), zap.Int("dropped", droppedASR))
			}
			finalAliases, err = service.ValidatePersonAliases(finalAliases)
			if err != nil {
				return err
			}
			aliasesJSON, err := service.EncodePersonAliases(finalAliases)
			if err != nil {
				return err
			}
			relation := keep.Relation
			if strings.TrimSpace(relation) == "" {
				relation = merge.Relation
			}
			summary := keep.Summary
			if strings.TrimSpace(summary) == "" {
				summary = merge.Summary
			}
			last := keep.LastMentionedAt
			if merge.LastMentionedAt != nil && (last == nil || merge.LastMentionedAt.After(*last)) {
				last = merge.LastMentionedAt
			}
			now := time.Now()
			if last == nil {
				last = &now
			}
			if err := s.deps.People.TxUpdateFields(tx, s.userID, keepID, map[string]any{
				"aliases": aliasesJSON, "relation": relation, "is_core": keep.IsCore || merge.IsCore,
				"summary": summary, "last_mentioned_at": *last,
			}); err != nil {
				return err
			}
			if err := s.deps.People.TxUpdateFields(tx, s.userID, mergeID, map[string]any{
				"status": model.PersonStatusMerged, "merged_into": keepID, "is_core": false,
			}); err != nil {
				return err
			}
			return nil
		})
	})
	if err != nil {
		return personErr(err.Error() + "；仅证据明确时才能合并，证据不足请不合并/更新")
	}
	s.noteChange(keepID, fmt.Sprintf("合并卡 %s（搬运 facts %d，去重移除 %d）", mergeID, moved, conflicts))
	s.markAction("merged", keepID, keepName)
	return personSuccess(map[string]any{"action": "merged", "person_id": keepID, "name": keepName})
}

func (s *personLoopState) toolForgetPerson(ctx context.Context, args json.RawMessage) *tool.Result {
	var a struct {
		PersonID string `json:"person_id"`
	}
	if err := decodePersonArgs(args, &a); err != nil {
		return personErr(err.Error())
	}
	id := strings.TrimPrefix(strings.TrimSpace(a.PersonID), "p:")
	if id == "" {
		return personErr("person_id 不能为空（只能取自 <candidates>）")
	}
	var personName string
	err := s.withLock(ctx, func() error {
		return s.deps.People.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var p model.Person
			if err := tx.Where("user_id = ? AND id = ? AND status = ?", s.userID, id, model.PersonStatusActive).First(&p).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return errors.New("人物卡不存在或非 active")
				}
				return err
			}
			personName = p.Name
			if err := tx.Model(&model.PersonFact{}).
				Where("user_id = ? AND person_id = ? AND status = ?", s.userID, id, model.PersonFactStatusActive).
				Updates(map[string]any{"status": model.PersonFactStatusRemoved, "updated_at": time.Now()}).Error; err != nil {
				return err
			}
			now := time.Now()
			return tx.Model(&model.Person{}).Where("user_id = ? AND id = ?", s.userID, id).Updates(map[string]any{
				"aliases": "[]", "circle": "", "relation": "", "summary": "", "is_core": false,
				"status": model.PersonStatusForgotten, "merged_into": nil,
				"last_mentioned_at": now, "updated_at": now,
			}).Error
		})
	})
	if err != nil {
		return personErr(err.Error())
	}
	s.markAction("forgotten", id, personName)
	s.summaryWritten[id] = true
	return personSuccess(map[string]any{"action": "forgotten", "person_id": id, "name": personName})
}
