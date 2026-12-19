package model

import "time"

// Compaction trigger modes.
const (
	CompactionTriggerAuto   = "auto"
	CompactionTriggerManual = "manual"
)

// ConversationCompaction — 会话上下文压缩（compaction）的成功记录。
// 只存成功行（无 status 列）；原 messages 不删不改，历史加载时由 loader 现场重建 checkpoint。
type ConversationCompaction struct {
	ID             string `gorm:"primaryKey;size:36" json:"id"`
	ConversationID string `gorm:"size:36;not null;index:idx_comp_conv_created,priority:1;index:idx_comp_conv_through,priority:1" json:"conversation_id"`
	Summary        string `gorm:"type:longtext;not null" json:"summary"`
	// ResourceExtra — checkpoint 完整资源快照（profile/events/memories，v1 JSON）；NULL=旧行无基线快照
	ResourceExtra *string   `gorm:"type:mediumtext;column:resource_extra" json:"resource_extra,omitempty"`
	KeepFromMsgID *string   `gorm:"size:36" json:"keep_from_msg_id"` // nil = 无尾段（只留摘要）
	ThroughMsgID  string    `gorm:"size:36;not null;index:idx_comp_conv_through,priority:2" json:"through_msg_id"`
	TriggerMode   string    `gorm:"size:16;not null" json:"trigger_mode"` // auto | manual
	TokensBefore  int       `gorm:"not null" json:"tokens_before"`
	TokensAfter   int       `gorm:"not null" json:"tokens_after"`
	Model         string    `gorm:"size:64;not null" json:"model"`
	CreatedAt     time.Time `gorm:"index:idx_comp_conv_created,priority:2" json:"created_at"`
}
