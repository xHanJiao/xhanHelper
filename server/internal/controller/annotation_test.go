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

func TestAnnotationHandler_CRUD(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newCtrlTestDB(t, &model.Document{}, &model.DocumentAnnotation{}, &model.DocumentAnnotationReply{})
	docRepo := service.NewDocumentRepo(db)
	annoRepo := service.NewDocumentAnnotationRepo(db)
	replyRepo := service.NewDocumentAnnotationReplyRepo(db)
	h := NewAnnotationHandler(annoRepo, docRepo, replyRepo, nil)
	ctx := context.Background()
	doc := &model.Document{ID: "d1", UserID: "u1", Title: "文档", Content: "第一段内容。第二段内容。第三段内容。", Audience: "internal", Status: model.DocumentStatusActive}
	if err := docRepo.Create(ctx, doc); err != nil {
		t.Fatal(err)
	}

	// Create：参数校验 + 锚定成功
	c, w := newCtrlContext(http.MethodPost, "/api/documents/d1/annotations", `{"quote":"第二段内容","note":"我的批注"}`, gin.Params{{Key: "id", Value: "d1"}})
	h.CreateAnnotation(c)
	if w.Code != http.StatusOK {
		t.Fatalf("Create = %d %s", w.Code, w.Body.String())
	}
	var created struct {
		Data model.DocumentAnnotation `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Data.Quote != "第二段内容" || created.Data.StartOffset == 0 || created.Data.Orphaned {
		t.Fatalf("创建结果 = %+v", created.Data)
	}

	c, w = newCtrlContext(http.MethodPost, "/api/documents/d1/annotations", `{"quote":"  "}`, gin.Params{{Key: "id", Value: "d1"}})
	h.CreateAnnotation(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("空 quote = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/documents/d1/annotations", `{"quote":"`+strings.Repeat("a", maxAnnotationQuoteLen+1)+`"}`, gin.Params{{Key: "id", Value: "d1"}})
	h.CreateAnnotation(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("超长 quote = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/documents/missing/annotations", `{"quote":"x"}`, gin.Params{{Key: "id", Value: "missing"}})
	h.CreateAnnotation(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("文档不存在 = %d", w.Code)
	}

	// List：带回复摘要
	if err := replyRepo.CreateBatch(ctx, []model.DocumentAnnotationReply{{ID: "r1", AnnotationID: created.Data.ID, DocumentID: "d1", UserID: "u1", Role: "assistant", Content: "回复"}}); err != nil {
		t.Fatal(err)
	}
	c, w = newCtrlContext(http.MethodGet, "/api/documents/d1/annotations?limit=10", "", gin.Params{{Key: "id", Value: "d1"}})
	h.ListAnnotations(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"reply_count":1`) {
		t.Fatalf("ListAnnotations = %d %s", w.Code, w.Body.String())
	}

	c, w = newCtrlContext(http.MethodGet, "/api/annotations/"+created.Data.ID+"/replies", "", gin.Params{{Key: "id", Value: created.Data.ID}})
	h.ListReplies(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"total":1`) {
		t.Fatalf("ListReplies = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodGet, "/api/annotations/missing/replies", "", gin.Params{{Key: "id", Value: "missing"}})
	h.ListReplies(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("ListReplies 不存在 = %d", w.Code)
	}

	// Update
	c, w = newCtrlContext(http.MethodPatch, "/api/annotations/"+created.Data.ID, `{"note":"改过的"}`, gin.Params{{Key: "id", Value: created.Data.ID}})
	h.UpdateAnnotation(c)
	if w.Code != http.StatusOK {
		t.Fatalf("Update = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodPatch, "/api/annotations/"+created.Data.ID, `{}`, gin.Params{{Key: "id", Value: created.Data.ID}})
	h.UpdateAnnotation(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("缺 note = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPatch, "/api/annotations/missing", `{"note":"x"}`, gin.Params{{Key: "id", Value: "missing"}})
	h.UpdateAnnotation(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("Update 不存在 = %d", w.Code)
	}

	// Relocate：错误 quote -> 400；正确 quote -> 成功
	c, w = newCtrlContext(http.MethodPost, "/api/annotations/"+created.Data.ID+"/relocate", `{"quote":"文中没有"}`, gin.Params{{Key: "id", Value: created.Data.ID}})
	h.RelocateAnnotation(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("Relocate 不命中 = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodPost, "/api/annotations/"+created.Data.ID+"/relocate", `{"quote":"第三段内容"}`, gin.Params{{Key: "id", Value: created.Data.ID}})
	h.RelocateAnnotation(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "第三段内容") {
		t.Fatalf("Relocate = %d %s", w.Code, w.Body.String())
	}

	// Delete：级联回复
	c, w = newCtrlContext(http.MethodDelete, "/api/annotations/"+created.Data.ID, "", gin.Params{{Key: "id", Value: created.Data.ID}})
	h.DeleteAnnotation(c)
	if w.Code != http.StatusOK {
		t.Fatalf("Delete = %d %s", w.Code, w.Body.String())
	}
	var replies int64
	if err := db.Model(&model.DocumentAnnotationReply{}).Count(&replies).Error; err != nil {
		t.Fatal(err)
	}
	if replies != 0 {
		t.Fatalf("回复未级联删除: %d", replies)
	}
	c, w = newCtrlContext(http.MethodDelete, "/api/annotations/missing", "", gin.Params{{Key: "id", Value: "missing"}})
	h.DeleteAnnotation(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("Delete 不存在 = %d", w.Code)
	}
}

func TestAnnotationHandler_ReplyValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := NewAnnotationHandler(nil, nil, nil, nil)
	c, w := newCtrlContext(http.MethodPost, "/api/annotations/a1/reply", `{"content":"`+strings.Repeat("x", maxAnnotationReplyLen+1)+`"}`, gin.Params{{Key: "id", Value: "a1"}})
	h.ReplyAnnotation(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("超长追问 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/annotations/a1/reply", `not-json`, gin.Params{{Key: "id", Value: "a1"}})
	h.ReplyAnnotation(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("非法 JSON = %d", w.Code)
	}
}

func TestAnnotationHelpers(t *testing.T) {
	if got := normalizeQuote("  a \n\t b  "); got != "a b" {
		t.Fatalf("normalizeQuote = %q", got)
	}
	long := strings.Repeat("前", maxAnchorHintLen+5)
	if got := capHintTail(long); len([]rune(got)) != maxAnchorHintLen || !strings.HasSuffix(got, "前") {
		t.Fatalf("capHintTail len=%d", len([]rune(got)))
	}
	if got := capHintHead(long); len([]rune(got)) != maxAnchorHintLen {
		t.Fatalf("capHintHead len=%d", len([]rune(got)))
	}
	if got := capHintTail("短"); got != "短" {
		t.Fatalf("capHintTail 短 = %q", got)
	}
}
