package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go.uber.org/zap"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"
	"xhan-helper/internal/logging"
)

// ---------- HTTP ----------

var webRequestIDRe = regexp.MustCompile(`\s*\(request_id:\s*([0-9a-zA-Z-]+)\)`)

// post 发送 JSON 请求，返回响应体。对 408/429/5xx 自动重试一次（官方建议）。
// 失败一律返回 *webUpstreamError（含可判断的 reason 与上游 request_id），技术细节就地打日志。
func (t *WebTool) post(ctx context.Context, path string, payload interface{}) ([]byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		logging.L().Error("[web] 请求序列化失败", zap.Error(err))
		return nil, &webUpstreamError{Stage: "local", Reason: "bad_request", Message: err.Error()}
	}

	status, data, err := t.doOnce(ctx, path, body)
	if err == nil && retryableWebStatus(status) {
		select {
		case <-time.After(t.retryDelay):
		case <-ctx.Done():
			return nil, &webUpstreamError{Stage: "api", Reason: "canceled"}
		}
		status, data, err = t.doOnce(ctx, path, body)
	}
	if err != nil {
		logging.L().Error(fmt.Sprintf("[web] %s 请求失败", path), zap.Error(err))
		return nil, wrapWebNetworkError(err)
	}
	if status == http.StatusOK {
		return data, nil
	}

	logging.L().Warn("[web] 上游返回非 200", zap.String("path", path), zap.Int("status", status), zap.Int("body_len", len(data)))
	ue := &webUpstreamError{Stage: "api", Status: status, Reason: webReasonForStatus(status)}
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if jerr := json.Unmarshal(data, &e); jerr == nil && e.Error.Message != "" {
		clean, rid := splitWebRequestID(e.Error.Message)
		ue.Message, ue.RequestID = clean, rid
	}
	return nil, ue
}

func wrapWebNetworkError(err error) *webUpstreamError {
	e := &webUpstreamError{Stage: "api", Reason: "network_error", Message: err.Error()}
	var nerr net.Error
	switch {
	case errors.Is(err, context.Canceled):
		e.Reason = "canceled"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &nerr) && nerr.Timeout():
		e.Reason = "timeout"
	}
	return e
}

// splitWebRequestID 把上游 message 里的 "(request_id: xxx)" 摘出来单独展示。
func splitWebRequestID(msg string) (string, string) {
	m := webRequestIDRe.FindStringSubmatch(msg)
	if m == nil {
		return strings.TrimSpace(msg), ""
	}
	return strings.TrimSpace(webRequestIDRe.ReplaceAllString(msg, "")), m[1]
}

func (t *WebTool) doOnce(ctx context.Context, path string, body []byte) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+t.apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := t.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, webMaxRespBytes))
	if err != nil {
		return resp.StatusCode, nil, fmt.Errorf("读取响应失败: %w", err)
	}
	return resp.StatusCode, data, nil
}

func retryableWebStatus(status int) bool {
	return status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500
}

func webReasonForStatus(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "bad_request"
	case http.StatusUnauthorized:
		return "bad_key"
	case http.StatusPaymentRequired:
		return "insufficient_balance"
	case http.StatusForbidden:
		return "blocked"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusRequestTimeout:
		return "timeout"
	case http.StatusTooManyRequests:
		return "rate_limited"
	default:
		if status >= 500 {
			return "upstream_error"
		}
		return "http_error"
	}
}
