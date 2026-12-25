package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"go.uber.org/zap"
	"xhan-helper/internal/config"
	"xhan-helper/internal/logging"
)

const (
	// webQuotaProvider — 每日额度的计费主体名。expires_at 设为明日零点，靠 SearchUsageRepo
	// 「expires_at 变化即清零」的机制实现按天滚动（见 service/search_usage_repo.go）。
	webQuotaProvider = "deepseek_web"
	webMaxCount      = 20  // 模型可选条数上限（API 支持 50，此处按 token 预算收紧）
	webMaxQueryRunes = 128 // API 硬限制
	webMaxRespBytes  = 8 << 20
	webRetryDelay    = 800 * time.Millisecond
	webProbeTimeout  = 5 * time.Second // 上游 404 后本地探测的超时
)

// WebQuota — 每日调用额度的最小依赖。生产实现 = service.SearchUsageRepo。
type WebQuota interface {
	TryUse(ctx context.Context, provider string, totalQuota int, expiresAt time.Time, initialUsed int) (int, error)
}

// webUpstreamError — 上游/网络失败的结构化信息：既要给模型可读文案，也要给可判断的字段。
type webUpstreamError struct {
	Stage        string // 哪一层给出结论：api（DeepSeek 接口）/ target（目标站点或到它的网络）/ page（内容质量问题）/ local（我们自己的拦截）
	Status       int    // 仅 stage=api 时有意义：DeepSeek 接口的 HTTP 状态码
	TargetStatus int    // 仅 stage=target 且 ≥400 时有意义：目标站的 HTTP 状态码
	Reason       string // 分类：not_found / dns_error / blocked / unsupported_content / error_page ...
	Message      string // 上游 error.message（已剔除 request_id 与本地探测注记）
	RequestID    string // 上游 request_id，便于找官方核对
}

func (e *webUpstreamError) Error() string {
	return fmt.Sprintf("status=%d reason=%s message=%s", e.Status, e.Reason, e.Message)
}

// WebTool — 联网工具：DeepSeek 官方 Search（网页搜索）+ Fetch（网页正文抓取）。
// P3 起归入 worker 的 content 组；两个函数均只读。
type WebTool struct {
	client                *http.Client
	baseURL               string
	apiKey                string
	searchCount           int
	searchMaxChars        int
	searchSummaryMaxChars int
	maxContentChars       int
	dailyLimit            int      // <0 = 不限制
	quota                 WebQuota // nil = 不限制
	retryDelay            time.Duration
	// probe — 上游 fetch 失败后本地探一次，用于区分 dns/超时/反爬/不支持的类型；测试可替换。
	probe func(ctx context.Context, target string) (reason, detail string, targetStatus int)
}

// NewWebTool 创建联网工具。quota 为 nil 或 cfg.DailyLimit < 0 时不做额度限制。
func NewWebTool(cfg config.WebToolsConfig, quota WebQuota) *WebTool {
	return &WebTool{
		client:                &http.Client{Timeout: time.Duration(cfg.TimeoutSeconds) * time.Second},
		baseURL:               strings.TrimRight(cfg.BaseURL, "/"),
		apiKey:                cfg.APIKey,
		searchCount:           cfg.SearchCount,
		searchMaxChars:        cfg.SearchMaxChars,
		searchSummaryMaxChars: cfg.SearchSummaryMaxChars,
		maxContentChars:       cfg.MaxContentChars,
		dailyLimit:            cfg.DailyLimit,
		quota:                 quota,
		retryDelay:            webRetryDelay,
		probe:                 probeFetchTarget,
	}
}

func (t *WebTool) Name() string { return "web" }

func (t *WebTool) Description() string {
	return "联网：search 搜索网页，fetch 抓取指定 URL 的正文（已清洗为 Markdown）。" +
		"search 可按需多次调用、换关键词补搜，不必为减少调用次数牺牲检索质量；结果全部进入上下文，先用摘要挑来源，需要原文时再对选中的 URL 调 fetch。" +
		"JS 渲染页或需要点击交互时，enable browser 组（需要 Mac 客户端在线）。"
}

func (t *WebTool) Catalog() (CatalogEntry, bool) {
	return CatalogEntry{
		ShortDesc: "联网。搜索网页 / 抓取网页正文（DeepSeek 官方 Search/Fetch）。",
		Funcs:     []string{"search", "fetch"},
		Groups:    []string{WorkerGroupContent, WorkerGroupBrowser},
	}, true
}

func (t *WebTool) ReadOnlyFuncs() map[string]bool { return AllReadOnly(t) }

func (t *WebTool) Functions() []FuncSchema {
	return []FuncSchema{
		{
			Name:    "search",
			Display: "联网搜索",
			Description: "按关键词搜索网页，返回标题、链接与摘要（摘要会截短，够判断是否值得细读；结果过大时只返回前段并给 raw_id，可用 raw_content.read 分段读完整结果）。" +
				"query 支持搜索语法：site:github.com、-site:example.com 排除站点、-词 排除关键词、\"精确短语\"、lang:zh,en、after:2025-01-01、before:2026-06-01。" +
				"问时效性问题（本月/最近/今年/最新）必须带 recent——搜索器不会自己把「10月」理解成今年。" +
				"结果里的 date 是上架/索引时间，可能不准，不要当作发布时间下断言；返回体里的 today 是服务端当天日期。",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"query": map[string]interface{}{
						"type":        "string",
						"description": "搜索词（≤128 字符），可用 site:/after:/before:/lang:/引号等语法收窄范围",
					},
					"count": map[string]interface{}{
						"type":        "integer",
						"description": fmt.Sprintf("返回条数，1–%d（不传用默认 %d）。超出上限会夹取，返回体里的 requested_count/returned_count 会说明实际值", webMaxCount, t.searchCount),
					},
					"recent": map[string]interface{}{
						"type":        "string",
						"enum":        []string{"day", "week", "month", "year"},
						"description": "只取最近一段时间的网页（day/week/month/year）。时效敏感的问题必须带，工具会自动换算成 after:日期",
					},
					"need_content": map[string]interface{}{
						"type":        "boolean",
						"description": "是否同时返回正文（默认 false）。正文很占 token，通常改为对选中的 URL 调 fetch",
					},
				},
				"required": []string{"query"},
			},
		},
		{
			Name:        "fetch",
			Display:     "抓取网页",
			Description: "抓取单个网页正文，返回 Markdown。适合官方文档/文章/百科等静态页；JS 渲染页、反爬站点、PDF 等非网页内容会失败（失败结果带 stage 与 reason：dns_error/timeout/blocked/unsupported_content/not_found/error_page，便于决定重试还是换来源）。正文超过上限时只返回前段并给 raw_id，可用 raw_content.read 分段读完整正文。",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"url": map[string]interface{}{
						"type":        "string",
						"description": "网页 URL（完整的 http/https 地址）",
					},
				},
				"required": []string{"url"},
			},
		},
	}
}

func (t *WebTool) Execute(ec *ExecuteContext, funcName string, args json.RawMessage) *Result {
	switch funcName {
	case "search":
		return t.search(ec.Ctx, args)
	case "fetch":
		return t.fetch(ec.Ctx, args)
	default:
		return &Result{Success: false, Error: fmt.Sprintf("未知函数: %s", funcName)}
	}
}

// ---------- 额度 ----------

// useQuota 预扣一次调用额度，返回非空字符串即失败文案（可直接展示给模型）。
// 口径：请求前预扣 —— 失败的请求也占额度（与上游是否计费无关；这道闸防的是把搜索当循环用）。
func (t *WebTool) useQuota(ctx context.Context) string {
	if t.quota == nil || t.dailyLimit < 0 {
		return ""
	}
	now := time.Now().In(config.BJ)
	expiresAt := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).AddDate(0, 0, 1)
	used, err := t.quota.TryUse(ctx, webQuotaProvider, t.dailyLimit, expiresAt, 0)
	if err != nil {
		// 额度用尽也走 error（repo 的设计），靠 used 达到上限区分「正常超限」与「DB 故障」
		if used >= t.dailyLimit {
			return fmt.Sprintf("今日联网额度已用完（%d/%d，明日 00:00 重置）。不要再重试；需要继续联网请派 task 子任务（tools 指定 browser 组，需 Mac 客户端在线）。", used, t.dailyLimit)
		}
		// 不把 DB 内部细节（表名/索引名/SQL）喂给模型，技术细节只进日志
		logging.L().Error("[web] 额度校验失败", zap.Error(err))
		return "额度校验失败，本次联网未执行（服务端错误，已记录日志）"
	}
	return ""
}

// ---------- 错误呈现 ----------

// fail 把 error 转成 Result：人类可读文案进 Error，可机器判断的字段进 Data。
func (t *WebTool) fail(err error) *Result {
	var ue *webUpstreamError
	if errors.As(err, &ue) {
		return t.failResult(ue.Stage, ue.Status, ue.TargetStatus, ue.Reason, ue.Message, ue.RequestID)
	}
	logging.L().Error("[web] 未分类失败", zap.Error(err))
	return &Result{Success: false, Error: "请求失败，稍后重试"}
}

// failResult 组装失败结果，并按 stage 决定哪些字段有资格出现：
//   - stage=api    → 只出 api_status（>0 时）
//   - stage=target → 只出 target_status（≥400 时；2xx/3xx/206 一律不露）
//   - stage=page / local → 两个状态码都不出现
func (t *WebTool) failResult(stage string, apiStatus, targetStatus int, reason, detail, requestID string) *Result {
	switch stage {
	case "api":
		targetStatus = 0
	case "target":
		apiStatus = 0
		if targetStatus < 400 {
			targetStatus = 0
		}
	default:
		apiStatus, targetStatus = 0, 0
	}
	data, err := json.Marshal(struct {
		Stage        string `json:"stage"`
		APIStatus    int    `json:"api_status,omitempty"`
		TargetStatus int    `json:"target_status,omitempty"`
		Reason       string `json:"reason"`
		Detail       string `json:"detail,omitempty"`
		RequestID    string `json:"request_id,omitempty"`
	}{Stage: stage, APIStatus: apiStatus, TargetStatus: targetStatus, Reason: reason, Detail: detail, RequestID: requestID})
	if err != nil {
		logging.L().Error("[web] 失败结果序列化失败", zap.Error(err))
		return &Result{Success: false, Error: webFailMessage(apiStatus, reason, detail, requestID)}
	}
	return &Result{Success: false, Error: webFailMessage(apiStatus, reason, detail, requestID), Data: data}
}

// webFailMessage 把分类翻成模型可据此行动的文案。
func webFailMessage(status int, reason, detail, requestID string) string {
	var msg string
	switch reason {
	case "bad_request":
		msg = "请求不合法（400）"
	case "bad_key":
		msg = "DeepSeek API Key 无效（401），联网不可用"
	case "insufficient_balance":
		msg = "DeepSeek 余额不足（402），联网不可用"
	case "blocked":
		msg = "目标站点拒绝访问（反爬/需登录），换其他来源"
	case "rate_limited":
		msg = "触发限流，退避后重试或减少调用次数"
	case "timeout":
		msg = "请求超时，稍后重试"
	case "canceled":
		msg = "请求已取消"
	case "network_error":
		msg = "网络请求失败，稍后重试"
	case "dns_error":
		msg = "域名解析失败（域名不存在或 DNS 不可用），核对 URL"
	case "private_address":
		msg = "URL 指向内网地址，已拒绝（只允许公网页面）"
	case "unsupported_content":
		msg = "目标不是可抓取的网页（PDF/压缩包/二进制等），换其他来源"
	case "not_found":
		msg = "目标页面不存在（404），核对 URL"
	case "target_error":
		msg = "目标站点返回错误，稍后或换来源重试"
	case "upstream_only":
		msg = "目标站点本身可访问，是抓取服务侧的失败（其网络受限或被其策略拦），换来源或稍后重试"
	case "error_page":
		msg = "抓到的是一张错误页（上游返回 200，正文是 404/空壳页），换来源或核对 URL"
	case "upstream_error":
		msg = "联网服务暂时不可用（5xx），稍后重试"
	default:
		if status > 0 {
			msg = fmt.Sprintf("联网请求失败（%d）", status)
		} else {
			msg = "联网请求失败"
		}
	}
	if detail != "" {
		msg += "；" + detail
	}
	if requestID != "" {
		msg += "（request_id: " + requestID + "）"
	}
	return msg
}
