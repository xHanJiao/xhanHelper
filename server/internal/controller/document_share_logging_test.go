package controller

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// ViewSharedDocument 失败路径（过期/不存在/DB 错）日志不能出现假 token。
func TestViewSharedDocumentDoesNotLogToken(t *testing.T) {
	gin.SetMode(gin.TestMode)

	setup := func(t *testing.T) (*DocumentShareHandler, *gorm.DB, *model.DocumentShare) {
		t.Helper()
		db := newCtrlTestDB(t, &model.Document{}, &model.DocumentShare{})
		docRepo := service.NewDocumentRepo(db)
		repo := service.NewDocumentShareRepo(db, docRepo)
		ctx := context.Background()
		if err := docRepo.Create(ctx, &model.Document{ID: "d1", UserID: "u1", Title: "t", Content: "c", Status: model.DocumentStatusActive}); err != nil {
			t.Fatal(err)
		}
		share, err := repo.Create(ctx, "d1", "u1")
		if err != nil {
			t.Fatal(err)
		}
		return NewDocumentShareHandler(repo), db, share
	}

	t.Run("expired", func(t *testing.T) {
		h, db, share := setup(t)
		past := time.Now().Add(-time.Minute)
		if err := db.Model(&model.DocumentShare{}).Where("id = ?", share.ID).Update("expires_at", &past).Error; err != nil {
			t.Fatal(err)
		}
		logs := captureCtrlLog(t)
		c, w := newCtrlContext(http.MethodGet, "/api/share/"+share.Token, "", gin.Params{{Key: "token", Value: share.Token}})
		h.ViewSharedDocument(c)
		if w.Code != http.StatusNotFound {
			t.Fatalf("过期分享应 404, got %d", w.Code)
		}
		if strings.Contains(logs.String(), share.Token) {
			t.Fatalf("过期分享失败日志泄漏 token: %s", logs.String())
		}
	})

	t.Run("not found", func(t *testing.T) {
		h, _, _ := setup(t)
		fake := "faketoken-notfound-SECRET"
		logs := captureCtrlLog(t)
		c, w := newCtrlContext(http.MethodGet, "/api/share/"+fake, "", gin.Params{{Key: "token", Value: fake}})
		h.ViewSharedDocument(c)
		if w.Code != http.StatusNotFound {
			t.Fatalf("不存在 token 应 404, got %d", w.Code)
		}
		if strings.Contains(logs.String(), fake) {
			t.Fatalf("不存在 token 失败日志泄漏 token: %s", logs.String())
		}
	})

	t.Run("db error", func(t *testing.T) {
		h, db, _ := setup(t)
		if err := db.Migrator().DropTable(&model.DocumentShare{}); err != nil {
			t.Fatal(err)
		}
		fake := "faketoken-dberror-SECRET"
		logs := captureCtrlLog(t)
		c, w := newCtrlContext(http.MethodGet, "/api/share/"+fake, "", gin.Params{{Key: "token", Value: fake}})
		h.ViewSharedDocument(c)
		if w.Code != http.StatusNotFound {
			t.Fatalf("DB 故障仍按既有响应 404, got %d", w.Code)
		}
		if !strings.Contains(logs.String(), "[share] view shared failed") {
			t.Fatalf("DB 故障应留 Error 日志: %s", logs.String())
		}
		if strings.Contains(logs.String(), fake) {
			t.Fatalf("DB 故障日志泄漏 token: %s", logs.String())
		}
	})
}
