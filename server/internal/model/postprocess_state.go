package model

import "time"

// PostProcessState — 后处理水位副表：按 (consumer, scope_type, scope_id) 记录每个后处理消费到哪。
// 无外键、无历史行；Cursor 由 consumer 自行解释（不透明字符串），成功才推进。
type PostProcessState struct {
	Consumer  string     `gorm:"primaryKey;size:64" json:"consumer"`
	ScopeType string     `gorm:"primaryKey;size:20" json:"scope_type"` // conversation | user
	ScopeID   string     `gorm:"primaryKey;size:36" json:"scope_id"`
	Cursor    string     `gorm:"type:text" json:"cursor"`
	LastRunAt *time.Time `json:"last_run_at,omitempty"`
	LastError string     `gorm:"size:512" json:"last_error,omitempty"`
	// Revision — 乐观并发版本：后处理 runner 按 revision CAS 写入，rewind 递增以作废旧执行。
	Revision  int64     `gorm:"not null;default:0" json:"revision"`
	UpdatedAt time.Time `gorm:"autoUpdateTime" json:"updated_at"`
}

// TableName 固定表名 postprocess_states。
func (PostProcessState) TableName() string { return "postprocess_states" }
