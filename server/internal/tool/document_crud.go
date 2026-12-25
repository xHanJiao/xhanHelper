package tool

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"go.uber.org/zap"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/util"
)

func (t *DocumentTool) createDocument(ec *ExecuteContext, args json.RawMessage) *Result {
	var req struct {
		Title    string `json:"title"`
		Content  string `json:"content"`
		Tags     string `json:"tags"`
		Audience string `json:"audience"`
	}
	if err := decodeArgs(args, &req); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	if req.Title == "" || req.Content == "" {
		return &Result{Success: false, Error: "title and content required"}
	}
	if !model.ValidDocumentAudience(req.Audience) {
		return &Result{Success: false, Error: "audience 必填，且必须为 finished（给用户读）或 internal（给助手后续工作用）"}
	}
	if utf8.RuneCountInString(req.Content) > maxDocumentContentLen {
		return &Result{Success: false, Error: fmt.Sprintf("文档正文超长（≤%d 字），请拆分成多篇文档", maxDocumentContentLen)}
	}
	if utf8.RuneCountInString(req.Title) > maxDocumentTitleLen {
		return &Result{Success: false, Error: fmt.Sprintf("文档标题超长（≤%d 字），请精简", maxDocumentTitleLen)}
	}

	doc := &model.Document{
		ID:       uuid.New().String(),
		UserID:   ec.UserID,
		Title:    req.Title,
		Content:  req.Content,
		Tags:     service.NormalizeTags(req.Tags),
		Audience: req.Audience,
	}
	if ec.ConvID != "" {
		convID := ec.ConvID
		doc.ConversationID = &convID
	}

	if err := t.docRepo.Create(ec.Ctx, doc); err != nil {
		return &Result{Success: false, Error: "create document: " + err.Error()}
	}
	t.syncDocumentImages(ec.Ctx, ec.UserID, doc.ID, req.Content)

	data, _ := json.Marshal(map[string]interface{}{
		"id":       doc.ID,
		"title":    doc.Title,
		"audience": doc.Audience,
		"message":  "文档已保存",
	})
	return &Result{Success: true, Data: data}
}

func (t *DocumentTool) getDocument(ec *ExecuteContext, args json.RawMessage) *Result {
	var req struct {
		ID         string `json:"id"`
		CharOffset int    `json:"char_offset"`
		CharLimit  int    `json:"char_limit"`
	}
	if err := decodeArgs(args, &req); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	if req.ID == "" {
		return &Result{Success: false, Error: "id required"}
	}
	if req.CharOffset < 0 {
		req.CharOffset = 0
	}
	if req.CharLimit <= 0 {
		req.CharLimit = defaultDocWindowLen
	}
	if req.CharLimit > maxDocWindowLen {
		req.CharLimit = maxDocWindowLen
	}

	doc, err := t.docRepo.GetByID(ec.Ctx, req.ID, ec.UserID)
	if err != nil {
		return &Result{Success: false, Error: "document not found: " + err.Error()}
	}

	runes := []rune(doc.Content)
	total := len(runes)
	if req.CharOffset > total {
		req.CharOffset = total
	}
	end := req.CharOffset + req.CharLimit
	if end > total {
		end = total
	}
	truncated := end < total

	result := map[string]interface{}{
		"id":          doc.ID,
		"title":       doc.Title,
		"content":     string(runes[req.CharOffset:end]),
		"tags":        doc.Tags,
		"created_at":  doc.CreatedAt,
		"updated_at":  doc.UpdatedAt,
		"char_offset": req.CharOffset,
		"char_limit":  req.CharLimit,
		"total_chars": total,
		"total_lines": strings.Count(doc.Content, "\n") + 1,
		"truncated":   truncated,
	}
	if truncated {
		result["next_char_offset"] = end
		result["outline"] = docOutline(doc.Content)
		result["hint"] = docWindowHint
	}
	if doc.ConversationID != nil {
		result["conversation_id"] = *doc.ConversationID
	}

	data, _ := json.Marshal(result)
	return &Result{Success: true, Data: data}
}

// docOutline 提取 Markdown 标题行，返回紧凑目录串 "rune偏移: 标题"，供模型定位后按 char_offset 续读。
func docOutline(content string) string {
	var sb strings.Builder
	count := 0
	offset := 0
	for _, line := range strings.Split(content, "\n") {
		if count >= maxDocOutlineEntries {
			break
		}
		if title, ok := markdownHeading(line); ok {
			if count > 0 {
				sb.WriteString("\n")
			}
			fmt.Fprintf(&sb, "%d: %s", offset, util.TruncateContent(title, maxDocOutlineTitleLen))
			count++
		}
		offset += utf8.RuneCountInString(line) + 1
	}
	return sb.String()
}

// markdownHeading 判断是否为 Markdown 标题行（#~###### + 空格），返回含标记的标题行（如 "## 小节"）。
func markdownHeading(line string) (string, bool) {
	if !strings.HasPrefix(line, "#") {
		return "", false
	}
	trimmed := strings.TrimLeft(line, "#")
	level := len(line) - len(trimmed)
	if level > 6 || !strings.HasPrefix(trimmed, " ") {
		return "", false
	}
	return strings.TrimRight(line, " \t"), true
}

func (t *DocumentTool) updateDocument(ec *ExecuteContext, args json.RawMessage) *Result {
	var req struct {
		ID       string  `json:"id"`
		Title    string  `json:"title"`
		Content  string  `json:"content"`
		Tags     *string `json:"tags"`
		Audience *string `json:"audience"`
		OldText  string  `json:"old_text"`
		NewText  *string `json:"new_text"`
		Count    *int    `json:"count"`
	}
	if err := decodeArgs(args, &req); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	if req.ID == "" {
		return &Result{Success: false, Error: "id required"}
	}
	// 同一文档的并发局部替换必须串行，否则后写者用旧快照整列覆盖前一次改动。
	unlock := t.mu.lock(req.ID)
	defer unlock()
	if req.OldText != "" && req.Content != "" {
		return &Result{Success: false, Error: "old_text 与 content 互斥，局部替换用 old_text，全量重写才用 content"}
	}
	if req.OldText != "" && req.NewText == nil {
		return &Result{Success: false, Error: "old_text 需要搭配 new_text 使用"}
	}

	// 局部替换需要读当前内容做匹配
	current, err := t.docRepo.GetByID(ec.Ctx, req.ID, ec.UserID)
	if err != nil {
		return &Result{Success: false, Error: "document not found: " + err.Error()}
	}

	updates := map[string]interface{}{}
	if req.OldText != "" {
		n := strings.Count(current.Content, req.OldText)
		limit := 1
		if req.Count != nil {
			if *req.Count <= 0 {
				return &Result{Success: false, Error: "count 必须为正整数"}
			}
			if *req.Count > n {
				return &Result{Success: false, Error: fmt.Sprintf("old_text 在文档中仅匹配 %d 处，无法替换 %d 处", n, *req.Count)}
			}
			limit = *req.Count
		} else {
			if n == 0 {
				return &Result{Success: false, Error: "old_text 未在文档中找到，请先用 get_document 核对原文（注意精确匹配）"}
			}
			if n > 1 {
				return &Result{Success: false, Error: fmt.Sprintf("old_text 在文档中匹配 %d 处，请加长片段使其唯一，或用 count 指定替换数量", n)}
			}
		}
		updates["content"] = strings.Replace(current.Content, req.OldText, *req.NewText, limit)
	} else if req.Content != "" {
		updates["content"] = req.Content
	}
	if c, ok := updates["content"].(string); ok && utf8.RuneCountInString(c) > maxDocumentContentLen {
		return &Result{Success: false, Error: fmt.Sprintf("文档正文超长（≤%d 字），请拆分成多篇文档", maxDocumentContentLen)}
	}
	if req.Title != "" {
		if utf8.RuneCountInString(req.Title) > maxDocumentTitleLen {
			return &Result{Success: false, Error: fmt.Sprintf("文档标题超长（≤%d 字），请精简", maxDocumentTitleLen)}
		}
		updates["title"] = req.Title
	}
	if req.Tags != nil {
		updates["tags"] = service.NormalizeTags(*req.Tags)
	}
	if req.Audience != nil {
		if !model.ValidDocumentAudience(*req.Audience) {
			return &Result{Success: false, Error: "audience 必须为 finished 或 internal"}
		}
		updates["audience"] = *req.Audience
	}
	if len(updates) == 0 {
		return &Result{Success: true, Data: []byte(`{"message":"nothing to update"}`)}
	}

	if err := t.docRepo.Update(ec.Ctx, req.ID, ec.UserID, updates); err != nil {
		return &Result{Success: false, Error: "update document: " + err.Error()}
	}

	// 回填写后的权威 title/tags/preview，供客户端文档卡片展示，避免模型未传 title 时卡片退化成占位标题
	newTitle := current.Title
	if v, ok := updates["title"].(string); ok {
		newTitle = v
	}
	newTags := current.Tags
	if v, ok := updates["tags"].(string); ok {
		newTags = v
	}
	newContent := current.Content
	if v, ok := updates["content"].(string); ok {
		newContent = v
	}
	newAudience := current.Audience
	if v, ok := updates["audience"].(string); ok {
		newAudience = v
	}
	out := map[string]interface{}{
		"id":       req.ID,
		"message":  "文档已更新",
		"title":    newTitle,
		"tags":     newTags,
		"audience": newAudience,
		"preview":  util.TruncateContent(newContent, docPreviewLen),
	}
	// 正文变了就重算用户划线批注的锚点，把失活情况如实报回去
	if newContent, ok := updates["content"].(string); ok {
		t.syncDocumentImages(ec.Ctx, ec.UserID, req.ID, newContent)
		affected, orphaned, err := t.annoRepo.RelocateAll(ec.Ctx, req.ID, ec.UserID, newContent)
		if err != nil {
			// 不影响正文已更新的结果，就地记日志
			logging.L().Warn(fmt.Sprintf("[document] RelocateAll doc=%s user=%s", req.ID, ec.UserID), zap.Error(err))
		} else if affected > 0 {
			out["annotations_affected"] = affected
			out["annotations_orphaned"] = orphaned
			if orphaned > 0 {
				out["message"] = fmt.Sprintf("文档已更新；本次改动使 %d 条用户划线批注失效，可在文档批注列表里看到", orphaned)
			}
		}
	}

	data, _ := json.Marshal(out)
	return &Result{Success: true, Data: data}
}

func (t *DocumentTool) deleteDocument(ec *ExecuteContext, args json.RawMessage) *Result {
	var req struct {
		ID string `json:"id"`
	}
	if err := decodeArgs(args, &req); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	if req.ID == "" {
		return &Result{Success: false, Error: "id required"}
	}

	rows, err := t.docRepo.Delete(ec.Ctx, req.ID, ec.UserID)
	if err != nil {
		return &Result{Success: false, Error: "delete document: " + err.Error()}
	}
	if rows == 0 {
		return &Result{Success: false, Error: "document not found"}
	}

	data, _ := json.Marshal(map[string]interface{}{"id": req.ID, "message": "文档已移入回收站（7 天内可恢复）"})
	return &Result{Success: true, Data: data}
}
