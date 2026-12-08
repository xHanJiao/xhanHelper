package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"
)

// ---------- fetch ----------

func (t *WebTool) fetch(ctx context.Context, args json.RawMessage) *Result {
	var a struct {
		URL string `json:"url"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("参数解析失败: %v", err)}
	}
	target := strings.TrimSpace(a.URL)
	if msg := validateWebURL(target); msg != "" {
		return &Result{Success: false, Error: msg}
	}

	if msg := t.useQuota(ctx); msg != "" {
		return &Result{Success: false, Error: msg}
	}

	raw, err := t.post(ctx, "/v1/tools/fetch", map[string]string{"url": target})
	if err != nil {
		// 上游 404 只有一句 "failed to fetch URL"，本地探一次才能区分 dns/超时/反爬/不支持的类型
		var ue *webUpstreamError
		if errors.As(err, &ue) && ue.Status == http.StatusNotFound {
			reason, detail, targetStatus := t.probe(ctx, target)
			ue.Reason, ue.TargetStatus = reason, targetStatus
			// 结论来自目标站/网络就换 stage；私网拦截与非法 URL 归 local
			ue.Stage = "target"
			if reason == "private_address" || reason == "bad_url" {
				ue.Stage = "local"
			}
			if detail != "" {
				ue.Message = strings.TrimSpace(ue.Message + "；本地探测：" + detail)
			}
		}
		return t.fail(err)
	}

	var resp struct {
		Title   string `json:"title"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		log.Printf("[web] fetch 响应解析失败: %v", err)
		return &Result{Success: false, Error: "抓取服务返回了无法解析的内容"}
	}

	title := unescapeMarkdown(resp.Title)
	content := unescapeMarkdown(resp.Content)

	// 上游对 SPA/软 404 会返回 200 + 站点外壳（实测 api-docs 的死链就是这样）：正文短且带 not-found 文案
	if looksLikeWebErrorPage(title, content) {
		return t.failResult("page", 0, 0, "error_page",
			fmt.Sprintf("标题「%s」、正文 %d 字符", title, utf8.RuneCountInString(content)), "")
	}

	// 去掉页面外壳（APP 引导、互动计数、推荐位、弹幕表情墙），再按上限截断
	content = cleanArticleContent(content)

	truncated := utf8.RuneCountInString(content) > t.maxContentChars
	content = truncateRunes(content, t.maxContentChars)
	note := ""
	if content == "" {
		note = "该页面没有可提取的正文"
	}

	data, err := json.Marshal(struct {
		URL       string `json:"url"`
		Title     string `json:"title"`
		Content   string `json:"content"`
		Truncated bool   `json:"truncated,omitempty"`
		Note      string `json:"note,omitempty"`
	}{URL: target, Title: title, Content: content, Truncated: truncated, Note: note})
	if err != nil {
		log.Printf("[web] fetch 结果序列化失败: %v", err)
		return &Result{Success: false, Error: "抓取结果序列化失败"}
	}
	return &Result{Success: true, Data: data}
}

var webErrorPageMarkers = []string{
	"page not found", "404 not found", "页面不存在", "页面未找到", "该页面不存在", "找不到页面", "页面没有找到",
}

// looksLikeWebErrorPage 识别「上游 200 但内容是错误页」：正文很短 + 命中 not-found 文案。
// 阈值 800 字符是为了不误伤正常短页面（错误页通常只剩导航壳）。
func looksLikeWebErrorPage(title, content string) bool {
	if utf8.RuneCountInString(content) >= 800 {
		return false
	}
	low := strings.ToLower(title + "\n" + content)
	for _, m := range webErrorPageMarkers {
		if strings.Contains(low, m) {
			return true
		}
	}
	return false
}

// validateWebURL 校验抓取目标，返回非空字符串即失败原因。
func validateWebURL(raw string) string {
	if raw == "" {
		return "url 不能为空"
	}
	if len(raw) > 8192 {
		return "URL 过长（上限 8192 字符）"
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Sprintf("无效的 URL（需含 host 的 http/https 地址）: %s", raw)
	}
	if u.User != nil {
		return "URL 不允许携带用户名或密码"
	}
	return ""
}
