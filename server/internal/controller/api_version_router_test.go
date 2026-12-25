package controller

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"xhan-helper/internal/logging/logtest"
	"xhan-helper/internal/middleware"
)

func TestAPIVersionGateRunsBeforeAuth(t *testing.T) {
	r := NewRouter(routeTestConfig())

	req := httptest.NewRequest(http.MethodPost, "/api/chat", nil)
	req.Header.Set("X-API-Version", "abc")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("非法版本应在认证前 400: status=%d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "X-API-Version 格式错误") {
		t.Fatalf("body=%s", w.Body.String())
	}
	if w.Header().Get("X-Request-ID") == "" || w.Header().Get("X-API-Version") != "1" {
		t.Fatalf("400 响应缺通参头: %+v", w.Header())
	}

	req = httptest.NewRequest(http.MethodPost, "/api/chat", nil)
	req.Header.Set("X-API-Version", "2")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUpgradeRequired || !strings.Contains(w.Body.String(), "服务端版本过旧") {
		t.Fatalf("过新版本应 426: status=%d body=%s", w.Code, w.Body.String())
	}

	// 缺头按 1 放行，交给认证中间件（测试 stub 固定 401）
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/chat", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("缺头应放行到认证: status=%d body=%s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/chat", nil)
	req.Header.Set("X-API-Version", "1")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("v1 应放行到认证: status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestCORSExposesAPIVersionHeaders(t *testing.T) {
	r := NewRouter(routeTestConfig())

	pre := httptest.NewRequest(http.MethodOptions, "/api/health", nil)
	pre.Header.Set("Origin", "https://web.example")
	pre.Header.Set("Access-Control-Request-Method", "GET")
	pre.Header.Set("Access-Control-Request-Headers", "x-api-version,x-client-platform,x-client-version")
	pw := httptest.NewRecorder()
	r.ServeHTTP(pw, pre)
	if pw.Code != http.StatusNoContent {
		t.Fatalf("preflight status=%d body=%s", pw.Code, pw.Body.String())
	}
	allowed := strings.ToLower(pw.Header().Get("Access-Control-Allow-Headers"))
	for _, h := range []string{"x-api-version", "x-client-platform", "x-client-version"} {
		if !strings.Contains(allowed, h) {
			t.Fatalf("Allow-Headers 缺 %s: %q", h, pw.Header().Get("Access-Control-Allow-Headers"))
		}
	}

	get := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	get.Header.Set("Origin", "https://web.example")
	gw := httptest.NewRecorder()
	r.ServeHTTP(gw, get)
	if gw.Code != http.StatusOK {
		t.Fatalf("health status=%d body=%s", gw.Code, gw.Body.String())
	}
	exposed := strings.ToLower(gw.Header().Get("Access-Control-Expose-Headers"))
	for _, h := range []string{"x-api-version", "x-request-id"} {
		if !strings.Contains(exposed, h) {
			t.Fatalf("Expose-Headers 缺 %s: %q", h, gw.Header().Get("Access-Control-Expose-Headers"))
		}
	}
}

func TestExemptImageReadReachesAuth(t *testing.T) {
	r := NewRouter(routeTestConfig())
	req := httptest.NewRequest(http.MethodGet, "/api/images/whatever/file", nil)
	req.Header.Set("X-API-Version", "999")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("豁免版本闸门后仍应走到 auth(401): status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestRouterMetaOrderingWithRequestLogger(t *testing.T) {
	gateLog := logtest.Capture(t)

	reqLog := &logtest.Buffer{}
	cfg := routeTestConfig()
	cfg.ExtraMiddleware = []gin.HandlerFunc{middleware.RequestLogger(logtest.New(t, reqLog))}
	r := NewRouter(cfg)

	// 1) 正常请求：响应 X-Request-ID 与日志 rid 一致，且带 api/client 字段
	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	req.Header.Set("X-API-Version", "1")
	req.Header.Set("X-Client-Platform", "web")
	req.Header.Set("X-Client-Version", "x")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	rid := w.Header().Get("X-Request-ID")
	if rid == "" || !strings.Contains(reqLog.String(), `"rid": "`+rid+`"`) ||
		!strings.Contains(reqLog.String(), `"api": "1"`) ||
		!strings.Contains(reqLog.String(), `"client": "web/x"`) {
		t.Fatalf("请求日志缺 rid/api/client: rid=%q log=%q", rid, reqLog.String())
	}

	// 2) 400 拒绝：响应 rid 同时出现在 gate 日志和访问日志
	reqLog.Reset()
	gateLog.Reset()
	req = httptest.NewRequest(http.MethodPost, "/api/chat", nil)
	req.Header.Set("X-API-Version", "abc")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	rid = w.Header().Get("X-Request-ID")
	if rid == "" ||
		!strings.Contains(gateLog.String(), "[api-version] reject POST /api/chat rid="+rid+" api=! status=400") ||
		!strings.Contains(reqLog.String(), `"rid": "`+rid+`"`) ||
		!strings.Contains(reqLog.String(), `"status": 400`) {
		t.Fatalf("400 rid 不一致: rid=%q gate=%q req=%q", rid, gateLog.String(), reqLog.String())
	}

	// 3) 缺头：访问日志 api=? client=-
	reqLog.Reset()
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("health status=%d", w.Code)
	}
	if !strings.Contains(reqLog.String(), `"api": "?"`) || !strings.Contains(reqLog.String(), `"client": "-"`) {
		t.Fatalf("缺头日志不符: %q", reqLog.String())
	}
}

// 新路由走统一 X-API-Version 闸门（非法 400 / 过新 426 / 缺头按 1 进认证）。
func TestAPIVersionGateOnImportAndRenderURL(t *testing.T) {
	r := NewRouter(routeTestConfig())
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/documents/import"},
		{http.MethodPost, "/api/artifacts/import"},
		{http.MethodGet, "/api/artifacts/a1/render-url"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("X-API-Version", "abc")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s %s 非法版本应 400: %d %s", tc.method, tc.path, w.Code, w.Body.String())
		}
		req = httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("X-API-Version", "99")
		w = httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusUpgradeRequired {
			t.Errorf("%s %s 过新版本应 426: %d", tc.method, tc.path, w.Code)
		}
		req = httptest.NewRequest(tc.method, tc.path, nil)
		w = httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s %s 缺头应按 1 放行到认证 401: %d", tc.method, tc.path, w.Code)
		}
	}
}
