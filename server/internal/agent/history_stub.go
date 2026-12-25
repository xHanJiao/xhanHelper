package agent

import (
	"encoding/json"
	"unicode/utf8"

	"go.uber.org/zap"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/tool"
)

// htmlGetToolName 是 html 工具 get 函数的扁平名（原生 FC 用 tool__func 拼接）。
const htmlGetToolName = "html__get"

// StubToolResultForHistory 把 UI 下发/历史展示里不该原样展示的工具结果换成 stub（保留给 UI 侧使用）。
// 返回 (内容, 是否替换)。toolName 形如 "html__get"；未知时传 ""。
// maxChars <= 0 表示不按大小兜底（下发就是这么用的）。
//
// 设计见 docs/design/tool-result-history/design.md：宁可不给，也不给被截断的残片。
func StubToolResultForHistory(content, toolName string, maxChars int) (string, bool) {
	if toolName == htmlGetToolName {
		if stub, ok := htmlOmittedStub(content); ok {
			return stub, true
		}
	}
	if maxChars > 0 && utf8.RuneCountInString(content) > maxChars {
		return omittedStub(content, toolName), true
	}
	return content, false
}

// htmlOmittedStub — 旧消息 UI 下发用：沿用 tool.HTMLGetStubData 的同一份判定/措辞
// （新消息首次发送前已由 ProjectionWrapper 换成 stub，这里只服务历史数据展示）。
func htmlOmittedStub(content string) (string, bool) {
	var envelope map[string]any
	if err := json.Unmarshal([]byte(content), &envelope); err != nil {
		return "", false
	}
	doc := envelope
	if data, ok := envelope["data"].(map[string]any); ok { // tool.Result 是 {success,data} 信封
		doc = data
	}
	stub, ok := tool.HTMLGetStubData(doc)
	if !ok {
		return "", false
	}
	b, err := json.Marshal(stub)
	if err != nil {
		// 退回原文（不是退回截断）：stub 生成失败不该把整条消息变成残片
		logging.L().Error("[agent] marshal html stub failed", zap.Error(err))
		return content, true
	}
	return string(b), true
}

// omittedStub — 超预算的通用兜底：不再头尾拼接，只说「历史里没带」。
func omittedStub(content, toolName string) string {
	hint := "结果过大，历史中不再携带；需要请重新调用该工具"
	stub := map[string]any{
		"omitted": true,
		"bytes":   len(content),
	}
	if toolName != "" {
		stub["tool"] = toolName
		hint = "结果过大，历史中不再携带；需要请重新调用 " + toolName
	}
	stub["hint"] = hint
	b, err := json.Marshal(stub)
	if err != nil {
		logging.L().Error("[agent] marshal omitted stub failed", zap.Error(err))
		return content
	}
	return string(b)
}
