package agent

import (
	"encoding/json"
	"strings"
	"testing"

	"xhan-helper/internal/model"
)

func htmlResultPage(html string) string {
	b, _ := json.Marshal(map[string]any{
		"success": true,
		"data": map[string]any{
			"artifact_id": "a1",
			"title":       "10.18 手账",
			"summary":     "一天的时间线手账",
			"html":        html,
		},
	})
	return string(b)
}

func TestStubToolResultForHistory(t *testing.T) {
	fullPage := htmlResultPage(strings.Repeat("<p>正文</p>", 500)) // ~5KB
	outline := `{"success":true,"data":{"artifact_id":"a1","blocks":[{"nid":"t1"}]}}`
	bigSearch := `{"success":true,"data":{"items":["` + strings.Repeat("结", 20000) + `"]}}`
	bigBlock := `{"success":true,"data":{"nid":"e5","hash":"abc","inner":"` + strings.Repeat("块", 1500) + `","outer":"<div>` + strings.Repeat("块", 1500) + `</div>"}}`
	smallBlock := `{"success":true,"data":{"nid":"e1","hash":"abc","inner":"42","outer":"<div class=\"kval\">42</div>"}}`

	cases := []struct {
		name     string
		content  string
		tool     string
		maxChars int
		wantSame bool
		check    func(t *testing.T, out string)
	}{
		{
			name: "html_full_不看大小一律换掉", content: fullPage, tool: "html__get", maxChars: 20000,
			check: func(t *testing.T, out string) {
				var v map[string]any
				if err := json.Unmarshal([]byte(out), &v); err != nil {
					t.Fatalf("stub 应是合法 JSON: %v", err)
				}
				if v["html_omitted"] != true {
					t.Fatalf("应带 html_omitted: %s", out)
				}
				if _, ok := v["html"]; ok {
					t.Fatal("stub 不该带正文")
				}
				if v["artifact_id"] != "a1" || v["title"] != "10.18 手账" {
					t.Fatalf("应保留认出是哪一页的字段: %s", out)
				}
				if _, ok := v["page_bytes"].(float64); !ok {
					t.Fatalf("应带 page_bytes: %s", out)
				}
				if !strings.Contains(v["hint"].(string), "html.patch") || !strings.Contains(v["hint"].(string), "insert") {
					t.Fatalf("hint 要指向 outline + patch（含 insert/remove）: %s", out)
				}
			},
		},
		{
			name: "html_outline_原样", content: outline, tool: "html__get", maxChars: 20000, wantSame: true,
		},
		{
			name: "html_block_大块换stub", content: bigBlock, tool: "html__get", maxChars: 20000,
			check: func(t *testing.T, out string) {
				var v map[string]any
				if err := json.Unmarshal([]byte(out), &v); err != nil {
					t.Fatalf("stub 应是合法 JSON: %v", err)
				}
				if v["block_omitted"] != true || v["nid"] != "e5" {
					t.Fatalf("应带 block_omitted + nid: %s", out)
				}
				if _, ok := v["inner"]; ok {
					t.Fatal("stub 不该带 inner")
				}
				if _, ok := v["outer"]; ok {
					t.Fatal("stub 不该带 outer")
				}
				if !strings.Contains(v["hint"].(string), "view=\"block\"") {
					t.Fatalf("hint 要告诉模型重新 get block: %s", out)
				}
			},
		},
		{
			name: "html_block_小块原样", content: smallBlock, tool: "html__get", maxChars: 20000, wantSame: true,
		},
		{
			name: "超预算_通用stub", content: bigSearch, tool: "message_search__search_by_range", maxChars: 20000,
			check: func(t *testing.T, out string) {
				var v map[string]any
				if err := json.Unmarshal([]byte(out), &v); err != nil {
					t.Fatalf("stub 应是合法 JSON: %v", err)
				}
				if v["omitted"] != true || v["tool"] != "message_search__search_by_range" {
					t.Fatalf("通用 stub 应标 omitted 与工具名: %s", out)
				}
				if strings.Contains(out, "结结结") {
					t.Fatal("不该留残片")
				}
				if !strings.Contains(v["hint"].(string), "message_search__search_by_range") {
					t.Fatalf("hint 要告诉模型怎么重新拿: %s", out)
				}
			},
		},
		{
			name: "小结果_原样", content: `{"success":true,"data":{"ok":1}}`, tool: "note__get", maxChars: 20000, wantSame: true,
		},
		{
			// data.html 是 null：不是整页结果，不该只凭「键存在」就换 stub
			name: "html为null不算命中", content: `{"success":true,"data":{"html":null}}`, tool: "html__get", maxChars: 20000, wantSame: true,
		},
		{
			name: "下发_maxChars为0_不走大小兜底", content: bigSearch, tool: "message_search__search_by_range", maxChars: 0, wantSame: true,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, replaced := StubToolResultForHistory(c.content, c.tool, c.maxChars)
			if c.wantSame {
				if replaced || out != c.content {
					t.Fatalf("应原样返回，实际 replaced=%v out=%.80s", replaced, out)
				}
				return
			}
			if !replaced {
				t.Fatalf("应换 stub，实际原样返回 %.80s", out)
			}
			c.check(t, out)
		})
	}
}

// 历史回放不做 replay stub / 截断：落库原字节原样送模型（首次发送前已由 ProjectionWrapper 换 stub，
// 超预算结果已由默认投影转成 raw_contents 指针）。UI 下发仍走 StubToolResultForHistory。
func TestBuildMessagesForFlash_ReplaysToolResultVerbatim(t *testing.T) {
	page := strings.Repeat("<p>正文</p>", 500)
	tcs := `[{"id":"call_1","type":"function","function":{"name":"html__get","arguments":"{}"}}]`
	original := htmlResultPage(page)
	history := []model.Message{
		{ID: "a", Role: "user", Content: "把第三段改一下"},
		{ID: "b", Role: "assistant", Content: "", ToolCallsJSON: &tcs},
		{ID: "c", Role: "tool", Content: original, ToolCallID: strPtr("call_1")},
	}

	msgs := BuildMessagesForFlash(history, true)
	if len(msgs) != 3 {
		t.Fatalf("消息数 %d", len(msgs))
	}
	if msgs[2].Role != "tool" || msgs[2].ToolCallID != "call_1" {
		t.Fatalf("原生 FC 结构不能变: %+v", msgs[2])
	}
	if msgs[2].Content != original {
		t.Fatalf("历史重放应保留原字节（不再换 stub）: %.120s", msgs[2].Content)
	}
}

func TestBuildMessagesForFlash_OrphanToolPreserved(t *testing.T) {
	content := strings.Repeat("x", 3000)
	history := []model.Message{
		{ID: "c", Role: "tool", Content: content, ToolCallID: strPtr("call_missing")},
	}
	msgs := BuildMessagesForFlash(history, true)
	if msgs[0].Content != content {
		t.Fatalf("孤儿 tool 行也应原样保留（不再按大小截断）: %.80s", msgs[0].Content)
	}
}

func TestBuildMessagesForFlash_MultipleToolCallsOutOfOrder(t *testing.T) {
	tcs := `[{"id":"call_html","function":{"name":"html__get","arguments":"{}"}},` +
		`{"id":"call_note","function":{"name":"note__get","arguments":"{}"}}]`
	note := `{"success":true,"data":{"id":"n1","content":"笔记正文"}}`
	page := htmlResultPage(strings.Repeat("<p>正文</p>", 500))
	history := []model.Message{
		{ID: "a", Role: "assistant", ToolCallsJSON: &tcs},
		{ID: "b", Role: "tool", Content: note, ToolCallID: strPtr("call_note")},
		{ID: "c", Role: "tool", Content: page, ToolCallID: strPtr("call_html")},
	}
	msgs := BuildMessagesForFlash(history, true)

	if msgs[2].Content != page {
		t.Fatalf("按 id 顺序重放原字节，实际 %.80s", msgs[2].Content)
	}
	if msgs[1].Content != note {
		t.Fatalf("另一个工具的结果不该被动: %.80s", msgs[1].Content)
	}
}

// strPtr 测试用字符串指针。
func strPtr(s string) *string { return &s }
