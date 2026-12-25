package middleware

import (
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"xhan-helper/internal/logging"
)

const (
	// SessionCookieName Web 端 HttpOnly 会话 Cookie 名（Swift 侧 XHWebViewAuth 同名，改动要同步）。
	SessionCookieName = "xhan_auth"
	// AuthViaKey gin context 里记录本次认证方式：cookie | bearer。
	AuthViaKey = "auth_via"
)

// CookieSecure 判断本次响应 Cookie 是否加 Secure：
// 生产（mode=release）强制加；其余环境按请求本身 TLS / 反代 X-Forwarded-Proto 判断。
func CookieSecure(c *gin.Context, releaseMode bool) bool {
	if releaseMode {
		return true
	}
	if c.Request.TLS != nil {
		return true
	}
	return strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https")
}

// SetSessionCookie 下发会话 Cookie。ttlMinutes<=0 时与 UserRepo 默认一致按 5 分钟。
func SetSessionCookie(c *gin.Context, token string, ttlMinutes int, secure bool) {
	if ttlMinutes <= 0 {
		ttlMinutes = 5
	}
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     SessionCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   ttlMinutes * 60,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
}

// ClearSessionCookie 立即清除会话 Cookie（Max-Age=0 + 过去时间，兼容旧浏览器）。
func ClearSessionCookie(c *gin.Context, secure bool) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(1, 0),
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
}

// SessionToken 读取请求里的会话 Cookie；没有/空值返回空串。
func SessionToken(c *gin.Context) string {
	ck, err := c.Request.Cookie(SessionCookieName)
	if err != nil {
		return ""
	}
	return ck.Value
}

// sameOriginRequest 校验 Cookie 认证请求的来源（所有方法，含 GET）：
// 同站跨源（如 content.xhanx.cn 内容页带 Cookie 请求 helper）必须拒绝；
// 带 Origin/Referer 时其 host 必须等于请求 Host；两者都没有（curl/原生客户端）放行。
func sameOriginRequest(c *gin.Context) bool {
	origin := c.GetHeader("Origin")
	if origin == "" {
		origin = c.GetHeader("Referer")
	}
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		logging.S().Infof("[auth] reject cookie write with malformed origin=%q path=%s", origin, c.Request.URL.Path)
		return false
	}
	return strings.EqualFold(u.Host, c.Request.Host)
}
