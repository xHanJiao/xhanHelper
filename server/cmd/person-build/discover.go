package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"go.uber.org/zap"

	"xhan-helper/internal/agent"
	"xhan-helper/internal/app"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
)

// discoverUserReport --discover 单用户报告（只读；候选/证据供人工看，不写库）。
type discoverUserReport struct {
	UserID              string                    `json:"user_id"`
	MemoriesScanned     int                       `json:"memories_scanned"`
	ExistingCards       int                       `json:"existing_cards"`
	ExistingSkipped     int                       `json:"existing_skipped"`
	SelfSkipped         int                       `json:"self_skipped"`
	Rejected            int                       `json:"rejected"`
	InvalidQuotes       int                       `json:"invalid_quotes"`
	Strong              int                       `json:"strong"`
	Conflict            int                       `json:"conflict"`
	Weak                int                       `json:"weak"`
	AdjudicationSkipped int                       `json:"adjudication_skipped,omitempty"`
	Candidates          []agent.DiscoverCandidate `json:"candidates,omitempty"`
	FoldedExisting      []agent.DiscoverFolded    `json:"folded_existing,omitempty"`
	FoldedCandidates    []agent.DiscoverFolded    `json:"folded_candidates,omitempty"`
	Error               string                    `json:"error,omitempty"`
	BudgetExhausted     bool                      `json:"budget_exhausted,omitempty"`
}

func runDiscover(ctx context.Context, builder *agent.PersonBuilder, repos *app.Repos, budget *budgetLLM, userFlag string, report *buildReport) int {
	users, err := repos.User.ListAll(ctx)
	if err != nil {
		logging.L().Error("discover list users failed", zap.Error(err))
		report.Error = err.Error()
		fmt.Fprintf(os.Stderr, "list users: %v\n", err)
		return 1
	}
	userIDs, countErrs, notFound := selectDiscoverUsers(users, userFlag, func(uid string) (int64, error) {
		_, total, merr := repos.Mem.ListByUserForDiscover(ctx, uid, 1, 0)
		if merr != nil {
			logging.L().Error("discover count memories failed", zap.String("user", uid), zap.Error(merr))
		}
		return total, merr
	})
	if notFound {
		report.Error = fmt.Sprintf("user %q 不存在", userFlag)
		fmt.Fprintf(os.Stderr, "user %q 不存在\n", userFlag)
		return 1
	}
	exitCode := 0
	if len(countErrs) > 0 {
		exitCode = 1
	}
	for _, userID := range userIDs {
		if msg, failed := countErrs[userID]; failed {
			report.Discover = append(report.Discover, discoverUserReport{UserID: userID, Error: msg})
			continue
		}
		var selfNames []string
		for _, u := range users {
			if u.ID == userID && strings.TrimSpace(u.Username) != "" {
				selfNames = append(selfNames, u.Username)
			}
		}
		res, derr := builder.Discover(ctx, userID, selfNames...)
		if derr != nil && !errors.Is(derr, agent.ErrBudgetExhausted) {
			logging.L().Error("discover failed", zap.String("user", userID), zap.Error(derr))
		}
		ur, failed, stop := discoverOutcome(userID, res, derr)
		report.Discover = append(report.Discover, ur)
		if failed {
			exitCode = 1
			if stop {
				break
			}
			continue
		}
		skippedPart := ""
		if ur.AdjudicationSkipped > 0 {
			skippedPart = fmt.Sprintf(" adjudication_skipped=%d", ur.AdjudicationSkipped)
		}
		fmt.Printf("user=%s scanned=%d existing=%d skipped_existing=%d skipped_self=%d candidates=%d strong=%d conflict=%d weak=%d rejected=%d invalid_quotes=%d%s\n",
			userID, ur.MemoriesScanned, ur.ExistingCards, ur.ExistingSkipped, ur.SelfSkipped, len(ur.Candidates), ur.Strong, ur.Conflict, ur.Weak, ur.Rejected, ur.InvalidQuotes, skippedPart)
		for _, c := range ur.Candidates {
			aliasStr := ""
			if len(c.Aliases) > 0 {
				aliasStr = " aliases=" + strings.Join(c.Aliases, "/")
			}
			conflictStr := ""
			if len(c.Conflicts) > 0 {
				conflictStr = " conflicts=" + strings.Join(c.Conflicts, "/")
			}
			coreStr := ""
			if c.IsCore {
				coreStr = " core=true"
			}
			fmt.Printf("  [%s] %s%s%s relation=%s rows=%d convs=%d days=%d%s\n",
				c.Class, c.Name, aliasStr, coreStr, c.Relation, c.MentionRows, c.DistinctConv, c.DistinctDays, conflictStr)
			for _, ev := range c.Evidence {
				fmt.Printf("    - %s [%s] %s\n", ev.Date, ev.Topic, ev.Quote)
			}
		}
		for _, f := range ur.FoldedExisting {
			fmt.Printf("  [folded-existing] %s -> %s (%s signals=%s, rows=%d) %s\n", f.From, f.To, f.Rule, strings.Join(f.Signals, ","), f.MentionRows, f.Reason)
		}
		for _, f := range ur.FoldedCandidates {
			fmt.Printf("  [folded-candidate] %s -> %s (%s signals=%s, rows=%d) %s\n", f.From, f.To, f.Rule, strings.Join(f.Signals, ","), f.MentionRows, f.Reason)
		}
	}
	return exitCode
}

// selectDiscoverUsers 纯函数：--user 显式校验；否则筛至少 1 条非无痕记忆的用户（计数失败记入 countErrs 并按原用户顺序保留）。
func selectDiscoverUsers(users []model.User, userFlag string, countFn func(string) (int64, error)) (userIDs []string, countErrs map[string]string, userNotFound bool) {
	countErrs = map[string]string{}
	if userFlag != "" {
		for _, u := range users {
			if u.ID == userFlag {
				return []string{userFlag}, countErrs, false
			}
		}
		return nil, countErrs, true
	}
	for _, u := range users {
		total, err := countFn(u.ID)
		if err != nil {
			countErrs[u.ID] = err.Error()
			userIDs = append(userIDs, u.ID)
			continue
		}
		if total > 0 {
			userIDs = append(userIDs, u.ID)
		}
	}
	return userIDs, countErrs, false
}

// discoverOutcome 纯函数：把 Discover 结果/错误组装成单用户报告；failed=是否错误，stop=是否预算耗尽需中止整轮。
func discoverOutcome(userID string, res *agent.DiscoverResult, err error) (ur discoverUserReport, failed, stop bool) {
	ur.UserID = userID
	if err != nil {
		if errors.Is(err, agent.ErrBudgetExhausted) {
			ur.BudgetExhausted = true
			ur.Error = "token 预算耗尽，硬中止（只报告零写库）"
			return ur, true, true
		}
		ur.Error = err.Error()
		return ur, true, false
	}
	if res == nil {
		return ur, true, false
	}
	ur.MemoriesScanned = res.MemoriesScanned
	ur.ExistingCards = res.ExistingCards
	ur.ExistingSkipped = res.ExistingSkipped
	ur.SelfSkipped = res.SelfSkipped
	ur.Rejected = res.Rejected
	ur.InvalidQuotes = res.InvalidQuotes
	ur.Strong = res.StrongCount
	ur.Conflict = res.ConflictCount
	ur.Weak = res.WeakCount
	ur.AdjudicationSkipped = res.AdjudicationSkipped
	ur.Candidates = res.Candidates
	ur.FoldedExisting = res.FoldedExisting
	ur.FoldedCandidates = res.FoldedCandidates
	return ur, false, false
}
