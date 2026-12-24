package llmcost

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"xhan-helper/internal/llm"
)

// CostTracker 装饰器：拦截 Chat/ChatSync 调用，提取 token 用量与耗时/结果并上报给 Recorder。
// 包装顺序（外层→内层）：CostTracker → 真实客户端。
type CostTracker struct {
	inner    llm.LLMClient
	recorder Recorder
}

// WrapLLMClient 用 CostTracker 包装 LLMClient。recorder 为 nil 时直接返回 inner。
func WrapLLMClient(inner llm.LLMClient, recorder Recorder) llm.LLMClient {
	if inner == nil || recorder == nil {
		return inner
	}
	return &CostTracker{inner: inner, recorder: recorder}
}

// Chat 流式调用：包装返回的 channel，监听 done / error 事件，记录耗时与结果。
func (t *CostTracker) Chat(ctx context.Context, req *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
	start := time.Now()
	innerCh, err := t.inner.Chat(ctx, req)
	if err != nil {
		go t.record(ctx, req, nil, time.Since(start), statusForError(ctx, err))
		return nil, err
	}

	outerCh := make(chan *llm.StreamEvent, 256)
	go func() {
		defer close(outerCh)
		recorded := false
		for evt := range innerCh {
			// 非阻塞透传：消费者断开时不阻塞本 goroutine，done / error 事件仍可记录
			select {
			case outerCh <- evt:
			default:
			}
			if recorded {
				continue
			}
			switch evt.Type {
			case "done":
				if evt.Usage != nil {
					recorded = true
					go t.record(ctx, req, evt.Usage, time.Since(start), StatusOK)
				}
			case "error":
				recorded = true
				go t.record(ctx, req, nil, time.Since(start), statusForError(ctx, errors.New(evt.Error)))
			}
		}
		if !recorded {
			if err := ctx.Err(); err != nil {
				go t.record(ctx, req, nil, time.Since(start), statusForError(ctx, err))
			}
		}
	}()
	return outerCh, nil
}

// ChatSync 同步调用：从返回的 Message.Usage 提取 token 用量。
func (t *CostTracker) ChatSync(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
	start := time.Now()
	msg, err := t.inner.ChatSync(ctx, req)
	if err != nil {
		go t.record(ctx, req, nil, time.Since(start), statusForError(ctx, err))
		return msg, err
	}
	if msg.Usage != nil {
		go t.record(ctx, req, msg.Usage, time.Since(start), StatusOK)
	}
	return msg, err
}

// ChatWithRawJSON 透传，不记录（当前无生产调用）。
func (t *CostTracker) ChatWithRawJSON(ctx context.Context, requestBody json.RawMessage) (llm.Message, error) {
	return t.inner.ChatWithRawJSON(ctx, requestBody)
}

// BuildSystemPrompt 透传（不产生 LLM 调用）。
func (t *CostTracker) BuildSystemPrompt(base string, tools []llm.ToolDefinition) string {
	return t.inner.BuildSystemPrompt(base, tools)
}

// ModelName 透传。
func (t *CostTracker) ModelName() string {
	return t.inner.ModelName()
}

// statusForError 区分用户取消与真实失败：取消不计入失败率。
func statusForError(ctx context.Context, err error) string {
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return StatusCancel
	}
	return StatusError
}

// record 构造 UsageRecord 并上报。异步执行，不阻塞 LLM 响应。
func (t *CostTracker) record(ctx context.Context, req *llm.ChatRequest, usage *llm.Usage, latency time.Duration, status string) {
	scenario, _ := ScenarioFromContext(ctx)
	anchorMsgID := TurnAnchorFromContext(ctx)
	validateScenarioAnchor(scenario, anchorMsgID)
	rec := UsageRecord{
		Date:        time.Now(),
		UserID:      scenario.UserID,
		Category:    scenario.Category,
		SubCategory: scenario.SubCategory,
		Model:       t.inner.ModelName(),
		ConvID:      scenario.ConvID,
		AnchorMsgID: anchorMsgID,
		RefType:     scenario.RefType,
		RefID:       scenario.RefID,
		LatencyMs:   latency.Milliseconds(),
		Status:      status,
		Meta:        scenario.Meta,
	}
	if usage != nil {
		rec.PromptTokens = usage.PromptTokens
		rec.PromptCacheHitTokens = usage.PromptCacheHitTokens
		rec.PromptCacheMissTokens = usage.PromptCacheMissTokens
		rec.CompletionTokens = usage.CompletionTokens
		rec.TotalTokens = usage.TotalTokens
	}
	if rec.UserID == "" && req != nil {
		rec.UserID = req.UserID
	}
	t.recorder.Record(rec)
}
