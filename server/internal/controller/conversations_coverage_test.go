package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/agent"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// captureCtrlLog 捕获控制器日志，断言降级分支真的留痕。
func captureCtrlLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })
	return &buf
}

// closedCtrlDB 返回一个已关闭的 gorm.DB，用来稳定触发「读/写库失败」分支。
func closedCtrlDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("underlying: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	return db
}

func seedCtrlConversation(t *testing.T, db *gorm.DB, id, userID, extra string) {
	t.Helper()
	if err := db.Create(&model.Conversation{ID: id, UserID: userID, Extra: extra}).Error; err != nil {
		t.Fatalf("seed conversation: %v", err)
	}
}

// failConversationWrites 让所有 conversations 表的 UPDATE 失败（更新/置顶/软删/模式/extra 共用）。
func failConversationWrites(db *gorm.DB, name string) {
	db.Callback().Update().Before("gorm:update").Register(name, func(tx *gorm.DB) {
		if tx.Statement.Table == "conversations" {
			tx.AddError(errors.New("forced conversation update failure"))
		}
	})
}

// TestConversationHandlers_NonOwnerGuard 覆盖各 handler 的「归属校验失败即返回」分支。
func TestConversationHandlers_NonOwnerGuard(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newCtrlTestDB(t, &model.Conversation{})
	convRepo := service.NewConversationRepo(db, service.NewConversationRuntime())
	if err := db.Create(&model.Conversation{ID: "conv-other-user", UserID: "u2"}).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}
	params := gin.Params{{Key: "id", Value: "conv-other-user"}}
	cases := []struct {
		name   string
		handle gin.HandlerFunc
		method string
		body   string
		params gin.Params
	}{
		{"rename", renameConversation(convRepo, nil), http.MethodPatch, `{"title":"t"}`, params},
		{"stop", stopChat(convRepo, service.NewConversationRuntime()), http.MethodPost, `{"conversation_id":"conv-other-user"}`, nil},
		{"delete", deleteConversation(convRepo, nil), http.MethodDelete, "", params},
		{"restore", restoreConversation(convRepo), http.MethodPost, "", params},
		{"mode", updateConversationMode(convRepo), http.MethodPatch, `{"mode":"plan"}`, params},
		{"ephemeral", updateConversationEphemeral(convRepo, func(string, string) {}), http.MethodPatch, `{"ephemeral":false}`, params},
		{"plan", getConversationPlan(convRepo, nil), http.MethodGet, "", params},
		{"usage", getConversationUsage(convRepo, nil, nil, nil, nil, nil), http.MethodGet, "", params},
		{"messages-cursor", getMessagesCursor(nil, convRepo, nil, nil), http.MethodGet, "", params},
		{"delete-message", deleteMessage(nil, convRepo), http.MethodDelete, "", params},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, w := newCtrlContext(tc.method, "/api/x", tc.body, tc.params)
			tc.handle(c)
			if w.Code != http.StatusForbidden {
				t.Fatalf("越权应 403, got %d %s", w.Code, w.Body.String())
			}
		})
	}
}

func TestConversationHandlers_DBErrorBranches(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("default find error only logs", func(t *testing.T) {
		// FindDefaultByUser 出错时仍返回非 nil 空会话，handler 只记日志后继续（既有行为，拆分未改）。
		db := newCtrlTestDB(t, &model.Conversation{})
		convRepo := service.NewConversationRepo(db, service.NewConversationRuntime())
		sqlDB, err := db.DB()
		if err != nil {
			t.Fatalf("underlying: %v", err)
		}
		if err := sqlDB.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		logs := captureCtrlLog(t)
		c, w := newCtrlContext(http.MethodGet, "/api/conversations/default", "", nil)
		getDefaultConversation(convRepo, nil)(c)
		if w.Code != http.StatusOK {
			t.Fatalf("查询失败只降级, got %d %s", w.Code, w.Body.String())
		}
		if !strings.Contains(logs.String(), "FindDefaultByUser error") {
			t.Fatalf("查询失败应留痕, got:\n%s", logs.String())
		}
	})

	t.Run("default create error", func(t *testing.T) {
		db := newCtrlTestDB(t, &model.Conversation{})
		db.Callback().Create().Before("gorm:create").Register("cov:fail_create_default", func(tx *gorm.DB) {
			if tx.Statement.Table == "conversations" {
				tx.AddError(errors.New("forced create default failure"))
			}
		})
		logs := captureCtrlLog(t)
		c, w := newCtrlContext(http.MethodGet, "/api/conversations/default", "", nil)
		getDefaultConversation(service.NewConversationRepo(db, service.NewConversationRuntime()), nil)(c)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "create default conversation failed") {
			t.Fatalf("默认会话落库失败应 500, got %d %s", w.Code, w.Body.String())
		}
		if !strings.Contains(logs.String(), "CreateDefault error") {
			t.Fatalf("落库失败应留痕, got:\n%s", logs.String())
		}
	})

	t.Run("default agent lookup error degrades", func(t *testing.T) {
		db := newCtrlTestDB(t, &model.Conversation{}, &model.Agent{})
		convRepo := service.NewConversationRepo(db, service.NewConversationRuntime())
		agentRepo := service.NewAgentRepo(db)
		agentID := "agent-0001"
		if err := db.Create(&model.Conversation{ID: "conv-default", UserID: "u1", IsDefault: true, AgentID: &agentID}).Error; err != nil {
			t.Fatalf("seed conv: %v", err)
		}
		if err := db.Create(&model.Agent{ID: agentID, UserID: "u1", Name: "助手", SystemPrompt: "p"}).Error; err != nil {
			t.Fatalf("seed agent: %v", err)
		}
		db.Callback().Query().Before("gorm:query").Register("cov:fail_default_agent", func(tx *gorm.DB) {
			if tx.Statement.Table == "agents" {
				tx.AddError(errors.New("forced agent lookup failure"))
			}
		})
		logs := captureCtrlLog(t)
		c, w := newCtrlContext(http.MethodGet, "/api/conversations/default", "", nil)
		getDefaultConversation(convRepo, agentRepo)(c)
		if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "agent_name") {
			t.Fatalf("agent 查询失败应降级不带名字, got %d %s", w.Code, w.Body.String())
		}
		if !strings.Contains(logs.String(), "default conv agent lookup error") {
			t.Fatalf("降级应留痕, got:\n%s", logs.String())
		}
	})

	t.Run("create error", func(t *testing.T) {
		db := newCtrlTestDB(t, &model.Conversation{})
		sqlDB, err := db.DB()
		if err != nil {
			t.Fatalf("underlying: %v", err)
		}
		if err := sqlDB.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		logs := captureCtrlLog(t)
		c, w := newCtrlContext(http.MethodPost, "/api/conversations", `{}`, nil)
		createConversation(service.NewConversationRepo(db, service.NewConversationRuntime()), nil)(c)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "create conversation failed") {
			t.Fatalf("创建失败应 500, got %d %s", w.Code, w.Body.String())
		}
		if !strings.Contains(logs.String(), "CreateConversation error") {
			t.Fatalf("创建失败应留痕, got:\n%s", logs.String())
		}
	})

	t.Run("create second agent lookup error degrades", func(t *testing.T) {
		db := newCtrlTestDB(t, &model.Conversation{}, &model.Agent{})
		if err := db.Create(&model.Agent{ID: "agent-0001", UserID: "u1", Name: "助手", SystemPrompt: "p"}).Error; err != nil {
			t.Fatalf("seed agent: %v", err)
		}
		queries := 0
		db.Callback().Query().Before("gorm:query").Register("cov:fail_second_agent", func(tx *gorm.DB) {
			if tx.Statement.Table == "agents" {
				queries++
				if queries == 2 {
					tx.AddError(errors.New("forced second lookup failure"))
				}
			}
		})
		logs := captureCtrlLog(t)
		c, w := newCtrlContext(http.MethodPost, "/api/conversations", `{"agent_id":"agent-0001"}`, nil)
		createConversation(service.NewConversationRepo(db, service.NewConversationRuntime()), service.NewAgentRepo(db))(c)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"agent_name":""`) {
			t.Fatalf("第二次查询失败应降级空名字, got %d %s", w.Code, w.Body.String())
		}
		if !strings.Contains(logs.String(), "agent lookup error") {
			t.Fatalf("降级应留痕, got:\n%s", logs.String())
		}
	})

	t.Run("list error", func(t *testing.T) {
		db := newCtrlTestDB(t, &model.Conversation{})
		sqlDB, err := db.DB()
		if err != nil {
			t.Fatalf("underlying: %v", err)
		}
		if err := sqlDB.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		logs := captureCtrlLog(t)
		c, w := newCtrlContext(http.MethodGet, "/api/conversations", "", nil)
		listConversations(service.NewConversationRepo(db, service.NewConversationRuntime()), nil)(c)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "query conversations failed") {
			t.Fatalf("列表失败应 500, got %d %s", w.Code, w.Body.String())
		}
		if !strings.Contains(logs.String(), "[conv] List error") {
			t.Fatalf("列表失败应留痕, got:\n%s", logs.String())
		}
	})

	t.Run("list agent names error degrades", func(t *testing.T) {
		db := newCtrlTestDB(t, &model.Conversation{}, &model.Agent{})
		agentID := "agent-0001"
		seedCtrlConversation(t, db, "conv-list", "u1", "")
		if err := db.Model(&model.Conversation{ID: "conv-list"}).Update("agent_id", agentID).Error; err != nil {
			t.Fatalf("bind agent: %v", err)
		}
		if err := db.Create(&model.Agent{ID: agentID, UserID: "u1", Name: "助手", SystemPrompt: "p"}).Error; err != nil {
			t.Fatalf("seed agent: %v", err)
		}
		db.Callback().Query().Before("gorm:query").Register("cov:fail_list_agents", func(tx *gorm.DB) {
			if tx.Statement.Table == "agents" {
				tx.AddError(errors.New("forced agent list failure"))
			}
		})
		logs := captureCtrlLog(t)
		c, w := newCtrlContext(http.MethodGet, "/api/conversations", "", nil)
		listConversations(service.NewConversationRepo(db, service.NewConversationRuntime()), service.NewAgentRepo(db))(c)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"agent_name":""`) {
			t.Fatalf("agent 批量查询失败应降级, got %d %s", w.Code, w.Body.String())
		}
		if !strings.Contains(logs.String(), "FindByIDs error") {
			t.Fatalf("降级应留痕, got:\n%s", logs.String())
		}
	})

	t.Run("list parses ephemeral extra", func(t *testing.T) {
		db := newCtrlTestDB(t, &model.Conversation{})
		seedCtrlConversation(t, db, "conv-eph", "u1", `{"ephemeral":true}`)
		c, w := newCtrlContext(http.MethodGet, "/api/conversations", "", nil)
		listConversations(service.NewConversationRepo(db, service.NewConversationRuntime()), nil)(c)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ephemeral":true`) {
			t.Fatalf("列表应解析无痕标记, got %d %s", w.Code, w.Body.String())
		}
	})

	t.Run("rename pinned error", func(t *testing.T) {
		db := newCtrlTestDB(t, &model.Conversation{})
		seedCtrlConversation(t, db, "conv-rename", "u1", "")
		failConversationWrites(db, "cov:fail_pinned")
		c, w := newCtrlContext(http.MethodPatch, "/api/conversations/conv-rename", `{"pinned":true}`, gin.Params{{Key: "id", Value: "conv-rename"}})
		renameConversation(service.NewConversationRepo(db, service.NewConversationRuntime()), nil)(c)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "update pinned failed") {
			t.Fatalf("置顶失败应 500, got %d %s", w.Code, w.Body.String())
		}
	})

	t.Run("rename unbind error", func(t *testing.T) {
		db := newCtrlTestDB(t, &model.Conversation{})
		seedCtrlConversation(t, db, "conv-rename", "u1", "")
		failConversationWrites(db, "cov:fail_unbind")
		c, w := newCtrlContext(http.MethodPatch, "/api/conversations/conv-rename", `{"agent_id":null}`, gin.Params{{Key: "id", Value: "conv-rename"}})
		renameConversation(service.NewConversationRepo(db, service.NewConversationRuntime()), service.NewAgentRepo(db))(c)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "update agent_id failed") {
			t.Fatalf("解绑失败应 500, got %d %s", w.Code, w.Body.String())
		}
	})

	t.Run("rename foreign agent forbidden", func(t *testing.T) {
		db := newCtrlTestDB(t, &model.Conversation{}, &model.Agent{})
		seedCtrlConversation(t, db, "conv-rename", "u1", "")
		if err := db.Create(&model.Agent{ID: "agent-other", UserID: "u2", Name: "别人的", SystemPrompt: "p"}).Error; err != nil {
			t.Fatalf("seed agent: %v", err)
		}
		c, w := newCtrlContext(http.MethodPatch, "/api/conversations/conv-rename", `{"agent_id":"agent-other"}`, gin.Params{{Key: "id", Value: "conv-rename"}})
		renameConversation(service.NewConversationRepo(db, service.NewConversationRuntime()), service.NewAgentRepo(db))(c)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "access denied") {
			t.Fatalf("绑定别人的 agent 应 403, got %d %s", w.Code, w.Body.String())
		}
	})

	t.Run("rename bind error", func(t *testing.T) {
		db := newCtrlTestDB(t, &model.Conversation{}, &model.Agent{})
		seedCtrlConversation(t, db, "conv-rename", "u1", "")
		if err := db.Create(&model.Agent{ID: "agent-0001", UserID: "u1", Name: "助手", SystemPrompt: "p"}).Error; err != nil {
			t.Fatalf("seed agent: %v", err)
		}
		failConversationWrites(db, "cov:fail_bind")
		c, w := newCtrlContext(http.MethodPatch, "/api/conversations/conv-rename", `{"agent_id":"agent-0001"}`, gin.Params{{Key: "id", Value: "conv-rename"}})
		renameConversation(service.NewConversationRepo(db, service.NewConversationRuntime()), service.NewAgentRepo(db))(c)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "update agent_id failed") {
			t.Fatalf("绑定落库失败应 500, got %d %s", w.Code, w.Body.String())
		}
	})

	t.Run("rename title error", func(t *testing.T) {
		db := newCtrlTestDB(t, &model.Conversation{})
		seedCtrlConversation(t, db, "conv-rename", "u1", "")
		failConversationWrites(db, "cov:fail_title")
		c, w := newCtrlContext(http.MethodPatch, "/api/conversations/conv-rename", `{"title":"新"}`, gin.Params{{Key: "id", Value: "conv-rename"}})
		renameConversation(service.NewConversationRepo(db, service.NewConversationRuntime()), nil)(c)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "rename failed") {
			t.Fatalf("改名失败应 500, got %d %s", w.Code, w.Body.String())
		}
	})

	t.Run("stop running chat", func(t *testing.T) {
		db := newCtrlTestDB(t, &model.Conversation{})
		seedCtrlConversation(t, db, "conv-stop", "u1", "")
		runtime := service.NewConversationRuntime()
		ch := runtime.Register("conv-stop")
		defer runtime.Unregister("conv-stop", ch)
		c, w := newCtrlContext(http.MethodPost, "/api/chat/stop", `{"conversation_id":"conv-stop"}`, nil)
		stopChat(service.NewConversationRepo(db, runtime), runtime)(c)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"stopped":true`) {
			t.Fatalf("有运行中 chat 应 stopped=true, got %d %s", w.Code, w.Body.String())
		}
	})

	t.Run("delete ephemeral check error", func(t *testing.T) {
		db := newCtrlTestDB(t, &model.Conversation{}, &model.DelayedTask{})
		seedCtrlConversation(t, db, "conv-del", "u1", "")
		queries := 0
		db.Callback().Query().Before("gorm:query").Register("cov:fail_is_ephemeral", func(tx *gorm.DB) {
			if tx.Statement.Table == "conversations" {
				queries++
				if queries == 2 {
					tx.AddError(errors.New("forced is ephemeral failure"))
				}
			}
		})
		logs := captureCtrlLog(t)
		c, w := newCtrlContext(http.MethodDelete, "/api/conversations/conv-del", "", gin.Params{{Key: "id", Value: "conv-del"}})
		deleteConversation(service.NewConversationRepo(db, service.NewConversationRuntime()), newCtrlDestroyer(db))(c)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "query conversation failed") {
			t.Fatalf("无痕判定失败应 500, got %d %s", w.Code, w.Body.String())
		}
		if !strings.Contains(logs.String(), "IsEphemeral error") {
			t.Fatalf("失败应留痕, got:\n%s", logs.String())
		}
	})

	t.Run("delete ephemeral destroy error", func(t *testing.T) {
		db := newCtrlTestDB(t, ephemeralModels...)
		seedCtrlConversation(t, db, "conv-del", "u1", `{"ephemeral":true}`)
		failConversationWrites(db, "cov:fail_begin_destroy")
		logs := captureCtrlLog(t)
		c, w := newCtrlContext(http.MethodDelete, "/api/conversations/conv-del", "", gin.Params{{Key: "id", Value: "conv-del"}})
		deleteConversation(service.NewConversationRepo(db, service.NewConversationRuntime()), newCtrlDestroyer(db))(c)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "destroy failed") {
			t.Fatalf("无痕销毁失败应 500, got %d %s", w.Code, w.Body.String())
		}
		if !strings.Contains(logs.String(), "ephemeral destroy error") {
			t.Fatalf("失败应留痕, got:\n%s", logs.String())
		}
	})

	t.Run("delete ephemeral succeeds", func(t *testing.T) {
		db := newCtrlTestDB(t, ephemeralModels...)
		seedCtrlConversation(t, db, "conv-del", "u1", `{"ephemeral":true}`)
		c, w := newCtrlContext(http.MethodDelete, "/api/conversations/conv-del", "", gin.Params{{Key: "id", Value: "conv-del"}})
		deleteConversation(service.NewConversationRepo(db, service.NewConversationRuntime()), newCtrlDestroyer(db))(c)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"purge_scheduled"`) {
			t.Fatalf("无痕删除应入队销毁, got %d %s", w.Code, w.Body.String())
		}
	})

	t.Run("delete soft delete error", func(t *testing.T) {
		db := newCtrlTestDB(t, ephemeralModels...)
		seedCtrlConversation(t, db, "conv-del", "u1", "")
		failConversationWrites(db, "cov:fail_soft_delete")
		logs := captureCtrlLog(t)
		c, w := newCtrlContext(http.MethodDelete, "/api/conversations/conv-del", "", gin.Params{{Key: "id", Value: "conv-del"}})
		deleteConversation(service.NewConversationRepo(db, service.NewConversationRuntime()), newCtrlDestroyer(db))(c)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "delete failed") {
			t.Fatalf("软删失败应 500, got %d %s", w.Code, w.Body.String())
		}
		if !strings.Contains(logs.String(), "[conv] Delete error") {
			t.Fatalf("失败应留痕, got:\n%s", logs.String())
		}
	})

	t.Run("restore error", func(t *testing.T) {
		db := newCtrlTestDB(t, &model.Conversation{})
		seedCtrlConversation(t, db, "conv-restore", "u1", "")
		failConversationWrites(db, "cov:fail_restore")
		logs := captureCtrlLog(t)
		c, w := newCtrlContext(http.MethodPost, "/api/conversations/conv-restore/restore", "", gin.Params{{Key: "id", Value: "conv-restore"}})
		restoreConversation(service.NewConversationRepo(db, service.NewConversationRuntime()))(c)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "restore failed") {
			t.Fatalf("恢复失败应 500, got %d %s", w.Code, w.Body.String())
		}
		if !strings.Contains(logs.String(), "Restore error") {
			t.Fatalf("失败应留痕, got:\n%s", logs.String())
		}
	})

	t.Run("mode update error", func(t *testing.T) {
		db := newCtrlTestDB(t, &model.Conversation{})
		seedCtrlConversation(t, db, "conv-mode-01", "u1", "")
		failConversationWrites(db, "cov:fail_mode")
		logs := captureCtrlLog(t)
		c, w := newCtrlContext(http.MethodPatch, "/api/conversations/conv-mode-01/mode", `{"mode":"plan"}`, gin.Params{{Key: "id", Value: "conv-mode-01"}})
		updateConversationMode(service.NewConversationRepo(db, service.NewConversationRuntime()))(c)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "update mode failed") {
			t.Fatalf("模式切换失败应 500, got %d %s", w.Code, w.Body.String())
		}
		if !strings.Contains(logs.String(), "SetMode error") {
			t.Fatalf("失败应留痕, got:\n%s", logs.String())
		}
	})

	t.Run("ephemeral update error", func(t *testing.T) {
		db := newCtrlTestDB(t, &model.Conversation{})
		seedCtrlConversation(t, db, "conv-eph", "u1", "")
		failConversationWrites(db, "cov:fail_ephemeral")
		logs := captureCtrlLog(t)
		c, w := newCtrlContext(http.MethodPatch, "/api/conversations/conv-eph/ephemeral", `{"ephemeral":true}`, gin.Params{{Key: "id", Value: "conv-eph"}})
		updateConversationEphemeral(service.NewConversationRepo(db, service.NewConversationRuntime()), func(string, string) {})(c)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "update ephemeral failed") {
			t.Fatalf("无痕切换失败应 500, got %d %s", w.Code, w.Body.String())
		}
		if !strings.Contains(logs.String(), "UpdateEphemeral error") {
			t.Fatalf("失败应留痕, got:\n%s", logs.String())
		}
	})

	t.Run("plan get error", func(t *testing.T) {
		db := newCtrlTestDB(t, &model.Conversation{}, &model.ConversationPlan{})
		seedCtrlConversation(t, db, "conv-plan", "u1", "")
		db.Callback().Query().Before("gorm:query").Register("cov:fail_plan", func(tx *gorm.DB) {
			if tx.Statement.Table == "conversation_plans" {
				tx.AddError(errors.New("forced plan failure"))
			}
		})
		logs := captureCtrlLog(t)
		c, w := newCtrlContext(http.MethodGet, "/api/conversations/conv-plan/plans", "", gin.Params{{Key: "id", Value: "conv-plan"}})
		getConversationPlan(service.NewConversationRepo(db, service.NewConversationRuntime()), service.NewConversationPlanRepo(db))(c)
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("计划读取失败应 500, got %d %s", w.Code, w.Body.String())
		}
		if !strings.Contains(logs.String(), "[plan] get error") {
			t.Fatalf("失败应留痕, got:\n%s", logs.String())
		}
	})
}

// ephemeralModels 是 EphemeralDestroyer.BeginDestroy 事务会碰到的全部表。
var ephemeralModels = []any{
	&model.Conversation{}, &model.Message{}, &model.ConversationSummary{},
	&model.ConversationPlan{}, &model.MessageShare{}, &model.Artifact{},
	&model.DelayedTask{}, &model.UserMemory{}, &model.Embedding{},
	&model.EmbeddingChunk{}, &model.ContentVersion{}, &model.RawContent{}, &model.ConversationCompaction{}, &model.PostProcessState{},
}

func newCtrlDestroyer(db *gorm.DB) *agent.EphemeralDestroyer {
	purger := service.NewEntityPurger(service.NewEmbeddingRepo(db), service.NewEmbeddingChunkRepo(db),
		service.NewVersionRepo(db), noopVectorDeleter{})
	return agent.NewEphemeralDestroyer(service.NewConversationRepo(db, service.NewConversationRuntime()), service.NewUserMemoryRepo(db),
		purger, &agent.VectorStore{}, service.NewDelayedTaskRepo(db))
}

func TestConversationMessages_DegradeBranches(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := context.Background()
	strPtr := func(s string) *string { return &s }

	t.Run("attach artifacts bad json and empty ids", func(t *testing.T) {
		db := newCtrlTestDB(t, &model.Artifact{})
		logs := captureCtrlLog(t)
		msgs := []model.Message{{ID: "m1", ArtifactsJSON: strPtr(`{bad`)}}
		attachArtifacts(ctx, service.NewArtifactRepo(db), msgs)
		if msgs[0].Artifacts != nil {
			t.Fatalf("坏 JSON 不应展开产物, got %+v", msgs[0].Artifacts)
		}
		if !strings.Contains(logs.String(), "parse artifacts_json") {
			t.Fatalf("坏 JSON 应留痕, got:\n%s", logs.String())
		}
	})

	t.Run("attach artifacts repo error degrades", func(t *testing.T) {
		logs := captureCtrlLog(t)
		msgs := []model.Message{{ID: "m1", ArtifactsJSON: strPtr(`[{"id":"art1","type":"html"}]`)}}
		attachArtifacts(ctx, service.NewArtifactRepo(closedCtrlDB(t)), msgs)
		if msgs[0].Artifacts != nil {
			t.Fatalf("查询失败不应展开产物, got %+v", msgs[0].Artifacts)
		}
		if !strings.Contains(logs.String(), "expand artifacts") {
			t.Fatalf("查询失败应留痕, got:\n%s", logs.String())
		}
	})

	t.Run("attach image cards empty and no ids", func(t *testing.T) {
		attachImageCards(ctx, nil, nil)
		msgs := []model.Message{{ID: "m1", UserID: "u1"}}
		attachImageCards(ctx, nil, msgs)
		if msgs[0].ImageCards != nil {
			t.Fatalf("无引用不应展开卡片, got %+v", msgs[0].ImageCards)
		}
	})

	t.Run("attach image cards bad json", func(t *testing.T) {
		logs := captureCtrlLog(t)
		msgs := []model.Message{{ID: "m1", UserID: "u1", ImageCardsJSON: strPtr(`{bad`)}}
		attachImageCards(ctx, nil, msgs)
		if msgs[0].ImageCards != nil {
			t.Fatalf("坏 JSON 不应展开卡片, got %+v", msgs[0].ImageCards)
		}
		if !strings.Contains(logs.String(), "parse image_cards_json") {
			t.Fatalf("坏 JSON 应留痕, got:\n%s", logs.String())
		}
	})

	t.Run("attach image cards repo error degrades", func(t *testing.T) {
		logs := captureCtrlLog(t)
		msgs := []model.Message{{ID: "m1", UserID: "u1", ImageCardsJSON: strPtr(`[{"id":"img1"}]`)}}
		attachImageCards(ctx, service.NewImageAssetRepo(closedCtrlDB(t)), msgs)
		if msgs[0].ImageCards != nil {
			t.Fatalf("查询失败不应展开卡片, got %+v", msgs[0].ImageCards)
		}
		if !strings.Contains(logs.String(), "expand image_cards") {
			t.Fatalf("查询失败应留痕, got:\n%s", logs.String())
		}
	})

	t.Run("get messages query error", func(t *testing.T) {
		db := newCtrlTestDB(t, &model.Conversation{})
		seedCtrlConversation(t, db, "conv-msg", "u1", "")
		logs := captureCtrlLog(t)
		c, w := newCtrlContext(http.MethodGet, "/api/conversations/conv-msg/messages", "", gin.Params{{Key: "id", Value: "conv-msg"}})
		getMessages(service.NewConversationRepo(db, service.NewConversationRuntime()), service.NewMessageRepo(closedCtrlDB(t), service.NewConversationRuntime()), nil, nil)(c)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "query messages failed") {
			t.Fatalf("消息查询失败应 500, got %d %s", w.Code, w.Body.String())
		}
		if !strings.Contains(logs.String(), "GetMessages error") {
			t.Fatalf("失败应留痕, got:\n%s", logs.String())
		}
	})

	t.Run("messages cursor query error", func(t *testing.T) {
		db := newCtrlTestDB(t, &model.Conversation{})
		seedCtrlConversation(t, db, "conv-msg", "u1", "")
		logs := captureCtrlLog(t)
		c, w := newCtrlContext(http.MethodGet, "/api/conversations/conv-msg/messages-v2", "", gin.Params{{Key: "id", Value: "conv-msg"}})
		getMessagesCursor(service.NewMessageRepo(closedCtrlDB(t), service.NewConversationRuntime()), service.NewConversationRepo(db, service.NewConversationRuntime()), nil, nil)(c)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "query messages failed") {
			t.Fatalf("游标查询失败应 500, got %d %s", w.Code, w.Body.String())
		}
		if !strings.Contains(logs.String(), "GetMessagesCursor error") {
			t.Fatalf("失败应留痕, got:\n%s", logs.String())
		}
	})

	t.Run("delete message error", func(t *testing.T) {
		db := newCtrlTestDB(t, &model.Conversation{})
		seedCtrlConversation(t, db, "conv-msg", "u1", "")
		logs := captureCtrlLog(t)
		c, w := newCtrlContext(http.MethodDelete, "/api/conversations/conv-msg/messages/m1", "",
			gin.Params{{Key: "id", Value: "conv-msg"}, {Key: "msgId", Value: "m1"}})
		deleteMessage(service.NewMessageRepo(closedCtrlDB(t), service.NewConversationRuntime()), service.NewConversationRepo(db, service.NewConversationRuntime()))(c)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "delete message failed") {
			t.Fatalf("删除消息失败应 500, got %d %s", w.Code, w.Body.String())
		}
		if !strings.Contains(logs.String(), "DeleteMessage error") {
			t.Fatalf("失败应留痕, got:\n%s", logs.String())
		}
	})

	t.Run("conv extra ephemeral parse error", func(t *testing.T) {
		logs := captureCtrlLog(t)
		if got := convExtraEphemeral(&model.Conversation{ID: "conv-bad", Extra: `{bad`}); got {
			t.Fatalf("坏 extra 应视为非无痕")
		}
		if !strings.Contains(logs.String(), "parse extra error") {
			t.Fatalf("解析失败应留痕, got:\n%s", logs.String())
		}
	})
}

func TestConversationHistory_EdgeBranches(t *testing.T) {
	t.Run("clean messages restores original content", func(t *testing.T) {
		original := "原始输入"
		msgs := []model.Message{{ID: "m1", Role: "user", Content: "展示文本", OriginalContent: &original}}
		out := cleanMessages(msgs)
		if len(out) != 1 || out[0].Content != original {
			t.Fatalf("user 消息应还原原始内容, got %+v", out)
		}
	})

	t.Run("merge skips invalid tool calls json", func(t *testing.T) {
		bad := `{bad`
		msgs := []model.Message{
			{ID: "m1", Role: "assistant", Content: "a", ToolCallsJSON: &bad},
			{ID: "m2", Role: "assistant", Content: "b"},
		}
		out := mergeConsecutiveAssistant(msgs)
		if len(out) != 1 || out[0].Content != "a\n\nb" {
			t.Fatalf("应合并为一条并拼接正文, got %+v", out)
		}
		if out[0].ToolCallsJSON != nil {
			t.Fatalf("坏 tool_calls_json 不应合并进结果, got %s", *out[0].ToolCallsJSON)
		}
	})
}

func TestGetConversationUsage_DegradeBranches(t *testing.T) {
	gin.SetMode(gin.TestMode)

	setup := func(t *testing.T) (*gorm.DB, *service.ConversationRepo, *service.MessageRepo, *service.ConversationCompactionRepo, *service.LlmCostRepo, *service.LlmPriceRepo) {
		t.Helper()
		db := newCtrlTestDB(t, &model.Conversation{}, &model.Message{}, &model.ConversationCompaction{}, &model.LlmCostDetail{}, &model.LlmModelPrice{})
		seedCtrlConversation(t, db, "usage-conv", "u1", "")
		return db, service.NewConversationRepo(db, service.NewConversationRuntime()), service.NewMessageRepo(db, service.NewConversationRuntime()), service.NewConversationCompactionRepo(db, service.NewConversationRuntime()), service.NewLlmCostRepo(db), service.NewLlmPriceRepo(db)
	}
	call := func(convRepo *service.ConversationRepo, msgRepo *service.MessageRepo, compRepo *service.ConversationCompactionRepo,
		costRepo *service.LlmCostRepo, priceRepo *service.LlmPriceRepo) (*gin.Context, int, string) {
		c, w := newCtrlContext(http.MethodGet, "/api/conversations/usage-conv/usage", "", gin.Params{{Key: "id", Value: "usage-conv"}})
		getConversationUsage(convRepo, msgRepo, compRepo, costRepo, priceRepo, nil)(c)
		return c, w.Code, w.Body.String()
	}

	t.Run("message queries degrade", func(t *testing.T) {
		db, convRepo, msgRepo, compRepo, costRepo, priceRepo := setup(t)
		if err := db.Create(&model.Message{ID: "m1", UserID: "u1", ConversationID: "usage-conv", Role: "user", Content: "hi"}).Error; err != nil {
			t.Fatalf("seed msg: %v", err)
		}
		if err := compRepo.Create(context.Background(), &model.ConversationCompaction{
			ID: "cmp-deg", ConversationID: "usage-conv", Summary: "s", ThroughMsgID: "m1",
			TriggerMode: model.CompactionTriggerAuto, Model: "m",
		}); err != nil {
			t.Fatalf("seed compaction: %v", err)
		}
		db.Callback().Query().Before("gorm:query").Register("cov:fail_messages", func(tx *gorm.DB) {
			if tx.Statement.Table == "messages" {
				tx.AddError(errors.New("forced messages query failure"))
			}
		})
		logs := captureCtrlLog(t)
		_, code, body := call(convRepo, msgRepo, compRepo, costRepo, priceRepo)
		if code != http.StatusOK {
			t.Fatalf("消息查询失败应降级为 200, got %d %s", code, body)
		}
		if !strings.Contains(logs.String(), "usage ListByConversationRecent error") ||
			!strings.Contains(logs.String(), "usage LatestValid compaction error") {
			t.Fatalf("降级应留痕, got:\n%s", logs.String())
		}
	})

	t.Run("compaction lookup error degrades", func(t *testing.T) {
		db, convRepo, msgRepo, compRepo, costRepo, priceRepo := setup(t)
		segs, err := service.NormalizePeakSegments("")
		if err != nil {
			t.Fatal(err)
		}
		if err := priceRepo.Save(context.Background(), &model.LlmModelPrice{
			Model: "flash", EffectiveDate: "2026-08-01", PeakSegments: segs,
			PriceHit: 1, PriceMiss: 1, PriceOutput: 1, PriceHitOff: 1, PriceMissOff: 1, PriceOutputOff: 1,
		}); err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		if err := costRepo.Insert(context.Background(), &model.LlmCostDetail{
			Date: "2026-08-10", UserID: "u1", Category: "main_chat", Model: "flash", ConvID: "usage-conv",
			CreatedAt: now, PromptCacheHitTokens: 1_000_000,
		}); err != nil {
			t.Fatal(err)
		}
		db.Callback().Query().Before("gorm:query").Register("cov:fail_compactions", func(tx *gorm.DB) {
			if tx.Statement.Table == "conversation_compactions" {
				tx.AddError(errors.New("forced compactions failure"))
			}
		})
		logs := captureCtrlLog(t)
		_, code, body := call(convRepo, msgRepo, compRepo, costRepo, priceRepo)
		if code != http.StatusOK {
			t.Fatalf("起点查询失败应降级为 200, got %d %s", code, body)
		}
		if !strings.Contains(logs.String(), "usage LatestValid compaction error") {
			t.Fatalf("降级应留痕, got:\n%s", logs.String())
		}
		var out usageResp
		if err := json.Unmarshal([]byte(body), &out); err != nil {
			t.Fatal(err)
		}
		if out.Data.WindowCost != out.Data.ConversationCost || out.Data.ConversationCost < 0.99 || out.Data.ConversationCost > 1.01 {
			t.Fatalf("LatestValid 出错应降级为整会话成本: %+v", out.Data)
		}
	})

	t.Run("nil compaction repo degrades to full conversation cost", func(t *testing.T) {
		_, convRepo, msgRepo, _, costRepo, priceRepo := setup(t)
		logs := captureCtrlLog(t)
		_, code, body := call(convRepo, msgRepo, nil, costRepo, priceRepo)
		if code != http.StatusOK {
			t.Fatalf("nil compRepo 应降级 200, got %d %s", code, body)
		}
		if !strings.Contains(logs.String(), "compaction repo not configured") {
			t.Fatalf("nil compRepo 应留痕, got:\n%s", logs.String())
		}
	})

	t.Run("skips messages without usage", func(t *testing.T) {
		db, convRepo, msgRepo, compRepo, costRepo, priceRepo := setup(t)
		usageExtra := `{"usage":{"prompt_tokens":12345}}`
		base := time.Now().Add(-3 * time.Minute)
		msgs := []model.Message{
			{ID: "m-user", UserID: "u1", ConversationID: "usage-conv", Role: "user", Content: "hi", CreatedAt: base},
			{ID: "m-assist", UserID: "u1", ConversationID: "usage-conv", Role: "assistant", Content: "hello", Extra: &usageExtra, CreatedAt: base.Add(time.Minute)},
			{ID: "m-latest", UserID: "u1", ConversationID: "usage-conv", Role: "assistant", Content: "tail", CreatedAt: base.Add(2 * time.Minute)},
		}
		for i := range msgs {
			if err := db.Create(&msgs[i]).Error; err != nil {
				t.Fatalf("seed msg: %v", err)
			}
		}
		_, code, body := call(convRepo, msgRepo, compRepo, costRepo, priceRepo)
		if code != http.StatusOK {
			t.Fatalf("status=%d body=%s", code, body)
		}
		var resp struct {
			Data struct {
				ContextTokens int `json:"context_tokens"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(body), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.Data.ContextTokens != 12345 {
			t.Fatalf("应跳过无 usage 的消息取到 12345, got %d", resp.Data.ContextTokens)
		}
	})

	t.Run("price list error", func(t *testing.T) {
		db, convRepo, msgRepo, compRepo, costRepo, priceRepo := setup(t)
		db.Callback().Query().Before("gorm:query").Register("cov:fail_prices", func(tx *gorm.DB) {
			if tx.Statement.Table == "llm_model_prices" {
				tx.AddError(errors.New("forced prices failure"))
			}
		})
		logs := captureCtrlLog(t)
		_, code, body := call(convRepo, msgRepo, compRepo, costRepo, priceRepo)
		if code != http.StatusInternalServerError || !strings.Contains(body, "query model prices failed") {
			t.Fatalf("价格查询失败应 500, got %d %s", code, body)
		}
		if !strings.Contains(logs.String(), "usage prices error") {
			t.Fatalf("失败应留痕, got:\n%s", logs.String())
		}
	})

	t.Run("conversation cost error", func(t *testing.T) {
		db, convRepo, msgRepo, compRepo, costRepo, priceRepo := setup(t)
		db.Callback().Row().Before("gorm:row").Register("cov:fail_cost", func(tx *gorm.DB) {
			if tx.Statement.Table == "llm_cost_details" {
				tx.AddError(errors.New("forced cost failure"))
			}
		})
		logs := captureCtrlLog(t)
		_, code, body := call(convRepo, msgRepo, compRepo, costRepo, priceRepo)
		if code != http.StatusInternalServerError || !strings.Contains(body, "query conversation cost failed") {
			t.Fatalf("成本查询失败应 500, got %d %s", code, body)
		}
		if !strings.Contains(logs.String(), "usage cost error") {
			t.Fatalf("失败应留痕, got:\n%s", logs.String())
		}
	})

	t.Run("sub conversation ids error degrades", func(t *testing.T) {
		db, convRepo, msgRepo, compRepo, costRepo, priceRepo := setup(t)
		queries := 0
		db.Callback().Query().Before("gorm:query").Register("cov:fail_sub_ids", func(tx *gorm.DB) {
			if tx.Statement.Table == "conversations" {
				queries++
				if queries == 2 {
					tx.AddError(errors.New("forced sub ids failure"))
				}
			}
		})
		logs := captureCtrlLog(t)
		_, code, body := call(convRepo, msgRepo, compRepo, costRepo, priceRepo)
		if code != http.StatusOK {
			t.Fatalf("子会话查询失败应降级为 200, got %d %s", code, body)
		}
		if !strings.Contains(logs.String(), "usage ListSubConversationIDs error") {
			t.Fatalf("降级应留痕, got:\n%s", logs.String())
		}
	})

	t.Run("subagent cost error degrades", func(t *testing.T) {
		db, convRepo, msgRepo, compRepo, costRepo, priceRepo := setup(t)
		parentID := "usage-conv"
		if err := db.Create(&model.Conversation{ID: "usage-sub", UserID: "u1", ParentID: &parentID}).Error; err != nil {
			t.Fatalf("seed sub conv: %v", err)
		}
		scans := 0
		db.Callback().Row().Before("gorm:row").Register("cov:fail_sub_cost", func(tx *gorm.DB) {
			if tx.Statement.Table == "llm_cost_details" {
				scans++
				if scans == 2 {
					tx.AddError(errors.New("forced subagent cost failure"))
				}
			}
		})
		logs := captureCtrlLog(t)
		_, code, body := call(convRepo, msgRepo, compRepo, costRepo, priceRepo)
		if code != http.StatusOK {
			t.Fatalf("子会话成本失败应降级为 200, got %d %s", code, body)
		}
		if !strings.Contains(logs.String(), "usage subagent cost error") {
			t.Fatalf("降级应留痕, got:\n%s", logs.String())
		}
	})

}
