package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"xhan-helper/internal/agent"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func TestConversationHandlers_DefaultAndCreate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newCtrlTestDB(t, &model.Conversation{}, &model.Agent{})
	convRepo := service.NewConversationRepo(db, service.NewConversationRuntime())
	agentRepo := service.NewAgentRepo(db)

	def := getDefaultConversation(convRepo, agentRepo)
	c, w := newCtrlContext(http.MethodGet, "/api/conversations/default", "", nil)
	def(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"is_default":true`) {
		t.Fatalf("创建默认会话 = %d %s", w.Code, w.Body.String())
	}
	var first struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &first); err != nil {
		t.Fatal(err)
	}
	c, w = newCtrlContext(http.MethodGet, "/api/conversations/default", "", nil)
	def(c)
	if !strings.Contains(w.Body.String(), first.Data.ID) {
		t.Fatalf("默认会话应复用: %s", w.Body.String())
	}

	agent := &model.Agent{ID: "a1", UserID: "u1", Name: "助手", SystemPrompt: "p"}
	if err := agentRepo.Create(context.Background(), agent); err != nil {
		t.Fatal(err)
	}
	if err := convRepo.UpdateAgentID(context.Background(), first.Data.ID, &agent.ID); err != nil {
		t.Fatal(err)
	}
	c, w = newCtrlContext(http.MethodGet, "/api/conversations/default", "", nil)
	def(c)
	if !strings.Contains(w.Body.String(), `"agent_name":"助手"`) {
		t.Fatalf("默认会话 agent_name = %s", w.Body.String())
	}

	create := createConversation(convRepo, agentRepo)
	c, w = newCtrlContext(http.MethodPost, "/api/conversations", "", nil)
	create(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ephemeral":false`) {
		t.Fatalf("空 body 创建 = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodPost, "/api/conversations", `{"ephemeral":true}`, nil)
	create(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ephemeral":true`) {
		t.Fatalf("无痕创建 = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodPost, "/api/conversations", `{"agent_id":"missing"}`, nil)
	create(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("agent 不存在 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/conversations", `{"agent_id":"a1"}`, nil)
	create(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"agent_name":"助手"`) {
		t.Fatalf("绑定 agent 创建 = %d %s", w.Code, w.Body.String())
	}
}

func TestConversationHandlers_ListMessagesAndRename(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newCtrlTestDB(t, &model.Conversation{}, &model.Agent{}, &model.Message{}, &model.Artifact{}, &model.ImageAsset{})
	convRepo := service.NewConversationRepo(db, service.NewConversationRuntime())
	agentRepo := service.NewAgentRepo(db)
	msgRepo := service.NewMessageRepo(db, service.NewConversationRuntime())
	artifactRepo := service.NewArtifactRepo(db)
	imageRepo := service.NewImageAssetRepo(db)
	ctx := context.Background()
	agent := &model.Agent{ID: "a1", UserID: "u1", Name: "助手", SystemPrompt: "p"}
	if err := agentRepo.Create(ctx, agent); err != nil {
		t.Fatal(err)
	}
	convs := []model.Conversation{
		{ID: "c1", UserID: "u1", Title: "一", AgentID: &agent.ID, Mode: model.ConvModeWork},
		{ID: "c2", UserID: "u1", Title: "归档", IsDeleted: true},
		{ID: "c3", UserID: "u2", Title: "别人的"},
	}
	for i := range convs {
		if err := convRepo.Create(ctx, &convs[i]); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&model.Artifact{ID: "art1", UserID: "u1", ConversationID: "c1", Title: "页面", Summary: "s", HTML: "<html></html>"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.ImageAsset{ID: "img1", UserID: "u1", Ext: "jpg", Mime: "image/jpeg", Bytes: 10,
		Source: model.ImageSourceGenerated, Visibility: model.ImageVisibilityPrivate}).Error; err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(-time.Hour)
	artJSON := `[{"id":"art1","type":"html"}]`
	cardJSON := `[{"id":"img1","width":1024,"height":1280,"ratio":"4:5","resolution":"1K"}]`
	msgs := []model.Message{
		{ID: "m1", UserID: "u1", ConversationID: "c1", Role: "user", Content: "问", Status: model.MsgStatusNormal, CreatedAt: base},
		{ID: "m2", UserID: "u1", ConversationID: "c1", Role: "assistant", Content: "答", ArtifactsJSON: &artJSON, ImageCardsJSON: &cardJSON, Status: model.MsgStatusNormal, CreatedAt: base.Add(time.Second)},
	}
	for i := range msgs {
		if err := msgRepo.Create(ctx, &msgs[i]); err != nil {
			t.Fatal(err)
		}
	}

	list := listConversations(convRepo, agentRepo)
	c, w := newCtrlContext(http.MethodGet, "/api/conversations?limit=10", "", nil)
	list(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"agent_name":"助手"`) {
		t.Fatalf("list = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodGet, "/api/conversations?archived=true", "", nil)
	list(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "c2") {
		t.Fatalf("归档列表 = %d %s", w.Code, w.Body.String())
	}

	getMsgs := getMessages(convRepo, msgRepo, artifactRepo, imageRepo)
	c, w = newCtrlContext(http.MethodGet, "/api/conversations/c1/messages", "", gin.Params{{Key: "id", Value: "c1"}})
	getMsgs(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "页面") {
		t.Fatalf("getMessages = %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"image_cards"`) || !strings.Contains(w.Body.String(), "img1") {
		t.Fatalf("getMessages 未展开生图卡片: %s", w.Body.String())
	}
	c, w = newCtrlContext(http.MethodGet, "/api/conversations/c3/messages", "", gin.Params{{Key: "id", Value: "c3"}})
	getMsgs(c)
	if w.Code != http.StatusForbidden {
		t.Fatalf("越权 messages = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodGet, "/api/conversations/nope/messages", "", gin.Params{{Key: "id", Value: "nope"}})
	getMsgs(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("不存在 messages = %d", w.Code)
	}

	cursor := getMessagesCursor(msgRepo, convRepo, artifactRepo, imageRepo)
	c, w = newCtrlContext(http.MethodGet, "/api/conversations/c1/messages-v2?limit=10", "", gin.Params{{Key: "id", Value: "c1"}})
	cursor(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"messages"`) || !strings.Contains(w.Body.String(), `"ephemeral":false`) {
		t.Fatalf("cursor = %d %s", w.Code, w.Body.String())
	}

	delMsg := deleteMessage(msgRepo, convRepo)
	c, w = newCtrlContext(http.MethodDelete, "/api/conversations/c1/messages/m1", "", gin.Params{{Key: "id", Value: "c1"}, {Key: "msgId", Value: "m1"}})
	delMsg(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"deleted":true`) {
		t.Fatalf("deleteMessage = %d %s", w.Code, w.Body.String())
	}

	rename := renameConversation(convRepo, agentRepo)
	c, w = newCtrlContext(http.MethodPatch, "/api/conversations/c1", `{"title":"新标题","pinned":true}`, gin.Params{{Key: "id", Value: "c1"}})
	rename(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "新标题") {
		t.Fatalf("rename = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodPatch, "/api/conversations/c1", `{}`, gin.Params{{Key: "id", Value: "c1"}})
	rename(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("rename 空 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPatch, "/api/conversations/c1", `{"agent_id":null}`, gin.Params{{Key: "id", Value: "c1"}})
	rename(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"agent_id":null`) {
		t.Fatalf("解绑 = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodPatch, "/api/conversations/c1", `{"agent_id":"a1"}`, gin.Params{{Key: "id", Value: "c1"}})
	rename(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"agent_name":"助手"`) {
		t.Fatalf("绑定 = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodPatch, "/api/conversations/c1", `{"agent_id":"missing"}`, gin.Params{{Key: "id", Value: "c1"}})
	rename(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("绑定不存在 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPatch, "/api/conversations/c1", `{"agent_id":123}`, gin.Params{{Key: "id", Value: "c1"}})
	rename(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("非法 agent_id = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPatch, "/api/conversations/c1", `not-json`, gin.Params{{Key: "id", Value: "c1"}})
	rename(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("非法 JSON = %d", w.Code)
	}
}

func TestConversationHandlers_ModePlanAndLifecycle(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newCtrlTestDB(t, &model.Conversation{}, &model.Message{}, &model.ConversationPlan{}, &model.DelayedTask{}, &model.UserMemory{}, &model.Embedding{}, &model.EmbeddingChunk{}, &model.ContentVersion{})
	convRepo := service.NewConversationRepo(db, service.NewConversationRuntime())
	msgRepo := service.NewMessageRepo(db, service.NewConversationRuntime())
	planRepo := service.NewConversationPlanRepo(db)
	purger := service.NewEntityPurger(service.NewEmbeddingRepo(db), service.NewEmbeddingChunkRepo(db), service.NewVersionRepo(db), noopVectorDeleter{})
	destroyer := agent.NewEphemeralDestroyer(convRepo, service.NewUserMemoryRepo(db), service.NewPersonFactRepo(db), noopSummaryRecomputer{}, purger, &agent.VectorStore{}, service.NewDelayedTaskRepo(db))
	ctx := context.Background()
	conv := &model.Conversation{ID: "c1", UserID: "u1", Mode: model.ConvModeWork}
	if err := convRepo.Create(ctx, conv); err != nil {
		t.Fatal(err)
	}

	// 生产会话 ID 是 UUID（length >= 8）；handler 日志会切前 8 位，测试别用短 ID。
	modeConv := &model.Conversation{ID: "conv-0001", UserID: "u1", Mode: model.ConvModeWork}
	if err := convRepo.Create(ctx, modeConv); err != nil {
		t.Fatal(err)
	}
	mode := updateConversationMode(convRepo)
	c, w := newCtrlContext(http.MethodPatch, "/api/conversations/conv-0001/mode", `not-json`, gin.Params{{Key: "id", Value: "conv-0001"}})
	mode(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("mode 非法 JSON = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPatch, "/api/conversations/conv-0001/mode", `{"mode":"bad"}`, gin.Params{{Key: "id", Value: "conv-0001"}})
	mode(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("mode 非法值 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPatch, "/api/conversations/conv-0001/mode", `{"mode":"plan"}`, gin.Params{{Key: "id", Value: "conv-0001"}})
	mode(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"mode":"plan"`) {
		t.Fatalf("mode 切换 = %d %s", w.Code, w.Body.String())
	}

	plan := getConversationPlan(convRepo, planRepo)
	c, w = newCtrlContext(http.MethodGet, "/api/conversations/c1/plans", "", gin.Params{{Key: "id", Value: "c1"}})
	plan(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"steps":[]`) {
		t.Fatalf("空计划 = %d %s", w.Code, w.Body.String())
	}
	if err := planRepo.Upsert(ctx, "u1", "c1", "目标", []model.PlanStep{{Content: "a", Status: "pending"}}); err != nil {
		t.Fatal(err)
	}
	c, w = newCtrlContext(http.MethodGet, "/api/conversations/c1/plans", "", gin.Params{{Key: "id", Value: "c1"}})
	plan(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "目标") {
		t.Fatalf("有计划 = %d %s", w.Code, w.Body.String())
	}

	var notified bool
	ephemeral := updateConversationEphemeral(convRepo, func(string, string) { notified = true })
	c, w = newCtrlContext(http.MethodPatch, "/api/conversations/c1/ephemeral", `not-json`, gin.Params{{Key: "id", Value: "c1"}})
	ephemeral(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("ephemeral 非法 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPatch, "/api/conversations/c1/ephemeral", `{"ephemeral":true}`, gin.Params{{Key: "id", Value: "c1"}})
	ephemeral(c)
	if w.Code != http.StatusOK || !notified {
		t.Fatalf("设无痕 = %d %s notified=%v", w.Code, w.Body.String(), notified)
	}
	defaultConv := &model.Conversation{ID: "c2", UserID: "u1", IsDefault: true}
	if err := convRepo.Create(ctx, defaultConv); err != nil {
		t.Fatal(err)
	}
	c, w = newCtrlContext(http.MethodPatch, "/api/conversations/c2/ephemeral", `{"ephemeral":true}`, gin.Params{{Key: "id", Value: "c2"}})
	ephemeral(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("默认会话设无痕 = %d", w.Code)
	}

	stop := stopChat(convRepo, service.NewConversationRuntime())
	c, w = newCtrlContext(http.MethodPost, "/api/chat/stop", `{}`, nil)
	stop(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("stop 缺 id = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/chat/stop", `{"conversation_id":"c1"}`, nil)
	stop(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"stopped":false`) {
		t.Fatalf("stop = %d %s", w.Code, w.Body.String())
	}

	deleteConv := deleteConversation(convRepo, destroyer)
	c, w = newCtrlContext(http.MethodDelete, "/api/conversations/conv-0001", "", gin.Params{{Key: "id", Value: "conv-0001"}})
	deleteConv(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"deleted"`) {
		t.Fatalf("delete conv = %d %s", w.Code, w.Body.String())
	}
	restore := restoreConversation(convRepo)
	c, w = newCtrlContext(http.MethodPost, "/api/conversations/conv-0001/restore", "", gin.Params{{Key: "id", Value: "conv-0001"}})
	restore(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"restored"`) {
		t.Fatalf("restore = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodDelete, "/api/conversations/nope", "", gin.Params{{Key: "id", Value: "nope"}})
	deleteConv(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("delete 不存在 = %d", w.Code)
	}
	_ = msgRepo
}
