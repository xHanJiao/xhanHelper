package retrieval

import (
	"strings"
	"testing"
	"time"

	"xhan-helper/internal/model"
)

func TestEntityMetaSatisfiesPacketMeta(t *testing.T) {
	var _ PacketMeta = EntityMeta{}
}

func TestHistoryMetaSatisfiesPacketMeta(t *testing.T) {
	var _ PacketMeta = HistoryMeta{}
}

func TestEntityMetaFields(t *testing.T) {
	m := EntityMeta{
		Content:   "昨夜睡得好",
		Topic:     "睡眠",
		CreatedAt: time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC),
	}
	if m.Content != "昨夜睡得好" {
		t.Error("Content mismatch")
	}
	if m.Topic != "睡眠" {
		t.Error("Topic mismatch")
	}
	if m.CreatedAt.Year() != 2026 {
		t.Error("Year mismatch")
	}
	if m.CreatedAt.Month() != 1 {
		t.Error("Month mismatch")
	}
}

func TestHistoryMetaMessages(t *testing.T) {
	m := HistoryMeta{
		Messages: nil,
	}
	if m.Messages != nil {
		t.Error("nil messages should be nil")
	}

	m2 := HistoryMeta{
		Messages: []*model.Message{},
	}
	if len(m2.Messages) != 0 {
		t.Error("empty messages should have len 0")
	}
}

func TestSummaryMetaDescriptionAndFallbackDesc(t *testing.T) {
	var _ PacketMeta = SummaryMeta{}
	m := SummaryMeta{}
	if m.Description != "" {
		t.Fatalf("default Description should be empty (fallback to DescSummary), got %q", m.Description)
	}
	if DescFallbackSummary == DescSummary {
		t.Fatal("fallback description must differ from DescSummary")
	}
	for _, want := range []string{"本会话", "更早对话", "存量", "导航级", "可能已过时", "用户最新陈述"} {
		if !strings.Contains(DescFallbackSummary, want) {
			t.Errorf("DescFallbackSummary missing %q: %s", want, DescFallbackSummary)
		}
	}
	for _, forbidden := range []string{"所有会话", "最近几天", "get_summary"} {
		if strings.Contains(DescFallbackSummary, forbidden) {
			t.Errorf("DescFallbackSummary must not contain misleading %q: %s", forbidden, DescFallbackSummary)
		}
	}
	// 原 DescSummary 保持不变（unified_search 依赖其文案）
	for _, want := range []string{"所有会话", "get_summary"} {
		if !strings.Contains(DescSummary, want) {
			t.Errorf("DescSummary should keep existing wording %q", want)
		}
	}
}
