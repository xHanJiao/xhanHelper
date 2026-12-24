package idgen

import (
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestInitAndNext(t *testing.T) {
	if err := Init(1); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if err := Init(1); err != nil {
		t.Fatalf("Init idempotent: %v", err)
	}
	id := Next()
	if _, err := strconv.ParseInt(id, 10, 64); err != nil {
		t.Fatalf("Next not numeric: %q", id)
	}
	if next := Next(); next <= id {
		t.Fatalf("Next not increasing: %q <= %q", next, id)
	}
}

func TestNextPanicsWithoutInit(t *testing.T) {
	oldNode := node
	node = nil
	defer func() { node = oldNode }()
	defer func() {
		if recover() == nil {
			t.Fatal("Next without init must panic")
		}
	}()
	Next()
}

var msgIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func TestNewMessageID_FormatAndMonotonic(t *testing.T) {
	t1 := time.Date(2026, 12, 24, 10, 0, 0, 123_000_000, time.UTC)
	t2 := t1.Add(time.Millisecond)
	prev := ""
	for i := 0; i < 100; i++ {
		id := newMessageIDAt(t1)
		if !msgIDPattern.MatchString(id) || len(id) != 36 {
			t.Fatalf("bad message id format: %q", id)
		}
		if id <= prev {
			t.Fatalf("message id not strictly increasing within same ms: %q <= %q", id, prev)
		}
		prev = id
	}
	// 时间戳编码在去掉连字符后的前 16 位。
	full := strings.ReplaceAll(prev, "-", "")
	gotMs, err := strconv.ParseUint(full[:16], 16, 64)
	if err != nil || gotMs != uint64(t1.UnixMilli()) {
		t.Fatalf("encoded ms wrong: got=%x want=%x err=%v", gotMs, t1.UnixMilli(), err)
	}
	// 时钟回拨仍严格递增。
	next := newMessageIDAt(t1.Add(-time.Hour))
	if next <= prev {
		t.Fatalf("clock rollback must still increase: %q <= %q", next, prev)
	}
	// 时钟前进后按新毫秒重新起算。
	after := newMessageIDAt(t2.Add(time.Second))
	if !msgIDPattern.MatchString(after) || after <= next {
		t.Fatalf("forward clock id wrong: %q (prev %q)", after, next)
	}
}

func TestNewMessageID_SequenceOverflowBorrowsNextMillisecond(t *testing.T) {
	orig := msgIDNow
	defer func() { msgIDNow = orig }()
	msgIDMu.Lock()
	oldMs, oldSeq := msgLastMs, msgSequence
	msgLastMs = 1_000_000
	msgSequence = maxMsgSequence
	msgIDMu.Unlock()
	defer func() {
		msgIDMu.Lock()
		msgLastMs, msgSequence = oldMs, oldSeq
		msgIDMu.Unlock()
	}()
	now := time.UnixMilli(1_000_000).UTC()
	msgIDNow = func() time.Time { return now }
	id := NewMessageID()
	full := strings.ReplaceAll(id, "-", "")
	gotMs, err := strconv.ParseUint(full[:16], 16, 64)
	if err != nil || gotMs != 1_000_001 {
		t.Fatalf("overflow should borrow next ms: got=%x err=%v id=%s", gotMs, err, id)
	}
	gotSeq, err := strconv.ParseUint(full[16:], 16, 64)
	if err != nil || gotSeq != 0 {
		t.Fatalf("overflow should reset sequence: got=%d err=%v", gotSeq, err)
	}
}
