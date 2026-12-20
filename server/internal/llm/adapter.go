package llm

import (
	"context"
	"encoding/json"
)

// LLMClient — 所有 LLM 厂商必须实现的接口
type LLMClient interface {
	Chat(ctx context.Context, req *ChatRequest) (<-chan *StreamEvent, error)
	ChatSync(ctx context.Context, req *ChatRequest) (Message, error)
	ChatWithRawJSON(ctx context.Context, requestBody json.RawMessage) (Message, error)
	BuildSystemPrompt(base string, tools []ToolDefinition) string
	ModelName() string
}

// ChatRequest — LLM 对话请求
type ChatRequest struct {
	SystemPrompt string           // 系统提示词
	Messages     []Message        // 对话历史
	Tools        []ToolDefinition // 工具定义
	Thinking     *bool            // 思考模式：nil=不传(默认)，true=开启，false=关闭
	Effort       string           // reasoning_effort: low / high / max
	Temperature  *float64         // 采样温度 0~2，nil 用 LLM 默认
	MaxTokens    *int             // 最大输出 token，nil 用 LLM 默认
	UserID       string           // 传给 LLM 的 user_id 字段（不做公开选项）
}

// Message — 一条对话消息
type Message struct {
	ID               string     `json:"-"` // DB 消息 ID，不进入 LLM 请求体
	Role             string     `json:"role"`
	Content          string     `json:"content"`
	ReasoningContent string     `json:"reasoning_content,omitempty"`
	EncryptedContent string     `json:"encrypted_content,omitempty"` // 方舟思考内容加密原文，必须回传
	ToolCalls        []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID       string     `json:"tool_call_id,omitempty"`
	RequestJSON      *string    `json:"request_json,omitempty"`
	ResponseJSON     *string    `json:"response_json,omitempty"`
	Usage            *Usage     `json:"usage,omitempty"`
	// Images — 随本条 user 消息一起送出的图片（Files API file_id）。
	// 非空时 content 会以 content block 数组形式序列化（图片只能出现在 user 消息）。
	Images []ImageRef `json:"images,omitempty"`
	// ImageIDs — 图床记录 id（ImageAsset.ID），仅供服务端解析图片用，不进请求体。
	ImageIDs []string `json:"-"`
}

// ImageRef — 一张送进模型的图片（Files API 的 file_id）
type ImageRef struct {
	FileID string `json:"file_id"`
}

// ToolCall — 原生 function calling 的工具调用
type ToolCall struct {
	ID       string           `json:"id"`
	Function ToolCallFunction `json:"function"`
}

// ToolCallFunction — 工具调用中的函数引用
type ToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// FuncDef — 单个函数定义
type FuncDef struct {
	Name        string
	Description string
	Parameters  map[string]interface{} // JSON Schema
}

// ToolDefinition — 工具定义（供 function calling）
type ToolDefinition struct {
	Name        string
	Description string
	Parameters  map[string]interface{} // JSON Schema
	Functions   []FuncDef              // 该工具下的所有函数
}

// StreamEvent — 流式响应事件
type StreamEvent struct {
	Type             string     // text_delta | thought_delta | tool_call | tool_result | plan | done | error
	Content          string     // 增量文本
	Error            string     // 错误信息（Type=error 时）
	ToolCalls        []ToolCall `json:"-"` // 内部：流式汇总的 tool calls（仅 done 事件携带）
	Usage            *Usage     `json:"-"` // 内部：token 用量
	EncryptedContent string     `json:"-"` // 内部：方舟思考内容加密原文（仅 done 事件携带）
	RequestJSON      *string    `json:"-"` // 内部：LLM 请求 JSON（仅 done 事件携带）
	ResponseJSON     *string    `json:"-"` // 内部：LLM 响应 JSON（仅 done 事件携带）
}

// Usage — token 用量信息
type Usage struct {
	PromptTokens          int `json:"prompt_tokens"`
	CompletionTokens      int `json:"completion_tokens"`
	TotalTokens           int `json:"total_tokens"`
	PromptCacheHitTokens  int `json:"prompt_cache_hit_tokens,omitempty"`
	PromptCacheMissTokens int `json:"prompt_cache_miss_tokens,omitempty"`
}
