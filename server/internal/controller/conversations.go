package controller

import (
	"encoding/json"
	"errors"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"

	"fmt"
	"go.uber.org/zap"
	"xhan-helper/internal/agent"
	"xhan-helper/internal/logging"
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
			logging.L().Error("[conv] FindDefaultByUser", zap.Error(err))
		}
		if conv == nil {
			conv = &model.Conversation{
				ID:        uuid.New().String(),
				UserID:    userID,
				IsDefault: true,
			}
			if err := convRepo.Create(c.Request.Context(), conv); err != nil {
				logging.L().Error("[conv] CreateDefault", zap.Error(err))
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
				logging.L().Error("[conv] default conv agent lookup", zap.Error(err))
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
					logging.L().Warn(fmt.Sprintf("[conv] createConversation agent not found: id=%s", req.AgentID), zap.Error(err))
					view.JSONError(c, 400, "agent not found")
					return
				}
			}
			conv.AgentID = &req.AgentID
		}

		if err := convRepo.Create(c.Request.Context(), conv); err != nil {
			logging.L().Error("[conv] CreateConversation", zap.Error(err))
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
				logging.L().Error("[conv] agent lookup", zap.Error(err))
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
			logging.L().Error("[conv] List", zap.Error(err))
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
					logging.L().Error("[conv] FindByIDs", zap.Error(err))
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
			if conv.ForkedFromConvID != nil && *conv.ForkedFromConvID != "" {
				m["forked_from_conversation_id"] = *conv.ForkedFromConvID
			}
			if conv.ForkedFromMsgID != nil && *conv.ForkedFromMsgID != "" {
				m["forked_from_message_id"] = *conv.ForkedFromMsgID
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
// 隐藏会话（主动任务 worker）对任何请求者一律 404（Hidden 判定先于归属检查，避免用 403/404 区分存在性）。
// 返回会话对象供调用方复用（避免同一请求二次查询）。
func requireConversationOwner(c *gin.Context, convRepo *service.ConversationRepo, convID string) (*model.Conversation, bool) {
	conv, err := convRepo.FindByID(c.Request.Context(), convID)
	if err != nil {
		// FindByID 查不到返回 (nil, nil)，所以 err != nil 一定是真故障——
		// 不能折叠成 404，否则用户看到"会话不存在"、日志里什么都没有。
		logging.L().Error(fmt.Sprintf("[conv] FindByID conv=%s", convID), zap.Error(err))
		view.JSONError(c, 500, "query conversation failed")
		return nil, false
	}
	if conv == nil || conv.Hidden {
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
				logging.L().Error("[conv] SetPinned", zap.Error(err))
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
					logging.L().Error("[conv] UpdateAgentID (unbind)", zap.Error(err))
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
						logging.L().Warn(fmt.Sprintf("[conv] agent not found: id=%s", agentID), zap.Error(err))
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
					logging.L().Error("[conv] UpdateAgentID", zap.Error(err))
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
				logging.L().Error("[conv] Rename", zap.Error(err))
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
// 通过 ConversationRuntime.Stop 关闭该会话全部活跃 token；需会话归属校验。
func stopChat(convRepo *service.ConversationRepo, runtime *service.ConversationRuntime) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			ConversationID string `json:"conversation_id"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || req.ConversationID == "" {
			logging.L().Warn("[chat] stop invalid request", zap.Error(err))
			view.JSONError(c, 400, "conversation_id is required")
			return
		}
		if _, ok := requireConversationOwner(c, convRepo, req.ConversationID); !ok {
			return
		}
		if runtime.Stop(req.ConversationID) {
			logging.S().Infof("[chat] stop signal sent: conv=%s", req.ConversationID)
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
			logging.L().Error(fmt.Sprintf("[conv] IsEphemeral id=%s", convID), zap.Error(err))
			view.JSONError(c, 500, "query conversation failed")
			return
		}
		if ephemeral {
			if err := destroyer.BeginDestroy(c.Request.Context(), convID, c.GetString("user_id")); err != nil {
				logging.L().Error(fmt.Sprintf("[conv] ephemeral destroy id=%s", convID), zap.Error(err))
				view.JSONError(c, 500, "destroy failed")
				return
			}
			logging.S().Infof("[conv] ephemeral conversation destroyed: id=%s", convID)
			view.JSONOK(c, gin.H{"status": "purge_scheduled"})
			return
		}

		if err := convRepo.SoftDelete(c.Request.Context(), convID); err != nil {
			logging.L().Error("[conv] Delete", zap.Error(err))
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
			logging.L().Error(fmt.Sprintf("[conv] Restore id=%s", convID), zap.Error(err))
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
			logging.L().Error("[conv] SetMode", zap.Error(err))
			view.JSONError(c, 500, "update mode failed")
			return
		}
		logging.S().Infof("[conv] mode switched: conv=%s mode=%s (user=%s)", convID[:8], req.Mode, c.GetString("user_id"))
		view.JSONOK(c, gin.H{"id": convID, "mode": req.Mode})
	}
}

// updateConversationEphemeral — 切换已有会话的无痕标记。
// 置 true 时经 notifyIdle 重置空闲后处理任务（否则闲置老会话会「标了却不销毁」）；
// 默认会话禁止无痕（400，避免默认会话被自动销毁）。
// 切换走 ConversationRepo.UpdateEphemeral（与 BeginPurge 共用 extraLock + 事务条件更新）：
// 已被销毁/隐藏的会话返回 404 不复活；PATCH false 与 BeginPurge 竞争时串行化。
func updateConversationEphemeral(convRepo *service.ConversationRepo,
	notifyIdle func(userID, convID string)) gin.HandlerFunc {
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
		if err := convRepo.UpdateEphemeral(c.Request.Context(), convID, req.Ephemeral); err != nil {
			logging.L().Error(fmt.Sprintf("[conv] UpdateEphemeral id=%s", convID), zap.Error(err))
			if errors.Is(err, service.ErrHasForkChildren) {
				view.JSONError(c, 409, "该会话已有分叉，不能切换为无痕")
				return
			}
			if errors.Is(err, gorm.ErrRecordNotFound) {
				view.JSONError(c, 404, "conversation not found")
				return
			}
			view.JSONError(c, 500, "update ephemeral failed")
			return
		}
		if req.Ephemeral && notifyIdle != nil {
			notifyIdle(userID, convID)
		}
		logging.S().Infof("[conv] ephemeral switched: conv=%s ephemeral=%v (user=%s)", convID, req.Ephemeral, userID)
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
			logging.L().Error("[plan] get", zap.Error(err))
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
