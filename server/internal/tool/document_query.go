package tool

import (
	"encoding/json"
	"strings"

	"xhan-helper/internal/util"
)

func (t *DocumentTool) queryDocuments(ec *ExecuteContext, args json.RawMessage) *Result {
	var req struct {
		Tag     string          `json:"tag"`
		Keyword string          `json:"keyword"`
		Fields  json.RawMessage `json:"fields"`
		Limit   *int            `json:"limit"`
		Offset  *int            `json:"offset"`
	}
	if err := decodeArgs(args, &req); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	limit, offset, errMsg := resolvePaging(req.Limit, req.Offset)
	if errMsg != "" {
		return &Result{Success: false, Error: errMsg}
	}
	sel, explicit, err := parseFieldsRaw(req.Fields, docListFields)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	if !explicit {
		sel = fieldSet(docDefaultFields...)
	}

	list, total, err := t.docRepo.List(ec.Ctx, ec.UserID, req.Tag, req.Keyword, nil, "", limit, offset)
	if err != nil {
		return &Result{Success: false, Error: "query documents: " + err.Error()}
	}

	result := make([]map[string]interface{}, 0, len(list))
	for _, d := range list {
		full := map[string]interface{}{
			"id":         d.ID,
			"title":      d.Title,
			"tags":       d.Tags,
			"audience":   d.Audience,
			"created_at": d.CreatedAt,
			"updated_at": d.UpdatedAt,
			"preview":    util.TruncateContent(d.Content, docPreviewLen),
		}
		if d.ConversationID != nil {
			full["conversation_id"] = *d.ConversationID
		}
		result = append(result, projectFields(full, sel))
	}

	out := map[string]interface{}{
		"documents": result,
		"total":     total,
	}
	if !explicit && len(result) > 0 {
		out["hint"] = docPreviewHint
	}
	data, _ := json.Marshal(out)
	return &Result{Success: true, Data: data}
}

func (t *DocumentTool) listDocuments(ec *ExecuteContext, args json.RawMessage) *Result {
	var req struct {
		Fields json.RawMessage `json:"fields"`
		Limit  *int            `json:"limit"`
		Offset *int            `json:"offset"`
	}
	if err := decodeArgs(args, &req); err != nil {
		if strings.Contains(err.Error(), `unknown field "tag"`) || strings.Contains(err.Error(), `unknown field "keyword"`) {
			return &Result{Success: false, Error: "list_documents 不支持筛选（tag/keyword），请改用 query_documents"}
		}
		return &Result{Success: false, Error: err.Error()}
	}
	limit, offset, errMsg := resolvePaging(req.Limit, req.Offset)
	if errMsg != "" {
		return &Result{Success: false, Error: errMsg}
	}
	sel, explicit, err := parseFieldsRaw(req.Fields, docListFields)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	if !explicit {
		sel = fieldSet(docDefaultFields...)
	}

	list, total, err := t.docRepo.List(ec.Ctx, ec.UserID, "", "", nil, "", limit, offset)
	if err != nil {
		return &Result{Success: false, Error: "list documents: " + err.Error()}
	}

	result := make([]map[string]interface{}, 0, len(list))
	for _, d := range list {
		full := map[string]interface{}{
			"id":         d.ID,
			"title":      d.Title,
			"tags":       d.Tags,
			"audience":   d.Audience,
			"created_at": d.CreatedAt,
			"updated_at": d.UpdatedAt,
			"preview":    util.TruncateContent(d.Content, docPreviewLen),
		}
		if d.ConversationID != nil {
			full["conversation_id"] = *d.ConversationID
		}
		result = append(result, projectFields(full, sel))
	}

	out := map[string]interface{}{
		"documents": result,
		"total":     total,
	}
	if !explicit && len(result) > 0 {
		out["hint"] = docPreviewHint
	}
	data, _ := json.Marshal(out)
	return &Result{Success: true, Data: data}
}

func (t *DocumentTool) listTags(ec *ExecuteContext, args json.RawMessage) *Result {
	if err := decodeArgs(args, &struct{}{}); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	tags, err := t.docRepo.ListTags(ec.Ctx, ec.UserID, "")
	if err != nil {
		return &Result{Success: false, Error: "list tags: " + err.Error()}
	}
	data, _ := json.Marshal(map[string]interface{}{"tags": tags})
	return &Result{Success: true, Data: data}
}
