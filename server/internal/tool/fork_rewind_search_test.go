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
	// user2 边界严格早于目标：子会话只复制 src-u1 + src-a1（不含目标 src-u2 / 其后 src-a2）。
	if len(childMsgs) != 2 || childMsgs[0].Role != "user" || childMsgs[1].Role != "assistant" {
		t.Fatalf("child messages = %d, want 2 (u1+a1): %+v", len(childMsgs), childMsgs)
	}
	childU1 := ""
	for _, m := range childMsgs {
		if m.Role != "user" {
			continue
		}
		if strings.Contains(m.Content, "FORKKEY") {
			childU1 = m.ID
		} else if strings.Contains(m.Content, "SECONDKEY") {
			t.Fatalf("target user2 must not be copied: %+v", m)
		}
	}
	if childU1 == "" {
		t.Fatalf("child copied user1 id missing: %+v", childMsgs)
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

	// fork 后：keyword FORKKEY 源 + 子各 1（子命中复制副本 childU1）；SECONDKEY 只命中源 1（子不含目标）。
	kw := unifiedKeyword("FORKKEY")
	if len(kw) != 2 || conversations(kw)["src"] != 1 || conversations(kw)[child.ID] != 1 {
		t.Fatalf("keyword fork hits = %+v, want one each in src/child", kw)
	}
	kwTarget := unifiedKeyword("SECONDKEY")
	if len(kwTarget) != 1 || kwTarget[0].ConversationID != "src" || kwTarget[0].ID != "src-u2" {
		t.Fatalf("keyword target hits = %+v, want source src-u2 only", kwTarget)
	}
	// semantic：源 2（src-u1/src-u2）+ 子副本 1（childU1）= 3；不含目标副本。
	sem := unifiedSemantic("苹果")
	semIDs := map[string]bool{}
	for _, it := range sem {
		semIDs[it.ID] = true
	}
	if len(sem) != 3 || !semIDs["src-u1"] || !semIDs["src-u2"] || !semIDs[childU1] {
		t.Fatalf("semantic fork hits = %+v, want src 2 + childU1", sem)
	}
	for _, it := range sem {
		if it.ConversationID == child.ID && it.ID != childU1 {
			t.Fatalf("child semantic hit should only be childU1: %+v", it)
		}
	}
	noConv := messageSearchByTime("")
	if len(noConv) != 3 || msgConversations(noConv)["src"] != 2 || msgConversations(noConv)[child.ID] != 1 {
		t.Fatalf("message_search without conversation_id = %+v, want src 2 + child 1", noConv)
	}
	onlyChild := messageSearchByTime(child.ID)
	if len(onlyChild) != 1 || onlyChild[0].ID != childU1 || msgConversations(onlyChild)[child.ID] != 1 {
		t.Fatalf("message_search with conversation_id = %+v, want only childU1=%s", onlyChild, childU1)
	}

	// 子会话 rewind 到 childU1（user 目标 exclusive）：目标本身与复制来的 assistant 都隐藏，子会话无可见消息；
	// 搜索不再返回隐藏消息；源不受影响。
	if err := convRepo.RewindConversation(ctx, service.RewindInput{UserID: "u1", ConversationID: child.ID, MessageID: childU1}); err != nil {
		t.Fatalf("rewind child: %v", err)
	}
	childAfter, err := msgRepo.ListByConversation(ctx, child.ID, 10)
	if err != nil || len(childAfter) != 0 {
		t.Fatalf("child visible after rewind = %+v err=%v, want none (user target exclusive)", childAfter, err)
	}
	kwAfter := unifiedKeyword("FORKKEY")
	if len(kwAfter) != 1 || kwAfter[0].ConversationID != "src" || kwAfter[0].ID != "src-u1" {
		t.Fatalf("keyword FORKKEY after child rewind = %+v, want source src-u1 only", kwAfter)
	}
	kwTargetAfter := unifiedKeyword("SECONDKEY")
	if len(kwTargetAfter) != 1 || kwTargetAfter[0].ConversationID != "src" {
		t.Fatalf("keyword SECONDKEY after child rewind = %+v, want source only", kwTargetAfter)
	}
	semAfter := unifiedSemantic("苹果")
	semAfterIDs := map[string]bool{}
	for _, it := range semAfter {
		semAfterIDs[it.ID] = true
	}
	if len(semAfter) != 2 || !semAfterIDs["src-u1"] || !semAfterIDs["src-u2"] {
		t.Fatalf("semantic after child rewind = %+v, want source src-u1+src-u2 only", semAfter)
	}
	noConvAfter := messageSearchByTime("")
	if len(noConvAfter) != 2 || msgConversations(noConvAfter)["src"] != 2 || msgConversations(noConvAfter)[child.ID] != 0 {
		t.Fatalf("message_search after rewind = %+v, want source 2 only", noConvAfter)
	}
	onlyChildAfter := messageSearchByTime(child.ID)
	if len(onlyChildAfter) != 0 {
		t.Fatalf("message_search child after rewind = %+v, want none", onlyChildAfter)
	}
}
