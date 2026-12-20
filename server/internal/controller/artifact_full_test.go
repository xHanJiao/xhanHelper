package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"xhan-helper/internal/model"
)

func TestArtifactHandler_FullFlow(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newCtrlTestDB(t, &model.Artifact{}, &model.ImageAsset{}, &model.ImageRef{})
	h := newArtifactHandlerForTest(t, db)
	ctx := context.Background()

	if err := h.repo.Create(ctx, &model.Artifact{ID: "a1", UserID: "u1", ConversationID: "c1", Title: "一", Summary: "摘要", Tags: "Go,测试", HTML: "<html>one</html>"}); err != nil {
		t.Fatal(err)
	}
	if err := h.repo.Create(ctx, &model.Artifact{ID: "a2", UserID: "u2", ConversationID: "c2", Title: "别人的", HTML: "<html>two</html>"}); err != nil {
		t.Fatal(err)
	}
	image, err := h.images.Upload(ctx, "u1", model.ImageSourceDoc, model.ImageVisibilityPublic, tinyPNG(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.repo.Create(ctx, &model.Artifact{ID: "a3", UserID: "u1", ConversationID: "c1", Title: "带图", Tags: "Go", HTML: fmt.Sprintf(`<html><img src="image:%s"></html>`, image.ID)}); err != nil {
		t.Fatal(err)
	}
	if err := h.refs.Sync(ctx, model.ImageOwnerArtifact, "a3", []string{image.ID}); err != nil {
		t.Fatal(err)
	}

	c, w := newCtrlContext(http.MethodGet, "/api/artifacts/a1", "", gin.Params{{Key: "id", Value: "a1"}})
	h.GetArtifact(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "one") {
		t.Fatalf("GetArtifact = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodGet, "/api/artifacts/nope", "", gin.Params{{Key: "id", Value: "nope"}})
	h.GetArtifact(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("GetArtifact 不存在 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodGet, "/api/artifacts/a2", "", gin.Params{{Key: "id", Value: "a2"}})
	h.GetArtifact(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("他人页面 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodGet, "/api/artifacts/a3?inline=1", "", gin.Params{{Key: "id", Value: "a3"}})
	h.GetArtifact(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "data:image") {
		t.Fatalf("inline = %d %s", w.Code, w.Body.String())
	}

	for _, url := range []string{
		"/api/artifacts?limit=bad",
		"/api/artifacts?limit=-1",
		"/api/artifacts?limit=101",
		"/api/artifacts?offset=bad",
		"/api/artifacts?offset=-1",
		"/api/artifacts?tags=a,b,c,d,e,f,g,h,i,j,k",
	} {
		c, w = newCtrlContext(http.MethodGet, url, "", nil)
		h.ListArtifacts(c)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s = %d", url, w.Code)
		}
	}
	c, w = newCtrlContext(http.MethodGet, "/api/artifacts?tags=Go&keyword=带图&limit=10", "", nil)
	h.ListArtifacts(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "a3") {
		t.Fatalf("ListArtifacts = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodGet, "/api/artifacts?limit=0", "", nil)
	h.ListArtifacts(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"total":2`) {
		t.Fatalf("limit=0 = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodGet, "/api/artifacts/tags", "", nil)
	h.ListArtifactTags(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Go") {
		t.Fatalf("ListArtifactTags = %d %s", w.Code, w.Body.String())
	}

	// 分享：幂等 token、撤销、公开渲染、分享图。
	c, w = newCtrlContext(http.MethodPost, "/api/artifacts/a3/share", "", gin.Params{{Key: "id", Value: "a3"}})
	h.CreateArtifactShare(c)
	if w.Code != http.StatusOK {
		t.Fatalf("CreateArtifactShare = %d %s", w.Code, w.Body.String())
	}
	var share struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &share); err != nil {
		t.Fatal(err)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/artifacts/a3/share", "", gin.Params{{Key: "id", Value: "a3"}})
	h.CreateArtifactShare(c)
	if !strings.Contains(w.Body.String(), share.Data.Token) {
		t.Fatalf("分享 token 应幂等: %s", w.Body.String())
	}
	c, w = newCtrlContext(http.MethodPost, "/api/artifacts/nope/share", "", gin.Params{{Key: "id", Value: "nope"}})
	h.CreateArtifactShare(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("分享不存在 = %d", w.Code)
	}

	c, w = newCtrlContext(http.MethodGet, "/api/share/artifacts/"+share.Data.Token, "", gin.Params{{Key: "token", Value: share.Data.Token}})
	h.ViewSharedArtifact(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "/api/share/artifacts/"+share.Data.Token+"/images/"+image.ID) {
		t.Fatalf("ViewSharedArtifact = %d %s", w.Code, w.Body.String())
	}
	if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") {
		t.Fatalf("CSP = %q", csp)
	}
	c, w = newCtrlContext(http.MethodGet, "/api/share/artifacts/nope", "", gin.Params{{Key: "token", Value: "nope"}})
	h.ViewSharedArtifact(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("坏分享 token = %d", w.Code)
	}

	c, w = newCtrlContext(http.MethodGet, "/api/share/artifacts/"+share.Data.Token+"/images/"+image.ID, "", gin.Params{{Key: "token", Value: share.Data.Token}, {Key: "id", Value: image.ID}})
	h.ServeShareImage(c)
	if w.Code != http.StatusOK || w.Body.Len() == 0 {
		t.Fatalf("ServeShareImage = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodGet, "/api/share/artifacts/"+share.Data.Token+"/images/nope", "", gin.Params{{Key: "token", Value: share.Data.Token}, {Key: "id", Value: "nope"}})
	h.ServeShareImage(c)
	c.Writer.WriteHeaderNow()
	if w.Code != http.StatusNotFound {
		t.Fatalf("分享图未引用 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodGet, "/api/share/artifacts/nope/images/x", "", gin.Params{{Key: "token", Value: "nope"}, {Key: "id", Value: "x"}})
	h.ServeShareImage(c)
	c.Writer.WriteHeaderNow()
	if w.Code != http.StatusNotFound {
		t.Fatalf("分享图坏 token = %d", w.Code)
	}

	// 30 天过期：过期后公开页与分享图都 404；重新分享生成新 token，旧链接不复活。
	if err := db.Model(&model.Artifact{}).Where("id = ?", "a3").
		Update("share_token_expires_at", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatalf("backdate share expiry: %v", err)
	}
	oldToken := share.Data.Token
	c, w = newCtrlContext(http.MethodGet, "/api/share/artifacts/"+oldToken, "", gin.Params{{Key: "token", Value: oldToken}})
	h.ViewSharedArtifact(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("过期分享页应 404 = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodGet, "/api/share/artifacts/"+oldToken+"/images/"+image.ID, "", gin.Params{{Key: "token", Value: oldToken}, {Key: "id", Value: image.ID}})
	h.ServeShareImage(c)
	c.Writer.WriteHeaderNow()
	if w.Code != http.StatusNotFound {
		t.Fatalf("过期分享图应 404 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/artifacts/a3/share", "", gin.Params{{Key: "id", Value: "a3"}})
	h.CreateArtifactShare(c)
	if w.Code != http.StatusOK {
		t.Fatalf("过期后重新分享 = %d %s", w.Code, w.Body.String())
	}
	var renewed struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &renewed); err != nil {
		t.Fatal(err)
	}
	if renewed.Data.Token == "" || renewed.Data.Token == oldToken {
		t.Fatalf("过期后重新分享应生成新 token，old=%s new=%s", oldToken, renewed.Data.Token)
	}
	c, w = newCtrlContext(http.MethodGet, "/api/share/artifacts/"+oldToken, "", gin.Params{{Key: "token", Value: oldToken}})
	h.ViewSharedArtifact(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("重新分享后旧 token 仍应 404 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodGet, "/api/share/artifacts/"+renewed.Data.Token, "", gin.Params{{Key: "token", Value: renewed.Data.Token}})
	h.ViewSharedArtifact(c)
	if w.Code != http.StatusOK {
		t.Fatalf("新 token 应可访问 = %d %s", w.Code, w.Body.String())
	}

	c, w = newCtrlContext(http.MethodDelete, "/api/artifacts/a3/share", "", gin.Params{{Key: "id", Value: "a3"}})
	h.DeleteArtifactShare(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"revoked":true`) {
		t.Fatalf("撤销分享 = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodDelete, "/api/artifacts/a3/share", "", gin.Params{{Key: "id", Value: "a3"}})
	h.DeleteArtifactShare(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"revoked":false`) {
		t.Fatalf("重复撤销 = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodDelete, "/api/artifacts/nope/share", "", gin.Params{{Key: "id", Value: "nope"}})
	h.DeleteArtifactShare(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("撤销不存在 = %d", w.Code)
	}

	// 单删 + 批删。
	c, w = newCtrlContext(http.MethodDelete, "/api/artifacts/a1", "", gin.Params{{Key: "id", Value: "a1"}})
	h.DeleteArtifact(c)
	if w.Code != http.StatusOK {
		t.Fatalf("DeleteArtifact = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodDelete, "/api/artifacts/a1", "", gin.Params{{Key: "id", Value: "a1"}})
	h.DeleteArtifact(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("重复删除 = %d", w.Code)
	}
	if err := h.repo.Create(ctx, &model.Artifact{ID: "a4", UserID: "u1", ConversationID: "c1", Title: "四", HTML: "<html>4</html>"}); err != nil {
		t.Fatal(err)
	}
	if err := h.repo.Create(ctx, &model.Artifact{ID: "a5", UserID: "u1", ConversationID: "c1", Title: "五", HTML: "<html>5</html>"}); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`not-json`, `{"ids":[]}`} {
		c, w = newCtrlContext(http.MethodPost, "/api/artifacts/batch-delete", body, nil)
		h.BatchDeleteArtifacts(c)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("batch %s = %d", body, w.Code)
		}
	}
	ids := make([]string, maxBatchDelete+1)
	for i := range ids {
		ids[i] = fmt.Sprint(i)
	}
	tooMany, _ := json.Marshal(map[string]any{"ids": ids})
	c, w = newCtrlContext(http.MethodPost, "/api/artifacts/batch-delete", string(tooMany), nil)
	h.BatchDeleteArtifacts(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("批删超限 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/artifacts/batch-delete", `{"ids":["a4","a5","a5","a2"]}`, nil)
	h.BatchDeleteArtifacts(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"deleted":2`) {
		t.Fatalf("批删 = %d %s", w.Code, w.Body.String())
	}

	// 纯函数。
	if got := parseTagQuery(" Go, ,测试,Go "); len(got) != 2 || got[0] != "Go" {
		t.Fatalf("parseTagQuery = %v", got)
	}
	if !etagMatches(`"x", W/"y"`, `"y"`) || etagMatches(`"xx"`, `"x"`) {
		t.Fatal("etagMatches 不对")
	}
	if artifactETag("a") == artifactETag("b") {
		t.Fatal("ETag 应随正文变化")
	}
	c, _ = newCtrlContext(http.MethodGet, "/api/x", "", nil)
	c.Request.Header.Set("X-Forwarded-Host", "example.com")
	if origins := requestOrigins(c); len(origins) != 2 || !strings.Contains(origins[0], "example.com") {
		t.Fatalf("requestOrigins = %v", origins)
	}
	if csp := shareCSP([]string{"http://a"}); !strings.Contains(csp, "http://a") {
		t.Fatalf("shareCSP = %q", csp)
	}
}
