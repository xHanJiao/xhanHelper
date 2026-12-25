package tool

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
	"xhan-helper/internal/logging/logtest"
)

func captureWebLog(t *testing.T) *logtest.Buffer {
	t.Helper()
	return logtest.Capture(t)
}

// TestWebCoverage_FailMessages 覆盖所有 reason 的文案映射与 detail/request_id 拼接。
func TestWebCoverage_FailMessages(t *testing.T) {
	cases := []struct {
		status int
		reason string
		want   string
	}{
		{400, "bad_request", "请求不合法"},
		{401, "bad_key", "API Key 无效"},
		{402, "insufficient_balance", "余额不足"},
		{403, "blocked", "目标站点拒绝访问"},
		{429, "rate_limited", "触发限流"},
		{408, "timeout", "请求超时"},
		{0, "canceled", "请求已取消"},
		{0, "network_error", "网络请求失败"},
		{0, "dns_error", "域名解析失败"},
		{0, "private_address", "内网地址"},
		{0, "unsupported_content", "不是可抓取的网页"},
		{404, "not_found", "目标页面不存在"},
		{500, "target_error", "目标站点返回错误"},
		{0, "upstream_only", "抓取服务侧的失败"},
		{0, "error_page", "错误页"},
		{503, "upstream_error", "联网服务暂时不可用"},
		{418, "http_error", "联网请求失败（418）"},
		{0, "unknown", "联网请求失败"},
	}
	for _, c := range cases {
		got := webFailMessage(c.status, c.reason, "", "")
		if !strings.Contains(got, c.want) {
			t.Errorf("reason=%s status=%d: got %q, want contains %q", c.reason, c.status, got, c.want)
		}
	}
	got := webFailMessage(0, "timeout", "本地探测：连接超时", "req-1")
	if !strings.Contains(got, "本地探测：连接超时") || !strings.Contains(got, "request_id: req-1") {
		t.Fatalf("detail/request_id 应拼进文案, got %q", got)
	}
}

func TestWebCoverage_QuotaDBErrorDegrades(t *testing.T) {
	tool, _ := newWebTestTool(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}, nil, &fakeWebQuota{limit: 100, err: errors.New("forced db failure")})
	logs := captureWebLog(t)
	res := execWeb(t, tool, "search", `{"query":"x"}`)
	if res.Success || !strings.Contains(res.Error, "额度校验失败") {
		t.Fatalf("额度库故障应拒绝执行并给通用文案, got %+v", res)
	}
	if !strings.Contains(logs.String(), "额度校验失败") {
		t.Fatalf("库故障应留痕, got:\n%s", logs.String())
	}
}

func TestWebCoverage_UnclassifiedFail(t *testing.T) {
	tool, _ := newWebTestTool(t, func(http.ResponseWriter, *http.Request) {}, nil, nil)
	logs := captureWebLog(t)
	res := tool.fail(errors.New("plain failure"))
	if res.Success || !strings.Contains(res.Error, "请求失败，稍后重试") {
		t.Fatalf("未分类错误应给通用文案, got %+v", res)
	}
	if !strings.Contains(logs.String(), "未分类失败") {
		t.Fatalf("未分类错误应留痕, got:\n%s", logs.String())
	}
}

func TestWebCoverage_FetchEdges(t *testing.T) {
	tool, _ := newWebTestTool(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`not-json`))
	}, nil, nil)

	res := execWeb(t, tool, "fetch", `{bad`)
	if res.Success || !strings.Contains(res.Error, "参数解析失败") {
		t.Fatalf("坏参数应报错, got %+v", res)
	}

	longURL := "https://example.com/" + strings.Repeat("a", 9000)
	res = execWeb(t, tool, "fetch", string(mustMarshal(t, map[string]any{"url": longURL})))
	if res.Success || !strings.Contains(res.Error, "URL 过长") {
		t.Fatalf("超长 URL 应报错, got %+v", res)
	}

	res = execWeb(t, tool, "fetch", `{"url":"https://example.com/page"}`)
	if res.Success || !strings.Contains(res.Error, "无法解析的内容") {
		t.Fatalf("坏响应应报错, got %+v", res)
	}
}

func TestWebCoverage_FetchProbeLocalStage(t *testing.T) {
	tool, _ := newWebTestTool(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"message":"failed to fetch URL"}}`))
	}, nil, nil)
	for _, reason := range []string{"private_address", "bad_url"} {
		tool.probe = func(context.Context, string) (string, string, int) {
			return reason, "", 0
		}
		res := execWeb(t, tool, "fetch", `{"url":"https://example.com/private"}`)
		if res.Success {
			t.Fatalf("%s 应判失败", reason)
		}
		var detail struct {
			Stage string `json:"stage"`
		}
		if err := json.Unmarshal(res.Data, &detail); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if detail.Stage != "local" {
			t.Fatalf("%s 应归 local, got %q", reason, detail.Stage)
		}
	}
}

func TestWebCoverage_PostCanceledDuringRetry(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	tool, _ := newWebTestTool(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}, nil, nil)
	tool.retryDelay = time.Hour
	// 第一次 429 之后、重试等待期间取消，走 ctx.Done 分支。
	time.AfterFunc(20*time.Millisecond, cancel)
	_, err := tool.post(ctx, "/v1/tools/search", map[string]string{"query": "x"})
	var ue *webUpstreamError
	if !errors.As(err, &ue) || ue.Reason != "canceled" {
		t.Fatalf("重试等待被取消应归 canceled, got %v", err)
	}
}

func TestWebCoverage_PostMarshalError(t *testing.T) {
	tool, _ := newWebTestTool(t, func(http.ResponseWriter, *http.Request) {}, nil, nil)
	logs := captureWebLog(t)
	_, err := tool.post(context.Background(), "/v1/tools/search", func() {})
	var ue *webUpstreamError
	if !errors.As(err, &ue) || ue.Stage != "local" || ue.Reason != "bad_request" {
		t.Fatalf("序列化失败应归 local/bad_request, got %v", err)
	}
	if !strings.Contains(logs.String(), "请求序列化失败") {
		t.Fatalf("序列化失败应留痕, got:\n%s", logs.String())
	}
}

func TestWebCoverage_PostTransportError(t *testing.T) {
	tool := &WebTool{client: &http.Client{Timeout: time.Second}, baseURL: "http://127.0.0.1:1"}
	logs := captureWebLog(t)
	_, err := tool.post(context.Background(), "/v1/tools/search", map[string]string{"query": "x"})
	var ue *webUpstreamError
	if !errors.As(err, &ue) || ue.Reason == "" {
		t.Fatalf("网络错误应结构化返回, got %v", err)
	}
	if !strings.Contains(logs.String(), "请求失败") {
		t.Fatalf("网络错误应留痕, got:\n%s", logs.String())
	}
}

type errReadCloser struct{}

func (errReadCloser) Read([]byte) (int, error) { return 0, errors.New("forced read failure") }
func (errReadCloser) Close() error             { return nil }

type errBodyTransport struct{}

func (errBodyTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Body: errReadCloser{}, Header: make(http.Header)}, nil
}

func TestWebCoverage_DoOnceErrors(t *testing.T) {
	t.Run("bad url", func(t *testing.T) {
		tool := &WebTool{baseURL: "://bad"}
		if _, _, err := tool.doOnce(context.Background(), "/x", nil); err == nil {
			t.Fatal("非法 baseURL 应报错")
		}
	})
	t.Run("read body error", func(t *testing.T) {
		tool := &WebTool{client: &http.Client{Transport: errBodyTransport{}}, baseURL: "http://example.com"}
		status, data, err := tool.doOnce(context.Background(), "/x", nil)
		if err == nil || !strings.Contains(err.Error(), "读取响应失败") || status != http.StatusOK || data != nil {
			t.Fatalf("读响应失败应带状态码返回错误, got status=%d data=%v err=%v", status, data, err)
		}
	})
	t.Run("http_error reason", func(t *testing.T) {
		if got := webReasonForStatus(http.StatusTeapot); got != "http_error" {
			t.Fatalf("418 应归 http_error, got %q", got)
		}
	})
}

func TestWebCoverage_ProbeEdges(t *testing.T) {
	reason, _, status := probeFetchTarget(context.Background(), "http://no-such-host-for-coverage.invalid/")
	if reason != "dns_error" || status != 0 {
		t.Fatalf("不存在域名应归 dns_error, got reason=%q status=%d", reason, status)
	}
	if reason, _ := classifyTargetResponse(http.StatusTeapot, "text/html"); reason != "target_error" {
		t.Fatalf("418 应归 target_error, got %q", reason)
	}
}

func TestWebCoverage_SearchEdges(t *testing.T) {
	tool, _ := newWebTestTool(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`not-json`))
	}, nil, nil)
	res := execWeb(t, tool, "search", `{"query":"x"}`)
	if res.Success || !strings.Contains(res.Error, "无法解析的内容") {
		t.Fatalf("搜索坏响应应报错, got %+v", res)
	}

	if got := cleanSearchURL("http://[::1"); got != "http://[::1" {
		t.Fatalf("非法 URL 应原样返回, got %q", got)
	}
}

func TestWebCoverage_QuotaSuccess(t *testing.T) {
	tool, hits := newWebTestTool(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"results":[]}`))
	}, nil, &fakeWebQuota{limit: 100})
	res := execWeb(t, tool, "search", `{"query":"x"}`)
	if !res.Success {
		t.Fatalf("额度内应放行, got %+v", res)
	}
	if *hits != 1 {
		t.Fatalf("应只请求上游一次, got %d", *hits)
	}
}

// 上游非 200 的日志只记状态和响应长度，不含响应正文。
func TestWebCoverage_Non200LogsNoBody(t *testing.T) {
	tool, _ := newWebTestTool(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		io.WriteString(w, "SECRET_WEB_UPSTREAM_BODY")
	}, nil, nil)
	tool.retryDelay = time.Millisecond
	logs := captureWebLog(t)
	_, err := tool.post(context.Background(), "/v1/tools/search", map[string]string{"query": "x"})
	if err == nil {
		t.Fatal("502 应返回错误")
	}
	out := logs.String()
	if strings.Contains(out, "SECRET_WEB_UPSTREAM_BODY") {
		t.Fatalf("非 200 日志泄漏响应正文: %s", out)
	}
	if !strings.Contains(out, "body_len") || !strings.Contains(out, "502") {
		t.Fatalf("非 200 日志应记状态与 body_len: %s", out)
	}
}
