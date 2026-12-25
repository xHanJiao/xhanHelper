package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"go.uber.org/zap"
	"xhan-helper/internal/agent/ctxresource"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/llmcost"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

var (
	errSummaryTruncated     = errors.New("compaction summary truncated")
	ErrNothingToCompact     = errors.New("nothing to compact")
	ErrCompactionInProgress = errors.New("compaction in progress")
	ErrConversationInactive = errors.New("conversation inactive")
	ErrAutoCompactionSkip   = errors.New("auto compaction skipped")
)

// compactionSnapshot — 一轮主请求的完整快照，供自动摘要复用缓存前缀。
type compactionSnapshot struct {
	Client       llm.LLMClient
	SystemPrompt string
	Messages     []llm.Message
	Tools        []llm.ToolDefinition
	Temperature  *float64
	Thinking     *bool
	Effort       string
	// 主循环当前轮 user 消息在 Messages 中的下标与归一化原文（SimpleUserContent 口径 `[时间] 原文`）。
	// 自动摘要构造请求时用它替换带资源区 XMLContext 的当前 user 消息，与手动/overflow 口径打平；
	// CurrentUserText 为空表示无需替换（worker 纯 brief / 无当前 user）。
	CurrentUserIdx  int
	CurrentUserText string
}

func cloneMessages(in []llm.Message) []llm.Message {
	if len(in) == 0 {
		return nil
	}
	out := make([]llm.Message, len(in))
	copy(out, in)
	for i := range out {
		if len(in[i].ToolCalls) > 0 {
			out[i].ToolCalls = append([]llm.ToolCall(nil), in[i].ToolCalls...)
		}
		if len(in[i].Images) > 0 {
			out[i].Images = append([]llm.ImageRef(nil), in[i].Images...)
		}
		if len(in[i].ImageIDs) > 0 {
			out[i].ImageIDs = append([]string(nil), in[i].ImageIDs...)
		}
	}
	return out
}

func cloneTools(in []llm.ToolDefinition) []llm.ToolDefinition {
	if len(in) == 0 {
		return nil
	}
	out := make([]llm.ToolDefinition, len(in))
	copy(out, in)
	return out
}

func cloneFloatPtr(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneBoolPtr(p *bool) *bool {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// newCompactionSnapshot 冻结一轮实际发送的请求（不随后续 state.msgs 追加变化）。
func newCompactionSnapshot(client llm.LLMClient, req *llm.ChatRequest) *compactionSnapshot {
	if client == nil || req == nil {
		return nil
	}
	return &compactionSnapshot{
		Client:       client,
		SystemPrompt: req.SystemPrompt,
		Messages:     cloneMessages(req.Messages),
		Tools:        cloneTools(req.Tools),
		Temperature:  cloneFloatPtr(req.Temperature),
		Thinking:     cloneBoolPtr(req.Thinking),
		Effort:       req.Effort,
	}
}

// summaryAssistantMessage 把最终 assistant 响应整理成摘要请求末尾要追加的消息（不带 usage/调试字段）。
func summaryAssistantMessage(m *llm.Message) llm.Message {
	return llm.Message{
		Role:             "assistant",
		Content:          m.Content,
		ReasoningContent: m.ReasoningContent,
		EncryptedContent: m.EncryptedContent,
	}
}

// markTurnFinal 记录本轮最终落库 assistant（供 turn 结束后的自动压缩测量/摘要使用）。
func (o *Orchestrator) markTurnFinal(state *reactState, msg *llm.Message) {
	if state == nil || msg == nil {
		return
	}
	cp := *msg
	state.finalAssistant = &cp
	if msg.Usage != nil {
		u := *msg.Usage
		state.finalUsage = &u
	}
}

func usageTotalTokens(u *llm.Usage) int {
	if u == nil {
		return 0
	}
	return u.PromptTokens + u.CompletionTokens
}

// maybeTriggerAutoCompactionForTurn — 主循环一轮完全结束后的自动压缩判断（每 Run 仅一次）。
func (o *Orchestrator) maybeTriggerAutoCompactionForTurn(ctx context.Context, req *RunRequest, state *reactState) {
	if req == nil || state == nil || state.finalAssistant == nil || state.autoCompactChecked {
		return
	}
	state.autoCompactChecked = true
	if ctx.Err() != nil || state.failed {
		return
	}
	if o.compRepo == nil || o.compactionThreshold <= 0 || o.compactionDisabled || o.subMsgRepo == nil {
		return
	}
	measured := usageTotalTokens(state.finalUsage)
	if measured <= 0 {
		measured = o.estimateEffectiveHistoryTokens(context.Background(), HistoryLoadInput{ConvID: req.ConversationID})
	}
	o.triggerAutoCompactionIfNeeded(req.UserID, req.ConversationID, measured, state.lastMainSnapshot, state.finalAssistant, state.lastAssistantMsgID)
}

// triggerAutoCompactionIfNeeded 主循环阈值/开关检查后启动后台压缩。
func (o *Orchestrator) triggerAutoCompactionIfNeeded(userID, convID string, measured int, snap *compactionSnapshot, final *llm.Message, throughMsgID string) {
	o.triggerAutoCompactionWithThreshold(userID, convID, measured, snap, final, throughMsgID, o.compactionThreshold)
}

// triggerAutoCompactionWithThreshold 按指定阈值启动后台压缩（主循环传主阈值）。
func (o *Orchestrator) triggerAutoCompactionWithThreshold(userID, convID string, measured int, snap *compactionSnapshot, final *llm.Message, throughMsgID string, threshold int) {
	if o.compRepo == nil || o.compactionThreshold <= 0 || o.compactionDisabled || o.subMsgRepo == nil || snap == nil || final == nil {
		return
	}
	if threshold <= 0 {
		threshold = o.compactionThreshold
	}
	if measured <= 0 || measured < threshold {
		return
	}
	if o.autoCompactionCoolingDown(convID) {
		logging.S().Warnf("[compaction] auto skip: conv=%s cooldown", convID)
		return
	}
	o.startAutoCompaction(userID, convID, measured, snap, final, throughMsgID, threshold)
}

// workerCompactionThreshold 返回 worker 续跑前同步压缩阈值；主自动压缩关闭或后台任务关闭时返回 0。
func (o *Orchestrator) workerCompactionThreshold() int {
	if o.compactionThreshold <= 0 || o.compactionDisabled {
		return 0
	}
	if o.subAgentCompactionThreshold > 0 {
		return o.subAgentCompactionThreshold
	}
	return o.compactionThreshold
}

// estimateWorkerPromptTokens 粗估一次 worker 请求的 prompt tokens（历史 + system prompt + 工具定义），
// 供续跑前判断是否需要同步压缩；口径复用 compaction 的 estimateTokens。
func estimateWorkerPromptTokens(msgs []llm.Message, systemPrompt string, tools []llm.ToolDefinition) int {
	total := estimateTokens(renderLLMMessagesForEstimate(msgs)) + estimateTokens(systemPrompt)
	if len(tools) > 0 {
		b, err := json.Marshal(tools)
		if err != nil {
			logging.L().Error("[compaction] worker resume: marshal tools for estimate failed", zap.Error(err))
		} else {
			total += estimateTokens(string(b))
		}
	}
	return total
}

// maybeCompactWorkerResumeHistory — worker 带 task_id 续跑前，若加载的历史（含 system/tools）
// 仍超过 worker 压缩阈值，先同步压缩并重载 checkpoint，避免整段旧历史重放。
// 压缩失败/锁忙/冷却中降级为原历史继续（不阻塞续跑）。
func (o *Orchestrator) maybeCompactWorkerResumeHistory(ctx context.Context, userID, convID, systemPrompt string, tools []llm.ToolDefinition, loaded HistoryLoadResult) HistoryLoadResult {
	threshold := o.workerCompactionThreshold()
	if threshold <= 0 || o.compRepo == nil || o.subMsgRepo == nil {
		return loaded
	}
	if estimateWorkerPromptTokens(loaded.Messages, systemPrompt, tools) < threshold {
		return loaded
	}
	if o.autoCompactionCoolingDown(convID) {
		logging.S().Warnf("[compaction] worker resume skip: conv=%s cooldown", convID)
		return loaded
	}
	o.initCompactionRuntime()
	lockCtx, cancelLock := context.WithTimeout(ctx, 30*time.Second)
	acquired := o.compactionLocks.acquireBlocking(lockCtx, convID)
	cancelLock()
	if !acquired {
		logging.S().Warnf("[compaction] worker resume skip: conv=%s compaction lock busy", convID)
		return loaded
	}
	defer o.compactionLocks.release(convID)
	// 等锁期间别的压缩可能刚失败并写入冷却，拿到锁后必须复查。
	if o.autoCompactionCoolingDown(convID) {
		logging.S().Warnf("[compaction] worker resume skip: conv=%s cooldown (after lock)", convID)
		return loaded
	}
	runCtx := llmcost.DetachTurnAnchor(ctx)
	runCtx, cancelRun := context.WithTimeout(runCtx, o.compactionTimeoutOr())
	defer cancelRun()
	// 父 ctx 可能已带主循环的 re_act_loop scenario；显式覆盖为 compaction + 子会话费用归属。
	runCtx = llmcost.WithScenario(runCtx, llmcost.SubCompaction, llmcost.ScenarioSpec{
		UserID: userID,
		ConvID: convID,
	})
	select {
	case o.compactionSem <- struct{}{}:
	case <-runCtx.Done():
		logging.L().Warn(fmt.Sprintf("[compaction] worker resume skip: conv=%s wait semaphore", convID), zap.Error(runCtx.Err()))
		return loaded
	}
	defer func() { <-o.compactionSem }()
	start := time.Now()
	thinking, effort := o.workerThinkingConfig()
	job := compactionJob{
		userID:         userID,
		conversationID: convID,
		triggerMode:    model.CompactionTriggerAuto,
		systemPrompt:   systemPrompt,
		tools:          tools,
		client:         o.flashClient,
		thinking:       thinking,
		effort:         effort,
		autoThreshold:  threshold,
	}
	comp, err := o.executeCompaction(runCtx, job)
	if err != nil {
		if errors.Is(err, service.ErrCompactionBoundaryStale) || errors.Is(err, ErrConversationInactive) {
			logging.L().Warn(fmt.Sprintf("[compaction] worker resume skip: conv=%s reason", convID), zap.Error(err))
			return loaded
		}
		if errors.Is(err, ErrNothingToCompact) || errors.Is(err, ErrAutoCompactionSkip) {
			logging.L().Warn(fmt.Sprintf("[compaction] worker resume skip: conv=%s reason", convID), zap.Error(err))
			return o.reloadWorkerHistory(ctx, convID, loaded)
		}
		o.markAutoCompactionFailed(convID)
		logging.L().Error(fmt.Sprintf("[compaction] worker resume failed: conv=%s elapsed=%v", convID, time.Since(start)), zap.Error(err))
		return loaded
	}
	o.clearAutoCompactionFailure(convID)
	logging.S().Infof("[compaction] worker resume ok: conv=%s id=%s tokens_before=%d tokens_after=%d model=%s elapsed=%v", convID, comp.ID, comp.TokensBefore, comp.TokensAfter, comp.Model, time.Since(start))
	return o.reloadWorkerHistory(ctx, convID, loaded)
}

func (o *Orchestrator) reloadWorkerHistory(ctx context.Context, convID string, fallback HistoryLoadResult) HistoryLoadResult {
	res, err := o.LoadHistory(ctx, HistoryLoadInput{ConvID: convID})
	if err != nil {
		logging.L().Error(fmt.Sprintf("[compaction] worker resume reload history failed: conv=%s", convID), zap.Error(err))
		return fallback
	}
	return res
}

const compactionAutoFailureCooldown = 10 * time.Minute

// autoCompactionCoolingDown — 自动压缩失败后的 per-conv 冷却，避免每轮/每次续跑重复烧大 prompt。
func (o *Orchestrator) autoCompactionCoolingDown(convID string) bool {
	o.compactionFailMu.Lock()
	defer o.compactionFailMu.Unlock()
	until, ok := o.compactionFailUntil[convID]
	if !ok {
		return false
	}
	if !time.Now().Before(until) {
		delete(o.compactionFailUntil, convID)
		return false
	}
	return true
}

func (o *Orchestrator) markAutoCompactionFailed(convID string) {
	cooldown := o.compactionFailCooldown
	if cooldown <= 0 {
		cooldown = compactionAutoFailureCooldown
	}
	o.compactionFailMu.Lock()
	if o.compactionFailUntil == nil {
		o.compactionFailUntil = make(map[string]time.Time)
	}
	o.compactionFailUntil[convID] = time.Now().Add(cooldown)
	o.compactionFailMu.Unlock()
}

func (o *Orchestrator) clearAutoCompactionFailure(convID string) {
	o.compactionFailMu.Lock()
	delete(o.compactionFailUntil, convID)
	o.compactionFailMu.Unlock()
}

// startAutoCompaction 尝试启动后台压缩：per-conv 单飞锁 + 全局信号量 2；被占用直接跳过并记日志。
func (o *Orchestrator) startAutoCompaction(userID, convID string, measuredTokens int, snap *compactionSnapshot, finalAssistant *llm.Message, throughMsgID string, threshold int) {
	if o.compRepo == nil || snap == nil || finalAssistant == nil {
		return
	}
	o.initCompactionRuntime()
	if !o.compactionLocks.tryAcquire(convID) {
		logging.S().Warnf("[compaction] auto skip: conv=%s already compacting", convID)
		return
	}
	// 抢锁与冷却检查之间可能刚有一次失败写入冷却，拿到锁后复查。
	if o.autoCompactionCoolingDown(convID) {
		o.compactionLocks.release(convID)
		logging.S().Warnf("[compaction] auto skip: conv=%s cooldown", convID)
		return
	}
	select {
	case o.compactionSem <- struct{}{}:
	default:
		o.compactionLocks.release(convID)
		logging.S().Warnf("[compaction] auto skip: global concurrency limit reached (conv=%s)", convID)
		return
	}
	o.compactionWG.Add(1)
	go func() {
		defer o.compactionWG.Done()
		defer o.compactionLocks.release(convID)
		defer func() { <-o.compactionSem }()
		ctx, cancel := context.WithTimeout(context.Background(), o.compactionTimeoutOr())
		defer cancel()
		ctx = llmcost.DetachTurnAnchor(ctx)
		ctx = llmcost.WithScenario(ctx, llmcost.SubCompaction, llmcost.ScenarioSpec{
			UserID: userID,
			ConvID: convID,
		})
		start := time.Now()
		job := compactionJob{
			userID:         userID,
			conversationID: convID,
			triggerMode:    model.CompactionTriggerAuto,
			measuredTokens: measuredTokens,
			snapshot:       snap,
			finalAssistant: finalAssistant,
			useWarm:        true,
			throughMsgID:   throughMsgID,
			autoThreshold:  threshold,
		}
		comp, err := o.executeCompaction(ctx, job)
		switch {
		case errors.Is(err, ErrNothingToCompact), errors.Is(err, ErrAutoCompactionSkip),
			errors.Is(err, service.ErrCompactionBoundaryStale), errors.Is(err, ErrConversationInactive):
			logging.L().Warn(fmt.Sprintf("[compaction] auto skip: conv=%s reason", convID), zap.Error(err))
		case err != nil:
			o.markAutoCompactionFailed(convID)
			logging.L().Error(fmt.Sprintf("[compaction] auto failed: conv=%s elapsed=%v", convID, time.Since(start)), zap.Error(err))
		default:
			o.clearAutoCompactionFailure(convID)
			logging.S().Infof("[compaction] auto ok: conv=%s id=%s tokens_before=%d tokens_after=%d model=%s elapsed=%v", convID, comp.ID, comp.TokensBefore, comp.TokensAfter, comp.Model, time.Since(start))
		}
	}()
}

// waitCompactions 等待所有后台压缩结束（测试/优雅退出用）。
func (o *Orchestrator) waitCompactions() { o.compactionWG.Wait() }

func (o *Orchestrator) initCompactionRuntime() {
	if o.compactionLocks == nil {
		o.compactionLocks = newCompactionLockSet()
	}
	if o.compactionSem == nil {
		o.compactionSem = make(chan struct{}, 2)
	}
	if o.compactionKeepTokens <= 0 {
		o.compactionKeepTokens = 15000
	}
	if o.compactionMaxOutput <= 0 {
		o.compactionMaxOutput = 32000
	}
}

func (o *Orchestrator) compactionTimeoutOr() time.Duration {
	if o.compactionTimeout > 0 {
		return o.compactionTimeout
	}
	return 120 * time.Second
}

type compactionJob struct {
	userID         string
	conversationID string
	triggerMode    string // auto | manual
	measuredTokens int

	// 自动 warm 路径：最后一轮主请求快照 + 最终 assistant。
	snapshot       *compactionSnapshot
	finalAssistant *llm.Message
	useWarm        bool

	// 手动/overflow 重建路径：system prompt + (可选)tools/client/params。
	systemPrompt string
	tools        []llm.ToolDefinition
	client       llm.LLMClient
	temperature  *float64
	thinking     *bool
	effort       string

	// overflow：只压缩当前轮 user 之前的历史（beforeMsgID = 当前轮 user 消息 id）。
	beforeMsgID string
	isOverflow  bool
	// throughMsgID — 自动压缩启动时钉死的边界消息 id（已落库最终 assistant）；
	// 非空时只取快照中该消息及之前，防止并发新 user 消息被算进 through/吞掉。
	throughMsgID string
	// autoThreshold — 本次自动压缩使用的阈值（主循环 / worker 不同；<=0 回退 o.compactionThreshold）。
	autoThreshold int
}

// executeCompaction 同步执行一次压缩（调用方负责锁/场景/超时）；返回写入的 compaction 行。
func (o *Orchestrator) executeCompaction(ctx context.Context, job compactionJob) (*model.ConversationCompaction, error) {
	if o.compRepo == nil || o.subMsgRepo == nil {
		return nil, errors.New("compaction: repo not configured (wiring bug)")
	}
	o.initCompactionRuntime()
	// compaction 唯一汇点：所有入口/直接 LLM 调用前统一脱钩本轮锚点并无条件覆盖场景。
	ctx = llmcost.DetachTurnAnchor(ctx)
	ctx = llmcost.WithScenario(ctx, llmcost.SubCompaction, llmcost.ScenarioSpec{
		UserID: job.userID,
		ConvID: job.conversationID,
	})

	rawMsgs, err := o.subMsgRepo.ListRenderableMessages(ctx, job.conversationID)
	if err != nil {
		return nil, fmt.Errorf("compaction: load messages: %w", err)
	}
	snapMsgs := filterRenderableMessages(rawMsgs)
	recent, err := o.compRepo.ListRecentByConversation(ctx, job.conversationID, 5)
	if err != nil {
		return nil, fmt.Errorf("compaction: load recent compactions: %w", err)
	}

	// 找会话级最新合法 prev compaction（through 行物理存在；损坏行跳过）。
	var prev *model.ConversationCompaction
	var prevThrough *model.Message
	recentThroughIDs := make([]string, 0, len(recent))
	for i := range recent {
		recentThroughIDs = append(recentThroughIDs, recent[i].ThroughMsgID)
	}
	recentThroughByID, gerr := o.subMsgRepo.GetByIDsAnyStatus(ctx, recentThroughIDs)
	if gerr != nil {
		return nil, fmt.Errorf("compaction: load prev through messages: %w", gerr)
	}
	for i := range recent {
		comp := &recent[i]
		row := recentThroughByID[comp.ThroughMsgID]
		if row == nil {
			logging.S().Warnf("[compaction] prev compaction %s through %s missing, skip", comp.ID, comp.ThroughMsgID)
			continue
		}
		prev = comp
		prevThrough = row
		break
	}

	// 边界：溢出压缩取当前轮 user 之前；自动压缩按调用方钉死的最终 assistant（防并发新消息把 through 推过去）；
	// 其余（手动）取过滤后最后一条可渲染消息的安全边界。
	limit := len(snapMsgs)
	var throughIdx int
	if job.beforeMsgID != "" {
		beforeRow, gerr := o.subMsgRepo.GetByIDAnyStatus(ctx, job.beforeMsgID)
		if gerr != nil {
			return nil, fmt.Errorf("compaction: load before msg: %w", gerr)
		}
		if beforeRow == nil {
			return nil, ErrNothingToCompact
		}
		limit = 0
		for i := range snapMsgs {
			// 严格早于当前轮 user 消息：beforeRow 晚于该消息才计入
			if msgCoordAfter(beforeRow.CreatedAt, beforeRow.ID, snapMsgs[i].CreatedAt, snapMsgs[i].ID) {
				limit = i + 1
				continue
			}
			break
		}
		if limit <= 0 {
			return nil, ErrNothingToCompact
		}
		throughIdx = safeBoundaryIndex(snapMsgs[:limit])
	} else if job.throughMsgID != "" {
		pinnedIdx := -1
		for i := range snapMsgs {
			if snapMsgs[i].ID == job.throughMsgID {
				pinnedIdx = i
				break
			}
		}
		if pinnedIdx < 0 {
			logging.S().Warnf("[compaction] pinned through %s not in renderable snapshot (conv=%s), skip", job.throughMsgID, job.conversationID)
			return nil, ErrNothingToCompact
		}
		limit = pinnedIdx + 1
		throughIdx = safeBoundaryIndex(snapMsgs[:limit])
	} else {
		throughIdx = safeBoundaryIndex(snapMsgs[:limit])
	}
	if throughIdx < 0 {
		return nil, ErrNothingToCompact
	}
	throughMsg := snapMsgs[throughIdx]
	snapshotUpTo := snapMsgs[:throughIdx+1]

	// prev 与本次 through 比较：未前进 → nothing/跳过；prev 更晚（异常）忽略。
	if prev != nil && prevThrough != nil {
		if prevThrough.ID == throughMsg.ID {
			return nil, ErrNothingToCompact
		}
		if msgCoordAfter(prevThrough.CreatedAt, prevThrough.ID, throughMsg.CreatedAt, throughMsg.ID) {
			prev = nil
			prevThrough = nil
		}
	}
	autoThreshold := job.autoThreshold
	if autoThreshold <= 0 {
		autoThreshold = o.compactionThreshold
	}
	if job.triggerMode == model.CompactionTriggerAuto && !job.isOverflow && prev != nil && prev.TokensAfter >= autoThreshold {
		// 高 TokensAfter 不全量锁死：仅当 prev.through 之后新增可渲染内容达到增长阈值才继续压。
		// 必须按 (created_at, id) 坐标过滤——prevThrough 可能软删/隐藏不在 snapMsgs 中。
		growthThreshold := max(o.compactionKeepTokens, autoThreshold/4)
		var added []model.Message
		// snapshotUpTo 以本次 through 结尾（全序前缀），按 prevThrough 坐标过滤即 (prev.through, through]。
		for i := range snapshotUpTo {
			m := &snapshotUpTo[i]
			if !msgCoordAfter(m.CreatedAt, m.ID, prevThrough.CreatedAt, prevThrough.ID) {
				continue
			}
			added = append(added, *m)
		}
		addedTokens := estimateTokens(renderLLMMessagesForEstimate(BuildMessagesForSummary(added)))
		if addedTokens < growthThreshold {
			logging.S().Warnf("[compaction] auto skip: latest tokens_after=%d >= threshold=%d, new_tokens=%d < growth_threshold=%d (conv=%s)", prev.TokensAfter, autoThreshold, addedTokens, growthThreshold, job.conversationID)
			return nil, ErrAutoCompactionSkip
		}
		logging.S().Infof("[compaction] auto proceed: latest tokens_after=%d >= threshold=%d, new_tokens=%d >= growth_threshold=%d (conv=%s)", prev.TokensAfter, autoThreshold, addedTokens, growthThreshold, job.conversationID)
	}

	// 手动无需压缩判定：有效历史估算 <= keep_tokens。
	effectiveHistory, err := o.buildEffectiveHistoryMessages(ctx, job.conversationID, prev, prevThrough, throughMsg, snapshotUpTo)
	if err != nil {
		return nil, err
	}
	effectiveRendered := renderLLMMessagesForEstimate(effectiveHistory)
	estimatedBefore := estimateTokens(effectiveRendered)
	if job.triggerMode == model.CompactionTriggerManual && estimatedBefore <= o.compactionKeepTokens {
		return nil, ErrNothingToCompact
	}
	tokensBefore := job.measuredTokens
	if tokensBefore <= 0 {
		tokensBefore = estimatedBefore
	}

	// 尾段候选：旧 tail 原始行（keep_from..prev.through）+ prev.through 之后到本次 through 的消息。
	var candidates []model.Message
	if prev == nil {
		candidates = snapshotUpTo
	} else {
		oldTail, tailErr := o.loadCompactionTail(ctx, prev, prevThrough)
		if tailErr != nil {
			return nil, tailErr
		}
		candidates = append(candidates, oldTail...)
		between, berr := o.subMsgRepo.ListRenderableMessagesBetweenCoords(ctx, job.conversationID,
			prevThrough.CreatedAt, prevThrough.ID, throughMsg.CreatedAt, throughMsg.ID)
		if berr != nil {
			return nil, fmt.Errorf("compaction: load new range: %w", berr)
		}
		for i := range between {
			if msgCoordAfter(between[i].CreatedAt, between[i].ID, prevThrough.CreatedAt, prevThrough.ID) {
				candidates = append(candidates, between[i])
			}
		}
	}
	keepFromID, tail := selectTail(candidates, o.compactionKeepTokens)

	// checkpoint 资源快照：继承 prev + 扫描消息 extra（首次走默认基线并扫描会话起点→through）；损坏的 prev 快照在调 LLM 前失败。
	resourceSnap, resourceRendered, err := o.buildCompactionResourceSnapshot(ctx, job, prev, prevThrough, snapshotUpTo)
	if err != nil {
		return nil, err
	}
	resourceJSON, err := ctxresource.MarshalSnapshot(resourceSnap)
	if err != nil {
		return nil, fmt.Errorf("compaction: marshal resource_extra: %w", err)
	}

	// 摘要请求。
	summary, modelName, err := o.generateCompactionSummary(ctx, job, prev, effectiveHistory)
	if err != nil {
		return nil, err
	}
	summary = stripSummaryWrapping(summary)
	if missing := validateSummaryHeadings(summary); len(missing) > 0 {
		return nil, fmt.Errorf("compaction: summary missing headings: %v", missing)
	}
	if utf8.RuneCountInString(summary) > compactionSummaryMaxRunes {
		logging.S().Infof("[compaction] summary exceeds %d runes, truncating (conv=%s)", compactionSummaryMaxRunes, job.conversationID)
		summary = truncateRunes(summary, compactionSummaryMaxRunes)
	}

	var keepPtr *string
	if keepFromID != "" {
		k := keepFromID
		keepPtr = &k
	}
	// tokens_after 计入 resource_extra 渲染进 system prompt 的部分（避免低估实际上下文）。
	tokensAfter := estimateTokens(summary + renderRecent(tail) + resourceRendered)
	row := &model.ConversationCompaction{
		ConversationID: job.conversationID,
		Summary:        summary,
		ResourceExtra:  &resourceJSON,
		KeepFromMsgID:  keepPtr,
		ThroughMsgID:   throughMsg.ID,
		TriggerMode:    job.triggerMode,
		TokensBefore:   tokensBefore,
		TokensAfter:    tokensAfter,
		Model:          modelName,
	}
	inserted, err := o.compRepo.CreateIfConversationActive(ctx, row)
	if err != nil {
		return nil, err
	}
	if !inserted {
		return nil, ErrConversationInactive
	}
	return row, nil
}

// safeBoundaryIndex 从后往前找安全消息边界（与 service.IsSafeMessageBoundary 共享同一规则）。
func safeBoundaryIndex(msgs []model.Message) int {
	for i := len(msgs) - 1; i >= 0; i-- {
		if service.IsSafeMessageBoundary(&msgs[i]) {
			return i
		}
	}
	return -1
}

// buildEffectiveHistoryMessages 构造有效历史（old checkpoint + 旧 through 之后到新 through 的正常消息）。
func (o *Orchestrator) buildEffectiveHistoryMessages(ctx context.Context, convID string, prev *model.ConversationCompaction, prevThrough *model.Message, throughMsg model.Message, snapshotUpTo []model.Message) ([]llm.Message, error) {
	if prev == nil {
		return BuildMessagesForSummary(snapshotUpTo), nil
	}
	tail, err := o.loadCompactionTail(ctx, prev, prevThrough)
	if err != nil {
		return nil, err
	}
	checkpoint := buildCheckpointMessage(prev, tail)
	rows, err := o.subMsgRepo.ListRenderableMessagesBetweenCoords(ctx, convID,
		prevThrough.CreatedAt, prevThrough.ID, throughMsg.CreatedAt, throughMsg.ID)
	if err != nil {
		return nil, fmt.Errorf("compaction: load new messages: %w", err)
	}
	newRows := make([]model.Message, 0, len(rows))
	for i := range rows {
		if msgCoordAfter(rows[i].CreatedAt, rows[i].ID, prevThrough.CreatedAt, prevThrough.ID) {
			newRows = append(newRows, rows[i])
		}
	}
	converted := BuildMessagesForSummary(filterRenderableMessages(newRows))
	out := make([]llm.Message, 0, 1+len(converted))
	out = append(out, checkpoint)
	out = append(out, converted...)
	return out, nil
}

// renderLLMMessagesForEstimate 把 llm.Message 列表渲染为文本，用于 tokens 估算。
func renderLLMMessagesForEstimate(msgs []llm.Message) string {
	var b strings.Builder
	for _, m := range msgs {
		b.WriteString(m.Content)
		for _, tc := range m.ToolCalls {
			b.WriteString(tc.Function.Name)
			b.WriteString(tc.Function.Arguments)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func (o *Orchestrator) estimateEffectiveHistoryTokens(ctx context.Context, in HistoryLoadInput) int {
	res, err := o.LoadHistory(ctx, in)
	if err != nil {
		logging.L().Error("[compaction] estimate history tokens failed", zap.Error(err))
		return 0
	}
	return estimateTokens(renderLLMMessagesForEstimate(res.Messages))
}

// generateCompactionSummary 构造摘要请求并调用 LLM（含 heading nudge 一次与 overflow 降级阶梯）。
func (o *Orchestrator) generateCompactionSummary(ctx context.Context, job compactionJob, prev *model.ConversationCompaction, effectiveHistory []llm.Message) (summary string, modelName string, err error) {
	update := prev != nil
	instruction := buildSummaryPrompt(update)
	baseReq, client, buildErr := o.buildCompactionSummaryRequest(job, update, instruction, effectiveHistory)
	if buildErr != nil {
		return "", "", buildErr
	}
	if client == nil || baseReq == nil {
		return "", "", errors.New("compaction: summary client not configured")
	}
	maxOut := o.compactionMaxOutput
	if maxOut <= 0 {
		maxOut = 32000
	}
	baseReq.MaxTokens = &maxOut

	call := func(req *llm.ChatRequest) (llm.Message, error) {
		return client.ChatSync(ctx, req)
	}

	// overflow 时逐级降级：0.85 → 0.70 → 0.50 → 0.35，每级一次，仍失败放弃不落行。
	ratios := []float64{0.85, 0.70, 0.50, 0.35}
	req := baseReq
	for attempt := 0; attempt < 2; attempt++ {
		resp, callErr := call(req)
		if callErr != nil && llm.IsContextOverflowError(callErr) {
			logging.L().Warn("[compaction] summary request overflow, degrading history",
				zap.String("conv", job.conversationID), zap.Error(callErr))
			var lastErr error = callErr
			for _, ratio := range ratios {
				degraded := degradeSummaryRequest(baseReq, ratio)
				resp, callErr = call(degraded)
				if callErr == nil {
					lastErr = nil
					break
				}
				if !llm.IsContextOverflowError(callErr) {
					return "", "", fmt.Errorf("compaction summary: %w", callErr)
				}
				lastErr = callErr
			}
			if lastErr != nil {
				return "", "", fmt.Errorf("compaction summary overflow after degrade: %w", lastErr)
			}
		} else if callErr != nil {
			return "", "", fmt.Errorf("compaction summary: %w", callErr)
		}
		modelName = client.ModelName()
		if vErr := validateCompactionSummaryResponse(&resp); vErr != nil {
			// 对齐 opencode：输出被 length 截断直接判失败（不 nudge 重试），避免再烧一次大 prompt。
			if errors.Is(vErr, errSummaryTruncated) {
				return "", "", fmt.Errorf("compaction summary invalid: %w", vErr)
			}
			if attempt == 0 {
				logging.L().Warn("[compaction] summary invalid, nudging once",
					zap.String("conv", job.conversationID), zap.Error(vErr))
				nudged := cloneChatRequestForSummary(req)
				if strings.TrimSpace(resp.Content) != "" {
					nudged.Messages = append(nudged.Messages, llm.Message{Role: "assistant", Content: resp.Content})
				}
				nudged.Messages = append(nudged.Messages, llm.Message{Role: "user", Content: buildSummaryNudgePrompt(vErr)})
				req = nudged
				continue
			}
			return "", "", fmt.Errorf("compaction summary invalid after nudge: %w", vErr)
		}
		return resp.Content, modelName, nil
	}
	return "", "", errors.New("compaction summary: exhausted attempts")
}

// normalizeCompactionSnapshotUser 把自动快照里当前轮 user 消息从带资源区的 XMLContext
// 替换为 SimpleUserContent 口径 `[时间] 原文`，与手动/overflow 路径（BuildMessagesForFlash）打平。
func normalizeCompactionSnapshotUser(msgs []llm.Message, snap *compactionSnapshot) {
	if snap == nil || snap.CurrentUserText == "" {
		return
	}
	if snap.CurrentUserIdx >= 0 && snap.CurrentUserIdx < len(msgs) {
		msgs[snap.CurrentUserIdx].Content = snap.CurrentUserText
	}
}

func (o *Orchestrator) buildCompactionSummaryRequest(job compactionJob, update bool, instruction string, effectiveHistory []llm.Message) (*llm.ChatRequest, llm.LLMClient, error) {
	if job.snapshot != nil && job.useWarm {
		snap := job.snapshot
		msgs := cloneMessages(snap.Messages)
		normalizeCompactionSnapshotUser(msgs, snap)
		if job.finalAssistant != nil {
			msgs = append(msgs, summaryAssistantMessage(job.finalAssistant))
		}
		msgs = append(msgs, llm.Message{Role: "user", Content: instruction})
		req := &llm.ChatRequest{
			SystemPrompt: snap.SystemPrompt,
			Messages:     msgs,
			Tools:        cloneTools(snap.Tools),
			Temperature:  cloneFloatPtr(snap.Temperature),
			Thinking:     cloneBoolPtr(snap.Thinking),
			Effort:       snap.Effort,
			UserID:       job.userID,
		}
		return req, snap.Client, nil
	}
	client := job.client
	if client == nil {
		client = o.flashClient
	}
	// 手动/overflow：effectiveHistory 已经 BuildMessagesForFlash 简化（历史/当前 user 均为 `[时间] 原文`），
	// 无需再做资源区剥离；与自动快照归一化口径一致。
	msgs := cloneMessages(effectiveHistory)
	msgs = append(msgs, llm.Message{Role: "user", Content: instruction})
	req := &llm.ChatRequest{
		SystemPrompt: job.systemPrompt,
		Messages:     msgs,
		Tools:        cloneTools(job.tools),
		Temperature:  cloneFloatPtr(job.temperature),
		Thinking:     cloneBoolPtr(job.thinking),
		Effort:       job.effort,
		UserID:       job.userID,
	}
	return req, client, nil
}

func cloneChatRequestForSummary(req *llm.ChatRequest) *llm.ChatRequest {
	out := *req
	out.Messages = cloneMessages(req.Messages)
	out.Tools = cloneTools(req.Tools)
	out.Temperature = cloneFloatPtr(req.Temperature)
	out.Thinking = cloneBoolPtr(req.Thinking)
	if req.MaxTokens != nil {
		v := *req.MaxTokens
		out.MaxTokens = &v
	}
	return &out
}

// validateCompactionSummaryResponse 校验摘要响应：finish_reason=length/max_tokens、tool_calls、空内容、
// 七段 heading 全含。返回 error 仅作为内部原因（不对外暴露细节）。
func validateCompactionSummaryResponse(resp *llm.Message) error {
	if len(resp.ToolCalls) > 0 {
		return errors.New("summary response contains tool_calls")
	}
	if strings.TrimSpace(resp.Content) == "" {
		return errors.New("summary response is empty")
	}
	if reason := extractFinishReason(resp.ResponseJSON); reason == "length" || reason == "max_tokens" {
		return fmt.Errorf("%w: finish_reason=%s (truncated)", errSummaryTruncated, reason)
	}
	stripped := stripSummaryWrapping(resp.Content)
	if missing := validateSummaryHeadings(stripped); len(missing) > 0 {
		return fmt.Errorf("missing headings: %s", strings.Join(missing, ", "))
	}
	return nil
}

func extractFinishReason(responseJSON *string) string {
	if responseJSON == nil || strings.TrimSpace(*responseJSON) == "" {
		return ""
	}
	var parsed struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal([]byte(*responseJSON), &parsed); err != nil {
		logging.L().Error("[compaction] parse response_json finish_reason failed", zap.Error(err))
		return ""
	}
	if len(parsed.Choices) == 0 {
		return ""
	}
	return parsed.Choices[0].FinishReason
}

func buildSummaryNudgePrompt(reason error) string {
	return fmt.Sprintf("上一次输出不合规（%s）。本轮请直接重新输出完整摘要：不要调用任何工具，不要使用代码围栏或包装 tag；必须包含以下七个二级标题（英文逐字一致）：%s。",
		reason.Error(), strings.Join(requiredSummaryHeadings, " / "))
}

// degradeSummaryRequest 摘要请求 overflow 时的确定性降级（0.85/0.70/0.50/0.35）：
// 0.85 截旧 tool 输出头尾 2000；0.70 再去 tools；0.50 去旧 tool 输出；0.35 只留 user/assistant 文本并省略旧 exchange。
// 最新 exchange 与最后一条摘要指令永远保留。
func degradeSummaryRequest(req *llm.ChatRequest, ratio float64) *llm.ChatRequest {
	out := cloneChatRequestForSummary(req)
	if len(out.Messages) == 0 {
		return out
	}
	// 最后一条是摘要指令（user），先拆出来单独保留。
	instruction := out.Messages[len(out.Messages)-1]
	history := cloneMessages(out.Messages[:len(out.Messages)-1])
	if len(history) == 0 {
		out.Messages = []llm.Message{instruction}
		if ratio <= 0.70 {
			out.Tools = nil
		}
		return out
	}
	// 找最后一个 exchange 起点（最后一条 user 在 history 中的位置；若没有则最后一条消息）。
	lastExchangeStart := len(history) - 1
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].Role == "user" {
			lastExchangeStart = i
			break
		}
	}
	inLatest := func(i int) bool { return i >= lastExchangeStart }

	out.Messages = nil
	switch {
	case ratio >= 0.85:
		for i := range history {
			if !inLatest(i) && history[i].Role == "tool" {
				history[i].Content = truncateHeadTail(history[i].Content, 2000)
			}
		}
		out.Messages = append(history, instruction)
	case ratio >= 0.70:
		out.Tools = nil
		for i := range history {
			if history[i].Role == "tool" || history[i].Role == "user" {
				history[i].Content = truncateHeadTail(history[i].Content, 2000)
			}
		}
		out.Messages = append(history, instruction)
	case ratio >= 0.50:
		out.Tools = nil
		for i := range history {
			if !inLatest(i) && history[i].Role == "tool" {
				history[i].Content = "[old tool result omitted]"
			}
		}
		// 进一步丢弃最旧的完整 exchange，直到估算落到目标比例内。
		out.Messages = append(trimOldExchanges(history, lastExchangeStart, out, ratio), instruction)
	default:
		out.Tools = nil
		// 只留 user/assistant 文本（tool 全丢），再省略旧 exchange。
		kept := make([]llm.Message, 0, len(history))
		for i := range history {
			if history[i].Role == "tool" {
				continue
			}
			history[i].ToolCalls = nil
			kept = append(kept, history[i])
		}
		newLast := 0
		for i := len(kept) - 1; i >= 0; i-- {
			if kept[i].Role == "user" {
				newLast = i
				break
			}
		}
		out.Messages = append(trimOldExchanges(kept, newLast, out, ratio), instruction)
	}
	return out
}

func truncateHeadTail(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes*2 {
		return s
	}
	head := string(runes[:maxRunes])
	tail := string(runes[len(runes)-maxRunes:])
	return head + fmt.Sprintf("\n...[truncated %d chars]...\n", len(runes)-2*maxRunes) + tail
}

// trimOldExchanges 从新到旧保留 exchange，直到估算 tokens <= 目标比例；最新 exchange 永远保留。
func trimOldExchanges(history []llm.Message, lastExchangeStart int, req *llm.ChatRequest, ratio float64) []llm.Message {
	// 原始估算按当前 out（含未裁剪前？用 history 原始估算目标）。
	totalOriginal := estimateTokens(renderLLMMessagesForEstimate(history))
	if totalOriginal <= 0 {
		return history
	}
	target := int(float64(totalOriginal) * ratio)
	if target < 1 {
		target = 1
	}
	// 找 exchange 边界。
	starts := make([]int, 0)
	for i := range history {
		if history[i].Role == "user" {
			starts = append(starts, i)
		}
	}
	if len(starts) == 0 {
		return history
	}
	// 从新到旧积累。
	keepFrom := starts[len(starts)-1]
	acc := estimateTokens(renderLLMMessagesForEstimate(history[keepFrom:]))
	for i := len(starts) - 2; i >= 0; i-- {
		start := starts[i]
		end := keepFrom
		t := estimateTokens(renderLLMMessagesForEstimate(history[start:end]))
		if acc+t > target {
			break
		}
		acc += t
		keepFrom = start
	}
	// 最新 exchange 必须保留（即使单独超过 target）。
	if lastExchangeStart >= 0 && keepFrom > lastExchangeStart {
		keepFrom = lastExchangeStart
	}
	return history[keepFrom:]
}
