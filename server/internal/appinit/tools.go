package appinit

import (
	"time"

	"go.uber.org/zap"
	"xhan-helper/internal/agent"
	"xhan-helper/internal/app"
	"xhan-helper/internal/config"
	"xhan-helper/internal/imagegen"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

// InitTools 创建工具注册表、注册内置工具、MCP 代理、Phase 6 检索/反思工具
func InitTools(cfg *config.Config, repos *app.Repos, infra *app.Infra, llmClients *app.LLMClients) *ToolsBundle {
	// --- 主 Registry + 内置工具 ---
	reg := tool.NewRegistry()
	// 默认投影收口：服务端工具在 ExecuteByName 返回后自动走 Projector（客户端工具复用同一实例）。
	reg.SetProjector(tool.NewProjector(repos.RawContent, cfg.ToolProjection.DefaultMaxChars))
	// P3 起主循环不再渐进暴露；worker 的 expose_tools 由 agent 层动态注入，不进全局 registry。
	reg.Register(tool.NewLoggingWrapper(tool.NewBookkeepingTool(repos.Bill), logging.L()))
	reg.Register(tool.NewLoggingWrapper(tool.NewDatetimeTool(), logging.L()))
	reg.Register(tool.NewLoggingWrapper(tool.NewCalculatorTool(), logging.L()))
	// web：DeepSeek 官方 Search/Fetch，主循环可见（经 expose_tools 按需暴露），见 docs/design/web-tools/design.md。
	// enabled 但没有可用 key（provider 非 deepseek 且未单独配 web_tools.api_key）→ 跳过注册并说明原因。
	if cfg.WebTools.Enabled {
		if cfg.WebTools.APIKey == "" {
			logging.S().Warnf("[init] web_tools.enabled=true 但没有可用 API Key（provider 非 deepseek 时需单独配 web_tools.api_key），跳过 web 工具注册")
		} else {
			// 外层 LoggingWrapper 只打投影后摘要；RawContentWrapper 负责超限原文外置 + 投影。
			webTool := tool.NewWebTool(cfg.WebTools, repos.SearchUsage)
			reg.Register(tool.NewLoggingWrapper(
				tool.NewRawContentWrapper(webTool, repos.RawContent, tool.WebRawRules(cfg.WebTools)), logging.L()))
		}
	}
	// 通用只读工具：分页读取 raw_contents 里的完整原文快照。
	reg.Register(tool.NewLoggingWrapper(tool.NewRawContentTool(repos.RawContent), logging.L()))
	// profile：仅 worker（retrieval 组）可见，对主循环隐藏（HideTool 模式）。
	// 画像已由 resource zone 每轮注入主循环，暴露查询给主循环是冗余且膨胀 catalog。
	reg.Register(tool.NewLoggingWrapper(tool.NewProfileTool(repos.UserProfileFact), logging.L()))
	reg.HideTool("profile")
	reg.Register(tool.NewLoggingWrapper(tool.NewDocumentTool(repos.Document, repos.DocumentAnnotation, repos.DocumentAnnotationReply, infra.ImageStore.Repo(), repos.ImageRef), logging.L()))
	reg.Register(tool.NewLoggingWrapper(tool.NewImageTool(infra.ImageStore.Repo(), infra.ImageStore, infra.Embedder, infra.VectorStore), logging.L()))
	// image_gen：仅配置开启且 key 可用时注册；缺 key 只告警，不让本地 app 起不来。
	if cfg.ImageGen.IsEnabled() {
		if cfg.ImageGen.APIKey == "" {
			logging.S().Warnf("[init] image_gen.enabled=true 但没有可用 API Key（IMAGE_GEN_API_KEY / EMBEDDING_API_KEY 均空），跳过图片生成工具注册")
		} else if provider, err := imagegen.NewProvider(cfg.ImageGen, cfg.Storage.MaxImageBytes); err != nil {
			logging.L().Warn("[init] image_gen provider 初始化失败，跳过注册", zap.Error(err))
		} else {
			reg.Register(tool.NewLoggingWrapper(tool.NewImageGenTool(
				provider, infra.ImageStore, repos.SearchUsage,
				cfg.ImageGen.DailyLimit,
				time.Duration(cfg.ImageGen.TimeoutSeconds)*time.Second,
				cfg.ImageGen.DefaultResolution,
			), logging.L()))
		}
	}

	reg.Register(tool.NewLoggingWrapper(tool.NewAgentTool(repos.Agent, repos.Version, repos.Conversation), logging.L()))
	// worker_role：LLM 管理 worker 角色（CRUD）+ inspect_tools 查 worker 工具组/函数定义。
	reg.Register(tool.NewLoggingWrapper(
		tool.NewWorkerRoleTool(repos.WorkerRole, reg, cfg.SubAgent.MaxIterationsLimit, cfg.SubAgent.TimeoutSecondsLimit), logging.L()))

	// --- Phase 6: 检索工具 ---
	conceptEmbedService := agent.NewConceptEmbedService(infra, repos.ConceptEmbed, repos.Embedding)
	// 实体派生数据清理器：笔记/记忆删除时统一清向量行 + chunk + 版本快照（见 docs/bugs/017）
	entityPurger := service.NewEntityPurger(repos.Embedding, repos.Chunk, repos.Version, infra.VectorStore)

	// 主循环写入工具 record_memory。runner（决策循环）在 InitAgents 建好后回填；
	// ephemeralCheck 必须在这里给（无痕会话不写记忆，见 docs/design/ephemeral-conversation.md）。
	recordMemoryTool := tool.NewRecordMemoryTool(nil, repos.Mem, repos.Conversation.IsEphemeral)
	reg.Register(tool.NewLoggingWrapper(recordMemoryTool, logging.L()))

	// 人物实体：只读 person 工具 + 写入口 record_person（runner 在 InitAgents 建好后回填）。
	reg.Register(tool.NewLoggingWrapper(tool.NewPersonTool(repos.Person, repos.PersonFact, cfg.Person.FactsPageSize), logging.L()))
	recordPersonTool := tool.NewRecordPersonTool(nil, repos.Message, repos.Conversation.IsEphemeral)
	reg.Register(tool.NewLoggingWrapper(recordPersonTool, logging.L()))

	// --- 搜索工具注册到主 Registry ---
	reg.Register(tool.NewLoggingWrapper(
		tool.NewMessageSearchTool(repos.Message, repos.Conversation, infra.Embedder, infra.VectorStore), logging.L()))
	reg.Register(tool.NewLoggingWrapper(
		tool.NewGetSummaryTool(repos.ConversationSummary, infra.VectorStore, infra.Embedder), logging.L()))

	reg.Register(tool.NewLoggingWrapper(
		tool.NewReminderTool(repos.Reminder, llmClients.BgFlash), logging.L()))
	// HTML 产物：生成可在右栏打开的页面（见 docs/design/html-artifact）。
	// ProjectionWrapper：html.get 首次发送即换 stub（整页 html / 大块 inner+outer→2KB）。
	reg.Register(tool.NewLoggingWrapper(
		tool.NewProjectionWrapper(
			tool.NewHTMLArtifactTool(repos.Artifact, infra.ImageStore, repos.ImageRef),
			map[string]tool.ProjectionRule{"get": tool.HTMLGetProjectionRule()},
		), logging.L()))
	reg.Register(tool.NewLoggingWrapper(
		tool.NewPlanTool(repos.ConversationPlan), logging.L()))

	// 主动任务管理工具（主循环；写操作走服务端确认条）+ 隐藏的收尾工具（仅主动 worker 注入）。
	reg.Register(tool.NewLoggingWrapper(tool.NewProactiveTool(repos.Proactive, reg, tool.ProactiveDefaults{
		DefaultTimezone:            cfg.Proactive.DefaultTimezone,
		MaxOccurrencesPerDay:       cfg.Proactive.MaxOccurrencesPerDay,
		DefaultMaxAttempts:         cfg.Proactive.DefaultMaxAttempts,
		DefaultDeadlineHours:       cfg.Proactive.DefaultDeadlineHours,
		ConfirmationTimeoutSeconds: cfg.Proactive.ConfirmationTimeoutSeconds,
		DeliveryTTLDays:            cfg.Proactive.DeliveryTTLDays,
		CatchUpWindowHours:         cfg.Proactive.CatchUpWindowHours,
	}), logging.L()))
	reg.Register(tool.NewLoggingWrapper(tool.NewProactiveFinishTool(), logging.L()))
	// reflection 历史投递只读工具（仅 reflection 工具集注入；HideTool 从所有可见目录排除）
	reg.Register(tool.NewLoggingWrapper(tool.NewProactiveHistoryTool(repos.Proactive, nil), logging.L()))
	reg.HideTool("proactive_history")

	// 启动校验：NativeFC / ReadOnlyFuncs / Catalog（含 worker 组归属与组元数据），违规直接 panic。
	// 晚注册的 unified_search / event / task 在 InitAgents 注册完 task 后再次 ValidateAll。
	reg.ValidateAll()

	return &ToolsBundle{
		Registry:            reg,
		ConceptEmbedService: conceptEmbedService,
		EntityPurger:        entityPurger,
		RecordMemoryTool:    recordMemoryTool,
		RecordPersonTool:    recordPersonTool,
	}
}
