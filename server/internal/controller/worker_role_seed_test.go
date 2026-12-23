package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"xhan-helper/internal/service"
)

func TestUserCreationPathsSeedBuiltinWorkerRoles(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo, db, closeDB := newAuthTestRepo(t)
	defer closeDB()
	// admin 建用户路径
	create := createUserByAdmin(repo)
	c, w := newCtrlContext(http.MethodPost, "/api/admin/users", `{"username":"admin_bob","password":"long-enough-1"}`, nil)
	create(c)
	if w.Code != http.StatusOK {
		t.Fatalf("admin create = %d %s", w.Code, w.Body.String())
	}
	var bobID string
	if err := db.Raw("SELECT id FROM users WHERE username = ?", "admin_bob").Scan(&bobID).Error; err != nil || bobID == "" {
		t.Fatalf("admin 用户未创建: %v id=%q", err, bobID)
	}
	bobRoles, err := service.NewWorkerRoleRepo(db).ListByUser(context.Background(), bobID)
	if err != nil || len(bobRoles) != 4 {
		t.Fatalf("admin 建用户应 seed 4 条角色, got %d err=%v", len(bobRoles), err)
	}
	// register 路径
	enabled := true
	resp := doAuthPostRec(t, registerUser(repo, &enabled, nil, nil, newAuthFailureLimiter(), authCookieConfig{}),
		"/api/auth/register", `{"username":"alice","password":"password-123"}`)
	if resp.Code != http.StatusOK {
		t.Fatalf("register = %d %s", resp.Code, resp.Body.String())
	}
	var body struct {
		Data struct {
			UserID string `json:"user_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil || body.Data.UserID == "" {
		t.Fatalf("register 响应缺 user_id: %s err=%v", resp.Body.String(), err)
	}
	aliceRoles, err := service.NewWorkerRoleRepo(db).ListByUser(context.Background(), body.Data.UserID)
	if err != nil || len(aliceRoles) != 4 {
		t.Fatalf("register 应 seed 4 条角色, got %d err=%v", len(aliceRoles), err)
	}
	names := make([]string, len(aliceRoles))
	for i, r := range aliceRoles {
		names[i] = r.Name
	}
	if got := strings.Join(names, ","); got != "bookkeeping_review,doc_builder,ledger_keeper,researcher" {
		t.Fatalf("seed 角色名/排序 = %s", got)
	}
}
