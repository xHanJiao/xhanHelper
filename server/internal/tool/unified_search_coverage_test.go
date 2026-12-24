package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/agent/retrieval"
	"xhan-helper/internal/app"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// errEmbedder 固定失败的 Embedder，用于触发语义搜索的 embed 错误分支。
type errEmbedder struct{}

func (errEmbedder) Embed(context.Context, string) ([]float64, error) {
	return nil, errors.New("forced embed failure")
}
func (errEmbedder) ModelName() string { return "err-embedder" }

var _ app.Embedder = errEmbedder{}

// recordingEmbedder 记录每次 Embed 的输入，用来钉住「空拆分回退原查询」。
type recordingEmbedder struct{ calls []string }

func (r *recordingEmbedder) Embed(_ context.Context, text string) ([]float64, error) {
	r.calls = append(r.calls, text)
	return []float64{1, 0, 0}, nil
}
func (r *recordingEmbedder) ModelName() string { return "recording-embedder" }

var _ app.Embedder = (*recordingEmbedder)(nil)

// errContextSource 固定失败的检索源，用于触发 fetchAll 的降级分支。
type errContextSource struct{}

func (errContextSource) Name() string { return "memory" }
func (errContextSource) Fetch(context.Context, retrieval.SearchOptions) ([]retrieval.ContextPacket, []retrieval.NearMissItem, error) {
	return nil, nil, errors.New("forced fetch failure")
}
func (errContextSource) Warmup(context.Context, *llm.Embedder) {}

// closedUnifiedDB 返回已关闭的库，用于构造仓储错误。
func closedUnifiedDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("underlying: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	return db
}

func captureUnifiedLog(t *testing.T) *strings.Builder {
	t.Helper()
	var buf strings.Builder
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })
	return &buf
}

func unifiedTestCtx() *ExecuteContext {
	return &ExecuteContext{Ctx: context.Background(), UserID: "u1"}
}

func TestUnifiedSearchCoverage_SemanticEdges(t *testing.T) {
	ec := unifiedTestCtx()
	tool := NewUnifiedSearchTool(nil, &mockEmbedder{}, nil, nil, nil, nil, nil)

	res := tool.Execute(ec, "semantic_search", json.RawMessage(`{bad`))
	if res.Success || !strings.Contains(res.Error, "invalid args") {
		t.Fatalf("坏参数应报错, got %+v", res)
	}

	// query 全是分隔符 → splitSubQueries 为空，必须用原查询调一次 embedding。
	spy := &recordingEmbedder{}
	spyTool := NewUnifiedSearchTool(nil, spy, nil, nil, nil, nil, nil)
	res = spyTool.Execute(ec, "semantic_search", mustMarshal(t, map[string]any{"query": "，、"}))
	if !res.Success {
		t.Fatalf("空拆分应回退原查询, got %+v", res)
	}
	if len(spy.calls) != 1 || spy.calls[0] != "，、" {
		t.Fatalf("应回退用原查询 embed 一次, got %v", spy.calls)
	}

	if got := splitSubQueries("a b c d e f"); len(got) != 5 {
		t.Fatalf("子查询最多 5 个, got %v", got)
	}

	errTool := NewUnifiedSearchTool(nil, errEmbedder{}, nil, nil, nil, nil, nil)
	logs := captureUnifiedLog(t)
	res = errTool.Execute(ec, "semantic_search", mustMarshal(t, map[string]any{"query": "hello"}))
	if res.Success || !strings.Contains(res.Error, "embed query failed") {
		t.Fatalf("单查询 embedding 失败应报错, got %+v", res)
	}
	if !strings.Contains(logs.String(), "embed error") {
		t.Fatalf("失败应留痕, got:\n%s", logs.String())
	}

	logs.Reset()
	res = errTool.Execute(ec, "semantic_search", mustMarshal(t, map[string]any{"query": "hello world"}))
	if !res.Success {
		t.Fatalf("多子查询单个 embedding 失败应降级, got %+v", res)
	}
	if !strings.Contains(logs.String(), "embed sub-query") {
		t.Fatalf("子查询失败应留痕, got:\n%s", logs.String())
	}
}

func TestUnifiedSearchCoverage_KeywordEdges(t *testing.T) {
	ec := unifiedTestCtx()
	tool, repos, _ := setupUnifiedSearchDB(t)

	res := tool.Execute(ec, "keyword_search", json.RawMessage(`{bad`))
	if res.Success || !strings.Contains(res.Error, "invalid args") {
		t.Fatalf("坏参数应报错, got %+v", res)
	}

	// top_k 上限 10：12 条命中时只回 10 条。
	for i := 0; i < 12; i++ {
		if err := repos.mem.Create(context.Background(), &model.UserMemory{
			ID: fmt.Sprintf("clamp-%02d", i), UserID: "u1", MemoryValue: "钳制关键词",
			ContentHash: fmt.Sprintf("hc%d", i), MemoryKey: fmt.Sprintf("kc%d", i), ConfirmCount: 1,
		}); err != nil {
			t.Fatalf("seed memory: %v", err)
		}
	}
	res = tool.Execute(ec, "keyword_search", mustMarshal(t, map[string]any{
		"keywords": "钳制关键词", "types": []string{"memory"}, "top_k": 99,
	}))
	if !res.Success {
		t.Fatalf("top_k 超限应成功, got %+v", res)
	}
	var out struct {
		Memories *struct {
			Data []memoryItem `json:"data"`
		} `json:"memories"`
	}
	if err := json.Unmarshal(res.Data, &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Memories == nil || len(out.Memories.Data) != 10 {
		t.Fatalf("top_k 99 应截断到 10, got %+v", out.Memories)
	}

	closedEvent := NewUnifiedSearchTool(nil, nil, repos.msg, repos.mem, repos.note, repos.summary,
		service.NewEventRepo(closedUnifiedDB(t)))
	logs := captureUnifiedLog(t)
	res = closedEvent.Execute(ec, "keyword_search", mustMarshal(t, map[string]any{
		"keywords": "x", "types": []string{"event"},
	}))
	if !res.Success {
		t.Fatalf("事件检索失败应降级, got %+v", res)
	}
	if !strings.Contains(logs.String(), "event keyword") {
		t.Fatalf("事件降级应留痕, got:\n%s", logs.String())
	}

	closedMsg := NewUnifiedSearchTool(nil, nil, service.NewMessageRepo(closedUnifiedDB(t), service.NewConversationRuntime()),
		repos.mem, repos.note, repos.summary, repos.event)
	logs.Reset()
	res = closedMsg.Execute(ec, "keyword_search", mustMarshal(t, map[string]any{
		"keywords": "x", "types": []string{"history"},
	}))
	if !res.Success {
		t.Fatalf("历史检索失败应降级, got %+v", res)
	}
	if !strings.Contains(string(res.Data), "历史关键词检索失败") {
		t.Fatalf("历史检索失败应有明确提示, got %s", res.Data)
	}
	if !strings.Contains(logs.String(), "history keyword") {
		t.Fatalf("历史降级应留痕, got:\n%s", logs.String())
	}
}

func TestUnifiedSearchCoverage_SourceErrors(t *testing.T) {
	ec := unifiedTestCtx()
	_, repos, _ := setupUnifiedSearchDB(t)

	cases := []struct {
		name    string
		typ     string
		wantLog string
		tool    *UnifiedSearchTool
	}{
		{"memory", "memory", "memory keyword", NewUnifiedSearchTool(nil, nil, repos.msg,
			service.NewUserMemoryRepo(closedUnifiedDB(t)), repos.note, repos.summary, repos.event)},
		{"note", "note", "note keyword", NewUnifiedSearchTool(nil, nil, repos.msg, repos.mem,
			service.NewNoteRepo(closedUnifiedDB(t)), repos.summary, repos.event)},
		{"summary", "summary", "summary keyword", NewUnifiedSearchTool(nil, nil, repos.msg, repos.mem,
			repos.note, service.NewConversationSummaryRepo(closedUnifiedDB(t)), repos.event)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureUnifiedLog(t)
			res := tc.tool.Execute(ec, "keyword_search", mustMarshal(t, map[string]any{
				"keywords": "x", "types": []string{tc.typ},
			}))
			if !res.Success {
				t.Fatalf("单域检索失败应降级, got %+v", res)
			}
			if !strings.Contains(logs.String(), tc.wantLog) {
				t.Fatalf("降级应留痕, got:\n%s", logs.String())
			}
		})
	}
}

func TestUnifiedSearchCoverage_SummaryParentID(t *testing.T) {
	tool, repos, _ := setupUnifiedSearchDB(t)
	parent := "parent-sum"
	if err := repos.summary.Create(context.Background(), &model.ConversationSummary{
		ID: "sum-parent", UserID: "u1", SummaryText: "父子摘要内容", ParentSummaryID: &parent, Status: "active",
	}); err != nil {
		t.Fatalf("seed summary: %v", err)
	}
	res := tool.Execute(unifiedTestCtx(), "keyword_search", mustMarshal(t, map[string]any{
		"keywords": "父子摘要内容", "types": []string{"summary"},
	}))
	if !res.Success || !strings.Contains(string(res.Data), `"parent_summary_id":"parent-sum"`) {
		t.Fatalf("摘要应带 parent_summary_id, got %s", res.Data)
	}
}

func TestUnifiedSearchCoverage_HistoryFallbackError(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Message{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("underlying: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	queries := 0
	// 第一次窗口（90 天）成功但无命中，第二次（365 天）失败，覆盖「放宽也失败」分支。
	db.Callback().Query().Before("gorm:query").Register("cov:fail_history_fallback", func(tx *gorm.DB) {
		if tx.Statement.Table == "messages" {
			queries++
			if queries == 2 {
				tx.AddError(errors.New("forced history fallback failure"))
			}
		}
	})
	tool := NewUnifiedSearchTool(nil, nil, service.NewMessageRepo(db, service.NewConversationRuntime()), nil, nil, nil, nil)
	logs := captureUnifiedLog(t)
	pkts, days, err := tool.searchHistoryByKeyword(unifiedTestCtx(), []string{"x"}, 5)
	if err == nil || len(pkts) != 0 {
		t.Fatalf("放宽窗口失败应返回错误, got pkts=%v err=%v", pkts, err)
	}
	if days != keywordHistoryFallbackDays {
		t.Fatalf("应报告放宽后的窗口, got %d", days)
	}
	if !strings.Contains(logs.String(), "history keyword fallback") {
		t.Fatalf("失败应留痕, got:\n%s", logs.String())
	}
}

func TestUnifiedSearchCoverage_ResultConverters(t *testing.T) {
	tool := NewUnifiedSearchTool(nil, nil, nil, nil, nil, nil, nil)

	res := tool.buildSearchResult(map[string][]retrieval.ContextPacket{"memory": {}}, true)
	if res.Memories != nil {
		t.Fatalf("空结果不应输出域, got %+v", res.Memories)
	}

	if items := tool.convertEventPackets([]retrieval.ContextPacket{
		{ID: "x", Meta: retrieval.EntityMeta{Content: "不是事件"}},
	}, true); len(items) != 0 {
		t.Fatalf("非 EventMeta 应跳过, got %+v", items)
	}
	items := tool.convertEventPackets([]retrieval.ContextPacket{
		{ID: "e1", Score: 0.5, Meta: retrieval.EventMeta{EventID: "e1", Title: "t", UpdatedAt: time.Now()}},
	}, true)
	if len(items) != 1 || items[0].LastMemoryAt == "" || items[0].Score != 0.5 {
		t.Fatalf("事件时间/分数应带出, got %+v", items)
	}

	hist := tool.convertHistoryPackets([]retrieval.ContextPacket{
		{ID: "h1", Score: 0.12345, Meta: retrieval.MessageMeta{Content: "c", ConversationID: "conv"}},
	}, true)
	if len(hist) != 1 || hist[0].Score != 0.1235 || hist[0].ConversationID != "conv" {
		t.Fatalf("历史分数应四舍五入并带会话 ID, got %+v", hist)
	}
}

func TestUnifiedSearchCoverage_FetchErrorDegrades(t *testing.T) {
	tool := NewUnifiedSearchTool(map[string]retrieval.ContextSource{"memory": errContextSource{}},
		nil, nil, nil, nil, nil, nil)
	logs := captureUnifiedLog(t)
	packets := tool.fetchAll(context.Background(), []string{"memory"}, retrieval.SearchOptions{})
	if len(packets) != 0 {
		t.Fatalf("检索源失败应降级为空, got %+v", packets)
	}
	if !strings.Contains(logs.String(), "semantic") {
		t.Fatalf("降级应留痕, got:\n%s", logs.String())
	}
}
