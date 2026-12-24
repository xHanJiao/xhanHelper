package tool

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/agent/retrieval"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// forkRewindSearchVS 最小向量存储：query 无关，按过滤条件返回全部条目（分数固定）。
type forkRewindSearchVS struct {
	entries map[string]retrieval.Entry
}

func newForkRewindSearchVS() *forkRewindSearchVS {
	return &forkRewindSearchVS{entries: map[string]retrieval.Entry{}}
}

func (v *forkRewindSearchVS) Upsert(id string, vec []float64, metadata map[string]string) {
	v.entries[id] = retrieval.Entry{ID: id, Vec: append([]float64(nil), vec...), Metadata: metadata}
}

func (v *forkRewindSearchVS) Search(_ []float64, topK int, filter func(retrieval.Entry) bool) []retrieval.SearchResult {
	ids := make([]string, 0, len(v.entries))
	for id := range v.entries {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]retrieval.SearchResult, 0, len(ids))
	for _, id := range ids {
		e := v.entries[id]
		if filter != nil && !filter(e) {
			continue
		}
		out = append(out, retrieval.SearchResult{ID: e.ID, Score: 0.9, Metadata: e.Metadata})
	}
	if topK > 0 && len(out) > topK {
		out = out[:topK]
	}
	return out
}

func (v *forkRewindSearchVS) Size() int { return len(v.entries) }

func rawArgs(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestForkRewindSearch_UnifiedAndMessageSearch(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(t.TempDir()+"/fr_search.db"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Conversation{}, &model.Message{}, &model.Embedding{},
		&model.ConversationCompaction{}, &model.ConversationPlan{}, &model.PostProcessState{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	ctx := context.Background()
	rt := service.NewConversationRuntime()
	convRepo := service.NewConversationRepo(db, rt)
	msgRepo := service.NewMessageRepo(db, rt)
	embRepo := service.NewEmbeddingRepo(db)
	if err := convRepo.Create(ctx, &model.Conversation{ID: "src", UserID: "u1", Title: "源", Extra: "{}"}); err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	msgs := []model.Message{
		{ID: "src-u1", ConversationID: "src", UserID: "u1", Role: "user", Content: "FORKKEY 苹果 唯一问题", Status: model.MsgStatusNormal, CreatedAt: base},
		{ID: "src-a1", ConversationID: "src", UserID: "u1", Role: "assistant", Content: "回答一", Status: model.MsgStatusNormal, CreatedAt: base.Add(time.Second)},
		{ID: "src-u2", ConversationID: "src", UserID: "u1", Role: "user", Content: "SECONDKEY 香蕉 第二问", Status: model.MsgStatusNormal, CreatedAt: base.Add(2 * time.Second)},
		{ID: "src-a2", ConversationID: "src", UserID: "u1", Role: "assistant", Content: "回答二", Status: model.MsgStatusNormal, CreatedAt: base.Add(3 * time.Second)},
	}
	if err := db.Create(&msgs).Error; err != nil {
		t.Fatal(err)
	}
	vec := "[0.1,0.2]"
	// 仅 user 消息有 embedding；assistant 缺失也允许 fork（不报错）且搜索可用。
	embs := []model.Embedding{
		{ID: "src-u1", EntityType: model.EntityTypeMessage, EntityID: "src-u1", UserID: "u1", Model: "emb", Embedding: &vec, CreatedAt: base},
		{ID: "src-u2", EntityType: model.EntityTypeMessage, EntityID: "src-u2", UserID: "u1", Model: "emb", Embedding: &vec, CreatedAt: base.Add(2 * time.Second)},
	}
	if err := db.Create(&embs).Error; err != nil {
		t.Fatal(err)
	}

	child, err := convRepo.ForkConversation(ctx, service.ForkInput{UserID: "u1", ConversationID: "src", MessageID: "src-u2"})
	if err != nil {
		t.Fatalf("fork: %v", err)
	}
	var childMsgs []model.Message
	if err := db.Where("conversation_id = ?", child.ID).Order("created_at ASC, id ASC").Find(&childMsgs).Error; err != nil {
		t.Fatal(err)
	}
	if len(childMsgs) != 3 {
		t.Fatalf("child messages = %d, want 3", len(childMsgs))
	}
	childU1, childU2 := "", ""
	for _, m := range childMsgs {
		if m.Role != "user" {
			continue
		}
		if strings.Contains(m.Content, "FORKKEY") {
			childU1 = m.ID
		} else if strings.Contains(m.Content, "SECONDKEY") {
			childU2 = m.ID
		}
	}
	if childU1 == "" || childU2 == "" {
		t.Fatalf("child user ids missing: %+v", childMsgs)
	}

	vs := newForkRewindSearchVS()
	history := retrieval.NewHistorySource(vs, msgRepo, embRepo, retrieval.NewTimeDecay(0), 0)
	history.Warmup(ctx, nil)
	unified := NewUnifiedSearchTool(map[string]retrieval.ContextSource{"history": history}, &mockEmbedder{}, msgRepo, nil, nil, nil, nil)
	messageSearch := NewMessageSearchTool(msgRepo, convRepo, &mockEmbedder{}, &mockMsgVS{})
	ec := &ExecuteContext{Ctx: ctx, UserID: "u1"}

	type historyEnvelope struct {
		History struct {
			Data []historyItem `json:"data"`
		} `json:"history"`
	}
	unifiedKeyword := func(keyword string) []historyItem {
		t.Helper()
		res := unified.Execute(ec, "keyword_search", rawArgs(t, map[string]any{
			"keywords": keyword, "types": []string{"history"}, "top_k": 10,
		}))
		if !res.Success {
			t.Fatalf("keyword_search %q failed: %s", keyword, res.Error)
		}
		var env historyEnvelope
		if err := json.Unmarshal(res.Data, &env); err != nil {
			t.Fatalf("decode keyword result: %v (%s)", err, res.Data)
		}
		return env.History.Data
	}
	unifiedSemantic := func(query string) []historyItem {
		t.Helper()
		res := unified.Execute(ec, "semantic_search", rawArgs(t, map[string]any{
			"query": query, "types": []string{"history"}, "top_k": 10,
		}))
		if !res.Success {
			t.Fatalf("semantic_search %q failed: %s", query, res.Error)
		}
		var env historyEnvelope
		if err := json.Unmarshal(res.Data, &env); err != nil {
			t.Fatalf("decode semantic result: %v (%s)", err, res.Data)
		}
		return env.History.Data
	}
	messageSearchByTime := func(convID string) []ToolMessageOutput {
		t.Helper()
		body := map[string]any{"last_n_days": 2, "role": "user", "limit": 20, "order": "asc"}
		if convID != "" {
			body["conversation_id"] = convID
		}
		res := messageSearch.Execute(ec, "search_by_time", rawArgs(t, body))
		if !res.Success {
			t.Fatalf("search_by_time failed: %s", res.Error)
		}
		var out struct {
			Total    int                 `json:"total"`
			Messages []ToolMessageOutput `json:"messages"`
		}
		if err := json.Unmarshal(res.Data, &out); err != nil {
			t.Fatalf("decode message_search result: %v (%s)", err, res.Data)
		}
		return out.Messages
	}
	conversations := func(items []historyItem) map[string]int {
		m := map[string]int{}
		for _, it := range items {
			m[it.ConversationID]++
		}
		return m
	}
	msgConversations := func(items []ToolMessageOutput) map[string]int {
		m := map[string]int{}
		for _, it := range items {
			m[it.ConversationID]++
		}
		return m
	}

	// fork 后：keyword/semantic 都能在源与子会话各命中（unified_search history 没有 conversation_id 过滤）。
	kw := unifiedKeyword("FORKKEY")
	if len(kw) != 2 || conversations(kw)["src"] != 1 || conversations(kw)[child.ID] != 1 {
		t.Fatalf("keyword fork hits = %+v, want one each in src/child", kw)
	}
	sem := unifiedSemantic("苹果")
	semIDs := map[string]bool{}
	for _, it := range sem {
		semIDs[it.ID] = true
	}
	if len(sem) != 4 || !semIDs["src-u1"] || !semIDs["src-u2"] || !semIDs[childU1] || !semIDs[childU2] {
		t.Fatalf("semantic fork hits = %+v, want src and child copied IDs", sem)
	}
	noConv := messageSearchByTime("")
	if len(noConv) != 4 || msgConversations(noConv)["src"] != 2 || msgConversations(noConv)[child.ID] != 2 {
		t.Fatalf("message_search without conversation_id = %+v, want both conversations", noConv)
	}
	onlyChild := messageSearchByTime(child.ID)
	if len(onlyChild) != 2 || msgConversations(onlyChild)[child.ID] != 2 {
		t.Fatalf("message_search with conversation_id = %+v, want only child", onlyChild)
	}

	// 子会话 rewind 到 childU1：childU2 隐藏，搜索不再返回；源不受影响。
	if err := convRepo.RewindConversation(ctx, service.RewindInput{UserID: "u1", ConversationID: child.ID, MessageID: childU1}); err != nil {
		t.Fatalf("rewind child: %v", err)
	}
	kwAfter := unifiedKeyword("SECONDKEY")
	if len(kwAfter) != 1 || kwAfter[0].ConversationID != "src" {
		t.Fatalf("keyword after child rewind = %+v, want source only", kwAfter)
	}
	semAfter := unifiedSemantic("苹果")
	semAfterIDs := map[string]bool{}
	for _, it := range semAfter {
		semAfterIDs[it.ID] = true
	}
	if len(semAfter) != 3 || !semAfterIDs["src-u1"] || !semAfterIDs["src-u2"] || !semAfterIDs[childU1] || semAfterIDs[childU2] {
		t.Fatalf("semantic after child rewind = %+v, want src + childU1 only", semAfter)
	}
	for _, it := range semAfter {
		if it.ID == childU2 {
			t.Fatalf("hidden child message returned by semantic search: %+v", it)
		}
	}
	noConvAfter := messageSearchByTime("")
	if len(noConvAfter) != 3 {
		t.Fatalf("message_search after rewind = %+v, want 3 visible", noConvAfter)
	}
	onlyChildAfter := messageSearchByTime(child.ID)
	if len(onlyChildAfter) != 1 || onlyChildAfter[0].ID != childU1 {
		t.Fatalf("message_search child after rewind = %+v, want only childU1=%s", onlyChildAfter, childU1)
	}
}
