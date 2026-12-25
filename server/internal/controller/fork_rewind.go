package controller

import (
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"fmt"
	"go.uber.org/zap"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/view"
)

func writeForkRewindError(c *gin.Context, err error, fork bool) {
	boundaryMsg := "该消息不能作为回退目标"
	if fork {
		boundaryMsg = "该消息不能作为分叉边界"
	}
	switch {
	case errors.Is(err, service.ErrTitleTooLong):
		logging.L().Warn(fmt.Sprintf("[fork_rewind] title too long: conv=%s", c.Param("id")), zap.Error(err))
		view.JSONError(c, http.StatusBadRequest, "标题不能超过 200 字")
	case errors.Is(err, service.ErrMessageBoundary):
		logging.L().Warn(fmt.Sprintf("[fork_rewind] invalid message boundary: conv=%s", c.Param("id")), zap.Error(err))
		view.JSONError(c, http.StatusBadRequest, boundaryMsg)
	case errors.Is(err, service.ErrMessageNotFound):
		logging.L().Info(fmt.Sprintf("[fork_rewind] message not found: conv=%s", c.Param("id")), zap.Error(err))
		view.JSONError(c, http.StatusNotFound, "message not found")
	case errors.Is(err, service.ErrConversationNotFound):
		logging.L().Info(fmt.Sprintf("[fork_rewind] conversation not found: conv=%s", c.Param("id")), zap.Error(err))
		view.JSONError(c, http.StatusNotFound, "conversation not found")
	case errors.Is(err, service.ErrConversationForbidden):
		logging.L().Warn(fmt.Sprintf("[fork_rewind] forbidden: conv=%s", c.Param("id")), zap.Error(err))
		view.JSONError(c, http.StatusForbidden, "access denied")
	case errors.Is(err, service.ErrConversationArchived):
		logging.L().Warn(fmt.Sprintf("[fork_rewind] archived conversation: conv=%s", c.Param("id")), zap.Error(err))
		view.JSONError(c, http.StatusConflict, "归档会话需先恢复")
	case errors.Is(err, service.ErrConversationNotTopLevel):
		logging.L().Warn(fmt.Sprintf("[fork_rewind] non-top-level conversation: conv=%s", c.Param("id")), zap.Error(err))
		view.JSONError(c, http.StatusConflict, "子会话不支持该操作")
	case errors.Is(err, service.ErrForkEphemeralForbidden):
		logging.L().Warn(fmt.Sprintf("[fork_rewind] ephemeral fork forbidden: conv=%s", c.Param("id")), zap.Error(err))
		view.JSONError(c, http.StatusConflict, "无痕会话不支持分叉")
	case errors.Is(err, service.ErrConversationRunning):
		logging.L().Warn(fmt.Sprintf("[fork_rewind] conversation chat running: conv=%s", c.Param("id")), zap.Error(err))
		view.JSONError(c, http.StatusConflict, "正在生成，请先停止")
	default:
		logging.L().Error(fmt.Sprintf("[fork_rewind] unexpected error (fork=%v): conv=%s", fork, c.Param("id")), zap.Error(err))
		view.JSONError(c, http.StatusInternalServerError, "操作失败，请稍后重试")
	}
}

// forkConversation POST /api/conversations/:id/fork — 从边界消息分叉出新会话（完整可见历史）。
func forkConversation(convRepo *service.ConversationRepo, agentRepo *service.AgentRepo) gin.HandlerFunc {
	return func(c *gin.Context) {
		convID := c.Param("id")
		if _, ok := requireConversationOwner(c, convRepo, convID); !ok {
			return
		}
		var req struct {
			MessageID string `json:"message_id"`
			Title     string `json:"title"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.MessageID) == "" {
			logging.L().Warn(fmt.Sprintf("[fork_rewind] invalid fork request: conv=%s", convID), zap.Error(err))
			view.JSONError(c, http.StatusBadRequest, "invalid request")
			return
		}
		userID := c.GetString("user_id")
		conv, err := convRepo.ForkConversation(c.Request.Context(), service.ForkInput{
			UserID:         userID,
			ConversationID: convID,
			MessageID:      req.MessageID,
			Title:          req.Title,
		})
		if err != nil {
			writeForkRewindError(c, err, true)
			return
		}
		agentName := ""
		if conv.AgentID != nil && *conv.AgentID != "" && agentRepo != nil {
			a, aerr := agentRepo.FindByID(c.Request.Context(), *conv.AgentID, userID)
			if aerr != nil {
				logging.L().Error(fmt.Sprintf("[fork_rewind] lookup agent conv=%s agent=%s", conv.ID, *conv.AgentID), zap.Error(aerr))
			} else if a != nil {
				agentName = a.Name
			}
		}
		view.JSONOK(c, gin.H{
			"id":                          conv.ID,
			"user_id":                     conv.UserID,
			"title":                       conv.Title,
			"is_default":                  conv.IsDefault,
			"ephemeral":                   false,
			"agent_id":                    conv.AgentID,
			"agent_name":                  agentName,
			"mode":                        model.NormalizeConvMode(conv.Mode),
			"created_at":                  conv.CreatedAt,
			"updated_at":                  conv.UpdatedAt,
			"forked_from_conversation_id": conv.ForkedFromConvID,
			"forked_from_message_id":      conv.ForkedFromMsgID,
		})
	}
}

// rewindConversation POST /api/conversations/:id/rewind — 会话回退（user 目标隐藏目标本身及其后消息；assistant 目标保留目标、隐藏其后）。
func rewindConversation(convRepo *service.ConversationRepo) gin.HandlerFunc {
	return func(c *gin.Context) {
		convID := c.Param("id")
		if _, ok := requireConversationOwner(c, convRepo, convID); !ok {
			return
		}
		var req struct {
			MessageID string `json:"message_id"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.MessageID) == "" {
			logging.L().Warn(fmt.Sprintf("[fork_rewind] invalid rewind request: conv=%s", convID), zap.Error(err))
			view.JSONError(c, http.StatusBadRequest, "invalid request")
			return
		}
		userID := c.GetString("user_id")
		err := convRepo.RewindConversation(c.Request.Context(), service.RewindInput{
			UserID:         userID,
			ConversationID: convID,
			MessageID:      req.MessageID,
		})
		if err != nil {
			writeForkRewindError(c, err, false)
			return
		}
		view.JSONOK(c, gin.H{
			"status":          "rewound",
			"conversation_id": convID,
			"message_id":      req.MessageID,
		})
	}
}
