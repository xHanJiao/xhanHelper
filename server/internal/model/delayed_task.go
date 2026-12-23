package model

import (
	"encoding/json"
	"time"
)

// DelayedTask 任务类型常量
const (
	// DelayedTaskTypeConversationIdle — 会话空闲后处理（防抖；到期统一处理无痕销毁 / 后处理 consumer）
	DelayedTaskTypeConversationIdle = "conversation_idle"
	// DelayedTaskTypeSessionEndLegacy — 旧「session 结束」任务类型（仅启动迁移读取/转换，不再新建）
	DelayedTaskTypeSessionEndLegacy = "session_end"
)

// DelayedTask — 通用延迟任务表，cron 轮询到期执行
type DelayedTask struct {
	ID         string    `gorm:"primaryKey;size:36" json:"id"`
	UserID     string    `gorm:"size:36;not null;index" json:"user_id"`
	TaskType   string    `gorm:"size:50;not null;index;index:idx_delayed_tasks_type_status_at,priority:1" json:"task_type"`        // conversation_idle | ephemeral_purge | ...（旧 session_end 仅兼容读取）
	TaskMeta   string    `gorm:"type:json;not null" json:"task_meta"`                                                              // DelayedTaskMeta 序列化
	Status     string    `gorm:"size:20;not null;default:pending;index:idx_delayed_tasks_type_status_at,priority:2" json:"status"` // pending | done | failed
	RetryCount int       `gorm:"default:0" json:"retry_count"`
	ProcessAt  time.Time `gorm:"not null;index;index:idx_delayed_tasks_type_status_at,priority:3" json:"process_at"`
	CreatedAt  time.Time `gorm:"autoCreateTime" json:"created_at"`
}

// DelayedTaskMeta — TaskMeta 列的统一结构，不同 TaskType 使用不同字段组合
type DelayedTaskMeta struct {
	ConvID    string `json:"conv_id,omitempty"`
	LastMsgID string `json:"last_msg_id,omitempty"` // Deprecated: 旧 session_end 兼容解析用，新任务不再写入
}

// SetMeta 将 DelayedTaskMeta 序列化写入 TaskMeta 列
func (t *DelayedTask) SetMeta(m DelayedTaskMeta) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	t.TaskMeta = string(b)
	return nil
}

// ParseMeta 将 TaskMeta 列反序列化为 DelayedTaskMeta
func (t *DelayedTask) ParseMeta() (DelayedTaskMeta, error) {
	var m DelayedTaskMeta
	err := json.Unmarshal([]byte(t.TaskMeta), &m)
	return m, err
}
