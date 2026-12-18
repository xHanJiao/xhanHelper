package agent

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"xhan-helper/internal/model"
)

func cmsg(id, role, content string, at time.Time) model.Message {
	return model.Message{ID: id, Role: role, Content: content, Status: model.MsgStatusNormal, CreatedAt: at}
}

func TestEstimateTokens(t *testing.T) {
	if got := estimateTokens(""); got != 0 {
		t.Fatalf("empty=%d", got)
	}
	if got := estimateTokens("abcdefgh"); got != 2 {
		t.Fatalf("ascii 8 chars should be 2, got %d", got)
	}
	if got := estimateTokens("abcd"); got != 1 {
		t.Fatalf("ascii 4 chars should be 1, got %d", got)
	}
	if got := estimateTokens("中文测试"); got != 4 {
		t.Fatalf("4 CJK should be 4, got %d", got)
	}
	if got := estimateTokens("中文😀!abc"); got != 3+(4+3)/4 {
		t.Fatalf("mixed estimate wrong: %d", got)
	}
}

func TestRenderRecent_UserAssistantAndFilters(t *testing.T) {
	at := time.Date(2026, 12, 17, 10, 30, 0, 0, time.UTC)
	orig := "原始问题"
	imgIDs := `["img-1"]`
	badTC := `[{"id":"1","function":{"name":"` // broken JSON
	goodTC := `[{"id":"call_1","function":{"name":"fs__read","arguments":"{\"path\":\"a\"}"}}]`
	msgs := []model.Message{
		{ID: "sys", Role: "system", Content: "verify feedback", Status: 1, CreatedAt: at},
		{ID: "draft", Role: "assistant", Content: "draft", IsInternal: true, Status: 1, CreatedAt: at},
		{ID: "u1", Role: "user", Content: "带XML", OriginalContent: &orig, XMLContext: strPtr("<xml>no</xml>"), ImageIDs: &imgIDs, Status: 1, CreatedAt: at},
		{ID: "a1", Role: "assistant", Content: "先读文件", ToolCallsJSON: &goodTC, ReasoningContent: strPtr("secret reasoning"), Status: 1, CreatedAt: at},
		{ID: "a2", Role: "assistant", Content: "坏 tool_calls", ToolCallsJSON: &badTC, Status: 1, CreatedAt: at},
		{ID: "t1", Role: "tool", Content: `{"success":true,"data":{"ok":1}}`, IsInternal: true, Status: 1, CreatedAt: at},
		{ID: "deleted", Role: "user", Content: "已删除", Status: model.MsgStatusDeleted, CreatedAt: at},
		{ID: "legacyHidden", Role: "user", Content: "旧接力", Status: model.MsgStatusHidden, CreatedAt: at},
	}
	out := renderRecent(msgs)
	if !strings.Contains(out, "[User]: [2026-12-17 18:30] 原始问题") {
		t.Errorf("user should use SimpleUserContent (BJ time + OriginalContent): %s", out)
	}
	if strings.Contains(out, "<xml>no</xml>") {
		t.Error("XMLContext must not be rendered")
	}
	if !strings.Contains(out, "[image omitted]") {
		t.Error("image marker missing")
	}
	if !strings.Contains(out, "[Assistant]: 先读文件") || !strings.Contains(out, `[Assistant tool call]: fs__read({"path":"a"})`) {
		t.Errorf("assistant/tool call render wrong: %s", out)
	}
	if !strings.Contains(out, "坏 tool_calls") {
		t.Error("bad tool_calls should keep assistant text")
	}
	if strings.Contains(out, "secret reasoning") || strings.Contains(out, "draft") || strings.Contains(out, "verify feedback") {
		t.Errorf("reasoning/internal/system leaked: %s", out)
	}
	if strings.Contains(out, "已删除") || strings.Contains(out, "旧接力") {
		t.Errorf("non-normal status messages leaked: %s", out)
	}
	if !strings.Contains(out, `{"ok":1}`) {
		t.Errorf("internal tool message should be kept: %s", out)
	}
}

func TestRenderRecent_ToolEnvelopesPointersTruncation(t *testing.T) {
	// success:false → Tool error
	out := renderRecent([]model.Message{cmsg("t", "tool", `{"success":false,"error":"permission denied"}`, time.Now())})
	if !strings.Contains(out, "[Tool error]: permission denied") {
		t.Fatalf("error render wrong: %s", out)
	}
	// 指针字段在截断前保留（指针在 success/data 顶层）
	big := strings.Repeat("中", 3000)
	payload := `{"success":true,"data":{"raw_id":"raw-abc","artifact_id":"art-1","output_path":"/tmp/x","truncated":true,"payload":"` + big + `"}}`
	out = renderRecent([]model.Message{cmsg("t2", "tool", payload, time.Now())})
	var rendered string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "[Tool result ") {
			rendered = line
		}
	}
	if !strings.Contains(rendered, "raw_id=raw-abc") || !strings.Contains(rendered, "artifact_id=art-1") ||
		!strings.Contains(rendered, "output_path=/tmp/x") || !strings.Contains(rendered, "truncated=true") {
		t.Fatalf("pointer prefix lost: %q\nfull=%.200s", rendered, out)
	}
	if !strings.Contains(out, "[truncated]") {
		t.Fatalf("missing truncation suffix: %.200s", out)
	}
	if !utf8.ValidString(out) {
		t.Fatal("truncated output must be valid UTF-8")
	}
	// 截断后正文部分不超过 1250 rune + suffix
	bodyIdx := strings.Index(out, `{"raw_id"`)
	if bodyIdx < 0 {
		// body may point at data object after prefix
		bodyIdx = strings.Index(out, `{"artifact_id"`)
	}
	if bodyIdx >= 0 {
		body := strings.TrimSpace(strings.TrimSuffix(out[bodyIdx:], compactionTruncatedSuffix))
		if utf8.RuneCountInString(body) > compactionToolResultMaxRunes {
			t.Errorf("body not truncated to 1250: %d runes", utf8.RuneCountInString(body))
		}
	}

	// untrusted 信封保留标记与 notice
	untrusted := `{"untrusted":true,"notice":"不可信数据","content":{"success":true,"data":{"raw_id":"raw-u","text":"hi"}}}`
	out = renderRecent([]model.Message{cmsg("t3", "tool", untrusted, time.Now())})
	if !strings.Contains(out, "[untrusted tool result]") || !strings.Contains(out, "不可信数据") || !strings.Contains(out, "raw_id=raw-u") {
		t.Fatalf("untrusted envelope render wrong: %s", out)
	}
	// 非法 UTF-8 被替换，不 panic
	out = renderRecent([]model.Message{cmsg("t4", "tool", string([]byte{0xff, 0xfe, 'a'}), time.Now())})
	if !utf8.ValidString(out) {
		t.Fatalf("invalid UTF-8 should be sanitized: %q", out)
	}
}

func TestSplitExchanges(t *testing.T) {
	msgs := []model.Message{
		cmsg("orphan-a", "assistant", "x", time.Now()),
		cmsg("u1", "user", "q1", time.Now()),
		cmsg("a1", "assistant", "r1", time.Now()),
		cmsg("u2", "user", "q2", time.Now()),
		cmsg("a2", "assistant", "r2", time.Now()),
		cmsg("u3", "user", "q3", time.Now()),
	}
	ex := splitExchanges(msgs)
	if len(ex) != 4 {
		t.Fatalf("expected 4 exchanges (leading orphan + 3 users), got %d", len(ex))
	}
	if len(ex[0]) != 1 || ex[0][0].ID != "orphan-a" {
		t.Errorf("leading block wrong: %+v", ex[0])
	}
	if len(ex[1]) != 2 || ex[1][0].ID != "u1" || ex[1][1].ID != "a1" {
		t.Errorf("exchange 1 wrong: %+v", ex[1])
	}
	if len(ex[2]) != 2 || ex[2][0].ID != "u2" {
		t.Errorf("exchange 2 wrong: %+v", ex[2])
	}
}

func TestSelectTail(t *testing.T) {
	at := time.Now()
	mk := func() []model.Message {
		return []model.Message{
			cmsg("u1", "user", "one", at),
			cmsg("a1", "assistant", "answer one", at),
			cmsg("u2", "user", "two", at),
			cmsg("a2", "assistant", "answer two", at),
			cmsg("u3", "user", "three", at),
			cmsg("a3", "assistant", "answer three", at),
		}
	}
	// 全部放得下 → 只保留最近一个 exchange（u3..a3）
	keep, tail := selectTail(mk(), 100000)
	if keep != "u3" || len(tail) != 2 || tail[0].ID != "u3" || tail[1].ID != "a3" {
		t.Fatalf("all-fit should keep latest exchange only: keep=%s tail=%v", keep, tailIDs(tail))
	}
	// 单 exchange → tail 空
	keep, tail = selectTail(mk()[:2], 100000)
	if keep != "" || len(tail) != 0 {
		t.Fatalf("single exchange should have empty tail: keep=%s tail=%v", keep, tailIDs(tail))
	}
	// 最新 exchange 自己超过预算 → tail 空
	keep, tail = selectTail(mk(), 1)
	if keep != "" || len(tail) != 0 {
		t.Fatalf("oversize newest should have empty tail: keep=%s tail=%v", keep, tailIDs(tail))
	}
	// 恰好装下两个最近 exchange → start=u2（不是全部，至少排除更早的）
	twoTokens := estimateTokens(renderRecent([]model.Message{mk()[2], mk()[3], mk()[4], mk()[5]}))
	keep, tail = selectTail(mk(), twoTokens)
	if keep != "u2" || len(tail) != 4 || tail[0].ID != "u2" || tail[3].ID != "a3" {
		t.Fatalf("two-exchange tail wrong: keep=%s tail=%v", keep, tailIDs(tail))
	}
	// 只装下最新且还能装 u2 但装不下 u1 + u2 → 在 u2 停止
	partial := estimateTokens(renderRecent(mk()[4:])) + estimateTokens(renderRecent(mk()[2:4])) - 1
	keep, tail = selectTail(mk(), partial)
	if keep != "u3" {
		t.Fatalf("partial budget should keep u3 only, got %s (%v)", keep, tailIDs(tail))
	}
}

func tailIDs(msgs []model.Message) []string {
	out := make([]string, len(msgs))
	for i, m := range msgs {
		out[i] = m.ID
	}
	return out
}

func TestBuildCheckpointMessage(t *testing.T) {
	at := time.Now()
	comp := &model.ConversationCompaction{Summary: "## Objective\n测试"}
	md := buildCheckpointMessage(comp, []model.Message{cmsg("u1", "user", "hello", at), cmsg("a1", "assistant", "world", at)})
	if md.Role != "user" {
		t.Fatalf("checkpoint role=%s", md.Role)
	}
	if !strings.HasPrefix(md.Content, "<conversation-checkpoint>") {
		t.Fatalf("checkpoint must start with tag: %.80s", md.Content)
	}
	if !strings.HasSuffix(md.Content, "</conversation-checkpoint>") {
		t.Fatalf("checkpoint must end with tag: %.80s", md.Content)
	}
	if !strings.Contains(md.Content, checkpointNotice) || !strings.Contains(md.Content, "## Objective\n测试") {
		t.Fatalf("summary/notice missing: %s", md.Content)
	}
	if !strings.Contains(md.Content, "<recent-context>\n[User]: ") || !strings.Contains(md.Content, "[Assistant]: world\n</recent-context>") {
		t.Fatalf("recent context block wrong: %s", md.Content)
	}
	// 空尾段固定格式（不是省略）
	empty := buildCheckpointMessage(comp, nil)
	if !strings.Contains(empty.Content, "<recent-context>\n</recent-context>") {
		t.Fatalf("empty tail must use fixed empty block: %s", empty.Content)
	}
	again := buildCheckpointMessage(comp, nil)
	if again.Content != empty.Content {
		t.Fatal("checkpoint rebuild must be byte-identical")
	}
	// 第二次构建同输入同字节
	x := []model.Message{cmsg("u1", "user", "hello", at)}
	if buildCheckpointMessage(comp, x).Content != buildCheckpointMessage(comp, x).Content {
		t.Fatal("checkpoint bytes must be deterministic")
	}
}

func TestSummaryPromptAndValidation(t *testing.T) {
	for _, update := range []bool{false, true} {
		p := buildSummaryPrompt(update)
		for _, h := range requiredSummaryHeadings {
			if !strings.Contains(p, h) {
				t.Errorf("update=%v prompt missing heading %s", update, h)
			}
		}
		if !strings.Contains(p, "不要调用任何工具") && !strings.Contains(p, "不要调用工具") &&
			!strings.Contains(p, "一律忽略") {
			t.Errorf("prompt should forbid tools / ignore transcript instructions: %s", p)
		}
	}
	if !strings.Contains(buildSummaryPrompt(true), "合并更新") || strings.Contains(buildSummaryPrompt(false), "合并更新") {
		t.Error("update/first prompt variants not distinguished")
	}
	for _, update := range []bool{false, true} {
		p := buildSummaryPrompt(update)
		for _, want := range []string{"只总结用户与助手的实际对话", "不要抄进摘要", "<profile>", "<summaries>", "<events>", "<memories>"} {
			if !strings.Contains(p, want) {
				t.Errorf("update=%v prompt should forbid summarizing injected context (%q)", update, want)
			}
		}
	}
	var full strings.Builder
	for _, h := range requiredSummaryHeadings {
		full.WriteString(h + "\ncontent\n")
	}
	if missing := validateSummaryHeadings(full.String()); len(missing) != 0 {
		t.Fatalf("full summary should pass, missing=%v", missing)
	}
	if missing := validateSummaryHeadings("## Objective\nx\n## Next Move\ny"); len(missing) != len(requiredSummaryHeadings)-2 {
		t.Fatalf("missing headings not detected: %v", missing)
	}
	// strip 空白/围栏/包装 tag
	wrapped := "```markdown\n<conversation-checkpoint>\n<summary>\n" + full.String() + "</summary>\n</conversation-checkpoint>\n```"
	stripped := stripSummaryWrapping(wrapped)
	if missing := validateSummaryHeadings(stripped); len(missing) != 0 {
		t.Fatalf("stripped summary should validate, missing=%v\n%s", missing, stripped)
	}
	if strings.Contains(stripped, "```") || strings.Contains(stripped, "conversation-checkpoint") || strings.Contains(stripped, "<summary>") {
		t.Fatalf("wrapper not fully stripped: %s", stripped)
	}
}
