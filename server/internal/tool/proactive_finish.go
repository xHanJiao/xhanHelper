package tool

import (
	"encoding/json"
)

// ProactiveFinishTool — 主动任务 worker 的结构化收尾工具（隐藏注册；只由主动 worker 工具集显式注入）。
// 真正的裁决/落库由 agent 的主动 runner 经 MiniReAct TerminalHandler 处理；这里只负责 schema 与注册校验。
type ProactiveFinishTool struct{}

func NewProactiveFinishTool() *ProactiveFinishTool { return &ProactiveFinishTool{} }

func (t *ProactiveFinishTool) Name() string { return "proactive_finish" }

func (t *ProactiveFinishTool) Description() string {
	return "主动任务 worker 的收尾工具（内部）：每次任务结束必须且只能单独调用一次，用来上报 done / retry / need_user / failed。"
}

// Catalog 返回 visible=false（不进主循环/worker 组目录），但 ShortDesc 非空供 ValidateCatalog 校验。
func (t *ProactiveFinishTool) Catalog() (CatalogEntry, bool) {
	return CatalogEntry{
		ShortDesc: "主动任务收尾（内部）",
		Funcs:     []string{"finish"},
	}, false
}

func (t *ProactiveFinishTool) ReadOnlyFuncs() map[string]bool { return nil }

func (t *ProactiveFinishTool) Functions() []FuncSchema {
	return []FuncSchema{{
		Name:        "finish",
		Display:     "收尾",
		Description: "向系统上报本次主动任务的最终结果（必须单独调用，不能和其它工具调用混在一轮）。",
		Parameters: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"outcome": map[string]interface{}{"type": "string", "enum": []string{"done", "retry", "need_user", "failed"}, "description": "done=完成并投递；retry=数据未就绪稍后重试；need_user=需要用户补充信息或授权；failed=失败不投递"},
				"summary": map[string]interface{}{"type": "string", "description": "done/need_user 必填（≤2000 字）：已完成的工作与结论；need_user 时写已有进展"},
				"artifacts": map[string]interface{}{
					"type":        "array",
					"description": "可选：本次真实写出的产出引用（document/html 的 id）；系统以本次真实写入为准",
					"items": map[string]interface{}{
						"type": "object",
						"properties": map[string]interface{}{
							"type": map[string]interface{}{"type": "string", "enum": []string{"document", "html"}},
							"id":   map[string]interface{}{"type": "string"},
						},
						"required": []string{"type", "id"},
					},
				},
				"retry": map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"reason":        map[string]interface{}{"type": "string", "description": "为什么需要重试（如数据尚未上传）"},
						"delay_minutes": map[string]interface{}{"type": "integer", "description": "多久后重试，1..1440 分钟"},
					},
					"required": []string{"reason", "delay_minutes"},
				},
				"need": map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"kind":     map[string]interface{}{"type": "string", "enum": []string{"info", "permission"}, "description": "info=缺用户信息；permission=缺权限"},
						"question": map[string]interface{}{"type": "string", "description": "要问用户的问题（写清缺什么）"},
					},
					"required": []string{"kind", "question"},
				},
				"error": map[string]interface{}{"type": "string", "description": "failed 时必填：失败原因"},
			},
			"required": []string{"outcome"},
		},
	}}
}

// Execute 仅占位：主动 runner 在 MiniReAct TerminalHandler 拦截并裁决，不会走到这里。
func (t *ProactiveFinishTool) Execute(ec *ExecuteContext, funcName string, args json.RawMessage) *Result {
	return &Result{Success: false, Error: "proactive_finish 只能由主动任务 runner 执行"}
}
