package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"xhan-helper/internal/idgen"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// PersonBuildPlan — 单个 seed 的落库计划（LLM 摘要与匹配在锁外算好，锁内重解析校验）。
type PersonBuildPlan struct {
	Seed       service.BuildSeed    `json:"seed"`
	Create     bool                 `json:"create"`
	TargetID   string               `json:"target_id,omitempty"`
	BeforeHash string               `json:"before_hash,omitempty"`
	Name       string               `json:"name"`
	Aliases    []string             `json:"aliases,omitempty"`
	Relation   string               `json:"relation,omitempty"`
	Circle     string               `json:"circle,omitempty"`
	IsCore     bool                 `json:"is_core"`
	Summary    string               `json:"summary,omitempty"`
	Facts      []BuildCandidateFact `json:"facts,omitempty"`
	SkipReason string               `json:"skip_reason,omitempty"`
	Noop       bool                 `json:"noop,omitempty"`
}

func buildCandidateFactToModel(f BuildCandidateFact) model.PersonFact {
	return model.PersonFact{
		Quote: f.Quote, QuoteHash: service.PersonQuoteHash(f.Quote), Topic: f.Topic,
		SaidAt: f.SaidAt, SourceType: f.SourceType, SourceID: f.SourceID,
		SourceConvID: f.SourceConvID, EventID: f.EventID, MemoryID: f.MemoryID, Status: model.PersonFactStatusActive,
	}
}

func buildCandidateFactsFromRows(rows []model.UserProfileFact, seed service.BuildSeed) []BuildCandidateFact {
	idSet := make(map[string]bool, len(seed.SourceFactIDs))
	for _, id := range seed.SourceFactIDs {
		idSet[id] = true
	}
	var out []BuildCandidateFact
	seen := map[string]bool{}
	for _, r := range rows {
		if !idSet[r.ID] {
			continue
		}
		q := strings.TrimSpace(r.Value)
		if q == "" {
			continue
		}
		if utf8.RuneCountInString(q) > service.PersonQuoteMaxRunes {
			q = string([]rune(q)[:service.PersonQuoteMaxRunes])
		}
		h := service.PersonQuoteHash(q)
		if seen[h] {
			continue
		}
		seen[h] = true
		out = append(out, BuildCandidateFact{Quote: q, Topic: "", SourceType: model.PersonSourceProfile, SourceID: r.ID, SaidAt: r.CreatedAt})
	}
	return out
}

func matchExistingCardsWithSnapshot(all []model.Person, seed service.BuildSeed, extraAliases []string) []model.Person {
	tokens := map[string]bool{}
	for _, t := range append(append([]string{seed.Name}, seed.Aliases...), extraAliases...) {
		if n := service.NormalizePersonText(t); n != "" {
			tokens[n] = true
		}
	}
	var out []model.Person
	for i := range all {
		matched := false
		for tok := range tokens {
			if service.PersonHasNameOrAlias(&all[i], tok) {
				matched = true
				break
			}
		}
		if matched {
			out = append(out, all[i])
		}
	}
	return out
}

// PlanUser Phase C（锁外）：匹配现有卡、生成摘要、组装每 seed 的落库计划（零写库）。
func (b *PersonBuilder) PlanUser(ctx context.Context, userID, mode string, seeds []service.BuildSeed, rows []model.UserProfileFact, enrich map[string]*BuildEnrichResult) ([]PersonBuildPlan, []BuildNeedsItem, error) {
	if len(seeds) == 0 {
		return []PersonBuildPlan{}, nil, nil
	}
	active, err := b.deps.People.ListAllActive(ctx, userID)
	if err != nil {
		return nil, nil, fmt.Errorf("match existing cards: %w", err)
	}
	return b.planUserWithActive(ctx, userID, mode, seeds, rows, enrich, active)
}

// planUserWithActive 使用预加载 active 快照规划，避免逐 seed 重复查库（N+1）。
func (b *PersonBuilder) planUserWithActive(ctx context.Context, userID, mode string, seeds []service.BuildSeed, rows []model.UserProfileFact, enrich map[string]*BuildEnrichResult, active []model.Person) ([]PersonBuildPlan, []BuildNeedsItem, error) {
	plans := make([]PersonBuildPlan, 0, len(seeds))
	var needs []BuildNeedsItem
	for _, seed := range seeds {
		plan := PersonBuildPlan{Seed: seed, Name: seed.Name, Relation: seed.Relation, Circle: seed.Circle, IsCore: seed.IsCore}
		var extraFacts []BuildCandidateFact
		var extraAliases []string
		if mode == "enrich" || mode == "discover" {
			if er := enrich[service.NormalizePersonText(seed.Name)]; er != nil {
				extraFacts = er.AcceptedFacts
				for _, a := range er.AcceptedAliases {
					extraAliases = append(extraAliases, a.Alias)
				}
				needs = append(needs, er.NeedsReview...)
			}
		}
		allFacts := buildCandidateFactsFromRows(rows, seed)
		// 去重（按 source_type/source_id/quote_hash）
		seenKey := map[string]bool{}
		for _, f := range allFacts {
			seenKey[f.SourceType+":"+f.SourceID+":"+service.PersonQuoteHash(f.Quote)] = true
		}
		for _, f := range extraFacts {
			k := f.SourceType + ":" + f.SourceID + ":" + service.PersonQuoteHash(f.Quote)
			if seenKey[k] {
				continue
			}
			seenKey[k] = true
			allFacts = append(allFacts, f)
		}
		aliases := append([]string{}, seed.Aliases...)
		aliases = append(aliases, extraAliases...)
		matches := matchExistingCardsWithSnapshot(active, seed, extraAliases)
		if len(matches) > 1 {
			reason := fmt.Sprintf("种子别名命中多张卡（%d），跳过该人写入", len(matches))
			plan.SkipReason = reason
			plan.Facts = allFacts
			needs = append(needs, BuildNeedsItem{Kind: "person", Text: seed.Name, Reason: reason})
			plans = append(plans, plan)
			continue
		}
		if len(matches) == 1 {
			existing := matches[0]
			if mode == "discover" {
				// accept 模式只建新卡，命中已有卡直接跳过（不更新、不调用摘要 LLM）。
				reason := fmt.Sprintf("已存在同名/别名人物卡「%s」，不自动更新", existing.Name)
				plan.SkipReason = reason
				needs = append(needs, BuildNeedsItem{Kind: "person", Text: seed.Name, Reason: reason})
				plans = append(plans, plan)
				continue
			}
			plan.Create = false
			plan.TargetID = existing.ID
			beforeHash, herr := service.CanonicalRowHash("people", existing)
			if herr != nil {
				return nil, nil, fmt.Errorf("hash existing person: %w", herr)
			}
			plan.BeforeHash = beforeHash
			plan.Name = existing.Name
			plan.Relation = existing.Relation
			plan.Circle = existing.Circle
			plan.IsCore = existing.IsCore || seed.IsCore
			existingAliases, derr := service.DecodePersonAliases(existing.Aliases)
			if derr != nil {
				return nil, nil, fmt.Errorf("decode existing person aliases: %w", derr)
			}
			mergedAliases := append([]string{}, existingAliases...)
			mergedAliases = append(mergedAliases, aliases...)
			validAliases, verr := service.ValidatePersonAliases(mergedAliases)
			if verr != nil {
				return nil, nil, fmt.Errorf("merge person aliases: %w", verr)
			}
			plan.Aliases = validAliases
			existingFacts, ferr := b.deps.Facts.ListActiveRecent(ctx, userID, existing.ID, b.cfg.SummaryInputFacts)
			if ferr != nil {
				return nil, nil, fmt.Errorf("load existing facts: %w", ferr)
			}
			aliasChanged := len(plan.Aliases) != len(existingAliases)
			coreChanged := plan.IsCore != existing.IsCore
			if len(allFacts) == 0 && !aliasChanged && !coreChanged {
				plan.Noop = true
				plan.SkipReason = "本轮无新增 accepted fact/alias 且字段无变化，不重写已有 summary"
				plans = append(plans, plan)
				continue
			}
			summaryFacts := make([]model.PersonFact, 0, len(existingFacts)+len(allFacts))
			summaryFacts = append(summaryFacts, existingFacts...)
			for _, f := range allFacts {
				summaryFacts = append(summaryFacts, buildCandidateFactToModel(f))
			}
			notes := []string{"build 更新（新增事实/别名/核心关系）"}
			summary, serr := b.Summarize(ctx, userID, BuildSummaryRequest{
				Name: existing.Name, Aliases: plan.Aliases, Circle: plan.Circle, Relation: existing.Relation,
				IsCore: plan.IsCore, CurrentSummary: existing.Summary, Facts: summaryFacts, ChangedNotes: notes,
			})
			if serr != nil {
				if errors.Is(serr, ErrBudgetExhausted) {
					return nil, nil, serr
				}
				reason := "摘要生成失败/空/超限，跳过该人: " + serr.Error()
				plan.SkipReason = reason
				needs = append(needs, BuildNeedsItem{Kind: "person", Text: seed.Name, Reason: reason})
				plans = append(plans, plan)
				continue
			}
			plan.Summary = summary
			plan.Facts = allFacts
			plans = append(plans, plan)
			continue
		}
		// 新建卡
		plan.Create = true
		validAliases, aerr := service.ValidatePersonAliases(aliases)
		if aerr != nil {
			reason := "别名非法，跳过该人: " + aerr.Error()
			plan.SkipReason = reason
			needs = append(needs, BuildNeedsItem{Kind: "person", Text: seed.Name, Reason: reason})
			plans = append(plans, plan)
			continue
		}
		plan.Aliases = validAliases
		summaryFacts := make([]model.PersonFact, 0, len(allFacts))
		for _, f := range allFacts {
			summaryFacts = append(summaryFacts, buildCandidateFactToModel(f))
		}
		var summary string
		if len(summaryFacts) == 0 && strings.TrimSpace(seed.Relation) == "" {
			summary = "" // 只有名字无关系无事实的新卡不生成摘要
		} else {
			s, serr := b.Summarize(ctx, userID, BuildSummaryRequest{
				Name: seed.Name, Aliases: plan.Aliases, Circle: seed.Circle, Relation: seed.Relation,
				IsCore: seed.IsCore, CurrentSummary: "", Facts: summaryFacts, ChangedNotes: []string{"person-build " + mode + " 新建人物卡"},
			})
			if serr != nil {
				if errors.Is(serr, ErrBudgetExhausted) {
					return nil, nil, serr
				}
				reason := "摘要生成失败/空/超限，跳过该人: " + serr.Error()
				plan.SkipReason = reason
				needs = append(needs, BuildNeedsItem{Kind: "person", Text: seed.Name, Reason: reason})
				plans = append(plans, plan)
				continue
			}
			summary = s
		}
		plan.Summary = summary
		plan.Facts = allFacts
		plans = append(plans, plan)
	}
	return plans, needs, nil
}

// PersonBuildWriteOptions — WriteUser 入参。
type PersonBuildWriteOptions struct {
	UserID     string
	BatchID    string
	Mode       string
	Seeds      []service.BuildSeed
	SourceRows []model.UserProfileFact
	Plans      []PersonBuildPlan
	BackupDir  string
}

// PersonBuildWriteResult — 单用户写入结果。
type PersonBuildWriteResult struct {
	RunID   string
	BatchID string
	Created int
	Updated int
	Skipped []BuildNeedsItem
	Noop    int
}

type buildBeforeSnapshot struct {
	People       []model.Person          `json:"people"`
	Facts        []model.PersonFact      `json:"facts"`
	Topics       []model.PersonTopic     `json:"topics"`
	ProfileFacts []model.UserProfileFact `json:"profile_facts"`
}

func loadBuildBackupSnapshot(ctx context.Context, db *gorm.DB, userID string) (*buildBeforeSnapshot, error) {
	snap := &buildBeforeSnapshot{}
	if err := db.WithContext(ctx).Where("user_id = ?", userID).Find(&snap.People).Error; err != nil {
		return nil, err
	}
	if err := db.WithContext(ctx).Where("user_id = ?", userID).Find(&snap.Facts).Error; err != nil {
		return nil, err
	}
	if err := db.WithContext(ctx).Where("user_id = ?", userID).Find(&snap.Topics).Error; err != nil {
		return nil, err
	}
	if err := db.WithContext(ctx).Where("user_id = ?", userID).Find(&snap.ProfileFacts).Error; err != nil {
		return nil, err
	}
	return snap, nil
}

func writeBuildBackupFile(dir, runID string, snap *buildBeforeSnapshot) (string, error) {
	if strings.TrimSpace(dir) == "" {
		dir = "data"
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create backup dir: %w", err)
	}
	path := filepath.Join(dir, fmt.Sprintf("person-build-%s.json", runID))
	b, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		return "", fmt.Errorf("write backup file: %w", err)
	}
	return path, nil
}

// WriteUser Phase D：单用户写入（用户锁 + 锁内重解析 + 备份文件 + 单事务 + manifest + run 行原子提交）。
func (b *PersonBuilder) WriteUser(ctx context.Context, opts PersonBuildWriteOptions) (*PersonBuildWriteResult, error) {
	db := b.deps.People.DB()
	runID := idgen.Next()
	res := &PersonBuildWriteResult{RunID: runID, BatchID: opts.BatchID}

	// 0) 锁外预计算 fact topic 归并（embedding 网络调用不占用户锁；需新建的 pending topic 留事务内落库）。
	pendingTopics := map[string]*model.PersonTopic{}
	for pi := range opts.Plans {
		for fi := range opts.Plans[pi].Facts {
			f := &opts.Plans[pi].Facts[fi]
			name, pending := b.ResolveBuildTopic(ctx, opts.UserID, f.Topic)
			f.Topic = name
			if pending != nil {
				if _, exists := pendingTopics[name]; !exists {
					pendingTopics[name] = pending
				}
			}
		}
	}
	err := service.WithPersonUserLock(ctx, db, opts.UserID, func() error {
		// 1) 备份受影响表快照（写文件失败整用户中止）。
		bakSnap, berr := loadBuildBackupSnapshot(ctx, db, opts.UserID)
		if berr != nil {
			return fmt.Errorf("load backup snapshot: %w", berr)
		}
		if _, werr := writeBuildBackupFile(opts.BackupDir, runID, bakSnap); werr != nil {
			return werr
		}
		// 2) 单用户单事务。
		var manifest service.PersonBuildManifest
		manifest.AfterHashes = map[string]string{}
		skippedRows := map[string]bool{}
		return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			// 先插 run 占位行（同事务失败整体回滚）。
			run := &model.PersonBuildRun{ID: runID, BatchID: opts.BatchID, UserID: opts.UserID, Mode: opts.Mode,
				Status: model.PersonBuildStatusApplied, ManifestJSON: "{}"}
			if err := b.deps.Runs.CreateTx(tx, run); err != nil {
				return fmt.Errorf("insert run: %w", err)
			}
			// 事务内加载 active 卡用于锁内重解析。
			var active []model.Person
			if err := tx.Where("user_id = ? AND status = ?", opts.UserID, model.PersonStatusActive).Find(&active).Error; err != nil {
				return err
			}
			activeByID := make(map[string]*model.Person, len(active))
			for i := range active {
				activeByID[active[i].ID] = &active[i]
			}
			markSkippedRows := func(plan PersonBuildPlan) {
				for _, id := range plan.Seed.SourceFactIDs {
					skippedRows[id] = true
				}
			}
			resolvedTopics := map[string]string{}
			for _, plan := range opts.Plans {
				if plan.SkipReason != "" {
					if !plan.Noop {
						res.Skipped = append(res.Skipped, BuildNeedsItem{Kind: "person", Text: plan.Seed.Name, Reason: plan.SkipReason})
						markSkippedRows(plan)
					} else {
						res.Noop++
					}
					continue
				}
				// 锁内重解析 seed → active 卡匹配（与计划不一致 → 标 needs_review 跳过该人）。
				tokens := map[string]bool{}
				for _, t := range append([]string{plan.Seed.Name}, plan.Seed.Aliases...) {
					if n := service.NormalizePersonText(t); n != "" {
						tokens[n] = true
					}
				}
				var matches []string
				for i := range active {
					for tok := range tokens {
						if service.PersonHasNameOrAlias(&active[i], tok) {
							matches = append(matches, active[i].ID)
							break
						}
					}
				}
				if plan.Create && len(matches) > 0 {
					res.Skipped = append(res.Skipped, BuildNeedsItem{Kind: "person", Text: plan.Seed.Name, Reason: "锁内重解析：目标卡已存在（在线新建/并发写入），跳过不写旧计划"})
					markSkippedRows(plan)
					continue
				}
				if !plan.Create {
					target := activeByID[plan.TargetID]
					if target == nil || len(matches) != 1 || matches[0] != plan.TargetID {
						res.Skipped = append(res.Skipped, BuildNeedsItem{Kind: "person", Text: plan.Seed.Name, Reason: "锁内重解析：目标卡状态/匹配已变化，跳过不写旧计划"})
						markSkippedRows(plan)
						continue
					}
					// 事务内重读当前行与锁外规划快照比对 canonical hash：不一致不覆盖在线修改。
					curHash, herr := service.CanonicalRowHash("people", *target)
					if herr != nil {
						return herr
					}
					if plan.BeforeHash == "" || curHash != plan.BeforeHash {
						res.Skipped = append(res.Skipped, BuildNeedsItem{Kind: "person", Text: plan.Seed.Name, Reason: "锁内重解析：目标卡内容已变化（与规划快照不一致），跳过不写旧计划"})
						markSkippedRows(plan)
						continue
					}
				}
				// 别名全局冲突（不含目标自身）：跳过该人。
				if len(plan.Aliases) > 0 {
					conflict := false
					for i := range active {
						if active[i].ID == plan.TargetID {
							continue
						}
						for _, al := range plan.Aliases {
							if service.PersonHasNameOrAlias(&active[i], service.NormalizePersonText(al)) {
								conflict = true
								break
							}
						}
						if conflict {
							break
						}
					}
					if conflict {
						res.Skipped = append(res.Skipped, BuildNeedsItem{Kind: "person", Text: plan.Seed.Name, Reason: "锁内重解析：别名与其他卡冲突，跳过该人"})
						markSkippedRows(plan)
						continue
					}
				}
				now := time.Now()
				if plan.Create {
					aliasesJSON, err := service.EncodePersonAliases(plan.Aliases)
					if err != nil {
						return err
					}
					p := model.Person{
						ID: idgen.Next(), UserID: opts.UserID, Name: plan.Seed.Name, Aliases: aliasesJSON,
						Circle: plan.Circle, Relation: plan.Relation, IsCore: plan.IsCore, Summary: plan.Summary,
						Status: model.PersonStatusActive, LastMentionedAt: &now, CreatedAt: now, UpdatedAt: now,
					}
					if err := tx.Create(&p).Error; err != nil {
						return fmt.Errorf("create person: %w", err)
					}
					manifest.CreatedPeople = append(manifest.CreatedPeople, p)
					activeByID[p.ID] = &p
					res.Created++
					if err := b.ensurePlanTopicsTx(tx, plan.Facts, pendingTopics, resolvedTopics, &manifest); err != nil {
						return err
					}
					if err := b.insertPlanFactsTx(tx, opts.UserID, p.ID, plan.Facts, &manifest); err != nil {
						return err
					}
				} else {
					target := activeByID[plan.TargetID]
					before := *target
					aliasesJSON, err := service.EncodePersonAliases(plan.Aliases)
					if err != nil {
						return err
					}
					if err := tx.Model(&model.Person{}).Where("user_id = ? AND id = ?", opts.UserID, target.ID).Updates(map[string]any{
						"aliases": aliasesJSON, "is_core": plan.IsCore, "summary": plan.Summary,
						"last_mentioned_at": now, "updated_at": now,
					}).Error; err != nil {
						return err
					}
					after := before
					after.Aliases = aliasesJSON
					after.IsCore = plan.IsCore
					after.Summary = plan.Summary
					after.LastMentionedAt = &now
					after.UpdatedAt = now
					manifest.UpdatedPeople = append(manifest.UpdatedPeople, service.PersonRowDiff{Before: before, After: after})
					res.Updated++
					if err := b.ensurePlanTopicsTx(tx, plan.Facts, pendingTopics, resolvedTopics, &manifest); err != nil {
						return err
					}
					if err := b.insertPlanFactsTx(tx, opts.UserID, target.ID, plan.Facts, &manifest); err != nil {
						return err
					}
				}
			}
			// 家庭结构具名行迁移：原行 outdated + （可选）新增无名 active 骨架；重要关系源行记 before 快照。
			for _, row := range opts.SourceRows {
				if row.Field == "重要关系" {
					var cur model.UserProfileFact
					if err := tx.Where("id = ? AND user_id = ?", row.ID, opts.UserID).First(&cur).Error; err == nil {
						manifest.SourceImportantRelations = append(manifest.SourceImportantRelations, cur)
					} else if !errors.Is(err, gorm.ErrRecordNotFound) {
						return fmt.Errorf("load important relation snapshot: %w", err)
					}
					continue
				}
				if row.Field != "家庭结构" || (row.Status != model.FactStatusActive && row.Status != model.FactStatusPending) {
					continue
				}
				// 关联 seed 计划被跳过时保留来源行（不因跳过写入而丢掉 active 画像信息）。
				if skippedRows[row.ID] {
					continue
				}
				named := strings.ContainsAny(row.Value, ":：") || strings.ContainsAny(row.Value, "()（）")
				if !named {
					for _, seed := range opts.Seeds {
						if seed.FieldOrigin != "家庭结构" {
							continue
						}
						for _, id := range seed.SourceFactIDs {
							if id == row.ID {
								named = true
								break
							}
						}
						if named {
							break
						}
					}
				}
				if !named {
					continue
				}
				var before model.UserProfileFact
				if err := tx.Where("id = ? AND user_id = ?", row.ID, opts.UserID).First(&before).Error; err != nil {
					if errors.Is(err, gorm.ErrRecordNotFound) {
						continue
					}
					return err
				}
				if before.Status == model.FactStatusOutdated {
					continue
				}
				now := time.Now()
				if err := tx.Model(&model.UserProfileFact{}).Where("id = ? AND user_id = ?", row.ID, opts.UserID).
					Updates(map[string]any{"status": model.FactStatusOutdated, "invalidated_at": &now}).Error; err != nil {
					return err
				}
				after := before
				after.Status = model.FactStatusOutdated
				after.InvalidatedAt = &now
				manifest.UpdatedProfileFacts = append(manifest.UpdatedProfileFacts, service.ProfileFactRowDiff{Before: before, After: after})
				// 混合条：剥掉已知人物名/别名后仍有信息 → 新写一条无名 active 骨架。
				unnamed := stripSeedNames(row.Value, opts.Seeds)
				if utf8.RuneCountInString(unnamed) >= 4 {
					r := []rune(unnamed)
					if len(r) > 40 {
						r = r[:40]
					}
					newRow := model.UserProfileFact{
						ID: idgen.Next(), UserID: opts.UserID, Field: "家庭结构", Value: string(r),
						Status: model.FactStatusActive, BatchID: runID, ObservedAt: &now, LastSeenAt: &now,
						EvidenceCount: 1, Source: model.FactSourceMigrated, CreatedAt: now,
					}
					if err := tx.Create(&newRow).Error; err != nil {
						return fmt.Errorf("create unnamed family fact: %w", err)
					}
					manifest.CreatedProfileFacts = append(manifest.CreatedProfileFacts, newRow)
				}
			}
			// 回读 after 行（吸掉驱动时间精度差异）并计算 canonical hashes。
			if err := b.finalizeManifestTx(tx, opts.UserID, &manifest); err != nil {
				return err
			}
			manifestJSON, err := json.Marshal(&manifest)
			if err != nil {
				return err
			}
			return tx.Model(&model.PersonBuildRun{}).Where("id = ?", runID).Update("manifest_json", string(manifestJSON)).Error
		})
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

// ensurePlanTopicsTx 在写事务内落库该计划事实需要的 pending topic，并回填最终 topic 名到 facts。
func (b *PersonBuilder) ensurePlanTopicsTx(tx *gorm.DB, facts []BuildCandidateFact, pending map[string]*model.PersonTopic, resolved map[string]string, manifest *service.PersonBuildManifest) error {
	for i := range facts {
		name := facts[i].Topic
		p, ok := pending[name]
		if !ok {
			continue
		}
		if final, seen := resolved[name]; seen {
			facts[i].Topic = final
			continue
		}
		final, created, err := b.deps.Topics.CreateResolvedTopicTx(tx, p)
		if err != nil {
			return fmt.Errorf("ensure plan topic: %w", err)
		}
		if created {
			manifest.CreatedPersonTopics = append(manifest.CreatedPersonTopics, *p)
		}
		resolved[name] = final
		facts[i].Topic = final
	}
	return nil
}

func seedContainsSeedText(seed *service.BuildSeed, text string) bool {
	for _, tok := range append([]string{seed.Name}, seed.Aliases...) {
		if tok != "" && strings.Contains(service.NormalizePersonText(text), service.NormalizePersonText(tok)) {
			return true
		}
	}
	return false
}

// stripSeedNames 去掉所有 seed 名/别名与括号别名，用于无名骨架重写（粗略但保守）。
func stripSeedNames(text string, seeds []service.BuildSeed) string {
	out := text
	for _, seed := range seeds {
		for _, tok := range append([]string{seed.Name}, seed.Aliases...) {
			if tok != "" {
				out = strings.ReplaceAll(out, tok, "")
			}
		}
	}
	for _, pair := range [][2]string{{"(", ")"}, {"（", "）"}} {
		for {
			start := strings.Index(out, pair[0])
			if start < 0 {
				break
			}
			end := strings.Index(out[start:], pair[1])
			if end < 0 {
				break
			}
			out = out[:start] + out[start+end+len(pair[1]):]
		}
	}
	out = strings.TrimSpace(strings.Trim(out, "，,、;；:： "))
	return out
}

func (b *PersonBuilder) insertPlanFactsTx(tx *gorm.DB, userID, personID string, facts []BuildCandidateFact, manifest *service.PersonBuildManifest) error {
	for _, f := range facts {
		if strings.TrimSpace(f.Quote) == "" {
			continue
		}
		saidAt := f.SaidAt
		if saidAt.IsZero() {
			saidAt = time.Now()
		}
		fact := &model.PersonFact{
			ID: idgen.Next(), UserID: userID, PersonID: personID,
			Quote: f.Quote, QuoteHash: service.PersonQuoteHash(f.Quote), Topic: f.Topic,
			SaidAt: saidAt, SourceType: f.SourceType, SourceID: f.SourceID, SourceConvID: f.SourceConvID,
			EventID: f.EventID, MemoryID: f.MemoryID, Status: model.PersonFactStatusActive,
		}
		ins, err := b.deps.Facts.CreateFactTx(tx, fact)
		if err != nil {
			return fmt.Errorf("insert person fact: %w", err)
		}
		if ins {
			manifest.CreatedFacts = append(manifest.CreatedFacts, *fact)
		}
	}
	return nil
}

// finalizeManifestTx 写入后回读 affected 行计算 after 快照与 canonical hashes。
func (b *PersonBuilder) finalizeManifestTx(tx *gorm.DB, userID string, m *service.PersonBuildManifest) error {
	if m.AfterHashes == nil {
		m.AfterHashes = map[string]string{}
	}
	for i := range m.CreatedPeople {
		var row model.Person
		if err := tx.Where("user_id = ? AND id = ?", userID, m.CreatedPeople[i].ID).First(&row).Error; err != nil {
			return err
		}
		m.CreatedPeople[i] = row
		h, err := service.CanonicalRowHash("people", row)
		if err != nil {
			return err
		}
		m.AfterHashes[service.HashKey("people", row.ID)] = h
	}
	for i := range m.UpdatedPeople {
		var row model.Person
		if err := tx.Where("user_id = ? AND id = ?", userID, m.UpdatedPeople[i].After.ID).First(&row).Error; err != nil {
			return err
		}
		m.UpdatedPeople[i].After = row
		h, err := service.CanonicalRowHash("people", row)
		if err != nil {
			return err
		}
		m.AfterHashes[service.HashKey("people", row.ID)] = h
	}
	for i := range m.CreatedFacts {
		var row model.PersonFact
		if err := tx.Where("user_id = ? AND id = ?", userID, m.CreatedFacts[i].ID).First(&row).Error; err != nil {
			return err
		}
		m.CreatedFacts[i] = row
		h, err := service.CanonicalRowHash("person_facts", row)
		if err != nil {
			return err
		}
		m.AfterHashes[service.HashKey("person_facts", row.ID)] = h
	}
	for i := range m.UpdatedFacts {
		var row model.PersonFact
		if err := tx.Where("user_id = ? AND id = ?", userID, m.UpdatedFacts[i].After.ID).First(&row).Error; err != nil {
			return err
		}
		m.UpdatedFacts[i].After = row
		h, err := service.CanonicalRowHash("person_facts", row)
		if err != nil {
			return err
		}
		m.AfterHashes[service.HashKey("person_facts", row.ID)] = h
	}
	for i := range m.CreatedPersonTopics {
		var row model.PersonTopic
		if err := tx.Where("user_id = ? AND id = ?", userID, m.CreatedPersonTopics[i].ID).First(&row).Error; err != nil {
			return err
		}
		m.CreatedPersonTopics[i] = row
		h, err := service.CanonicalRowHash("person_topics", row)
		if err != nil {
			return err
		}
		m.AfterHashes[service.HashKey("person_topics", row.ID)] = h
	}
	for i := range m.CreatedProfileFacts {
		var row model.UserProfileFact
		if err := tx.Where("user_id = ? AND id = ?", userID, m.CreatedProfileFacts[i].ID).First(&row).Error; err != nil {
			return err
		}
		m.CreatedProfileFacts[i] = row
		h, err := service.CanonicalRowHash("user_profile_facts", row)
		if err != nil {
			return err
		}
		m.AfterHashes[service.HashKey("user_profile_facts", row.ID)] = h
	}
	for i := range m.UpdatedProfileFacts {
		var row model.UserProfileFact
		if err := tx.Where("user_id = ? AND id = ?", userID, m.UpdatedProfileFacts[i].After.ID).First(&row).Error; err != nil {
			return err
		}
		m.UpdatedProfileFacts[i].After = row
		h, err := service.CanonicalRowHash("user_profile_facts", row)
		if err != nil {
			return err
		}
		m.AfterHashes[service.HashKey("user_profile_facts", row.ID)] = h
	}
	return nil
}

// ==================== Rollback ====================

// RollbackConflict — 回滚冲突项（只列清单不自动修）。
type RollbackConflict struct {
	Kind     string `json:"kind"`
	Table    string `json:"table"`
	RowID    string `json:"row_id"`
	Expected string `json:"expected_hash,omitempty"`
	Current  string `json:"current_hash,omitempty"`
	Detail   string `json:"detail,omitempty"`
}

// RollbackResult — 单 run 回滚结果。
type RollbackResult struct {
	RunID                                                                                      string
	Already                                                                                    bool
	Conflicts                                                                                  []RollbackConflict
	DeletedPeople, DeletedFacts, RestoredPeople, RestoredFacts, RestoredProfile, DeletedTopics int
}

// RollbackRun 逆操作恢复一个 run（锁 + 单事务 + 一致性冲突检查；冲突拒绝并返回清单）。
func (b *PersonBuilder) RollbackRun(ctx context.Context, runID string) (*RollbackResult, error) {
	db := b.deps.People.DB()
	run, err := b.deps.Runs.FindByID(ctx, runID)
	if err != nil {
		return nil, err
	}
	if run == nil {
		return nil, fmt.Errorf("run %s 不存在", runID)
	}
	res := &RollbackResult{RunID: runID}
	if run.Status == model.PersonBuildStatusRolledBack {
		res.Already = true
		return res, nil
	}
	var m service.PersonBuildManifest
	if err := json.Unmarshal([]byte(run.ManifestJSON), &m); err != nil {
		return nil, fmt.Errorf("parse manifest: %w", err)
	}
	err = service.WithPersonUserLock(ctx, db, run.UserID, func() error {
		var conflicts []RollbackConflict
		err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			conflicts = nil
			// 1) 一致性检查
			createdFactIDs := map[string]bool{}
			for _, f := range m.CreatedFacts {
				createdFactIDs[f.ID] = true
			}
			for _, cp := range m.CreatedPeople {
				var cur model.Person
				err := tx.Where("user_id = ? AND id = ?", run.UserID, cp.ID).First(&cur).Error
				if err != nil {
					if errors.Is(err, gorm.ErrRecordNotFound) {
						conflicts = append(conflicts, RollbackConflict{Kind: "missing", Table: "people", RowID: cp.ID, Detail: "created person 行缺失"})
						continue
					}
					return err
				}
				if cur.Status != model.PersonStatusActive || (cur.MergedInto != nil && *cur.MergedInto != "") {
					conflicts = append(conflicts, RollbackConflict{Kind: "state_changed", Table: "people", RowID: cp.ID, Detail: fmt.Sprintf("status=%s merged_into=%v", cur.Status, cur.MergedInto)})
					continue
				}
				curHash, herr := service.CanonicalRowHash("people", cur)
				if herr != nil {
					return herr
				}
				exp := m.AfterHashes[service.HashKey("people", cp.ID)]
				if curHash != exp {
					conflicts = append(conflicts, RollbackConflict{Kind: "hash_mismatch", Table: "people", RowID: cp.ID, Expected: exp, Current: curHash})
				}
				// manifest 之外的 fact 引用该 person
				var extraFacts []string
				q := tx.Model(&model.PersonFact{}).Where("user_id = ? AND person_id = ?", run.UserID, cp.ID)
				if len(createdFactIDs) > 0 {
					ids := make([]string, 0, len(createdFactIDs))
					for id := range createdFactIDs {
						ids = append(ids, id)
					}
					q = q.Where("id NOT IN ?", ids)
				}
				if err := q.Pluck("id", &extraFacts).Error; err != nil {
					return err
				}
				if len(extraFacts) > 0 {
					conflicts = append(conflicts, RollbackConflict{Kind: "extra_refs", Table: "person_facts", RowID: cp.ID, Detail: fmt.Sprintf("存在 manifest 之外的 %d 条 fact 引用该人物", len(extraFacts))})
				}
				var mergedRefs []string
				if err := tx.Model(&model.Person{}).Where("user_id = ? AND merged_into = ?", run.UserID, cp.ID).Pluck("id", &mergedRefs).Error; err != nil {
					return err
				}
				if len(mergedRefs) > 0 {
					conflicts = append(conflicts, RollbackConflict{Kind: "merged_refs", Table: "people", RowID: cp.ID, Detail: fmt.Sprintf("存在 %d 张卡的 merged_into 指向本次 created person", len(mergedRefs))})
				}
			}
			checkUpdated := func(table, id string) (model.Person, bool, error) {
				var cur model.Person
				err := tx.Where("user_id = ? AND id = ?", run.UserID, id).First(&cur).Error
				if errors.Is(err, gorm.ErrRecordNotFound) {
					conflicts = append(conflicts, RollbackConflict{Kind: "missing", Table: table, RowID: id, Detail: "目标行缺失"})
					return cur, false, nil
				}
				if err != nil {
					return cur, false, err
				}
				h, herr := service.CanonicalRowHash("people", cur)
				if herr != nil {
					return cur, false, herr
				}
				exp := m.AfterHashes[service.HashKey(table, id)]
				if h != exp {
					conflicts = append(conflicts, RollbackConflict{Kind: "hash_mismatch", Table: table, RowID: id, Expected: exp, Current: h})
					return cur, false, nil
				}
				return cur, true, nil
			}
			for _, up := range m.UpdatedPeople {
				if _, _, e := checkUpdated("people", up.After.ID); e != nil {
					return e
				}
			}
			// facts updated check
			for _, uf := range m.UpdatedFacts {
				var cur model.PersonFact
				e := tx.Where("user_id = ? AND id = ?", run.UserID, uf.After.ID).First(&cur).Error
				if errors.Is(e, gorm.ErrRecordNotFound) {
					conflicts = append(conflicts, RollbackConflict{Kind: "missing", Table: "person_facts", RowID: uf.After.ID})
					continue
				}
				if e != nil {
					return e
				}
				h, herr := service.CanonicalRowHash("person_facts", cur)
				if herr != nil {
					return herr
				}
				if exp := m.AfterHashes[service.HashKey("person_facts", uf.After.ID)]; h != exp {
					conflicts = append(conflicts, RollbackConflict{Kind: "hash_mismatch", Table: "person_facts", RowID: uf.After.ID, Expected: exp, Current: h})
				}
			}
			// created facts current check (存在且 hash == after)
			for _, cf := range m.CreatedFacts {
				var cur model.PersonFact
				e := tx.Where("user_id = ? AND id = ?", run.UserID, cf.ID).First(&cur).Error
				if errors.Is(e, gorm.ErrRecordNotFound) {
					conflicts = append(conflicts, RollbackConflict{Kind: "missing", Table: "person_facts", RowID: cf.ID})
					continue
				}
				if e != nil {
					return e
				}
				h, herr := service.CanonicalRowHash("person_facts", cur)
				if herr != nil {
					return herr
				}
				if exp := m.AfterHashes[service.HashKey("person_facts", cf.ID)]; h != exp {
					conflicts = append(conflicts, RollbackConflict{Kind: "hash_mismatch", Table: "person_facts", RowID: cf.ID, Expected: exp, Current: h})
				}
			}
			for _, cf := range m.CreatedProfileFacts {
				var cur model.UserProfileFact
				e := tx.Where("user_id = ? AND id = ?", run.UserID, cf.ID).First(&cur).Error
				if errors.Is(e, gorm.ErrRecordNotFound) {
					conflicts = append(conflicts, RollbackConflict{Kind: "missing", Table: "user_profile_facts", RowID: cf.ID})
					continue
				}
				if e != nil {
					return e
				}
				h, herr := service.CanonicalRowHash("user_profile_facts", cur)
				if herr != nil {
					return herr
				}
				if exp := m.AfterHashes[service.HashKey("user_profile_facts", cf.ID)]; h != exp {
					conflicts = append(conflicts, RollbackConflict{Kind: "hash_mismatch", Table: "user_profile_facts", RowID: cf.ID, Expected: exp, Current: h})
				}
			}
			for _, uf := range m.UpdatedProfileFacts {
				var cur model.UserProfileFact
				e := tx.Where("user_id = ? AND id = ?", run.UserID, uf.After.ID).First(&cur).Error
				if errors.Is(e, gorm.ErrRecordNotFound) {
					conflicts = append(conflicts, RollbackConflict{Kind: "missing", Table: "user_profile_facts", RowID: uf.After.ID})
					continue
				}
				if e != nil {
					return e
				}
				h, herr := service.CanonicalRowHash("user_profile_facts", cur)
				if herr != nil {
					return herr
				}
				if exp := m.AfterHashes[service.HashKey("user_profile_facts", uf.After.ID)]; h != exp {
					conflicts = append(conflicts, RollbackConflict{Kind: "hash_mismatch", Table: "user_profile_facts", RowID: uf.After.ID, Expected: exp, Current: h})
				}
			}
			if len(conflicts) > 0 {
				return errRollbackConflicts
			}
			// 2) 逆操作
			createdPersonIDs := make([]string, 0, len(m.CreatedPeople))
			for _, p := range m.CreatedPeople {
				createdPersonIDs = append(createdPersonIDs, p.ID)
			}
			createdFactIDsList := make([]string, 0, len(m.CreatedFacts))
			for _, f := range m.CreatedFacts {
				createdFactIDsList = append(createdFactIDsList, f.ID)
			}
			if len(createdFactIDsList) > 0 {
				r := tx.Where("user_id = ? AND id IN ?", run.UserID, createdFactIDsList).Delete(&model.PersonFact{})
				if r.Error != nil {
					return r.Error
				}
				res.DeletedFacts = int(r.RowsAffected)
			}
			if len(createdPersonIDs) > 0 {
				r := tx.Where("user_id = ? AND id IN ?", run.UserID, createdPersonIDs).Delete(&model.Person{})
				if r.Error != nil {
					return r.Error
				}
				res.DeletedPeople = int(r.RowsAffected)
			}
			// 恢复 updated people
			for _, up := range m.UpdatedPeople {
				before := up.Before
				if err := tx.Model(&model.Person{}).Where("user_id = ? AND id = ?", run.UserID, before.ID).Updates(map[string]any{
					"name": before.Name, "aliases": before.Aliases, "circle": before.Circle, "relation": before.Relation,
					"is_core": before.IsCore, "summary": before.Summary, "status": before.Status, "merged_into": before.MergedInto,
					"last_mentioned_at": before.LastMentionedAt, "created_at": before.CreatedAt, "updated_at": before.UpdatedAt,
				}).Error; err != nil {
					return err
				}
				res.RestoredPeople++
			}
			// 恢复 updated facts
			for _, uf := range m.UpdatedFacts {
				before := uf.Before
				if err := tx.Model(&model.PersonFact{}).Where("user_id = ? AND id = ?", run.UserID, before.ID).Updates(map[string]any{
					"person_id": before.PersonID, "quote": before.Quote, "quote_hash": before.QuoteHash, "topic": before.Topic,
					"said_at": before.SaidAt, "source_type": before.SourceType, "source_id": before.SourceID,
					"source_conv_id": before.SourceConvID, "event_id": before.EventID, "memory_id": before.MemoryID,
					"status": before.Status, "created_at": before.CreatedAt, "updated_at": before.UpdatedAt,
				}).Error; err != nil {
					return err
				}
				res.RestoredFacts++
			}
			// 恢复 updated profile facts / 删除 created profile facts
			for _, uf := range m.UpdatedProfileFacts {
				if err := restoreProfileFactTx(tx, uf.Before); err != nil {
					return err
				}
				res.RestoredProfile++
			}
			for _, cf := range m.CreatedProfileFacts {
				if err := tx.Where("id = ? AND user_id = ?", cf.ID, run.UserID).Delete(&model.UserProfileFact{}).Error; err != nil {
					return err
				}
			}
			// 恢复 重要关系 源行 before 状态（若已被启动迁移置 outdated 则恢复原状态）
			for _, src := range m.SourceImportantRelations {
				if err := restoreProfileFactTx(tx, src); err != nil {
					return err
				}
			}
			// 删除本次新建的非种子 topic：仅当无任何 person_facts.topic 仍引用该 topic 名
			for _, t := range m.CreatedPersonTopics {
				if t.IsSeed {
					continue
				}
				var refs int64
				if err := tx.Model(&model.PersonFact{}).Where("user_id = ? AND topic = ?", run.UserID, t.Name).Count(&refs).Error; err != nil {
					return err
				}
				if refs > 0 {
					continue
				}
				r := tx.Where("user_id = ? AND id = ?", run.UserID, t.ID).Delete(&model.PersonTopic{})
				if r.Error != nil {
					return r.Error
				}
				res.DeletedTopics += int(r.RowsAffected)
			}
			now := time.Now()
			return tx.Model(&model.PersonBuildRun{}).Where("id = ?", runID).
				Updates(map[string]any{"status": model.PersonBuildStatusRolledBack, "rolled_back_at": &now}).Error
		})
		if errors.Is(err, errRollbackConflicts) {
			res.Conflicts = conflicts
			return errRollbackConflicts
		}
		return err
	})
	return res, err
}

var errRollbackConflicts = errors.New("rollback conflicts")

func restoreProfileFactTx(tx *gorm.DB, row model.UserProfileFact) error {
	return tx.Model(&model.UserProfileFact{}).Where("id = ? AND user_id = ?", row.ID, row.UserID).Updates(map[string]any{
		"field": row.Field, "value": row.Value, "status": row.Status, "batch_id": row.BatchID,
		"observed_at": row.ObservedAt, "last_seen_at": row.LastSeenAt, "evidence_count": row.EvidenceCount,
		"source_msg_id": row.SourceMsgID, "source": row.Source, "invalidated_at": row.InvalidatedAt,
		"created_at": row.CreatedAt,
	}).Error
}

// RollbackBatchResult — 批量回滚结果。
type RollbackBatchResult struct {
	BatchID   string
	Results   []*RollbackResult
	Conflicts []RollbackConflict
	Errors    []string
}

// RollbackBatch 逐用户独立事务回滚一个 batch；冲突用户跳过列出，其余照滚。
func (b *PersonBuilder) RollbackBatch(ctx context.Context, batchID string) (*RollbackBatchResult, error) {
	runs, err := b.deps.Runs.ListByBatch(ctx, batchID)
	if err != nil {
		return nil, err
	}
	if len(runs) == 0 {
		return nil, fmt.Errorf("batch %s 不存在", batchID)
	}
	out := &RollbackBatchResult{BatchID: batchID}
	for _, r := range runs {
		rr, rerr := b.RollbackRun(ctx, r.ID)
		if rr != nil {
			out.Results = append(out.Results, rr)
			for _, c := range rr.Conflicts {
				c.Detail = fmt.Sprintf("run %s: %s", r.ID, c.Detail)
				out.Conflicts = append(out.Conflicts, c)
			}
		}
		if rerr != nil {
			if errors.Is(rerr, errRollbackConflicts) {
				continue
			}
			out.Errors = append(out.Errors, fmt.Sprintf("run %s: %v", r.ID, rerr))
		}
	}
	if len(out.Conflicts) > 0 || len(out.Errors) > 0 {
		return out, fmt.Errorf("rollback batch had conflicts/errors")
	}
	return out, nil
}

// ErrRollbackConflicts 导出给 cmd 判断（errors.Is）。
var ErrRollbackConflicts = errRollbackConflicts

// IsRollbackConflict 判断是否为回滚冲突。
func IsRollbackConflict(err error) bool { return errors.Is(err, errRollbackConflicts) }

// logBuildSummary 仅用于调试日志。
func logBuildSummary(action string, fields ...zap.Field) {
	logging.L().Info("[person_build] "+action, fields...)
}

// ensure sort used (deterministic report ordering helper)
func sortPlansByName(plans []PersonBuildPlan) {
	sort.SliceStable(plans, func(i, j int) bool { return plans[i].Seed.Name < plans[j].Seed.Name })
}
