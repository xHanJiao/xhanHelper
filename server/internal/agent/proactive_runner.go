package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"xhan-helper/internal/config"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/llmcost"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/proactive"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

// ProactiveAttemptOptions — 主动 worker 一次 attempt 的运行选项。
type ProactiveAttemptOptions struct {
	// ClientTools — 客户端 execute 请求体的 client_tools（服务端任务为 nil）。
	ClientTools []ClientTool
	// Emit — 转发给客户端的事件回调（仅 client_tool_call 会外发；nil=服务端任务）。
	Emit func(*llm.StreamEvent) bool
	// ClientDisconnected — 客户端流是否已断（断流保险分流用；服务端任务为 nil）。
	ClientDisconnected func() bool
	// Now — 时钟注入（测试用；nil=time.Now）。
	Now func() time.Time
}

type proactiveDecision struct {
	state             string // done | need_user | failed | retry
	errCode           string
	errorText         string
	summary           string
	artifacts         []model.ProactiveArtifact
	retryNext         time.Time
	retryReason       string
	deliveryKind      string
	deliveryTitle     string
	deliveryBody      string
	deliveryCardTitle string
	deliveryCardBody  string
	question          string
	refKey            *string
	grantableDeny     []string
}

type proactiveAttemptState struct {
	decision      *proactiveDecision
	refusals      []model.ProactiveRefusal
	refusalKeys   map[string]bool
	durableIssued bool
}

func (s *proactiveAttemptState) recordRefusal(r model.ProactiveRefusal) {
	key := fmt.Sprintf("%v|%s", r.Grantable, r.Display())
	if s.refusalKeys == nil {
		s.refusalKeys = make(map[string]bool)
	}
	if s.refusalKeys[key] {
		return
	}
	s.refusalKeys[key] = true
	s.refusals = append(s.refusals, r)
}

func (s *proactiveAttemptState) grantableDenied() []string {
	set := make(map[string]bool)
	for _, r := range s.refusals {
		if r.Grantable && r.Display() != "" {
			set[r.Display()] = true
		}
	}
	out := make([]string, 0, len(set))
	for d := range set {
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

func (o *Orchestrator) proactiveNow(opts ProactiveAttemptOptions) time.Time {
	if opts.Now != nil {
		return opts.Now().UTC()
	}
	return time.Now().UTC()
}

func (o *Orchestrator) proactiveAttemptTimeout() time.Duration {
	s := o.proactiveCfg.RunTimeoutSeconds
	if s <= 0 {
		s = 1800
	}
	return time.Duration(s) * time.Second
}

func (o *Orchestrator) proactiveDeliveryTTL() time.Duration {
	d := o.proactiveCfg.DeliveryTTLDays
	if d <= 0 {
		d = 7
	}
	return time.Duration(d) * 24 * time.Hour
}

func (o *Orchestrator) proactiveRetryDelay() time.Duration {
	s := o.proactiveCfg.ClientRetryDelaySeconds
	if s <= 0 {
		s = 30
	}
	return time.Duration(s) * time.Second
}

func (o *Orchestrator) proactiveMaxIterations() int {
	n := o.proactiveCfg.MaxIterations
	if n <= 0 {
		n = 100
	}
	return n
}

// RunProactiveWorker 执行主动任务 run 的一次 attempt（调用前 run 必须已被 claim 为 running、attempt_count 已 +1）。
func (o *Orchestrator) RunProactiveWorker(ctx context.Context, run *model.ProactiveRun, opts ProactiveAttemptOptions) (retErr error) {
	if o.proactiveRepo == nil {
		return fmt.Errorf("proactive repo not configured (wiring bug)")
	}
	if run == nil {
		return fmt.Errorf("run is nil")
	}
	snap, err := run.ParseSnapshot()
	if err != nil || snap == nil {
		return o.finalizeProactiveSimple(run, model.ProactiveRunFailed, "invalid_snapshot", nil)
	}
	if opts.Now == nil && run.StartedAt != nil {
		startedAt := *run.StartedAt
		opts.Now = func() time.Time { return startedAt }
	}
	nowFn := func() time.Time { return o.proactiveNow(opts) }

	defer func() {
		if p := recover(); p != nil {
			logging.L().Error("[proactive] worker panic recovered",
				zap.String("run_id", shortRunID(run.ID)),
				zap.String("panic_type", fmt.Sprintf("%T", p)))
			if ferr := o.finalizeProactiveSimple(run, model.ProactiveRunFailed, "panic", nil); ferr != nil {
				logging.L().Error("[proactive] finalize after panic failed", zap.String("run_id", shortRunID(run.ID)), zap.Error(ferr))
			}
			retErr = fmt.Errorf("proactive worker panic: %v", p)
		}
	}()

	isReflection := run.Trigger == model.ProactiveTriggerReflection && snap.Origin == model.ProactiveOriginReflection
	reflectionCfg := o.reflectionConfig()
	maxIter := o.proactiveMaxIterations()
	timeout := o.proactiveAttemptTimeout()
	timeoutSecs := int(timeout.Seconds())
	var systemPrompt, finishPrompt string
	if isReflection {
		maxIter = reflectionCfg.MaxIterations
		timeoutSecs = reflectionCfg.RunTimeoutSeconds
		systemPrompt = buildReflectionWorkerSystemPrompt(maxIter, timeoutSecs, reflectionCfg.FollowUpSoftDays, reflectionCfg.FollowUpHardDays)
		finishPrompt = proactiveReflectionForcedFinishPrompt
	} else {
		systemPrompt = buildProactiveWorkerSystemPrompt(maxIter, timeoutSecs)
		finishPrompt = proactiveForcedFinishPrompt
	}

	var ts *proactiveToolset
	if isReflection {
		ts, err = buildReflectionToolset(&snap.Grant, opts.ClientTools, o.registry, reflectionCfg.MaxResearchSubagents)
	} else {
		ts, err = buildProactiveToolset(&snap.Grant, opts.ClientTools, o.registry)
	}
	if err != nil {
		logging.L().Warn("[proactive] build toolset failed", zap.String("run_id", shortRunID(run.ID)), zap.Error(err))
		if ferr := o.finalizeProactiveSimple(run, model.ProactiveRunFailed, "client_tools_missing", nil); ferr != nil {
			return ferr
		}
		return nil
	}

	convID := ""
	reused := false
	if run.WorkerConvID != "" && run.AttemptCount > 1 {
		if conv, cerr := o.subConvRepo.FindByID(ctx, run.WorkerConvID); cerr != nil {
			logging.L().Error("[proactive] find worker conv failed", zap.String("run_id", shortRunID(run.ID)), zap.Error(cerr))
		} else if conv != nil && conv.Hidden && conv.UserID == run.UserID {
			convID = conv.ID
			reused = true
		}
	}
	if convID == "" {
		extraJSON, xerr := json.Marshal(&model.ConversationExtra{
			SubAgentType: "proactive_worker",
			WorkerTools:  []string{},
		})
		if xerr != nil {
			logging.L().Error("[proactive] marshal hidden conv extra failed", zap.String("run_id", shortRunID(run.ID)), zap.Error(xerr))
			extraJSON = []byte("{}")
		}
		title := snap.TaskName
		if utf8.RuneCountInString(title) > 40 {
			title = string([]rune(title)[:40])
		}
		conv := &model.Conversation{
			ID:     uuid.NewString(),
			UserID: run.UserID,
			Title:  "主动任务 · " + title,
			Hidden: true,
			Mode:   model.ConvModeWork,
			Extra:  string(extraJSON),
		}
		// 建会话/写回不受客户端断流取消影响（极早断流也必须能进入 MiniReAct 后走断流保险）
		setupCtx, setupCancel := context.WithTimeout(context.Background(), 15*time.Second)
		cerr := o.subConvRepo.Create(setupCtx, conv)
		if cerr == nil {
			run.WorkerConvID = conv.ID
			if uerr := o.proactiveRepo.SetRunWorkerConv(setupCtx, run.ID, conv.ID); uerr != nil {
				logging.L().Error("[proactive] set run worker_conv_id failed", zap.String("run_id", shortRunID(run.ID)), zap.Error(uerr))
			}
		}
		setupCancel()
		if cerr != nil {
			logging.L().Error("[proactive] create hidden worker conv failed", zap.String("run_id", shortRunID(run.ID)), zap.Error(cerr))
			if ferr := o.finalizeProactiveSimple(run, model.ProactiveRunFailed, "worker_conv_create_failed", nil); ferr != nil {
				return ferr
			}
			return nil
		}
		convID = conv.ID
	}

	var initialMsgs []llm.Message
	if reused {
		loadCtx, loadCancel := context.WithTimeout(context.Background(), 30*time.Second)
		loaded, lerr := o.LoadHistory(loadCtx, HistoryLoadInput{ConvID: convID})
		if lerr != nil {
			loadCancel()
			logging.L().Error("[proactive] load worker history error", zap.String("run_id", shortRunID(run.ID)), zap.Error(lerr))
			if ferr := o.finalizeProactiveSimple(run, model.ProactiveRunFailed, "history_load_failed", nil); ferr != nil {
				return ferr
			}
			return nil
		}
		loaded = o.maybeCompactWorkerResumeHistory(loadCtx, run.UserID, convID, systemPrompt, ts.defs, loaded)
		loadCancel()
		initialMsgs = loaded.Messages
	}

	var brief string
	if isReflection {
		bref, berr := o.buildReflectionBrief(ctx, run.UserID, nowFn(), reflectionCfg)
		if berr != nil {
			logging.L().Error("[proactive] build reflection brief failed", zap.String("run_id", shortRunID(run.ID)), zap.Error(berr))
			if ferr := o.finalizeProactiveSimple(run, model.ProactiveRunFailed, "reflection_context_failed", nil); ferr != nil {
				return ferr
			}
			return nil
		}
		brief = bref
	} else {
		brief = buildProactiveBrief(run, snap, nowFn())
	}
	msgSink := &subAgentMsgSink{msgRepo: o.subMsgRepo, convID: convID, userID: run.UserID, debugPersistJSON: o.debugPersistJSON, debugSink: o.debugJSONSink}

	subCtx := llmcost.WithScenario(ctx, llmcost.SubSubAgentRun, llmcost.ScenarioSpec{
		UserID: run.UserID,
		ConvID: convID,
		Meta: map[string]interface{}{
			"subagent_type": "proactive_worker",
			"task_id":       run.TaskID,
		},
	})
	if isReflection {
		subCtx = tool.WithReflectionRunState(subCtx, tool.NewReflectionRunState(reflectionCfg.MaxResearchSubagents))
	}
	ownerPrefix := "proactive:"
	if isReflection {
		ownerPrefix = "reflection:"
	}
	owner := ownerPrefix + run.ID

	st := &proactiveAttemptState{}
	nowForDecision := nowFn
	gate := func(tc tool.ToolCall) *tool.Result {
		if tc.Tool == "proactive_finish" {
			return nil
		}
		if isReflection {
			if tc.Tool == "research" && reflectionCfg.MaxResearchSubagents <= 0 {
				refusal := model.ProactiveRefusal{Tool: tc.Tool, Function: tc.Function, Grantable: false}
				st.recordRefusal(refusal)
				return &tool.Result{Success: false, Error: "permission_denied: research 未启用"}
			}
			allowed, refusal := tool.ReflectionAllowsCall(tc.Tool, tc.Function, tc.Args)
			if allowed {
				return nil
			}
			st.recordRefusal(refusal)
			logging.L().Info("[proactive] reflection tool denied",
				zap.String("run_id", shortRunID(run.ID)),
				zap.String("tool", tc.Tool),
				zap.String("function", tc.Function))
			return &tool.Result{Success: false, Error: fmt.Sprintf("permission_denied: 工具 %s 未在本次主动发现的只读授权清单内或参数被拒绝。", tc.Tool+"."+tc.Function)}
		}
		allowed, refusal := tool.ProactiveGrantAllowsCall(&snap.Grant, tc.Tool, tc.Function, tc.Args)
		if allowed {
			if isProactiveDurableCall(tc.Tool, tc.Function) {
				st.durableIssued = true
			}
			return nil
		}
		st.recordRefusal(refusal)
		logging.L().Info("[proactive] tool denied",
			zap.String("run_id", shortRunID(run.ID)),
			zap.String("tool", tc.Tool),
			zap.String("function", tc.Function),
			zap.Bool("grantable", refusal.Grantable))
		if refusal.Grantable {
			return &tool.Result{Success: false, Error: fmt.Sprintf("permission_denied: 工具 %s 未在本次任务的授权清单内。如需该能力，请用 proactive_finish(outcome=\"need_user\", need={kind:\"permission\", ...}) 向用户申请授权。", refusal.Display())}
		}
		return &tool.Result{Success: false, Error: fmt.Sprintf("permission_denied: 工具 %s 被禁止或未分类，不能用于主动任务。", tc.Tool+"."+tc.Function)}
	}
	terminalHandler := func(tc tool.ToolCall, logs []ToolCallLog) *tool.Result {
		var dec *proactiveDecision
		var res *tool.Result
		if isReflection {
			vctx, vcancel := context.WithTimeout(context.Background(), 15*time.Second)
			dec, res = decideProactiveReflectionFinish(vctx, tc.Args, run, snap, nowForDecision(), o.proactiveRepo, reflectionCfg)
			vcancel()
		} else {
			dec, res = decideProactiveFinish(tc.Args, run, snap, logs, nowForDecision(), st)
		}
		st.decision = dec
		return res
	}

	emit := func(evt *llm.StreamEvent) bool {
		if opts.Emit == nil {
			return true
		}
		if evt.Type == "client_tool_call" {
			return opts.Emit(evt)
		}
		return true
	}

	thinking, effort := o.workerThinkingConfig()
	react := NewMiniReAct(&MiniReActConfig{
		Client:           o.flashClient,
		Tools:            ts.defs,
		ToolRegistry:     o.registry,
		SystemPrompt:     systemPrompt,
		UserID:           run.UserID,
		ConvID:           convID,
		MaxIterations:    maxIter,
		Caller:           "proactive",
		Thinking:         thinking,
		Effort:           effort,
		FinalRoundPrompt: finishPrompt,
		InitialMessages:  initialMsgs,
		TerminalTool:     "proactive_finish",
		TerminalToolDefs: reflectionTerminalDefs(isReflection),
		TerminalHandler:  terminalHandler,
		ToolGate:         gate,
		SubAgent: SubAgentExt{
			ClientTools:   ts.clientTools,
			ClientBridge:  o.clientBridge,
			AllowedTools:  ts.allowed,
			MsgSink:       msgSink,
			OwnerOverride: owner,
			TurnConvID:    convID,
		},
		OnEvent: emit,
	})

	result, runErr := react.Run(subCtx, brief)

	var logs []ToolCallLog
	if result != nil {
		logs = result.ToolCallLog
	}
	o.cleanupProactiveTabs(opts, run, convID, logs, owner)

	if st.decision != nil {
		return o.applyProactiveDecision(run, snap, st, st.decision, nowFn())
	}
	if runErr == nil {
		dec := &proactiveDecision{state: model.ProactiveRunFailed, errCode: "finish_not_called", errorText: "finish_not_called"}
		st.decision = dec
		return o.applyProactiveDecision(run, snap, st, dec, nowFn())
	}

	timeoutHit := errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(runErr, context.DeadlineExceeded)
	if timeoutHit {
		dec := &proactiveDecision{state: model.ProactiveRunFailed, errCode: "run_timeout", errorText: "run_timeout"}
		st.decision = dec
		return o.applyProactiveDecision(run, snap, st, dec, nowFn())
	}
	disconnected := opts.ClientDisconnected != nil && opts.ClientDisconnected()
	if disconnected {
		durable := st.durableIssued || hasProactiveDurableWrite(logs)
		if durable {
			dec := &proactiveDecision{state: model.ProactiveRunFailed, errCode: "client_disconnected", errorText: "client_disconnected"}
			st.decision = dec
			return o.applyProactiveDecision(run, snap, st, dec, nowFn())
		}
		fctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		requeued, cancelled, rerr := o.proactiveRepo.RequeueClientDisconnected(fctx, run.ID, nowFn(), o.proactiveRetryDelay())
		if rerr != nil {
			if errors.Is(rerr, service.ErrProactiveFinalized) {
				logging.L().Info("[proactive] requeue skipped: already finalized", zap.String("run_id", shortRunID(run.ID)))
				return nil
			}
			logging.L().Error("[proactive] requeue after disconnect failed", zap.String("run_id", shortRunID(run.ID)), zap.Error(rerr))
			return rerr
		}
		if requeued {
			logging.L().Info("[proactive] client disconnected -> pending_client (new conv next attempt)", zap.String("run_id", shortRunID(run.ID)))
		} else if cancelled {
			logging.L().Info("[proactive] client disconnected -> cancelled (task deleted)", zap.String("run_id", shortRunID(run.ID)))
		} else {
			logging.L().Info("[proactive] client disconnected -> failed", zap.String("run_id", shortRunID(run.ID)))
		}
		return nil
	}
	errMsg := truncateRunesStr(runErr.Error(), 500)
	dec := &proactiveDecision{state: model.ProactiveRunFailed, errCode: "worker_error", errorText: errMsg}
	st.decision = dec
	return o.applyProactiveDecision(run, snap, st, dec, nowFn())
}

// decideProactiveFinish 裁决 proactive_finish 参数并生成决策（不写库；由 runner 落库）。
func decideProactiveFinish(rawArgs json.RawMessage, run *model.ProactiveRun, snap *model.ProactiveConfigSnapshot, logs []ToolCallLog, now time.Time, st *proactiveAttemptState) (*proactiveDecision, *tool.Result) {
	invalid := func(detail string) (*proactiveDecision, *tool.Result) {
		dec := &proactiveDecision{state: model.ProactiveRunFailed, errCode: "finish_invalid", errorText: "finish_invalid: " + detail}
		return dec, &tool.Result{Success: false, Error: "invalid proactive_finish: " + detail}
	}
	var a struct {
		Outcome   string                    `json:"outcome"`
		Summary   string                    `json:"summary"`
		CardTitle string                    `json:"card_title"`
		CardBody  string                    `json:"card_body"`
		Artifacts []model.ProactiveArtifact `json:"artifacts"`
		Retry     *struct {
			Reason       string `json:"reason"`
			DelayMinutes *int   `json:"delay_minutes"`
		} `json:"retry"`
		Need *struct {
			Kind     string `json:"kind"`
			Question string `json:"question"`
		} `json:"need"`
		Error string `json:"error"`
	}
	trimmed := bytes.TrimSpace(rawArgs)
	if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&a); err != nil {
			return invalid("参数解析失败: " + truncateRunesStr(err.Error(), 160))
		}
	}
	outcome := strings.TrimSpace(a.Outcome)
	summary := truncateRunesStr(strings.TrimSpace(a.Summary), 2000)
	cardTitle := cleanCardCopy(a.CardTitle, 24)
	cardBody := cleanCardCopy(a.CardBody, 80)
	switch outcome {
	case "done":
		if summary == "" {
			return invalid("done 需要非空 summary")
		}
		artifacts := collectProactiveArtifacts(logs)
		if snap.RequiredOutputs.RequireArtifact != "" {
			found := false
			for _, ar := range artifacts {
				if ar.Type == snap.RequiredOutputs.RequireArtifact {
					found = true
					break
				}
			}
			if !found {
				dec := &proactiveDecision{state: model.ProactiveRunFailed, errCode: "missing_required_artifact", errorText: "missing_required_artifact: 缺少必需产出 " + snap.RequiredOutputs.RequireArtifact}
				return dec, &tool.Result{Success: false, Error: dec.errorText}
			}
		}
		body := summary
		if len(artifacts) > 0 {
			var b strings.Builder
			b.WriteString(summary)
			b.WriteString("\n\n产出：")
			for _, ar := range artifacts {
				fmt.Fprintf(&b, "\n- %s: %s", ar.Type, ar.ID)
			}
			body = b.String()
		}
		dec := &proactiveDecision{
			state:             model.ProactiveRunDone,
			summary:           summary,
			artifacts:         artifacts,
			deliveryKind:      model.ProactiveDeliveryResult,
			deliveryTitle:     deliveryTitleFor(snap.TaskName),
			deliveryBody:      body,
			deliveryCardTitle: cardTitle,
			deliveryCardBody:  cardBody,
		}
		return dec, &tool.Result{Success: true, Data: json.RawMessage(`{"accepted":true}`)}
	case "retry":
		if a.Retry == nil {
			return invalid("retry 需要 retry.reason 与 retry.delay_minutes")
		}
		reason := strings.TrimSpace(a.Retry.Reason)
		if reason == "" {
			return invalid("retry.reason 不能为空")
		}
		if a.Retry.DelayMinutes == nil {
			return invalid("retry.delay_minutes 必填且为整数")
		}
		delay := *a.Retry.DelayMinutes
		if delay < 1 || delay > 1440 {
			return invalid(fmt.Sprintf("retry.delay_minutes 必须在 1..1440（当前 %d）", delay))
		}
		if run.AttemptCount >= run.MaxAttempts {
			dec := &proactiveDecision{state: model.ProactiveRunFailed, errCode: "retry_exhausted", errorText: "retry_exhausted: 已达最大尝试次数"}
			return dec, &tool.Result{Success: false, Error: dec.errorText}
		}
		next := now.Add(time.Duration(delay) * time.Minute)
		if run.DeadlineAt != nil && !next.Before(*run.DeadlineAt) {
			dec := &proactiveDecision{state: model.ProactiveRunFailed, errCode: "retry_exhausted", errorText: "retry_exhausted: 超过截止时间"}
			return dec, &tool.Result{Success: false, Error: dec.errorText}
		}
		if hasProactiveDurableWrite(logs) {
			dec := &proactiveDecision{state: model.ProactiveRunFailed, errCode: "retry_after_write", errorText: "retry_after_write: 已写产物，不允许自动重试"}
			return dec, &tool.Result{Success: false, Error: dec.errorText}
		}
		dec := &proactiveDecision{state: "retry", retryNext: next, retryReason: reason}
		return dec, &tool.Result{Success: true, Data: json.RawMessage(`{"accepted":true}`)}
	case "need_user":
		if summary == "" {
			return invalid("need_user 需要非空 summary（写已有进展）")
		}
		if a.Need == nil {
			return invalid("need_user 需要 need{kind,question}")
		}
		kind := strings.TrimSpace(a.Need.Kind)
		if kind != "info" && kind != "permission" {
			return invalid("need.kind 只能是 info 或 permission")
		}
		question := truncateRunesStr(strings.TrimSpace(a.Need.Question), 1000)
		if question == "" {
			return invalid("need.question 不能为空")
		}
		body := summary + "\n\n" + question
		deliveryKind := model.ProactiveDeliveryQuestion
		var denied []string
		if kind == "permission" {
			deliveryKind = model.ProactiveDeliveryPermission
			denied = st.grantableDenied()
			if len(denied) > 0 {
				body += "\n\n还需要授权："
				for _, d := range denied {
					body += "\n- " + d
				}
			}
		}
		dec := &proactiveDecision{
			state:             model.ProactiveRunNeedUser,
			summary:           summary,
			deliveryKind:      deliveryKind,
			deliveryTitle:     deliveryTitleFor(snap.TaskName),
			deliveryBody:      body,
			deliveryCardTitle: cardTitle,
			deliveryCardBody:  cardBody,
			question:          question,
			grantableDeny:     denied,
		}
		return dec, &tool.Result{Success: true, Data: json.RawMessage(`{"accepted":true}`)}
	case "failed":
		errText := truncateRunesStr(strings.TrimSpace(a.Error), 1000)
		if errText == "" {
			return invalid("failed 需要非空 error")
		}
		dec := &proactiveDecision{state: model.ProactiveRunFailed, errCode: "failed", errorText: errText}
		return dec, &tool.Result{Success: true, Data: json.RawMessage(`{"accepted":true}`)}
	default:
		return invalid(fmt.Sprintf("未知 outcome %q（可选 done/retry/need_user/failed）", outcome))
	}
}

func deliveryTitleFor(taskName string) string {
	t := strings.TrimSpace(taskName)
	if t == "" {
		t = "主动任务"
	}
	if utf8.RuneCountInString(t) > 100 {
		t = string([]rune(t)[:100])
	}
	return t
}

func truncateRunesStr(s string, max int) string {
	if max <= 0 {
		return s
	}
	rs := []rune(s)
	if len(rs) <= max {
		return s
	}
	return string(rs[:max])
}

// cleanCardCopy 清洗通知卡片文案：折叠空白为单空格并截断；空串保持空，由展示层回退旧文案。
func cleanCardCopy(s string, max int) string {
	return truncateRunesStr(strings.Join(strings.Fields(s), " "), max)
}

func marshalRefusals(refusals []model.ProactiveRefusal) string {
	if len(refusals) == 0 {
		return ""
	}
	b, err := json.Marshal(refusals)
	if err != nil {
		logging.L().Error("[proactive] marshal refusals", zap.Error(err))
		return ""
	}
	return string(b)
}

func reflectionTerminalDefs(isReflection bool) []llm.ToolDefinition {
	if !isReflection {
		return nil
	}
	return []llm.ToolDefinition{tool.ProactiveFinishReflectionDefinition()}
}

func (o *Orchestrator) reflectionConfig() config.ProactiveReflectionConfig {
	cfg := o.proactiveCfg.Reflection
	if cfg.MaxIterations <= 0 {
		cfg.MaxIterations = config.ProactiveReflectionDefaultMaxIterations
	}
	if cfg.RunTimeoutSeconds <= 0 {
		cfg.RunTimeoutSeconds = config.ProactiveReflectionDefaultRunTimeoutSeconds
	}
	if cfg.FollowUpSoftDays <= 0 {
		cfg.FollowUpSoftDays = config.ProactiveReflectionDefaultFollowUpSoftDays
	}
	if cfg.FollowUpHardDays <= 0 {
		cfg.FollowUpHardDays = config.ProactiveReflectionDefaultFollowUpHardDays
	}
	if cfg.ResearchMaxIterations <= 0 {
		cfg.ResearchMaxIterations = config.ProactiveReflectionDefaultResearchMaxIterations
	}
	if cfg.ResearchTimeoutSeconds <= 0 {
		cfg.ResearchTimeoutSeconds = config.ProactiveReflectionDefaultResearchTimeoutSeconds
	}
	return cfg
}

func (o *Orchestrator) applyProactiveDecision(run *model.ProactiveRun, snap *model.ProactiveConfigSnapshot, st *proactiveAttemptState, dec *proactiveDecision, now time.Time) error {
	fctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	now = now.UTC()
	refJSON := marshalRefusals(st.refusals)
	isReflection := run.Trigger == model.ProactiveTriggerReflection && snap.Origin == model.ProactiveOriginReflection
	var gate *service.ReflectionFinalizeGate
	if isReflection {
		cfg := o.reflectionConfig()
		maxDeliveries := o.proactiveCfg.Reflection.MaxDeliveriesPerDay
		if maxDeliveries <= 0 {
			maxDeliveries = config.ProactiveReflectionDefaultMaxDeliveriesPerDay
		}
		loc, lerr := proactive.LoadProactiveLocation(snap.Timezone)
		if lerr != nil || loc == nil {
			loc = time.UTC
		}
		gate = &service.ReflectionFinalizeGate{MaxDeliveriesPerDay: maxDeliveries, Location: loc, Now: now}
		_ = cfg
	}
	switch dec.state {
	case "retry":
		state, cancelled, err := o.proactiveRepo.ScheduleRunRetry(fctx, run.ID, now, dec.retryNext, dec.retryReason)
		if err != nil {
			if errors.Is(err, service.ErrProactiveFinalized) {
				logging.L().Info("[proactive] retry skipped: already finalized", zap.String("run_id", shortRunID(run.ID)))
				return nil
			}
			logging.L().Error("[proactive] schedule retry failed", zap.String("run_id", shortRunID(run.ID)), zap.Error(err))
			return err
		}
		code := "retry"
		if cancelled {
			code = "task_deleted"
		}
		logging.L().Info("[proactive] finish retry",
			zap.String("run_id", shortRunID(run.ID)),
			zap.String("next_state", state),
			zap.Int("attempt", run.AttemptCount),
			zap.String("error_code", code))
		return nil
	case model.ProactiveRunSilent:
		opts := service.FinalizeOpts{
			State:          model.ProactiveRunSilent,
			Summary:        dec.summary,
			RefusalsJSON:   refJSON,
			ReflectionGate: gate,
		}
		if err := o.proactiveRepo.FinalizeRun(fctx, run.ID, now, opts); err != nil {
			if errors.Is(err, service.ErrProactiveFinalized) {
				logging.L().Info("[proactive] finalize skipped: already finalized", zap.String("run_id", shortRunID(run.ID)))
				return nil
			}
			logging.L().Error("[proactive] finalize silent run failed", zap.String("run_id", shortRunID(run.ID)), zap.Error(err))
			return err
		}
		code := dec.errCode
		if code == "" {
			code = "silent"
		}
		logging.L().Info("[proactive] finish",
			zap.String("run_id", shortRunID(run.ID)),
			zap.String("state", model.ProactiveRunSilent),
			zap.Int("attempt", run.AttemptCount),
			zap.String("error_code", code))
		return nil
	case model.ProactiveRunDone, model.ProactiveRunNeedUser:
		artJSON := "[]"
		if len(dec.artifacts) > 0 {
			if b, err := json.Marshal(dec.artifacts); err == nil {
				artJSON = string(b)
			} else {
				logging.L().Error("[proactive] marshal artifacts", zap.Error(err))
			}
		}
		deniedJSON := ""
		if len(dec.grantableDeny) > 0 {
			if b, err := json.Marshal(dec.grantableDeny); err == nil {
				deniedJSON = string(b)
			} else {
				logging.L().Error("[proactive] marshal denied list", zap.Error(err))
			}
		}
		opts := service.FinalizeOpts{
			State:              dec.state,
			Summary:            dec.summary,
			ArtifactsJSON:      artJSON,
			RefusalsJSON:       refJSON,
			DeliveryKind:       dec.deliveryKind,
			DeliveryTitle:      dec.deliveryTitle,
			DeliveryBody:       dec.deliveryBody,
			DeliveryCardTitle:  dec.deliveryCardTitle,
			DeliveryCardBody:   dec.deliveryCardBody,
			DeliveryQuestion:   dec.question,
			DeliveryDeniedJSON: deniedJSON,
			DeliveryTTL:        o.proactiveDeliveryTTL(),
			RefKey:             dec.refKey,
			ReflectionGate:     gate,
		}
		if err := o.proactiveRepo.FinalizeRun(fctx, run.ID, now, opts); err != nil {
			if errors.Is(err, service.ErrProactiveFinalized) {
				logging.L().Info("[proactive] finalize skipped: already finalized", zap.String("run_id", shortRunID(run.ID)))
				return nil
			}
			logging.L().Error("[proactive] finalize run failed", zap.String("run_id", shortRunID(run.ID)), zap.Error(err))
			return err
		}
		logging.L().Info("[proactive] finish",
			zap.String("run_id", shortRunID(run.ID)),
			zap.String("state", dec.state),
			zap.Int("attempt", run.AttemptCount))
		return nil
	default:
		opts := service.FinalizeOpts{
			State:          model.ProactiveRunFailed,
			Summary:        dec.summary,
			Error:          dec.errorText,
			RefusalsJSON:   refJSON,
			ReflectionGate: gate,
		}
		if err := o.proactiveRepo.FinalizeRun(fctx, run.ID, now, opts); err != nil {
			if errors.Is(err, service.ErrProactiveFinalized) {
				logging.L().Info("[proactive] finalize skipped: already finalized", zap.String("run_id", shortRunID(run.ID)))
				return nil
			}
			logging.L().Error("[proactive] finalize failed state error", zap.String("run_id", shortRunID(run.ID)), zap.Error(err))
			return err
		}
		logging.L().Info("[proactive] finish",
			zap.String("run_id", shortRunID(run.ID)),
			zap.String("state", model.ProactiveRunFailed),
			zap.Int("attempt", run.AttemptCount),
			zap.String("error_code", dec.errCode))
		return nil
	}
}

func (o *Orchestrator) finalizeProactiveSimple(run *model.ProactiveRun, state, errCode string, st *proactiveAttemptState) error {
	fctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	refJSON := ""
	if st != nil {
		refJSON = marshalRefusals(st.refusals)
	}
	opts := service.FinalizeOpts{State: state, Error: errCode, RefusalsJSON: refJSON}
	if err := o.proactiveRepo.FinalizeRun(fctx, run.ID, o.proactiveNow(ProactiveAttemptOptions{}), opts); err != nil {
		if errors.Is(err, service.ErrProactiveFinalized) {
			return nil
		}
		return err
	}
	logging.L().Info("[proactive] finish",
		zap.String("run_id", shortRunID(run.ID)),
		zap.String("state", state),
		zap.Int("attempt", run.AttemptCount),
		zap.String("error_code", errCode))
	return nil
}

// cleanupProactiveTabs 主动 worker 结束时关闭该 run owner 打开的后台标签（尽力而为）。
func (o *Orchestrator) cleanupProactiveTabs(opts ProactiveAttemptOptions, run *model.ProactiveRun, convID string, logs []ToolCallLog, owner string) {
	if !subAgentOpenedBrowserTabs(logs) || o.clientBridge == nil || opts.Emit == nil {
		return
	}
	timeout := o.subAgentCleanupTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	args, err := json.Marshal(map[string]string{})
	if err != nil {
		logging.L().Error("[proactive] marshal close-tab args failed", zap.String("run_id", shortRunID(run.ID)), zap.Error(err))
		return
	}
	cc := &clientToolCaller{bridge: o.clientBridge, timeout: timeout, projector: o.registry.Projector()}
	res, unavailable := cc.Call(ctx,
		func(evt *llm.StreamEvent) bool { return opts.Emit(evt) },
		func(evt *llm.StreamEvent) { _ = opts.Emit(evt) },
		run.UserID,
		tool.ToolCall{Tool: "browser", Function: "agent_browser_close", Args: args},
		model.ConvModeWork,
		owner, convID, "")
	if unavailable || res == nil || !res.Success {
		logging.L().Warn("[proactive] cleanup browser tabs failed", zap.String("run_id", shortRunID(run.ID)), zap.Bool("unavailable", unavailable))
	}
}

func shortRunID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}
