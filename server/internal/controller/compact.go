package controller

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"fmt"
	"go.uber.org/zap"
	"xhan-helper/internal/agent"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/view"
)

// compactConversation POST /api/conversations/:id/compact — 手动压缩（同步等待摘要完成）。
func compactConversation(orch *agent.Orchestrator, convRepo *service.ConversationRepo, agentRepo *service.AgentRepo, runtime *service.ConversationRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		convID := c.Param("id")
		conv, ok := requireConversationOwner(c, convRepo, convID)
		if !ok {
			return
		}
		if runtime.IsRunning(convID) {
			view.JSONError(c, http.StatusConflict, "正在生成，稍后再试")
			return
		}
		userID := c.GetString("user_id")
		opts := agent.ManualCompactionOptions{Mode: model.NormalizeConvMode(conv.Mode)}
		if conv.AgentID != nil && *conv.AgentID != "" && agentRepo != nil {
			if a, err := agentRepo.FindByID(c.Request.Context(), *conv.AgentID, userID); err != nil {
				logging.L().Warn(fmt.Sprintf("[compact] load agent error (degraded to default prompt): conv=%s", convID), zap.Error(err))
			} else if a != nil {
				opts.AgentPrompt = a.SystemPrompt
			}
		}
		comp, err := orch.CompactConversationNow(userID, convID, opts)
		if err != nil {
			switch {
			case errors.Is(err, agent.ErrNothingToCompact):
				view.JSONOK(c, gin.H{"status": "nothing_to_compact"})
			case errors.Is(err, agent.ErrCompactionInProgress):
				view.JSONError(c, http.StatusConflict, "正在压缩")
			case errors.Is(err, service.ErrCompactionBoundaryStale):
				logging.L().Warn(fmt.Sprintf("[compact] manual compaction boundary stale: conv=%s", convID), zap.Error(err))
				view.JSONError(c, http.StatusConflict, "会话内容已变化，请重新压缩")
			case errors.Is(err, agent.ErrConversationInactive):
				view.JSONError(c, http.StatusNotFound, "conversation not found")
			default:
				logging.L().Error(fmt.Sprintf("[compact] manual compaction failed: conv=%s", convID), zap.Error(err))
				view.JSONError(c, http.StatusInternalServerError, "压缩失败，请稍后重试")
			}
			return
		}
		view.JSONOK(c, gin.H{
			"status": "ok",
			"compaction": gin.H{
				"id":            comp.ID,
				"tokens_before": comp.TokensBefore,
				"tokens_after":  comp.TokensAfter,
				"created_at":    comp.CreatedAt,
			},
		})
	}
}

// listConversationCompactions GET /api/admin/conversations/:id/compactions — admin 只读分页。
func listConversationCompactions(repo *service.ConversationCompactionRepo) gin.HandlerFunc {
	return func(c *gin.Context) {
		if repo == nil {
			view.JSONError(c, http.StatusInternalServerError, "compaction repo unavailable")
			return
		}
		convID := c.Param("id")
		limit := 20
		if v := c.Query("limit"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				limit = n
			}
		}
		if limit > 100 {
			limit = 100
		}
		offset := 0
		if v := c.Query("offset"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n >= 0 {
				offset = n
			}
		}
		rows, total, err := repo.ListByConversation(c.Request.Context(), convID, limit, offset)
		if err != nil {
			logging.L().Error(fmt.Sprintf("[compaction] admin list failed: conv=%s", convID), zap.Error(err))
			view.JSONError(c, http.StatusInternalServerError, "query compactions failed")
			return
		}
		view.JSONOK(c, gin.H{
			"compactions": rows,
			"total":       total,
			"limit":       limit,
			"offset":      offset,
		})
	}
}
