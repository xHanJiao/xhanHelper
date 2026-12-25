package logging

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync/atomic"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

type loggerSet struct {
	l *zap.Logger
	s *zap.SugaredLogger
}

var current atomic.Pointer[loggerSet]

func init() {
	Replace(newLogger(zapcore.InfoLevel, os.Stderr, true, true))
}

func newLogger(level zapcore.Level, out io.Writer, caller, stacktrace bool) *zap.Logger {
	encCfg := zapcore.EncoderConfig{
		TimeKey:        "ts",
		LevelKey:       "level",
		NameKey:        "logger",
		CallerKey:      "caller",
		MessageKey:     "msg",
		StacktraceKey:  "stacktrace",
		LineEnding:     zapcore.DefaultLineEnding,
		EncodeLevel:    zapcore.CapitalLevelEncoder,
		EncodeTime:     zapcore.ISO8601TimeEncoder,
		EncodeDuration: zapcore.StringDurationEncoder,
		EncodeCaller:   zapcore.ShortCallerEncoder,
	}
	core := zapcore.NewCore(
		zapcore.NewConsoleEncoder(encCfg),
		zapcore.Lock(zapcore.AddSync(out)),
		level,
	)
	opts := make([]zap.Option, 0, 2)
	if caller {
		opts = append(opts, zap.AddCaller())
	}
	if stacktrace {
		opts = append(opts, zap.AddStacktrace(zapcore.ErrorLevel))
	}
	return zap.New(core, opts...)
}

func parseLevel(raw string) (zapcore.Level, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "info":
		return zapcore.InfoLevel, nil
	case "debug":
		return zapcore.DebugLevel, nil
	case "warn":
		return zapcore.WarnLevel, nil
	case "error":
		return zapcore.ErrorLevel, nil
	default:
		return zapcore.InfoLevel, fmt.Errorf("invalid LOG_LEVEL %q (want debug|info|warn|error)", raw)
	}
}

// Init 按 LOG_LEVEL（debug|info|warn|error，缺省 info）替换全局 logger。
// 非法级别返回 error，由入口打印到 stderr 后退出，不静默降级。
func Init() error {
	level, err := parseLevel(os.Getenv("LOG_LEVEL"))
	if err != nil {
		return err
	}
	Replace(newLogger(level, os.Stderr, true, true))
	return nil
}

func get() *loggerSet {
	return current.Load()
}

// L 返回当前带字段的 *zap.Logger。
func L() *zap.Logger {
	return get().l
}

// S 返回当前 *zap.SugaredLogger（与 L 同源）。
func S() *zap.SugaredLogger {
	return get().s
}

// Replace 原子替换全局 logger bundle（L 与 S 同时生效），返回恢复函数。
// 主要供 logtest 替换捕获出口；nil logger 视为接线错误直接 panic。
func Replace(l *zap.Logger) (restore func()) {
	if l == nil {
		panic("logging: Replace called with nil logger")
	}
	old := current.Swap(&loggerSet{l: l, s: l.Sugar()})
	return func() {
		current.Store(old)
	}
}
