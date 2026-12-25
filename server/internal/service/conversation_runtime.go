package service

import (
	"sort"
	"sync"
	"xhan-helper/internal/logging"
)

// ConversationRuntime — 会话级运行时协调器（单实例由 app.InitRepos 创建并注入所有使用方）：
//   - 每会话 opLock：串行化消息落库/删除、fork/rewind、extra 更新、压缩写入、无痕销毁等写路径
//     （SQLite 行锁无效，必须靠进程内锁；MySQL 仍用于避免并发绕过校验）。
//   - 每会话多 token chat 活跃登记：Register 取消旧循环但旧 token 保留到 Unregister；
//     IsRunning 直到所有 token 退出都为 true，防止旧循环未退出时 fork/rewind 并发写库。
type ConversationRuntime struct {
	opLocks sync.Map // convID -> *sync.Mutex

	chatMu sync.Mutex
	active map[string]map[chan struct{}]struct{}
}

// NewConversationRuntime 创建全局唯一的会话运行时协调器。
func NewConversationRuntime() *ConversationRuntime {
	return &ConversationRuntime{active: make(map[string]map[chan struct{}]struct{})}
}

func (r *ConversationRuntime) opLock(convID string) *sync.Mutex {
	// shortcut: keyed mutex 条目永不回收，个人会话尺度可忽略；量级上去后换引用计数。
	v, _ := r.opLocks.LoadOrStore(convID, &sync.Mutex{})
	return v.(*sync.Mutex)
}

// Lock 获取会话 opLock，返回释放函数。不可重入：公共入口持锁，内部 helper 不得再次调用。
func (r *ConversationRuntime) Lock(convID string) func() {
	m := r.opLock(convID)
	m.Lock()
	return m.Unlock
}

// LockIDs 按排序后的 ID 顺序获取多个会话锁（避免死锁），返回释放函数。
func (r *ConversationRuntime) LockIDs(convIDs []string) func() {
	ids := make([]string, 0, len(convIDs))
	seen := make(map[string]bool, len(convIDs))
	for _, id := range convIDs {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	sort.Strings(ids)
	locks := make([]*sync.Mutex, 0, len(ids))
	for _, id := range ids {
		m := r.opLock(id)
		m.Lock()
		locks = append(locks, m)
	}
	return func() {
		for i := len(locks) - 1; i >= 0; i-- {
			locks[i].Unlock()
		}
	}
}

// Register 注册一个运行中的 chat token，返回其终止信号 channel。
// 若该会话已有运行中的 token，先关闭所有旧 token 的 channel（取消旧 ReAct 循环），
// 旧 token 仍留在集合中直到其 handler 调用 Unregister。
func (r *ConversationRuntime) Register(convID string) chan struct{} {
	r.chatMu.Lock()
	defer r.chatMu.Unlock()
	set := r.active[convID]
	if set == nil {
		set = make(map[chan struct{}]struct{})
		r.active[convID] = set
	}
	if len(set) > 0 {
		for old := range set {
			if closeChanIdempotent(old) {
				logging.S().Infof("[chat_stop] replacing running chat for conv %s (old loop cancelled)", convID)
			}
		}
	}
	ch := make(chan struct{})
	set[ch] = struct{}{}
	return ch
}

// Unregister 移除指定 token（只移除自己）；集合为空时删除会话条目。
func (r *ConversationRuntime) Unregister(convID string, ch chan struct{}) {
	r.chatMu.Lock()
	defer r.chatMu.Unlock()
	set := r.active[convID]
	if set == nil {
		return
	}
	delete(set, ch)
	if len(set) == 0 {
		delete(r.active, convID)
	}
}

// Stop 关闭该会话全部运行中 token 的 channel；集合非空返回 true（即使都已关闭）。
func (r *ConversationRuntime) Stop(convID string) bool {
	r.chatMu.Lock()
	defer r.chatMu.Unlock()
	set := r.active[convID]
	if len(set) == 0 {
		return false
	}
	for ch := range set {
		closeChanIdempotent(ch)
	}
	return true
}

// IsRunning 只读查询该会话当前是否存在未 Unregister 的 chat token。
func (r *ConversationRuntime) IsRunning(convID string) bool {
	r.chatMu.Lock()
	defer r.chatMu.Unlock()
	return len(r.active[convID]) > 0
}

func closeChanIdempotent(ch chan struct{}) bool {
	select {
	case <-ch:
		return false
	default:
		close(ch)
		return true
	}
}
