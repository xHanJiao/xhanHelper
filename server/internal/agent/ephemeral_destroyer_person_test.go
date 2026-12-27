package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

type ephRecordingRecomputer struct {
	calls       int
	userID      string
	ids         []string
	ctxErr      error
	hasDeadline bool
	deadline    time.Time
}

func (r *ephRecordingRecomputer) RecomputeAfterPurge(ctx context.Context, userID string, ids []string) {
	r.calls++
	r.userID = userID
	r.ids = append([]string(nil), ids...)
	r.ctxErr = ctx.Err()
	_, r.hasDeadline = ctx.Deadline()
	r.deadline, _ = ctx.Deadline()
}

func ephSeedPersonFact(t *testing.T, db *gorm.DB, id, userID, personID, quote, sourceConv string) {
	t.Helper()
	var convPtr *string
	if sourceConv != "" {
		c := sourceConv
		convPtr = &c
	}
	f := &model.PersonFact{
		ID: id, UserID: userID, PersonID: personID, Quote: quote,
		QuoteHash: service.PersonQuoteHash(quote), Topic: "家庭",
		SaidAt: time.Now(), SourceType: model.PersonSourceMessage,
		SourceConvID: convPtr, Status: model.PersonFactStatusActive,
	}
	if err := db.Create(f).Error; err != nil {
		t.Fatalf("seed person fact %s: %v", id, err)
	}
}

func TestBeginDestroy_PurgesPersonFactsAndRecomputes(t *testing.T) {
	d, taskRepo, db, cleanup := setupDestroyer(t)
	defer cleanup()
	ctx := context.Background()
	rec := &ephRecordingRecomputer{}
	d.summaryRecalc = rec

	extra, _ := json.Marshal(&model.ConversationExtra{Ephemeral: true})
	db.Create(&model.Conversation{ID: "conv-0001", UserID: "user-0001", Extra: string(extra)})
	db.Create(&model.Conversation{ID: "conv-other", UserID: "user-0001"})
	ephSeedPersonFact(t, db, "pf-1", "user-0001", "person-a", "常勇是弟弟", "conv-0001")
	ephSeedPersonFact(t, db, "pf-2", "user-0001", "person-a", "常勇在西安", "conv-0001")
	ephSeedPersonFact(t, db, "pf-3", "user-0001", "person-b", "乐乐是朋友", "conv-0001")
	ephSeedPersonFact(t, db, "pf-other", "user-0001", "person-c", "别的会话", "conv-other")
	ephSeedPersonFact(t, db, "pf-nosrc", "user-0001", "person-d", "无出处", "")

	if err := d.BeginDestroy(ctx, "conv-0001", "user-0001"); err != nil {
		t.Fatalf("BeginDestroy: %v", err)
	}
	for _, gone := range []string{"pf-1", "pf-2", "pf-3"} {
		var n int64
		db.Model(&model.PersonFact{}).Where("id = ?", gone).Count(&n)
		if n != 0 {
			t.Errorf("scope fact %s should be hard-deleted, left %d", gone, n)
		}
	}
	for _, kept := range []string{"pf-other", "pf-nosrc"} {
		var n int64
		db.Model(&model.PersonFact{}).Where("id = ?", kept).Count(&n)
		if n != 1 {
			t.Errorf("out-of-scope/no-source fact %s must remain, count=%d", kept, n)
		}
	}
	if rec.calls != 1 || rec.userID != "user-0001" {
		t.Fatalf("recompute callback wrong: calls=%d user=%q", rec.calls, rec.userID)
	}
	gotIDs := map[string]bool{}
	for _, id := range rec.ids {
		gotIDs[id] = true
	}
	if len(rec.ids) != 2 || !gotIDs["person-a"] || !gotIDs["person-b"] {
		t.Fatalf("recompute person ids wrong: %+v", rec.ids)
	}
	if rec.ctxErr != nil || !rec.hasDeadline {
		t.Errorf("recompute ctx should be non-canceled with timeout deadline: err=%v deadline=%v", rec.ctxErr, rec.hasDeadline)
	}
	if rec.deadline.Before(time.Now()) || rec.deadline.After(time.Now().Add(purgeSummaryTimeout+time.Minute)) {
		t.Errorf("recompute deadline out of range: %v", rec.deadline)
	}
	if tasks, _ := taskRepo.FindPendingByUserAndType(ctx, "user-0001", TaskTypeEphemeralPurge); len(tasks) != 1 {
		t.Fatalf("purge task should be enqueued, got %d", len(tasks))
	}
}

func TestBeginDestroy_PersonPurgeFailureStillSchedulesAndSkipsRecompute(t *testing.T) {
	d, taskRepo, db, cleanup := setupDestroyer(t)
	defer cleanup()
	ctx := context.Background()
	rec := &ephRecordingRecomputer{}
	d.summaryRecalc = rec
	extra, _ := json.Marshal(&model.ConversationExtra{Ephemeral: true})
	db.Create(&model.Conversation{ID: "conv-err", UserID: "user-0001", Extra: string(extra)})
	ephSeedPersonFact(t, db, "pf-fail", "user-0001", "person-a", "失败事实", "conv-err")

	failDestroyerGorm(db, "eph_pf_fail_q", "query", "person_facts")
	err := d.BeginDestroy(ctx, "conv-err", "user-0001")
	removeDestroyerGorm(db, "eph_pf_fail_q", "query")
	if err != nil {
		t.Fatalf("person purge failure must degrade, got %v", err)
	}
	if tasks, _ := taskRepo.FindPendingByUserAndType(ctx, "user-0001", TaskTypeEphemeralPurge); len(tasks) != 1 {
		t.Fatalf("Stage B task must still be scheduled, got %d", len(tasks))
	}
	if rec.calls != 0 {
		t.Fatalf("failed purge must not trigger recompute: calls=%d", rec.calls)
	}
	var n int64
	db.Model(&model.PersonFact{}).Where("id = ?", "pf-fail").Count(&n)
	if n != 1 {
		t.Fatalf("failed purge should leave fact for Stage B retry, count=%d", n)
	}
}

func TestRecomputeSummariesBestEffort(t *testing.T) {
	ctx := context.Background()
	// nil recomputer / empty ids are no-ops.
	(&EphemeralDestroyer{}).recomputeSummariesBestEffort(ctx, "u1", []string{"p1"})
	rec := &ephRecordingRecomputer{}
	d := &EphemeralDestroyer{summaryRecalc: rec}
	d.recomputeSummariesBestEffort(ctx, "u1", nil)
	if rec.calls != 0 {
		t.Fatal("empty person ids must not call recompute")
	}
	// canceled parent ctx still gets a fresh non-canceled timeout ctx (best-effort).
	parent, cancel := context.WithCancel(ctx)
	cancel()
	d.recomputeSummariesBestEffort(parent, "u1", []string{"p1", "p2"})
	if rec.calls != 1 || rec.userID != "u1" || len(rec.ids) != 2 {
		t.Fatalf("recompute forward wrong: %+v", rec)
	}
	if rec.ctxErr != nil || !rec.hasDeadline {
		t.Errorf("canceled parent should not cancel recompute ctx and must have timeout: err=%v deadline=%v", rec.ctxErr, rec.hasDeadline)
	}
}

func TestPurgePersonFacts_EdgeAndLockErrors(t *testing.T) {
	d, _, db, cleanup := setupDestroyer(t)
	defer cleanup()
	ctx := context.Background()

	if ids, err := d.purgePersonFacts(ctx, "u1", nil); err != nil || ids != nil {
		t.Fatalf("empty scope should no-op: ids=%v err=%v", ids, err)
	}
	if _, err := (&EphemeralDestroyer{convRepo: d.convRepo}).purgePersonFacts(ctx, "u1", []string{"c1"}); err == nil || !strings.Contains(err.Error(), "nil repo") {
		t.Fatalf("nil personFacts repo must error: %v", err)
	}
	if _, err := (&EphemeralDestroyer{personFacts: d.personFacts}).purgePersonFacts(ctx, "u1", []string{"c1"}); err == nil || !strings.Contains(err.Error(), "nil repo") {
		t.Fatalf("nil conv repo must error: %v", err)
	}
	if ids, err := d.purgePersonFacts(ctx, "", []string{"c1"}); err != nil || len(ids) != 0 {
		t.Fatalf("empty user id should delete by scope (no rows => empty): ids=%v err=%v", ids, err)
	}
	// no matching rows -> empty ids, nil error.
	if ids, err := d.purgePersonFacts(ctx, "u1", []string{"no-such-conv"}); err != nil || len(ids) != 0 {
		t.Fatalf("no matching facts wrong: ids=%v err=%v", ids, err)
	}
	// closed DB (fake db error inside lock closure) propagates.
	d2, _, _, cleanup2 := setupDestroyer(t)
	defer cleanup2()
	sqlDB, err := d2.convRepo.DB().DB()
	if err != nil {
		t.Fatal(err)
	}
	_ = sqlDB.Close()
	if _, err := d2.purgePersonFacts(ctx, "u1", []string{"c1"}); err == nil {
		t.Fatal("closed db error must propagate from purgePersonFacts")
	}
	_ = db
}

func TestRunPurge_PersonFactsAndErrors(t *testing.T) {
	ctx := context.Background()
	t.Run("stage_b_success_deletes_scope_and_recomputes", func(t *testing.T) {
		d, _, db, cleanup := setupDestroyer(t)
		defer cleanup()
		rec := &ephRecordingRecomputer{}
		d.summaryRecalc = rec
		db.Create(&model.Conversation{ID: "c-scope", UserID: "u1", IsDeleted: true})
		ephSeedPersonFact(t, db, "pf-in", "u1", "p-in", "会话事实", "c-scope")
		ephSeedPersonFact(t, db, "pf-out", "u1", "p-out", "别处事实", "c-other")
		if err := d.RunPurge(ctx, "c-scope"); err != nil {
			t.Fatalf("RunPurge: %v", err)
		}
		var n int64
		db.Model(&model.PersonFact{}).Where("id = ?", "pf-in").Count(&n)
		if n != 0 {
			t.Error("Stage B should delete scope person facts")
		}
		db.Model(&model.PersonFact{}).Where("id = ?", "pf-out").Count(&n)
		if n != 1 {
			t.Error("Stage B must not delete out-of-scope person facts")
		}
		if rec.calls != 1 || rec.userID != "u1" || len(rec.ids) != 1 || rec.ids[0] != "p-in" {
			t.Fatalf("Stage B recompute wrong: %+v", rec)
		}
	})

	t.Run("stage_b_missing_conversation_still_purges_facts_by_scope", func(t *testing.T) {
		d, _, db, cleanup := setupDestroyer(t)
		defer cleanup()
		rec := &ephRecordingRecomputer{}
		d.summaryRecalc = rec
		// 会话行已缺失，但 person_facts 仍有 scope 来源事实：必须按 scope 归属删掉，不能静默跳过。
		ephSeedPersonFact(t, db, "pf-orphan", "u-orphan", "p-orphan", "孤儿事实", "c-gone")
		if err := d.RunPurge(ctx, "c-gone"); err != nil {
			t.Fatalf("RunPurge orphan conv: %v", err)
		}
		var n int64
		db.Model(&model.PersonFact{}).Where("id = ?", "pf-orphan").Count(&n)
		if n != 0 {
			t.Error("orphan scope person fact must be purged even when conversation row is missing")
		}
		if rec.calls != 1 || rec.userID != "u-orphan" || len(rec.ids) != 1 || rec.ids[0] != "p-orphan" {
			t.Fatalf("orphan Stage B recompute wrong: %+v", rec)
		}
	})

	t.Run("stage_b_empty_user_purges_facts_by_scope", func(t *testing.T) {
		d, _, db, cleanup := setupDestroyer(t)
		defer cleanup()
		db.Create(&model.Conversation{ID: "c-nouser", UserID: "", IsDeleted: true})
		ephSeedPersonFact(t, db, "pf-nouser", "", "p-x", "空用户事实", "c-nouser")
		if err := d.RunPurge(ctx, "c-nouser"); err != nil {
			t.Fatalf("RunPurge empty user: %v", err)
		}
		var n int64
		db.Model(&model.PersonFact{}).Where("id = ?", "pf-nouser").Count(&n)
		if n != 0 {
			t.Error("empty user scope person fact must still be purged")
		}
	})

	t.Run("purge_user_id_for_scope_branches", func(t *testing.T) {
		d, _, db, cleanup := setupDestroyer(t)
		defer cleanup()
		if uid, err := d.purgeUserIDForScope(ctx, nil); err != nil || uid != "" {
			t.Fatalf("empty scope wrong: %q %v", uid, err)
		}
		db.Create(&model.Conversation{ID: "c-ref", UserID: "u-ref"})
		if uid, err := d.purgeUserIDForScope(ctx, []string{"c-ref"}); err != nil || uid != "u-ref" {
			t.Fatalf("scope user resolve wrong: %q %v", uid, err)
		}
		if uid, err := d.purgeUserIDForScope(ctx, []string{"missing"}); err != nil || uid != "" {
			t.Fatalf("missing scope should be empty: %q %v", uid, err)
		}
		cb := "eph_ref_row"
		_ = db.Callback().Row().Before("gorm:row").Register(cb, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "conversations" {
				tx.AddError(errors.New("refs row boom"))
			}
		})
		if _, err := d.purgeUserIDForScope(ctx, []string{"c-ref"}); err == nil || !strings.Contains(err.Error(), "list conversation refs") {
			t.Fatalf("ListRefsByIDs error wrong: %v", err)
		}
		db.Callback().Row().Remove(cb)
	})

	t.Run("stage_b_resolve_user_error", func(t *testing.T) {
		d, _, db, cleanup := setupDestroyer(t)
		defer cleanup()
		db.Create(&model.Conversation{ID: "c-rerr", UserID: "u1", IsDeleted: true})
		cb := "eph_resolve_user_fail"
		_ = db.Callback().Row().Before("gorm:row").Register(cb, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "conversations" {
				tx.AddError(errors.New("resolve user row boom"))
			}
		})
		err := d.RunPurge(ctx, "c-rerr")
		db.Callback().Row().Remove(cb)
		if err == nil || !strings.Contains(err.Error(), "resolve user") {
			t.Fatalf("resolve user error wrong: %v", err)
		}
	})

	t.Run("stage_b_person_purge_error_keeps_conversation", func(t *testing.T) {
		d, _, db, cleanup := setupDestroyer(t)
		defer cleanup()
		db.Create(&model.Conversation{ID: "c-perr", UserID: "u1", IsDeleted: true})
		ephSeedPersonFact(t, db, "pf-perr", "u1", "p-perr", "失败事实", "c-perr")
		failDestroyerGorm(db, "eph_rp_pf", "query", "person_facts")
		err := d.RunPurge(ctx, "c-perr")
		removeDestroyerGorm(db, "eph_rp_pf", "query")
		if err == nil || !strings.Contains(err.Error(), "purge person facts") {
			t.Fatalf("Stage B person purge error wrong: %v", err)
		}
		var convCount, factCount int64
		db.Model(&model.Conversation{}).Where("id = ?", "c-perr").Count(&convCount)
		db.Model(&model.PersonFact{}).Where("id = ?", "pf-perr").Count(&factCount)
		if convCount != 1 || factCount != 1 {
			t.Fatalf("failed Stage B must not finish purge: conv=%d fact=%d", convCount, factCount)
		}
	})
}

func TestNewEphemeralDestroyer_NilDependencyEach(t *testing.T) {
	d, _, _, cleanup := setupDestroyer(t)
	defer cleanup()
	cases := []struct {
		name string
		fn   func()
	}{
		{"convRepo", func() {
			NewEphemeralDestroyer(nil, d.memRepo, d.personFacts, d.summaryRecalc, d.purger, d.vectorStore, d.delayedTaskRepo)
		}},
		{"memRepo", func() {
			NewEphemeralDestroyer(d.convRepo, nil, d.personFacts, d.summaryRecalc, d.purger, d.vectorStore, d.delayedTaskRepo)
		}},
		{"personFacts", func() {
			NewEphemeralDestroyer(d.convRepo, d.memRepo, nil, d.summaryRecalc, d.purger, d.vectorStore, d.delayedTaskRepo)
		}},
		{"summaryRecalc", func() {
			NewEphemeralDestroyer(d.convRepo, d.memRepo, d.personFacts, nil, d.purger, d.vectorStore, d.delayedTaskRepo)
		}},
		{"purger", func() {
			NewEphemeralDestroyer(d.convRepo, d.memRepo, d.personFacts, d.summaryRecalc, nil, d.vectorStore, d.delayedTaskRepo)
		}},
		{"vectorStore", func() {
			NewEphemeralDestroyer(d.convRepo, d.memRepo, d.personFacts, d.summaryRecalc, d.purger, nil, d.delayedTaskRepo)
		}},
		{"delayedTaskRepo", func() {
			NewEphemeralDestroyer(d.convRepo, d.memRepo, d.personFacts, d.summaryRecalc, d.purger, d.vectorStore, nil)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatalf("nil %s must panic", tc.name)
				}
			}()
			tc.fn()
		})
	}
}
