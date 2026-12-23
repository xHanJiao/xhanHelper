package appinit

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"xhan-helper/internal/agent"
	"xhan-helper/internal/app"
	"xhan-helper/internal/config"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/tool"
)

type stubLLM struct{}

func (stubLLM) Chat(ctx context.Context, req *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
	ch := make(chan *llm.StreamEvent)
	close(ch)
	return ch, nil
}
func (stubLLM) ChatSync(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
	return llm.Message{}, nil
}
func (stubLLM) ChatWithRawJSON(ctx context.Context, body json.RawMessage) (llm.Message, error) {
	return llm.Message{}, nil
}
func (stubLLM) BuildSystemPrompt(base string, tools []llm.ToolDefinition) string { return base }
func (stubLLM) ModelName() string                                                { return "stub" }

func TestInitTools_RegistersWorkerRoleWithInjectedLimits(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(app.AllModels()...); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	cfg.ToolProjection.DefaultMaxChars = 10000
	cfg.Storage.ImageDir = t.TempDir()
	cfg.SubAgent.MaxIterationsLimit = 12
	cfg.SubAgent.TimeoutSecondsLimit = 100
	repos := app.InitRepos(cfg, db)
	clients := &app.LLMClients{Flash: stubLLM{}, Strong: stubLLM{}, BgFlash: stubLLM{}, BgStrong: stubLLM{}}
	// InitInfra 创建图床与嵌入器（不触网）
	infra := app.InitInfra(cfg, db, func(apiKey, baseURL, model string) *llm.Embedder {
		return llm.NewEmbedder("test-key", "http://127.0.0.1:1", "test-model")
	}, agent.NewVectorSearchAdapter(agent.NewVectorStore()))
	bundle := InitTools(cfg, repos, infra, clients)
	if bundle == nil || bundle.Registry == nil {
		t.Fatal("InitTools returned nil")
	}
	reg := bundle.Registry
	if !reg.Has("worker_role") {
		t.Fatal("InitTools 应注册 worker_role")
	}
	wrt := reg.Get("worker_role")
	if wrt == nil {
		t.Fatal("worker_role 为空")
	}
	if _, ok := wrt.(tool.CatalogProvider); !ok {
		t.Fatal("worker_role 应实现 CatalogProvider")
	}
	// cfg.SubAgent 限额注入到 worker_role：13 超限、12 通过（在 create_role 校验层）
	ec := &tool.ExecuteContext{Ctx: context.Background(), UserID: "u1", ConvID: "c1"}
	args13 := json.RawMessage(`{"name":"r1","description":"d","playbook":"p","groups":["content"],"max_iterations":13}`)
	res := reg.ExecuteByName(ec, "worker_role", "create_role", args13)
	if res.Success || !strings.Contains(res.Error, "2..12") {
		t.Fatalf("应按注入上限 12 校验: %+v", res)
	}
	args12 := json.RawMessage(`{"name":"r1","description":"d","playbook":"p","groups":["content"],"max_iterations":12,"timeout_seconds":100}`)
	if res := reg.ExecuteByName(ec, "worker_role", "create_role", args12); !res.Success {
		t.Fatalf("等于注入上限应成功: %+v", res)
	}
}
