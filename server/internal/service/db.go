package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"go.uber.org/zap"
	"gorm.io/driver/mysql"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"xhan-helper/internal/config"
	"xhan-helper/internal/logging"
)

// NewDB 根据配置创建 GORM 连接池
func NewDB(cfg config.DBConfig) *gorm.DB {
	var dialector gorm.Dialector

	switch cfg.Driver {
	case "sqlite":
		dialector = sqlite.Open(cfg.DSN())
	default:
		dialector = mysql.Open(cfg.DSN())
	}

	db, err := gorm.Open(dialector, &gorm.Config{
		Logger: logging.GormLogger(logging.L(), 200*time.Millisecond),
	})
	if err != nil {
		logging.L().Fatal("failed to connect database", zap.Error(err))
	}
	// 单实例 + 后台 worker：限制连接数，避免占满 MySQL 的 max_connections。
	// SQLite 是本地单文件，不设池上限。
	if cfg.Driver != "sqlite" {
		sqlDB, err := db.DB()
		if err != nil {
			logging.L().Fatal("failed to get sql db", zap.Error(err))
		}
		sqlDB.SetMaxOpenConns(20)
		sqlDB.SetMaxIdleConns(10)
		sqlDB.SetConnMaxLifetime(30 * time.Minute)
	}
	return db
}

// FreePageBytes 返回数据库文件中可被回收的空闲页字节数（freelist_count × page_size）。
// 仅对 SQLite 有意义（VACUUM 回收空页用）；非 SQLite 返回 (0, false)。
// 用类型断言识别方言，不依赖配置——测试也走同一路径。
func FreePageBytes(db *gorm.DB) (int64, bool) {
	if _, ok := db.Dialector.(*sqlite.Dialector); !ok {
		return 0, false
	}
	var freelist, pageSize int64
	if err := db.Raw("PRAGMA freelist_count").Scan(&freelist).Error; err != nil {
		logging.L().Warn("[db] read freelist_count error", zap.Error(err))
		return 0, true
	}
	if err := db.Raw("PRAGMA page_size").Scan(&pageSize).Error; err != nil {
		logging.L().Warn("[db] read page_size error", zap.Error(err))
		return 0, true
	}
	return freelist * pageSize, true
}

// VacuumIfFreeBytesAbove 空闲页字节超过 thresholdBytes 时执行全量 VACUUM，回收文件空间；
// 未超阈值或非 SQLite 时直接返回（false = 未执行）。成功返回 (true, nil)。
// VACUUM 需短暂全库写锁并重建整个文件（需等量临时空间），属运维级操作，仅由后台清理节拍触发。
func VacuumIfFreeBytesAbove(db *gorm.DB, thresholdBytes int64) (bool, error) {
	free, ok := FreePageBytes(db)
	if !ok {
		return false, nil
	}
	if free <= thresholdBytes {
		return false, nil
	}
	if err := db.Exec("VACUUM").Error; err != nil {
		return false, fmt.Errorf("vacuum: %w", err)
	}
	return true, nil
}

// isSQLiteBusyError 判断是否 SQLite 写锁竞争（busy_timeout 不会重试快照升级失败）。
func isSQLiteBusyError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "database is locked") ||
		strings.Contains(msg, "database table is locked") ||
		strings.Contains(msg, "sqlite_busy")
}

// sqliteBusyRetryAttempts — SQLite 快照升级失败（SQLITE_BUSY）有限重试上限。
const sqliteBusyRetryAttempts = 5

// retryOnSQLiteBusy 对 SQLite 写锁竞争执行有限退避重试；fn 必须可安全重跑
// （事务内失败已整体回滚）。非 busy 错误与 ctx 取消立即返回。
func retryOnSQLiteBusy(ctx context.Context, fn func() error) error {
	var lastErr error
	for attempt := 0; attempt < sqliteBusyRetryAttempts; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * 20 * time.Millisecond):
			}
		}
		err := fn()
		if err == nil {
			return nil
		}
		if !isSQLiteBusyError(err) {
			return err
		}
		lastErr = err
	}
	return lastErr
}
