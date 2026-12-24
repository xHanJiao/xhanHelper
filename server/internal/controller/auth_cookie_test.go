package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"xhan-helper/internal/middleware"
)

func doAuthPostRec(t *testing.T, h gin.HandlerFunc, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Request.RemoteAddr = "192.0.2.1:12345"
	h(c)
	return w
}

func responseCookie(t *testing.T, w *httptest.ResponseRecorder, name string) *http.Cookie {
	t.Helper()
	for _, ck := range w.Result().Cookies() {
		if ck.Name == name {
			return ck
		}
	}
	return nil
}

func TestLoginSetsHttpOnlySessionCookie(t *testing.T) {
	repo, _, closeDB := newAuthTestRepo(t)
	defer closeDB()
	if _, _, err := repo.Create(context.Background(), "alice", "password-123", ""); err != nil {
		t.Fatal(err)
	}
	w := doAuthPostRec(t, loginUser(repo, nil, newAuthFailureLimiter(),
		authCookieConfig{ttlMinutes: 2880, releaseMode: true}), "/api/auth/login",
		`{"username":"alice","password":"password-123","device_id":"dev-1"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("login status=%d body=%s", w.Code, w.Body.String())
	}
	var body struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Data.Token == "" {
		t.Fatalf("login response should keep token for native clients: %s err=%v", w.Body.String(), err)
	}
	ck := responseCookie(t, w, middleware.SessionCookieName)
	if ck == nil {
		t.Fatal("login 应下发 Cookie")
	}
	if ck.Value != body.Data.Token || ck.Path != "/" || !ck.HttpOnly || !ck.Secure ||
		ck.SameSite != http.SameSiteLaxMode || ck.MaxAge != 2880*60 || ck.Domain != "" {
		t.Fatalf("unexpected cookie attrs: %+v", ck)
	}
}

func TestLoginCookieNotSecureOutsideRelease(t *testing.T) {
	repo, _, closeDB := newAuthTestRepo(t)
	defer closeDB()
	if _, _, err := repo.Create(context.Background(), "alice", "password-123", ""); err != nil {
		t.Fatal(err)
	}
	w := doAuthPostRec(t, loginUser(repo, nil, newAuthFailureLimiter(),
		authCookieConfig{ttlMinutes: 60, releaseMode: false}), "/api/auth/login",
		`{"username":"alice","password":"password-123"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("login status=%d", w.Code)
	}
	ck := responseCookie(t, w, middleware.SessionCookieName)
	if ck == nil || ck.Secure {
		t.Fatalf("debug HTTP 不应带 Secure: %+v", ck)
	}
	if ck.MaxAge != 60*60 {
		t.Fatalf("MaxAge=%d, want 3600", ck.MaxAge)
	}
}

func TestRegisterSetsSessionCookie(t *testing.T) {
	repo, _, closeDB := newAuthTestRepo(t)
	defer closeDB()
	enabled := true
	w := doAuthPostRec(t, registerUser(repo, &enabled, nil, nil, newAuthFailureLimiter(),
		authCookieConfig{ttlMinutes: 60}), "/api/auth/register", `{"username":"bob","password":"password-123"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("register status=%d body=%s", w.Code, w.Body.String())
	}
	ck := responseCookie(t, w, middleware.SessionCookieName)
	if ck == nil || ck.Value == "" || !ck.HttpOnly || ck.SameSite != http.SameSiteLaxMode {
		t.Fatalf("register 应下发会话 Cookie: %+v", ck)
	}
}

func TestRefreshRefreshesCookie(t *testing.T) {
	repo, _, closeDB := newAuthTestRepo(t)
	defer closeDB()
	_, token, err := repo.Create(context.Background(), "alice", "password-123", "")
	if err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/auth/refresh", nil)
	c.Set("bearer_token", token)
	c.Set(middleware.AuthViaKey, "cookie")
	refreshToken(repo, nil, authCookieConfig{ttlMinutes: 120, releaseMode: true})(c)
	if w.Code != http.StatusOK {
		t.Fatalf("refresh status=%d body=%s", w.Code, w.Body.String())
	}
	ck := responseCookie(t, w, middleware.SessionCookieName)
	if ck == nil || ck.Value != token || ck.MaxAge != 120*60 || !ck.HttpOnly || !ck.Secure {
		t.Fatalf("refresh 应重新下发并刷新 Max-Age: %+v", ck)
	}
}

func TestRefreshWithBearerSetsCookie(t *testing.T) {
	repo, _, closeDB := newAuthTestRepo(t)
	defer closeDB()
	_, token, err := repo.Create(context.Background(), "alice", "password-123", "")
	if err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/auth/refresh", nil)
	c.Set("bearer_token", token)
	c.Set(middleware.AuthViaKey, "bearer")
	refreshToken(repo, nil, authCookieConfig{ttlMinutes: 90, releaseMode: true})(c)
	if w.Code != http.StatusOK {
		t.Fatalf("refresh status=%d body=%s", w.Code, w.Body.String())
	}
	ck := responseCookie(t, w, middleware.SessionCookieName)
	if ck == nil || ck.Value != token || ck.MaxAge != 90*60 || !ck.HttpOnly || !ck.Secure {
		t.Fatalf("Bearer 续期也应下发 Cookie（旧 localStorage token 迁移依赖）: %+v", ck)
	}
}

func TestRefreshCookieFailureClearsCookie(t *testing.T) {
	repo, _, closeDB := newAuthTestRepo(t)
	defer closeDB()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/auth/refresh", nil)
	c.Set("bearer_token", "invalid-token")
	c.Set(middleware.AuthViaKey, "cookie")
	refreshToken(repo, nil, authCookieConfig{ttlMinutes: 60, releaseMode: true})(c)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("refresh invalid status=%d", w.Code)
	}
	ck := responseCookie(t, w, middleware.SessionCookieName)
	if ck == nil || ck.MaxAge >= 0 || !ck.HttpOnly {
		t.Fatalf("Cookie 认证的 refresh 失败应清 Cookie: %+v", ck)
	}
}

func TestLogoutClearsCookieAndRevokesToken(t *testing.T) {
	repo, _, closeDB := newAuthTestRepo(t)
	defer closeDB()
	_, token, err := repo.Create(context.Background(), "alice", "password-123", "")
	if err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/auth/logout", nil)
	c.Set("bearer_token", token)
	logoutUser(repo, authCookieConfig{ttlMinutes: 60, releaseMode: true})(c)
	if w.Code != http.StatusOK {
		t.Fatalf("logout status=%d", w.Code)
	}
	ck := responseCookie(t, w, middleware.SessionCookieName)
	if ck == nil || ck.MaxAge >= 0 || !ck.HttpOnly || !ck.Secure {
		t.Fatalf("logout 应清 Cookie: %+v", ck)
	}
	if _, err := repo.FindByToken(context.Background(), token); err == nil {
		t.Fatal("logout 应撤销服务端 token")
	}
}

func TestLogoutDBErrorStillClearsCookie(t *testing.T) {
	repo, _, closeDB := newAuthTestRepo(t)
	closeDB()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/auth/logout", nil)
	c.Set("bearer_token", "any-token")
	logoutUser(repo, authCookieConfig{ttlMinutes: 60, releaseMode: true})(c)
	if w.Code != http.StatusOK {
		t.Fatalf("logout status=%d body=%s", w.Code, w.Body.String())
	}
	ck := responseCookie(t, w, middleware.SessionCookieName)
	if ck == nil || ck.MaxAge >= 0 || !ck.HttpOnly || !ck.Secure {
		t.Fatalf("DB 报错时登出仍应清 Cookie: %+v", ck)
	}
}
