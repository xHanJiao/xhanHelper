package service

import (
	"context"
	"testing"

	"xhan-helper/internal/model"
)

type fakeVectorDeleter struct {
	deleted []string
}

func (f *fakeVectorDeleter) Delete(id string) { f.deleted = append(f.deleted, id) }

func TestEntityPurger_Purge(t *testing.T) {
	db := newSvcTestDB(t, &model.Embedding{}, &model.EmbeddingChunk{}, &model.ContentVersion{})
	emb := &model.Embedding{ID: "e1", EntityType: model.EntityTypeNote, EntityID: "n1", UserID: "u1", Model: "m"}
	chunkKey := model.ChunkVectorKey(model.EntityTypeNote, "n1", 0)
	chunkEmb := &model.Embedding{ID: "e2", EntityType: model.EntityTypeChunk, EntityID: chunkKey, UserID: "u1", Model: "m"}
	fullVersion := &model.ContentVersion{ID: "v1", EntityType: model.EntityTypeNote, EntityID: "n1", Version: 1, Snapshot: "{}"}
	chunk := &model.EmbeddingChunk{ID: "ch1", ParentType: model.EntityTypeNote, ParentID: "n1", UserID: "u1", ChunkIndex: 0, Content: "x"}
	for _, row := range []any{emb, chunkEmb, fullVersion, chunk} {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("seed: %v", err)
		}
	}

	vs := &fakeVectorDeleter{}
	purger := NewEntityPurger(NewEmbeddingRepo(db), NewEmbeddingChunkRepo(db), NewVersionRepo(db), vs)
	ctx := context.Background()

	if err := purger.Purge(ctx, "unknown", "x"); err == nil {
		t.Fatal("不支持的类型应报错")
	}
	if err := purger.Purge(ctx, model.EntityTypeNote, "n1"); err != nil {
		t.Fatalf("Purge: %v", err)
	}
	var count int64
	for _, m := range []any{&model.Embedding{}, &model.EmbeddingChunk{}, &model.ContentVersion{}} {
		if err := db.Model(m).Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("%T 残留 %d 行", m, count)
		}
	}
	if len(vs.deleted) != 2 || vs.deleted[0] != chunkKey || vs.deleted[1] != model.VectorPrefixNote+"n1" {
		t.Fatalf("内存向量删除 = %v", vs.deleted)
	}
}

func TestEntityPurger_PurgeManyAndChunks(t *testing.T) {
	db := newSvcTestDB(t, &model.Embedding{}, &model.EmbeddingChunk{}, &model.ContentVersion{})
	ctx := context.Background()
	vs := &fakeVectorDeleter{}
	purger := NewEntityPurger(NewEmbeddingRepo(db), NewEmbeddingChunkRepo(db), NewVersionRepo(db), vs)

	if err := purger.PurgeMany(ctx, model.EntityTypeNote, nil); err != nil {
		t.Fatalf("空列表应 no-op: %v", err)
	}
	if err := purger.PurgeMany(ctx, "unknown", []string{"x"}); err == nil {
		t.Fatal("不支持的类型应报错")
	}

	for _, id := range []string{"n1", "n2"} {
		key := model.ChunkVectorKey(model.EntityTypeNote, id, 0)
		for _, row := range []any{
			&model.Embedding{ID: "full-" + id, EntityType: model.EntityTypeNote, EntityID: id, UserID: "u1", Model: "m"},
			&model.Embedding{ID: "chunk-" + id, EntityType: model.EntityTypeChunk, EntityID: key, UserID: "u1", Model: "m"},
			&model.EmbeddingChunk{ID: "c-" + id, ParentType: model.EntityTypeNote, ParentID: id, UserID: "u1", ChunkIndex: 0, Content: "x"},
			&model.ContentVersion{ID: "v-" + id, EntityType: model.EntityTypeNote, EntityID: id, Version: 1, Snapshot: "{}"},
		} {
			if err := db.Create(row).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := purger.PurgeMany(ctx, model.EntityTypeNote, []string{"n1", "n2"}); err != nil {
		t.Fatalf("PurgeMany: %v", err)
	}
	var count int64
	for _, m := range []any{&model.Embedding{}, &model.EmbeddingChunk{}, &model.ContentVersion{}} {
		db.Model(m).Count(&count)
		if count != 0 {
			t.Fatalf("%T 残留 %d 行", m, count)
		}
	}
	if len(vs.deleted) != 4 {
		t.Fatalf("应删 2 个全文 + 2 个 chunk 向量, got %v", vs.deleted)
	}

	// PurgeChunks 只动 chunk，不碰全文向量与版本。
	full := &model.Embedding{ID: "keep", EntityType: model.EntityTypeNote, EntityID: "n3", UserID: "u1", Model: "m"}
	chunkKey := model.ChunkVectorKey(model.EntityTypeNote, "n3", 0)
	chunkEmb := &model.Embedding{ID: "drop", EntityType: model.EntityTypeChunk, EntityID: chunkKey, UserID: "u1", Model: "m"}
	chunk := &model.EmbeddingChunk{ID: "c3", ParentType: model.EntityTypeNote, ParentID: "n3", UserID: "u1", ChunkIndex: 0, Content: "x"}
	version := &model.ContentVersion{ID: "v3", EntityType: model.EntityTypeNote, EntityID: "n3", Version: 1, Snapshot: "{}"}
	for _, row := range []any{full, chunkEmb, chunk, version} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := purger.PurgeChunks(ctx, model.EntityTypeNote, "n3"); err != nil {
		t.Fatalf("PurgeChunks: %v", err)
	}
	var fullCount, chunkCount, versionCount int64
	db.Model(&model.Embedding{}).Where("entity_type = ?", model.EntityTypeNote).Count(&fullCount)
	db.Model(&model.EmbeddingChunk{}).Count(&chunkCount)
	db.Model(&model.ContentVersion{}).Count(&versionCount)
	if fullCount != 1 || chunkCount != 0 || versionCount != 1 {
		t.Fatalf("PurgeChunks 范围不对: full=%d chunk=%d version=%d", fullCount, chunkCount, versionCount)
	}
}
