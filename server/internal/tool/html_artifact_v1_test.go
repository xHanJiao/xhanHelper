package tool

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"xhan-helper/internal/model"
)

const longBody = `<p>正文段落，长度要够一个完整页面（内联校验要求至少 200 字节，这里纯粹是为了过闸）。正文段落，长度要够一个完整页面。</p>`

func TestV1CreateAllowsInlineScriptAndControls(t *testing.T) {
	tl, db, _, cleanup := setupArtifactTool(t)
	defer cleanup()
	ec := &ExecuteContext{Ctx: context.Background(), UserID: "u1", ConvID: "c1", TurnID: "turn-v1"}
	page := `<html><head><style>.x{color:red}</style></head><body><h1>交互页</h1>` + longBody +
		`<button type="button" onclick="window.__n=(window.__n||0)+1">点我</button><input type="text" name="q">` +
		`<script>document.addEventListener('click', function(){ window.__ok = 1; });</script></body></html>`
	res := tl.Execute(ec, "create", artArgs("交互", "带脚本", page))
	if !res.Success {
		t.Fatalf("create failed: %s", res.Error)
	}
	id := artifactIDFrom(t, res)
	var got model.Artifact
	if err := db.First(&got, "id = ?", id).Error; err != nil {
		t.Fatal(err)
	}
	if got.PolicyVersion != 1 {
		t.Fatalf("新页面 policy_version 应为 1，实际 %d", got.PolicyVersion)
	}
	for _, want := range []string{`onclick="window.__n=(window.__n||0)+1"`, `<input type="text" name="q"/>`, "document.addEventListener('click'", "data-xh-policy-guard"} {
		if !strings.Contains(got.HTML, want) {
			t.Errorf("v1 canonical 应包含 %q", want)
		}
	}
	if !strings.Contains(got.SourceHTML, "document.addEventListener('click'") {
		t.Error("source_html 应保存原文")
	}
}

func TestV0PagePatchAndRevisionStayV0(t *testing.T) {
	tl, db, _, cleanup := setupArtifactTool(t)
	defer cleanup()
	ec := &ExecuteContext{Ctx: context.Background(), UserID: "u1", ConvID: "c1", TurnID: "turn-v0"}
	legacyHTML := `<html><head><style>h1{color:#333}</style></head><body><h1>老页</h1>` + longBody + `<p>第二段</p></body></html>`
	legacySource := `<html><head><style>h1{color:#333}</style></head><body><h1>老页</h1>` + longBody + `<script>legacy_evil()</script><p>第二段</p></body></html>`
	if err := db.Create(&model.Artifact{
		ID: "legacy1", UserID: "u1", ConversationID: "c1", Title: "老页", Summary: "老摘要", Tags: "旧",
		HTML: legacyHTML, SourceHTML: legacySource, PolicyVersion: 0,
	}).Error; err != nil {
		t.Fatal(err)
	}
	// 只改元数据：保持 v0，HTML 不变
	res := tl.Execute(ec, "patch", mustJSON(t, map[string]any{"artifact_id": "legacy1", "title": "新标题"}))
	if !res.Success {
		t.Fatalf("meta patch: %s", res.Error)
	}
	var got model.Artifact
	db.First(&got, "id = ?", "legacy1")
	if got.PolicyVersion != 0 || got.Title != "新标题" || got.HTML != legacyHTML {
		t.Fatalf("meta patch 不应改策略/正文: pv=%d title=%s", got.PolicyVersion, got.Title)
	}
	// 改文字：v0 重新走旧清洗；source_html 里的旧脚本绝不复活到 HTML
	blocks := tl.Execute(ec, "get", mustJSON(t, map[string]string{"artifact_id": "legacy1", "view": "outline"}))
	if !blocks.Success {
		t.Fatalf("outline failed: %s", blocks.Error)
	}
	var outline struct {
		Blocks []struct {
			NID  string `json:"nid"`
			Hash string `json:"hash"`
			Text string `json:"text"`
		} `json:"blocks"`
	}
	if err := json.Unmarshal(blocks.Data, &outline); err != nil {
		t.Fatal(err)
	}
	if len(outline.Blocks) == 0 {
		t.Fatal("outline 为空")
	}
	res = tl.Execute(ec, "patch", mustJSON(t, map[string]any{
		"artifact_id": "legacy1",
		"ops":         []map[string]string{{"nid": outline.Blocks[0].NID, "hash": outline.Blocks[0].Hash, "text": "改后的标题"}},
	}))
	if !res.Success {
		t.Fatalf("v0 patch text: %s", res.Error)
	}
	db.First(&got, "id = ?", "legacy1")
	if got.PolicyVersion != 0 {
		t.Fatalf("v0 patch 不应升级策略: %d", got.PolicyVersion)
	}
	if strings.Contains(got.HTML, "legacy_evil") || strings.Contains(got.HTML, "<script") {
		t.Fatalf("v0 source 里的脚本不得复活到 HTML: %s", got.HTML)
	}
	if !strings.Contains(got.HTML, "改后的标题") {
		t.Fatalf("patch 结果未生效: %s", got.HTML)
	}

	// v0 片段插入 input/script 被拒
	t1 := outline.Blocks[0]
	for _, frag := range []string{`<input type="text">`, `<script>x()</script>`, `<button>b</button>`} {
		pres := tl.Execute(ec, "patch", mustJSON(t, map[string]any{
			"artifact_id": "legacy1",
			"insert":      []map[string]string{{"after": t1.NID, "hash": t1.Hash, "html": frag}},
		}))
		if pres.Success {
			t.Errorf("v0 插入 %s 应被拒绝", frag)
		}
	}

	// v0 整页改版（create 带 artifact_id）：保持 v0，script 被清掉
	revPage := `<html><head></head><body><h1>改版</h1>` + longBody + `<script>new_evil()</script><input type="text"><button>b</button></body></html>`
	res = tl.Execute(ec, "create", reviseArgs("改版", "改版摘要", revPage, "legacy1"))
	if !res.Success {
		t.Fatalf("v0 revise: %s", res.Error)
	}
	db.First(&got, "id = ?", "legacy1")
	if got.PolicyVersion != 0 {
		t.Fatalf("v0 整页改版应保持 v0，实际 %d", got.PolicyVersion)
	}
	if strings.Contains(got.HTML, "new_evil") || strings.Contains(got.HTML, "<script") || strings.Contains(got.HTML, "<input") {
		t.Fatalf("v0 改版应被旧清洗器清掉脚本/控件: %s", got.HTML)
	}
}

func TestV1PatchScriptAndControlFragments(t *testing.T) {
	tl, db, _, cleanup := setupArtifactTool(t)
	defer cleanup()
	ec := &ExecuteContext{Ctx: context.Background(), UserID: "u1", ConvID: "c1", TurnID: "turn-v1p"}
	res := tl.Execute(ec, "create", artArgs("页", "摘要", samplePage))
	if !res.Success {
		t.Fatalf("seed: %s", res.Error)
	}
	id := artifactIDFrom(t, res)
	outlineRes := tl.Execute(ec, "get", mustJSON(t, map[string]string{"artifact_id": id, "view": "outline"}))
	var outline struct {
		Blocks []struct {
			NID  string `json:"nid"`
			Hash string `json:"hash"`
		} `json:"blocks"`
	}
	if err := json.Unmarshal(outlineRes.Data, &outline); err != nil || len(outline.Blocks) == 0 {
		t.Fatalf("outline: %v", err)
	}
	t1 := outline.Blocks[0]
	// v1 insert 脚本 + 控件
	res = tl.Execute(ec, "patch", mustJSON(t, map[string]any{
		"artifact_id": id,
		"insert": []map[string]string{{
			"after": t1.NID, "hash": t1.Hash,
			"html": `<div><button type="button" onclick="window.__b=1">B</button><input type="text" name="q"><script>window.__s=1</script></div>`,
		}},
	}))
	if !res.Success {
		t.Fatalf("v1 insert failed: %s", res.Error)
	}
	var got model.Artifact
	db.First(&got, "id = ?", id)
	if got.PolicyVersion != 1 {
		t.Fatalf("pv = %d", got.PolicyVersion)
	}
	for _, want := range []string{`onclick="window.__b=1"`, `<input type="text" name="q"/>`, `<script>window.__s=1</script>`} {
		if !strings.Contains(got.HTML, want) {
			t.Errorf("v1 patch 后 HTML 应包含 %q", want)
		}
	}
	// v1 片段仍拒 iframe
	res = tl.Execute(ec, "patch", mustJSON(t, map[string]any{
		"artifact_id": id,
		"insert":      []map[string]string{{"after": t1.NID, "hash": t1.Hash, "html": `<iframe src="https://evil"></iframe>`}},
	}))
	if res.Success {
		t.Fatal("v1 插入 iframe 应拒绝")
	}
}
