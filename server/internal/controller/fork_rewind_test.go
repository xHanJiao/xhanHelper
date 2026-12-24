package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

type frCtrlFixture struct {
	t        *testing.T
	db       *gorm.DB
	rt       *service.ConversationRuntime
	convRepo *service.ConversationRepo
}

func setupFRCtrl(t *testing.T) *frCtrlFixture {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(t.TempDir()+"/fr_ctrl.db"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Conversation{}, &model.Message{}, &model.Embedding{},
		&model.ConversationCompaction{}, &model.ConversationPlan{}, &model.PostProcessState{},
		&model.Artifact{}, &model.DelayedTask{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	rt := service.NewConversationRuntime()
	return &frCtrlFixture{t: t, db: db, rt: rt, convRepo: service.NewConversationRepo(db, rt)}
}

func (f *frCtrlFixture) seedConv(c model.Conversation) {
	f.t.Helper()
	if c.Extra == "" {
		c.Extra = "{}"
	}
	if c.UserID == "" {
		c.UserID = "u1"
	}
	if err := f.db.Create(&c).Error; err != nil {
		f.t.Fatalf("seed conv %s: %v", c.ID, err)
	}
}

func (f *frCtrlFixture) seedMsg(m model.Message) {
	f.t.Helper()
	if m.UserID == "" {
		m.UserID = "u1"
	}
	if m.Status == 0 {
		m.Status = model.MsgStatusNormal
	}
	if err := f.db.Create(&m).Error; err != nil {
		f.t.Fatalf("seed msg %s: %v", m.ID, err)
	}
}

func newFRContext(method, target, convID, userID, body string) (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	req := httptest.NewRequest(method, target, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	if convID != "" {
		c.Params = gin.Params{{Key: "id", Value: convID}}
	}
	if userID != "" {
		c.Set("user_id", userID)
	}
	return c, w
}

func decodeFRResp(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var top struct {
		Status string         `json:"status"`
		Data   map[string]any `json:"data"`
		Error  string         `json:"error"`
	}
	if err := json.Unmarshal(body, &top); err != nil {
		t.Fatalf("decode response: %v body=%s", err, string(body))
	}
	if top.Status != "ok" {
		t.Fatalf("response status = %q body=%s", top.Status, string(body))
	}
	return top.Data
}

func TestWriteForkRewindError_ConversationNotFound(t *testing.T) {
	c, w := newFRContext(http.MethodPost, "/api/conversations/missing/fork", "missing", "u1", "{}")
	writeForkRewindError(c, service.ErrConversationNotFound, true)
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "conversation not found") {
		t.Fatalf("ErrConversationNotFound mapping = %d %s", w.Code, w.Body.String())
	}
}

func TestForkConversationHandler_SuccessFieldsAndList(t *testing.T) {
	f := setupFRCtrl(t)
	base := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	f.seedConv(model.Conversation{ID: "c1", UserID: "u1", Title: "源标题", Mode: "plan", Extra: `{"used_tool_ids":["calc"]}`})
	f.seedMsg(model.Message{ID: "m1", ConversationID: "c1", Role: "user", Content: "q1", CreatedAt: base})
	f.seedMsg(model.Message{ID: "m2", ConversationID: "c1", Role: "assistant", Content: "a1", CreatedAt: base.Add(time.Second)})
	f.seedMsg(model.Message{ID: "m3", ConversationID: "c1", Role: "user", Content: "q2", CreatedAt: base.Add(2 * time.Second)})

	h := forkConversation(f.convRepo, nil)
	c, w := newFRContext(http.MethodPost, "/api/conversations/c1/fork", "c1", "u1", `{"message_id":"m2"}`)
	h(c)
	if w.Code != http.StatusOK {
		t.Fatalf("fork status = %d body=%s", w.Code, w.Body.String())
	}
	data := decodeFRResp(t, w.Body.Bytes())
	newID, _ := data["id"].(string)
	if newID == "" || newID == "c1" {
		t.Fatalf("fork response id wrong: %s", w.Body.String())
	}
	if data["title"] != "源标题" || data["user_id"] != "u1" || data["is_default"] != false || data["ephemeral"] != false ||
		data["mode"] != "plan" || data["forked_from_conversation_id"] != "c1" || data["forked_from_message_id"] != "m2" {
		t.Fatalf("fork response fields wrong: %s", w.Body.String())
	}
	if _, ok := data["messages"]; ok {
		t.Fatalf("fork response must not inline messages: %s", w.Body.String())
	}
	// 复制边界内消息（m1,m2），不含 m3
	var copied []model.Message
	f.db.Where("conversation_id = ?", newID).Order("created_at ASC, id ASC").Find(&copied)
	if len(copied) != 2 || copied[0].Content != "q1" || copied[1].Content != "a1" {
		t.Fatalf("fork copied messages wrong: %+v", copied)
	}
	var copiedCount int64
	f.db.Model(&model.Message{}).Where("conversation_id = ? AND (request_json IS NOT NULL OR response_json IS NOT NULL)", newID).Count(&copiedCount)
	if copiedCount != 0 {
		t.Fatalf("debug columns should be NULL in copied rows: %d", copiedCount)
	}

	// 显式 title trim 后生效
	c, w = newFRContext(http.MethodPost, "/api/conversations/c1/fork", "c1", "u1", `{"message_id":"m1","title":"  新标题  "}`)
	h(c)
	if w.Code != http.StatusOK || decodeFRResp(t, w.Body.Bytes())["title"] != "新标题" {
		t.Fatalf("explicit title wrong: %d %s", w.Code, w.Body.String())
	}
	// 空白 title 沿用源标题
	c, w = newFRContext(http.MethodPost, "/api/conversations/c1/fork", "c1", "u1", `{"message_id":"m1","title":"   "}`)
	h(c)
	if w.Code != http.StatusOK || decodeFRResp(t, w.Body.Bytes())["title"] != "源标题" {
		t.Fatalf("blank title should inherit source: %d %s", w.Code, w.Body.String())
	}

	// 列表（活跃 + 归档）都带 forked_from_* 字段
	list := listConversations(f.convRepo, nil)
	c, w = newFRContext(http.MethodGet, "/api/conversations", "", "u1", "")
	list(c)
	if w.Code != http.StatusOK {
		t.Fatalf("list status = %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), `"id":"`+newID+`"`) ||
		!strings.Contains(w.Body.String(), `"forked_from_conversation_id":"c1"`) || !strings.Contains(w.Body.String(), `"forked_from_message_id":"m2"`) {
		t.Fatalf("active list missing forked_from fields: %s", w.Body.String())
	}
	if err := f.convRepo.SoftDelete(context.Background(), newID); err != nil {
		t.Fatal(err)
	}
	c, w = newFRContext(http.MethodGet, "/api/conversations?archived=true", "", "u1", "")
	list(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"id":"`+newID+`"`) ||
		!strings.Contains(w.Body.String(), `"forked_from_conversation_id":"c1"`) || !strings.Contains(w.Body.String(), `"forked_from_message_id":"m2"`) {
		t.Fatalf("archived list missing forked_from fields: %d %s", w.Code, w.Body.String())
	}
}

func TestForkConversationHandler_Errors(t *testing.T) {
	f := setupFRCtrl(t)
	base := time.Date(2026, 12, 24, 10, 30, 0, 0, time.UTC)
	parent := "c1"
	tc := `[{"id":"x"}]`
	badJSON := "{bad"
	f.seedConv(model.Conversation{ID: "c1", UserID: "u1", Title: "c1"})
	f.seedConv(model.Conversation{ID: "c-other", UserID: "u2", Title: "other"})
	f.seedConv(model.Conversation{ID: "c-arch", UserID: "u1", Title: "arch", IsDeleted: true})
	f.seedConv(model.Conversation{ID: "c-eph", UserID: "u1", Title: "eph", Extra: `{"ephemeral":true}`})
	f.seedConv(model.Conversation{ID: "c-child", UserID: "u1", Title: "child", ParentID: &parent})
	f.seedMsg(model.Message{ID: "m1", ConversationID: "c1", Role: "user", Content: "q", CreatedAt: base})
	f.seedMsg(model.Message{ID: "m-del", ConversationID: "c1", Role: "user", Content: "del", Status: model.MsgStatusDeleted, CreatedAt: base.Add(time.Second)})
	f.seedMsg(model.Message{ID: "m-tc", ConversationID: "c1", Role: "assistant", Content: "tc", ToolCallsJSON: &tc, CreatedAt: base.Add(2 * time.Second)})
	f.seedMsg(model.Message{ID: "m-int", ConversationID: "c1", Role: "user", Content: "int", IsInternal: true, CreatedAt: base.Add(3 * time.Second)})
	f.seedMsg(model.Message{ID: "m-assist", ConversationID: "c1", Role: "assistant", Content: "ok", CreatedAt: base.Add(4 * time.Second)})
	f.seedMsg(model.Message{ID: "m-badjson", ConversationID: "c1", Role: "assistant", Content: "bj", ToolCallsJSON: &badJSON, CreatedAt: base.Add(5 * time.Second)})
	f.seedMsg(model.Message{ID: "other-m", ConversationID: "c-other", Role: "user", UserID: "u2", Content: "x", CreatedAt: base})
	f.seedMsg(model.Message{ID: "arch-m", ConversationID: "c-arch", Role: "user", Content: "x", CreatedAt: base})
	f.seedMsg(model.Message{ID: "eph-m", ConversationID: "c-eph", Role: "user", Content: "x", CreatedAt: base})
	f.seedMsg(model.Message{ID: "child-m", ConversationID: "c-child", Role: "user", Content: "x", CreatedAt: base})

	h := forkConversation(f.convRepo, nil)
	cases := []struct {
		name    string
		convID  string
		userID  string
		body    string
		want    int
		wantMsg string
	}{
		{"invalid json", "c1", "u1", `{`, 400, ""},
		{"missing message_id", "c1", "u1", `{"message_id":"  "}`, 400, ""},
		{"title too long", "c1", "u1", `{"message_id":"m1","title":"` + strings.Repeat("中", 201) + `"}`, 400, ""},
		{"unsafe assistant", "c1", "u1", `{"message_id":"m-tc"}`, 400, "该消息不能作为分叉边界"},
		{"deleted message", "c1", "u1", `{"message_id":"m-del"}`, 400, "该消息不能作为分叉边界"},
		{"internal message", "c1", "u1", `{"message_id":"m-int"}`, 400, "该消息不能作为分叉边界"},
		{"not owner", "c-other", "u1", `{"message_id":"other-m"}`, 403, "access denied"},
		{"missing conv", "nope", "u1", `{"message_id":"m1"}`, 404, "conversation not found"},
		{"missing message", "c1", "u1", `{"message_id":"missing"}`, 404, "message not found"},
		{"message other conv", "c1", "u1", `{"message_id":"other-m"}`, 404, "message not found"},
		{"archived", "c-arch", "u1", `{"message_id":"arch-m"}`, 409, "归档会话需先恢复"},
		{"ephemeral", "c-eph", "u1", `{"message_id":"eph-m"}`, 409, "无痕会话不支持分叉"},
		{"child", "c-child", "u1", `{"message_id":"child-m"}`, 409, "子会话不支持该操作"},
		{"running", "c1", "u1", `{"message_id":"m1"}`, 409, "正在生成，请先停止"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "running" {
				token := f.rt.Register("c1")
				defer f.rt.Unregister("c1", token)
			}
			c, w := newFRContext(http.MethodPost, "/api/conversations/"+tc.convID+"/fork", tc.convID, tc.userID, tc.body)
			h(c)
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d, body=%s", w.Code, tc.want, w.Body.String())
			}
			if tc.wantMsg != "" && !strings.Contains(w.Body.String(), tc.wantMsg) {
				t.Fatalf("body missing %q: %s", tc.wantMsg, w.Body.String())
			}
		})
	}
	// 非法 tool_calls_json 的 assistant 边界放行
	c, w := newFRContext(http.MethodPost, "/api/conversations/c1/fork", "c1", "u1", `{"message_id":"m-badjson"}`)
	h(c)
	if w.Code != http.StatusOK {
		t.Fatalf("invalid tool_calls json boundary should be allowed: %d %s", w.Code, w.Body.String())
	}
}

func TestRewindConversationHandler_SuccessFieldsAndErrors(t *testing.T) {
	f := setupFRCtrl(t)
	base := time.Date(2026, 12, 24, 11, 0, 0, 0, time.UTC)
	parent := "c-r"
	f.seedConv(model.Conversation{ID: "c-r", UserID: "u1", Title: "rw"})
	f.seedConv(model.Conversation{ID: "c-r-other", UserID: "u2", Title: "other"})
	f.seedConv(model.Conversation{ID: "c-r-arch", UserID: "u1", Title: "arch", IsDeleted: true})
	f.seedConv(model.Conversation{ID: "c-r-eph", UserID: "u1", Title: "eph", Extra: `{"ephemeral":true}`})
	f.seedConv(model.Conversation{ID: "c-r-child", UserID: "u1", Title: "child", ParentID: &parent})

	tc := `[{"id":"x"}]`
	f.seedMsg(model.Message{ID: "r1", ConversationID: "c-r", Role: "user", Content: "u1", CreatedAt: base})
	f.seedMsg(model.Message{ID: "r2", ConversationID: "c-r", Role: "assistant", Content: "a1", CreatedAt: base.Add(time.Second)})
	f.seedMsg(model.Message{ID: "r3", ConversationID: "c-r", Role: "tool", Content: "t1", CreatedAt: base.Add(2 * time.Second)})
	f.seedMsg(model.Message{ID: "r4", ConversationID: "c-r", Role: "user", Content: "u2", CreatedAt: base.Add(3 * time.Second)})
	f.seedMsg(model.Message{ID: "r-unsafe", ConversationID: "c-r", Role: "assistant", Content: "tc", ToolCallsJSON: &tc, CreatedAt: base.Add(4 * time.Second)})
	f.seedMsg(model.Message{ID: "r-del", ConversationID: "c-r", Role: "user", Content: "del", Status: model.MsgStatusDeleted, CreatedAt: base.Add(5 * time.Second)})
	f.seedMsg(model.Message{ID: "r-int", ConversationID: "c-r", Role: "user", Content: "int", IsInternal: true, CreatedAt: base.Add(6 * time.Second)})
	f.seedMsg(model.Message{ID: "ro-m", ConversationID: "c-r-other", Role: "user", UserID: "u2", Content: "x", CreatedAt: base})
	f.seedMsg(model.Message{ID: "ra-m", ConversationID: "c-r-arch", Role: "user", Content: "x", CreatedAt: base})
	f.seedMsg(model.Message{ID: "re-m", ConversationID: "c-r-eph", Role: "user", Content: "x", CreatedAt: base})
	f.seedMsg(model.Message{ID: "rc-m", ConversationID: "c-r-child", Role: "user", Content: "x", CreatedAt: base})
	if err := f.db.Create(&model.ConversationPlan{ID: "plan1", UserID: "u1", ConversationID: "c-r", Goal: "g"}).Error; err != nil {
		t.Fatal(err)
	}

	h := rewindConversation(f.convRepo)
	c, w := newFRContext(http.MethodPost, "/api/conversations/c-r/rewind", "c-r", "u1", `{"message_id":"r2"}`)
	h(c)
	if w.Code != http.StatusOK {
		t.Fatalf("rewind status = %d body=%s", w.Code, w.Body.String())
	}
	data := decodeFRResp(t, w.Body.Bytes())
	if data["status"] != "rewound" || data["conversation_id"] != "c-r" || data["message_id"] != "r2" {
		t.Fatalf("rewind response wrong: %s", w.Body.String())
	}
	for _, id := range []string{"r1", "r2"} {
		m, _ := f.convRepo.FindByID(context.Background(), "c-r")
		_ = m
		var msg model.Message
		f.db.Where("id = ?", id).First(&msg)
		if msg.Status != model.MsgStatusNormal {
			t.Fatalf("message %s should stay visible, status=%d", id, msg.Status)
		}
	}
	for _, id := range []string{"r3", "r4", "r-unsafe"} {
		var msg model.Message
		f.db.Where("id = ?", id).First(&msg)
		if msg.Status != model.MsgStatusDeleted {
			t.Fatalf("message %s should be status=2, got %d", id, msg.Status)
		}
	}
	var planCount int64
	f.db.Model(&model.ConversationPlan{}).Where("conversation_id = ?", "c-r").Count(&planCount)
	if planCount != 0 {
		t.Fatalf("plans should be cleared: %d", planCount)
	}

	// 无痕会话允许 rewind
	c, w = newFRContext(http.MethodPost, "/api/conversations/c-r-eph/rewind", "c-r-eph", "u1", `{"message_id":"re-m"}`)
	h(c)
	if w.Code != http.StatusOK {
		t.Fatalf("ephemeral rewind should succeed: %d %s", w.Code, w.Body.String())
	}

	cases := []struct {
		name    string
		convID  string
		userID  string
		body    string
		want    int
		wantMsg string
	}{
		{"invalid json", "c-r", "u1", `{`, 400, ""},
		{"missing message_id", "c-r", "u1", `{"message_id":" "}`, 400, ""},
		{"unsafe assistant", "c-r", "u1", `{"message_id":"r-unsafe"}`, 400, "该消息不能作为回退目标"},
		{"deleted message", "c-r", "u1", `{"message_id":"r-del"}`, 400, "该消息不能作为回退目标"},
		{"internal message", "c-r", "u1", `{"message_id":"r-int"}`, 400, "该消息不能作为回退目标"},
		{"not owner", "c-r-other", "u1", `{"message_id":"ro-m"}`, 403, "access denied"},
		{"missing conv", "nope", "u1", `{"message_id":"r1"}`, 404, "conversation not found"},
		{"missing message", "c-r", "u1", `{"message_id":"missing"}`, 404, "message not found"},
		{"message other conv", "c-r", "u1", `{"message_id":"ro-m"}`, 404, "message not found"},
		{"archived", "c-r-arch", "u1", `{"message_id":"ra-m"}`, 409, "归档会话需先恢复"},
		{"child worker", "c-r-child", "u1", `{"message_id":"rc-m"}`, 409, "子会话不支持该操作"},
		{"running", "c-r", "u1", `{"message_id":"r1"}`, 409, "正在生成，请先停止"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "running" {
				token := f.rt.Register("c-r")
				defer f.rt.Unregister("c-r", token)
			}
			c, w := newFRContext(http.MethodPost, "/api/conversations/"+tc.convID+"/rewind", tc.convID, tc.userID, tc.body)
			h(c)
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d, body=%s", w.Code, tc.want, w.Body.String())
			}
			if tc.wantMsg != "" && !strings.Contains(w.Body.String(), tc.wantMsg) {
				t.Fatalf("body missing %q: %s", tc.wantMsg, w.Body.String())
			}
		})
	}
}

func TestUpdateConversationEphemeral_ForkChildren409(t *testing.T) {
	f := setupFRCtrl(t)
	f.seedConv(model.Conversation{ID: "src", UserID: "u1", Title: "源"})
	parent := "src"
	f.seedConv(model.Conversation{ID: "child", UserID: "u1", Title: "fork 子会话", ForkedFromConvID: &parent})
	f.seedConv(model.Conversation{ID: "default-conv", UserID: "u1", Title: "默认", IsDefault: true})
	h := updateConversationEphemeral(f.convRepo, nil)

	c, w := newFRContext(http.MethodPatch, "/api/conversations/src/ephemeral", "src", "u1", `{"ephemeral":true}`)
	h(c)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "该会话已有分叉，不能切换为无痕") {
		t.Fatalf("fork source ephemeral should 409 中文: %d %s", w.Code, w.Body.String())
	}
	// 归档源仍阻止切无痕（ErrHasForkChildren 优先于 404）
	if err := f.convRepo.SoftDelete(context.Background(), "src"); err != nil {
		t.Fatal(err)
	}
	c, w = newFRContext(http.MethodPatch, "/api/conversations/src/ephemeral", "src", "u1", `{"ephemeral":true}`)
	h(c)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "该会话已有分叉，不能切换为无痕") {
		t.Fatalf("archived fork source ephemeral should 409 中文: %d %s", w.Code, w.Body.String())
	}
	// 默认会话 400
	c, w = newFRContext(http.MethodPatch, "/api/conversations/default-conv/ephemeral", "default-conv", "u1", `{"ephemeral":true}`)
	h(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("default conversation ephemeral should 400: %d %s", w.Code, w.Body.String())
	}
	// fork 子会话自身可切无痕
	c, w = newFRContext(http.MethodPatch, "/api/conversations/child/ephemeral", "child", "u1", `{"ephemeral":true}`)
	h(c)
	if w.Code != http.StatusOK {
		t.Fatalf("fork child ephemeral should 200: %d %s", w.Code, w.Body.String())
	}
	// 非法请求体 400
	c, w = newFRContext(http.MethodPatch, "/api/conversations/child/ephemeral", "child", "u1", `{`)
	h(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid body should 400: %d %s", w.Code, w.Body.String())
	}
}

func validCompactSummary() string {
	var b strings.Builder
	for _, h := range []string{"## Objective", "## Requirements", "## Decisions", "## Work State", "## Next Move", "## Relevant Files", "## Important Context"} {
		b.WriteString(h + "\n内容\n")
	}
	return b.String()
}

func TestCompactConversationHandler_Stale409AndInactive404(t *testing.T) {
	base := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	long := strings.Repeat("长内容", 80)
	newMsgs := func() []model.Message {
		return []model.Message{
			{ID: "u1", Role: "user", Content: "旧问题 " + long, CreatedAt: base},
			{ID: "a1", Role: "assistant", Content: "旧回答 " + long, CreatedAt: base.Add(time.Second)},
			{ID: "u2", Role: "user", Content: "新问题 " + long, CreatedAt: base.Add(2 * time.Second)},
			{ID: "a2", Role: "assistant", Content: "新回答 " + long, CreatedAt: base.Add(3 * time.Second)},
		}
	}
	t.Run("boundary stale 409", func(t *testing.T) {
		mock := &compactCtrlLLM{}
		orch, convRepo, _, runtime, db := setupCompactCtrl(t, mock, "c-stale", newMsgs()...)
		mock.reply = func(*llm.ChatRequest) (llm.Message, error) {
			// 压缩摘要期间 through 消息被 rewind 隐藏
			if err := db.Model(&model.Message{}).Where("id = ?", "a2").Update("status", model.MsgStatusDeleted).Error; err != nil {
				return llm.Message{}, err
			}
			return llm.Message{Content: validCompactSummary()}, nil
		}
		h := compactConversation(orch, convRepo, nil, runtime)
		c, w := newCompactRequest(t, http.MethodPost, "/api/conversations/c-stale/compact", "c-stale", "u1", "")
		h(c)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "会话内容已变化，请重新压缩") {
			t.Fatalf("stale compact should 409, got %d %s", w.Code, w.Body.String())
		}
	})
	t.Run("conversation inactive 404", func(t *testing.T) {
		mock := &compactCtrlLLM{}
		orch, convRepo, _, runtime, db := setupCompactCtrl(t, mock, "c-inactive", newMsgs()...)
		mock.reply = func(*llm.ChatRequest) (llm.Message, error) {
			if err := db.Model(&model.Conversation{}).Where("id = ?", "c-inactive").Update("is_deleted", true).Error; err != nil {
				return llm.Message{}, err
			}
			return llm.Message{Content: validCompactSummary()}, nil
		}
		h := compactConversation(orch, convRepo, nil, runtime)
		c, w := newCompactRequest(t, http.MethodPost, "/api/conversations/c-inactive/compact", "c-inactive", "u1", "")
		h(c)
		if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "conversation not found") {
			t.Fatalf("inactive compact should 404, got %d %s", w.Code, w.Body.String())
		}
	})
}
