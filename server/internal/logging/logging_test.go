package logging

import (
	"bytes"
	"strings"
	"testing"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

func TestDefaultLoggerAvailable(t *testing.T) {
	if L() == nil {
		t.Fatal("L() is nil")
	}
	if S() == nil {
		t.Fatal("S() is nil")
	}
}

func TestReplaceRestoresAndAtomicSwap(t *testing.T) {
	old := L()
	l1 := newLogger(zapcore.DebugLevel, &bytes.Buffer{}, false, false)
	l2 := newLogger(zapcore.ErrorLevel, &bytes.Buffer{}, false, false)

	restore1 := Replace(l1)
	if L() != l1 || S() == nil {
		t.Fatal("Replace did not swap L/S")
	}
	restore2 := Replace(l2)
	if L() != l2 {
		t.Fatal("second Replace did not swap")
	}
	restore2()
	if L() != l1 {
		t.Fatal("restore2 did not restore l1")
	}
	restore1()
	if L() != old {
		t.Fatal("restore1 did not restore original")
	}
	defer func() {
		if recover() == nil {
			t.Fatal("Replace(nil) should panic")
		}
	}()
	Replace(nil)
}

func TestParseLevel(t *testing.T) {
	cases := map[string]zapcore.Level{
		"":       zapcore.InfoLevel,
		"info":   zapcore.InfoLevel,
		"INFO":   zapcore.InfoLevel,
		"debug":  zapcore.DebugLevel,
		"warn":   zapcore.WarnLevel,
		"error":  zapcore.ErrorLevel,
		" Warn ": zapcore.WarnLevel,
	}
	for raw, want := range cases {
		got, err := parseLevel(raw)
		if err != nil || got != want {
			t.Fatalf("parseLevel(%q) = %v, %v; want %v", raw, got, err, want)
		}
	}
	if _, err := parseLevel("verbose"); err == nil {
		t.Fatal("parseLevel(verbose) should error")
	}
}

func TestInitValidAndInvalidLevel(t *testing.T) {
	old := current.Load()
	defer current.Store(old)

	t.Setenv("LOG_LEVEL", "warn")
	if err := Init(); err != nil {
		t.Fatalf("Init with warn: %v", err)
	}
	before := current.Load()
	t.Setenv("LOG_LEVEL", "bogus")
	if err := Init(); err == nil {
		t.Fatal("Init with bogus should error")
	}
	if current.Load() != before {
		t.Fatal("invalid Init should keep previous logger")
	}
	t.Setenv("LOG_LEVEL", "DEBUG")
	if err := Init(); err != nil {
		t.Fatalf("Init with DEBUG: %v", err)
	}
}

func TestConsoleFormatAndLevels(t *testing.T) {
	var buf bytes.Buffer
	l := newLogger(zapcore.WarnLevel, &buf, true, true)
	l.Info("info-hidden")
	if buf.Len() != 0 {
		t.Fatalf("info should be filtered at warn level: %q", buf.String())
	}
	l.Warn("warn-visible", zap.String("k", "v"))
	out := buf.String()
	if !strings.Contains(out, "WARN") || !strings.Contains(out, "warn-visible") || !strings.Contains(out, `"k": "v"`) {
		t.Fatalf("unexpected warn output: %q", out)
	}
	if strings.Contains(out, "\x1b[") {
		t.Fatalf("output contains ANSI escape: %q", out)
	}

	buf.Reset()
	l.Error("error-visible", zap.Error(errSentinel))
	out = buf.String()
	if !strings.Contains(out, "ERROR") || !strings.Contains(out, `"error": "sentinel"`) {
		t.Fatalf("unexpected error output: %q", out)
	}
	if !strings.Contains(out, "TestConsoleFormatAndLevels") || !strings.Contains(out, "logging_test.go:") {
		t.Fatalf("error output missing stacktrace: %q", out)
	}
	if strings.Contains(out, "\x1b[") {
		t.Fatalf("error output contains ANSI escape: %q", out)
	}
}

var errSentinel = errorString("sentinel")

type errorString string

func (e errorString) Error() string { return string(e) }
