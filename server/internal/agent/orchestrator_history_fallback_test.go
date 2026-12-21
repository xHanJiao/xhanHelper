package agent

import (
	"bytes"
	"context"
	"log"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/agent/ctxflow"
	"xhan-helper/internal/agent/retrieval"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func setupFallbackSummaryEnv(t *testing.T) (*Orchestrator, *gorm.DB, *service.ConversationSummaryRepo) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sql db: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.ConversationSummary{}, &model.Message{}, &model.Conversation{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	summaryRepo := service.NewConversationSummaryRepo(db)
	o := &Orchestrator{
		contextFormatter: ctxflow.NewXMLFormatter(),
		summaryRepo:      summaryRepo,
		subMsgRepo:       service.NewMessageRepo(db),
	}
	return o, db, summaryRepo
}

func seedFallbackSummary(t *testing.T, repo *service.ConversationSummaryRepo, s model.ConversationSummary) {
	t.Helper()
	if s.Status == "" {
		s.Status = "active"
	}
	if err := repo.Create(context.Background(), &s); err != nil {
		t.Fatalf("seed summary %s: %v", s.ID, err)
	}
}

func TestBuildUserMessage_RecentInjectionGating(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	long := strings.Repeat("长", 2100)
	recent := []model.Message{
		{ID: "ru1", Role: "user", Content: "上一轮问题", CreatedAt: now.Add(-10 * time.Minute)},
		{ID: "ra1", Role: "assistant", Content: "上一轮回答", CreatedAt: now.Add(-9 * time.Minute)},
		{ID: "ru2", Role: "user", Content: long, CreatedAt: now.Add(-5 * time.Minute)},
	}

	t.Run("injects recent on new session without checkpoint even when resource zone disabled", func(t *testing.T) {
		o, _, _ := setupFallbackSummaryEnv(t)
		o.resourceZoneEnabled = false
		req := &RunRequest{
			UserID: "u1", ConversationID: "c1", UserMessageContent: "当前问题",
			ResourceNow:        now,
			Window:             WindowResult{Size: 1, IsNewSession: true, SkipHistory: true},
			RecentUserMessages: recent,
		}
		msg := o.buildUserMessage(ctx, req, nil)
		xml := derefXML(msg.XMLContext)
		for _, want := range []string{
			"<recent ", "上一轮问题", "上一轮回答",
			`id="ru1"`, `role="user"`, `id="ra1"`, `role="assistant"`,
			strings.Repeat("长", 2000) + "…",
			"<current_datetime>", "<user_query>当前问题</user_query>",
		} {
			if !strings.Contains(xml, want) {
				t.Errorf("recent XML missing %q:\n%s", want, xml)
			}
		}
		if strings.Contains(xml, long) {
			t.Errorf("recent item should truncate to 2000 runes:\n%s", xml)
		}
		if strings.Index(xml, "<recent") > strings.Index(xml, "<current_datetime>") {
			t.Errorf("<recent> must render before <current_datetime>:\n%s", xml)
		}
		if v, err := GetEnvelopeV(msg); err != nil || v != 1 {
			t.Errorf("envelope_v = %d err=%v, want 1", v, err)
		}
		if inj, err := GetResourceInject(msg); err != nil || inj != nil {
			t.Errorf("recent must not write resource_inject: inj=%+v err=%v", inj, err)
		}
		if GetWindowSize(msg) != 1 || GetSessionStart(msg) != msg.ID {
			t.Errorf("window extras wrong: size=%d start=%s self=%s", GetWindowSize(msg), GetSessionStart(msg), msg.ID)
		}
	})

	t.Run("orchestrator recentMaxChars overrides truncation", func(t *testing.T) {
		o, _, _ := setupFallbackSummaryEnv(t)
		o.recentMaxChars = 10
		req := &RunRequest{
			UserID: "u1", ConversationID: "c1", UserMessageContent: "当前问题",
			ResourceNow:        now,
			Window:             WindowResult{Size: 1, IsNewSession: true, SkipHistory: true},
			RecentUserMessages: recent,
		}
		xml := derefXML(o.buildUserMessage(ctx, req, nil).XMLContext)
		if !strings.Contains(xml, `id="ru2"`) || !strings.Contains(xml, strings.Repeat("长", 10)+"…") {
			t.Errorf("recent ru2 should truncate to configured 10 runes:\n%s", xml)
		}
		if strings.Contains(xml, strings.Repeat("长", 11)) {
			t.Errorf("recent ru2 must not keep more than configured 10 runes:\n%s", xml)
		}
	})

	t.Run("checkpoint blocks recent", func(t *testing.T) {
		o, _, _ := setupFallbackSummaryEnv(t)
		req := &RunRequest{
			UserID: "u1", ConversationID: "c1", UserMessageContent: "当前问题",
			ResourceNow: now, CompactionCheckpoint: true,
			Window:             WindowResult{Size: 1, IsNewSession: true, SkipHistory: true},
			RecentUserMessages: recent,
		}
		xml := derefXML(o.buildUserMessage(ctx, req, nil).XMLContext)
		if strings.Contains(xml, "<recent") || strings.Contains(xml, "上一轮问题") {
			t.Fatalf("compaction checkpoint must block recent:\n%s", xml)
		}
	})

	t.Run("non new session blocks recent", func(t *testing.T) {
		o, _, _ := setupFallbackSummaryEnv(t)
		req := &RunRequest{
			UserID: "u1", ConversationID: "c1", UserMessageContent: "继续",
			ResourceNow:        now,
			Window:             WindowResult{Size: 2, IsNewSession: false, SkipHistory: false},
			RecentUserMessages: recent,
		}
		xml := derefXML(o.buildUserMessage(ctx, req, nil).XMLContext)
		if strings.Contains(xml, "<recent") {
			t.Fatalf("non-new session must not inject recent:\n%s", xml)
		}
	})

	t.Run("empty recent does not render empty block", func(t *testing.T) {
		o, _, _ := setupFallbackSummaryEnv(t)
		req := &RunRequest{
			UserID: "u1", ConversationID: "c1", UserMessageContent: "首条",
			ResourceNow: now,
			Window:      WindowResult{Size: 3, IsNewSession: true, SkipHistory: false},
		}
		xml := derefXML(o.buildUserMessage(ctx, req, nil).XMLContext)
		if strings.Contains(xml, "<recent") {
			t.Fatalf("empty recent must not render empty block:\n%s", xml)
		}
	})
}

func TestBuildUserMessage_FallbackSummaryContentOrderAndSelection(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	parent := "sum-parent"
	oldActive := model.ConversationSummary{
		ID: "sum-old", UserID: "u1", ConversationID: "c1", SummaryText: "更旧 active 摘要不应出现",
		Topics: "旧话题", Status: "active", CreatedAt: now.Add(-6 * 24 * time.Hour),
	}
	superseded := model.ConversationSummary{
		ID: "sum-superseded", UserID: "u1", ConversationID: "c1", SummaryText: "superseded 摘要不应出现",
		Topics: "过期", Status: "superseded", CreatedAt: now.Add(-1 * time.Hour),
	}
	latest := model.ConversationSummary{
		ID: "sum-latest", UserID: "u1", ConversationID: "c1",
		SummaryText: "五天前的存量导航摘要", CoverFromMsgID: "m-cover-from", CoverToMsgID: "m-cover-to",
		ParentSummaryID: &parent, Topics: "薪资,调研", Status: "active",
		CreatedAt: now.Add(-5 * 24 * time.Hour),
	}

	t.Run("latest active only, fallback description, metadata and order", func(t *testing.T) {
		o, db, repo := setupFallbackSummaryEnv(t)
		o.resourceZoneEnabled = false // 不按 resource_zone.enabled 门控
		seedFallbackSummary(t, repo, oldActive)
		seedFallbackSummary(t, repo, superseded)
		seedFallbackSummary(t, repo, latest)
		var beforeCount int64
		if err := db.Model(&model.ConversationSummary{}).Count(&beforeCount).Error; err != nil || beforeCount != 3 {
			t.Fatalf("seed count = %d err=%v", beforeCount, err)
		}
		req := &RunRequest{
			UserID: "u1", ConversationID: "c1", UserMessageContent: "当前问题",
			ResourceNow: now,
			Window:      WindowResult{Size: 1, IsNewSession: true, SkipHistory: true},
			RecentUserMessages: []model.Message{
				{ID: "ru1", Role: "user", Content: "最近一轮用户", CreatedAt: now.Add(-5 * time.Minute)},
				{ID: "ra1", Role: "assistant", Content: "最近一轮回答", CreatedAt: now.Add(-4 * time.Minute)},
			},
		}
		msg := o.buildUserMessage(ctx, req, nil)
		xml := derefXML(msg.XMLContext)
		for _, want := range []string{
			"<summaries ", retrieval.DescFallbackSummary, "五天前的存量导航摘要",
			`id="sum-latest"`, `parent="sum-parent"`, `topics="薪资,调研"`,
			`cover_from="m-cover-from"`, `cover_to="m-cover-to"`,
			"<recent ", "最近一轮用户", "最近一轮回答",
			"<current_datetime>", "<user_query>当前问题</user_query>",
		} {
			if !strings.Contains(xml, want) {
				t.Errorf("XML missing %q:\n%s", want, xml)
			}
		}
		for _, forbidden := range []string{"更旧 active 摘要不应出现", "superseded 摘要不应出现", retrieval.DescSummary} {
			if strings.Contains(xml, forbidden) {
				t.Errorf("XML must not contain %q:\n%s", forbidden, xml)
			}
		}
		summaryIdx := strings.Index(xml, "<summaries")
		recentIdx := strings.Index(xml, "<recent")
		datetimeIdx := strings.Index(xml, "<current_datetime>")
		queryIdx := strings.Index(xml, "<user_query>")
		if summaryIdx < 0 || recentIdx < 0 || summaryIdx > recentIdx || recentIdx > datetimeIdx || datetimeIdx > queryIdx {
			t.Errorf("block order must be summaries < recent < current_datetime < user_query:\n%s", xml)
		}
		if v, err := GetEnvelopeV(msg); err != nil || v != 1 {
			t.Errorf("envelope_v = %d err=%v", v, err)
		}
		if inj, err := GetResourceInject(msg); err != nil || inj != nil {
			t.Errorf("fallback summary must not write resource_inject: inj=%+v err=%v", inj, err)
		}
		// 确定性 + 不修改存量摘要行
		again := derefXML(o.buildUserMessage(ctx, req, nil).XMLContext)
		if again != xml {
			t.Fatal("fallback summary XML must be byte-stable")
		}
		var afterCount int64
		if err := db.Model(&model.ConversationSummary{}).Count(&afterCount).Error; err != nil || afterCount != beforeCount {
			t.Fatalf("summary rows must stay read-only: before=%d after=%d err=%v", beforeCount, afterCount, err)
		}
	})

	t.Run("summary without recent still injects", func(t *testing.T) {
		o, _, repo := setupFallbackSummaryEnv(t)
		seedFallbackSummary(t, repo, latest)
		req := &RunRequest{
			UserID: "u1", ConversationID: "c1", UserMessageContent: "只有摘要",
			ResourceNow: now,
			Window:      WindowResult{Size: 1, IsNewSession: true, SkipHistory: true},
		}
		xml := derefXML(o.buildUserMessage(ctx, req, nil).XMLContext)
		if !strings.Contains(xml, "五天前的存量导航摘要") || strings.Contains(xml, "<recent") {
			t.Fatalf("summary-only injection wrong:\n%s", xml)
		}
	})

	t.Run("skip history without new session injects summary but not recent", func(t *testing.T) {
		o, _, repo := setupFallbackSummaryEnv(t)
		seedFallbackSummary(t, repo, latest)
		req := &RunRequest{
			UserID: "u1", ConversationID: "c1", UserMessageContent: "独立门控",
			ResourceNow: now,
			Window:      WindowResult{Size: 1, IsNewSession: false, SkipHistory: true},
			RecentUserMessages: []model.Message{
				{ID: "ru1", Role: "user", Content: "不应 fresh 注入的 recent", CreatedAt: now.Add(-time.Minute)},
			},
		}
		xml := derefXML(o.buildUserMessage(ctx, req, nil).XMLContext)
		if !strings.Contains(xml, "五天前的存量导航摘要") || strings.Contains(xml, "<recent") || strings.Contains(xml, "不应 fresh 注入的 recent") {
			t.Fatalf("independent summary gate wrong:\n%s", xml)
		}
	})

	t.Run("blank summary no empty block, recent remains", func(t *testing.T) {
		o, _, repo := setupFallbackSummaryEnv(t)
		seedFallbackSummary(t, repo, model.ConversationSummary{
			ID: "sum-blank", UserID: "u1", ConversationID: "c1", SummaryText: "   \n\t ",
			Status: "active", CreatedAt: now,
		})
		req := &RunRequest{
			UserID: "u1", ConversationID: "c1", UserMessageContent: "空白摘要",
			ResourceNow: now,
			Window:      WindowResult{Size: 1, IsNewSession: true, SkipHistory: true},
			RecentUserMessages: []model.Message{
				{ID: "ru1", Role: "user", Content: "仍有 recent", CreatedAt: now.Add(-time.Minute)},
			},
		}
		xml := derefXML(o.buildUserMessage(ctx, req, nil).XMLContext)
		if strings.Contains(xml, "<summaries") || strings.Contains(xml, "sum-blank") {
			t.Fatalf("blank summary must not render empty block:\n%s", xml)
		}
		if !strings.Contains(xml, "<recent ") || !strings.Contains(xml, "仍有 recent") {
			t.Fatalf("recent should remain when summary blank:\n%s", xml)
		}
	})

	t.Run("only superseded or none no summary", func(t *testing.T) {
		o, _, repo := setupFallbackSummaryEnv(t)
		req := &RunRequest{
			UserID: "u1", ConversationID: "c1", UserMessageContent: "没有摘要",
			ResourceNow: now,
			Window:      WindowResult{Size: 1, IsNewSession: true, SkipHistory: true},
		}
		if xml := derefXML(o.buildUserMessage(ctx, req, nil).XMLContext); strings.Contains(xml, "<summaries") {
			t.Fatalf("no record should not render summaries:\n%s", xml)
		}
		seedFallbackSummary(t, repo, superseded)
		if xml := derefXML(o.buildUserMessage(ctx, req, nil).XMLContext); strings.Contains(xml, "<summaries") {
			t.Fatalf("superseded-only should not render summaries:\n%s", xml)
		}
	})
}

func TestBuildUserMessage_FallbackSummaryDegradeAndQueryGating(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	recent := []model.Message{{ID: "ru1", Role: "user", Content: "最近对话", CreatedAt: now.Add(-time.Minute)}}

	t.Run("nil summary repo logs warning and skips", func(t *testing.T) {
		o := &Orchestrator{contextFormatter: ctxflow.NewXMLFormatter()}
		var buf bytes.Buffer
		old := log.Writer()
		log.SetOutput(&buf)
		defer log.SetOutput(old)
		req := &RunRequest{
			UserID: "u1", ConversationID: "c1", UserMessageContent: "你好",
			ResourceNow:        now,
			Window:             WindowResult{Size: 1, IsNewSession: true, SkipHistory: true},
			RecentUserMessages: recent,
		}
		xml := derefXML(o.buildUserMessage(ctx, req, nil).XMLContext)
		if !strings.Contains(buf.String(), "WARNING: summaryRepo is nil, skip fallback summary attachment") {
			t.Fatalf("nil summaryRepo must log warning, logs=%q", buf.String())
		}
		if strings.Contains(xml, "<summaries") || !strings.Contains(xml, "最近对话") || !strings.Contains(xml, "<user_query>你好</user_query>") {
			t.Fatalf("nil repo degrade XML wrong:\n%s", xml)
		}
	})

	t.Run("GetLatest error logs and degrades without failing", func(t *testing.T) {
		o, db, _ := setupFallbackSummaryEnv(t)
		if err := db.Migrator().DropTable(&model.ConversationSummary{}); err != nil {
			t.Fatalf("drop summary table: %v", err)
		}
		var buf bytes.Buffer
		old := log.Writer()
		log.SetOutput(&buf)
		defer log.SetOutput(old)
		req := &RunRequest{
			UserID: "u1", ConversationID: "c1", UserMessageContent: "容错",
			ResourceNow:        now,
			Window:             WindowResult{Size: 1, IsNewSession: true, SkipHistory: true},
			RecentUserMessages: recent,
		}
		xml := derefXML(o.buildUserMessage(ctx, req, nil).XMLContext)
		if !strings.Contains(buf.String(), "GetLatest for fallback summary error") {
			t.Fatalf("GetLatest error must be logged, logs=%q", buf.String())
		}
		if strings.Contains(xml, "<summaries") || !strings.Contains(xml, "最近对话") || !strings.Contains(xml, "<user_query>容错</user_query>") {
			t.Fatalf("GetLatest error degrade XML wrong:\n%s", xml)
		}
	})

	t.Run("checkpoint and continuous turns do not query GetLatest", func(t *testing.T) {
		o, db, _ := setupFallbackSummaryEnv(t)
		// 删表后若仍调用 GetLatest 会打出错误日志；无日志证明未查询。
		if err := db.Migrator().DropTable(&model.ConversationSummary{}); err != nil {
			t.Fatalf("drop summary table: %v", err)
		}
		var buf bytes.Buffer
		old := log.Writer()
		log.SetOutput(&buf)
		defer log.SetOutput(old)
		cases := []struct {
			name string
			req  *RunRequest
		}{
			{
				name: "checkpoint blocks both",
				req: &RunRequest{
					UserID: "u1", ConversationID: "c1", UserMessageContent: "有 checkpoint",
					ResourceNow: now, CompactionCheckpoint: true,
					Window:             WindowResult{Size: 1, IsNewSession: true, SkipHistory: true},
					RecentUserMessages: recent,
				},
			},
			{
				name: "continuous turn skip false",
				req: &RunRequest{
					UserID: "u1", ConversationID: "c1", UserMessageContent: "连续会话",
					ResourceNow: now,
					Window:      WindowResult{Size: 2, IsNewSession: false, SkipHistory: false},
				},
			},
			{
				name: "first conversation turn skip false",
				req: &RunRequest{
					UserID: "u1", ConversationID: "c1", UserMessageContent: "第一条",
					ResourceNow: now,
					Window:      WindowResult{Size: 3, IsNewSession: true, SkipHistory: false},
				},
			},
		}
		for _, tc := range cases {
			xml := derefXML(o.buildUserMessage(ctx, tc.req, nil).XMLContext)
			if strings.Contains(xml, "<summaries") || strings.Contains(xml, "<recent") {
				t.Errorf("%s should not inject summaries/recent:\n%s", tc.name, xml)
			}
			if strings.Contains(buf.String(), "GetLatest for fallback summary error") {
				t.Errorf("%s must not call GetLatest, logs=%q", tc.name, buf.String())
			}
		}
	})
}

func TestBuildUserMessage_FallbackSummaryFrozenReplayAndFreshOnNextGap(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	o, _, repo := setupFallbackSummaryEnv(t)
	seedFallbackSummary(t, repo, model.ConversationSummary{
		ID: "sum-freeze", UserID: "u1", ConversationID: "c1", SummaryText: "冻结时的存量摘要",
		Status: "active", CreatedAt: now.Add(-48 * time.Hour),
	})
	req := &RunRequest{
		UserID: "u1", ConversationID: "c1", UserMessageContent: "重放问题",
		ResourceNow: now,
		Window:      WindowResult{Size: 1, IsNewSession: true, SkipHistory: true},
		RecentUserMessages: []model.Message{
			{ID: "ru1", Role: "user", Content: "重放前一轮", CreatedAt: now.Add(-time.Minute)},
		},
	}
	msg := o.buildUserMessage(ctx, req, nil)
	msg.CreatedAt = now
	frozen := derefXML(msg.XMLContext)
	if !strings.Contains(frozen, "冻结时的存量摘要") || !strings.Contains(frozen, "<recent ") {
		t.Fatalf("initial frozen XML missing blocks:\n%s", frozen)
	}
	if err := o.subMsgRepo.Create(ctx, msg); err != nil {
		t.Fatalf("save frozen user msg: %v", err)
	}
	if err := o.subMsgRepo.Create(ctx, &model.Message{
		ID: "a1", ConversationID: "c1", UserID: "u1", Role: "assistant", Content: "重放回答",
		Status: model.MsgStatusNormal, CreatedAt: now.Add(time.Second),
	}); err != nil {
		t.Fatalf("save assistant: %v", err)
	}
	loaded, err := o.LoadHistory(ctx, HistoryLoadInput{ConvID: "c1", AllNormal: true})
	if err != nil || len(loaded.Messages) != 2 {
		t.Fatalf("reload history: msgs=%d err=%v", len(loaded.Messages), err)
	}
	if loaded.Messages[0].Content != frozen {
		t.Fatalf("replayed frozen XML changed:\nwant=%s\ngot=%s", frozen, loaded.Messages[0].Content)
	}

	// 同一 session 下一轮：不 fresh 重复注入，历史重放仍由上一轮消息携带。
	seedFallbackSummary(t, repo, model.ConversationSummary{
		ID: "sum-newer", UserID: "u1", ConversationID: "c1", SummaryText: "更新后的存量摘要",
		Status: "active", CreatedAt: now.Add(time.Hour),
	})
	req2 := &RunRequest{
		UserID: "u1", ConversationID: "c1", UserMessageContent: "继续问",
		ResourceNow: now, Window: WindowResult{Size: 2, IsNewSession: false, SkipHistory: false},
		RecentUserMessages: req.RecentUserMessages,
	}
	xml2 := derefXML(o.buildUserMessage(ctx, req2, nil).XMLContext)
	if strings.Contains(xml2, "<summaries") || strings.Contains(xml2, "<recent") {
		t.Fatalf("continuous turn must not fresh inject summary/recent:\n%s", xml2)
	}

	// 下一次断档首条重新 GetLatest（拿到更新后的存量摘要）。
	req3 := &RunRequest{
		UserID: "u1", ConversationID: "c1", UserMessageContent: "几天后再问",
		ResourceNow: now,
		Window:      WindowResult{Size: 1, IsNewSession: true, SkipHistory: true},
		RecentUserMessages: []model.Message{
			{ID: "u-next", Role: "user", Content: "下次断档前的对话", CreatedAt: now.Add(2 * time.Hour)},
		},
	}
	xml3 := derefXML(o.buildUserMessage(ctx, req3, nil).XMLContext)
	if !strings.Contains(xml3, "更新后的存量摘要") || !strings.Contains(xml3, "<recent ") {
		t.Fatalf("next gap should fresh GetLatest and inject both:\n%s", xml3)
	}
}
