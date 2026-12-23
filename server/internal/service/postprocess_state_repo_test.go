package service

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
)

func setupPostProcessStateRepo(t *testing.T) (*PostProcessStateRepo, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "state.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.PostProcessState{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return NewPostProcessStateRepo(db), db
}

func TestPostProcessStateRepo_UpsertAndScopeIsolation(t *testing.T) {
	repo, db := setupPostProcessStateRepo(t)
	ctx := context.Background()

	if st, err := repo.Get(ctx, "profile_extract", "conversation", "c1"); err != nil || st != nil {
		t.Fatalf("missing row should be nil,nil: %+v err=%v", st, err)
	}
	at1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if err := repo.SaveSuccess(ctx, "profile_extract", "conversation", "c1", `{"t":"a"}`, at1); err != nil {
		t.Fatalf("SaveSuccess: %v", err)
	}
	st, err := repo.Get(ctx, "profile_extract", "conversation", "c1")
	if err != nil || st == nil || st.Cursor != `{"t":"a"}` || st.LastError != "" || st.LastRunAt == nil || !st.LastRunAt.Equal(at1) {
		t.Fatalf("after success row wrong: %+v err=%v", st, err)
	}

	// 失败保留已有 cursor，写 LastError/LastRunAt
	at2 := at1.Add(time.Hour)
	if err := repo.SaveError(ctx, "profile_extract", "conversation", "c1", "boom", at2); err != nil {
		t.Fatalf("SaveError: %v", err)
	}
	st, _ = repo.Get(ctx, "profile_extract", "conversation", "c1")
	if st.Cursor != `{"t":"a"}` || st.LastError != "boom" || st.LastRunAt == nil || !st.LastRunAt.Equal(at2) {
		t.Fatalf("after error row wrong: %+v", st)
	}

	// 再次成功覆盖 cursor 并清 LastError
	at3 := at2.Add(time.Hour)
	if err := repo.SaveSuccess(ctx, "profile_extract", "conversation", "c1", `{"t":"b"}`, at3); err != nil {
		t.Fatalf("SaveSuccess 2: %v", err)
	}
	st, _ = repo.Get(ctx, "profile_extract", "conversation", "c1")
	if st.Cursor != `{"t":"b"}` || st.LastError != "" {
		t.Fatalf("second success should overwrite cursor and clear error: %+v", st)
	}

	// 首次失败也建行（cursor 空串）
	if err := repo.SaveError(ctx, "profile_extract", "conversation", "c2", "first fail", at1); err != nil {
		t.Fatalf("SaveError first: %v", err)
	}
	st, _ = repo.Get(ctx, "profile_extract", "conversation", "c2")
	if st == nil || st.Cursor != "" || st.LastError != "first fail" {
		t.Fatalf("first failure row wrong: %+v", st)
	}

	// scope / consumer 隔离
	if err := repo.SaveSuccess(ctx, "profile_extract", "user", "c1", "u1", at1); err != nil {
		t.Fatalf("SaveSuccess user scope: %v", err)
	}
	if err := repo.SaveSuccess(ctx, "event_assemble", "conversation", "c1", "e1", at1); err != nil {
		t.Fatalf("SaveSuccess other consumer: %v", err)
	}
	if st, _ := repo.Get(ctx, "profile_extract", "conversation", "c1"); st.Cursor != `{"t":"b"}` {
		t.Fatalf("scope isolation broken: %+v", st)
	}

	list, err := repo.ListByConsumer(ctx, "profile_extract")
	if err != nil || len(list) != 3 {
		t.Fatalf("ListByConsumer = %d err=%v", len(list), err)
	}
	var count int64
	db.Model(&model.PostProcessState{}).Count(&count)
	if count != 4 {
		t.Fatalf("expected 4 rows, got %d", count)
	}
}

func TestPostProcessStateRepo_LastErrorTruncateRunes(t *testing.T) {
	repo, _ := setupPostProcessStateRepo(t)
	ctx := context.Background()
	long := strings.Repeat("错", 300) + strings.Repeat("😀", 300)
	if err := repo.SaveError(ctx, "c", "conversation", "s", long, time.Now()); err != nil {
		t.Fatalf("SaveError: %v", err)
	}
	st, err := repo.Get(ctx, "c", "conversation", "s")
	if err != nil || st == nil {
		t.Fatalf("get: %+v err=%v", st, err)
	}
	if n := utf8.RuneCountInString(st.LastError); n != PostProcessLastErrorMaxRunes {
		t.Fatalf("LastError rune len = %d, want %d", n, PostProcessLastErrorMaxRunes)
	}
	short := "短错误"
	if err := repo.SaveError(ctx, "c", "conversation", "s2", short, time.Now()); err != nil {
		t.Fatalf("SaveError short: %v", err)
	}
	st, _ = repo.Get(ctx, "c", "conversation", "s2")
	if st.LastError != short {
		t.Fatalf("short LastError should stay unchanged: %q", st.LastError)
	}
}

func TestPostProcessStateRepo_DeleteAndBatch(t *testing.T) {
	repo, db := setupPostProcessStateRepo(t)
	ctx := context.Background()
	now := time.Now()
	for _, id := range []string{"c1", "c2"} {
		if err := repo.SaveSuccess(ctx, "profile_extract", "conversation", id, "cur-"+id, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.SaveSuccess(ctx, "event_assemble", "user", "u1", "ev", now); err != nil {
		t.Fatal(err)
	}
	if err := repo.DeleteByScope(ctx, "conversation", "c1"); err != nil {
		t.Fatalf("DeleteByScope: %v", err)
	}
	if st, _ := repo.Get(ctx, "profile_extract", "conversation", "c1"); st != nil {
		t.Fatalf("deleted row still present")
	}
	// 幂等
	if err := repo.DeleteByScope(ctx, "conversation", "c1"); err != nil {
		t.Fatalf("DeleteByScope idempotent: %v", err)
	}
	// 用户级行保留
	if st, _ := repo.Get(ctx, "event_assemble", "user", "u1"); st == nil {
		t.Fatalf("user scope should not be deleted")
	}

	// Tx 回滚：删除随事务回滚恢复
	errRollback := db.Transaction(func(tx *gorm.DB) error {
		if err := repo.DeleteByScopeTx(tx, "conversation", "c2"); err != nil {
			return err
		}
		return gorm.ErrInvalidTransaction
	})
	if errRollback == nil {
		t.Fatal("expected tx rollback error")
	}
	if st, _ := repo.Get(ctx, "profile_extract", "conversation", "c2"); st == nil {
		t.Fatal("DeleteByScopeTx should roll back with tx")
	}

	// SaveSuccessTx 回滚后不残留
	errRollback = db.Transaction(func(tx *gorm.DB) error {
		if err := repo.SaveSuccessTx(tx, "profile_extract", "conversation", "c3", "x", now); err != nil {
			return err
		}
		return gorm.ErrInvalidTransaction
	})
	if errRollback == nil {
		t.Fatal("expected tx rollback error")
	}
	if st, _ := repo.Get(ctx, "profile_extract", "conversation", "c3"); st != nil {
		t.Fatalf("SaveSuccessTx should roll back with tx")
	}

	// ExistingScopeIDs / SaveSuccessBatch
	existing, err := repo.ExistingScopeIDs(ctx, "profile_extract", "conversation", []string{"c1", "c2", "c3"})
	if err != nil || !existing["c2"] || existing["c1"] || existing["c3"] {
		t.Fatalf("ExistingScopeIDs wrong: %v err=%v", existing, err)
	}
	if err := repo.SaveSuccessBatch(ctx, []PostProcessSuccessWrite{
		{Consumer: "profile_extract", ScopeType: "conversation", ScopeID: "c1", Cursor: "a"},
		{Consumer: "profile_extract", ScopeType: "conversation", ScopeID: "c3", Cursor: "b"},
	}, now); err != nil {
		t.Fatalf("SaveSuccessBatch: %v", err)
	}
	if st, _ := repo.Get(ctx, "profile_extract", "conversation", "c1"); st == nil || st.Cursor != "a" {
		t.Fatalf("batch c1 wrong: %+v", st)
	}
	if st, _ := repo.Get(ctx, "profile_extract", "conversation", "c3"); st == nil || st.Cursor != "b" {
		t.Fatalf("batch c3 wrong: %+v", st)
	}
}

func TestPostProcessStateRepo_ErrorPaths(t *testing.T) {
	repo, db := setupPostProcessStateRepo(t)
	ctx := context.Background()
	if _, err := repo.Get(ctx, "c", "conversation", "x"); err != nil {
		t.Fatalf("baseline get: %v", err)
	}
	sqlDB, _ := db.DB()
	_ = sqlDB.Close()
	if _, err := repo.Get(ctx, "c", "conversation", "x"); err == nil || !strings.Contains(err.Error(), "get postprocess state") {
		t.Fatalf("Get closed db error = %v", err)
	}
	if err := repo.SaveSuccess(ctx, "c", "conversation", "x", "", time.Now()); err == nil {
		t.Fatal("SaveSuccess closed db should error")
	}
	if err := repo.SaveError(ctx, "c", "conversation", "x", "e", time.Now()); err == nil {
		t.Fatal("SaveError closed db should error")
	}
	if err := repo.DeleteByScope(ctx, "conversation", "x"); err == nil {
		t.Fatal("DeleteByScope closed db should error")
	}
	if _, err := repo.ListByConsumer(ctx, "c"); err == nil {
		t.Fatal("ListByConsumer closed db should error")
	}
	if _, err := repo.ExistingScopeIDs(ctx, "c", "conversation", []string{"x"}); err == nil {
		t.Fatal("ExistingScopeIDs closed db should error")
	}
	if err := repo.SaveSuccessBatch(ctx, []PostProcessSuccessWrite{{Consumer: "c", ScopeType: "conversation", ScopeID: "x"}}, time.Now()); err == nil {
		t.Fatal("SaveSuccessBatch closed db should error")
	}
}

func TestPostProcessStateRepo_BatchAndEmptyEdges(t *testing.T) {
	repo, db := setupPostProcessStateRepo(t)
	ctx := context.Background()
	if err := repo.SaveSuccessBatch(ctx, nil, time.Now()); err != nil {
		t.Fatalf("empty batch should nil: %v", err)
	}
	if got, err := repo.ExistingScopeIDs(ctx, "c", "conversation", nil); err != nil || len(got) != 0 {
		t.Fatalf("empty ExistingScopeIDs wrong: %v err=%v", got, err)
	}
	if err := db.Callback().Create().Before("gorm:create").Register("svc_fail_state_create", func(tx *gorm.DB) {
		if tx.Statement.Table == "postprocess_states" {
			tx.AddError(errors.New("state create boom"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := repo.SaveSuccessBatch(ctx, []PostProcessSuccessWrite{{Consumer: "c", ScopeType: "conversation", ScopeID: "x"}}, time.Now()); err == nil || !strings.Contains(err.Error(), "state create boom") {
		t.Fatalf("SaveSuccessBatchTx error = %v", err)
	}
	if err := repo.SaveSuccess(ctx, "c", "conversation", "x", "cur", time.Now()); err == nil || !strings.Contains(err.Error(), "state create boom") {
		t.Fatalf("SaveSuccessTx error = %v", err)
	}
}
