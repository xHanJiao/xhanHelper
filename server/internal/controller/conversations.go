package controller

import (
	"context"
	"encoding/json"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"xhan-helper/internal/agent"
	"xhan-helper/internal/config"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/view"
)

// getDefaultConversation 获取或创建用户的默认会话
func getDefaultConversation(convRepo *service.ConversationRepo, agentRepo *service.AgentRepo) gin.HandlerFunc {
	return func(c *gin.Context) {
		userID := c.GetString("user_id")

		conv, err := convRepo.FindDefaultByUser(c.Request.Context(), userID)
		if err != nil {
			log.Printf("[conv] FindDefaultByUser error: %v", err)
		}
		if conv == nil {
			conv = &model.Conversation{
				ID:        uuid.New().String(),
				UserID:    userID,
				IsDefault: true,
			}
			if err := convRepo.Create(c.Request.Context(), conv); err != nil {
				log.Printf("[conv] CreateDefault error: %v", err)
				view.JSONError(c, 500, "create default conversation failed")
				return
			}
		}

		resp := map[string]interface{}{
			"id":         conv.ID,
			"title":      conv.Title,
			"is_default": conv.IsDefault,
			"agent_id":   conv.AgentID,
			"mode":       convModeOrDefault(conv.Mode),
			"created_at": conv.CreatedAt,
			"updated_at": conv.UpdatedAt,
		}
		if conv.AgentID != nil && *conv.AgentID != "" && agentRepo != nil {
			a, err := agentRepo.FindByID(c.Request.Context(), *conv.AgentID, userID)
			if err != nil {
				log.Printf("[conv] default conv agent lookup error: %v", err)
			} else if a != nil {
				resp["agent_name"] = a.Name
			}
		}
		view.JSONOK(c, resp)
	}
}

// createConversation 创建新的（非默认）会话，可选绑定 agent
func createConversation(convRepo *service.ConversationRepo, agentRepo *service.AgentRepo) gin.HandlerFunc {
	return func(c *gin.Context) {
		userID := c.GetString("user_id")

		var req struct {
			AgentID   string `json:"agent_id"`
			Ephemeral bool   `json:"ephemeral"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			// 允许空 body，不传 agent_id 也可以
			req.AgentID = ""
		}

		conv := &model.Conversation{
			ID:        uuid.New().String(),
			UserID:    userID,
			IsDefault: false,
		}
		if req.Ephemeral {
			b, _ := json.Marshal(&model.ConversationExtra{Ephemeral: true})
			conv.Extra = string(b)
		}

		if req.AgentID != "" {
			if agentRepo != nil {
				a, err := agentRepo.FindByID(c.Request.Context(), req.AgentID, userID)
				if err != nil || a == nil {
					log.Printf("[conv] createConversation agent not found: id=%s err=%v", req.AgentID, err)
					view.JSONError(c, 400, "agent not found")
					return
				}
			}
			conv.AgentID = &req.AgentID
		}

		if err := convRepo.Create(c.Request.Context(), conv); err != nil {
			log.Printf("[conv] CreateConversation error: %v", err)
			view.JSONError(c, 500, "create conversation failed")
			return
		}

		resp := map[string]interface{}{
			"id":         conv.ID,
			"user_id":    conv.UserID,
			"title":      conv.Title,
			"is_default": conv.IsDefault,
			"ephemeral":  req.Ephemeral,
			"agent_id":   conv.AgentID,
			"created_at": conv.CreatedAt,
			"updated_at": conv.UpdatedAt,
		}
		resp["agent_name"] = ""
		if conv.AgentID != nil && *conv.AgentID != "" && agentRepo != nil {
			a, err := agentRepo.FindByID(c.Request.Context(), *conv.AgentID, userID)
			if err != nil {
				log.Printf("[conv] agent lookup error: %v", err)
			} else if a != nil {
				resp["agent_name"] = a.Name
			}
		}
		view.JSONOK(c, resp)
	}
}

func listConversations(convRepo *service.ConversationRepo, agentRepo *service.AgentRepo) gin.HandlerFunc {
	return func(c *gin.Context) {
		userID := c.GetString("user_id")
		limit := parseListLimit(c, 50)
		offset, _ := strconv.Atoi(c.DefaultQuery("offset", "0"))
		var list []model.Conversation
		var total int64
		var err error
		if c.Query("archived") == "true" {
			list, total, err = convRepo.ListArchivedByUser(c.Request.Context(), userID, limit, offset)
		} else {
			list, total, err = convRepo.ListByUser(c.Request.Context(), userID, limit, offset)
		}
		if err != nil {
			log.Printf("[conv] List error: %v", err)
			view.JSONError(c, 500, "query conversations failed")
			return
		}

		// 收集 agent_id，批量查名称
		agentNames := make(map[string]string)
		if agentRepo != nil {
			var ids []string
			for _, conv := range list {
				if conv.AgentID != nil && *conv.AgentID != "" {
					ids = append(ids, *conv.AgentID)
				}
			}
			if len(ids) > 0 {
				agents, err := agentRepo.FindByIDs(c.Request.Context(), ids)
				if err != nil {
					log.Printf("[conv] FindByIDs error: %v", err)
				}
				for _, a := range agents {
					agentNames[a.ID] = a.Name
				}
			}
		}

		// 构建带 agent_name 的响应
		result := make([]map[string]interface{}, len(list))
		for i, conv := range list {
			m := map[string]interface{}{
				"id":         conv.ID,
				"user_id":    conv.UserID,
				"title":      conv.Title,
				"agent_id":   conv.AgentID,
				"pinned":     conv.PinnedAt != nil,
				"mode":       convModeOrDefault(conv.Mode),
				"created_at": conv.CreatedAt,
				"updated_at": conv.UpdatedAt,
			}
			if conv.AgentID != nil && *conv.AgentID != "" {
				m["agent_name"] = agentNames[*conv.AgentID]
			}
			// 解析无痕标记
			if conv.Extra != "" {
				var extra model.ConversationExtra
				if json.Unmarshal([]byte(conv.Extra), &extra) == nil {
					m["ephemeral"] = extra.Ephemeral
				}
			}
			result[i] = m
		}
		view.JSONOK(c, gin.H{"conversations": result, "total": total})
	}
}

// requireConversationOwner 校验会话归属：DB 故障 500（记日志），未找到 404，非 owner 403。
// 返回会话对象供调用方复用（避免同一请求二次查询）。
func requireConversationOwner(c *gin.Context, convRepo *service.ConversationRepo, convID string) (*model.Conversation, bool) {
	conv, err := convRepo.FindByID(c.Request.Context(), convID)
	if err != nil {
		// FindByID 查不到返回 (nil, nil)，所以 err != nil 一定是真故障——
		// 不能折叠成 404，否则用户看到"会话不存在"、日志里什么都没有。
		log.Printf("[conv] FindByID error: conv=%s err=%v", convID, err)
		view.JSONError(c, 500, "query conversation failed")
		return nil, false
	}
	if conv == nil {
		view.JSONError(c, 404, "conversation not found")
		return nil, false
	}
	userID := c.GetString("user_id")
	if conv.UserID != userID {
		view.JSONError(c, 403, "access denied")
		return nil, false
	}
	return conv, true
}

func getMessages(convRepo *service.ConversationRepo,
	msgRepo *service.MessageRepo, artifactRepo *service.ArtifactRepo,
	imageRepo *service.ImageAssetRepo) gin.HandlerFunc {
	return func(c *gin.Context) {
		convID := c.Param("id")
		if _, ok := requireConversationOwner(c, convRepo, convID); !ok {
			return
		}
		msgs, err := msgRepo.ListByConversationRecent(c.Request.Context(), convID, 100)
		if err != nil {
			log.Printf("[conv] GetMessages error: %v", err)
			view.JSONError(c, 500, "query messages failed")
			return
		}
		msgs = cleanMessages(msgs)
		attachArtifacts(c.Request.Context(), artifactRepo, msgs)
		attachImageCards(c.Request.Context(), imageRepo, msgs)
		view.JSONOK(c, msgs)
	}
}

// attachArtifacts — 把消息里的产物引用批量展开成 {id,title,summary}（一次 IN 查询，禁止 N+1）。
// 失败只降级（记日志、卡片不显示），消息本身照常返回。
func attachArtifacts(ctx context.Context, repo *service.ArtifactRepo, msgs []model.Message) {
	ids := make([]string, 0, len(msgs))
	parsed := make([][]model.ArtifactRef, len(msgs))
	for i := range msgs {
		if msgs[i].ArtifactsJSON == nil || *msgs[i].ArtifactsJSON == "" {
			continue
		}
		var refs []model.ArtifactRef
		if err := json.Unmarshal([]byte(*msgs[i].ArtifactsJSON), &refs); err != nil {
			log.Printf("[conv] parse artifacts_json msg=%s: %v", msgs[i].ID, err)
			continue
		}
		parsed[i] = refs
		for _, r := range refs {
			ids = append(ids, r.ID)
		}
	}
	if len(ids) == 0 {
		return
	}
	detail, err := repo.FindRefsByIDs(ctx, ids)
	if err != nil {
		log.Printf("[conv] expand artifacts: %v", err)
		return
	}
	for i, refs := range parsed {
		if len(refs) == 0 {
			continue
		}
		out := make([]model.ArtifactRef, 0, len(refs))
		for _, r := range refs {
			if d, ok := detail[r.ID]; ok {
				out = append(out, d)
			}
		}
		msgs[i].Artifacts = out
	}
}

// attachImageCards — 把消息里的生图引用批量展开成完整卡片（一次 IN 查询，禁止 N+1）。
// 记录/文件已被清理的 → available=false，前端显示「图片已清理」占位；失败只降级（记日志、卡片不显示）。
func attachImageCards(ctx context.Context, repo *service.ImageAssetRepo, msgs []model.Message) {
	if len(msgs) == 0 {
		return
	}
	ids := make([]string, 0, len(msgs))
	parsed := make([][]model.ImageCardRef, len(msgs))
	userID := ""
	for i := range msgs {
		if userID == "" {
			userID = msgs[i].UserID
		}
		if msgs[i].ImageCardsJSON == nil || *msgs[i].ImageCardsJSON == "" {
			continue
		}
		var refs []model.ImageCardRef
		if err := json.Unmarshal([]byte(*msgs[i].ImageCardsJSON), &refs); err != nil {
			log.Printf("[conv] parse image_cards_json msg=%s: %v", msgs[i].ID, err)
			continue
		}
		parsed[i] = refs
		for _, r := range refs {
			ids = append(ids, r.ID)
		}
	}
	if len(ids) == 0 || userID == "" {
		return
	}
	assets, err := repo.GetByIDsAndUser(ctx, ids, userID)
	if err != nil {
		log.Printf("[conv] expand image_cards: %v", err)
		return
	}
	byID := make(map[string]model.ImageAsset, len(assets))
	for _, a := range assets {
		byID[a.ID] = a
	}
	for i, refs := range parsed {
		if len(refs) == 0 {
			continue
		}
		cards := make([]model.ImageCard, 0, len(refs))
		for _, r := range refs {
			card := model.ImageCard{
				ID: r.ID, URL: "/api/images/" + r.ID + "/file",
				Width: r.Width, Height: r.Height,
				Ratio: r.Ratio, Resolution: r.Resolution,
			}
			if a, ok := byID[r.ID]; ok {
				card.Mime = a.Mime
				card.Bytes = a.Bytes
				card.Available = true
				// 生成图的描述就是当时的 prompt（UploadGenerated 写入）；12-06 之前的老图为空。
				card.Prompt = a.Description
			}
			cards = append(cards, card)
		}
		msgs[i].ImageCards = cards
	}
}

func getMessagesCursor(msgRepo *service.MessageRepo, convRepo *service.ConversationRepo,
	artifactRepo *service.ArtifactRepo, imageRepo *service.ImageAssetRepo) gin.HandlerFunc {
	return func(c *gin.Context) {
		convID := c.Param("id")
		conv, ok := requireConversationOwner(c, convRepo, convID)
		if !ok {
			return
		}
		limit, _ := strconv.Atoi(c.DefaultQuery("limit", strconv.Itoa(service.DefaultCursorRounds)))
		cursor := c.Query("cursor")
		direction := c.DefaultQuery("direction", "before")

		result, err := msgRepo.ListByConversationCursorByRounds(c.Request.Context(), convID, cursor, direction, limit)
		if err != nil {
			log.Printf("[conv] GetMessagesCursor error: %v", err)
			view.JSONError(c, 500, "query messages failed")
			return
		}
		result.Messages = cleanMessages(result.Messages)
		attachArtifacts(c.Request.Context(), artifactRepo, result.Messages)
		attachImageCards(c.Request.Context(), imageRepo, result.Messages)
		// 带上无痕标记：客户端各加载路径（openConversation / iOS 直连 / 历史回退）统一从此灌入 VM，
		// 避免只在 openConversation 注入导致 pill 状态与服务端不一致。
		view.JSONOK(c, gin.H{
			"messages":        result.Messages,
			"has_more_before": result.HasMoreBefore,
			"has_more_after":  result.HasMoreAfter,
			"oldest_cursor":   result.OldestCursor,
			"newest_cursor":   result.NewestCursor,
			"ephemeral":       convExtraEphemeral(conv),
		})
	}
}

// convExtraEphemeral 从会话 Extra JSON 读无痕标记（缺省/空 extra 视为 false）。
func convExtraEphemeral(conv *model.Conversation) bool {
	if conv == nil || conv.Extra == "" || conv.Extra == "{}" {
		return false
	}
	var extra model.ConversationExtra
	if err := json.Unmarshal([]byte(conv.Extra), &extra); err != nil {
		log.Printf("[conv] parse extra error: id=%s err=%v", conv.ID, err)
		return false
	}
	return extra.Ephemeral
}

// getConversationUsage 返回会话的上下文 token 用量与消耗金额。
// GET /api/conversations/:id/usage
func getConversationUsage(
	convRepo *service.ConversationRepo,
	msgRepo *service.MessageRepo,
	costRepo *service.LlmCostRepo,
	priceRepo *service.LlmPriceRepo,
	cfg *config.Config,
) gin.HandlerFunc {
	return func(c *gin.Context) {
		convID := c.Param("id")
		if _, ok := requireConversationOwner(c, convRepo, convID); !ok {
			return
		}
		ctx := c.Request.Context()

		// 上下文 token：最新 assistant 消息的 prompt_tokens（主循环最大上下文）。
		contextTokens := 0
		if msgs, err := msgRepo.ListByConversationRecent(ctx, convID, 10); err != nil {
			log.Printf("[conv] usage ListByConversationRecent error: %v", err)
		} else {
			for i := len(msgs) - 1; i >= 0; i-- {
				if msgs[i].Role != "assistant" || msgs[i].Extra == nil {
					continue
				}
				var extra agent.MsgExtra
				if err := json.Unmarshal([]byte(*msgs[i].Extra), &extra); err == nil && extra.Usage != nil {
					contextTokens = extra.Usage.PromptTokens
				}
				break
			}
		}

		// 窗口起点：最新 user 消息的 session_start_msg_id 对应消息时间；缺失回退到该 user 消息自身。
		var windowStart time.Time
		if users, err := msgRepo.ListRecentUserMessages(ctx, convID, 1); err != nil {
			log.Printf("[conv] usage ListRecentUserMessages error: %v", err)
		} else if len(users) > 0 {
			windowStart = users[0].CreatedAt
			if startID := agent.GetSessionStart(&users[0]); startID != "" {
				if startMsg, err := msgRepo.GetByIDCols(ctx, startID, "id", "created_at"); err != nil {
					log.Printf("[conv] usage GetByIDCols error: %v", err)
				} else if startMsg != nil {
					windowStart = startMsg.CreatedAt
				}
			}
		}

		prices, err := priceRepo.List(ctx)
		if err != nil {
			log.Printf("[conv] usage prices error: %v", err)
			view.JSONError(c, 500, "query model prices failed")
			return
		}
		total, window, latestModel, err := costRepo.ConversationCost(ctx, convID, windowStart, prices)
		if err != nil {
			log.Printf("[conv] usage cost error: %v", err)
			view.JSONError(c, 500, "query conversation cost failed")
			return
		}

		contextWindow := 0
		if cfg != nil {
			contextWindow = cfg.LLM.ContextWindowFor(latestModel)
		}

		// 子智能体（subAgent）：按「父会话 → 子会话」关系汇总，同时给出当前窗口内的消耗。
		subIDs, err := convRepo.ListSubConversationIDs(ctx, convID)
		if err != nil {
			log.Printf("[conv] usage ListSubConversationIDs error: %v", err)
			subIDs = nil
		}
		subagentCost, subagentWindowCost, err := costRepo.SumCostByConvIDs(ctx, subIDs, windowStart, prices)
		if err != nil {
			log.Printf("[conv] usage subagent cost error: %v", err)
			subagentCost, subagentWindowCost = 0, 0
		}

		view.JSONOK(c, gin.H{
			"context_tokens":       contextTokens,
			"context_window":       contextWindow,
			"window_cost":          window,
			"conversation_cost":    total,
			"subagent_cost":        subagentCost,
			"subagent_window_cost": subagentWindowCost,
			"subagent_count":       len(subIDs),
			"total_cost":           total + subagentCost,
		})
	}
}

// cleanMessages 过滤内部消息、清理调试字段、提取 Flash reply。
// 工具结果消息（IsInternal + Role="tool"）的内容会被注入到前一条 assistant 消息的
// tool_calls_json 中，然后丢弃。
func cleanMessages(msgs []model.Message) []model.Message {
	out := make([]model.Message, 0, len(msgs))
	for _, m := range msgs {
		if m.IsInternal {
			if m.Role == "tool" && len(out) > 0 {
				last := &out[len(out)-1]
				if last.Role == "assistant" && last.ToolCallsJSON != nil && *last.ToolCallsJSON != "" {
					injectToolResult(last, m.Content)
				}
			}
			continue
		}
		m.RequestJSON = nil
		m.ResponseJSON = nil
		if m.Role == "user" && m.OriginalContent != nil && *m.OriginalContent != "" {
			m.Content = *m.OriginalContent
		}
		if m.Role == "assistant" && isFlashEnvelope(m.Content) {
			m.Content = extractFlashReply(m.Content)
		}
		out = append(out, m)
	}
	merged := mergeConsecutiveAssistant(out)

	// 过滤掉 content 为空的 assistant 消息（纯工具调用包装，无可见内容）。
	// 例外：挂了生图卡片的消息必须保留，否则纯工具轮会把卡片一起丢掉。
	filtered := make([]model.Message, 0, len(merged))
	for _, m := range merged {
		if m.Role == "assistant" && m.Content == "" &&
			(m.ImageCardsJSON == nil || *m.ImageCardsJSON == "") {
			continue
		}
		filtered = append(filtered, m)
	}
	return filtered
}

// injectToolResult 将一条工具执行结果注入到 msg.ToolCallsJSON 数组中第一个尚未有
// result 字段的 tool call 上。多条 tool 消息按出现顺序依次调用即可一一对应。
func injectToolResult(msg *model.Message, resultJSON string) {
	var tcs []map[string]interface{}
	if err := json.Unmarshal([]byte(*msg.ToolCallsJSON), &tcs); err != nil {
		log.Printf("[conv] parse tool_calls_json for downlink failed: msg=%s err=%v", msg.ID, err)
		return
	}
	// 下标与 tcs 对齐：只有 html.get(full) 的整页会被换 stub，其余原样下发（下发不按大小截断）。
	for i := range tcs {
		if _, ok := tcs[i]["result"]; !ok {
			name := ""
			if fn, ok := tcs[i]["function"].(map[string]interface{}); ok {
				name, _ = fn["name"].(string)
			}
			if stub, ok := agent.StubToolResultForHistory(resultJSON, name, 0); ok {
				resultJSON = stub
			}
			var result interface{}
			if err := json.Unmarshal([]byte(resultJSON), &result); err != nil {
				tcs[i]["result"] = resultJSON
			} else {
				tcs[i]["result"] = result
			}
			break
		}
	}
	b, _ := json.Marshal(tcs)
	s := string(b)
	msg.ToolCallsJSON = &s
}

// mergeConsecutiveAssistant 合并连续的 assistant 消息（ReAct 多轮产生的碎片）。
// 拼接所有条的 content 和 reasoning，合并所有条的 tool_calls_json。
func mergeConsecutiveAssistant(msgs []model.Message) []model.Message {
	if len(msgs) <= 1 {
		return msgs
	}
	out := make([]model.Message, 0, len(msgs))
	i := 0
	for i < len(msgs) {
		m := msgs[i]
		if m.Role != "assistant" || agent.GetNoMerge(&m) {
			out = append(out, m)
			i++
			continue
		}
		// 收集连续的 assistant 消息
		group := []model.Message{m}
		j := i + 1
		for j < len(msgs) && msgs[j].Role == "assistant" && !agent.GetNoMerge(&msgs[j]) {
			group = append(group, msgs[j])
			j++
		}
		i = j

		if len(group) == 1 {
			out = append(out, m)
			continue
		}

		// 合并：拼接所有条的 content/reasoning，合并所有条的 tool_calls
		merged := group[len(group)-1]

		// 拼接所有非空 content，还原实时聊天中用户看到的完整文本流
		var contents []string
		for _, gm := range group {
			if gm.Content != "" {
				contents = append(contents, gm.Content)
			}
		}
		merged.Content = strings.Join(contents, "\n\n")

		var allTCs []json.RawMessage
		for _, gm := range group {
			if gm.ToolCallsJSON == nil || *gm.ToolCallsJSON == "" {
				continue
			}
			var tcs []json.RawMessage
			if err := json.Unmarshal([]byte(*gm.ToolCallsJSON), &tcs); err != nil {
				continue
			}
			allTCs = append(allTCs, tcs...)
		}
		if len(allTCs) > 0 {
			b, _ := json.Marshal(allTCs)
			s := string(b)
			merged.ToolCallsJSON = &s
		}
		// 合并 reasoning：拼接所有条有值的
		var reasonings []string
		for _, gm := range group {
			if gm.ReasoningContent != nil && *gm.ReasoningContent != "" {
				reasonings = append(reasonings, *gm.ReasoningContent)
			}
		}
		if len(reasonings) > 0 {
			s := strings.Join(reasonings, "\n\n")
			merged.ReasoningContent = &s
		} else {
			merged.ReasoningContent = nil
		}
		// 生图卡片可能挂在被合并的前一条 assistant 上（工具轮）；残留一份，别让合并吞掉。
		for _, gm := range group {
			if gm.ImageCardsJSON != nil && *gm.ImageCardsJSON != "" {
				merged.ImageCardsJSON = gm.ImageCardsJSON
			}
		}
		out = append(out, merged)
	}
	return out
}

// extractFlashReply 从 Flash LLM 的 JSON 输出中提取 reply 字段 + JSON 前的纯文本
func extractFlashReply(content string) string {
	var parsed struct {
		Reply string `json:"reply"`
	}
	prefix, err := agent.ParseFlashJSON(content, &parsed)
	if err != nil || parsed.Reply == "" {
		return prefix
	}
	if prefix != "" {
		return prefix + "\n\n" + parsed.Reply
	}
	return parsed.Reply
}

// isFlashEnvelope 判断 content 是否为 Flash LLM 的 JSON 信封（含 reply 或 tool_calls 字段，
// 且 JSON 对象之后没有正文）。普通 markdown 正文里嵌的 JSON（代码块/示例/内联 `{}`）不算信封，
// 避免 extractFlashReply 把正文截断到第一个 '{' 之前。
func isFlashEnvelope(content string) bool {
	cleaned := strings.TrimSpace(content)
	cleaned = strings.TrimPrefix(cleaned, "```json")
	cleaned = strings.TrimPrefix(cleaned, "```")
	cleaned = strings.TrimSpace(cleaned)

	start := strings.Index(cleaned, "{")
	if start < 0 {
		return false
	}
	dec := json.NewDecoder(strings.NewReader(cleaned[start:]))
	var raw map[string]json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return false
	}
	_, hasReply := raw["reply"]
	_, hasTC := raw["tool_calls"]
	if !hasReply && !hasTC {
		return false
	}
	rest := strings.TrimSpace(cleaned[start+int(dec.InputOffset()):])
	return rest == "" || rest == "```"
}

func deleteMessage(msgRepo *service.MessageRepo, convRepo *service.ConversationRepo) gin.HandlerFunc {
	return func(c *gin.Context) {
		convID := c.Param("id")
		msgID := c.Param("msgId")
		if _, ok := requireConversationOwner(c, convRepo, convID); !ok {
			return
		}
		userID := c.GetString("user_id")
		if err := msgRepo.SoftDelete(c.Request.Context(), msgID, userID); err != nil {
			log.Printf("[conv] DeleteMessage error: %v", err)
			view.JSONError(c, 500, "delete message failed")
			return
		}
		view.JSONOK(c, gin.H{"deleted": true})
	}
}

func renameConversation(convRepo *service.ConversationRepo, agentRepo *service.AgentRepo) gin.HandlerFunc {
	return func(c *gin.Context) {
		convID := c.Param("id")
		if _, ok := requireConversationOwner(c, convRepo, convID); !ok {
			return
		}
		var req struct {
			Title   string          `json:"title"`
			AgentID json.RawMessage `json:"agent_id,omitempty"`
			Pinned  *bool           `json:"pinned,omitempty"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			view.JSONError(c, 400, "invalid request")
			return
		}

		userID := c.GetString("user_id")
		resp := gin.H{"id": convID}
		updated := false

		// 处理 pinned
		if req.Pinned != nil {
			if err := convRepo.SetPinned(c.Request.Context(), convID, *req.Pinned); err != nil {
				log.Printf("[conv] SetPinned error: %v", err)
				view.JSONError(c, 500, "update pinned failed")
				return
			}
			resp["pinned"] = *req.Pinned
			updated = true
		}

		// 处理 agent_id
		if len(req.AgentID) > 0 {
			agentIDStr := string(req.AgentID)
			if agentIDStr == "null" {
				if err := convRepo.UpdateAgentID(c.Request.Context(), convID, nil); err != nil {
					log.Printf("[conv] UpdateAgentID (unbind) error: %v", err)
					view.JSONError(c, 500, "update agent_id failed")
					return
				}
				resp["agent_id"] = nil
				resp["agent_name"] = ""
				updated = true
			} else {
				var agentID string
				if err := json.Unmarshal(req.AgentID, &agentID); err != nil || agentID == "" {
					view.JSONError(c, 400, "invalid agent_id")
					return
				}
				if agentRepo != nil {
					agents, err := agentRepo.FindByIDs(c.Request.Context(), []string{agentID})
					if err != nil || len(agents) == 0 {
						log.Printf("[conv] agent not found: id=%s err=%v", agentID, err)
						view.JSONError(c, 400, "agent not found")
						return
					}
					if agents[0].UserID != userID {
						view.JSONError(c, 403, "access denied")
						return
					}
					resp["agent_name"] = agents[0].Name
				}
				if err := convRepo.UpdateAgentID(c.Request.Context(), convID, &agentID); err != nil {
					log.Printf("[conv] UpdateAgentID error: %v", err)
					view.JSONError(c, 500, "update agent_id failed")
					return
				}
				resp["agent_id"] = agentID
				updated = true
			}
		}

		// 处理 title
		if req.Title != "" {
			if err := convRepo.Rename(c.Request.Context(), convID, req.Title); err != nil {
				log.Printf("[conv] Rename error: %v", err)
				view.JSONError(c, 500, "rename failed")
				return
			}
			resp["title"] = req.Title
			updated = true
		}

		if !updated {
			view.JSONError(c, 400, "nothing to update")
			return
		}

		view.JSONOK(c, resp)
	}
}

// stopChat 显式终止运行中的 chat（ReAct 循环）。
// 通过关闭 chatStops 注册的 channel 传播终止信号；需会话归属校验。
func stopChat(convRepo *service.ConversationRepo) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			ConversationID string `json:"conversation_id"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || req.ConversationID == "" {
			view.JSONError(c, 400, "conversation_id is required")
			return
		}
		if _, ok := requireConversationOwner(c, convRepo, req.ConversationID); !ok {
			return
		}
		if chatStops.Stop(req.ConversationID) {
			log.Printf("[chat] stop signal sent: conv=%s", req.ConversationID)
			view.JSONOK(c, gin.H{"stopped": true})
			return
		}
		view.JSONOK(c, gin.H{"stopped": false, "reason": "no running chat"})
	}
}

func deleteConversation(convRepo *service.ConversationRepo, destroyer *agent.EphemeralDestroyer) gin.HandlerFunc {
	return func(c *gin.Context) {
		convID := c.Param("id")
		if _, ok := requireConversationOwner(c, convRepo, convID); !ok {
			return
		}

		// 无痕会话：硬销毁（Stage A 同步隐藏 + 入队 Stage B 物理删除），不做软删
		ephemeral, err := destroyer.IsEphemeral(c.Request.Context(), convID)
		if err != nil {
			log.Printf("[conv] IsEphemeral error: id=%s err=%v", convID, err)
			view.JSONError(c, 500, "query conversation failed")
			return
		}
		if ephemeral {
			if err := destroyer.BeginDestroy(c.Request.Context(), convID, c.GetString("user_id")); err != nil {
				log.Printf("[conv] ephemeral destroy error: id=%s err=%v", convID, err)
				view.JSONError(c, 500, "destroy failed")
				return
			}
			log.Printf("[conv] ephemeral conversation destroyed: id=%s", convID)
			view.JSONOK(c, gin.H{"status": "purge_scheduled"})
			return
		}

		if err := convRepo.SoftDelete(c.Request.Context(), convID); err != nil {
			log.Printf("[conv] Delete error: %v", err)
			view.JSONError(c, 500, "delete failed")
			return
		}
		view.JSONOK(c, gin.H{"status": "deleted"})
	}
}

// restoreConversation — 恢复已归档（软删）的会话。
func restoreConversation(convRepo *service.ConversationRepo) gin.HandlerFunc {
	return func(c *gin.Context) {
		convID := c.Param("id")
		if _, ok := requireConversationOwner(c, convRepo, convID); !ok {
			return
		}
		if err := convRepo.Restore(c.Request.Context(), convID); err != nil {
			log.Printf("[conv] Restore error: id=%s err=%v", convID, err)
			view.JSONError(c, 500, "restore failed")
			return
		}
		view.JSONOK(c, gin.H{"status": "restored"})
	}
}

// updateConversationMode — 切换会话模式（work/plan）。
// 模式只能由用户/客户端显式切换（客户端循环胶囊 / Tab 快捷键），LLM 无任何控制权。
func updateConversationMode(convRepo *service.ConversationRepo) gin.HandlerFunc {
	return func(c *gin.Context) {
		convID := c.Param("id")
		if _, ok := requireConversationOwner(c, convRepo, convID); !ok {
			return
		}
		var req struct {
			Mode string `json:"mode"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			view.JSONError(c, 400, "invalid request")
			return
		}
		if req.Mode != model.ConvModeWork && req.Mode != model.ConvModePlan {
			view.JSONError(c, 400, "mode must be work or plan")
			return
		}
		if err := convRepo.SetMode(c.Request.Context(), convID, req.Mode); err != nil {
			log.Printf("[conv] SetMode error: %v", err)
			view.JSONError(c, 500, "update mode failed")
			return
		}
		log.Printf("[conv] mode switched: conv=%s mode=%s (user=%s)", convID[:8], req.Mode, c.GetString("user_id"))
		view.JSONOK(c, gin.H{"id": convID, "mode": req.Mode})
	}
}

// updateConversationEphemeral — 切换已有会话的无痕标记。
// 置 true 时经 notifySessionEnd 补挂 session_end 销毁任务（否则闲置老会话会「标了却不销毁」，
// 现有 debounce/销毁链路靠该任务接管）；默认会话禁止无痕（400，避免默认会话被自动销毁）。
func updateConversationEphemeral(convRepo *service.ConversationRepo,
	notifySessionEnd func(userID, convID, userMsgID string)) gin.HandlerFunc {
	return func(c *gin.Context) {
		convID := c.Param("id")
		conv, ok := requireConversationOwner(c, convRepo, convID)
		if !ok {
			return
		}
		var req struct {
			Ephemeral bool `json:"ephemeral"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			view.JSONError(c, 400, "invalid request")
			return
		}
		userID := c.GetString("user_id")
		if req.Ephemeral && conv.IsDefault {
			view.JSONError(c, 400, "默认会话不能设为无痕")
			return
		}
		if err := convRepo.UpdateExtraField(c.Request.Context(), convID, func(extra *model.ConversationExtra) {
			extra.Ephemeral = req.Ephemeral
		}); err != nil {
			log.Printf("[conv] SetEphemeral error: id=%s err=%v", convID, err)
			view.JSONError(c, 500, "update ephemeral failed")
			return
		}
		if req.Ephemeral {
			notifySessionEnd(userID, convID, "")
		}
		log.Printf("[conv] ephemeral switched: conv=%s ephemeral=%v (user=%s)", convID, req.Ephemeral, userID)
		view.JSONOK(c, gin.H{"id": convID, "ephemeral": req.Ephemeral})
	}
}

// getConversationPlan — 获取当前会话的执行计划（todo，前端展示用）。
func getConversationPlan(convRepo *service.ConversationRepo, planRepo *service.ConversationPlanRepo) gin.HandlerFunc {
	return func(c *gin.Context) {
		convID := c.Param("id")
		if _, ok := requireConversationOwner(c, convRepo, convID); !ok {
			return
		}
		userID := c.GetString("user_id")
		plan, err := planRepo.Get(c.Request.Context(), convID, userID)
		if err != nil {
			log.Printf("[plan] get error: %v", err)
			view.JSONError(c, 500, "读取计划失败")
			return
		}
		if plan == nil {
			view.JSONOK(c, gin.H{"goal": "", "steps": []model.PlanStep{}})
			return
		}
		view.JSONOK(c, gin.H{
			"goal":  plan.Goal,
			"steps": service.ParsePlanSteps(plan),
		})
	}
}

// convModeOrDefault 会话模式归一化：空值按 work、历史 strict 档按 plan 返回。
// 列表/默认会话接口必须带上 mode —— 客户端 Conversation.mode 依赖它做权威值，
// 缺失会让 UI 恒显示 work，而服务端仍按库里的 plan 强制只读（静默失配）。
func convModeOrDefault(mode string) string {
	return model.NormalizeConvMode(mode)
}
