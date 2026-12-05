package model

import (
	"strings"
	"testing"
	"time"
)

func TestChunkEntityGetters(t *testing.T) {
	now := time.Now()
	note := Note{ID: "n", UserID: "u", Content: "c", Topic: "t", CreatedAt: now}
	if note.GetID() != "n" || note.GetUserID() != "u" || note.GetContent() != "c" || note.GetTopic() != "t" || !note.GetCreatedAt().Equal(now) {
		t.Fatalf("note getters = %+v", note)
	}
	mem := UserMemory{ID: "m", UserID: "u", MemoryValue: "v", Topic: "t", CreatedAt: now}
	if mem.GetID() != "m" || mem.GetUserID() != "u" || mem.GetContent() != "v" || mem.GetTopic() != "t" || !mem.GetCreatedAt().Equal(now) {
		t.Fatalf("memory getters = %+v", mem)
	}
	sum := ConversationSummary{ID: "s", UserID: "u", SummaryText: "txt", Topics: "tags", CreatedAt: now}
	if sum.GetID() != "s" || sum.GetUserID() != "u" || sum.GetContent() != "txt" || sum.GetTopic() != "tags" || !sum.GetCreatedAt().Equal(now) {
		t.Fatalf("summary getters = %+v", sum)
	}
}

func TestDelayedTaskMeta(t *testing.T) {
	var task DelayedTask
	if err := task.SetMeta(DelayedTaskMeta{ConvID: "c", LastMsgID: "m"}); err != nil {
		t.Fatalf("SetMeta: %v", err)
	}
	if !strings.Contains(task.TaskMeta, `"conv_id":"c"`) {
		t.Fatalf("TaskMeta = %q", task.TaskMeta)
	}
	meta, err := task.ParseMeta()
	if err != nil || meta.ConvID != "c" || meta.LastMsgID != "m" {
		t.Fatalf("ParseMeta = %+v %v", meta, err)
	}
	task.TaskMeta = "bad"
	if _, err := task.ParseMeta(); err == nil {
		t.Fatal("bad meta must fail")
	}
}
