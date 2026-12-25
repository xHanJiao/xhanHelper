package logging

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

type gormLogger struct {
	logger        *zap.Logger
	level         gormlogger.LogLevel
	slowThreshold time.Duration
}

var (
	_ gormlogger.Interface = (*gormLogger)(nil)
	_ gorm.ParamsFilter    = (*gormLogger)(nil)
)

// GormLogger 把 GORM 日志接到 zap 并阻断 SQL 参数值：SQL 只保留 ? 占位符。
func GormLogger(logger *zap.Logger, slowThreshold time.Duration) gormlogger.Interface {
	if logger == nil {
		panic("logging: GormLogger called with nil logger")
	}
	return &gormLogger{
		logger:        logger,
		level:         gormlogger.Warn,
		slowThreshold: slowThreshold,
	}
}

// LogMode 返回携带新级别的副本，不修改原实例。
func (l *gormLogger) LogMode(level gormlogger.LogLevel) gormlogger.Interface {
	cp := *l
	cp.level = level
	return &cp
}

// ParamsFilter 返回占位符 SQL 与空参数列表，不把参数值交给日志。
func (l *gormLogger) ParamsFilter(_ context.Context, sql string, _ ...interface{}) (string, []interface{}) {
	return sql, nil
}

func (l *gormLogger) Info(_ context.Context, msg string, data ...interface{}) {
	if l.level <= gormlogger.Silent || l.level < gormlogger.Info {
		return
	}
	l.logger.Info("[gorm] " + fmt.Sprintf(msg, data...))
}

func (l *gormLogger) Warn(_ context.Context, msg string, data ...interface{}) {
	if l.level <= gormlogger.Silent || l.level < gormlogger.Warn {
		return
	}
	l.logger.Warn("[gorm] " + fmt.Sprintf(msg, data...))
}

func (l *gormLogger) Error(_ context.Context, msg string, data ...interface{}) {
	if l.level <= gormlogger.Silent || l.level < gormlogger.Error {
		return
	}
	l.logger.Error("[gorm] " + fmt.Sprintf(msg, data...))
}

func (l *gormLogger) Trace(_ context.Context, begin time.Time, fc func() (string, int64), err error) {
	if l.level <= gormlogger.Silent {
		return
	}
	elapsed := time.Since(begin)
	elapsedMs := float64(elapsed.Microseconds()) / 1000
	switch {
	case err != nil && !errors.Is(err, gorm.ErrRecordNotFound) && l.level >= gormlogger.Error:
		sql, rows := fc()
		l.logger.Error("[gorm] query error",
			zap.Error(err),
			zap.String("sql", sql),
			zap.Int64("rows", rows),
			zap.Float64("elapsed_ms", elapsedMs),
		)
	case err == nil && l.slowThreshold > 0 && elapsed > l.slowThreshold && l.level >= gormlogger.Warn:
		sql, rows := fc()
		l.logger.Warn("[gorm] slow SQL",
			zap.String("sql", sql),
			zap.Int64("rows", rows),
			zap.Float64("elapsed_ms", elapsedMs),
			zap.Bool("slow_sql", true),
		)
	case l.level >= gormlogger.Info:
		sql, rows := fc()
		l.logger.Info("[gorm] SQL",
			zap.String("sql", sql),
			zap.Int64("rows", rows),
			zap.Float64("elapsed_ms", elapsedMs),
		)
	}
}
