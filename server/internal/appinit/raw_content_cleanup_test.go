package appinit

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/config"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func setupRawRepo(t *testing.T) (*service.RawContentRepo, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.RawContent{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return service.NewRawContentRepo(db), db
}

func TestRunRawContentCleanupOnce_TwoStage(t *testing.T) {
	repo, db := setupRawRepo(t)
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	old1 := &model.RawContent{ID: "old1", UserID: "u1", MimeType: "text/plain", Content: "a", CreatedAt: now.Add(-20 * 24 * time.Hour)}
	old2 := &model.RawContent{ID: "old2", UserID: "u1", MimeType: "text/plain", Content: "b", CreatedAt: now.Add(-15 * 24 * time.Hour)}
	recent := &model.RawContent{ID: "recent", UserID: "u1", MimeType: "text/plain", Content: "c", CreatedAt: now.Add(-time.Hour)}
	expiredSoft := &model.RawContent{ID: "softOld", UserID: "u1", MimeType: "text/plain", Content: "d", CreatedAt: now.Add(-20 * 24 * time.Hour), DeletedAt: gorm.DeletedAt{Time: now.Add(-30 * time.Hour), Valid: true}}
	recentSoft := &model.RawContent{ID: "softNew", UserID: "u1", MimeType: "text/plain", Content: "e", CreatedAt: now.Add(-20 * 24 * time.Hour), DeletedAt: gorm.DeletedAt{Time: now.Add(-time.Hour), Valid: true}}
	for _, row := range []*model.RawContent{old1, old2, recent, expiredSoft, recentSoft} {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("seed %s: %v", row.ID, err)
		}
	}

	if err := runRawContentCleanupOnce(context.Background(), repo, 14, 24*time.Hour, 1, now); err != nil {
		t.Fatalf("cleanup: %v", err)
	}

	var rows []model.RawContent
	if err := db.Unscoped().Order("id").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]model.RawContent, len(rows))
	for _, r := range rows {
		byID[r.ID] = r
	}
	if _, exists := byID["softOld"]; exists {
		t.Error("soft-deleted row past grace period should be physically purged")
	}
	if len(byID) != 4 {
		t.Fatalf("expected 4 remaining rows, got %d", len(byID))
	}
	if !byID["old1"].DeletedAt.Valid || !byID["old2"].DeletedAt.Valid {
		t.Errorf("expired rows should be soft-deleted (batch loop must cover all): %+v %+v", byID["old1"].DeletedAt, byID["old2"].DeletedAt)
	}
	if byID["old1"].DeletedAt.Time != now {
		t.Errorf("soft delete timestamp should be now, got %v", byID["old1"].DeletedAt.Time)
	}
	if byID["recent"].DeletedAt.Valid {
		t.Error("recent row should stay alive")
	}
	if !byID["softNew"].DeletedAt.Valid {
		t.Error("soft-deleted row within grace period should remain soft-deleted")
	}
}

func TestRunRawContentCleanupOnce_CanceledContext(t *testing.T) {
	repo, db := setupRawRepo(t)
	if err := db.Create(&model.RawContent{ID: "old", UserID: "u1", MimeType: "text/plain", Content: "a", CreatedAt: time.Now().Add(-100 * 24 * time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := runRawContentCleanupOnce(ctx, repo, 14, 24*time.Hour, 500, time.Now())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	var row model.RawContent
	if err := db.Unscoped().Where("id = ?", "old").First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.DeletedAt.Valid {
		t.Error("canceled cleanup must not touch rows")
	}
}

func TestInitRawContentCleanup_DisabledAndFallbackWarnings(t *testing.T) {
	repo, _ := setupRawRepo(t)
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })

	disabled := true
	closedBg := func() context.Context {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		return ctx
	}
	InitRawContentCleanup(&config.Config{Server: config.ServerConfig{DisableBackgroundTasks: &disabled}}, repo, closedBg())
	if !strings.Contains(buf.String(), "background tasks disabled, cleanup skipped") {
		t.Errorf("disabled should log skip: %s", buf.String())
	}

	buf.Reset()
	InitRawContentCleanup(&config.Config{Archive: config.ArchiveConfig{AfterDays: 0}, RawContents: config.RawContentsConfig{PurgeAfterHours: 24, CleanupIntervalHours: 24, CleanupBatchRows: 500}}, repo, closedBg())
	if !strings.Contains(buf.String(), "WARNING") || !strings.Contains(buf.String(), "14 days") {
		t.Errorf("archive off should log TTL fallback warning once: %s", buf.String())
	}
	// 给刚起的 runner goroutine 一点时间在取消的 ctx 上退出
	time.Sleep(10 * time.Millisecond)
}
