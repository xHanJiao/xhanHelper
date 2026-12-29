package llmcost

import (
	"context"
	"sync/atomic"

	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/monitor"
)

// ============================================================
// 大类常量（对应五大分类）
// ============================================================

const (
	CategoryMainChat   = "main_chat"  // 主聊天流
	CategoryPostChat   = "post_chat"  // 对话后处理
	CategoryReflection = "reflection" // 反思系统
	CategoryTool       = "tool"       // 工具内置
	CategoryAdmin      = "admin"      // 管理与评估
)

// ============================================================
// 子类常量（与设计文档一一对应；部分为历史场景，仅供读旧 cost 行）
// ============================================================

const (
	// main_chat
	SubReActLoop       = "re_act_loop"
	SubVerify          = "verify"
	SubTitle           = "title"
	SubSubAgentRun     = model.LlmCostSubAgentRun // 子 agent（task 工具）内部循环
	SubAnnotationReply = "annotation_reply"       // 文档批注 AI 回复（MiniReAct）
	SubCompaction      = "compaction"             // 会话上下文压缩摘要（compaction）

	// post_chat
	SubEventAssemble    = "event_assemble"
	SubProfileExtract   = "profile_extract"
	SubProfileColdStart = "profile_cold_start"
	SubProfileRewrite   = "profile_rewrite" // 每周整合重写（压缩整份画像）
	SubSummary          = "summary"
	SubImageDescribe    = "image_describe" // 上传后异步生成图片描述

	// reflection
	SubThemeDiscoverConv  = "theme_discover_conv"
	SubThemeDiscoverStats = "theme_discover_stats"
	SubThemeAnalyze       = "theme_analyze"
	SubStateVerify        = "state_verify"
	SubStateUpdate        = "state_update"

	// tool
	SubReminderGen  = "reminder_gen"
	SubRecordMemory = "record_memory" // 主聊天 record_memory 工具内含的记忆决策循环
	SubRecordPerson = "record_person" // 主聊天 record_person 工具内含的人物决策循环
	SubPersonBuild  = "person_build"  // cmd/person-build 的 A/B/C LLM 调用
	SubShellExplain = "shell_explain" // 客户端 shell 确认条 Flash 摘要/风险提示

	// admin
	SubAgentSummary = "agent_summary"
	SubEvalPreLabel = "eval_prelabel"
)

// AllSubCategories — 全部子场景常量声明列表（注册表完整性单测遍历此表）。
var AllSubCategories = []string{
	SubReActLoop, SubVerify, SubTitle, SubSubAgentRun, SubAnnotationReply, SubCompaction,
	SubEventAssemble, SubProfileExtract, SubProfileColdStart, SubProfileRewrite, SubSummary, SubImageDescribe,
	SubThemeDiscoverConv, SubThemeDiscoverStats, SubThemeAnalyze, SubStateVerify, SubStateUpdate,
	SubReminderGen, SubRecordMemory, SubRecordPerson, SubPersonBuild, SubShellExplain,
	SubAgentSummary, SubEvalPreLabel,
}

// scenarioMeta — 子场景的固定元数据。
type scenarioMeta struct {
	Category   string
	TurnScoped bool // true = 属于某条 user 消息的 turn，记录必须带锚点
}

// scenarioRegistry 是子场景唯一登记表：Category 由此推出，WithScenario 只接受已登记子场景。
var scenarioRegistry = map[string]scenarioMeta{
	SubReActLoop:       {Category: CategoryMainChat, TurnScoped: true},
	SubVerify:          {Category: CategoryMainChat, TurnScoped: true},
	SubTitle:           {Category: CategoryMainChat, TurnScoped: false},
	SubSubAgentRun:     {Category: CategoryMainChat, TurnScoped: true},
	SubAnnotationReply: {Category: CategoryMainChat, TurnScoped: false},
	SubCompaction:      {Category: CategoryMainChat, TurnScoped: false},

	SubEventAssemble:    {Category: CategoryPostChat, TurnScoped: false},
	SubProfileExtract:   {Category: CategoryPostChat, TurnScoped: false},
	SubProfileColdStart: {Category: CategoryPostChat, TurnScoped: false},
	SubProfileRewrite:   {Category: CategoryPostChat, TurnScoped: false},
	SubSummary:          {Category: CategoryPostChat, TurnScoped: false},
	SubImageDescribe:    {Category: CategoryPostChat, TurnScoped: false},

	SubThemeDiscoverConv:  {Category: CategoryReflection, TurnScoped: false},
	SubThemeDiscoverStats: {Category: CategoryReflection, TurnScoped: false},
	SubThemeAnalyze:       {Category: CategoryReflection, TurnScoped: false},
	SubStateVerify:        {Category: CategoryReflection, TurnScoped: false},
	SubStateUpdate:        {Category: CategoryReflection, TurnScoped: false},

	SubReminderGen:  {Category: CategoryTool, TurnScoped: true},
	SubRecordMemory: {Category: CategoryTool, TurnScoped: true},
	SubRecordPerson: {Category: CategoryTool, TurnScoped: true},
	SubPersonBuild:  {Category: CategoryTool, TurnScoped: false},
	SubShellExplain: {Category: CategoryTool, TurnScoped: false},

	SubAgentSummary: {Category: CategoryAdmin, TurnScoped: false},
	SubEvalPreLabel: {Category: CategoryAdmin, TurnScoped: false},
}

// ============================================================
// Scenario — 场景标注，通过 context 传播给 CostTracker 装饰器
// ============================================================

type Scenario struct {
	Category    string // 由注册表推出
	SubCategory string // 已登记的子场景常量
	UserID      string
	ConvID      string
	RefType     string
	RefID       string
	Meta        map[string]interface{}
}

// ScenarioSpec — WithScenario 的调用方入参（Category 由注册表推出）。
type ScenarioSpec struct {
	UserID  string
	ConvID  string
	RefType string
	RefID   string
	Meta    map[string]interface{}
}

// ============================================================
// context 传播
// ============================================================

type ctxKeyType struct{}

var ctxKey = ctxKeyType{}

// WithScenario 按已登记子场景写入 Scenario。未知子场景直接 panic（编程错误，炸在明处）。
func WithScenario(ctx context.Context, sub string, spec ScenarioSpec) context.Context {
	meta, ok := scenarioRegistry[sub]
	if !ok {
		panic("llmcost.WithScenario: unregistered sub-category: " + sub)
	}
	return context.WithValue(ctx, ctxKey, Scenario{
		Category:    meta.Category,
		SubCategory: sub,
		UserID:      spec.UserID,
		ConvID:      spec.ConvID,
		RefType:     spec.RefType,
		RefID:       spec.RefID,
		Meta:        spec.Meta,
	})
}

// ScenarioFromContext 从 context 提取 Scenario。
// 返回 (Scenario, true) 如果有值，否则返回零值 + false。
func ScenarioFromContext(ctx context.Context) (Scenario, bool) {
	if ctx == nil {
		return Scenario{}, false
	}
	s, ok := ctx.Value(ctxKey).(Scenario)
	return s, ok
}

// —— 独立锚点 ctx key（默认继承，与 Scenario 替换无关） ——

type anchorKeyType struct{}

var anchorKey = anchorKeyType{}

// WithTurnAnchor 把本轮 user 消息 ID 写入 context；主循环落完 user 消息后调一次。
func WithTurnAnchor(ctx context.Context, anchorMsgID string) context.Context {
	return context.WithValue(ctx, anchorKey, anchorMsgID)
}

// TurnAnchorFromContext 读取锚点消息 ID；无值或 nil ctx 返回 ""。
func TurnAnchorFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	s, _ := ctx.Value(anchorKey).(string)
	return s
}

// DetachTurnAnchor 显式脱钩：把锚点 key 清空（nil-safe），用于不计入本轮消耗的排除路径。
func DetachTurnAnchor(ctx context.Context) context.Context {
	if ctx == nil {
		return nil
	}
	if TurnAnchorFromContext(ctx) == "" {
		return ctx
	}
	return context.WithValue(ctx, anchorKey, "")
}

// —— 运行时校验计数（记录层探针） ——

var (
	anomalyMissingAnchor    atomic.Int64
	anomalyUnexpectedAnchor atomic.Int64
	anomalyUnregistered     atomic.Int64
)

// validateScenarioAnchor 校验子场景与锚点一致性；异常只记日志 + 计数，不 panic 生产聊天。
func validateScenarioAnchor(s Scenario, anchor string) {
	meta, ok := scenarioRegistry[s.SubCategory]
	if !ok {
		anomalyUnregistered.Add(1)
		logging.S().Infof("[llmcost] unregistered scenario: sub=%q category=%q anchor=%q", s.SubCategory, s.Category, anchor)
		return
	}
	if meta.TurnScoped && anchor == "" {
		anomalyMissingAnchor.Add(1)
		logging.S().Infof("[llmcost] turn-scoped scenario missing anchor: sub=%s", s.SubCategory)
	} else if !meta.TurnScoped && anchor != "" {
		anomalyUnexpectedAnchor.Add(1)
		logging.S().Infof("[llmcost] non-turn scenario has anchor: sub=%s anchor=%s", s.SubCategory, anchor)
	}
}

// ScenarioAnomalyCounts 返回 missing_anchor / unexpected_anchor / unregistered 计数。
func ScenarioAnomalyCounts() (missingAnchor, unexpectedAnchor, unregistered int64) {
	return anomalyMissingAnchor.Load(), anomalyUnexpectedAnchor.Load(), anomalyUnregistered.Load()
}

// ResetScenarioAnomalyCounts 清零异常计数（跨包测试隔离用）。
func ResetScenarioAnomalyCounts() {
	anomalyMissingAnchor.Store(0)
	anomalyUnexpectedAnchor.Store(0)
	anomalyUnregistered.Store(0)
}

func init() {
	monitor.Register("llmcost", func() any {
		m, u, r := ScenarioAnomalyCounts()
		return map[string]int64{
			"missing_anchor":    m,
			"unexpected_anchor": u,
			"unregistered":      r,
		}
	})
}
