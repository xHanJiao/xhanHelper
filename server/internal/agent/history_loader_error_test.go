package agent

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func setupHistoryErrorDB(t *testing.T) (*gorm.DB, *Orchestrator, *service.MessageRepo, *service.ConversationCompactionRepo) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "hist_err.db")+"?_busy_timeout=5000"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Message{}, &model.ConversationCompaction{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	msgRepo := service.NewMessageRepo(db, service.NewConversationRuntime())
	compRepo := service.NewConversationCompactionRepo(db, service.NewConversationRuntime())
	return db, &Orchestrator{subMsgRepo: msgRepo, compRepo: compRepo}, msgRepo, compRepo
}

func seedHistoryErrorFixture(t *testing.T, msgRepo *service.MessageRepo, compRepo *service.ConversationCompactionRepo) {
	t.Helper()
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, m := range []model.Message{
		{ID: "u1", ConversationID: "c1", UserID: "u1", Role: "user", Content: "q1", Status: 1, CreatedAt: base},
		{ID: "a1", ConversationID: "c1", UserID: "u1", Role: "assistant", Content: "a1", Status: 1, CreatedAt: base.Add(time.Second)},
	} {
		m := m
		if err := msgRepo.Create(ctx, &m); err != nil {
			t.Fatalf("seed msg %s: %v", m.ID, err)
		}
	}
	keep := "u1"
	if err := compRepo.Create(ctx, &model.ConversationCompaction{
		ID: "cmp1", ConversationID: "c1", Summary: "S", KeepFromMsgID: &keep, ThroughMsgID: "a1",
		TriggerMode: model.CompactionTriggerAuto, Model: "m", CreatedAt: base,
	}); err != nil {
		t.Fatalf("seed compaction: %v", err)
	}
}

func TestHistoryLoader_RemainingErrorPaths(t *testing.T) {
	ctx := context.Background()

	// 无 compaction 表数据 + messages 表缺失 → ListRenderableMessages 错误带语境
	dbNoMsg, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "hist_nomsg.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := dbNoMsg.AutoMigrate(&model.ConversationCompaction{}); err != nil {
		t.Fatal(err)
	}
	oNoMsg := &Orchestrator{subMsgRepo: service.NewMessageRepo(dbNoMsg, service.NewConversationRuntime()), compRepo: service.NewConversationCompactionRepo(dbNoMsg, service.NewConversationRuntime())}
	if _, err := oNoMsg.LoadHistory(ctx, HistoryLoadInput{ConvID: "c1"}); err == nil || !strings.Contains(err.Error(), "list renderable messages") {
		t.Fatalf("missing messages table fallback error = %v", err)
	}

	// keep_from 查询错误（第 2 个 messages 查询失败）→ loadCompactionTail 错误上抛
	for _, tc := range []struct {
		name    string
		failAt  int
		wantErr string
	}{
		{"keep_from", 2, "load compaction keep_from message"},
		{"after_boundary", 4, "load messages after compaction boundary"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, orch, msgRepo, compRepo := setupHistoryErrorDB(t)
			seedHistoryErrorFixture(t, msgRepo, compRepo)
			msgQueries := 0
			if err := db.Callback().Query().Before("gorm:query").Register("hist_fail_"+tc.name, func(tx *gorm.DB) {
				if tx.Statement.Table == "messages" {
					msgQueries++
					if msgQueries == tc.failAt {
						tx.AddError(errors.New("msg query boom"))
					}
				}
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := orch.LoadHistory(ctx, HistoryLoadInput{ConvID: "c1"}); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("LoadHistory error = %v, want contain %q", err, tc.wantErr)
			}
		})
	}
}
