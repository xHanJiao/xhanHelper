package controller

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/config"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// newArtifactHandlerForTest — 灵阅 handler 的测试装配（图片表 + refs 表 + 临时图床目录）。
func newArtifactHandlerForTest(t *testing.T, db *gorm.DB) *ArtifactHandler {
	t.Helper()
	if err := db.AutoMigrate(&model.ImageAsset{}, &model.ImageRef{}); err != nil {
		t.Fatalf("migrate images: %v", err)
	}
	images := service.NewImageStore(filepath.Join(t.TempDir(), "images"), 1<<20, service.NewImageAssetRepo(db), nil)
	cfg := &config.Config{}
	cfg.Server.ContentOrigin = "https://content.test"
	cfg.Server.WebOrigin = "https://web.test"
	return NewArtifactHandler(cfg, service.NewArtifactRepo(db), images, service.NewImageRefRepo(db))
}

// tinyPNG — 真能解码的最小 PNG（导出 inline 会走 imgshrink，假图会被拒）。
func tinyPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(1, 1, color.RGBA{R: 200, G: 100, B: 50, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

// 裸 HTML 出口的缓存契约：ETag 跟着正文变；304 不带正文；别人的页面 404。
func TestServeArtifactHTML_ETag(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "t.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Artifact{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	h := newArtifactHandlerForTest(t, db)
	if err := db.Create(&model.Artifact{
		ID: "a1", UserID: "u1", ConversationID: "c1", Title: "一", Summary: "s", HTML: "<html>一</html>",
	}).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}

	get := func(userID, inm string) *httptest.ResponseRecorder {
		r := gin.New()
		r.GET("/api/artifacts/:id/html", func(c *gin.Context) {
			c.Set("user_id", userID)
			h.ServeArtifactHTML(c)
		})
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/artifacts/a1/html", nil)
		if inm != "" {
			req.Header.Set("If-None-Match", inm)
		}
		r.ServeHTTP(w, req)
		return w
	}

	w := get("u1", "")
	if w.Code != http.StatusOK {
		t.Fatalf("首次应 200，实际 %d", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("应直接吐 HTML，实际 Content-Type=%q", ct)
	}
	if body := w.Body.String(); body != "<html>一</html>" {
		t.Fatalf("正文被包了（应裸 HTML），实际 %q", body)
	}
	if csp := w.Header().Get("Content-Security-Policy"); csp != artifactCSP {
		t.Fatalf("CSP 不对：%q", csp)
	}
	if cl := w.Header().Get("Content-Length"); cl != strconv.Itoa(len("<html>一</html>")) {
		t.Fatalf("Content-Length 不对：%q", cl)
	}
	etag := w.Header().Get("ETag")
	if etag == "" {
		t.Fatal("缺少 ETag")
	}

	w = get("u1", etag)
	if w.Code != http.StatusNotModified || w.Body.Len() != 0 {
		t.Fatalf("命中 ETag 应 304 空响应，实际 %d / %d 字节", w.Code, w.Body.Len())
	}

	// 改版是原地覆盖（id 不变），ETag 必须跟着正文变，否则客户端永远拿旧缓存。
	if err := db.Model(&model.Artifact{ID: "a1"}).Update("html", "<html>二</html>").Error; err != nil {
		t.Fatalf("改版: %v", err)
	}
	if w := get("u1", ""); w.Header().Get("ETag") == etag {
		t.Fatal("正文变了 ETag 没变")
	}

	if w := get("u2", ""); w.Code != http.StatusNotFound {
		t.Fatalf("别人的页面应 404，实际 %d", w.Code)
	}
}

// If-None-Match 必须逐项比较：子串匹配会把 "xx" 误判成命中 "x"，客户端就一直停在旧页。
func TestETagMatches(t *testing.T) {
	const etag = `"x"`
	cases := []struct {
		header string
		want   bool
	}{
		{"", false},
		{`"x"`, true},
		{`"y", "x"`, true},
		{`W/"x"`, true},
		{` "x" `, true},
		{`"xx"`, false},
		{"*", true},
	}
	for _, c := range cases {
		if got := etagMatches(c.header, etag); got != c.want {
			t.Fatalf("etagMatches(%q) = %v，应为 %v", c.header, got, c.want)
		}
	}
}

// 批量删除的接口契约：空/超限 400，去重，只删自己的（越权 id 静默跳过）。
func TestBatchDeleteArtifacts_Handler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "t.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Artifact{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	repo := service.NewArtifactRepo(db)
	h := newArtifactHandlerForTest(t, db)
	ctx := t.Context()

	seed := []model.Artifact{
		{ID: "a1", UserID: "u1", ConversationID: "c1", Title: "一", Summary: "s", HTML: "<html>1</html>"},
		{ID: "a2", UserID: "u1", ConversationID: "c1", Title: "二", Summary: "s", HTML: "<html>2</html>"},
		{ID: "a3", UserID: "u2", ConversationID: "c2", Title: "别人的", Summary: "s", HTML: "<html>3</html>"},
	}
	for i := range seed {
		if err := db.Create(&seed[i]).Error; err != nil {
			t.Fatalf("seed %s: %v", seed[i].ID, err)
		}
	}
	// a1 引用一张图：删除后引用要解绑
	img, err := h.images.Upload(t.Context(), "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, tinyPNG(t))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if err := db.Model(&model.Artifact{ID: "a1"}).Update("html", `<html><body><img src="image:`+img.ID+`"></body></html>`).Error; err != nil {
		t.Fatalf("update a1: %v", err)
	}
	if err := h.refs.Sync(t.Context(), model.ImageOwnerArtifact, "a1", []string{img.ID}); err != nil {
		t.Fatalf("sync refs: %v", err)
	}

	do := func(userID, body string) *httptest.ResponseRecorder {
		r := gin.New()
		r.POST("/api/artifacts/batch-delete", func(c *gin.Context) {
			c.Set("user_id", userID)
			h.BatchDeleteArtifacts(c)
		})
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/artifacts/batch-delete", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		return w
	}

	for _, body := range []string{`{}`, `{"ids":[]}`, `{"ids":["",""]}`} {
		if w := do("u1", body); w.Code != http.StatusBadRequest {
			t.Fatalf("body=%s 应 400，实际 %d（%s）", body, w.Code, w.Body.String())
		}
	}
	tooMany := make([]string, 0, maxBatchDelete+1)
	for i := 0; i <= maxBatchDelete; i++ {
		tooMany = append(tooMany, fmt.Sprintf(`"x%d"`, i))
	}
	if w := do("u1", `{"ids":[`+strings.Join(tooMany, ",")+`]}`); w.Code != http.StatusBadRequest {
		t.Fatalf("超过 %d 条应 400，实际 %d", maxBatchDelete, w.Code)
	}

	// 混入别人的 + 重复：只删自己的 2 条
	w := do("u1", `{"ids":["a1","a2","a3","a1"]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("normal: %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"deleted":2`) {
		t.Fatalf("应删 2 条，响应 %s", w.Body.String())
	}
	if _, err := repo.GetByID(ctx, "u1", "a1"); err == nil {
		t.Fatal("a1 应已软删")
	}
	if _, err := repo.GetByID(ctx, "u2", "a3"); err != nil {
		t.Fatalf("别人的页面不该被删: %v", err)
	}
	if has, err := h.refs.HasRef(ctx, img.ID); err != nil || has {
		t.Fatalf("删除页面应解绑图片引用: has=%v err=%v", has, err)
	}
}

// 灵阅列表的标签筛选 / 关键词 / limit=0 与 /artifacts/tags 词云契约。
func TestListArtifacts_TagsFilterAndGraph(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "tags.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Artifact{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	h := newArtifactHandlerForTest(t, db)
	seed := []model.Artifact{
		{ID: "a1", UserID: "u1", ConversationID: "c1", Title: "东京手账", Summary: "地铁", Tags: "手账,旅行", HTML: "<html>1</html>"},
		{ID: "a2", UserID: "u1", ConversationID: "c1", Title: "月度理财", Summary: "账单", Tags: "手账,理财", HTML: "<html>2</html>"},
		{ID: "a3", UserID: "u2", ConversationID: "c2", Title: "别人的", Summary: "s", Tags: "手账", HTML: "<html>3</html>"},
	}
	for i := range seed {
		if err := db.Create(&seed[i]).Error; err != nil {
			t.Fatalf("seed %s: %v", seed[i].ID, err)
		}
	}

	r := gin.New()
	r.GET("/api/artifacts", func(c *gin.Context) {
		c.Set("user_id", "u1")
		h.ListArtifacts(c)
	})
	r.GET("/api/artifacts/tags", func(c *gin.Context) {
		c.Set("user_id", "u1")
		h.ListArtifactTags(c)
	})

	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}

	// 参数非法必须 400：limit 解析失败曾被当成 0（只出 total），调用方会误读成「一页都没有」
	for _, path := range []string{
		"/api/artifacts?limit=abc",
		"/api/artifacts?limit=-1",
		"/api/artifacts?limit=200",
		"/api/artifacts?offset=x",
		"/api/artifacts?tags=a,b,c,d,e,f,g,h,i,j,k",
	} {
		if w := get(path); w.Code != http.StatusBadRequest {
			t.Fatalf("%s 应 400，实际 %d: %s", path, w.Code, w.Body.String())
		}
	}

	// 多标签交集：手账 ∩ 旅行 → 只有 a1
	w := get("/api/artifacts?tags=" + url.QueryEscape("手账, 旅行"))
	if w.Code != http.StatusOK {
		t.Fatalf("tags 查询应 200，实际 %d: %s", w.Code, w.Body.String())
	}
	var listResp struct {
		Data struct {
			Items []struct {
				ID   string `json:"id"`
				Tags string `json:"tags"`
			} `json:"items"`
			Total int `json:"total"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if listResp.Data.Total != 1 || len(listResp.Data.Items) != 1 || listResp.Data.Items[0].ID != "a1" {
		t.Fatalf("应只命中 a1，实际 %+v", listResp.Data)
	}
	if listResp.Data.Items[0].Tags != "手账,旅行" {
		t.Fatalf("列表应带标签，实际 %q", listResp.Data.Items[0].Tags)
	}

	// 关键词命中标题
	w = get("/api/artifacts?keyword=理财")
	if err := json.Unmarshal(w.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode keyword: %v", err)
	}
	if listResp.Data.Total != 1 {
		t.Fatalf("keyword 应命中 1 条，实际 %+v", listResp.Data)
	}

	// limit=0：只出 total（词云「查看 N 篇」）
	w = get("/api/artifacts?tags=手账&limit=0")
	if err := json.Unmarshal(w.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode limit=0: %v", err)
	}
	if listResp.Data.Total != 2 || len(listResp.Data.Items) != 0 {
		t.Fatalf("limit=0 应只出 total=2，实际 %+v", listResp.Data)
	}

	// 词云：频次 + 共现边
	w = get("/api/artifacts/tags")
	if w.Code != http.StatusOK {
		t.Fatalf("tags 词云应 200，实际 %d: %s", w.Code, w.Body.String())
	}
	var tagResp struct {
		Data struct {
			Tags []struct {
				Name  string `json:"name"`
				Count int    `json:"count"`
			} `json:"tags"`
			Edges []struct {
				A string `json:"a"`
				B string `json:"b"`
			} `json:"edges"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &tagResp); err != nil {
		t.Fatalf("decode tags: %v", err)
	}
	if len(tagResp.Data.Tags) != 3 || tagResp.Data.Tags[0].Name != "手账" || tagResp.Data.Tags[0].Count != 2 {
		t.Fatalf("标签频次不对（应手账=2 在前），实际 %+v", tagResp.Data.Tags)
	}
	if len(tagResp.Data.Edges) != 2 {
		t.Fatalf("应有 2 条共现边，实际 %+v", tagResp.Data.Edges)
	}
}

// ?inline=1：下载/PDF 出口把 image:<id> 现算成 data:，正文自包含。
func TestServeArtifactHTML_Inline(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "t.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Artifact{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	h := newArtifactHandlerForTest(t, db)
	asset, err := h.images.Upload(t.Context(), "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, tinyPNG(t))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	page := `<html><body><img src="image:` + asset.ID + `"></body></html>`
	if err := db.Create(&model.Artifact{
		ID: "a1", UserID: "u1", ConversationID: "c1", Title: "一", Summary: "s", HTML: page,
	}).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}

	r := gin.New()
	r.GET("/api/artifacts/:id/html", func(c *gin.Context) {
		c.Set("user_id", "u1")
		h.ServeArtifactHTML(c)
	})
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}

	w := get("/api/artifacts/a1/html")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "image:"+asset.ID) {
		t.Fatalf("非 inline 应保留引用: %d %s", w.Code, w.Body.String())
	}
	w = get("/api/artifacts/a1/html?inline=1")
	if w.Code != http.StatusOK {
		t.Fatalf("inline: %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "data:image/") || strings.Contains(w.Body.String(), "image:"+asset.ID) {
		t.Fatalf("inline 应换成 data: URI: %s", w.Body.String())
	}

	// 源图丢了：inline 必须失败（下载/PDF 不能静默少图）
	if err := os.Remove(h.images.FilePath(asset)); err != nil {
		t.Fatalf("remove file: %v", err)
	}
	if err := os.RemoveAll(filepath.Join(h.images.Dir(), "inline")); err != nil {
		t.Fatalf("remove inline cache: %v", err)
	}
	if w := get("/api/artifacts/a1/html?inline=1"); w.Code != http.StatusInternalServerError {
		t.Fatalf("图丢了 inline 应 500，实际 %d", w.Code)
	}
}

// 分享 wrapper：iframe 指向内容域 /s?t=token（sandbox allow-scripts、无脚本）；内容端点内联本页图片（v0 静态）。
func TestViewSharedArtifact_WrapperAndContent(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "t.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Artifact{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	h := newArtifactHandlerForTest(t, db)
	asset, err := h.images.Upload(t.Context(), "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, tinyPNG(t))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	page := `<html><head><meta http-equiv="Content-Security-Policy" content="default-src 'none'; img-src data: blob: image:"></head><body><img src="image:` + asset.ID + `"></body></html>`
	shareExpires := time.Now().Add(time.Hour)
	if err := db.Create(&model.Artifact{
		ID: "a1", UserID: "u1", ConversationID: "c1", Title: `标题<script>alert(1)</script>`, Summary: "s",
		HTML: page, ShareToken: "tok", ShareTokenExpiresAt: &shareExpires,
	}).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := h.refs.Sync(t.Context(), model.ImageOwnerArtifact, "a1", []string{asset.ID}); err != nil {
		t.Fatalf("sync: %v", err)
	}

	r := gin.New()
	r.GET("/api/share/artifacts/:token", h.ViewSharedArtifact)
	r.GET("/s", h.ServeSharedContent)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/share/artifacts/tok", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("share wrapper: %d %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, `sandbox="allow-scripts"`) || !strings.Contains(body, `referrerpolicy="no-referrer"`) {
		t.Fatalf("wrapper iframe 参数不对: %s", body)
	}
	if !strings.Contains(body, `https://content.test/s?t=tok`) {
		t.Fatalf("iframe 应指向内容域 /s?t=: %s", body)
	}
	if strings.Contains(body, "<script>alert(1)") || !strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Fatalf("标题必须转义: %s", body)
	}
	if csp := w.Header().Get("Content-Security-Policy"); csp != "default-src 'none'; style-src 'unsafe-inline'; frame-src https://content.test; base-uri 'none'; form-action 'none'" {
		t.Fatalf("wrapper CSP 不对: %q", csp)
	}
	if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("wrapper 安全头不对: %v", w.Header())
	}

	// 内容端点：v0 + kill switch off → 静态不透明源，图片内联 data:。
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/s?t=tok", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "data:image/") || strings.Contains(w.Body.String(), "image:"+asset.ID) {
		t.Fatalf("分享内容端点应内联图片: %d %.200s", w.Code, w.Body.String())
	}
	csp := w.Header().Get("Content-Security-Policy")
	if !strings.HasPrefix(csp, "sandbox; frame-ancestors https://web.test; ") || !strings.Contains(csp, "script-src 'none'") {
		t.Fatalf("v0 内容 CSP 不对: %q", csp)
	}
	if w.Header().Get("Set-Cookie") != "" || w.Header().Get("X-Frame-Options") != "" {
		t.Fatalf("内容端点不应设 Cookie/X-Frame-Options")
	}

	// 老页面（已是 data:）保持原样
	if err := db.Model(&model.Artifact{ID: "a1"}).Update("html", `<html><body><img src="data:image/png;base64,AA"></body></html>`).Error; err != nil {
		t.Fatalf("update: %v", err)
	}
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/s?t=tok", nil))
	if !strings.Contains(w.Body.String(), "data:image/png;base64,AA") {
		t.Fatalf("老页面应保留 data 图: %s", w.Body.String())
	}

	// 无效/过期分享 token 的内容端点 404
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/s?t=nope", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("坏 token 应 404，实际 %d", w.Code)
	}
}

// 分享图：token 只能取本页引用过的图（否则会变成该用户全部私有图的读取器）。
func TestServeShareImage_OnlyOwnRefs(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "t.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Artifact{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	h := newArtifactHandlerForTest(t, db)
	owned, err := h.images.Upload(t.Context(), "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, tinyPNG(t))
	if err != nil {
		t.Fatalf("upload owned: %v", err)
	}
	other, err := h.images.Upload(t.Context(), "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, append(tinyPNG(t), 0))
	if err != nil {
		t.Fatalf("upload other: %v", err)
	}
	shareExpires := time.Now().Add(time.Hour)
	if err := db.Create(&model.Artifact{
		ID: "a1", UserID: "u1", ConversationID: "c1", Title: "一", Summary: "s",
		HTML: `<html><body><img src="image:` + owned.ID + `"></body></html>`, ShareToken: "tok",
		ShareTokenExpiresAt: &shareExpires,
	}).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := h.refs.Sync(t.Context(), model.ImageOwnerArtifact, "a1", []string{owned.ID}); err != nil {
		t.Fatalf("sync: %v", err)
	}

	r := gin.New()
	r.GET("/api/share/artifacts/:token/images/:id", h.ServeShareImage)
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}

	w := get("/api/share/artifacts/tok/images/" + owned.ID)
	if w.Code != http.StatusOK || w.Body.Len() == 0 {
		t.Fatalf("本页引用的图应 200，实际 %d/%d", w.Code, w.Body.Len())
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "image/") {
		t.Fatalf("Content-Type 不对: %q", ct)
	}
	if w := get("/api/share/artifacts/tok/images/" + other.ID); w.Code != http.StatusNotFound {
		t.Fatalf("未引用的图应 404，实际 %d", w.Code)
	}
	if w := get("/api/share/artifacts/nope/images/" + owned.ID); w.Code != http.StatusNotFound {
		t.Fatalf("错 token 应 404，实际 %d", w.Code)
	}
}

// 单条删除也要解绑图片引用（批量删除已有覆盖）。
func TestDeleteArtifact_UnpinsImages(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "t.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Artifact{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	h := newArtifactHandlerForTest(t, db)
	img, err := h.images.Upload(t.Context(), "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, tinyPNG(t))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if err := db.Create(&model.Artifact{
		ID: "a1", UserID: "u1", ConversationID: "c1", Title: "一", Summary: "s",
		HTML: `<html><body><img src="image:` + img.ID + `"></body></html>`,
	}).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := h.refs.Sync(t.Context(), model.ImageOwnerArtifact, "a1", []string{img.ID}); err != nil {
		t.Fatalf("sync: %v", err)
	}

	r := gin.New()
	r.DELETE("/api/artifacts/:id", func(c *gin.Context) {
		c.Set("user_id", "u1")
		h.DeleteArtifact(c)
	})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/api/artifacts/a1", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", w.Code, w.Body.String())
	}
	if has, err := h.refs.HasRef(t.Context(), img.ID); err != nil || has {
		t.Fatalf("单条删除应解绑图片引用: has=%v err=%v", has, err)
	}
}
