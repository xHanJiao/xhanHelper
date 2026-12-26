package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"go.uber.org/zap"
	"xhan-helper/internal/agent"
	"xhan-helper/internal/agent/pipeline"
	"xhan-helper/internal/agent/retrieval"
	"xhan-helper/internal/config"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/monitor"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
	"xhan-helper/internal/view"
)

// resolveAttachments 校验附件归属并解析为可送模型的图片引用。
// 顺序按客户端传来的 attachments 保序（用户看到的缩略图顺序 = 模型看到的顺序）。
// 任一附件不存在或不属于该用户 → 返回 ok=false 并已写出错误响应（防越权引用他人图片）。
func resolveAttachments(c *gin.Context, store *service.ImageStore, userID string, ids []string) ([]llm.ImageRef, []string, bool) {
	if len(ids) == 0 {
		return nil, nil, true
	}
	if store == nil {
		logging.S().Infof("[chat] attachments provided but image store unavailable (user=%s)", userID)
		view.JSONError(c, 500, "服务端未启用图片存储")
		return nil, nil, false
	}

	assets, err := store.Repo().GetByIDsAndUser(c.Request.Context(), ids, userID)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[chat] load attachments error (user=%s, %d ids)", userID, len(ids)), zap.Error(err))
		view.JSONError(c, 500, "加载附件失败")
		return nil, nil, false
	}
	byID := make(map[string]*model.ImageAsset, len(assets))
	for i := range assets {
		byID[assets[i].ID] = &assets[i]
	}
	// 先校验全部归属，避免前面几张图已经上传后才撞到缺失 id 返回 400。
	unique := make([]string, 0, len(ids))
	indexByID := make(map[string]int, len(ids))
	for _, id := range ids {
		if _, ok := indexByID[id]; ok {
			continue
		}
		if byID[id] == nil {
			logging.S().Infof("[chat] attachment not found or not owned (user=%s, id=%s)", userID, id)
			view.JSONError(c, 400, "附件不存在")
			return nil, nil, false
		}
		indexByID[id] = len(unique)
		unique = append(unique, id)
	}

	// file_id 解析有界并行：首次发送时每张图要打一次 Files API，串行会把首个 token 拖到几十秒后。
	ctx := c.Request.Context()
	fileIDs := make([]string, len(unique))
	ok := make([]bool, len(unique))
	sem := make(chan struct{}, service.ImageFileIDConcurrency)
	var wg sync.WaitGroup
	for i, id := range unique {
		wg.Add(1)
		go func(i int, id string, a *model.ImageAsset) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			fileID, err := store.EnsureFileID(ctx, a)
			if err != nil {
				// 单张图送不出去不该阻断整轮对话：跳过并继续
				logging.L().Error(fmt.Sprintf("[chat] ensure file_id for %s failed", id), zap.Error(err))
				return
			}
			fileIDs[i] = fileID
			ok[i] = true
		}(i, id, byID[id])
	}
	wg.Wait()

	refs := make([]llm.ImageRef, 0, len(ids))
	ordered := make([]string, 0, len(ids))
	for _, id := range ids {
		i := indexByID[id]
		if !ok[i] {
			continue
		}
		refs = append(refs, llm.ImageRef{FileID: fileIDs[i]})
		ordered = append(ordered, id)
	}
	return refs, ordered, true
}

// planModeNotice — plan 模式每轮注入的提示（notice 块，仅 LLM 可见，用户不可见）。
// 动态内容绝不放 system prompt（会破坏前缀缓存），全部注入当前 user 消息的 XMLContext。
// 注意：首句必须保留 "当前处于计划模式（只读讨论状态）" 前缀（planNoticeMarker 依赖它做退出提示检测）。
//
// 【只读化（2026-09-15）】计划模式由"纯讨论"改为"读放行、写拦截"：允许只读工具支撑方案讨论，
// 写操作由服务端执行级强制拦截。
// 【缓存修复（2026-12-18）】plan/work 共用同一 system prompt + tools 定义字节，plan 限制收在执行层：
// 只保留主循环固定工具集中的只读函数（重内容工具只在 worker 中，plan 不可用）；模式提示继续走本 notice。
//
// 【降级说明（2026-08-02）】非 coding 场景实测：计划模式讨论完 → 落文档即终点，
// todo 执行追踪用不上。降级为"方案讨论 + 落文档"两段式；plan 工具/conversation_plans
// 表/GET plans API/客户端 todo 列表保留为可选能力（LLM 主动用时仍可用）。
const planModeNotice = `[计划模式] 当前处于计划模式（只读讨论状态）：
- 本模式仅允许只读操作：可使用主循环固定工具集中的只读函数（账单/提醒/计划/事件查询等、日期、计算、raw_content 读取）；macOS 客户端在线时还可读取本地文件（fs 的 glob/grep/read）
- 禁止任何写操作，也不要调用子任务或重内容工具（document / html / web / 检索等只在 worker 中，计划模式不可用）；写操作由服务端强制拦截
- 请基于对话历史、已注入的记忆/画像/上下文与上述只读工具收集信息，进行方案讨论与设计
- 讲清楚：用用户容易理解的方式说明现状、可选做法、推荐与理由、待你拍板的点；不要罗列文件清单或整段贴代码
- 方案将在退出计划模式后整理为文档，本阶段只讨论
- 如用户要求直接执行写操作，请告知用户先退出计划模式`

// planExitNotice — 退出 plan 模式后首条消息注入一次（notice 块，仅 LLM 可见）。
// 降级说明同 planModeNotice：去掉 plan.save 步骤引导，落文档即终点。
const planExitNotice = `[系统] 用户已退出计划模式（只读讨论结束）。若对话中已讨论出方案且用户未放弃：
1. 用 document 工具将方案整理为 markdown 文档（正式产出，便于用户阅读）
// TODO(todo 降级)：原引导含"从方案提取实施步骤 plan.save 保存"，非 coding 场景用不上
2. 询问用户下一步（是否基于方案执行具体操作，或就此结束）
若未讨论出方案或用户已放弃：正常响应用户当前消息`

// planNoticeMarker / planExitNoticeMarker — 注入检测标记（子串匹配）。
const (
	planNoticeMarker     = service.PlanNoticeMarker
	planExitNoticeMarker = service.PlanExitNoticeMarker
)

// maxChatBodyBytes — /api/chat 请求体上限。正常消息 + 客户端工具定义远小于此，只挡超大 body。
const maxChatBodyBytes = 4 << 20

const maxShellAuthorizationEntries = 50

type shellAuthorizationEntry struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	Usage string `json:"usage"`
}

// sanitizeShellAuthField 剥 ANSI/控制字符、换行转空格、trim 并按 rune 截断（保留路径中的普通空格）。
func sanitizeShellAuthField(s string, maxRunes int) string {
	s = ansiEscapeRe.ReplaceAllString(s, "")
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if runes := []rune(s); maxRunes > 0 && len(runes) > maxRunes {
		s = string(runes[:maxRunes])
	}
	return s
}

// buildChatModeNotice 组装 ModeNotice：plan 模式只注入 plan 提示（不注入授权清单）；
// work 模式可按需带「退出计划」提示，后接客户端上报的已授权命令清单。
func buildChatModeNotice(convMode string, hasPlanNotice bool, raw json.RawMessage) string {
	if convMode == model.ConvModePlan {
		return planModeNotice
	}
	notice := ""
	if hasPlanNotice {
		notice = planExitNotice
	}
	if authNotice := buildShellAuthorizationsNotice(raw); authNotice != "" {
		if notice != "" {
			notice += "\n\n"
		}
		notice += authNotice
	}
	return notice
}

// buildShellAuthorizationsNotice 解析客户端上报的已授权命令清单，转成注入当前 user 消息的 notice。
// 字段非法/越界逐条丢弃并日志，不让整个聊天请求失败；所有值转义后再拼 XML。
func buildShellAuthorizationsNotice(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		logging.L().Warn("[chat] shell_authorizations ignored: invalid list", zap.Error(err))
		return ""
	}
	var lines []string
	invalid := 0
	overLimit := 0
	for i, item := range items {
		if i >= maxShellAuthorizationEntries {
			overLimit++
			continue
		}
		var e shellAuthorizationEntry
		if err := json.Unmarshal(item, &e); err != nil {
			invalid++
			continue
		}
		name := sanitizeShellAuthField(e.Name, 50)
		path := sanitizeShellAuthField(e.Path, 1024)
		usage := sanitizeShellAuthField(e.Usage, 500)
		if name == "" || path == "" || !strings.HasPrefix(path, "/") {
			invalid++
			continue
		}
		line := "- " + html.EscapeString(name) + " (`" + html.EscapeString(path) + "`)"
		if usage != "" {
			line += "：" + html.EscapeString(usage)
		}
		lines = append(lines, line)
	}
	if invalid > 0 || overLimit > 0 {
		logging.S().Warnf("[chat] shell_authorizations skipped: invalid=%d over_limit=%d", invalid, overLimit)
	}
	if len(lines) == 0 {
		return ""
	}
	return "<shell_authorized_commands>\n以下命令行工具已由用户授权，可免确认通过 shell.run 执行（请用绝对路径调用）：\n" +
		strings.Join(lines, "\n") + "\n</shell_authorized_commands>"
}

func chat(orch *agent.Orchestrator, cfg *config.Config, convRepo *service.ConversationRepo,
	msgRepo *service.MessageRepo, agentRepo *service.AgentRepo, imageStore *service.ImageStore,
	runtime *service.ConversationRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxChatBodyBytes)
		var req struct {
			ConversationID *string                `json:"conversation_id"`
			Message        string                 `json:"message"`
			DeepMode       bool                   `json:"deep_mode"`
			AgentID        *string                `json:"agent_id"`
			Memory         retrieval.SourceConfig `json:"memory"`
			InitMode       string                 `json:"init_mode"` // 可选：仅新建会话时应用的初始模式（work/plan）；已有会话忽略
			// 无痕：仅新建会话时生效（空 tab 开了无痕意图 → 首条消息建会话即标记）。默认会话忽略。
			Ephemeral bool `json:"ephemeral"`

			// Attachments — 附件图片的图床 id 列表（先经 POST /api/images/upload 上传拿到）
			Attachments []string `json:"attachments"`

			Temperature *float64           `json:"temperature"`
			MaxTokens   *int               `json:"max_tokens"`
			Thinking    *bool              `json:"thinking"`
			ClientTools []agent.ClientTool `json:"client_tools"`
			// 客户端已授权免确认的本地命令（名称/绝对路径/用法说明）；可选，非法条目逐条丢弃。
			ShellAuthorizations json.RawMessage `json:"shell_authorizations"`
			// 响应检验（verify）开关：nil=跟随服务端全局配置，true/false=强制覆盖
			VerifyEnabled *bool `json:"verify_enabled"`
			// 精简回答：本轮往 system prompt 注入输出长度约束（≤500 字），
			// 用于「回答要短」的场景（不靠 max_tokens 硬截断）。会话级开关，用户可自行开。
			BriefAnswer bool `json:"brief_answer"`
			// 语音对话：本轮往 system prompt 注入口语化/短回答约束（回答会被朗读）。
			VoiceMode bool `json:"voice_mode"`
			// 服务端工具确认条能力协商（默认 false：需要确认的写操作立即 denied，不阻塞不等超时）。
			SupportsToolConfirm bool `json:"supports_tool_confirm"`
			// 客户端上报的紧凑 MCP 目录（仅用于 proactive 能力发现/授权校验，不进 prompt）。
			MCPCatalog []tool.MCPCatalogEntry `json:"mcp_catalog"`
		}
		// 允许只发图不写字：文字与附件至少要有一个
		if err := c.ShouldBindJSON(&req); err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				view.JSONError(c, 413, "request body too large")
				return
			}
			view.JSONError(c, 400, "invalid request")
			return
		}
		if req.Message == "" && len(req.Attachments) == 0 {
			view.JSONError(c, 400, "invalid request")
			return
		}

		userID := c.GetString("user_id")

		// 创建或加载会话
		var conv *model.Conversation
		explicitID := req.ConversationID != nil && *req.ConversationID != ""
		if explicitID {
			// 会话 id 由客户端提供，必须校验归属：否则会按他人 conv.ID 读历史、
			// 往他人会话写消息。其余会话端点统一走 requireConversationOwner。
			var ok bool
			conv, ok = requireConversationOwner(c, convRepo, *req.ConversationID)
			if !ok {
				return
			}
		} else if req.ConversationID == nil {
			// 新入口：查找默认会话，不存在则创建
			var err error
			conv, err = convRepo.FindDefaultByUser(c.Request.Context(), userID)
			if err != nil {
				// DB 故障不能当成"没有默认会话"：否则会新建会话，用户以为历史丢了。
				logging.L().Error(fmt.Sprintf("[chat] FindDefaultByUser user=%s", userID), zap.Error(err))
				view.JSONError(c, 500, "query conversation failed")
				return
			}
		}
		// 空字符串 conversation_id 走这里：直接创建非默认新会话
		if conv == nil {
			conv = &model.Conversation{ID: uuid.New().String(), UserID: userID}
			if req.ConversationID == nil {
				conv.IsDefault = true
			}
			if req.AgentID != nil && *req.AgentID != "" {
				conv.AgentID = req.AgentID
			}
			// 空 tab 场景：会话尚未存在，客户端已切的模式经 init_mode 传入，创建时落库
			// （仅 plan 有意义，非法值忽略，兼容旧客户端）
			if m := model.NormalizeConvMode(req.InitMode); model.ModeRestrictsTools(m) {
				conv.Mode = m
			}
			// 无痕：仅新建非默认会话时落库（默认会话禁止无痕，静默忽略）。
			if req.Ephemeral && !conv.IsDefault {
				if b, err := json.Marshal(model.ConversationExtra{Ephemeral: true}); err != nil {
					logging.L().Error("[chat] marshal ephemeral extra", zap.Error(err))
				} else {
					conv.Extra = string(b)
				}
			}
			if err := convRepo.Create(c.Request.Context(), conv); err != nil {
				logging.L().Error("[chat] CreateConversation", zap.Error(err))
				view.JSONError(c, 500, "create conversation failed")
				return
			}
		}

		// 加载智能体 system prompt（新会话和续聊都支持）
		var agentSystemPrompt string
		var agentID string
		if conv.AgentID != nil && *conv.AgentID != "" && agentRepo != nil {
			a, err := agentRepo.FindByID(c.Request.Context(), *conv.AgentID, userID)
			if err != nil {
				logging.L().Error("[chat] FindByID agent", zap.Error(err))
			} else if a != nil {
				agentSystemPrompt = a.SystemPrompt
				agentID = a.ID
			}
		} else if cfg.GlobalDefaultRole.SystemPrompt != "" {
			agentSystemPrompt = cfg.GlobalDefaultRole.SystemPrompt
		}

		// 会话模式：plan（只读）下追加讨论约束（执行级强制拦截，prompt 只是引导）
		// NormalizeConvMode 同时兜住空值与历史 strict 档（库里的旧行）——必须在下方
		// ModeRestrictsTools 判定与 RunRequest 之前归一，否则旧严格会话会被当成不受限模式。
		convMode := model.NormalizeConvMode(conv.Mode)

		// —— 预处理管线 ——
		userSpecifiedAgent := req.AgentID != nil && *req.AgentID != ""
		pc := &pipeline.PreContext{
			RawMsg:             req.Message,
			UserID:             userID,
			UserSpecifiedAgent: userSpecifiedAgent,
		}
		pipelineCtx := pipeline.WithPreContext(c.Request.Context(), pc)

		pl, err := pipeline.NewPipeline(
			pipeline.NewShortInputCheckStep(),
		)
		if err != nil {
			logging.L().Error("[chat] pipeline init", zap.Error(err))
		}
		if _, pipeErr := pl.Run(pipelineCtx); pipeErr != nil {
			logging.L().Error("[chat] pipeline run", zap.Error(pipeErr))
		}

		// 读取管线结果
		if pc.ForceDeepMode {
			req.DeepMode = true
		}

		// 会话 opLock 内先登记运行 token，再读取模式提示与历史：
		// fork/rewind 见到活跃 token 返回 409；若先执行完则本轮读取其最新历史。
		unlockChat := runtime.Lock(conv.ID)
		chatLocked := true
		defer func() {
			if chatLocked {
				unlockChat()
			}
		}()
		stopCh := runtime.Register(conv.ID)
		defer runtime.Unregister(conv.ID, stopCh)

		// 模式提示（注入当前 user 消息 XMLContext，仅 LLM 可见；plan 模式不注入授权清单）：
		//   plan 模式 → 每轮注入提示；work 模式 → 可选退出计划提示 + 已授权命令清单。
		modeNotice := ""
		if convMode == model.ConvModePlan {
			modeNotice = buildChatModeNotice(convMode, false, nil)
		} else {
			modeNotice = buildChatModeNotice(convMode, containsPlanNotice(c.Request.Context(), msgRepo, conv.ID), req.ShellAuthorizations)
		}
		// 主动任务投递会话：注入有界转义的 <proactive_context>（与 ModeNotice 同位，每会话稳定）。
		if pctx := proactiveContextNotice(conv.Extra); pctx != "" {
			if modeNotice != "" {
				modeNotice += "\n\n"
			}
			modeNotice += pctx
		}

		// 共享历史 loader：有合法 compaction → checkpoint + through 之后新消息；否则全部正常可渲染消息。
		loaded, lerr := orch.LoadHistory(c.Request.Context(), agent.HistoryLoadInput{ConvID: conv.ID})
		unlockChat()
		chatLocked = false
		if lerr != nil {
			logging.L().Error("[chat] LoadHistory", zap.Error(lerr))
			view.JSONError(c, 500, "加载历史消息失败")
			return
		}

		w := c.Writer
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")

		flusher, ok := w.(http.Flusher)
		if !ok {
			logging.S().Infof("[chat] streaming not supported: ResponseWriter does not implement http.Flusher")
			view.JSONError(c, 500, "streaming not supported")
			return
		}
		monitor.IncSSE()
		defer monitor.DecSSE()

		messages := loaded.Messages
		compactionResourceExtra := ""
		if loaded.Compaction != nil && loaded.Compaction.ResourceExtra != nil {
			compactionResourceExtra = *loaded.Compaction.ResourceExtra
		}
		// 历史重放只挂最近 N 轮的图（图片 token 不复用文本缓存，全量重放每轮都烧钱）
		agent.AttachReplayImages(c.Request.Context(), imageStore, messages, userID, cfg.Chat.ImageReplayRounds)

		// 本轮附件：校验归属 + 解析为 Files API file_id
		userImages, userImageIDs, ok := resolveAttachments(c, imageStore, userID, req.Attachments)
		if !ok {
			return
		}

		// 终止信号停用 channel 已在上方 opLock 内注册（/api/chat/stop 通过关闭它取消 ReAct 循环）。
		// 使用独立于 Request.Context 的运行 ctx——网络波动（SSE 断开）不会误终止正常执行。
		runCtx, cancelRun := context.WithCancel(context.Background())
		defer cancelRun()
		go func() {
			select {
			case <-stopCh:
				cancelRun()
			case <-runCtx.Done():
			}
		}()

		// 事件关注：权威来源是 Conversation.Extra.EventFocus（event.enable 写入）。
		pinnedEventIDs := pinnedEventIDsFromExtra(conv.Extra)

		// 本轮事件留档：原连接照旧直接写，另存一份给回前台的续传连接按 seq 补发。
		// meta 帧（seq=1）带 turn_id / conversation_id，懒创建的会话也能续。
		turn := chatStreams.Begin(conv.ID)
		defer turn.Finish()

		clientGone := false
		setDeadline := newDeadlineSetter(w, conv.ID)
		// meta 也要写给原连接：Begin 只负责入 buffer + 广播给续连的订阅者
		if meta, ok := turn.Meta(); ok {
			setDeadline()
			if werr := view.WriteSSEID(w, flusher, meta.Seq, meta.Event, meta.Data); werr != nil {
				clientGone = true
				logging.L().Error(fmt.Sprintf("[chat] meta write failed, client gone: conv=%s", conv.ID), zap.Error(werr))
			}
		}

		events, err := orch.Run(runCtx, &agent.RunRequest{
			UserID:                  userID,
			ConversationID:          conv.ID,
			Messages:                messages,
			DeepMode:                req.DeepMode,
			UserMessageContent:      req.Message,
			RawUserMessage:          req.Message,
			AgentSystemPrompt:       agentSystemPrompt,
			AgentID:                 agentID,
			Memory:                  req.Memory,
			SkipRetrieval:           pc.SkipRetrieval,
			CompactionCheckpoint:    loaded.Compaction != nil,
			CompactionResourceExtra: compactionResourceExtra,
			ClientTools:             req.ClientTools,
			Mode:                    convMode,
			ModeNotice:              modeNotice,
			BriefAnswer:             req.BriefAnswer,
			VoiceMode:               req.VoiceMode,
			VerifyEnabled:           req.VerifyEnabled,
			Ephemeral:               convExtraEphemeral(conv),
			UserImages:              userImages,
			UserImageIDs:            userImageIDs,
			PinnedEventIDs:          pinnedEventIDs,
			SupportsToolConfirm:     req.SupportsToolConfirm,
			MCPCatalog:              sanitizeMCPCatalog(req.MCPCatalog),
		})
		if err != nil {
			logging.L().Error("[chat] orch run", zap.Error(err))
			msg := agent.UserErrorMessage(err)
			// 同样留档：回前台的连接要能拿到这条错误，而不是空等
			frame := turn.Publish("error", msg)
			if werr := view.WriteSSEID(w, flusher, frame.Seq, frame.Event, frame.Data); werr != nil {
				logging.L().Error(fmt.Sprintf("[chat] run error write failed, client gone: conv=%s", conv.ID), zap.Error(werr))
			}
			return
		}

		// 客户端断开（SSE 断开/关客户端）时只停止转发，不中断 ReAct 运行——
		// 独立 runCtx 不受 Request.Context 影响，网络波动不误终止正常执行。
		// 断线后事件照常入 hub buffer，回前台凭 seq 续传补齐（这才是「接回」的数据来源）。
		// 只触发一次的「请求已结束」信号：置 nil 后该 case 永久失效（否则 close 后 select 空转）
		requestDone := c.Request.Context().Done()

		ticker := time.NewTicker(streamHeartbeat)
		defer ticker.Stop()

		for {
			var evt *llm.StreamEvent
			var ok bool
			select {
			case evt, ok = <-events:
				if !ok {
					return
				}
			case <-requestDone:
				requestDone = nil
				clientGone = true
				logging.S().Infof("[chat] client disconnected, keep running: conv=%s", conv.ID)
				continue
			case <-ticker.C:
				// 心跳让客户端能区分「静默但活着」与「半死」。clientGone 后不再写。
				if clientGone {
					continue
				}
				setDeadline()
				if werr := view.WriteComment(w, flusher, "ping"); werr != nil {
					clientGone = true
					logging.L().Error(fmt.Sprintf("[chat] heartbeat write failed, client gone: conv=%s", conv.ID), zap.Error(werr))
				}
				continue
			}

			// 事件 → 线上帧。done 的 JSON 只算一次：写连接与入 buffer 必须同一份，
			// 否则续传出来的标题/灵阅卡片会和实时流不一致。
			event, data := evt.Type, evt.Content
			switch evt.Type {
			case "text_delta":
				event = "message"
				data = `{"delta":"` + view.EscapeJSON(evt.Content) + `"}`
			case "plan", "plan_node_start", "plan_node_done", "plan_done",
				"thought", "thought_delta", "thought_done", "status",
				"reminders_changed", "tool_call", "image_card", "subagent", "client_tool_call",
				"tool_result", "verify", "tool_confirm":
				// 原样转发
			case "done":
				// 用事实判断而不是 clientGone：events 与 requestDone 同时就绪时 select 随机，
				// 选到 done 时 clientGone 可能还没置上，而 Request.Context 已取消 → mergeTitle 会失败。
				doneCtx := c.Request.Context()
				if clientGone || doneCtx.Err() != nil {
					doneCtx = context.Background()
				}
				data = mergeTitle(doneCtx, orch, convRepo, conv, req.Message, evt.Content)
			case "error":
				data = evt.Error
			default:
				continue
			}

			frame := turn.Publish(event, data)
			if clientGone {
				continue
			}
			setDeadline()
			if werr := view.WriteSSEID(w, flusher, frame.Seq, frame.Event, frame.Data); werr != nil {
				clientGone = true
				logging.L().Error(fmt.Sprintf("[chat] stream write failed, client gone: conv=%s", conv.ID), zap.Error(werr))
			}
		}
	}
}

// maxClientToolResultBytes — 单次回传 result 字段大小上限，超出以错误结果唤醒等待方并拒绝
const maxClientToolResultBytes = 256 * 1024

// maxToolResultBodyBytes — /api/chat/tool-result 请求体硬上限，防止超大 body 占用内存
const maxToolResultBodyBytes = 1 << 20

// chatToolResult — 客户端工具执行结果回传（POST /api/chat/tool-result）。
// 按 call_id 唤醒 orchestrator 中阻塞等待的客户端工具调用。
func chatToolResult(bridge *agent.ClientToolBridge) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxToolResultBodyBytes)
		var req struct {
			CallID string          `json:"call_id" binding:"required"`
			Result json.RawMessage `json:"result"` // 任意 JSON 值（对象/数组/字符串均可）
			Error  string          `json:"error"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			view.JSONError(c, 400, "invalid request")
			return
		}
		userID := c.GetString("user_id")
		if len(req.Result) > maxClientToolResultBytes {
			// 结果过大：以错误结果唤醒等待方（快速失败，避免 orchestrator 白等到超时），再拒绝本次回传
			if err := bridge.OnResult(req.CallID, userID, agent.ClientToolResult{
				Error: fmt.Sprintf("客户端工具结果过大（%d 字节，上限 %d 字节），已被服务端拒绝", len(req.Result), maxClientToolResultBytes),
			}); err != nil {
				logging.L().Error("[chat] oversize tool-result, wake pending failed", zap.Error(err))
			}
			view.JSONError(c, 413, "result too large")
			return
		}
		if err := bridge.OnResult(req.CallID, userID, agent.ClientToolResult{
			Result: req.Result,
			Error:  req.Error,
		}); err != nil {
			// unknown call_id / user mismatch 统一 404，避免探测
			logging.L().Warn("[chat] tool-result rejected", zap.Error(err))
			view.JSONError(c, 404, "call not found")
			return
		}
		view.JSONOK(c, gin.H{"status": "ok"})
	}
}

func mergeTitle(ctx context.Context, orch *agent.Orchestrator, convRepo *service.ConversationRepo, conv *model.Conversation, userMsg, doneContent string) string {
	if conv.Title != "新对话" || userMsg == "" {
		return doneContent
	}
	t := orch.GenerateTitle(ctx, conv.UserID, conv.ID, userMsg)
	if t == "" {
		return doneContent
	}
	if err := convRepo.Rename(ctx, conv.ID, t); err != nil {
		logging.L().Error(fmt.Sprintf("[chat] rename conversation conv=%s", conv.ID), zap.Error(err))
		return doneContent // 改名没落库就不回新标题，免得客户端显示一个库里没有的标题
	}
	conv.Title = t

	var m map[string]interface{}
	if err := json.Unmarshal([]byte(doneContent), &m); err != nil {
		return doneContent
	}
	m["title"] = t
	b, _ := json.Marshal(m)
	return string(b)
}

func buildLLMMessages(history []model.Message) []llm.Message {
	msgs := make([]llm.Message, 0, len(history))
	for _, m := range history {
		msg := llm.Message{Role: m.Role, Content: m.Content}
		if m.ReasoningContent != nil {
			msg.ReasoningContent = *m.ReasoningContent
		}
		if m.ToolCallID != nil {
			msg.ToolCallID = *m.ToolCallID
		}
		if m.ToolCallsJSON != nil {
			var tcs []llm.ToolCall
			if err := json.Unmarshal([]byte(*m.ToolCallsJSON), &tcs); err == nil {
				msg.ToolCalls = tcs
			}
		}
		msgs = append(msgs, msg)
	}
	return msgs
}

// llmConfig GET /api/llm-config?agent_id=xxx
// 返回当前生效的 LLM 参数。传 agent_id 时返回 Agent 参数，否则返回配置默认值。
func llmConfig(cfg *config.Config, agentRepo *service.AgentRepo) gin.HandlerFunc {
	return func(c *gin.Context) {
		userID := c.GetString("user_id")

		resp := map[string]interface{}{
			"temperature": 1.0,
			"max_tokens":  4096,
			"thinking":    true,
			"deep_mode":   false,
		}
		if cfg.LLM.DefaultTemperature != nil {
			resp["temperature"] = *cfg.LLM.DefaultTemperature
		}
		if cfg.LLM.DefaultMaxTokens != nil {
			resp["max_tokens"] = *cfg.LLM.DefaultMaxTokens
		}

		agentID := c.Query("agent_id")
		if agentID != "" && agentRepo != nil {
			a, err := agentRepo.FindByID(c.Request.Context(), agentID, userID)
			if err != nil {
				logging.L().Error("[llm-config] find agent", zap.Error(err))
			} else if a != nil && a.ParamsJSON != "" {
				var params struct {
					Temperature *float64 `json:"temperature"`
					MaxTokens   *int     `json:"max_tokens"`
					Thinking    *bool    `json:"thinking"`
					DeepMode    *bool    `json:"deep_mode"`
				}
				if err := json.Unmarshal([]byte(a.ParamsJSON), &params); err != nil {
					logging.L().Error("[llm-config] parse agent params", zap.Error(err))
				} else {
					if params.Temperature != nil {
						resp["temperature"] = *params.Temperature
					}
					if params.MaxTokens != nil {
						resp["max_tokens"] = *params.MaxTokens
					}
					if params.Thinking != nil {
						resp["thinking"] = *params.Thinking
					}
					if params.DeepMode != nil {
						resp["deep_mode"] = *params.DeepMode
					}
				}
			}
		}

		view.JSONOK(c, resp)
	}
}

// agentParams 解析 Agent.ParamsJSON 的结构体
type agentParams struct {
	Temperature *float64 `json:"temperature"`
	MaxTokens   *int     `json:"max_tokens"`
	Thinking    *bool    `json:"thinking"`
	DeepMode    *bool    `json:"deep_mode"`
}

// parseAgentParams 解析 agent 的 ParamsJSON
func parseAgentParams(paramsJSON string) (*float64, *int, *bool, *bool, error) {
	if paramsJSON == "" {
		return nil, nil, nil, nil, fmt.Errorf("empty params")
	}
	var p agentParams
	if err := json.Unmarshal([]byte(paramsJSON), &p); err != nil {
		return nil, nil, nil, nil, err
	}
	return p.Temperature, p.MaxTokens, p.Thinking, p.DeepMode, nil
}

// mergeAgentAndUserParams 用户参数优先，agent 参数仅作为默认值
func mergeAgentAndUserParams(agentTemp *float64, agentMaxTokens *int, agentThinking *bool,
	userTemp *float64, userMaxTokens *int, userThinking *bool) (*float64, *int, *bool) {
	if userTemp != nil {
		agentTemp = userTemp
	}
	if userMaxTokens != nil {
		agentMaxTokens = userMaxTokens
	}
	if userThinking != nil {
		agentThinking = userThinking
	}
	return agentTemp, agentMaxTokens, agentThinking
}

// buildLLMConfigResponse 构建 llm-config 响应。
// agent 参数覆盖配置默认值（agent 优先级更高）。
func buildLLMConfigResponse(agent *model.Agent, defaultTemp *float64, defaultMaxTokens *int) map[string]interface{} {
	resp := map[string]interface{}{
		"temperature": 1.0,
		"max_tokens":  4096,
		"thinking":    true,
		"deep_mode":   false,
	}
	if defaultTemp != nil {
		resp["temperature"] = *defaultTemp
	}
	if defaultMaxTokens != nil {
		resp["max_tokens"] = *defaultMaxTokens
	}
	if agent != nil && agent.ParamsJSON != "" {
		if temp, tokens, thinking, deepMode, err := parseAgentParams(agent.ParamsJSON); err == nil {
			if temp != nil {
				resp["temperature"] = *temp
			}
			if tokens != nil {
				resp["max_tokens"] = *tokens
			}
			if thinking != nil {
				resp["thinking"] = *thinking
			}
			if deepMode != nil {
				resp["deep_mode"] = *deepMode
			}
		}
	}
	return resp
}

// pinnedEventIDsFromExtra 解析 Conversation.Extra 里的关注事件。
// extra 损坏时降级为「没有关注」并记录，不影响本轮对话。
func pinnedEventIDsFromExtra(extraJSON string) []string {
	if extraJSON == "" || extraJSON == "{}" {
		return nil
	}
	var extra model.ConversationExtra
	if err := json.Unmarshal([]byte(extraJSON), &extra); err != nil {
		logging.L().Error("[chat] parse conversation extra", zap.Error(err))
		return nil
	}
	if extra.EventFocus == nil {
		return nil
	}
	return extra.EventFocus.Enabled
}

// containsPlanNotice 判断会话最近一条 user 消息的 XMLContext 是否含计划模式提示标记。
// 用于"退出计划模式后首条消息"注入退出提示（仅一次）：上一条是计划提示 → 注入退出；
// 上一条已是退出提示（或更早）→ 不再注入。
func containsPlanNotice(ctx context.Context, msgRepo *service.MessageRepo, convID string) bool {
	msgs, err := msgRepo.ListRecentUserMessages(ctx, convID, 1)
	if err != nil || len(msgs) == 0 {
		return false
	}
	if msgs[0].XMLContext == nil {
		return false
	}
	x := *msgs[0].XMLContext
	return strings.Contains(x, planNoticeMarker)
}
