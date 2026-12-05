package idgen

import (
	"strconv"
	"testing"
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
