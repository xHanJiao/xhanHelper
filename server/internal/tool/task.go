package tool

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

// TaskTool — 启动通用 worker 独立完成任务的工具（opencode task 机制）。
// 仅由 Orchestrator 实现 SubAgentRunner 后二次注册（见 appinit/agents.go），本文件不注册。
type TaskTool struct {
	runner SubAgentRunner // nil = 未启用（Phase 18-2 接线前不应触发）
	// worker 预算（描述动态注入，主 LLM 据此判断任务该不该拆）：
	maxIterations int // 含强制收敛轮的最大轮次，0 = 用默认 20
	timeoutSecs   int // 执行超时秒数，0 = 默认 600
}

func NewTaskTool(runner SubAgentRunner, maxIterations, timeoutSecs int) *TaskTool {
	return &TaskTool{runner: runner, maxIterations: maxIterations, timeoutSecs: timeoutSecs}
}

func (t *TaskTool) Name() string { return "task" }

// ReadOnlyFuncs — task 触发子 agent 执行（可能间接产生写操作），非只读：返回 nil 使其在 plan 模式被拦截。
func (t *TaskTool) ReadOnlyFuncs() map[string]bool { return nil }

func (t *TaskTool) Description() string {
	maxIter := t.maxIterations
	if maxIter <= 0 {
		maxIter = 20
	}
	timeout := t.timeoutSecs
	if timeout <= 0 {
		timeout = 600
	}
	return fmt.Sprintf(`启动一个通用 worker 独立完成单一目标的小粒度任务，执行完毕后返回 ≤4000 字符的结构化结论。

核心原则：一个 task 只做一件小粒度的事，只选必要的工具组；大任务拆成多个 task 并行，不要塞进一个 task。

拆分范式（多来源/多实体调研默认拆，不要一个 worker 从头包办）：
1. 列清单：先派 task 列项目/来源清单（产出项目名、链接、id、关键标识）；
2. 分批细查：每个 task 只查 3–5 项或一个子问题，可并行，产出数字与来源；
3. 汇总/写文档或 HTML：新开 task，known_context 只带前两步的 id / URL / 关键数字，不贴原文。

工具组（tools 参数，1–4 个）：
- content：文档 / HTML / 网页 / 找图（改文档、改页面、联网调研）
- retrieval：用户画像 / 记忆 / 笔记 / 摘要 / 事件 / 历史（多轮深挖）
- files：本地文件全量读写 + shell（大范围探索、长输出、改文件）
- browser：Mac 浏览器 + 用户介入（JS 页面、验证码/登录墙）
files / browser 需要 macOS 客户端在线；其余纯服务端。

worker 预算：最多执行 %d 轮工具调用（第 %d 轮为强制收敛轮），总时长约 %d 秒。预计接近或超过预算的任务必须拆成多个 task。

何时用：
- 改文档 / HTML / 网页调研 → content
- 查用户自身信息（画像/记忆/历史/事件）做多轮深挖 → retrieval
- 本地文件大范围探索 / 长命令 / 就地修改 → files
- 需要浏览器交互或用户处理验证码 → browser
- 多个独立子任务可并行；任务量大、需要独立上下文避免污染当前对话

何时不用：
- 单次简单查询/计算/记账/提醒 → 直接用主循环工具；查笔记/记忆/历史 → task（tools=["retrieval"]）
- 单文件少量读取、一两条短命令 → 直接用 fs / shell（主循环可用，8k 上限）
- 目标不明确、方向需用户中途决策 → 先与用户澄清
- 任务太大 → 拆成多个 task

brief 写法：
- objective 一句话说清要完成什么；constraints 写只改哪里/不要动什么；known_context 只放 id/URL/关键数字，不要塞大段原文；must_return 写期望返回项。
- 参数超限会直接报错，必须重写，不会静默截断。
- 续跑：只有同一交付物（同一文档/HTML/文件）续改，或上次 task 超时/未完成需要接着跑时才带 task_id（工具组只增不减）；新阶段、新主题、新交付物一律不传 task_id 新建，否则旧上下文会整段重放、成本暴涨。
- 预声明工具组：能预见的工具组在 task 的 tools 参数一次声明（如睡眠任务直接 ["content","files","retrieval"]），减少运行中 expose_tools 追加定义造成的前缀变化。

用法：
- worker 的中间过程不展示给用户（用户仅看到工具调用过程），你必须用自然语言总结转发给用户。`, maxIter-1, maxIter, timeout)
}

func (t *TaskTool) Catalog() (CatalogEntry, bool) {
	return CatalogEntry{
		ShortDesc: "子任务。派通用 worker 独立干活，按工具组隔离重内容：content / retrieval / files / browser。",
		Funcs:     []string{"run"},
	}, true
}

func (t *TaskTool) Functions() []FuncSchema {
	return []FuncSchema{{
		Name:        "run",
		Display:     "启动子任务",
		Description: "启动 worker 执行任务。worker 在独立上下文运行，完成后返回 <worker_result>；可并发执行多个 task。",
		Parameters: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"description": map[string]interface{}{
					"type":        "string",
					"description": "任务简短描述（3-5 词，≤60 字符，用作子任务标题）",
				},
				"objective": map[string]interface{}{
					"type":        "string",
					"description": "一句话说清这次要完成什么（≤500 字符）",
				},
				"constraints": map[string]interface{}{
					"type":        "array",
					"description": "约束：只改哪里、不要动什么、只读还是允许写（≤10 条，每条 ≤200 字符）",
					"items":       map[string]string{"type": "string"},
				},
				"known_context": map[string]interface{}{
					"type":        "array",
					"description": "已知上下文：doc_id / artifact_id / URL / 事实（≤10 条，每条 ≤500 字符；不要放大段原文）",
					"items":       map[string]string{"type": "string"},
				},
				"must_return": map[string]interface{}{
					"type":        "array",
					"description": "期望返回的重点（≤10 条，每条 ≤200 字符）；不填用默认契约",
					"items":       map[string]string{"type": "string"},
				},
				"tools": map[string]interface{}{
					"type":        "array",
					"description": "worker 工具组，1–4 个；能预见的组一次声明完整（如 [\"content\",\"files\",\"retrieval\"]），减少运行中 expose_tools",
					"items": map[string]interface{}{
						"type": "string",
						"enum": []string{"content", "retrieval", "files", "browser"},
					},
				},
				"task_id": map[string]interface{}{
					"type":        "string",
					"description": "可选。仅当本次是对同一交付物（同一文档/HTML/文件）的续改，或上次 task 超时/未完成需要接着跑时传（复用同一 worker 上下文）；新阶段、新主题、新交付物一律不传（新建 task），避免旧上下文整段重放。",
				},
			},
			"required": []interface{}{"description", "objective", "tools"},
		},
	}}
}

const (
	taskDescriptionMax = 60
	taskObjectiveMax   = 500
	taskListMaxItems   = 10
	taskConstraintMax  = 200
	taskContextMax     = 500
	taskMustReturnMax  = 200
	taskToolsMax       = 4
)

var taskWorkerGroups = map[string]bool{
	"content":   true,
	"retrieval": true,
	"files":     true,
	"browser":   true,
}

type taskRunParams struct {
	Description  string   `json:"description"`
	Objective    string   `json:"objective"`
	Constraints  []string `json:"constraints"`
	KnownContext []string `json:"known_context"`
	MustReturn   []string `json:"must_return"`
	Tools        []string `json:"tools"`
	TaskID       string   `json:"task_id"`
	// 兼容旧调用：新 schema 不再下发这两个字段，但历史/旧客户端可能带。
	SubAgentType string `json:"subagent_type,omitempty"`
	Prompt       string `json:"prompt,omitempty"`
}

func (p *taskRunParams) validate() error {
	p.Description = strings.TrimSpace(p.Description)
	if p.Description == "" {
		return fmt.Errorf("description 必填（3-5 词，≤%d 字符）", taskDescriptionMax)
	}
	if utf8.RuneCountInString(p.Description) > taskDescriptionMax {
		return fmt.Errorf("description 超长：%d > %d 字符，请缩短", utf8.RuneCountInString(p.Description), taskDescriptionMax)
	}

	p.Objective = strings.TrimSpace(p.Objective)
	if p.Objective == "" {
		p.Objective = strings.TrimSpace(p.Prompt)
	}
	if p.Objective == "" {
		return fmt.Errorf("objective 必填（≤%d 字符）", taskObjectiveMax)
	}
	if n := utf8.RuneCountInString(p.Objective); n > taskObjectiveMax {
		return fmt.Errorf("objective 超长：%d > %d 字符，请压缩到一句话", n, taskObjectiveMax)
	}

	var err error
	if p.Constraints, err = normalizeTaskList("constraints", p.Constraints, taskListMaxItems, taskConstraintMax); err != nil {
		return err
	}
	if p.KnownContext, err = normalizeTaskList("known_context", p.KnownContext, taskListMaxItems, taskContextMax); err != nil {
		return err
	}
	if p.MustReturn, err = normalizeTaskList("must_return", p.MustReturn, taskListMaxItems, taskMustReturnMax); err != nil {
		return err
	}

	p.Tools = dedupeStrings(p.Tools)
	if len(p.Tools) == 0 && p.SubAgentType == "" {
		return fmt.Errorf("tools 必填（1–4 个组：content / retrieval / files / browser）")
	}
	if len(p.Tools) > taskToolsMax {
		return fmt.Errorf("tools 最多 %d 个组，当前 %d 个", taskToolsMax, len(p.Tools))
	}
	for _, g := range p.Tools {
		if !taskWorkerGroups[g] {
			return fmt.Errorf("未知工具组 %q（可选：content / retrieval / files / browser）", g)
		}
	}
	p.TaskID = strings.TrimSpace(p.TaskID)
	return nil
}

func normalizeTaskList(field string, items []string, maxN, maxLen int) ([]string, error) {
	if len(items) > maxN {
		return nil, fmt.Errorf("%s 最多 %d 条，当前 %d 条", field, maxN, len(items))
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if n := utf8.RuneCountInString(item); n > maxLen {
			return nil, fmt.Errorf("%s 单条超长：%d > %d 字符，请缩短", field, n, maxLen)
		}
		out = append(out, item)
	}
	return out, nil
}

func dedupeStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func (t *TaskTool) Execute(ec *ExecuteContext, funcName string, args json.RawMessage) *Result {
	if funcName != "run" {
		return &Result{Success: false, Error: fmt.Sprintf("未知函数: %s", funcName)}
	}
	if t.runner == nil {
		return &Result{Success: false, Error: "task 工具尚未启用（runner 未注入）"}
	}
	var params taskRunParams
	if err := json.Unmarshal(args, &params); err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("参数解析失败: %v", err)}
	}
	if err := params.validate(); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}

	opts := &SubAgentRunOptions{
		SubAgentType: params.SubAgentType,
		Description:  params.Description,
		Objective:    params.Objective,
		Constraints:  params.Constraints,
		KnownContext: params.KnownContext,
		MustReturn:   params.MustReturn,
		Tools:        params.Tools,
		Prompt:       params.Prompt,
		TaskID:       params.TaskID,
		ParentConvID: ec.ConvID,
		TurnID:       ec.TurnID,
		ClientTools:  ec.ClientTools,
		MainEvents:   ec.Events,
	}
	result := t.runner.RunSubAgent(ec.Ctx, opts)

	// 失败且无任何产出 → 硬错误（主 LLM 需知道子任务不可用）
	if !result.Success && strings.TrimSpace(result.Text) == "" {
		return &Result{Success: false, Error: result.Error}
	}

	// Text 已是 <worker_result ...> envelope（失败/超时也带部分成果），原样回传。
	data, err := json.Marshal(map[string]interface{}{"result": result.Text, "untrusted": result.Untrusted})
	if err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("结果序列化失败: %v", err)}
	}
	return &Result{Success: true, Data: data, Writes: result.Writes}
}
