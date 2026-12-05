package util

import (
	"strings"
	"testing"
	"time"
)

func TestSafeGoAndPanicLocation(t *testing.T) {
	done := make(chan struct{})
	SafeGo(func() { close(done) })
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("SafeGo did not run")
	}

	got := make(chan string, 1)
	oldHandler := PanicHandler
	PanicHandler = func(loc string) { got <- loc }
	defer func() { PanicHandler = oldHandler }()
	SafeGo(func() { panic("boom") })
	select {
	case loc := <-got:
		if loc == "" {
			t.Fatal("panic location empty")
		}
	case <-time.After(time.Second):
		t.Fatal("panic handler not called")
	}

	stack := "goroutine 1 [running]:\nmain.main()\n\t/app/main.go:10 +0x1\npanic({0x1, 0x2})\n\t/usr/lib/runtime/panic.go:1 +0x2\nmain.do()\n\t/app/do.go:3 +0x4\n"
	if loc := extractPanicLocation(stack); loc != "main.do" {
		t.Fatalf("location = %q", loc)
	}
	if loc := extractPanicLocation("no panic here"); loc != "unknown" {
		t.Fatalf("unknown location = %q", loc)
	}
	if loc := extractPanicLocation(strings.Repeat("x", 100)); loc != "unknown" {
		t.Fatalf("long unknown location = %q", loc)
	}
}
