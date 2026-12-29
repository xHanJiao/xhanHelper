package service

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
)

func setupConversationPostProcessRepo(t *testing.T) (*ConversationRepo, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "conv.db")+"?_busy_timeout=5000"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Conversation{}, &model.Message{}, &model.ConversationSummary{},
		&model.ConversationPlan{}, &model.MessageShare{}, &model.Artifact{}, &model.RawContent{},
		&model.ConversationCompaction{}, &model.PostProcessState{}, &model.UserMemory{}, &model.Embedding{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return NewConversationRepo(db, NewConversationRuntime()), db
}

func TestConversationRepo_ListScopeRefsAfterAndListRefsByIDs(t *testing.T) {
	repo, db := setupConversationPostProcessRepo(t)
	ctx := context.Background()
	parent := "a"
	seed := []model.Conversation{
		{ID: "a", UserID: "u1", Extra: `{"used_tool_ids":["t"]}`},
		{ID: "b", UserID: "u1", Extra: `{"ephemeral":true}`},
		{ID: "c", UserID: "u1", ParentID: &parent},
		{ID: "d", UserID: "u2", IsDeleted: true},
		{ID: "e", UserID: "u2", Extra: "{bad-json"},
		{ID: "f", UserID: "u3", Extra: `{"ephemeral":true}`},
		{ID: "g", UserID: "u3"},
	}
	if err := db.Create(&seed).Error; err != nil {
		t.Fatal(err)
	}
	page1, err := repo.ListScopeRefsAfter(ctx, "", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(page1) != 2 || page1[0].ID != "a" || page1[1].ID != "d" {
		t.Fatalf("page1 wrong: %+v", page1)
	}
	if page1[0].UserID != "u1" || !strings.Contains(page1[0].Extra, "used_tool_ids") {
		t.Fatalf("ref fields wrong: %+v", page1[0])
	}
	page2, err := repo.ListScopeRefsAfter(ctx, page1[1].ID, 2)
	if err != nil {
		t.Fatal(err)
	}
	// 损坏 extra（e）保守跳过不迁移；无痕会话（f）同样排除。
	if len(page2) != 1 || page2[0].ID != "g" {
		t.Fatalf("page2 wrong: %+v", page2)
	}
	if rest, err := repo.ListScopeRefsAfter(ctx, page2[0].ID, 2); err != nil || len(rest) != 0 {
		t.Fatalf("rest wrong: %+v err=%v", rest, err)
	}

	refs, err := repo.ListRefsByIDs(ctx, []string{"a", "d", "missing"})
	if err != nil || len(refs) != 2 {
		t.Fatalf("ListRefsByIDs wrong: %+v err=%v", refs, err)
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		got, err := repo.ListRefsByIDsTx(tx, []string{"g"})
		if err != nil {
			return err
		}
		if len(got) != 1 || got[0].UserID != "u3" {
			t.Fatalf("ListRefsByIDsTx wrong: %+v", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	sqlDB, _ := db.DB()
	_ = sqlDB.Close()
	if _, err := repo.ListScopeRefsAfter(ctx, "", 2); err == nil || !strings.Contains(err.Error(), "list conversation scope refs") {
		t.Fatalf("closed db ListScopeRefsAfter err = %v", err)
	}
	if _, err := repo.ListRefsByIDs(ctx, []string{"a"}); err == nil {
		t.Fatal("closed db ListRefsByIDs should error")
	}
}

func TestConversationRepo_UpdateEphemeralAndBeginPurgeSerialization(t *testing.T) {
	repo, db := setupConversationPostProcessRepo(t)
	ctx := context.Background()

	// 普通会话 BeginPurge 复查 ephemeral=false → found=false，不隐藏/不删副表
	if err := db.Create(&model.Conversation{ID: "normal", UserID: "u1", Extra: `{"used_tool_ids":["x"]}`}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Message{ID: "nm", ConversationID: "normal", UserID: "u1", Role: "user", Content: "x", Status: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.PostProcessState{Consumer: "profile_extract", ScopeType: "conversation", ScopeID: "normal", Cursor: "c"}).Error; err != nil {
		t.Fatal(err)
	}
	if scope, found, err := repo.BeginPurge(ctx, "normal"); err != nil || found || scope != nil {
		t.Fatalf("non-ephemeral BeginPurge should no-op: scope=%v found=%v err=%v", scope, found, err)
	}
	var conv model.Conversation
	db.First(&conv, "id = ?", "normal")
	if conv.IsDeleted {
		t.Fatal("non-ephemeral conv must not be hidden")
	}
	var stateCount int64
	db.Model(&model.PostProcessState{}).Where("scope_id = ?", "normal").Count(&stateCount)
	if stateCount != 1 {
		t.Fatalf("non-ephemeral purge must not delete states, got %d", stateCount)
	}

	// UpdateEphemeral 保留其他 extra 字段
	if err := repo.UpdateEphemeral(ctx, "normal", true); err != nil {
		t.Fatalf("UpdateEphemeral true: %v", err)
	}
	extra, err := repo.GetExtra(ctx, "normal")
	if err != nil || !extra.Ephemeral || len(extra.UsedToolIDs) != 1 || extra.UsedToolIDs[0] != "x" {
		t.Fatalf("UpdateEphemeral lost fields: %+v err=%v", extra, err)
	}
	if err := repo.UpdateEphemeral(ctx, "normal", false); err != nil {
		t.Fatalf("UpdateEphemeral false: %v", err)
	}
	if extra, _ := repo.GetExtra(ctx, "normal"); extra.Ephemeral {
		t.Fatal("ephemeral should be false")
	}
	if err := repo.UpdateEphemeral(ctx, "missing", true); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("missing conv should ErrRecordNotFound, got %v", err)
	}

	// BeginPurge 清理会话域水位、保留用户级水位
	if err := repo.UpdateEphemeral(ctx, "normal", true); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.PostProcessState{Consumer: "event_assemble", ScopeType: "user", ScopeID: "u1", Cursor: "ev"}).Error; err != nil {
		t.Fatal(err)
	}
	scope, found, err := repo.BeginPurge(ctx, "normal")
	if err != nil || !found || len(scope) != 1 || scope[0] != "normal" {
		t.Fatalf("BeginPurge ephemeral wrong: scope=%v found=%v err=%v", scope, found, err)
	}
	db.First(&conv, "id = ?", "normal")
	if !conv.IsDeleted {
		t.Fatal("ephemeral conv should be hidden")
	}
	db.Model(&model.PostProcessState{}).Where("scope_type = ? AND scope_id = ?", "conversation", "normal").Count(&stateCount)
	if stateCount != 0 {
		t.Fatalf("conversation states should be purged, got %d", stateCount)
	}
	db.Model(&model.PostProcessState{}).Where("scope_type = ? AND scope_id = ?", "user", "u1").Count(&stateCount)
	if stateCount != 1 {
		t.Fatalf("user-level state should remain, got %d", stateCount)
	}

	// 已被 BeginPurge 后 PATCH false 失败/不复活
	if err := repo.UpdateEphemeral(ctx, "normal", false); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("PATCH after purge must fail with ErrRecordNotFound, got %v", err)
	}
	if extra, _ := repo.GetExtra(ctx, "normal"); extra.Ephemeral != true {
		t.Fatalf("purged conv must not be revived to non-ephemeral: %+v", extra)
	}

	// FinishPurge 幂等清理会话域水位（不经过 BeginPurge 的路径也能兜住）
	if err := db.Create(&model.PostProcessState{Consumer: "profile_extract", ScopeType: "conversation", ScopeID: "normal", Cursor: "late"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := repo.FinishPurge(ctx, []string{"normal"}); err != nil {
		t.Fatalf("FinishPurge: %v", err)
	}
	db.Model(&model.PostProcessState{}).Where("scope_type = ? AND scope_id = ?", "conversation", "normal").Count(&stateCount)
	if stateCount != 0 {
		t.Fatalf("FinishPurge should purge conversation states, got %d", stateCount)
	}
	if err := repo.FinishPurge(ctx, []string{"normal"}); err != nil {
		t.Fatalf("FinishPurge idempotent: %v", err)
	}
	db.Model(&model.PostProcessState{}).Where("scope_type = ? AND scope_id = ?", "user", "u1").Count(&stateCount)
	if stateCount != 1 {
		t.Fatalf("FinishPurge must keep user-level state, got %d", stateCount)
	}
}

func TestConversationRepo_SoftDeleteKeepsState(t *testing.T) {
	repo, db := setupConversationPostProcessRepo(t)
	ctx := context.Background()
	if err := db.Create(&model.Conversation{ID: "c1", UserID: "u1"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.PostProcessState{Consumer: "profile_extract", ScopeType: "conversation", ScopeID: "c1", Cursor: "c"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := repo.SoftDelete(ctx, "c1"); err != nil {
		t.Fatal(err)
	}
	var n int64
	db.Model(&model.PostProcessState{}).Where("scope_id = ?", "c1").Count(&n)
	if n != 1 {
		t.Fatalf("SoftDelete must keep states, got %d", n)
	}
	if err := repo.Restore(ctx, "c1"); err != nil {
		t.Fatal(err)
	}
	if st, err := NewPostProcessStateRepo(db).Get(ctx, "profile_extract", "conversation", "c1"); err != nil || st == nil || st.Cursor != "c" {
		t.Fatalf("restored conv state wrong: %+v err=%v", st, err)
	}
}

func TestConversationRepo_PatchFalseVsBeginPurgeRace(t *testing.T) {
	repo, db := setupConversationPostProcessRepo(t)
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		id := "race-" + string(rune('a'+i))
		if err := db.Create(&model.Conversation{ID: id, UserID: "u1", Extra: `{"ephemeral":true}`}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&model.PostProcessState{Consumer: "profile_extract", ScopeType: "conversation", ScopeID: id, Cursor: "c"}).Error; err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var patchErr, purgeErr error
		var found bool
		wg.Add(2)
		go func() {
			defer wg.Done()
			patchErr = repo.UpdateEphemeral(ctx, id, false)
		}()
		go func() {
			defer wg.Done()
			_, found, purgeErr = repo.BeginPurge(ctx, id)
		}()
		wg.Wait()
		if purgeErr != nil {
			t.Fatalf("iteration %d purge error: %v", i, purgeErr)
		}
		var c model.Conversation
		if err := db.Where("id = ?", id).First(&c).Error; err != nil {
			t.Fatalf("iteration %d conv missing: %v", i, err)
		}
		var states int64
		db.Model(&model.PostProcessState{}).Where("scope_id = ?", id).Count(&states)
		extra, err := repo.GetExtra(ctx, id)
		if err != nil {
			t.Fatalf("iteration %d extra: %v", i, err)
		}
		if found {
			// purge 赢：会话隐藏，PATCH false 必须失败，状态清空
			if !c.IsDeleted || states != 0 || patchErr == nil {
				t.Fatalf("iteration %d purge won but inconsistent: deleted=%v states=%d patchErr=%v", i, c.IsDeleted, states, patchErr)
			}
		} else {
			// PATCH false 赢：会话存活且为普通会话，状态保留
			if c.IsDeleted || extra.Ephemeral || states != 1 || patchErr != nil {
				t.Fatalf("iteration %d patch won but inconsistent: deleted=%v ephemeral=%v states=%d patchErr=%v", i, c.IsDeleted, extra.Ephemeral, states, patchErr)
			}
		}
	}
}

func TestConversationRepo_PostProcessErrorAndEdgeBranches(t *testing.T) {
	repo, db := setupConversationPostProcessRepo(t)
	ctx := context.Background()

	// ListScopeRefsAfter limit<=0 走默认 200
	if err := db.Create(&model.Conversation{ID: "lim-a", UserID: "u1"}).Error; err != nil {
		t.Fatal(err)
	}
	if refs, err := repo.ListScopeRefsAfter(ctx, "", 0); err != nil || len(refs) != 1 {
		t.Fatalf("limit<=0 should default and list refs: %+v err=%v", refs, err)
	}

	// purgeConversationPostProcessStates 空 scope 直接返回 nil
	if err := purgeConversationPostProcessStates(db, nil); err != nil {
		t.Fatalf("empty scope purge should nil: %v", err)
	}

	// UpdateEphemeral 损坏 extra → error
	if err := db.Create(&model.Conversation{ID: "bad-extra", UserID: "u1", Extra: "{bad"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdateEphemeral(ctx, "bad-extra", true); err == nil || !strings.Contains(err.Error(), "parse conversation extra") {
		t.Fatalf("corrupt extra UpdateEphemeral error = %v", err)
	}

	// UpdateEphemeral 已删除会话 → ErrRecordNotFound
	if err := db.Create(&model.Conversation{ID: "deleted-conv", UserID: "u1", IsDeleted: true}).Error; err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdateEphemeral(ctx, "deleted-conv", true); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("deleted conv should ErrRecordNotFound, got %v", err)
	}

	// BeginPurge 损坏 extra → error
	if _, _, err := repo.BeginPurge(ctx, "bad-extra"); err == nil || !strings.Contains(err.Error(), "parse conversation extra") {
		t.Fatalf("BeginPurge corrupt extra error = %v", err)
	}

	// UpdateEphemeral 查询 DB 错误
	if err := db.Callback().Query().Before("gorm:query").Register("svc_fail_update_eph_query", func(tx *gorm.DB) {
		tx.AddError(errors.New("eph query boom"))
	}); err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdateEphemeral(ctx, "lim-a", true); err == nil || !strings.Contains(err.Error(), "eph query boom") {
		t.Fatalf("UpdateEphemeral query error = %v", err)
	}
	db.Callback().Query().Remove("svc_fail_update_eph_query")

	// UpdateEphemeral 更新语句 RowsAffected=0 → ErrRecordNotFound（模拟并发隐藏）
	if err := db.Callback().Update().After("gorm:update").Register("svc_zero_rows_eph", func(tx *gorm.DB) {
		if tx.Statement.Table == "conversations" {
			tx.Statement.RowsAffected = 0
			tx.RowsAffected = 0
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdateEphemeral(ctx, "lim-a", true); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("RowsAffected=0 should ErrRecordNotFound, got %v", err)
	}
	db.Callback().Update().Remove("svc_zero_rows_eph")

	// UpdateEphemeral 更新 DB 错误
	if err := db.Callback().Update().Before("gorm:update").Register("svc_fail_update_eph", func(tx *gorm.DB) {
		if tx.Statement.Table == "conversations" {
			tx.AddError(errors.New("eph update boom"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdateEphemeral(ctx, "lim-a", true); err == nil || !strings.Contains(err.Error(), "eph update boom") {
		t.Fatalf("UpdateEphemeral update error = %v", err)
	}
	db.Callback().Update().Remove("svc_fail_update_eph")

	// BeginPurge / FinishPurge 清理会话域水位时的 Delete 错误向上传播
	if err := db.Create(&model.Conversation{ID: "eph-delerr", UserID: "u1", Extra: `{"ephemeral":true}`}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Callback().Delete().Before("gorm:delete").Register("svc_fail_state_del", func(tx *gorm.DB) {
		if tx.Statement.Table == "postprocess_states" {
			tx.AddError(errors.New("state delete boom"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := repo.BeginPurge(ctx, "eph-delerr"); err == nil || !strings.Contains(err.Error(), "state delete boom") {
		t.Fatalf("BeginPurge state delete error = %v", err)
	}
	if err := repo.FinishPurge(ctx, []string{"eph-delerr"}); err == nil || !strings.Contains(err.Error(), "state delete boom") {
		t.Fatalf("FinishPurge state delete error = %v", err)
	}
	db.Callback().Delete().Remove("svc_fail_state_del")
}

func failGormOp(db *gorm.DB, name, op, table string) {
	holder := func(tx *gorm.DB) {
		if tx.Statement.Table == table {
			tx.AddError(errors.New("forced " + op + " boom on " + table))
		}
	}
	switch op {
	case "query":
		_ = db.Callback().Query().Before("gorm:query").Register(name, holder)
	case "update":
		_ = db.Callback().Update().Before("gorm:update").Register(name, holder)
	case "delete":
		_ = db.Callback().Delete().Before("gorm:delete").Register(name, holder)
	case "create":
		_ = db.Callback().Create().Before("gorm:create").Register(name, holder)
	case "update_or_delete":
		_ = db.Callback().Update().Before("gorm:update").Register(name+"_u", holder)
		_ = db.Callback().Delete().Before("gorm:delete").Register(name+"_d", holder)
	}
}

func removeFailGormOp(db *gorm.DB, name, op string) {
	switch op {
	case "query":
		db.Callback().Query().Remove(name)
	case "update":
		db.Callback().Update().Remove(name)
	case "delete":
		db.Callback().Delete().Remove(name)
	case "create":
		db.Callback().Create().Remove(name)
	case "update_or_delete":
		db.Callback().Update().Remove(name + "_u")
		db.Callback().Delete().Remove(name + "_d")
	}
}

func TestConversationRepo_BeginPurgeAndPurgeBranchesRollback(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		op   string
		tbl  string
	}{
		{"update_conversations", "update", "conversations"},
		{"update_messages", "update", "messages"},
		{"delete_summaries", "delete", "conversation_summaries"},
		{"delete_plans", "delete", "conversation_plans"},
		{"delete_shares", "delete", "message_shares"},
		{"soft_delete_artifacts", "update_or_delete", "artifacts"},
		{"delete_raw_contents", "delete", "raw_contents"},
		{"delete_compactions", "delete", "conversation_compactions"},
		{"delete_states", "delete", "postprocess_states"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo, db := setupConversationPostProcessRepo(t)
			if err := db.Create(&model.Conversation{ID: "eph", UserID: "u1", Extra: `{"ephemeral":true}`}).Error; err != nil {
				t.Fatal(err)
			}
			failGormOp(db, "tp_"+tc.name, tc.op, tc.tbl)
			_, found, err := repo.BeginPurge(ctx, "eph")
			removeFailGormOp(db, "tp_"+tc.name, tc.op)
			if err == nil || !strings.Contains(err.Error(), "boom") {
				t.Fatalf("expected error, got %v", err)
			}
			_ = found
			var conv model.Conversation
			db.First(&conv, "id = ?", "eph")
			if conv.IsDeleted {
				t.Fatal("rollback must keep conv not deleted")
			}
		})
	}

	// BeginPurge 首个查询错误 & 子会话查询错误
	t.Run("first_query_error", func(t *testing.T) {
		repo, db := setupConversationPostProcessRepo(t)
		db.Create(&model.Conversation{ID: "eph", UserID: "u1", Extra: `{"ephemeral":true}`})
		failGormOp(db, "tp_q1", "query", "conversations")
		_, _, err := repo.BeginPurge(ctx, "eph")
		removeFailGormOp(db, "tp_q1", "query")
		if err == nil || !strings.Contains(err.Error(), "boom") {
			t.Fatalf("first query error = %v", err)
		}
	})
	t.Run("subs_query_error", func(t *testing.T) {
		repo, db := setupConversationPostProcessRepo(t)
		db.Create(&model.Conversation{ID: "eph", UserID: "u1", Extra: `{"ephemeral":true}`})
		count := 0
		_ = db.Callback().Query().Before("gorm:query").Register("tp_subs", func(tx *gorm.DB) {
			if tx.Statement.Table == "conversations" {
				count++
				if count == 2 {
					tx.AddError(errors.New("subs boom"))
				}
			}
		})
		_, _, err := repo.BeginPurge(ctx, "eph")
		db.Callback().Query().Remove("tp_subs")
		if err == nil || !strings.Contains(err.Error(), "subs boom") {
			t.Fatalf("subs query error = %v", err)
		}
	})
	t.Run("not_found_noop", func(t *testing.T) {
		repo, _ := setupConversationPostProcessRepo(t)
		if scope, found, err := repo.BeginPurge(ctx, "missing"); err != nil || found || scope != nil {
			t.Fatalf("missing conv should no-op: scope=%v found=%v err=%v", scope, found, err)
		}
	})

	// PurgeMessageBatch 分支与错误
	t.Run("purge_batch_branches", func(t *testing.T) {
		repo, db := setupConversationPostProcessRepo(t)
		if n, err := repo.PurgeMessageBatch(ctx, nil, 10); err != nil || n != 0 {
			t.Fatalf("empty scope should no-op: n=%d err=%v", n, err)
		}
		db.Create(&model.Message{ID: "m1", ConversationID: "c1", UserID: "u1", Role: "user", Content: "x", Status: 1})
		if n, err := repo.PurgeMessageBatch(ctx, []string{"c1"}, 0); err != nil || n != 1 {
			t.Fatalf("limit<=0 default should purge: n=%d err=%v", n, err)
		}
		db.Create(&model.Message{ID: "m2", ConversationID: "c1", UserID: "u1", Role: "user", Content: "x", Status: 1})
		failGormOp(db, "tp_pb_q", "query", "messages")
		if _, err := repo.PurgeMessageBatch(ctx, []string{"c1"}, 10); err == nil || !strings.Contains(err.Error(), "boom") {
			t.Fatalf("messages query error = %v", err)
		}
		removeFailGormOp(db, "tp_pb_q", "query")
		failGormOp(db, "tp_pb_emb", "delete", "embeddings")
		if _, err := repo.PurgeMessageBatch(ctx, []string{"c1"}, 10); err == nil || !strings.Contains(err.Error(), "boom") {
			t.Fatalf("embedding delete error = %v", err)
		}
		removeFailGormOp(db, "tp_pb_emb", "delete")
		failGormOp(db, "tp_pb_msg", "delete", "messages")
		if _, err := repo.PurgeMessageBatch(ctx, []string{"c1"}, 10); err == nil || !strings.Contains(err.Error(), "boom") {
			t.Fatalf("message delete error = %v", err)
		}
		removeFailGormOp(db, "tp_pb_msg", "delete")
	})

	// FinishPurge 空 scope 与各步错误
	t.Run("finish_purge_errors", func(t *testing.T) {
		repo, db := setupConversationPostProcessRepo(t)
		if err := repo.FinishPurge(ctx, nil); err != nil {
			t.Fatalf("empty scope should no-op: %v", err)
		}
		db.Create(&model.Conversation{ID: "c1", UserID: "u1"})
		steps := []struct{ name, op, tbl string }{
			{"artifacts", "delete", "artifacts"},
			{"raw_contents", "delete", "raw_contents"},
			{"compactions", "delete", "conversation_compactions"},
			{"states", "delete", "postprocess_states"},
			{"conversations", "delete", "conversations"},
		}
		for _, st := range steps {
			failGormOp(db, "tp_fp_"+st.name, st.op, st.tbl)
			err := repo.FinishPurge(ctx, []string{"c1"})
			removeFailGormOp(db, "tp_fp_"+st.name, st.op)
			if err == nil || !strings.Contains(err.Error(), "boom") {
				t.Fatalf("FinishPurge %s error = %v", st.name, err)
			}
			var n int64
			db.Model(&model.Conversation{}).Where("id = ?", "c1").Count(&n)
			if n != 1 {
				t.Fatalf("FinishPurge %s failure should roll back conv delete, count=%d", st.name, n)
			}
		}
	})
}
