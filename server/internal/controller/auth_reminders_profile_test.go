package controller

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func TestAuthHandlers_Extra(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo, _, closeDB := newAuthTestRepo(t)
	defer closeDB()
	ctx := t.Context()

	disabled := false
	c, w := newCtrlContext(http.MethodPost, "/api/auth/register", `{"username":"a","password":"long-enough-1"}`, nil)
	registerUser(repo, &disabled, nil, nil, newAuthFailureLimiter(), authCookieConfig{})(c)
	if w.Code != http.StatusForbidden {
		t.Fatalf("注册关闭 = %d", w.Code)
	}
	enabled := true
	c, w = newCtrlContext(http.MethodPost, "/api/auth/register", `{"username":"a","password":"short"}`, nil)
	registerUser(repo, &enabled, nil, nil, newAuthFailureLimiter(), authCookieConfig{})(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("弱密码 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/auth/register", `{"username":"blocked","password":"long-enough-1"}`, nil)
	registerUser(repo, &enabled, []string{"allowed"}, nil, newAuthFailureLimiter(), authCookieConfig{})(c)
	if w.Code != http.StatusForbidden {
		t.Fatalf("白名单拒绝 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/auth/register", `{"username":"allowed","password":"long-enough-1"}`, nil)
	registerUser(repo, &enabled, []string{"allowed"}, []string{"admin-id"}, newAuthFailureLimiter(), authCookieConfig{})(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"is_admin":false`) {
		t.Fatalf("注册成功 = %d %s", w.Code, w.Body.String())
	}

	c, w = newCtrlContext(http.MethodPost, "/api/auth/login", `{"username":"allowed","password":"wrong"}`, nil)
	loginUser(repo, nil, newAuthFailureLimiter(), authCookieConfig{})(c)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("错误密码 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/auth/login", `{"username":"allowed","password":"long-enough-1"}`, nil)
	loginUser(repo, nil, newAuthFailureLimiter(), authCookieConfig{})(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "token") {
		t.Fatalf("登录成功 = %d %s", w.Code, w.Body.String())
	}

	user, _ := repo.EnsureByUsername(ctx, "allowed")
	c, w = newCtrlContext(http.MethodPost, "/api/auth/change-password", `{"old_password":"long-enough-1","new_password":"new-enough-1"}`, nil)
	c.Set("user_id", user.ID)
	changePassword(repo)(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ok":true`) {
		t.Fatalf("改密 = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodPost, "/api/auth/change-password", `{"old_password":"wrong","new_password":"new-enough-2"}`, nil)
	c.Set("user_id", user.ID)
	changePassword(repo)(c)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("旧密码错 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/auth/change-password", `{"old_password":"long-enough-1","new_password":"short"}`, nil)
	c.Set("user_id", user.ID)
	changePassword(repo)(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("新密码弱 = %d", w.Code)
	}

	if !isAdmin("a", []string{"a"}) || isAdmin("b", []string{"a"}) {
		t.Fatal("isAdmin 判定不对")
	}

	if _, token, err := repo.Login(ctx, "allowed", "new-enough-1", ""); err != nil {
		t.Fatal(err)
	} else {
		c, w = newCtrlContext(http.MethodPost, "/api/auth/refresh", "", nil)
		c.Set("bearer_token", token)
		refreshToken(repo, nil, authCookieConfig{})(c)
		if w.Code != http.StatusOK {
			t.Fatalf("refresh = %d %s", w.Code, w.Body.String())
		}
		c, w = newCtrlContext(http.MethodPost, "/api/auth/refresh", "", nil)
		c.Set("bearer_token", "bad")
		refreshToken(repo, nil, authCookieConfig{})(c)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("refresh 坏 token = %d", w.Code)
		}
		c, w = newCtrlContext(http.MethodPost, "/api/auth/refresh", "", nil)
		c.Set("local_auth", true)
		refreshToken(repo, nil, authCookieConfig{})(c)
		if w.Code != http.StatusOK {
			t.Fatalf("local refresh = %d", w.Code)
		}
		c, w = newCtrlContext(http.MethodPost, "/api/auth/logout", "", nil)
		c.Set("bearer_token", token)
		logoutUser(repo, authCookieConfig{})(c)
		if w.Code != http.StatusOK {
			t.Fatalf("logout = %d", w.Code)
		}
	}
}

func TestReminderHandler_ListAndCancel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := openReminderTestDB(t)
	h := NewReminderHandler(service.NewReminderRepo(db), service.NewConversationRepo(db, service.NewConversationRuntime()), service.NewMessageRepo(db, service.NewConversationRuntime()))
	for _, rem := range []*model.Reminder{
		{ID: "r-pending", UserID: "u1", Content: "待办", Status: model.ReminderStatusPending},
		{ID: "r-ack", UserID: "u1", Content: "已确认", Status: model.ReminderStatusAcknowledged},
		{ID: "r-cancel", UserID: "u1", Content: "已取消", Status: model.ReminderStatusCancelled},
		{ID: "r-generating", UserID: "u1", Content: "生成中", Status: model.ReminderStatusGenerating},
	} {
		seedReminder(t, db, rem)
	}

	c, w := newCtrlContext(http.MethodGet, "/api/reminders?status=pending", "", nil)
	h.ListReminders(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"total":1`) {
		t.Fatalf("ListReminders = %d %s", w.Code, w.Body.String())
	}

	c, w = newCtrlContext(http.MethodPost, "/api/reminders/nope/cancel", "", gin.Params{{Key: "id", Value: "nope"}})
	h.CancelReminder(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("cancel 不存在 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/reminders/r-ack/cancel", "", gin.Params{{Key: "id", Value: "r-ack"}})
	h.CancelReminder(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("取消已确认 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/reminders/r-cancel/cancel", "", gin.Params{{Key: "id", Value: "r-cancel"}})
	h.CancelReminder(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"cancelled"`) {
		t.Fatalf("cancel = %d %s", w.Code, w.Body.String())
	}

	c, w = newCtrlContext(http.MethodPost, "/api/reminders/r-generating/ack", "", gin.Params{{Key: "id", Value: "r-generating"}})
	h.AckReminder(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("ack generating = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/reminders/r-cancel/ack", "", gin.Params{{Key: "id", Value: "r-cancel"}})
	h.AckReminder(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("ack cancelled = %d", w.Code)
	}
}

func TestProfileHandler_FactCRUD(t *testing.T) {
	h, _ := setupProfileHandler(t)

	c, w := newCtrlContext(http.MethodPost, "/api/profile/facts", `not-json`, nil)
	h.CreateFact(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("非法 body = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/profile/facts", `{"field":"不存在","value":"x"}`, nil)
	h.CreateFact(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("未知字段 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/profile/facts", `{"field":"称呼","value":"  "}`, nil)
	h.CreateFact(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("空值 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/profile/facts", `{"field":"称呼","value":"哥"}`, nil)
	h.CreateFact(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "哥") {
		t.Fatalf("CreateFact = %d %s", w.Code, w.Body.String())
	}
	var created struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/profile/facts", `{"field":"称呼","value":"哥"}`, nil)
	h.CreateFact(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("重复 = %d", w.Code)
	}

	c, w = newCtrlContext(http.MethodPatch, "/api/profile/facts/"+created.Data.ID, `{"value":"大哥"}`, gin.Params{{Key: "id", Value: created.Data.ID}})
	h.UpdateFact(c)
	if w.Code != http.StatusOK {
		t.Fatalf("UpdateFact = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodPatch, "/api/profile/facts/"+created.Data.ID, `{"value":""}`, gin.Params{{Key: "id", Value: created.Data.ID}})
	h.UpdateFact(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("Update 空值 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPatch, "/api/profile/facts/nope", `{"value":"x"}`, gin.Params{{Key: "id", Value: "nope"}})
	h.UpdateFact(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("Update 不存在 = %d", w.Code)
	}

	c, w = newCtrlContext(http.MethodGet, "/api/profile", "", nil)
	h.GetProfile(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "大哥") {
		t.Fatalf("GetProfile = %d %s", w.Code, w.Body.String())
	}

	c, w = newCtrlContext(http.MethodDelete, "/api/profile/facts/nope", "", gin.Params{{Key: "id", Value: "nope"}})
	h.DeleteFact(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("Delete 不存在 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodDelete, "/api/profile/facts/"+created.Data.ID, "", gin.Params{{Key: "id", Value: created.Data.ID}})
	h.DeleteFact(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"deleted":true`) {
		t.Fatalf("DeleteFact = %d %s", w.Code, w.Body.String())
	}
}
