package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"go.uber.org/zap"

	"xhan-helper/internal/agent"
	"xhan-helper/internal/config"
	"xhan-helper/internal/idgen"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/service"
)

// acceptUserReport --accept-from/--accept 单用户执行报告。
type acceptUserReport struct {
	UserID          string                  `json:"user_id"`
	Write           bool                    `json:"write"`
	RunID           string                  `json:"run_id,omitempty"`
	Candidates      []acceptCandidateReport `json:"candidates,omitempty"`
	Created         int                     `json:"created"`
	Updated         int                     `json:"updated,omitempty"`
	Skipped         int                     `json:"skipped"`
	Error           string                  `json:"error,omitempty"`
	BudgetExhausted bool                    `json:"budget_exhausted,omitempty"`
}

type acceptCandidateReport struct {
	Name          string   `json:"name"`
	Relation      string   `json:"relation,omitempty"`
	IsCore        bool     `json:"is_core,omitempty"`
	Aliases       []string `json:"aliases,omitempty"`
	Facts         int      `json:"facts,omitempty"`
	SummaryRunes  int      `json:"summary_runes,omitempty"`
	Action        string   `json:"action"`
	SkippedReason string   `json:"skipped_reason,omitempty"`
}

// readDiscoverReport 读取 --discover --report 产出的 JSON 报告。
func readDiscoverReport(path string) ([]discoverUserReport, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取 discover 报告：%w", err)
	}
	var doc struct {
		Discover []discoverUserReport `json:"discover"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, fmt.Errorf("解析 discover 报告：%w", err)
	}
	if len(doc.Discover) == 0 {
		return nil, errors.New("discover 报告没有 discover 结果")
	}
	return doc.Discover, nil
}

// selectAcceptCandidates 从报告里挑出 --accept 指定主名的 strong 候选（按请求顺序；未知/非 strong 直接报错）。
func selectAcceptCandidates(users []discoverUserReport, userFlag, namesFlag string) (string, []agent.DiscoverCandidate, error) {
	if len(users) == 0 {
		return "", nil, errors.New("discover 报告没有 discover 结果")
	}
	userFlag = strings.TrimSpace(userFlag)
	var user *discoverUserReport
	if userFlag != "" {
		for i := range users {
			if users[i].UserID == userFlag {
				user = &users[i]
				break
			}
		}
		if user == nil {
			return "", nil, fmt.Errorf("报告中没有用户 %q 的 discover 结果", userFlag)
		}
	} else {
		if len(users) > 1 {
			return "", nil, errors.New("报告包含多个用户，请用 --user 指定")
		}
		user = &users[0]
	}
	if strings.TrimSpace(user.UserID) == "" {
		return "", nil, errors.New("discover 结果的 user_id 为空")
	}
	if user.BudgetExhausted {
		return "", nil, errors.New("该用户 discover 报告预算中止，请重跑 discover")
	}
	if user.Error != "" {
		return "", nil, fmt.Errorf("该用户 discover 报告有错误：%s", user.Error)
	}

	rawNames := strings.FieldsFunc(namesFlag, func(r rune) bool {
		switch r {
		case ',', '，', '、', ';', '；', '\n', '\r', '\t', ' ':
			return true
		}
		return false
	})
	var requested []string
	seenReq := map[string]bool{}
	for _, n := range rawNames {
		n = strings.TrimSpace(n)
		nrm := service.NormalizePersonText(n)
		if nrm == "" || seenReq[nrm] {
			continue
		}
		seenReq[nrm] = true
		requested = append(requested, n)
	}
	if len(requested) == 0 {
		return "", nil, errors.New("--accept 不能为空")
	}

	byName := map[string][]int{}
	for i := range user.Candidates {
		nrm := service.NormalizePersonText(user.Candidates[i].Name)
		byName[nrm] = append(byName[nrm], i)
	}
	selected := make([]agent.DiscoverCandidate, 0, len(requested))
	for _, n := range requested {
		idxList := byName[service.NormalizePersonText(n)]
		if len(idxList) == 0 {
			return "", nil, fmt.Errorf("报告中没有候选「%s」", n)
		}
		if len(idxList) > 1 {
			return "", nil, fmt.Errorf("报告中候选「%s」不唯一，无法自动选择", n)
		}
		cand := user.Candidates[idxList[0]]
		if cand.Class != "strong" {
			return "", nil, fmt.Errorf("候选「%s」不是 strong（class=%s），--accept 只接受 strong", cand.Name, cand.Class)
		}
		selected = append(selected, cand)
	}
	return user.UserID, selected, nil
}

// acceptPersonBuilder 抽象 runAccept 需要的 builder 能力，便于测试写库失败/锁忙等分支。
type acceptPersonBuilder interface {
	PlanDiscoverAccept(ctx context.Context, userID string, candidates []agent.DiscoverCandidate) (*agent.DiscoverAcceptPlan, error)
	WriteUser(ctx context.Context, opts agent.PersonBuildWriteOptions) (*agent.PersonBuildWriteResult, error)
}

func runAccept(ctx context.Context, builder acceptPersonBuilder, cfg *config.Config, budget *budgetLLM, userFlag, acceptFrom, acceptNames string, write bool, report *buildReport) int {
	users, err := readDiscoverReport(acceptFrom)
	if err != nil {
		logging.L().Error("read discover report failed", zap.Error(err))
		report.Error = err.Error()
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	userID, selected, err := selectAcceptCandidates(users, userFlag, acceptNames)
	if err != nil {
		logging.L().Error("select accept candidates failed", zap.Error(err))
		report.Error = err.Error()
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	if write {
		config.GuardProdWrite(cfg.DB.Database)
	}

	planRes, perr := builder.PlanDiscoverAccept(ctx, userID, selected)
	if perr != nil {
		logging.L().Error("plan accept candidates failed", zap.String("user", userID), zap.Error(perr))
		ur := acceptUserReport{UserID: userID, Write: write}
		if errors.Is(perr, agent.ErrBudgetExhausted) {
			ur.BudgetExhausted = true
			ur.Error = "token 预算耗尽，硬中止（未写库）"
		} else {
			ur.Error = perr.Error()
		}
		report.Accept = append(report.Accept, ur)
		report.Error = ur.Error
		fmt.Fprintf(os.Stderr, "user=%s %s\n", userID, ur.Error)
		return 1
	}
	if len(planRes.Plans) != len(selected) {
		err := fmt.Errorf("accept 计划数与候选数不一致：%d != %d", len(planRes.Plans), len(selected))
		logging.L().Error("accept plan mismatch", zap.Error(err))
		report.Accept = append(report.Accept, acceptUserReport{UserID: userID, Write: write, Error: err.Error()})
		report.Error = err.Error()
		return 1
	}

	ur := acceptUserReport{UserID: userID, Write: write}
	skipped := 0
	hasWritable := false
	for _, pl := range planRes.Plans {
		aliases := pl.Aliases
		if aliases == nil {
			aliases = pl.Seed.Aliases
		}
		cr := acceptCandidateReport{
			Name: pl.Seed.Name, Relation: pl.Relation, IsCore: pl.IsCore, Aliases: aliases,
			Facts: len(pl.Facts), SummaryRunes: utf8.RuneCountInString(pl.Summary),
		}
		if pl.SkipReason != "" {
			cr.Action = "skipped"
			cr.SkippedReason = pl.SkipReason
			skipped++
		} else {
			cr.Action = "planned"
			if pl.Create {
				hasWritable = true
			}
		}
		ur.Candidates = append(ur.Candidates, cr)
	}

	if write && hasWritable {
		wr, werr := builder.WriteUser(ctx, agent.PersonBuildWriteOptions{
			UserID: userID, BatchID: idgen.Next(), Mode: "discover",
			Seeds: planRes.Seeds, SourceRows: nil, Plans: planRes.Plans,
			BackupDir: agent.ProfileBackupDir(cfg),
		})
		if werr != nil {
			if errors.Is(werr, service.ErrPersonLockBusy) {
				ur.Error = "skipped_locked: 用户人物写入锁被占用（另一写入持有），未写库，可重试"
				logging.L().Warn("accept write skipped: person lock busy", zap.String("user", userID))
			} else {
				logging.L().Error("accept write failed", zap.String("user", userID), zap.Error(werr))
				ur.Error = werr.Error()
			}
			ur.Skipped = skipped
			report.Accept = append(report.Accept, ur)
			report.Error = ur.Error
			fmt.Fprintf(os.Stderr, "user=%s %s\n", userID, ur.Error)
			return 1
		}
		ur.RunID = wr.RunID
		ur.Created = wr.Created
		ur.Updated = wr.Updated
		skippedByWrite := map[string]string{}
		for _, s := range wr.Skipped {
			skippedByWrite[service.NormalizePersonText(s.Text)] = s.Reason
		}
		for i := range ur.Candidates {
			if ur.Candidates[i].Action != "planned" {
				continue
			}
			if reason, ok := skippedByWrite[service.NormalizePersonText(ur.Candidates[i].Name)]; ok {
				ur.Candidates[i].Action = "skipped"
				ur.Candidates[i].SkippedReason = reason
			} else {
				ur.Candidates[i].Action = "created"
			}
		}
	}
	skipped = 0
	for _, cr := range ur.Candidates {
		if cr.Action == "skipped" {
			skipped++
		}
	}
	ur.Skipped = skipped
	report.Accept = append(report.Accept, ur)

	fmt.Printf("accept user=%s write=%v candidates=%d created=%d updated=%d skipped=%d",
		userID, write, len(ur.Candidates), ur.Created, ur.Updated, ur.Skipped)
	if ur.RunID != "" {
		fmt.Printf(" run=%s", ur.RunID)
	}
	fmt.Println()
	for _, cr := range ur.Candidates {
		aliasStr := ""
		if len(cr.Aliases) > 0 {
			aliasStr = " aliases=" + strings.Join(cr.Aliases, "/")
		}
		coreStr := ""
		if cr.IsCore {
			coreStr = " core=true"
		}
		fmt.Printf("  [%s] %s%s relation=%s facts=%d summary_runes=%d", cr.Action, cr.Name, aliasStr, cr.Relation, cr.Facts, cr.SummaryRunes)
		if cr.IsCore {
			fmt.Print(coreStr)
		}
		if cr.SkippedReason != "" {
			fmt.Printf(" reason=%s", cr.SkippedReason)
		}
		fmt.Println()
	}
	if ur.Error != "" {
		report.Error = ur.Error
		return 1
	}
	if skipped > 0 {
		return 1
	}
	return 0
}
