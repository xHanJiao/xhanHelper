package tool

import (
	"encoding/json"
	"fmt"
	"unicode/utf8"

	"xhan-helper/internal/config"
)

// WebRawRules — web.fetch / web.search 的 RawContentWrapper 规则。
// inner 返回完整清洗后内容；超过上限时把完整结果存 raw_contents 并返回投影：
//   - fetch：content 截到 max_content_chars，带 raw_id/total_chars/truncated/hint
//   - search：逐条 summary≤500 / content≤2500，总预算≤3500（超了截条并在 note 说明）
func WebRawRules(cfg config.WebToolsConfig) map[string]RawOverflowRule {
	maxContent := cfg.MaxContentChars
	if maxContent <= 0 {
		maxContent = 2500
	}
	summaryMax := cfg.SearchSummaryMaxChars
	if summaryMax <= 0 {
		summaryMax = 500
	}
	searchBudget := cfg.SearchMaxChars
	if searchBudget <= 0 {
		searchBudget = 3500
	}
	return map[string]RawOverflowRule{
		"fetch": {
			ThresholdChars: maxContent,
			MimeType:       "text/markdown",
			Untrusted:      true,
			Extract: func(data json.RawMessage) (string, bool, error) {
				var d struct {
					Content string `json:"content"`
				}
				if err := json.Unmarshal(data, &d); err != nil {
					return "", false, err
				}
				return d.Content, true, nil
			},
			Project: func(data json.RawMessage, rawID string, totalChars int) (json.RawMessage, error) {
				var d map[string]any
				if err := json.Unmarshal(data, &d); err != nil {
					return nil, err
				}
				content, _ := d["content"].(string)
				d["content"] = truncateRunes(content, maxContent)
				d["truncated"] = true
				d["raw_id"] = rawID
				d["total_chars"] = totalChars
				d["hint"] = fmt.Sprintf("正文超过上限，仅返回前 %d 字符；完整正文是 raw_id 对应的快照（不是实时状态），可调用 raw_content.read(raw_id, offset=...) 分段续读", maxContent)
				return json.Marshal(d)
			},
		},
		"search": {
			ThresholdChars: 0,
			MimeType:       "application/json",
			Untrusted:      true,
			Extract: func(data json.RawMessage) (string, bool, error) {
				var out webSearchData
				if err := json.Unmarshal(data, &out); err != nil {
					return "", false, err
				}
				if !webSearchNeedsProjection(out.Results, maxContent, summaryMax, searchBudget) {
					return "", false, nil
				}
				return string(data), true, nil
			},
			Project: func(data json.RawMessage, rawID string, totalChars int) (json.RawMessage, error) {
				var out webSearchData
				if err := json.Unmarshal(data, &out); err != nil {
					return nil, err
				}
				return projectWebSearch(out, rawID, totalChars, maxContent, summaryMax, searchBudget)
			},
		},
	}
}

// webItemCost — 投影后的单条代价（摘要 + 正文的 rune 数）。
func webItemCost(item webSearchItem) int {
	return utf8.RuneCountInString(item.Summary) + utf8.RuneCountInString(item.Content)
}

// webSearchNeedsProjection 判断完整条目是否存在需要截短/截条的内容。
func webSearchNeedsProjection(items []webSearchItem, maxContent, summaryMax, budget int) bool {
	remaining := budget
	for i, item := range items {
		content := item.Content
		summary := item.Summary
		if content != "" && utf8.RuneCountInString(content) > maxContent {
			return true
		}
		if summary != "" && utf8.RuneCountInString(summary) > summaryMax {
			return true
		}
		cost := webItemCost(webSearchItem{Content: content, Summary: summary})
		if i > 0 && remaining-cost < 0 {
			return true
		}
		remaining -= cost
	}
	return false
}

// projectWebSearch 按锁定数值投影 search 结果：逐条截短 + 总预算截条 + raw_id 指针 + note。
func projectWebSearch(out webSearchData, rawID string, totalChars, maxContent, summaryMax, budget int) (json.RawMessage, error) {
	totalItems := len(out.Results)
	projected := make([]webSearchItem, 0, totalItems)
	remaining := budget
	dropped := false
	for _, item := range out.Results {
		if item.Content != "" {
			item.Content = truncateRunes(item.Content, maxContent)
		}
		if item.Summary != "" {
			item.Summary = truncateRunes(item.Summary, summaryMax)
		}
		cost := webItemCost(item)
		if len(projected) > 0 && remaining-cost < 0 {
			dropped = true
			break
		}
		remaining -= cost
		projected = append(projected, item)
	}
	out.Results = projected
	out.ReturnedCount = len(projected)
	out.Truncated = true
	out.RawID = rawID
	out.TotalChars = totalChars
	out.Hint = "完整结果是 raw_id 对应的快照（不是实时状态）；可调用 raw_content.read(raw_id, offset=...) 分段读取"
	if dropped {
		// 只给模型真能执行的建议：search_max_chars 是服务端配置，模型拧不到
		out.Note = fmt.Sprintf("结果被服务端预算截断，只返回前 %d/%d 条；完整结果已存为 raw_id，可调用 raw_content.read(raw_id, offset=...) 分段读取；如需更多请减少 count 或关闭 need_content 后重试",
			len(projected), totalItems)
	} else {
		out.Note = "部分条目的摘要或正文已按长度上限截短；完整结果已存为 raw_id，可调用 raw_content.read(raw_id, offset=...) 分段读取"
	}
	return json.Marshal(out)
}
