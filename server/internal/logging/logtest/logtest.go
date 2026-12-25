package logtest

import (
	"bytes"
	"io"
	"strings"
	"sync"
	"testing"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"xhan-helper/internal/logging"
)

// Buffer 是并发安全的日志输出缓冲（异步 goroutine 写、测试同步读）。
type Buffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *Buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *Buffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *Buffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}

func (b *Buffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Len()
}

// testLogger 输出与生产一致的 console 字段/级别，省略时间与 caller 减少测试噪音。
func testLogger(out io.Writer, level zapcore.Level) *zap.Logger {
	encCfg := zapcore.EncoderConfig{
		LevelKey:       "level",
		MessageKey:     "msg",
		StacktraceKey:  "stacktrace",
		LineEnding:     zapcore.DefaultLineEnding,
		EncodeLevel:    zapcore.CapitalLevelEncoder,
		EncodeDuration: zapcore.StringDurationEncoder,
	}
	core := zapcore.NewCore(
		zapcore.NewConsoleEncoder(encCfg),
		zapcore.Lock(zapcore.AddSync(out)),
		level,
	)
	return zap.New(core)
}

type tWriter struct {
	t *testing.T
}

func (w tWriter) Write(p []byte) (int, error) {
	w.t.Helper()
	w.t.Log(strings.TrimSuffix(string(p), "\n"))
	return len(p), nil
}

// New 返回显式注入用的测试 logger（写入 out；未传 out 时写 t.Log）。
func New(t *testing.T, out ...io.Writer) *zap.Logger {
	t.Helper()
	if len(out) > 0 {
		return testLogger(out[0], zapcore.DebugLevel)
	}
	return testLogger(tWriter{t: t}, zapcore.DebugLevel)
}

// NewWithBuffer 返回写入指定 Buffer 的测试 logger。
func NewWithBuffer(buf *Buffer) *zap.Logger {
	return testLogger(buf, zapcore.DebugLevel)
}

// Capture 原子替换全局 logger 捕获全部级别到 Buffer，并在测试结束恢复原 logger。
func Capture(t *testing.T) *Buffer {
	t.Helper()
	buf := &Buffer{}
	restore := logging.Replace(testLogger(buf, zapcore.DebugLevel))
	t.Cleanup(restore)
	return buf
}
