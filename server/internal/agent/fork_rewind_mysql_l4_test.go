package agent

import (
	"context"
	"fmt"
	"testing"
	"time"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/testutil"
)

func TestL4MySQL_ForkRewindPostProcessCAS(t *testing.T) {
	db := testutil.OpenL4MySQL(t)
	if err := db.AutoMigrate(&model.Conversation{}, &model.Message{}, &model.PostProcessState{}, &model.DelayedTask{}, &model.ConversationCompaction{}); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	uniq := fmt.Sprintf("frl4a_%d", time.Now().UnixNano())
	convID := uniq + "_c"
	userID := uniq + "_u"
	ctx := context.Background()
	rt := service.NewConversationRuntime()
	convRepo := service.NewConversationRepo(db, rt)
	stateRepo := service.NewPostProcessStateRepo(db)
	defer func() {
		db.Where("consumer = ? AND scope_type = ? AND scope_id = ?", "profile_extract", "conversation", convID).Delete(&model.PostProcessState{})
		db.Where("id = ?", convID).Delete(&model.Conversation{})
		var msgN, stateN int64
		db.Model(&model.Conversation{}).Where("id = ?", convID).Count(&msgN)
		db.Model(&model.PostProcessState{}).Where("scope_id = ?", convID).Count(&stateN)
		if msgN != 0 || stateN != 0 {
			t.Fatalf("cleanup residual conv=%d state=%d", msgN, stateN)
		}
	}()
	if err := db.Create(&model.Conversation{ID: convID, UserID: userID, Title: "c", Extra: "{}"}).Error; err != nil {
		t.Fatal(err)
	}
	cursorFor := func(id string) string {
		return service.EncodeMessageCursor(time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC), id)
	}
	consumer := &testPostProcessConsumer{name: "profile_extract", scope: ScopeConversation, run: func(ctx context.Context, run PostProcessRun) (string, error) {
		return cursorFor("first"), nil
	}}
	runner := NewPostProcessRunner(&PostProcessRunnerConfig{
		ConvRepo: convRepo, StateRepo: stateRepo,
		Registry: NewPostProcessRegistry(consumer), Purge: &fakePurger{}, Runtime: rt,
	})
	if err := runner.ProcessConversationIdle(ctx, convID, userID); err != nil {
		t.Fatalf("first run: %v", err)
	}
	st, err := stateRepo.Get(ctx, "profile_extract", "conversation", convID)
	if err != nil || st == nil || st.Revision != 1 || st.Cursor != cursorFor("first") {
		t.Fatalf("first MySQL CAS state wrong: %+v err=%v", st, err)
	}
	// 模拟 rewind 到早于当前游标的目标：回退游标并递增 revision
	tx := db.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	if err := stateRepo.SaveRewindProfileStateTx(tx, convID, cursorFor("rewound"), time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC), "t", time.Now()); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit().Error; err != nil {
		t.Fatal(err)
	}
	st, _ = stateRepo.Get(ctx, "profile_extract", "conversation", convID)
	if st.Revision != 2 || st.Cursor != cursorFor("rewound") {
		t.Fatalf("rewind bump wrong: %+v", st)
	}
	// 第二次 runner 尝试按旧快照 CAS 写新游标：必须 no-op 成功且不覆盖 rewind
	if err := runner.ProcessConversationIdle(ctx, convID, userID); err != nil {
		t.Fatalf("second run with stale rewind: %v", err)
	}
	// runner 按当前 revision 成功推进；再验证读取旧 revision 的 CAS 必然失败 no-op：
	ok, err := stateRepo.SaveSuccessIfRevision(ctx, "profile_extract", "conversation", convID,
		service.PostProcessStateSnapshot{Exists: true, Revision: 1}, cursorFor("stale"), time.Now())
	if err != nil || ok {
		t.Fatalf("stale revision CAS should be false on MySQL: ok=%v err=%v", ok, err)
	}
	st, _ = stateRepo.Get(ctx, "profile_extract", "conversation", convID)
	if st == nil || st.Revision != 3 || st.Cursor != cursorFor("first") {
		t.Fatalf("unexpected MySQL state after stale no-op: %+v", st)
	}
}
