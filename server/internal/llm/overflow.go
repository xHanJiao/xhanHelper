package llm

import (
	"errors"
	"strings"
)

// contextOverflowKeywords — 各 provider 上下文超限错误文案的常见关键词（DeepSeek / Ark 等）。
var contextOverflowKeywords = []string{
	"context length",
	"maximum context",
	"context_length_exceeded",
	"too many tokens",
	"input length",
}

// IsContextOverflowText 判断错误文本是否表示上下文超限。
func IsContextOverflowText(text string) bool {
	low := strings.ToLower(text)
	for _, kw := range contextOverflowKeywords {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// IsContextOverflowError 判断错误是否为 provider 上下文超限：
// HTTP 400/413（StatusError）且 body 命中关键词；非 StatusError 时也识别文本关键词（用于流式 error 事件）。
// 只看 400/413 避免参数错 400 误触发恢复。
func IsContextOverflowError(err error) bool {
	if err == nil {
		return false
	}
	var status *StatusError
	if errors.As(err, &status) {
		if status.Code != 400 && status.Code != 413 {
			return false
		}
		return IsContextOverflowText(status.Body)
	}
	return IsContextOverflowText(err.Error())
}
