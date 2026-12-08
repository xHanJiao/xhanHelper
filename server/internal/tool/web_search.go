package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"xhan-helper/internal/config"
)

// ---------- search ----------

type webSearchItem struct {
	Title    string `json:"title"`
	URL      string `json:"url"`
	Summary  string `json:"summary,omitempty"`
	SiteName string `json:"site_name,omitempty"`
	Date     string `json:"date,omitempty"`
	Content  string `json:"content,omitempty"`
}

func (t *WebTool) search(ctx context.Context, args json.RawMessage) *Result {
	var a struct {
		Query       string `json:"query"`
		Count       *int   `json:"count"` // 指针：区分「没传」与显式 count=0
		Recent      string `json:"recent"`
		NeedContent bool   `json:"need_content"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("参数解析失败: %v", err)}
	}
	query := strings.TrimSpace(a.Query)
	if query == "" {
		return &Result{Success: false, Error: "query 不能为空"}
	}
	if n := utf8.RuneCountInString(query); n > webMaxQueryRunes {
		return &Result{Success: false, Error: fmt.Sprintf(
			"query 过长（%d 字符，上限 %d）。请提炼关键词后重试，不要整段贴入", n, webMaxQueryRunes)}
	}

	requested := t.searchCount
	if a.Count != nil {
		requested = *a.Count
		if requested < 1 {
			return &Result{Success: false, Error: fmt.Sprintf("count 需 ≥1（不传用默认 %d，上限 %d）", t.searchCount, webMaxCount)}
		}
	}
	count := requested
	if count > webMaxCount {
		count = webMaxCount
	}

	if a.Recent != "" {
		days, ok := webRecentWindows[strings.ToLower(strings.TrimSpace(a.Recent))]
		if !ok {
			return &Result{Success: false, Error: "recent 只能是 day/week/month/year"}
		}
		query = appendWebAfter(query, days)
	}

	if msg := t.useQuota(ctx); msg != "" {
		return &Result{Success: false, Error: msg}
	}

	raw, err := t.post(ctx, "/v1/tools/search", map[string]interface{}{
		"query":        query,
		"count":        count,
		"need_content": a.NeedContent,
	})
	if err != nil {
		return t.fail(err)
	}

	var resp struct {
		Results []webSearchRaw `json:"results"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		log.Printf("[web] search 响应解析失败: %v", err)
		return &Result{Success: false, Error: "搜索服务返回了无法解析的内容"}
	}

	items := t.shapeSearchResults(resp.Results)
	out := struct {
		Today          string          `json:"today"`
		RequestedCount int             `json:"requested_count"`
		ReturnedCount  int             `json:"returned_count"`
		Results        []webSearchItem `json:"results"`
		Truncated      bool            `json:"truncated,omitempty"`
		Note           string          `json:"note,omitempty"`
	}{Today: time.Now().In(config.BJ).Format("2006-01-02"), RequestedCount: requested}
	if len(items) == 0 {
		out.Results = []webSearchItem{}
		out.Note = "没有匹配结果（或结果质量过低被过滤）。可换个关键词，或去掉 site:/after: 等限定后重试"
	}
	// 总预算：摘要 + 正文合计不超过 maxContentChars；超了就不再追加后续条目。
	budget := t.searchMaxChars
	for _, item := range items {
		cost := utf8.RuneCountInString(item.Summary) + utf8.RuneCountInString(item.Content)
		if len(out.Results) > 0 && budget-cost < 0 {
			out.Truncated = true
			break
		}
		budget -= cost
		out.Results = append(out.Results, item)
	}
	out.ReturnedCount = len(out.Results)
	if out.Truncated {
		// 只给模型真能执行的建议：search_max_chars 是服务端配置，模型拧不到
		out.Note = fmt.Sprintf("结果被服务端预算截断，只返回前 %d/%d 条；如需更多请减少 count 或关闭 need_content 后重试",
			out.ReturnedCount, len(items))
	}

	data, err := json.Marshal(out)
	if err != nil {
		log.Printf("[web] search 结果序列化失败: %v", err)
		return &Result{Success: false, Error: "搜索结果序列化失败"}
	}
	return &Result{Success: true, Data: data}
}

// webSearchRaw — 上游 search 结果里我们关心的字段（其余 snippet/site_icon/authority 不透出）。
type webSearchRaw struct {
	Title       string  `json:"title"`
	URL         string  `json:"url"`
	Summary     string  `json:"summary"`
	Content     string  `json:"content"`
	SiteName    *string `json:"site_name"`
	Date        *string `json:"date"`
	RerankScore float64 `json:"rerank_score"`
}

// shapeSearchResults 把上游结果清洗成给模型的样子：
//   - 丢空标题、按清洗后的 URL 去重
//   - 去掉 utm/affiliate 等跟踪参数（上游会返回同文不同源的脏链接）
//   - 官方说 rerank_score ≥1.5 为优质；留 1.0 当底线，但至少保留 3 条（避免把长尾查询清空）
//   - 正文做 Markdown 转义还原（上游清洗器会把标点全转义，直接把 JSON/表格/标题毁掉）
func (t *WebTool) shapeSearchResults(in []webSearchRaw) []webSearchItem {
	items := make([]webSearchItem, 0, len(in))
	scores := make([]float64, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, r := range in {
		title := strings.TrimSpace(unescapeMarkdown(r.Title))
		if title == "" {
			continue
		}
		link := cleanSearchURL(strings.TrimSpace(r.URL))
		if link == "" || seen[link] {
			continue
		}
		seen[link] = true

		// need_content=true 时上游同时给 summary 和 content：只留 content，避免同一篇正文占两遍预算。
		// content 缺失（个别结果抽不出正文）才回退用 summary。
		item := webSearchItem{Title: title, URL: link}
		if r.Content != "" {
			item.Content = truncateRunes(cleanArticleContent(unescapeMarkdown(r.Content)), t.maxContentChars)
		}
		if item.Content == "" {
			item.Summary = r.Summary
		}
		if r.SiteName != nil {
			item.SiteName = *r.SiteName
		}
		if r.Date != nil {
			item.Date = *r.Date
		}
		items = append(items, item)
		scores = append(scores, r.RerankScore)
	}

	if len(items) > 3 {
		keptItems := make([]webSearchItem, 0, len(items))
		for i, item := range items {
			if scores[i] < 1.0 {
				continue
			}
			keptItems = append(keptItems, item)
		}
		if len(keptItems) >= 3 {
			items = keptItems
		}
	}
	return items
}

// webRecentWindows — recent 参数 → 回溯天数（day=当天）。
var webRecentWindows = map[string]int{
	"day": 0, "week": 7, "month": 30, "year": 365,
}

// appendWebAfter 把 recent 换算成搜索语法 after:YYYY-MM-DD；query 里已有限定就不重复加。
func appendWebAfter(query string, days int) string {
	if strings.Contains(query, "after:") {
		return query
	}
	return strings.TrimSpace(query) + " after:" + time.Now().In(config.BJ).AddDate(0, 0, -days).Format("2006-01-02")
}

// webTrackingParams 需要从结果 URL 里剥掉的跟踪/联盟参数（只保留确实无害的常见集合）。
var webTrackingParams = map[string]bool{
	"gclid": true, "fbclid": true, "spm": true, "scm": true,
	"share_token": true, "partner": true, "aff": true, "affiliate": true,
	"p_source": true, "p_type": true, "via": true,
}

func cleanSearchURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	changed := false
	for k := range q {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "utm_") || webTrackingParams[lk] {
			q.Del(k)
			changed = true
		}
	}
	if !changed {
		return raw
	}
	u.RawQuery = q.Encode()
	return u.String()
}
