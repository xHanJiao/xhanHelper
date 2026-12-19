package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/agent/ctxflow"
	"xhan-helper/internal/agent/promptbuilder"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

func setupStickyTestOrchestrator(t *testing.T) (*Orchestrator, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.ConversationSummary{}, &model.UserProfileFact{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := db.Create(&model.ConversationSummary{
		ID: "sum-1", UserID: "u1", ConversationID: "c1",
		SummaryText: "近期摘要：讨论了函数级暴露", CreatedAt: now,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.UserProfileFact{
		ID: "f-1", UserID: "u1", Field: "称呼", Value: "小明",
		Status: model.FactStatusActive, CreatedAt: now,
	}).Error; err != nil {
		t.Fatal(err)
	}
	profileRepo := service.NewUserProfileFactRepo(db)
	pb := promptbuilder.NewPromptBuilder("base", tool.NewRegistry(), nil, false)
	provider := NewPromptResourceProvider(profileRepo, nil)
	pb.SetResourceProvider(provider)
	o := &Orchestrator{
		systemPromptBuilder:  pb,
		resourceProvider:     provider,
		summaryRepo:          service.NewConversationSummaryRepo(db),
		profileFactRepo:      profileRepo,
		vectorStore:          NewVectorStore(),
		summaryAttachCount:   10,
		summaryAttachMaxDays: 3,
		contextFormatter:     ctxflow.NewXMLFormatter(),
	}
	return o, db
}

// 缓存友好布局：profile 进 system prompt 资源前缀；user 小资源区不重复注入 profile/summary；
// ConversationSummary 即使存在也不再创建/注入。
func TestResourceLayout_ProfileInSystemPromptSummaryRetired(t *testing.T) {
	o, _ := setupStickyTestOrchestrator(t)
	ctx := context.Background()
	req := &RunRequest{UserID: "u1", ConversationID: "c1", UserMessageContent: "你好"}
	buildSystemPrompt := func(r *RunRequest) string {
		res, err := o.systemPromptBuilder.Build(ctx, promptbuilder.BuildOptions{
			UserID:         r.UserID,
			ConversationID: r.ConversationID,
			PinnedEventIDs: r.PinnedEventIDs,
		})
		if err != nil {
			t.Fatal(err)
		}
		return res.Prompt
	}
	sys := buildSystemPrompt(req)
	for _, want := range []string{"<profile>", "称呼: 小明", "</profile>"} {
		if !strings.Contains(sys, want) {
			t.Errorf("system prompt 资源前缀缺少 %q:\n%s", want, sys)
		}
	}
	for _, forbidden := range []string{"<summaries", "近期摘要"} {
		if strings.Contains(sys, forbidden) {
			t.Errorf("ConversationSummary 已下线，不应注入 %q", forbidden)
		}
	}

	msg := o.buildUserMessage(ctx, req, nil)
	xml := derefXML(msg.XMLContext)
	for _, want := range []string{"<current_datetime>", "<user_query>你好</user_query>"} {
		if !strings.Contains(xml, want) {
			t.Errorf("XMLContext 缺少 %q:\n%s", want, xml)
		}
	}
	for _, forbidden := range []string{"<profile", "小明", "<summaries", "近期摘要", "<resource_zone>"} {
		if strings.Contains(xml, forbidden) {
			t.Errorf("当前 user 消息不应包含 %q:\n%s", forbidden, xml)
		}
	}
	if _, err := GetResourceInject(msg); err != nil {
		t.Fatalf("empty resource_inject read error: %v", err)
	}
	if inj, _ := GetResourceInject(msg); inj != nil {
		t.Errorf("empty small resource zone should omit resource_inject, got %+v", inj)
	}
	if v, err := GetEnvelopeV(msg); err != nil || v != 1 {
		t.Errorf("envelope_v = %d err=%v, want 1", v, err)
	}
}

// profile 异步更新只影响下一次 system prompt 构建；同输入字节稳定。
func TestResourceLayout_ProfileUpdateNextBuildOnly(t *testing.T) {
	o, db := setupStickyTestOrchestrator(t)
	ctx := context.Background()
	build := func() string {
		res, err := o.systemPromptBuilder.Build(ctx, promptbuilder.BuildOptions{UserID: "u1", ConversationID: "c1"})
		if err != nil {
			t.Fatal(err)
		}
		return res.Prompt
	}
	first := build()
	if first != build() {
		t.Fatal("same input build must be byte stable")
	}
	if !strings.Contains(first, "小明") {
		t.Fatalf("profile missing: %s", first)
	}
	if err := db.Model(&model.UserProfileFact{}).Where("id = ?", "f-1").Update("value", "小刚").Error; err != nil {
		t.Fatal(err)
	}
	next := build()
	if !strings.Contains(next, "小刚") || strings.Contains(next, "小明") {
		t.Fatalf("next build should reflect updated profile: %s", next)
	}
}
