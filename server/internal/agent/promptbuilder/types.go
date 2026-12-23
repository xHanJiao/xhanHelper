// Package promptbuilder — system prompt 构建器
//
// 只负责静态 system prompt 拼装（行为准则 + 角色定义 + 工具定义），
// 上下文检索已迁移到 ctxflow 包。
package promptbuilder

import (
	"context"
	"time"

	"xhan-helper/internal/agent/ctxresource"
)

// PromptResolver — 查找用户自定义 system prompt。
type PromptResolver interface {
	ResolveActive(ctx context.Context, userID, promptType string) string
}

// ==================== StaticProvider ====================

// StaticProvider — Layer 1/2 使用，不需要检索，直接返回文本块。
// 只用于注入常量内容。
type StaticProvider interface {
	Name() string
	SectionTitle() string
	Render(ctx context.Context) string
}

// OptionsStaticProvider — 需要 BuildOptions 的静态 provider（可选接口；Build 优先调用它，未实现回落 Render）。
type OptionsStaticProvider interface {
	StaticProvider
	RenderWithOptions(ctx context.Context, opts BuildOptions) string
}

// WorkerRoleSummary — 主循环角色清单条目（来自 worker_roles 启用角色，按 name 排序）。
type WorkerRoleSummary struct {
	Name            string
	Description     string
	Groups          []string
	ReasoningEffort string
}

// ==================== Build ====================

// BuildOptions — Build() 的入参，只含静态 prompt 所需字段。
// 动态内容（画像/摘要/检索资源）不进 system prompt，统一注入当前 user 消息的资源区。
type BuildOptions struct {
	UserID      string // 用于 PromptResolver
	AgentPrompt string // 可选 agent 覆盖
	Mode        string // 会话模式（保留字段；system prompt 不再按模式切换，plan 限制在执行层 + user 消息 ModeNotice）
	// BriefAnswer 本轮要求精简回答（≤500 字）。逐轮可变 —— 见 builder.go 里关于前缀缓存的说明。
	BriefAnswer bool

	// VoiceMode 本轮是语音对话：注入口语化、无 markdown、短回答约束（回答会被朗读）。
	VoiceMode bool
	// —— 资源前缀（profile/events）与 checkpoint 快照合并（由 ResourceProvider 提供） ——
	ConversationID          string
	PinnedEventIDs          []string
	CheckpointResourceExtra string
	ResourceNow             time.Time
	// WorkerRoles — 用户启用的子代理角色清单（空=不渲染角色节）。
	WorkerRoles []WorkerRoleSummary
}

// BuildResult — Build() 的返回值。
type BuildResult struct {
	Prompt string // 静态 system prompt
	// ResourceSnapshot — 本次 system prompt 实际使用的合并资源快照（无 provider 时为 nil）；
	// Orchestrator 复用本轮默认可见记忆做 pin_delta，避免同轮重复查 DB。
	ResourceSnapshot *ctxresource.Snapshot
}
