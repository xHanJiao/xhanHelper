package tool

import (
	"encoding/json"
	"fmt"
	"go.uber.org/zap"
	"xhan-helper/internal/logging"
)

// untrustedBrowserContentFuncs — 浏览器工具里会返回页面正文/标题/URL 的函数。
// 只有这些结果参与「同批预扫」（因为模型会直接读到页面可控文本）。
var untrustedBrowserContentFuncs = map[string]bool{
	"agent_browser_read":              true,
	"agent_browser_snapshot":          true,
	"agent_browser_get_text":          true,
	"agent_browser_get_value":         true,
	"agent_browser_get_title":         true,
	"agent_browser_get_url":           true,
	"agent_browser_list_tabs":         true,
	"agent_browser_get_media_sources": true,
	"agent_browser_open":              true, // 返回值含页面标题
}

// untrustedContentSource 判断工具结果是否会让模型直接读到页面内容。
func UntrustedContentSource(tc ToolCall) bool {
	switch tc.Tool {
	case "browser":
		return untrustedBrowserContentFuncs[tc.Function]
	case "web":
		return true
	case "task":
		var args struct {
			SubagentType string   `json:"subagent_type"`
			Tools        []string `json:"tools"`
		}
		if err := json.Unmarshal(tc.Args, &args); err != nil {
			// 参数不合法时工具本身会报错；这里不把一次坏 args 当作网页来源（留日志不静默）。
			logging.L().Error("[tool] task args parse failed, treat as trusted", zap.Error(err))
			return false
		}
		if args.SubagentType == "web_explore" {
			return true
		}
		// content 组含 web（联网抓取），browser 组直接读页面：都按不可信来源。
		for _, g := range args.Tools {
			if g == "browser" || g == "content" {
				return true
			}
		}
		return false
	default:
		return false
	}
}

// untrustedToolResult 判断一次成功工具结果是否带页面可控文本（用于来源信封）。
// 浏览器控制类工具（click/fill/scroll…）成功结果已不再回填 title/url，只剩 bool/导航标记，
// 因此不算；download 的文件名可能来自服务器响应头，仍算不可信。
func UntrustedToolResult(tc ToolCall) bool {
	if UntrustedContentSource(tc) {
		return true
	}
	return tc.Tool == "browser" && tc.Function == "agent_browser_download"
}

// ResultBoolFlag 读取 res.Data 顶层 JSON 对象里的 bool 字段；缺失返回 false。
// 解析失败记录日志后返回 false（坏 JSON 不静默吞错；来源判定保持既有降级语义）。
func ResultBoolFlag(res *Result, key string) bool {
	if res == nil || len(res.Data) == 0 {
		return false
	}
	var v map[string]json.RawMessage
	if err := json.Unmarshal(res.Data, &v); err != nil {
		logging.L().Error(fmt.Sprintf("[tool] ResultBoolFlag(%s): decode result data failed", key), zap.Error(err))
		return false
	}
	raw, ok := v[key]
	if !ok {
		return false
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err != nil {
		logging.L().Warn(fmt.Sprintf("[tool] ResultBoolFlag(%s): field is not bool", key), zap.Error(err))
		return false
	}
	return b
}

// IsUntrustedToolResult — 一次具体结果是否必须打来源信封。
// 成功：内容来源 / download / task 结果里的 untrusted 标记 / raw_content.read 的 untrusted 标记；
// 失败：内容来源或浏览器控制类——失败文案可能回显页面可控的 _blank href、链接文本、option 值、type 属性。
func IsUntrustedToolResult(tc ToolCall, res *Result) bool {
	if res == nil {
		return false
	}
	// task 的不可信性看 worker 实际是否读过 web/browser（结果里的 untrusted 标记），
	// 而不是按请求组一刀切——只改文档的 content worker 不该被当成网页来源。
	if tc.Tool == "task" && res.Success {
		return ResultBoolFlag(res, "untrusted")
	}
	// raw_content.read 按其 raw_contents.Untrusted 标记决定是否套来源信封（网页/浏览器原文回读不裸奔）。
	if tc.Tool == "raw_content" {
		return res.Success && ResultBoolFlag(res, "untrusted")
	}
	if res.Success {
		return UntrustedToolResult(tc)
	}
	return tc.Tool == "browser" || UntrustedContentSource(tc)
}

// UntrustedBrowserContentFunc 判断浏览器函数是否会返回页面可控内容（供 worker 结果溯源复用）。
func UntrustedBrowserContentFunc(funcName string) bool { return untrustedBrowserContentFuncs[funcName] }
