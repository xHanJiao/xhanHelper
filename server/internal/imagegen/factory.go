package imagegen

import (
	"fmt"
	"time"

	"xhan-helper/internal/config"
)

// NewProvider 按配置构造 provider。v1 只有 ark；未知 provider 返回错误，由装配层跳注册。
func NewProvider(cfg config.ImageGenConfig, maxBytes int64) (Provider, error) {
	switch cfg.Provider {
	case "ark":
		return NewArkProvider(
			cfg.APIKey, cfg.BaseURL, cfg.Model, cfg.Watermark,
			time.Duration(cfg.TimeoutSeconds)*time.Second, maxBytes,
		), nil
	default:
		return nil, fmt.Errorf("image_gen: 不支持的 provider %q", cfg.Provider)
	}
}
