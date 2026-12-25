package idgen

import (
	"fmt"
	"sync"
	"time"

	"github.com/bwmarrin/snowflake"
	"go.uber.org/zap"
	"xhan-helper/internal/logging"
)

var (
	node *snowflake.Node
	once sync.Once
)

// Init 初始化 Snowflake 节点
func Init(nodeID int64) error {
	var err error
	once.Do(func() {
		node, err = snowflake.NewNode(nodeID)
		if err != nil {
			logging.L().Error(fmt.Sprintf("[idgen] init failed: node=%d", nodeID), zap.Error(err))
			return
		}
		logging.S().Infof("[idgen] initialized: node=%d", nodeID)
	})
	return err
}

// Next 生成下一个 ID
func Next() string {
	if node == nil {
		logging.S().Warnf("[idgen] warning: not initialized")
		panic("idgen not initialized")
	}
	return node.Generate().String()
}

// 消息 ID：36 字符小写 hex UUID 形式（8-4-4-4-12），前 16 位为进程单调毫秒时间戳，
// 后 16 位为同毫秒/时钟回拨时的单调序号；保证进程内生成的 ID 按字典序严格递增。
var (
	msgIDMu     sync.Mutex
	msgLastMs   int64
	msgSequence uint64
	// msgIDNow 仅测试可替换（验证时钟回拨/同毫秒）。
	msgIDNow = time.Now
)

const maxMsgSequence = ^uint64(0)

// NewMessageID 生成单调有序的新消息 ID（所有新消息创建路径必须走这里）。
func NewMessageID() string {
	return newMessageIDAt(msgIDNow())
}

func newMessageIDAt(now time.Time) string {
	ms := now.UnixMilli()
	msgIDMu.Lock()
	defer msgIDMu.Unlock()
	switch {
	case ms > msgLastMs:
		msgLastMs = ms
		msgSequence = 0
	case msgSequence >= maxMsgSequence:
		// 序号溢出极不可能（同毫秒 2^64 条），溢出时借用下一毫秒保证严格递增。
		msgLastMs++
		msgSequence = 0
	default:
		msgSequence++
	}
	hex := fmt.Sprintf("%016x%016x", uint64(msgLastMs), msgSequence)
	return hex[0:8] + "-" + hex[8:12] + "-" + hex[12:16] + "-" + hex[16:20] + "-" + hex[20:32]
}
