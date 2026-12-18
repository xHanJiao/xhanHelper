package agent

import (
	"context"
	"sync"
	"time"
)

// compactionLockSet — per-conversation 单飞锁（map + busy 标记，释放即清理）。
type compactionLockSet struct {
	mu   sync.Mutex
	busy map[string]bool
}

func newCompactionLockSet() *compactionLockSet {
	return &compactionLockSet{busy: make(map[string]bool)}
}

func (l *compactionLockSet) tryAcquire(convID string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.busy[convID] {
		return false
	}
	l.busy[convID] = true
	return true
}

func (l *compactionLockSet) release(convID string) {
	l.mu.Lock()
	delete(l.busy, convID)
	l.mu.Unlock()
}

func (l *compactionLockSet) isBusy(convID string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.busy[convID]
}

// acquireBlocking 阻塞等待锁（带 ctx 超时）；后台压缩占用时等它结束/释放。
func (l *compactionLockSet) acquireBlocking(ctx context.Context, convID string) bool {
	for {
		if l.tryAcquire(convID) {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(10 * time.Millisecond):
		}
	}
}
