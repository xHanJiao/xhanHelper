package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func TestMessageDebugHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newCtrlTestDB(t, &model.Message{}, &model.UserMemory{}, &model.Note{}, &model.LlmCostDetail{}, &model.LlmModelPrice{})
	msgRepo := service.NewMessageRepo(db, service.NewConversationRuntime())
	memRepo := service.NewUserMemoryRepo(db)
	noteRepo := service.NewNoteRepo(db)
	costRepo := service.NewLlmCostRepo(db)
	priceRepo := service.NewLlmPriceRepo(db)
	h := NewMessageDebugHandler(msgRepo, memRepo, noteRepo, costRepo, priceRepo, nil)
	ctx := context.Background()
	base := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	reqJSON := `{"model":"x"}`
	extra := `{"k":"v"}`
	msgs := []model.Message{
		{ID: "u1", UserID: "u1", ConversationID: "c1", Role: "user", Content: "问", RequestJSON: &reqJSON, Extra: &extra, Status: model.MsgStatusNormal, CreatedAt: base},
		{ID: "t1", UserID: "u1", ConversationID: "c1", Role: "tool", Content: "工具", Status: model.MsgStatusNormal, CreatedAt: base.Add(time.Second)},
		{ID: "a1", UserID: "u1", ConversationID: "c1", Role: "assistant", Content: "答", Status: model.MsgStatusNormal, CreatedAt: base.Add(2 * time.Second)},
		{ID: "u2", UserID: "u1", ConversationID: "c1", Role: "user", Content: "下一轮", Status: model.MsgStatusNormal, CreatedAt: base.Add(3 * time.Second)},
	}
	for i := range msgs {
		if err := msgRepo.Create(ctx, &msgs[i]); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}
	if err := db.Create(&model.UserMemory{ID: "m1", UserID: "u1", MemoryKey: "k", ContentHash: "h", MemoryValue: "记忆正文"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := noteRepo.Create(ctx, &model.Note{ID: "n1", UserID: "u1", Topic: "t", Content: "笔记正文", Status: model.NoteStatusNormal}); err != nil {
		t.Fatal(err)
	}

	c, w := newCtrlContext(http.MethodGet, "/api/admin/messages/u1/debug", "", gin.Params{{Key: "id", Value: "u1"}})
	h.GetMessageDebug(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "t1") || strings.Contains(w.Body.String(), "u2") {
		t.Fatalf("GetMessageDebug = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodGet, "/api/admin/messages/a1/debug", "", gin.Params{{Key: "id", Value: "a1"}})
	h.GetMessageDebug(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("非 user 锚点 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodGet, "/api/admin/messages/nope/debug", "", gin.Params{{Key: "id", Value: "nope"}})
	h.GetMessageDebug(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("锚点不存在 = %d", w.Code)
	}

	c, w = newCtrlContext(http.MethodGet, "/api/admin/messages/u1/debug-detail?field=request_json", "", gin.Params{{Key: "id", Value: "u1"}})
	h.GetMessageDebugDetail(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "model") {
		t.Fatalf("detail request_json = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodGet, "/api/admin/messages/u1/debug-detail?field=extra", "", gin.Params{{Key: "id", Value: "u1"}})
	h.GetMessageDebugDetail(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "extra") {
		t.Fatalf("detail extra = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodGet, "/api/admin/messages/u1/debug-detail?field=bad", "", gin.Params{{Key: "id", Value: "u1"}})
	h.GetMessageDebugDetail(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("detail 非法 field = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodGet, "/api/admin/messages/nope/debug-detail?field=extra", "", gin.Params{{Key: "id", Value: "nope"}})
	h.GetMessageDebugDetail(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("detail 不存在 = %d", w.Code)
	}

	for _, tc := range []struct{ typ, id, want string }{
		{"memory", "m1", "记忆正文"},
		{"note", "n1", "笔记正文"},
		{"history", "a1", "答"},
	} {
		c, w = newCtrlContext(http.MethodGet, "/api/admin/resource-lookup?type="+tc.typ+"&id="+tc.id, "", nil)
		h.LookupResource(c)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), tc.want) {
			t.Fatalf("lookup %s = %d %s", tc.typ, w.Code, w.Body.String())
		}
	}
	c, w = newCtrlContext(http.MethodGet, "/api/admin/resource-lookup?type=bad&id=x", "", nil)
	h.LookupResource(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("未知类型 = %d", w.Code)
	}

	c, w = newCtrlContext(http.MethodPost, "/api/admin/resource-lookup/batch", `[{"type":"memory","id":"m1"},{"type":"bad","id":"x"}]`, nil)
	h.LookupResourcesBatch(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "记忆正文") || !strings.Contains(w.Body.String(), "(未找到)") {
		t.Fatalf("batch lookup = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodPost, "/api/admin/resource-lookup/batch", `not-json`, nil)
	h.LookupResourcesBatch(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("batch 非法 JSON = %d", w.Code)
	}
}

func TestSubAgentAdminHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newCtrlTestDB(t, &model.Conversation{}, &model.Message{}, &model.LlmCostDetail{})
	convRepo := service.NewConversationRepo(db, service.NewConversationRuntime())
	msgRepo := service.NewMessageRepo(db, service.NewConversationRuntime())
	costRepo := service.NewLlmCostRepo(db)
	h := NewSubAgentAdminHandler(convRepo, msgRepo, costRepo)
	ctx := context.Background()
	parent := "p1"
	extra := `{"subagent_type":"web_explore","sub_agent_result":{"state":"completed","ended_at":"2026-12-10T09:00:00Z"}}`
	badExtra := `{bad`
	convs := []model.Conversation{
		{ID: "c0", UserID: "u1", Title: "父"},
		{ID: "c1", UserID: "u1", Title: "子", ParentID: &parent, Extra: extra},
		{ID: "c2", UserID: "u1", Title: "坏子", ParentID: &parent, Extra: badExtra},
	}
	for i := range convs {
		if i == 2 {
			// 坏 extra 行直接落库（Create 会校验 extra），用于覆盖 admin 列表的容错
			if err := db.Create(&convs[i]).Error; err != nil {
				t.Fatalf("seed bad conv %d: %v", i, err)
			}
			continue
		}
		if err := convRepo.Create(ctx, &convs[i]); err != nil {
			t.Fatalf("seed conv %d: %v", i, err)
		}
	}
	for i, m := range []model.Message{
		{ID: "m1", UserID: "u1", ConversationID: "c1", Role: "user", Content: "子任务", Status: model.MsgStatusNormal},
		{ID: "m2", UserID: "u1", ConversationID: "c1", Role: "assistant", Content: "结果", Status: model.MsgStatusNormal},
	} {
		if err := msgRepo.Create(ctx, &m); err != nil {
			t.Fatalf("seed msg %d: %v", i, err)
		}
	}
	if err := costRepo.Insert(ctx, &model.LlmCostDetail{Date: "2026-12-10", UserID: "u1", Category: "main_chat", Model: "flash", ConvID: "c1", TotalTokens: 10}); err != nil {
		t.Fatal(err)
	}

	c, w := newCtrlContext(http.MethodGet, "/api/admin/subagents", "", nil)
	h.List(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "web_explore") || !strings.Contains(w.Body.String(), `"has_more":false`) {
		t.Fatalf("subagent List = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodGet, "/api/admin/subagents/c1/messages", "", gin.Params{{Key: "id", Value: "c1"}})
	h.Messages(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"first_user_msg_id":"m1"`) {
		t.Fatalf("subagent Messages = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodGet, "/api/admin/subagents/c0/messages", "", gin.Params{{Key: "id", Value: "c0"}})
	h.Messages(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("父会话 Messages = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodGet, "/api/admin/subagents/nope/messages", "", gin.Params{{Key: "id", Value: "nope"}})
	h.Messages(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("不存在 Messages = %d", w.Code)
	}
}

func TestAdminUserHandlers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newCtrlTestDB(t, &model.User{}, &model.UserToken{}, &model.Message{}, &model.Note{}, &model.UserMemory{}, &model.Document{}, &model.WorkerRole{})
	repo := service.NewUserRepo(db, 5, 5)

	create := createUserByAdmin(repo)
	c, w := newCtrlContext(http.MethodPost, "/api/admin/users", `{"username":"","password":""}`, nil)
	create(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("缺字段 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/admin/users", `{"username":"bob","password":"short"}`, nil)
	create(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("弱密码 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/admin/users", `{"username":"bob","password":"long-enough-1"}`, nil)
	create(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "bob") {
		t.Fatalf("create user = %d %s", w.Code, w.Body.String())
	}
	var created struct {
		Data struct {
			UserID string `json:"user_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/admin/users", `{"username":"bob","password":"long-enough-1"}`, nil)
	create(c)
	if w.Code != http.StatusConflict {
		t.Fatalf("重复用户名 = %d %s", w.Code, w.Body.String())
	}

	list := listUsers(repo)
	c, w = newCtrlContext(http.MethodGet, "/api/admin/users?limit=999&days=0", "", nil)
	list(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"total_count":1`) {
		t.Fatalf("listUsers = %d %s", w.Code, w.Body.String())
	}

	reset := resetUserPassword(repo)
	c, w = newCtrlContext(http.MethodPost, "/api/admin/users/"+created.Data.UserID+"/reset-password", "", gin.Params{{Key: "id", Value: created.Data.UserID}})
	reset(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "new_password") {
		t.Fatalf("reset password = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodPost, "/api/admin/users/nope/reset-password", "", gin.Params{{Key: "id", Value: "nope"}})
	reset(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("reset 不存在 = %d %s", w.Code, w.Body.String())
	}
}

func TestImageHandler_UploadServeList(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h, db, store := setupImageHandler(t)
	ctx := context.Background()
	png := tinyPNG(t)

	// 裸字节上传
	c, w := newCtrlContext(http.MethodPost, "/api/images/upload", string(png), nil)
	c.Request.Header.Set("Content-Type", "image/png")
	h.Upload(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "image_id") {
		t.Fatalf("裸字节上传 = %d %s", w.Code, w.Body.String())
	}
	var up struct {
		Data struct {
			ImageID string `json:"image_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &up); err != nil {
		t.Fatal(err)
	}

	// multipart 上传
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", "x.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(png); err != nil {
		t.Fatal(err)
	}
	_ = mw.Close()
	c, w = newCtrlContext(http.MethodPost, "/api/images/upload", buf.String(), nil)
	c.Request.Header.Set("Content-Type", mw.FormDataContentType())
	h.Upload(c)
	if w.Code != http.StatusOK {
		t.Fatalf("multipart 上传 = %d %s", w.Code, w.Body.String())
	}

	// 非法 content-type
	c, w = newCtrlContext(http.MethodPost, "/api/images/upload", "x", nil)
	c.Request.Header.Set("Content-Type", "text/plain")
	h.Upload(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("非法提交方式 = %d", w.Code)
	}

	// 私有读（原图 + fit）
	c, w = newCtrlContext(http.MethodGet, "/api/images/"+up.Data.ImageID+"/file", "", gin.Params{{Key: "id", Value: up.Data.ImageID}})
	h.ServePrivate(c)
	if w.Code != http.StatusOK || w.Body.Len() == 0 {
		t.Fatalf("ServePrivate = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodGet, "/api/images/"+up.Data.ImageID+"/file?fit=1", "", gin.Params{{Key: "id", Value: up.Data.ImageID}})
	h.ServePrivate(c)
	if w.Code != http.StatusOK || w.Body.Len() == 0 {
		t.Fatalf("ServePrivate fit = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodGet, "/api/images/nope/file", "", gin.Params{{Key: "id", Value: "nope"}})
	h.ServePrivate(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("私有读不存在 = %d", w.Code)
	}

	// 列表
	c, w = newCtrlContext(http.MethodGet, "/api/images?limit=10&offset=-1", "", nil)
	h.List(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), up.Data.ImageID) {
		t.Fatalf("List = %d %s", w.Code, w.Body.String())
	}

	// 公开读：私有 -> 404；改 public 后 -> 200
	file := up.Data.ImageID + ".png"
	c, w = newCtrlContext(http.MethodGet, "/images/"+file, "", gin.Params{{Key: "file", Value: file}})
	h.ServePublic(c)
	c.Writer.WriteHeaderNow() // gin v1.12：Status() 只记状态，等引擎收尾才落到 recorder
	if w.Code != http.StatusNotFound {
		t.Fatalf("私有图公开读 = %d", w.Code)
	}
	if err := db.Model(&model.ImageAsset{ID: up.Data.ImageID}).Update("visibility", model.ImageVisibilityPublic).Error; err != nil {
		t.Fatal(err)
	}
	c, w = newCtrlContext(http.MethodGet, "/images/"+file, "", gin.Params{{Key: "file", Value: file}})
	h.ServePublic(c)
	if w.Code != http.StatusOK || w.Body.Len() == 0 {
		t.Fatalf("公开读 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodGet, "/images/not-a-uuid.png", "", gin.Params{{Key: "file", Value: "not-a-uuid.png"}})
	h.ServePublic(c)
	c.Writer.WriteHeaderNow()
	if w.Code != http.StatusNotFound {
		t.Fatalf("非法文件名 = %d", w.Code)
	}

	// 删除：不存在 / 他人 / 本人
	c, w = newCtrlContext(http.MethodDelete, "/api/images/nope", "", gin.Params{{Key: "id", Value: "nope"}})
	h.Delete(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("删除不存在 = %d", w.Code)
	}
	other, err := store.Upload(ctx, "u2", model.ImageSourceChat, model.ImageVisibilityPrivate, png)
	if err != nil {
		t.Fatal(err)
	}
	c, w = newCtrlContext(http.MethodDelete, "/api/images/"+other.ID, "", gin.Params{{Key: "id", Value: other.ID}})
	h.Delete(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("删他人图 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodDelete, "/api/images/"+up.Data.ImageID, "", gin.Params{{Key: "id", Value: up.Data.ImageID}})
	h.Delete(c)
	if w.Code != http.StatusOK {
		t.Fatalf("删除 = %d %s", w.Code, w.Body.String())
	}

	// readUpload / clampLimit 边界
	plain, _ := newCtrlContext(http.MethodPost, "/api/images/upload", "x", nil)
	plain.Request.Header.Set("Content-Type", "text/plain")
	if _, err := readUpload(plain); err == nil {
		t.Fatal("非法 content-type 应报错")
	}
	if n := clampLimit("", 50, 200); n != 50 {
		t.Fatalf("clamp 默认 = %d", n)
	}
	if n := clampLimit("999", 50, 200); n != 200 {
		t.Fatalf("clamp 上限 = %d", n)
	}
	if n := clampLimit("abc", 50, 200); n != 50 {
		t.Fatalf("clamp 非法 = %d", n)
	}
}
