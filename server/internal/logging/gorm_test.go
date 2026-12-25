package logging

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap/zapcore"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

func captureGormLogger(t *testing.T, level zapcore.Level, slow time.Duration) (gormlogger.Interface, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	l := newLogger(level, &buf, false, false)
	return GormLogger(l, slow), &buf
}

func TestGormLoggerParamsFilter(t *testing.T) {
	g, _ := captureGormLogger(t, zapcore.DebugLevel, time.Second)
	pf, ok := g.(gorm.ParamsFilter)
	if !ok {
		t.Fatal("GormLogger must implement ParamsFilter")
	}
	sql, vars := pf.ParamsFilter(context.Background(), "SELECT * FROM docs WHERE token = ?", "SECRET_TOKEN")
	if sql != "SELECT * FROM docs WHERE token = ?" {
		t.Fatalf("sql = %q", sql)
	}
	if vars != nil {
		t.Fatalf("params must be nil, got %#v", vars)
	}
}

func TestGormLoggerTraceErrorSkipsRecordNotFound(t *testing.T) {
	g, buf := captureGormLogger(t, zapcore.DebugLevel, time.Second)
	fc := func() (string, int64) { return "SELECT * FROM t WHERE token = ?", 1 }

	g.Trace(context.Background(), time.Now(), fc, errors.New("boom"))
	out := buf.String()
	for _, want := range []string{"ERROR", "[gorm]", `"error": "boom"`, `"sql": "SELECT * FROM t WHERE token = ?"`, `"rows": 1`, `"elapsed_ms"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("error trace missing %q: %q", want, out)
		}
	}
	buf.Reset()
	g.Trace(context.Background(), time.Now(), fc, fmt.Errorf("wrap: %w", gorm.ErrRecordNotFound))
	if buf.Len() != 0 {
		t.Fatalf("record not found should be silent: %q", buf.String())
	}
}

func TestGormLoggerTraceSlowAndNormalAndInfoMode(t *testing.T) {
	g, buf := captureGormLogger(t, zapcore.DebugLevel, 10*time.Millisecond)
	fc := func() (string, int64) { return "SELECT 1", 2 }

	// 默认 Warn：普通查询不输出。
	g.Trace(context.Background(), time.Now(), fc, nil)
	if buf.Len() != 0 {
		t.Fatalf("default warn should not log normal query: %q", buf.String())
	}
	// 慢查询输出 Warn + slow_sql。
	g.Trace(context.Background(), time.Now().Add(-50*time.Millisecond), fc, nil)
	out := buf.String()
	for _, want := range []string{"WARN", "[gorm] slow SQL", `"slow_sql": true`, `"sql": "SELECT 1"`, `"rows": 2`, `"elapsed_ms"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("slow trace missing %q: %q", want, out)
		}
	}
	buf.Reset()
	// Info 模式普通 SQL 输出。
	info := g.LogMode(gormlogger.Info)
	info.Trace(context.Background(), time.Now(), fc, nil)
	out = buf.String()
	for _, want := range []string{"INFO", "[gorm] SQL", `"sql": "SELECT 1"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("info trace missing %q: %q", want, out)
		}
	}
	buf.Reset()
	// LogMode 不篡改原实例。
	g.Trace(context.Background(), time.Now(), fc, nil)
	if buf.Len() != 0 {
		t.Fatalf("LogMode mutated original: %q", buf.String())
	}
}

func TestGormLoggerLevelMethodsAndSilent(t *testing.T) {
	g, buf := captureGormLogger(t, zapcore.DebugLevel, time.Second)
	ctx := context.Background()

	// 默认 Warn：Info 不输出，Warn/Error 输出。
	g.Info(ctx, "info %s", "hidden")
	if buf.Len() != 0 {
		t.Fatalf("info should be filtered: %q", buf.String())
	}
	g.Warn(ctx, "warn %d", 1)
	if !strings.Contains(buf.String(), "WARN") || !strings.Contains(buf.String(), "warn 1") {
		t.Fatalf("warn missing: %q", buf.String())
	}
	buf.Reset()
	g.Error(ctx, "err %s", "x")
	if !strings.Contains(buf.String(), "ERROR") || !strings.Contains(buf.String(), "err x") {
		t.Fatalf("error missing: %q", buf.String())
	}
	buf.Reset()

	// Silent 所有方法和 Trace 全部静默。
	silent := g.LogMode(gormlogger.Silent)
	silent.Info(ctx, "info")
	silent.Warn(ctx, "warn")
	silent.Error(ctx, "error")
	silent.Trace(ctx, time.Now().Add(-time.Second), func() (string, int64) { return "SELECT ?", 1 }, errors.New("boom"))
	if buf.Len() != 0 {
		t.Fatalf("silent logger produced output: %q", buf.String())
	}

	// Error level 只输出 Error。
	errLevel := g.LogMode(gormlogger.Error)
	errLevel.Warn(ctx, "warn-hidden")
	errLevel.Info(ctx, "info-hidden")
	errLevel.Trace(ctx, time.Now(), func() (string, int64) { return "SELECT ?", 1 }, nil)
	if buf.Len() != 0 {
		t.Fatalf("error level should hide warn/info: %q", buf.String())
	}
	errLevel.Error(ctx, "error-visible")
	if !strings.Contains(buf.String(), "error-visible") {
		t.Fatalf("error level missing error: %q", buf.String())
	}
}
