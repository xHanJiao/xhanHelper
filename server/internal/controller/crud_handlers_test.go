package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

type noopVectorDeleter struct{}

func (noopVectorDeleter) Delete(string) {}

func TestMemoryHandler_CRUD(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newCtrlTestDB(t, &model.UserMemory{}, &model.Embedding{}, &model.EmbeddingChunk{}, &model.ContentVersion{})
	repo := service.NewUserMemoryRepo(db)
	purger := service.NewEntityPurger(service.NewEmbeddingRepo(db), service.NewEmbeddingChunkRepo(db), service.NewVersionRepo(db), noopVectorDeleter{})
	h := NewMemoryHandler(repo, purger)
	ctx := context.Background()
	memories := []model.UserMemory{
		{ID: "m1", UserID: "u1", MemoryKey: "Go", ContentHash: "h1", MemoryValue: "Go 泛型", Topic: "Go", Source: model.MemorySourcePostChat},
		{ID: "m2", UserID: "u1", MemoryKey: "Python", ContentHash: "h2", MemoryValue: "Python 异步", Topic: "Python", Source: model.MemorySourceInline},
	}
	for i := range memories {
		if err := repo.Create(ctx, &memories[i]); err != nil {
			t.Fatal(err)
		}
	}

	c, w := newCtrlContext(http.MethodGet, "/api/memories?keyword=Go&topic=Go", "", nil)
	h.ListMemories(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"total":1`) {
		t.Fatalf("ListMemories = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodGet, "/api/memories/topics", "", nil)
	h.ListMemoryTopics(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Go") {
		t.Fatalf("ListMemoryTopics = %d %s", w.Code, w.Body.String())
	}

	c, w = newCtrlContext(http.MethodPost, "/api/memories/batch", `{"ids":["m1","m2","missing"]}`, nil)
	h.BatchGetMemories(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "m1") {
		t.Fatalf("BatchGetMemories = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodPost, "/api/memories/batch", `{}`, nil)
	h.BatchGetMemories(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("空 batch = %d", w.Code)
	}

	c, w = newCtrlContext(http.MethodPatch, "/api/memories/m1/rating", `{"rating":1}`, gin.Params{{Key: "id", Value: "m1"}})
	h.SetMemoryRating(c)
	if w.Code != http.StatusOK {
		t.Fatalf("SetMemoryRating = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodPatch, "/api/memories/m1/rating", `{"rating":2}`, gin.Params{{Key: "id", Value: "m1"}})
	h.SetMemoryRating(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("非法 rating = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPatch, "/api/memories/nope/rating", `{"rating":0}`, gin.Params{{Key: "id", Value: "nope"}})
	h.SetMemoryRating(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("rating 不存在 = %d", w.Code)
	}

	c, w = newCtrlContext(http.MethodDelete, "/api/memories/m1", "", gin.Params{{Key: "id", Value: "m1"}})
	h.DeleteMemory(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"deleted":true`) {
		t.Fatalf("DeleteMemory = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodDelete, "/api/memories/m1", "", gin.Params{{Key: "id", Value: "m1"}})
	h.DeleteMemory(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("重复删除 = %d", w.Code)
	}

	c, w = newCtrlContext(http.MethodPost, "/api/memories/batch-delete", `{"ids":["m2"]}`, nil)
	h.BatchDeleteMemories(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"deleted":1`) {
		t.Fatalf("BatchDelete = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodPost, "/api/memories/batch-delete", `{"ids":[]}`, nil)
	h.BatchDeleteMemories(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("空 batch-delete = %d", w.Code)
	}
}

func TestBillHandler_ReadsAndExport(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newCtrlTestDB(t, &model.Bill{})
	repo := service.NewBillRepo(db)
	h := NewBillHandler(repo)
	ctx := context.Background()
	for i, bill := range []model.Bill{
		{ID: "b1", UserID: "u1", Item: "午餐", Amount: 30, Category1: "餐饮", Category2: "堂食", ConsumeType: "一次性", Date: "2026-12-01", PayType: "现金", Owner: "我", Status: model.BillStatusNormal},
		{ID: "b2", UserID: "u1", Item: "地铁", Amount: 6, Category1: "交通", Category2: "地铁", ConsumeType: "一次性", Date: "2026-12-02", PayType: "现金", Owner: "我", Status: model.BillStatusNormal},
	} {
		if err := repo.Create(ctx, &bill); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}

	c, w := newCtrlContext(http.MethodGet, "/api/bills?category=餐饮", "", nil)
	h.ListBills(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"total":1`) {
		t.Fatalf("ListBills = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodGet, "/api/bills/stats", "", nil)
	h.StatsBills(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"count":2`) {
		t.Fatalf("StatsBills = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodGet, "/api/bills/owners", "", nil)
	h.OwnersBills(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "我") {
		t.Fatalf("OwnersBills = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodGet, "/api/bills/categories", "", nil)
	h.CategoriesBills(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "餐饮") {
		t.Fatalf("CategoriesBills = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodGet, "/api/bills/export?start_date=2026-12-01&end_date=2026-12-31", "", nil)
	h.ExportBills(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "项目,实际消费") || !strings.Contains(w.Body.String(), "午餐") {
		t.Fatalf("ExportBills = %d %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Content-Type"); !strings.Contains(got, "text/csv") {
		t.Fatalf("Content-Type = %q", got)
	}
	if !contains([]string{"a", "b"}, "b") || contains([]string{"a"}, "c") || min(1, 2) != 1 {
		t.Fatal("contains/min helper 不对")
	}
}

func TestAgentHandler_CRUD(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newCtrlTestDB(t, &model.Agent{}, &model.Conversation{})
	repo := service.NewAgentRepo(db)
	convRepo := service.NewConversationRepo(db)
	h := NewAgentHandler(repo, nil)
	ctx := context.Background()

	c, w := newCtrlContext(http.MethodPost, "/api/agents", `{"name":"","system_prompt":"p"}`, nil)
	h.CreateAgent(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("空 name = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/agents", `{"name":"助手","system_prompt":"你是助手"}`, nil)
	h.CreateAgent(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "助手") {
		t.Fatalf("CreateAgent = %d %s", w.Code, w.Body.String())
	}
	var created struct {
		Data model.Agent `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}

	c, w = newCtrlContext(http.MethodGet, "/api/agents", "", nil)
	h.ListAgents(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"total":1`) {
		t.Fatalf("ListAgents = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodGet, "/api/agents/input-bar", "", nil)
	h.ListAgentsForInputBar(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"page_size":3`) {
		t.Fatalf("InputBar 新会话 = %d %s", w.Code, w.Body.String())
	}

	conv := &model.Conversation{ID: "c1", UserID: "u1", AgentID: &created.Data.ID}
	if err := convRepo.Create(ctx, conv); err != nil {
		t.Fatal(err)
	}
	c, w = newCtrlContext(http.MethodGet, "/api/agents/input-bar?conv_id=c1", "", nil)
	h.ListAgentsForInputBar(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), created.Data.ID) {
		t.Fatalf("InputBar 已绑定 = %d %s", w.Code, w.Body.String())
	}

	c, w = newCtrlContext(http.MethodGet, "/api/agents/"+created.Data.ID, "", gin.Params{{Key: "id", Value: created.Data.ID}})
	h.GetAgent(c)
	if w.Code != http.StatusOK {
		t.Fatalf("GetAgent = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodGet, "/api/agents/nope", "", gin.Params{{Key: "id", Value: "nope"}})
	h.GetAgent(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("GetAgent 不存在 = %d", w.Code)
	}

	c, w = newCtrlContext(http.MethodPatch, "/api/agents/"+created.Data.ID, `{"name":"新名字","model":"pro"}`, gin.Params{{Key: "id", Value: created.Data.ID}})
	h.UpdateAgent(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "新名字") {
		t.Fatalf("UpdateAgent = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodPatch, "/api/agents/"+created.Data.ID, `{"name":""}`, gin.Params{{Key: "id", Value: created.Data.ID}})
	h.UpdateAgent(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("Update 空 name = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPatch, "/api/agents/nope", `{}`, gin.Params{{Key: "id", Value: "nope"}})
	h.UpdateAgent(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("Update 不存在 = %d", w.Code)
	}

	c, w = newCtrlContext(http.MethodDelete, "/api/agents/"+created.Data.ID, "", gin.Params{{Key: "id", Value: created.Data.ID}})
	h.DeleteAgent(c)
	if w.Code != http.StatusOK {
		t.Fatalf("DeleteAgent = %d %s", w.Code, w.Body.String())
	}
}

func TestPromptHandler_CRUD(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newCtrlTestDB(t, &model.UserPrompt{})
	repo := service.NewUserPromptRepo(db)
	h := NewPromptHandler(repo)

	c, w := newCtrlContext(http.MethodPost, "/api/prompts", `{"prompt_type":"bad","system_prompt":"p"}`, nil)
	h.CreatePrompt(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("非法 type = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/prompts", `{"prompt_type":"flash","system_prompt":""}`, nil)
	h.CreatePrompt(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("空 prompt = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/prompts", `{"prompt_type":"flash","system_prompt":"v1"}`, nil)
	h.CreatePrompt(c)
	if w.Code != http.StatusOK {
		t.Fatalf("CreatePrompt = %d %s", w.Code, w.Body.String())
	}
	var created struct {
		Data model.UserPrompt `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	c, w = newCtrlContext(http.MethodGet, "/api/prompts?type=flash", "", nil)
	h.ListPrompts(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"total":1`) {
		t.Fatalf("ListPrompts = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodPost, "/api/prompts/"+created.Data.ID+"/rollback", "", gin.Params{{Key: "id", Value: created.Data.ID}})
	h.RollbackPrompt(c)
	if w.Code != http.StatusOK {
		t.Fatalf("Rollback = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodPost, "/api/prompts/nope/rollback", "", gin.Params{{Key: "id", Value: "nope"}})
	h.RollbackPrompt(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("Rollback 不存在 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodDelete, "/api/prompts/"+created.Data.ID, "", gin.Params{{Key: "id", Value: created.Data.ID}})
	h.DeletePrompt(c)
	if w.Code != http.StatusOK {
		t.Fatalf("DeletePrompt = %d %s", w.Code, w.Body.String())
	}
}

func TestToolHandler_CRUD(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newCtrlTestDB(t, &model.ToolRegistry{})
	repo := service.NewToolRepo(db)
	h := NewToolHandler(repo)

	c, w := newCtrlContext(http.MethodPost, "/api/tools", `{"name":"","schema_json":"{}"}`, nil)
	h.CreateTool(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("空 name = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/tools", `{"name":"t","schema_json":"not-json"}`, nil)
	h.CreateTool(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("非法 schema = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/tools", `{"name":"weather","description":"d","schema_json":"{}"}`, nil)
	h.CreateTool(c)
	if w.Code != http.StatusOK {
		t.Fatalf("CreateTool = %d %s", w.Code, w.Body.String())
	}
	var created struct {
		Data model.ToolRegistry `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Data.Status != "draft" || created.Data.UserID != "u1" {
		t.Fatalf("创建默认值 = %+v", created.Data)
	}

	c, w = newCtrlContext(http.MethodGet, "/api/tools?status=draft", "", nil)
	h.ListTools(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"total":1`) {
		t.Fatalf("ListTools = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodPatch, "/api/tools/"+created.Data.ID, `{"name":"weather2","description":"d2","schema_json":"{}"}`, gin.Params{{Key: "id", Value: created.Data.ID}})
	h.UpdateTool(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "weather2") {
		t.Fatalf("UpdateTool = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodPatch, "/api/tools/nope", `{}`, gin.Params{{Key: "id", Value: "nope"}})
	h.UpdateTool(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("Update 不存在 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodDelete, "/api/tools/"+created.Data.ID, "", gin.Params{{Key: "id", Value: created.Data.ID}})
	h.DeleteTool(c)
	if w.Code != http.StatusOK {
		t.Fatalf("DeleteTool = %d %s", w.Code, w.Body.String())
	}
}
