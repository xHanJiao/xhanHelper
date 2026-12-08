package tool

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// resolvePaging 解析列表类函数的 limit/offset：不传用默认值，负数或超上限报错（传 0 表示只取总数、返回空列表）。
func resolvePaging(limit, offset *int) (int, int, string) {
	l, o := defaultDocPageSize, 0
	if limit != nil {
		if *limit < 0 {
			return 0, 0, "limit 不能为负数"
		}
		if *limit > maxDocPageSize {
			return 0, 0, fmt.Sprintf("limit 上限 %d", maxDocPageSize)
		}
		l = *limit
	}
	if offset != nil {
		if *offset < 0 {
			return 0, 0, "offset 不能为负数"
		}
		o = *offset
	}
	return l, o, ""
}

// docListFields 列表/查询类函数可选的返回字段白名单。
var docListFields = map[string]bool{
	"id": true, "title": true, "tags": true, "preview": true,
	"created_at": true, "updated_at": true, "conversation_id": true,
	"audience": true,
}

// docDefaultFields list/query 共用的默认返回字段（不含 preview，避免默认就堆大输出）。
var docDefaultFields = []string{"id", "title", "tags", "created_at", "updated_at", "conversation_id"}

// errFieldsShape fields 类型/形态不合法时的统一提示。
const errFieldsShape = "fields 需为逗号分隔字符串或字符串数组"

// parseFields 解析 fields 字符串：逗号分隔、去空格、白名单校验。
// 未指定（空串）时 explicit=false，由调用方套用默认字段集。
func parseFields(s string, allowed map[string]bool) (sel map[string]bool, explicit bool, err error) {
	for _, f := range strings.Split(s, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if !allowed[f] {
			// 字段名里出现 JSON 标点，多半是把整个数组/对象当字段名传了，给形态提示而非"未知字段"
			if strings.ContainsAny(f, `[]{}"`) {
				return nil, false, fmt.Errorf("%s", errFieldsShape)
			}
			names := make([]string, 0, len(allowed))
			for n := range allowed {
				names = append(names, n)
			}
			sort.Strings(names)
			return nil, false, fmt.Errorf("未知字段 %q，可选：%s", f, strings.Join(names, ","))
		}
		if sel == nil {
			sel = map[string]bool{}
		}
		sel[f] = true
	}
	return sel, len(sel) > 0, nil
}

// parseFieldsRaw 解析 fields 原始 JSON：接受字符串（逗号分隔）或字符串数组，其余类型报错。
// 空/null 表示未指定（explicit=false）。
func parseFieldsRaw(raw json.RawMessage, allowed map[string]bool) (sel map[string]bool, explicit bool, err error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, false, nil
	}
	switch trimmed[0] {
	case '"':
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return nil, false, fmt.Errorf("%s: %w", errFieldsShape, err)
		}
		return parseFieldsString(s, allowed)
	case '[':
		var arr []string
		if err := json.Unmarshal(trimmed, &arr); err != nil {
			return nil, false, fmt.Errorf("%s: %w", errFieldsShape, err)
		}
		return parseFields(strings.Join(arr, ","), allowed)
	default:
		return nil, false, fmt.Errorf("%s", errFieldsShape)
	}
}

// parseFieldsString 解析「字符串形态」的 fields；容忍字符串里嵌了 JSON 数组字面量（模型偶发二次编码），
// 直接归一化，省一次纠错往返。
func parseFieldsString(s string, allowed map[string]bool) (map[string]bool, bool, error) {
	ts := strings.TrimSpace(s)
	if strings.HasPrefix(ts, "[") {
		var arr []string
		if err := json.Unmarshal([]byte(ts), &arr); err != nil {
			return nil, false, fmt.Errorf("%s: %w", errFieldsShape, err)
		}
		return parseFields(strings.Join(arr, ","), allowed)
	}
	return parseFields(s, allowed)
}

// fieldSet 把默认字段名列表转成集合，供 projectFields 使用。
func fieldSet(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

// projectFields 只保留 sel 中选中的字段。
func projectFields(full map[string]interface{}, sel map[string]bool) map[string]interface{} {
	out := make(map[string]interface{}, len(sel))
	for k := range sel {
		if v, ok := full[k]; ok {
			out[k] = v
		}
	}
	return out
}

// docPreviewHint list/query 默认不返回 preview 时随结果下发的提醒。
const docPreviewHint = "未返回 preview（正文摘要）；需要时用 fields=preview 重新调用。"
