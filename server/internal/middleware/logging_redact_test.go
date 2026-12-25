package middleware

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"xhan-helper/internal/logging/logtest"
)

func TestRequestLoggerRedactsContentAndShareTokens(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var buf bytes.Buffer
	r := gin.New()
	r.Use(RequestLogger(logtest.New(t, &buf)))
	ok := func(c *gin.Context) { c.String(http.StatusOK, "ok") }
	r.GET("/a/:id", ok)
	r.GET("/s", ok)
	r.GET("/s/:token", ok)
	r.GET("/s/messages/:token", ok)
	r.GET("/api/share/artifacts/:token", ok)
	r.GET("/api/share/artifacts/:token/images/:id", ok)
	r.GET("/api/share/:token", ok)
	r.GET("/api/share/extra/:token", ok)
	r.GET("/api/health", ok)

	fake := "faketoken-SECRET-123"
	reqs := []string{
		"/a/abc?t=" + fake,
		"/s?t=" + fake,
		"/s/" + fake + "?t=" + fake + "2",
		"/s/messages/" + fake + "?t=" + fake + "2",
		"/a/abc?x=1&t=" + fake + "2",
		"/api/share/artifacts/" + fake,
		"/api/share/artifacts/" + fake + "/images/img1",
		"/api/share/" + fake,
		"/api/share/extra/" + fake,
		"/api/health?debug=visible",
	}
	for _, p := range reqs {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, p, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s status=%d", p, w.Code)
		}
	}
	logs := buf.String()
	if strings.Contains(logs, fake) || strings.Contains(logs, fake+"2") {
		t.Fatalf("日志泄漏了假 token:\n%s", logs)
	}
	// 内容端点只记 $uri（query 为空）；share 路径 token 段打码；普通路径 query 保留
	for _, want := range []string{"[http] GET /a/abc\t", `"query": ""`, "[http] GET /s\t", "[http] GET /s/<redacted>\t", "[http] GET /s/messages/<redacted>\t", "[http] GET /api/share/artifacts/<redacted>\t", "[http] GET /api/share/artifacts/<redacted>/images/img1\t", `"query": "debug=visible"`} {
		if !strings.Contains(logs, want) {
			t.Errorf("日志缺 %q:\n%s", want, logs)
		}
	}
	if strings.Count(logs, "[http] GET /api/share/<redacted>\t") != 2 {
		t.Errorf("两条 /api/share 路径应都打码为同一形式:\n%s", logs)
	}
}
