package llmcost

import "time"

// 调用结果状态。旧数据没有该列时由 DB 默认值补 "ok"。
const (
	StatusOK     = "ok"
	StatusError  = "error"
	StatusCancel = "cancel"
)

// UsageRecord 代表一次 LLM 调用的完整记录。
// 字段含义见设计文档 llm-cost-center.md。
type UsageRecord struct {
	Date                  time.Time
	UserID                string
	Category              string
	SubCategory           string
	Model                 string
	ConvID                string
	AnchorMsgID           string // 本轮锚点 user 消息 ID（空=不属于任何消息）
	RefType               string
	RefID                 string
	PromptTokens          int
	PromptCacheHitTokens  int
	PromptCacheMissTokens int
	CompletionTokens      int
	TotalTokens           int
	LatencyMs             int64
	Status                string // ok | error | cancel
	Meta                  map[string]interface{}
}

// Recorder 记录器接口。
// 实现者负责将 UsageRecord 持久化（DB / 日志 / 消息队列等）。
// Record 方法不应 panic，不应阻塞过长时间（建议异步）。
type Recorder interface {
	Record(record UsageRecord)
}
