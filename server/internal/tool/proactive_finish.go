package tool

import (
	"encoding/json"

	"xhan-helper/internal/llm"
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
				"outcome":    map[string]interface{}{"type": "string", "enum": []string{"done", "retry", "need_user", "failed"}, "description": "done=完成并投递；retry=数据未就绪稍后重试；need_user=需要用户补充信息或授权；failed=失败不投递"},
				"summary":    map[string]interface{}{"type": "string", "description": "done/need_user 必填（≤2000 字）：已完成的工作与结论；need_user 时写已有进展"},
				"card_title": map[string]interface{}{"type": "string", "description": "done/need_user 使用的通知卡片标题（≤24 字）：一句话结果标题或行动提示（如「昨晚睡了 7h20m」「需要你确认授权」）；不要照抄任务名或 summary 开头，不带 Markdown/换行"},
				"card_body":  map[string]interface{}{"type": "string", "description": "done/need_user 使用的通知卡片摘要（≤60 字）：用你自己的话写一句结果要点 + 入口（如「深睡 1h50m，已写入睡眠台账」）；不要截取或复述 summary；need_user 写清用户要做什么；不要 URL/Markdown/换行；不要编造 summary 以外的事实"},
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

// ProactiveFinishReflectionDefinition 返回 reflection 专用 proactive_finish 定义（与普通任务 schema 隔离，字节稳定）。
func ProactiveFinishReflectionDefinition() llm.ToolDefinition {
	params := map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"outcome":   map[string]interface{}{"type": "string", "enum": []string{"done", "need_user", "silent", "failed"}, "description": "done=有外部新事实与来源才投递；need_user=对近期未闭环事件做一次 info 追问；silent=没有值得打扰用户的新增价值（默认）；failed=执行失败不投递"},
			"title":     map[string]interface{}{"type": "string", "description": "可选：通知/待查看标题（≤100 字，默认「主动发现」）；卡片显示最多 24 字，建议 ≤24 字"},
			"card_body": map[string]interface{}{"type": "string", "description": "done/need_user 使用的通知卡片摘要（≤60 字）：用你自己的话写一句要点 + 入口（如「新研究显示…，点击查看详情」）；不要截取或复述 summary，不要把 sources URL 写进来；need_user 写清要追问/确认什么；不要 Markdown/换行；不要编造 summary 以外的事实"},
			"summary":   map[string]interface{}{"type": "string", "description": "done/need_user 必填（≤2000 字）；silent 可写简短原因"},
			"sources": map[string]interface{}{
				"type":        "array",
				"description": "done 必填：1..5 条可追溯来源 URL（http/https，≤2000 字符）",
				"items":       map[string]interface{}{"type": "string"},
			},
			"need": map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"kind":     map[string]interface{}{"type": "string", "enum": []string{"info"}, "description": "仅 info（不支持 permission）"},
					"question": map[string]interface{}{"type": "string", "description": "要问用户的问题（≤1000 字，引用事件名/事件内容）"},
				},
				"required": []string{"kind", "question"},
			},
			"follow_up": map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"event_id":          map[string]interface{}{"type": "string", "description": "具体未闭环事件 id（≤64 字符）"},
					"importance":        map[string]interface{}{"type": "string", "enum": []string{"normal", "high"}, "description": "默认 normal；活跃 7 天以上必须 high"},
					"importance_reason": map[string]interface{}{"type": "string", "description": "importance=high 时必填：引用用户事件/记忆里的明确依据（≤200 字）"},
				},
				"required": []string{"event_id"},
			},
			"error": map[string]interface{}{"type": "string", "description": "failed 时必填：失败原因"},
		},
		"required": []string{"outcome"},
	}
	return llm.ToolDefinition{
		Name:        "proactive_finish",
		Description: "主动发现 worker 的收尾工具（内部）：每次评估结束必须且只能单独调用一次，用来上报 done / need_user / silent / failed。",
		Functions: []llm.FuncDef{{
			Name:        "finish",
			Description: "上报本次主动发现的最终结果（必须单独调用一次，不能和其它工具调用混在一轮）。",
			Parameters:  params,
		}},
	}
}

// Execute 仅占位：主动 runner 在 MiniReAct TerminalHandler 拦截并裁决，不会走到这里。
func (t *ProactiveFinishTool) Execute(ec *ExecuteContext, funcName string, args json.RawMessage) *Result {
	return &Result{Success: false, Error: "proactive_finish 只能由主动任务 runner 执行"}
}
