package agent

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/agent/ctxflow"
	"xhan-helper/internal/agent/promptbuilder"
	"xhan-helper/internal/agent/retrieval"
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
	o := &Orchestrator{
		systemPromptBuilder:  promptbuilder.NewPromptBuilder("base", tool.NewRegistry(), nil, false),
		summaryRepo:          service.NewConversationSummaryRepo(db),
		profileFactRepo:      service.NewUserProfileFactRepo(db),
		vectorStore:          NewVectorStore(),
		summaryAttachCount:   10,
		summaryAttachMaxDays: 3,
		contextFormatter:     ctxflow.NewXMLFormatter(),
		resourceZoneEnabled:  true,
		resourceZoneQuotas:   ctxflow.DefaultZoneQuotas(),
		resourceZoneBudgets:  ctxflow.DefaultZoneBudgets(),
		resourceZoneBudget:   24000,
	}
	return o, db
}

func memPackets(prefix string, n int) []retrieval.ContextPacket {
	out := make([]retrieval.ContextPacket, 0, n)
	for i := 0; i < n; i++ {
		content := prefix + strings.Repeat("记", 100)
		out = append(out, retrieval.ContextPacket{
			ID:   prefix + "-" + string(rune('a'+i)),
			Type: ctxflow.TypeMemory,
			Text: content,
			Meta: retrieval.EntityMeta{Content: content},
		})
	}
	return out
}

func TestStickyResourceZone_InjectedIntoUserMessageNotSystemPrompt(t *testing.T) {
	o, _ := setupStickyTestOrchestrator(t)
	ctx := context.Background()
	req := &RunRequest{UserID: "u1", ConversationID: "c1", UserMessageContent: "你好"}

	promptRes, err := o.systemPromptBuilder.Build(ctx, promptbuilder.BuildOptions{UserID: "u1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"<profile", "<summaries", "小明", "近期摘要", "稳定上下文"} {
		if strings.Contains(promptRes.Prompt, forbidden) {
			t.Errorf("system prompt 不应包含动态内容 %q:\n%s", forbidden, promptRes.Prompt)
		}
	}

	msg := o.buildUserMessage(ctx, req, nil)
	xml := derefXML(msg.XMLContext)
	for _, want := range []string{"<profile", "小明", "<summaries", "近期摘要：讨论了函数级暴露", "<user_query>"} {
		if !strings.Contains(xml, want) {
			t.Errorf("XMLContext 缺少 %q:\n%s", want, xml)
		}
	}
	pi, si, ui := strings.Index(xml, "<profile"), strings.Index(xml, "<summaries"), strings.Index(xml, "<user_query>")
	if pi < 0 || si < 0 || ui < 0 || !(pi < si && si < ui) {
		t.Errorf("sticky 顺序应为 profile → summaries → user_query: %d,%d,%d\n%s", pi, si, ui, xml)
	}
}

func TestStickyResourceZone_NotTrimmedAndBudgetFirst(t *testing.T) {
	o, _ := setupStickyTestOrchestrator(t)
	ctx := context.Background()
	baseReq := &RunRequest{UserID: "u1", ConversationID: "c1", UserMessageContent: "继续"}

	stickyXML := o.buildStickyResourceXML(ctx, baseReq)
	if stickyXML == "" {
		t.Fatal("sticky xml should not be empty")
	}
	stickyChars := utf8.RuneCountInString(stickyXML)
	memFresh := memPackets("记忆", 4)
	rr := &ctxflow.RetrieveResult{Packets: map[string][]retrieval.ContextPacket{ctxflow.TypeMemory: memFresh}}
	oneMemBlock := utf8.RuneCountInString(ctxflow.FormatResourceZone(memFresh[3:]))

	t.Run("trimmable budget = total - sticky", func(t *testing.T) {
		o.resourceZoneBudget = stickyChars + oneMemBlock + 5
		msg := o.buildUserMessage(ctx, baseReq, rr)
		xml := derefXML(msg.XMLContext)
		for _, want := range []string{"<profile", "小明", "<summaries", "近期摘要：讨论了函数级暴露"} {
			if !strings.Contains(xml, want) {
				t.Fatalf("sticky 必须完整保留 %q:\n%s", want, xml)
			}
		}
		if n := strings.Count(xml, "<memory "); n != 1 {
			t.Fatalf("trimmable budget 只够 1 条记忆，实际 %d 条:\n%s", n, xml)
		}
		if strings.Index(xml, "<profile") >= strings.Index(xml, "<memories") {
			t.Errorf("sticky 应在可裁剪资源区之前:\n%s", xml)
		}
	})

	t.Run("sticky over total budget still injected，trimmable empty", func(t *testing.T) {
		o.resourceZoneBudget = 10
		msg := o.buildUserMessage(ctx, baseReq, rr)
		xml := derefXML(msg.XMLContext)
		for _, want := range []string{"<profile", "小明", "<summaries", "近期摘要：讨论了函数级暴露"} {
			if !strings.Contains(xml, want) {
				t.Fatalf("sticky 超总预算仍要完整注入 %q:\n%s", want, xml)
			}
		}
		if strings.Contains(xml, "<memories") || strings.Contains(xml, "<memory ") {
			t.Fatalf("sticky 超总预算时可裁剪资源区应清空:\n%s", xml)
		}
	})

	t.Run("resource_zone disabled still injects sticky", func(t *testing.T) {
		o.resourceZoneEnabled = false
		o.resourceZoneBudget = 10
		defer func() { o.resourceZoneEnabled = true }()
		msg := o.buildUserMessage(ctx, baseReq, rr)
		xml := derefXML(msg.XMLContext)
		for _, want := range []string{"<profile", "小明", "<summaries", "近期摘要：讨论了函数级暴露"} {
			if !strings.Contains(xml, want) {
				t.Fatalf("resource_zone 关闭时 sticky 仍应注入 %q:\n%s", want, xml)
			}
		}
		if n := strings.Count(xml, "<summaries"); n != 1 {
			t.Errorf("summary 不应重复注入，got %d:\n%s", n, xml)
		}
		// 关闭资源区时 memory/note/event 仍走旧的常规格式化（legacy），不能被 sticky 开关弄丢
		if !strings.Contains(xml, "<memories") || !strings.Contains(xml, "记忆-a") {
			t.Errorf("resource_zone 关闭时 memory 仍应按 legacy 格式化注入:\n%s", xml)
		}
		if n := strings.Count(xml, "<memory "); n != 4 {
			t.Errorf("legacy memory 应注入全部 4 条 fresh，实际 %d:\n%s", n, xml)
		}
	})
}

func TestStickyResourceZone_SkipsSummaryWhenCompactionCheckpoint(t *testing.T) {
	o, _ := setupStickyTestOrchestrator(t)
	ctx := context.Background()
	req := &RunRequest{UserID: "u1", ConversationID: "c1", UserMessageContent: "继续", CompactionCheckpoint: true}
	xml := derefXML(o.buildUserMessage(ctx, req, nil).XMLContext)
	for _, want := range []string{"<profile", "小明", "<user_query>"} {
		if !strings.Contains(xml, want) {
			t.Errorf("compaction checkpoint 生效时 profile 仍应注入 %q:\n%s", want, xml)
		}
	}
	if strings.Contains(xml, "<summaries") || strings.Contains(xml, "近期摘要：讨论了函数级暴露") {
		t.Errorf("compaction checkpoint 生效时不应重复注入 sticky 摘要:\n%s", xml)
	}

	// 新 session（无 checkpoint）仍注入摘要承担跨 session 续接。
	req.CompactionCheckpoint = false
	xml = derefXML(o.buildUserMessage(ctx, req, nil).XMLContext)
	if !strings.Contains(xml, "<summaries") || !strings.Contains(xml, "近期摘要：讨论了函数级暴露") {
		t.Errorf("无 compaction checkpoint 时应注入 sticky 摘要:\n%s", xml)
	}
}

func TestStickyResourceZone_FreshRebuildIgnoresPreviousXML(t *testing.T) {
	o, db := setupStickyTestOrchestrator(t)
	ctx := context.Background()
	req := &RunRequest{UserID: "u1", ConversationID: "c1", UserMessageContent: "第一轮"}
	xml1 := derefXML(o.buildUserMessage(ctx, req, nil).XMLContext)

	// 更新画像与摘要
	if err := db.Model(&model.UserProfileFact{}).Where("id = ?", "f-1").Update("value", "小刚").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.ConversationSummary{}).Where("id = ?", "sum-1").Update("summary_text", "新摘要内容").Error; err != nil {
		t.Fatal(err)
	}
	req2 := &RunRequest{
		UserID: "u1", ConversationID: "c1", UserMessageContent: "第二轮",
		PreviousUserXMLContext: xml1, // 上一条 XML 里的旧 profile/summary 不能被 carry
	}
	xml2 := derefXML(o.buildUserMessage(ctx, req2, nil).XMLContext)
	if !strings.Contains(xml2, "小刚") || !strings.Contains(xml2, "新摘要内容") {
		t.Fatalf("下一轮应 fresh 注入更新后的画像/摘要:\n%s", xml2)
	}
	if strings.Contains(xml2, "小明") || strings.Contains(xml2, "近期摘要：讨论了函数级暴露") {
		t.Fatalf("旧 profile/summary 不应残留:\n%s", xml2)
	}
}
