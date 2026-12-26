package tool

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/proactive"
	"xhan-helper/internal/service"
)

// ProactiveDefaults — 主动任务工具使用的配置默认值（由 appinit 从 config.Proactive 注入）。
type ProactiveDefaults struct {
	DefaultTimezone            string
	MaxOccurrencesPerDay       int
	DefaultMaxAttempts         int
	DefaultDeadlineHours       int
	ConfirmationTimeoutSeconds int
	DeliveryTTLDays            int
	CatchUpWindowHours         int
}

// ProactiveTool — 主循环的主动任务管理工具（11 个函数）。
// 写操作（create_task/update_task/delete_task）必须经服务端调用前确认条；其余直接执行。
// 主动任务 worker 内硬禁调用本工具。
type ProactiveTool struct {
	repo     *service.ProactiveRepo
	registry *Registry
	defaults ProactiveDefaults
	now      func() time.Time
}

// ProactiveToolOption — 可注入项（测试用）。
type ProactiveToolOption func(*ProactiveTool)

// WithProactiveNow 注入时钟（测试用；默认 time.Now）。
func WithProactiveNow(fn func() time.Time) ProactiveToolOption {
	return func(t *ProactiveTool) {
		if fn != nil {
			t.now = fn
		}
	}
}

// NewProactiveTool 创建管理工具（repo/registry 必需，nil 直接 panic 暴露接线 bug）。
func NewProactiveTool(repo *service.ProactiveRepo, registry *Registry, defaults ProactiveDefaults, opts ...ProactiveToolOption) *ProactiveTool {
	if repo == nil || registry == nil {
		panic("[proactive] repo/registry is required (wiring bug)")
	}
	if defaults.DefaultTimezone == "" {
		defaults.DefaultTimezone = "Asia/Shanghai"
	}
	if defaults.MaxOccurrencesPerDay <= 0 {
		defaults.MaxOccurrencesPerDay = 96
	}
	if defaults.DefaultMaxAttempts <= 0 {
		defaults.DefaultMaxAttempts = 6
	}
	if defaults.DefaultDeadlineHours <= 0 {
		defaults.DefaultDeadlineHours = 6
	}
	if defaults.ConfirmationTimeoutSeconds <= 0 {
		defaults.ConfirmationTimeoutSeconds = 120
	}
	if defaults.DeliveryTTLDays <= 0 {
		defaults.DeliveryTTLDays = 7
	}
	t := &ProactiveTool{repo: repo, registry: registry, defaults: defaults, now: time.Now}
	for _, o := range opts {
		o(t)
	}
	return t
}

func (t *ProactiveTool) Name() string { return "proactive" }

func (t *ProactiveTool) Description() string {
	return "主动任务（proactive）管理：创建/更新/删除（需用户在确认条批准）、列表/详情/运行历史、暂停/恢复/立即运行、查看可授权能力。用户说「每天/每周定时帮我做某事」「到点自动采集并通知我」「现在先跑一次」「任务怎么样/暂停/删掉」时使用。先调 capabilities 获取可授权函数与 MCP 目录，不要脑补权限名；create/update/delete 会弹出确认条并等待用户点击，不可自行确认。"
}

func (t *ProactiveTool) Catalog() (CatalogEntry, bool) {
	return CatalogEntry{
		ShortDesc: "主动任务：定时/一次性任务，用户确认后后台执行并投递结果（管理工具，仅主循环）",
		Funcs:     []string{"capabilities", "list_tasks", "get_task", "create_task", "update_task"},
		Others:    "删除/暂停/恢复/立即运行、运行历史",
	}, true
}

func (t *ProactiveTool) ReadOnlyFuncs() map[string]bool {
	return map[string]bool{
		"capabilities": true,
		"list_tasks":   true,
		"get_task":     true,
		"list_runs":    true,
		"get_run":      true,
	}
}

func (t *ProactiveTool) Functions() []FuncSchema {
	scheduleSchema := map[string]interface{}{
		"type":        "object",
		"description": "调度：{\"kind\":\"once\",\"run_at\":\"RFC3339\"} 或 {\"kind\":\"cron\",\"expr\":\"0 9 * * *\",\"timezone\":\"Asia/Shanghai\"}",
		"properties": map[string]interface{}{
			"kind":     map[string]interface{}{"type": "string", "enum": []string{"once", "cron"}, "description": "once 或 cron"},
			"run_at":   map[string]interface{}{"type": "string", "description": "once 必填：RFC3339 时间（必须晚于当前时间）"},
			"expr":     map[string]interface{}{"type": "string", "description": "cron 必填：标准 5 字段（分 时 日 月 周），不支持秒级/描述符/TZ= 前缀"},
			"timezone": map[string]interface{}{"type": "string", "description": "IANA 时区，可省略（默认服务端默认时区）"},
		},
		"required": []string{"kind"},
	}
	grantSchema := map[string]interface{}{
		"type":        "object",
		"description": "权限清单（完整、显式）：{\"version\":1,\"server\":{\"document\":[\"get_document\",\"create_document\"]},\"mcp\":[{\"server\":\"mi-fitness\",\"tools\":[\"sync_recent\"]}],\"client\":{\"fs\":[\"read\"]}}；只写所需函数，空数组会被拒绝；capabilities 可查可授权项",
		"properties": map[string]interface{}{
			"version": map[string]interface{}{"type": "integer", "description": "固定 1"},
			"server":  map[string]interface{}{"type": "object", "description": "服务端工具 → 函数名数组（仅 P3 可授权函数）"},
			"mcp": map[string]interface{}{"type": "array", "description": "MCP 服务+工具白名单", "items": map[string]interface{}{
				"type": "object", "properties": map[string]interface{}{
					"server": map[string]interface{}{"type": "string"},
					"tools":  map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
				},
			}},
			"client": map[string]interface{}{"type": "object", "description": "客户端命名空间（fs/browser）→ 函数名数组"},
		},
		"required": []string{"version"},
	}
	outputsSchema := map[string]interface{}{
		"type":        "object",
		"description": "必含产出要求：{\"require_artifact\":\"document\"} 或 {\"require_artifact\":\"html\"}；summary 恒必须",
		"properties": map[string]interface{}{
			"require_artifact": map[string]interface{}{"type": "string", "enum": []string{"document", "html"}, "description": "必须写出该类型 artifact"},
		},
	}
	return []FuncSchema{
		{Name: "capabilities", Description: "查看当前可授权的服务端函数、客户端能力、MCP 目录，以及当前客户端是否支持确认条（can_confirm）。创建/更新前先调它。"},
		{
			Name:        "list_tasks",
			Description: "列出主动任务（默认不含已删除）；含状态、调度摘要、下一次触发、最近一次运行、待查看投递数。",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"status": map[string]interface{}{"type": "string", "enum": []string{"active", "paused", "completed", "deleted"}, "description": "可选状态过滤；省略列出除 deleted 外全部"},
					"limit":  map[string]interface{}{"type": "integer", "description": "每页条数，默认 20，上限 50"},
					"offset": map[string]interface{}{"type": "integer", "description": "偏移量，默认 0，不能为负"},
				},
			},
		},
		{
			Name:        "get_task",
			Description: "查看单个主动任务完整配置（指令/调度/权限/产出要求）、未来 3 次触发、最近运行与 pending 投递。",
			Parameters: map[string]interface{}{
				"type":       "object",
				"properties": map[string]interface{}{"task_id": map[string]interface{}{"type": "string", "description": "任务 ID"}},
				"required":   []string{"task_id"},
			},
		},
		{
			Name:        "list_runs",
			Description: "分页查看主动任务运行历史（状态、触发方式、尝试次数、错误摘要、投递状态）。",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"task_id": map[string]interface{}{"type": "string", "description": "可选：只列该任务"},
					"status":  map[string]interface{}{"type": "string", "enum": []string{"pending_client", "pending", "running", "done", "need_user", "failed", "missed", "cancelled"}, "description": "可选状态过滤"},
					"limit":   map[string]interface{}{"type": "integer", "description": "每页条数，默认 20，上限 50"},
					"offset":  map[string]interface{}{"type": "integer", "description": "偏移量，默认 0"},
				},
			},
		},
		{
			Name:        "get_run",
			Description: "查看单次运行详情：时间线、尝试次数、摘要、产出引用、投递状态、权限拒绝记录。",
			Parameters: map[string]interface{}{
				"type":       "object",
				"properties": map[string]interface{}{"run_id": map[string]interface{}{"type": "string", "description": "运行 ID"}},
				"required":   []string{"run_id"},
			},
		},
		{
			Name:        "create_task",
			Description: "创建主动任务（需用户在确认条批准后才落库生效）。确认条会展示时间/未来 3 次、指令、权限清单、产出要求。",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"name":             map[string]interface{}{"type": "string", "description": "任务名，≤100 字"},
					"instruction":      map[string]interface{}{"type": "string", "description": "给执行体的目标/步骤/产出要求（写清「昨晚/今天」口径、台账按日期 upsert 等）"},
					"schedule":         scheduleSchema,
					"grant":            grantSchema,
					"required_outputs": outputsSchema,
				},
				"required": []string{"name", "instruction", "schedule", "grant"},
			},
		},
		{
			Name:        "update_task",
			Description: "更新主动任务（需确认条，展示与旧配置的 diff）。grant 若传必须是完整新 grant（全量替换）；只传要改的字段。",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"task_id":          map[string]interface{}{"type": "string", "description": "任务 ID"},
					"name":             map[string]interface{}{"type": "string", "description": "新任务名"},
					"instruction":      map[string]interface{}{"type": "string", "description": "新指令"},
					"schedule":         scheduleSchema,
					"grant":            grantSchema,
					"required_outputs": outputsSchema,
				},
				"required": []string{"task_id"},
			},
		},
		{
			Name:        "delete_task",
			Description: "删除主动任务（需确认条）：停止未来触发，未开始的运行取消，运行中的不打断，已生成投递保留到过期。",
			Parameters: map[string]interface{}{
				"type":       "object",
				"properties": map[string]interface{}{"task_id": map[string]interface{}{"type": "string", "description": "任务 ID"}},
				"required":   []string{"task_id"},
			},
		},
		{
			Name:        "pause_task",
			Description: "暂停主动任务（直接执行，无需确认）：不再物化新触发，运行中的不打断。",
			Parameters: map[string]interface{}{
				"type":       "object",
				"properties": map[string]interface{}{"task_id": map[string]interface{}{"type": "string", "description": "任务 ID"}},
				"required":   []string{"task_id"},
			},
		},
		{
			Name:        "resume_task",
			Description: "恢复已暂停的主动任务（直接执行，无需确认）。",
			Parameters: map[string]interface{}{
				"type":       "object",
				"properties": map[string]interface{}{"task_id": map[string]interface{}{"type": "string", "description": "任务 ID"}},
				"required":   []string{"task_id"},
			},
		},
		{
			Name:        "run_now",
			Description: "立即按任务当前授权执行一次（manual run，直接执行，无需确认）；同一任务有进行中的运行时返回 busy。",
			Parameters: map[string]interface{}{
				"type":       "object",
				"properties": map[string]interface{}{"task_id": map[string]interface{}{"type": "string", "description": "任务 ID"}},
				"required":   []string{"task_id"},
			},
		},
	}
}

func (t *ProactiveTool) nowTime() time.Time { return t.now().UTC() }

func (t *ProactiveTool) Execute(ec *ExecuteContext, funcName string, args json.RawMessage) *Result {
	switch funcName {
	case "capabilities":
		return t.execCapabilities(ec)
	case "list_tasks":
		return t.execListTasks(ec, args)
	case "get_task":
		return t.execGetTask(ec, args)
	case "list_runs":
		return t.execListRuns(ec, args)
	case "get_run":
		return t.execGetRun(ec, args)
	case "create_task":
		return t.execCreateTask(ec, args)
	case "update_task":
		return t.execUpdateTask(ec, args)
	case "delete_task":
		return t.execDeleteTask(ec, args)
	case "pause_task":
		return t.execPauseResume(ec, args, true)
	case "resume_task":
		return t.execPauseResume(ec, args, false)
	case "run_now":
		return t.execRunNow(ec, args)
	default:
		return &Result{Success: false, Error: fmt.Sprintf("未知函数 %q", funcName)}
	}
}

func jsonResult(v any) *Result {
	b, err := json.Marshal(v)
	if err != nil {
		return &Result{Success: false, Error: "结果序列化失败: " + err.Error()}
	}
	return &Result{Success: true, Data: b}
}

func toolErr(msg string) *Result { return &Result{Success: false, Error: msg} }

// —— capabilities ——

func (t *ProactiveTool) execCapabilities(ec *ExecuteContext) *Result {
	clientAllow := map[string][]string{}
	avail := ClientToolInfoMap(ec.ClientTools)
	for ns, allow := range ProactiveClientAllowlist {
		var list []string
		for _, fn := range allow {
			if avail[ns][fn] {
				list = append(list, fn)
			}
		}
		if len(list) > 0 {
			sort.Strings(list)
			clientAllow[ns] = list
		}
	}
	mcpCatalog := ec.MCPCatalog
	if mcpCatalog == nil {
		mcpCatalog = []MCPCatalogEntry{}
	}
	return jsonResult(map[string]any{
		"server_default_allowed": ProactiveDefaultAllowedCopy(),
		"base_tools":             append([]string(nil), ProactiveBaseServerTools...),
		"client_allowlist":       clientAllow,
		"mcp_catalog":            mcpCatalog,
		"can_confirm":            ec.ConfirmSupported && ec.Confirm != nil,
	})
}

// —— read ——

func (t *ProactiveTool) execListTasks(ec *ExecuteContext, args json.RawMessage) *Result {
	var a struct {
		Status string `json:"status"`
		Limit  int    `json:"limit"`
		Offset int    `json:"offset"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return toolErr(err.Error())
	}
	switch a.Status {
	case "", model.ProactiveTaskActive, model.ProactiveTaskPaused, model.ProactiveTaskCompleted, model.ProactiveTaskDeleted:
	default:
		return toolErr(fmt.Sprintf("非法 status %q（可选：active/paused/completed/deleted）", a.Status))
	}
	if a.Offset < 0 {
		return toolErr("offset 不能为负")
	}
	if a.Limit <= 0 {
		a.Limit = 20
	}
	if a.Limit > 50 {
		a.Limit = 50
	}
	now := t.nowTime()
	tasks, total, err := t.repo.ListTasks(ec.Ctx, ec.UserID, a.Status, a.Limit, a.Offset)
	if err != nil {
		return toolErr("查询任务列表失败：服务内部错误")
	}
	ids := make([]string, 0, len(tasks))
	for i := range tasks {
		ids = append(ids, tasks[i].ID)
	}
	lastRuns, err := t.repo.ListRunsForTasks(ec.Ctx, ids)
	if err != nil {
		return toolErr("查询任务最近运行失败：服务内部错误")
	}
	pending, err := t.repo.CountPendingDeliveriesByTask(ec.Ctx, ec.UserID, now, ids)
	if err != nil {
		return toolErr("统计待查看投递失败：服务内部错误")
	}
	items := make([]map[string]any, 0, len(tasks))
	for i := range tasks {
		tk := &tasks[i]
		item := map[string]any{
			"id":                     tk.ID,
			"name":                   tk.Name,
			"status":                 tk.Status,
			"schedule_summary":       proactive.DescribeProactiveSchedule(tk.ScheduleKind, tk.CronExpr, tk.Timezone, tk.RunAt),
			"next_scheduled_for":     tk.NextScheduledFor,
			"timezone":               tk.Timezone,
			"pending_delivery_count": pending[tk.ID],
			"instruction_preview":    truncateRunesForTool(tk.Instruction, 200),
			"created_at":             tk.CreatedAt,
		}
		if lr := lastRuns[tk.ID]; lr != nil {
			item["last_run"] = map[string]any{
				"id":            lr.ID,
				"state":         lr.State,
				"trigger":       lr.Trigger,
				"scheduled_for": lr.ScheduledFor,
				"finished_at":   lr.FinishedAt,
				"error":         truncateRunesForTool(lr.Error, 200),
			}
		}
		items = append(items, item)
	}
	return jsonResult(map[string]any{"tasks": items, "total": total})
}

func (t *ProactiveTool) execGetTask(ec *ExecuteContext, args json.RawMessage) *Result {
	var a struct {
		TaskID string `json:"task_id"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return toolErr(err.Error())
	}
	if strings.TrimSpace(a.TaskID) == "" {
		return toolErr("task_id 必填")
	}
	tk, err := t.repo.FindTaskByID(ec.Ctx, ec.UserID, strings.TrimSpace(a.TaskID))
	if err != nil {
		return toolErr("查询任务失败：服务内部错误")
	}
	if tk == nil {
		return toolErr("任务不存在")
	}
	now := t.nowTime()
	grant, err := tk.ParseGrant()
	if err != nil {
		return toolErr("任务权限清单损坏")
	}
	outs, err := tk.ParseRequiredOutputs()
	if err != nil {
		return toolErr("任务产出要求损坏")
	}
	lastRun, err := t.repo.LatestRunForTask(ec.Ctx, ec.UserID, tk.ID)
	if err != nil {
		return toolErr("查询最近运行失败：服务内部错误")
	}
	pending, err := t.repo.ListPendingDeliveriesByTask(ec.Ctx, ec.UserID, tk.ID, now)
	if err != nil {
		return toolErr("查询待查看投递失败：服务内部错误")
	}
	deliveries := make([]map[string]any, 0, len(pending))
	for i := range pending {
		d := &pending[i]
		deliveries = append(deliveries, map[string]any{
			"id": d.ID, "kind": d.Kind, "title": d.Title, "state": d.State,
			"created_at": d.CreatedAt, "expires_at": d.ExpiresAt,
		})
	}
	resp := map[string]any{
		"id":                   tk.ID,
		"name":                 tk.Name,
		"status":               tk.Status,
		"instruction":          tk.Instruction,
		"schedule":             map[string]any{"kind": tk.ScheduleKind, "run_at": tk.RunAt, "expr": tk.CronExpr, "timezone": tk.Timezone},
		"schedule_summary":     proactive.DescribeProactiveSchedule(tk.ScheduleKind, tk.CronExpr, tk.Timezone, tk.RunAt),
		"next_scheduled_for":   tk.NextScheduledFor,
		"upcoming_occurrences": upcomingOccurrences(tk, now, 3),
		"grant":                grant,
		"required_outputs":     outs,
		"confirmed_at":         tk.ConfirmedAt,
		"created_at":           tk.CreatedAt,
		"updated_at":           tk.UpdatedAt,
		"pending_deliveries":   deliveries,
	}
	if lastRun != nil {
		resp["last_run"] = runBrief(lastRun, nil)
	}
	return jsonResult(resp)
}

func upcomingOccurrences(tk *model.ProactiveTask, now time.Time, n int) []time.Time {
	if tk.ScheduleKind == model.ProactiveScheduleOnce {
		if tk.Status == model.ProactiveTaskCompleted || tk.Status == model.ProactiveTaskDeleted || tk.NextScheduledFor == nil {
			return []time.Time{}
		}
		return []time.Time{tk.NextScheduledFor.UTC()}
	}
	if tk.Status == model.ProactiveTaskCompleted || tk.Status == model.ProactiveTaskDeleted {
		return []time.Time{}
	}
	sched, err := proactive.ParseProactiveCron(tk.CronExpr)
	if err != nil {
		return []time.Time{}
	}
	loc, err := proactive.LoadProactiveLocation(tk.Timezone)
	if err != nil || loc == nil {
		logging.L().Warn("[proactive] invalid task timezone, fallback UTC", zap.String("task_id", tk.ID), zap.String("timezone", tk.Timezone), zap.Error(err))
		loc = time.UTC
	}
	cursor := now
	if tk.NextScheduledFor != nil && tk.NextScheduledFor.After(now) && tk.Status == model.ProactiveTaskActive {
		// 已物化的下一次是权威：未来 3 次从它起算
		out := []time.Time{tk.NextScheduledFor.UTC()}
		cursor = tk.NextScheduledFor.UTC()
		for len(out) < n {
			next := sched.Next(cursor.In(loc))
			if next.IsZero() {
				break
			}
			cursor = next.UTC()
			out = append(out, cursor)
		}
		return out
	}
	out := make([]time.Time, 0, n)
	for len(out) < n {
		next := sched.Next(cursor.In(loc))
		if next.IsZero() {
			break
		}
		cursor = next.UTC()
		out = append(out, cursor)
	}
	return out
}

func runBrief(run *model.ProactiveRun, delivery *model.ProactiveDelivery) map[string]any {
	m := map[string]any{
		"id":            run.ID,
		"task_id":       run.TaskID,
		"trigger":       run.Trigger,
		"scheduled_for": run.ScheduledFor,
		"state":         run.State,
		"attempt_count": run.AttemptCount,
		"max_attempts":  run.MaxAttempts,
		"error":         truncateRunesForTool(run.Error, 300),
		"created_at":    run.CreatedAt,
		"finished_at":   run.FinishedAt,
	}
	if delivery != nil {
		m["delivery"] = map[string]any{"id": delivery.ID, "kind": delivery.Kind, "state": delivery.State}
	}
	return m
}

func (t *ProactiveTool) execListRuns(ec *ExecuteContext, args json.RawMessage) *Result {
	var a struct {
		TaskID string `json:"task_id"`
		Status string `json:"status"`
		Limit  int    `json:"limit"`
		Offset int    `json:"offset"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return toolErr(err.Error())
	}
	validStates := map[string]bool{
		model.ProactiveRunPendingClient: true, model.ProactiveRunPending: true, model.ProactiveRunRunning: true,
		model.ProactiveRunDone: true, model.ProactiveRunNeedUser: true, model.ProactiveRunFailed: true,
		model.ProactiveRunMissed: true, model.ProactiveRunCancelled: true,
	}
	if a.Status != "" && !validStates[a.Status] {
		return toolErr(fmt.Sprintf("非法 status %q", a.Status))
	}
	if a.Offset < 0 {
		return toolErr("offset 不能为负")
	}
	if a.Limit <= 0 {
		a.Limit = 20
	}
	if a.Limit > 50 {
		a.Limit = 50
	}
	runs, total, err := t.repo.ListRuns(ec.Ctx, ec.UserID, strings.TrimSpace(a.TaskID), a.Status, a.Limit, a.Offset)
	if err != nil {
		return toolErr("查询运行历史失败：服务内部错误")
	}
	runIDs := make([]string, 0, len(runs))
	for i := range runs {
		runIDs = append(runIDs, runs[i].ID)
	}
	deliveries, err := t.repo.DeliveriesByRunIDs(ec.Ctx, runIDs)
	if err != nil {
		return toolErr("查询投递状态失败：服务内部错误")
	}
	items := make([]map[string]any, 0, len(runs))
	for i := range runs {
		items = append(items, runBrief(&runs[i], deliveries[runs[i].ID]))
	}
	return jsonResult(map[string]any{"runs": items, "total": total})
}

func (t *ProactiveTool) execGetRun(ec *ExecuteContext, args json.RawMessage) *Result {
	var a struct {
		RunID string `json:"run_id"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return toolErr(err.Error())
	}
	if strings.TrimSpace(a.RunID) == "" {
		return toolErr("run_id 必填")
	}
	run, err := t.repo.FindRunByID(ec.Ctx, ec.UserID, strings.TrimSpace(a.RunID))
	if err != nil {
		return toolErr("查询运行失败：服务内部错误")
	}
	if run == nil {
		return toolErr("运行记录不存在")
	}
	deliveries, err := t.repo.DeliveriesByRunIDs(ec.Ctx, []string{run.ID})
	if err != nil {
		return toolErr("查询投递失败：服务内部错误")
	}
	resp := runBrief(run, nil)
	resp["summary"] = run.Summary
	artifacts, err := run.ParseArtifacts()
	if err != nil {
		logging.L().Warn("[proactive] parse run artifacts failed", zap.String("run_id", run.ID), zap.Error(err))
	}
	refusals, err := run.ParseRefusals()
	if err != nil {
		logging.L().Warn("[proactive] parse run refusals failed", zap.String("run_id", run.ID), zap.Error(err))
	}
	resp["artifacts"] = artifacts
	resp["refusals"] = refusals
	resp["timeline"] = map[string]any{
		"created_at":      run.CreatedAt,
		"started_at":      run.StartedAt,
		"deadline_at":     run.DeadlineAt,
		"next_attempt_at": run.NextAttemptAt,
		"finished_at":     run.FinishedAt,
	}
	if d := deliveries[run.ID]; d != nil {
		resp["delivery"] = map[string]any{
			"id": d.ID, "kind": d.Kind, "title": d.Title, "state": d.State,
			"conversation_id": d.ConversationID, "opened_at": d.OpenedAt, "expires_at": d.ExpiresAt,
		}
	}
	return jsonResult(resp)
}

// —— writes (confirmed) ——

type proactiveScheduleParam struct {
	Kind     string `json:"kind"`
	RunAt    string `json:"run_at"`
	Expr     string `json:"expr"`
	Timezone string `json:"timezone"`
}

type validatedSchedule struct {
	Kind     string
	RunAt    *time.Time
	Expr     string
	Timezone string
	Next     *time.Time
	Preview  []time.Time
	Summary  string
}

func (t *ProactiveTool) validateSchedule(p *proactiveScheduleParam, now time.Time) (*validatedSchedule, error) {
	if p == nil {
		return nil, fmt.Errorf("schedule 必填")
	}
	kind := strings.TrimSpace(p.Kind)
	tz := strings.TrimSpace(p.Timezone)
	if tz == "" {
		tz = t.defaults.DefaultTimezone
	}
	if _, err := proactive.LoadProactiveLocation(tz); err != nil {
		return nil, err
	}
	vs := &validatedSchedule{Kind: kind, Timezone: tz}
	switch kind {
	case "once":
		if strings.TrimSpace(p.Expr) != "" {
			return nil, fmt.Errorf("once 调度不能带 expr")
		}
		raw := strings.TrimSpace(p.RunAt)
		if raw == "" {
			return nil, fmt.Errorf("once 调度必须提供 run_at（RFC3339）")
		}
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return nil, fmt.Errorf("run_at 需为 RFC3339 时间（如 2026-12-27T09:00:00+08:00）：%v", err)
		}
		if !parsed.After(now) {
			return nil, fmt.Errorf("run_at 必须晚于当前时间（当前 %s）", now.Format(time.RFC3339))
		}
		utc := parsed.UTC()
		vs.RunAt = &utc
		vs.Next = &utc
		vs.Summary = proactive.DescribeProactiveSchedule("once", "", tz, &utc)
		vs.Preview = []time.Time{utc}
	case "cron":
		if strings.TrimSpace(p.RunAt) != "" {
			return nil, fmt.Errorf("cron 调度不能带 run_at")
		}
		expr := strings.TrimSpace(p.Expr)
		if expr == "" {
			return nil, fmt.Errorf("cron 调度必须提供 expr（标准 5 字段：分 时 日 月 周）")
		}
		preview, err := proactive.ValidateProactiveCron(expr, tz, now, t.defaults.MaxOccurrencesPerDay)
		if err != nil {
			return nil, err
		}
		vs.Expr = expr
		vs.Preview = preview
		next := preview[0]
		vs.Next = &next
		vs.Summary = proactive.DescribeProactiveSchedule("cron", expr, tz, nil)
	default:
		return nil, fmt.Errorf("未知 schedule.kind %q（可选 once / cron）", p.Kind)
	}
	return vs, nil
}

func (t *ProactiveTool) parseRequiredOutputs(raw json.RawMessage, required bool) (*model.ProactiveRequiredOutputs, bool, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		if required {
			return &model.ProactiveRequiredOutputs{}, true, nil
		}
		return nil, false, nil
	}
	var a struct {
		RequireArtifact string `json:"require_artifact"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, false, fmt.Errorf("required_outputs 非法：%v", err)
	}
	v := strings.TrimSpace(a.RequireArtifact)
	switch v {
	case "", model.ProactiveArtifactDocument, model.ProactiveArtifactHTML:
	default:
		return nil, false, fmt.Errorf("required_outputs.require_artifact 只能是 document 或 html")
	}
	return &model.ProactiveRequiredOutputs{RequireArtifact: v}, true, nil
}

func (t *ProactiveTool) parseGrant(ec *ExecuteContext, raw json.RawMessage) (*model.ProactiveGrant, error) {
	availClients := ClientToolInfoMap(ec.ClientTools)
	mcpCatalog := MCPCatalogMap(ec.MCPCatalog)
	return ParseAndValidateProactiveGrant(raw, t.registry, availClients, mcpCatalog)
}

func (t *ProactiveTool) confirm(ec *ExecuteContext, req *ConfirmRequest) (bool, *Result) {
	if !ec.ConfirmSupported || ec.Confirm == nil {
		return false, toolErr("当前上下文不支持任务确认条（请使用新版 Mac 客户端管理主动任务）；未做任何修改")
	}
	decision := ec.Confirm(req)
	if decision == nil {
		return false, toolErr("确认条无响应，未做任何修改")
	}
	if !decision.Approved {
		if decision.TimedOut {
			return false, toolErr("用户未在时限内确认（timeout），已取消，未做任何修改")
		}
		msg := "用户拒绝（denied），未做任何修改"
		if strings.TrimSpace(decision.Message) != "" {
			msg += "：" + decision.Message
		}
		return false, toolErr(msg)
	}
	return true, nil
}

func grantSections(grant *model.ProactiveGrant) []string {
	var lines []string
	tools := make([]string, 0, len(grant.Server))
	for tool := range grant.Server {
		tools = append(tools, tool)
	}
	sort.Strings(tools)
	for _, tool := range tools {
		lines = append(lines, fmt.Sprintf("%s: %s", tool, strings.Join(grant.Server[tool], ", ")))
	}
	for _, m := range grant.MCP {
		lines = append(lines, fmt.Sprintf("mcp %s: %s", m.Server, strings.Join(m.Tools, ", ")))
	}
	clients := make([]string, 0, len(grant.Client))
	for ns := range grant.Client {
		clients = append(clients, ns)
	}
	sort.Strings(clients)
	for _, ns := range clients {
		lines = append(lines, fmt.Sprintf("client %s: %s", ns, strings.Join(grant.Client[ns], ", ")))
	}
	if len(lines) == 0 {
		return []string{"无额外权限（仅基础工具 datetime / calculator / raw_content）"}
	}
	return lines
}

func previewLines(preview []time.Time, tz string) []string {
	loc, err := proactive.LoadProactiveLocation(tz)
	if err != nil || loc == nil {
		loc = time.UTC
	}
	lines := make([]string, 0, len(preview))
	for _, p := range preview {
		lines = append(lines, fmt.Sprintf("%s（UTC %s）", p.In(loc).Format("2006-01-02 15:04"), p.UTC().Format(time.RFC3339)))
	}
	return lines
}

func outputsLines(o *model.ProactiveRequiredOutputs) []string {
	lines := []string{"summary（必须非空）"}
	if o != nil && o.RequireArtifact != "" {
		lines = append(lines, "必须产出 artifact："+o.RequireArtifact)
	}
	return lines
}

func (t *ProactiveTool) execCreateTask(ec *ExecuteContext, args json.RawMessage) *Result {
	var a struct {
		Name            string                  `json:"name"`
		Instruction     string                  `json:"instruction"`
		Schedule        *proactiveScheduleParam `json:"schedule"`
		Grant           json.RawMessage         `json:"grant"`
		RequiredOutputs json.RawMessage         `json:"required_outputs"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return toolErr(err.Error())
	}
	name := strings.TrimSpace(a.Name)
	if name == "" {
		return toolErr("name 不能为空")
	}
	if len([]rune(name)) > 100 {
		return toolErr("name 过长（≤100 字）")
	}
	instruction := strings.TrimSpace(a.Instruction)
	if instruction == "" {
		return toolErr("instruction 不能为空")
	}
	if len([]rune(instruction)) > 10000 {
		return toolErr("instruction 过长（≤10000 字）")
	}
	now := t.nowTime()
	vs, err := t.validateSchedule(a.Schedule, now)
	if err != nil {
		return toolErr(err.Error())
	}
	grant, err := t.parseGrant(ec, a.Grant)
	if err != nil {
		return toolErr(err.Error())
	}
	outs, _, err := t.parseRequiredOutputs(a.RequiredOutputs, false)
	if err != nil {
		return toolErr(err.Error())
	}
	grantJSON, err := NormalizeGrantJSON(grant)
	if err != nil {
		return toolErr("权限清单序列化失败")
	}
	outsJSON, err := json.Marshal(outs)
	if err != nil {
		return toolErr("产出要求序列化失败")
	}
	req := &ConfirmRequest{
		Tool: "proactive", Function: "create_task",
		Title: fmt.Sprintf("创建主动任务「%s」", name),
		Sections: []ConfirmSection{
			{Heading: "何时运行", Lines: append([]string{vs.Summary}, append([]string{"未来 3 次触发："}, previewLines(vs.Preview, vs.Timezone)...)...)},
			{Heading: "做什么", Lines: []string{truncateRunesForTool(instruction, 2000)}},
			{Heading: "需要哪些权限", Lines: grantSections(grant)},
			{Heading: "产出要求", Lines: outputsLines(outs)},
		},
	}
	if ok, res := t.confirm(ec, req); !ok {
		return res
	}
	task := &model.ProactiveTask{
		ID:                  uuid.NewString(),
		UserID:              ec.UserID,
		Name:                name,
		Instruction:         instruction,
		Status:              model.ProactiveTaskActive,
		ScheduleKind:        vs.Kind,
		RunAt:               vs.RunAt,
		CronExpr:            vs.Expr,
		Timezone:            vs.Timezone,
		NextScheduledFor:    vs.Next,
		GrantJSON:           grantJSON,
		RequiredOutputsJSON: string(outsJSON),
		ConfirmedAt:         &now,
		CreatedAt:           now,
		UpdatedAt:           now,
	}
	if err := t.repo.CreateTask(ec.Ctx, task); err != nil {
		return toolErr("创建任务失败：服务内部错误")
	}
	return jsonResult(map[string]any{
		"task_id":              task.ID,
		"name":                 task.Name,
		"status":               task.Status,
		"schedule_summary":     vs.Summary,
		"next_scheduled_for":   task.NextScheduledFor,
		"upcoming_occurrences": vs.Preview,
		"confirmed_at":         task.ConfirmedAt,
	})
}

func (t *ProactiveTool) execUpdateTask(ec *ExecuteContext, args json.RawMessage) *Result {
	var a struct {
		TaskID          string                  `json:"task_id"`
		Name            *string                 `json:"name"`
		Instruction     *string                 `json:"instruction"`
		Schedule        *proactiveScheduleParam `json:"schedule"`
		Grant           json.RawMessage         `json:"grant"`
		RequiredOutputs json.RawMessage         `json:"required_outputs"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return toolErr(err.Error())
	}
	taskID := strings.TrimSpace(a.TaskID)
	if taskID == "" {
		return toolErr("task_id 必填")
	}
	hasGrant := len(strings.TrimSpace(string(a.Grant))) > 0
	hasOuts := len(strings.TrimSpace(string(a.RequiredOutputs))) > 0
	if a.Name == nil && a.Instruction == nil && a.Schedule == nil && !hasGrant && !hasOuts {
		return toolErr("没有要修改的字段（至少传 name / instruction / schedule / grant / required_outputs 之一）")
	}
	tk, err := t.repo.FindTaskByID(ec.Ctx, ec.UserID, taskID)
	if err != nil {
		return toolErr("查询任务失败：服务内部错误")
	}
	if tk == nil {
		return toolErr("任务不存在")
	}
	if tk.Status == model.ProactiveTaskDeleted {
		return toolErr("任务已删除，不能更新")
	}
	if tk.Status == model.ProactiveTaskCompleted {
		return toolErr("任务已完成，不能更新")
	}
	now := t.nowTime()
	newName := tk.Name
	newInstruction := tk.Instruction
	newKind, newRunAt, newExpr, newTZ := tk.ScheduleKind, tk.RunAt, tk.CronExpr, tk.Timezone
	newNext := tk.NextScheduledFor
	var newPreview []time.Time
	var newSummary string
	var sections []ConfirmSection
	changed := false

	if a.Name != nil {
		v := strings.TrimSpace(*a.Name)
		if v == "" {
			return toolErr("name 不能为空")
		}
		if len([]rune(v)) > 100 {
			return toolErr("name 过长（≤100 字）")
		}
		if v != tk.Name {
			sections = append(sections, ConfirmSection{Heading: "名称", Lines: []string{tk.Name + " → " + v}})
			newName = v
			changed = true
		}
	}
	if a.Instruction != nil {
		v := strings.TrimSpace(*a.Instruction)
		if v == "" {
			return toolErr("instruction 不能为空")
		}
		if len([]rune(v)) > 10000 {
			return toolErr("instruction 过长（≤10000 字）")
		}
		if v != tk.Instruction {
			sections = append(sections, ConfirmSection{Heading: "做什么（指令已修改）", Lines: []string{truncateRunesForTool(v, 2000)}})
			newInstruction = v
			changed = true
		}
	}
	if a.Schedule != nil {
		vs, err := t.validateSchedule(a.Schedule, now)
		if err != nil {
			return toolErr(err.Error())
		}
		newKind, newRunAt, newExpr, newTZ = vs.Kind, vs.RunAt, vs.Expr, vs.Timezone
		newNext = vs.Next
		newPreview = vs.Preview
		newSummary = vs.Summary
		sections = append(sections, ConfirmSection{
			Heading: "何时运行",
			Lines: append([]string{
				"原：" + proactive.DescribeProactiveSchedule(tk.ScheduleKind, tk.CronExpr, tk.Timezone, tk.RunAt),
				"新：" + vs.Summary,
				"未来 3 次触发：",
			}, previewLines(vs.Preview, vs.Timezone)...),
		})
		changed = true
	}
	oldGrant, err := tk.ParseGrant()
	if err != nil {
		return toolErr("任务权限清单损坏")
	}
	newGrant := oldGrant
	if hasGrant {
		g, err := t.parseGrant(ec, a.Grant)
		if err != nil {
			return toolErr(err.Error())
		}
		newGrant = g
		diffLines := grantDiffLines(oldGrant, g)
		if len(diffLines) > 0 {
			sections = append(sections, ConfirmSection{Heading: "权限清单（完整替换）", Lines: append(diffLines, append([]string{"新权限清单："}, grantSections(g)...)...)})
			changed = true
		}
	}
	oldOuts, err := tk.ParseRequiredOutputs()
	if err != nil {
		return toolErr("任务产出要求损坏")
	}
	newOuts := oldOuts
	if hasOuts {
		o, _, err := t.parseRequiredOutputs(a.RequiredOutputs, true)
		if err != nil {
			return toolErr(err.Error())
		}
		newOuts = o
		if o.RequireArtifact != oldOuts.RequireArtifact {
			oldV := oldOuts.RequireArtifact
			if oldV == "" {
				oldV = "（无）"
			}
			newV := o.RequireArtifact
			if newV == "" {
				newV = "（无）"
			}
			sections = append(sections, ConfirmSection{Heading: "产出要求", Lines: []string{"原：" + oldV + " → 新：" + newV}})
			changed = true
		}
	}
	if !changed {
		return toolErr("没有实际变化（新值与当前一致）")
	}
	// 若未改调度但改其他字段，确认条仍展示当前调度概览（便于用户核对）
	if a.Schedule == nil {
		newSummary = proactive.DescribeProactiveSchedule(newKind, newExpr, newTZ, newRunAt)
		var upcoming []string
		if newNext != nil {
			loc, lerr := proactive.LoadProactiveLocation(newTZ)
			if lerr != nil || loc == nil {
				logging.L().Warn("[proactive] invalid task timezone in update, fallback UTC", zap.String("task_id", tk.ID), zap.String("timezone", newTZ), zap.Error(lerr))
				loc = time.UTC
			}
			upcoming = append(upcoming, fmt.Sprintf("%s（UTC %s）", newNext.In(loc).Format("2006-01-02 15:04"), newNext.UTC().Format(time.RFC3339)))
		}
		sections = append([]ConfirmSection{{Heading: "当前调度（不变）", Lines: append([]string{newSummary}, upcoming...)}}, sections...)
	}
	req := &ConfirmRequest{
		Tool: "proactive", Function: "update_task",
		Title:    fmt.Sprintf("更新主动任务「%s」", tk.Name),
		Sections: sections,
	}
	if ok, res := t.confirm(ec, req); !ok {
		return res
	}
	newGrantJSON, err := NormalizeGrantJSON(newGrant)
	if err != nil {
		return toolErr("权限清单序列化失败")
	}
	newOutsJSON, err := json.Marshal(newOuts)
	if err != nil {
		return toolErr("产出要求序列化失败")
	}
	tk.Name = newName
	tk.Instruction = newInstruction
	tk.ScheduleKind = newKind
	tk.RunAt = newRunAt
	tk.CronExpr = newExpr
	tk.Timezone = newTZ
	tk.NextScheduledFor = newNext
	tk.GrantJSON = newGrantJSON
	tk.RequiredOutputsJSON = string(newOutsJSON)
	tk.ConfirmedAt = &now
	updated, err := t.repo.UpdateTask(ec.Ctx, tk, now)
	if err != nil {
		return toolErr("更新任务失败：服务内部错误")
	}
	if !updated {
		return toolErr("任务状态已变化（已删除或已完成），未更新")
	}
	if latest, lerr := t.repo.FindTaskByID(ec.Ctx, ec.UserID, tk.ID); lerr != nil {
		logging.L().Warn("[proactive] reload task after update failed", zap.String("task_id", tk.ID), zap.Error(lerr))
	} else if latest != nil {
		tk = latest
	}
	return jsonResult(map[string]any{
		"task_id":              tk.ID,
		"name":                 tk.Name,
		"status":               tk.Status,
		"schedule_summary":     proactive.DescribeProactiveSchedule(tk.ScheduleKind, tk.CronExpr, tk.Timezone, tk.RunAt),
		"next_scheduled_for":   tk.NextScheduledFor,
		"upcoming_occurrences": newPreview,
		"confirmed_at":         tk.ConfirmedAt,
	})
}

func grantDiffLines(oldG, newG *model.ProactiveGrant) []string {
	oldSet := grantFuncSet(oldG)
	newSet := grantFuncSet(newG)
	var added, removed []string
	for k := range newSet {
		if !oldSet[k] {
			added = append(added, k)
		}
	}
	for k := range oldSet {
		if !newSet[k] {
			removed = append(removed, k)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	var lines []string
	for _, a := range added {
		lines = append(lines, "+ "+a)
	}
	for _, r := range removed {
		lines = append(lines, "- "+r)
	}
	return lines
}

func grantFuncSet(g *model.ProactiveGrant) map[string]bool {
	out := map[string]bool{}
	if g == nil {
		return out
	}
	for tool, fns := range g.Server {
		for _, fn := range fns {
			out[tool+"."+fn] = true
		}
	}
	for _, m := range g.MCP {
		for _, fn := range m.Tools {
			out["mcp "+m.Server+"/"+fn] = true
		}
	}
	for ns, fns := range g.Client {
		for _, fn := range fns {
			out["client "+ns+"."+fn] = true
		}
	}
	return out
}

func (t *ProactiveTool) execDeleteTask(ec *ExecuteContext, args json.RawMessage) *Result {
	var a struct {
		TaskID string `json:"task_id"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return toolErr(err.Error())
	}
	taskID := strings.TrimSpace(a.TaskID)
	if taskID == "" {
		return toolErr("task_id 必填")
	}
	tk, err := t.repo.FindTaskByID(ec.Ctx, ec.UserID, taskID)
	if err != nil {
		return toolErr("查询任务失败：服务内部错误")
	}
	if tk == nil {
		return toolErr("任务不存在")
	}
	if tk.Status == model.ProactiveTaskDeleted {
		return toolErr("任务已删除")
	}
	req := &ConfirmRequest{
		Tool: "proactive", Function: "delete_task",
		Title: fmt.Sprintf("删除主动任务「%s」", tk.Name),
		Sections: []ConfirmSection{
			{Heading: "当前调度", Lines: []string{
				proactive.DescribeProactiveSchedule(tk.ScheduleKind, tk.CronExpr, tk.Timezone, tk.RunAt),
				"状态：" + tk.Status,
			}},
			{Heading: "影响", Lines: []string{
				"停止未来触发；未开始的运行会被取消",
				"正在运行的这次不打断，完成后照常投递",
				"已生成的待查看投递保留到过期（7 天）",
			}},
		},
	}
	if ok, res := t.confirm(ec, req); !ok {
		return res
	}
	now := t.nowTime()
	if err := t.repo.DeleteTask(ec.Ctx, ec.UserID, tk.ID, now); err != nil {
		switch err {
		case service.ErrProactiveNotFound:
			return toolErr("任务不存在")
		case service.ErrProactiveGone:
			return toolErr("任务已删除")
		default:
			return toolErr("删除任务失败：服务内部错误")
		}
	}
	return jsonResult(map[string]any{"task_id": tk.ID, "status": model.ProactiveTaskDeleted, "confirmed_at": now})
}

func (t *ProactiveTool) execPauseResume(ec *ExecuteContext, args json.RawMessage, pause bool) *Result {
	var a struct {
		TaskID string `json:"task_id"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return toolErr(err.Error())
	}
	taskID := strings.TrimSpace(a.TaskID)
	if taskID == "" {
		return toolErr("task_id 必填")
	}
	tk, err := t.repo.FindTaskByID(ec.Ctx, ec.UserID, taskID)
	if err != nil {
		return toolErr("查询任务失败：服务内部错误")
	}
	if tk == nil {
		return toolErr("任务不存在")
	}
	now := t.nowTime()
	if pause {
		if tk.Status == model.ProactiveTaskPaused {
			return toolErr("任务已处于暂停状态")
		}
		if tk.Status != model.ProactiveTaskActive {
			return toolErr(fmt.Sprintf("只有 active 任务可以暂停（当前 %s）", tk.Status))
		}
		ok, err := t.repo.SetTaskStatus(ec.Ctx, ec.UserID, tk.ID, model.ProactiveTaskActive, model.ProactiveTaskPaused, now)
		if err != nil {
			return toolErr("暂停任务失败：服务内部错误")
		}
		if !ok {
			return toolErr("任务状态已变化，请重新查看")
		}
		return jsonResult(map[string]any{"task_id": tk.ID, "status": model.ProactiveTaskPaused})
	}
	if tk.Status == model.ProactiveTaskActive {
		return toolErr("任务未处于暂停状态")
	}
	if tk.Status != model.ProactiveTaskPaused {
		return toolErr(fmt.Sprintf("只有 paused 任务可以恢复（当前 %s）", tk.Status))
	}
	ok, err := t.repo.SetTaskStatus(ec.Ctx, ec.UserID, tk.ID, model.ProactiveTaskPaused, model.ProactiveTaskActive, now)
	if err != nil {
		return toolErr("恢复任务失败：服务内部错误")
	}
	if !ok {
		return toolErr("任务状态已变化，请重新查看")
	}
	return jsonResult(map[string]any{"task_id": tk.ID, "status": model.ProactiveTaskActive, "next_scheduled_for": tk.NextScheduledFor})
}

func (t *ProactiveTool) execRunNow(ec *ExecuteContext, args json.RawMessage) *Result {
	var a struct {
		TaskID string `json:"task_id"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return toolErr(err.Error())
	}
	taskID := strings.TrimSpace(a.TaskID)
	if taskID == "" {
		return toolErr("task_id 必填")
	}
	tk, err := t.repo.FindTaskByID(ec.Ctx, ec.UserID, taskID)
	if err != nil {
		return toolErr("查询任务失败：服务内部错误")
	}
	if tk == nil {
		return toolErr("任务不存在")
	}
	if tk.Status != model.ProactiveTaskActive {
		return toolErr(fmt.Sprintf("只有 active 任务可以立即运行（当前 %s）", tk.Status))
	}
	busy, err := t.repo.HasActiveRun(ec.Ctx, tk.ID)
	if err != nil {
		return toolErr("检查任务运行状态失败：服务内部错误")
	}
	if busy {
		return toolErr("busy：该任务已有进行中的运行（running/pending_client），请稍后再试")
	}
	now := t.nowTime()
	run, err := t.repo.CreateManualRun(ec.Ctx, tk, now, t.defaults.DefaultMaxAttempts)
	if err != nil {
		return toolErr("创建运行失败：服务内部错误")
	}
	return jsonResult(map[string]any{
		"run_id":          run.ID,
		"task_id":         tk.ID,
		"trigger":         run.Trigger,
		"state":           run.State,
		"requires_client": run.RequiresClient,
		"scheduled_for":   run.ScheduledFor,
	})
}

func truncateRunesForTool(s string, max int) string {
	rs := []rune(s)
	if max <= 0 || len(rs) <= max {
		return s
	}
	return string(rs[:max]) + "…"
}
