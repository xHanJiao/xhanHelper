package tool

import (
	"context"

	"xhan-helper/internal/llm"
)

// ClientToolInfo — 客户端工具信息的最小化结构（tool 包不能 import agent 包，故独立定义）
type ClientToolInfo struct {
	ServerName  string                 `json:"server_name"`
	Name        string                 `json:"name"`
	Description string                 `json:"description"`
	Parameters  map[string]interface{} `json:"parameters"`
	IsReadOnly  bool                   `json:"is_read_only"`
}

// SubAgentRunOptions — task 工具向 runner 传递的参数
type SubAgentRunOptions struct {
	SubAgentType   string                  // 旧类型（兼容）：web_explore / file_explore / file_edit / user_context
	Description    string                  // 3-5 词任务描述
	Objective      string                  // 一句话目标（≤500 字符）
	Constraints    []string                // 约束（≤10 条 × 200 字符）
	KnownContext   []string                // 已知上下文（≤10 条 × 500 字符）
	MustReturn     []string                // 期望返回项（≤10 条 × 200 字符）
	Tools          []string                // worker 工具组：content / retrieval / files / browser / bookkeeping / mcp
	Role           string                  // 角色名（与 Tools 互斥；空=通用 worker）
	MaxIterations  int                     // 可选覆盖预算：最大轮次（含强制收敛轮），0=用下层默认
	TimeoutSeconds int                     // 可选覆盖预算：超时秒数，0=用下层默认
	Prompt         string                  // 旧字段（兼容）：objective 为空时作为 objective
	TaskID         string                  // 续跑的子会话 ID（复用上下文，保留此前全部消息与工具组），空 = 新建
	ParentConvID   string                  // 主会话 ID
	TurnID         string                  // 父 turn ID（subagent 继承，客户端子事件归组用）；后台任务为空
	ClientTools    []ClientToolInfo        // 透传客户端工具定义（子任务依赖 macOS 客户端）
	MainEvents     chan<- *llm.StreamEvent // 主 SSE events 通道（子循环需转发 client_tool_call 给客户端）
}

// WorkerWrite — worker 子任务产生的用户可见副作用（文档/灵阅写），供主循环出卡片。
// 只由服务端从真实 ToolCallLog 提炼，不读模型文本；同一目标多次写只留最后一条。
type WorkerWrite struct {
	Kind    string  `json:"kind"`   // document | html
	ID      string  `json:"id"`     // 文档 id / artifact id
	Action  string  `json:"action"` // created | updated | pushed
	Title   string  `json:"title,omitempty"`
	Tags    *string `json:"tags,omitempty"`    // 逗号串；nil=本次没带，指向空串=显式清空
	Preview string  `json:"preview,omitempty"` // 文档摘要，≤200 字
	Summary string  `json:"summary,omitempty"` // 灵阅摘要
}

// SubAgentRunResult — runner 返回的结果
type SubAgentRunResult struct {
	Success bool
	Error   string
	Text    string // 已格式化的 <worker_result> envelope（含 task_id/state），task 工具原样回传主 LLM。
	// 超时/失败时 Text 仍为 envelope，summary/failed 里带部分成果。
	ConvID    string        // 子会话 ID
	State     string        // 执行状态：completed | timeout | failed。空默认 completed
	Untrusted bool          // worker 实际读过 web/browser 页面内容（主循环据此包来源信封）
	Writes    []WorkerWrite // 本次任务产生的用户可见副作用
}

// SubAgentRunner — 子 agent 执行器接口
// 由 agent 包 Orchestrator 实现，解决 tool → agent 循环依赖。
type SubAgentRunner interface {
	RunSubAgent(ctx context.Context, opts *SubAgentRunOptions) *SubAgentRunResult
}
