package imagegen

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg" // 注册 JPEG 解码器（DecodeConfig 需要）
	_ "image/png"  // 方舟偶尔会回 png；注册后也能读宽高
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// arkSize — ratio × resolution → 方舟显式像素尺寸（均为官方推荐档位）。
func arkSize(ratio, resolution string) (string, bool) {
	table := map[string]map[string]string{
		"1K": {
			"1:1": "1024x1024", "4:3": "1152x864", "3:4": "864x1152",
			"16:9": "1424x800", "9:16": "800x1424",
		},
		"2K": {
			"1:1": "2048x2048", "4:3": "2368x1776", "3:4": "1776x2368",
			"16:9": "2816x1584", "9:16": "1584x2816",
		},
	}
	size, ok := table[resolution][ratio]
	return size, ok
}

// ArkProvider — 火山方舟 Seedream 同步接口。
type ArkProvider struct {
	apiKey    string
	baseURL   string
	model     string
	watermark bool
	http      *http.Client
	maxBytes  int64
}

// NewArkProvider 创建方舟生图 provider。timeout 覆盖单次生成 + 下载；
// maxBytes 是下载上限（与图床单图上限一致，防止把超大响应读进内存）。
func NewArkProvider(apiKey, baseURL, model string, watermark bool, timeout time.Duration, maxBytes int64) *ArkProvider {
	if maxBytes <= 0 {
		maxBytes = 32 << 20
	}
	return &ArkProvider{
		apiKey:    apiKey,
		baseURL:   strings.TrimRight(baseURL, "/"),
		model:     model,
		watermark: watermark,
		http:      &http.Client{Timeout: timeout},
		maxBytes:  maxBytes,
	}
}

func (p *ArkProvider) Name() string { return "ark" }

func (p *ArkProvider) Generate(ctx context.Context, req Request) (Output, error) {
	if len(req.Images) > MaxReferenceImages {
		return Output{}, fmt.Errorf("ark image: 参考图最多 %d 张", MaxReferenceImages)
	}
	var size string
	if req.Ratio == "" {
		if len(req.Images) == 0 {
			return Output{}, fmt.Errorf("ark image: ratio 为空只允许图生图")
		}
		// 方舟官方图生图写法：size 用分辨率档位，由模型按参考图决定宽高。
		size = req.Resolution
	} else {
		mapped, ok := arkSize(req.Ratio, req.Resolution)
		if !ok {
			return Output{}, fmt.Errorf("ark image: 不支持的比例/分辨率 %s/%s", req.Ratio, req.Resolution)
		}
		size = mapped
	}

	payload := map[string]interface{}{
		"model":           p.model,
		"prompt":          req.Prompt,
		"size":            size,
		"response_format": "url",
		"output_format":   "jpeg",
		"watermark":       p.watermark,
	}
	if len(req.Images) == 1 {
		payload["image"] = req.Images[0]
	} else if len(req.Images) > 1 {
		payload["image"] = req.Images
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return Output{}, fmt.Errorf("ark image: marshal request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/images/generations", bytes.NewReader(body))
	if err != nil {
		return Output{}, fmt.Errorf("ark image: build request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+p.apiKey)

	resp, err := p.http.Do(httpReq)
	if err != nil {
		return Output{}, mapArkTransportError(err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Output{}, fmt.Errorf("ark image: read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return Output{}, mapArkStatus(resp.StatusCode, respBody, len(req.Images) > 0)
	}

	var parsed struct {
		Data []struct {
			URL string `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return Output{}, fmt.Errorf("ark image: decode response: %w", err)
	}
	if len(parsed.Data) == 0 || parsed.Data[0].URL == "" {
		return Output{}, fmt.Errorf("ark image: 响应里没有图片 URL: %s", snippet(respBody))
	}
	return p.download(ctx, parsed.Data[0].URL)
}

func (p *ArkProvider) download(ctx context.Context, rawURL string) (Output, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return Output{}, fmt.Errorf("%w: build request: %v", ErrDownload, err)
	}
	resp, err := p.http.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return Output{}, fmt.Errorf("%w: 下载超时", ErrTimeout)
		}
		var uerr *url.Error
		if errors.As(err, &uerr) && uerr.Timeout() {
			return Output{}, fmt.Errorf("%w: 下载超时", ErrTimeout)
		}
		return Output{}, fmt.Errorf("%w: %v", ErrDownload, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Output{}, fmt.Errorf("%w: status %d", ErrDownload, resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, p.maxBytes+1))
	if err != nil {
		return Output{}, fmt.Errorf("%w: read body: %v", ErrDownload, err)
	}
	if int64(len(data)) > p.maxBytes {
		return Output{}, fmt.Errorf("%w: 图片超出大小上限 %d", ErrDownload, p.maxBytes)
	}
	mime := http.DetectContentType(data)
	if !strings.HasPrefix(mime, "image/") {
		return Output{}, fmt.Errorf("%w: 返回的不是图片（%s）", ErrDownload, mime)
	}

	width, height := decodeDims(data)
	return Output{Data: data, Mime: mime, Width: width, Height: height}, nil
}

// decodeDims 读宽高；失败只影响卡片副标题，不阻断出图（日志留一次）。
func decodeDims(data []byte) (int, int) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		log.Printf("[image_gen] decode dimensions failed: %v", err)
		return 0, 0
	}
	return cfg.Width, cfg.Height
}

func mapArkTransportError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: 生成超时", ErrTimeout)
	}
	var uerr *url.Error
	if errors.As(err, &uerr) && uerr.Timeout() {
		return fmt.Errorf("%w: 生成超时", ErrTimeout)
	}
	// 用户停止属于取消，原样返回给工具层识别。
	if errors.Is(err, context.Canceled) {
		return err
	}
	return fmt.Errorf("ark image: request: %w", err)
}

func mapArkStatus(status int, body []byte, hasImages bool) error {
	detail := snippet(body)
	switch {
	// 内容审核有时回 403，先按 body 判拦截，避免把「被拦截」说成「未开通」。
	case (status == http.StatusBadRequest || status == http.StatusForbidden) && looksBlocked(body):
		return fmt.Errorf("%w: status %d: %s", ErrBlocked, status, detail)
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return fmt.Errorf("%w: status %d: %s", ErrAuth, status, detail)
	case status == http.StatusNotFound && looksModelNotOpen(body):
		return fmt.Errorf("%w: status %d: %s", ErrAuth, status, detail)
	case status == http.StatusTooManyRequests:
		return fmt.Errorf("%w: status %d: %s", ErrRateLimit, status, detail)
	case status == http.StatusBadRequest && hasImages && looksBadImage(body):
		return fmt.Errorf("%w: status %d: %s", ErrBadImage, status, detail)
	default:
		return fmt.Errorf("ark image: status %d: %s", status, detail)
	}
}

func looksBlocked(body []byte) bool {
	lower := strings.ToLower(string(body))
	for _, word := range []string{"sensitive", "policy", "content", "block", "审核", "违规"} {
		if strings.Contains(lower, word) {
			return true
		}
	}
	return false
}

// looksBadImage — 图生图特有的 400（参考图格式/尺寸/大小不合规）。
// 只在请求带参考图时调用，避免把文生图的普通 400 误判成参考图问题。
func looksBadImage(body []byte) bool {
	lower := strings.ToLower(string(body))
	// 明确指向参考图的短语优先：即使 body 里带 size / prompt，也按参考图问题处理。
	for _, word := range []string{
		"reference image", "input image", "参考图", "图片格式", "图片尺寸", "图片过大",
	} {
		if strings.Contains(lower, word) {
			return true
		}
	}
	// 普通 size / prompt 是请求参数问题，不是参考图问题；排除 "invalid image size" 这类。
	if strings.Contains(lower, "size") || strings.Contains(lower, "prompt") {
		return false
	}
	for _, word := range []string{"image format", "image dimension", "image too large"} {
		if strings.Contains(lower, word) {
			return true
		}
	}
	return false
}

// 方舟未开通模型时回 404 ModelNotOpen（错误体里有 code/message），与「路径错」区分开。
func looksModelNotOpen(body []byte) bool {
	lower := strings.ToLower(string(body))
	return strings.Contains(lower, "modelnotopen") || strings.Contains(lower, "not activated")
}

func snippet(body []byte) string {
	const max = 300
	if len(body) > max {
		return string(body[:max]) + "…"
	}
	return string(body)
}
