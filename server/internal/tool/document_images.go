package tool

import (
	"context"
	"regexp"

	"fmt"
	"go.uber.org/zap"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
)

// docImageRefRe 匹配文档正文里引用图床图片的 Markdown 片段：![](/images/<uuid>.<ext>)
// 只认图床路径（/images/ + UUID），外链图片不处理。
var docImageRefRe = regexp.MustCompile(`!\[[^\]]*\]\(/images/([0-9a-fA-F-]{36})\.(?:png|jpg|jpeg|gif|webp)\)`)

// DocumentImageIDs 解析正文里引用的图床图片 id，去重保序。回填命令与保存路径共用同一口径。
func DocumentImageIDs(content string) []string {
	matches := docImageRefRe.FindAllStringSubmatch(content, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(matches))
	ids := make([]string, 0, len(matches))
	for _, m := range matches {
		id := m[1]
		if seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	return ids
}

// syncDocumentImages 把正文里引用的本人图床图片升级为可公开分享的文档配图
// （public + source=doc + referenced=true，分享页/PDF 要用），并把文档的 image_refs
// 对齐到这批图：新增/删除都在下一次保存时收敛。
//
// 失败只记日志，不打断文档保存——正文已落库，这次没 pin 上最多让图按 TTL 提前过期。
// 升级失败时有意不动引用：宁可保留已有 pin，也不要因为一次数据库抖动把它们清空。
func (t *DocumentTool) syncDocumentImages(ctx context.Context, userID, docID, content string) {
	ids := DocumentImageIDs(content)
	if t.imageRepo != nil && len(ids) > 0 {
		owned, err := t.imageRepo.PromoteToDoc(ctx, ids, userID)
		if err != nil {
			logging.L().Error(fmt.Sprintf("[document] promote images failed: user=%s count=%d", userID, len(ids)), zap.Error(err))
			return
		}
		ids = owned
	}
	if err := t.refs.Sync(ctx, model.ImageOwnerDocument, docID, ids); err != nil {
		logging.L().Error(fmt.Sprintf("[document] sync image refs failed: doc=%s", docID), zap.Error(err))
	}
}
