package controller

import (
	"strings"

	"github.com/gin-gonic/gin"

	"fmt"
	"go.uber.org/zap"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/service"
	"xhan-helper/internal/view"
)

const maxMessageCostIDs = 100

// getMessageCosts 返回会话内指定 user 消息的 LLM 消耗摘要（仅限本人会话内正常 user 消息）。
func getMessageCosts(msgRepo *service.MessageRepo, convRepo *service.ConversationRepo,
	costRepo *service.LlmCostRepo, priceRepo *service.LlmPriceRepo) gin.HandlerFunc {
	return func(c *gin.Context) {
		convID := c.Param("id")
		if _, ok := requireConversationOwner(c, convRepo, convID); !ok {
			return
		}
		ids := parseMessageCostIDs(c.Query("ids"))
		if len(ids) == 0 {
			view.JSONOK(c, gin.H{"costs": map[string]service.AnchorCostSummary{}})
			return
		}
		if len(ids) > maxMessageCostIDs {
			view.JSONError(c, 400, "ids 数量超出上限")
			return
		}
		ctx := c.Request.Context()
		userID := c.GetString("user_id")
		msgs, err := msgRepo.GetUserConversationMessagesByIDs(ctx, convID, userID, ids)
		if err != nil {
			logging.L().Error(fmt.Sprintf("[message-cost] query messages conv=%s", convID), zap.Error(err))
			view.JSONError(c, 500, "查询消息消耗失败")
			return
		}
		if len(msgs) == 0 {
			view.JSONOK(c, gin.H{"costs": map[string]service.AnchorCostSummary{}})
			return
		}
		allowed := make([]string, 0, len(msgs))
		for i := range msgs {
			allowed = append(allowed, msgs[i].ID)
		}
		prices, err := priceRepo.List(ctx)
		if err != nil {
			logging.L().Error(fmt.Sprintf("[message-cost] list prices conv=%s", convID), zap.Error(err))
			view.JSONError(c, 500, "查询消息消耗失败")
			return
		}
		costs, err := costRepo.AnchorCostSummaries(ctx, allowed, prices)
		if err != nil {
			logging.L().Error(fmt.Sprintf("[message-cost] anchor summaries conv=%s", convID), zap.Error(err))
			view.JSONError(c, 500, "查询消息消耗失败")
			return
		}
		view.JSONOK(c, gin.H{"costs": costs})
	}
}

// parseMessageCostIDs 解析逗号分隔 ID：trim、去重、丢弃空串，保持首次出现顺序。
func parseMessageCostIDs(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	seen := make(map[string]bool, len(parts))
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		id := strings.TrimSpace(p)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}
