package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

type agentRawStore struct {
	rows      map[string]*model.RawContent
	seq       int
	failStore bool
	storeCall int
}

func newAgentRawStore() *agentRawStore {
	return &agentRawStore{rows: make(map[string]*model.RawContent)}
}

func (s *agentRawStore) Store(_ context.Context, userID, mimeType, content, refType, refID string, untrusted bool) (string, error) {
	s.storeCall++
	if s.failStore {
		return "", errors.New("store down")
	}
	s.seq++
	id := fmt.Sprintf("raw-%d", s.seq)
	s.rows[id] = &model.RawContent{ID: id, UserID: userID, MimeType: mimeType, Content: content, RefType: refType, RefID: refID, Untrusted: untrusted}
	return id, nil
}

func (s *agentRawStore) Get(_ context.Context, rawID, userID string) (*model.RawContent, error) {
	row, ok := s.rows[rawID]
	if !ok || row.UserID != userID {
		return nil, gorm.ErrRecordNotFound
	}
	return row, nil
}

// 客户端工具结果也走同一个默认投影收口：超阈值存 raw 返回 raw_id；
// 分页信封豁免；错误结果不投影；写 raw 失败保守保持成功（不诱发重试）。
func TestExecuteClientTool_DefaultProjection(t *testing.T) {
	store := newAgentRawStore()
	reg := tool.NewRegistry()
	reg.SetProjector(tool.NewProjector(store, 100))
	o := &Orchestrator{clientBridge: NewClientToolBridge(), clientToolTimeout: 2 * time.Second, registry: reg}
	bigText := strings.Repeat("客户端结果", 80)
	bigResult := json.RawMessage(`{"text":"` + bigText + `"}`)

	run := func(fn string, clientRes ClientToolResult) *tool.Result {
		t.Helper()
		events := make(chan *llm.StreamEvent, 32)
		go func() {
			for evt := range events {
				if evt.Type != "client_tool_call" {
					continue
				}
				var p struct {
					CallID string `json:"call_id"`
				}
				if err := json.Unmarshal([]byte(evt.Content), &p); err != nil {
					t.Errorf("bad payload: %v", err)
					return
				}
				_ = o.clientBridge.OnResult(p.CallID, "u1", clientRes)
				return
			}
		}()
		r, unavailable := o.executeClientTool(context.Background(), events, "u1", "c1", "t1",
			tool.ToolCall{Tool: "fs", Function: fn}, "", "main")
		if unavailable {
			t.Fatalf("unexpected unavailable: %+v", r)
		}
		// 防止 goroutine 残留阻塞（events 缓冲足够，直接关闭即可）
		return r
	}

	t.Run("oversize stored as raw pointer", func(t *testing.T) {
		store.storeCall = 0
		r := run("read", ClientToolResult{Result: bigResult})
		if !r.Success || !r.Projected {
			t.Fatalf("expected projected success: %+v", r)
		}
		var ptr struct {
			RawID      string `json:"raw_id"`
			TotalChars int    `json:"total_chars"`
			Truncated  bool   `json:"truncated"`
			Hint       string `json:"hint"`
		}
		if err := json.Unmarshal(r.Data, &ptr); err != nil {
			t.Fatalf("pointer decode: %v (%s)", err, r.Data)
		}
		if ptr.RawID == "" || !ptr.Truncated || ptr.TotalChars == 0 || ptr.Hint == "" {
			t.Fatalf("pointer fields missing: %+v", ptr)
		}
		row := store.rows[ptr.RawID]
		if row == nil || row.Content != string(bigResult) || row.RefType != model.RawContentRefConversation || row.RefID != "c1" || row.UserID != "u1" {
			t.Fatalf("raw row wrong: %+v", row)
		}
	})

	t.Run("paged envelope exempt", func(t *testing.T) {
		store.storeCall = 0
		paged := json.RawMessage(`{"truncated":true,"page_token":"tok-1","content":"` + strings.Repeat("x", 500) + `"}`)
		r := run("navigate", ClientToolResult{Result: paged})
		if !r.Success || r.Projected || store.storeCall != 0 {
			t.Fatalf("paged envelope must pass through unprojected: %+v calls=%d", r, store.storeCall)
		}
		if string(r.Data) != string(paged) {
			t.Fatal("paged payload changed")
		}
		r2 := run("result_read_more", ClientToolResult{Result: bigResult})
		if r2.Projected || store.storeCall != 0 {
			t.Fatalf("result_read_more must be exempt: %+v", r2)
		}
	})

	t.Run("error result not projected", func(t *testing.T) {
		store.storeCall = 0
		r := run("read", ClientToolResult{Error: "boom"})
		if r.Success || r.Projected || store.storeCall != 0 {
			t.Fatalf("error result must not be projected/stored: %+v calls=%d", r, store.storeCall)
		}
	})

	t.Run("store failure keeps success (conservative side-effect semantics)", func(t *testing.T) {
		store.failStore = true
		defer func() { store.failStore = false }()
		r := run("read", ClientToolResult{Result: bigResult})
		if !r.Success || !r.Projected {
			t.Fatalf("client store failure must stay success: %+v", r)
		}
		if !strings.Contains(string(r.Data), `"raw_store_failed":true`) || !strings.Contains(string(r.Data), "请勿重复执行") {
			t.Fatalf("missing raw_store_failed note: %s", r.Data)
		}
	})
}

// event_assembler 的 event.get 被默认投影成 raw_id 后必须能继续调 raw_content.read。
func TestEventAssembler_AllowsRawContentRead(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.Event{}, &model.UserMemory{}, &model.Embedding{}); err != nil {
		t.Fatal(err)
	}
	reg := tool.NewRegistry()
	reg.Register(&fakeUnifiedSearchTool{})
	reg.Register(tool.NewRawContentTool(rawAccessReader{}))
	mock := &syncMockLLM{responses: []llm.Message{
		{ToolCalls: []llm.ToolCall{{ID: "c1", Function: llm.ToolCallFunction{Name: "raw_content__read", Arguments: `{"raw_id":"raw-1"}`}}}},
		{Content: `{}`},
	}}
	a := NewEventAssembler(&EventAssemblerConfig{
		FlashClient:   mock,
		Registry:      reg,
		EventRepo:     service.NewEventRepo(db),
		MemRepo:       service.NewUserMemoryRepo(db),
		EmbeddingRepo: service.NewEmbeddingRepo(db),
		Embedder:      &fakeEmbedder{},
		BatchSize:     10,
	})
	mem := model.UserMemory{ID: "m1", UserID: "u1", MemoryKey: "k", MemoryValue: "v", Source: model.MemorySourceInline}
	if _, err := a.assembleBatch(context.Background(), "u1", []model.UserMemory{mem}); err != nil {
		t.Fatalf("assembleBatch: %v", err)
	}
	if len(mock.reqs) < 2 {
		t.Fatalf("expected 2 LLM requests, got %d", len(mock.reqs))
	}
	found := false
	for _, d := range mock.reqs[0].Tools {
		if d.Name != "raw_content" {
			continue
		}
		for _, f := range d.Functions {
			if f.Name == "read" {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("event assembler tools should include raw_content.read: %+v", mock.reqs[0].Tools)
	}
	// 第二轮请求里应带上实际读取结果（白名单放行），而不是 guard 拒绝文案
	var sawToolContent bool
	for _, m := range mock.reqs[1].Messages {
		if m.Role == "tool" {
			sawToolContent = true
			if strings.Contains(m.Content, "无权调用") {
				t.Fatalf("raw_content.read was blocked by guard: %s", m.Content)
			}
			if !strings.Contains(m.Content, "hello") {
				t.Fatalf("expected raw content payload, got %s", m.Content)
			}
		}
	}
	if !sawToolContent {
		t.Fatalf("expected tool result message in second request: %+v", mock.reqs[1].Messages)
	}
}

// 冷启动 MiniReAct 也提供 raw_content.read（unified_search 结果被默认投影后能续读）。
func TestProfileWorker_ColdStartIncludesRawContent(t *testing.T) {
	legacyRepo, factRepo := setupProfileRepos(t)
	reg := registryWithUnifiedSearch()
	reg.Register(tool.NewRawContentTool(rawAccessReader{}))
	llmClient := &syncMockLLM{responses: []llm.Message{{Content: `{"籍贯":["河南焦作"]}`}}}
	w := &UserProfileWorker{flashClient: llmClient, registry: reg, profileRepo: legacyRepo, factRepo: factRepo}
	if err := w.runColdStartReAct(context.Background(), "user-1", "conv-1"); err != nil {
		t.Fatalf("runColdStartReAct: %v", err)
	}
	if len(llmClient.reqs) == 0 {
		t.Fatal("no request recorded")
	}
	found := false
	for _, d := range llmClient.reqs[0].Tools {
		if d.Name == "raw_content" {
			found = true
		}
	}
	if !found {
		t.Fatalf("cold start tools should include raw_content: %+v", llmClient.reqs[0].Tools)
	}
}
