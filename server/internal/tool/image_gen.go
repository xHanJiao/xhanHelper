package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode/utf8"

	"xhan-helper/internal/config"
	"xhan-helper/internal/imagegen"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

const (
	imageQuotaProvider = "image_gen"
	maxImagePromptRune = 1200
)

// ImageQuota — 每日生图额度（生产实现 = service.SearchUsageRepo）。
// 与 web 工具的 WebQuota 同签名；单独定义是为了不把 web 的语义带进生图。
type ImageQuota interface {
	TryUse(ctx context.Context, provider string, totalQuota int, expiresAt time.Time, initialUsed int) (int, error)
}

// ImageGenTool — 把文字描述生成图片，落图床后以聊天产物卡展示。
// plan 模式自动拦截（ReadOnlyFuncs=nil）。
type ImageGenTool struct {
	provider          imagegen.Provider
	store             *service.ImageStore
	quota             ImageQuota // nil = 不限制
	dailyLimit        int
	timeout           time.Duration
	defaultResolution string
}

// NewImageGenTool 创建生图工具。provider / store 为必需依赖（nil 是接线 bug，炸在明处）。
func NewImageGenTool(provider imagegen.Provider, store *service.ImageStore, quota ImageQuota, dailyLimit int, timeout time.Duration, defaultResolution string) *ImageGenTool {
	if provider == nil {
		panic("image_gen: nil provider (wiring bug)")
	}
	if store == nil {
		panic("image_gen: nil image store (wiring bug)")
	}
	if defaultResolution == "" {
		defaultResolution = "1K"
	}
	return &ImageGenTool{
		provider:          provider,
		store:             store,
		quota:             quota,
		dailyLimit:        dailyLimit,
		timeout:           timeout,
		defaultResolution: defaultResolution,
	}
}

func (t *ImageGenTool) Name() string { return "image_gen" }

func (t *ImageGenTool) Description() string {
	return "生成图片：把用户描述的画面写成完整 prompt，调用图片模型出图。用户明确要「画一张 / 生成图片」时直接调用，不要为了确认而停下；" +
		"关键信息不足时只问宽高比（1:1 / 4:3 / 3:4 / 16:9 / 9:16），用户说「随便 / 你定」就用 4:3；横图默认 4:3，宽屏/电影感才 16:9。风格、配色、光线自己定，不追问。" +
		"不主动问图内文字，只有用户主动要求图里带文字时才请他给准确文案。" +
		"默认 1K；只有用户明确说高清、打印、大图时才用 2K。一张图一次调用；要多张就并发多次。" +
		"只用于「画出来」，不用于解释、搜索或找已有图片。"
}

func (t *ImageGenTool) Catalog() (CatalogEntry, bool) {
	return CatalogEntry{
		ShortDesc: "生图。把文字描述生成图片（广告示意图/草图）；默认 1K，一张图一次调用。",
		Funcs:     []string{"generate_image"},
	}, true
}

func (t *ImageGenTool) Functions() []FuncSchema {
	return []FuncSchema{
		{
			Name:        "generate_image",
			Display:     "生成图片",
			Description: "按 prompt 生成一张图片。ratio 必填；resolution 默认 1K，只有用户明确要高分辨率才用 2K。生成图会以卡片形式出现在本轮回复旁，用户可点开大图或下载。",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"prompt": map[string]interface{}{
						"type":        "string",
						"description": fmt.Sprintf("完整生图 prompt（≤%d 字）：主体、场景、风格、光线、构图写清楚。不要写“生成一张图片”这类空话。", maxImagePromptRune),
					},
					"ratio": map[string]interface{}{
						"type":        "string",
						"enum":        imagegen.Ratios,
						"description": "画面宽高比（必填）：1:1 / 4:3 / 3:4 / 16:9 / 9:16。用户没说就只问这一项；用户说随便/你定就用 4:3。",
					},
					"resolution": map[string]interface{}{
						"type":        "string",
						"enum":        imagegen.Resolutions,
						"description": "分辨率，默认 1K。只有用户明确说高清、打印、大图时才用 2K；2K 更贵更慢。",
					},
				},
				"required": []interface{}{"prompt", "ratio"},
			},
		},
	}
}

// ReadOnlyFuncs — 生图是写操作（会花钱、会产生图片）；plan 模式下全部拦截。
func (t *ImageGenTool) ReadOnlyFuncs() map[string]bool { return nil }

func (t *ImageGenTool) Execute(ec *ExecuteContext, funcName string, args json.RawMessage) *Result {
	if funcName != "generate_image" {
		return &Result{Success: false, Error: "unknown function: " + funcName}
	}
	return t.generate(ec, args)
}

func (t *ImageGenTool) generate(ec *ExecuteContext, args json.RawMessage) *Result {
	var req struct {
		Prompt     string `json:"prompt"`
		Ratio      string `json:"ratio"`
		Resolution string `json:"resolution"`
	}
	if err := decodeArgs(args, &req); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}

	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return &Result{Success: false, Error: "prompt 不能为空：请写清楚画面主体、场景和风格"}
	}
	if utf8.RuneCountInString(prompt) > maxImagePromptRune {
		return &Result{Success: false, Error: fmt.Sprintf("prompt 过长（上限 %d 字），请精简后再试", maxImagePromptRune)}
	}
	ratio := strings.TrimSpace(req.Ratio)
	if ratio == "" {
		return &Result{Success: false, Error: "ratio 必填：1:1 / 4:3 / 3:4 / 16:9 / 9:16（用户没说就只问这一项）"}
	}
	if !containsString(imagegen.Ratios, ratio) {
		return &Result{Success: false, Error: "ratio 不支持：" + ratio + "（可选 1:1 / 4:3 / 3:4 / 16:9 / 9:16）"}
	}
	resolution := strings.ToUpper(strings.TrimSpace(req.Resolution))
	if resolution == "" {
		resolution = t.defaultResolution
	}
	if !containsString(imagegen.Resolutions, resolution) {
		return &Result{Success: false, Error: "resolution 不支持：" + resolution + "（可选 1K / 2K）"}
	}

	if msg := t.useQuota(ec.Ctx); msg != "" {
		return &Result{Success: false, Error: msg}
	}

	ctx, cancel := context.WithTimeout(ec.Ctx, t.timeout)
	defer cancel()
	out, err := t.provider.Generate(ctx, imagegen.Request{Prompt: prompt, Ratio: ratio, Resolution: resolution})
	if err != nil {
		return t.fail(err)
	}

	asset, err := t.store.Upload(ec.Ctx, ec.UserID, model.ImageSourceGenerated, model.ImageVisibilityPrivate, out.Data)
	if err != nil {
		log.Printf("[image_gen] upload failed (user=%s, %d bytes): %v", ec.UserID, len(out.Data), err)
		return &Result{Success: false, Error: "图片保存失败，请稍后重试"}
	}
	// 生成图挂到消息上，走「被引用」的 15 天保留期；失败只降级（图仍在，可能被孤儿清理提前回收）。
	if err := t.store.Repo().MarkReferenced(ec.Ctx, []string{asset.ID}, ec.UserID); err != nil {
		log.Printf("[image_gen] mark referenced %s failed: %v", asset.ID, err)
	}

	card := model.ImageCard{
		ID:         asset.ID,
		URL:        "/api/images/" + asset.ID + "/file",
		Mime:       asset.Mime,
		Bytes:      asset.Bytes,
		Width:      out.Width,
		Height:     out.Height,
		Ratio:      ratio,
		Resolution: resolution,
		Available:  true,
	}
	t.emitCard(ec, card)

	data, err := json.Marshal(struct {
		ImageCards []model.ImageCard `json:"image_cards"`
	}{ImageCards: []model.ImageCard{card}})
	if err != nil {
		log.Printf("[image_gen] marshal result: %v", err)
		return &Result{Success: false, Error: "图片已生成，但结果组装失败"}
	}
	return &Result{Success: true, Data: data}
}

// emitCard 逐张进度事件：只用于展示，丢了也有 tool_result/done 兜底。
func (t *ImageGenTool) emitCard(ec *ExecuteContext, card model.ImageCard) {
	if ec.Events == nil {
		return
	}
	payload, err := json.Marshal(struct {
		ToolCallID string          `json:"tool_call_id,omitempty"`
		ImageCard  model.ImageCard `json:"image_card"`
	}{ToolCallID: ec.ToolCallID, ImageCard: card})
	if err != nil {
		log.Printf("[image_gen] marshal image_card event: %v", err)
		return
	}
	select {
	case ec.Events <- &llm.StreamEvent{Type: "image_card", Content: string(payload)}:
	default:
		// 客户端断连/事件堵塞：卡片最终由 tool_result / done 补齐，不阻塞工具返回。
	}
}

func (t *ImageGenTool) useQuota(ctx context.Context) string {
	if t.quota == nil || t.dailyLimit < 0 {
		return ""
	}
	now := time.Now().In(config.BJ)
	expiresAt := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).AddDate(0, 0, 1)
	used, err := t.quota.TryUse(ctx, imageQuotaProvider, t.dailyLimit, expiresAt, 0)
	if err != nil {
		if used >= t.dailyLimit {
			return fmt.Sprintf("今日生图额度已用完（%d/%d，明日 00:00 重置）。不要再重试。", used, t.dailyLimit)
		}
		log.Printf("[image_gen] 额度校验失败: %v", err)
		return "额度校验失败，本次未生成（服务端错误，已记录日志）"
	}
	return ""
}

// fail 把 provider 错误翻译成给模型/用户看的人话；原始错误只进日志一次。
func (t *ImageGenTool) fail(err error) *Result {
	switch {
	case errors.Is(err, context.Canceled):
		return &Result{Success: false, Error: "已停止生成"}
	case errors.Is(err, imagegen.ErrAuth):
		log.Printf("[image_gen] %v", err)
		return &Result{Success: false, Error: "生图服务鉴权失败或模型未开通，请检查方舟配置"}
	case errors.Is(err, imagegen.ErrRateLimit):
		log.Printf("[image_gen] %v", err)
		return &Result{Success: false, Error: "生图请求太频繁，稍后再试"}
	case errors.Is(err, imagegen.ErrBlocked):
		log.Printf("[image_gen] %v", err)
		return &Result{Success: false, Error: "可能被平台拦截，换个描述再试"}
	case errors.Is(err, imagegen.ErrTimeout):
		log.Printf("[image_gen] %v", err)
		return &Result{Success: false, Error: "生成超时，稍后再试"}
	case errors.Is(err, imagegen.ErrDownload):
		log.Printf("[image_gen] %v", err)
		return &Result{Success: false, Error: "结果下载失败，请重试"}
	default:
		log.Printf("[image_gen] generate failed: %v", err)
		return &Result{Success: false, Error: "生成失败，请稍后重试"}
	}
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
