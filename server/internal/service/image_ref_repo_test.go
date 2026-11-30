package service

import (
	"context"
	"path/filepath"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
)

func setupImageRefRepo(t *testing.T) (*ImageRefRepo, *gorm.DB, func()) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "refs.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Artifact{}, &model.Document{}, &model.ImageAsset{}, &model.ImageRef{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	cleanup := func() {
		if sqlDB, _ := db.DB(); sqlDB != nil {
			sqlDB.Close()
		}
	}
	return NewImageRefRepo(db), db, cleanup
}

func seedArtifact(t *testing.T, db *gorm.DB, id string) {
	t.Helper()
	if err := db.Create(&model.Artifact{
		ID: id, UserID: "u1", ConversationID: "c1", Title: "t", Summary: "s", HTML: "<html>x</html>",
	}).Error; err != nil {
		t.Fatalf("seed artifact %s: %v", id, err)
	}
}

func seedAsset(t *testing.T, db *gorm.DB, id string) {
	t.Helper()
	if err := db.Create(&model.ImageAsset{
		ID: id, UserID: "u1", Ext: "png", Mime: "image/png", Bytes: 1,
		Visibility: model.ImageVisibilityPrivate, Source: model.ImageSourceChat,
	}).Error; err != nil {
		t.Fatalf("seed asset %s: %v", id, err)
	}
}

func TestImageRefSyncReplacesSet(t *testing.T) {
	repo, _, cleanup := setupImageRefRepo(t)
	defer cleanup()
	ctx := context.Background()

	if err := repo.Sync(ctx, model.ImageOwnerArtifact, "a1", []string{"i1", "i2", "i1", ""}); err != nil {
		t.Fatalf("sync: %v", err)
	}
	got, err := repoHas(ctx, repo, "a1")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("应去重成 2 条，实际 %v", got)
	}

	// 换集合：旧图必须解绑，新图绑定
	if err := repo.Sync(ctx, model.ImageOwnerArtifact, "a1", []string{"i2", "i3"}); err != nil {
		t.Fatalf("sync2: %v", err)
	}
	got, _ = repoHas(ctx, repo, "a1")
	if len(got) != 2 || got["i2"] != true || got["i3"] != true || got["i1"] {
		t.Fatalf("集合没对齐: %v", got)
	}

	// 空集合 = 全解绑
	if err := repo.Sync(ctx, model.ImageOwnerArtifact, "a1", nil); err != nil {
		t.Fatalf("sync empty: %v", err)
	}
	if got, _ = repoHas(ctx, repo, "a1"); len(got) != 0 {
		t.Fatalf("空集合应清空，实际 %v", got)
	}
}

func TestImageRefHasAndUnpin(t *testing.T) {
	repo, _, cleanup := setupImageRefRepo(t)
	defer cleanup()
	ctx := context.Background()

	if err := repo.Sync(ctx, model.ImageOwnerArtifact, "a1", []string{"i1", "i2"}); err != nil {
		t.Fatalf("sync: %v", err)
	}
	has, err := repo.HasRef(ctx, "i1")
	if err != nil || !has {
		t.Fatalf("i1 应被引用: %v %v", has, err)
	}
	if has, _ := repo.HasRef(ctx, "nope"); has {
		t.Fatal("未引用的图不应命中")
	}
	if ok, err := repo.HasOwnerRef(ctx, model.ImageOwnerArtifact, "a1", "i1"); err != nil || !ok {
		t.Fatalf("owner 自身引用应命中: %v %v", ok, err)
	}
	if ok, _ := repo.HasOwnerRef(ctx, model.ImageOwnerArtifact, "a2", "i1"); ok {
		t.Fatal("别的 owner 不应命中")
	}
	if ok, _ := repo.HasOwnerRef(ctx, "document", "a1", "i1"); ok {
		t.Fatal("owner_type 不匹配不应命中")
	}

	if err := repo.Unpin(ctx, model.ImageOwnerArtifact, []string{"a1"}); err != nil {
		t.Fatalf("unpin: %v", err)
	}
	if has, _ := repo.HasRef(ctx, "i1"); has {
		t.Fatal("解绑后不应再命中")
	}
	// 幂等
	if err := repo.Unpin(ctx, model.ImageOwnerArtifact, []string{"a1"}); err != nil {
		t.Fatalf("unpin again: %v", err)
	}
}

func TestImageRefPrune(t *testing.T) {
	repo, db, cleanup := setupImageRefRepo(t)
	defer cleanup()
	ctx := context.Background()

	seedArtifact(t, db, "a1") // 存活
	seedArtifact(t, db, "a2") // 稍后软删
	seedAsset(t, db, "i1")
	seedAsset(t, db, "i2")

	if err := repo.Sync(ctx, model.ImageOwnerArtifact, "a1", []string{"i1", "missing"}); err != nil {
		t.Fatalf("sync a1: %v", err)
	}
	if err := repo.Sync(ctx, model.ImageOwnerArtifact, "a2", []string{"i2"}); err != nil {
		t.Fatalf("sync a2: %v", err)
	}
	if err := repo.Sync(ctx, model.ImageOwnerArtifact, "gone", []string{"i1"}); err != nil {
		t.Fatalf("sync gone: %v", err)
	}
	// 软删 a2（灵阅无回收站，软删即终态）
	if err := db.Delete(&model.Artifact{ID: "a2"}).Error; err != nil {
		t.Fatalf("soft delete: %v", err)
	}

	stats, err := repo.Prune(ctx)
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if stats.MissingImages != 1 || stats.MissingOwners != 2 {
		t.Fatalf("对账数不对: %+v", stats)
	}
	if has, _ := repo.HasRef(ctx, "i1"); !has {
		t.Fatal("存活页面的引用应保留")
	}
	if has, _ := repo.HasRef(ctx, "i2"); has {
		t.Fatal("已删页面的引用应清掉")
	}
}

func TestImageRefPruneKeepsTrashDocuments(t *testing.T) {
	repo, db, cleanup := setupImageRefRepo(t)
	defer cleanup()
	ctx := context.Background()

	for _, id := range []string{"i1", "i2", "i3"} {
		seedAsset(t, db, id)
	}
	docs := []model.Document{
		{ID: "d1", UserID: "u1", Title: "t", Content: "c"},
		{ID: "d2", UserID: "u1", Title: "t", Content: "c", Status: model.DocumentStatusDeleted},
	}
	if err := db.Create(&docs).Error; err != nil {
		t.Fatalf("seed documents: %v", err)
	}
	for owner, image := range map[string]string{"d1": "i1", "d2": "i2", "gone": "i3"} {
		if err := repo.Sync(ctx, model.ImageOwnerDocument, owner, []string{image}); err != nil {
			t.Fatalf("sync %s: %v", owner, err)
		}
	}

	stats, err := repo.Prune(ctx)
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if stats.MissingOwners != 1 {
		t.Fatalf("只应清掉 owner 不存在的 1 条，实际 %+v", stats)
	}
	if has, _ := repo.HasRef(ctx, "i1"); !has {
		t.Fatal("存活文档的引用应保留")
	}
	if has, _ := repo.HasRef(ctx, "i2"); !has {
		t.Fatal("回收站文档的引用应保留（还能恢复）")
	}
	if has, _ := repo.HasRef(ctx, "i3"); has {
		t.Fatal("文档已不存在的引用应清掉")
	}

	// 硬删回收站文档后，下一轮对账才解绑
	if err := db.Delete(&model.Document{ID: "d2"}).Error; err != nil {
		t.Fatalf("hard delete: %v", err)
	}
	if _, err := repo.Prune(ctx); err != nil {
		t.Fatalf("prune again: %v", err)
	}
	if has, _ := repo.HasRef(ctx, "i2"); has {
		t.Fatal("硬删文档后引用应清掉")
	}
}

// repoHas — 测试用：按 owner 取集合。
func repoHas(ctx context.Context, repo *ImageRefRepo, ownerID string) (map[string]bool, error) {
	var rows []model.ImageRef
	err := repo.db.WithContext(ctx).
		Where("owner_type = ? AND owner_id = ?", model.ImageOwnerArtifact, ownerID).
		Find(&rows).Error
	out := make(map[string]bool, len(rows))
	for _, r := range rows {
		out[r.ImageID] = true
	}
	return out, err
}
