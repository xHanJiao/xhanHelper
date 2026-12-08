package tool

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// ---------- 本地探测（仅用于给 fetch 失败分类） ----------

// probeFetchTarget 本地探一次目标站点，把上游那句无类型的 404 拆成可行动的原因。
// 只取响应头，不解析正文；失败一律降级成粗分类，不让探测错误顶掉主错误。
// 第三个返回值是目标站自己的 HTTP 状态码（拿不到响应时为 0）。
func probeFetchTarget(ctx context.Context, target string) (reason, detail string, targetStatus int) {
	u, err := url.Parse(target)
	if err != nil || u.Host == "" {
		return "bad_url", "", 0
	}
	ctx, cancel := context.WithTimeout(ctx, webProbeTimeout)
	defer cancel()

	ips, err := net.DefaultResolver.LookupHost(ctx, u.Hostname())
	if err != nil {
		return "dns_error", err.Error(), 0
	}
	for _, s := range ips {
		ip := net.ParseIP(s)
		if ip == nil || isBlockedWebIP(ip) {
			// 不让模型把联网工具当内网探测器用
			return "private_address", "解析到受限地址: " + s, 0
		}
	}

	// 用 GET + Range 而不是 HEAD：不少站点对 HEAD 回 405，Range 只取首字节，代价可接受。
	// shortcut: 只校验首跳 DNS 与字面 IP，未防 DNS rebinding；要防需在 Dial 层固定解析结果。
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "bad_url", err.Error(), 0
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120 Safari/537.36")
	req.Header.Set("Range", "bytes=0-0")

	resp, err := (&http.Client{Timeout: webProbeTimeout}).Do(req)
	if err != nil {
		var nerr net.Error
		if errors.As(err, &nerr) && nerr.Timeout() {
			return "timeout", err.Error(), 0
		}
		return "unreachable", err.Error(), 0
	}
	resp.Body.Close()

	reason, detail = classifyTargetResponse(resp.StatusCode, resp.Header.Get("Content-Type"))
	return reason, detail, resp.StatusCode
}

// classifyTargetResponse 把目标站的响应映射成失败原因（纯函数，便于单测）。
// 限流单独归 rate_limited：它该退避重试，而不是换来源。
func classifyTargetResponse(status int, contentType string) (reason, detail string) {
	ct := strings.ToLower(contentType)
	switch {
	case status == http.StatusTooManyRequests:
		return "rate_limited", fmt.Sprintf("本地访问返回 %d（目标站限流，退避后重试）", status)
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return "blocked", fmt.Sprintf("本地访问返回 %d（反爬/需登录）", status)
	case status == http.StatusNotFound || status == http.StatusGone:
		return "not_found", fmt.Sprintf("本地访问返回 %d", status)
	case status >= 500:
		return "target_error", fmt.Sprintf("本地访问返回 %d", status)
	case isBinaryWebContentType(ct):
		return "unsupported_content", "Content-Type: " + ct
	case status < 400:
		// 我们这边打得通，说明是抓取服务侧的问题（其网络受限或被其策略拦），换来源或稍后重试都可能有效
		return "upstream_only", fmt.Sprintf("本地访问正常（%d），抓取服务侧失败", status)
	default:
		return "target_error", fmt.Sprintf("本地访问返回 %d", status)
	}
}

func isBlockedWebIP(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast()
}

func isBinaryWebContentType(ct string) bool {
	for _, p := range []string{"application/pdf", "application/zip", "application/octet-stream",
		"application/x-", "image/", "video/", "audio/"} {
		if strings.HasPrefix(ct, p) {
			return true
		}
	}
	return false
}
