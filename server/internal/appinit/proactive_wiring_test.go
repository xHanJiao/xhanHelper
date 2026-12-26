package appinit

import (
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"xhan-helper/internal/agent"
	"xhan-helper/internal/app"
	"xhan-helper/internal/config"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/middleware"
	"xhan-helper/internal/model"
	"xhan-helper/internal/tool"
)

func TestProactiveWiring_ToolsAndRoutes(t *testing.T) {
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
	cfg.Storage.ImageDir = t.TempDir()
	cfg.ToolProjection.DefaultMaxChars = 10000
	cfg.SubAgent.MaxIterationsLimit = 12
	cfg.SubAgent.TimeoutSecondsLimit = 100
	cfg.Proactive = config.ProactiveConfig{
		DefaultTimezone: "Asia/Shanghai", MaxOccurrencesPerDay: 96, DefaultMaxAttempts: 6,
		DefaultDeadlineHours: 6, ConfirmationTimeoutSeconds: 120, DeliveryTTLDays: 7,
		RunTimeoutSeconds: 1800, MaxIterations: 100, CatchUpWindowHours: 24,
	}
	repos := app.InitRepos(cfg, db)
	clients := &app.LLMClients{Flash: stubLLM{}, Strong: stubLLM{}, BgFlash: stubLLM{}, BgStrong: stubLLM{}}
	vs := agent.NewVectorStore()
	infra := app.InitInfra(cfg, db, func(apiKey, baseURL, model string) *llm.Embedder {
		return llm.NewEmbedder("test-key", "http://127.0.0.1:1", "test-model")
	}, agent.NewVectorSearchAdapter(vs))
	tools := InitTools(cfg, repos, infra, clients)
	reg := tools.Registry
	// 1) proactive 工具 + 隐藏 proactive_finish 已注册且 ValidateAll 通过（InitTools 内部已调）
	for _, name := range []string{"proactive", "proactive_finish", "proactive_history"} {
		if !reg.Has(name) {
			t.Fatalf("工具 %s 未注册", name)
		}
	}
	if reg.IsHidden("proactive_history") != true {
		t.Error("proactive_history 必须 HideTool（仅 reflection 工具集注入）")
	}
	for _, n := range reg.VisibleToolNames() {
		if n == "proactive_history" {
			t.Error("proactive_history 泄漏到 VisibleToolNames")
		}
	}
	for _, d := range reg.ReadOnlyToolDefinitions() {
		if d.Name == "proactive_history" {
			t.Error("proactive_history 泄漏到 ReadOnlyToolDefinitions")
		}
	}
	for _, fn := range []string{"list_deliveries", "get_delivery"} {
		if got := tool.ClassifyProactiveServerFunc("proactive_history", fn); got != tool.ProactivePolicyReflectionOnly {
			t.Errorf("proactive_history.%s policy=%v want ReflectionOnly", fn, got)
		}
	}
	if got := tool.ClassifyProactiveServerFunc("research", "run"); got != tool.ProactivePolicyReflectionOnly {
		t.Errorf("research.run policy=%v want ReflectionOnly", got)
	}
	if _, ok := tool.ProactiveDefaultAllowedCopy()["research"]; ok {
		t.Error("research 不能进入普通 grant 默认允许表")
	}
	if _, ok := tool.ProactiveDefaultAllowedCopy()["proactive_history"]; ok {
		t.Error("proactive_history 不能进入普通 grant 默认允许表")
	}
	pt := reg.Get("proactive")
	if _, ok := pt.(tool.CatalogProvider); !ok {
		t.Fatal("proactive 应实现 CatalogProvider")
	}
	fin := reg.Get("proactive_finish")
	entry, visible := fin.(tool.CatalogProvider).Catalog()
	if visible || len(entry.Groups) != 0 || strings.TrimSpace(entry.ShortDesc) == "" {
		t.Errorf("proactive_finish catalog wrong: %+v visible=%v", entry, visible)
	}
	// proactive_finish 不出现在主循环/worker 组目录（避免被主循环/普通 worker 看到）
	for _, name := range reg.WorkerToolsForGroups(tool.WorkerGroupOrder) {
		if name == "proactive_finish" || name == "proactive" {
			t.Errorf("proactive tools must not be in worker groups: %s", name)
		}
	}
	for _, d := range reg.GetLLMToolsFiltered([]string{"proactive"}) {
		if d.Name == "proactive_finish" {
			t.Error("main loop filtered defs must not include proactive_finish")
		}
	}
	// 2) 所有已注册工具函数必须被 proactive policy 分类（默认允许/硬禁），不得 unknown（新工具漏分类即失败）
	for _, name := range reg.VisibleToolNames() {
		tl := reg.Get(name)
		for _, f := range tl.Functions() {
			if tool.ClassifyProactiveServerFunc(name, f.Name) == tool.ProactivePolicyUnknown {
				t.Errorf("工具 %s.%s 未在 proactive policy 分类（fail-closed 需显式评审）", name, f.Name)
			}
		}
	}
	// 3) InitRouter 注册 proactive 路由 + chat/tool-confirm（带真实 Orchestrator）
	orch := agent.New(&agent.OrchestratorConfig{
		FlashClient: clients.Flash, Registry: reg, MsgRepo: repos.Message, ConvRepo: repos.Conversation,
		WorkerRoleRepo: repos.WorkerRole, ProactiveRepo: repos.Proactive, ProactiveConfig: cfg.Proactive,
		ConfirmBroker: agent.NewToolConfirmBroker(), ClientBridge: agent.NewClientToolBridge(),
	})
	bundle := &AgentBundle{Orch: orch, ClientBridge: agent.NewClientToolBridge(), ProactiveScheduler: agent.NewProactiveScheduler(orch, cfg.Proactive)}
	router := InitRouter(cfg, repos, infra, clients, bundle, tools, vs, "", nil)
	routes := map[string]bool{}
	for _, route := range router.Routes() {
		routes[route.Method+" "+route.Path] = true
	}
	for _, want := range []string{
		"GET /api/proactive/overview",
		"GET /api/proactive/reflection",
		"PUT /api/proactive/reflection",
		"POST /api/proactive/reflection/eligible",
		"GET /api/proactive/pending-run",
		"GET /api/proactive/pending-deliveries",
		"POST /api/proactive/runs/:id/execute",
		"POST /api/proactive/deliveries/open",
		"POST /api/chat/tool-confirm",
	} {
		if !routes[want] {
			t.Errorf("路由未注册：%s", want)
		}
	}
	// APIs are incremental compatible: APIVersion not bumped by this feature
	if middleware.APIVersion != 1 {
		t.Errorf("proactive feature must not bump APIVersion (want 1, got %d)", middleware.APIVersion)
	}
	// 表已注册在 AllModels
	found := map[string]bool{}
	for _, m := range app.AllModels() {
		switch m.(type) {
		case *model.ProactiveTask:
			found["task"] = true
		case *model.ProactiveRun:
			found["run"] = true
		case *model.ProactiveDelivery:
			found["delivery"] = true
		}
	}
	if len(found) != 3 {
		t.Errorf("AllModels missing proactive tables: %+v", found)
	}
}
