package model

import "time"

// MessageShare 消息分享链接。
// 2026-12-20 起消息分享已下线（创建/公开路由、handler 与 repo 已移除）。
// 表与历史数据保留，随会话级联/无痕销毁清理，便于日后恢复。
type MessageShare struct {
	ID             string     `gorm:"primaryKey;size:36" json:"id"`
	Token          string     `gorm:"uniqueIndex;size:64;not null" json:"token"`
	ConversationID string     `gorm:"index;size:36;not null" json:"conversation_id"`
	MessageIDs     string     `gorm:"type:mediumtext;not null" json:"message_ids"` // JSON array of message IDs
	CreatedBy      string     `gorm:"size:36;not null;index" json:"created_by"`
	ExpiresAt      *time.Time `json:"expires_at"` // 分享链接永不过期，保留列仅为兼容历史数据
	VisitCount     int64      `gorm:"default:0" json:"visit_count"`
	CreatedAt      time.Time  `gorm:"autoCreateTime" json:"created_at"`
}
