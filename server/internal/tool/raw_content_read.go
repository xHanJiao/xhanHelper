package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"gorm.io/gorm"

	"go.uber.org/zap"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
)

const (
	rawContentReadDefaultLimit = 4000
	rawContentReadMaxLimit     = 8000
	rawContentReadHint         = "以上是 raw_id 对应那次工具调用时的快照内容，不是实时状态；要看最新状态请重新调用原工具。"
)

// RawContentReader — raw_content.read 的只读依赖（生产实现 = service.RawContentRepo）。
type RawContentReader interface {
	Get(ctx context.Context, rawID, userID string) (*model.RawContent, error)
}

// RawContentTool — 通用只读工具：按 raw_id 分页读取 raw_contents 里的完整原文快照。
type RawContentTool struct {
	repo RawContentReader
}

// NewRawContentTool 创建 raw_content 工具。repo 为 nil 时 panic（接线 bug 炸在明处）。
func NewRawContentTool(repo RawContentReader) *RawContentTool {
	if repo == nil {
		panic("[tool] RawContentTool requires non-nil reader (wiring bug)")
	}
	return &RawContentTool{repo: repo}
}

func (t *RawContentTool) Name() string { return "raw_content" }

func (t *RawContentTool) Description() string {
	return "读取工具结果过大时存下的完整原文快照（raw_id 来自投影后的工具结果）。按字符偏移分页，默认 4000、上限 8000 字符；这是该次调用时的快照，不是实时状态，要看最新状态请重新调用原工具。"
}

func (t *RawContentTool) Catalog() (CatalogEntry, bool) {
	return CatalogEntry{
		ShortDesc: "读取过大工具结果的完整原文快照（raw_content.read，按偏移分页）。",
		Funcs:     []string{"read"},
	}, true
}

func (t *RawContentTool) ReadOnlyFuncs() map[string]bool { return AllReadOnly(t) }

func (t *RawContentTool) Functions() []FuncSchema {
	return []FuncSchema{
		{
			Name:        "read",
			Display:     "读取原文",
			Description: "按 raw_id 读取保存的完整原文快照（只读）。offset/limit 都是字符（rune）偏移；默认 offset=0、limit=4000，上限 8000。返回 content、total_chars、next_offset、eof、truncated；这是调用当时的快照，要看最新状态请重新调用原工具。",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"raw_id": map[string]interface{}{
						"type":        "string",
						"description": "工具结果被投影时给出的 raw_id",
					},
					"offset": map[string]interface{}{
						"type":        "integer",
						"description": "起始字符偏移（rune），默认 0",
					},
					"limit": map[string]interface{}{
						"type":        "integer",
						"description": "本次最多返回多少字符（rune），默认 4000，上限 8000",
					},
				},
				"required": []string{"raw_id"},
			},
		},
	}
}

func (t *RawContentTool) Execute(ec *ExecuteContext, funcName string, args json.RawMessage) *Result {
	if funcName != "read" {
		return &Result{Success: false, Error: fmt.Sprintf("未知函数: %s", funcName)}
	}
	var a struct {
		RawID  string `json:"raw_id"`
		Offset *int   `json:"offset"`
		Limit  *int   `json:"limit"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("参数解析失败: %v", err)}
	}
	rawID := strings.TrimSpace(a.RawID)
	if rawID == "" {
		return &Result{Success: false, Error: "raw_id 必填"}
	}
	offset := 0
	if a.Offset != nil {
		offset = *a.Offset
	}
	if offset < 0 {
		return &Result{Success: false, Error: fmt.Sprintf("offset 不能为负数（当前 %d）", offset)}
	}
	limit := rawContentReadDefaultLimit
	if a.Limit != nil {
		limit = *a.Limit
	}
	if limit < 1 {
		return &Result{Success: false, Error: fmt.Sprintf("limit 需 ≥1（当前 %d，上限 %d）", limit, rawContentReadMaxLimit)}
	}
	if limit > rawContentReadMaxLimit {
		limit = rawContentReadMaxLimit
	}

	row, err := t.repo.Get(ec.Ctx, rawID, ec.UserID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// 不存在/已删/已过期/别人的 raw_id 用同一句错误，不泄漏存在性。
			return &Result{Success: false, Error: "读不到该 raw_id 对应的原文（不存在、已过期或不属于当前用户）；请重新调用原工具获取新结果。"}
		}
		logging.L().Error(fmt.Sprintf("[raw_content] read raw_id=%s user=%s", rawID, ec.UserID), zap.Error(err))
		return &Result{Success: false, Error: "读取原文失败（服务端错误，已记录日志）；请稍后重试"}
	}

	total := utf8.RuneCountInString(row.Content)
	content := ""
	eof := true
	nextOffset := total
	truncated := false
	if offset < total {
		end := offset + limit
		if end > total {
			end = total
		}
		content = sliceRunes(row.Content, offset, end)
		nextOffset = end
		eof = end >= total
		truncated = !eof
	}

	out := map[string]any{
		"raw_id":      rawID,
		"offset":      offset,
		"limit":       limit,
		"total_chars": total,
		"eof":         eof,
		"next_offset": nextOffset,
		"truncated":   truncated,
		"content":     content,
		"hint":        rawContentReadHint,
	}
	if row.Untrusted {
		out["untrusted"] = true
	}
	data, err := json.Marshal(out)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[raw_content] marshal result raw_id=%s", rawID), zap.Error(err))
		return &Result{Success: false, Error: "读取结果序列化失败（已记录日志）"}
	}
	return &Result{Success: true, Data: data, Projected: true}
}

// sliceRunes 返回 s 的 [startRune, endRune) 片段（rune 下标），不分配整串 []rune
// （16MB mediumtext 下 []rune 转换要多花数倍内存）。
func sliceRunes(s string, startRune, endRune int) string {
	if startRune < 0 || endRune <= startRune {
		return ""
	}
	startByte, endByte := -1, len(s)
	idx := 0
	for bytePos := range s {
		if idx == startRune && startByte < 0 {
			startByte = bytePos
		}
		if idx == endRune {
			endByte = bytePos
			break
		}
		idx++
	}
	if startByte < 0 {
		return ""
	}
	return s[startByte:endByte]
}
