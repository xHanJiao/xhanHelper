package appinit

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"go.uber.org/zap"
	"xhan-helper/internal/agent"
	"xhan-helper/internal/agent/ctxflow"
	"xhan-helper/internal/agent/promptbuilder"
	"xhan-helper/internal/agent/retrieval"
	"xhan-helper/internal/app"
	"xhan-helper/internal/config"
	"xhan-helper/internal/controller"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/tool"
)

// InitAgents 创建 Retrieval Sources、Orchestrator、CronRunner
// vectorIndexer — service.MessageVectorIndexer 实现：fork 提交后把复制消息向量热加载进内存。
type vectorIndexer struct{ vs *agent.VectorStore }

func (v *vectorIndexer) UpsertMessage(msgID, userID, convID string, vec []float64) error {
	if v == nil || v.vs == nil {
		return fmt.Errorf("vector store unavailable")
	}
	v.vs.Upsert(model.VectorPrefixMessage+msgID, vec, map[string]string{
		"type":    model.VectorTypeMessage,
		"user_id": userID,
		"conv_id": convID,
	})
	return nil
}

func InitAgents(cfg *config.Config, repos *app.Repos, infra *app.Infra, llmClients *app.LLMClients, tools *ToolsBundle, vs *agent.VectorStore) *AgentBundle {
	agent.ValidateWorkerGroupSpecs()
	repos.Conversation.SetMessageVectorIndexer(&vectorIndexer{vs: vs})
	// --- Retrieval Sources ---
	memDecayer := retrieval.NewTimeDecay(cfg.Retrieval.Memory.FreshnessDecay)
	noteDecayer := retrieval.NewTimeDecay(cfg.Retrieval.Note.FreshnessDecay)
	historyDecayer := retrieval.NewTimeDecay(cfg.Retrieval.History.FreshnessDecay)
	summaryDecayer := retrieval.NewTimeDecay(cfg.Retrieval.Summary.FreshnessDecay)

	chunkBuilder := agent.NewChunkBuilder(infra, repos.Chunk, repos.Embedding, cfg.Vector.ChunkDisabledParents)

	memSource := retrieval.NewMemorySource(vs, repos.Mem, repos.Embedding, repos.Chunk, chunkBuilder, memDecayer)
	noteSource := retrieval.NewNoteSource(vs, repos.Note, repos.Embedding, repos.Chunk, chunkBuilder, noteDecayer)
	eventRetentionDays := cfg.Retrieval.Event.EffectiveEventRetentionDays()
	if eventRetentionDays <= 0 {
		eventRetentionDays = -1 // EventSource：负值=关闭保留期过滤（显式 0 也按关闭处理）
	}
	eventSource := retrieval.NewEventSource(vs, repos.Mem, repos.Event, retrieval.EventSourceConfig{
		PinnedMax:        cfg.Retrieval.ResourceZone.QuotaEventPinned,
		HitMax:           cfg.Retrieval.ResourceZone.QuotaEventHit,
		HitMemories:      cfg.Retrieval.ResourceZone.EventHitMemories,
		RecentMemories:   cfg.Retrieval.ResourceZone.EventRecentMemories,
		RecentWindowDays: cfg.Retrieval.ResourceZone.EventRecentWindowDays,
		MemoriesPerEvent: cfg.Retrieval.ResourceZone.EventMemories,
		RetentionDays:    eventRetentionDays,
	}, retrieval.NewTimeDecay(cfg.Retrieval.Event.FreshnessDecay))
	historySource := retrieval.NewHistorySource(vs, repos.Message, repos.Embedding, historyDecayer, cfg.Vector.MessageRetentionDays)
	simpleHistorySource := retrieval.NewSimpleHistorySource(vs, repos.Message)
	summarySource := retrieval.NewSummarySource(vs, repos.ConversationSummary, repos.Embedding, repos.Chunk, chunkBuilder, summaryDecayer, cfg.Vector.SummaryRetentionDays)

	bgCtx, bgCancel := context.WithCancel(context.Background())
	ready := &atomic.Bool{}

	// 统一搜索工具（语义搜索走 ContextSource，关键词搜索走 repo）。
	// 检索统一入口：主对话与后台子系统共用。
	unifiedSearch := tool.NewUnifiedSearchTool(
		map[string]retrieval.ContextSource{
			"memory":  memSource,
			"note":    noteSource,
			"summary": summarySource,
			"event":   eventSource,
			"history": simpleHistorySource,
		},
		infra.Embedder,
		repos.Message,
		repos.Mem,
		repos.Note,
		repos.ConversationSummary,
		repos.Event,
	)
	tools.Registry.Register(tool.NewLoggingWrapper(unifiedSearch, logging.L()))

	// 事件工具组：查询 / 钉住 / 改名 / 删除 / 合并（设计 §7.1）。
	eventTool := tool.NewEventTool(
		repos.Event, repos.Mem, repos.Conversation, infra.Embedder, eventSource,
		cfg.Retrieval.ResourceZone.QuotaEventPinned,
		tool.WithEventPinLimits(cfg.Retrieval.ResourceZone.EventRecentWindowDays, cfg.Retrieval.ResourceZone.EventMemories),
		tool.WithEventPinRecentMemories(cfg.Retrieval.ResourceZone.EventRecentMemories),
	)
	tools.Registry.Register(tool.NewLoggingWrapper(eventTool, logging.L()))

	// --- 对话后处理组（session_end）：摘要 + 记忆提取 + 主题状态更新 + 用户画像 ---
	profileWorker := agent.NewUserProfileWorker(&agent.UserProfileWorkerConfig{
		FlashClient:  llmClients.BgFlash,
		StrongClient: llmClients.BgFlash,
		Registry:     tools.Registry,
		ProfileRepo:  repos.UserProfile,
		FactRepo:     repos.UserProfileFact,
		UserRepo:     repos.User,
		MsgRepo:      repos.Message,
	})
	// 记录循环：主循环 record_memory（inline）逐候选决策。
	// 检索源复用上面已建的 memSource / noteSource（与统一检索同源）。
	inlineLoop := agent.NewRecordDecisionLoop(&agent.RecordDeps{
		FlashLLM:      llmClients.Flash,
		LLMBG:         llmClients.BgFlash,
		MemRepo:       repos.Mem,
		NoteRepo:      repos.Note,
		MsgRepo:       repos.Message,
		VectorStore:   vs,
		Embedder:      infra.Embedder,
		EmbeddingRepo: repos.Embedding,
		ChunkRepo:     repos.Chunk,
		ChunkBuilder:  chunkBuilder,
		ConceptEmbed:  tools.ConceptEmbedService,
		EntityPurger:  tools.EntityPurger,
		RawContent:    repos.RawContent,
		MemSource:     memSource,
		NoteSource:    noteSource,
	}, agent.RecordLoopConfigFromServer(cfg), model.MemorySourceInline)
	tools.RecordMemoryTool.SetRunner(inlineLoop)
	// 人物决策循环：record_person inline 写入 + 无痕清理摘要重算共用。
	personLoop := agent.NewPersonLoop(&agent.PersonLoopDeps{
		FlashLLM:   llmClients.Flash,
		LLMBG:      llmClients.BgFlash,
		People:     repos.Person,
		Facts:      repos.PersonFact,
		Topics:     repos.PersonTopic,
		MsgRepo:    repos.Message,
		Embedder:   infra.Embedder,
		RawContent: repos.RawContent,
	}, cfg.Person)
	tools.RecordPersonTool.SetRunner(personLoop)
	// 人物检索源：当前用户消息名字/别名精确匹配（免 embedding 源）。
	personSource := retrieval.NewPersonSource(repos.Person, repos.PersonFact, cfg.Person)
	_ = personSource
	// 事件拼装：session 结束后把本 session 新增/变更的记忆归到事件（等记忆写完才跑）。
	eventAssembler := BuildEventAssembler(cfg, repos, infra, llmClients, unifiedSearch, eventTool)
	// 无痕会话销毁器：Stage A 由后处理/在线删除触发，Stage B 由 cron 轮询执行
	ephemeralDestroyer := agent.NewEphemeralDestroyer(repos.Conversation, repos.Mem, repos.PersonFact, personLoop, tools.EntityPurger, vs, repos.DelayedTask)
	// 通用后处理：consumer 注册表 + runner（水位落 postprocess_states，调度由 conversation_idle 任务驱动）。
	eventWorker := agent.NewEventWorker(&agent.EventWorkerConfig{
		MemRepo:   repos.Mem,
		Assembler: eventAssembler,
	})
	postProcessRegistry := agent.NewPostProcessRegistry(profileWorker, eventWorker)
	postProcessRunner := agent.NewPostProcessRunner(&agent.PostProcessRunnerConfig{
		ConvRepo:  repos.Conversation,
		StateRepo: repos.PostProcessState,
		Registry:  postProcessRegistry,
		Purge:     ephemeralDestroyer,
		Runtime:   repos.Runtime,
	})

	// 启动迁移（Phase A/B/C）：同步执行，失败 log.Fatalf 拒绝带病启动 cron；后台任务关闭也执行。
	if err := runStartupMigration(bgCtx, func(ctx context.Context) error {
		return agent.MigratePostProcessingV1(ctx, &agent.PostProcessMigrationConfig{
			ConvRepo:        repos.Conversation,
			UserRepo:        repos.User,
			MsgRepo:         repos.Message,
			MemRepo:         repos.Mem,
			DelayedTaskRepo: repos.DelayedTask,
			StateRepo:       repos.PostProcessState,
			Registry:        postProcessRegistry,
		})
	}, func(format string, args ...any) {
		logging.S().Fatalf(format, args...)
	}); err != nil {
		bgCancel()
		return nil // log.Fatalf 已触发；仅测试注入非退出 onFatal 时会走到这里
	}

	// 画像每周整合重写：把「事件 → 记忆 → 现有画像」重新压缩一遍（增量提取负责及时，它负责收敛）。
	profileRewriter := agent.NewProfileConsolidator(&agent.ProfileConsolidatorConfig{
		Client:    llmClients.BgFlash,
		FactRepo:  repos.UserProfileFact,
		EventRepo: repos.Event,
		MemRepo:   repos.Mem,
		ConvRepo:  repos.Conversation,
		UserRepo:  repos.User,
		StateRepo: repos.ProfileRewriteState,
		BackupDir: agent.ProfileBackupDir(cfg),
		DBName:    cfg.DB.Database,
	})

	cronRunner := agent.NewCronRunner(&agent.CronRunnerConfig{
		UserRepo:                repos.User,
		DelayedTaskRepo:         repos.DelayedTask,
		IdleProcessor:           postProcessRunner,
		EphemeralPurger:         ephemeralDestroyer,
		IdlePostprocessMinutes:  cfg.Chat.IdlePostprocessMinutes,
		BackgroundTasksDisabled: cfg.Server.BackgroundTasksDisabled(),
		ConvRepo:                repos.Conversation,
		ArchiveAfterDays:        cfg.Archive.AfterDays,
		ArchiveInterval:         time.Duration(cfg.Archive.IntervalMinutes) * time.Minute,
		ImageStore:              infra.ImageStore,
		ImageRefRepo:            repos.ImageRef,
		ImageTTLDays:            cfg.Storage.ImageTTLDays,
		ImageOrphanDays:         cfg.Storage.ImageOrphanTTLDays,
		ImageCleanupEvery:       time.Duration(cfg.Storage.ImageCleanupIntervalMin) * time.Minute,
		EmbeddingRepo:           repos.Embedding,
		VectorStore:             vs,
		MsgRetentionDays:        cfg.Vector.MessageRetentionDays,
		SumRetentionDays:        cfg.Vector.SummaryRetentionDays,
		EvictInterval:           time.Duration(cfg.Vector.EvictIntervalHours) * time.Hour,
		DB:                      repos.DB,
		VacuumThreshold:         int64(cfg.Vector.VacuumFreeThresholdMB) << 20,
		DocRepo:                 repos.Document,
		ProfileRewriter:         profileRewriter,
	})

	// --- Orchestrator ---
	pb := promptbuilder.NewPromptBuilder(
		agent.BaseSystemPrompt,
		tools.Registry,
		repos.Prompt,
		cfg.SubAgent.PromptUserContext(),
	)
	resourceProvider := agent.NewPromptResourceProvider(repos.UserProfileFact, eventSource, repos.Person, repos.Person, cfg.Person)
	pb.SetResourceProvider(resourceProvider)

	// ContextRetriever（含人物免 embedding 源）
	retrieveCfg := ctxflow.DefaultRetrieveConfig()
	applyRetrieveConfig(&retrieveCfg, cfg.Retrieval)
	retriever := ctxflow.NewContextRetriever(
		[]retrieval.ContextSource{memSource, eventSource, personSource},
		&retrieveCfg,
	)

	// ContextFormatter
	formatter := ctxflow.NewXMLFormatter()

	// 客户端工具桥（Mac 本地 MCP 工具的 pending 路由）
	clientBridge := agent.NewClientToolBridge()
	// 服务端工具调用前确认桥（proactive 写操作走确认条；重放复用 TurnStream）
	confirmBroker := agent.NewToolConfirmBroker()

	// 调试 JSON 异步持久化（限频队列 + 保留清理）：先只创建 sink，后台 goroutine 等工具校验通过后再启动。
	debugJSONSink, startDebugJSON := NewDebugJSON(cfg, repos.Message)

	compThreshold, clamped := cfg.EffectiveCompactionThreshold()
	if clamped {
		logging.S().Warnf("[compaction] WARNING threshold_tokens=%d exceeds model window; clamped to %d", cfg.Compaction.EffectiveThresholdTokens(), compThreshold)
	}
	orch := agent.New(&agent.OrchestratorConfig{
		FlashClient:                       llmClients.Flash,
		Registry:                          tools.Registry,
		ProClient:                         llmClients.Strong,
		PromptBuilder:                     pb,
		MsgRepo:                           repos.Message,
		ConvRepo:                          repos.Conversation,
		Embedder:                          infra.Embedder,
		VectorStore:                       vs,
		EmbeddingRepo:                     repos.Embedding,
		MaxIterations:                     cfg.LLM.MaxIterations,
		Temperature:                       cfg.LLM.DefaultTemperature,
		MaxTokens:                         cfg.LLM.DefaultMaxTokens,
		ContextWindow:                     cfg.LLM.ContextWindow,
		StrongContextWindow:               cfg.LLM.StrongContextWindow,
		ToolMaxConcurrency:                cfg.LLM.ToolMaxConcurrency,
		OnChatEnd:                         conversationIdleNotifier(cfg, cronRunner),
		VerifyEnabled:                     cfg.LLM.Verification.Enabled,
		VerifyMaxRetries:                  cfg.LLM.Verification.MaxRetries,
		VerifyModel:                       cfg.LLM.Verification.Model,
		ToolExcludes:                      cfg.Chat.ToolExcludes,
		SubAgentOnlyClientTools:           cfg.Chat.SubAgentOnlyClientTools,
		DebugPersistJSON:                  cfg.LLM.DebugPersist(),
		DebugJSONSink:                     debugJSONSink,
		ClientBridge:                      clientBridge,
		ClientToolTimeoutSecs:             cfg.LLM.ClientToolTimeoutSecs,
		SubAgentMaxIterations:             cfg.SubAgent.ExploreMaxIterations,
		SubAgentTimeoutSecs:               cfg.SubAgent.ExploreTimeoutSeconds,
		SubAgentCompactionThresholdTokens: cfg.SubAgent.EffectiveCompactionThresholdTokens(),
		SubAgentReasoningEffort:           cfg.SubAgent.ReasoningEffort,
		SubAgentMaxIterationsLimit:        cfg.SubAgent.MaxIterationsLimit,
		SubAgentTimeoutSecondsLimit:       cfg.SubAgent.TimeoutSecondsLimit,
		WorkerRoleRepo:                    repos.WorkerRole,
		MemRepo:                           repos.Mem,
		ContextRetriever:                  retriever,
		EventLister:                       eventSource,
		EventResources:                    eventSource,
		ResourceProvider:                  resourceProvider,
		ContextFormatter:                  formatter,
		ResourceZoneEnabled:               cfg.Retrieval.ResourceZone.Enabled,
		ResourceZoneBudget:                cfg.Retrieval.ResourceZone.BudgetChars,
		ResourceZoneBudgets: ctxflow.ZoneBudgets{
			Memory: cfg.Retrieval.ResourceZone.BudgetMemory,
			Note:   cfg.Retrieval.ResourceZone.BudgetNote,
			Event:  cfg.Retrieval.ResourceZone.BudgetEvent,
		},
		ResourceZoneQuotas: ctxflow.ZoneQuotas{
			Memory: cfg.Retrieval.ResourceZone.QuotaMemory,
			Note:   cfg.Retrieval.ResourceZone.QuotaNote,
		},
		CompRepo:                  repos.Compaction,
		CompactionThresholdTokens: compThreshold,
		CompactionKeepTokens:      cfg.Compaction.EffectiveKeepTokens(),
		CompactionMaxOutputTokens: cfg.Compaction.EffectiveMaxOutputTokens(),
		CompactionResourceExtraMaxChars: func() int {
			v := cfg.Compaction.EffectiveResourceExtraMaxChars()
			if v <= 0 {
				return -1 // 显式 <=0 = 关闭 rune 上限
			}
			return v
		}(),
		BackgroundTasksDisabled: cfg.Server.BackgroundTasksDisabled(),
		ProfileFactRepo:         repos.UserProfileFact,
		ImageStore:              infra.ImageStore,
		ProactiveRepo:           repos.Proactive,
		EventRepo:               repos.Event,
		ProactiveConfig:         cfg.Proactive,
		PersonConfig:            cfg.Person,
		PersonRepo:              repos.Person,
		ConfirmBroker:           confirmBroker,
		ConfirmTimeoutSeconds:   cfg.Proactive.ConfirmationTimeoutSeconds,
	})

	// 二次注册 task 工具（依赖 Orchestrator 实现 SubAgentRunner，避免 tool → agent 循环依赖）
	// 传入子 agent 预算：描述动态注入具体数字，主 LLM 据此判断任务拆解粒度。
	// 在启动任何后台 goroutine/服务之前注册并校验晚注册工具（unified_search / event / task），
	// 校验失败直接 panic、不产生任何后台副作用。
	tools.Registry.Register(tool.NewLoggingWrapper(
		tool.NewTaskTool(orch, cfg.SubAgent.ExploreMaxIterations, cfg.SubAgent.ExploreTimeoutSeconds,
			cfg.SubAgent.MaxIterationsLimit, cfg.SubAgent.TimeoutSecondsLimit), logging.L()))
	// reflection 研究派发工具（依赖 Orchestrator 作为单层只读研究子 agent runner；隐藏注册）
	tools.Registry.Register(tool.NewLoggingWrapper(tool.NewResearchTool(orch), logging.L()))
	tools.Registry.HideTool("research")
	tools.Registry.ValidateAll()

	// 向量预热放后台：HTTP 先就绪（窗口秒开），预热完成后再置 ready。
	// 顺序保持：先清理废弃向量（chunk 幂等），再 warmup。
	// 空库 / 已全量嵌入的库预热很快；ready 前的检索会缺内存向量（已接受）。
	go func() {
		runVectorStartupCleanup(bgCtx, cfg, repos)

		memSource.Warmup(bgCtx, infra.Embedder)
		noteSource.Warmup(bgCtx, infra.Embedder)
		historySource.Warmup(bgCtx, infra.Embedder)
		summarySource.Warmup(bgCtx, infra.Embedder)

		// 从 embedding 表加载向量到内存 store
		agent.WarmupAll(bgCtx, infra.VectorStore, repos.Embedding, cfg.Vector.ChunkDisabledParents)
		ready.Store(true)

		// 图片描述向量：含外呼回填，放就绪之后，不绑 /api/health 的 starting 状态。
		agent.WarmupImageEmbeddings(bgCtx, infra.VectorStore, infra.ImageStore.Repo(), repos.Embedding, infra.Embedder)
	}()

	startDebugJSON(bgCtx)
	// message.extra 检索 trace 滚动清理（独立于 debug_persist_json）
	InitExtraTraceCleanup(cfg, repos.Message, bgCtx)
	// raw_contents 两段清理（TTL 软删 → 宽限后硬删）
	InitRawContentCleanup(cfg, repos.RawContent, bgCtx)

	// 主动任务独立调度器（与 CronRunner 同一后台开关门控）
	proactiveScheduler := agent.NewProactiveScheduler(orch, cfg.Proactive)

	if !cfg.Server.BackgroundTasksDisabled() {
		// 启动孤儿回收必须先于 HTTP 可用（避免刚 claim 的 pending_client 被回收）
		proactiveScheduler.RecoverOnStartup(bgCtx)
		go cronRunner.Start(bgCtx)
		go proactiveScheduler.StartAfterRecovery(bgCtx)
	} else {
		logging.S().Warnf("[appinit] background tasks disabled, skip cronRunner and proactive scheduler")
	}

	// 续传 buffer 的 TTL 回收（只清已结束的轮，活轮永不回收）
	controller.StartChatStreamSweeper(bgCtx)

	// 启动时异步迁移旧画像（开关控制，facts 空才迁；迁移完成后可关）
	if cfg.Server.ProfileStartupMigration && !cfg.Server.BackgroundTasksDisabled() {
		go profileWorker.RunStartupMigration(bgCtx)
	} else {
		logging.S().Warnf("[appinit] profile startup migration disabled")
	}

	return &AgentBundle{
		Orch:               orch,
		CronRunner:         cronRunner,
		ProactiveScheduler: proactiveScheduler,
		ClientBridge:       clientBridge,
		Destroyer:          ephemeralDestroyer,
		BGCtx:              bgCtx,
		BGCancel:           bgCancel,
		Ready:              ready,
	}
}

// runStartupMigration 同步执行启动迁移；失败调用 onFatal 并返回 error。
// 抽成可注入 onFatal 的 helper 便于单测断言 fatal 分支（生产传 log.Fatalf 直接退出）。
func runStartupMigration(ctx context.Context, migrate func(context.Context) error, onFatal func(string, ...any)) error {
	if migrate == nil {
		return nil
	}
	if err := migrate(ctx); err != nil {
		if onFatal != nil {
			onFatal("[postprocess] migrate postprocessing v1 failed (refusing to start): %v", err)
		}
		return err
	}
	return nil
}

// runVectorStartupCleanup 启动时清理废弃向量：短文本 chunk（幂等，每次启动）。
// 必须在 warmup 之前执行，避免旧数据被加载进内存。
func runVectorStartupCleanup(ctx context.Context, cfg *config.Config, repos *app.Repos) {
	for _, parent := range cfg.Vector.ChunkDisabledParents {
		if n, err := repos.Chunk.DeleteAllByType(ctx, parent); err != nil {
			logging.L().Error(fmt.Sprintf("[vector-cleanup] delete %s chunks", parent), zap.Error(err))
		} else if n > 0 {
			logging.S().Infof("[vector-cleanup] deleted %d %s chunk rows", n, parent)
		}
		if n, err := repos.Embedding.DeleteChunksByParentType(ctx, parent); err != nil {
			logging.L().Error(fmt.Sprintf("[vector-cleanup] delete %s chunk embeddings", parent), zap.Error(err))
		} else if n > 0 {
			logging.S().Infof("[vector-cleanup] deleted %d %s chunk embedding rows", n, parent)
		}
	}
	// tag 的 concept/embedding 已无消费者，一次性（幂等）清掉
	if ids, err := repos.ConceptEmbed.DeleteByType(ctx, "tag"); err != nil {
		logging.L().Error("[vector-cleanup] delete tag concepts", zap.Error(err))
	} else if len(ids) > 0 {
		if n, err := repos.Embedding.DeleteByEntities(ctx, model.EntityTypeConcept, ids); err != nil {
			logging.L().Error("[vector-cleanup] delete tag concept embeddings", zap.Error(err))
		} else {
			logging.S().Infof("[vector-cleanup] deleted %d tag concepts + %d embeddings", len(ids), n)
		}
	}
}

// applyRetrieveConfig 将 yaml 配置中非零的 threshold/limit 覆盖到 RetrieveConfig
func applyRetrieveConfig(cfg *ctxflow.RetrieveConfig, rc config.RetrievalConfig) {
	if rc.Memory.Threshold > 0 {
		cfg.Memory.Threshold = rc.Memory.Threshold
	}
	if rc.Memory.Limit > 0 {
		cfg.Memory.Limit = rc.Memory.Limit
	}
	if rc.Note.Threshold > 0 {
		cfg.Note.Threshold = rc.Note.Threshold
	}
	if rc.Note.Limit > 0 {
		cfg.Note.Limit = rc.Note.Limit
	}
	if rc.History.Threshold > 0 {
		cfg.History.Threshold = rc.History.Threshold
	}
	if rc.History.Limit > 0 {
		cfg.History.Limit = rc.History.Limit
	}
	if rc.Summary.Threshold > 0 {
		cfg.Summary.Threshold = rc.Summary.Threshold
	}
	if rc.Summary.Limit > 0 {
		cfg.Summary.Limit = rc.Summary.Limit
	}
	if rc.Event.Threshold > 0 {
		cfg.Event.Threshold = rc.Event.Threshold
	}
	if rc.Event.Limit > 0 {
		cfg.Event.Limit = rc.Event.Limit
	}
}
