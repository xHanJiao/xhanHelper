package tool

import (
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"unicode/utf8"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/util/htmlsanitize"
)

func resultJSON(v map[string]any) *Result {
	data, err := json.Marshal(v)
	if err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("结果序列化失败: %v", err)}
	}
	return &Result{Success: true, Data: data}
}

// validateArtifactTags — 灵阅标签必填且限 1–5 个（归一化后计数）。
// 返回归一化后的标签串与给模型看的错误文案（空串＝通过）。
func validateArtifactTags(raw string) (string, string) {
	tags := service.NormalizeTags(raw)
	if tags == "" {
		return "", fmt.Sprintf("tags 必填：至少给这页打 1 个标签（1–%d 个，半角逗号分隔，如 手账,旅行）", maxArtifactTags)
	}
	if n := len(strings.Split(tags, ",")); n > maxArtifactTags {
		return "", fmt.Sprintf("标签最多 %d 个（收到 %d 个），合并成更少的维度", maxArtifactTags, n)
	}
	if utf8.RuneCountInString(tags) > maxArtifactTagsLen {
		return "", fmt.Sprintf("标签总长超过 %d 字，精简一下", maxArtifactTagsLen)
	}
	return tags, ""
}

// preparePage — 清洗（保留 image:<id> 引用）+ 张数闸 + 批量校验（存在、属于本人、文件在）。
//
// 不再在写入时读图/内联：页面正文只存引用，打开时按端取图（见 docs/design/image-refs/design.md）。
// 任何一张图不可用 → 整页失败并点名 id，不静默少图。
func (t *HTMLArtifactTool) preparePage(ec *ExecuteContext, raw string) (string, []string, error) {
	clean, ids, err := htmlsanitize.ProcessKeepingImageRefs(raw)
	if err != nil {
		return "", nil, err
	}
	if len(ids) > maxPageImages {
		return "", nil, fmt.Errorf("页面引用的图片超过 %d 张，少放几张", maxPageImages)
	}
	if len(ids) == 0 {
		return clean, nil, nil
	}
	assets, err := t.images.Repo().GetByIDsAndUser(ec.Ctx, ids, ec.UserID)
	if err != nil {
		return "", nil, fmt.Errorf("查图片记录: %w", err)
	}
	byID := make(map[string]model.ImageAsset, len(assets))
	for i := range assets {
		byID[assets[i].ID] = assets[i]
	}
	for _, id := range ids {
		a, ok := byID[id]
		if !ok {
			return "", nil, fmt.Errorf("图片 %s 不可用（不存在或不属于你）：从页面里去掉这张 <img> 或换一张再交", id)
		}
		if !t.images.HasFile(&a) {
			return "", nil, fmt.Errorf("图片 %s 的文件已丢失（可能被清理）：从页面里去掉这张 <img> 或换一张再交", id)
		}
	}
	return clean, ids, nil
}

// syncImageRefs — 把页面的引用集合对齐到 imageIDs（0 张 = 全部解绑）。
// 失败只降级记日志：页面已可用，图片还有 MarkReferenced 的 15 天 TTL 兜底。
func (t *HTMLArtifactTool) syncImageRefs(ec *ExecuteContext, artifactID string, ids []string) {
	if err := t.refs.Sync(ec.Ctx, model.ImageOwnerArtifact, artifactID, ids); err != nil {
		log.Printf("[html] sync image refs id=%s: %v", artifactID, err)
	}
	if len(ids) > 0 {
		if err := t.images.Repo().MarkReferenced(ec.Ctx, ids, ec.UserID); err != nil {
			log.Printf("[html] mark referenced id=%s: %v", artifactID, err)
		}
	}
}
