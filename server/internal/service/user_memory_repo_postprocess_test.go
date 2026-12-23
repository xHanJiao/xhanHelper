package service

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
)

func setupPostProcessMemoryRepo(t *testing.T) (*UserMemoryRepo, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "mem.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.UserMemory{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return NewUserMemoryRepo(db), db
}

func seedMemoryRow(t *testing.T, db *gorm.DB, id, userID string, updatedAt time.Time, value string) {
	t.Helper()
	row := model.UserMemory{
		ID: id, UserID: userID, MemoryKey: id, ContentHash: id, MemoryValue: value,
		Topic: id, CreatedAt: updatedAt, UpdatedAt: updatedAt,
	}
	if err := db.Create(&row).Error; err != nil {
		t.Fatalf("seed memory: %v", err)
	}
	// GORM autoUpdateTime 可能覆盖 UpdatedAt，显式回写
	if err := db.Model(&model.UserMemory{}).Where("id = ?", id).UpdateColumn("updated_at", updatedAt).Error; err != nil {
		t.Fatalf("pin updated_at: %v", err)
	}
}

func TestUserMemoryRepo_NonContentUpdatesKeepUpdatedAt(t *testing.T) {
	repo, db := setupPostProcessMemoryRepo(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	seedMemoryRow(t, db, "m1", "u1", base, "内容")
	seedMemoryRow(t, db, "m2", "u1", base, "内容2")

	if err := repo.BatchUpdateConfirm(ctx, []string{"m1"}); err != nil {
		t.Fatalf("BatchUpdateConfirm: %v", err)
	}
	got, _ := repo.FindByID(ctx, "u1", "m1")
	if got.ConfirmCount != 1 || !got.UpdatedAt.Equal(base) {
		t.Fatalf("BatchUpdateConfirm must not change updated_at: %+v", got)
	}
	if err := repo.SetRating(ctx, "u1", "m1", 1); err != nil {
		t.Fatalf("SetRating: %v", err)
	}
	got, _ = repo.FindByID(ctx, "u1", "m1")
	if got.Rating != 1 || !got.UpdatedAt.Equal(base) {
		t.Fatalf("SetRating must not change updated_at: %+v", got)
	}
	// 空 id 报错
	if err := repo.SetRating(ctx, "u1", "", 1); err == nil {
		t.Fatal("SetRating empty id should error")
	}
	// 内容 Update 会推进 updated_at
	time.Sleep(2 * time.Millisecond)
	facts := "[]"
	if err := repo.Update(ctx, "m1", "新topic", "新内容", &facts); err != nil {
		t.Fatalf("Update: %v", err)
	}
	got, _ = repo.FindByID(ctx, "u1", "m1")
	if !got.UpdatedAt.After(base) {
		t.Fatalf("content Update should advance updated_at: %+v", got)
	}
	if got.Topic != "新topic" || got.MemoryValue != "新内容" {
		t.Fatalf("content Update wrong: %+v", got)
	}
	if err := repo.Update(ctx, "", "t", "v", nil); err == nil {
		t.Fatal("Update empty id should error")
	}
}

func TestUserMemoryRepo_ListChangedAfter(t *testing.T) {
	repo, db := setupPostProcessMemoryRepo(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	seedMemoryRow(t, db, "m1", "u1", base, "a")
	seedMemoryRow(t, db, "m2", "u1", base, "b")
	seedMemoryRow(t, db, "m3", "u1", base.Add(time.Second), "c")
	seedMemoryRow(t, db, "other", "u2", base, "other")

	// 零值 → 全部按 (updated_at,id) 升序，不串用户
	all, err := repo.ListChangedAfter(ctx, "u1", time.Time{}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 || all[0].ID != "m1" || all[1].ID != "m2" || all[2].ID != "m3" {
		t.Fatalf("all wrong: %+v", all)
	}
	// ids 为空且 t 非零 → updated_at >= t
	cur, err := repo.ListChangedAfter(ctx, "u1", base, nil, 2)
	if err != nil || len(cur) != 2 || cur[0].ID != "m1" || cur[1].ID != "m2" {
		t.Fatalf("ids empty >= t wrong: %+v err=%v", cur, err)
	}
	// ids 非空 → updated_at > t OR (updated_at = t AND id NOT IN ids)
	next, err := repo.ListChangedAfter(ctx, "u1", base, []string{"m1"}, 10)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range next {
		ids = append(ids, m.ID)
	}
	if strings.Join(ids, ",") != "m2,m3" {
		t.Fatalf("ids filter wrong: %v", ids)
	}
	// 游标推进后，同时间戳迟到的新 ID 仍能查到
	seedMemoryRow(t, db, "m2b", "u1", base, "late")
	next2, err := repo.ListChangedAfter(ctx, "u1", base, []string{"m1", "m2"}, 10)
	if err != nil {
		t.Fatal(err)
	}
	var ids2 []string
	for _, m := range next2 {
		ids2 = append(ids2, m.ID)
	}
	if strings.Join(ids2, ",") != "m2b,m3" {
		t.Fatalf("late same-timestamp id should be returned: %v", ids2)
	}
	// 错误路径
	sqlDB, _ := db.DB()
	_ = sqlDB.Close()
	if _, err := repo.ListChangedAfter(ctx, "u1", base, nil, 10); err == nil || !strings.Contains(err.Error(), "list changed memories") {
		t.Fatalf("closed db error = %v", err)
	}
}

func TestUserMemoryRepo_LatestMemoryUpdatesByUsers(t *testing.T) {
	repo, db := setupPostProcessMemoryRepo(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	seedMemoryRow(t, db, "u1a", "u1", base, "a")
	seedMemoryRow(t, db, "u1b", "u1", base, "b")
	seedMemoryRow(t, db, "u1c", "u1", base.Add(time.Second), "c")
	seedMemoryRow(t, db, "u2a", "u2", base, "other")

	out, err := repo.LatestMemoryUpdatesByUsers(ctx, []string{"u1", "u2", "u3"})
	if err != nil {
		t.Fatal(err)
	}
	u1, ok := out["u1"]
	if !ok || !u1.UpdatedAt.Equal(base.Add(time.Second)) || len(u1.IDs) != 1 || u1.IDs[0] != "u1c" {
		t.Fatalf("u1 latest wrong: %+v", u1)
	}
	u2 := out["u2"]
	if len(u2.IDs) != 1 || u2.IDs[0] != "u2a" {
		t.Fatalf("u2 latest wrong: %+v", u2)
	}
	if _, ok := out["u3"]; ok {
		t.Fatal("u3 has no memories")
	}
	// 同刻多行 ties
	db.Model(&model.UserMemory{}).Where("id = ?", "u2a").UpdateColumn("updated_at", base)
	seedMemoryRow(t, db, "u2b", "u2", base, "same")
	out2, err := repo.LatestMemoryUpdatesByUsers(ctx, []string{"u2"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out2["u2"].IDs) != 2 {
		t.Fatalf("same-timestamp ties should all be included: %+v", out2["u2"])
	}
	// Tx 版本
	if err := db.Transaction(func(tx *gorm.DB) error {
		got, terr := repo.LatestMemoryUpdatesByUsersTx(tx, []string{"u1"})
		if terr != nil {
			return terr
		}
		if len(got["u1"].IDs) != 1 {
			t.Fatalf("tx latest wrong: %+v", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// 空输入
	if got, err := repo.LatestMemoryUpdatesByUsers(ctx, nil); err != nil || len(got) != 0 {
		t.Fatalf("empty users: %+v err=%v", got, err)
	}
	sqlDB, _ := db.DB()
	_ = sqlDB.Close()
	if _, err := repo.LatestMemoryUpdatesByUsers(ctx, []string{"u1"}); err == nil {
		t.Fatal("closed db should error")
	}
}
