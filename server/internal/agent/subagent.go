package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"go.uber.org/zap"
	"xhan-helper/internal/config"
	"xhan-helper/internal/idgen"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/llmcost"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

// subAgentFinalRoundPrompt — 子 agent 专用强制收敛轮指令。
// 相比通用版多出"列出未完成事项"，供主任务据此决定是否带 task_id 续跑。
const subAgentFinalRoundPrompt = `[系统] 本轮已达任务的最大步数限制。请不要再调用任何工具，直接输出最终结果。
你必须同时列出：
- 已完成的工作
- 尚未完成/需继续的事项（供主任务决定是否续跑）
如信息已充分，正常给出最终回答即可，不必提及内部限制。`

// subAgentMsgSink — MiniReAct MsgSink 实现：子循环消息完整落库到子会话（可观测/可调试）。
type subAgentMsgSink struct {
	msgRepo          *service.MessageRepo
	convID           string
	userID           string
	debugPersistJSON bool          // debug_persist_json 开启时才异步刷 request_json
	debugSink        DebugJSONSink // request_json 异步落库 sink（NoopDebugJSONSink 兜底）
}

func (s *subAgentMsgSink) create(m *model.Message) error {
	m.IsSubAgent = true // 子会话消息标记：按用户扫描的后台统计/检索聚合统一排除（见 message_repo.go subConversationExclusion）
	if err := s.msgRepo.Create(context.Background(), m); err != nil {
		logging.L().Error(fmt.Sprintf("[subagent] save msg error (conv=%s)", s.convID[:8]), zap.Error(err))
		return err
	}
	return nil
}

func (s *subAgentMsgSink) SaveUserMsg(content string) {
	s.create(&model.Message{
		ID:             idgen.NewMessageID(),
		ConversationID: s.convID,
		UserID:         s.userID,
		Role:           "user",
		Content:        content,
	})
}

func (s *subAgentMsgSink) SaveAssistantMsg(msg llm.Message) {
	m := &model.Message{
		ID:             idgen.NewMessageID(),
		ConversationID: s.convID,
		UserID:         s.userID,
		Role:           "assistant",
		Content:        msg.Content,
	}
	if len(msg.ToolCalls) > 0 {
		b, err := json.Marshal(msg.ToolCalls)
		if err == nil {
			s := string(b)
			m.ToolCallsJSON = &s
		}
	}
	if msg.ReasoningContent != "" {
		rc := msg.ReasoningContent
		m.ReasoningContent = &rc
	}
	if msg.EncryptedContent != "" {
		ec := msg.EncryptedContent
		m.EncryptedContent = &ec
	}
	// token 用量进 Extra（msgDebug「Token 用量」条），request_json 留给异步 sink 刷盘
	if msg.Usage != nil {
		SetUsage(m, msg.Usage)
	}
	m.RequestJSON = msg.RequestJSON
	if err := s.create(m); err != nil {
		return
	}
	// 消息落库成功后才异步刷 request_json（避免对不存在的行做无效 UPDATE），镜像主聊天 saveAssistantMsgWithFlags
	if s.debugPersistJSON && m.RequestJSON != nil {
		s.debugSink.Submit(m.ID, m.RequestJSON)
	}
}

func (s *subAgentMsgSink) SaveToolMsg(toolCallID, content string) {
	tcid := toolCallID
	s.create(&model.Message{
		ID:             idgen.NewMessageID(),
		ConversationID: s.convID,
		UserID:         s.userID,
		Role:           "tool",
		Content:        content,
		ToolCallID:     &tcid,
		IsInternal:     true,
	})
}

// RunSubAgent 实现 tool.SubAgentRunner：创建/复用子会话 → 通用/角色 worker 循环 →
// 结果（含超时/失败的部分成果）格式化为 <worker_result> 返回给 task 工具。
func (o *Orchestrator) RunSubAgent(ctx context.Context, opts *tool.SubAgentRunOptions) *tool.SubAgentRunResult {
	// 步骤 1 — 深度检查（写死 ≤1 层：主会话可派子会话，子会话不可再派）
	depth := 0
	currentID := opts.ParentConvID
	for {
		parent, err := o.subConvRepo.FindByID(ctx, currentID)
		if err != nil || parent == nil || parent.ParentID == nil {
			break
		}
		depth++
		currentID = *parent.ParentID
	}
	if depth >= 1 {
		return &tool.SubAgentRunResult{
			Success: false,
			Error:   "已达到子任务深度限制（1层）。当前会话已是子任务，不可再派生子任务。请直接完成该任务。",
		}
	}

	// 步骤 2 — 获取主会话 UserID
	mainConv, err := o.subConvRepo.FindByID(ctx, opts.ParentConvID)
	if err != nil || mainConv == nil {
		return &tool.SubAgentRunResult{Success: false, Error: "无法获取父会话信息"}
	}
	userID := mainConv.UserID

	// 同一 task_id 先加锁再读/写 Extra：并发续跑不会各自读到旧组、后写覆盖前写。
	var unlockSub func()
	defer func() {
		if unlockSub != nil {
			unlockSub()
		}
	}()

	// 步骤 3 — 解析工具面 / 角色快照 / 预算：
	//   - 续跑（task_id）：先恢复子会话快照（角色）或旧 WorkerTools/SubAgentType（通用），再校验；
	//   - 新建：role 走角色解析与快照，否则 tools/legacy subagent_type 走通用。
	var (
		subConv        *model.Conversation
		reused         bool
		storedExtra    *model.ConversationExtra
		groups         []string
		roleSnapshot   *model.WorkerRoleSnapshot
		workerRoleName string
		budget         model.WorkerBudget
		timeoutDur     time.Duration
	)
	if opts.TaskID != "" {
		unlockSub = o.lockSubAgent(opts.TaskID)
		sub, ferr := o.subConvRepo.FindByID(ctx, opts.TaskID)
		if ferr != nil {
			logging.L().Error(fmt.Sprintf("[worker] task_id=%q 查询子会话失败", opts.TaskID), zap.Error(ferr))
			return &tool.SubAgentRunResult{Success: false, Error: fmt.Sprintf("查询子会话 %q 失败: %v", opts.TaskID, ferr)}
		}
		if sub != nil && sub.UserID == userID && sub.ParentID != nil && *sub.ParentID == opts.ParentConvID {
			extra, eerr := o.subConvRepo.GetExtra(ctx, sub.ID)
			if eerr != nil {
				logging.L().Error(fmt.Sprintf("[worker] task_id=%q 读取子会话扩展失败", opts.TaskID), zap.Error(eerr))
				return &tool.SubAgentRunResult{Success: false, Error: fmt.Sprintf("读取子会话 %q 的扩展信息失败: %v", opts.TaskID, eerr)}
			}
			if extra.WorkerRoleSnapshot != nil {
				snap := *extra.WorkerRoleSnapshot
				normGroups, normWL, verr := tool.ValidateRoleTooling(o.registry, snap.Groups, snap.Whitelist)
				if verr != nil {
					return &tool.SubAgentRunResult{Success: false, Error: fmt.Sprintf("角色配置已过期（快照引用的工具/函数已不可用，请用 worker_role.update_role 修复后重新发起新任务）: %v", verr)}
				}
				if opts.Role != "" && opts.Role != snap.Name {
					return &tool.SubAgentRunResult{Success: false, Error: fmt.Sprintf("续跑不能更换角色（原角色 %q，传入 %q）", snap.Name, opts.Role)}
				}
				if len(opts.Tools) > 0 {
					return &tool.SubAgentRunResult{Success: false, Error: "角色任务续跑不能传 tools（角色工具面由快照固定）"}
				}
				b, dur, berr := o.resolveResumeBudget(opts, extra)
				if berr != nil {
					return &tool.SubAgentRunResult{Success: false, Error: berr.Error()}
				}
				snap.Groups = append([]string{}, normGroups...)
				snap.Whitelist = cloneWhitelist(normWL)
				if strings.TrimSpace(snap.ReasoningEffort) == "" {
					snap.ReasoningEffort = model.WorkerRoleEffortDefault
				}
				roleSnapshot = &snap
				workerRoleName = snap.Name
				groups = normGroups
				budget = b
				timeoutDur = dur
				subConv = sub
				storedExtra = extra
				reused = true
			} else {
				if opts.Role != "" {
					return &tool.SubAgentRunResult{Success: false, Error: "该子会话不是角色任务，不能改为角色续跑（请去掉 task_id 重新发起新任务）"}
				}
				stored, gerr := workerGroupsFromExtra(extra)
				if gerr != nil {
					logging.L().Warn(fmt.Sprintf("[worker] task_id=%q 缺少工具组信息", opts.TaskID), zap.Error(gerr))
					return &tool.SubAgentRunResult{Success: false, Error: fmt.Sprintf("task_id=%q 不可复用：子会话缺少工具组信息（%v）", opts.TaskID, gerr)}
				}
				var requested []string
				if len(opts.Tools) > 0 {
					requested, gerr = normalizeWorkerGroups(opts.Tools)
				} else if opts.SubAgentType != "" {
					requested, gerr = legacyWorkerGroups(opts.SubAgentType)
				}
				if gerr != nil {
					return &tool.SubAgentRunResult{Success: false, Error: gerr.Error()}
				}
				merged, merr := workerGroupsUnion(stored, requested)
				if merr != nil {
					return &tool.SubAgentRunResult{Success: false, Error: merr.Error()}
				}
				b, dur, berr := o.resolveResumeBudget(opts, extra)
				if berr != nil {
					return &tool.SubAgentRunResult{Success: false, Error: berr.Error()}
				}
				groups = merged
				budget = b
				timeoutDur = dur
				subConv = sub
				storedExtra = extra
				reused = true
			}
		}
		if subConv == nil {
			logging.S().Warnf("[worker] task_id=%q 不可复用（不存在/越权/无工具组），报错返回", opts.TaskID)
			return &tool.SubAgentRunResult{
				Success: false,
				Error:   fmt.Sprintf("task_id=%q 不可复用（不存在、不属于当前会话，或没有可用工具组），请去掉 task_id 重新发起新任务", opts.TaskID),
			}
		}
	} else if opts.Role != "" {
		if len(opts.Tools) > 0 {
			return &tool.SubAgentRunResult{Success: false, Error: "role 与 tools 互斥，请只选其一（传 role 时省略 tools）"}
		}
		if opts.SubAgentType != "" {
			return &tool.SubAgentRunResult{Success: false, Error: "subagent_type（旧类型）只能走通用 worker，不能与 role 同时使用"}
		}
		role, rerr := o.findEnabledWorkerRole(ctx, userID, opts.Role)
		if rerr != nil {
			return &tool.SubAgentRunResult{Success: false, Error: rerr.Error()}
		}
		roleGroups, perr := role.RoleGroups()
		if perr != nil {
			return &tool.SubAgentRunResult{Success: false, Error: perr.Error()}
		}
		roleWL, perr := role.RoleWhitelist()
		if perr != nil {
			return &tool.SubAgentRunResult{Success: false, Error: perr.Error()}
		}
		normGroups, normWL, verr := tool.ValidateRoleTooling(o.registry, roleGroups, roleWL)
		if verr != nil {
			return &tool.SubAgentRunResult{Success: false, Error: fmt.Sprintf("角色配置已过期，请用 worker_role.update_role 修复: %v", verr)}
		}
		b, dur, berr := o.resolveNewWorkerBudget(opts, role)
		if berr != nil {
			return &tool.SubAgentRunResult{Success: false, Error: berr.Error()}
		}
		effort := strings.TrimSpace(role.ReasoningEffort)
		if effort == "" {
			effort = model.WorkerRoleEffortDefault
		}
		roleSnapshot = &model.WorkerRoleSnapshot{
			Name:            role.Name,
			Playbook:        role.Playbook,
			Groups:          append([]string{}, normGroups...),
			Whitelist:       cloneWhitelist(normWL),
			ReasoningEffort: effort,
		}
		workerRoleName = role.Name
		groups = normGroups
		budget = b
		timeoutDur = dur
	} else {
		g, gerr := requestedWorkerGroups(opts)
		if gerr != nil {
			return &tool.SubAgentRunResult{Success: false, Error: gerr.Error()}
		}
		b, dur, berr := o.resolveNewWorkerBudget(opts, nil)
		if berr != nil {
			return &tool.SubAgentRunResult{Success: false, Error: berr.Error()}
		}
		groups = g
		budget = b
		timeoutDur = dur
	}

	// 步骤 4 — 客户端与工具定义（在创建子会话之前做完，避免错误路径留下孤儿会话）。
	agentClientTools := toClientTools(opts.ClientTools)
	if roleSnapshot == nil && workerGroupsRequireClient(groups) && len(agentClientTools) == 0 {
		return &tool.SubAgentRunResult{
			Success: false,
			Error:   "任务需要 macOS 客户端（files/browser 组），当前请求未携带客户端工具。请先打开 Mac 客户端再发起该任务。",
		}
	}
	var roleWhitelist map[string][]string
	if roleSnapshot != nil {
		roleWhitelist = roleSnapshot.Whitelist
	}
	ts, terr := buildWorkerToolset(groups, roleWhitelist, agentClientTools, o.registry, roleSnapshot == nil)
	if terr != nil {
		return &tool.SubAgentRunResult{Success: false, Error: terr.Error()}
	}
	if ts.requiresClient && o.clientBridge == nil {
		return &tool.SubAgentRunResult{Success: false, Error: "客户端工具桥未就绪（接线错误），子任务无法执行。请稍后重试。"}
	}

	// 步骤 5 — 新建或更新子会话的工具组/快照/预算。
	budgetCopy := budget
	if subConv == nil {
		extraJSON, merr := json.Marshal(&model.ConversationExtra{
			SubAgentType:       "worker",
			WorkerTools:        groups,
			WorkerRole:         workerRoleName,
			WorkerRoleSnapshot: roleSnapshot,
			WorkerBudget:       &budgetCopy,
		})
		if merr != nil {
			return &tool.SubAgentRunResult{Success: false, Error: fmt.Sprintf("序列化子会话扩展失败: %v", merr)}
		}
		subConv = &model.Conversation{
			ID:       uuid.New().String(),
			UserID:   userID,
			Title:    fmt.Sprintf("%s (worker)", opts.Description),
			ParentID: &opts.ParentConvID,
			Extra:    string(extraJSON),
			Mode:     model.ConvModeWork,
		}
		if cerr := o.subConvRepo.Create(ctx, subConv); cerr != nil {
			return &tool.SubAgentRunResult{Success: false, Error: fmt.Sprintf("创建子会话失败: %v", cerr)}
		}
		unlockSub = o.lockSubAgent(subConv.ID)
	} else if roleSnapshot == nil {
		needUpdate := storedExtra == nil || !slices.Equal(storedExtra.WorkerTools, groups) ||
			storedExtra.WorkerBudget == nil ||
			storedExtra.WorkerBudget.MaxIterations != budget.MaxIterations ||
			storedExtra.WorkerBudget.TimeoutSeconds != budget.TimeoutSeconds
		if needUpdate {
			b := budget
			if uerr := o.subConvRepo.UpdateExtraField(ctx, subConv.ID, func(extra *model.ConversationExtra) {
				extra.SubAgentType = "worker"
				extra.WorkerTools = groups
				extra.WorkerBudget = &b
			}); uerr != nil {
				return &tool.SubAgentRunResult{Success: false, Error: fmt.Sprintf("更新子会话工具组失败: %v", uerr)}
			}
		}
	}

	// 步骤 6 — 构造 worker 循环（MiniReAct）：角色 worker 固定工具面、不下发 expose_tools。
	maxIter := budget.MaxIterations
	if maxIter <= 0 {
		maxIter = o.subAgentMaxIterations
	}
	if maxIter <= 0 {
		maxIter = config.SubAgentDefaultMaxIterations
	}
	timeoutSecs := budget.TimeoutSeconds
	if timeoutSecs <= 0 {
		timeoutSecs = config.SubAgentDefaultTimeoutSeconds
	}
	if timeoutDur <= 0 {
		timeoutDur = time.Duration(timeoutSecs) * time.Second
	}
	var workerSystemPrompt string
	if roleSnapshot != nil {
		workerSystemPrompt = buildWorkerRoleSystemPrompt(roleSnapshot.Playbook, groups, maxIter, timeoutSecs)
	} else {
		workerSystemPrompt = buildWorkerSystemPrompt(groups, maxIter, timeoutSecs)
	}
	// worker 总预算从续跑前同步压缩就开始计时（等锁/压缩都计入 timeout）。
	subCtx, cancel := context.WithTimeout(ctx, timeoutDur)
	defer cancel()
	// 成本中心场景先于加载/续跑压缩历史设置（worker 调用记 main_chat/sub_agent_run，锚点由父 ctx 继承）。
	subCtx = llmcost.WithScenario(subCtx, llmcost.SubSubAgentRun, llmcost.ScenarioSpec{
		UserID: userID,
		ConvID: subConv.ID,
		Meta: map[string]interface{}{
			"subagent_type": "worker",
			"worker_groups": strings.Join(groups, ","),
			"description":   opts.Description,
		},
	})

	// 续跑时走共享历史 loader（compaction checkpoint + 之后消息；无 compaction 用全部正常消息）；
	// 历史（含系统提示/工具定义）仍超 worker 阈值时先同步压缩，避免整段重放。
	var initialMsgs []llm.Message
	if reused {
		loaded, lerr := o.LoadHistory(subCtx, HistoryLoadInput{ConvID: subConv.ID})
		if lerr != nil {
			logging.L().Error(fmt.Sprintf("[worker] load sub-conversation history error (conv=%s)", subConv.ID), zap.Error(lerr))
			return &tool.SubAgentRunResult{Success: false, Error: fmt.Sprintf("加载子会话历史失败: %v", lerr)}
		}
		loaded = o.maybeCompactWorkerResumeHistory(subCtx, userID, subConv.ID, workerSystemPrompt, ts.defs, loaded)
		initialMsgs = loaded.Messages
		logging.L().Info("[worker] resume sub-conversation",
			zap.String("conv_id", subConv.ID),
			zap.Strings("groups", groups),
			zap.String("role", workerRoleName),
			zap.Int("history_msgs", len(initialMsgs)),
			zap.Bool("compaction", loaded.Compaction != nil))
	}
	var enabler *workerEnabler
	if roleSnapshot == nil {
		enabler = newWorkerEnabler(groups, agentClientTools, o.registry)
		enabler.onEnabled = func(newGroups []string) error {
			merged, uerr := workerGroupsUnion(groups, newGroups)
			if uerr != nil {
				return uerr
			}
			if uerr := o.subConvRepo.UpdateExtraField(ctx, subConv.ID, func(extra *model.ConversationExtra) {
				extra.SubAgentType = "worker"
				extra.WorkerTools = merged
			}); uerr != nil {
				return fmt.Errorf("持久化 worker 工具组: %w", uerr)
			}
			groups = merged
			return nil
		}
	}
	msgSink := &subAgentMsgSink{msgRepo: o.subMsgRepo, convID: subConv.ID, userID: userID, debugPersistJSON: o.debugPersistJSON, debugSink: o.debugJSONSink}
	var workerThinking *bool
	var workerEffort string
	if roleSnapshot != nil {
		workerThinking, workerEffort = workerThinkingConfig(roleSnapshot.ReasoningEffort)
	} else {
		workerThinking, workerEffort = o.workerThinkingConfig()
	}
	var enableFn func(groups []string) (*workerToolEnable, error)
	if enabler != nil {
		enableFn = enabler.Enable
	}
	react := NewMiniReAct(&MiniReActConfig{
		Client:           o.flashClient, // worker 固定 Flash
		Tools:            ts.defs,
		ToolRegistry:     o.registry,
		SystemPrompt:     workerSystemPrompt,
		UserID:           userID,
		ConvID:           subConv.ID,
		MaxIterations:    maxIter, // 主循环 maxIter-1 轮 + 1 轮强制收敛（MiniReAct 内置）
		Caller:           "worker",
		Thinking:         workerThinking,
		Effort:           workerEffort,
		FinalRoundPrompt: subAgentFinalRoundPrompt,
		InitialMessages:  initialMsgs,
		SubAgent: SubAgentExt{
			ClientTools:       ts.clientTools,
			ClientBridge:      o.clientBridge,
			ClientToolTimeout: o.clientToolTimeout,
			TurnConvID:        opts.ParentConvID, // 继承父会话 + 父 turn（worker 不新开 turn）
			TurnID:            opts.TurnID,
			AllowedTools:      ts.allowed,
			MsgSink:           msgSink,
			EnableWorkerTools: enableFn,
		},
		OnEvent: o.makeSubAgentForwarder(opts.MainEvents, subConv.ID, opts.Description),
	})

	// 子任务活动面板：start 事件
	if opts.MainEvents != nil {
		o.sendEvent(opts.MainEvents, &llm.StreamEvent{Type: "subagent", Content: subAgentEventJSON(subConv.ID, opts.Description, "start", "", "started")})
	}

	// 子任务结束（completed/timeout/failed 三态）：
	// 1) 发 end 事件；2) 关闭本次循环打开的全部浏览器标签；3) 执行结果写回子会话 Extra。
	var result *MiniReActResult
	endState := "completed"
	endSummary := ""
	defer func() {
		if opts.MainEvents != nil {
			o.sendEvent(opts.MainEvents, &llm.StreamEvent{Type: "subagent", Content: subAgentEventJSON(subConv.ID, opts.Description, "end", endSummary, endState)})
		}
		if o.clientBridge != nil && result != nil && len(result.ToolCallLog) > 0 {
			o.cleanupSubAgentTabs(opts.MainEvents, userID, subConv.ID, opts.ParentConvID, opts.TurnID, result.ToolCallLog)
		}
		var errMsg string
		if err != nil {
			errMsg = err.Error()
		}
		// 父 ctx 取消时仍要写回终态：脱离取消信号，但保留 5s 上限避免永久挂起。
		persistCtx, persistCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer persistCancel()
		if uerr := o.subConvRepo.UpdateExtraField(persistCtx, subConv.ID, func(extra *model.ConversationExtra) {
			extra.SubAgentResult = &model.SubAgentResult{State: endState, Error: errMsg, EndedAt: time.Now()}
		}); uerr != nil {
			logging.L().Error(fmt.Sprintf("[worker] persist result state error (conv=%s)", subConv.ID[:8]), zap.Error(uerr))
		}
	}()

	result, err = react.Run(subCtx, buildWorkerBrief(opts))
	if err == nil {
		endState = "completed"
		// worker 完成后不再自动压缩；仅续跑（task_id）超阈值时在 maybeCompactWorkerResumeHistory 同步压缩。
		text := buildWorkerResult(result.FinalContent, "completed", subConv.ID)
		endSummary = truncateToolResult(text, 200)
		return &tool.SubAgentRunResult{
			Success:   true,
			State:     "completed",
			Text:      text,
			ConvID:    subConv.ID,
			Untrusted: workerLogUsedUntrusted(result.ToolCallLog),
			Writes:    collectWorkerWrites(result.ToolCallLog),
		}
	}

	// 超时/失败部分结果组装（不丢已完成的工作）
	state := "failed"
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(subCtx.Err(), context.DeadlineExceeded) {
		state = "timeout"
	}
	endState = state
	text := buildWorkerResultPartial(result.ToolCallLog, state, subConv.ID)
	endSummary = truncateToolResult(text, 200)
	return &tool.SubAgentRunResult{
		Success:   false,
		State:     state,
		Error:     fmt.Sprintf("子任务%s: %v", state, err),
		Text:      text,
		ConvID:    subConv.ID,
		Untrusted: workerLogUsedUntrusted(result.ToolCallLog),
		Writes:    collectWorkerWrites(result.ToolCallLog),
	}
}

// findEnabledWorkerRole 按 name 查当前用户启用角色；不存在/禁用报错并列出可用角色名。
func (o *Orchestrator) findEnabledWorkerRole(ctx context.Context, userID, name string) (*model.WorkerRole, error) {
	if o.workerRoleRepo == nil {
		panic("[worker] workerRoleRepo is nil (wiring bug)")
	}
	role, err := o.workerRoleRepo.FindByName(ctx, userID, name)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[worker] find role %q failed", name), zap.Error(err))
		return nil, err
	}
	if role != nil && role.Enabled {
		return role, nil
	}
	enabled, lerr := o.workerRoleRepo.ListEnabledByUser(ctx, userID)
	if lerr != nil {
		logging.L().Error("[worker] list enabled roles failed", zap.Error(lerr))
		return nil, fmt.Errorf("角色 %q 不存在或已禁用", name)
	}
	names := make([]string, 0, len(enabled))
	for _, r := range enabled {
		names = append(names, r.Name)
	}
	hint := strings.Join(names, " / ")
	if hint == "" {
		hint = "无启用角色（可用 worker_role.create_role 创建）"
	}
	return nil, fmt.Errorf("角色 %q 不存在或已禁用（可用：%s）", name, hint)
}

// resolveNewWorkerBudget 解析新建任务的预算：task 显式 > 角色默认 > 全局默认；显式/角色值按硬上限校验。
// 返回预算快照（秒/轮次）与实际 timeout duration（全局默认可能为测试注入的亚秒 duration）。
func (o *Orchestrator) resolveNewWorkerBudget(opts *tool.SubAgentRunOptions, role *model.WorkerRole) (model.WorkerBudget, time.Duration, error) {
	maxIterLimit := o.subAgentMaxIterationsLimit
	if maxIterLimit <= 0 {
		maxIterLimit = config.SubAgentDefaultMaxIterationsLimit
	}
	timeoutLimit := o.subAgentTimeoutLimit
	if timeoutLimit <= 0 {
		timeoutLimit = config.SubAgentDefaultTimeoutSecondsLimit
	}
	globalMax := o.subAgentMaxIterations
	if globalMax <= 0 {
		globalMax = config.SubAgentDefaultMaxIterations
	}
	globalDur := o.subAgentTimeout
	if globalDur <= 0 {
		globalDur = config.SubAgentDefaultTimeoutSeconds * time.Second
	}
	globalSecs := int(math.Ceil(globalDur.Seconds()))
	if globalSecs <= 0 {
		globalSecs = config.SubAgentDefaultTimeoutSeconds
	}
	if role != nil {
		if role.MaxIterations > 0 {
			if err := model.ValidateWorkerRoleBudget(role.MaxIterations, 0, maxIterLimit, timeoutLimit); err != nil {
				return model.WorkerBudget{}, 0, fmt.Errorf("角色默认预算无效: %w", err)
			}
		}
		if role.TimeoutSeconds > 0 {
			if err := model.ValidateWorkerRoleBudget(0, role.TimeoutSeconds, maxIterLimit, timeoutLimit); err != nil {
				return model.WorkerBudget{}, 0, fmt.Errorf("角色默认预算无效: %w", err)
			}
		}
	}
	if opts.MaxIterations > 0 {
		if err := model.ValidateWorkerRoleBudget(opts.MaxIterations, 0, maxIterLimit, timeoutLimit); err != nil {
			return model.WorkerBudget{}, 0, err
		}
	}
	if opts.TimeoutSeconds > 0 {
		if err := model.ValidateWorkerRoleBudget(0, opts.TimeoutSeconds, maxIterLimit, timeoutLimit); err != nil {
			return model.WorkerBudget{}, 0, err
		}
	}
	budget := model.WorkerBudget{MaxIterations: globalMax, TimeoutSeconds: globalSecs}
	dur := globalDur
	if role != nil {
		if role.MaxIterations > 0 {
			budget.MaxIterations = role.MaxIterations
		}
		if role.TimeoutSeconds > 0 {
			budget.TimeoutSeconds = role.TimeoutSeconds
			dur = time.Duration(role.TimeoutSeconds) * time.Second
		}
	}
	if opts.MaxIterations > 0 {
		budget.MaxIterations = opts.MaxIterations
	}
	if opts.TimeoutSeconds > 0 {
		budget.TimeoutSeconds = opts.TimeoutSeconds
		dur = time.Duration(opts.TimeoutSeconds) * time.Second
	}
	return budget, dur, nil
}

// resolveResumeBudget 解析续跑预算：已有 WorkerBudget 快照则沿用（不同非零入参报错），
// 旧子会话无快照时按全局默认/task 显式解析（由调用方写入快照）。
func (o *Orchestrator) resolveResumeBudget(opts *tool.SubAgentRunOptions, extra *model.ConversationExtra) (model.WorkerBudget, time.Duration, error) {
	if extra != nil && extra.WorkerBudget != nil {
		b := *extra.WorkerBudget
		if opts.MaxIterations > 0 && opts.MaxIterations != b.MaxIterations {
			return model.WorkerBudget{}, 0, fmt.Errorf("续跑沿用原预算 max_iterations=%d，不能改为 %d", b.MaxIterations, opts.MaxIterations)
		}
		if opts.TimeoutSeconds > 0 && opts.TimeoutSeconds != b.TimeoutSeconds {
			return model.WorkerBudget{}, 0, fmt.Errorf("续跑沿用原预算 timeout_seconds=%d，不能改为 %d", b.TimeoutSeconds, opts.TimeoutSeconds)
		}
		if b.MaxIterations <= 0 {
			b.MaxIterations = config.SubAgentDefaultMaxIterations
		}
		if b.TimeoutSeconds <= 0 {
			b.TimeoutSeconds = config.SubAgentDefaultTimeoutSeconds
		}
		return b, time.Duration(b.TimeoutSeconds) * time.Second, nil
	}
	return o.resolveNewWorkerBudget(opts, nil)
}

func cloneWhitelist(wl map[string][]string) map[string][]string {
	if wl == nil {
		return nil
	}
	out := make(map[string][]string, len(wl))
	for k, v := range wl {
		if v == nil {
			out[k] = nil
			continue
		}
		out[k] = append([]string{}, v...)
	}
	return out
}

// lockSubAgent 获取指定子会话的执行互斥锁并返回解锁函数。
// ponytail: 进程内存锁，条目随子会话数增长（量级小）；需跨进程/实例时
// 升级路径是 DB 行锁或子会话状态机，本期不做。
func (o *Orchestrator) lockSubAgent(convID string) func() {
	actual, _ := o.subAgentLocks.LoadOrStore(convID, &sync.Mutex{})
	m := actual.(*sync.Mutex)
	m.Lock()
	return m.Unlock
}

// toClientTools 将 tool.ClientToolInfo 转换为 agent.ClientTool。
func toClientTools(infos []tool.ClientToolInfo) []ClientTool {
	if len(infos) == 0 {
		return nil
	}
	out := make([]ClientTool, len(infos))
	for i, ct := range infos {
		out[i] = ClientTool{
			ServerName:  ct.ServerName,
			Name:        ct.Name,
			Description: ct.Description,
			Parameters:  ct.Parameters,
			IsReadOnly:  ct.IsReadOnly,
		}
	}
	return out
}

// makeSubAgentForwarder 构造子循环事件 → 主 SSE 的转发器。
// 子任务活动面板（SubagentPanel）专用：统一发 subagent 事件（JSON 含 conv_id/description/
// type/content），客户端按 conv_id 归集；client_tool_call 保持原通道阻塞送达（浏览器指令 +
// ask_user 必须到客户端）。
// 返回 bool：false 仅用于 client_tool_call 转发超时（5s 未送达）——MiniReAct mustSend
// 据此立即失败，不再白等整个客户端工具预算（并行任务高事件率下事件可能因 channel 满被丢）。
// 子循环执行期间主循环阻塞于 wg.Wait，无串台风险。
func (o *Orchestrator) makeSubAgentForwarder(mainEvents chan<- *llm.StreamEvent, convID, description string) func(*llm.StreamEvent) bool {
	if mainEvents == nil {
		// replay/测试场景：无主 SSE，全部丢弃
		return func(*llm.StreamEvent) bool { return true }
	}
	return func(evt *llm.StreamEvent) bool {
		switch evt.Type {
		case "client_tool_call":
			select {
			case mainEvents <- evt:
				return true
			case <-time.After(5 * time.Second):
				logging.S().Infof("[subagent] client_tool_call forward timeout (main SSE full?)")
				return false
			}
		case "status", "tool_call", "tool_result":
			o.sendEvent(mainEvents, &llm.StreamEvent{Type: "subagent", Content: subAgentEventJSON(convID, description, evt.Type, evt.Content, "")})
		case "mini_react:status":
			o.sendEvent(mainEvents, &llm.StreamEvent{Type: "subagent", Content: subAgentEventJSON(convID, description, "status", evt.Content, "")})
		case "mini_react:tool_call", "mini_react:tool_result":
			o.sendEvent(mainEvents, &llm.StreamEvent{Type: "subagent", Content: subAgentEventJSON(convID, description, strings.TrimPrefix(evt.Type, "mini_react:"), evt.Content, "")})
			// mini_react:thought / mini_react:done / mini_react:error → 丢弃（不暴露子循环内部）
		}
		return true
	}
}

// subAgentEvent — 子任务活动面板 SSE 事件。
// type: start | end | status | tool_call | tool_result；start/end 带 state。
type subAgentEvent struct {
	ConvID      string `json:"conv_id"`
	Description string `json:"description"`
	Type        string `json:"type"`
	Content     string `json:"content"`
	State       string `json:"state,omitempty"`
}

func subAgentEventJSON(convID, description, evtType, content, state string) string {
	b, _ := json.Marshal(subAgentEvent{
		ConvID: convID, Description: description,
		Type: evtType, Content: content, State: state,
	})
	return string(b)
}

// summarizeToolCallLog 将子循环工具调用日志组装为摘要文本（超时/失败时回传主 LLM 的部分成果）。
// 每条：tool.function → 成功/失败 + 结果截断 ~500 字符；总预算 ~4000 字符。
func summarizeToolCallLog(logs []ToolCallLog) string {
	if len(logs) == 0 {
		return "（子任务提前结束，尚未产生工具调用结果）"
	}
	const perLine = 500
	const totalBudget = 4000
	var buf strings.Builder
	for i, tc := range logs {
		line := fmt.Sprintf("[%d] %s.%s → ", i+1, tc.Tool, tc.Function)
		if tc.Result != nil && tc.Result.Success {
			line += "成功: " + truncateToolResult(string(tc.Result.Data), perLine)
		} else if tc.Result != nil {
			line += "失败: " + truncateToolResult(tc.Result.Error, perLine)
		} else {
			line += "无结果"
		}
		buf.WriteString(line)
		buf.WriteString("\n")
		if buf.Len() >= totalBudget {
			break
		}
	}
	return truncateToolResult(buf.String(), totalBudget)
}

// subAgentOpenedBrowserTabs 判断子循环是否调用过浏览器 open（无论成功与否）。
// 不能用「open 成功结果里的 tabId」判断：加载失败/被拦截页的结果是 error、无 tabId，
// 但标签已经入池，必须一并清理。
func subAgentOpenedBrowserTabs(logs []ToolCallLog) bool {
	for _, tc := range logs {
		if tc.Tool == "browser" && tc.Function == "agent_browser_open" {
			return true
		}
	}
	return false
}

// cleanupSubAgentTabs 子任务结束时按 owner 批量关闭本次循环打开的浏览器标签。
// 复用客户端工具协议（agent_browser_close 的 owner 语义），一次调用覆盖全部——含加载失败/
// 被拦截页（其结果无 tabId，逐个关闭会漏）。失败（tab 已关/客户端断连）忽略，客户端
// housekeeping 兜底。owner 必须透传（executeClientTool 会写入 payload）。
func (o *Orchestrator) cleanupSubAgentTabs(mainEvents chan<- *llm.StreamEvent, userID string, convID string, turnConvID string, turnID string, logs []ToolCallLog) {
	if !subAgentOpenedBrowserTabs(logs) {
		return
	}
	timeout := o.subAgentCleanupTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	logging.S().Infof("[subagent] cleanup: closing tabs by owner subagent:%s", convID)
	args, _ := json.Marshal(map[string]string{})
	_, _ = o.executeClientTool(ctx, mainEvents, userID, turnConvID, turnID,
		tool.ToolCall{Tool: "browser", Function: "agent_browser_close", Args: args}, model.ConvModeWork, "subagent:"+convID)
}
