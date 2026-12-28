package promptbuilder

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"xhan-helper/internal/agent/ctxresource"
	"xhan-helper/internal/model"
	"xhan-helper/internal/tool"
)

type fakeResourceProvider struct {
	defaultSnap *ctxresource.Snapshot
	buildErr    error
	renderErr   error
	renderOut   string
	gotOpts     ResourceBuildOptions
	renderCalls int
}

func (f *fakeResourceProvider) BuildDefault(_ context.Context, opts ResourceBuildOptions) (*ctxresource.Snapshot, error) {
	f.gotOpts = opts
	if f.buildErr != nil {
		return nil, f.buildErr
	}
	return ctxresource.CloneSnapshot(f.defaultSnap), nil
}

func (f *fakeResourceProvider) Render(_ context.Context, snap *ctxresource.Snapshot) (string, error) {
	f.renderCalls++
	if f.renderErr != nil {
		return "", f.renderErr
	}
	if f.renderOut != "" {
		return f.renderOut, nil
	}
	return ctxresource.RenderSystemResources(snap), nil
}

func testSnapshot() *ctxresource.Snapshot {
	return &ctxresource.Snapshot{V: 1,
		Profile: []ctxresource.ProfileEntry{{Key: "称呼", Text: "小明"}},
		Events: []ctxresource.Event{
			{EventID: "e1", Title: "生活", Summary: "现状", Mode: "summary", Memories: []ctxresource.Memory{{ID: "m1", Text: "早睡", CreatedAt: "2026-01-01T00:00:00Z"}}},
		},
	}
}

func TestBuildDefaultResource(t *testing.T) {
	ctx := context.Background()
	noProv := NewPromptBuilder("base", tool.NewRegistry(), nil, false)
	snap, err := noProv.BuildDefaultResource(ctx, BuildOptions{UserID: "u1"})
	if err != nil || snap == nil || snap.V != 1 || len(snap.Events) != 0 {
		t.Fatalf("nil provider should yield empty v1 snapshot: %+v err=%v", snap, err)
	}

	p := &fakeResourceProvider{defaultSnap: testSnapshot()}
	b := NewPromptBuilder("base", tool.NewRegistry(), nil, false)
	b.SetResourceProvider(p)
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	snap, err = b.BuildDefaultResource(ctx, BuildOptions{
		UserID: "u1", ConversationID: "c1", PinnedEventIDs: []string{"e1"}, ResourceNow: now,
	})
	if err != nil || snap == nil || len(snap.Events) != 1 {
		t.Fatalf("BuildDefaultResource: %+v err=%v", snap, err)
	}
	if p.gotOpts.UserID != "u1" || p.gotOpts.ConversationID != "c1" || len(p.gotOpts.PinnedEventIDs) != 1 || !p.gotOpts.Now.Equal(now) {
		t.Fatalf("options not forwarded: %+v", p.gotOpts)
	}
}

func TestBuildWithResourcesAppendsAndPlanWorkBytesEqual(t *testing.T) {
	ctx := context.Background()
	reg := tool.NewRegistry()
	p := &fakeResourceProvider{defaultSnap: testSnapshot()}
	b := NewPromptBuilder("base", reg, nil, true)
	b.SetResourceProvider(p)

	work, err := b.Build(ctx, BuildOptions{UserID: "u1", Mode: model.ConvModeWork, ConversationID: "c1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<profile>", "称呼: 小明", "<events>", "近期事件（含摘要）：", "- 生活 [event:e1]", "  摘要：现状", "  - 早睡"} {
		if !strings.Contains(work.Prompt, want) {
			t.Errorf("system prompt missing resource %q:\n%s", want, work.Prompt)
		}
	}
	if strings.Index(work.Prompt, "<profile>") < strings.Index(work.Prompt, "## 事件全貌") {
		t.Error("resources should come after static tool rules")
	}
	plan, err := b.Build(ctx, BuildOptions{UserID: "u1", Mode: model.ConvModePlan, ConversationID: "c1"})
	if err != nil {
		t.Fatal(err)
	}
	if work.Prompt != plan.Prompt {
		t.Fatal("plan/work system prompt with resources must be byte identical")
	}
	// 同输入重复构建字节稳定
	again, _ := b.Build(ctx, BuildOptions{UserID: "u1", Mode: model.ConvModeWork, ConversationID: "c1"})
	if again.Prompt != work.Prompt {
		t.Fatal("resource build not deterministic")
	}
	// 语音段仍在资源之后（system 末尾）
	voice, err := b.Build(ctx, BuildOptions{UserID: "u1", Mode: model.ConvModeWork, ConversationID: "c1", VoiceMode: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(strings.TrimSpace(voice.Prompt), voiceModeNotice) {
		t.Fatal("voice section must stay last")
	}
	if strings.Index(voice.Prompt, "<events>") > strings.Index(voice.Prompt, "## 语音回答") {
		t.Fatal("resources should precede voice section")
	}
}

func TestBuildResourcesCheckpointMergeAndErrors(t *testing.T) {
	ctx := context.Background()
	p := &fakeResourceProvider{defaultSnap: testSnapshot()}
	b := NewPromptBuilder("base", tool.NewRegistry(), nil, false)
	b.SetResourceProvider(p)

	cpJSON := `{"v":1,"profile":[{"key":"称呼","text":"旧名字"}],"events":[{"event_id":"e1","title":"旧标题","summary":"旧摘要","memories":[{"id":"m2","topic":"饮食","text":"不吃辣","created_at":"2026-01-02T00:00:00Z"}]},{"event_id":"pin-only","title":"钉住事件","summary":"钉住摘要","memories":[{"id":"pm","text":"钉住记忆"}]}],"memories":[{"id":"f1","text":"自由记忆"}]}`
	res, err := b.Build(ctx, BuildOptions{
		UserID: "u1", ConversationID: "c1", PinnedEventIDs: []string{"pin-only"},
		CheckpointResourceExtra: cpJSON,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"称呼: 小明", "- 生活 [event:e1]", "  摘要：现状", "  - 早睡", "  - 饮食：不吃辣", "- 钉住事件 [event:pin-only]", "  摘要：钉住摘要", "  - 钉住记忆", "<memories>", "- 自由记忆"} {
		if !strings.Contains(res.Prompt, want) {
			t.Errorf("merged prompt missing %q:\n%s", want, res.Prompt)
		}
	}
	if strings.Contains(res.Prompt, "旧名字") || strings.Contains(res.Prompt, "旧标题") || strings.Contains(res.Prompt, "旧摘要") {
		t.Errorf("fresh default should win over checkpoint: %s", res.Prompt)
	}

	// invalid checkpoint JSON -> 降级忽略 checkpoint，保留 fresh default（不让整轮聊天失败）
	res, err = b.Build(ctx, BuildOptions{UserID: "u1", CheckpointResourceExtra: "{bad"})
	if err != nil || !strings.Contains(res.Prompt, "称呼: 小明") || strings.Contains(res.Prompt, "pin-only") {
		t.Fatalf("invalid checkpoint should degrade to fresh default: err=%v prompt=%s", err, res.Prompt)
	}
	if res.ResourceSnapshot == nil || len(res.ResourceSnapshot.Events) != 1 {
		t.Fatalf("degraded checkpoint should still return fresh snapshot: %+v", res.ResourceSnapshot)
	}
	// unknown checkpoint schema version -> 同样降级忽略
	res, err = b.Build(ctx, BuildOptions{UserID: "u1", CheckpointResourceExtra: `{"v":9}`})
	if err != nil || !strings.Contains(res.Prompt, "称呼: 小明") {
		t.Fatalf("unknown checkpoint version should degrade: err=%v prompt=%s", err, res.Prompt)
	}
	// build error -> 降级跳过资源，不返回错误
	p.buildErr = errors.New("db down")
	res, err = b.Build(ctx, BuildOptions{UserID: "u1"})
	if err != nil || strings.Contains(res.Prompt, "<profile>") || res.ResourceSnapshot != nil {
		t.Fatalf("build error should degrade without resources: err=%v prompt=%s snap=%+v", err, res.Prompt, res.ResourceSnapshot)
	}
	p.buildErr = nil
	// render error -> 降级跳过资源前缀，且 ResourceSnapshot 必须为 nil（未实际渲染的不可视为 system 可见）
	p.renderErr = errors.New("render bad")
	res, err = b.Build(ctx, BuildOptions{UserID: "u1"})
	if err != nil || strings.Contains(res.Prompt, "<profile>") || res.ResourceSnapshot != nil {
		t.Fatalf("render error should degrade and clear ResourceSnapshot: err=%v snap=%+v", err, res.ResourceSnapshot)
	}
	// 正常路径 BuildResult.ResourceSnapshot 与合并后的 snapshot 一致
	p.renderErr = nil
	res, err = b.Build(ctx, BuildOptions{
		UserID: "u1", PinnedEventIDs: []string{"pin-only"}, CheckpointResourceExtra: cpJSON,
	})
	if err != nil || res.ResourceSnapshot == nil || len(res.ResourceSnapshot.Events) != 2 {
		t.Fatalf("BuildResult should expose merged resource snapshot: err=%v snap=%+v", err, res.ResourceSnapshot)
	}
	// empty render leaves prompt byte-identical to no-provider static prompt
	p.renderOut = ""
	emptyProv := &fakeResourceProvider{defaultSnap: &ctxresource.Snapshot{V: 1}}
	bEmpty := NewPromptBuilder("base", tool.NewRegistry(), nil, false)
	bEmpty.SetResourceProvider(emptyProv)
	gotEmpty, _ := bEmpty.Build(ctx, BuildOptions{UserID: "u1"})
	bNoProv := NewPromptBuilder("base", tool.NewRegistry(), nil, false)
	gotNoProv, _ := bNoProv.Build(ctx, BuildOptions{UserID: "u1"})
	if gotEmpty.Prompt != gotNoProv.Prompt {
		t.Fatal("empty resource render should leave prompt unchanged")
	}
}
