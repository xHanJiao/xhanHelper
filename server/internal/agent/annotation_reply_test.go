package agent

import (
	"context"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/idgen"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/llmcost"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

// 回归 P1：追问是 [user, assistant] 同批落库，GORM 的 autoCreateTime 对同一批只取一个 now，
// 两行 created_at 完全相同 → 排序只能靠 id 破平。回复 ID 必须是时间有序的雪花（不是 uuid），
// 否则顺序随机反转：线程把 AI 答复排在用户追问之前、折叠行 last_reply 取到用户自己。
func TestAnnotationReplier_FollowupOrderStable(t *testing.T) {
	idgen.Init(1)

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Document{}, &model.DocumentAnnotation{}, &model.DocumentAnnotationReply{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	ctx := context.Background()
	if err := db.Create(&model.Document{ID: "doc-1", UserID: "u1", Title: "T", Content: "正文"}).Error; err != nil {
		t.Fatalf("seed doc: %v", err)
	}
	if err := db.Create(&model.DocumentAnnotation{
		ID: "anno-1", UserID: "u1", DocumentID: "doc-1", Quote: "一段原文", Note: "为什么？",
	}).Error; err != nil {
		t.Fatalf("seed anno: %v", err)
	}

	replyRepo := service.NewDocumentAnnotationReplyRepo(db)
	client := &syncMockLLM{responses: []llm.Message{{Content: "因为如此。"}}}
	replier := NewAnnotationReplier(&AnnotationReplierConfig{
		AnnoRepo:  service.NewDocumentAnnotationRepo(db),
		DocRepo:   service.NewDocumentRepo(db),
		ReplyRepo: replyRepo,
		Client:    client,
		Registry:  noopRegistry(),
	})

	out, err := replier.Generate(ctx, "u1", "anno-1", "为什么？")
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if len(client.scenarios) != 1 {
		t.Fatalf("expected one LLM scenario, got %+v", client.scenarios)
	}
	sc := client.scenarios[0]
	if sc.Category != llmcost.CategoryMainChat || sc.SubCategory != llmcost.SubAnnotationReply || sc.UserID != "u1" {
		t.Fatalf("annotation scenario mismatch: %+v", sc)
	}
	if len(out.Added) != 2 || out.Added[0].Role != "user" || out.Added[1].Role != "assistant" {
		t.Fatalf("Added 应为 [user assistant]，得到 %+v", out.Added)
	}
	if out.Added[0].ID >= out.Added[1].ID {
		t.Fatalf("回复 ID 应时间有序（user < assistant），得到 %s / %s", out.Added[0].ID, out.Added[1].ID)
	}

	list, total, err := replyRepo.ListByAnnotationID(ctx, "anno-1", "u1", -1, 0)
	if err != nil || total != 2 {
		t.Fatalf("list: total=%d err=%v", total, err)
	}
	if list[0].Role != "user" || list[1].Role != "assistant" {
		t.Fatalf("读回顺序应为 [user assistant]，得到 [%s %s]", list[0].Role, list[1].Role)
	}

	latest, err := replyRepo.LatestByAnnotationIDs(ctx, []string{"anno-1"}, "u1")
	if err != nil {
		t.Fatalf("latest: %v", err)
	}
	if latest["anno-1"].Role != "assistant" {
		t.Fatalf("last_reply 应为 assistant（AI 回复），得到 %s", latest["anno-1"].Role)
	}
}

func annotationReadOnlyStubRegistry() *tool.Registry {
	reg := tool.NewRegistry()
	reg.Register(&ephemeralMockTool{
		name: "document", fns: []string{"query_documents", "list_tags", "get_document", "push_card", "create_document"},
		readOnly: map[string]bool{"query_documents": true, "list_tags": true, "get_document": true, "push_card": true},
	})
	reg.Register(&ephemeralMockTool{
		name: "html", fns: []string{"list", "get", "push_card", "create", "patch"},
		readOnly: map[string]bool{"list": true, "get": true, "push_card": true},
	})
	reg.Register(&ephemeralMockTool{
		name: "bookkeeping", fns: []string{"query_bills", "push_card", "create_bill"},
		readOnly: map[string]bool{"query_bills": true, "push_card": true},
	})
	reg.Register(&ephemeralMockTool{
		name: "record_memory", fns: []string{"record_memory", "push_card"},
		readOnly: map[string]bool{"push_card": true},
	})
	return reg
}

func annotationToolFuncNames(d llm.ToolDefinition) []string {
	out := make([]string, len(d.Functions))
	for i, f := range d.Functions {
		out[i] = f.Name
	}
	return out
}

func TestStripToolsPushCard_Pure(t *testing.T) {
	orig := []llm.ToolDefinition{
		{Name: "document", Functions: []llm.FuncDef{
			{Name: "query_documents", Description: "q"},
			{Name: "push_card", Description: "p"},
			{Name: "list_tags", Description: "l"},
		}},
		{Name: "record_memory", Functions: []llm.FuncDef{{Name: "push_card"}}},
		{Name: "html", Functions: []llm.FuncDef{{Name: "list"}, {Name: "push_card"}}},
	}
	// 记录入参快照，确认不被修改。
	origCopy := make([]llm.ToolDefinition, len(orig))
	for i := range orig {
		origCopy[i] = orig[i]
		origCopy[i].Functions = append([]llm.FuncDef(nil), orig[i].Functions...)
	}

	got := stripToolsPushCard(orig)
	if len(got) != 2 {
		t.Fatalf("expected 2 tools after dropping empty record_memory, got %d: %+v", len(got), got)
	}
	if got[0].Name != "document" || got[1].Name != "html" {
		t.Fatalf("tool order/names = %s,%s", got[0].Name, got[1].Name)
	}
	if fn := annotationToolFuncNames(got[0]); len(fn) != 2 || fn[0] != "query_documents" || fn[1] != "list_tags" {
		t.Errorf("document funcs = %v", fn)
	}
	if got[0].Functions[0].Description != "q" || got[0].Functions[1].Description != "l" {
		t.Errorf("descriptions/order changed: %+v", got[0].Functions)
	}
	if fn := annotationToolFuncNames(got[1]); len(fn) != 1 || fn[0] != "list" {
		t.Errorf("html funcs = %v", fn)
	}
	for i := range orig {
		if len(orig[i].Functions) != len(origCopy[i].Functions) {
			t.Errorf("input slice modified at %d", i)
		}
		for j := range orig[i].Functions {
			if orig[i].Functions[j].Name != origCopy[i].Functions[j].Name {
				t.Errorf("input func modified at %d/%d", i, j)
			}
		}
	}
	again := stripToolsPushCard(got)
	if len(again) != len(got) {
		t.Errorf("strip not idempotent: %d vs %d", len(again), len(got))
	}
	if empty := stripToolsPushCard(nil); len(empty) != 0 {
		t.Errorf("nil input should yield empty: %+v", empty)
	}
}

func TestStripToolsPushCard_WithRealReadOnlyDefinitions(t *testing.T) {
	reg := annotationReadOnlyStubRegistry()
	raw := reg.ReadOnlyToolDefinitions()
	rawPush := 0
	rawHasRecordMemory := false
	for _, d := range raw {
		if d.Name == "record_memory" {
			rawHasRecordMemory = true
		}
		for _, f := range d.Functions {
			if f.Name == "push_card" {
				rawPush++
			}
		}
	}
	if rawPush != 4 {
		t.Fatalf("raw ReadOnlyToolDefinitions should contain 4 push_card, got %d", rawPush)
	}
	if !rawHasRecordMemory {
		t.Fatal("raw ReadOnlyToolDefinitions should include record_memory (push_card readonly)")
	}

	filtered := stripToolsPushCard(raw)
	byName := map[string][]string{}
	for _, d := range filtered {
		if d.Name == "record_memory" {
			t.Errorf("record_memory should disappear after stripping push_card: %+v", d)
		}
		for _, f := range d.Functions {
			if f.Name == "push_card" {
				t.Errorf("push_card leaked in %s", d.Name)
			}
		}
		byName[d.Name] = annotationToolFuncNames(d)
	}
	if len(byName["document"]) != 3 || len(byName["html"]) != 2 || len(byName["bookkeeping"]) != 1 {
		t.Errorf("unexpected kept read-only funcs: %v", byName)
	}
	if _, ok := byName["record_memory"]; ok {
		t.Error("record_memory must be dropped entirely")
	}

	// 既有 tool_excludes 过滤语义不变。
	excluded := filterToolDefs(filtered, []string{"document"})
	for _, d := range excluded {
		if d.Name == "document" {
			t.Error("tool_excludes should still filter document")
		}
	}
	if len(excluded) != 2 {
		t.Errorf("expected bookkeeping+html after excluding document, got %d", len(excluded))
	}
}

func TestAnnotationReplier_RequestToolsExcludePushCard(t *testing.T) {
	idgen.Init(1)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Document{}, &model.DocumentAnnotation{}, &model.DocumentAnnotationReply{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	ctx := context.Background()
	if err := db.Create(&model.Document{ID: "doc-1", UserID: "u1", Title: "T", Content: "正文"}).Error; err != nil {
		t.Fatalf("seed doc: %v", err)
	}
	if err := db.Create(&model.DocumentAnnotation{
		ID: "anno-1", UserID: "u1", DocumentID: "doc-1", Quote: "一段原文", Note: "为什么？",
	}).Error; err != nil {
		t.Fatalf("seed anno: %v", err)
	}
	client := &syncMockLLM{responses: []llm.Message{{Content: "因为如此。"}}}
	replier := NewAnnotationReplier(&AnnotationReplierConfig{
		AnnoRepo:  service.NewDocumentAnnotationRepo(db),
		DocRepo:   service.NewDocumentRepo(db),
		ReplyRepo: service.NewDocumentAnnotationReplyRepo(db),
		Client:    client,
		Registry:  annotationReadOnlyStubRegistry(),
	})
	if _, err := replier.Generate(ctx, "u1", "anno-1", ""); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if len(client.reqs) == 0 {
		t.Fatal("expected at least one LLM request")
	}
	req := client.reqs[0]
	if len(req.Tools) != 3 {
		t.Fatalf("expected 3 read-only tools in annotation request, got %d: %+v", len(req.Tools), req.Tools)
	}
	for _, d := range req.Tools {
		if d.Name == "record_memory" {
			t.Errorf("record_memory must not be sent to annotation reply: %+v", d)
		}
		for _, f := range d.Functions {
			if f.Name == "push_card" {
				t.Errorf("push_card must not be sent to annotation reply: %s", d.Name)
			}
		}
	}
}
