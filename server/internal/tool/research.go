package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"
)

// ReflectionResearchRequest / Result — 顶层 reflection worker 派发单层只读研究子 agent 的契约。
type ReflectionResearchRequest struct {
	UserID       string
	ParentConvID string
	Objective    string
	MustReturn   []string
}

type ReflectionResearchResult struct {
	Success bool
	Text    string
	Error   string
	ConvID  string
	State   string
}

// ReflectionResearchRunner 由 Orchestrator 实现。
type ReflectionResearchRunner interface {
	RunReflectionResearch(ctx context.Context, req ReflectionResearchRequest) ReflectionResearchResult
}

// ReflectionRunState — run-scoped research 预算（并发+成功上限，失败释放名额）。
type ReflectionRunState struct {
	mu       sync.Mutex
	max      int
	reserved int
}

func NewReflectionRunState(max int) *ReflectionRunState {
	if max < 0 {
		max = 0
	}
	return &ReflectionRunState{max: max}
}

func (s *ReflectionRunState) reserve() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.max <= 0 || s.reserved >= s.max {
		return false
	}
	s.reserved++
	return true
}

func (s *ReflectionRunState) releaseFailed() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.reserved > 0 {
		s.reserved--
	}
	s.mu.Unlock()
}

func (s *ReflectionRunState) count() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reserved
}

type reflectionRunStateCtxKey struct{}

// WithReflectionRunState 把 run-scoped 预算注入 context（reflection runner 调用）。
func WithReflectionRunState(ctx context.Context, st *ReflectionRunState) context.Context {
	return context.WithValue(ctx, reflectionRunStateCtxKey{}, st)
}

func reflectionRunStateFromContext(ctx context.Context) *ReflectionRunState {
	if ctx == nil {
		return nil
	}
	st, _ := ctx.Value(reflectionRunStateCtxKey{}).(*ReflectionRunState)
	return st
}

// ResearchTool — reflection 顶层专用隐藏派发工具；子 agent 固定只读、单层、无客户端工具。
type ResearchTool struct {
	runner ReflectionResearchRunner
}

func NewResearchTool(runner ReflectionResearchRunner) *ResearchTool {
	if runner == nil {
		panic("[research] runner is required (wiring bug)")
	}
	return &ResearchTool{runner: runner}
}

func (t *ResearchTool) Name() string { return "research" }

func (t *ResearchTool) Description() string {
	return "派发一次单层只读研究子任务（纯服务端 web/检索，不能写/不能递归/不能碰客户端），返回带来源的事实摘要；仅主动发现可用。"
}

func (t *ResearchTool) Catalog() (CatalogEntry, bool) {
	return CatalogEntry{
		ShortDesc: "主动发现研究方法子任务（内部）",
		Funcs:     []string{"run"},
	}, false
}

func (t *ResearchTool) ReadOnlyFuncs() map[string]bool { return nil }

func (t *ResearchTool) Functions() []FuncSchema {
	return []FuncSchema{{
		Name:        "run",
		Description: "run(objective, must_return?)：objective 必填 ≤500 字；must_return 可选 ≤5 条 ×200 字。",
		Parameters: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"objective":   map[string]interface{}{"type": "string", "description": "研究目标（≤500 字），写清要查什么/为什么"},
				"must_return": map[string]interface{}{"type": "array", "description": "可选：必须返回的要点（≤5 条，每条 ≤200 字）", "items": map[string]interface{}{"type": "string"}},
			},
			"required": []string{"objective"},
		},
	}}
}

func (t *ResearchTool) Execute(ec *ExecuteContext, funcName string, args json.RawMessage) *Result {
	if funcName != "run" {
		return &Result{Success: false, Error: fmt.Sprintf("未知函数 %q", funcName)}
	}
	var a struct {
		Objective  string   `json:"objective"`
		MustReturn []string `json:"must_return"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	objective := strings.TrimSpace(a.Objective)
	if objective == "" {
		return &Result{Success: false, Error: "objective 必填且不能为空"}
	}
	if utf8.RuneCountInString(objective) > 500 {
		return &Result{Success: false, Error: "objective 不能超过 500 字"}
	}
	if len(a.MustReturn) > 5 {
		return &Result{Success: false, Error: "must_return 最多 5 条"}
	}
	mustReturn := make([]string, 0, len(a.MustReturn))
	for _, m := range a.MustReturn {
		s := strings.TrimSpace(m)
		if s == "" {
			continue
		}
		if utf8.RuneCountInString(s) > 200 {
			return &Result{Success: false, Error: "must_return 每条不能超过 200 字"}
		}
		mustReturn = append(mustReturn, s)
	}
	if len(mustReturn) > 5 {
		return &Result{Success: false, Error: "must_return 最多 5 条"}
	}
	st := reflectionRunStateFromContext(ec.Ctx)
	if !st.reserve() {
		return &Result{Success: false, Error: "已达本次主动发现研究子任务上限"}
	}
	res := t.runner.RunReflectionResearch(ec.Ctx, ReflectionResearchRequest{
		UserID:       ec.UserID,
		ParentConvID: ec.ConvID,
		Objective:    objective,
		MustReturn:   mustReturn,
	})
	if !res.Success {
		st.releaseFailed()
	}
	if !res.Success && strings.TrimSpace(res.Text) == "" {
		msg := strings.TrimSpace(res.Error)
		if msg == "" {
			msg = "研究子任务失败"
		}
		return &Result{Success: false, Error: msg}
	}
	text := res.Text
	if !strings.Contains(text, "<research_result") {
		text = "<research_result>" + text + "</research_result>"
	}
	data, err := json.Marshal(map[string]interface{}{
		"result":    text,
		"state":     res.State,
		"conv_id":   res.ConvID,
		"untrusted": true,
	})
	if err != nil {
		return &Result{Success: false, Error: "研究结果序列化失败"}
	}
	return &Result{Success: true, Data: data}
}
