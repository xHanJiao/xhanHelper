package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"go.uber.org/zap"
	"xhan-helper/internal/agent/promptbuilder"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/llmcost"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// ManualCompactionOptions — 手动压缩的会话上下文（由 controller 提供已解析的 system 提示相关字段）。
type ManualCompactionOptions struct {
	Mode        string // 会话当前 mode（work/plan）
	AgentPrompt string // 智能体自定义 system prompt（可空）
}

// CompactConversationNow 手动压缩入口（同步）；独立 ctx + 120s 超时，不随调用方断开取消。
// 返回 ErrNothingToCompact / ErrCompactionInProgress / ErrConversationInactive 等哨兵错误。
func (o *Orchestrator) CompactConversationNow(userID, convID string, opts ManualCompactionOptions) (*model.ConversationCompaction, error) {
	if o.compRepo == nil || o.subMsgRepo == nil {
		return nil, errors.New("compaction: repo not configured (wiring bug)")
	}
	o.initCompactionRuntime()
	if !o.compactionLocks.tryAcquire(convID) {
		return nil, ErrCompactionInProgress
	}
	defer o.compactionLocks.release(convID)

	ctx, cancel := context.WithTimeout(context.Background(), o.compactionTimeoutOr())
	defer cancel()
	ctx = llmcost.DetachTurnAnchor(ctx)
	ctx = llmcost.WithScenario(ctx, llmcost.SubCompaction, llmcost.ScenarioSpec{
		UserID: userID,
		ConvID: convID,
	})
	select {
	case o.compactionSem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-o.compactionSem }()

	mode := opts.Mode
	if mode == "" {
		mode = model.ConvModeWork
	}
	systemPrompt, tools, err := o.manualCompactionPromptAndTools(ctx, userID, convID, opts, mode)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	job := compactionJob{
		userID:         userID,
		conversationID: convID,
		triggerMode:    model.CompactionTriggerManual,
		systemPrompt:   systemPrompt,
		tools:          tools,
		client:         o.flashClient,
	}
	comp, err := o.executeCompaction(ctx, job)
	if err != nil {
		return nil, err
	}
	o.clearAutoCompactionFailure(convID)
	logging.S().Infof("[compaction] manual ok: conv=%s id=%s tokens_before=%d tokens_after=%d model=%s elapsed=%v", convID, comp.ID, comp.TokensBefore, comp.TokensAfter, comp.Model, time.Since(start))
	return comp, nil
}

// manualCompactionPromptAndTools 用当前 system prompt builder + 会话 mode 重建 system/tools（不带客户端工具）。
// system prompt 纯静态（画像/摘要不在其中），与主循环摘要输入口径打平。
func (o *Orchestrator) manualCompactionPromptAndTools(ctx context.Context, userID, convID string, opts ManualCompactionOptions, mode string) (string, []llm.ToolDefinition, error) {
	sysPrompt := BaseSystemPrompt
	if o.systemPromptBuilder != nil {
		res, err := o.systemPromptBuilder.Build(ctx, promptbuilder.BuildOptions{
			UserID:      userID,
			AgentPrompt: opts.AgentPrompt,
			Mode:        mode,
		})
		if err != nil {
			return "", nil, fmt.Errorf("compaction: build system prompt: %w", err)
		}
		sysPrompt = res.Prompt
	}
	// 不带客户端工具定义：ClientTools=nil；tools 按会话 mode 走主循环固定工具集/plan 只读。
	reqForTools := &RunRequest{UserID: userID, ConversationID: convID, Mode: mode}
	tools := o.mkLlmChatReq(reqForTools, sysPrompt, &reactState{}).Tools
	return sysPrompt, tools, nil
}

// recoverMainOverflow 主请求被 provider 报上下文超限时的同步恢复：
// 压缩当前轮 user 之前的安全边界历史（当前轮不进摘要），成功后把 state.msgs 换成
// [新 checkpoint] + 当前轮原始内存消息，返回 (true, nil) 让调用方重发一次（不递归）。
// 边界失效/会话不可用返回 (false, err) 供调用方向客户端发送可读错误且不重试。
func (o *Orchestrator) recoverMainOverflow(ctx context.Context, req *RunRequest, state *reactState, systemPrompt string, client llm.LLMClient) (bool, error) {
	// 无 compaction 的 SkipHistory 首条不压旧上下文；已加载 checkpoint（甚至断档新 session）允许同步压缩重试。
	if o.compRepo == nil || o.subMsgRepo == nil || state == nil || state.overflowRetries > 0 {
		return false, nil
	}
	state.overflowRetries++
	o.initCompactionRuntime()
	lockCtx, cancelLock := context.WithTimeout(ctx, 30*time.Second)
	defer cancelLock()
	if !o.compactionLocks.acquireBlocking(lockCtx, req.ConversationID) {
		logging.S().Warnf("[compaction] overflow skip: conv=%s compaction lock busy", req.ConversationID)
		return false, nil
	}
	defer o.compactionLocks.release(req.ConversationID)
	select {
	case o.compactionSem <- struct{}{}:
	case <-ctx.Done():
		return false, nil
	}
	defer func() { <-o.compactionSem }()

	runCtx := context.Background()
	runCtx, cancel := context.WithTimeout(runCtx, o.compactionTimeoutOr())
	defer cancel()
	runCtx = llmcost.WithScenario(runCtx, llmcost.SubCompaction, llmcost.ScenarioSpec{
		UserID: req.UserID,
		ConvID: req.ConversationID,
	})
	job := compactionJob{
		userID:         req.UserID,
		conversationID: req.ConversationID,
		triggerMode:    model.CompactionTriggerAuto,
		beforeMsgID:    state.userMsgID,
		isOverflow:     true,
		systemPrompt:   systemPrompt,
		client:         client,
	}
	if snap := state.lastMainSnapshot; snap != nil {
		job.tools = cloneTools(snap.Tools)
		job.temperature = cloneFloatPtr(snap.Temperature)
		job.thinking = cloneBoolPtr(snap.Thinking)
	}
	start := time.Now()
	comp, err := o.executeCompaction(runCtx, job)
	if err != nil && !errors.Is(err, ErrNothingToCompact) {
		logging.L().Error(fmt.Sprintf("[compaction] overflow failed: conv=%s elapsed=%v", req.ConversationID, time.Since(start)), zap.Error(err))
		if errors.Is(err, service.ErrCompactionBoundaryStale) || errors.Is(err, ErrConversationInactive) {
			return false, err
		}
		return false, nil
	}
	if err == nil && comp != nil {
		o.clearAutoCompactionFailure(req.ConversationID)
		logging.S().Infof("[compaction] overflow ok: conv=%s id=%s tokens_after=%d elapsed=%v", req.ConversationID, comp.ID, comp.TokensAfter, time.Since(start))
	}
	if state.turnStartIdx < 0 || state.turnStartIdx > len(state.msgs) {
		return false, nil
	}
	currentTurn := append([]llm.Message(nil), state.msgs[state.turnStartIdx:]...)
	// 有历史可压：重载 checkpoint + （through 之后、当前轮之前的尾部消息，防异常非安全边界残留丢失）+ 当前轮内存消息。
	// 若本次没有产生新 compaction（如首轮/当前轮自身过大），保留原 state.msgs 仅对本次重试做降级。
	loaded, lerr := o.LoadHistory(ctx, HistoryLoadInput{ConvID: req.ConversationID})
	if lerr != nil {
		logging.L().Error(fmt.Sprintf("[compaction] overflow reload failed: conv=%s", req.ConversationID), zap.Error(lerr))
	}
	if lerr == nil && loaded.Compaction != nil {
		if loaded.Compaction.ResourceExtra != nil {
			req.CompactionResourceExtra = *loaded.Compaction.ResourceExtra
		} else {
			req.CompactionResourceExtra = ""
		}
	}
	if lerr == nil && len(loaded.Messages) > 0 && strings.HasPrefix(loaded.Messages[0].Content, checkpointOpenTag) {
		prefix := []llm.Message{loaded.Messages[0]}
		for _, m := range loaded.Messages[1:] {
			if m.ID == state.userMsgID {
				break
			}
			prefix = append(prefix, m)
		}
		state.msgs = append(prefix, currentTurn...)
		state.turnStartIdx = len(prefix)
		// 重载已得到 checkpoint：保持标志与实际已加载历史一致。
		req.CompactionCheckpoint = true
	} else if comp == nil && len(loaded.Messages) > 0 {
		// fallback 无 checkpoint 时不应替换历史，仅走降级
		logging.S().Warnf("[compaction] overflow: no checkpoint available (conv=%s), degrading current turn for retry only", req.ConversationID)
	}
	// 当前轮自身过大（或没有可压历史）：对本次重试的内存消息做 transcript 降级（不写第二行行；下次请求从 DB 原样加载）。
	state.msgs = degradeMainRetryMessages(state.msgs)
	if state.turnStartIdx > len(state.msgs) {
		state.turnStartIdx = len(state.msgs)
	}
	return true, nil
}

// degradeMainRetryMessages 主请求 overflow 重试只用的内存降级：检查点保留不动，
// 其余超长消息（tool 结果/大段输入/回复）保留头尾各 2000 字符（不丢消息链，最新 exchange 保留）。
func degradeMainRetryMessages(msgs []llm.Message) []llm.Message {
	out := cloneMessages(msgs)
	for i := range out {
		if strings.HasPrefix(out[i].Content, checkpointOpenTag) {
			continue
		}
		if utf8.RuneCountInString(out[i].Content) > 4000 {
			out[i].Content = truncateHeadTail(out[i].Content, 2000)
		}
	}
	return out
}
