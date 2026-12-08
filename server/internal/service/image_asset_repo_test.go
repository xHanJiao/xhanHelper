package service

import (
	"context"
	"testing"
	"time"

	"xhan-helper/internal/model"
)

func TestImageAssetRepo_Queries(t *testing.T) {
	db := newSvcTestDB(t, &model.ImageAsset{}, &model.ImageRef{})
	repo := NewImageAssetRepo(db)
	ctx := context.Background()
	base := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	rows := []model.ImageAsset{
		{ID: "i1", UserID: "u1", Ext: "png", Mime: "image/png", Bytes: 10, SHA256: "s1", Visibility: model.ImageVisibilityPrivate, Source: model.ImageSourceChat, Description: "一只橘猫", CreatedAt: base},
		{ID: "i2", UserID: "u1", Ext: "jpg", Mime: "image/jpeg", Bytes: 20, SHA256: "s2", Visibility: model.ImageVisibilityPrivate, Source: model.ImageSourceChat, Description: "海边日落", CreatedAt: base.Add(time.Hour)},
		{ID: "i3", UserID: "u2", Ext: "png", Mime: "image/png", Bytes: 30, SHA256: "s3", Visibility: model.ImageVisibilityPrivate, Source: model.ImageSourceDoc, CreatedAt: base.Add(2 * time.Hour)},
	}
	for i := range rows {
		if err := repo.Create(ctx, &rows[i]); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}

	if got, err := repo.GetByIDsAndUser(ctx, nil, "u1"); err != nil || got != nil {
		t.Fatalf("空 GetByIDsAndUser = %+v, %v", got, err)
	}
	got, err := repo.GetByIDsAndUser(ctx, []string{"i1", "i3"}, "u1")
	if err != nil || len(got) != 1 || got[0].ID != "i1" {
		t.Fatalf("GetByIDsAndUser = %+v, %v", got, err)
	}

	owned, err := repo.OwnedIDs(ctx, []string{"i1", "i2", "i3"}, "u1")
	if err != nil || len(owned) != 2 {
		t.Fatalf("OwnedIDs = %v, %v", owned, err)
	}
	if owned, err := repo.OwnedIDs(ctx, nil, "u1"); err != nil || owned != nil {
		t.Fatalf("空 OwnedIDs = %v, %v", owned, err)
	}

	if err := repo.MarkReferenced(ctx, []string{"i1"}, "u1"); err != nil {
		t.Fatal(err)
	}
	ref, _ := repo.GetByID(ctx, "i1")
	if !ref.Referenced || ref.LastUsedAt == nil {
		t.Fatalf("MarkReferenced 后 = %+v", ref)
	}
	if err := repo.MarkReferenced(ctx, nil, "u1"); err != nil {
		t.Fatalf("空 MarkReferenced 应 no-op: %v", err)
	}

	list, total, err := repo.ListByUser(ctx, "u1", "", 10, 0)
	if err != nil || total != 2 || len(list) != 2 {
		t.Fatalf("ListByUser = %d/%d, %v", len(list), total, err)
	}
	if list[0].ID != "i2" {
		t.Fatalf("ListByUser 应按时间倒序, got %+v", list)
	}
	if list, total, err := repo.ListByUser(ctx, "u1", ImageSourceUploaded, 10, 0); err != nil || total != 2 || len(list) != 2 {
		t.Fatalf("ListByUser uploaded = %d/%d, %v", len(list), total, err)
	}
	if list, total, err := repo.ListByUser(ctx, "u1", model.ImageSourceGenerated, 10, 0); err != nil || total != 0 || len(list) != 0 {
		t.Fatalf("ListByUser generated = %d/%d, %v", len(list), total, err)
	}

	found, err := repo.SearchByDescription(ctx, "u1", []string{"日落"}, 10)
	if err != nil || len(found) != 1 || found[0].ID != "i2" {
		t.Fatalf("SearchByDescription = %+v, %v", found, err)
	}
	if found, err := repo.SearchByDescription(ctx, "u1", nil, 10); err != nil || found != nil {
		t.Fatalf("空关键词 = %+v, %v", found, err)
	}

	described, err := repo.ListDescribedAfter(ctx, "", 10)
	if err != nil || len(described) != 2 || described[0].ID != "i1" {
		t.Fatalf("ListDescribedAfter = %+v, %v", described, err)
	}
	existing, err := repo.ExistingIDs(ctx, []string{"i1", "nope"})
	if err != nil || len(existing) != 1 {
		t.Fatalf("ExistingIDs = %v, %v", existing, err)
	}
	if existing, err := repo.ExistingIDs(ctx, nil); err != nil || existing != nil {
		t.Fatalf("空 ExistingIDs = %v, %v", existing, err)
	}
}

func TestImageAssetRepo_PromoteAndCleanup(t *testing.T) {
	db := newSvcTestDB(t, &model.ImageAsset{}, &model.ImageRef{})
	repo := NewImageAssetRepo(db)
	ctx := context.Background()
	base := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	rows := []model.ImageAsset{
		{ID: "i1", UserID: "u1", Ext: "png", Mime: "image/png", SHA256: "s1", Visibility: model.ImageVisibilityPrivate, Source: model.ImageSourceChat, CreatedAt: base},
		{ID: "i2", UserID: "u1", Ext: "png", Mime: "image/png", SHA256: "s2", Visibility: model.ImageVisibilityPrivate, Source: model.ImageSourceChat, CreatedAt: base.Add(time.Hour)},
		{ID: "i3", UserID: "u2", Ext: "png", Mime: "image/png", SHA256: "s3", Visibility: model.ImageVisibilityPrivate, Source: model.ImageSourceChat, CreatedAt: base.Add(2 * time.Hour)},
	}
	for i := range rows {
		if err := repo.Create(ctx, &rows[i]); err != nil {
			t.Fatal(err)
		}
	}

	promoted, err := repo.PromoteToDoc(ctx, []string{"i1", "i3"}, "u1")
	if err != nil || len(promoted) != 1 || promoted[0] != "i1" {
		t.Fatalf("PromoteToDoc = %v, %v", promoted, err)
	}
	p, _ := repo.GetByID(ctx, "i1")
	if p.Visibility != model.ImageVisibilityPublic || p.Source != model.ImageSourceDoc || !p.Referenced || p.LastUsedAt == nil {
		t.Fatalf("提升后 = %+v", p)
	}
	if promoted, err := repo.PromoteToDoc(ctx, []string{"i3"}, "u1"); err != nil || promoted != nil {
		t.Fatalf("无 own 图 = %v, %v", promoted, err)
	}

	if n, err := repo.DeleteBatch(ctx, nil); err != nil || n != 0 {
		t.Fatalf("空 DeleteBatch = %d, %v", n, err)
	}
	cutoff := base.Add(90 * time.Minute)
	stale, err := repo.ListStaleOrphans(ctx, cutoff, 10)
	if err != nil || len(stale) != 1 || stale[0].ID != "i2" {
		t.Fatalf("ListStaleOrphans = %+v, %v", stale, err)
	}
	staleRef, err := repo.ListStaleReferenced(ctx, time.Now().Add(time.Hour), 10)
	if err != nil || len(staleRef) != 1 {
		t.Fatalf("ListStaleReferenced = %+v, %v", staleRef, err)
	}

	all, err := repo.ListBatchAfter(ctx, "", 10)
	if err != nil || len(all) != 3 || all[0].ID != "i1" {
		t.Fatalf("ListBatchAfter = %+v, %v", all, err)
	}
	n, err := repo.DeleteBatch(ctx, []string{"i2", "i3"})
	if err != nil || n != 2 {
		t.Fatalf("DeleteBatch = %d, %v", n, err)
	}
	if err := repo.Delete(ctx, "i1", "u2"); err != nil {
		t.Fatalf("他人 Delete 应 no-op: %v", err)
	}
	if got, _ := repo.GetByID(ctx, "i1"); got == nil {
		t.Fatal("越权 Delete 不应真删")
	}
}
