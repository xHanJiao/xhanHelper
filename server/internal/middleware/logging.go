package middleware

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// logBodyLimit — 请求体记入日志的字节上限
const logBodyLimit = 2000

// RequestLogger — HTTP/SSE 请求日志中间件
func RequestLogger(toolLogger *zap.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		meta := MetaFrom(c)
		requestID := meta.RequestID

		reqBody := peekBody(c)

		c.Next()

		duration := time.Since(start).Milliseconds()
		status := c.Writer.Status()
		api := metaLogAPIVersion(meta)
		client := metaLogClient(meta)

		safePath, safeQuery := sanitizeLogRequest(c.Request.URL.Path, c.Request.URL.RawQuery)
		fields := []zap.Field{
			zap.String("rid", requestID),
			zap.String("api", api),
			zap.String("client", client),
			zap.Int("status", status),
			zap.Int64("duration_ms", duration),
		}
		if strings.Contains(c.Writer.Header().Get("Content-Type"), "text/event-stream") {
			fields = append(fields, zap.String("body", reqBody))
			toolLogger.Info(fmt.Sprintf("[sse] %s %s", c.Request.Method, safePath), fields...)
		} else {
			fields = append(fields, zap.String("query", safeQuery), zap.String("body", reqBody))
			toolLogger.Info(fmt.Sprintf("[http] %s %s", c.Request.Method, safePath), fields...)
		}
	}
}

// redactedBodyPaths — 请求体含凭据的路径，日志一律不记内容（别把明文密码写进日志文件）。
var redactedBodyPaths = map[string]bool{
	"/api/auth/login":           true,
	"/api/auth/register":        true,
	"/api/auth/change-password": true,
	"/api/admin/users":          true,
}

// lengthOnlyBodyPaths — 对话正文可能包含隐私内容，只记长度，不记内容。
var lengthOnlyBodyPaths = map[string]bool{
	"/api/chat":             true,
	"/api/chat/tool-result": true,
}

// peekBody 取请求体开头用于日志，并把已读部分放回请求体（handler 照常读到完整内容）。
// 只有文本请求才记内容：图片上传这类二进制体会把整行日志刷成几 KB 乱码，
// 把紧随其后的真实错误日志顶出视野（曾经因此误判"没有日志"）。
func peekBody(c *gin.Context) string {
	path := c.Request.URL.Path
	if redactedBodyPaths[path] {
		return "<redacted:auth>" // 不读 body，handler 仍收到完整内容
	}
	if lengthOnlyBodyPaths[path] {
		if c.Request.ContentLength >= 0 {
			return fmt.Sprintf("<body %d bytes>", c.Request.ContentLength)
		}
		return "<body length unknown>"
	}
	ct := c.Request.Header.Get("Content-Type")
	if ct == "" {
		return ""
	}
	if !isTextualContentType(ct) {
		return "<" + ct + ">"
	}
	head, _ := io.ReadAll(io.LimitReader(c.Request.Body, logBodyLimit))
	c.Request.Body = io.NopCloser(io.MultiReader(bytes.NewReader(head), c.Request.Body))
	return string(head)
}

// isTextualContentType 判断请求体是否值得记入日志
func isTextualContentType(ct string) bool {
	for _, prefix := range []string{
		"application/json",
		"application/xml",
		"application/x-www-form-urlencoded",
		"text/",
	} {
		if strings.HasPrefix(ct, prefix) {
			return true
		}
	}
	return false
}

// sanitizeLogRequest — 日志脱敏（设计 I-16）：
//   - 内容域端点 /a、/s：只记 $uri，不记 query（token 只在 query）
//   - /api/share/*：路径里的 token 段打码，不记 query
//   - 其它路径原样
func sanitizeLogRequest(path, rawQuery string) (string, string) {
	if path == "/s" {
		return path, ""
	}
	if strings.HasPrefix(path, "/s/") {
		if strings.HasPrefix(path, "/s/messages/") {
			return "/s/messages/<redacted>", ""
		}
		return "/s/<redacted>", ""
	}
	if path == "/a" || strings.HasPrefix(path, "/a/") {
		return path, ""
	}
	if strings.HasPrefix(path, "/api/share/") {
		parts := strings.Split(path, "/")
		// ["", "api", "share", ...]
		if len(parts) >= 5 && parts[3] == "artifacts" && parts[4] != "" {
			parts[4] = "<redacted>"
			return strings.Join(parts, "/"), ""
		}
		if len(parts) >= 4 && parts[3] != "" {
			// 非 artifacts 的 /api/share/* 路径未知，整段打码，避免多段路径把后段 token 带进日志。
			return "/api/share/<redacted>", ""
		}
		return path, ""
	}
	return path, rawQuery
}
