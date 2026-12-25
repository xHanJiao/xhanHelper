package middleware

import (
	"net/http"
	"net/textproto"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"xhan-helper/internal/logging"
	"xhan-helper/internal/view"
)

// API 契约版本：只有不兼容变更才递增 APIVersion；MinSupportedVersion 默认保持旧值
// （保留旧版兼容窗口），只有明确放弃旧客户端时才抬。缺 X-API-Version 按 1（机制上线前基线）。
const (
	APIVersion          = 1
	MinSupportedVersion = 1
)

const (
	HeaderAPIVersion     = "X-API-Version"
	HeaderClientPlatform = "X-Client-Platform"
	HeaderClientVersion  = "X-Client-Version"
	HeaderRequestID      = "X-Request-ID"
)

const requestMetaKey = "xhan.request_meta"

// RequestMeta 是每个请求的传输层通参（客户端平台/版本 + 服务端生成的请求号 + 契约号）。
type RequestMeta struct {
	RequestID     string
	APIVersion    int
	APIVersionSet bool   // 客户端是否带了 X-API-Version（缺失时按 1 兼容，日志记 api=?）
	APIVersionErr string // 非空 = X-API-Version 非法，由 RequireAPIVersion 拒 400
	Platform      string
	ClientVersion string
}

// RequestMetaMiddleware 解析并绑定请求通参；只绑定不拒绝（避免在 CORS 预检前挡请求）。
func RequestMetaMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		version, set, errMsg := parseAPIVersionHeader(c)
		meta := RequestMeta{
			RequestID:     uuid.NewString(),
			APIVersion:    version,
			APIVersionSet: set,
			APIVersionErr: errMsg,
			Platform:      sanitizeMetaValue(c.GetHeader(HeaderClientPlatform)),
			ClientVersion: sanitizeMetaValue(c.GetHeader(HeaderClientVersion)),
		}
		c.Header(HeaderRequestID, meta.RequestID)
		c.Header(HeaderAPIVersion, strconv.Itoa(APIVersion))
		c.Set(requestMetaKey, meta)
		c.Next()
	}
}

// MetaFrom 读取当前请求绑定的通参；未挂中间件时按 v1 基线语义兜底。
func MetaFrom(c *gin.Context) RequestMeta {
	if v, ok := c.Get(requestMetaKey); ok {
		if meta, ok := v.(RequestMeta); ok {
			return meta
		}
	}
	return RequestMeta{APIVersion: 1}
}

// apiVersionReject 是版本判定的纯函数：非法头优先，其次过旧/过新，否则 0 通过。
// 测试可注入任意 min/current 覆盖当前常量下不可达的分支，不修改生产常量。
func apiVersionReject(meta RequestMeta, min, current int) (status int, msg string) {
	if meta.APIVersionErr != "" {
		return http.StatusBadRequest, "X-API-Version 格式错误"
	}
	if meta.APIVersion < min {
		return http.StatusUpgradeRequired, "客户端版本过旧，请刷新页面或更新客户端"
	}
	if meta.APIVersion > current {
		return http.StatusUpgradeRequired, "服务端版本过旧，请稍后重试"
	}
	return 0, ""
}

// RequireAPIVersion 是 /api 的统一版本闸门。
// 豁免：/api/health、/api/share/*（浏览器导航/公开分享页）、/api/voice/asr（WebSocket 带不了头）、
// GET /api/images/:id/file（历史分享文档/PDF 导出原生 <img> 只带 Cookie；鉴权仍由接口自己执行）、
// 非 /api 路径（如 /images/* 与静态资源）以及 OPTIONS 预检。
func RequireAPIVersion() gin.HandlerFunc {
	return func(c *gin.Context) {
		p := c.Request.URL.Path
		if !isAPIPath(p) || c.Request.Method == http.MethodOptions || exemptAPIVersionPath(c.Request.Method, p) {
			c.Next()
			return
		}
		meta := MetaFrom(c)
		status, msg := apiVersionReject(meta, MinSupportedVersion, APIVersion)
		if status != 0 {
			logging.S().Infof("[api-version] reject %s %s rid=%s api=%s status=%d", c.Request.Method, p, meta.RequestID, metaLogAPIVersion(meta), status)
			view.JSONError(c, status, msg)
			return
		}
		c.Next()
	}
}

func parseAPIVersionHeader(c *gin.Context) (version int, set bool, errMsg string) {
	key := textproto.CanonicalMIMEHeaderKey(HeaderAPIVersion)
	values, ok := c.Request.Header[key]
	if !ok {
		return 1, false, ""
	}
	// 存在但空/多值/非严格 ASCII 十进制正整数（禁止 +1/01/0/负数/空白/小数/溢出）都是非法头。
	if len(values) != 1 {
		return 1, true, "invalid X-API-Version"
	}
	raw := values[0]
	if raw == "" || raw[0] == '0' {
		return 1, true, "invalid X-API-Version"
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return 1, true, "invalid X-API-Version"
		}
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < 1 {
		return 1, true, "invalid X-API-Version"
	}
	return v, true, ""
}

func isAPIPath(path string) bool {
	return path == "/api" || strings.HasPrefix(path, "/api/")
}

func exemptAPIVersionPath(method, path string) bool {
	switch {
	case path == "/api/health", path == "/api/voice/asr":
		return true
	case strings.HasPrefix(path, "/api/share/"):
		return true
	case method == http.MethodGet && isImageFileAPIPath(path):
		return true
	}
	return false
}

func isImageFileAPIPath(path string) bool {
	const prefix, suffix = "/api/images/", "/file"
	if !strings.HasPrefix(path, prefix) || !strings.HasSuffix(path, suffix) {
		return false
	}
	id := strings.TrimSuffix(strings.TrimPrefix(path, prefix), suffix)
	return id != "" && !strings.Contains(id, "/")
}

// sanitizeMetaValue 只留日志安全字符并截断到 64 字节，避免客户端头污染日志。
func sanitizeMetaValue(v string) string {
	v = strings.TrimSpace(v)
	var b strings.Builder
	for _, r := range v {
		if b.Len() >= 64 {
			break
		}
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			strings.ContainsRune("._+-:@/()", r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func metaLogAPIVersion(meta RequestMeta) string {
	if meta.APIVersionErr != "" {
		return "!"
	}
	if !meta.APIVersionSet {
		return "?"
	}
	return strconv.Itoa(meta.APIVersion)
}

func metaLogClient(meta RequestMeta) string {
	if meta.Platform == "" && meta.ClientVersion == "" {
		return "-"
	}
	platform := meta.Platform
	if platform == "" {
		platform = "-"
	}
	version := meta.ClientVersion
	if version == "" {
		version = "-"
	}
	return platform + "/" + version
}
