package middleware

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// logBodyLimit — 请求体记入日志的字节上限
const logBodyLimit = 2000

// RequestLogger — HTTP/SSE 请求日志中间件
func RequestLogger(toolLogger *log.Logger) gin.HandlerFunc {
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
		if strings.Contains(c.Writer.Header().Get("Content-Type"), "text/event-stream") {
			toolLogger.Printf("[sse] %s %s rid=%s api=%s client=%s status=%d duration=%dms body=%s",
				c.Request.Method, safePath, requestID, api, client, status, duration, reqBody)
		} else {
			toolLogger.Printf("[http] %s %s rid=%s api=%s client=%s status=%d duration=%dms query=%q body=%s",
				c.Request.Method, safePath, requestID, api, client, status, duration, safeQuery, reqBody)
		}
	}
}

// redactedBodyPaths — 请求体含凭据的路径，日志一律不记内容（别把明文密码写进日志文件）。
var redactedBodyPaths = map[string]bool{
	"/api/auth/login":           true,
	"/api/auth/register":        true,
	"/api/auth/change-password": true,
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
	if path == "/a" || strings.HasPrefix(path, "/a/") || path == "/s" || strings.HasPrefix(path, "/s/") {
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
