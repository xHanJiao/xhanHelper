package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"xhan-helper/internal/model"
)

func newRawContentTestRepo(t *testing.T) (*RawContentRepo, *gorm.DB) {
	t.Helper()
	db := newSvcTestDB(t, &model.RawContent{})
	return NewRawContentRepo(db), db
}

func TestRawContentRepo_StoreGetAndOwnership(t *testing.T) {
	repo, _ := newRawContentTestRepo(t)
	ctx := context.Background()

	id, err := repo.Store(ctx, "u1", "text/markdown", "完整原文", model.RawContentRefConversation, "conv1", true)
	if err != nil {
		t.Fatalf("Store: %v", err)
	}
	if id == "" {
		t.Fatal("raw id should not be empty")
	}
	row, err := repo.Get(ctx, id, "u1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if row.Content != "完整原文" || row.SizeBytes != int64(len("完整原文")) || row.MimeType != "text/markdown" ||
		row.RefType != model.RawContentRefConversation || row.RefID != "conv1" || !row.Untrusted {
		t.Errorf("row = %+v", row)
	}

	// 别人的 raw_id 与不存在一致：ErrRecordNotFound
	if _, err := repo.Get(ctx, id, "u2"); err != gorm.ErrRecordNotFound {
		t.Errorf("other user Get err = %v, want ErrRecordNotFound", err)
	}
	if _, err := repo.Get(ctx, "missing", "u1"); err != gorm.ErrRecordNotFound {
		t.Errorf("missing Get err = %v, want ErrRecordNotFound", err)
	}

	// 非法 UTF-8 拒绝写入
	if _, err := repo.Store(ctx, "u1", "text/plain", string([]byte{0xff, 0xfe}), "", "", false); err == nil {
		t.Error("invalid UTF-8 should be rejected")
	}

	// 每次 Store 都是新 raw_id（不按内容去重），旧快照独立
	id2, err := repo.Store(ctx, "u1", "text/markdown", "完整原文", model.RawContentRefConversation, "conv1", true)
	if err != nil {
		t.Fatalf("Store 2: %v", err)
	}
	if id2 == id {
		t.Error("each Store must create a new raw_id")
	}
}

func TestRawContentRepo_TwoStageCleanup(t *testing.T) {
	repo, db := newRawContentTestRepo(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

	old := now.Add(-15 * 24 * time.Hour)
	fresh := now.Add(-2 * 24 * time.Hour)
	for _, id := range []string{"old1", "old2", "old3", "fresh"} {
		created := old
		if id == "fresh" {
			created = fresh
		}
		db.Create(&model.RawContent{ID: id, UserID: "u1", MimeType: "text/plain", Content: id, SizeBytes: int64(len(id)), CreatedAt: created})
	}

	// 第一段：14 天 TTL 软删；batch=2 覆盖分批循环
	if err := repo.Cleanup(ctx, 14, 24*time.Hour, 2, now); err != nil {
		t.Fatalf("Cleanup TTL: %v", err)
	}
	var softDeleted int64
	db.Unscoped().Model(&model.RawContent{}).Where("deleted_at IS NOT NULL").Count(&softDeleted)
	if softDeleted != 3 {
		t.Fatalf("expected 3 soft-deleted, got %d", softDeleted)
	}
	var visible int64
	db.Model(&model.RawContent{}).Count(&visible)
	if visible != 1 {
		t.Fatalf("soft-deleted rows must be invisible to default queries, visible=%d", visible)
	}
	if _, err := repo.Get(ctx, "old1", "u1"); err != gorm.ErrRecordNotFound {
		t.Errorf("soft-deleted row should not be readable, err=%v", err)
	}

	// 宽限未到（deleted_at=now，23h 后）：不硬删
	if err := repo.Cleanup(ctx, 14, 24*time.Hour, 2, now.Add(23*time.Hour)); err != nil {
		t.Fatalf("Cleanup grace: %v", err)
	}
	var total int64
	db.Unscoped().Model(&model.RawContent{}).Where("id IN ?", []string{"old1", "old2", "old3"}).Count(&total)
	if total != 3 {
		t.Fatalf("rows within grace period must stay, got %d", total)
	}

	// 超过 24h 宽限：分批物理硬删
	repo2 := repo
	if err := repo2.Cleanup(ctx, 14, 24*time.Hour, 2, now.Add(25*time.Hour)); err != nil {
		t.Fatalf("Cleanup hard delete: %v", err)
	}
	db.Unscoped().Model(&model.RawContent{}).Where("id IN ?", []string{"old1", "old2", "old3"}).Count(&total)
	if total != 0 {
		t.Fatalf("soft-deleted rows past grace must be hard deleted, %d remain", total)
	}
	db.Model(&model.RawContent{}).Where("id = ?", "fresh").Count(&total)
	if total != 1 {
		t.Errorf("fresh row should stay, got %d", total)
	}

	// 幂等：再跑一次无变化
	if err := repo.Cleanup(ctx, 14, 24*time.Hour, 2, now.Add(25*time.Hour)); err != nil {
		t.Fatalf("idempotent Cleanup: %v", err)
	}
}

func TestRawContentRepo_PurgeByRefHardDeletes(t *testing.T) {
	repo, db := newRawContentTestRepo(t)
	ctx := context.Background()

	_, _ = repo.Store(ctx, "u1", "text/plain", "a", model.RawContentRefConversation, "conv1", false)
	_, _ = repo.Store(ctx, "u1", "text/plain", "b", model.RawContentRefConversation, "conv2", false)
	n, err := repo.PurgeByRef(ctx, model.RawContentRefConversation, "conv1")
	if err != nil || n != 1 {
		t.Fatalf("PurgeByRef n=%d err=%v", n, err)
	}
	var count int64
	db.Unscoped().Model(&model.RawContent{}).Where("ref_id = ?", "conv1").Count(&count)
	if count != 0 {
		t.Error("purged raw content must be hard deleted")
	}
	db.Unscoped().Model(&model.RawContent{}).Where("ref_id = ?", "conv2").Count(&count)
	if count != 1 {
		t.Error("other ref must remain")
	}
}

func TestRawContentRepo_CleanupCtxCancel(t *testing.T) {
	repo, _ := newRawContentTestRepo(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := repo.Cleanup(ctx, 14, time.Hour, 10, time.Now())
	if err == nil || !strings.Contains(err.Error(), "context canceled") {
		t.Errorf("expected context canceled error, got %v", err)
	}
}
