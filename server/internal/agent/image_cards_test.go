package agent

import (
	"encoding/json"
	"testing"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/tool"
)

func imageGenResult(t *testing.T, cards ...model.ImageCard) *tool.Result {
	t.Helper()
	b, err := json.Marshal(struct {
		ImageCards []model.ImageCard `json:"image_cards"`
	}{ImageCards: cards})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return &tool.Result{Success: true, Data: b}
}

func TestImageCardsFromResults(t *testing.T) {
	a := model.ImageCard{ID: "a", Ratio: "4:5", Resolution: "1K"}
	b := model.ImageCard{ID: "b", Ratio: "1:1", Resolution: "2K"}
	results := []toolExecResult{
		{result: imageGenResult(t, a), tc: tool.ToolCall{Tool: "image_gen", Function: "generate_image"}},
		{result: imageGenResult(t, b), tc: tool.ToolCall{Tool: "image_gen", Function: "edit_image"}},
		// 非生图工具、其它函数、失败结果、空 id：都不该收集
		{result: imageGenResult(t, model.ImageCard{ID: "c"}), tc: tool.ToolCall{Tool: "html", Function: "create"}},
		{result: imageGenResult(t, model.ImageCard{ID: "d"}), tc: tool.ToolCall{Tool: "image_gen", Function: "other"}},
		{result: &tool.Result{Success: false, Error: "x"}, tc: tool.ToolCall{Tool: "image_gen", Function: "generate_image"}},
		{result: imageGenResult(t, model.ImageCard{ID: ""}), tc: tool.ToolCall{Tool: "image_gen", Function: "generate_image"}},
	}
	got := imageCardsFromResults(results)
	if len(got) != 2 || got[0].ID != "a" || got[1].ID != "b" {
		t.Fatalf("cards = %+v", got)
	}
}

func TestMergeImageCardsKeepsOrderAndLatest(t *testing.T) {
	old := []model.ImageCard{{ID: "a", Width: 1}, {ID: "b", Width: 2}}
	add := []model.ImageCard{{ID: "b", Width: 20}, {ID: "c", Width: 3}, {ID: "a", Width: 10}}
	got := mergeImageCards(old, add)
	if len(got) != 3 {
		t.Fatalf("len = %d", len(got))
	}
	if got[0].ID != "a" || got[0].Width != 10 || got[1].ID != "b" || got[1].Width != 20 || got[2].ID != "c" {
		t.Errorf("merge result = %+v", got)
	}
}

func TestCompactImageCardRefs(t *testing.T) {
	refs := compactImageCardRefs([]model.ImageCard{{
		ID: "a", URL: "/api/images/a/file", Mime: "image/jpeg", Bytes: 10,
		Width: 1024, Height: 1280, Ratio: "4:5", Resolution: "1K", Available: true,
	}})
	if len(refs) != 1 {
		t.Fatalf("len = %d", len(refs))
	}
	if refs[0].ID != "a" || refs[0].Width != 1024 || refs[0].Height != 1280 ||
		refs[0].Ratio != "4:5" || refs[0].Resolution != "1K" {
		t.Errorf("ref = %+v", refs[0])
	}
	b, err := json.Marshal(refs[0])
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var payload map[string]interface{}
	if err := json.Unmarshal(b, &payload); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, k := range []string{"url", "mime", "bytes", "available"} {
		if _, ok := payload[k]; ok {
			t.Errorf("compact ref should not contain %q: %s", k, b)
		}
	}
}

func TestEmitDoneIncludesImageCards(t *testing.T) {
	ch := make(chan *llm.StreamEvent, 1)
	o := &Orchestrator{}
	cards := []model.ImageCard{{ID: "a", Ratio: "4:5", Resolution: "1K"}}
	o.emitDone(ch, "conv", "msg", "user", "", nil, nil, cards, 0, 0)

	evt := <-ch
	var payload struct {
		ImageCards []model.ImageCard `json:"image_cards"`
	}
	if err := json.Unmarshal([]byte(evt.Content), &payload); err != nil {
		t.Fatalf("done payload not JSON: %v (%s)", err, evt.Content)
	}
	if len(payload.ImageCards) != 1 || payload.ImageCards[0].ID != "a" {
		t.Errorf("done image_cards = %+v", payload.ImageCards)
	}
}
