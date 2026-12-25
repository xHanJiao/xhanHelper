package tool

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"go.uber.org/zap"
	"xhan-helper/internal/config"
	"xhan-helper/internal/imagegen"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

const (
	imageQuotaProvider = "image_gen"
	maxImagePromptRune = 1200
	// maxReferenceTotalBytes — 参考图总大小上限（压缩后）。单张上限用方舟的
	// imagegen.MaxReferenceBytes；总量兜住 base64 请求体与内存峰值。
	maxReferenceTotalBytes = 30 << 20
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
	return "生成或编辑图片：纯文字画新图用 generate_image；基于用户已有的图片改风格、换背景、增删元素或多图融合用 edit_image。" +
		"用户明确要「画一张 / 生成图片」时直接调用，不要为了确认而停下；关键信息不足时只问宽高比（1:1 / 4:3 / 3:4 / 16:9 / 9:16），用户说「随便 / 你定」就用 4:3；横图默认 4:3，宽屏/电影感才 16:9。" +
		"改图先调 image 工具拿参考图 id（本轮附件用 list_images scope=turn），只传 id；只有用户明确要求改图/参考/融合时才用 edit_image，不要主动拿用户的图做参考。" +
		"不主动问图内文字，只有用户主动要求图里带文字时才请他给准确文案。" +
		"默认 1K；只有用户明确说高清、打印、大图时才用 2K。一张图一次调用；要多张就并发多次。" +
		"只用于「画出来/改图」，不用于解释、搜索或找已有图片。"
}

func (t *ImageGenTool) Catalog() (CatalogEntry, bool) {
	return CatalogEntry{
		ShortDesc: "生图/改图。文字画新图用 generate_image；基于已有图片改风格/换背景/融合用 edit_image；默认 1K。",
		Funcs:     []string{"generate_image", "edit_image"},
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
		{
			Name:        "edit_image",
			Display:     "编辑图片",
			Description: "基于用户已有的 1–10 张图片生成一张新图：改风格、换背景、增删元素、多图融合。必须传 image_ids；先调 image 工具拿参考图 id（本轮附件用 list_images scope=turn），只传 id，不传 markdown/URL；顺序对应 prompt 里的图1/图2。ratio 可选：不传保持参考图比例，要换画布形状才传。只有用户明确要求改图/参考/融合时才调用。",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"prompt": map[string]interface{}{
						"type":        "string",
						"description": fmt.Sprintf("完整改图 prompt（≤%d 字）：说明要改什么、哪些保持不变（如「只把衣服换成红色，保留人物姿势和背景」）。不要写「生成一张图片」这类空话。", maxImagePromptRune),
					},
					"image_ids": map[string]interface{}{
						"type":        "array",
						"items":       map[string]interface{}{"type": "string"},
						"minItems":    1,
						"maxItems":    imagegen.MaxReferenceImages,
						"description": fmt.Sprintf("参考图 id 列表（1–%d 张，来自 image 工具返回的 id 字段）；按顺序对应 prompt 里的图1/图2。不要传 markdown、URL 或文件路径。", imagegen.MaxReferenceImages),
					},
					"ratio": map[string]interface{}{
						"type":        "string",
						"enum":        imagegen.Ratios,
						"description": "可选。不传就保持参考图比例；只有用户要求换画幅（如改成 16:9）时才传：1:1 / 4:3 / 3:4 / 16:9 / 9:16。",
					},
					"resolution": map[string]interface{}{
						"type":        "string",
						"enum":        imagegen.Resolutions,
						"description": "分辨率，默认 1K。只有用户明确说高清、打印、大图时才用 2K；2K 更贵更慢。",
					},
				},
				"required": []interface{}{"prompt", "image_ids"},
			},
		},
	}
}

// ReadOnlyFuncs — 生图是写操作（会花钱、会产生图片）；plan 模式下全部拦截。
func (t *ImageGenTool) ReadOnlyFuncs() map[string]bool { return nil }

func (t *ImageGenTool) Execute(ec *ExecuteContext, funcName string, args json.RawMessage) *Result {
	switch funcName {
	case "generate_image":
		return t.generateText(ec, args)
	case "edit_image":
		return t.editImage(ec, args)
	default:
		return &Result{Success: false, Error: "unknown function: " + funcName}
	}
}

// generateText — 纯文生图：参数里没有 image_ids，ratio 必填。
func (t *ImageGenTool) generateText(ec *ExecuteContext, args json.RawMessage) *Result {
	var req struct {
		Prompt     string `json:"prompt"`
		Ratio      string `json:"ratio"`
		Resolution string `json:"resolution"`
	}
	if err := decodeArgs(args, &req); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	prompt, resolution, errMsg := t.preparePrompt(req.Prompt, req.Resolution)
	if errMsg != "" {
		return &Result{Success: false, Error: errMsg}
	}
	ratio := strings.TrimSpace(req.Ratio)
	if ratio == "" {
		return &Result{Success: false, Error: "ratio 必填：1:1 / 4:3 / 3:4 / 16:9 / 9:16（用户没说就只问这一项）"}
	}
	if !containsString(imagegen.Ratios, ratio) {
		return &Result{Success: false, Error: "ratio 不支持：" + ratio + "（可选 1:1 / 4:3 / 3:4 / 16:9 / 9:16）"}
	}
	return t.run(ec, imagegen.Request{Prompt: prompt, Ratio: ratio, Resolution: resolution})
}

// editImage — 图生图：image_ids 必填，ratio 可省略（保持参考图比例）。
func (t *ImageGenTool) editImage(ec *ExecuteContext, args json.RawMessage) *Result {
	var req struct {
		Prompt     string   `json:"prompt"`
		ImageIDs   []string `json:"image_ids"`
		Ratio      string   `json:"ratio"`
		Resolution string   `json:"resolution"`
	}
	if err := decodeArgs(args, &req); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	prompt, resolution, errMsg := t.preparePrompt(req.Prompt, req.Resolution)
	if errMsg != "" {
		return &Result{Success: false, Error: errMsg}
	}
	ids := make([]string, 0, len(req.ImageIDs))
	for _, id := range req.ImageIDs {
		if id = strings.TrimSpace(id); id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return &Result{Success: false, Error: "image_ids 必填：先用 image 工具拿参考图 id（本轮附件用 list_images scope=turn）"}
	}
	if len(ids) > imagegen.MaxReferenceImages {
		return &Result{Success: false, Error: fmt.Sprintf("参考图最多 %d 张", imagegen.MaxReferenceImages)}
	}
	ratio := strings.TrimSpace(req.Ratio)
	if ratio != "" && !containsString(imagegen.Ratios, ratio) {
		return &Result{Success: false, Error: "ratio 不支持：" + ratio + "（可选 1:1 / 4:3 / 3:4 / 16:9 / 9:16）"}
	}
	refs, errMsg := t.loadReferences(ec, ids)
	if errMsg != "" {
		return &Result{Success: false, Error: errMsg}
	}
	return t.run(ec, imagegen.Request{Prompt: prompt, Ratio: ratio, Resolution: resolution, Images: refs})
}

// truncatePrompt — 卡面提示词与落库描述同口径截断（按字），别把整段 prompt 塞进每条卡片。
func truncatePrompt(s string) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= model.ImageDescriptionMaxRunes {
		return s
	}
	return string([]rune(s)[:model.ImageDescriptionMaxRunes])
}

// preparePrompt — 两个函数共用的 prompt / resolution 校验。
func (t *ImageGenTool) preparePrompt(rawPrompt, rawResolution string) (prompt, resolution, errMsg string) {
	prompt = strings.TrimSpace(rawPrompt)
	if prompt == "" {
		return "", "", "prompt 不能为空：请写清楚画面主体、场景和风格"
	}
	if utf8.RuneCountInString(prompt) > maxImagePromptRune {
		return "", "", fmt.Sprintf("prompt 过长（上限 %d 字），请精简后再试", maxImagePromptRune)
	}
	resolution = strings.ToUpper(strings.TrimSpace(rawResolution))
	if resolution == "" {
		resolution = t.defaultResolution
	}
	if !containsString(imagegen.Resolutions, resolution) {
		return "", "", "resolution 不支持：" + resolution + "（可选 1K / 2K）"
	}
	return prompt, resolution, ""
}

// loadReferences — 批量取图 + owner 校验 + 压缩 + data URI。
// 先一次 IN 查询拿记录，再逐张 FitBytesForAsset：循环里不查 DB。
func (t *ImageGenTool) loadReferences(ec *ExecuteContext, ids []string) ([]string, string) {
	assets, err := t.store.Repo().GetByIDsAndUser(ec.Ctx, ids, ec.UserID)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return nil, "已停止生成"
		}
		logging.L().Error(fmt.Sprintf("[image_gen] load references failed (user=%s, ids=%d)", ec.UserID, len(ids)), zap.Error(err))
		return nil, "读取参考图失败，请稍后重试"
	}
	byID := make(map[string]model.ImageAsset, len(assets))
	for _, a := range assets {
		byID[a.ID] = a
	}
	refs := make([]string, 0, len(ids))
	total := 0
	for _, id := range ids {
		a, ok := byID[id]
		if !ok {
			return nil, "参考图不存在或已被清理，请重新选择或发送图片"
		}
		data, mime, err := t.store.FitBytesForAsset(ec.Ctx, &a)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return nil, "已停止生成"
			}
			logging.L().Error(fmt.Sprintf("[image_gen] fit reference %s failed (user=%s)", id, ec.UserID), zap.Error(err))
			return nil, "参考图读取失败（可能已清理），请重新发送图片"
		}
		total += len(data)
		if msg := referenceLimitError(len(data), total); msg != "" {
			return nil, msg
		}
		refs = append(refs, "data:"+mime+";base64,"+base64.StdEncoding.EncodeToString(data))
	}
	return refs, ""
}

// referenceLimitError — 参考图单张 / 总量上限的统一校验；空串表示通过。
func referenceLimitError(size, total int) string {
	if size > imagegen.MaxReferenceBytes {
		return fmt.Sprintf("参考图太大（单张上限 %dMB），请换一张", imagegen.MaxReferenceBytes>>20)
	}
	if total > maxReferenceTotalBytes {
		return "参考图总大小超限，请减少参考图数量或换更小的图"
	}
	return ""
}

// run — 两个函数共用的生成/落库/卡片路径；调用方已完成参数与参考图校验。
func (t *ImageGenTool) run(ec *ExecuteContext, req imagegen.Request) *Result {
	if msg := t.useQuota(ec.Ctx); msg != "" {
		return &Result{Success: false, Error: msg}
	}
	ctx, cancel := context.WithTimeout(ec.Ctx, t.timeout)
	defer cancel()
	out, err := t.provider.Generate(ctx, req)
	if err != nil {
		return t.fail(err)
	}
	asset, err := t.store.UploadGenerated(ec.Ctx, ec.UserID, model.ImageVisibilityPrivate, out.Data, req.Prompt)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[image_gen] upload failed (user=%s, %d bytes)", ec.UserID, len(out.Data)), zap.Error(err))
		return &Result{Success: false, Error: "图片保存失败，请稍后重试"}
	}
	// 生成图挂到消息上，走「被引用」的 15 天保留期；失败只降级（图仍在，可能被孤儿清理提前回收）。
	if err := t.store.Repo().MarkReferenced(ec.Ctx, []string{asset.ID}, ec.UserID); err != nil {
		logging.L().Error(fmt.Sprintf("[image_gen] mark referenced %s failed", asset.ID), zap.Error(err))
	}
	card := model.ImageCard{
		ID:         asset.ID,
		URL:        "/api/images/" + asset.ID + "/file",
		Mime:       asset.Mime,
		Bytes:      asset.Bytes,
		Width:      out.Width,
		Height:     out.Height,
		Ratio:      req.Ratio,
		Resolution: req.Resolution,
		// 卡面标题用它区分同批多张图；和落库的描述同口径截断。
		Prompt:    truncatePrompt(req.Prompt),
		Available: true,
	}
	t.emitCard(ec, card)
	data, err := json.Marshal(struct {
		ImageCards []model.ImageCard `json:"image_cards"`
	}{ImageCards: []model.ImageCard{card}})
	if err != nil {
		logging.L().Error("[image_gen] marshal result", zap.Error(err))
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
		logging.L().Warn("[image_gen] marshal image_card event", zap.Error(err))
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
		logging.L().Error("[image_gen] 额度校验失败", zap.Error(err))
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
		logging.L().Error("[image_gen]", zap.Error(err))
		return &Result{Success: false, Error: "生图服务鉴权失败或模型未开通，请检查方舟配置"}
	case errors.Is(err, imagegen.ErrRateLimit):
		logging.L().Warn("[image_gen]", zap.Error(err))
		return &Result{Success: false, Error: "生图请求太频繁，稍后再试"}
	case errors.Is(err, imagegen.ErrBlocked):
		logging.L().Warn("[image_gen]", zap.Error(err))
		return &Result{Success: false, Error: "可能被平台拦截，换个描述再试"}
	case errors.Is(err, imagegen.ErrBadImage):
		logging.L().Warn("[image_gen]", zap.Error(err))
		return &Result{Success: false, Error: "参考图不符合要求（格式/尺寸/大小），换一张再试"}
	case errors.Is(err, imagegen.ErrTimeout):
		logging.L().Error("[image_gen]", zap.Error(err))
		return &Result{Success: false, Error: "生成超时，稍后再试"}
	case errors.Is(err, imagegen.ErrDownload):
		logging.L().Error("[image_gen]", zap.Error(err))
		return &Result{Success: false, Error: "结果下载失败，请重试"}
	default:
		logging.L().Error("[image_gen] generate failed", zap.Error(err))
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
