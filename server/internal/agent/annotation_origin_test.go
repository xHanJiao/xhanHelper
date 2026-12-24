package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func TestAnnotationReplier_BuildUserMessageAndOrigin(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.ConversationSummary{}, &model.Message{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	summaryRepo := service.NewConversationSummaryRepo(db)
	msgRepo := service.NewMessageRepo(db, service.NewConversationRuntime())
	convID := "conv-1"
	if err := db.Create(&model.ConversationSummary{
		ID: "sum00001", ConversationID: convID, UserID: "u1", SummaryText: "之前聊过装修", Status: "active", CreatedAt: time.Now(),
	}).Error; err != nil {
		t.Fatalf("seed summary: %v", err)
	}
	if err := db.Create(&[]model.Message{
		{ID: "msg00001", ConversationID: convID, UserID: "u1", Role: "user", Content: "装修预算多少", Status: model.MsgStatusNormal, CreatedAt: time.Now()},
		{ID: "msg00002", ConversationID: convID, UserID: "u1", Role: "assistant", Content: "大概二十万", Status: model.MsgStatusNormal, CreatedAt: time.Now().Add(time.Second)},
	}).Error; err != nil {
		t.Fatalf("seed messages: %v", err)
	}

	r := &AnnotationReplier{msgRepo: msgRepo, summaryRepo: summaryRepo}
	doc := &model.Document{ID: "doc-1", UserID: "u1", Title: "装修笔记", ConversationID: &convID}
	anno := &model.DocumentAnnotation{ID: "anno-1", DocumentID: "doc-1", Quote: "预算二十万", Note: "为什么", Orphaned: true}
	thread := []model.DocumentAnnotationReply{
		{Role: "user", Content: "第一条"},
		{Role: "assistant", Content: "第二条"},
	}
	text := r.buildUserMessage(context.Background(), "u1", doc, anno, thread, "追问")
	for _, want := range []string{"装修笔记", "预算二十万", "为什么", "已失活", "第一条", "第二条", "摘要：之前聊过装修", "装修预算多少", "AI：大概二十万", "【本次追问】追问"} {
		if !strings.Contains(text, want) {
			t.Errorf("message missing %q:\n%s", want, text)
		}
	}

	// 无批注 + 无追问 + 无原点会话：仍要有兜底提示。
	doc.ConversationID = nil
	plain := &model.DocumentAnnotation{ID: "anno-2", DocumentID: "doc-1", Quote: "只划了线"}
	text = r.buildUserMessage(context.Background(), "u1", doc, plain, nil, "")
	if !strings.Contains(text, "用户只划了线") || !strings.Contains(text, "请针对这条批注") {
		t.Errorf("plain annotation message wrong:\n%s", text)
	}
	if strings.Contains(text, "【相关背景") {
		t.Errorf("no conversation should not include origin context:\n%s", text)
	}

	// 仓库错误按降级处理，不 panic、不阻断。
	if err := db.Migrator().DropTable(&model.ConversationSummary{}, &model.Message{}); err != nil {
		t.Fatalf("drop: %v", err)
	}
	doc.ConversationID = &convID
	text = r.buildUserMessage(context.Background(), "u1", doc, plain, nil, "")
	if !strings.Contains(text, "请针对这条批注") {
		t.Errorf("repo errors should degrade, got:\n%s", text)
	}
}

func TestAnnotationReplier_TryLockAndErrors(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Document{}, &model.DocumentAnnotation{}, &model.DocumentAnnotationReply{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	r := NewAnnotationReplier(&AnnotationReplierConfig{
		AnnoRepo:  service.NewDocumentAnnotationRepo(db),
		DocRepo:   service.NewDocumentRepo(db),
		ReplyRepo: service.NewDocumentAnnotationReplyRepo(db),
		Client:    &syncMockLLM{},
		Registry:  noopRegistry(),
	})

	unlock, ok := r.mu.tryLock("anno-1")
	if !ok {
		t.Fatal("first lock should succeed")
	}
	if _, ok := r.mu.tryLock("anno-1"); ok {
		t.Fatal("second lock on the same key must fail")
	}
	unlock()
	if _, ok := r.mu.tryLock("anno-1"); !ok {
		t.Fatal("lock should be available after unlock")
	}

	// 同 key 已锁 → Generate 返回 busy。
	block, ok := r.mu.tryLock("anno-busy")
	if !ok {
		t.Fatal("lock failed")
	}
	defer block()
	if _, err := r.Generate(context.Background(), "u1", "anno-busy", ""); err != ErrAnnotationReplyBusy {
		t.Fatalf("expected busy error, got %v", err)
	}

	if _, err := r.Generate(context.Background(), "u1", "missing", ""); err == nil {
		t.Fatal("missing annotation must fail")
	}
}

func TestNewAnnotationReplier_PanicsOnMissingDep(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("missing required dependency must panic")
		}
	}()
	NewAnnotationReplier(&AnnotationReplierConfig{})
}
