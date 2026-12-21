package middleware

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func metaTestRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(RequestMetaMiddleware(), RequireAPIVersion())
	r.GET("/api/ping", func(c *gin.Context) {
		meta := MetaFrom(c)
		c.JSON(http.StatusOK, gin.H{"api": meta.APIVersion, "set": meta.APIVersionSet})
	})
	r.Any("/api/ping-any", func(c *gin.Context) { c.Status(http.StatusOK) })
	r.GET("/api", func(c *gin.Context) { c.Status(http.StatusOK) })
	r.GET("/apifoo", func(c *gin.Context) { c.Status(http.StatusOK) })
	r.GET("/images/file", func(c *gin.Context) { c.Status(http.StatusOK) })
	for _, p := range []string{
		"/api/health",
		"/api/share/:token",
		"/api/share/artifacts/:token/images/:id",
		"/api/voice/asr",
		"/api/images/:id/file",
	} {
		r.GET(p, func(c *gin.Context) { c.Status(http.StatusOK) })
	}
	return r
}

func serveMeta(r *gin.Engine, method, path string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestRequestMetaMiddlewareBindsAndSanitizesHeaders(t *testing.T) {
	r := gin.New()
	r.Use(RequestMetaMiddleware())
	var got RequestMeta
	r.GET("/x", func(c *gin.Context) {
		got = MetaFrom(c)
		c.Status(http.StatusOK)
	})
	longVersion := "v1.2.3+abc-dirty; rm -rf / " + strings.Repeat("x", 100)
	w := serveMeta(r, http.MethodGet, "/x", map[string]string{
		HeaderAPIVersion:     "2",
		HeaderClientPlatform: "web<script>",
		HeaderClientVersion:  longVersion,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if got.RequestID == "" || w.Header().Get(HeaderRequestID) != got.RequestID {
		t.Fatalf("X-Request-ID 未绑定/未回写: meta=%q header=%q", got.RequestID, w.Header().Get(HeaderRequestID))
	}
	if got.APIVersion != 2 || !got.APIVersionSet || got.APIVersionErr != "" {
		t.Fatalf("APIVersion parse = %+v", got)
	}
	if got.Platform != "webscript" {
		t.Fatalf("Platform = %q, want webscript", got.Platform)
	}
	if strings.ContainsAny(got.ClientVersion, " ;<>") || !strings.HasPrefix(got.ClientVersion, "v1.2.3+abc-dirty") {
		t.Fatalf("ClientVersion 未安全截断: %q", got.ClientVersion)
	}
	if len(got.ClientVersion) > 64 {
		t.Fatalf("ClientVersion 超 64 字节: len=%d", len(got.ClientVersion))
	}
	if w.Header().Get(HeaderAPIVersion) != "1" {
		t.Fatalf("响应 X-API-Version = %q, want 1", w.Header().Get(HeaderAPIVersion))
	}
}

func TestRequestMetaMiddlewareOnlyBindsNoReject(t *testing.T) {
	for _, tc := range []struct {
		name       string
		setHeader  bool
		raw        string
		wantSet    bool
		wantErr    bool
		wantStatus int
	}{
		{"missing", false, "", false, false, http.StatusOK},
		{"invalid text", true, "abc", true, true, http.StatusOK},
		{"empty present", true, "", true, true, http.StatusOK},
		{"valid", true, "4", true, false, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := gin.New()
			r.Use(RequestMetaMiddleware())
			var got RequestMeta
			r.GET("/x", func(c *gin.Context) {
				got = MetaFrom(c)
				c.Status(http.StatusOK)
			})
			req := httptest.NewRequest(http.MethodGet, "/x", nil)
			if tc.setHeader {
				req.Header.Set(HeaderAPIVersion, tc.raw)
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if w.Code != tc.wantStatus {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
			if got.APIVersionSet != tc.wantSet {
				t.Fatalf("APIVersionSet=%v want %v", got.APIVersionSet, tc.wantSet)
			}
			if (got.APIVersionErr != "") != tc.wantErr {
				t.Fatalf("APIVersionErr=%q wantErr=%v", got.APIVersionErr, tc.wantErr)
			}
			if tc.wantErr && got.APIVersion != 1 {
				t.Fatalf("非法头 APIVersion 应为 1，got %d", got.APIVersion)
			}
		})
	}
}

func TestRequireAPIVersionMissingAndValid(t *testing.T) {
	r := metaTestRouter()

	w := serveMeta(r, http.MethodGet, "/api/ping", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("缺头 status=%d body=%s", w.Code, w.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body["api"] != float64(1) || body["set"] != false {
		t.Fatalf("缺头 meta = %v", body)
	}
	if w.Header().Get(HeaderAPIVersion) != "1" {
		t.Fatalf("响应 X-API-Version = %q", w.Header().Get(HeaderAPIVersion))
	}

	// 头名大小写不敏感（net/http 规范化后同样生效）
	req := httptest.NewRequest(http.MethodGet, "/api/ping", nil)
	req.Header.Set("x-api-version", "1")
	lw := httptest.NewRecorder()
	r.ServeHTTP(lw, req)
	if lw.Code != http.StatusOK {
		t.Fatalf("合法头 status=%d body=%s", lw.Code, lw.Body.String())
	}
	body = nil
	if err := json.Unmarshal(lw.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body["api"] != float64(1) || body["set"] != true {
		t.Fatalf("合法头 meta = %v", body)
	}
}

func TestRequireAPIVersionSyntaxTable(t *testing.T) {
	for _, raw := range []string{"", "   ", "0", "-1", "+1", "01", "1.0", "abc", " 1 ", "999999999999999999999999", "1\n"} {
		r := metaTestRouter()
		req := httptest.NewRequest(http.MethodGet, "/api/ping", nil)
		req.Header.Set(HeaderAPIVersion, raw)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("X-API-Version=%q status=%d body=%s", raw, w.Code, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), "X-API-Version 格式错误") {
			t.Fatalf("X-API-Version=%q body=%s", raw, w.Body.String())
		}
	}
}

func TestRequireAPIVersionRejectsNewerClient(t *testing.T) {
	r := metaTestRouter()
	w := serveMeta(r, http.MethodGet, "/api/ping", map[string]string{HeaderAPIVersion: "2"})
	if w.Code != http.StatusUpgradeRequired {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body["status"] != "error" || body["errorCode"] != float64(http.StatusUpgradeRequired) ||
		body["errMsg"] != "服务端版本过旧，请稍后重试" {
		t.Fatalf("body=%s", w.Body.String())
	}
	if !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("content-type=%q", w.Header().Get("Content-Type"))
	}
	if w.Header().Get(HeaderAPIVersion) != "1" {
		t.Fatalf("426 响应也应有 X-API-Version: %q", w.Header().Get(HeaderAPIVersion))
	}
	if w.Header().Get(HeaderRequestID) == "" {
		t.Fatal("426 响应缺 X-Request-ID")
	}
}

func TestAPIVersionRejectHelper(t *testing.T) {
	cases := []struct {
		name       string
		meta       RequestMeta
		min, cur   int
		wantStatus int
		wantMsg    string
	}{
		{"valid baseline", RequestMeta{APIVersion: 1, APIVersionSet: true}, 1, 1, 0, ""},
		{"compat window v2 in v1..v3", RequestMeta{APIVersion: 2, APIVersionSet: true}, 1, 3, 0, ""},
		{"equals current", RequestMeta{APIVersion: 3, APIVersionSet: true}, 1, 3, 0, ""},
		{"min==client<current", RequestMeta{APIVersion: 2, APIVersionSet: true}, 2, 3, 0, ""},
		{"too old in window", RequestMeta{APIVersion: 1, APIVersionSet: true}, 2, 3, http.StatusUpgradeRequired, "客户端版本过旧，请刷新页面或更新客户端"},
		{"too new", RequestMeta{APIVersion: 4, APIVersionSet: true}, 1, 3, http.StatusUpgradeRequired, "服务端版本过旧，请稍后重试"},
		{"malformed", RequestMeta{APIVersion: 1, APIVersionSet: true, APIVersionErr: "bad"}, 1, 1, http.StatusBadRequest, "X-API-Version 格式错误"},
		{"malformed beats too-old check", RequestMeta{APIVersion: 1, APIVersionSet: true, APIVersionErr: "bad"}, 2, 3, http.StatusBadRequest, "X-API-Version 格式错误"},
		{"missing falls back v1", RequestMeta{APIVersion: 1}, 2, 3, http.StatusUpgradeRequired, "客户端版本过旧，请刷新页面或更新客户端"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, msg := apiVersionReject(tc.meta, tc.min, tc.cur)
			if status != tc.wantStatus || msg != tc.wantMsg {
				t.Fatalf("got (%d, %q), want (%d, %q)", status, msg, tc.wantStatus, tc.wantMsg)
			}
		})
	}
}

func TestRequireAPIVersionExemptionsAndBoundaries(t *testing.T) {
	r := metaTestRouter()
	headers := map[string]string{HeaderAPIVersion: "999"}

	for _, p := range []string{
		"/api/health",
		"/api/share/tok",
		"/api/share/artifacts/tok/images/x",
		"/api/voice/asr",
		"/api/images/abc/file",
		"/api/images/abc/file?fit=1",
		"/apifoo",
		"/images/file",
	} {
		w := serveMeta(r, http.MethodGet, p, headers)
		if w.Code != http.StatusOK {
			t.Fatalf("%s 应放行，got status=%d body=%s", p, w.Code, w.Body.String())
		}
	}

	// OPTIONS 预检不经过版本闸门
	if w := serveMeta(r, http.MethodOptions, "/api/ping-any", headers); w.Code != http.StatusOK {
		t.Fatalf("OPTIONS 应跳过 gate: %d %s", w.Code, w.Body.String())
	}

	// 近似路径/方法边界不得被误豁免
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodHead, "/api/images/x/file"},
		{http.MethodPost, "/api/images/x/file"},
		{http.MethodGet, "/api/images/x/file/extra"},
		{http.MethodGet, "/api/images/x/y/file"},
		{http.MethodGet, "/api/healthz"},
		{http.MethodGet, "/api/sharefoo"},
		{http.MethodGet, "/api/shared"},
		{http.MethodGet, "/api/voice/asrx"},
		{http.MethodGet, "/api"},
	} {
		w := serveMeta(r, tc.method, tc.path, headers)
		if w.Code != http.StatusUpgradeRequired {
			t.Fatalf("%s %s 不应豁免，got status=%d body=%s", tc.method, tc.path, w.Code, w.Body.String())
		}
	}
}

func TestRequireAPIVersionLogsRejectLine(t *testing.T) {
	orig := log.Writer()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(orig)

	r := metaTestRouter()
	req := httptest.NewRequest(http.MethodGet, "/api/ping", nil)
	req.Header.Set(HeaderAPIVersion, "abc")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	rid := w.Header().Get(HeaderRequestID)
	got := buf.String()
	if rid == "" || !strings.Contains(got, "[api-version] reject GET /api/ping rid="+rid+" api=! status=400") {
		t.Fatalf("reject 日志不符: rid=%q log=%q", rid, got)
	}
}

func TestMetaLogFormatting(t *testing.T) {
	if got := metaLogAPIVersion(RequestMeta{}); got != "?" {
		t.Fatalf("missing api log = %q", got)
	}
	if got := metaLogAPIVersion(RequestMeta{APIVersionErr: "bad"}); got != "!" {
		t.Fatalf("invalid api log = %q", got)
	}
	if got := metaLogAPIVersion(RequestMeta{APIVersion: 2, APIVersionSet: true}); got != "2" {
		t.Fatalf("api log = %q", got)
	}
	if got := metaLogClient(RequestMeta{}); got != "-" {
		t.Fatalf("missing client log = %q", got)
	}
	if got := metaLogClient(RequestMeta{Platform: "web", ClientVersion: "v1"}); got != "web/v1" {
		t.Fatalf("client log = %q", got)
	}
	if got := metaLogClient(RequestMeta{Platform: "macos"}); got != "macos/-" {
		t.Fatalf("partial client log = %q", got)
	}
}
