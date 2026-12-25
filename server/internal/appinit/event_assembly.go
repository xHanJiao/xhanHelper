package appinit

import (
	"xhan-helper/internal/agent"
	"xhan-helper/internal/app"
	"xhan-helper/internal/config"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/tool"
)

// BuildEventAssembler 构建事件拼装器及其只读工具集。
//
// 生产（session_end 的 EventWorker）通过这里构建拼装器；冷重建工具已删除，
// 恢复方式见 docs/design/event-threads/design.md 文末「后续变更」。
// unifiedSearch / eventTool 由调用方提供。
func BuildEventAssembler(
	cfg *config.Config,
	repos *app.Repos,
	infra *app.Infra,
	llmClients *app.LLMClients,
	unifiedSearch tool.Tool,
	eventTool *tool.EventTool,
) *agent.EventAssembler {
	reg := tool.NewRegistry()
	// 默认投影 + raw_content.read：event.get / unified_search 超阈值时返回 raw_id，拼装循环可续读。
	reg.SetProjector(tool.NewProjector(repos.RawContent, cfg.ToolProjection.DefaultMaxChars))
	reg.Register(tool.NewLoggingWrapper(unifiedSearch, logging.L()))
	reg.Register(tool.NewLoggingWrapper(eventTool.ReadOnly(), logging.L()))
	reg.Register(tool.NewLoggingWrapper(tool.NewRawContentTool(repos.RawContent), logging.L()))
	reg.ValidateNativeFC()
	reg.ValidateReadOnlyFuncs()
	reg.ValidateCatalog()

	return agent.NewEventAssembler(&agent.EventAssemblerConfig{
		FlashClient:   llmClients.BgFlash,
		Registry:      reg,
		EventRepo:     repos.Event,
		MemRepo:       repos.Mem,
		EmbeddingRepo: repos.Embedding,
		Embedder:      infra.Embedder,
		CandidateTop:  cfg.EventAssembly.CandidateTop,
		DedupeSim:     cfg.EventAssembly.DedupeSim,
		MaxIterations: cfg.EventAssembly.MaxIterations,
		BatchSize:     cfg.EventAssembly.BatchSize,
	})
}
