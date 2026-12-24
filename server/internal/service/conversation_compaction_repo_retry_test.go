package service

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
)

func TestIsSQLiteBusyError(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{nil, false},
		{errString("other error"), false},
		{errString("insert conversation compaction: database is locked"), true},
		{errString("SQLITE_BUSY_SNAPSHOT"), true},
		{errString("database table is locked"), true},
	}
	for _, tc := range cases {
		if got := isSQLiteBusyError(tc.err); got != tc.want {
			t.Errorf("isSQLiteBusyError(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

type errString string

func (e errString) Error() string { return string(e) }

// SQLite 事务快照升级遇并发写（另一个连接短暂持有写锁）时有限重试后成功。
func TestCreateIfConversationActive_RetriesSQLiteBusy(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "compaction_retry.db")
	db, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.Conversation{}, &model.Message{}, &model.ConversationCompaction{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Conversation{ID: "conv-retry", UserID: "u1"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Message{ID: "m1", ConversationID: "conv-retry", UserID: "u1", Role: "user", Content: "x", Status: model.MsgStatusNormal}).Error; err != nil {
		t.Fatal(err)
	}
	repo := NewConversationCompactionRepo(db, NewConversationRuntime())

	// 第二个连接短暂持有写锁，模拟异步成本/向量落库并发写。
	other, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	ctx := context.Background()
	conn, err := other.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	releaseDone := make(chan struct{})
	go func() {
		time.Sleep(50 * time.Millisecond)
		_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		_ = conn.Close()
		close(releaseDone)
	}()
	row := &model.ConversationCompaction{
		ConversationID: "conv-retry", Summary: "s", ThroughMsgID: "m1",
		TriggerMode: model.CompactionTriggerAuto, Model: "m",
	}
	inserted, err := repo.CreateIfConversationActive(ctx, row)
	<-releaseDone
	if err != nil {
		t.Fatalf("expected retry to succeed after lock release: %v", err)
	}
	if !inserted || row.ID == "" {
		t.Fatalf("row should be inserted: inserted=%v row=%+v", inserted, row)
	}
}

// 非 busy 错误直接返回（不重试）；重试等待期间 ctx 取消返回 ctx.Err。
func TestCreateIfConversationActive_NonBusyAndCancel(t *testing.T) {
	ctx := context.Background()
	// 非 busy 错误：关闭 DB 后错误不是 database is locked，应立即透传。
	dbPath := filepath.Join(t.TempDir(), "compaction_nonbusy.db")
	db, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.Conversation{}, &model.ConversationCompaction{}); err != nil {
		t.Fatal(err)
	}
	repo := NewConversationCompactionRepo(db, NewConversationRuntime())
	sqlDB, _ := db.DB()
	_ = sqlDB.Close()
	if _, err := repo.CreateIfConversationActive(ctx, &model.ConversationCompaction{
		ConversationID: "conv-x", Summary: "s", ThroughMsgID: "m", TriggerMode: model.CompactionTriggerAuto, Model: "m",
	}); err == nil {
		t.Fatal("closed db should return error")
	}

	// 重试等待期间 ctx 取消/超时。
	db2Path := filepath.Join(t.TempDir(), "compaction_cancel.db")
	db2, err := gorm.Open(sqlite.Open(db2Path), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db2.AutoMigrate(&model.Conversation{}, &model.Message{}, &model.ConversationCompaction{}); err != nil {
		t.Fatal(err)
	}
	if err := db2.Create(&model.Conversation{ID: "conv-cancel", UserID: "u1"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db2.Create(&model.Message{ID: "m", ConversationID: "conv-cancel", UserID: "u1", Role: "user", Content: "x", Status: model.MsgStatusNormal}).Error; err != nil {
		t.Fatal(err)
	}
	repo2 := NewConversationCompactionRepo(db2, NewConversationRuntime())
	other, err := sql.Open("sqlite3", db2Path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	conn, err := other.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	holdCtx, cancel := context.WithTimeout(ctx, 15*time.Millisecond)
	defer cancel()
	_, err = repo2.CreateIfConversationActive(holdCtx, &model.ConversationCompaction{
		ConversationID: "conv-cancel", Summary: "s", ThroughMsgID: "m", TriggerMode: model.CompactionTriggerAuto, Model: "m",
	})
	_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
	_ = conn.Close()
	if err == nil {
		t.Fatal("context timeout while retrying should error")
	}
	// 可能是 context.DeadlineExceeded 或在 ctx 过期后的事务错误；两者都必须非 nil（已断言）。
}
