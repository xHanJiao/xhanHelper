package model

import (
	"time"

	"gorm.io/gorm"
)

// RawContentRefConversation — raw_contents.ref_type：归属某个会话（清理/无痕销毁按此引用硬删）。
const RawContentRefConversation = "conversation"

// RawContent — 工具结果完整原文（某次调用的不可变快照）。
// 通用表：只认「归属 + 类型 + 原文 + 泛型引用 + 不可信标记」，不认识 URL/tool/function
// （URL/hint 等属于工具自己的领域字段，留在投影后的结果里）。
// 每次工具调用写一条新 UUID，不按内容去重、不覆盖、不原地更新（ls → rm → ls 各自独立）。
type RawContent struct {
	ID        string `gorm:"primaryKey;size:36" json:"id"`
	UserID    string `gorm:"size:36;not null;index" json:"user_id"`
	MimeType  string `gorm:"size:64;not null" json:"mime_type"`
	Content   string `gorm:"type:mediumtext;not null" json:"content"`
	SizeBytes int64  `gorm:"not null" json:"size_bytes"`
	// RefType / RefID — 可选泛型引用（如 conversation/<convID>），用于清理与关联，不做访问控制。
	RefType string `gorm:"size:32;index:idx_raw_content_ref,priority:1" json:"ref_type"`
	RefID   string `gorm:"size:36;index:idx_raw_content_ref,priority:2" json:"ref_id"`
	// Untrusted — 内容来源是否为网页/浏览器等不可信来源；raw_content.read 据此套来源信封。
	Untrusted bool           `gorm:"not null;default:false" json:"untrusted"`
	CreatedAt time.Time      `gorm:"index" json:"created_at"`
	DeletedAt gorm.DeletedAt `gorm:"index" json:"-"`
}
