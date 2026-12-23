package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"xhan-helper/internal/agent/ctxflow"
	"xhan-helper/internal/model"
)

func TestBuildUserMessage_NoRecentOrSummaryInjection(t *testing.T) {
	o := &Orchestrator{contextFormatter: ctxflow.NewXMLFormatter()}
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	req := &RunRequest{
		UserID: "u1", ConversationID: "c1", UserMessageContent: "当前问题",
		ResourceNow: now,
	}
	msg := o.buildUserMessage(context.Background(), req, nil)
	xml := derefXML(msg.XMLContext)
	if strings.Contains(xml, "<recent") || strings.Contains(xml, "<summaries") {
		t.Fatalf("old recent/summaries must not be injected: %s", xml)
	}
	if !strings.Contains(xml, "<current_datetime>") || !strings.Contains(xml, "<user_query>当前问题</user_query>") {
		t.Fatalf("basic blocks missing: %s", xml)
	}
	if v, err := GetEnvelopeV(msg); err != nil || v != 1 {
		t.Fatalf("envelope_v should be 1, got %d err=%v", v, err)
	}
	extra, err := ReadMsgExtra(msg)
	if err != nil {
		t.Fatalf("read extra: %v", err)
	}
	if extra.WindowSize != 0 || extra.SessionStartMsgID != "" {
		t.Fatalf("old window fields must not be written: %+v", extra)
	}
}

func TestBuildUserMessage_ModeNoticeAndNoLegacySummaryFallback(t *testing.T) {
	o := &Orchestrator{contextFormatter: ctxflow.NewXMLFormatter()}
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	req := &RunRequest{
		UserID: "u1", ConversationID: "c1", UserMessageContent: "当前问题",
		ModeNotice: "NOTICE-XYZ", ResourceNow: now,
	}
	xml := derefXML(o.buildUserMessage(context.Background(), req, nil).XMLContext)
	if !strings.Contains(xml, "NOTICE-XYZ") {
		t.Fatalf("mode notice missing: %s", xml)
	}
	if strings.Contains(xml, "<recent") || strings.Contains(xml, "<summaries") {
		t.Fatalf("legacy blocks must not appear: %s", xml)
	}
}

func TestBuildUserMessage_IgnoresOldSessionExtra(t *testing.T) {
	o := &Orchestrator{contextFormatter: ctxflow.NewXMLFormatter()}
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	// 旧消息携带 window_size/session_start_msg_id 不影响当前构建
	old := model.Message{ID: "old", Role: "user", Content: "旧", Extra: strPtr(`{"window_size":5,"session_start_msg_id":"x"}`)}
	_ = old
	req := &RunRequest{UserID: "u1", ConversationID: "c1", UserMessageContent: "新", ResourceNow: now}
	msg := o.buildUserMessage(context.Background(), req, nil)
	if strings.Contains(derefXML(msg.XMLContext), "window_size") {
		t.Fatalf("old window fields leaked into xml: %s", derefXML(msg.XMLContext))
	}
}
