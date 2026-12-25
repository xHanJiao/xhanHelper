package tool

import (
	"encoding/json"
	"go.uber.org/zap"
	"xhan-helper/internal/logging"
)

// html.get 的稳定投影常量（历史回放 UI 侧也复用同一份措辞与阈值）。
const (
	// HTMLOmittedHint — 整页正文未带入上下文时的提示。
	HTMLOmittedHint = `整页正文未带入上下文（只是这里不带，重新读就有）。改文字/换图/加删块先 html.get(view="outline") 或 view="tree" 拿 nid/hash 再 html.patch（ops / insert / remove）；只有重排版式才用 view="full"`

	// htmlBlockStubBytes — block 结果（inner+outer）超过这个体积才换 stub。
	htmlBlockStubBytes = 2 << 10

	// HTMLBlockOmittedHint — 大块内容未带入上下文时的提示。
	HTMLBlockOmittedHint = `块内容未带入上下文（只是这里不带，重新读就有）。继续改先 html.get(view="block", nid=…) 或 view="tree" 拿最新 inner/outer/nid`
)

// HTMLGetStubData 把 html.get 的 Data（已解成 map）判定是否该换成 stub。
// 整页 html 字段无条件换（防 patch 用过期副本）；block 仅 inner+outer > 2KB 换；保留识别字段。
// 返回 (stub, changed)。
func HTMLGetStubData(doc map[string]any) (map[string]any, bool) {
	var stub map[string]any
	if page, ok := doc["html"].(string); ok {
		stub = map[string]any{
			"html_omitted": true,
			"page_bytes":   len(page),
			"hint":         HTMLOmittedHint,
		}
	} else {
		inner, _ := doc["inner"].(string)
		outer, _ := doc["outer"].(string)
		if len(inner)+len(outer) > htmlBlockStubBytes {
			stub = map[string]any{
				"block_omitted": true,
				"block_bytes":   len(inner) + len(outer),
				"hint":          HTMLBlockOmittedHint,
			}
			if nid, ok := doc["nid"].(string); ok && nid != "" {
				stub["nid"] = nid
			}
		}
	}
	if stub == nil {
		return nil, false
	}
	for _, k := range []string{"artifact_id", "title", "summary"} {
		if v, ok := doc[k].(string); ok && v != "" {
			stub[k] = v
		}
	}
	return stub, true
}

// HTMLGetProjectionRule — 首批 ProjectionWrapper 规则：html.get 首次发送即换 stub。
func HTMLGetProjectionRule() ProjectionRule {
	return ProjectionRule{
		Project: func(data json.RawMessage, totalChars int) (json.RawMessage, error) {
			var doc map[string]any
			if err := json.Unmarshal(data, &doc); err != nil {
				// Data 不是对象（理论上不会发生）：保留原文，避免把坏数据变成残片。
				logging.L().Error("[tool] html.get projection: decode data failed", zap.Error(err))
				return data, nil
			}
			stub, changed := HTMLGetStubData(doc)
			if !changed {
				return data, nil
			}
			out, err := json.Marshal(stub)
			if err != nil {
				return nil, err
			}
			return out, nil
		},
	}
}
