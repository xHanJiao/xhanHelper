package tool

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"go.uber.org/zap"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
)

const (
	defaultProjectionMaxChars = 10000
	projectionPreviewRunes    = 500
	clientPointerPreviewRunes = 4000
	// 默认投影保留的顶层小标量元数据限制（避免把大字段复制进指针）。
	maxProjectionExtraScalars = 16
	maxProjectionScalarRunes  = 64
	maxProjectionScalarBytes  = 256
)

// Projector — 工具结果默认投影收口（服务端工具在 Registry.ExecuteByName 返回后，
// 客户端工具在 clientToolCaller 拿到结果后统一调用）。
// 显式 wrapper 规则（RawContentWrapper / ProjectionWrapper）已置 Result.Projected 的跳过；
// 客户端 fs/shell 溢出指针结果收敛预览到 ~4k（保留 output_path/truncated）；客户端分页信封豁免；
// 其余成功结果整条 tool.Result JSON 序列化后超过 default_max_chars（rune）→ 原文存 raw_contents
// 并返回 {raw_id,total_chars,truncated,preview,hint} 指针。
type Projector struct {
	store    RawContentStore
	maxChars int
}

// NewProjector 创建默认投影器。store 为 nil 时 panic（接线 bug 炸在明处）。
func NewProjector(store RawContentStore, maxChars int) *Projector {
	if store == nil {
		panic("[tool] Projector requires non-nil raw content store (wiring bug)")
	}
	if maxChars <= 0 {
		maxChars = defaultProjectionMaxChars
	}
	return &Projector{store: store, maxChars: maxChars}
}

// projectionReservedKeys — 指针结构保留字段（不可被 Data 顶层标量覆盖）。
var projectionReservedKeys = map[string]bool{
	"raw_id": true, "total_chars": true, "truncated": true, "preview": true, "hint": true,
	"raw_store_failed": true, "note": true,
	"untrusted": true, "artifact_id": true, "title": true, "type": true, "summary": true, "image_cards": true,
}

// ProjectResult 对结果做默认投影（幂等：已 Projected 的直接返回）。
// readonly 表示被调函数是否声明只读（服务端工具按 ReadOnlyFuncs 判定；客户端工具保守传 false）。
func (p *Projector) ProjectResult(ec *ExecuteContext, tc ToolCall, res *Result, readonly bool) *Result {
	if p == nil || res == nil || !res.Success || res.Projected {
		return res
	}
	if applyClientPointerRule(tc, res) {
		return res
	}
	if isClientPagedEnvelope(tc, res.Data) {
		return res
	}
	rawJSON, err := json.Marshal(res)
	if err != nil {
		// Data 非法导致整条序列化失败：保持原样，由调用方现有兜底处理（不在这里丢内容）。
		return res
	}
	resultRunes := utf8.RuneCount(rawJSON)
	if resultRunes <= p.maxChars {
		return res
	}
	meta := extractProjectedMeta(res.Data)
	// total_chars 与 raw_content.read 同口径（Data 的 rune 数），
	// 阈值仍按整条 tool.Result JSON 序列化后计算（见上）。
	totalChars := utf8.RuneCount(res.Data)
	preview := truncateRunes(string(res.Data), projectionPreviewRunes)
	rawID, err := p.store.Store(ec.Ctx, ec.UserID, "application/json", string(res.Data),
		model.RawContentRefConversation, ec.ConvID, IsUntrustedToolResult(tc, res))
	if err != nil {
		logging.L().Error(fmt.Sprintf("[tool] default projection raw store failed (tool=%s.%s user=%s conv=%s)", tc.Tool, tc.Function, ec.UserID, ec.ConvID), zap.Error(err))
		if readonly {
			return &Result{Success: false, Error: "工具结果过大且完整原文保存失败（服务端错误，已记录日志）；请稍后重试", ResourceInject: res.ResourceInject}
		}
		m := map[string]any{
			"raw_store_failed": true,
			"note":             "操作已执行，请勿重复执行，可用查询工具核对",
			"preview":          preview,
		}
		addMetaToMap(m, meta)
		return &Result{Success: true, Projected: true, Writes: res.Writes, Data: projectionMustMarshal(m), ResourceInject: res.ResourceInject}
	}
	m := map[string]any{
		"raw_id":      rawID,
		"total_chars": totalChars,
		"truncated":   true,
		"preview":     preview,
		"hint":        fmt.Sprintf("结果过大（%d 字符），完整内容已存为 raw_id；用 raw_content.read(raw_id, offset=...) 分段读取（默认 4000、上限 8000 字符）。这是该次调用时的快照，不是实时状态；要看最新状态请重新调用原工具。", totalChars),
	}
	addMetaToMap(m, meta)
	data, err := json.Marshal(m)
	if err != nil {
		// 序列化元数据失败（理论上不可能）：返回最小指针，不丢 raw_id。
		data = projectionMustMarshal(map[string]any{
			"raw_id": rawID, "total_chars": totalChars, "truncated": true, "preview": preview,
		})
	}
	return &Result{Success: true, Data: data, Writes: res.Writes, Projected: true, ResourceInject: res.ResourceInject}
}

type projectedMeta struct {
	untrusted    bool
	artifactID   string
	title        string
	artifactType string
	summary      string
	imageCards   json.RawMessage
	extras       map[string]any
}

// extractProjectedMeta 投影前提取必须保留的元数据：
// 固定安全/卡片字段（untrusted/artifact_id/title/type/summary/image_cards）
// + Data 顶层小标量（string/bool/number，限长限量）——避免 document.id / char_offset、
// bookkeeping.bill_id / updated 等小字段被投影吃掉。
func extractProjectedMeta(data json.RawMessage) projectedMeta {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return projectedMeta{}
	}
	var known struct {
		Untrusted  bool            `json:"untrusted"`
		ArtifactID string          `json:"artifact_id"`
		Title      string          `json:"title"`
		Type       string          `json:"type"`
		Summary    string          `json:"summary"`
		ImageCards json.RawMessage `json:"image_cards"`
	}
	if err := json.Unmarshal(data, &known); err != nil {
		// 元数据字段类型异常时降级（仍继续保留其它可识别的小标量），不是流程性错误。
		logging.L().Error("[tool] projection metadata decode failed", zap.Error(err))
	}
	meta := projectedMeta{
		untrusted:    known.Untrusted,
		artifactID:   known.ArtifactID,
		title:        known.Title,
		artifactType: known.Type,
		summary:      known.Summary,
	}
	if trimmed := bytes.TrimSpace(known.ImageCards); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		meta.imageCards = append(json.RawMessage(nil), trimmed...)
	}
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if len(meta.extras) >= maxProjectionExtraScalars {
			break
		}
		if projectionReservedKeys[k] {
			continue
		}
		val, ok := projectionScalar(raw[k])
		if !ok {
			continue
		}
		if meta.extras == nil {
			meta.extras = make(map[string]any)
		}
		meta.extras[k] = val
	}
	return meta
}

// projectionScalar 只接受顶层小标量（短字符串 / bool / 数字字面量）；数组/对象/null/长文本跳过。
func projectionScalar(raw json.RawMessage) (any, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, false
	}
	switch trimmed[0] {
	case '"':
		if len(trimmed) > maxProjectionScalarBytes {
			return nil, false
		}
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil || utf8.RuneCountInString(s) > maxProjectionScalarRunes {
			return nil, false
		}
		return s, true
	case 't', 'f':
		var b bool
		if err := json.Unmarshal(trimmed, &b); err != nil {
			return nil, false
		}
		return b, true
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		if len(trimmed) > 32 {
			return nil, false
		}
		return append(json.RawMessage(nil), trimmed...), true
	default:
		return nil, false
	}
}

// addMetaToMap 把保留元数据写进指针 map（不覆盖已有保留字段）。
func addMetaToMap(m map[string]any, meta projectedMeta) {
	if meta.untrusted {
		m["untrusted"] = true
	}
	if meta.artifactID != "" {
		m["artifact_id"] = meta.artifactID
	}
	if meta.title != "" {
		m["title"] = meta.title
	}
	if meta.artifactType != "" {
		m["type"] = meta.artifactType
	}
	if meta.summary != "" {
		m["summary"] = meta.summary
	}
	if len(meta.imageCards) > 0 {
		m["image_cards"] = meta.imageCards
	}
	for k, v := range meta.extras {
		if _, exists := m[k]; !exists {
			m[k] = v
		}
	}
}

func projectionMustMarshal(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		// 这些结构都是纯标量/字符串，Marshal 不会失败；真失败也不能 panic 打断会话。
		logging.L().Error("[tool] marshal projection result failed", zap.Error(err))
		return json.RawMessage(`{"truncated":true}`)
	}
	return b
}

// isClientPagedEnvelope 判断客户端分页信封（>200KB 兜底路径）→ 豁免默认投影，避免二次分页。
// 判定：result_read_more 的续读页（无 page_token）或首页 {truncated:true,page_token:"..."}。
func isClientPagedEnvelope(tc ToolCall, data json.RawMessage) bool {
	if tc.Function == "result_read_more" {
		return true
	}
	trimmed := strings.TrimSpace(string(data))
	if !strings.HasPrefix(trimmed, "{") {
		return false
	}
	var env struct {
		Truncated bool   `json:"truncated"`
		PageToken string `json:"page_token"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		return false
	}
	return env.Truncated && env.PageToken != ""
}

// applyClientPointerRule 对客户端 fs/shell 的溢出指针结果（带 output_path）把预览压到 ~4k，
// 保留 output_path/truncated/total_bytes/note/exit_code 等全部指针字段（避免默认投影把指针包进 raw_id）。
// 返回是否发生了改动（发生改写时已置 Projected=true）。
func applyClientPointerRule(tc ToolCall, res *Result) bool {
	if tc.Tool != "fs" && tc.Tool != "shell" {
		return false
	}
	switch {
	case tc.Tool == "fs" && (tc.Function == "read" || tc.Function == "glob" || tc.Function == "grep"):
	case tc.Tool == "shell" && tc.Function == "run":
	default:
		return false
	}
	trimmed := strings.TrimSpace(string(res.Data))
	if !strings.HasPrefix(trimmed, "{") {
		return false
	}
	var obj map[string]any
	if err := json.Unmarshal(res.Data, &obj); err != nil {
		return false
	}
	path, _ := obj["output_path"].(string)
	if path == "" {
		return false
	}
	changed := false
	if tc.Tool == "fs" {
		if preview, ok := obj["preview"].(string); ok {
			if clipped := truncateRunes(preview, clientPointerPreviewRunes); clipped != preview {
				obj["preview"] = clipped + "\n…[preview 已截短，完整内容见 output_path]…"
				changed = true
			}
		}
	} else {
		if output, ok := obj["output"].(string); ok {
			rs := []rune(output)
			if len(rs) > clientPointerPreviewRunes {
				captureTruncated, _ := obj["capture_truncated"].(bool)
				marker := "…[output 尾部预览已截短，仅保留末尾 4000 字符；完整内容见 output_path]…\n"
				if captureTruncated {
					// 命中客户端采集上限时 output_path 也不是完整输出（详见 note），不能宣称完整内容在文件里。
					marker = "…[output 尾部预览已截短，仅保留末尾 4000 字符；capture_truncated=true 说明 output_path 也不是完整输出，详见 note]…\n"
				}
				obj["output"] = marker + string(rs[len(rs)-clientPointerPreviewRunes:])
				changed = true
			}
		}
	}
	if !changed {
		return false
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return false
	}
	res.Data = out
	res.Projected = true
	return true
}
