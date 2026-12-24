package controller

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func newAuthTestRepo(t *testing.T) (*service.UserRepo, *gorm.DB, func()) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "auth.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.User{}, &model.UserToken{}, &model.WorkerRole{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sql.DB: %v", err)
	}
	return service.NewUserRepo(db, 5, 4), db, func() { sqlDB.Close() }
}

func doAuthPost(t *testing.T, h gin.HandlerFunc, path, body string, params gin.Params) int {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Request.RemoteAddr = "192.0.2.1:12345"
	c.Params = params
	h(c)
	return w.Code
}

func TestLoginDBErrorIs500(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo, _, closeDB := newAuthTestRepo(t)
	closeDB()

	code := doAuthPost(t, loginUser(repo, nil, newAuthFailureLimiter(), authCookieConfig{}), "/api/auth/login",
		`{"username":"alice","password":"password-123"}`, nil)
	if code != http.StatusInternalServerError {
		t.Fatalf("DB 故障应 500, got %d", code)
	}
}

func TestRegisterDBErrorIs500(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo, _, closeDB := newAuthTestRepo(t)
	closeDB()
	enabled := true

	code := doAuthPost(t, registerUser(repo, &enabled, nil, nil, newAuthFailureLimiter(), authCookieConfig{}), "/api/auth/register",
		`{"username":"alice","password":"password-123"}`, nil)
	if code != http.StatusInternalServerError {
		t.Fatalf("DB 故障应 500, got %d", code)
	}
}

func TestRegisterDuplicateIs409(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo, _, closeDB := newAuthTestRepo(t)
	defer closeDB()
	if _, _, err := repo.Create(t.Context(), "alice", "password-123", ""); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	enabled := true

	code := doAuthPost(t, registerUser(repo, &enabled, nil, nil, newAuthFailureLimiter(), authCookieConfig{}), "/api/auth/register",
		`{"username":"alice","password":"password-456"}`, nil)
	if code != http.StatusConflict {
		t.Fatalf("重名应 409, got %d", code)
	}
}

func TestResetPasswordUnknownUserIs404(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo, _, closeDB := newAuthTestRepo(t)
	defer closeDB()

	code := doAuthPost(t, resetUserPassword(repo), "/api/admin/users/missing/reset-password",
		``, gin.Params{{Key: "id", Value: "missing"}})
	if code != http.StatusNotFound {
		t.Fatalf("用户不存在应 404, got %d", code)
	}
}

func TestResetPasswordDBErrorIs500(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo, _, closeDB := newAuthTestRepo(t)
	closeDB()

	code := doAuthPost(t, resetUserPassword(repo), "/api/admin/users/alice/reset-password",
		``, gin.Params{{Key: "id", Value: "alice"}})
	if code != http.StatusInternalServerError {
		t.Fatalf("DB 故障应 500, got %d", code)
	}
}

func doRefresh(t *testing.T, repo *service.UserRepo, token string) int {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/auth/refresh", nil)
	c.Set("bearer_token", token)
	refreshToken(repo, nil, authCookieConfig{})(c)
	return w.Code
}

// 心跳续期：token 无效 → 401（客户端该登出）；DB 故障 → 500（不能连带踢所有人下线）。
func TestRefreshTokenErrors(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo, _, closeDB := newAuthTestRepo(t)
	if code := doRefresh(t, repo, "no-such-token"); code != http.StatusUnauthorized {
		t.Fatalf("无效 token 应 401, got %d", code)
	}
	closeDB()
	if code := doRefresh(t, repo, "any-token"); code != http.StatusInternalServerError {
		t.Fatalf("DB 故障应 500, got %d", code)
	}
}

// 心跳续期响应补 is_admin（客户端据此决定是否显示调试图标）；本地单用户视为管理员。
func TestRefreshTokenReturnsIsAdmin(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo, db, closeDB := newAuthTestRepo(t)
	defer closeDB()
	_, token, err := repo.Create(t.Context(), "alice", "password-123", "")
	if err != nil {
		t.Fatal(err)
	}
	var userID string
	if err := db.Raw("SELECT user_id FROM user_tokens LIMIT 1").Scan(&userID).Error; err != nil || userID == "" {
		t.Fatalf("load user_id: %v (%q)", err, userID)
	}

	call := func(adminUsers []string, local bool) string {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/auth/refresh", nil)
		c.Set("bearer_token", token)
		if local {
			c.Set("local_auth", true)
		} else {
			c.Set("user_id", userID)
		}
		refreshToken(repo, adminUsers, authCookieConfig{})(c)
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		return w.Body.String()
	}

	if body := call(nil, false); !strings.Contains(body, `"is_admin":false`) {
		t.Errorf("普通用户应 is_admin=false: %s", body)
	}
	if body := call([]string{userID}, false); !strings.Contains(body, `"is_admin":true`) {
		t.Errorf("管理员应 is_admin=true: %s", body)
	}
	if body := call(nil, true); !strings.Contains(body, `"is_admin":true`) {
		t.Errorf("本地单用户应 is_admin=true: %s", body)
	}
}
