package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"xhan-helper/internal/config"
	"xhan-helper/internal/model"
)

func setupReflectionRepo(t *testing.T) (*ProactiveRepo, *gorm.DB, func()) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "reflection.db")
	db, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Conversation{}, &model.Message{}, &model.ProactiveTask{}, &model.ProactiveRun{}, &model.ProactiveDelivery{}, &model.Event{}, &model.UserMemory{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	cleanup := func() {
		if sqlDB, err := db.DB(); err == nil && sqlDB != nil {
			_ = sqlDB.Close()
		}
	}
	return NewProactiveRepo(db), db, cleanup
}

func reflectionCfg() config.ProactiveReflectionConfig {
	return config.ProactiveReflectionConfig{
		ClientActiveMinutes: 30, IdleResetSeconds: 180, MinIntervalMinutes: 240,
		MaxEvaluationsPerDay: 2, MaxDeliveriesPerDay: 2, RunTimeoutSeconds: 600,
		MaxIterations: 60, MaxResearchSubagents: 2, ResearchMaxIterations: 8,
		ResearchTimeoutSeconds: 180, FollowUpSoftDays: 7, FollowUpHardDays: 30,
	}
}

func enableReflection(t *testing.T, repo *ProactiveRepo, userID string, now time.Time) *model.ProactiveTask {
	t.Helper()
	task, err := repo.SetReflectionEnabled(context.Background(), userID, true, now, "Asia/Shanghai", ReflectionInstruction, `{"version":1}`)
	if err != nil || task == nil {
		t.Fatalf("enable reflection: task=%+v err=%v", task, err)
	}
	return task
}

func reflectionSnapshotJSON(t *testing.T, taskName, tz string) string {
	t.Helper()
	snap := model.ProactiveConfigSnapshot{
		TaskName: taskName, Instruction: ReflectionInstruction, Timezone: tz,
		Grant: model.ProactiveGrant{Version: 1}, RequiredOutputs: model.ProactiveRequiredOutputs{},
		MaxAttempts: 1, Origin: model.ProactiveOriginReflection,
	}
	b, err := json.Marshal(&snap)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestReflectionEnsureConcurrentAndToggleCleanup(t *testing.T) {
	repo, db, cleanup := setupReflectionRepo(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
	// 首次并发 enable：唯一冲突被吸收，全部返回同一任务、仅 1 行
	const n = 6
	var wg sync.WaitGroup
	start := make(chan struct{})
	tasks := make([]*model.ProactiveTask, n)
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			tasks[i], errs[i] = repo.SetReflectionEnabled(ctx, "u1", true, now, "Asia/Shanghai", ReflectionInstruction, `{"version":1}`)
		}(i)
	}
	close(start)
	wg.Wait()
	var taskID string
	for i := 0; i < n; i++ {
		if errs[i] != nil || tasks[i] == nil {
			t.Fatalf("enable[%d] err=%v task=%+v", i, errs[i], tasks[i])
		}
		if i == 0 {
			taskID = tasks[i].ID
		} else if tasks[i].ID != taskID {
			t.Errorf("concurrent ensure returned different ids: %s vs %s", tasks[i].ID, taskID)
		}
	}
	var tasksRows []model.ProactiveTask
	db.Where("user_id = ? AND origin = ?", "u1", model.ProactiveOriginReflection).Find(&tasksRows)
	if len(tasksRows) != 1 {
		t.Fatalf("want 1 reflection task row, got %d", len(tasksRows))
	}
	task := tasksRows[0]
	if task.Name != "主动发现" || task.Status != model.ProactiveTaskActive || task.Origin != model.ProactiveOriginReflection ||
		task.TriggerKind != model.ProactiveTriggerKindClientActive || task.SystemKey == nil || *task.SystemKey != "reflection:u1" || task.ConfirmedAt == nil {
		t.Fatalf("hidden task fields wrong: %+v", task)
	}
	// 重复 enable 幂等同一 ID
	again, err := repo.SetReflectionEnabled(ctx, "u1", true, now.Add(time.Minute), "Asia/Shanghai", ReflectionInstruction, `{"version":1}`)
	if err != nil || again == nil || again.ID != taskID {
		t.Fatalf("re-enable not idempotent: %+v err=%v", again, err)
	}

	// 普通任务 + 其 running/pending 投递不受 reflection disable 影响
	ordinary := &model.ProactiveTask{ID: "ord-1", UserID: "u1", Name: "普通", Instruction: "x", Status: model.ProactiveTaskActive, Origin: model.ProactiveOriginUser, TriggerKind: model.ProactiveTriggerKindSchedule, ScheduleKind: model.ProactiveScheduleCron, Timezone: "Asia/Shanghai", GrantJSON: "{}", RequiredOutputsJSON: "{}"}
	if err := db.Create(ordinary).Error; err != nil {
		t.Fatal(err)
	}
	// reflection runs：pending / pending_client / running / done
	states := []string{model.ProactiveRunPending, model.ProactiveRunPendingClient, model.ProactiveRunRunning, model.ProactiveRunDone}
	for i, st := range states {
		run := &model.ProactiveRun{ID: fmt.Sprintf("rr-%d", i), UserID: "u1", TaskID: taskID, Trigger: model.ProactiveTriggerReflection,
			OccurrenceKey: fmt.Sprintf("reflection:rr-%d", i), ScheduledFor: now, ConfigSnapshotJSON: reflectionSnapshotJSON(t, "主动发现", "Asia/Shanghai"),
			RequiresClient: true, State: st, MaxAttempts: 1, NextAttemptAt: now, CreatedAt: now, UpdatedAt: now}
		if err := db.Create(run).Error; err != nil {
			t.Fatal(err)
		}
	}
	ordRun := &model.ProactiveRun{ID: "ord-run", UserID: "u1", TaskID: ordinary.ID, Trigger: model.ProactiveTriggerManual, OccurrenceKey: "manual:1", ScheduledFor: now, ConfigSnapshotJSON: `{"task_name":"普通","instruction":"x","timezone":"Asia/Shanghai","grant":{"version":1},"required_outputs":{}}`, State: model.ProactiveRunPendingClient, MaxAttempts: 6, NextAttemptAt: now, CreatedAt: now, UpdatedAt: now}
	if err := db.Create(ordRun).Error; err != nil {
		t.Fatal(err)
	}
	refPending := &model.ProactiveDelivery{ID: "d-pending", UserID: "u1", TaskID: taskID, TaskName: "主动发现", RunID: "rr-1", Kind: model.ProactiveDeliveryResult, Title: "T", Body: "B", State: model.ProactiveDeliveryPending, CreatedAt: now, ExpiresAt: now.Add(7 * 24 * time.Hour)}
	refOpened := &model.ProactiveDelivery{ID: "d-opened", UserID: "u1", TaskID: taskID, TaskName: "主动发现", RunID: "rr-2", Kind: model.ProactiveDeliveryResult, Title: "T", Body: "B", State: model.ProactiveDeliveryOpened, ConversationID: "c1", CreatedAt: now, ExpiresAt: now.Add(7 * 24 * time.Hour)}
	ordDelivery := &model.ProactiveDelivery{ID: "d-ord", UserID: "u1", TaskID: ordinary.ID, TaskName: "普通", RunID: "ord-run", Kind: model.ProactiveDeliveryResult, Title: "T", Body: "B", State: model.ProactiveDeliveryPending, CreatedAt: now, ExpiresAt: now.Add(7 * 24 * time.Hour)}
	for _, d := range []*model.ProactiveDelivery{refPending, refOpened, ordDelivery} {
		if err := db.Create(d).Error; err != nil {
			t.Fatal(err)
		}
	}
	offAt := now.Add(2 * time.Minute)
	off, err := repo.SetReflectionEnabled(ctx, "u1", false, offAt, "Asia/Shanghai", ReflectionInstruction, `{"version":1}`)
	if err != nil || off == nil || off.Status != model.ProactiveTaskPaused {
		t.Fatalf("disable failed: %+v err=%v", off, err)
	}
	getRun := func(id string) model.ProactiveRun {
		var r model.ProactiveRun
		db.Where("id = ?", id).First(&r)
		return r
	}
	if r := getRun("rr-0"); r.State != model.ProactiveRunCancelled || r.Error != "reflection_disabled" || r.FinishedAt == nil {
		t.Errorf("pending reflection run not cancelled: %+v", r)
	}
	if r := getRun("rr-1"); r.State != model.ProactiveRunCancelled {
		t.Errorf("pending_client reflection run not cancelled: %+v", r)
	}
	if r := getRun("rr-2"); r.State != model.ProactiveRunRunning {
		t.Errorf("running reflection run must not be interrupted: %+v", r)
	}
	if r := getRun("ord-run"); r.State != model.ProactiveRunPendingClient {
		t.Errorf("ordinary run changed: %+v", r)
	}
	loadDelivery := func(id string) model.ProactiveDelivery {
		var d model.ProactiveDelivery
		db.Where("id = ?", id).First(&d)
		return d
	}
	if d := loadDelivery("d-pending"); d.State != model.ProactiveDeliveryDismissed {
		t.Errorf("pending reflection delivery should be dismissed, got %s", d.State)
	}
	if d := loadDelivery("d-opened"); d.State != model.ProactiveDeliveryOpened {
		t.Errorf("opened reflection delivery should be kept, got %s", d.State)
	}
	if d := loadDelivery("d-ord"); d.State != model.ProactiveDeliveryPending {
		t.Errorf("ordinary delivery changed: %+v", d)
	}
	// 再次 disable 幂等；re-enable 激活同一行，不新建
	if off2, err := repo.SetReflectionEnabled(ctx, "u1", false, offAt.Add(time.Minute), "Asia/Shanghai", ReflectionInstruction, `{"version":1}`); err != nil || off2 == nil || off2.ID != taskID || off2.Status != model.ProactiveTaskPaused {
		t.Errorf("second disable not idempotent: %+v err=%v", off2, err)
	}
	// 不存在任务的 disable 返回 nil 不报错
	if none, err := repo.SetReflectionEnabled(ctx, "nobody", false, now, "Asia/Shanghai", ReflectionInstruction, `{"version":1}`); err != nil || none != nil {
		t.Errorf("disable without task: %+v err=%v", none, err)
	}
	on, err := repo.SetReflectionEnabled(ctx, "u1", true, now.Add(3*time.Minute), "Asia/Shanghai", ReflectionInstruction, `{"version":1}`)
	if err != nil || on == nil || on.ID != taskID || on.Status != model.ProactiveTaskActive || on.ConfirmedAt == nil || !on.ConfirmedAt.Equal(now.Add(3*time.Minute)) {
		t.Errorf("re-enable should activate same task and update confirmed_at: %+v err=%v", on, err)
	}
	var count int64
	db.Model(&model.ProactiveTask{}).Where("origin = ? AND user_id = ?", model.ProactiveOriginReflection, "u1").Count(&count)
	if count != 1 {
		t.Errorf("re-enable created new task rows: %d", count)
	}
	if ft, err := repo.FindReflectionTask(ctx, "missing"); err != nil || ft != nil {
		t.Errorf("missing reflection task should be nil: %+v err=%v", ft, err)
	}
}

func TestReflectionRunIfEligiblePolicyAndConcurrency(t *testing.T) {
	repo, db, cleanup := setupReflectionRepo(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
	cfg := reflectionCfg()
	// 未开启 → disabled
	if run, _, reason, err := repo.CreateReflectionRunIfEligible(ctx, "u1", now, cfg); err != nil || run != nil || reason != "disabled" {
		t.Fatalf("disabled: run=%+v reason=%s err=%v", run, reason, err)
	}
	task := enableReflection(t, repo, "u1", now)
	run, next, reason, err := repo.CreateReflectionRunIfEligible(ctx, "u1", now, cfg)
	if err != nil || reason != "accepted" || run == nil || next == nil || !next.Equal(now.Add(240*time.Minute)) {
		t.Fatalf("accepted wrong: run=%+v next=%v reason=%s err=%v", run, next, reason, err)
	}
	if run.Trigger != model.ProactiveTriggerReflection || run.State != model.ProactiveRunPendingClient || !run.RequiresClient ||
		run.AttemptCount != 0 || run.MaxAttempts != 1 || !run.ScheduledFor.Equal(now) || !run.NextAttemptAt.Equal(now) ||
		run.OccurrenceKey != "reflection:"+run.ID {
		t.Errorf("created run fields wrong: %+v", run)
	}
	snap, err := run.ParseSnapshot()
	if err != nil || snap.Origin != model.ProactiveOriginReflection || snap.TaskName != "主动发现" || snap.MaxAttempts != 1 {
		t.Errorf("snapshot wrong: %+v err=%v", snap, err)
	}
	// 活跃 run → busy
	if r, _, reason, err := repo.CreateReflectionRunIfEligible(ctx, "u1", now.Add(time.Minute), cfg); err != nil || r != nil || reason != "busy" {
		t.Errorf("busy: run=%+v reason=%s err=%v", r, reason, err)
	}
	// 把第一条改成 done（终态），仍在冷却
	db.Model(&model.ProactiveRun{}).Where("id = ?", run.ID).Updates(map[string]any{"state": model.ProactiveRunDone, "finished_at": now})
	coolAt := now.Add(10 * time.Minute)
	if r, nextAt, reason, err := repo.CreateReflectionRunIfEligible(ctx, "u1", coolAt, cfg); err != nil || r != nil || reason != "cooldown" || nextAt == nil || !nextAt.Equal(now.Add(240*time.Minute)) {
		t.Errorf("cooldown wrong: run=%+v next=%v reason=%s err=%v", r, nextAt, reason, err)
	}
	// 恰等冷却边界 → accepted（第 2 次当日评估）
	boundary := now.Add(240 * time.Minute)
	run2, _, reason, err := repo.CreateReflectionRunIfEligible(ctx, "u1", boundary, cfg)
	if err != nil || reason != "accepted" || run2 == nil {
		t.Fatalf("cooldown boundary should accept: run=%+v reason=%s err=%v", run2, reason, err)
	}
	// 第 2 次终态 silent 仍计入每日评估；第 3 次同日 → daily_limit
	db.Model(&model.ProactiveRun{}).Where("id = ?", run2.ID).Updates(map[string]any{"state": model.ProactiveRunSilent, "finished_at": boundary.Add(time.Minute)})
	thirdAt := boundary.Add(241 * time.Minute)
	if r, nextAt, reason, err := repo.CreateReflectionRunIfEligible(ctx, "u1", thirdAt, cfg); err != nil || r != nil || reason != "daily_limit" || nextAt == nil {
		t.Errorf("daily limit wrong: run=%+v next=%v reason=%s err=%v", r, nextAt, reason, err)
	}
	// 只查询当前用户的隐藏任务（跨用户隔离）
	if r, _, reason, err := repo.CreateReflectionRunIfEligible(ctx, "u2", now, cfg); err != nil || r != nil || reason != "disabled" {
		t.Errorf("cross user should disabled: run=%+v reason=%s err=%v", r, reason, err)
	}

	// 并发 eligible 只成功 1 次
	enableReflection(t, repo, "u3", now)
	conCfg := cfg
	conCfg.MinIntervalMinutes = 0
	var wg sync.WaitGroup
	start := make(chan struct{})
	reasons := make([]string, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, _, reasons[i], _ = repo.CreateReflectionRunIfEligible(ctx, "u3", now, conCfg)
		}(i)
	}
	close(start)
	wg.Wait()
	okCount := 0
	for _, r := range reasons {
		if r == "accepted" {
			okCount++
		}
	}
	if okCount != 1 {
		t.Errorf("concurrent eligible accepted count=%d reasons=%v", okCount, reasons)
	}
	var runCount int64
	db.Model(&model.ProactiveRun{}).Where("user_id = ? AND trigger = ?", "u3", model.ProactiveTriggerReflection).Count(&runCount)
	if runCount != 1 {
		t.Errorf("concurrent eligible created %d runs, want 1", runCount)
	}

	// 时区日界：上海 2026-12-26 00:00 = UTC 2026-12-25 16:00；UTC 15:30 仍属上海 12-25
	enableReflection(t, repo, "u4", now)
	tzCfg := cfg
	tzCfg.MinIntervalMinutes = 0
	tzCfg.MaxEvaluationsPerDay = 1
	tzCfg.MaxDeliveriesPerDay = 1
	utc1530 := time.Date(2026, 12, 25, 15, 30, 0, 0, time.UTC)
	if r, _, reason, err := repo.CreateReflectionRunIfEligible(ctx, "u4", utc1530, tzCfg); err != nil || r == nil || reason != "accepted" {
		t.Fatalf("tz first run: %+v %s %v", r, reason, err)
	}
	db.Model(&model.ProactiveRun{}).Where("user_id = ?", "u4").Updates(map[string]any{"state": model.ProactiveRunDone})
	utc1600 := time.Date(2026, 12, 25, 16, 0, 0, 0, time.UTC)
	if r, _, reason, err := repo.CreateReflectionRunIfEligible(ctx, "u4", utc1600, tzCfg); err != nil || r == nil || reason != "accepted" {
		t.Fatalf("tz next day should accept: %+v %s %v", r, reason, err)
	}
	db.Model(&model.ProactiveRun{}).Where("user_id = ? AND state = ?", "u4", model.ProactiveRunPendingClient).Updates(map[string]any{"state": model.ProactiveRunFailed})
	if _, nextAt, reason, err := repo.CreateReflectionRunIfEligible(ctx, "u4", time.Date(2026, 12, 26, 15, 0, 0, 0, time.UTC), tzCfg); err != nil || reason != "daily_limit" || nextAt == nil || !nextAt.Equal(time.Date(2026, 12, 25, 16, 0, 0, 0, time.UTC).Add(0)) && !nextAt.Equal(time.Date(2026, 12, 26, 16, 0, 0, 0, time.UTC)) {
		t.Errorf("tz daily next boundary wrong: next=%v reason=%s err=%v", nextAt, reason, err)
	}
	if task == nil {
		t.Fatal("unused")
	}
}

func createFollowUpEvent(t *testing.T, db *gorm.DB, userID, eventID string, deleted bool, updatedAt time.Time, memUpdated *time.Time) {
	t.Helper()
	ev := &model.Event{ID: eventID, UserID: userID, Name: "事件-" + eventID, Summary: "s", IsDeleted: deleted}
	if err := db.Create(ev).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&model.Event{}).Where("id = ?", eventID).UpdateColumns(map[string]any{"updated_at": updatedAt, "created_at": updatedAt}).Error; err != nil {
		t.Fatal(err)
	}
	if memUpdated != nil {
		evID := eventID
		m := &model.UserMemory{ID: "mem-" + eventID, UserID: userID, MemoryKey: "topic-" + eventID, ContentHash: "hash-" + eventID, MemoryValue: "v", Topic: "t", EventID: &evID}
		if err := db.Create(m).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Model(&model.UserMemory{}).Where("id = ?", m.ID).UpdateColumn("updated_at", *memUpdated).Error; err != nil {
			t.Fatal(err)
		}
	}
}

func TestReflectionFollowUpValidation(t *testing.T) {
	repo, db, cleanup := setupReflectionRepo(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	mem3d := now.Add(-3 * 24 * time.Hour)
	createFollowUpEvent(t, db, "u1", "e-recent", false, now.Add(-30*24*time.Hour), &mem3d)
	mem10d := now.Add(-10 * 24 * time.Hour)
	createFollowUpEvent(t, db, "u1", "e-mid", false, now.Add(-30*24*time.Hour), &mem10d)
	mem31d := now.Add(-31 * 24 * time.Hour)
	createFollowUpEvent(t, db, "u1", "e-old", false, now.Add(-40*24*time.Hour), &mem31d)
	createFollowUpEvent(t, db, "u1", "e-deleted", true, now, &mem3d)
	createFollowUpEvent(t, db, "u2", "e-other", false, now, &mem3d)
	// 无记忆回退 Event.LastMemoryAt / UpdatedAt
	createFollowUpEvent(t, db, "u1", "e-fallback", false, now.Add(-10*24*time.Hour), nil)

	cases := []struct {
		name  string
		check ReflectionFollowUpCheck
		ok    bool
		reas  string
	}{
		{"recent normal", ReflectionFollowUpCheck{EventID: "e-recent", Importance: "normal"}, true, ""},
		{"missing event", ReflectionFollowUpCheck{EventID: "nope", Importance: "normal"}, false, "event_not_found"},
		{"deleted event", ReflectionFollowUpCheck{EventID: "e-deleted", Importance: "normal"}, false, "event_not_found"},
		{"other user", ReflectionFollowUpCheck{EventID: "e-other", Importance: "normal"}, false, "event_not_found"},
		{"mid normal too old", ReflectionFollowUpCheck{EventID: "e-mid", Importance: "normal"}, false, "too_old_need_high"},
		{"mid high missing reason", ReflectionFollowUpCheck{EventID: "e-mid", Importance: "high"}, false, "missing_importance_reason"},
		{"mid high ok", ReflectionFollowUpCheck{EventID: "e-mid", Importance: "high", Reason: "用户在备考"}, true, ""},
		{"old high rejected", ReflectionFollowUpCheck{EventID: "e-old", Importance: "high", Reason: "重要"}, false, "too_old"},
		{"fallback mid normal", ReflectionFollowUpCheck{EventID: "e-fallback", Importance: "normal"}, false, "too_old_need_high"},
		{"recent high missing reason", ReflectionFollowUpCheck{EventID: "e-recent", Importance: "high"}, false, "missing_importance_reason"},
	}
	for _, tc := range cases {
		ok, reason, err := repo.ValidateReflectionFollowUp(ctx, "u1", now, tc.check, 7, 30)
		if err != nil {
			t.Fatalf("%s err=%v", tc.name, err)
		}
		if ok != tc.ok || reason != tc.reas {
			t.Errorf("%s: ok=%v reason=%s want ok=%v reason=%s", tc.name, ok, reason, tc.ok, tc.reas)
		}
	}
	// 边界：恰 7 天允许普通；恰 30 天 high 允许；30 天+1s 拒绝
	b7 := now.Add(-7 * 24 * time.Hour)
	createFollowUpEvent(t, db, "u1", "e-7d", false, now, &b7)
	if ok, reason, err := repo.ValidateReflectionFollowUp(ctx, "u1", now, ReflectionFollowUpCheck{EventID: "e-7d"}, 7, 30); err != nil || !ok {
		t.Errorf("exact 7d should allow: ok=%v reason=%s err=%v", ok, reason, err)
	}
	b30 := now.Add(-30 * 24 * time.Hour)
	createFollowUpEvent(t, db, "u1", "e-30d", false, now, &b30)
	if ok, reason, err := repo.ValidateReflectionFollowUp(ctx, "u1", now, ReflectionFollowUpCheck{EventID: "e-30d", Importance: "high", Reason: "重要"}, 7, 30); err != nil || !ok {
		t.Errorf("exact 30d high should allow: ok=%v reason=%s err=%v", ok, reason, err)
	}
	// 已问过（任意状态）→ already_asked
	refKey := FollowUpRefKey("e-recent")
	d := &model.ProactiveDelivery{ID: "asked-1", UserID: "u1", TaskID: "t1", TaskName: "主动发现", RunID: "r1", RefKey: &refKey, Kind: model.ProactiveDeliveryQuestion, Title: "T", Body: "B", State: model.ProactiveDeliveryExpired, CreatedAt: now, ExpiresAt: now}
	if err := db.Create(d).Error; err != nil {
		t.Fatal(err)
	}
	if ok, reason, err := repo.ValidateReflectionFollowUp(ctx, "u1", now, ReflectionFollowUpCheck{EventID: "e-recent"}, 7, 30); err != nil || ok || reason != "already_asked" {
		t.Errorf("already asked: ok=%v reason=%s err=%v", ok, reason, err)
	}
	// 同一 ref_key 第二次插入被唯一索引拒绝
	d2 := &model.ProactiveDelivery{ID: "asked-2", UserID: "u1", TaskID: "t1", TaskName: "主动发现", RunID: "r2", RefKey: &refKey, Kind: model.ProactiveDeliveryQuestion, Title: "T", Body: "B", State: model.ProactiveDeliveryPending, CreatedAt: now, ExpiresAt: now}
	if err := db.Create(d2).Error; err == nil {
		t.Error("duplicate (user_id, ref_key) should be rejected")
	}
	// 不同用户/不同事件可复用同事件 id 字符串? 不同用户允许同 ref_key（unique user_id+ref_key）；不同事件 NULL 不冲突
	d3 := &model.ProactiveDelivery{ID: "asked-other-user", UserID: "u2", TaskID: "t2", TaskName: "主动发现", RunID: "r3", RefKey: &refKey, Kind: model.ProactiveDeliveryQuestion, Title: "T", Body: "B", State: model.ProactiveDeliveryPending, CreatedAt: now, ExpiresAt: now}
	if err := db.Create(d3).Error; err != nil {
		t.Errorf("other user same ref key should be allowed: %v", err)
	}
	// 普通投递 RefKey NULL 多条允许
	for i := 0; i < 2; i++ {
		dn := &model.ProactiveDelivery{ID: fmt.Sprintf("null-ref-%d", i), UserID: "u1", TaskID: "t1", TaskName: "T", RunID: fmt.Sprintf("rn-%d", i), Kind: model.ProactiveDeliveryResult, Title: "T", Body: "B", State: model.ProactiveDeliveryPending, CreatedAt: now, ExpiresAt: now}
		if err := db.Create(dn).Error; err != nil {
			t.Errorf("multiple null ref_key should be allowed: %v", err)
		}
	}
}

func TestReflectionFinalizeGatesAndDeliveryHistory(t *testing.T) {
	repo, db, cleanup := setupReflectionRepo(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC) // 上海 18:00
	task := enableReflection(t, repo, "u1", now)
	snapJSON := reflectionSnapshotJSON(t, "主动发现", "Asia/Shanghai")
	seedRunning := func(id, trigger, snap string) {
		t.Helper()
		r := &model.ProactiveRun{ID: id, UserID: "u1", TaskID: task.ID, Trigger: trigger, OccurrenceKey: "occ:" + id, ScheduledFor: now,
			ConfigSnapshotJSON: snap, RequiresClient: trigger == model.ProactiveTriggerReflection, State: model.ProactiveRunRunning,
			AttemptCount: 1, MaxAttempts: 1, NextAttemptAt: now, StartedAt: &now, CreatedAt: now, UpdatedAt: now}
		if err := db.Create(r).Error; err != nil {
			t.Fatal(err)
		}
	}
	gate := &ReflectionFinalizeGate{MaxDeliveriesPerDay: 1, Now: now}
	// 1) done 正常投递
	seedRunning("run-1", model.ProactiveTriggerReflection, snapJSON)
	if err := repo.FinalizeRun(ctx, "run-1", now, FinalizeOpts{
		State: model.ProactiveRunDone, Summary: "新发现", DeliveryKind: model.ProactiveDeliveryResult,
		DeliveryTitle: "值得一看", DeliveryBody: "正文\n\n来源：\n- https://example.com", DeliveryTTL: 7 * 24 * time.Hour, ReflectionGate: gate,
	}); err != nil {
		t.Fatalf("finalize done: %v", err)
	}
	var d model.ProactiveDelivery
	if err := db.Where("run_id = ?", "run-1").First(&d).Error; err != nil {
		t.Fatalf("delivery missing: %v", err)
	}
	if d.State != model.ProactiveDeliveryPending || d.Title != "值得一看" || d.TaskName != "主动发现" || d.RefKey != nil || !strings.Contains(d.Body, "https://example.com") {
		t.Errorf("done delivery wrong: %+v", d)
	}
	// 2) 当日投递达上限 → 降级 silent（无第二条 delivery）
	seedRunning("run-2", model.ProactiveTriggerReflection, snapJSON)
	if err := repo.FinalizeRun(ctx, "run-2", now, FinalizeOpts{
		State: model.ProactiveRunDone, Summary: "第二条", DeliveryKind: model.ProactiveDeliveryResult,
		DeliveryTitle: "T2", DeliveryBody: "B2", DeliveryTTL: time.Hour, ReflectionGate: gate,
	}); err != nil {
		t.Fatalf("finalize daily cap: %v", err)
	}
	var r2 model.ProactiveRun
	db.Where("id = ?", "run-2").First(&r2)
	if r2.State != model.ProactiveRunSilent || r2.Error != "" || r2.Summary != "reflection_daily_delivery_limit" {
		t.Errorf("daily cap should downgrade silent: %+v", r2)
	}
	var cnt int64
	db.Model(&model.ProactiveDelivery{}).Where("run_id = ?", "run-2").Count(&cnt)
	if cnt != 0 {
		t.Errorf("daily cap still created delivery")
	}
	// 3) ref_key 重复：下一个自然日用同 ref_key → 预检降级 silent
	nextDay := now.Add(24 * time.Hour)
	gate2 := &ReflectionFinalizeGate{MaxDeliveriesPerDay: 2, Now: nextDay}
	seedRunning("run-3", model.ProactiveTriggerReflection, snapJSON)
	refKey := FollowUpRefKey("e1")
	if err := repo.FinalizeRun(ctx, "run-3", nextDay, FinalizeOpts{
		State: model.ProactiveRunNeedUser, Summary: "s", DeliveryKind: model.ProactiveDeliveryQuestion, DeliveryTitle: "问",
		DeliveryBody: "s\n\nq", DeliveryQuestion: "q", DeliveryTTL: time.Hour, RefKey: &refKey, ReflectionGate: gate2,
	}); err != nil {
		t.Fatalf("finalize need_user: %v", err)
	}
	var r3 model.ProactiveRun
	db.Where("id = ?", "run-3").First(&r3)
	if r3.State != model.ProactiveRunNeedUser {
		t.Errorf("need_user not persisted: %+v", r3)
	}
	var dq model.ProactiveDelivery
	if err := db.Where("run_id = ?", "run-3").First(&dq).Error; err != nil || dq.RefKey == nil || *dq.RefKey != refKey || dq.Kind != model.ProactiveDeliveryQuestion || dq.Question != "q" {
		t.Errorf("question delivery wrong: %+v err=%v", dq, err)
	}
	// 第二个 run 同 ref_key（同一天 gate 2）→ silent already_asked
	seedRunning("run-4", model.ProactiveTriggerReflection, snapJSON)
	if err := repo.FinalizeRun(ctx, "run-4", nextDay, FinalizeOpts{
		State: model.ProactiveRunNeedUser, Summary: "s", DeliveryKind: model.ProactiveDeliveryQuestion, DeliveryTitle: "问",
		DeliveryBody: "s\n\nq", DeliveryQuestion: "q", DeliveryTTL: time.Hour, RefKey: &refKey, ReflectionGate: gate2,
	}); err != nil {
		t.Fatalf("finalize duplicate ref: %v", err)
	}
	var r4 model.ProactiveRun
	db.Where("id = ?", "run-4").First(&r4)
	if r4.State != model.ProactiveRunSilent || r4.Summary != "follow_up_already_asked" {
		t.Errorf("duplicate ref should silent: %+v", r4)
	}
	// 4) silent 状态落库（无 delivery、error 空）
	seedRunning("run-5", model.ProactiveTriggerReflection, snapJSON)
	if err := repo.FinalizeRun(ctx, "run-5", nextDay, FinalizeOpts{State: model.ProactiveRunSilent, Summary: "reflection_no_retry", ReflectionGate: gate2}); err != nil {
		t.Fatalf("finalize silent: %v", err)
	}
	var r5 model.ProactiveRun
	db.Where("id = ?", "run-5").First(&r5)
	if r5.State != model.ProactiveRunSilent || r5.Summary != "reflection_no_retry" || r5.Error != "" {
		t.Errorf("silent run wrong: %+v", r5)
	}
	cnt = 0
	db.Model(&model.ProactiveDelivery{}).Where("run_id = ?", "run-5").Count(&cnt)
	if cnt != 0 {
		t.Errorf("silent must not create delivery")
	}
	// 5) 普通任务 silent 拒绝
	ordSnap := `{"task_name":"普通","instruction":"x","timezone":"Asia/Shanghai","grant":{"version":1},"required_outputs":{}}`
	seedRunning("run-norm", model.ProactiveTriggerManual, ordSnap)
	if err := repo.FinalizeRun(ctx, "run-norm", now, FinalizeOpts{State: model.ProactiveRunSilent, Summary: "x"}); err == nil {
		t.Error("normal run silent must be rejected")
	}
	// 6) 禁用任务后收尾（含 done/failed）强制 silent、无 delivery
	seedRunning("run-disabled", model.ProactiveTriggerReflection, snapJSON)
	if _, err := repo.SetReflectionEnabled(ctx, "u1", false, nextDay.Add(time.Minute), "Asia/Shanghai", ReflectionInstruction, `{"version":1}`); err != nil {
		t.Fatal(err)
	}
	if err := repo.FinalizeRun(ctx, "run-disabled", nextDay.Add(2*time.Minute), FinalizeOpts{
		State: model.ProactiveRunDone, Summary: "s", DeliveryKind: model.ProactiveDeliveryResult, DeliveryTitle: "T", DeliveryBody: "B", DeliveryTTL: time.Hour, ReflectionGate: gate2,
	}); err != nil {
		t.Fatalf("finalize disabled: %v", err)
	}
	var rd model.ProactiveRun
	db.Where("id = ?", "run-disabled").First(&rd)
	if rd.State != model.ProactiveRunSilent || rd.Summary != "reflection_disabled" || rd.Error != "" {
		t.Errorf("disabled finalize should silent: %+v", rd)
	}
	cnt = 0
	db.Model(&model.ProactiveDelivery{}).Where("run_id = ?", "run-disabled").Count(&cnt)
	if cnt != 0 {
		t.Errorf("disabled finalize created delivery")
	}
	// 7) 历史查询：u1 有 3 条（run-1 result, run-3 question, + ordinary?）; 插入不同时间/状态/关键词和 u2 隔离
	base := now.Add(-48 * time.Hour)
	history := []model.ProactiveDelivery{
		{ID: "h1", UserID: "u1", TaskID: "t", TaskName: "T", RunID: "hr1", Kind: model.ProactiveDeliveryResult, Title: "100% 完成", Body: "关键词 甲", State: model.ProactiveDeliveryPending, CreatedAt: base, ExpiresAt: base.Add(time.Hour)},
		{ID: "h2", UserID: "u1", TaskID: "t", TaskName: "T", RunID: "hr2", Kind: model.ProactiveDeliveryResult, Title: "100X 完成", Body: "关键词 乙", State: model.ProactiveDeliveryOpened, CreatedAt: base.Add(time.Hour), ExpiresAt: base.Add(2 * time.Hour)},
		{ID: "h3", UserID: "u1", TaskID: "t", TaskName: "T", RunID: "hr3", Kind: model.ProactiveDeliveryQuestion, Title: "问", Body: "关键词 丙", State: model.ProactiveDeliveryExpired, CreatedAt: base.Add(2 * time.Hour), ExpiresAt: base.Add(3 * time.Hour)},
		{ID: "h-other", UserID: "u2", TaskID: "t", TaskName: "T", RunID: "hr-other", Kind: model.ProactiveDeliveryResult, Title: "100% 完成", Body: "关键词 甲", State: model.ProactiveDeliveryPending, CreatedAt: base, ExpiresAt: base.Add(time.Hour)},
	}
	for i := range history {
		if err := db.Create(&history[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	from := base.Add(-time.Minute)
	to := base.Add(3 * time.Hour)
	rows, total, err := repo.ListDeliveriesForUser(ctx, "u1", DeliveryHistoryFilter{From: &from, To: &to}, 2, 0)
	if err != nil || total != 3 || len(rows) != 2 || rows[0].ID != "h3" || rows[1].ID != "h2" {
		t.Errorf("history page 1 wrong: total=%d rows=%+v err=%v", total, rows, err)
	}
	rows2, total2, err := repo.ListDeliveriesForUser(ctx, "u1", DeliveryHistoryFilter{From: &from, To: &to}, 2, 2)
	if err != nil || total2 != 3 || len(rows2) != 1 || rows2[0].ID != "h1" {
		t.Errorf("history page 2 wrong: total=%d rows=%+v err=%v", total2, rows2, err)
	}
	kwRows, kwTotal, err := repo.ListDeliveriesForUser(ctx, "u1", DeliveryHistoryFilter{From: &from, To: &to, Keyword: "100%"}, 10, 0)
	if err != nil || kwTotal != 1 || len(kwRows) != 1 || kwRows[0].ID != "h1" {
		t.Errorf("keyword percent escaping wrong: total=%d rows=%+v err=%v", kwTotal, kwRows, err)
	}
	stateRows, stateTotal, err := repo.ListDeliveriesForUser(ctx, "u1", DeliveryHistoryFilter{From: &from, To: &to, State: model.ProactiveDeliveryOpened}, 10, 0)
	if err != nil || stateTotal != 1 || stateRows[0].ID != "h2" {
		t.Errorf("state filter wrong: %d %+v %v", stateTotal, stateRows, err)
	}
	// 边界包含 from/to
	exact, etotal, err := repo.ListDeliveriesForUser(ctx, "u1", DeliveryHistoryFilter{From: &base, To: &base}, 10, 0)
	if err != nil || etotal != 1 || exact[0].ID != "h1" {
		t.Errorf("inclusive time boundary wrong: %d %+v %v", etotal, exact, err)
	}
	// get by id 用户隔离
	if got, err := repo.GetDeliveryForUser(ctx, "u1", "h1"); err != nil || got == nil || got.ID != "h1" {
		t.Errorf("get own delivery wrong: %+v err=%v", got, err)
	}
	if got, err := repo.GetDeliveryForUser(ctx, "u1", "h-other"); err != nil || got != nil {
		t.Errorf("cross-user delivery leaked: %+v err=%v", got, err)
	}
	if got, err := repo.GetDeliveryForUser(ctx, "u1", "none"); err != nil || got != nil {
		t.Errorf("missing delivery should nil: %+v err=%v", got, err)
	}
}

func TestReflectionVisibilityAndOpenDeliveriesTitles(t *testing.T) {
	repo, db, cleanup := setupReflectionRepo(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
	task := enableReflection(t, repo, "u1", now)
	ordinary := &model.ProactiveTask{ID: "ord-1", UserID: "u1", Name: "主动发现", Instruction: "x", Status: model.ProactiveTaskActive, Origin: model.ProactiveOriginUser, TriggerKind: model.ProactiveTriggerKindSchedule, ScheduleKind: model.ProactiveScheduleCron, Timezone: "Asia/Shanghai", GrantJSON: "{}", RequiredOutputsJSON: "{}", CreatedAt: now, UpdatedAt: now}
	if err := db.Create(ordinary).Error; err != nil {
		t.Fatal(err)
	}
	// ListTasks / Overview / FindTaskByID 排除隐藏任务
	list, total, err := repo.ListTasks(ctx, "u1", "", 20, 0)
	if err != nil || total != 1 || len(list) != 1 || list[0].ID != ordinary.ID {
		t.Errorf("ListTasks leaked reflection: total=%d list=%+v err=%v", total, list, err)
	}
	ov, err := repo.Overview(ctx, "u1", now)
	if err != nil || len(ov.Tasks) != 1 || ov.Tasks[0].ID != ordinary.ID || ov.Counts.Total != 1 {
		t.Errorf("Overview leaked reflection: %+v err=%v", ov, err)
	}
	if tk, err := repo.FindTaskByID(ctx, "u1", task.ID); err != nil || tk != nil {
		t.Errorf("FindTaskByID leaked hidden task: %+v err=%v", tk, err)
	}
	if tk, err := repo.FindTaskByIDAny(ctx, task.ID); err != nil || tk == nil || tk.ID != task.ID {
		t.Errorf("FindTaskByIDAny missing: %+v err=%v", tk, err)
	}
	// UpdateTask/SetTaskStatus/DeleteTask 不能操作隐藏任务
	if ok, err := repo.UpdateTask(ctx, task, now); err != nil || ok {
		t.Errorf("UpdateTask touched hidden task: ok=%v err=%v", ok, err)
	}
	if ok, err := repo.SetTaskStatus(ctx, "u1", task.ID, model.ProactiveTaskActive, model.ProactiveTaskPaused, now); err != nil || ok {
		t.Errorf("SetTaskStatus touched hidden task: ok=%v err=%v", ok, err)
	}
	if err := repo.DeleteTask(ctx, "u1", task.ID, now); !errors.Is(err, ErrProactiveNotFound) {
		t.Errorf("DeleteTask hidden want NotFound, got %v", err)
	}
	// run 可见性：reflection run 不出现在用户 ListRuns/FindRunByID；FindPendingClientRun 能力隔离
	refSnap := reflectionSnapshotJSON(t, "主动发现", "Asia/Shanghai")
	ordSnap := `{"task_name":"主动发现","instruction":"x","schedule_kind":"cron","timezone":"Asia/Shanghai","grant":{"version":1},"required_outputs":{}}`
	refRun := &model.ProactiveRun{ID: "ref-run", UserID: "u1", TaskID: task.ID, Trigger: model.ProactiveTriggerReflection, OccurrenceKey: "reflection:ref-run", ScheduledFor: now.Add(-time.Minute), ConfigSnapshotJSON: refSnap, RequiresClient: true, State: model.ProactiveRunPendingClient, MaxAttempts: 1, NextAttemptAt: now, CreatedAt: now, UpdatedAt: now}
	ordRun := &model.ProactiveRun{ID: "ord-run", UserID: "u1", TaskID: ordinary.ID, Trigger: model.ProactiveTriggerManual, OccurrenceKey: "manual:ord-run", ScheduledFor: now, ConfigSnapshotJSON: ordSnap, RequiresClient: false, State: model.ProactiveRunPendingClient, MaxAttempts: 6, NextAttemptAt: now, CreatedAt: now, UpdatedAt: now}
	for _, r := range []*model.ProactiveRun{refRun, ordRun} {
		if err := db.Create(r).Error; err != nil {
			t.Fatal(err)
		}
	}
	runs, rtotal, err := repo.ListRuns(ctx, "u1", "", "", 20, 0)
	if err != nil || rtotal != 1 || len(runs) != 1 || runs[0].ID != "ord-run" {
		t.Errorf("ListRuns leaked reflection run: total=%d runs=%+v err=%v", rtotal, runs, err)
	}
	if got, err := repo.FindRunByID(ctx, "u1", "ref-run"); err != nil || got != nil {
		t.Errorf("FindRunByID leaked reflection run: %+v err=%v", got, err)
	}
	if got, err := repo.FindRunByIDAnyForUser(ctx, "u1", "ref-run"); err != nil || got == nil || got.ID != "ref-run" {
		t.Errorf("FindRunByIDAnyForUser missing: %+v err=%v", got, err)
	}
	if got, err := repo.FindPendingClientRunForClient(ctx, "u1", now, 24*time.Hour, false); err != nil || got == nil || got.ID != "ord-run" {
		t.Errorf("old client pending-run should get ordinary run: %+v err=%v", got, err)
	}
	if got, err := repo.FindPendingClientRunForClient(ctx, "u1", now, 24*time.Hour, true); err != nil || got == nil || got.ID != "ref-run" {
		t.Errorf("new client pending-run should get earlier reflection run: %+v err=%v", got, err)
	}

	// 投递标题：按 run 快照 origin 识别（不按 TaskName）
	refDelivery := &model.ProactiveDelivery{ID: "d-ref", UserID: "u1", TaskID: task.ID, TaskName: "主动发现", RunID: "ref-run", Kind: model.ProactiveDeliveryResult, Title: "值得一看的新发现", Body: "正文", State: model.ProactiveDeliveryPending, CreatedAt: now, ExpiresAt: now.Add(7 * 24 * time.Hour)}
	ordDelivery := &model.ProactiveDelivery{ID: "d-ord", UserID: "u1", TaskID: ordinary.ID, TaskName: "主动发现", RunID: "ord-run", Kind: model.ProactiveDeliveryResult, Title: "普通标题", Body: "普通正文", State: model.ProactiveDeliveryPending, CreatedAt: now.Add(time.Second), ExpiresAt: now.Add(7 * 24 * time.Hour)}
	if err := db.Create(refDelivery).Error; err != nil {
		t.Fatal(err)
	}
	// 单独打开 reflection → 标题用 delivery.Title（非「主动发现 · 日期」）
	if _, err := repo.OpenDeliveries(ctx, "u1", []string{"d-ref"}, now); err != nil {
		t.Fatalf("open reflection delivery: %v", err)
	}
	var conv model.Conversation
	if err := db.Where("title = ?", "值得一看的新发现").First(&conv).Error; err != nil {
		t.Errorf("reflection conversation title should use delivery.Title: %v", err)
	}
	// 单独打开同名普通任务 → 仍走 TaskName · 日期
	if err := db.Create(ordDelivery).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := repo.OpenDeliveries(ctx, "u1", []string{"d-ord"}, now); err != nil {
		t.Fatalf("open ordinary delivery: %v", err)
	}
	var convOrd model.Conversation
	if err := db.Where("title = ?", "主动发现 · 2026-12-26").First(&convOrd).Error; err != nil {
		t.Errorf("ordinary same-name task conversation should keep TaskName · date title: %v", err)
	}
	// 合并打开：reflection 分节用 d.Title，普通分节用 TaskName
	u2Now := now
	refT := enableReflection(t, repo, "u2", u2Now)
	ord2 := &model.ProactiveTask{ID: "ord-2", UserID: "u2", Name: "普通任务", Instruction: "x", Status: model.ProactiveTaskActive, Origin: model.ProactiveOriginUser, TriggerKind: model.ProactiveTriggerKindSchedule, ScheduleKind: model.ProactiveScheduleCron, Timezone: "Asia/Shanghai", GrantJSON: "{}", RequiredOutputsJSON: "{}", CreatedAt: u2Now, UpdatedAt: u2Now}
	if err := db.Create(ord2).Error; err != nil {
		t.Fatal(err)
	}
	r2a := &model.ProactiveRun{ID: "u2-ref", UserID: "u2", TaskID: refT.ID, Trigger: model.ProactiveTriggerReflection, OccurrenceKey: "o:u2-ref", ScheduledFor: now, ConfigSnapshotJSON: refSnap, RequiresClient: true, State: model.ProactiveRunDone, MaxAttempts: 1, NextAttemptAt: now, CreatedAt: now, UpdatedAt: now}
	r2b := &model.ProactiveRun{ID: "u2-ord", UserID: "u2", TaskID: ord2.ID, Trigger: model.ProactiveTriggerManual, OccurrenceKey: "o:u2-ord", ScheduledFor: now, ConfigSnapshotJSON: ordSnap, State: model.ProactiveRunDone, MaxAttempts: 1, NextAttemptAt: now, CreatedAt: now, UpdatedAt: now}
	for _, r := range []*model.ProactiveRun{r2a, r2b} {
		if err := db.Create(r).Error; err != nil {
			t.Fatal(err)
		}
	}
	dm1 := &model.ProactiveDelivery{ID: "u2-d1", UserID: "u2", TaskID: refT.ID, TaskName: "主动发现", RunID: "u2-ref", Kind: model.ProactiveDeliveryResult, Title: "新发现标题", Body: "新发现正文", State: model.ProactiveDeliveryPending, CreatedAt: now, ExpiresAt: now.Add(7 * 24 * time.Hour)}
	dm2 := &model.ProactiveDelivery{ID: "u2-d2", UserID: "u2", TaskID: ord2.ID, TaskName: "普通任务", RunID: "u2-ord", Kind: model.ProactiveDeliveryResult, Title: "普通标题", Body: "普通正文", State: model.ProactiveDeliveryPending, CreatedAt: now.Add(time.Second), ExpiresAt: now.Add(7 * 24 * time.Hour)}
	for _, d := range []*model.ProactiveDelivery{dm1, dm2} {
		if err := db.Create(d).Error; err != nil {
			t.Fatal(err)
		}
	}
	mergedConvID, err := repo.OpenDeliveries(ctx, "u2", []string{"u2-d1", "u2-d2"}, now)
	if err != nil {
		t.Fatalf("open merged: %v", err)
	}
	var merged model.Conversation
	if err := db.Where("id = ?", mergedConvID).First(&merged).Error; err != nil {
		t.Fatal(err)
	}
	var mergedMsg model.Message
	if err := db.Where("conversation_id = ?", mergedConvID).First(&mergedMsg).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(mergedMsg.Content, "### 新发现标题 · 2026-12-26") || !strings.Contains(mergedMsg.Content, "### 普通任务 · 2026-12-26") {
		t.Errorf("merged body section titles wrong: %s", mergedMsg.Content)
	}
}

func TestReflectionClaimRequeueLockOrderAndFinalizeConcurrent(t *testing.T) {
	repo, db, cleanup := setupReflectionRepo(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
	enableReflection(t, repo, "u1", now)
	// 验证 ClaimClientRun 锁序改动后语义保持
	run := &model.ProactiveRun{ID: "claim-1", UserID: "u1", TaskID: "no-task", Trigger: model.ProactiveTriggerReflection, OccurrenceKey: "occ:claim-1", ScheduledFor: now, ConfigSnapshotJSON: reflectionSnapshotJSON(t, "主动发现", "Asia/Shanghai"), RequiresClient: true, State: model.ProactiveRunPendingClient, MaxAttempts: 1, NextAttemptAt: now, CreatedAt: now, UpdatedAt: now}
	if err := db.Create(run).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ClaimClientRun(ctx, "u1", "claim-1", now, 24*time.Hour, time.Hour); !errors.Is(err, ErrProactiveGone) {
		t.Errorf("claim missing task should Gone, got %v", err)
	}
	// 并发 disable + finalize：结果必须是 silent 且无 pending delivery，不报错/死锁
	task, err := repo.FindReflectionTask(ctx, "u1")
	if err != nil || task == nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		id := fmt.Sprintf("conc-%d", i)
		r := &model.ProactiveRun{ID: id, UserID: "u1", TaskID: task.ID, Trigger: model.ProactiveTriggerReflection, OccurrenceKey: "occ:" + id, ScheduledFor: now, ConfigSnapshotJSON: reflectionSnapshotJSON(t, "主动发现", "Asia/Shanghai"), RequiresClient: true, State: model.ProactiveRunRunning, AttemptCount: 1, MaxAttempts: 1, NextAttemptAt: now, StartedAt: &now, CreatedAt: now, UpdatedAt: now}
		if err := db.Create(r).Error; err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make([]error, 0)
	var mu sync.Mutex
	for i := 0; i < 4; i++ {
		id := fmt.Sprintf("conc-%d", i)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			err := repo.FinalizeRun(ctx, id, now, FinalizeOpts{State: model.ProactiveRunDone, Summary: "s", DeliveryKind: model.ProactiveDeliveryResult, DeliveryTitle: "T", DeliveryBody: "B", DeliveryTTL: time.Hour, ReflectionGate: &ReflectionFinalizeGate{MaxDeliveriesPerDay: 2, Now: now}})
			if err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		if _, err := repo.SetReflectionEnabled(ctx, "u1", false, now, "Asia/Shanghai", ReflectionInstruction, `{"version":1}`); err != nil {
			mu.Lock()
			errs = append(errs, err)
			mu.Unlock()
		}
	}()
	close(start)
	wg.Wait()
	if len(errs) != 0 {
		t.Fatalf("concurrent disable/finalize errors: %v", errs)
	}
	// 禁用后最终无新 pending delivery（已打开的保留；这里全是新 done）
	var pending int64
	db.Model(&model.ProactiveDelivery{}).Where("user_id = ? AND state = ?", "u1", model.ProactiveDeliveryPending).Count(&pending)
	if pending != 0 {
		t.Errorf("after disable+finalize want 0 pending deliveries, got %d", pending)
	}
	if _, err := repo.FindReflectionTask(ctx, "u1"); err != nil {
		t.Fatal(err)
	}
}

func TestReflectionUniqueErrorHelper(t *testing.T) {
	if !isUniqueViolationErr(errors.New("UNIQUE constraint failed: proactive_deliveries.user_id, ref_key")) ||
		!isUniqueViolationErr(errors.New("Error 1062: Duplicate entry 'u1-follow' for key")) ||
		isUniqueViolationErr(errors.New("connection refused")) || isUniqueViolationErr(nil) {
		t.Error("isUniqueViolationErr classification wrong")
	}
}
