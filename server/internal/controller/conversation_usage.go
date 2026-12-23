package controller

import (
	"encoding/json"
	"log"
	"time"

	"github.com/gin-gonic/gin"

	"xhan-helper/internal/agent"
	"xhan-helper/internal/config"
	"xhan-helper/internal/service"
	"xhan-helper/internal/view"
)

// getConversationUsage 返回会话的上下文 token 用量与消耗金额。
// GET /api/conversations/:id/usage
func getConversationUsage(
	convRepo *service.ConversationRepo,
	msgRepo *service.MessageRepo,
	compRepo *service.ConversationCompactionRepo,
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

		// 窗口起点：最新合法 compaction（through 消息物理存在）的 through 消息时间；无合法 compaction 用零值（整会话成本）。
		var windowStart time.Time
		if compRepo == nil {
			log.Printf("[conv] usage compaction repo not configured, falling back to full conversation cost")
		} else if comp, throughRow, err := compRepo.LatestValid(ctx, convID, msgRepo); err != nil {
			log.Printf("[conv] usage LatestValid compaction error: %v", err)
		} else if comp != nil && throughRow != nil {
			windowStart = throughRow.CreatedAt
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
