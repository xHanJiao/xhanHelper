package main

import (
	"errors"
	"testing"

	"xhan-helper/internal/agent"
	"xhan-helper/internal/model"
)

func TestSelectDiscoverUsers(t *testing.T) {
	users := []model.User{{ID: "u1", Username: "a"}, {ID: "u2", Username: "b"}, {ID: "u3", Username: "c"}}

	// 显式 --user 存在 / 不存在。
	ids, errs, missing := selectDiscoverUsers(users, "u2", func(string) (int64, error) { return 0, nil })
	if missing || len(ids) != 1 || ids[0] != "u2" || len(errs) != 0 {
		t.Fatalf("explicit user wrong: ids=%v errs=%v missing=%v", ids, errs, missing)
	}
	if _, _, missing := selectDiscoverUsers(users, "nope", func(string) (int64, error) { return 0, nil }); !missing {
		t.Error("missing user must set userNotFound")
	}

	// 遍历：无记忆跳过；计数失败按顺序保留在 ids + countErrs，其余照常。
	ids, errs, missing = selectDiscoverUsers(users, "", func(uid string) (int64, error) {
		switch uid {
		case "u1":
			return 0, nil
		case "u2":
			return 0, errors.New("count boom")
		default:
			return 3, nil
		}
	})
	if missing || len(ids) != 2 || ids[0] != "u2" || ids[1] != "u3" {
		t.Fatalf("count filter order wrong: ids=%v", ids)
	}
	if errs["u2"] != "count boom" || len(errs) != 1 {
		t.Fatalf("countErrs wrong: %v", errs)
	}
	if _, exists := errs["u1"]; exists {
		t.Errorf("u1 no error expected: %v", errs)
	}
}

func TestDiscoverOutcome(t *testing.T) {
	// 成功：字段全部透传（含 folded）。
	res := &agent.DiscoverResult{
		MemoriesScanned: 10, ExistingCards: 2, ExistingSkipped: 1, SelfSkipped: 3, Rejected: 4, InvalidQuotes: 5,
		StrongCount: 6, ConflictCount: 7, WeakCount: 8, AdjudicationSkipped: 9,
		Candidates:       []agent.DiscoverCandidate{{Name: "常珍"}},
		FoldedExisting:   []agent.DiscoverFolded{{From: "老cj", To: "CJ", Signals: []string{"prefix_nickname"}}},
		FoldedCandidates: []agent.DiscoverFolded{{From: "任星", To: "任幸", Signals: []string{"pinyin_same"}}},
	}
	ur, failed, stop := discoverOutcome("u1", res, nil)
	if failed || stop {
		t.Fatalf("success outcome flags wrong: failed=%v stop=%v", failed, stop)
	}
	if ur.UserID != "u1" || ur.MemoriesScanned != 10 || ur.ExistingCards != 2 || ur.ExistingSkipped != 1 ||
		ur.SelfSkipped != 3 || ur.Rejected != 4 || ur.InvalidQuotes != 5 || ur.Strong != 6 || ur.Conflict != 7 || ur.Weak != 8 ||
		ur.AdjudicationSkipped != 9 || len(ur.Candidates) != 1 || len(ur.FoldedExisting) != 1 || len(ur.FoldedCandidates) != 1 ||
		len(ur.FoldedExisting[0].Signals) != 1 || len(ur.FoldedCandidates[0].Signals) != 1 {
		t.Fatalf("outcome field copy wrong: %+v", ur)
	}

	// 普通错误：failed=true stop=false，Error 透传。
	ur, failed, stop = discoverOutcome("u1", nil, errors.New("llm down"))
	if !failed || stop || ur.Error != "llm down" || ur.BudgetExhausted {
		t.Fatalf("error outcome wrong: %+v failed=%v stop=%v", ur, failed, stop)
	}

	// 预算耗尽：failed=true stop=true + BudgetExhausted。
	ur, failed, stop = discoverOutcome("u1", nil, errors.Join(errors.New("wrap"), agent.ErrBudgetExhausted))
	if !failed || !stop || !ur.BudgetExhausted || ur.Error == "" {
		t.Fatalf("budget outcome wrong: %+v failed=%v stop=%v", ur, failed, stop)
	}

	// res 为 nil 且无 error：按失败处理，不 panic。
	if _, failed, stop := discoverOutcome("u1", nil, nil); !failed || stop {
		t.Errorf("nil res outcome should fail without stop: failed=%v stop=%v", failed, stop)
	}
}
