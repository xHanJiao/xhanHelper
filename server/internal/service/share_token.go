package service

import (
	"errors"
	"time"
)

// ShareTokenTTL 公开分享链接（文档 / 灵阅产物）有效期：30 天。
const ShareTokenTTL = 30 * 24 * time.Hour

// ErrShareExpired 分享链接已过期（含历史无 expires_at 的旧数据）。
var ErrShareExpired = errors.New("分享链接已过期")

// ShareTokenExpired 判断分享链接是否已失效：过期时间为空（历史数据）或已到/过期都算失效。
func ShareTokenExpired(expiresAt *time.Time, now time.Time) bool {
	return expiresAt == nil || !now.Before(*expiresAt)
}
