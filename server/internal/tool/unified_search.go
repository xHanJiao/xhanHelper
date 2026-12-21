package tool

import (
	"encoding/json"
	"math"

	"xhan-helper/internal/agent/retrieval"
	"xhan-helper/internal/app"
	"xhan-helper/internal/service"
)

// 历史消息关键词检索的扫描窗口：默认最近 90 天，避免对 messages 全表做 content LIKE。
// 90 天无命中时自动放宽到 365 天，避免把「更早聊过」误答成「从没聊过」。
// 更早历史请用 message_search 按时间/ID 查（它不支持关键词）。见 docs/bugs/047。
const (
	keywordHistoryWindowDays   = 90
	keywordHistoryFallbackDays = 365
)

// ==================== 输出结构 ====================

type unifiedDomainResult struct {
	Description string      `json:"description"`
	Data        interface{} `json:"data"`
}

type searchResult struct {
	Memories  *unifiedDomainResult `json:"memories,omitempty"`
	Notes     *unifiedDomainResult `json:"notes,omitempty"`
	Summaries *unifiedDomainResult `json:"summaries,omitempty"`
	Events    *unifiedDomainResult `json:"events,omitempty"`
	History   *unifiedDomainResult `json:"history,omitempty"`
}

// memoryItem memory 和 note 共用（EntityMeta 字段一致）
type memoryItem struct {
	ID        string  `json:"id"`
	Content   string  `json:"content"`
	Topic     string  `json:"topic,omitempty"`
	CreatedAt string  `json:"created_at"`
	Score     float64 `json:"score,omitempty"`
}

type summaryItem struct {
	ID              string  `json:"id"`
	SummaryText     string  `json:"summary_text"`
	Topics          string  `json:"topics,omitempty"`
	CoverFromMsgID  string  `json:"cover_from_msg_id,omitempty"`
	CoverToMsgID    string  `json:"cover_to_msg_id,omitempty"`
	ParentSummaryID string  `json:"parent_summary_id,omitempty"`
	Score           float64 `json:"score,omitempty"`
}

type historyItem struct {
	ID             string  `json:"id"`
	Content        string  `json:"content"`
	CreatedAt      string  `json:"created_at"`
	Score          float64 `json:"score,omitempty"`
	ConversationID string  `json:"conversation_id,omitempty"`
}

// roundScore 保留 4 位小数
func roundScore(s float64) float64 {
	return math.Round(s*10000) / 10000
}

// ==================== 工具 ====================

// UnifiedSearchTool 统一搜索工具，支持语义搜索和关键词搜索，覆盖记忆、笔记、摘要、事件
type UnifiedSearchTool struct {
	sources  map[string]retrieval.ContextSource
	embedder app.Embedder

	msgRepo     *service.MessageRepo
	memRepo     *service.UserMemoryRepo
	noteRepo    *service.NoteRepo
	summaryRepo *service.ConversationSummaryRepo
	eventRepo   *service.EventRepo
}

// NewUnifiedSearchTool 创建统一搜索工具
func NewUnifiedSearchTool(
	sources map[string]retrieval.ContextSource,
	embedder app.Embedder,
	msgRepo *service.MessageRepo,
	memRepo *service.UserMemoryRepo,
	noteRepo *service.NoteRepo,
	summaryRepo *service.ConversationSummaryRepo,
	eventRepo *service.EventRepo,
) *UnifiedSearchTool {
	return &UnifiedSearchTool{
		sources:     sources,
		embedder:    embedder,
		msgRepo:     msgRepo,
		memRepo:     memRepo,
		noteRepo:    noteRepo,
		summaryRepo: summaryRepo,
		eventRepo:   eventRepo,
	}
}

// Name 工具名
func (t *UnifiedSearchTool) Name() string { return "unified_search" }

// Description 工具描述
func (t *UnifiedSearchTool) Description() string {
	return "统一搜索工具，支持语义搜索和关键词搜索，覆盖记忆、笔记、摘要、事件、历史消息五个域，返回结构化 JSON。" +
		"关键词搜索的 history 域只覆盖最近 90 天（无命中会自动放宽到 365 天）；更早历史请用 message_search 按时间/ID 查（不支持关键词）。"
}

func (t *UnifiedSearchTool) Catalog() (CatalogEntry, bool) {
	return CatalogEntry{
		ShortDesc: "统一检索。语义/关键词搜记忆、笔记、摘要、事件、历史消息；history 关键词默认最近 90 天。",
		Funcs:     []string{"semantic_search", "keyword_search"},
		Groups:    []string{WorkerGroupRetrieval},
	}, true
}

// Functions 工具函数定义
func (t *UnifiedSearchTool) Functions() []FuncSchema {
	return []FuncSchema{
		{
			Name:        "semantic_search",
			Display:     "语义搜索",
			Description: "用自然语言语义搜索记忆、笔记、摘要、事件和历史消息，返回结构化 JSON。适合「查找相关...」「搜索关于...」等意图模糊的查询",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"query": map[string]interface{}{
						"type": "string", "description": "自然语言搜索查询",
					},
					"types": map[string]interface{}{
						"type":        "array",
						"items":       map[string]string{"type": "string"},
						"description": "限定搜索域，可选值: memory/note/summary/event/history，默认 memory/note/summary/event（不含 history；查历史需显式传 history）",
					},
					"top_k": map[string]interface{}{
						"type": "integer", "description": "每类结果数上限，默认 5，最大 10",
					},
				},
				"required": []interface{}{"query"},
			},
		},
		{
			Name:        "keyword_search",
			Display:     "关键词搜索",
			Description: "用关键词精确搜索记忆、笔记、摘要、事件和历史消息，返回结构化 JSON。适合查找包含特定词汇的内容。history 域只搜最近 90 天，无命中会自动放宽到 365 天；更早历史请用 message_search 按时间/ID 查（不支持关键词）",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"keywords": map[string]interface{}{
						"type": "string", "description": "关键词，空格/逗号/顿号分隔，OR 语义",
					},
					"types": map[string]interface{}{
						"type":        "array",
						"items":       map[string]string{"type": "string"},
						"description": "限定搜索域，可选值: memory/note/summary/event/history，默认 memory/note/summary/event（不含 history；查历史需显式传 history）",
					},
					"topic": map[string]interface{}{
						"type": "string", "description": "主题过滤，仅对记忆和笔记生效",
					},
					"top_k": map[string]interface{}{
						"type": "integer", "description": "每类结果数上限，默认 5，最大 10",
					},
				},
				"required": []interface{}{"keywords"},
			},
		},
	}
}

func (t *UnifiedSearchTool) ReadOnlyFuncs() map[string]bool { return AllReadOnly(t) }

// Execute 路由函数
func (t *UnifiedSearchTool) Execute(ec *ExecuteContext, funcName string, args json.RawMessage) *Result {
	switch funcName {
	case "semantic_search":
		return t.semanticSearch(ec, args)
	case "keyword_search":
		return t.keywordSearch(ec, args)
	default:
		return &Result{Success: false, Error: "unknown function: " + funcName}
	}
}
