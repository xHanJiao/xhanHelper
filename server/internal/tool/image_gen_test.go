package tool

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/imagegen"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// 只需魔数能被 http.DetectContentType 识别；工具层不重新解码。
var testGenJPEG = append([]byte("\xff\xd8\xff\xe0"), bytes.Repeat([]byte{0x11}, 128)...)

type fakeImageProvider struct {
	out     imagegen.Output
	err     error
	calls   int
	lastReq imagegen.Request
}

func (f *fakeImageProvider) Name() string { return "fake" }

func (f *fakeImageProvider) Generate(_ context.Context, req imagegen.Request) (imagegen.Output, error) {
	f.calls++
	f.lastReq = req
	return f.out, f.err
}

type fakeImageQuota struct {
	limit int
	used  int
	err   error
}

func (f *fakeImageQuota) TryUse(_ context.Context, _ string, totalQuota int, _ time.Time, _ int) (int, error) {
	if f.err != nil {
		return 0, f.err
	}
	f.used++
	if f.used > f.limit {
		return totalQuota, errors.New("搜索次数已用完")
	}
	return f.used, nil
}

func setupImageGenTool(t *testing.T, provider imagegen.Provider, quota ImageQuota) (*ImageGenTool, *service.ImageStore, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "img.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.ImageAsset{}, &model.ImageRef{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	store := service.NewImageStore(t.TempDir(), 1<<20, service.NewImageAssetRepo(db), nil)
	return NewImageGenTool(provider, store, quota, 20, 2*time.Second, "1K"), store, db
}

func execImageTool(t *testing.T, tool *ImageGenTool, funcName, args string, ec *ExecuteContext) *Result {
	t.Helper()
	if ec == nil {
		ec = &ExecuteContext{Ctx: context.Background(), UserID: "u1"}
	}
	return tool.Execute(ec, funcName, json.RawMessage(args))
}

func execImageGen(t *testing.T, tool *ImageGenTool, args string, ec *ExecuteContext) *Result {
	t.Helper()
	return execImageTool(t, tool, "generate_image", args, ec)
}

// testPNG 生成一张纯色 PNG；工具层的 FitBytes 对 ≤1600px 且 ≤600KB 的图原样返回，
// 断言参考图字节时可以直接比对。
func testPNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func uploadTestImage(t *testing.T, store *service.ImageStore, userID string, c color.RGBA) *model.ImageAsset {
	t.Helper()
	asset, err := store.Upload(context.Background(), userID, model.ImageSourceChat, model.ImageVisibilityPrivate, testPNG(t, 32, 32, c))
	if err != nil {
		t.Fatalf("upload test image: %v", err)
	}
	return asset
}

func TestImageGenSuccess(t *testing.T) {
	provider := &fakeImageProvider{out: imagegen.Output{
		Data: testGenJPEG, Mime: "image/jpeg", Width: 1152, Height: 864,
	}}
	tool, _, db := setupImageGenTool(t, provider, nil)
	events := make(chan *llm.StreamEvent, 4)
	res := execImageGen(t, tool, `{"prompt":"一杯冷萃咖啡，夏日广告","ratio":"4:3"}`, &ExecuteContext{
		Ctx: context.Background(), UserID: "u1", ToolCallID: "call_1", Events: events,
	})
	if !res.Success {
		t.Fatalf("generate failed: %s", res.Error)
	}
	if provider.calls != 1 || provider.lastReq.Ratio != "4:3" || provider.lastReq.Resolution != "1K" {
		t.Errorf("provider req = %+v calls=%d", provider.lastReq, provider.calls)
	}

	var data struct {
		ImageCards []model.ImageCard `json:"image_cards"`
	}
	if err := json.Unmarshal(res.Data, &data); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if len(data.ImageCards) != 1 {
		t.Fatalf("cards = %d", len(data.ImageCards))
	}
	card := data.ImageCards[0]
	if card.ID == "" || card.URL != "/api/images/"+card.ID+"/file" || !card.Available {
		t.Errorf("bad card: %+v", card)
	}
	if card.Resolution != "1K" || card.Ratio != "4:3" || card.Width != 1152 || card.Height != 864 {
		t.Errorf("card metadata: %+v", card)
	}
	if card.Prompt != "一杯冷萃咖啡，夏日广告" {
		t.Errorf("card prompt = %q", card.Prompt)
	}

	var asset model.ImageAsset
	if err := db.First(&asset, "id = ?", card.ID).Error; err != nil {
		t.Fatalf("load asset: %v", err)
	}
	if asset.Source != model.ImageSourceGenerated || asset.Visibility != model.ImageVisibilityPrivate || !asset.Referenced {
		t.Errorf("asset = %+v", asset)
	}
	if asset.Description != "一杯冷萃咖啡，夏日广告" {
		t.Errorf("generated description = %q, want prompt", asset.Description)
	}

	select {
	case evt := <-events:
		if evt.Type != "image_card" {
			t.Errorf("event type = %q", evt.Type)
		}
		var payload struct {
			ToolCallID string          `json:"tool_call_id"`
			ImageCard  model.ImageCard `json:"image_card"`
		}
		if err := json.Unmarshal([]byte(evt.Content), &payload); err != nil {
			t.Fatalf("decode event: %v", err)
		}
		if payload.ToolCallID != "call_1" || payload.ImageCard.ID != card.ID {
			t.Errorf("event payload = %+v", payload)
		}
	default:
		t.Fatal("missing image_card event")
	}
}

func TestImageGenEditSuccess(t *testing.T) {
	provider := &fakeImageProvider{out: imagegen.Output{
		Data: testGenJPEG, Mime: "image/jpeg", Width: 1024, Height: 768,
	}}
	tool, store, _ := setupImageGenTool(t, provider, nil)
	asset := uploadTestImage(t, store, "u1", color.RGBA{R: 200, G: 120, B: 40, A: 255})
	events := make(chan *llm.StreamEvent, 4)
	res := execImageTool(t, tool, "edit_image",
		fmt.Sprintf(`{"prompt":"改成水墨风，保持构图","image_ids":[%q]}`, asset.ID),
		&ExecuteContext{Ctx: context.Background(), UserID: "u1", ToolCallID: "call_edit", Events: events})
	if !res.Success {
		t.Fatalf("edit failed: %s", res.Error)
	}
	if provider.calls != 1 {
		t.Fatalf("provider calls = %d", provider.calls)
	}
	req := provider.lastReq
	if req.Ratio != "" || req.Resolution != "1K" {
		t.Errorf("ratio/resolution = %q/%q, want empty/1K", req.Ratio, req.Resolution)
	}
	const prefix = "data:image/png;base64,"
	if len(req.Images) != 1 || !strings.HasPrefix(req.Images[0], prefix) {
		t.Fatalf("images = %#v, want one png data URI", req.Images)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(req.Images[0], prefix))
	if err != nil {
		t.Fatalf("decode data uri: %v", err)
	}
	if want := testPNG(t, 32, 32, color.RGBA{R: 200, G: 120, B: 40, A: 255}); !bytes.Equal(raw, want) {
		t.Error("reference bytes changed unexpectedly")
	}

	var data struct {
		ImageCards []model.ImageCard `json:"image_cards"`
	}
	if err := json.Unmarshal(res.Data, &data); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	card := data.ImageCards[0]
	if card.Ratio != "" || card.Resolution != "1K" || card.Width != 1024 || card.Height != 768 {
		t.Errorf("card = %+v", card)
	}
	select {
	case evt := <-events:
		if evt.Type != "image_card" {
			t.Errorf("event type = %q", evt.Type)
		}
	default:
		t.Fatal("missing image_card event")
	}
}

func TestImageGenEditMultipleReferences(t *testing.T) {
	provider := &fakeImageProvider{out: imagegen.Output{Data: testGenJPEG, Mime: "image/jpeg"}}
	tool, store, _ := setupImageGenTool(t, provider, nil)
	first := uploadTestImage(t, store, "u1", color.RGBA{R: 200, G: 0, B: 0, A: 255})
	second := uploadTestImage(t, store, "u1", color.RGBA{R: 0, G: 0, B: 200, A: 255})
	res := execImageTool(t, tool, "edit_image",
		fmt.Sprintf(`{"prompt":"把图1的衣服换到图2的人身上","image_ids":[%q,%q]}`, first.ID, second.ID), nil)
	if !res.Success {
		t.Fatalf("edit failed: %s", res.Error)
	}
	const prefix = "data:image/png;base64,"
	if len(provider.lastReq.Images) != 2 {
		t.Fatalf("images = %d, want 2", len(provider.lastReq.Images))
	}
	wants := [][]byte{
		testPNG(t, 32, 32, color.RGBA{R: 200, G: 0, B: 0, A: 255}),
		testPNG(t, 32, 32, color.RGBA{R: 0, G: 0, B: 200, A: 255}),
	}
	for i, want := range wants {
		if !strings.HasPrefix(provider.lastReq.Images[i], prefix) {
			t.Fatalf("image[%d] = %q, want png data URI", i, provider.lastReq.Images[i])
		}
		raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(provider.lastReq.Images[i], prefix))
		if err != nil {
			t.Fatalf("decode image[%d]: %v", i, err)
		}
		if !bytes.Equal(raw, want) {
			t.Errorf("image[%d] order/content mismatch", i)
		}
	}
}

func TestReferenceLimitError(t *testing.T) {
	if msg := referenceLimitError(imagegen.MaxReferenceBytes, maxReferenceTotalBytes); msg != "" {
		t.Errorf("boundary should pass, got %q", msg)
	}
	if msg := referenceLimitError(imagegen.MaxReferenceBytes+1, 0); !strings.Contains(msg, "参考图太大") {
		t.Errorf("per-image limit msg = %q", msg)
	}
	if msg := referenceLimitError(1, maxReferenceTotalBytes+1); !strings.Contains(msg, "总大小超限") {
		t.Errorf("total limit msg = %q", msg)
	}
}

func TestImageGenEditValidation(t *testing.T) {
	cases := []struct {
		name string
		args string
		want string
	}{
		{"missing image_ids", `{"prompt":"x"}`, "image_ids 必填"},
		{"empty image_ids", `{"prompt":"x","image_ids":[]}`, "image_ids 必填"},
		{"blank id", `{"prompt":"x","image_ids":["  "]}`, "image_ids 必填"},
		{"bad ratio", `{"prompt":"x","image_ids":["x"],"ratio":"2:1"}`, "ratio 不支持"},
		{"bad resolution", `{"prompt":"x","image_ids":["x"],"resolution":"4K"}`, "resolution 不支持"},
		{"empty prompt", `{"prompt":" ","image_ids":["x"]}`, "prompt 不能为空"},
		{"unknown field", `{"prompt":"x","image_ids":["x"],"ratio":"1:1","n":2}`, "invalid args"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			provider := &fakeImageProvider{out: imagegen.Output{Data: testGenJPEG, Mime: "image/jpeg"}}
			tool, _, _ := setupImageGenTool(t, provider, nil)
			res := execImageTool(t, tool, "edit_image", c.args, nil)
			if res.Success || !strings.Contains(res.Error, c.want) {
				t.Errorf("res = %+v, want error containing %q", res, c.want)
			}
			if provider.calls != 0 {
				t.Errorf("provider should not be called, calls=%d", provider.calls)
			}
		})
	}
}

func TestImageGenEditTooManyReferences(t *testing.T) {
	provider := &fakeImageProvider{out: imagegen.Output{Data: testGenJPEG, Mime: "image/jpeg"}}
	tool, _, _ := setupImageGenTool(t, provider, nil)
	ids := make([]string, imagegen.MaxReferenceImages+1)
	for i := range ids {
		ids[i] = fmt.Sprintf("id-%d", i)
	}
	args, err := json.Marshal(map[string]interface{}{"prompt": "x", "image_ids": ids})
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	res := execImageTool(t, tool, "edit_image", string(args), nil)
	if res.Success || !strings.Contains(res.Error, "参考图最多") {
		t.Fatalf("res = %+v, want too many references", res)
	}
	if provider.calls != 0 {
		t.Errorf("provider should not be called, calls=%d", provider.calls)
	}
}

func TestImageGenEditMissingAndForeignReferences(t *testing.T) {
	provider := &fakeImageProvider{out: imagegen.Output{Data: testGenJPEG, Mime: "image/jpeg"}}
	tool, store, _ := setupImageGenTool(t, provider, nil)
	asset := uploadTestImage(t, store, "u1", color.RGBA{R: 10, G: 20, B: 30, A: 255})

	foreign := execImageTool(t, tool, "edit_image",
		fmt.Sprintf(`{"prompt":"x","image_ids":[%q]}`, asset.ID),
		&ExecuteContext{Ctx: context.Background(), UserID: "u2"})
	if foreign.Success || !strings.Contains(foreign.Error, "参考图不存在") {
		t.Fatalf("foreign res = %+v, want not found", foreign)
	}

	missing := execImageTool(t, tool, "edit_image", `{"prompt":"x","image_ids":["nope"]}`, nil)
	if missing.Success || !strings.Contains(missing.Error, "参考图不存在") {
		t.Fatalf("missing res = %+v, want not found", missing)
	}
	if provider.calls != 0 {
		t.Errorf("provider should not be called, calls=%d", provider.calls)
	}
}

func TestImageGenEditMissingFile(t *testing.T) {
	provider := &fakeImageProvider{out: imagegen.Output{Data: testGenJPEG, Mime: "image/jpeg"}}
	tool, store, _ := setupImageGenTool(t, provider, nil)
	asset := uploadTestImage(t, store, "u1", color.RGBA{R: 10, G: 20, B: 30, A: 255})
	if err := os.Remove(store.FilePath(asset)); err != nil {
		t.Fatalf("remove image file: %v", err)
	}
	res := execImageTool(t, tool, "edit_image",
		fmt.Sprintf(`{"prompt":"x","image_ids":[%q]}`, asset.ID), nil)
	if res.Success || !strings.Contains(res.Error, "参考图读取失败") {
		t.Fatalf("res = %+v, want read failure", res)
	}
	if provider.calls != 0 {
		t.Errorf("provider should not be called, calls=%d", provider.calls)
	}
}

func TestImageGenEditInvalidRefDoesNotUseQuota(t *testing.T) {
	provider := &fakeImageProvider{out: imagegen.Output{Data: testGenJPEG, Mime: "image/jpeg"}}
	quota := &fakeImageQuota{limit: 1}
	tool, store, _ := setupImageGenTool(t, provider, quota)
	asset := uploadTestImage(t, store, "u1", color.RGBA{R: 10, G: 20, B: 30, A: 255})

	bad := execImageTool(t, tool, "edit_image", `{"prompt":"x","image_ids":["nope"]}`, nil)
	if bad.Success {
		t.Fatalf("bad ref unexpectedly succeeded")
	}
	if quota.used != 0 {
		t.Fatalf("quota used = %d, want 0 for invalid reference", quota.used)
	}

	ok := execImageTool(t, tool, "edit_image",
		fmt.Sprintf(`{"prompt":"x","image_ids":[%q]}`, asset.ID), nil)
	if !ok.Success {
		t.Fatalf("valid edit failed: %s", ok.Error)
	}
	if quota.used != 1 || provider.calls != 1 {
		t.Errorf("quota.used=%d provider.calls=%d, want 1/1", quota.used, provider.calls)
	}
}

func TestImageGenGenerateRejectsEditArgs(t *testing.T) {
	provider := &fakeImageProvider{out: imagegen.Output{Data: testGenJPEG, Mime: "image/jpeg"}}
	tool, store, _ := setupImageGenTool(t, provider, nil)
	asset := uploadTestImage(t, store, "u1", color.RGBA{R: 10, G: 20, B: 30, A: 255})
	res := execImageTool(t, tool, "generate_image",
		fmt.Sprintf(`{"prompt":"x","ratio":"1:1","image_ids":[%q]}`, asset.ID), nil)
	if res.Success || !strings.Contains(res.Error, "invalid args") {
		t.Fatalf("res = %+v, want unknown field rejection", res)
	}
	if provider.calls != 0 {
		t.Errorf("provider should not be called, calls=%d", provider.calls)
	}
}

func TestImageGenResolution(t *testing.T) {
	provider := &fakeImageProvider{out: imagegen.Output{Data: testGenJPEG, Mime: "image/jpeg"}}
	tool, _, _ := setupImageGenTool(t, provider, nil)
	res := execImageGen(t, tool, `{"prompt":"x","ratio":"1:1","resolution":"2k"}`, nil)
	if !res.Success {
		t.Fatalf("generate failed: %s", res.Error)
	}
	if provider.lastReq.Resolution != "2K" {
		t.Errorf("resolution = %q, want normalized 2K", provider.lastReq.Resolution)
	}
}

func TestImageGenValidation(t *testing.T) {
	cases := []struct {
		name string
		args string
		want string
	}{
		{"empty prompt", `{"prompt":" ","ratio":"4:3"}`, "prompt 不能为空"},
		{"missing ratio", `{"prompt":"x"}`, "ratio 必填"},
		{"bad ratio", `{"prompt":"x","ratio":"2:1"}`, "ratio 不支持"},
		{"removed ratio", `{"prompt":"x","ratio":"4:5"}`, "ratio 不支持"},
		{"bad resolution", `{"prompt":"x","ratio":"1:1","resolution":"4K"}`, "resolution 不支持"},
		{"unknown field", `{"prompt":"x","ratio":"1:1","n":2}`, "invalid args"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			provider := &fakeImageProvider{out: imagegen.Output{Data: testGenJPEG, Mime: "image/jpeg"}}
			tool, _, _ := setupImageGenTool(t, provider, nil)
			res := execImageGen(t, tool, c.args, nil)
			if res.Success || !strings.Contains(res.Error, c.want) {
				t.Errorf("res = %+v, want error containing %q", res, c.want)
			}
			if provider.calls != 0 {
				t.Errorf("provider should not be called, calls=%d", provider.calls)
			}
		})
	}
}

func TestImageGenQuotaExceeded(t *testing.T) {
	provider := &fakeImageProvider{out: imagegen.Output{Data: testGenJPEG, Mime: "image/jpeg"}}
	quota := &fakeImageQuota{limit: 0}
	tool, _, _ := setupImageGenTool(t, provider, quota)
	res := execImageGen(t, tool, `{"prompt":"x","ratio":"1:1"}`, nil)
	if res.Success || !strings.Contains(res.Error, "额度已用完") {
		t.Fatalf("res = %+v", res)
	}
	if provider.calls != 0 {
		t.Errorf("provider should not be called, calls=%d", provider.calls)
	}
}

func TestImageGenProviderError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"auth", imagegen.ErrAuth, "鉴权失败"},
		{"rate limit", imagegen.ErrRateLimit, "太频繁"},
		{"blocked", imagegen.ErrBlocked, "被平台拦截"},
		{"bad image", imagegen.ErrBadImage, "参考图不符合要求"},
		{"timeout", imagegen.ErrTimeout, "生成超时"},
		{"download", imagegen.ErrDownload, "下载失败"},
		{"cancelled", context.Canceled, "已停止"},
		{"unknown", errors.New("boom"), "生成失败"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			provider := &fakeImageProvider{err: c.err}
			tool, _, _ := setupImageGenTool(t, provider, nil)
			res := execImageGen(t, tool, `{"prompt":"x","ratio":"1:1"}`, nil)
			if res.Success || !strings.Contains(res.Error, c.want) {
				t.Fatalf("res = %+v, want error containing %q", res, c.want)
			}
		})
	}
}
