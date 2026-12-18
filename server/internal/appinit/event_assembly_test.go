package appinit

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/app"
	"xhan-helper/internal/config"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

type wiringMockLLM struct {
	responses []llm.Message
	reqs      []*llm.ChatRequest
}

func (m *wiringMockLLM) ChatSync(_ context.Context, req *llm.ChatRequest) (llm.Message, error) {
	m.reqs = append(m.reqs, req)
	if len(m.responses) == 0 {
		return llm.Message{Content: "{}"}, nil
	}
	resp := m.responses[0]
	m.responses = m.responses[1:]
	return resp, nil
}
func (m *wiringMockLLM) Chat(context.Context, *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
	return nil, nil
}
func (m *wiringMockLLM) ChatWithRawJSON(context.Context, json.RawMessage) (llm.Message, error) {
	return llm.Message{}, nil
}
func (m *wiringMockLLM) BuildSystemPrompt(base string, _ []llm.ToolDefinition) string { return base }
func (m *wiringMockLLM) ModelName() string                                            { return "mock" }

type wiringSearchTool struct{}

func (wiringSearchTool) Name() string        { return "unified_search" }
func (wiringSearchTool) Description() string { return "search stub" }
func (wiringSearchTool) Functions() []tool.FuncSchema {
	return []tool.FuncSchema{{Name: "search", Description: "search", Parameters: map[string]interface{}{"type": "object"}}}
}
func (wiringSearchTool) ReadOnlyFuncs() map[string]bool { return map[string]bool{"search": true} }
func (wiringSearchTool) Catalog() (tool.CatalogEntry, bool) {
	return tool.CatalogEntry{ShortDesc: "search", Funcs: []string{"search"}}, true
}
func (wiringSearchTool) Execute(*tool.ExecuteContext, string, json.RawMessage) *tool.Result {
	b, _ := json.Marshal(map[string]any{"items": []string{strings.Repeat("结果", 6000)}})
	return &tool.Result{Success: true, Data: b}
}

// 生产接线 BuildEventAssembler 必须注入默认投影 + 注册 raw_content.read：
// event.get / unified_search 超阈值 → raw_id，拼装循环可续读。
func TestBuildEventAssembler_WiresProjectorAndRawContent(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.Event{}, &model.UserMemory{}, &model.Embedding{}, &model.RawContent{}); err != nil {
		t.Fatal(err)
	}
	repos := &app.Repos{
		Event:      service.NewEventRepo(db),
		Mem:        service.NewUserMemoryRepo(db),
		Embedding:  service.NewEmbeddingRepo(db),
		RawContent: service.NewRawContentRepo(db),
	}
	cfg := &config.Config{}
	cfg.ToolProjection.DefaultMaxChars = 100
	mock := &wiringMockLLM{responses: []llm.Message{
		{ToolCalls: []llm.ToolCall{{ID: "c1", Function: llm.ToolCallFunction{Name: "unified_search__search", Arguments: `{"query":"x"}`}}}},
		{Content: `{}`},
	}}
	eventTool := tool.NewEventTool(nil, nil, nil, nil, nil, 0)
	assembler := BuildEventAssembler(cfg, repos, &app.Infra{Embedder: &llm.Embedder{}}, &app.LLMClients{BgFlash: mock}, wiringSearchTool{}, eventTool)
	mem := model.UserMemory{ID: "m1", UserID: "u1", MemoryKey: "k", MemoryValue: "v", Source: model.MemorySourceInline}
	if _, err := assembler.Assemble(context.Background(), "u1", []model.UserMemory{mem}); err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	if len(mock.reqs) < 2 {
		t.Fatalf("expected at least 2 LLM requests, got %d", len(mock.reqs))
	}
	found := false
	for _, d := range mock.reqs[0].Tools {
		if d.Name == "raw_content" {
			for _, fn := range d.Functions {
				if fn.Name == "read" {
					found = true
				}
			}
		}
	}
	if !found {
		t.Fatalf("BuildEventAssembler request tools missing raw_content.read: %+v", mock.reqs[0].Tools)
	}
	var projected bool
	for _, m := range mock.reqs[1].Messages {
		if m.Role == "tool" && strings.Contains(m.Content, `"raw_id"`) && strings.Contains(m.Content, `"truncated":true`) {
			if strings.Contains(m.Content, strings.Repeat("结果", 6000)) {
				t.Fatal("projected result must not include full body")
			}
			projected = true
		}
	}
	if !projected {
		t.Fatalf("oversize unified_search result should be projected in production wiring: %+v", mock.reqs[1].Messages)
	}
	var rows int64
	if err := db.Model(&model.RawContent{}).Count(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("expected 1 raw_contents row, got %d", rows)
	}
}
