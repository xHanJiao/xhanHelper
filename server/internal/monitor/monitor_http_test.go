package monitor

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestAdminOnly(t *testing.T) {
	gin.SetMode(gin.TestMode)
	newRouter := func(admins []string, userID string) *gin.Engine {
		r := gin.New()
		r.GET("/admin", func(c *gin.Context) { c.Set("user_id", userID) }, AdminOnly(admins), func(c *gin.Context) {
			c.JSON(200, gin.H{"ok": true})
		})
		return r
	}
	cases := []struct {
		name   string
		admins []string
		user   string
		want   int
	}{
		{"no admins", nil, "u1", 403},
		{"non admin", []string{"admin"}, "u1", 403},
		{"admin", []string{"admin"}, "admin", 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			req := httptest.NewRequest("GET", "/admin", nil)
			newRouter(tc.admins, tc.user).ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d body=%s", w.Code, tc.want, w.Body.String())
			}
		})
	}
}

func TestHealthHandlers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/health", HealthHandler(New()))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/health", nil))
	if w.Code != 200 {
		t.Fatalf("health status = %d", w.Code)
	}
	var body map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body["counters"] == nil {
		t.Fatalf("health body: %s (%v)", w.Body.String(), err)
	}
	counters, _ := body["counters"].(map[string]interface{})
	if _, ok := counters["llm_calls"]; ok {
		t.Fatal("llm_calls should be removed from health counters")
	}
	if _, ok := counters["llm_tokens"]; ok {
		t.Fatal("llm_tokens should be removed from health counters")
	}
	latency, _ := body["latency"].(map[string]interface{})
	if _, ok := latency["llm"]; ok {
		t.Fatal("latency.llm should be removed from health")
	}
	// 全局 handler 也要能正常返回 counters。
	gr := gin.New()
	gr.GET("/health", HealthHandlerGlobal())
	gw := httptest.NewRecorder()
	gr.ServeHTTP(gw, httptest.NewRequest("GET", "/health", nil))
	if gw.Code != 200 || !strings.Contains(gw.Body.String(), "counters") {
		t.Fatalf("global health = %d %s", gw.Code, gw.Body.String())
	}
}
