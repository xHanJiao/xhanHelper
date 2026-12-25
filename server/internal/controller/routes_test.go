package controller

import (
	"encoding/json"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"xhan-helper/internal/config"
)

var updateRoutes = flag.Bool("update-routes", false, "更新 testdata/routes.golden")

// routeTestConfig 只求「能注册」：handler 都是函数值，请求期才会碰 nil 依赖；
// ImageHandler.Store() 在注册期会被调用，所以给它一个零值实例。
func routeTestConfig() *RouterConfig {
	gin.SetMode(gin.TestMode)
	return &RouterConfig{
		Cfg:                 &config.Config{},
		AuthMiddleware:      func(c *gin.Context) { c.AbortWithStatus(http.StatusUnauthorized) },
		ImageHandler:        &ImageHandler{},
		ShellExplainHandler: NewShellExplainHandler(&capturingLLM{}),
	}
}

// TestRouteInventory 把路由表快照进 git：删/改路由必须显式更新 golden，PR diff 里看得见。
func TestRouteInventory(t *testing.T) {
	routes := make([]string, 0, 128)
	for _, route := range NewRouter(routeTestConfig()).Routes() {
		routes = append(routes, route.Method+" "+route.Path)
	}
	sort.Strings(routes)

	path := filepath.Join("testdata", "routes.golden")
	if *updateRoutes {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(strings.Join(routes, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("已更新 %s（%d 条路由）", path, len(routes))
		return
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读不到 %s（首次生成：go test ./internal/controller -run TestRouteInventory -update-routes）：%v", path, err)
	}
	want := strings.Split(strings.TrimSpace(string(raw)), "\n")
	gotSet := make(map[string]bool, len(routes))
	for _, route := range routes {
		gotSet[route] = true
	}
	wantSet := make(map[string]bool, len(want))
	for _, route := range want {
		wantSet[route] = true
	}

	var missing, extra []string
	for _, route := range want {
		if !gotSet[route] {
			missing = append(missing, route)
		}
	}
	for _, route := range routes {
		if !wantSet[route] {
			extra = append(extra, route)
		}
	}
	if len(missing) > 0 || len(extra) > 0 {
		t.Fatalf("路由表变了：\n删除/改名（golden 有、代码没有）：%v\n新增（代码有、golden 没有）：%v\n预期变更请更新：go test ./internal/controller -run TestRouteInventory -update-routes", missing, extra)
	}
}

// TestHealthOmitsRetiredActivityFlag 钉住 /api/health 契约：活动埋点已下线，
// 响应仍保留 status（旧客户端探测靠 activity_enabled 缺失/404 当 false），但不得再下发 activity_enabled。
func TestHealthOmitsRetiredActivityFlag(t *testing.T) {
	r := NewRouter(routeTestConfig())
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v (%s)", err, w.Body.String())
	}
	if body["status"] != "ready" {
		t.Errorf("status=%v, want ready", body["status"])
	}
	if _, ok := body["activity_enabled"]; ok {
		t.Errorf("activity_enabled 应已随埋点下线移除: %s", w.Body.String())
	}
}
