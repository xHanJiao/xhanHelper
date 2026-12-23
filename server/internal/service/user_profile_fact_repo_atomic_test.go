package service

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
)

func setupAtomicFactRepo(t *testing.T) (*UserProfileFactRepo, *gorm.DB, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "facts.db")
	db, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.UserProfileFact{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return NewUserProfileFactRepo(db), db, dbPath
}

func TestUserProfileFactRepo_ReconcileFieldsAtomic(t *testing.T) {
	repo, db, _ := setupAtomicFactRepo(t)
	ctx := context.Background()

	// 字段 a 先写入一条 active 事实；字段 b 触发失败（trigger）→ 整体回滚，a 的 evidence_count 不变
	if err := repo.ReconcileFieldsAtomic(ctx, "u1", map[string][]FactInput{
		"称呼": {{Value: "小明", UserStated: true}},
	}, "batch-0"); err != nil {
		t.Fatalf("initial seed: %v", err)
	}
	if err := db.Exec(`CREATE TRIGGER fail_b BEFORE INSERT ON user_profile_facts
		WHEN NEW.field = '职业阶段'
		BEGIN SELECT RAISE(ABORT, 'boom-b'); END;`).Error; err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	err := repo.ReconcileFieldsAtomic(ctx, "u1", map[string][]FactInput{
		"称呼":   {{Value: "小明", UserStated: true}},
		"职业阶段": {{Value: "后端工程师", UserStated: true}},
	}, "batch-1")
	if err == nil || !strings.Contains(err.Error(), "职业阶段") {
		t.Fatalf("expected atomic failure on 职业阶段, got %v", err)
	}
	// 称呼 evidence_count 必须仍为 1（回滚），职业阶段无行
	facts, _ := repo.ListAllByUser(ctx, "u1")
	if len(facts) != 1 || facts[0].Field != "称呼" || facts[0].EvidenceCount != 1 {
		t.Fatalf("atomic rollback failed: %+v", facts)
	}
	if err := db.Exec("DROP TRIGGER fail_b").Error; err != nil {
		t.Fatal(err)
	}
	// 重试同一批：称呼 evidence_count 只 +1（从 1→2），职业阶段新增
	if err := repo.ReconcileFieldsAtomic(ctx, "u1", map[string][]FactInput{
		"称呼":   {{Value: "小明", UserStated: true}},
		"职业阶段": {{Value: "后端工程师", UserStated: true}},
	}, "batch-2"); err != nil {
		t.Fatalf("retry atomic: %v", err)
	}
	facts, _ = repo.ListAllByUser(ctx, "u1")
	if len(facts) != 2 {
		t.Fatalf("expected 2 facts, got %+v", facts)
	}
	for _, f := range facts {
		if f.Field == "称呼" && f.EvidenceCount != 2 {
			t.Fatalf("称呼 evidence_count = %d, want 2", f.EvidenceCount)
		}
		if f.Field == "职业阶段" && (f.EvidenceCount != 1 || f.Status != model.FactStatusActive) {
			t.Fatalf("职业阶段 wrong after retry: %+v", f)
		}
	}
	// 空 map no-op
	if err := repo.ReconcileFieldsAtomic(ctx, "u1", nil, "batch-3"); err != nil {
		t.Fatalf("empty fields should no-op: %v", err)
	}
	// 清空字段（nil slice 值）走原子事务
	if err := repo.ReconcileFieldsAtomic(ctx, "u1", map[string][]FactInput{"职业阶段": nil}, "batch-4"); err != nil {
		t.Fatalf("clear field: %v", err)
	}
	facts, _ = repo.ListAllByUser(ctx, "u1")
	for _, f := range facts {
		if f.Field == "职业阶段" && f.Status != model.FactStatusOutdated {
			t.Fatalf("cleared field should be outdated: %+v", f)
		}
	}
	// 错误路径：闭库
	sqlDB, _ := db.DB()
	_ = sqlDB.Close()
	if err := repo.ReconcileFieldsAtomic(ctx, "u1", map[string][]FactInput{"称呼": {{Value: "x", UserStated: true}}}, "batch-5"); err == nil {
		t.Fatal("closed db should error")
	}
}

// SQLite 事务先读后写遇并发写锁时有限重试；锁释放后本次对账成功且只生效一次。
func TestUserProfileFactRepo_ReconcileFieldsAtomic_RetriesSQLiteBusy(t *testing.T) {
	repo, _, dbPath := setupAtomicFactRepo(t)
	ctx := context.Background()
	other, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	conn, err := other.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		time.Sleep(50 * time.Millisecond)
		_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		_ = conn.Close()
		close(done)
	}()
	err = repo.ReconcileFieldsAtomic(ctx, "u1", map[string][]FactInput{
		"称呼": {{Value: "小明", UserStated: true}},
	}, "batch-retry")
	<-done
	if err != nil {
		t.Fatalf("retry should succeed after lock release: %v", err)
	}
	facts, _ := repo.ListAllByUser(ctx, "u1")
	if len(facts) != 1 || facts[0].EvidenceCount != 1 {
		t.Fatalf("expected single fact with evidence 1, got %+v", facts)
	}
}

func TestReconcileFieldsAtomic_BusyRetryStopsOnContextCancel(t *testing.T) {
	repo, _, dbPath := setupAtomicFactRepo(t)
	ctx := context.Background()
	other, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	conn, err := other.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	holdCtx, cancel := context.WithTimeout(ctx, 15*time.Millisecond)
	defer cancel()
	err = repo.ReconcileFieldsAtomic(holdCtx, "u1", map[string][]FactInput{"称呼": {{Value: "小明", UserStated: true}}}, "batch-cancel")
	_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
	_ = conn.Close()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("context timeout while retrying should return DeadlineExceeded, got %v", err)
	}
}
