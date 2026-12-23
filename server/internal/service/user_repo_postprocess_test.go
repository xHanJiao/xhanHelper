package service

import (
	"context"
	"path/filepath"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
)

func TestUserRepo_ListIDsAfterPagination(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "users.db")+"?_busy_timeout=5000"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.User{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	for _, id := range []string{"u01", "u02", "u03", "u04", "u05"} {
		if err := db.Create(&model.User{ID: id, Username: "name-" + id, PasswordHash: "x"}).Error; err != nil {
			t.Fatalf("seed user %s: %v", id, err)
		}
	}
	repo := NewUserRepo(db, 60, 8)
	ctx := context.Background()

	p1, err := repo.ListIDsAfter(ctx, "", 2)
	if err != nil || len(p1) != 2 || p1[0] != "u01" || p1[1] != "u02" {
		t.Fatalf("page1 wrong: %v err=%v", p1, err)
	}
	p2, err := repo.ListIDsAfter(ctx, p1[1], 2)
	if err != nil || len(p2) != 2 || p2[0] != "u03" || p2[1] != "u04" {
		t.Fatalf("page2 wrong: %v err=%v", p2, err)
	}
	p3, err := repo.ListIDsAfter(ctx, p2[1], 2)
	if err != nil || len(p3) != 1 || p3[0] != "u05" {
		t.Fatalf("page3 wrong: %v err=%v", p3, err)
	}
	rest, err := repo.ListIDsAfter(ctx, "u05", 2)
	if err != nil || len(rest) != 0 {
		t.Fatalf("rest wrong: %v err=%v", rest, err)
	}
	// limit<=0 默认 200
	all, err := repo.ListIDsAfter(ctx, "", 0)
	if err != nil || len(all) != 5 {
		t.Fatalf("limit<=0 should default: %v err=%v", all, err)
	}
	sqlDB, _ := db.DB()
	_ = sqlDB.Close()
	if _, err := repo.ListIDsAfter(ctx, "", 10); err == nil {
		t.Fatal("closed db ListIDsAfter should error")
	}
}
