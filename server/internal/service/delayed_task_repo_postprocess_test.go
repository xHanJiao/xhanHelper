package service

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
)

func setupDelayedTaskPostProcessRepo(t *testing.T) (*DelayedTaskRepo, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "tasks.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.DelayedTask{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return NewDelayedTaskRepo(db), db
}

func TestDelayedTaskRepo_MarkDoneIfUnchanged(t *testing.T) {
	repo, _ := setupDelayedTaskPostProcessRepo(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	job := &model.DelayedTask{ID: "t1", UserID: "u1", TaskType: model.DelayedTaskTypeConversationIdle, Status: "pending", ProcessAt: at}
	if err := repo.Create(ctx, job); err != nil {
		t.Fatal(err)
	}
	// processAt 不一致 → 不更新
	affected, err := repo.MarkDoneIfUnchanged(ctx, "t1", at.Add(time.Second))
	if err != nil || affected != 0 {
		t.Fatalf("mismatched processAt should affect 0: %d err=%v", affected, err)
	}
	// 已改为新时间（debounce）→ 旧时间不匹配
	newAt := at.Add(10 * time.Minute)
	if err := repo.UpdateProcessAtAndMeta(ctx, "t1", newAt, `{"conv_id":"c1"}`); err != nil {
		t.Fatal(err)
	}
	affected, err = repo.MarkDoneIfUnchanged(ctx, "t1", at)
	if err != nil || affected != 0 {
		t.Fatalf("debounced task should not be marked done by old processAt: %d err=%v", affected, err)
	}
	got, _ := repo.FindByID(ctx, "t1")
	if got.Status != "pending" {
		t.Fatalf("task should stay pending, got %s", got.Status)
	}
	// 用最新时间匹配 → done
	affected, err = repo.MarkDoneIfUnchanged(ctx, "t1", newAt)
	if err != nil || affected != 1 {
		t.Fatalf("matching processAt should affect 1: %d err=%v", affected, err)
	}
	got, _ = repo.FindByID(ctx, "t1")
	if got.Status != "done" {
		t.Fatalf("status = %s, want done", got.Status)
	}
	// 已 done 再不匹配
	affected, _ = repo.MarkDoneIfUnchanged(ctx, "t1", newAt)
	if affected != 0 {
		t.Fatalf("done task should affect 0, got %d", affected)
	}
	// 不存在 id
	affected, _ = repo.MarkDoneIfUnchanged(ctx, "missing", newAt)
	if affected != 0 {
		t.Fatalf("missing task should affect 0")
	}
	// 错误路径
	closedRepo, db := setupDelayedTaskPostProcessRepo(t)
	sqlDB, _ := db.DB()
	_ = sqlDB.Close()
	if _, err := closedRepo.MarkDoneIfUnchanged(ctx, "t1", at); err == nil {
		t.Fatal("closed db should error")
	}
}

func TestDelayedTaskRepo_ListByTypeAfterAndUpdateFieldsTx(t *testing.T) {
	repo, db := setupDelayedTaskPostProcessRepo(t)
	ctx := context.Background()
	at := time.Now()
	rows := []model.DelayedTask{
		{ID: "a", UserID: "u1", TaskType: model.DelayedTaskTypeSessionEndLegacy, Status: "pending", ProcessAt: at, TaskMeta: `{"conv_id":"c1"}`},
		{ID: "b", UserID: "u1", TaskType: model.DelayedTaskTypeConversationIdle, Status: "pending", ProcessAt: at, TaskMeta: `{"conv_id":"c2"}`},
		{ID: "c", UserID: "u1", TaskType: model.DelayedTaskTypeSessionEndLegacy, Status: "done", ProcessAt: at, TaskMeta: `{}`},
		{ID: "d", UserID: "u1", TaskType: model.DelayedTaskTypeSessionEndLegacy, Status: "failed", ProcessAt: at, TaskMeta: `{"conv_id":"c3"}`},
		{ID: "e", UserID: "u1", TaskType: model.DelayedTaskTypeSessionEndLegacy, Status: "pending", ProcessAt: at, TaskMeta: `{"conv_id":"c4"}`},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	page1, err := repo.ListByTypeAfter(ctx, model.DelayedTaskTypeSessionEndLegacy, []string{"pending", "failed"}, "", 2)
	if err != nil || len(page1) != 2 || page1[0].ID != "a" || page1[1].ID != "d" {
		t.Fatalf("page1 wrong: %+v err=%v", page1, err)
	}
	page2, err := repo.ListByTypeAfter(ctx, model.DelayedTaskTypeSessionEndLegacy, []string{"pending", "failed"}, page1[1].ID, 2)
	if err != nil || len(page2) != 1 || page2[0].ID != "e" {
		t.Fatalf("page2 wrong: %+v err=%v", page2, err)
	}
	// Tx 版本原地改类型后分页不跳行
	after := ""
	var seen []string
	if err := db.Transaction(func(tx *gorm.DB) error {
		for {
			page, err := repo.ListByTypeAfterTx(tx, model.DelayedTaskTypeSessionEndLegacy, []string{"pending", "failed"}, after, 1)
			if err != nil {
				return err
			}
			if len(page) == 0 {
				break
			}
			after = page[0].ID
			seen = append(seen, page[0].ID)
			if err := repo.UpdateFieldsTx(tx, page[0].ID, map[string]any{
				"task_type": model.DelayedTaskTypeConversationIdle,
				"status":    "pending",
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("tx loop: %v", err)
	}
	if len(seen) != 3 || seen[0] != "a" || seen[1] != "d" || seen[2] != "e" {
		t.Fatalf("tx pagination wrong: %v", seen)
	}
	// 失败路径
	sqlDB, _ := db.DB()
	_ = sqlDB.Close()
	if _, err := repo.ListByTypeAfter(ctx, model.DelayedTaskTypeSessionEndLegacy, []string{"pending"}, "", 10); err == nil {
		t.Fatal("closed db ListByTypeAfter should error")
	}
}

func TestDelayedTaskRepo_ConditionalRetryAndMarkFailed(t *testing.T) {
	repo, _ := setupDelayedTaskPostProcessRepo(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	job := &model.DelayedTask{ID: "retry1", UserID: "u1", TaskType: model.DelayedTaskTypeConversationIdle, Status: "pending", ProcessAt: at}
	if err := repo.Create(ctx, job); err != nil {
		t.Fatal(err)
	}
	// 不匹配 processAt → 不更新
	affected, err := repo.ScheduleRetryIfUnchanged(ctx, "retry1", 0, at.Add(time.Second), 2*time.Minute)
	if err != nil || affected != 0 {
		t.Fatalf("mismatched ScheduleRetryIfUnchanged affected=%d err=%v", affected, err)
	}
	// 匹配 → retry_count+1 且 process_at 更新
	affected, err = repo.ScheduleRetryIfUnchanged(ctx, "retry1", 0, at, 2*time.Minute)
	if err != nil || affected != 1 {
		t.Fatalf("matching ScheduleRetryIfUnchanged affected=%d err=%v", affected, err)
	}
	got, _ := repo.FindByID(ctx, "retry1")
	if got.Status != "pending" || got.RetryCount != 1 || !got.ProcessAt.After(at) {
		t.Fatalf("retry update wrong: %+v", got)
	}
	// MarkFailedIfUnchanged：不匹配不动
	affected, err = repo.MarkFailedIfUnchanged(ctx, "retry1", 1, at)
	if err != nil || affected != 0 {
		t.Fatalf("mismatched MarkFailedIfUnchanged affected=%d err=%v", affected, err)
	}
	affected, err = repo.MarkFailedIfUnchanged(ctx, "retry1", 1, got.ProcessAt)
	if err != nil || affected != 1 {
		t.Fatalf("matching MarkFailedIfUnchanged affected=%d err=%v", affected, err)
	}
	got, _ = repo.FindByID(ctx, "retry1")
	if got.Status != "failed" || got.RetryCount != 2 {
		t.Fatalf("failed update wrong: %+v", got)
	}
	// 错误路径
	closedRepo, db := setupDelayedTaskPostProcessRepo(t)
	sqlDB, _ := db.DB()
	_ = sqlDB.Close()
	if _, err := closedRepo.ScheduleRetryIfUnchanged(ctx, "x", 0, at, time.Minute); err == nil {
		t.Fatal("closed db ScheduleRetryIfUnchanged should error")
	}
	if _, err := closedRepo.MarkFailedIfUnchanged(ctx, "x", 0, at); err == nil {
		t.Fatal("closed db MarkFailedIfUnchanged should error")
	}
}

func TestDelayedTaskRepo_ListByTypeAfterDefaultsAndFilters(t *testing.T) {
	repo, db := setupDelayedTaskPostProcessRepo(t)
	ctx := context.Background()
	at := time.Now()
	rows := []model.DelayedTask{
		{ID: "a", UserID: "u1", TaskType: model.DelayedTaskTypeSessionEndLegacy, Status: "pending", ProcessAt: at},
		{ID: "b", UserID: "u1", TaskType: model.DelayedTaskTypeSessionEndLegacy, Status: "failed", ProcessAt: at},
		{ID: "c", UserID: "u1", TaskType: model.DelayedTaskTypeSessionEndLegacy, Status: "done", ProcessAt: at},
		{ID: "d", UserID: "u1", TaskType: model.DelayedTaskTypeConversationIdle, Status: "pending", ProcessAt: at},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	// statuses 过滤：只返回 pending/failed
	all, err := repo.ListByTypeAfter(ctx, model.DelayedTaskTypeSessionEndLegacy, []string{"pending", "failed"}, "", 0)
	if err != nil || len(all) != 2 || all[0].ID != "a" || all[1].ID != "b" {
		t.Fatalf("filter/default limit wrong: %+v err=%v", all, err)
	}
	// afterID 边界
	after, err := repo.ListByTypeAfter(ctx, model.DelayedTaskTypeSessionEndLegacy, []string{"pending", "failed"}, "a", 10)
	if err != nil || len(after) != 1 || after[0].ID != "b" {
		t.Fatalf("afterID wrong: %+v err=%v", after, err)
	}
	// 不匹配状态 → 空
	none, err := repo.ListByTypeAfter(ctx, model.DelayedTaskTypeSessionEndLegacy, []string{"done"}, "", 10)
	if err != nil || len(none) != 1 || none[0].ID != "c" {
		t.Fatalf("status filter wrong: %+v err=%v", none, err)
	}
}

func TestDelayedTaskRepo_FindByIDErrorAndMissing(t *testing.T) {
	repo, db := setupDelayedTaskPostProcessRepo(t)
	ctx := context.Background()
	if got, err := repo.FindByID(ctx, "missing"); err != nil || got != nil {
		t.Fatalf("missing should return nil,nil: %+v err=%v", got, err)
	}
	sqlDB, _ := db.DB()
	_ = sqlDB.Close()
	if _, err := repo.FindByID(ctx, "x"); err == nil {
		t.Fatal("closed db FindByID should error")
	}
}
