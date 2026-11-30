package model

import "time"

// ImageOwnerArtifact — 灵阅页面（HTML 产物）。
// ImageOwnerDocument — 文档（含回收站；硬删才解绑）。
const (
	ImageOwnerArtifact = "artifact"
	ImageOwnerDocument = "document"
)

// ImageRef — 图片被哪个作品引用（pin）。存在一行 = 该图在 owner 存活期间不参与 TTL 清理。
//
// 复合主键 (image_id, owner_type, owner_id) 天然去重；owner 侧另建索引，
// 删除/对账按 owner 扫。聊天图片不写这张表（仍走 ImageAsset.Referenced + 15 天 TTL）。
type ImageRef struct {
	ImageID   string    `gorm:"primaryKey;size:36" json:"image_id"`
	OwnerType string    `gorm:"primaryKey;size:16;index:idx_image_refs_owner,priority:1" json:"owner_type"`
	OwnerID   string    `gorm:"primaryKey;size:36;index:idx_image_refs_owner,priority:2" json:"owner_id"`
	CreatedAt time.Time `gorm:"autoCreateTime" json:"created_at"`
}
