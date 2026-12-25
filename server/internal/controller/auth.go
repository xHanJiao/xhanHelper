package controller

import (
	"errors"

	"fmt"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/middleware"
	"xhan-helper/internal/service"
	"xhan-helper/internal/view"
)

// authCookieConfig 登录/续期下发 Cookie 的参数：TTL 走 server.token_ttl_minutes，
// release 模式强制 Secure（本地/dev HTTP 不加）。
type authCookieConfig struct {
	ttlMinutes  int
	releaseMode bool
}

func (o authCookieConfig) secure(c *gin.Context) bool {
	return middleware.CookieSecure(c, o.releaseMode)
}

func registerUser(userRepo *service.UserRepo, enabled *bool, allowed []string, adminUsers []string, limiter *authFailureLimiter, cookieCfg authCookieConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		if enabled == nil || !*enabled {
			view.JSONError(c, 403, "registration is disabled")
			return
		}
		var req struct {
			Username string `json:"username"`
			Password string `json:"password"`
			DeviceID string `json:"device_id"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || req.Username == "" || req.Password == "" {
			view.JSONError(c, 400, "username and password required")
			return
		}
		if err := validatePassword(req.Password); err != nil {
			view.JSONError(c, 400, err.Error())
			return
		}
		key := authKey(c, req.Username)
		ipKey := authIPKey(c)
		if !limiter.Allow(key) || !limiter.Allow(ipKey) {
			view.JSONError(c, 429, "too many attempts, try again later")
			return
		}
		if len(allowed) > 0 {
			ok := false
			for _, u := range allowed {
				if req.Username == u {
					ok = true
					break
				}
			}
			if !ok {
				view.JSONError(c, 403, "username not in allowlist")
				return
			}
		}
		user, token, err := userRepo.Create(c.Request.Context(), req.Username, req.Password, req.DeviceID)
		if err != nil {
			if errors.Is(err, service.ErrUsernameTaken) {
				limiter.Fail(key)
				limiter.Fail(ipKey)
				view.JSONError(c, 409, "username already exists")
				return
			}
			logging.L().Error(fmt.Sprintf("[auth] register user=%s", req.Username), zap.Error(err))
			view.JSONError(c, 500, "registration failed")
			return
		}
		limiter.Reset(key)
		limiter.Reset(ipKey)
		middleware.SetSessionCookie(c, token, cookieCfg.ttlMinutes, cookieCfg.secure(c))
		view.JSONOK(c, gin.H{"user_id": user.ID, "token": token, "is_admin": isAdmin(user.ID, adminUsers)})
	}
}

func loginUser(userRepo *service.UserRepo, adminUsers []string, limiter *authFailureLimiter, cookieCfg authCookieConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			Username string `json:"username"`
			Password string `json:"password"`
			DeviceID string `json:"device_id"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || req.Username == "" || req.Password == "" {
			view.JSONError(c, 400, "username and password required")
			return
		}
		key := authKey(c, req.Username)
		ipKey := authIPKey(c)
		if !limiter.Allow(key) || !limiter.Allow(ipKey) {
			view.JSONError(c, 429, "too many attempts, try again later")
			return
		}
		user, token, err := userRepo.Login(c.Request.Context(), req.Username, req.Password, req.DeviceID)
		if err != nil {
			if errors.Is(err, service.ErrInvalidCredentials) {
				limiter.Fail(key)
				limiter.Fail(ipKey)
				view.JSONError(c, 401, "invalid credentials")
				return
			}
			logging.L().Error(fmt.Sprintf("[auth] login user=%s", req.Username), zap.Error(err))
			view.JSONError(c, 500, "login failed")
			return
		}
		limiter.Reset(key)
		limiter.Reset(ipKey)
		middleware.SetSessionCookie(c, token, cookieCfg.ttlMinutes, cookieCfg.secure(c))
		view.JSONOK(c, gin.H{"user_id": user.ID, "token": token, "is_admin": isAdmin(user.ID, adminUsers)})
	}
}

func changePassword(userRepo *service.UserRepo) gin.HandlerFunc {
	return func(c *gin.Context) {
		userID := c.GetString("user_id")
		var req struct {
			OldPassword string `json:"old_password"`
			NewPassword string `json:"new_password"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || req.OldPassword == "" || req.NewPassword == "" {
			view.JSONError(c, 400, "old_password and new_password required")
			return
		}
		if err := validatePassword(req.NewPassword); err != nil {
			view.JSONError(c, 400, err.Error())
			return
		}
		revoked, err := userRepo.ChangePassword(c.Request.Context(), userID, req.OldPassword, req.NewPassword, c.GetString("bearer_token"))
		if err != nil {
			if errors.Is(err, service.ErrInvalidPassword) {
				view.JSONError(c, 401, "invalid old password")
				return
			}
			logging.L().Error(fmt.Sprintf("[auth] change password user=%s", userID), zap.Error(err))
			view.JSONError(c, 500, "change password failed")
			return
		}
		logging.S().Infof("[auth] password changed: user=%s revoked_tokens=%d", userID, revoked)
		view.JSONOK(c, gin.H{"ok": true, "revoked": revoked})
	}
}

func isAdmin(userID string, adminUsers []string) bool {
	for _, id := range adminUsers {
		if id == userID {
			return true
		}
	}
	return false
}

func refreshToken(userRepo *service.UserRepo, adminUsers []string, cookieCfg authCookieConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		// 本地单用户 token 无过期概念、也不在 user_tokens 表里 → 直接续期成功，
		// 否则前端 30 分钟心跳拿到 401 会主动登出。本地单用户视为管理员。
		if c.GetBool("local_auth") {
			view.JSONOK(c, gin.H{"ok": true, "is_admin": true})
			return
		}
		token := c.GetString("bearer_token")
		if err := userRepo.RefreshToken(c.Request.Context(), token); err != nil {
			if errors.Is(err, service.ErrTokenExpired) || errors.Is(err, service.ErrInvalidToken) {
				if c.GetString(middleware.AuthViaKey) == "cookie" {
					middleware.ClearSessionCookie(c, cookieCfg.secure(c))
				}
				view.JSONError(c, 401, "token expired or invalid")
				return
			}
			// 心跳遇到 DB 故障也不能回 401，否则所有客户端会同时登出。
			logging.L().Error("[auth] refresh token", zap.Error(err))
			view.JSONError(c, 500, "refresh failed")
			return
		}
		// 续期成功同步刷新 Cookie 的 Max-Age；Bearer（旧前端/Swift）也下发给浏览器，
		// 这样旧端本地 token 也能平滑迁移到 Cookie。
		middleware.SetSessionCookie(c, token, cookieCfg.ttlMinutes, cookieCfg.secure(c))
		view.JSONOK(c, gin.H{"ok": true, "is_admin": isAdmin(c.GetString("user_id"), adminUsers)})
	}
}

func logoutUser(userRepo *service.UserRepo, cookieCfg authCookieConfig) gin.HandlerFunc {
	return func(c *gin.Context) {
		token := c.GetString("bearer_token")
		if err := userRepo.Logout(c.Request.Context(), token); err != nil {
			logging.L().Error("[auth] logout", zap.Error(err))
		}
		// 登出无论服务端撤销是否报错都清 Cookie，避免浏览器残留死会话。
		middleware.ClearSessionCookie(c, cookieCfg.secure(c))
		view.JSONOK(c, gin.H{"ok": true})
	}
}
