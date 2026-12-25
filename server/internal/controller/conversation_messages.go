package controller

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/gin-gonic/gin"

	"fmt"
	"go.uber.org/zap"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/view"
)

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
			logging.L().Error("[conv] GetMessages", zap.Error(err))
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
			logging.L().Warn(fmt.Sprintf("[conv] parse artifacts_json msg=%s", msgs[i].ID), zap.Error(err))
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
		logging.L().Warn("[conv] expand artifacts", zap.Error(err))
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
			logging.L().Warn(fmt.Sprintf("[conv] parse image_cards_json msg=%s", msgs[i].ID), zap.Error(err))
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
		logging.L().Warn("[conv] expand image_cards", zap.Error(err))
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
			logging.L().Error("[conv] GetMessagesCursor", zap.Error(err))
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
		logging.L().Error(fmt.Sprintf("[conv] parse extra id=%s", conv.ID), zap.Error(err))
		return false
	}
	return extra.Ephemeral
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
			logging.L().Error("[conv] DeleteMessage", zap.Error(err))
			view.JSONError(c, 500, "delete message failed")
			return
		}
		view.JSONOK(c, gin.H{"deleted": true})
	}
}
