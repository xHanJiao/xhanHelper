package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"go.uber.org/zap"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/service"
)

// RecordMemoryRunner — 主循环 record_memory 工具的执行接口，由 agent 层实现。
// tool 包不反向依赖 agent：这里只定义窄接口，接线在 appinit 完成。
type RecordMemoryRunner interface {
	// RecordInline 对一条候选跑决策循环（entry=inline），返回
	// `{action,id,summary,topic,memory_value}` JSON（topic/memory_value 是给聊天卡片的展示字段，
	// 回查失败时省略）。ctx 透传主聊天的场景（审计标注用），不能丢。
	// convID 用于校验 facts 是不是用户原话（回查本会话的 user 消息），不能空。
	RecordInline(ctx context.Context, userID, convID, topic, summary string, facts []string) ([]byte, error)
}

// RecordMemoryInstaller — 延迟接线：工具在 InitTools 建、决策循环在 InitAgents 建，
// 故先建工具、InitAgents 时回填 runner。
type RecordMemoryInstaller interface {
	SetRunner(r RecordMemoryRunner)
}

// RecordMemoryTool — 主循环的写入工具：把「当场记一条」交给决策循环。
// 取代退役的 note.record_note：主 LLM 只表达「我要记这条」，去重/改删由循环判。
type RecordMemoryTool struct {
	runner         RecordMemoryRunner
	memRepo        *service.UserMemoryRepo
	ephemeralCheck EphemeralChecker
}

// EphemeralChecker 判定会话是否为无痕。无痕会话不写记忆——会话销毁只清会话域痕迹
// （消息/摘要/计划/分享），写进 user_memories 的行会永留（见 docs/design/ephemeral-conversation.md）。
type EphemeralChecker func(ctx context.Context, convID string) (bool, error)

func NewRecordMemoryTool(runner RecordMemoryRunner, memRepo *service.UserMemoryRepo, ephemeralCheck EphemeralChecker) *RecordMemoryTool {
	if memRepo == nil {
		// 必需依赖：push_card 需要读记忆；漏接线炸在明处。
		panic("record_memory: memRepo is nil (wiring bug)")
	}
	if ephemeralCheck == nil {
		// 必需依赖：漏接线就意味着无痕会话继续落记忆，炸在明处。
		panic("record_memory: ephemeralCheck is nil (wiring bug)")
	}
	return &RecordMemoryTool{runner: runner, memRepo: memRepo, ephemeralCheck: ephemeralCheck}
}

// SetRunner 回填决策循环（InitAgents 时调用）。
func (t *RecordMemoryTool) SetRunner(r RecordMemoryRunner) { t.runner = r }

func (t *RecordMemoryTool) Name() string { return "record_memory" }
func (t *RecordMemoryTool) Description() string {
	return "记录长期记忆：当用户分享关于自身的长期信息（决定/结论/洞察/经验/观点/偏好/状态）时调用。topic 填一个主题词（一条一个主题）。关于他人的人物信息（关系/别名/称谓/稳定属性）走 record_person 记人物卡。不记：日常闲聊、本轮任务怎么推进（产出形式/推进顺序/本轮口径）、已写进文档的内容、逐日流水/台账（走 document）。可能与已有记忆重复，会自动新增/更新/删除。"
}

func (t *RecordMemoryTool) Catalog() (CatalogEntry, bool) {
	return CatalogEntry{
		ShortDesc: "记录长期记忆（决定/结论/洞察/偏好/状态），一条一个 topic。关于他人的人物信息走 record_person。日常闲聊、本轮任务过程、逐日流水走 document。",
		Funcs:     []string{"record_memory"},
	}, true
}

func (t *RecordMemoryTool) Functions() []FuncSchema {
	return []FuncSchema{{
		Name:        "record_memory",
		Display:     "记录记忆",
		Description: "保存一条值得长期留存的记忆。当用户分享关于自身的长期信息（决定/结论/经验/观点/偏好/状态）时调用。topic 填一个主题词（一条一个主题）。关于他人的人物信息（关系/别名/称谓/稳定属性）走 record_person 记人物卡。日常闲聊、本轮任务怎么推进、已写进文档的内容、逐日流水/台账不记，走 document。可能触达已有记忆的自动更新或删除。",
		Parameters: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"topic":   map[string]interface{}{"type": "string", "description": "主题词，非空、≤5 字、只含中英文数字、一条一个主题（会被系统归类收敛，可放心填）"},
				"summary": map[string]interface{}{"type": "string", "description": "一句话概括核心信息，自足成句（主体写进句子）"},
				"facts": map[string]interface{}{
					"type": "array", "items": map[string]interface{}{"type": "string"},
					"description": "用户原话的逐字摘录（直接照抄用户消息里的连续片段，可整句截断；不得改写、不得拼接两句）。不是原话的片段会被丢弃。可选",
				},
			},
			"required": []string{"topic", "summary"},
		},
	}, {
		Name:        "push_card",
		Display:     "推送卡片",
		Description: pushCardDesc,
		Parameters: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"id": map[string]interface{}{"type": "string", "description": "记忆 ID（先用 unified_search 检索记忆拿到）"},
			},
			"required": []string{"id"},
		},
	}}
}

// ReadOnlyFuncs — 仅 push_card 只读；record_memory 写记忆（plan 模式拦截）。
func (t *RecordMemoryTool) ReadOnlyFuncs() map[string]bool {
	return map[string]bool{"push_card": true}
}

// checkEphemeral — 无痕闸口：无痕会话拒写/拒读记忆，查询失效 fail-closed。
// 返回非 nil 表示已拦截（错误文案按动作区分）。
func (t *RecordMemoryTool) checkEphemeral(ec *ExecuteContext, denyMsg, logTag string) *Result {
	// shortcut: convID 为空（replay/eval 无会话上下文）时不查，按非无痕处理。
	if ec.ConvID == "" {
		return nil
	}
	eph, err := t.ephemeralCheck(ec.Ctx, ec.ConvID)
	if err != nil {
		// 查询报错就拒绝：隐私侧宁可不出，也不能读出一个可能是无痕的会话的记忆。
		// （会话行不存在时 IsEphemeral 返回 (false,nil)，按非无痕放行——不存在的会话也没有 chat 入口。）
		logging.L().Error(fmt.Sprintf("[record_memory] %s ephemeral check failed: conv=%s", logTag, ec.ConvID), zap.Error(err))
		return &Result{Success: false, Error: "无法确认会话类型，已跳过"}
	}
	if eph {
		logging.S().Infof("[record_memory] %s blocked: ephemeral conv=%s", logTag, ec.ConvID)
		return &Result{Success: false, Error: denyMsg}
	}
	return nil
}

func (t *RecordMemoryTool) Execute(ec *ExecuteContext, funcName string, args json.RawMessage) *Result {
	switch funcName {
	case "record_memory":
		return t.recordMemory(ec, args)
	case "push_card":
		return t.pushMemoryCard(ec, args)
	default:
		return &Result{Success: false, Error: fmt.Sprintf("unknown function: %s", funcName)}
	}
}

func (t *RecordMemoryTool) recordMemory(ec *ExecuteContext, args json.RawMessage) *Result {
	if blocked := t.checkEphemeral(ec, "无痕会话不写记忆", "record_memory"); blocked != nil {
		return blocked
	}
	var a struct {
		Topic   string   `json:"topic"`
		Summary string   `json:"summary"`
		Facts   []string `json:"facts"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return &Result{Success: false, Error: "参数解析失败: " + err.Error()}
	}
	if a.Summary == "" {
		return &Result{Success: false, Error: "summary 不能为空"}
	}
	data, err := t.runner.RecordInline(ec.Ctx, ec.UserID, ec.ConvID, a.Topic, a.Summary, a.Facts)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	return &Result{Success: true, Data: data}
}

func (t *RecordMemoryTool) pushMemoryCard(ec *ExecuteContext, args json.RawMessage) *Result {
	var req struct {
		ID string `json:"id"`
	}
	if err := decodeArgs(args, &req); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	req.ID = strings.TrimSpace(req.ID)
	if req.ID == "" {
		return &Result{Success: false, Error: "id 必填"}
	}
	if blocked := t.checkEphemeral(ec, "无痕会话不展示记忆", "push_card"); blocked != nil {
		return blocked
	}
	m, err := t.memRepo.FindByID(ec.Ctx, ec.UserID, req.ID)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[record_memory] push_card user=%s id=%s", ec.UserID, req.ID), zap.Error(err))
		return &Result{Success: false, Error: "读取记忆失败"}
	}
	if m == nil {
		return &Result{Success: false, Error: "记忆不存在或已删除"}
	}
	return resultJSON(map[string]any{
		"id":           m.ID,
		"topic":        m.Topic,
		"memory_value": m.MemoryValue,
	})
}
