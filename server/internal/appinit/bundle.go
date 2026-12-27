package appinit

import (
	"context"
	"sync/atomic"

	"xhan-helper/internal/agent"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

// ToolsBundle 工具层初始化的产物
type ToolsBundle struct {
	Registry            *tool.Registry
	ConceptEmbedService *agent.ConceptEmbedService
	EntityPurger        *service.EntityPurger
	RecordMemoryTool    *tool.RecordMemoryTool
	RecordPersonTool    *tool.RecordPersonTool
}

// AgentBundle Agent 层初始化的产物
type AgentBundle struct {
	Orch               *agent.Orchestrator
	CronRunner         *agent.CronRunner
	ProactiveScheduler *agent.ProactiveScheduler
	ClientBridge       *agent.ClientToolBridge
	Destroyer          *agent.EphemeralDestroyer
	BGCtx              context.Context
	BGCancel           context.CancelFunc
	Ready              *atomic.Bool // 后台向量预热是否完成（供 /api/health 分级）
}
