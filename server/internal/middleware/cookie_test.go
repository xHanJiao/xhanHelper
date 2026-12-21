package middleware

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"xhan-helper/internal/service"
)

func createAuthTestUser(t *testing.T, username string) (*service.UserRepo, string, string) {
	t.Helper()
	repo, _ := newAuthTestRepo(t)
	user, token, err := repo.Create(context.Background(), username, "password-123", "")
	if err != nil {
		t.Fatal(err)
	}
	return repo, user.ID, token
}

func runAuthRequest(t *testing.T, repo *service.UserRepo, local LocalAuth, release bool,
	method, path string, setup func(*http.Request)) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	seen := map[string]any{}
	r := gin.New()
	r.Any("/p", Auth(repo, local, release), func(c *gin.Context) {
		seen["user_id"] = c.GetString("user_id")
		seen["auth_via"] = c.GetString(AuthViaKey)
		seen["bearer_token"] = c.GetString("bearer_token")
		seen["local_auth"] = c.GetBool("local_auth")
		c.Status(http.StatusOK)
	})
	req := httptest.NewRequest(method, path, nil)
	if setup != nil {
		setup(req)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w, seen
}

func sessionCookie(token string) *http.Cookie {
	return &http.Cookie{Name: SessionCookieName, Value: token}
}

func TestAuth_CookieAccepted(t *testing.T) {
	repo, userID, token := createAuthTestUser(t, "cookie-user")
	w, seen := runAuthRequest(t, repo, LocalAuth{}, false, http.MethodGet, "/p", func(r *http.Request) {
		r.AddCookie(sessionCookie(token))
	})
	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d body=%s", w.Code, w.Body.String())
	}
	if seen["user_id"] != userID || seen["auth_via"] != "cookie" || seen["bearer_token"] != token {
		t.Fatalf("unexpected ctx: %+v", seen)
	}
}

func TestAuth_BearerPrecedenceOverCookie(t *testing.T) {
	repo, bearerUserID, bearerToken := createAuthTestUser(t, "bearer-user")
	// 同一 repo 再建第二个用户，Cookie 指向第二个。
	_, cookieToken, err := repo.Create(context.Background(), "cookie-user", "password-123", "")
	if err != nil {
		t.Fatal(err)
	}
	w, seen := runAuthRequest(t, repo, LocalAuth{}, false, http.MethodGet, "/p", func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+bearerToken)
		r.AddCookie(sessionCookie(cookieToken))
	})
	if w.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", w.Code)
	}
	if seen["user_id"] != bearerUserID || seen["auth_via"] != "bearer" {
		t.Fatalf("Bearer 应优先于 Cookie，got %+v", seen)
	}
}

func TestAuth_CookieFailureClearsCookie(t *testing.T) {
	repo, _, _ := createAuthTestUser(t, "clear-cookie-user")
	w, _ := runAuthRequest(t, repo, LocalAuth{}, true, http.MethodGet, "/p", func(r *http.Request) {
		r.AddCookie(sessionCookie("not-a-valid-token"))
	})
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d", w.Code)
	}
	ck := findSetCookie(t, w, SessionCookieName)
	if ck == nil {
		t.Fatal("Cookie 认证失败应清 Cookie")
	}
	if ck.Value != "" || ck.MaxAge >= 0 {
		t.Fatalf("cleared cookie should be empty + negative maxAge: %+v", ck)
	}
	if !ck.HttpOnly || !ck.Secure || ck.SameSite != http.SameSiteLaxMode || ck.Path != "/" {
		t.Fatalf("cleared cookie attrs: %+v", ck)
	}
}

func TestAuth_BearerFailureDoesNotClearCookie(t *testing.T) {
	repo, _, cookieToken := createAuthTestUser(t, "bearer-fail-user")
	w, _ := runAuthRequest(t, repo, LocalAuth{}, false, http.MethodGet, "/p", func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer not-a-valid-token")
		r.AddCookie(sessionCookie(cookieToken))
	})
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d", w.Code)
	}
	if strings.Contains(w.Header().Get("Set-Cookie"), SessionCookieName) {
		t.Fatalf("Bearer 失败不应清同浏览器 Cookie: %q", w.Header().Get("Set-Cookie"))
	}
}

func TestAuth_CookieWriteCrossOriginRejected(t *testing.T) {
	repo, _, token := createAuthTestUser(t, "csrf-user")
	cases := []struct {
		name   string
		origin string
		host   string
		bearer bool
		want   int
	}{
		{"cross-origin rejected", "https://evil.example", "helper.xhan.cn", false, http.StatusForbidden},
		{"same-origin allowed", "https://helper.xhan.cn", "helper.xhan.cn", false, http.StatusOK},
		{"referer same-origin allowed", "https://helper.xhan.cn/chat", "helper.xhan.cn", false, http.StatusOK},
		{"no origin allowed (curl)", "", "helper.xhan.cn", false, http.StatusOK},
		{"bearer ignores origin", "https://evil.example", "helper.xhan.cn", true, http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w, _ := runAuthRequest(t, repo, LocalAuth{}, false, http.MethodPost, "/p", func(r *http.Request) {
				r.Host = tc.host
				if tc.bearer {
					r.Header.Set("Authorization", "Bearer "+token)
				} else {
					r.AddCookie(sessionCookie(token))
				}
				if tc.origin != "" {
					if strings.HasSuffix(tc.origin, "/chat") {
						r.Header.Set("Referer", tc.origin)
					} else {
						r.Header.Set("Origin", tc.origin)
					}
				}
			})
			if w.Code != tc.want {
				t.Fatalf("want %d, got %d body=%s", tc.want, w.Code, w.Body.String())
			}
		})
	}
}

// Cookie 认证的跨源 Origin 校验覆盖所有方法（含 GET）：同站子域内容页（content.xhanx.cn）带 Cookie
// 请求 helper 必须 403；无 Origin（curl/旧端）与同源请求不受影响。
func TestAuth_CookieCrossOriginRejectedForAllMethods(t *testing.T) {
	repo, _, token := createAuthTestUser(t, "get-user")
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		w, _ := runAuthRequest(t, repo, LocalAuth{}, false, method, "/p", func(r *http.Request) {
			r.Header.Set("Origin", "https://content.xhanx.cn")
			r.AddCookie(sessionCookie(token))
		})
		if w.Code != http.StatusForbidden {
			t.Fatalf("%s with cookie from cross-origin should be 403, got %d", method, w.Code)
		}
		w, _ = runAuthRequest(t, repo, LocalAuth{}, false, method, "/p", func(r *http.Request) {
			r.Header.Set("Origin", "https://helper.xhanx.cn")
			r.Host = "helper.xhanx.cn"
			r.AddCookie(sessionCookie(token))
		})
		if w.Code != http.StatusOK {
			t.Fatalf("%s same-origin with cookie should pass, got %d", method, w.Code)
		}
		w, _ = runAuthRequest(t, repo, LocalAuth{}, false, method, "/p", func(r *http.Request) {
			r.AddCookie(sessionCookie(token))
		})
		if w.Code != http.StatusOK {
			t.Fatalf("%s no Origin with cookie should pass, got %d", method, w.Code)
		}
	}
}

func TestCookieSecure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	makeCtx := func(withTLS bool, proto string) *gin.Context {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		if withTLS {
			req.TLS = &tls.ConnectionState{}
		}
		if proto != "" {
			req.Header.Set("X-Forwarded-Proto", proto)
		}
		c.Request = req
		return c
	}
	if !CookieSecure(makeCtx(false, ""), true) {
		t.Error("release mode 应强制 Secure")
	}
	if CookieSecure(makeCtx(false, ""), false) {
		t.Error("debug 非 TLS 不应 Secure")
	}
	if !CookieSecure(makeCtx(true, ""), false) {
		t.Error("TLS 请求应 Secure")
	}
	if !CookieSecure(makeCtx(false, "https"), false) {
		t.Error("X-Forwarded-Proto=https 应 Secure")
	}
}

func findSetCookie(t *testing.T, w *httptest.ResponseRecorder, name string) *http.Cookie {
	t.Helper()
	for _, ck := range w.Result().Cookies() {
		if ck.Name == name {
			return ck
		}
	}
	return nil
}
