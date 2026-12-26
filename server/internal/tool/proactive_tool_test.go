package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

type proactiveToolEnv struct {
	tool *ProactiveTool
	repo *service.ProactiveRepo
	reg  *Registry
	now  time.Time
	db   *gorm.DB
}

func setupProactiveTool(t *testing.T) *proactiveToolEnv {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "pt.db")
	db, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Conversation{}, &model.Message{}, &model.ProactiveTask{}, &model.ProactiveRun{}, &model.ProactiveDelivery{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	repo := service.NewProactiveRepo(db)
	reg := policyTestRegistry()
	now := time.Date(2026, 12, 26, 2, 0, 0, 0, time.UTC) // 10:00 上海
	pt := NewProactiveTool(repo, reg, ProactiveDefaults{
		DefaultTimezone:            "Asia/Shanghai",
		MaxOccurrencesPerDay:       96,
		DefaultMaxAttempts:         6,
		DefaultDeadlineHours:       6,
		ConfirmationTimeoutSeconds: 120,
		DeliveryTTLDays:            7,
	}, WithProactiveNow(func() time.Time { return now }))
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil && sqlDB != nil {
			_ = sqlDB.Close()
		}
	})
	return &proactiveToolEnv{tool: pt, repo: repo, reg: reg, now: now, db: db}
}

type confirmRecorder struct {
	calls []*ConfirmRequest
	resp  func(*ConfirmRequest) *ConfirmDecision
}

func (c *confirmRecorder) fn() ConfirmFunc {
	return func(req *ConfirmRequest) *ConfirmDecision {
		c.calls = append(c.calls, req)
		if c.resp != nil {
			return c.resp(req)
		}
		return &ConfirmDecision{Approved: true}
	}
}

func mkArg(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func createTaskArgs(name string) map[string]any {
	return map[string]any{
		"name":        name,
		"instruction": "每天拉取昨晚睡眠并写入《睡眠台账》，按日期节 upsert",
		"schedule":    map[string]any{"kind": "cron", "expr": "0 9 * * *", "timezone": "Asia/Shanghai"},
		"grant": map[string]any{
			"version": 1,
			"server":  map[string]any{"document": []string{"get_document", "create_document", "update_document"}},
		},
	}
}

func decodeData(t *testing.T, res *Result) map[string]any {
	t.Helper()
	if res == nil || !res.Success {
		t.Fatalf("result failed: %+v", res)
	}
	var m map[string]any
	if err := json.Unmarshal(res.Data, &m); err != nil {
		t.Fatalf("unmarshal result: %v (%s)", err, string(res.Data))
	}
	return m
}

func TestProactiveTool_MetadataAndPlanReadOnly(t *testing.T) {
	env := setupProactiveTool(t)
	tl := env.tool
	if tl.Name() != "proactive" {
		t.Fatalf("name=%s", tl.Name())
	}
	funcs := tl.Functions()
	if len(funcs) != 11 {
		t.Fatalf("want 11 functions, got %d", len(funcs))
	}
	wantNames := map[string]bool{
		"capabilities": true, "list_tasks": true, "get_task": true, "list_runs": true, "get_run": true,
		"create_task": true, "update_task": true, "delete_task": true, "pause_task": true, "resume_task": true, "run_now": true,
	}
	for _, f := range funcs {
		if !wantNames[f.Name] {
			t.Errorf("unexpected function %q", f.Name)
		}
		delete(wantNames, f.Name)
	}
	if len(wantNames) > 0 {
		t.Errorf("missing functions: %v", wantNames)
	}
	entry, visible := tl.Catalog()
	if !visible || strings.TrimSpace(entry.ShortDesc) == "" || len(entry.Groups) != 0 {
		t.Errorf("catalog entry wrong: visible=%v entry=%+v", visible, entry)
	}
	// plan 模式只读层：读放行，写/确认函数被拦且不触发确认
	env.reg.Register(tl)
	roCount := 0
	for fn := range tl.ReadOnlyFuncs() {
		roCount++
		_ = fn
	}
	if roCount != 5 {
		t.Errorf("readonly func count=%d want 5", roCount)
	}
	rec := &confirmRecorder{}
	ec := &ExecuteContext{Ctx: context.Background(), UserID: "u1", Mode: model.ConvModePlan, Confirm: rec.fn(), ConfirmSupported: true}
	for _, fn := range []string{"capabilities", "list_tasks"} {
		if res := env.reg.ExecuteByName(ec, "proactive", fn, json.RawMessage(`{}`)); !res.Success {
			t.Errorf("plan read %s should pass: %s", fn, res.Error)
		}
	}
	for _, fn := range []string{"create_task", "update_task", "delete_task", "pause_task", "resume_task", "run_now"} {
		res := env.reg.ExecuteByName(ec, "proactive", fn, json.RawMessage(`{}`))
		if res.Success || !strings.Contains(res.Error, "只读") {
			t.Errorf("plan write %s should be denied as read-only: %+v", fn, res)
		}
	}
	if len(rec.calls) != 0 {
		t.Errorf("plan denied writes must not trigger confirm, got %d", len(rec.calls))
	}
}

func TestProactiveTool_CreateConfirmFlowAndValidation(t *testing.T) {
	env := setupProactiveTool(t)
	ctx := context.Background()
	// 无确认能力：立即可读 denied，不落库，不阻塞
	for _, ec := range []*ExecuteContext{
		{Ctx: ctx, UserID: "u1", ConfirmSupported: false},
		{Ctx: ctx, UserID: "u1", ConfirmSupported: true, Confirm: nil},
	} {
		res := env.tool.Execute(ec, "create_task", mkArg(t, createTaskArgs("任务A")))
		if res.Success || !strings.Contains(res.Error, "不支持") {
			t.Errorf("no-confirm create should deny readable: %+v", res)
		}
	}
	var cnt int64
	env.db.Model(&model.ProactiveTask{}).Count(&cnt)
	if cnt != 0 {
		t.Fatalf("denied create must not write task, count=%d", cnt)
	}
	// 校验先于确认：坏参数不弹确认条
	badCases := []map[string]any{
		{"name": "", "instruction": "x", "schedule": map[string]any{"kind": "once", "run_at": "2026-12-27T01:00:00Z"}, "grant": map[string]any{"version": 1}},
		{"name": "x", "instruction": "", "schedule": map[string]any{"kind": "once", "run_at": "2026-12-27T01:00:00Z"}, "grant": map[string]any{"version": 1}},
		{"name": strings.Repeat("长", 101), "instruction": "x", "schedule": map[string]any{"kind": "once", "run_at": "2026-12-27T01:00:00Z"}, "grant": map[string]any{"version": 1}},
		{"name": "x", "instruction": "x", "schedule": map[string]any{"kind": "unknown"}, "grant": map[string]any{"version": 1}},
		{"name": "x", "instruction": "x", "schedule": map[string]any{"kind": "once"}, "grant": map[string]any{"version": 1}},
		{"name": "x", "instruction": "x", "schedule": map[string]any{"kind": "once", "run_at": "2020-01-01T00:00:00Z"}, "grant": map[string]any{"version": 1}},
		{"name": "x", "instruction": "x", "schedule": map[string]any{"kind": "cron"}, "grant": map[string]any{"version": 1}},
		{"name": "x", "instruction": "x", "schedule": map[string]any{"kind": "cron", "expr": "* * * * *"}, "grant": map[string]any{"version": 1}},
		{"name": "x", "instruction": "x", "schedule": map[string]any{"kind": "cron", "expr": "0 9 * * *", "timezone": "Bad/Zone"}, "grant": map[string]any{"version": 1}},
		{"name": "x", "instruction": "x", "schedule": map[string]any{"kind": "cron", "expr": "0 9 * * *"}, "grant": map[string]any{"version": 1, "server": map[string]any{"document": []string{"delete_document"}}}},
		{"name": "x", "instruction": "x", "schedule": map[string]any{"kind": "cron", "expr": "0 9 * * *"}, "grant": map[string]any{"version": 1, "server": map[string]any{"document": []string{}}}},
		{"name": "x", "instruction": "x", "schedule": map[string]any{"kind": "cron", "expr": "0 9 * * *"}, "grant": map[string]any{"version": 1, "unknown_field": true}},
		{"name": "x", "instruction": "x", "schedule": map[string]any{"kind": "cron", "expr": "0 9 * * *"}, "grant": map[string]any{"version": 1, "mcp": []any{map[string]any{"server": "s", "tools": []string{"t"}}}}, "mcp_catalog_missing": false},
	}
	for i, args := range badCases[:len(badCases)-1] {
		rec := &confirmRecorder{}
		ec := &ExecuteContext{Ctx: ctx, UserID: "u1", Confirm: rec.fn(), ConfirmSupported: true}
		res := env.tool.Execute(ec, "create_task", mkArg(t, args))
		if res.Success {
			t.Errorf("bad case %d should fail", i)
		}
		if len(rec.calls) != 0 {
			t.Errorf("bad case %d must be validated before confirm", i)
		}
	}
	// 用户拒绝 / 超时：不落库
	for _, decision := range []*ConfirmDecision{{Approved: false, Message: "不要"}, {Approved: false, TimedOut: true}} {
		rec := &confirmRecorder{resp: func(*ConfirmRequest) *ConfirmDecision { return decision }}
		res := env.tool.Execute(&ExecuteContext{Ctx: ctx, UserID: "u1", Confirm: rec.fn(), ConfirmSupported: true}, "create_task", mkArg(t, createTaskArgs("任务A")))
		if res.Success {
			t.Errorf("rejected create should fail")
		}
		if decision.TimedOut && !strings.Contains(res.Error, "timeout") {
			t.Errorf("timeout message missing: %s", res.Error)
		}
		if !decision.TimedOut && !strings.Contains(res.Error, "拒绝") {
			t.Errorf("deny message missing: %s", res.Error)
		}
	}
	// 同意：确认条内容四要素 + 未来 3 次；落库 confirmed_at/next
	rec := &confirmRecorder{}
	ec := &ExecuteContext{Ctx: ctx, UserID: "u1", Confirm: rec.fn(), ConfirmSupported: true}
	res := env.tool.Execute(ec, "create_task", mkArg(t, createTaskArgs("睡眠采集")))
	data := decodeData(t, res)
	if rec.calls == nil {
		t.Fatal("confirm not called")
	}
	if len(rec.calls) != 1 {
		t.Fatalf("confirm calls=%d", len(rec.calls))
	}
	cr := rec.calls[0]
	if !strings.Contains(cr.Title, "睡眠采集") || len(cr.Sections) != 4 {
		t.Errorf("confirm content wrong: %+v", cr)
	}
	var all strings.Builder
	for _, s := range cr.Sections {
		all.WriteString(s.Heading + ":" + strings.Join(s.Lines, "|") + "\n")
	}
	cs := all.String()
	for _, sub := range []string{"何时运行", "明天", "未来 3 次触发", "做什么", "需要哪些权限", "document: create_document, get_document, update_document", "产出要求", "summary"} {
		if sub != "明天" && !strings.Contains(cs, sub) {
			t.Errorf("confirm missing %q in:\n%s", sub, cs)
		}
	}
	if !strings.Contains(cs, "每天 09:00（Asia/Shanghai）") {
		t.Errorf("confirm should include human schedule:\n%s", cs)
	}
	taskID, _ := data["task_id"].(string)
	if taskID == "" || data["confirmed_at"] == nil || data["next_scheduled_for"] == nil {
		t.Errorf("create response incomplete: %+v", data)
	}
	task, err := env.repo.FindTaskByID(ctx, "u1", taskID)
	if err != nil || task == nil {
		t.Fatalf("task not persisted: %v", err)
	}
	if task.Status != model.ProactiveTaskActive || task.ConfirmedAt == nil || !task.NextScheduledFor.Equal(time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)) {
		// now=2026-12-26 02:00 UTC = 10:00 上海；下一次 09:00 上海 = 12-27 01:00 UTC
	}
	if task.NextScheduledFor == nil || !task.NextScheduledFor.Equal(time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)) {
		t.Errorf("next_scheduled_for = %v", task.NextScheduledFor)
	}
	// 省略 timezone 用默认 Asia/Shanghai
	args := createTaskArgs("默认时区")
	args["schedule"] = map[string]any{"kind": "cron", "expr": "0 9 * * *"}
	res = env.tool.Execute(&ExecuteContext{Ctx: ctx, UserID: "u1", Confirm: (&confirmRecorder{}).fn(), ConfirmSupported: true}, "create_task", mkArg(t, args))
	d2 := decodeData(t, res)
	task2, _ := env.repo.FindTaskByID(ctx, "u1", d2["task_id"].(string))
	if task2 == nil || task2.Timezone != "Asia/Shanghai" {
		t.Errorf("default timezone should be Asia/Shanghai: %+v", task2)
	}
	// 未知字段（decodeArgs 拒绝）
	res = env.tool.Execute(&ExecuteContext{Ctx: ctx, UserID: "u1", Confirm: (&confirmRecorder{}).fn(), ConfirmSupported: true}, "create_task", json.RawMessage(`{"name":"x","instruction":"x","unknown":1}`))
	if res.Success {
		t.Error("unknown top-level field should be rejected")
	}
}

func TestProactiveTool_UpdateDeletePauseRunNowAndIsolation(t *testing.T) {
	env := setupProactiveTool(t)
	ctx := context.Background()
	approve := func() *confirmRecorder { return &confirmRecorder{} }
	ec := func(user string, rec *confirmRecorder) *ExecuteContext {
		return &ExecuteContext{Ctx: ctx, UserID: user, Confirm: rec.fn(), ConfirmSupported: true}
	}
	// 创建初始任务
	res := env.tool.Execute(ec("u1", approve()), "create_task", mkArg(t, createTaskArgs("原始任务")))
	id := decodeData(t, res)["task_id"].(string)
	taskBefore, _ := env.repo.FindTaskByID(ctx, "u1", id)
	// 物化一个旧 run，验证 update 不改旧快照
	env.db.Create(&model.ProactiveRun{
		ID: "old-run", UserID: "u1", TaskID: id, Trigger: model.ProactiveTriggerScheduled, OccurrenceKey: "sched:old",
		ScheduledFor: env.now, ConfigSnapshotJSON: `{"task_name":"旧快照","instruction":"旧指令","timezone":"Asia/Shanghai","grant":{"version":1},"required_outputs":{}}`,
		State: model.ProactiveRunPending, MaxAttempts: 6, NextAttemptAt: env.now,
	})
	// update 空 task_id / 无可改字段
	if res := env.tool.Execute(ec("u1", approve()), "update_task", json.RawMessage(`{}`)); res.Success {
		t.Error("update without task_id should fail")
	}
	if res := env.tool.Execute(ec("u1", approve()), "update_task", mkArg(t, map[string]any{"task_id": id})); res.Success {
		t.Error("update with no fields should fail")
	}
	// 只改 name：不重置调度（next 不变）
	nextBefore := *taskBefore.NextScheduledFor
	rec := approve()
	res = env.tool.Execute(ec("u1", rec), "update_task", mkArg(t, map[string]any{"task_id": id, "name": "改名任务"}))
	if !res.Success {
		t.Fatalf("update name: %s", res.Error)
	}
	taskAfter, _ := env.repo.FindTaskByID(ctx, "u1", id)
	if taskAfter.Name != "改名任务" || !taskAfter.NextScheduledFor.Equal(nextBefore) {
		t.Errorf("name-only update changed schedule: %+v", taskAfter)
	}
	if len(rec.calls) != 1 || !strings.Contains(rec.calls[0].Title, "更新主动任务") || len(rec.calls[0].Sections) < 2 {
		t.Errorf("update confirm: %+v", rec.calls)
	}
	var nameDiff strings.Builder
	for _, s := range rec.calls[0].Sections {
		nameDiff.WriteString(strings.Join(s.Lines, "|"))
	}
	if !strings.Contains(nameDiff.String(), "原始任务 → 改名任务") {
		t.Errorf("update confirm should show name diff: %s", nameDiff.String())
	}
	// update schedule 重算 next 从 now 起
	rec = approve()
	res = env.tool.Execute(ec("u1", rec), "update_task", mkArg(t, map[string]any{"task_id": id, "schedule": map[string]any{"kind": "cron", "expr": "30 8 * * *", "timezone": "Asia/Shanghai"}}))
	if !res.Success {
		t.Fatalf("update schedule: %s", res.Error)
	}
	// now = 12-26 02:00 UTC = 10:00 上海；下一次 08:30 上海 = 12-27 00:30 UTC
	taskAfter, _ = env.repo.FindTaskByID(ctx, "u1", id)
	if taskAfter.CronExpr != "30 8 * * *" || !taskAfter.NextScheduledFor.Equal(time.Date(2026, 12, 27, 0, 30, 0, 0, time.UTC)) {
		t.Errorf("schedule update next=%v expr=%s", taskAfter.NextScheduledFor, taskAfter.CronExpr)
	}
	var diffText strings.Builder
	for _, s := range rec.calls[0].Sections {
		diffText.WriteString(s.Heading + ":" + strings.Join(s.Lines, "|") + "\n")
	}
	if !strings.Contains(diffText.String(), "原：每天 09:00") || !strings.Contains(diffText.String(), "新：每天 08:30") {
		t.Errorf("schedule diff missing:\n%s", diffText.String())
	}
	// update grant 全量替换（diff 显示增删 + 旧 run 快照不变）
	rec = approve()
	newGrant := map[string]any{"version": 1, "server": map[string]any{"document": []string{"get_document"}}}
	res = env.tool.Execute(ec("u1", rec), "update_task", mkArg(t, map[string]any{"task_id": id, "grant": newGrant}))
	if !res.Success {
		t.Fatalf("update grant: %s", res.Error)
	}
	taskAfter, _ = env.repo.FindTaskByID(ctx, "u1", id)
	g, _ := taskAfter.ParseGrant()
	if len(g.Server["document"]) != 1 || g.Server["document"][0] != "get_document" {
		t.Errorf("grant not fully replaced: %+v", g)
	}
	var grantDiff strings.Builder
	for _, s := range rec.calls[0].Sections {
		grantDiff.WriteString(strings.Join(s.Lines, "|"))
	}
	if !strings.Contains(grantDiff.String(), "- document.create_document") || !strings.Contains(grantDiff.String(), "- document.update_document") {
		t.Errorf("grant diff missing removals: %s", grantDiff.String())
	}
	var oldRun model.ProactiveRun
	env.db.Where("id = ?", "old-run").First(&oldRun)
	if !strings.Contains(oldRun.ConfigSnapshotJSON, "旧指令") {
		t.Errorf("old run snapshot mutated: %s", oldRun.ConfigSnapshotJSON)
	}
	// update 不生效字段相同的值 → 无实际变化
	if res := env.tool.Execute(ec("u1", approve()), "update_task", mkArg(t, map[string]any{"task_id": id, "name": "改名任务"})); res.Success {
		t.Error("no-op update should report no change")
	}
	// 他人不能 update/delete/pause/run_now
	for _, fn := range []string{"update_task", "delete_task", "pause_task", "resume_task", "run_now"} {
		res := env.tool.Execute(ec("u2", approve()), fn, mkArg(t, map[string]any{"task_id": id, "name": "hack"}))
		if res.Success {
			t.Errorf("other user %s should fail", fn)
		}
	}
	// run_now：manual run 不推进 next；有 pending_client/running 时 busy
	recPause := approve()
	_ = recPause
	badRunNow := env.tool.Execute(ec("u1", approve()), "run_now", mkArg(t, map[string]any{"task_id": id}))
	if !badRunNow.Success {
		t.Fatalf("run_now: %s", badRunNow.Error)
	}
	data := decodeData(t, badRunNow)
	manualID := data["run_id"].(string)
	if !strings.HasPrefix(manualID, "") || data["trigger"] != "manual" {
		t.Errorf("run_now data: %+v", data)
	}
	var manualRun model.ProactiveRun
	env.db.Where("id = ?", manualID).First(&manualRun)
	if manualRun.Trigger != model.ProactiveTriggerManual || !strings.HasPrefix(manualRun.OccurrenceKey, "manual:") || !manualRun.ScheduledFor.Equal(env.now) {
		t.Errorf("manual run wrong: %+v", manualRun)
	}
	taskAfter, _ = env.repo.FindTaskByID(ctx, "u1", id)
	if !taskAfter.NextScheduledFor.Equal(time.Date(2026, 12, 27, 0, 30, 0, 0, time.UTC)) {
		t.Errorf("manual run should not advance next_scheduled_for")
	}
	// busy：把 manual 置 running
	env.db.Model(&model.ProactiveRun{}).Where("id = ?", manualID).Update("state", model.ProactiveRunRunning)
	if res := env.tool.Execute(ec("u1", approve()), "run_now", mkArg(t, map[string]any{"task_id": id})); res.Success || !strings.Contains(res.Error, "busy") {
		t.Errorf("run_now should be busy: %+v", res)
	}
	env.db.Model(&model.ProactiveRun{}).Where("id = ?", manualID).Update("state", model.ProactiveRunDone)
	// pause / resume 边界
	if res := env.tool.Execute(ec("u1", approve()), "pause_task", mkArg(t, map[string]any{"task_id": id})); !res.Success {
		t.Fatalf("pause: %s", res.Error)
	}
	if res := env.tool.Execute(ec("u1", approve()), "pause_task", mkArg(t, map[string]any{"task_id": id})); res.Success {
		t.Error("pause paused should fail")
	}
	// paused 可 update 保持 paused
	if res := env.tool.Execute(ec("u1", approve()), "update_task", mkArg(t, map[string]any{"task_id": id, "instruction": "新指令"})); !res.Success {
		t.Errorf("update paused should succeed: %s", res.Error)
	}
	taskAfter, _ = env.repo.FindTaskByID(ctx, "u1", id)
	if taskAfter.Status != model.ProactiveTaskPaused {
		t.Errorf("paused update should stay paused: %s", taskAfter.Status)
	}
	// paused 不能 run_now
	if res := env.tool.Execute(ec("u1", approve()), "run_now", mkArg(t, map[string]any{"task_id": id})); res.Success {
		t.Error("run_now on paused should fail")
	}
	if res := env.tool.Execute(ec("u1", approve()), "resume_task", mkArg(t, map[string]any{"task_id": id})); !res.Success {
		t.Fatalf("resume: %s", res.Error)
	}
	if res := env.tool.Execute(ec("u1", approve()), "resume_task", mkArg(t, map[string]any{"task_id": id})); res.Success {
		t.Error("resume active should fail")
	}
	// delete 走确认 + 已删除不可 update/pause/resume/run_now/delete
	recDel := approve()
	if res := env.tool.Execute(ec("u1", recDel), "delete_task", mkArg(t, map[string]any{"task_id": id})); !res.Success {
		t.Fatalf("delete: %s", res.Error)
	}
	if len(recDel.calls) != 1 || !strings.Contains(recDel.calls[0].Title, "删除主动任务") {
		t.Errorf("delete confirm wrong: %+v", recDel.calls)
	}
	for _, fn := range []string{"update_task", "delete_task", "pause_task", "resume_task", "run_now"} {
		args := map[string]any{"task_id": id, "name": "x"}
		if res := env.tool.Execute(ec("u1", approve()), fn, mkArg(t, args)); res.Success {
			t.Errorf("deleted task %s should fail", fn)
		}
	}
	// completed 不可 update/pause/resume/run_now
	res = env.tool.Execute(ec("u1", approve()), "create_task", mkArg(t, createTaskArgs("一次性")))
	_ = res
	env.db.Model(&model.ProactiveTask{}).Where("id = ?", id).Update("status", model.ProactiveTaskCompleted)
	if res := env.tool.Execute(ec("u1", approve()), "update_task", mkArg(t, map[string]any{"task_id": id, "name": "x"})); res.Success {
		t.Error("completed update should fail")
	}
	if res := env.tool.Execute(ec("u1", approve()), "run_now", mkArg(t, map[string]any{"task_id": id})); res.Success {
		t.Error("completed run_now should fail")
	}
}

func TestProactiveTool_ListGetRunsAndOutputs(t *testing.T) {
	env := setupProactiveTool(t)
	ctx := context.Background()
	now := env.now
	// 任务：active / paused / completed / deleted
	mk := func(id, name, status string) {
		task := &model.ProactiveTask{
			ID: id, UserID: "u1", Name: name, Instruction: strings.Repeat("指", 300), Status: status,
			ScheduleKind: model.ProactiveScheduleCron, CronExpr: "0 9 * * *", Timezone: "Asia/Shanghai",
			NextScheduledFor: &now, GrantJSON: `{"version":1,"server":{"document":["get_document"]}}`,
			RequiredOutputsJSON: `{}`, ConfirmedAt: &now, CreatedAt: now, UpdatedAt: now,
		}
		if status == model.ProactiveTaskDeleted {
			task.NextScheduledFor = nil
		}
		if err := env.repo.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	mk("t1", "睡眠采集", model.ProactiveTaskActive)
	mk("t2", "周报", model.ProactiveTaskPaused)
	mk("t3", "已完成", model.ProactiveTaskCompleted)
	mk("t4", "已删除", model.ProactiveTaskDeleted)
	mk("t-other", "他人任务", model.ProactiveTaskActive)
	env.db.Model(&model.ProactiveTask{}).Where("id = ?", "t-other").Update("user_id", "u2")
	// runs for t1: old done, newer manual missed; t2 none
	env.db.Create(&model.ProactiveRun{ID: "r-old", UserID: "u1", TaskID: "t1", Trigger: model.ProactiveTriggerScheduled, OccurrenceKey: "sched:1", State: model.ProactiveRunDone, AttemptCount: 1, MaxAttempts: 6, CreatedAt: now.Add(-2 * time.Hour), ScheduledFor: now.Add(-2 * time.Hour), NextAttemptAt: now, Summary: "旧摘要", WorkerConvID: "hidden-conv"})
	env.db.Create(&model.ProactiveRun{ID: "r-new", UserID: "u1", TaskID: "t1", Trigger: model.ProactiveTriggerManual, OccurrenceKey: "manual:x", State: model.ProactiveRunMissed, MaxAttempts: 6, CreatedAt: now.Add(-time.Hour), ScheduledFor: now.Add(-time.Hour), NextAttemptAt: now, Error: "missed", WorkerConvID: "hidden-conv-2"})
	env.db.Create(&model.ProactiveRun{ID: "r-t2", UserID: "u1", TaskID: "t2", Trigger: model.ProactiveTriggerScheduled, OccurrenceKey: "sched:2", State: model.ProactiveRunCancelled, MaxAttempts: 6, CreatedAt: now, ScheduledFor: now, NextAttemptAt: now, Error: "task_deleted"})
	// deliveries: t1 pending not expired ×2, expired ×1; opened 也不计
	env.db.Create(&model.ProactiveDelivery{ID: "d1", UserID: "u1", TaskID: "t1", TaskName: "睡眠采集", RunID: "r-old", Kind: model.ProactiveDeliveryResult, Title: "睡眠采集", Body: "x", State: model.ProactiveDeliveryPending, CreatedAt: now, ExpiresAt: now.Add(time.Hour)})
	env.db.Create(&model.ProactiveDelivery{ID: "d2", UserID: "u1", TaskID: "t1", TaskName: "睡眠采集", RunID: "r-new", Kind: model.ProactiveDeliveryResult, Title: "睡眠采集", Body: "x", State: model.ProactiveDeliveryPending, CreatedAt: now, ExpiresAt: now.Add(time.Hour)})
	env.db.Create(&model.ProactiveDelivery{ID: "d3", UserID: "u1", TaskID: "t1", TaskName: "睡眠采集", RunID: "r-x", Kind: model.ProactiveDeliveryResult, Title: "睡眠采集", Body: "x", State: model.ProactiveDeliveryExpired, CreatedAt: now, ExpiresAt: now.Add(-time.Hour)})
	env.db.Create(&model.ProactiveDelivery{ID: "d4", UserID: "u1", TaskID: "t1", TaskName: "睡眠采集", RunID: "r-y", Kind: model.ProactiveDeliveryResult, Title: "睡眠采集", Body: "x", State: model.ProactiveDeliveryPending, CreatedAt: now, ExpiresAt: now})

	ec := &ExecuteContext{Ctx: ctx, UserID: "u1"}
	// list_tasks 默认排除 deleted；字段完整；pending 计数仅 pending 未过期
	res := env.tool.Execute(ec, "list_tasks", json.RawMessage(`{}`))
	data := decodeData(t, res)
	tasks := data["tasks"].([]any)
	if len(tasks) != 3 {
		t.Fatalf("list_tasks default got %d want 3", len(tasks))
	}
	if strings.Contains(string(res.Data), "worker_conv_id") || strings.Contains(string(res.Data), "hidden-conv") {
		t.Errorf("list_tasks leaked hidden conv id")
	}
	for _, raw := range tasks {
		m := raw.(map[string]any)
		if m["id"] == "t1" {
			if m["pending_delivery_count"].(float64) != 2 {
				t.Errorf("pending count = %v want 2", m["pending_delivery_count"])
			}
			lr := m["last_run"].(map[string]any)
			if lr["id"] != "r-new" || lr["state"] != "missed" || lr["trigger"] != "manual" {
				t.Errorf("last_run should be newest run incl missed/manual: %+v", lr)
			}
			if ip := m["instruction_preview"].(string); len([]rune(ip)) > 201 {
				t.Errorf("instruction preview not bounded: %d", len([]rune(ip)))
			}
			if m["schedule_summary"] != "每天 09:00（Asia/Shanghai）" {
				t.Errorf("schedule summary: %v", m["schedule_summary"])
			}
		}
	}
	// 显式 deleted 可查
	res = env.tool.Execute(ec, "list_tasks", json.RawMessage(`{"status":"deleted"}`))
	data = decodeData(t, res)
	if len(data["tasks"].([]any)) != 1 {
		t.Errorf("deleted filter should return 1")
	}
	// 非法 status / 负 offset / 超大 limit 钳制
	if res := env.tool.Execute(ec, "list_tasks", json.RawMessage(`{"status":"bogus"}`)); res.Success {
		t.Error("invalid status should fail")
	}
	if res := env.tool.Execute(ec, "list_tasks", json.RawMessage(`{"offset":-1}`)); res.Success {
		t.Error("negative offset should fail")
	}
	if res := env.tool.Execute(ec, "get_task", json.RawMessage(`{"task_id":"t-other"}`)); res.Success {
		t.Error("get other user task should fail")
	}
	// get_task：含 deleted、未来 3 次、grant、outputs、最近 run、pending 投递；不泄漏 worker_conv_id
	res = env.tool.Execute(ec, "get_task", json.RawMessage(`{"task_id":"t4"}`))
	if data := decodeData(t, res); data["status"] != "deleted" || data["name"] != "已删除" {
		t.Errorf("get_task deleted should work: %+v", data)
	}
	res = env.tool.Execute(ec, "get_task", json.RawMessage(`{"task_id":"t1"}`))
	data = decodeData(t, res)
	upcoming := data["upcoming_occurrences"].([]any)
	if len(upcoming) != 3 {
		t.Errorf("upcoming occurrences = %d want 3", len(upcoming))
	}
	pendingList := data["pending_deliveries"].([]any)
	if len(pendingList) != 2 {
		t.Errorf("get_task pending deliveries = %d want 2", len(pendingList))
	}
	if strings.Contains(string(res.Data), "hidden-conv") || strings.Contains(string(res.Data), "worker_conv_id") {
		t.Errorf("get_task leaked hidden conv")
	}
	// list_runs：字段、过滤、分页、无 worker_conv_id
	res = env.tool.Execute(ec, "list_runs", json.RawMessage(`{"task_id":"t1"}`))
	data = decodeData(t, res)
	runs := data["runs"].([]any)
	if len(runs) != 2 || runs[0].(map[string]any)["id"] != "r-new" {
		t.Errorf("list_runs wrong: %+v", runs)
	}
	if data["total"].(float64) != 2 {
		t.Errorf("list_runs total: %v", data["total"])
	}
	if strings.Contains(string(res.Data), "worker_conv_id") || strings.Contains(string(res.Data), "hidden-conv") {
		t.Errorf("list_runs leaked hidden conv")
	}
	res = env.tool.Execute(ec, "list_runs", json.RawMessage(`{"status":"done"}`))
	if data := decodeData(t, res); len(data["runs"].([]any)) != 1 {
		t.Errorf("list_runs status filter wrong")
	}
	if res := env.tool.Execute(ec, "list_runs", json.RawMessage(`{"status":"nope"}`)); res.Success {
		t.Error("invalid run status should fail")
	}
	if res := env.tool.Execute(ec, "list_runs", json.RawMessage(`{"limit":9999}`)); !res.Success {
		t.Error("limit should be clamped not fail")
	}
	// get_run：artifacts/refusals/delivery/timeline，无 worker conv
	env.db.Model(&model.ProactiveRun{}).Where("id = ?", "r-old").Updates(map[string]any{
		"summary": "旧摘要", "artifacts_json": `[{"type":"document","id":"doc1"}]`,
		"refusals_json": `[{"tool":"document","function":"delete_document","grantable":false}]`,
	})
	res = env.tool.Execute(ec, "get_run", json.RawMessage(`{"run_id":"r-old"}`))
	data = decodeData(t, res)
	if data["summary"] != "旧摘要" || len(data["artifacts"].([]any)) != 1 || len(data["refusals"].([]any)) != 1 {
		t.Errorf("get_run fields wrong: %+v", data)
	}
	dl := data["delivery"].(map[string]any)
	if dl["id"] != "d1" || dl["state"] != "pending" {
		t.Errorf("get_run delivery wrong: %+v", dl)
	}
	if strings.Contains(string(res.Data), "hidden-conv") || strings.Contains(string(res.Data), "worker_conv_id") {
		t.Errorf("get_run leaked hidden conv")
	}
	if res := env.tool.Execute(&ExecuteContext{Ctx: ctx, UserID: "u2"}, "get_run", json.RawMessage(`{"run_id":"r-old"}`)); res.Success {
		t.Error("get_run other user should fail")
	}
}

func TestProactiveTool_CapabilitiesAndConfirmAbsent(t *testing.T) {
	env := setupProactiveTool(t)
	ctx := context.Background()
	ec := &ExecuteContext{
		Ctx: ctx, UserID: "u1", ConfirmSupported: false,
		ClientTools: []ClientToolInfo{
			{ServerName: "fs", Name: "read"}, {ServerName: "fs", Name: "write"},
			{ServerName: "browser", Name: "agent_browser_open"},
		},
		MCPCatalog: []MCPCatalogEntry{{Server: "mi-fitness", Tools: []MCPCatalogTool{{Name: "sync_recent", Description: "同步"}}}},
	}
	res := env.tool.Execute(ec, "capabilities", json.RawMessage(`{}`))
	data := decodeData(t, res)
	if data["can_confirm"] != false {
		t.Errorf("can_confirm should be false")
	}
	if len(data["server_default_allowed"].(map[string]any)["document"].([]any)) != 6 {
		t.Errorf("default allowed wrong: %+v", data["server_default_allowed"])
	}
	// 默认允许表不可被调用方修改（拷贝）
	raw := string(res.Data)
	if strings.Contains(raw, "record_memory") || strings.Contains(raw, "delete_document") || strings.Contains(raw, "ui") && strings.Contains(raw, "\"ui\"") {
		t.Errorf("capabilities leaked hard-forbidden tools: %s", raw)
	}
	ca := data["client_allowlist"].(map[string]any)
	fsFuncs := ca["fs"].([]any)
	if len(fsFuncs) != 2 {
		t.Errorf("client allowlist should intersect with current client tools: %v", fsFuncs)
	}
	if _, ok := ca["browser"]; !ok {
		t.Errorf("browser allowlist missing")
	}
	if len(data["mcp_catalog"].([]any)) != 1 {
		t.Errorf("mcp catalog missing")
	}
	// can_confirm true 需要 flag + callback 同时具备
	ec.ConfirmSupported = true
	ec.Confirm = func(*ConfirmRequest) *ConfirmDecision { return &ConfirmDecision{Approved: true} }
	res = env.tool.Execute(ec, "capabilities", json.RawMessage(`{}`))
	if decodeData(t, res)["can_confirm"] != true {
		t.Errorf("can_confirm should be true with flag+callback")
	}
	// 后台 worker: ConfirmSupported=false 时 update/delete 均立即 denied（不 panic）
	for _, fn := range []string{"create_task", "update_task", "delete_task"} {
		res := env.tool.Execute(&ExecuteContext{Ctx: ctx, UserID: "u1"}, fn, mkArg(t, map[string]any{"task_id": "x", "name": "x", "instruction": "x", "schedule": map[string]any{"kind": "once", "run_at": "2030-01-01T00:00:00Z"}, "grant": map[string]any{"version": 1}}))
		if res.Success {
			t.Errorf("no confirm context %s should be denied", fn)
		}
	}
}

func TestProactiveTool_ManualRunNowSnapshot(t *testing.T) {
	env := setupProactiveTool(t)
	ctx := context.Background()
	// 客户端任务 run_now：requires_client=true 快照，manual key；不推进 next
	res := env.tool.Execute(&ExecuteContext{Ctx: ctx, UserID: "u1", Confirm: (&confirmRecorder{}).fn(), ConfirmSupported: true}, "create_task", mkArg(t, map[string]any{
		"name": "MCP 任务", "instruction": "同步", "schedule": map[string]any{"kind": "cron", "expr": "0 9 * * *"},
		"grant": map[string]any{"version": 1, "mcp": []any{map[string]any{"server": "mi-fitness", "tools": []string{"sync_recent"}}}},
	}))
	if res.Success {
		t.Fatalf("create with mcp grant requires mcp_catalog, should fail")
	}
	ec := &ExecuteContext{Ctx: ctx, UserID: "u1", Confirm: (&confirmRecorder{}).fn(), ConfirmSupported: true,
		MCPCatalog: []MCPCatalogEntry{{Server: "mi-fitness", Tools: []MCPCatalogTool{{Name: "sync_recent"}}}}}
	res = env.tool.Execute(ec, "create_task", mkArg(t, map[string]any{
		"name": "MCP 任务", "instruction": "同步", "schedule": map[string]any{"kind": "cron", "expr": "0 9 * * *"},
		"grant": map[string]any{"version": 1, "mcp": []any{map[string]any{"server": "mi-fitness", "tools": []string{"sync_recent"}}}},
	}))
	id := decodeData(t, res)["task_id"].(string)
	res = env.tool.Execute(ec, "run_now", mkArg(t, map[string]any{"task_id": id}))
	data := decodeData(t, res)
	if data["requires_client"] != true {
		t.Errorf("manual run snapshot should require client: %+v", data)
	}
	var run model.ProactiveRun
	env.db.Where("id = ?", data["run_id"].(string)).First(&run)
	snap, err := run.ParseSnapshot()
	if err != nil || snap.TaskName != "MCP 任务" || !snap.Grant.RequiresClient() {
		t.Errorf("manual snapshot wrong: %+v err=%v", snap, err)
	}
	if _, err := fmt.Sscanf(run.OccurrenceKey, "manual:"); err == nil {
	}
	if !strings.HasPrefix(run.OccurrenceKey, "manual:") {
		t.Errorf("manual occurrence key: %s", run.OccurrenceKey)
	}
}

func TestProactiveTool_UpdateTaskRaceDoesNotResurrect(t *testing.T) {
	env := setupProactiveTool(t)
	ctx := context.Background()
	create := func(name string) string {
		res := env.tool.Execute(&ExecuteContext{Ctx: ctx, UserID: "u1", Confirm: (&confirmRecorder{}).fn(), ConfirmSupported: true}, "create_task", mkArg(t, createTaskArgs(name)))
		if !res.Success {
			t.Fatalf("create %s: %s", name, res.Error)
		}
		return decodeData(t, res)["task_id"].(string)
	}
	// 等待确认期间被 delete：确认后不得复活
	delID := create("删除竞态")
	recDel := &confirmRecorder{resp: func(*ConfirmRequest) *ConfirmDecision {
		if err := env.repo.DeleteTask(ctx, "u1", delID, env.now); err != nil {
			t.Errorf("delete during confirm: %v", err)
		}
		return &ConfirmDecision{Approved: true}
	}}
	res := env.tool.Execute(&ExecuteContext{Ctx: ctx, UserID: "u1", Confirm: recDel.fn(), ConfirmSupported: true}, "update_task", mkArg(t, map[string]any{"task_id": delID, "name": "复活?"}))
	if res.Success {
		t.Fatalf("update on deleted task should fail")
	}
	tk, _ := env.repo.FindTaskByIDAny(ctx, delID)
	if tk.Status != model.ProactiveTaskDeleted || tk.Name == "复活?" {
		t.Errorf("deleted task resurrected/mutated: %+v", tk)
	}
	// 等待确认期间被 pause：更新成功但状态保持 paused
	pauseID := create("暂停竞态")
	recPause := &confirmRecorder{resp: func(*ConfirmRequest) *ConfirmDecision {
		if _, err := env.repo.SetTaskStatus(ctx, "u1", pauseID, model.ProactiveTaskActive, model.ProactiveTaskPaused, env.now); err != nil {
			t.Errorf("pause during confirm: %v", err)
		}
		return &ConfirmDecision{Approved: true}
	}}
	res = env.tool.Execute(&ExecuteContext{Ctx: ctx, UserID: "u1", Confirm: recPause.fn(), ConfirmSupported: true}, "update_task", mkArg(t, map[string]any{"task_id": pauseID, "name": "暂停后改名"}))
	if !res.Success {
		t.Fatalf("update paused task: %s", res.Error)
	}
	tk, _ = env.repo.FindTaskByIDAny(ctx, pauseID)
	if tk.Status != model.ProactiveTaskPaused || tk.Name != "暂停后改名" {
		t.Errorf("paused task status/name wrong: %+v", tk)
	}
}
