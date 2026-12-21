package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

type apiErrorBody struct {
	Status    string          `json:"status"`
	ErrorCode int             `json:"errorCode"`
	ErrMsg    string          `json:"errMsg"`
	Data      json.RawMessage `json:"data"`
}

func assertAPIError(t *testing.T, w *httptest.ResponseRecorder, code int, errMsg string) {
	t.Helper()
	if w.Code != code {
		t.Fatalf("HTTP = %d, want %d; body=%s", w.Code, code, w.Body.String())
	}
	var body apiErrorBody
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v; body=%s", err, w.Body.String())
	}
	if body.Status != "error" || body.ErrorCode != code || body.ErrMsg != errMsg || string(body.Data) != "null" {
		t.Fatalf("error body = %+v (data=%s), want status=error code=%d errMsg=%q data=null", body, body.Data, code, errMsg)
	}
}

func TestDocumentHandler_ListAndTags(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newCtrlTestDB(t, &model.Document{})
	repo := service.NewDocumentRepo(db)
	h := NewDocumentHandler(repo)
	ctx := context.Background()
	for _, doc := range []model.Document{
		{ID: "d1", UserID: "u1", Title: "成品", Content: "正文一", Tags: "Go,测试", Audience: model.DocumentAudienceFinished, Status: model.DocumentStatusActive},
		{ID: "d2", UserID: "u1", Title: "材料", Content: "正文二", Tags: "Go", Audience: model.DocumentAudienceInternal, Status: model.DocumentStatusActive},
		{ID: "d3", UserID: "u2", Title: "别人的", Content: "x", Audience: model.DocumentAudienceFinished, Status: model.DocumentStatusActive},
	} {
		if err := repo.Create(ctx, &doc); err != nil {
			t.Fatal(err)
		}
	}

	c, w := newCtrlContext(http.MethodGet, "/api/documents?limit=10", "", nil)
	h.ListDocuments(c)
	if w.Code != http.StatusOK {
		t.Fatalf("ListDocuments = %d %s", w.Code, w.Body.String())
	}
	var listResp struct {
		Data struct {
			Documents []model.Document `json:"documents"`
			Total     int64            `json:"total"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if listResp.Data.Total != 1 || listResp.Data.Documents[0].ID != "d1" {
		t.Fatalf("默认 audience 应只给成品: %+v", listResp.Data)
	}

	c, w = newCtrlContext(http.MethodGet, "/api/documents?audience=all&tags=Go&fields=title", "", nil)
	h.ListDocuments(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "d2") {
		t.Fatalf("audience=all = %d %s", w.Code, w.Body.String())
	}

	c, w = newCtrlContext(http.MethodGet, "/api/documents?audience=bad", "", nil)
	h.ListDocuments(c)
	assertAPIError(t, w, http.StatusBadRequest, "audience 必须为 finished / internal / all")

	c, w = newCtrlContext(http.MethodGet, "/api/documents/tags", "", nil)
	h.ListDocumentTags(c)
	if w.Code != http.StatusOK {
		t.Fatalf("ListDocumentTags = %d %s", w.Code, w.Body.String())
	}
	var tagResp struct {
		Data struct {
			Tags []service.TagCount `json:"tags"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &tagResp); err != nil {
		t.Fatal(err)
	}
	if len(tagResp.Data.Tags) == 0 {
		t.Fatal("finished 标签不应为空")
	}

	c, w = newCtrlContext(http.MethodGet, "/api/documents/tags?audience=bad", "", nil)
	h.ListDocumentTags(c)
	assertAPIError(t, w, http.StatusBadRequest, "audience 必须为 finished / internal / all")
}

func TestDocumentHandler_GetAndTrash(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newCtrlTestDB(t, &model.Document{}, &model.DocumentAnnotation{}, &model.DocumentAnnotationReply{}, &model.DocumentShare{}, &model.ImageRef{})
	repo := service.NewDocumentRepo(db)
	h := NewDocumentHandler(repo)
	ctx := context.Background()
	docs := []model.Document{
		{ID: "d1", UserID: "u1", Title: "一", Content: "x", Audience: "internal", Status: model.DocumentStatusActive},
		{ID: "d2", UserID: "u1", Title: "二", Content: "y", Audience: "internal", Status: model.DocumentStatusActive},
	}
	for i := range docs {
		if err := repo.Create(ctx, &docs[i]); err != nil {
			t.Fatal(err)
		}
	}

	c, w := newCtrlContext(http.MethodGet, "/api/documents/d1", "", gin.Params{{Key: "id", Value: "d1"}})
	h.GetDocument(c)
	if w.Code != http.StatusOK {
		t.Fatalf("GetDocument = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodGet, "/api/documents/nope", "", gin.Params{{Key: "id", Value: "nope"}})
	h.GetDocument(c)
	assertAPIError(t, w, http.StatusNotFound, "文档不存在")

	c, w = newCtrlContext(http.MethodDelete, "/api/documents/d1", "", gin.Params{{Key: "id", Value: "d1"}})
	h.DeleteDocument(c)
	if w.Code != http.StatusOK {
		t.Fatalf("DeleteDocument = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodDelete, "/api/documents/d1", "", gin.Params{{Key: "id", Value: "d1"}})
	h.DeleteDocument(c)
	assertAPIError(t, w, http.StatusNotFound, "文档不存在")

	c, w = newCtrlContext(http.MethodGet, "/api/documents/trash", "", nil)
	h.ListTrashDocuments(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "d1") {
		t.Fatalf("ListTrash = %d %s", w.Code, w.Body.String())
	}

	c, w = newCtrlContext(http.MethodPost, "/api/documents/nope/restore", "", gin.Params{{Key: "id", Value: "nope"}})
	h.RestoreDocument(c)
	assertAPIError(t, w, http.StatusNotFound, "回收站里没有这篇文档")
	c, w = newCtrlContext(http.MethodPost, "/api/documents/d1/restore", "", gin.Params{{Key: "id", Value: "d1"}})
	h.RestoreDocument(c)
	if w.Code != http.StatusOK {
		t.Fatalf("Restore = %d %s", w.Code, w.Body.String())
	}

	// 再删两条（d1 已恢复，再删一次；d2 直接删），验证批量恢复与清空。
	for _, id := range []string{"d1", "d2"} {
		rows, err := repo.Delete(ctx, id, "u1")
		if err != nil || rows != 1 {
			t.Fatalf("Delete %s = %d, %v", id, rows, err)
		}
	}
	c, w = newCtrlContext(http.MethodPost, "/api/documents/trash/restore", "", nil)
	h.RestoreAllTrashDocuments(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"restored":2`) {
		t.Fatalf("RestoreAll = %d %s", w.Code, w.Body.String())
	}

	for _, id := range []string{"d1", "d2"} {
		if _, err := repo.Delete(ctx, id, "u1"); err != nil {
			t.Fatal(err)
		}
	}
	c, w = newCtrlContext(http.MethodDelete, "/api/documents/trash", "", nil)
	h.PurgeAllTrashDocuments(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"purged":2`) {
		t.Fatalf("PurgeAll = %d %s", w.Code, w.Body.String())
	}
}

func TestDocumentHandler_ListDBErrorFormat(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newCtrlTestDB(t, &model.Document{})
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	h := NewDocumentHandler(service.NewDocumentRepo(db))
	c, w := newCtrlContext(http.MethodGet, "/api/documents?limit=10", "", nil)
	h.ListDocuments(c)
	assertAPIError(t, w, http.StatusInternalServerError, "查询文档列表失败")
}

func TestDocumentHelpers(t *testing.T) {
	if got := parseDocTags(" Go, ,测试,Go "); len(got) != 2 || got[0] != "Go" || got[1] != "测试" {
		t.Fatalf("parseDocTags = %v", got)
	}
	if got := parseDocFields(" title,unknown, content "); len(got) != 2 || got[0] != "title" {
		t.Fatalf("parseDocFields = %v", got)
	}
}
