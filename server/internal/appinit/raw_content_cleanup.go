package appinit

import (
	"context"
	"time"

	"go.uber.org/zap"
	"xhan-helper/internal/async"
	"xhan-helper/internal/config"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/service"
)

// InitRawContentCleanup 启动 raw_contents 两段清理（TTL 软删 → 宽限后物理硬删）。
// TTL 天数跟随 archive.after_days（<=0 关闭归档时回退 14 天并告警一次）；
// 后台任务总开关关闭时不启动（手动/无痕清理不受影响）。
func InitRawContentCleanup(cfg *config.Config, repo *service.RawContentRepo, bgCtx context.Context) {
	days, fallback := cfg.RawContentRetentionDays()
	if fallback {
		// 配置告警无论后台任务开关如何都打一次（11.4 #4）。
		logging.S().Warnf("[raw_contents] WARNING archive.after_days=%d (<=0, archiving off) → TTL falls back to %d days", cfg.Archive.AfterDays, days)
	}
	if cfg.Server.BackgroundTasksDisabled() {
		logging.S().Warnf("[raw_contents] background tasks disabled, cleanup skipped")
		return
	}
	interval := time.Duration(cfg.RawContents.CleanupIntervalHours) * time.Hour
	purgeAfter := time.Duration(cfg.RawContents.PurgeAfterHours) * time.Hour
	batch := cfg.RawContents.CleanupBatchRows
	cleanup := func(ctx context.Context) {
		if err := runRawContentCleanupOnce(ctx, repo, days, purgeAfter, batch, time.Now()); err != nil {
			logging.L().Error("[raw_contents] cleanup", zap.Error(err))
			return
		}
		logging.S().Infof("[raw_contents] cleanup done (retention_days=%d purge_after=%v)", days, purgeAfter)
	}
	go async.NewIntervalRunner("raw_contents_cleanup", interval, cleanup).Start(bgCtx)
}

// runRawContentCleanupOnce — 单轮两段清理（独立成函数便于单测；ctx 取消时返回 ctx.Err()）。
func runRawContentCleanupOnce(ctx context.Context, repo *service.RawContentRepo, retentionDays int, purgeAfter time.Duration, batch int, now time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return repo.Cleanup(ctx, retentionDays, purgeAfter, batch, now)
}
