package model

// ImageCardRef — 落进 assistant 消息的图片引用（只存 id + 展示所需的轻量字段）。
// URL / MIME / 大小读时由 attachImageCards 一次 IN 查询展开，别冗余落库。
type ImageCardRef struct {
	ID         string `json:"id"`
	Width      int    `json:"width,omitempty"`
	Height     int    `json:"height,omitempty"`
	Ratio      string `json:"ratio,omitempty"`
	Resolution string `json:"resolution,omitempty"`
}

// ImageCard — 聊天产物卡展示的一张生成图（接口返回用，不落库）。
type ImageCard struct {
	ID         string `json:"id"`
	URL        string `json:"url"` // /api/images/<id>/file
	Mime       string `json:"mime"`
	Bytes      int64  `json:"bytes"`
	Width      int    `json:"width,omitempty"`
	Height     int    `json:"height,omitempty"`
	Ratio      string `json:"ratio,omitempty"`
	Resolution string `json:"resolution,omitempty"`
	Available  bool   `json:"available"` // false = 记录/文件已被清理
}
