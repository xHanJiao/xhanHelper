package appinit

import (
	"context"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"xhan-helper/internal/agent"
	"xhan-helper/internal/app"
	"xhan-helper/internal/config"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
)

func TestVectorIndexer_UpsertMessage(t *testing.T) {
	vs := agent.NewVectorStore()
	idx := &vectorIndexer{vs: vs}
	if err := idx.UpsertMessage("m1", "u1", "c1", []float64{1, 0}); err != nil {
		t.Fatalf("UpsertMessage: %v", err)
	}
	matches := vs.Search([]float64{1, 0}, 5, nil)
	if len(matches) != 1 || matches[0].ID != "msg:m1" || matches[0].Metadata["conv_id"] != "c1" ||
		matches[0].Metadata["user_id"] != "u1" || matches[0].Metadata["type"] != model.VectorTypeMessage {
		t.Fatalf("indexed message vector wrong: %+v", matches)
	}
	if err := (&vectorIndexer{}).UpsertMessage("m2", "u1", "c2", []float64{1, 0}); err == nil {
		t.Fatal("nil vector store should return error")
	}
}

// TestInitRouter_WiresForkRewindRoutes 确认启动装配真的注册了 fork/rewind 路由且依赖齐全。
func TestInitRouter_WiresForkRewindRoutes(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("db handle: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(app.AllModels()...); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	cfg := &config.Config{}
	cfg.Storage.ImageDir = t.TempDir()
	cfg.ToolProjection.DefaultMaxChars = 10000
	cfg.SubAgent.MaxIterationsLimit = 12
	cfg.SubAgent.TimeoutSecondsLimit = 100
	repos := app.InitRepos(cfg, db)
	clients := &app.LLMClients{Flash: stubLLM{}, Strong: stubLLM{}, BgFlash: stubLLM{}, BgStrong: stubLLM{}}
	vs := agent.NewVectorStore()
	infra := app.InitInfra(cfg, db, func(apiKey, baseURL, model string) *llm.Embedder {
		return llm.NewEmbedder("test-key", "http://127.0.0.1:1", "test-model")
	}, agent.NewVectorSearchAdapter(vs))
	tools := InitTools(cfg, repos, infra, clients)
	destroyer := agent.NewEphemeralDestroyer(
		repos.Conversation, repos.Mem, repos.PersonFact, noopPersonSummaryRecalc{}, tools.EntityPurger, vs, repos.DelayedTask)
	cron := agent.NewCronRunner(&agent.CronRunnerConfig{
		DelayedTaskRepo: repos.DelayedTask,
		ConvRepo:        repos.Conversation,
	})
	bundle := &AgentBundle{CronRunner: cron, Destroyer: destroyer}
	router := InitRouter(cfg, repos, infra, clients, bundle, tools, vs, "", nil)
	if router == nil {
		t.Fatal("InitRouter returned nil")
	}
	routes := make(map[string]bool)
	for _, route := range router.Routes() {
		routes[route.Method+" "+route.Path] = true
	}
	for _, want := range []string{
		"POST /api/conversations/:id/fork",
		"POST /api/conversations/:id/rewind",
	} {
		if !routes[want] {
			t.Fatalf("路由未注册：%s", want)
		}
	}
}

type noopPersonSummaryRecalc struct{}

func (noopPersonSummaryRecalc) RecomputeAfterPurge(_ context.Context, _ string, _ []string) {}
