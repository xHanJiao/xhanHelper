// person-build — 人物实体统一构建工具（Phase A profile 种子 + Phase B enrich 补全 + Phase C 摘要 + Phase D 写库/回滚）。
//
// 用法:
//
//	APP_ENV=prod go run ./cmd/person-build                       # 默认 compare dry-run
//	APP_ENV=prod go run ./cmd/person-build --mode profile-only   # dry-run 基线
//	APP_ENV=prod go run ./cmd/person-build --mode enrich         # dry-run 补全
//	APP_ENV=prod go run ./cmd/person-build --mode enrich --write # 写补全版（默认发布路径）
//	APP_ENV=prod go run ./cmd/person-build --list-runs
//	APP_ENV=prod go run ./cmd/person-build --rollback <run-id>
//	APP_ENV=prod go run ./cmd/person-build --rollback-batch <batch-id>
//	APP_ENV=prod go run ./cmd/person-build --accept-from <report.json> --accept 名字1,名字2 [--write]
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.uber.org/zap"
	"xhan-helper/internal/agent"
	"xhan-helper/internal/app"
	"xhan-helper/internal/config"
	"xhan-helper/internal/idgen"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/llmcost"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/service"
)

const defaultBudgetTokens = 1_000_000

var errBudgetExhausted = agent.ErrBudgetExhausted

// budgetLLM — 覆盖整次调用全部 LLM 调用（ChatSync）的 token 预算硬帽。
type budgetLLM struct {
	inner llm.LLMClient
	limit int64
	used  int64
}

func (b *budgetLLM) ChatSync(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
	if b.used >= b.limit {
		return llm.Message{}, errBudgetExhausted
	}
	msg, err := b.inner.ChatSync(ctx, req)
	if err != nil {
		return msg, err
	}
	tokens := int64(0)
	if msg.Usage != nil && msg.Usage.TotalTokens > 0 {
		tokens = int64(msg.Usage.TotalTokens)
	} else {
		promptRunes := len([]rune(req.SystemPrompt))
		for _, m := range req.Messages {
			promptRunes += len([]rune(m.Content))
		}
		tokens = int64(promptRunes/4 + len([]rune(msg.Content))/4)
	}
	b.used += tokens
	return msg, nil
}
func (b *budgetLLM) Chat(ctx context.Context, req *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
	if b.used >= b.limit {
		return nil, errBudgetExhausted
	}
	return b.inner.Chat(ctx, req)
}
func (b *budgetLLM) ChatWithRawJSON(ctx context.Context, requestBody json.RawMessage) (llm.Message, error) {
	return b.inner.ChatWithRawJSON(ctx, requestBody)
}
func (b *budgetLLM) BuildSystemPrompt(base string, tools []llm.ToolDefinition) string {
	return b.inner.BuildSystemPrompt(base, tools)
}
func (b *budgetLLM) ModelName() string { return b.inner.ModelName() }

type buildReport struct {
	Action        string                     `json:"action"`
	Mode          string                     `json:"mode,omitempty"`
	Write         bool                       `json:"write"`
	BatchID       string                     `json:"batch_id,omitempty"`
	BudgetTokens  int64                      `json:"budget_tokens"`
	TokensUsed    int64                      `json:"tokens_used"`
	Users         []userBuildReport          `json:"users,omitempty"`
	Discover      []discoverUserReport       `json:"discover,omitempty"`
	Accept        []acceptUserReport         `json:"accept,omitempty"`
	Runs          []runSummary               `json:"runs,omitempty"`
	Rollback      *agent.RollbackResult      `json:"rollback,omitempty"`
	RollbackBatch *agent.RollbackBatchResult `json:"rollback_batch,omitempty"`
	Error         string                     `json:"error,omitempty"`
}

type userBuildReport struct {
	UserID               string                   `json:"user_id"`
	SourceImportantFacts int                      `json:"source_important_relations_facts"`
	SourceFamilyFacts    int                      `json:"source_family_structure_facts"`
	Seeds                int                      `json:"seeds"`
	CoverageMissing      []service.BuildSeedIssue `json:"coverage_missing,omitempty"`
	Unresolved           []service.BuildSeedIssue `json:"unresolved,omitempty"`
	SeedsReport          []seedBuildReport        `json:"seed_reports,omitempty"`
	NeedsReview          []agent.BuildNeedsItem   `json:"needs_review,omitempty"`
	RunID                string                   `json:"run_id,omitempty"`
	Created              int                      `json:"created"`
	Updated              int                      `json:"updated"`
	Skipped              []agent.BuildNeedsItem   `json:"skipped,omitempty"`
	SkippedLocked        bool                     `json:"skipped_locked,omitempty"`
	Compare              []compareBuildItem       `json:"compare,omitempty"`
	Error                string                   `json:"error,omitempty"`
	BudgetExhausted      bool                     `json:"budget_exhausted,omitempty"`
}

type compareBuildItem struct {
	Name               string `json:"name"`
	ProfileOnlySummary int    `json:"profile_only_summary_runes"`
	EnrichSummary      int    `json:"enrich_summary_runes"`
	ProfileOnlyFacts   int    `json:"profile_only_facts"`
	EnrichFacts        int    `json:"enrich_facts"`
	ProfileOnlyAliases int    `json:"profile_only_aliases"`
	EnrichAliases      int    `json:"enrich_aliases"`
	SummaryChanged     bool   `json:"summary_changed"`
}

type seedBuildReport struct {
	Name             string                 `json:"name"`
	IsCore           bool                   `json:"is_core"`
	SourceFactIDs    []string               `json:"source_fact_ids,omitempty"`
	PrescanHits      int                    `json:"prescan_hits"`
	Tier             string                 `json:"tier,omitempty"`
	Rounds           int                    `json:"rounds,omitempty"`
	AcceptedFacts    int                    `json:"accepted_facts,omitempty"`
	AcceptedAliases  int                    `json:"accepted_aliases,omitempty"`
	NeedsReview      []agent.BuildNeedsItem `json:"needs_review,omitempty"`
	HitLimit         bool                   `json:"hit_limit,omitempty"`
	SummaryRunes     int                    `json:"summary_runes,omitempty"`
	TokensSpent      int64                  `json:"tokens_spent,omitempty"`
	Action           string                 `json:"action,omitempty"`
	NeedsReviewCoach string                 `json:"needs_review_reason,omitempty"`
}

type runSummary struct {
	RunID        string `json:"run_id"`
	BatchID      string `json:"batch_id"`
	UserID       string `json:"user_id"`
	Mode         string `json:"mode"`
	Status       string `json:"status"`
	CreatedAt    string `json:"created_at"`
	RolledBackAt string `json:"rolled_back_at,omitempty"`
}

type cliFlags struct {
	mode          string
	modeSet       bool
	write         bool
	userFlag      string
	budget        int64
	budgetSet     bool
	listRuns      bool
	rollback      string
	rollbackBatch string
	discover      bool
	acceptFrom    string
	acceptNames   string
}

// validateCLIFlags 参数互斥矩阵（纯函数，单测覆盖）；返回生效 modeVal。
func validateCLIFlags(f cliFlags) (string, error) {
	if f.listRuns && (f.rollback != "" || f.rollbackBatch != "" || f.mode != "" || f.write || f.userFlag != "" || f.budgetSet || f.discover) {
		return "", errors.New("--list-runs 不能与 --mode/--write/--budget-tokens/--user/--rollback*/--discover 同用")
	}
	if f.rollback != "" && f.rollbackBatch != "" {
		return "", errors.New("--rollback 与 --rollback-batch 互斥")
	}
	if f.rollback != "" || f.rollbackBatch != "" {
		if f.mode != "" || f.write || f.userFlag != "" || f.budgetSet || f.discover {
			return "", errors.New("--rollback/--rollback-batch 不能与 --mode/--write/--budget-tokens/--user/--discover 同用")
		}
	}
	if f.discover {
		if f.write {
			return "", errors.New("--discover 是只读报告模式，不能与 --write 同用")
		}
		if f.modeSet {
			return "", errors.New("--discover 不能与 --mode 同用")
		}
	}
	acceptMode := f.acceptFrom != "" || strings.TrimSpace(f.acceptNames) != ""
	if acceptMode {
		if strings.TrimSpace(f.acceptFrom) == "" || strings.TrimSpace(f.acceptNames) == "" {
			return "", errors.New("--accept-from 与 --accept 必须同时提供")
		}
		if f.discover || f.modeSet || f.listRuns || f.rollback != "" || f.rollbackBatch != "" {
			return "", errors.New("--accept-from/--accept 不能与 --mode/--discover/--rollback*/--list-runs 同用")
		}
	}
	if f.budget <= 0 {
		return "", fmt.Errorf("--budget-tokens 必须 > 0（当前 %d）", f.budget)
	}
	if acceptMode {
		return "discover-accept", nil
	}
	modeVal := f.mode
	if modeVal == "" {
		modeVal = "compare"
	}
	switch modeVal {
	case "compare", "profile-only", "enrich":
	default:
		return "", fmt.Errorf("--mode 非法：%q（可选 profile-only|enrich|compare）", f.mode)
	}
	if f.write && modeVal != "profile-only" && modeVal != "enrich" {
		return "", fmt.Errorf("--write 必须显式指定 --mode profile-only 或 --mode enrich（当前 %q）", modeVal)
	}
	return modeVal, nil
}

func main() {
	os.Exit(run())
}

func run() int {
	if err := logging.Init(); err != nil {
		fmt.Fprintln(os.Stderr, "init logging:", err)
		return 1
	}
	var (
		mode          = flag.String("mode", "", "profile-only | enrich | compare (默认 compare dry-run)")
		write         = flag.Bool("write", false, "真正写入（需显式 --mode profile-only|enrich，或与 --accept-from/--accept 同用；prod 需 CONFIRM_PROD=yes）")
		userFlag      = flag.String("user", "", "只处理指定 user_id")
		budgetFlag    = flag.Int64("budget-tokens", defaultBudgetTokens, "--budget-tokens 默认 1,000,000（>0，覆盖 A/B/C 全部 LLM 调用）")
		reportPath    = flag.String("report", "", "写 JSON 报告路径（0600；个人数据不得入仓库）")
		listRuns      = flag.Bool("list-runs", false, "列出 person_build_runs")
		rollback      = flag.String("rollback", "", "回滚指定 run-id")
		rollbackBatch = flag.String("rollback-batch", "", "回滚指定 batch-id")
		discover      = flag.Bool("discover", false, "v2 人物发现报告（只读只报告，不写库；不能与 --mode/--write/--rollback* 同用）")
		acceptFrom    = flag.String("accept-from", "", "从 --discover 报告 JSON 读取候选（与 --accept 同用）")
		acceptNames   = flag.String("accept", "", "要接受的 strong 候选主名，逗号分隔（与 --accept-from 同用；默认 dry-run，--write 才写）")
	)
	flag.Parse()
	budgetSet, modeSet := false, false
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "budget-tokens":
			budgetSet = true
		case "mode":
			modeSet = true
		}
	})
	fail := func(format string, args ...any) int {
		fmt.Fprintf(os.Stderr, format+"\n", args...)
		return 1
	}
	modeVal, verr := validateCLIFlags(cliFlags{
		mode: *mode, modeSet: modeSet, write: *write, userFlag: *userFlag,
		budget: *budgetFlag, budgetSet: budgetSet, listRuns: *listRuns,
		rollback: *rollback, rollbackBatch: *rollbackBatch, discover: *discover,
		acceptFrom: *acceptFrom, acceptNames: *acceptNames,
	})
	if verr != nil {
		return fail("%s", verr.Error())
	}

	cfg, err := config.Load()
	if err != nil {
		logging.L().Fatal("load config", zap.Error(err))
	}
	if err := idgen.Init(cfg.Snowflake.NodeID); err != nil {
		logging.L().Fatal("init idgen", zap.Error(err))
	}
	ctx := context.Background()
	db := app.InitDB(cfg)
	repos := app.InitRepos(cfg, db)

	report := &buildReport{Mode: modeVal, Write: *write, BudgetTokens: *budgetFlag}
	if *discover {
		report.Mode = ""
		report.Action = "discover"
	}
	writeReport := func() bool {
		if strings.TrimSpace(*reportPath) == "" {
			return true
		}
		if err := writeJSONReport(*reportPath, report); err != nil {
			logging.L().Error("write report failed", zap.Error(err))
			fmt.Fprintf(os.Stderr, "write report failed: %v\n", err)
			return false
		}
		fmt.Printf("report: %s\n", *reportPath)
		return true
	}

	// 只读模式：--list-runs / --rollback* 不需要 LLM
	if *listRuns {
		runs, lerr := repos.PersonBuildRun.ListRecent(ctx, 200)
		if lerr != nil {
			report.Error = lerr.Error()
			writeReport()
			return fail("list runs: %v", lerr)
		}
		report.Action = "list-runs"
		for _, r := range runs {
			report.Runs = append(report.Runs, runSummary{RunID: r.ID, BatchID: r.BatchID, UserID: r.UserID, Mode: r.Mode,
				Status: r.Status, CreatedAt: r.CreatedAt.UTC().Format("2006-01-02T15:04:05Z"), RolledBackAt: timePtrText(r.RolledBackAt)})
			fmt.Printf("%s\tbatch=%s\tuser=%s\tmode=%s\tstatus=%s\tcreated=%s\n",
				r.ID, r.BatchID, r.UserID, r.Mode, r.Status, r.CreatedAt.UTC().Format("2006-01-02T15:04:05Z"))
		}
		if !writeReport() {
			return 1
		}
		return 0
	}

	// CLI 初始化 LLM/embedder（不启 server/cron/worker）
	llmClients := app.InitLLM(cfg, llm.NewClient, llm.NewStrongClient, llmcost.NewDBRecorder(repos.LlmCost))
	budgetClient := &budgetLLM{inner: llmClients.BgFlash, limit: *budgetFlag}
	embedder := llm.NewEmbedder(cfg.Embedding.APIKey, cfg.Embedding.BaseURL, cfg.Embedding.Model)
	builder := agent.NewPersonBuilder(&agent.PersonBuilderDeps{
		FlashLLM:      budgetClient,
		People:        repos.Person,
		Facts:         repos.PersonFact,
		Topics:        repos.PersonTopic,
		Profile:       repos.UserProfileFact,
		Memories:      repos.Mem,
		Events:        repos.Event,
		Messages:      repos.Message,
		Conversations: repos.Conversation,
		Runs:          repos.PersonBuildRun,
		Embedder:      embedder,
	}, cfg.Person)

	if *acceptFrom != "" || strings.TrimSpace(*acceptNames) != "" {
		report.Action = "accept"
		report.Mode = "discover-accept"
		exitCode := runAccept(ctx, builder, cfg, budgetClient, *userFlag, *acceptFrom, *acceptNames, *write, report)
		report.TokensUsed = budgetClient.used
		if !writeReport() {
			return 1
		}
		return exitCode
	}

	if *rollback != "" || *rollbackBatch != "" {
		config.GuardProdWrite(cfg.DB.Database)
		if *rollback != "" {
			report.Action = "rollback"
			rr, rerr := builder.RollbackRun(ctx, *rollback)
			report.Rollback = rr
			if rr != nil {
				if rr.Already {
					fmt.Printf("run %s 已回滚（无操作）\n", *rollback)
				} else if len(rr.Conflicts) > 0 {
					fmt.Println("回滚冲突（未自动修，见 docs/design/people-entity/design.md §8.5）：")
					for _, c := range rr.Conflicts {
						fmt.Printf("  - [%s] %s/%s expected=%s current=%s %s\n", c.Kind, c.Table, c.RowID, c.Expected, c.Current, c.Detail)
					}
				} else {
					fmt.Printf("回滚完成 run=%s deleted_people=%d deleted_facts=%d restored_people=%d restored_facts=%d restored_profile=%d deleted_topics=%d\n",
						rr.RunID, rr.DeletedPeople, rr.DeletedFacts, rr.RestoredPeople, rr.RestoredFacts, rr.RestoredProfile, rr.DeletedTopics)
				}
			}
			if rerr != nil {
				report.Error = rerr.Error()
				writeReport()
				return 1
			}
			if !writeReport() {
				return 1
			}
			return 0
		}
		report.Action = "rollback-batch"
		br, berr := builder.RollbackBatch(ctx, *rollbackBatch)
		report.RollbackBatch = br
		if br != nil {
			for _, c := range br.Conflicts {
				fmt.Printf("  - 冲突 [%s] %s/%s %s\n", c.Kind, c.Table, c.RowID, c.Detail)
			}
			for _, e := range br.Errors {
				fmt.Printf("  - 错误 %s\n", e)
			}
			fmt.Printf("batch=%s runs=%d conflicts=%d errors=%d\n", br.BatchID, len(br.Results), len(br.Conflicts), len(br.Errors))
		}
		if berr != nil {
			report.Error = berr.Error()
			writeReport()
			return 1
		}
		if !writeReport() {
			return 1
		}
		return 0
	}

	if *discover {
		exitCode := runDiscover(ctx, builder, repos, budgetClient, *userFlag, report)
		report.TokensUsed = budgetClient.used
		if !writeReport() {
			return 1
		}
		return exitCode
	}

	// 构建前自检：is_ephemeral 列存在且与 extra 一致（不一致直接报错退出，不静默按非无痕放行）。
	mismatched, aerr := service.CountEphemeralInconsistent(ctx, db)
	if aerr != nil {
		report.Error = "is_ephemeral 列缺失/查询失败（请先执行迁移与 cmd/conversation-ephemeral-backfill）: " + aerr.Error()
		writeReport()
		return fail("%s", report.Error)
	}
	if mismatched > 0 {
		report.Error = fmt.Sprintf("conversations.is_ephemeral 与 extra 不一致 %d 行，请先执行 cmd/conversation-ephemeral-backfill 再跑 person-build", mismatched)
		writeReport()
		return fail("%s", report.Error)
	}
	if *write {
		config.GuardProdWrite(cfg.DB.Database)
	}

	// 选择用户：--user 显式；否则遍历至少有一条重要关系/家庭结构源 fact 的用户。
	users, uerr := repos.User.ListAll(ctx)
	if uerr != nil {
		report.Error = uerr.Error()
		writeReport()
		return fail("list users: %v", uerr)
	}
	var userIDs []string
	if *userFlag != "" {
		found := false
		for _, u := range users {
			if u.ID == *userFlag {
				found = true
				break
			}
		}
		if !found {
			return fail("user %q 不存在", *userFlag)
		}
		userIDs = []string{*userFlag}
	} else {
		for _, u := range users {
			rows, rerr := builder.BuildSourceRows(ctx, u.ID)
			if rerr != nil {
				logging.L().Warn("list source rows failed", zap.String("user", u.ID), zap.Error(rerr))
				continue
			}
			if len(rows) > 0 {
				userIDs = append(userIDs, u.ID)
			}
		}
	}

	report.Action = modeVal
	batchID := idgen.Next()
	report.BatchID = batchID
	exitCode := 0
	budgetExhausted := false
	backupDir := agent.ProfileBackupDir(cfg)

	for _, userID := range userIDs {
		ur := userBuildReport{UserID: userID}
		rows, rerr := builder.BuildSourceRows(ctx, userID)
		if rerr != nil {
			ur.Error = rerr.Error()
			report.Users = append(report.Users, ur)
			exitCode = 1
			continue
		}
		for _, r := range rows {
			if r.Field == "重要关系" {
				ur.SourceImportantFacts++
			} else if r.Field == "家庭结构" {
				ur.SourceFamilyFacts++
			}
		}
		seeds, _, issues, eerr := builder.ExtractSeeds(ctx, userID)
		if eerr != nil {
			if errors.Is(eerr, errBudgetExhausted) {
				ur.BudgetExhausted = true
				ur.Error = "token 预算耗尽，硬中止（该用户零写库）"
				report.Users = append(report.Users, ur)
				budgetExhausted = true
				break
			}
			ur.Error = eerr.Error()
			report.Users = append(report.Users, ur)
			exitCode = 1
			continue
		}
		for _, is := range issues {
			if is.Kind == "coverage_missing" {
				ur.CoverageMissing = append(ur.CoverageMissing, is)
			} else {
				ur.Unresolved = append(ur.Unresolved, is)
			}
		}
		ur.Seeds = len(seeds)
		if len(issues) > 0 {
			// 任一 coverage_missing/unresolved：dry-run 高亮、--write 对该用户整轮中止不写。
			ur.Error = fmt.Sprintf("Phase A 覆盖校验阻断：coverage_missing=%d unresolved=%d（%s 工作；修正数据/词表后重跑）",
				len(ur.CoverageMissing), len(ur.Unresolved), writeLabel(*write))
			report.Users = append(report.Users, ur)
			exitCode = 1
			continue
		}
		if len(seeds) == 0 {
			report.Users = append(report.Users, ur)
			continue
		}
		// seeds 按预扫描命中数从少到多排序（轻卡先跑，不被重卡饿死）。
		type seedTier struct {
			seed service.BuildSeed
			hits int
			tier string
		}
		ordered := make([]seedTier, 0, len(seeds))
		for _, sd := range seeds {
			hits, tier, perr := builder.PreScan(ctx, userID, sd)
			if perr != nil {
				ur.Error = perr.Error()
				break
			}
			ordered = append(ordered, seedTier{seed: sd, hits: hits, tier: tier})
		}
		if ur.Error != "" {
			report.Users = append(report.Users, ur)
			exitCode = 1
			continue
		}
		// 稳定排序：命中数升序，同命中按名称。
		for i := 1; i < len(ordered); i++ {
			for j := i; j > 0; j-- {
				if ordered[j].hits < ordered[j-1].hits || (ordered[j].hits == ordered[j-1].hits && ordered[j].seed.Name < ordered[j-1].seed.Name) {
					ordered[j], ordered[j-1] = ordered[j-1], ordered[j]
				} else {
					break
				}
			}
		}
		enrichMap := map[string]*agent.BuildEnrichResult{}
		seedReports := make([]seedBuildReport, 0, len(ordered))
		runEnrich := modeVal != "profile-only"
		for _, st := range ordered {
			sr := seedBuildReport{Name: st.seed.Name, IsCore: st.seed.IsCore, SourceFactIDs: st.seed.SourceFactIDs,
				PrescanHits: st.hits, Tier: st.tier}
			if runEnrich {
				before := budgetClient.used
				er, enErr := builder.Enrich(ctx, userID, st.seed, st.tier, st.hits)
				sr.TokensSpent = budgetClient.used - before
				if enErr != nil {
					if errors.Is(enErr, errBudgetExhausted) || strings.Contains(enErr.Error(), errBudgetExhausted.Error()) {
						ur.BudgetExhausted = true
						budgetExhausted = true
						ur.Error = "token 预算耗尽，硬中止（该用户零写库）"
					} else {
						ur.Error = enErr.Error()
					}
					seedReports = append(seedReports, sr)
					break
				}
				enrichMap[service.NormalizePersonText(st.seed.Name)] = er
				sr.Rounds = er.Rounds
				sr.AcceptedFacts = len(er.AcceptedFacts)
				sr.AcceptedAliases = len(er.AcceptedAliases)
				sr.NeedsReview = er.NeedsReview
				sr.HitLimit = er.HitLimit
			}
			seedReports = append(seedReports, sr)
		}
		ur.SeedsReport = seedReports
		if budgetExhausted {
			report.Users = append(report.Users, ur)
			break
		}
		if ur.Error != "" {
			report.Users = append(report.Users, ur)
			exitCode = 1
			continue
		}
		planMode := "enrich"
		if modeVal == "profile-only" {
			planMode = "profile-only"
		}
		plans, planNeeds, perr := builder.PlanUser(ctx, userID, planMode, seeds, rows, enrichMap)
		if perr != nil {
			if errors.Is(perr, errBudgetExhausted) {
				ur.BudgetExhausted = true
				report.Users = append(report.Users, ur)
				budgetExhausted = true
				break
			}
			ur.Error = perr.Error()
			report.Users = append(report.Users, ur)
			exitCode = 1
			continue
		}
		ur.NeedsReview = append(ur.NeedsReview, planNeeds...)
		if modeVal == "compare" {
			basePlans, _, berr2 := builder.PlanUser(ctx, userID, "profile-only", seeds, rows, nil)
			if berr2 != nil {
				if errors.Is(berr2, errBudgetExhausted) {
					ur.BudgetExhausted = true
					ur.Error = "token 预算耗尽，硬中止（该用户零写库）"
					report.Users = append(report.Users, ur)
					budgetExhausted = true
					break
				}
				ur.Error = "profile-only 基线规划失败: " + berr2.Error()
				report.Users = append(report.Users, ur)
				exitCode = 1
				continue
			}
			baseByName := make(map[string]agent.PersonBuildPlan, len(basePlans))
			for _, bp := range basePlans {
				baseByName[service.NormalizePersonText(bp.Seed.Name)] = bp
			}
			for _, pl := range plans {
				bp, ok := baseByName[service.NormalizePersonText(pl.Seed.Name)]
				if !ok {
					continue
				}
				ur.Compare = append(ur.Compare, compareBuildItem{
					Name: pl.Seed.Name, ProfileOnlySummary: len([]rune(bp.Summary)), EnrichSummary: len([]rune(pl.Summary)),
					ProfileOnlyFacts: len(bp.Facts), EnrichFacts: len(pl.Facts),
					ProfileOnlyAliases: len(bp.Aliases), EnrichAliases: len(pl.Aliases),
					SummaryChanged: bp.Summary != pl.Summary,
				})
			}
		}
		// 把计划状态回填到 seedReports（摘要长度/动作）。
		planByName := map[string]agent.PersonBuildPlan{}
		for _, pl := range plans {
			planByName[service.NormalizePersonText(pl.Seed.Name)] = pl
		}
		for i := range ur.SeedsReport {
			if pl, ok := planByName[service.NormalizePersonText(ur.SeedsReport[i].Name)]; ok {
				ur.SeedsReport[i].SummaryRunes = len([]rune(pl.Summary))
				if pl.Noop {
					ur.SeedsReport[i].Action = "noop"
				} else if pl.SkipReason != "" {
					ur.SeedsReport[i].Action = "skip"
					ur.SeedsReport[i].NeedsReviewCoach = pl.SkipReason
				} else if pl.Create {
					ur.SeedsReport[i].Action = "create"
				} else {
					ur.SeedsReport[i].Action = "update"
				}
			}
		}
		if *write {
			wr, werr := builder.WriteUser(ctx, agent.PersonBuildWriteOptions{
				UserID: userID, BatchID: batchID, Mode: planMode, Seeds: seeds, SourceRows: rows, Plans: plans, BackupDir: backupDir,
			})
			if werr != nil {
				if errors.Is(werr, service.ErrPersonLockBusy) {
					ur.SkippedLocked = true
					ur.Error = "skipped_locked: 用户人物写入锁被占用（另一写入持有），未写库，可重试"
					fmt.Printf("user=%s skipped_locked\n", userID)
				} else {
					ur.Error = werr.Error()
				}
				report.Users = append(report.Users, ur)
				exitCode = 1
				continue
			}
			ur.RunID = wr.RunID
			ur.Created = wr.Created
			ur.Updated = wr.Updated
			ur.Skipped = wr.Skipped
			fmt.Printf("user=%s run=%s created=%d updated=%d skipped=%d\n", userID, wr.RunID, wr.Created, wr.Updated, len(wr.Skipped))
		} else {
			// dry-run 输出摘要差异/needs_review（不写库）
			fmt.Printf("user=%s mode=%s seeds=%d\n", userID, modeVal, len(seeds))
			for _, sr := range ur.SeedsReport {
				fmt.Printf("  - seed=%s tier=%s hits=%d round=%d accepted=%d alias=%d action=%s summary_runes=%d hit_limit=%v\n",
					sr.Name, sr.Tier, sr.PrescanHits, sr.Rounds, sr.AcceptedFacts, sr.AcceptedAliases, sr.Action, sr.SummaryRunes, sr.HitLimit)
			}
			for _, nr := range ur.NeedsReview {
				fmt.Printf("  needs_review [%s] %s: %s\n", nr.Kind, nr.Text, nr.Reason)
			}
			for _, c := range ur.Compare {
				fmt.Printf("  compare seed=%s profile_only(summary=%d facts=%d alias=%d) enrich(summary=%d facts=%d alias=%d) summary_changed=%v\n",
					c.Name, c.ProfileOnlySummary, c.ProfileOnlyFacts, c.ProfileOnlyAliases, c.EnrichSummary, c.EnrichFacts, c.EnrichAliases, c.SummaryChanged)
			}
		}
		report.Users = append(report.Users, ur)
	}
	report.TokensUsed = budgetClient.used
	if budgetExhausted {
		exitCode = 1
	}
	if !writeReport() {
		exitCode = 1
	}
	return exitCode
}

func writeLabel(w bool) string {
	if w {
		return "--write 中止"
	}
	return "dry-run"
}

func timePtrText(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02T15:04:05Z")
}

func writeJSONReport(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	// 0600 临时文件写入后原子替换：覆盖宽权限旧文件时也不会在写入窗口暴露个人数据。
	tmp, err := os.CreateTemp(filepath.Dir(path), ".person-build-report-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() {
		if rerr := os.Remove(tmpPath); rerr != nil && !os.IsNotExist(rerr) {
			logging.L().Warn("remove report temp file failed", zap.Error(rerr))
		}
	}()
	if _, err := tmp.Write(b); err != nil {
		if cerr := tmp.Close(); cerr != nil {
			logging.L().Warn("close report temp file failed", zap.Error(cerr))
		}
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}
