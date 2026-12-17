package llm

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func sseErrorServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"error\":{\"message\":\"maximum context length exceeded\"}}\n\n")
	}))
}

func collectStreamError(t *testing.T, events <-chan *StreamEvent) *StreamEvent {
	t.Helper()
	var errEvt *StreamEvent
	for evt := range events {
		if evt.Type == "error" {
			errEvt = evt
		}
		if evt.Type == "done" {
			t.Fatal("SSE error frame must not produce done event")
		}
	}
	return errEvt
}

func TestDeepSeekStream_ErrorFrame(t *testing.T) {
	srv := sseErrorServer(t)
	defer srv.Close()
	events, err := newFlashForServer(srv).Chat(context.Background(), &ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	evt := collectStreamError(t, events)
	if evt == nil || evt.Error != "maximum context length exceeded" {
		t.Fatalf("expected error event with provider message, got %+v", evt)
	}
	if !IsContextOverflowText(evt.Error) {
		t.Fatal("error frame should be classified as context overflow")
	}
}

func TestArkStream_ErrorFrame(t *testing.T) {
	srv := sseErrorServer(t)
	defer srv.Close()
	client := &ArkClient{baseURL: srv.URL, model: "m", httpClient: srv.Client()}
	events, err := client.Chat(context.Background(), &ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	evt := collectStreamError(t, events)
	if evt == nil || evt.Error != "maximum context length exceeded" {
		t.Fatalf("expected error event with provider message, got %+v", evt)
	}
}
