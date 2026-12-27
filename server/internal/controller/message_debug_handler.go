package controller

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"go.uber.org/zap"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/view"
)

// MessageDebugHandler — 消息调试查询（管理端）
type MessageDebugHandler struct {
	msgRepo    *service.MessageRepo
	memRepo    *service.UserMemoryRepo
	noteRepo   *service.NoteRepo
	costRepo   *service.LlmCostRepo
	priceRepo  *service.LlmPriceRepo
	personRepo *service.PersonRepo
}

func NewMessageDebugHandler(msgRepo *service.MessageRepo, memRepo *service.UserMemoryRepo, noteRepo *service.NoteRepo, costRepo *service.LlmCostRepo, priceRepo *service.LlmPriceRepo, personRepo *service.PersonRepo) *MessageDebugHandler {
	return &MessageDebugHandler{msgRepo: msgRepo, memRepo: memRepo, noteRepo: noteRepo, costRepo: costRepo, priceRepo: priceRepo, personRepo: personRepo}
}

// GetMessageDebug 返回以指定用户消息为锚点的一轮完整消息（不含重量级字段）。
func (h *MessageDebugHandler) GetMessageDebug(c *gin.Context) {
	msgID := c.Param("id")
	if msgID == "" {
		view.JSONError(c, 400, "缺少消息 ID")
		return
	}

	anchor, err := h.msgRepo.GetByID(c.Request.Context(), msgID)
	if err != nil || anchor == nil {
		logging.L().Error(fmt.Sprintf("[debug] get anchor msg %s", msgID), zap.Error(err))
		view.JSONError(c, 404, "消息不存在")
		return
	}
	if anchor.Role != "user" {
		view.JSONError(c, 400, "仅支持以用户消息为锚点")
		return
	}

	// 获取该时间点之后的消息，limit 默认 200，可通过 query 参数覆盖
	limit := 200
	if l, err := strconv.Atoi(c.Query("limit")); err == nil && l > 0 && l <= 1000 {
		limit = l
	}
	msgs, err := h.msgRepo.GetMessagesSince(c.Request.Context(), anchor.ConversationID, anchor.CreatedAt, limit)
	if err != nil {
		logging.L().Error("[debug] GetMessagesSince", zap.Error(err))
		view.JSONError(c, 500, "查询消息失败")
		return
	}

	// 截取到下一个 user 消息之前
	roundMsgs := cutRound(msgs, msgID)

	// 本条 user 消息直接引起的 LLM 消耗（元）；查价/聚合失败显式 500，不降级返回 0。
	prices, err := h.priceRepo.List(c.Request.Context())
	if err != nil {
		logging.L().Error(fmt.Sprintf("[debug] message cost prices msg=%s", msgID), zap.Error(err))
		view.JSONError(c, 500, "查询消息消耗失败")
		return
	}
	cost, err := h.costRepo.AnchorCost(c.Request.Context(), msgID, prices)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[debug] message cost msg=%s", msgID), zap.Error(err))
		view.JSONError(c, 500, "查询消息消耗失败")
		return
	}

	view.JSONOK(c, gin.H{
		"anchor_msg":     cleanForDebug(anchor),
		"round_messages": cleanForDebugList(roundMsgs),
		"cost":           cost,
	})
}

// GetMessageDebugDetail 返回单条消息的指定重量级字段。
func (h *MessageDebugHandler) GetMessageDebugDetail(c *gin.Context) {
	msgID := c.Param("id")
	field := c.Query("field")
	if field != "request_json" && field != "extra" {
		view.JSONError(c, 400, "field 必须为 request_json 或 extra")
		return
	}

	msg, err := h.msgRepo.GetByID(c.Request.Context(), msgID)
	if err != nil || msg == nil {
		logging.L().Error(fmt.Sprintf("[debug] get msg %s", msgID), zap.Error(err))
		view.JSONError(c, 404, "消息不存在")
		return
	}

	var value *string
	switch field {
	case "request_json":
		value = msg.RequestJSON
	case "extra":
		value = msg.Extra
	}

	view.JSONOK(c, gin.H{
		"id":    msg.ID,
		"field": field,
		"value": value,
	})
}

// cutRound 从消息列表中截取以 anchorID 开头到下一个 user 消息之间的一轮。
func cutRound(msgs []model.Message, anchorID string) []model.Message {
	var result []model.Message
	started := false
	for i := range msgs {
		m := &msgs[i]
		if m.ID == anchorID {
			started = true
		}
		if !started {
			continue
		}
		if m.Role == "user" && m.ID != anchorID {
			break
		}
		result = append(result, *m)
	}
	return result
}

// cleanForDebug 清除调试字段，但保留 request_json 和 extra（供 detail API 使用）。
func cleanForDebug(msg *model.Message) model.Message {
	c := *msg
	// 不返回重量级字段，由 detail API 懒加载
	c.RequestJSON = nil
	c.ResponseJSON = nil
	c.Extra = nil
	return c
}

// LookupResource 根据 type + id 查询资源内容。
func (h *MessageDebugHandler) LookupResource(c *gin.Context) {
	userID := c.GetString("user_id")
	typ := c.Query("type")
	id := c.Query("id")
	msgID := c.Query("message_id")

	ownerID := userID
	if typ == "person" {
		if strings.TrimSpace(msgID) == "" {
			view.JSONError(c, 400, "person 查询必须带 message_id")
			return
		}
		var err error
		ownerID, err = h.personLookupOwner(c.Request.Context(), userID, msgID)
		if err != nil {
			view.JSONError(c, 404, err.Error())
			return
		}
	}

	content, err := h.lookupContent(c.Request.Context(), ownerID, typ, id)
	if err != nil {
		view.JSONError(c, 404, err.Error())
		return
	}

	view.JSONOK(c, gin.H{"type": typ, "id": id, "content": content})
}

// LookupResourcesBatch 批量查询资源内容（person 项必带 message_id，按消息所属用户查、只认 active）。
func (h *MessageDebugHandler) LookupResourcesBatch(c *gin.Context) {
	userID := c.GetString("user_id")
	var reqItems []struct {
		Type      string `json:"type"`
		ID        string `json:"id"`
		MessageID string `json:"message_id"`
	}
	if err := c.ShouldBindJSON(&reqItems); err != nil {
		view.JSONError(c, 400, "请求格式错误")
		return
	}
	ownerByMsg := make(map[string]string)
	resolveOwner := func(msgID string) (string, error) {
		if msgID == "" {
			return "", fmt.Errorf("person 查询必须带 message_id")
		}
		if owner, ok := ownerByMsg[msgID]; ok {
			return owner, nil
		}
		owner, err := h.personLookupOwner(c.Request.Context(), userID, msgID)
		if err != nil {
			return "", err
		}
		ownerByMsg[msgID] = owner
		return owner, nil
	}
	for _, item := range reqItems {
		if item.Type == "person" && strings.TrimSpace(item.MessageID) == "" {
			view.JSONError(c, 400, "person 查询必须带 message_id")
			return
		}
	}
	results := make([]gin.H, 0, len(reqItems))
	for _, item := range reqItems {
		ownerID := userID
		if item.Type == "person" {
			owner, err := resolveOwner(strings.TrimSpace(item.MessageID))
			if err != nil {
				results = append(results, gin.H{"type": item.Type, "id": item.ID, "content": "(未找到)"})
				continue
			}
			ownerID = owner
		}
		content, err := h.lookupContent(c.Request.Context(), ownerID, item.Type, item.ID)
		if err != nil {
			content = "(未找到)"
		}
		results = append(results, gin.H{"type": item.Type, "id": item.ID, "content": content})
	}
	view.JSONOK(c, gin.H{"results": results})
}

// personLookupOwner 按 message_id 查消息所属 user_id（必须属于当前登录用户，admin 跨账号不可见）。
func (h *MessageDebugHandler) personLookupOwner(ctx context.Context, sessionUserID, msgID string) (string, error) {
	msgID = strings.TrimSpace(msgID)
	if h.msgRepo == nil {
		logging.L().Error("[debug] person lookup: msgRepo is nil (wiring bug)")
		return "", fmt.Errorf("消息不存在")
	}
	msg, err := h.msgRepo.GetByIDColsForUser(ctx, sessionUserID, msgID, "id", "user_id")
	if err != nil {
		logging.L().Warn(fmt.Sprintf("[debug] person lookup message owner msg=%s", msgID), zap.Error(err))
		return "", fmt.Errorf("消息不存在")
	}
	if msg == nil || msg.UserID == "" {
		return "", fmt.Errorf("消息不存在")
	}
	return msg.UserID, nil
}

func (h *MessageDebugHandler) lookupContent(ctx context.Context, userID, typ, id string) (string, error) {
	switch typ {
	case "memory":
		mem, err := h.memRepo.FindByID(ctx, userID, id)
		if err != nil || mem == nil {
			return "", fmt.Errorf("记忆不存在")
		}
		return mem.MemoryValue, nil
	case "note":
		notes, err := h.noteRepo.GetByIDsAndUser(ctx, []string{id}, userID)
		if err != nil || len(notes) == 0 {
			return "", fmt.Errorf("笔记不存在")
		}
		return notes[0].Content, nil
	case "history":
		msg, err := h.msgRepo.GetByID(ctx, id)
		if err != nil || msg == nil {
			return "", fmt.Errorf("消息不存在")
		}
		return msg.Content, nil
	case "person":
		return h.lookupPersonContent(ctx, userID, id)
	default:
		return "", fmt.Errorf("不支持的类型: %s", typ)
	}
}

// lookupPersonContent 人物卡摘要查询（只认 active；先按 id，未命中按规范化主名/别名返候选摘要）。
func (h *MessageDebugHandler) lookupPersonContent(ctx context.Context, userID, id string) (string, error) {
	if h.personRepo == nil {
		logging.L().Error("[debug] person lookup: personRepo is nil (wiring bug)")
		return "", fmt.Errorf("人物不存在")
	}
	id = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(id), "p:"))
	if id == "" {
		return "", fmt.Errorf("人物不存在")
	}
	p, err := h.personRepo.FindActiveByID(ctx, userID, id)
	if err != nil {
		logging.L().Warn("[debug] person lookup by id failed", zap.Error(err))
		return "", fmt.Errorf("人物不存在")
	}
	if p != nil {
		return personDebugSummary(p), nil
	}
	// 别名/名字候选：规范化相等。
	all, err := h.personRepo.ListAllActive(ctx, userID)
	if err != nil {
		logging.L().Warn("[debug] person lookup candidates failed", zap.Error(err))
		return "", fmt.Errorf("人物不存在")
	}
	nrm := service.NormalizePersonText(id)
	var candidates []string
	for i := range all {
		if service.PersonHasNameOrAlias(&all[i], nrm) {
			candidates = append(candidates, personDebugSummary(&all[i]))
		}
	}
	if len(candidates) == 0 {
		return "", fmt.Errorf("人物不存在")
	}
	return "候选:\n" + strings.Join(candidates, "\n---\n"), nil
}

func personDebugSummary(p *model.Person) string {
	aliases, err := service.DecodePersonAliases(p.Aliases)
	if err != nil {
		logging.L().Warn("[debug] decode person aliases failed", zap.String("person_id", p.ID), zap.Error(err))
	}
	var b strings.Builder
	b.WriteString(p.Name)
	if len(aliases) > 0 {
		b.WriteString("（别名: " + strings.Join(aliases, " / ") + "）")
	}
	if p.Circle != "" {
		b.WriteString(" [" + p.Circle + "]")
	}
	if p.Relation != "" {
		b.WriteString(" " + p.Relation)
	}
	if p.IsCore {
		b.WriteString(" · 核心关系")
	}
	if strings.TrimSpace(p.Summary) != "" {
		b.WriteString("\n" + p.Summary)
	}
	return b.String()
}

func cleanForDebugList(msgs []model.Message) []model.Message {
	out := make([]model.Message, len(msgs))
	for i := range msgs {
		out[i] = cleanForDebug(&msgs[i])
	}
	return out
}
