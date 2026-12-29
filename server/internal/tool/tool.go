package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"xhan-helper/internal/agent/ctxresource"
	"xhan-helper/internal/llm"
)

// keyedMutex 按字符串键串行化临界区，供「读→改→写」类工具避免并发丢更新。
// ponytail: 单进程有效，键不回收（记录数有界）；多实例部署需换 DB 行锁/乐观锁。
type keyedMutex struct {
	mu sync.Map // key -> *sync.Mutex
}

// lock 锁定键并返回解锁函数，调用方 defer 之即可。
func (k *keyedMutex) lock(key string) func() {
	v, _ := k.mu.LoadOrStore(key, &sync.Mutex{})
	m := v.(*sync.Mutex)
	m.Lock()
	return m.Unlock
}

// AllReadOnly 返回工具全部函数的只读声明（供全只读工具实现 ReadOnlyFuncs 用）。
// 基于 Functions() 自动生成，保证与函数定义一致、不会拼写错误。
func AllReadOnly(t Tool) map[string]bool {
	m := make(map[string]bool)
	for _, f := range t.Functions() {
		m[f.Name] = true
	}
	return m
}

// Result — 工具函数执行结果
type Result struct {
	Success bool            `json:"success"`
	Data    json.RawMessage `json:"data,omitempty"`
	Error   string          `json:"error,omitempty"`
	// Writes — 展示用副作用清单（task 专用）：只进 SSE tool_result 事件，
	// 不进 LLM 上下文、不落库（json:"-"），避免主循环为出卡背上完整写参数。
	Writes []WorkerWrite `json:"-"`
	// Projected — 该结果已做过稳定投影/默认投影（防二次投影；不序列化、不影响落库/来源信封）。
	Projected bool `json:"-"`
	// ResourceInject — 工具结果附带的冻结资源快照（event.get/enable 等），只落 tool 消息 extra，不进 LLM 文本。
	ResourceInject *ctxresource.Inject `json:"-"`
}

// decodeArgs 严格解析工具入参：拒绝未知字段（避免调用方误传参数被静默忽略）。
// 空/null 视为 {}；解析失败一律返回错误，禁止吞掉后继续用零值。
func decodeArgs(args json.RawMessage, dst any) error {
	trimmed := bytes.TrimSpace(args)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid args: %w", err)
	}
	return nil
}

// FuncSchema — 一个工具函数的定义，包含 JSON Schema 参数
type FuncSchema struct {
	Name        string                 `json:"name"`
	Display     string                 `json:"display,omitempty"` // 前端展示用简短中文名，空则用 Name
	Description string                 `json:"description"`
	Parameters  map[string]interface{} `json:"parameters"`
	Cacheable   bool                   `json:"cacheable,omitempty"`
}

// ExecuteContext — 工具执行的上下文（由 Orchestrator 注入）
type ExecuteContext struct {
	Ctx    context.Context
	UserID string
	ConvID string // 当前会话 ID，绑定/解绑 agent 用
	TurnID string // 本轮 turn ID（活动埋点归组用）；后台任务为空
	// UserMsgID — 当前用户消息 id（record_person 写事实来源 source_id/said_at 用；后台/回放为空）。
	UserMsgID string
	// ToolCallID — 本次工具调用的 id（活动埋点 `tool.call.*` 的业务键）；无（文本解析的旧路径）为空。
	ToolCallID string
	Mode       string // 会话模式：model.ConvModeWork / ConvModePlan（只拦写）

	// UserImageIDs — 本轮用户消息附带的图片 id（image 工具的 scope=turn 数据源）。
	// 后台任务/子 agent 为空。
	UserImageIDs []string

	// Events — SSE 事件通道，工具可以通过此通道向客户端推送自定义事件。
	// 重要：必须在工具 Execute() 方法返回前发送，不可在异步 goroutine 中使用 channel。
	// channel 在 ReAct 循环结束后关闭，延迟发送会 Panic。replay/测试场景下为 nil。
	Events chan<- *llm.StreamEvent

	// ClientTools — 客户端上报的本地工具定义（task 工具用此字段传给子循环）。
	// 普通工具无需关注，仅 task 工具使用。replay/测试场景下为 nil 或空。
	ClientTools []ClientToolInfo

	// Confirm — 服务端工具调用前确认回调（主循环仅在客户端声明 supports_tool_confirm 时注入）。
	// nil 或 ConfirmSupported=false 时，需要确认的工具必须立即返回可读 denied（不阻塞、不落库）。
	Confirm          ConfirmFunc
	ConfirmSupported bool

	// MCPCatalog — 客户端在 /api/chat 上报的紧凑 MCP 目录（仅用于 proactive 能力发现/授权校验，不进 prompt）。
	MCPCatalog []MCPCatalogEntry
}

// ConfirmSection — 确认条的一段（标题 + 行）。
type ConfirmSection struct {
	Heading string   `json:"heading"`
	Lines   []string `json:"lines"`
}

// ConfirmRequest — 工具发起调用前确认的结构化内容（由服务端生成，模型不可篡改）。
type ConfirmRequest struct {
	Tool     string           `json:"tool"`
	Function string           `json:"function"`
	Title    string           `json:"title"`
	Sections []ConfirmSection `json:"sections"`
}

// ConfirmDecision — 确认回调结果。
type ConfirmDecision struct {
	Approved bool
	TimedOut bool
	Message  string
}

// ConfirmFunc — 服务端确认回调：发布 tool_confirm 事件并阻塞等待用户回执/超时。
type ConfirmFunc func(req *ConfirmRequest) *ConfirmDecision

// MCPCatalogTool — 客户端上报的 MCP 工具条目（不含 env/密钥）。
type MCPCatalogTool struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// MCPCatalogEntry — 客户端上报的单个已就绪 MCP 服务目录。
type MCPCatalogEntry struct {
	Server string           `json:"server"`
	Tools  []MCPCatalogTool `json:"tools"`
}

// MCPCatalogMap 将目录压成 server→tool→bool（授权校验用）。
func MCPCatalogMap(entries []MCPCatalogEntry) map[string]map[string]bool {
	if len(entries) == 0 {
		return nil
	}
	out := make(map[string]map[string]bool, len(entries))
	for _, e := range entries {
		if out[e.Server] == nil {
			out[e.Server] = make(map[string]bool)
		}
		for _, t := range e.Tools {
			out[e.Server][t.Name] = true
		}
	}
	return out
}

// Tool — 所有工具必须实现的接口
type Tool interface {
	Name() string
	Description() string
	Functions() []FuncSchema
	Execute(ec *ExecuteContext, funcName string, args json.RawMessage) *Result

	// ReadOnlyFuncs 返回该工具的只读函数名集合（plan 模式下仅这些函数可执行）。
	// 返回 nil 或空 map = 全部函数可写（plan 模式下全部拦截）。
	// 注意：函数名必须与 Functions() 中的定义一致，Registry 启动时会校验，拼错会 panic。
	ReadOnlyFuncs() map[string]bool
}

// CatalogEntry — 工具能力元数据（主循环能力目录 + worker 工具组归属的单一事实源）。
// 由工具自身提供；所有已注册工具（含 hidden）必须实现 CatalogProvider，启动校验失败直接 panic。
type CatalogEntry struct {
	ShortDesc string   // 能力短描述（主循环能力目录 + worker 文档）
	Funcs     []string // 目录中透出的高频函数名（须与 Functions() 一致，ValidateCatalog 校验）
	Others    string   // 未列出函数的概略描述，如 "删除、统计、导出、导入 等"
	Groups    []string // worker 工具组归属；空 = 不经 worker 组暴露（主循环专属/基础工具）
}

// CatalogProvider — 已注册工具必须实现的接口：能力描述与 worker 组归属由工具自身提供。
type CatalogProvider interface {
	Catalog() (CatalogEntry, bool)
}
