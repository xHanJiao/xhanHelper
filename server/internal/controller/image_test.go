package controller

import (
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
