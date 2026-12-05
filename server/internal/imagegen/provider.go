// Package imagegen 是图片生成的最薄 Provider 隔离层：工具/卡片/SSE 只知道接口，
// 方舟的 HTTP、尺寸映射、URL 下载和错误翻译都关在 ark.go。
package imagegen

import (
	"context"
	"errors"
)

// Ratios / Resolutions 是工具参数可选的枚举（v1 与方舟实现共享）。
var (
	Ratios      = []string{"1:1", "4:3", "3:4", "16:9", "9:16"}
	Resolutions = []string{"1K", "2K"}
)

// 可判断的失败类型；工具层翻译成人话，日志保留原始错误。
var (
	ErrAuth      = errors.New("imagegen: 鉴权失败或模型未开通")
	ErrRateLimit = errors.New("imagegen: 请求太频繁")
	ErrBlocked   = errors.New("imagegen: prompt 被平台拦截")
	ErrTimeout   = errors.New("imagegen: 生成或下载超时")
	ErrDownload  = errors.New("imagegen: 结果下载失败")
)

// Request — 一次生图请求（provider-neutral 的最小参数）。
type Request struct {
	Prompt     string
	Ratio      string // "4:3"
	Resolution string // "1K" | "2K"
}

// Output — 下载后的图片字节与展示所需的元信息。
type Output struct {
	Data          []byte
	Mime          string
	Width, Height int
}

// Provider — v1 只有 Ark 实现；测试用假实现。
type Provider interface {
	Name() string
	Generate(ctx context.Context, req Request) (Output, error)
}
