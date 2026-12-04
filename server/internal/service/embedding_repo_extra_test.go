package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	"xhan-helper/internal/model"
)

func TestEmbeddingRepo_CRUD(t *testing.T) {
	db := newSvcTestDB(t, &model.Embedding{})
	repo := NewEmbeddingRepo(db)
	ctx := context.Background()
	vec := "[0.1,0.2]"
	base := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)

	first := &model.Embedding{ID: "e1", EntityType: model.EntityTypeNote, EntityID: "n1", UserID: "u1", Model: "m1", Embedding: &vec, CreatedAt: base}
	if err := repo.Upsert(ctx, first); err != nil {
		t.Fatalf("Upsert insert: %v", err)
	}
	second := &model.Embedding{ID: "ignored", EntityType: model.EntityTypeNote, EntityID: "n1", UserID: "u1", Model: "m2", Embedding: &vec}
	if err := repo.Upsert(ctx, second); err != nil {
		t.Fatalf("Upsert update: %v", err)
	}
	got, err := repo.GetByEntity(ctx, model.EntityTypeNote, "n1")
	if err != nil || got == nil || got.ID != "e1" || got.Model != "m2" {
		t.Fatalf("Upsert 更新后 = %+v, %v", got, err)
	}
	if got, err := repo.GetByEntity(ctx, model.EntityTypeNote, "nope"); err != nil || got != nil {
		t.Fatalf("GetByEntity 不存在 = %+v, %v", got, err)
	}

	for i, id := range []string{"n2", "n3"} {
		row := &model.Embedding{ID: fmt.Sprintf("e%d", i+2), EntityType: model.EntityTypeNote, EntityID: id, UserID: "u1", Model: "m", CreatedAt: base.Add(time.Duration(i+1) * time.Hour)}
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	list, err := repo.ListByType(ctx, model.EntityTypeNote, 10, 0)
	if err != nil || len(list) != 3 {
		t.Fatalf("ListByType = %d, %v", len(list), err)
	}
	list, err = repo.ListByTypeSince(ctx, model.EntityTypeNote, base.Add(30*time.Minute), 10, 0)
	if err != nil || len(list) != 2 {
		t.Fatalf("ListByTypeSince = %d, %v", len(list), err)
	}
	ids, err := repo.ListEntityIDsByTypeBefore(ctx, model.EntityTypeNote, base.Add(30*time.Minute))
	if err != nil || len(ids) != 1 || ids[0] != "n1" {
		t.Fatalf("ListEntityIDsByTypeBefore = %v, %v", ids, err)
	}

	if list, err := repo.ListByEntities(ctx, model.EntityTypeNote, nil); err != nil || list != nil {
		t.Fatalf("空 ListByEntities = %+v, %v", list, err)
	}
	list, err = repo.ListByEntities(ctx, model.EntityTypeNote, []string{"n1", "n3"})
	if err != nil || len(list) != 2 {
		t.Fatalf("ListByEntities = %d, %v", len(list), err)
	}
	if n, err := repo.DeleteByEntities(ctx, model.EntityTypeNote, nil); err != nil || n != 0 {
		t.Fatalf("空 DeleteByEntities = %d, %v", n, err)
	}
	if n, err := repo.DeleteByEntities(ctx, model.EntityTypeNote, []string{"n1", "n2"}); err != nil || n != 2 {
		t.Fatalf("DeleteByEntities = %d, %v", n, err)
	}

	chunkKey := model.ChunkVectorKey(model.EntityTypeNote, "n3", 0)
	if err := db.Create(&model.Embedding{ID: "chunk1", EntityType: model.EntityTypeChunk, EntityID: chunkKey, UserID: "u1", Model: "m"}).Error; err != nil {
		t.Fatal(err)
	}
	if n, err := repo.DeleteChunksByParentType(ctx, model.EntityTypeNote); err != nil || n != 1 {
		t.Fatalf("DeleteChunksByParentType = %d, %v", n, err)
	}

	if err := repo.BatchUpsert(ctx, nil); err != nil {
		t.Fatalf("空 BatchUpsert 应 no-op: %v", err)
	}
	batch := []model.Embedding{
		{ID: "b1", EntityType: model.EntityTypeMemory, EntityID: "m1", UserID: "u1", Model: "m"},
		{ID: "b2", EntityType: model.EntityTypeMemory, EntityID: "m2", UserID: "u1", Model: "m"},
	}
	if err := repo.BatchUpsert(ctx, batch); err != nil {
		t.Fatalf("BatchUpsert: %v", err)
	}
	if err := repo.DeleteByEntity(ctx, model.EntityTypeMemory, "m1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.GetByEntity(ctx, model.EntityTypeMemory, "m1"); got != nil {
		t.Fatal("DeleteByEntity 后应查不到")
	}
}
