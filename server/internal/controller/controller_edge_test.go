package controller

import (
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func TestUpdateEphemeral_DeletedConversation404(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newCtrlTestDB(t, &model.Conversation{})
	if err := db.Create(&model.Conversation{ID: "conv-deleted", UserID: "u1", IsDeleted: true}).Error; err != nil {
		t.Fatal(err)
	}
	called := false
	c, w := newCtrlContext(http.MethodPatch, "/api/conversations/conv-deleted/ephemeral", `{"ephemeral":true}`, gin.Params{{Key: "id", Value: "conv-deleted"}})
	updateConversationEphemeral(service.NewConversationRepo(db, service.NewConversationRuntime()), func(string, string) { called = true })(c)
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "conversation not found") {
		t.Fatalf("deleted conv PATCH should 404: status=%d body=%s", w.Code, w.Body.String())
	}
	if called {
		t.Fatal("deleted conv must not trigger idle scheduling")
	}
	var conv model.Conversation
	if err := db.Where("id = ?", "conv-deleted").First(&conv).Error; err != nil {
		t.Fatal(err)
	}
	if !conv.IsDeleted || strings.Contains(conv.Extra, "ephemeral") {
		t.Fatalf("deleted conv must not be revived: %+v", conv)
	}
}

func TestContextCompaction_ChatLoadHistoryError(t *testing.T) {
	h := newHistoryHarness(t, historyHarnessOpts{defaultReply: "不会走到回复"})
	convID := "c-load-history-error"
	h.seedConversation(convID)
	if err := h.db.Migrator().DropTable(&model.Message{}); err != nil {
		t.Fatalf("drop messages table: %v", err)
	}
	resp := h.postChat(convID, "触发加载历史失败")
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("LoadHistory error should 500, got %d body=%s", resp.StatusCode, resp.Body)
	}
	if !strings.Contains(resp.Body, "加载历史消息失败") {
		t.Fatalf("LoadHistory error body wrong: %s", resp.Body)
	}
}
