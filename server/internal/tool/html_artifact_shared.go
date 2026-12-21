package tool

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/util/htmlpolicy"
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

// preparePage — 新页面（Profile v1）清洗：htmlpolicy 规范化 + 张数闸 + 批量校验（存在、属于本人、文件在）。
func (t *HTMLArtifactTool) preparePage(ec *ExecuteContext, raw string) (htmlpolicy.CanonicalHTML, []string, error) {
	return t.preparePageForPolicy(ec, raw, htmlpolicy.PolicyV1)
}

// preparePageV0 — 老页面（policy_version=0）改版/局部 patch 的清洗：沿用旧的禁 JS 清洗器。
func (t *HTMLArtifactTool) preparePageV0(ec *ExecuteContext, raw string) (htmlpolicy.CanonicalHTML, []string, error) {
	clean, ids, err := htmlsanitize.ProcessKeepingImageRefs(raw)
	if err != nil {
		return "", nil, err
	}
	if err := validateArtifactImageIDs(ec, t, ids); err != nil {
		return "", nil, err
	}
	return htmlpolicy.CanonicalHTML(clean), ids, nil
}

// preparePageForPolicy — 按页面策略版本分流 v0/v1。
func (t *HTMLArtifactTool) preparePageForPolicy(ec *ExecuteContext, raw string, pv htmlpolicy.PolicyVersion) (htmlpolicy.CanonicalHTML, []string, error) {
	if pv < htmlpolicy.PolicyV1 {
		return t.preparePageV0(ec, raw)
	}
	// 模型输出闸（仅工具路径）：截断是第一信号，import 路径不受此限。
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) < htmlsanitize.MinBytes {
		return "", nil, fmt.Errorf("%w（不足 %d 字节），不像一个完整页面", htmlsanitize.ErrTooShort, htmlsanitize.MinBytes)
	}
	if !strings.Contains(strings.ToLower(raw), "</html>") {
		return "", nil, errors.New("HTML 不完整：缺少 </html> 收尾（可能是输出被截断），请重新生成完整页面")
	}
	res, err := htmlpolicy.Normalize(raw)
	if err != nil {
		return "", nil, err
	}
	for _, w := range res.Warnings {
		if w.Code == "removed_invalid_image_ref" && w.Count > 0 {
			return "", nil, errors.New(`图片引用格式不正确：图片只能写 <img src="image:<uuid>">`)
		}
	}
	if artifactBodyEmpty(string(res.HTML)) {
		return "", nil, fmt.Errorf("%w：页面没有正文内容", htmlsanitize.ErrTooShort)
	}
	if err := validateArtifactImageIDs(ec, t, res.ImageIDs); err != nil {
		return "", nil, err
	}
	return res.HTML, res.ImageIDs, nil
}

// validateArtifactImageIDs — 张数闸 + 批量校验（存在、属于本人、文件在）。
// 任何一张图不可用 → 整页失败并点名 id，不静默少图。
func validateArtifactImageIDs(ec *ExecuteContext, t *HTMLArtifactTool, ids []string) error {
	if len(ids) > maxPageImages {
		return fmt.Errorf("页面引用的图片超过 %d 张，少放几张", maxPageImages)
	}
	if len(ids) == 0 {
		return nil
	}
	assets, err := t.images.Repo().GetByIDsAndUser(ec.Ctx, ids, ec.UserID)
	if err != nil {
		return fmt.Errorf("查图片记录: %w", err)
	}
	byID := make(map[string]model.ImageAsset, len(assets))
	for i := range assets {
		byID[assets[i].ID] = assets[i]
	}
	for _, id := range ids {
		a, ok := byID[id]
		if !ok {
			return fmt.Errorf("图片 %s 不可用（不存在或不属于你）：从页面里去掉这张 <img> 或换一张再交", id)
		}
		if !t.images.HasFile(&a) {
			return fmt.Errorf("图片 %s 的文件已丢失（可能被清理）：从页面里去掉这张 <img> 或换一张再交", id)
		}
	}
	return nil
}

// artifactBodyEmpty — canonical 页面 body 是否有可见内容（文本 / 媒体 / 表单控件 / canvas / svg 等）。
func artifactBodyEmpty(canonical string) bool {
	doc, err := html.Parse(strings.NewReader(canonical))
	if err != nil {
		return false
	}
	var body *html.Node
	var find func(n *html.Node)
	find = func(n *html.Node) {
		for c := n.FirstChild; c != nil && body == nil; c = c.NextSibling {
			if c.Type == html.ElementNode && strings.EqualFold(c.Data, "body") {
				body = c
				return
			}
			find(c)
		}
	}
	find(doc)
	if body == nil {
		return true
	}
	meaningful := map[string]bool{
		"img": true, "svg": true, "canvas": true, "video": true, "audio": true, "hr": true,
		"input": true, "select": true, "textarea": true, "button": true, "iframe": true,
		"table": true, "math": true, "progress": true, "meter": true,
	}
	var walk func(n *html.Node) bool
	walk = func(n *html.Node) bool {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			switch c.Type {
			case html.TextNode:
				if strings.TrimSpace(c.Data) != "" {
					return true
				}
			case html.ElementNode:
				tag := strings.ToLower(c.Data)
				if tag == "script" || tag == "style" || tag == "template" {
					continue
				}
				if meaningful[tag] {
					return true
				}
				if walk(c) {
					return true
				}
			}
		}
		return false
	}
	return !walk(body)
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
