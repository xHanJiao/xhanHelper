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

const recordPersonVerifyMsgLimit = 10

// PersonCandidate — record_person 交给人物决策循环的一条候选。
type PersonCandidate struct {
	Name     string
	Aliases  []string
	Relation string
	Circle   string
	Facts    []string
	Note     string
}

// RecordPersonRunner — 人物决策循环的执行接口，由 agent 层实现（窄接口，tool 不反向依赖 agent）。
type RecordPersonRunner interface {
	// RecordInline 对一条候选跑人物决策循环，返回 `{action, person_id, name, relation?, circle?, is_core?}` JSON（不含 summary）。
	RecordInline(ctx context.Context, userID, convID, userMsgID string, cand PersonCandidate) ([]byte, error)
}

// RecordPersonTool — 主循环写入口 record_person（自动判定 create/update/merge/forget，不等用户确认）。
type RecordPersonTool struct {
	runner         RecordPersonRunner
	msgRepo        *service.MessageRepo
	ephemeralCheck EphemeralChecker
}

func NewRecordPersonTool(runner RecordPersonRunner, msgRepo *service.MessageRepo, ephemeralCheck EphemeralChecker) *RecordPersonTool {
	if msgRepo == nil {
		panic("record_person: msgRepo is nil (wiring bug)")
	}
	if ephemeralCheck == nil {
		panic("record_person: ephemeralCheck is nil (wiring bug)")
	}
	return &RecordPersonTool{runner: runner, msgRepo: msgRepo, ephemeralCheck: ephemeralCheck}
}

// SetRunner 回填决策循环（InitAgents 时调用）。
func (t *RecordPersonTool) SetRunner(r RecordPersonRunner) { t.runner = r }

func (t *RecordPersonTool) Name() string { return "record_person" }

func (t *RecordPersonTool) Description() string {
	return "记录/纠正人物卡信息（关于他人的稳定信息：关系/别名/称谓/稳定属性/原话事实）。用户提到第三人的稳定人物信息、纠正关系（如「不是弟弟是表弟」）、改名（「以后叫大名常勇」）、要求别这么叫（「别再叫 X」）、删掉记错的事实、或明确要求忘掉某人时调用。一次调用自动写入（新建/更新/合并/忘掉由系统判定），写后不要向用户反问确认。用户自己的长期信息走 record_memory；用户说「这个别记/别写进记忆/忘掉某人」时不要调用本工具（仅当已有卡需要忘掉时以 note=\"用户要求忘掉\" 调用）。别名只收真实昵称/正式叫法，明显语音识别错字或同音变体不要作为别名传入。"
}

func (t *RecordPersonTool) Catalog() (CatalogEntry, bool) {
	return CatalogEntry{
		ShortDesc: "记录/纠正人物卡（关系/别名/称谓/原话事实/忘掉某人），自动写不确认。",
		Funcs:     []string{"record_person"},
	}, true
}

func (t *RecordPersonTool) Functions() []FuncSchema {
	return []FuncSchema{{
		Name:        "record_person",
		Display:     "记录人物",
		Description: "新建/更新人物卡：name 必填（主名 2–64 字）；aliases 必须是近期用户消息原话里说过的叫法（2–32 字，非泛称/停用词/英文至少 2 字母）；relation 是一句话关系（用户原话优先，≤128 字）；circle 可选 家人/伴侣/朋友/同事/邻居/其他；facts 只抄用户消息原话的连续片段（改写/拼接会被丢弃），一条一个事实；note 写一句话上下文（含用户纠正/改名/否认同一人/要求忘掉等说明，系统按它决定纠正或忘掉）。不需要 merge_into_id/create_new 等确认参数，写后也不要求向用户反问确认。",
		Parameters: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"name": map[string]interface{}{"type": "string", "description": "主名（用户最常用叫法，2–64 字）"},
				"aliases": map[string]interface{}{
					"type":        "array",
					"items":       map[string]interface{}{"type": "string"},
					"description": "其他叫法（全名/小名/称谓/英文名），必须在近期用户消息原话里出现过；不合法/非原话的会被丢弃；明显语音识别错字/同音变体不要作为别名",
				},
				"relation": map[string]interface{}{"type": "string", "description": "与用户的关系（一句话，用户原话优先，≤128 字）"},
				"circle": map[string]interface{}{
					"type": "string", "enum": []string{"家人", "伴侣", "朋友", "同事", "邻居", "其他"},
					"description": "分组（可选）",
				},
				"facts": map[string]interface{}{
					"type":        "array",
					"items":       map[string]interface{}{"type": "string"},
					"description": "用户原话的逐字摘录（直接照抄当前/近期用户消息里的连续片段；不得改写、不得拼接两句）",
				},
				"note": map[string]interface{}{"type": "string", "description": "一句话上下文/纠正说明（如：用户说这是表弟不是弟弟；以后改叫大名；用户要求忘掉这个人；用户说那是两个人）"},
			},
			"required": []string{"name"},
		},
	}}
}

func (t *RecordPersonTool) ReadOnlyFuncs() map[string]bool { return map[string]bool{} }

func (t *RecordPersonTool) Execute(ec *ExecuteContext, funcName string, args json.RawMessage) *Result {
	if funcName != "record_person" {
		return &Result{Success: false, Error: fmt.Sprintf("unknown function: %s", funcName)}
	}
	return t.recordPerson(ec, args)
}

func (t *RecordPersonTool) checkEphemeral(ec *ExecuteContext) *Result {
	// shortcut: convID 为空（replay/eval 无会话上下文）时不查，按非无痕处理。
	if ec.ConvID == "" {
		return nil
	}
	eph, err := t.ephemeralCheck(ec.Ctx, ec.ConvID)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[record_person] ephemeral check failed: conv=%s", ec.ConvID), zap.Error(err))
		return &Result{Success: false, Error: "无法确认会话类型，已跳过"}
	}
	if eph {
		logging.S().Infof("[record_person] blocked: ephemeral conv=%s", ec.ConvID)
		return &Result{Success: false, Error: "无痕会话不写人物信息"}
	}
	return nil
}

func (t *RecordPersonTool) recordPerson(ec *ExecuteContext, args json.RawMessage) *Result {
	if blocked := t.checkEphemeral(ec); blocked != nil {
		return blocked
	}
	var raw struct {
		Name     string   `json:"name"`
		Aliases  []string `json:"aliases"`
		Relation string   `json:"relation"`
		Circle   string   `json:"circle"`
		Facts    []string `json:"facts"`
		Note     string   `json:"note"`
	}
	if err := json.Unmarshal(args, &raw); err != nil {
		return &Result{Success: false, Error: "参数解析失败: " + err.Error()}
	}
	raw.Name = strings.TrimSpace(raw.Name)
	if err := service.ValidatePersonName(raw.Name); err != nil {
		return &Result{Success: false, Error: err.Error() + "；请给出用户实际称呼的主名（2–64 字）后重试"}
	}
	raw.Relation = strings.TrimSpace(raw.Relation)
	if err := service.ValidatePersonRelation(raw.Relation); err != nil {
		return &Result{Success: false, Error: err.Error() + "；请把关系压缩到 128 字内"}
	}
	raw.Circle = strings.TrimSpace(raw.Circle)
	if err := service.ValidatePersonCircle(raw.Circle); err != nil {
		return &Result{Success: false, Error: err.Error() + "；请改用 家人/伴侣/朋友/同事/邻居/其他 或留空"}
	}
	aliases, droppedAliases := t.filterAliases(ec, raw.Aliases)
	if droppedAliases > 0 {
		logging.L().Warn("[record_person] aliases dropped (invalid or not verbatim in recent user messages)", zap.Int("dropped", droppedAliases))
	}
	facts := make([]string, 0, len(raw.Facts))
	for _, f := range raw.Facts {
		f = strings.TrimSpace(f)
		if f != "" {
			facts = append(facts, f)
		}
	}
	if t.runner == nil {
		return &Result{Success: false, Error: "人物写入未初始化（接线错误）"}
	}
	data, err := t.runner.RecordInline(ec.Ctx, ec.UserID, ec.ConvID, ec.UserMsgID, PersonCandidate{
		Name:     raw.Name,
		Aliases:  aliases,
		Relation: raw.Relation,
		Circle:   raw.Circle,
		Facts:    facts,
		Note:     strings.TrimSpace(raw.Note),
	})
	if err != nil {
		logging.L().Error("[record_person] record inline failed", zap.Error(err))
		return &Result{Success: false, Error: "记录人物失败，请稍后重试"}
	}
	return &Result{Success: true, Data: data}
}

// filterAliases 只保留合法且近期用户消息原话里逐字出现的别名（不阻断主流程，丢弃并 Warn）。
func (t *RecordPersonTool) filterAliases(ec *ExecuteContext, aliases []string) ([]string, int) {
	if len(aliases) == 0 {
		return nil, 0
	}
	var contents []string
	if ec.ConvID != "" {
		c, err := t.msgRepo.ListRecentUserMessageContents(ec.Ctx, ec.ConvID, recordPersonVerifyMsgLimit)
		if err != nil {
			logging.L().Warn("[record_person] read recent user messages failed, drop aliases", zap.Error(err))
		} else {
			contents = c
		}
	}
	dropped := 0
	seen := make(map[string]bool)
	out := make([]string, 0, len(aliases))
	for _, a := range aliases {
		a = strings.TrimSpace(a)
		if a == "" {
			continue
		}
		if err := service.ValidatePersonAlias(a); err != nil {
			dropped++
			continue
		}
		appeared := false
		for _, c := range contents {
			if strings.Contains(c, a) {
				appeared = true
				break
			}
		}
		if !appeared {
			dropped++
			continue
		}
		nrm := service.NormalizePersonText(a)
		if seen[nrm] {
			continue
		}
		seen[nrm] = true
		out = append(out, a)
	}
	return out, dropped
}
