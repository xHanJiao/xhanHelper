package logtest_test

import (
	"strings"
	"sync"
	"testing"

	"go.uber.org/zap"

	"xhan-helper/internal/logging"
	"xhan-helper/internal/logging/logtest"
)

func TestCaptureReplacesAndRestores(t *testing.T) {
	old := logging.L()
	t.Run("inner", func(t *testing.T) {
		buf := logtest.Capture(t)
		logging.L().Info("captured-msg", zap.String("k", "v"))
		logging.S().Warnf("sugar %d", 7)
		out := buf.String()
		if !strings.Contains(out, "captured-msg") || !strings.Contains(out, "sugar 7") {
			t.Fatalf("missing captured logs: %q", out)
		}
	})
	if logging.L() != old {
		t.Fatal("Capture did not restore original logger")
	}
}

func TestBufferConcurrentWriteAndRead(t *testing.T) {
	buf := logtest.Capture(t)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				logging.S().Infof("async %d", j)
			}
		}()
	}
	for i := 0; i < 100; i++ {
		_ = buf.Len()
		_ = buf.String()
	}
	wg.Wait()
	if buf.Len() == 0 {
		t.Fatal("buffer captured nothing")
	}
	buf.Reset()
	if buf.Len() != 0 {
		t.Fatal("Reset did not clear buffer")
	}
}

func TestNewAndNewWithBuffer(t *testing.T) {
	b := &logtest.Buffer{}
	l := logtest.NewWithBuffer(b)
	l.Debug("debug-msg", zap.String("field", "value"))
	out := b.String()
	if !strings.Contains(out, "DEBUG") || !strings.Contains(out, `"field": "value"`) {
		t.Fatalf("unexpected buffer output: %q", out)
	}

	b2 := &logtest.Buffer{}
	l2 := logtest.New(t, b2)
	l2.Warn("warn-msg")
	if !strings.Contains(b2.String(), "WARN") || !strings.Contains(b2.String(), "warn-msg") {
		t.Fatalf("unexpected injected logger output: %q", b2.String())
	}
	// 未指定输出时写 t.Log，不 panic。
	logtest.New(t).Info("to t.Log")
}
