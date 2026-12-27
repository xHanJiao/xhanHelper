package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func setupDestroyer(t *testing.T) (*EphemeralDestroyer, *service.DelayedTaskRepo, *gorm.DB, func()) {
	t.Helper()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "destroyer.db")
	db, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(
		&model.Conversation{}, &model.Message{}, &model.Embedding{},
		&model.ConversationSummary{}, &model.ConversationPlan{}, &model.MessageShare{},
		&model.DelayedTask{}, &model.Artifact{},
		&model.UserMemory{}, &model.EmbeddingChunk{}, &model.ContentVersion{},
		&model.RawContent{}, &model.ConversationCompaction{}, &model.PostProcessState{},
		&model.PersonFact{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	convRepo := service.NewConversationRepo(db, service.NewConversationRuntime())
	memRepo := service.NewUserMemoryRepo(db)
	taskRepo := service.NewDelayedTaskRepo(db)
	vs := NewVectorStore()
	purger := service.NewEntityPurger(service.NewEmbeddingRepo(db), service.NewEmbeddingChunkRepo(db), service.NewVersionRepo(db), vs)
	d := NewEphemeralDestroyer(convRepo, memRepo, service.NewPersonFactRepo(db), nopSummaryRecomputer{}, purger, vs, taskRepo)
	cleanup := func() {
		sqlDB, _ := db.DB()
		if sqlDB != nil {
			sqlDB.Close()
		}
		os.RemoveAll(tmpDir)
	}
	return d, taskRepo, db, cleanup
}

func TestBeginDestroy_SchedulesPurgeAndClearsVectors(t *testing.T) {
	d, taskRepo, db, cleanup := setupDestroyer(t)
	defer cleanup()
	ctx := context.Background()

	extra, _ := json.Marshal(&model.ConversationExtra{Ephemeral: true})
	db.Create(&model.Conversation{ID: "conv-0001", UserID: "user-0001", Extra: string(extra)})
	db.Create(&model.Message{ID: "msg-0001", ConversationID: "conv-0001", UserID: "user-0001", Role: "user", Status: 1})
	d.vectorStore.Upsert(model.VectorPrefixMessage+"msg-0001", []float64{1, 0}, map[string]string{"type": model.VectorTypeMessage, "conv_id": "conv-0001"})

	if err := d.BeginDestroy(ctx, "conv-0001", "user-0001"); err != nil {
		t.Fatalf("BeginDestroy: %v", err)
	}
	if d.vectorStore.Size() != 0 {
		t.Errorf("expected vectors cleared, got %d", d.vectorStore.Size())
	}
	tasks, _ := taskRepo.FindPendingByUserAndType(ctx, "user-0001", TaskTypeEphemeralPurge)
	if len(tasks) != 1 {
		t.Fatalf("expected 1 purge task, got %d", len(tasks))
	}

	// 幂等：重复调用不重复入队
	if err := d.BeginDestroy(ctx, "conv-0001", "user-0001"); err != nil {
		t.Fatalf("BeginDestroy #2: %v", err)
	}
	tasks, _ = taskRepo.FindPendingByUserAndType(ctx, "user-0001", TaskTypeEphemeralPurge)
	if len(tasks) != 1 {
		t.Errorf("expected still 1 task after duplicate, got %d", len(tasks))
	}
}

func TestBeginDestroy_Nonexistent_NoOp(t *testing.T) {
	d, taskRepo, _, cleanup := setupDestroyer(t)
	defer cleanup()
	ctx := context.Background()

	if err := d.BeginDestroy(ctx, "missing-conv", "user-0001"); err != nil {
		t.Fatalf("BeginDestroy on missing conv should be no-op: %v", err)
	}
	tasks, _ := taskRepo.FindPendingByUserAndType(ctx, "user-0001", TaskTypeEphemeralPurge)
	if len(tasks) != 0 {
		t.Errorf("no task should be enqueued for missing conv, got %d", len(tasks))
	}
}

func TestRunPurge_BatchedAndIdempotent(t *testing.T) {
	d, _, db, cleanup := setupDestroyer(t)
	defer cleanup()
	ctx := context.Background()

	db.Create(&model.Conversation{ID: "conv-0001", UserID: "user-0001"})
	for i := 1; i <= 4; i++ {
		id := fmt.Sprintf("msg-%04d", i)
		db.Create(&model.Message{ID: id, ConversationID: "conv-0001", UserID: "user-0001", Role: "user", Status: model.MsgStatusDeleted})
		db.Create(&model.Embedding{ID: id, EntityType: model.EntityTypeMessage, EntityID: id, UserID: "user-0001", Model: "test"})
	}

	if err := d.RunPurge(ctx, "conv-0001"); err != nil {
		t.Fatalf("RunPurge: %v", err)
	}
	var n int64
	db.Model(&model.Message{}).Where("conversation_id = ?", "conv-0001").Count(&n)
	if n != 0 {
		t.Errorf("messages remain: %d", n)
	}
	db.Model(&model.Embedding{}).Where("entity_type = ?", model.EntityTypeMessage).Count(&n)
	if n != 0 {
		t.Errorf("embeddings remain: %d", n)
	}
	db.Model(&model.Conversation{}).Where("id = ?", "conv-0001").Count(&n)
	if n != 0 {
		t.Errorf("conversation should be hard-deleted, count=%d", n)
	}

	// 幂等：会话已删，再次运行应安全 no-op
	if err := d.RunPurge(ctx, "conv-0001"); err != nil {
		t.Errorf("second RunPurge should be no-op, got %v", err)
	}
}

// 无痕销毁必须清掉这些会话写下的记忆：会话从普通切无痕时，那些记忆是靠 source_conv_id 回溯的；
// 其他会话的记忆、以及没出处的存量记忆不能误删。
func TestBeginDestroy_PurgesMemoriesOfDestroyedConv(t *testing.T) {
	d, _, db, cleanup := setupDestroyer(t)
	defer cleanup()
	ctx := context.Background()

	extra, _ := json.Marshal(&model.ConversationExtra{Ephemeral: true})
	db.Create(&model.Conversation{ID: "conv-0001", UserID: "user-0001", Extra: string(extra)})
	db.Create(&model.Conversation{ID: "conv-keep", UserID: "user-0001"})

	mine, other := "conv-0001", "conv-keep"
	inline := model.MemorySourceInline
	db.Create(&model.UserMemory{ID: "mem-1", UserID: "user-0001", MemoryKey: "k", ContentHash: "h1",
		MemoryValue: "无痕会话里的隐私", Source: inline, SourceConvID: &mine})
	db.Create(&model.UserMemory{ID: "mem-2", UserID: "user-0001", MemoryKey: "k", ContentHash: "h2",
		MemoryValue: "别的会话的记忆", Source: inline, SourceConvID: &other})
	db.Create(&model.UserMemory{ID: "mem-3", UserID: "user-0001", MemoryKey: "k", ContentHash: "h3",
		MemoryValue: "存量无出处", Source: inline})

	// 派生数据：向量行 + chunk 行 + chunk 向量行 + 内存向量（含 chunk 向量键）
	db.Create(&model.Embedding{ID: "mem-1", EntityType: model.EntityTypeMemory, EntityID: "mem-1", UserID: "user-0001", Model: "test"})
	db.Create(&model.EmbeddingChunk{ID: "chunk-1", ParentType: model.EntityTypeMemory, ParentID: "mem-1",
		UserID: "user-0001", ChunkIndex: 0, Content: "无痕会话里的隐私"})
	chunkKey := model.ChunkVectorKey(model.EntityTypeMemory, "mem-1", 0)
	db.Create(&model.Embedding{ID: chunkKey, EntityType: model.EntityTypeChunk, EntityID: chunkKey, UserID: "user-0001", Model: "test"})
	d.vectorStore.Upsert(model.VectorPrefixMemory+"mem-1", []float64{1, 0}, map[string]string{"type": model.VectorTypeMemory})
	d.vectorStore.Upsert(chunkKey, []float64{1, 0}, map[string]string{"type": model.VectorTypeChunk})
	d.vectorStore.Upsert(model.VectorPrefixMemory+"mem-2", []float64{0, 1}, map[string]string{"type": model.VectorTypeMemory})

	if err := d.BeginDestroy(ctx, "conv-0001", "user-0001"); err != nil {
		t.Fatalf("BeginDestroy: %v", err)
	}

	var n int64
	db.Model(&model.UserMemory{}).Where("id = ?", "mem-1").Count(&n)
	if n != 0 {
		t.Errorf("本会话写下的记忆应被删除")
	}
	db.Model(&model.UserMemory{}).Where("id IN ?", []string{"mem-2", "mem-3"}).Count(&n)
	if n != 2 {
		t.Errorf("其他会话与无出处的记忆不该被删，剩 %d 条", n)
	}
	db.Model(&model.Embedding{}).Where("entity_type = ? AND entity_id = ?", model.EntityTypeMemory, "mem-1").Count(&n)
	if n != 0 {
		t.Errorf("记忆向量行应被清，剩 %d", n)
	}
	db.Model(&model.EmbeddingChunk{}).Where("parent_id = ?", "mem-1").Count(&n)
	if n != 0 {
		t.Errorf("记忆 chunk 应被清，剩 %d", n)
	}
	db.Model(&model.Embedding{}).Where("entity_type = ? AND entity_id = ?", model.EntityTypeChunk, chunkKey).Count(&n)
	if n != 0 {
		t.Errorf("记忆 chunk 的向量行应被清，剩 %d", n)
	}
	if _, ok := d.vectorStore.GetVector(model.VectorPrefixMemory + "mem-1"); ok {
		t.Error("内存向量应被清")
	}
	if _, ok := d.vectorStore.GetVector(chunkKey); ok {
		t.Error("内存 chunk 向量应被清")
	}
	if _, ok := d.vectorStore.GetVector(model.VectorPrefixMemory + "mem-2"); !ok {
		t.Error("别的会话的内存向量不该被清")
	}
}

// Stage B 也会清记忆：Stage A 的清理失败时，删会话行之前必须最后再试一次
// （FinishPurge 抹掉会话行后 source_conv_id 就找不到目标了）。
func TestRunPurge_AlsoPurgesMemories(t *testing.T) {
	d, _, db, cleanup := setupDestroyer(t)
	defer cleanup()
	ctx := context.Background()

	db.Create(&model.Conversation{ID: "conv-0001", UserID: "user-0001", IsDeleted: true})
	mine := "conv-0001"
	db.Create(&model.UserMemory{ID: "mem-1", UserID: "user-0001", MemoryKey: "k", ContentHash: "h1",
		MemoryValue: "无痕会话里的隐私", Source: model.MemorySourceInline, SourceConvID: &mine})

	if err := d.RunPurge(ctx, "conv-0001"); err != nil {
		t.Fatalf("RunPurge: %v", err)
	}
	var n int64
	db.Model(&model.UserMemory{}).Where("id = ?", "mem-1").Count(&n)
	if n != 0 {
		t.Errorf("Stage B 应清掉本会话的记忆")
	}
}

func failDestroyerGorm(db *gorm.DB, name, op, table string) {
	holder := func(tx *gorm.DB) {
		if tx.Statement.Table == table {
			tx.AddError(errors.New("forced " + op + " boom on " + table))
		}
	}
	switch op {
	case "query":
		_ = db.Callback().Query().Before("gorm:query").Register(name, holder)
	case "update":
		_ = db.Callback().Update().Before("gorm:update").Register(name, holder)
	case "delete":
		_ = db.Callback().Delete().Before("gorm:delete").Register(name, holder)
	case "create":
		_ = db.Callback().Create().Before("gorm:create").Register(name, holder)
	}
}

func removeDestroyerGorm(db *gorm.DB, name, op string) {
	switch op {
	case "query":
		db.Callback().Query().Remove(name)
	case "update":
		db.Callback().Update().Remove(name)
	case "delete":
		db.Callback().Delete().Remove(name)
	case "create":
		db.Callback().Create().Remove(name)
	}
}

func TestNewEphemeralDestroyer_PanicsOnNilDependency(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("nil dependency must panic")
		}
	}()
	NewEphemeralDestroyer(nil, nil, nil, nil, nil, nil, nil)
}

func TestEphemeralDestroyer_ErrorBranches(t *testing.T) {
	ctx := context.Background()

	t.Run("begin_destroy_begin_purge_error", func(t *testing.T) {
		d, _, db, cleanup := setupDestroyer(t)
		defer cleanup()
		db.Create(&model.Conversation{ID: "c-err", UserID: "u1", Extra: `{"ephemeral":true}`})
		failDestroyerGorm(db, "eph_bd_q", "query", "conversations")
		err := d.BeginDestroy(ctx, "c-err", "u1")
		removeDestroyerGorm(db, "eph_bd_q", "query")
		if err == nil || !strings.Contains(err.Error(), "begin purge") {
			t.Fatalf("BeginDestroy error = %v", err)
		}
	})

	t.Run("begin_destroy_purge_memories_degrade", func(t *testing.T) {
		d, taskRepo, db, cleanup := setupDestroyer(t)
		defer cleanup()
		db.Create(&model.Conversation{ID: "c-memerr", UserID: "u1", Extra: `{"ephemeral":true}`})
		mine := "c-memerr"
		db.Create(&model.UserMemory{ID: "mem-deg", UserID: "u1", MemoryKey: "k", ContentHash: "h",
			MemoryValue: "v", Source: model.MemorySourceInline, SourceConvID: &mine})
		failDestroyerGorm(db, "eph_mem_q", "query", "user_memories")
		err := d.BeginDestroy(ctx, "c-memerr", "u1")
		removeDestroyerGorm(db, "eph_mem_q", "query")
		if err != nil {
			t.Fatalf("memory purge failure must degrade, got %v", err)
		}
		tasks, _ := taskRepo.FindPendingByUserAndType(ctx, "u1", TaskTypeEphemeralPurge)
		if len(tasks) != 1 {
			t.Fatalf("purge task should still be enqueued, got %d", len(tasks))
		}
	})

	t.Run("purge_memories_list_purge_delete_errors", func(t *testing.T) {
		d, _, db, cleanup := setupDestroyer(t)
		defer cleanup()
		// list error
		failDestroyerGorm(db, "eph_list_q", "query", "user_memories")
		if err := d.purgeMemories(ctx, []string{"c1"}); err == nil || !strings.Contains(err.Error(), "list memories") {
			t.Fatalf("list memories error = %v", err)
		}
		removeDestroyerGorm(db, "eph_list_q", "query")
		// seed memory for purge/delete errors
		c := "c1"
		db.Create(&model.UserMemory{ID: "mem-x", UserID: "u1", MemoryKey: "k", ContentHash: "h",
			MemoryValue: "v", Source: model.MemorySourceInline, SourceConvID: &c})
		// PurgeMany error via chunk query
		failDestroyerGorm(db, "eph_purge_q", "query", "embedding_chunks")
		if err := d.purgeMemories(ctx, []string{"c1"}); err == nil || !strings.Contains(err.Error(), "purge memory derivations") {
			t.Fatalf("purge derivation error = %v", err)
		}
		removeDestroyerGorm(db, "eph_purge_q", "query")
		// DeleteIDs error
		failDestroyerGorm(db, "eph_del_d", "delete", "user_memories")
		if err := d.purgeMemories(ctx, []string{"c1"}); err == nil || !strings.Contains(err.Error(), "delete memories") {
			t.Fatalf("delete memories error = %v", err)
		}
		removeDestroyerGorm(db, "eph_del_d", "delete")
		// empty source memories no-op
		if err := d.purgeMemories(ctx, []string{"no-such-conv"}); err != nil {
			t.Fatalf("no memories should be no-op: %v", err)
		}
	})

	t.Run("enqueue_purge_query_fallback_and_create_error", func(t *testing.T) {
		d, taskRepo, db, cleanup := setupDestroyer(t)
		defer cleanup()
		failDestroyerGorm(db, "eph_enum_q", "query", "delayed_tasks")
		if err := d.SchedulePurge(ctx, "u1", "c-fallback"); err != nil {
			t.Fatalf("query error should fallback to insert: %v", err)
		}
		removeDestroyerGorm(db, "eph_enum_q", "query")
		tasks, _ := taskRepo.FindPendingByUserAndType(ctx, "u1", TaskTypeEphemeralPurge)
		if len(tasks) != 1 {
			t.Fatalf("fallback should create task, got %d", len(tasks))
		}
		failDestroyerGorm(db, "eph_enum_c", "create", "delayed_tasks")
		if err := d.SchedulePurge(ctx, "u1", "c-create-err"); err == nil || !strings.Contains(err.Error(), "boom") {
			t.Fatalf("create error = %v", err)
		}
		removeDestroyerGorm(db, "eph_enum_c", "create")
	})

	t.Run("run_purge_error_branches", func(t *testing.T) {
		d, _, db, cleanup := setupDestroyer(t)
		defer cleanup()
		db.Create(&model.Conversation{ID: "c-rp", UserID: "u1"})
		// ListScopeIDs error
		failDestroyerGorm(db, "eph_rp_scope", "query", "conversations")
		if err := d.RunPurge(ctx, "c-rp"); err == nil || !strings.Contains(err.Error(), "list scope") {
			t.Fatalf("ListScopeIDs error = %v", err)
		}
		removeDestroyerGorm(db, "eph_rp_scope", "query")
		// PurgeMessageBatch query error
		failDestroyerGorm(db, "eph_rp_msg", "query", "messages")
		if err := d.RunPurge(ctx, "c-rp"); err == nil || !strings.Contains(err.Error(), "purge batch") {
			t.Fatalf("PurgeMessageBatch error = %v", err)
		}
		removeDestroyerGorm(db, "eph_rp_msg", "query")
		// purgeMemories error
		failDestroyerGorm(db, "eph_rp_mem", "query", "user_memories")
		if err := d.RunPurge(ctx, "c-rp"); err == nil || !strings.Contains(err.Error(), "purge memories") {
			t.Fatalf("RunPurge memory error = %v", err)
		}
		removeDestroyerGorm(db, "eph_rp_mem", "query")
		// FinishPurge error
		failDestroyerGorm(db, "eph_rp_fin", "delete", "conversations")
		if err := d.RunPurge(ctx, "c-rp"); err == nil || !strings.Contains(err.Error(), "finish purge") {
			t.Fatalf("RunPurge finish error = %v", err)
		}
		removeDestroyerGorm(db, "eph_rp_fin", "delete")
	})

	t.Run("run_purge_cancel_during_batch_pause", func(t *testing.T) {
		d, _, db, cleanup := setupDestroyer(t)
		defer cleanup()
		db.Create(&model.Conversation{ID: "c-batch", UserID: "u1"})
		msgs := make([]model.Message, 0, purgeBatchSize)
		for i := 0; i < purgeBatchSize; i++ {
			msgs = append(msgs, model.Message{ID: fmt.Sprintf("bm-%04d", i), ConversationID: "c-batch", UserID: "u1", Role: "user", Content: "x", Status: model.MsgStatusDeleted})
		}
		if err := db.Create(&msgs).Error; err != nil {
			t.Fatal(err)
		}
		cctx, cancel := context.WithCancel(ctx)
		defer cancel()
		_ = db.Callback().Query().After("gorm:query").Register("eph_cancel_after_msgs", func(tx *gorm.DB) {
			if tx.Statement.Table == "messages" {
				cancel()
			}
		})
		err := d.RunPurge(cctx, "c-batch")
		db.Callback().Query().Remove("eph_cancel_after_msgs")
		if err == nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context canceled, got %v", err)
		}
	})

	t.Run("run_purge_clears_vectors_for_parent_and_child_scope", func(t *testing.T) {
		d, _, db, cleanup := setupDestroyer(t)
		defer cleanup()
		parent := "c-parent"
		db.Create(&model.Conversation{ID: "c-parent", UserID: "u1", IsDeleted: true})
		db.Create(&model.Conversation{ID: "c-child", UserID: "u1", ParentID: &parent, IsDeleted: true})
		db.Create(&model.Conversation{ID: "c-other", UserID: "u1"})
		d.vectorStore.Upsert("v1", []float64{1, 0}, map[string]string{"conv_id": "c-parent"})
		d.vectorStore.Upsert("v2", []float64{1, 0}, map[string]string{"conv_id": "c-child"})
		d.vectorStore.Upsert("v3", []float64{1, 0}, map[string]string{"conv_id": "c-other"})
		if err := d.RunPurge(ctx, "c-parent"); err != nil {
			t.Fatalf("RunPurge: %v", err)
		}
		if _, ok := d.vectorStore.GetVector("v1"); ok {
			t.Error("parent vector should be cleared")
		}
		if _, ok := d.vectorStore.GetVector("v2"); ok {
			t.Error("child vector should be cleared")
		}
		if _, ok := d.vectorStore.GetVector("v3"); !ok {
			t.Error("unrelated vector must remain")
		}
		var n int64
		db.Model(&model.Conversation{}).Where("id IN ?", []string{"c-parent", "c-child"}).Count(&n)
		if n != 0 {
			t.Fatalf("parent/child conversations should be hard-deleted, left %d", n)
		}
	})
}
