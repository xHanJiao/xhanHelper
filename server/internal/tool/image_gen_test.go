package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

func execImageGen(t *testing.T, tool *ImageGenTool, args string, ec *ExecuteContext) *Result {
	t.Helper()
	if ec == nil {
		ec = &ExecuteContext{Ctx: context.Background(), UserID: "u1"}
	}
	return tool.Execute(ec, "generate_image", json.RawMessage(args))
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

	var asset model.ImageAsset
	if err := db.First(&asset, "id = ?", card.ID).Error; err != nil {
		t.Fatalf("load asset: %v", err)
	}
	if asset.Source != model.ImageSourceGenerated || asset.Visibility != model.ImageVisibilityPrivate || !asset.Referenced {
		t.Errorf("asset = %+v", asset)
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
