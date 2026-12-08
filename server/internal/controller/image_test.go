package controller

import (
	"bytes"
	"image"
	_ "image/jpeg" // 解码 thumb 返回的 jpeg 需要注册解码器
	"image/png"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// 解码 thumb 返回的 jpeg 需要注册 jpeg 解码器。
func setupImageHandler(t *testing.T) (*ImageHandler, *gorm.DB, *service.ImageStore) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "img.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.ImageAsset{}, &model.ImageRef{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	store := service.NewImageStore(filepath.Join(t.TempDir(), "images"), 1<<20, service.NewImageAssetRepo(db), nil)
	return NewImageHandler(store, service.NewImageRefRepo(db)), db, store
}

// 被灵阅页面引用的图删不掉（409）；解绑后同一接口能删。
func TestImageDelete_ReferencedReturns409(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h, db, store := setupImageHandler(t)
	asset, err := store.Upload(t.Context(), "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, tinyPNG(t))
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	refs := service.NewImageRefRepo(db)
	if err := refs.Sync(t.Context(), model.ImageOwnerArtifact, "a1", []string{asset.ID}); err != nil {
		t.Fatalf("sync: %v", err)
	}

	r := gin.New()
	r.DELETE("/api/images/:id", func(c *gin.Context) {
		c.Set("user_id", "u1")
		h.Delete(c)
	})
	del := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/api/images/"+asset.ID, nil))
		return w
	}

	if w := del(); w.Code != http.StatusConflict {
		t.Fatalf("被引用的图应 409，实际 %d（%s）", w.Code, w.Body.String())
	}
	if _, err := store.Repo().GetByID(t.Context(), asset.ID); err != nil {
		t.Fatalf("409 后图不应被删: %v", err)
	}

	if err := refs.Unpin(t.Context(), model.ImageOwnerArtifact, []string{"a1"}); err != nil {
		t.Fatalf("unpin: %v", err)
	}
	if w := del(); w.Code != http.StatusOK {
		t.Fatalf("解绑后应能删，实际 %d（%s）", w.Code, w.Body.String())
	}
	if _, err := store.Repo().GetByID(t.Context(), asset.ID); err == nil {
		t.Fatal("删除后记录应不存在")
	}
}

// 图片库缩略图：thumb=1 给 320，fit=1 仍是 1600；两者同时带时 thumb 优先；越权 404。
func TestImageServeThumb(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h, _, store := setupImageHandler(t)

	img := image.NewRGBA(image.Rect(0, 0, 2000, 100))
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i] = 255
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	asset, err := store.Upload(t.Context(), "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, buf.Bytes())
	if err != nil {
		t.Fatalf("upload: %v", err)
	}

	r := gin.New()
	r.GET("/api/images/:id/file", func(c *gin.Context) {
		c.Set("user_id", "u1")
		h.ServePrivate(c)
	})
	r.GET("/api/images/other/:id/file", func(c *gin.Context) {
		c.Set("user_id", "u2")
		h.ServePrivate(c)
	})
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}

	w := get("/api/images/" + asset.ID + "/file?thumb=1")
	if w.Code != http.StatusOK {
		t.Fatalf("thumb 应 200，实际 %d（%s）", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "image/jpeg" {
		t.Fatalf("thumb 应返回 jpeg，实际 %s", ct)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(w.Body.Bytes()))
	if err != nil || cfg.Width != service.ThumbMaxEdge || cfg.Height != 16 {
		t.Fatalf("thumb 应 320×16，实际 %+v err=%v", cfg, err)
	}

	// 客户端实际发 fit=1&thumb=1：thumb 优先
	w = get("/api/images/" + asset.ID + "/file?fit=1&thumb=1")
	cfg, _, err = image.DecodeConfig(bytes.NewReader(w.Body.Bytes()))
	if w.Code != http.StatusOK || err != nil || cfg.Width != service.ThumbMaxEdge {
		t.Fatalf("fit+thumb 应走 thumb：code=%d cfg=%+v err=%v", w.Code, cfg, err)
	}

	// fit 的旧契约不变
	w = get("/api/images/" + asset.ID + "/file?fit=1")
	cfg, _, err = image.DecodeConfig(bytes.NewReader(w.Body.Bytes()))
	if w.Code != http.StatusOK || err != nil || cfg.Width != service.InlineMaxEdge {
		t.Fatalf("fit 应仍是 1600：code=%d cfg=%+v err=%v", w.Code, cfg, err)
	}

	// 别人的图 404
	if w := get("/api/images/other/" + asset.ID + "/file?thumb=1"); w.Code != http.StatusNotFound {
		t.Fatalf("越权 thumb 应 404，实际 %d", w.Code)
	}
}
