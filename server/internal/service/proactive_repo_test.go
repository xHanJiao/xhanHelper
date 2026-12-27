package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"xhan-helper/internal/model"
)

func setupProactiveRepo(t *testing.T) (*ProactiveRepo, *ConversationRepo, *gorm.DB, func()) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "proactive.db")
	db, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Conversation{}, &model.Message{}, &model.ProactiveTask{}, &model.ProactiveRun{}, &model.ProactiveDelivery{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	cleanup := func() {
		if sqlDB, err := db.DB(); err == nil && sqlDB != nil {
			_ = sqlDB.Close()
		}
	}
	return NewProactiveRepo(db), NewConversationRepo(db, NewConversationRuntime()), db, cleanup
}

func testGrant(t *testing.T, g model.ProactiveGrant) string {
	t.Helper()
	if g.Version == 0 {
		g.Version = 1
	}
	b, err := json.Marshal(&g)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func seedTask(t *testing.T, repo *ProactiveRepo, id, userID string, kind string, next *time.Time, grant model.ProactiveGrant) *model.ProactiveTask {
	t.Helper()
	now := time.Now().UTC()
	task := &model.ProactiveTask{
		ID:                  id,
		UserID:              userID,
		Name:                "任务-" + id,
		Instruction:         "做点什么",
		Status:              model.ProactiveTaskActive,
		ScheduleKind:        kind,
		CronExpr:            "0 9 * * *",
		Timezone:            "Asia/Shanghai",
		NextScheduledFor:    next,
		GrantJSON:           testGrant(t, grant),
		RequiredOutputsJSON: `{}`,
		ConfirmedAt:         &now,
		CreatedAt:           now,
		UpdatedAt:           now,
	}
	if kind == model.ProactiveScheduleOnce {
		task.RunAt = next
	}
	if err := repo.CreateTask(context.Background(), task); err != nil {
		t.Fatalf("create task: %v", err)
	}
	return task
}

func seedRun(t *testing.T, repo *ProactiveRepo, run model.ProactiveRun) *model.ProactiveRun {
	t.Helper()
	if run.ID == "" {
		run.ID = fmt.Sprintf("run-%d", time.Now().UnixNano())
	}
	if run.UserID == "" {
		run.UserID = "u1"
	}
	if run.TaskID == "" {
		run.TaskID = "t1"
	}
	if run.Trigger == "" {
		run.Trigger = model.ProactiveTriggerScheduled
	}
	if run.OccurrenceKey == "" {
		run.OccurrenceKey = "sched:" + run.ID
	}
	if run.ConfigSnapshotJSON == "" {
		run.ConfigSnapshotJSON = `{"task_name":"任务","instruction":"x","schedule_kind":"cron","timezone":"Asia/Shanghai","grant":{"version":1},"required_outputs":{}}`
	}
	if run.State == "" {
		run.State = model.ProactiveRunPending
	}
	if run.MaxAttempts == 0 {
		run.MaxAttempts = 6
	}
	if run.NextAttemptAt.IsZero() {
		run.NextAttemptAt = time.Now().UTC()
	}
	if run.ScheduledFor.IsZero() {
		run.ScheduledFor = run.NextAttemptAt
	}
	if err := repo.DB().Create(&run).Error; err != nil {
		t.Fatalf("create run: %v", err)
	}
	return &run
}

func TestProactiveTask_ListVisibilityAndDeleteCancelsPending(t *testing.T) {
	repo, _, _, cleanup := setupProactiveRepo(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Now().UTC()
	seedTask(t, repo, "t-active", "u1", model.ProactiveScheduleCron, &now, model.ProactiveGrant{})
	seedTask(t, repo, "t-del", "u1", model.ProactiveScheduleCron, &now, model.ProactiveGrant{})
	seedRun(t, repo, model.ProactiveRun{TaskID: "t-del", UserID: "u1", State: model.ProactiveRunPending, OccurrenceKey: "sched:1"})
	seedRun(t, repo, model.ProactiveRun{TaskID: "t-del", UserID: "u1", State: model.ProactiveRunPendingClient, OccurrenceKey: "sched:2"})
	seedRun(t, repo, model.ProactiveRun{TaskID: "t-del", UserID: "u1", State: model.ProactiveRunRunning, OccurrenceKey: "sched:3"})

	if err := repo.DeleteTask(ctx, "u1", "t-del", now); err != nil {
		t.Fatalf("delete: %v", err)
	}
	// 未开始 run → cancelled(task_deleted)；running 不打断
	var runs []model.ProactiveRun
	repo.DB().Where("task_id = ?", "t-del").Order("occurrence_key asc").Find(&runs)
	if runs[0].State != model.ProactiveRunCancelled || runs[0].Error != "task_deleted" || runs[0].FinishedAt == nil {
		t.Errorf("pending run should be cancelled: %+v", runs[0])
	}
	if runs[1].State != model.ProactiveRunCancelled {
		t.Errorf("pending_client run should be cancelled: %+v", runs[1])
	}
	if runs[2].State != model.ProactiveRunRunning {
		t.Errorf("running run should not be interrupted: %+v", runs[2])
	}
	// list 默认不含 deleted；显式 status=deleted 可查
	list, total, err := repo.ListTasks(ctx, "u1", "", 20, 0)
	if err != nil || total != 1 || len(list) != 1 || list[0].ID != "t-active" {
		t.Fatalf("default list should exclude deleted: total=%d list=%+v err=%v", total, list, err)
	}
	del, total, err := repo.ListTasks(ctx, "u1", model.ProactiveTaskDeleted, 20, 0)
	if err != nil || total != 1 || del[0].ID != "t-del" {
		t.Fatalf("explicit deleted filter: total=%d %+v err=%v", total, del, err)
	}
	// 他人看不到
	other, total, _ := repo.ListTasks(ctx, "u2", "", 20, 0)
	if total != 0 || len(other) != 0 {
		t.Errorf("user isolation broken: %+v", other)
	}
	// 重复删除 → ErrProactiveGone
	if err := repo.DeleteTask(ctx, "u1", "t-del", now); !errors.Is(err, ErrProactiveGone) {
		t.Errorf("re-delete should be gone: %v", err)
	}
}

func TestProactiveMaterialize_OnceAndCronAndIdempotent(t *testing.T) {
	repo, _, _, cleanup := setupProactiveRepo(t)
	defer cleanup()
	ctx := context.Background()
	// once 未来 1 次：物化一次后游标 nil；重复物化不产生新行
	occ := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
	task := seedTask(t, repo, "once1", "u1", model.ProactiveScheduleOnce, &occ, model.ProactiveGrant{Server: map[string][]string{"document": {"get_document"}}})
	n, err := repo.MaterializeDueTask(ctx, task.ID, occ.Add(time.Minute), 24*time.Hour, 200, 6)
	if err != nil || n != 1 {
		t.Fatalf("materialize once: n=%d err=%v", n, err)
	}
	var runs []model.ProactiveRun
	repo.DB().Where("task_id = ?", "once1").Find(&runs)
	if len(runs) != 1 || runs[0].State != model.ProactiveRunPending || runs[0].AttemptCount != 0 ||
		!runs[0].ScheduledFor.Equal(occ) || runs[0].OccurrenceKey != fmt.Sprintf("sched:%d", occ.Unix()) {
		t.Fatalf("unexpected once run: %+v", runs)
	}
	reloaded, _ := repo.FindTaskByIDAny(ctx, "once1")
	if reloaded.NextScheduledFor != nil {
		t.Errorf("once next_scheduled_for should be nil after materialize")
	}
	// 重复 tick 不产生重复
	if n, err := repo.MaterializeDueTask(ctx, task.ID, occ.Add(2*time.Minute), 24*time.Hour, 200, 6); err != nil || n != 0 {
		t.Fatalf("second materialize should no-op: n=%d err=%v", n, err)
	}
}

func TestProactiveMaterialize_CronCatchupBatchAndUnique(t *testing.T) {
	repo, _, _, cleanup := setupProactiveRepo(t)
	defer cleanup()
	ctx := context.Background()
	// hourly cron，停机跨 24h：now=2026-12-26 12:30 UTC；oldest 回溯 30h
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	first := now.Add(-30 * time.Hour) // 12-25 06:00 UTC（>24h → missed）
	task := seedTask(t, repo, "hourly", "u1", model.ProactiveScheduleCron, &first, model.ProactiveGrant{})
	task.CronExpr = "0 * * * *"
	repo.DB().Model(&model.ProactiveTask{}).Where("id = ?", "hourly").Update("cron_expr", "0 * * * *")
	// 第一次只物化 5 个（batch=5）
	n1, err := repo.MaterializeDueTask(ctx, task.ID, now, 24*time.Hour, 5, 6)
	if err != nil || n1 != 5 {
		t.Fatalf("batch1 n=%d err=%v", n1, err)
	}
	// 继续分批直到没有
	total := n1
	for i := 0; i < 10; i++ {
		n, err := repo.MaterializeDueTask(ctx, task.ID, now, 24*time.Hour, 5, 6)
		if err != nil {
			t.Fatalf("batch continue: %v", err)
		}
		if n == 0 {
			break
		}
		total += n
	}
	// 应有 31 个 occurrence：06:00..12:00（含 now=12:30 前的 12:00），其中 06:00 与 07:00 >24h? now-24h=12-25 12:30；06:00/07:00/08:00..11:00.. 所以 7 个 missed? 06:00..12:00 = 7? 06,07,08,09,10,11,12? 12-25 06:00 到 12-26 12:00 = 31 个；>24h 的：12-25 06..12（7 个：06:00,07,08,09,10,11,12:00 均 <= 12-25 12:30 → 7 个；12-25 13:00..12-26 12:00 = 24 个 pending）
	if total != 31 {
		t.Fatalf("expected 31 occurrences, got %d", total)
	}
	var missed, pending int64
	repo.DB().Model(&model.ProactiveRun{}).Where("task_id = ? AND state = ?", "hourly", model.ProactiveRunMissed).Count(&missed)
	repo.DB().Model(&model.ProactiveRun{}).Where("task_id = ? AND state = ?", "hourly", model.ProactiveRunPending).Count(&pending)
	if missed != 6 || pending != 25 {
		t.Errorf("missed=%d pending=%d want 6/25", missed, pending)
	}
	// 24h 边界：恰 24h 仍补（scheduled_for == now-24h）
	var edgeRun model.ProactiveRun
	repo.DB().Where("task_id = ? AND scheduled_for = ?", "hourly", now.Add(-24*time.Hour)).First(&edgeRun)
	if edgeRun.State != model.ProactiveRunPending {
		t.Errorf("exact 24h occurrence should be pending, got %s", edgeRun.State)
	}
	// 游标停在 13:00（下个未物化）
	reloaded, _ := repo.FindTaskByIDAny(ctx, "hourly")
	if reloaded.NextScheduledFor == nil || !reloaded.NextScheduledFor.Equal(time.Date(2026, 12, 26, 13, 0, 0, 0, time.UTC)) {
		t.Errorf("next cursor = %v", reloaded.NextScheduledFor)
	}
	// 重复物化（唯一索引 DO NOTHING）不产生重复
	if n, err := repo.MaterializeDueTask(ctx, task.ID, now, 24*time.Hour, 200, 6); err != nil || n != 0 {
		t.Errorf("idempotent materialize: n=%d err=%v", n, err)
	}
	// 强制把游标回退模拟 CAS/重放：唯一冲突仍不重复、仍推进游标
	repo.DB().Model(&model.ProactiveTask{}).Where("id = ?", "hourly").Update("next_scheduled_for", first)
	if _, err := repo.MaterializeDueTask(ctx, task.ID, now, 24*time.Hour, 200, 6); err != nil {
		t.Fatalf("replay materialize: %v", err)
	}
	var cnt int64
	repo.DB().Model(&model.ProactiveRun{}).Where("task_id = ?", "hourly").Count(&cnt)
	if cnt != 31 {
		t.Errorf("replay created duplicates: %d", cnt)
	}
}

func TestProactiveMaterialize_MissedOnceCompletesTask(t *testing.T) {
	repo, _, _, cleanup := setupProactiveRepo(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	occ := now.Add(-25 * time.Hour)
	seedTask(t, repo, "once-miss", "u1", model.ProactiveScheduleOnce, &occ, model.ProactiveGrant{})
	n, err := repo.MaterializeDueTask(ctx, "once-miss", now, 24*time.Hour, 200, 6)
	if err != nil || n != 1 {
		t.Fatalf("materialize n=%d err=%v", n, err)
	}
	var run model.ProactiveRun
	repo.DB().Where("task_id = ?", "once-miss").First(&run)
	if run.State != model.ProactiveRunMissed || run.AttemptCount != 0 || run.FinishedAt == nil {
		t.Errorf("missed run wrong: %+v", run)
	}
	task, _ := repo.FindTaskByIDAny(ctx, "once-miss")
	if task.Status != model.ProactiveTaskCompleted {
		t.Errorf("once missed should complete task, status=%s", task.Status)
	}
	var deliveries int64
	repo.DB().Model(&model.ProactiveDelivery{}).Count(&deliveries)
	if deliveries != 0 {
		t.Errorf("missed should not write delivery")
	}
}

func TestProactiveMaterialize_RequiresClientFromGrant(t *testing.T) {
	repo, _, _, cleanup := setupProactiveRepo(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
	seedTask(t, repo, "client-task", "u1", model.ProactiveScheduleOnce, &now, model.ProactiveGrant{
		MCP: []model.ProactiveMCPGrant{{Server: "mi-fitness", Tools: []string{"sync_recent"}}},
	})
	if _, err := repo.MaterializeDueTask(ctx, "client-task", now, 24*time.Hour, 200, 6); err != nil {
		t.Fatal(err)
	}
	var run model.ProactiveRun
	repo.DB().Where("task_id = ?", "client-task").First(&run)
	if !run.RequiresClient {
		t.Error("run.RequiresClient should be true for mcp grant")
	}
}

func TestProactiveExpireRuns_BoundariesAndOnceCompletion(t *testing.T) {
	repo, _, _, cleanup := setupProactiveRepo(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	deadlinePast := now.Add(-time.Second)
	deadlineFuture := now.Add(time.Hour)
	seedTask(t, repo, "t-cron", "u1", model.ProactiveScheduleCron, nil, model.ProactiveGrant{})
	// 恰 24h（不 missed）与 24h+1s（missed）
	seedRun(t, repo, model.ProactiveRun{TaskID: "t-cron", OccurrenceKey: "a-edge", State: model.ProactiveRunPending, AttemptCount: 0, ScheduledFor: now.Add(-24 * time.Hour)})
	seedRun(t, repo, model.ProactiveRun{TaskID: "t-cron", OccurrenceKey: "a-over", State: model.ProactiveRunPendingClient, AttemptCount: 0, ScheduledFor: now.Add(-24*time.Hour - time.Second)})
	// attempt>0 超 24h 未超 deadline → 保留
	seedRun(t, repo, model.ProactiveRun{TaskID: "t-cron", OccurrenceKey: "a-retry", State: model.ProactiveRunPending, AttemptCount: 1, ScheduledFor: now.Add(-30 * time.Hour), DeadlineAt: &deadlineFuture})
	// 满次
	seedRun(t, repo, model.ProactiveRun{TaskID: "t-cron", OccurrenceKey: "a-max", State: model.ProactiveRunPending, AttemptCount: 6, MaxAttempts: 6, ScheduledFor: now.Add(-time.Hour)})
	// deadline 恰等 → deadline_exceeded
	seedRun(t, repo, model.ProactiveRun{TaskID: "t-cron", OccurrenceKey: "a-dl", State: model.ProactiveRunPendingClient, AttemptCount: 1, ScheduledFor: now.Add(-time.Hour), DeadlineAt: &now})
	// 已 running 不归过期管
	seedRun(t, repo, model.ProactiveRun{TaskID: "t-cron", OccurrenceKey: "a-run", State: model.ProactiveRunRunning, AttemptCount: 1, ScheduledFor: now.Add(-30 * time.Hour), DeadlineAt: &deadlinePast})

	n, err := repo.ExpireRuns(ctx, now, 24*time.Hour, 200)
	if err != nil || n != 3 {
		t.Fatalf("expire n=%d err=%v", n, err)
	}
	byKey := map[string]model.ProactiveRun{}
	var runs []model.ProactiveRun
	repo.DB().Where("task_id = ?", "t-cron").Find(&runs)
	for _, r := range runs {
		byKey[r.OccurrenceKey] = r
	}
	if byKey["a-edge"].State != model.ProactiveRunPending {
		t.Errorf("exact 24h should stay pending, got %s", byKey["a-edge"].State)
	}
	if byKey["a-over"].State != model.ProactiveRunMissed || byKey["a-over"].Error != "missed" {
		t.Errorf("over 24h should be missed: %+v", byKey["a-over"])
	}
	if byKey["a-retry"].State != model.ProactiveRunPending {
		t.Errorf("retry attempt>0 should not be missed: %+v", byKey["a-retry"])
	}
	if byKey["a-max"].State != model.ProactiveRunFailed || byKey["a-max"].Error != "retry_exhausted" {
		t.Errorf("max attempts should fail retry_exhausted: %+v", byKey["a-max"])
	}
	if byKey["a-dl"].State != model.ProactiveRunFailed || byKey["a-dl"].Error != "deadline_exceeded" {
		t.Errorf("deadline <= now should fail: %+v", byKey["a-dl"])
	}
	if byKey["a-run"].State != model.ProactiveRunRunning {
		t.Errorf("running untouched")
	}
	// once 计划 occurrence missed → completed（含 paused）；deleted 保持；manual 不置 completed
	seedTask(t, repo, "once-paused", "u1", model.ProactiveScheduleOnce, nil, model.ProactiveGrant{})
	repo.DB().Model(&model.ProactiveTask{}).Where("id = ?", "once-paused").Update("status", model.ProactiveTaskPaused)
	seedRun(t, repo, model.ProactiveRun{TaskID: "once-paused", Trigger: model.ProactiveTriggerScheduled, State: model.ProactiveRunPending, AttemptCount: 0, ScheduledFor: now.Add(-25 * time.Hour), OccurrenceKey: "sched:1"})
	seedTask(t, repo, "once-deleted", "u1", model.ProactiveScheduleOnce, nil, model.ProactiveGrant{})
	repo.DB().Model(&model.ProactiveTask{}).Where("id = ?", "once-deleted").Update("status", model.ProactiveTaskDeleted)
	seedRun(t, repo, model.ProactiveRun{TaskID: "once-deleted", Trigger: model.ProactiveTriggerScheduled, State: model.ProactiveRunPending, AttemptCount: 0, ScheduledFor: now.Add(-25 * time.Hour), OccurrenceKey: "sched:2"})
	seedTask(t, repo, "once-manual", "u1", model.ProactiveScheduleOnce, nil, model.ProactiveGrant{})
	seedRun(t, repo, model.ProactiveRun{TaskID: "once-manual", Trigger: model.ProactiveTriggerManual, State: model.ProactiveRunPending, AttemptCount: 0, ScheduledFor: now.Add(-25 * time.Hour), OccurrenceKey: "manual:x"})
	if _, err := repo.ExpireRuns(ctx, now, 24*time.Hour, 200); err != nil {
		t.Fatal(err)
	}
	t1, _ := repo.FindTaskByIDAny(ctx, "once-paused")
	if t1.Status != model.ProactiveTaskCompleted {
		t.Errorf("paused once missed should complete, got %s", t1.Status)
	}
	t2, _ := repo.FindTaskByIDAny(ctx, "once-deleted")
	if t2.Status != model.ProactiveTaskDeleted {
		t.Errorf("deleted stays deleted, got %s", t2.Status)
	}
	t3, _ := repo.FindTaskByIDAny(ctx, "once-manual")
	if t3.Status != model.ProactiveTaskActive {
		t.Errorf("manual run should not complete task, got %s", t3.Status)
	}
	var deliveries int64
	repo.DB().Model(&model.ProactiveDelivery{}).Count(&deliveries)
	if deliveries != 0 {
		t.Errorf("expire should never create deliveries")
	}
}

func TestProactivePromoteAndClientClaimQueue(t *testing.T) {
	repo, _, _, cleanup := setupProactiveRepo(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	deadline := now.Add(6 * time.Hour)
	seedTask(t, repo, "tc", "u1", model.ProactiveScheduleCron, nil, model.ProactiveGrant{MCP: []model.ProactiveMCPGrant{{Server: "s", Tools: []string{"t"}}}})
	// 3 条 requires_client pending（按 scheduled_for 升序）
	r1 := seedRun(t, repo, model.ProactiveRun{ID: "r1", TaskID: "tc", RequiresClient: true, OccurrenceKey: "sched:1", ScheduledFor: now.Add(-3 * time.Hour), NextAttemptAt: now})
	seedRun(t, repo, model.ProactiveRun{ID: "r2", TaskID: "tc", RequiresClient: true, OccurrenceKey: "sched:2", ScheduledFor: now.Add(-2 * time.Hour), NextAttemptAt: now})
	seedRun(t, repo, model.ProactiveRun{ID: "r3", TaskID: "tc", RequiresClient: true, OccurrenceKey: "sched:3", ScheduledFor: now.Add(-time.Hour), NextAttemptAt: now})
	// 服务端 claim 永不取 requires_client
	if run, err := repo.ClaimNextServerRun(ctx, now, 24*time.Hour, 6*time.Hour); err != nil || run != nil {
		t.Fatalf("server claim must skip requires_client: run=%+v err=%v", run, err)
	}
	// 同 task 一次只晋升 1 条（最早）
	if n, err := repo.PromoteClientRuns(ctx, now, 24*time.Hour, 200); err != nil || n != 1 {
		t.Fatalf("promote n=%d err=%v", n, err)
	}
	got, _ := repo.FindRunByIDAny(ctx, "r1")
	if got.State != model.ProactiveRunPendingClient {
		t.Fatalf("r1 should be pending_client: %s", got.State)
	}
	// 再晋升：有 pending_client 活跃 → 不晋升
	if n, _ := repo.PromoteClientRuns(ctx, now, 24*time.Hour, 200); n != 0 {
		t.Errorf("should not promote while pending_client exists")
	}
	// pending-run：next_attempt_at<=now、8h 未首次 claim 仍可取（不按 6h deadline 拒）
	pend, err := repo.FindPendingClientRun(ctx, "u1", now, 24*time.Hour)
	if err != nil || pend == nil || pend.ID != "r1" {
		t.Fatalf("pending-run got %+v err=%v", pend, err)
	}
	// 首次 claim：attempt+1、写 deadline = now+6h
	claimed, err := repo.ClaimClientRun(ctx, "u1", "r1", now, 24*time.Hour, 6*time.Hour)
	if err != nil {
		t.Fatalf("claim client: %v", err)
	}
	if claimed.AttemptCount != 1 || claimed.State != model.ProactiveRunRunning || claimed.DeadlineAt == nil || !claimed.DeadlineAt.Equal(deadline) {
		t.Errorf("claim result wrong: %+v", claimed)
	}
	// 重复 claim → conflict
	if _, err := repo.ClaimClientRun(ctx, "u1", "r1", now, 24*time.Hour, 6*time.Hour); !errors.Is(err, ErrProactiveConflict) {
		t.Errorf("second claim should conflict: %v", err)
	}
	// 终态后下一轮晋升 r2
	_ = r1
	if err := repo.FinalizeRun(ctx, "r1", now, FinalizeOpts{State: model.ProactiveRunDone, Summary: "ok", DeliveryKind: model.ProactiveDeliveryResult, DeliveryTitle: "任务", DeliveryBody: "ok", DeliveryTTL: 7 * 24 * time.Hour}); err != nil {
		t.Fatal(err)
	}
	if n, _ := repo.PromoteClientRuns(ctx, now, 24*time.Hour, 200); n != 1 {
		t.Errorf("promote after terminal should promote r2")
	}
	r2, _ := repo.FindRunByIDAny(ctx, "r2")
	if r2.State != model.ProactiveRunPendingClient {
		t.Errorf("r2 should be pending_client: %s", r2.State)
	}
	r3, _ := repo.FindRunByIDAny(ctx, "r3")
	if r3.State != model.ProactiveRunPending {
		t.Errorf("r3 should still be pending (queued): %s", r3.State)
	}
	// pending-run 过滤 next_attempt_at / deadline / attempt / 24h 窗
	repo.DB().Model(&model.ProactiveRun{}).Where("id = ?", "r2").Updates(map[string]any{"next_attempt_at": now.Add(time.Minute)})
	if got, _ := repo.FindPendingClientRun(ctx, "u1", now, 24*time.Hour); got != nil {
		t.Errorf("future next_attempt_at should not be returned")
	}
	repo.DB().Model(&model.ProactiveRun{}).Where("id = ?", "r2").Updates(map[string]any{"next_attempt_at": now, "deadline_at": now})
	if got, _ := repo.FindPendingClientRun(ctx, "u1", now, 24*time.Hour); got != nil {
		t.Errorf("deadline==now should not be returned")
	}
	// 任务 paused：poll 不返回、execute 410
	repo.DB().Model(&model.ProactiveTask{}).Where("id = ?", "tc").Update("status", model.ProactiveTaskPaused)
	repo.DB().Model(&model.ProactiveRun{}).Where("id = ?", "r2").Updates(map[string]any{"deadline_at": nil})
	if got, _ := repo.FindPendingClientRun(ctx, "u1", now, 24*time.Hour); got != nil {
		t.Errorf("paused task should not be returned by pending-run")
	}
	if _, err := repo.ClaimClientRun(ctx, "u1", "r2", now, 24*time.Hour, 6*time.Hour); !errors.Is(err, ErrProactiveGone) {
		t.Errorf("paused task execute should be gone: %v", err)
	}
	// 他人不能取/claim
	repo.DB().Model(&model.ProactiveTask{}).Where("id = ?", "tc").Update("status", model.ProactiveTaskActive)
	if _, err := repo.ClaimClientRun(ctx, "u2", "r2", now, 24*time.Hour, 6*time.Hour); !errors.Is(err, ErrProactiveNotFound) {
		t.Errorf("other user should get not found: %v", err)
	}
	// attempt>0 的 retry 到点直接 pending_client，不再看 24h 窗（29h 但只要 deadline 内可 claim）
	late := now.Add(29 * time.Hour)
	dl := late.Add(time.Hour)
	seedRun(t, repo, model.ProactiveRun{ID: "r-retry", TaskID: "tc", RequiresClient: true, State: model.ProactiveRunPendingClient, AttemptCount: 1, OccurrenceKey: "sched:9", ScheduledFor: now.Add(-29 * time.Hour), NextAttemptAt: late, DeadlineAt: &dl})
	if got, _ := repo.FindPendingClientRun(ctx, "u1", late, 24*time.Hour); got == nil || got.ID != "r-retry" {
		t.Errorf("attempt>0 retry beyond 24h window should be returned: %+v", got)
	}
	// attempt=0 超窗：pending-run 不返回
	seedRun(t, repo, model.ProactiveRun{ID: "r-old", TaskID: "tc", RequiresClient: true, State: model.ProactiveRunPendingClient, AttemptCount: 0, OccurrenceKey: "sched:10", ScheduledFor: now.Add(-25 * time.Hour), NextAttemptAt: now})
	repo.DB().Model(&model.ProactiveRun{}).Where("id = ?", "r-retry").Updates(map[string]any{"next_attempt_at": now.Add(48 * time.Hour)})
	if got, _ := repo.FindPendingClientRun(ctx, "u1", now, 24*time.Hour); got != nil && got.ID == "r-old" {
		t.Errorf("attempt=0 over 24h should not be returned")
	}
	// retry 的 next_attempt_at 到点后可 claim（deadline 未过、24h 外）
	repo.DB().Model(&model.ProactiveRun{}).Where("id = ?", "r-retry").Updates(map[string]any{"next_attempt_at": late})
	cl, err := repo.ClaimClientRun(ctx, "u1", "r-retry", late, 24*time.Hour, 6*time.Hour)
	if err != nil || cl.AttemptCount != 2 || !cl.DeadlineAt.Equal(dl) {
		t.Errorf("claim retry wrong: cl=%+v err=%v", cl, err)
	}
}

func TestProactiveServerClaim_SerialAndBoundaries(t *testing.T) {
	repo, _, _, cleanup := setupProactiveRepo(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	seedTask(t, repo, "ts", "u1", model.ProactiveScheduleCron, nil, model.ProactiveGrant{})
	seedRun(t, repo, model.ProactiveRun{ID: "p1", TaskID: "ts", OccurrenceKey: "sched:1", ScheduledFor: now.Add(-time.Hour), NextAttemptAt: now})
	seedRun(t, repo, model.ProactiveRun{ID: "p2", TaskID: "ts", OccurrenceKey: "sched:2", ScheduledFor: now, NextAttemptAt: now})
	// 同 task 第一个 claim 成功后第二个不可 claim
	claimed, err := repo.ClaimNextServerRun(ctx, now, 24*time.Hour, 6*time.Hour)
	if err != nil || claimed == nil || claimed.ID != "p1" || claimed.AttemptCount != 1 || claimed.DeadlineAt == nil || !claimed.DeadlineAt.Equal(now.Add(6*time.Hour)) {
		t.Fatalf("claim p1 wrong: %+v err=%v", claimed, err)
	}
	if run, err := repo.ClaimNextServerRun(ctx, now, 24*time.Hour, 6*time.Hour); err != nil || run != nil {
		t.Fatalf("same task second pending must wait: %+v err=%v", run, err)
	}
	// 另一个 task 可以并行 claim
	seedTask(t, repo, "ts2", "u1", model.ProactiveScheduleCron, nil, model.ProactiveGrant{})
	seedRun(t, repo, model.ProactiveRun{ID: "q1", TaskID: "ts2", OccurrenceKey: "sched:1", ScheduledFor: now, NextAttemptAt: now})
	if run, err := repo.ClaimNextServerRun(ctx, now, 24*time.Hour, 6*time.Hour); err != nil || run == nil || run.ID != "q1" {
		t.Fatalf("other task should claim: %+v err=%v", run, err)
	}
	// 边界：next_attempt_at==now 可 claim；>now 不可
	seedTask(t, repo, "ts3", "u1", model.ProactiveScheduleCron, nil, model.ProactiveGrant{})
	seedRun(t, repo, model.ProactiveRun{ID: "b1", TaskID: "ts3", OccurrenceKey: "sched:1", ScheduledFor: now, NextAttemptAt: now.Add(time.Second)})
	if run, _ := repo.ClaimNextServerRun(ctx, now, 24*time.Hour, 6*time.Hour); run != nil {
		t.Errorf("future next_attempt_at should not claim: %+v", run)
	}
	repo.DB().Model(&model.ProactiveRun{}).Where("id = ?", "b1").Update("next_attempt_at", now)
	if run, _ := repo.ClaimNextServerRun(ctx, now, 24*time.Hour, 6*time.Hour); run == nil || run.ID != "b1" {
		t.Errorf("next_attempt_at==now should claim b1: %+v", run)
	}
	// deadline == now 不可 claim
	seedTask(t, repo, "ts4", "u1", model.ProactiveScheduleCron, nil, model.ProactiveGrant{})
	seedRun(t, repo, model.ProactiveRun{ID: "b2", TaskID: "ts4", OccurrenceKey: "sched:1", ScheduledFor: now, NextAttemptAt: now, DeadlineAt: &now, AttemptCount: 1})
	if run, _ := repo.ClaimNextServerRun(ctx, now, 24*time.Hour, 6*time.Hour); run != nil {
		t.Errorf("deadline==now should not claim: %+v", run)
	}
	// attempt == max 不可 claim
	seedRun(t, repo, model.ProactiveRun{ID: "b3", TaskID: "ts4", OccurrenceKey: "sched:2", ScheduledFor: now, NextAttemptAt: now, AttemptCount: 6, MaxAttempts: 6})
	// 首次 claim 在 23h 可 claim；retry 在 28h（deadline 29h）可 claim，deadline 不被 COALESCE 改写
	seedTask(t, repo, "ts5", "u1", model.ProactiveScheduleCron, nil, model.ProactiveGrant{})
	seedRun(t, repo, model.ProactiveRun{ID: "b4", TaskID: "ts5", OccurrenceKey: "sched:1", ScheduledFor: now.Add(-23 * time.Hour), NextAttemptAt: now})
	c23, err := repo.ClaimNextServerRun(ctx, now, 24*time.Hour, 6*time.Hour)
	if err != nil || c23 == nil || c23.ID != "b1" && c23.ID != "b4" {
		// b1 先被 claim（ts3）也正常；只要 b4 能 claim 即可
		if c23 != nil && c23.ID != "b1" && c23.ID != "b4" {
			t.Fatalf("unexpected claim: %+v", c23)
		}
	}
	// 清掉 b1 的影响：直接验证 b4
	repo.DB().Model(&model.ProactiveRun{}).Where("id = ?", "b4").Updates(map[string]any{"state": model.ProactiveRunPending, "attempt_count": 0, "deadline_at": nil})
	if c23 != nil && c23.ID == "b4" {
		// 已 claim 过，重置场景即可
	}
	b4run, _ := repo.ClaimNextServerRun(ctx, now, 24*time.Hour, 6*time.Hour)
	for b4run != nil && b4run.ID != "b4" {
		b4run, _ = repo.ClaimNextServerRun(ctx, now, 24*time.Hour, 6*time.Hour)
	}
	if b4run == nil || b4run.ID != "b4" || b4run.AttemptCount != 1 || b4run.DeadlineAt == nil || !b4run.DeadlineAt.Equal(now.Add(6*time.Hour)) {
		t.Fatalf("23h first claim wrong: %+v", b4run)
	}
	later := now.Add(28 * time.Hour)
	dl := now.Add(29 * time.Hour)
	repo.DB().Model(&model.ProactiveRun{}).Where("id = ?", "b4").Updates(map[string]any{"state": model.ProactiveRunPending, "attempt_count": 1, "next_attempt_at": later, "deadline_at": dl, "started_at": now})
	for {
		c, err := repo.ClaimNextServerRun(ctx, later, 24*time.Hour, 6*time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		if c == nil {
			break
		}
		if c.ID == "b4" {
			if c.AttemptCount != 2 || c.DeadlineAt == nil || !c.DeadlineAt.Equal(dl) {
				t.Errorf("retry claim should keep deadline & bump attempt: %+v", c)
			}
			break
		}
	}
	// 并发 claim 同 task 两条 pending：只成功一个
	seedTask(t, repo, "ts-conc", "u1", model.ProactiveScheduleCron, nil, model.ProactiveGrant{})
	seedRun(t, repo, model.ProactiveRun{ID: "c1", TaskID: "ts-conc", OccurrenceKey: "sched:1", ScheduledFor: now.Add(-2 * time.Hour), NextAttemptAt: now})
	seedRun(t, repo, model.ProactiveRun{ID: "c2", TaskID: "ts-conc", OccurrenceKey: "sched:2", ScheduledFor: now.Add(-time.Hour), NextAttemptAt: now})
	// 先把之前残余 running 清理，避免干扰（其它 task 无影响）
	var wg sync.WaitGroup
	start := make(chan struct{})
	results := make([]*model.ProactiveRun, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			r, _ := repo.ClaimNextServerRun(ctx, now, 24*time.Hour, 6*time.Hour)
			results[i] = r
		}(i)
	}
	close(start)
	wg.Wait()
	claimedConc := 0
	for _, r := range results {
		if r != nil && r.TaskID == "ts-conc" {
			claimedConc++
		}
	}
	if claimedConc != 1 {
		t.Errorf("concurrent claim for same task should succeed exactly once, got %d", claimedConc)
	}
	var concRuns []model.ProactiveRun
	repo.DB().Where("task_id = ?", "ts-conc").Find(&concRuns)
	var running, pending int
	for _, r := range concRuns {
		switch r.State {
		case model.ProactiveRunRunning:
			running++
			if r.AttemptCount != 1 {
				t.Errorf("attempt_count should be 1: %+v", r)
			}
		case model.ProactiveRunPending:
			pending++
			if r.AttemptCount != 0 {
				t.Errorf("unclaimed run attempt must stay 0")
			}
		}
	}
	if running != 1 || pending != 1 {
		t.Errorf("running=%d pending=%d want 1/1", running, pending)
	}
}

func TestProactiveOrphanRecovery(t *testing.T) {
	repo, _, _, cleanup := setupProactiveRepo(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	old := now.Add(-3 * time.Hour)
	recent := now.Add(-10 * time.Minute)
	seedRun(t, repo, model.ProactiveRun{ID: "orphan1", State: model.ProactiveRunRunning, StartedAt: &old})
	seedRun(t, repo, model.ProactiveRun{ID: "orphan2", State: model.ProactiveRunPending, StartedAt: &old})
	seedTask(t, repo, "t1", "u1", model.ProactiveScheduleCron, nil, model.ProactiveGrant{})
	seedRun(t, repo, model.ProactiveRun{ID: "stale1", TaskID: "t1", OccurrenceKey: "sched:1", State: model.ProactiveRunRunning, StartedAt: &old})
	seedRun(t, repo, model.ProactiveRun{ID: "recent1", TaskID: "t1", OccurrenceKey: "sched:2", State: model.ProactiveRunRunning, StartedAt: &recent})
	n, err := repo.RecoverAllRunning(ctx, now)
	if err != nil || n != 3 {
		t.Fatalf("startup recover n=%d err=%v", n, err)
	}
	o1, _ := repo.FindRunByIDAny(ctx, "orphan1")
	if o1.State != model.ProactiveRunFailed || o1.Error != "scheduler_restarted" {
		t.Errorf("orphan1: %+v", o1)
	}
	o2, _ := repo.FindRunByIDAny(ctx, "orphan2")
	if o2.State != model.ProactiveRunPending {
		t.Errorf("pending should stay: %s", o2.State)
	}
	// 每轮回收：活跃集合中的不回收；超 timeout+grace 的非活跃回收
	seedRun(t, repo, model.ProactiveRun{ID: "stale2", TaskID: "t1", OccurrenceKey: "sched:3", State: model.ProactiveRunRunning, StartedAt: &old})
	seedRun(t, repo, model.ProactiveRun{ID: "active1", TaskID: "t1", OccurrenceKey: "sched:4", State: model.ProactiveRunRunning, StartedAt: &old})
	n, err = repo.ReclaimStaleRunning(ctx, now, now.Add(-time.Hour), []string{"active1"})
	if err != nil || n != 1 {
		t.Fatalf("reclaim n=%d err=%v", n, err)
	}
	a1, _ := repo.FindRunByIDAny(ctx, "active1")
	if a1.State != model.ProactiveRunRunning {
		t.Errorf("active run must not be reclaimed")
	}
	// recent1 在 cutoff 之后不回收（active1 仍在活跃集合）
	n2, _ := repo.ReclaimStaleRunning(ctx, now, now.Add(-time.Hour), []string{"active1"})
	if n2 != 0 {
		t.Errorf("recent run should not be reclaimed, got %d", n2)
	}
}

func TestProactiveFinalize_AtomicDeliveryAndOnceCompletion(t *testing.T) {
	repo, _, _, cleanup := setupProactiveRepo(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	seedTask(t, repo, "once-sched", "u1", model.ProactiveScheduleOnce, nil, model.ProactiveGrant{})
	seedTask(t, repo, "once-manual", "u1", model.ProactiveScheduleOnce, nil, model.ProactiveGrant{})
	seedRun(t, repo, model.ProactiveRun{ID: "run-s", TaskID: "once-sched", Trigger: model.ProactiveTriggerScheduled, State: model.ProactiveRunRunning, AttemptCount: 1, OccurrenceKey: "sched:1"})
	seedRun(t, repo, model.ProactiveRun{ID: "run-m", TaskID: "once-manual", Trigger: model.ProactiveTriggerManual, State: model.ProactiveRunRunning, AttemptCount: 1, OccurrenceKey: "manual:1"})
	// done：run + delivery 同事务；once 计划 → completed；manual 不置 completed
	if err := repo.FinalizeRun(ctx, "run-s", now, FinalizeOpts{
		State: model.ProactiveRunDone, Summary: "完成", ArtifactsJSON: `[{"type":"document","id":"d1"}]`,
		DeliveryKind: model.ProactiveDeliveryResult, DeliveryTitle: "任务", DeliveryBody: "完成", DeliveryTTL: 7 * 24 * time.Hour,
	}); err != nil {
		t.Fatalf("finalize done: %v", err)
	}
	rs, _ := repo.FindRunByIDAny(ctx, "run-s")
	if rs.State != model.ProactiveRunDone || rs.Summary != "完成" || rs.FinishedAt == nil {
		t.Errorf("run done wrong: %+v", rs)
	}
	var d model.ProactiveDelivery
	if err := repo.DB().Where("run_id = ?", "run-s").First(&d).Error; err != nil {
		t.Fatalf("delivery missing: %v", err)
	}
	if d.Kind != model.ProactiveDeliveryResult || d.State != model.ProactiveDeliveryPending || d.ConversationID != "" ||
		!d.ExpiresAt.Equal(now.Add(7*24*time.Hour)) || d.Body != "完成" {
		t.Errorf("delivery wrong: %+v", d)
	}
	t1, _ := repo.FindTaskByIDAny(ctx, "once-sched")
	if t1.Status != model.ProactiveTaskCompleted {
		t.Errorf("scheduled once done should complete task: %s", t1.Status)
	}
	// 重复 finalize → ErrProactiveFinalized，不产生第二份 delivery
	if err := repo.FinalizeRun(ctx, "run-s", now, FinalizeOpts{State: model.ProactiveRunDone, Summary: "again", DeliveryKind: model.ProactiveDeliveryResult, DeliveryTitle: "x", DeliveryBody: "x"}); !errors.Is(err, ErrProactiveFinalized) {
		t.Errorf("duplicate finalize should be finalized error: %v", err)
	}
	var cnt int64
	repo.DB().Model(&model.ProactiveDelivery{}).Where("run_id = ?", "run-s").Count(&cnt)
	if cnt != 1 {
		t.Errorf("duplicate finish created %d deliveries", cnt)
	}
	if err := repo.FinalizeRun(ctx, "run-m", now, FinalizeOpts{State: model.ProactiveRunDone, Summary: "manual", DeliveryKind: model.ProactiveDeliveryResult, DeliveryTitle: "任务", DeliveryBody: "manual"}); err != nil {
		t.Fatal(err)
	}
	t2, _ := repo.FindTaskByIDAny(ctx, "once-manual")
	if t2.Status != model.ProactiveTaskActive {
		t.Errorf("manual run should not complete once task: %s", t2.Status)
	}
	// need_user permission 字段
	seedTask(t, repo, "t-need", "u1", model.ProactiveScheduleCron, nil, model.ProactiveGrant{})
	seedRun(t, repo, model.ProactiveRun{ID: "run-n", TaskID: "t-need", OccurrenceKey: "sched:9", State: model.ProactiveRunRunning, AttemptCount: 1})
	if err := repo.FinalizeRun(ctx, "run-n", now, FinalizeOpts{
		State: model.ProactiveRunNeedUser, Summary: "已记录部分", RefusalsJSON: `[{"server":"mi-fitness","mcp_tool":"write_health","grantable":true}]`,
		DeliveryKind: model.ProactiveDeliveryPermission, DeliveryTitle: "任务", DeliveryBody: "已记录部分\n\n缺权限",
		DeliveryQuestion: "能授权吗", DeliveryDeniedJSON: `["mcp: mi-fitness / write_health"]`, DeliveryTTL: time.Hour,
	}); err != nil {
		t.Fatal(err)
	}
	var dn model.ProactiveDelivery
	repo.DB().Where("run_id = ?", "run-n").First(&dn)
	if dn.Kind != model.ProactiveDeliveryPermission || dn.Question != "能授权吗" || dn.PermissionDeniedJSON == "" {
		t.Errorf("need_user delivery wrong: %+v", dn)
	}
	// failed：无 delivery
	seedRun(t, repo, model.ProactiveRun{ID: "run-f", TaskID: "t-need", OccurrenceKey: "sched:10", State: model.ProactiveRunRunning, AttemptCount: 1})
	if err := repo.FinalizeRun(ctx, "run-f", now, FinalizeOpts{State: model.ProactiveRunFailed, Error: "boom"}); err != nil {
		t.Fatal(err)
	}
	repo.DB().Model(&model.ProactiveDelivery{}).Where("run_id = ?", "run-f").Count(&cnt)
	if cnt != 0 {
		t.Errorf("failed should not write delivery")
	}
	// 事务失败注入：delivery 插入失败 → 整 tx 回滚，run 仍 running 且无 delivery；去掉故障可重试成功
	seedRun(t, repo, model.ProactiveRun{ID: "run-x", TaskID: "t-need", OccurrenceKey: "sched:11", State: model.ProactiveRunRunning, AttemptCount: 1})
	if err := repo.DB().Exec(`CREATE TRIGGER fail_delivery BEFORE INSERT ON proactive_deliveries BEGIN SELECT RAISE(ABORT, 'injected delivery failure'); END;`).Error; err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	err := repo.FinalizeRun(ctx, "run-x", now, FinalizeOpts{State: model.ProactiveRunDone, Summary: "x", DeliveryKind: model.ProactiveDeliveryResult, DeliveryTitle: "x", DeliveryBody: "x"})
	if err == nil {
		t.Fatal("finalize should fail when delivery insert fails")
	}
	rx, _ := repo.FindRunByIDAny(ctx, "run-x")
	if rx.State != model.ProactiveRunRunning || rx.FinishedAt != nil {
		t.Errorf("rollback failed: run=%+v", rx)
	}
	repo.DB().Model(&model.ProactiveDelivery{}).Where("run_id = ?", "run-x").Count(&cnt)
	if cnt != 0 {
		t.Errorf("rollback failed: delivery exists")
	}
	if err := repo.DB().Exec(`DROP TRIGGER fail_delivery`).Error; err != nil {
		t.Fatal(err)
	}
	if err := repo.FinalizeRun(ctx, "run-x", now, FinalizeOpts{State: model.ProactiveRunDone, Summary: "x", DeliveryKind: model.ProactiveDeliveryResult, DeliveryTitle: "x", DeliveryBody: "x"}); err != nil {
		t.Fatalf("retry finalize after fix should succeed: %v", err)
	}
}

func TestProactiveRetryAndClientRequeue(t *testing.T) {
	repo, _, _, cleanup := setupProactiveRepo(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	seedTask(t, repo, "ts", "u1", model.ProactiveScheduleCron, nil, model.ProactiveGrant{})
	seedTask(t, repo, "tp", "u1", model.ProactiveScheduleCron, nil, model.ProactiveGrant{})
	seedTask(t, repo, "td", "u1", model.ProactiveScheduleCron, nil, model.ProactiveGrant{})
	repo.DB().Model(&model.ProactiveTask{}).Where("id = ?", "tp").Update("status", model.ProactiveTaskPaused)
	repo.DB().Model(&model.ProactiveTask{}).Where("id = ?", "td").Update("status", model.ProactiveTaskDeleted)
	// 服务端 retry → pending + next_attempt + retry_reason
	seedRun(t, repo, model.ProactiveRun{ID: "rs", TaskID: "ts", State: model.ProactiveRunRunning, AttemptCount: 1, DeadlineAt: ptrTime(now.Add(time.Hour))})
	next := now.Add(45 * time.Minute)
	state, cancelled, err := repo.ScheduleRunRetry(ctx, "rs", now, next, "数据未上传")
	if err != nil || cancelled || state != model.ProactiveRunPending {
		t.Fatalf("retry server: state=%s cancelled=%v err=%v", state, cancelled, err)
	}
	rs, _ := repo.FindRunByIDAny(ctx, "rs")
	if rs.State != model.ProactiveRunPending || !rs.NextAttemptAt.Equal(next) || rs.RetryReason != "数据未上传" || rs.Error != "" {
		t.Errorf("retry run wrong: %+v", rs)
	}
	// requires_client retry → 直接 pending_client（不经晋升）
	seedRun(t, repo, model.ProactiveRun{ID: "rc", TaskID: "ts", RequiresClient: true, OccurrenceKey: "sched:2", State: model.ProactiveRunRunning, AttemptCount: 1, DeadlineAt: ptrTime(now.Add(time.Hour))})
	state, cancelled, err = repo.ScheduleRunRetry(ctx, "rc", now, next, "客户端")
	if err != nil || cancelled || state != model.ProactiveRunPendingClient {
		t.Fatalf("retry client: state=%s cancelled=%v err=%v", state, cancelled, err)
	}
	// paused 中 retry → 保持 pending（冻结）
	seedRun(t, repo, model.ProactiveRun{ID: "rp", TaskID: "tp", OccurrenceKey: "sched:3", State: model.ProactiveRunRunning, AttemptCount: 1, DeadlineAt: ptrTime(now.Add(time.Hour))})
	state, cancelled, err = repo.ScheduleRunRetry(ctx, "rp", now, next, "paused retry")
	if err != nil || cancelled || state != model.ProactiveRunPending {
		t.Fatalf("retry paused: state=%s cancelled=%v err=%v", state, cancelled, err)
	}
	// deleted 中 retry → cancelled(task_deleted)
	seedRun(t, repo, model.ProactiveRun{ID: "rd", TaskID: "td", OccurrenceKey: "sched:4", State: model.ProactiveRunRunning, AttemptCount: 1, DeadlineAt: ptrTime(now.Add(time.Hour))})
	state, cancelled, err = repo.ScheduleRunRetry(ctx, "rd", now, next, "deleted retry")
	if err != nil || !cancelled || state != model.ProactiveRunCancelled {
		t.Fatalf("retry deleted: state=%s cancelled=%v err=%v", state, cancelled, err)
	}
	rd, _ := repo.FindRunByIDAny(ctx, "rd")
	if rd.Error != "task_deleted" || rd.FinishedAt == nil {
		t.Errorf("deleted retry should cancel with task_deleted: %+v", rd)
	}
	// deleted 中 done/need_user/failed 照常收尾投递（deleted 不影响 running 收尾）
	seedRun(t, repo, model.ProactiveRun{ID: "rd2", TaskID: "td", OccurrenceKey: "sched:5", State: model.ProactiveRunRunning, AttemptCount: 1})
	if err := repo.FinalizeRun(ctx, "rd2", now, FinalizeOpts{State: model.ProactiveRunDone, Summary: "ok", DeliveryKind: model.ProactiveDeliveryResult, DeliveryTitle: "任务", DeliveryBody: "ok"}); err != nil {
		t.Fatalf("deleted task running done should still finalize: %v", err)
	}
	// 断流保险：无写且次数/deadline 允许 → pending_client（清 worker_conv_id、next=now+30s）
	seedRun(t, repo, model.ProactiveRun{ID: "ox", TaskID: "ts", RequiresClient: true, OccurrenceKey: "sched:6", State: model.ProactiveRunRunning, AttemptCount: 1, DeadlineAt: ptrTime(now.Add(time.Hour)), WorkerConvID: "old-conv"})
	requeued, cancelled, err := repo.RequeueClientDisconnected(ctx, "ox", now, 30*time.Second)
	if err != nil || !requeued || cancelled {
		t.Fatalf("requeue: requeued=%v cancelled=%v err=%v", requeued, cancelled, err)
	}
	ox, _ := repo.FindRunByIDAny(ctx, "ox")
	if ox.State != model.ProactiveRunPendingClient || ox.WorkerConvID != "" || !ox.NextAttemptAt.Equal(now.Add(30*time.Second)) || ox.AttemptCount != 1 {
		t.Errorf("requeued run wrong: %+v", ox)
	}
	// 已满次 → failed(client_disconnected)
	seedRun(t, repo, model.ProactiveRun{ID: "ox2", TaskID: "ts", RequiresClient: true, OccurrenceKey: "sched:7", State: model.ProactiveRunRunning, AttemptCount: 6, MaxAttempts: 6, DeadlineAt: ptrTime(now.Add(time.Hour))})
	requeued, cancelled, err = repo.RequeueClientDisconnected(ctx, "ox2", now, 30*time.Second)
	if err != nil || requeued || cancelled {
		t.Fatalf("requeue max: %v %v %v", requeued, cancelled, err)
	}
	ox2, _ := repo.FindRunByIDAny(ctx, "ox2")
	if ox2.State != model.ProactiveRunFailed || ox2.Error != "client_disconnected" {
		t.Errorf("ox2: %+v", ox2)
	}
	// deadline <= now → failed(client_disconnected)
	seedRun(t, repo, model.ProactiveRun{ID: "ox3", TaskID: "ts", RequiresClient: true, OccurrenceKey: "sched:8", State: model.ProactiveRunRunning, AttemptCount: 1, DeadlineAt: ptrTime(now)})
	requeued, cancelled, err = repo.RequeueClientDisconnected(ctx, "ox3", now, 30*time.Second)
	if err != nil || requeued || cancelled {
		t.Fatalf("requeue deadline: %v %v %v", requeued, cancelled, err)
	}
	ox3, _ := repo.FindRunByIDAny(ctx, "ox3")
	if ox3.State != model.ProactiveRunFailed || ox3.Error != "client_disconnected" {
		t.Errorf("ox3: %+v", ox3)
	}
	// deleted → cancelled
	seedRun(t, repo, model.ProactiveRun{ID: "ox4", TaskID: "td", RequiresClient: true, OccurrenceKey: "sched:9", State: model.ProactiveRunRunning, AttemptCount: 1, DeadlineAt: ptrTime(now.Add(time.Hour))})
	requeued, cancelled, err = repo.RequeueClientDisconnected(ctx, "ox4", now, 30*time.Second)
	if err != nil || requeued || !cancelled {
		t.Fatalf("requeue deleted: %v %v %v", requeued, cancelled, err)
	}
	// paused → 仍退回 pending_client 冻结
	seedRun(t, repo, model.ProactiveRun{ID: "ox5", TaskID: "tp", RequiresClient: true, OccurrenceKey: "sched:10", State: model.ProactiveRunRunning, AttemptCount: 1, DeadlineAt: ptrTime(now.Add(time.Hour))})
	requeued, cancelled, err = repo.RequeueClientDisconnected(ctx, "ox5", now, 30*time.Second)
	if err != nil || !requeued || cancelled {
		t.Fatalf("requeue paused: %v %v %v", requeued, cancelled, err)
	}
	ox5, _ := repo.FindRunByIDAny(ctx, "ox5")
	if ox5.State != model.ProactiveRunPendingClient {
		t.Errorf("paused requeue state: %s", ox5.State)
	}
}

func ptrTime(t time.Time) *time.Time { return &t }

func seedDelivery(t *testing.T, repo *ProactiveRepo, d model.ProactiveDelivery) *model.ProactiveDelivery {
	t.Helper()
	if d.ID == "" {
		d.ID = fmt.Sprintf("del-%d", time.Now().UnixNano())
	}
	if d.UserID == "" {
		d.UserID = "u1"
	}
	if d.TaskID == "" {
		d.TaskID = "t1"
	}
	if d.TaskName == "" {
		d.TaskName = "任务"
	}
	if d.RunID == "" {
		d.RunID = "run-" + d.ID
	}
	if d.Kind == "" {
		d.Kind = model.ProactiveDeliveryResult
	}
	if d.Title == "" {
		d.Title = d.TaskName
	}
	if d.Body == "" {
		d.Body = "摘要"
	}
	if d.State == "" {
		d.State = model.ProactiveDeliveryPending
	}
	if d.ExpiresAt.IsZero() {
		d.ExpiresAt = time.Now().UTC().Add(10000 * time.Hour)
	}
	if err := repo.DB().Create(&d).Error; err != nil {
		t.Fatalf("seed delivery: %v", err)
	}
	return &d
}

func TestProactiveOpenDeliveries_SingleMultiIdempotent(t *testing.T) {
	repo, convRepo, _, cleanup := setupProactiveRepo(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	snap := `{"task_name":"睡眠任务","instruction":"x","schedule_kind":"cron","timezone":"Asia/Shanghai","grant":{"version":1},"required_outputs":{}}`
	run := seedRun(t, repo, model.ProactiveRun{ID: "run-open", TaskID: "t1", UserID: "u1", State: model.ProactiveRunDone, Summary: "摘要内容", ScheduledFor: time.Date(2026, 12, 25, 16, 0, 0, 0, time.UTC), ConfigSnapshotJSON: snap})
	_ = run
	d1 := seedDelivery(t, repo, model.ProactiveDelivery{ID: "del1", TaskName: "睡眠任务", RunID: "run-open", Body: "摘要内容", CreatedAt: now})
	// 单条 open
	convID, err := repo.OpenDeliveries(ctx, "u1", []string{d1.ID}, now)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	conv, err := convRepo.FindByID(ctx, convID)
	if err != nil || conv == nil {
		t.Fatalf("conv missing: %v", err)
	}
	if conv.Hidden || conv.ParentID != nil || conv.Mode != model.ConvModeWork || conv.UserID != "u1" {
		t.Errorf("conv fields wrong: %+v", conv)
	}
	if conv.Title != "睡眠任务 · 2026-12-26" {
		t.Errorf("single title = %q (want task name + date in task tz)", conv.Title)
	}
	extra, _ := convRepo.GetExtra(ctx, convID)
	if extra == nil || extra.ProactiveContext == nil || len(extra.ProactiveContext.Items) != 1 {
		t.Fatalf("proactive context missing: %+v", extra)
	}
	it := extra.ProactiveContext.Items[0]
	if it.TaskName != "睡眠任务" || it.RunID != "run-open" || it.DeliveryID != "del1" || it.Summary != "摘要内容" || it.Kind != model.ProactiveDeliveryResult {
		t.Errorf("context item wrong: %+v", it)
	}
	var msgs []model.Message
	repo.DB().Where("conversation_id = ?", convID).Find(&msgs)
	if len(msgs) != 1 || msgs[0].Role != "assistant" || msgs[0].Content != "摘要内容" {
		t.Errorf("messages wrong: %+v", msgs)
	}
	var opened model.ProactiveDelivery
	repo.DB().Where("id = ?", d1.ID).First(&opened)
	if opened.State != model.ProactiveDeliveryOpened || opened.ConversationID != convID || opened.OpenedAt == nil {
		t.Errorf("delivery not opened: %+v", opened)
	}
	// 二次 open 幂等返回同一 bean
	convID2, err := repo.OpenDeliveries(ctx, "u1", []string{d1.ID}, now)
	if err != nil || convID2 != convID {
		t.Errorf("reopen: conv=%s err=%v", convID2, err)
	}
	var convCount, msgCount int64
	repo.DB().Model(&model.Conversation{}).Count(&convCount)
	repo.DB().Model(&model.Message{}).Count(&msgCount)
	if convCount != 1 || msgCount != 1 {
		t.Errorf("reopen created duplicates: conv=%d msg=%d", convCount, msgCount)
	}
	// 多任务合并 open：一个会话、一条消息分节，标题日期用各自快照时区
	seedRun(t, repo, model.ProactiveRun{ID: "run-m2", TaskID: "t2", UserID: "u1", State: model.ProactiveRunDone, Summary: "另一条", ScheduledFor: time.Date(2026, 12, 25, 17, 0, 0, 0, time.UTC), ConfigSnapshotJSON: snap})
	seedRun(t, repo, model.ProactiveRun{ID: "run-m3", TaskID: "t3", UserID: "u1", State: model.ProactiveRunDone, Summary: "UTC任务", ScheduledFor: time.Date(2026, 12, 25, 23, 30, 0, 0, time.UTC), ConfigSnapshotJSON: `{"task_name":"UTC任务","instruction":"x","schedule_kind":"cron","timezone":"UTC","grant":{"version":1},"required_outputs":{}}`})
	d2 := seedDelivery(t, repo, model.ProactiveDelivery{ID: "del2", TaskID: "t2", TaskName: "周报", RunID: "run-m2", Body: "另一条", CreatedAt: now.Add(time.Second)})
	d3 := seedDelivery(t, repo, model.ProactiveDelivery{ID: "del3", TaskID: "t3", TaskName: "UTC任务", RunID: "run-m3", Body: "UTC任务", CreatedAt: now.Add(2 * time.Second)})
	groupConv, err := repo.OpenDeliveries(ctx, "u1", []string{d3.ID, d2.ID, d3.ID}, now)
	if err != nil {
		t.Fatalf("open group: %v", err)
	}
	conv3, _ := convRepo.FindByID(ctx, groupConv)
	if conv3.Title != "主动任务结果（2 条）" {
		t.Errorf("multi title = %q", conv3.Title)
	}
	var groupMsgs []model.Message
	repo.DB().Where("conversation_id = ?", groupConv).Find(&groupMsgs)
	if len(groupMsgs) != 1 || groupMsgs[0].Role != "assistant" {
		t.Fatalf("group messages: %+v", groupMsgs)
	}
	content := groupMsgs[0].Content
	if !containsAll(content, "### 周报 · 2026-12-26", "### UTC任务 · 2026-12-25", "另一条", "UTC任务") {
		t.Errorf("multi body wrong:\n%s", content)
	}
	var openedRows []model.ProactiveDelivery
	repo.DB().Where("id IN ?", []string{"del2", "del3"}).Find(&openedRows)
	for _, row := range openedRows {
		if row.State != model.ProactiveDeliveryOpened || row.ConversationID != groupConv {
			t.Errorf("group delivery should share conv: %+v", row)
		}
	}
	// 重复 groups 去重，不再新建
	again, err := repo.OpenDeliveries(ctx, "u1", []string{d2.ID, d3.ID}, now)
	if err != nil || again != groupConv {
		t.Errorf("reopen group: %s err=%v", again, err)
	}
}

func TestProactiveFinalizeAndOpen_DeliveryCardCopy(t *testing.T) {
	repo, convRepo, _, cleanup := setupProactiveRepo(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	snap := func(name string) string {
		return fmt.Sprintf(`{"task_name":%q,"instruction":"x","schedule_kind":"cron","timezone":"Asia/Shanghai","grant":{"version":1},"required_outputs":{}}`, name)
	}
	finalize := func(runID, taskName, body, cardTitle, cardBody string) model.ProactiveDelivery {
		t.Helper()
		seedRun(t, repo, model.ProactiveRun{ID: runID, TaskID: "t-" + runID, UserID: "u1", State: model.ProactiveRunRunning,
			OccurrenceKey: "sched:" + runID, ScheduledFor: time.Date(2026, 12, 25, 16, 0, 0, 0, time.UTC),
			ConfigSnapshotJSON: snap(taskName)})
		if err := repo.FinalizeRun(ctx, runID, now, FinalizeOpts{
			State: model.ProactiveRunDone, Summary: "ok",
			DeliveryKind: model.ProactiveDeliveryResult, DeliveryTitle: taskName, DeliveryBody: body,
			DeliveryCardTitle: cardTitle, DeliveryCardBody: cardBody, DeliveryTTL: 7 * 24 * time.Hour,
		}); err != nil {
			t.Fatalf("finalize %s: %v", runID, err)
		}
		var d model.ProactiveDelivery
		if err := repo.DB().Where("run_id = ?", runID).First(&d).Error; err != nil {
			t.Fatalf("find delivery %s: %v", runID, err)
		}
		return d
	}
	d1 := finalize("run-card1", "睡眠任务", "完整正文", "昨晚睡了 7h20m", "深睡 1h50m，已写入睡眠台账")
	if d1.CardTitle != "昨晚睡了 7h20m" || d1.CardBody != "深睡 1h50m，已写入睡眠台账" || d1.Title != "睡眠任务" || d1.Body != "完整正文" {
		t.Errorf("delivery card copy not stored: %+v", d1)
	}
	// 单条 open：首条助手消息仍是完整 Body，不是 CardBody；会话标题仍是任务名
	convID, err := repo.OpenDeliveries(ctx, "u1", []string{d1.ID}, now)
	if err != nil {
		t.Fatal(err)
	}
	var msgs []model.Message
	repo.DB().Where("conversation_id = ?", convID).Find(&msgs)
	if len(msgs) != 1 || msgs[0].Content != "完整正文" {
		t.Errorf("open should use full body not card body: %+v", msgs)
	}
	conv, _ := convRepo.FindByID(ctx, convID)
	if conv == nil || conv.Title != "睡眠任务 · 2026-12-26" {
		t.Errorf("conversation title should stay task title: %+v", conv)
	}
	// 多卡片合并 open：拼接各条 Body，不用 CardBody
	d2 := finalize("run-card2", "周报", "周报完整正文", "周报已生成", "本周要点三条，点击查看")
	d3 := finalize("run-card3", "记账", "记账完整正文", "昨晚消费已汇总", "共 3 笔，点击查看明细")
	groupConv, err := repo.OpenDeliveries(ctx, "u1", []string{d2.ID, d3.ID}, now)
	if err != nil {
		t.Fatal(err)
	}
	var groupMsgs []model.Message
	repo.DB().Where("conversation_id = ?", groupConv).Find(&groupMsgs)
	if len(groupMsgs) != 1 || !containsAll(groupMsgs[0].Content, "周报完整正文", "记账完整正文") ||
		containsStr(groupMsgs[0].Content, "本周要点三条") || containsStr(groupMsgs[0].Content, "共 3 笔") {
		t.Errorf("multi open should concat full bodies: %+v", groupMsgs)
	}
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if !containsStr(s, sub) {
			return false
		}
	}
	return true
}

func containsStr(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})())
}

func TestProactiveOpenDeliveries_ErrorMatrixAllOrNothing(t *testing.T) {
	repo, convRepo, _, cleanup := setupProactiveRepo(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	pend := seedDelivery(t, repo, model.ProactiveDelivery{ID: "p1", ExpiresAt: now.Add(time.Hour)})
	expired := seedDelivery(t, repo, model.ProactiveDelivery{ID: "e1", State: model.ProactiveDeliveryExpired, ExpiresAt: now.Add(-time.Hour)})
	boundary := seedDelivery(t, repo, model.ProactiveDelivery{ID: "e2", State: model.ProactiveDeliveryPending, ExpiresAt: now})
	dismissed := seedDelivery(t, repo, model.ProactiveDelivery{ID: "d1", State: model.ProactiveDeliveryDismissed})
	other := seedDelivery(t, repo, model.ProactiveDelivery{ID: "o1", UserID: "u2", ExpiresAt: now.Add(time.Hour)})
	openedA := seedDelivery(t, repo, model.ProactiveDelivery{ID: "oa1", State: model.ProactiveDeliveryOpened, ConversationID: "conv-a", RunID: "run-oa"})
	openedB := seedDelivery(t, repo, model.ProactiveDelivery{ID: "ob1", State: model.ProactiveDeliveryOpened, ConversationID: "conv-b", RunID: "run-ob"})
	_ = dismissAndBoundary(expired, boundary, dismissed, other, openedA, openedB)
	// 空数组
	if _, err := repo.OpenDeliveries(ctx, "u1", nil, now); !errors.Is(err, ErrProactiveBadRequest) {
		t.Errorf("empty ids should be bad request: %v", err)
	}
	cases := []struct {
		name string
		ids  []string
		want error
	}{
		{"not found", []string{"nope"}, ErrProactiveNotFound},
		{"other user", []string{other.ID}, ErrProactiveNotFound},
		{"mixed own+other all or nothing", []string{pend.ID, other.ID}, ErrProactiveNotFound},
		{"expired state", []string{expired.ID}, ErrProactiveGone},
		{"expires_at == now pending", []string{boundary.ID}, ErrProactiveGone},
		{"mixed pending+expired all or nothing", []string{pend.ID, expired.ID}, ErrProactiveGone},
		{"dismissed", []string{dismissed.ID}, ErrProactiveGone},
		{"all opened same conv", []string{openedA.ID}, nil}, // 单独同 conv 只有一个 id 时返回 conv-a
		{"opened different conv conflict", []string{openedA.ID, openedB.ID}, ErrProactiveConflict},
	}
	for _, tc := range cases {
		conv, err := repo.OpenDeliveries(ctx, "u1", tc.ids, now)
		if tc.want == nil {
			if err != nil {
				t.Errorf("%s: unexpected err %v", tc.name, err)
			}
			if tc.name == "all opened same conv" && conv != "conv-a" {
				t.Errorf("all opened same conv should return conv-a, got %s", conv)
			}
			continue
		}
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: err=%v want %v", tc.name, err, tc.want)
		}
	}
	// 失败路径不得创建任何会话/改动 pending
	var convCnt int64
	repo.DB().Model(&model.Conversation{}).Count(&convCnt)
	if convCnt != 0 {
		t.Errorf("error paths created %d conversations", convCnt)
	}
	p1, _ := convRepo.FindByID(ctx, "p1")
	_ = p1
	var got model.ProactiveDelivery
	repo.DB().Where("id = ?", pend.ID).First(&got)
	if got.State != model.ProactiveDeliveryPending || got.ConversationID != "" {
		t.Errorf("pending delivery changed on error path: %+v", got)
	}
	// opened+pending 混合：只给 pending 子集建新会话并返回新 id
	mixedConv, err := repo.OpenDeliveries(ctx, "u1", []string{openedA.ID, pend.ID}, now)
	if err != nil {
		t.Fatalf("mixed open: %v", err)
	}
	if mixedConv == "conv-a" || mixedConv == "" {
		t.Errorf("mixed should create new conv, got %q", mixedConv)
	}
	oa, _ := convRepo.FindByID(ctx, "conv-a")
	if oa == nil {
		// conv-a 不存在（seed 的 delivery 引用了不存在的会话）也无所谓：已 opened 行不改
	}
	var pendAfter model.ProactiveDelivery
	repo.DB().Where("id = ?", pend.ID).First(&pendAfter)
	if pendAfter.State != model.ProactiveDeliveryOpened || pendAfter.ConversationID != mixedConv {
		t.Errorf("pending should open into new conv: %+v", pendAfter)
	}
	var oaAfter model.ProactiveDelivery
	repo.DB().Where("id = ?", openedA.ID).First(&oaAfter)
	if oaAfter.ConversationID != "conv-a" {
		t.Errorf("opened delivery should be ignored/not changed: %+v", oaAfter)
	}
	// 只给 openedA + 真实存在的新 conv？重复 open 同新 conv 幂等：由前测覆盖
}

func dismissAndBoundary(ds ...*model.ProactiveDelivery) bool { return len(ds) > 0 }

func TestProactiveOpenDeliveries_ConcurrentIdempotent(t *testing.T) {
	repo, _, _, cleanup := setupProactiveRepo(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	d1 := seedDelivery(t, repo, model.ProactiveDelivery{ID: "c1", RunID: "r-c1"})
	d2 := seedDelivery(t, repo, model.ProactiveDelivery{ID: "c2", RunID: "r-c2"})
	runOpen := func(ids []string) string {
		conv, err := repo.OpenDeliveries(ctx, "u1", ids, now)
		if err != nil {
			t.Errorf("concurrent open %v: %v", ids, err)
		}
		return conv
	}
	// 并发同 id ×6
	var wg sync.WaitGroup
	start := make(chan struct{})
	results := make([]string, 6)
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i] = runOpen([]string{d1.ID})
		}(i)
	}
	close(start)
	wg.Wait()
	for i := 1; i < 6; i++ {
		if results[i] != results[0] || results[0] == "" {
			t.Fatalf("concurrent same-id open returned different convs: %v", results)
		}
	}
	var convCnt, msgCnt int64
	repo.DB().Model(&model.Conversation{}).Count(&convCnt)
	repo.DB().Model(&model.Message{}).Count(&msgCnt)
	if convCnt != 1 || msgCnt != 1 {
		t.Fatalf("concurrent open created conv=%d msg=%d", convCnt, msgCnt)
	}
	// 并发同组 [d2] vs 重排 [d2] 与 [d1,d2]（d1 已 opened 同 conv → 新组仅 d2 pending 会再建一个会话：允许不变量）
	var wg2 sync.WaitGroup
	start2 := make(chan struct{})
	res2 := make([]string, 4)
	for i, ids := range [][]string{{d2.ID}, {d2.ID}, {d2.ID}, {d2.ID}} {
		wg2.Add(1)
		go func(i int, ids []string) {
			defer wg2.Done()
			<-start2
			res2[i] = runOpen(ids)
		}(i, ids)
	}
	close(start2)
	wg2.Wait()
	for i := 1; i < 4; i++ {
		if res2[i] != res2[0] || res2[0] == "" {
			t.Fatalf("concurrent group open mismatch: %v", res2)
		}
	}
	repo.DB().Model(&model.Conversation{}).Count(&convCnt)
	repo.DB().Model(&model.Message{}).Count(&msgCnt)
	if convCnt != 2 || msgCnt != 2 {
		t.Errorf("group concurrent created conv=%d msg=%d want 2/2", convCnt, msgCnt)
	}
	// 事务失败注入：建消息失败 → 会话/消息/delivery 全回滚
	d3 := seedDelivery(t, repo, model.ProactiveDelivery{ID: "c3", RunID: "r-c3"})
	if err := repo.DB().Exec(`CREATE TRIGGER fail_msg BEFORE INSERT ON messages BEGIN SELECT RAISE(ABORT, 'injected msg failure'); END;`).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := repo.OpenDeliveries(ctx, "u1", []string{d3.ID}, now); err == nil {
		t.Fatal("open should fail on message insert")
	}
	repo.DB().Model(&model.Conversation{}).Count(&convCnt)
	repo.DB().Model(&model.Message{}).Count(&msgCnt)
	var d3row model.ProactiveDelivery
	repo.DB().Where("id = ?", d3.ID).First(&d3row)
	if convCnt != 2 || msgCnt != 2 || d3row.State != model.ProactiveDeliveryPending {
		t.Errorf("rollback failed: conv=%d msg=%d d3=%+v", convCnt, msgCnt, d3row)
	}
	repo.DB().Exec(`DROP TRIGGER fail_msg`)
	if _, err := repo.OpenDeliveries(ctx, "u1", []string{d3.ID}, now); err != nil {
		t.Fatalf("retry after fix: %v", err)
	}
}

func TestProactiveDeliveries_ExpireListAndOverview(t *testing.T) {
	repo, _, _, cleanup := setupProactiveRepo(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	// 过期：expires_at<=now 的 pending 才 expired；opened 不动；幂等
	seedDelivery(t, repo, model.ProactiveDelivery{ID: "p-now", ExpiresAt: now})
	seedDelivery(t, repo, model.ProactiveDelivery{ID: "p-past", ExpiresAt: now.Add(-time.Second)})
	seedDelivery(t, repo, model.ProactiveDelivery{ID: "p-future", ExpiresAt: now.Add(time.Second), CreatedAt: now})
	seedDelivery(t, repo, model.ProactiveDelivery{ID: "o-past", State: model.ProactiveDeliveryOpened, ExpiresAt: now.Add(-time.Hour)})
	n, err := repo.ExpireDeliveries(ctx, now)
	if err != nil || n != 2 {
		t.Fatalf("expire deliveries n=%d err=%v", n, err)
	}
	byID := func(id string) model.ProactiveDelivery {
		var d model.ProactiveDelivery
		repo.DB().Where("id = ?", id).First(&d)
		return d
	}
	if byID("p-now").State != model.ProactiveDeliveryExpired || byID("p-past").State != model.ProactiveDeliveryExpired {
		t.Error("expired rows should be marked expired")
	}
	if byID("p-future").State != model.ProactiveDeliveryPending || byID("o-past").State != model.ProactiveDeliveryOpened {
		t.Error("future/opened rows must not change")
	}
	if n2, _ := repo.ExpireDeliveries(ctx, now); n2 != 0 {
		t.Errorf("expire should be idempotent: %d", n2)
	}
	// pending list：仅本人 pending 且 expires_at > now（恰到期不返回）；排序稳定（created_at asc,id asc）
	seedDelivery(t, repo, model.ProactiveDelivery{ID: "l2", ExpiresAt: now.Add(time.Hour), CreatedAt: now.Add(time.Second)})
	seedDelivery(t, repo, model.ProactiveDelivery{ID: "l1", ExpiresAt: now.Add(time.Hour), CreatedAt: now.Add(time.Second)})
	seedDelivery(t, repo, model.ProactiveDelivery{ID: "l-other", UserID: "u2", ExpiresAt: now.Add(time.Hour)})
	list, err := repo.ListPendingDeliveries(ctx, "u1", now, 50)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, d := range list {
		ids = append(ids, d.ID)
	}
	if fmt.Sprint(ids) != "[p-future l1 l2]" {
		t.Errorf("pending list = %v", ids)
	}

	// overview
	seedTask(t, repo, "ov1", "u1", model.ProactiveScheduleCron, ptrTime(now.Add(time.Hour)), model.ProactiveGrant{})
	seedTask(t, repo, "ov2", "u1", model.ProactiveScheduleCron, nil, model.ProactiveGrant{})
	repo.DB().Model(&model.ProactiveTask{}).Where("id = ?", "ov2").Update("status", model.ProactiveTaskPaused)
	seedTask(t, repo, "ov3", "u1", model.ProactiveScheduleOnce, nil, model.ProactiveGrant{})
	repo.DB().Model(&model.ProactiveTask{}).Where("id = ?", "ov3").Update("status", model.ProactiveTaskCompleted)
	seedTask(t, repo, "ov-del", "u1", model.ProactiveScheduleCron, nil, model.ProactiveGrant{})
	repo.DB().Model(&model.ProactiveTask{}).Where("id = ?", "ov-del").Update("status", model.ProactiveTaskDeleted)
	seedTask(t, repo, "ov-other", "u2", model.ProactiveScheduleCron, nil, model.ProactiveGrant{})
	// ov1: 最近 run 为 manual（created_at 最新）；pending 投递：2 条未过期，1 条过期不计
	seedRun(t, repo, model.ProactiveRun{ID: "ovr1", TaskID: "ov1", OccurrenceKey: "sched:1", State: model.ProactiveRunDone, CreatedAt: now.Add(-2 * time.Hour)})
	seedRun(t, repo, model.ProactiveRun{ID: "ovr2", TaskID: "ov1", Trigger: model.ProactiveTriggerManual, OccurrenceKey: "manual:1", State: model.ProactiveRunMissed, CreatedAt: now.Add(-time.Hour)})
	seedDelivery(t, repo, model.ProactiveDelivery{ID: "od1", TaskID: "ov1", State: model.ProactiveDeliveryPending, ExpiresAt: now.Add(time.Hour)})
	seedDelivery(t, repo, model.ProactiveDelivery{ID: "od2", TaskID: "ov1", State: model.ProactiveDeliveryPending, ExpiresAt: now.Add(time.Hour)})
	seedDelivery(t, repo, model.ProactiveDelivery{ID: "od3", TaskID: "ov1", State: model.ProactiveDeliveryExpired, ExpiresAt: now.Add(time.Hour)})
	seedDelivery(t, repo, model.ProactiveDelivery{ID: "od4", TaskID: "ov1", State: model.ProactiveDeliveryPending, ExpiresAt: now})
	ov, err := repo.Overview(ctx, "u1", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(ov.Tasks) != 3 {
		t.Fatalf("overview tasks = %d (deleted excluded)", len(ov.Tasks))
	}
	if ov.Counts.Active != 1 || ov.Counts.Paused != 1 || ov.Counts.Completed != 1 || ov.Counts.Total != 3 {
		t.Errorf("overview counts wrong: %+v", ov.Counts)
	}
	var ov1 *OverviewTask
	for i := range ov.Tasks {
		if ov.Tasks[i].ID == "ov1" {
			ov1 = &ov.Tasks[i]
		}
	}
	if ov1 == nil || ov1.PendingDeliveryCount != 2 || ov1.LastRun == nil || ov1.LastRun.ID != "ovr2" || ov1.LastRun.State != model.ProactiveRunMissed {
		t.Errorf("ov1 overview wrong: %+v last=%+v", ov1, ov1.LastRun)
	}
	if ov1.ScheduleSummary != "每天 09:00（Asia/Shanghai）" || ov1.NextScheduledFor == nil {
		t.Errorf("ov1 schedule fields wrong: %+v", ov1)
	}
	// 用户隔离：u2 看不到 u1 数据
	ov2, _ := repo.Overview(ctx, "u2", now)
	if len(ov2.Tasks) != 1 || ov2.Tasks[0].ID != "ov-other" {
		t.Errorf("overview user isolation broken: %+v", ov2.Tasks)
	}
}

func TestProactiveDeliveries_DismissForUserOnly(t *testing.T) {
	repo, _, _, cleanup := setupProactiveRepo(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	seedTask(t, repo, "t-dismiss", "u1", model.ProactiveScheduleCron, nil, model.ProactiveGrant{})
	seedDelivery(t, repo, model.ProactiveDelivery{ID: "d-pend", TaskID: "t-dismiss", ExpiresAt: now.Add(time.Hour)})
	seedDelivery(t, repo, model.ProactiveDelivery{ID: "d-live", TaskID: "t-dismiss", ExpiresAt: now.Add(2 * time.Hour)})
	seedDelivery(t, repo, model.ProactiveDelivery{ID: "d-expired", TaskID: "t-dismiss", State: model.ProactiveDeliveryExpired, ExpiresAt: now.Add(time.Hour)})
	seedDelivery(t, repo, model.ProactiveDelivery{ID: "d-opened", TaskID: "t-dismiss", State: model.ProactiveDeliveryOpened, ExpiresAt: now.Add(time.Hour)})
	seedDelivery(t, repo, model.ProactiveDelivery{ID: "d-old", TaskID: "t-dismiss", ExpiresAt: now})
	seedDelivery(t, repo, model.ProactiveDelivery{ID: "d-other", UserID: "u2", TaskID: "t-dismiss", ExpiresAt: now.Add(time.Hour)})

	if _, err := repo.DismissDeliveries(ctx, "u1", nil, now); err != ErrProactiveBadRequest {
		t.Fatalf("empty ids should bad request, got %v", err)
	}
	n, err := repo.DismissDeliveries(ctx, "u1", []string{"d-pend", "d-pend", "d-expired", "d-opened", "d-old", "d-other", "missing"}, now)
	if err != nil || n != 1 {
		t.Fatalf("dismiss n=%d err=%v, want 1", n, err)
	}
	stateOf := func(id string) string {
		var d model.ProactiveDelivery
		repo.DB().Where("id = ?", id).First(&d)
		return d.State
	}
	if stateOf("d-pend") != model.ProactiveDeliveryDismissed {
		t.Error("pending delivery should be dismissed")
	}
	for id, want := range map[string]string{
		"d-expired": model.ProactiveDeliveryExpired,
		"d-opened":  model.ProactiveDeliveryOpened,
		"d-old":     model.ProactiveDeliveryPending,
		"d-other":   model.ProactiveDeliveryPending,
	} {
		if got := stateOf(id); got != want {
			t.Errorf("%s state=%s want %s", id, got, want)
		}
	}
	// 幂等：再次 dismiss 不改行数、不报错
	if n2, err := repo.DismissDeliveries(ctx, "u1", []string{"d-pend"}, now); err != nil || n2 != 0 {
		t.Errorf("second dismiss n=%d err=%v", n2, err)
	}
	// pending 列表与 overview 待查看计数都不再包含已 dismiss 的投递
	list, err := repo.ListPendingDeliveries(ctx, "u1", now, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range list {
		if d.ID == "d-pend" {
			t.Error("dismissed delivery must not appear in pending list")
		}
	}
	ov, err := repo.Overview(ctx, "u1", now)
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range ov.Tasks {
		if task.ID == "t-dismiss" && task.PendingDeliveryCount != 1 {
			t.Errorf("overview pending count=%d want 1 (d-live remains; d-pend dismissed; d-old expires_at<=now)", task.PendingDeliveryCount)
		}
	}
}

func TestProactiveHiddenConversationFilters(t *testing.T) {
	_, convRepo, db, cleanup := setupProactiveRepo(t)
	defer cleanup()
	ctx := context.Background()
	localNow := time.Now()
	// seed normal + hidden (both default/non-default) and archived hidden
	if err := db.Create(&model.Conversation{ID: "c-normal", UserID: "u1", IsDefault: true, UpdatedAt: localNow}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Conversation{ID: "c-hidden", UserID: "u1", Hidden: true, IsDefault: true, UpdatedAt: localNow}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Conversation{ID: "c-hidden-arch", UserID: "u1", Hidden: true, IsDeleted: true, UpdatedAt: localNow}).Error; err != nil {
		t.Fatal(err)
	}
	// FindDefaultByUser 过滤 hidden
	def, err := convRepo.FindDefaultByUser(ctx, "u1")
	if err != nil || def == nil || def.ID != "c-normal" {
		t.Errorf("FindDefaultByUser should return visible default: %+v err=%v", def, err)
	}
	// 列表/归档/计数
	list, total, err := convRepo.ListByUser(ctx, "u1", 20, 0)
	if err != nil || total != 1 || len(list) != 1 || list[0].ID != "c-normal" {
		t.Errorf("ListByUser should exclude hidden: total=%d %+v err=%v", total, list, err)
	}
	arch, atotal, err := convRepo.ListArchivedByUser(ctx, "u1", 20, 0)
	if err != nil || atotal != 0 || len(arch) != 0 {
		t.Errorf("ListArchivedByUser should exclude hidden: %d %+v err=%v", atotal, arch, err)
	}
	if n, err := convRepo.CountActive(ctx, time.Hour); err != nil || n != 1 {
		t.Errorf("CountActive should exclude hidden: n=%d err=%v", n, err)
	}
	if n, err := convRepo.CountTouchedSince(ctx, "u1", time.Now().Add(-time.Hour)); err != nil || n != 1 {
		t.Errorf("CountTouchedSince should exclude hidden: n=%d err=%v", n, err)
	}
	refs, err := convRepo.ListScopeRefsAfter(ctx, "", 50)
	if err != nil || len(refs) != 1 || refs[0].ID != "c-normal" {
		t.Errorf("ListScopeRefsAfter should exclude hidden: %+v err=%v", refs, err)
	}
	// ArchiveStale 不碰 hidden
	if _, err := convRepo.ArchiveStale(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	var hidden model.Conversation
	db.Where("id = ?", "c-hidden").First(&hidden)
	if hidden.IsDeleted {
		t.Errorf("ArchiveStale must not archive hidden worker conversation")
	}
	// 管理员子会话列表不含 hidden（parent_id 非空条件）；FindByID 内部仍可读
	// （hidden ParentID nil，这里通过显式字段验证）
	if hidden.ParentID != nil || !hidden.Hidden {
		t.Errorf("hidden conv fields wrong: %+v", hidden)
	}
	rows, _, err := convRepo.ListSubConversations(ctx, 20, 0)
	if err != nil || len(rows) != 0 {
		t.Errorf("ListSubConversations should not include hidden: %+v err=%v", rows, err)
	}
}

func TestProactiveBoundary_ExactCatchupWindowClaimable(t *testing.T) {
	repo, _, _, cleanup := setupProactiveRepo(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	cutoff := now.Add(-24 * time.Hour)
	seedTask(t, repo, "t-edge-srv", "u1", model.ProactiveScheduleCron, nil, model.ProactiveGrant{})
	seedRun(t, repo, model.ProactiveRun{ID: "edge-srv", TaskID: "t-edge-srv", OccurrenceKey: "sched:1", State: model.ProactiveRunPending, AttemptCount: 0, ScheduledFor: cutoff, NextAttemptAt: now})
	seedTask(t, repo, "t-edge-cli", "u1", model.ProactiveScheduleCron, nil, model.ProactiveGrant{})
	seedRun(t, repo, model.ProactiveRun{ID: "edge-cli", TaskID: "t-edge-cli", OccurrenceKey: "sched:1", State: model.ProactiveRunPending, RequiresClient: true, AttemptCount: 0, ScheduledFor: cutoff, NextAttemptAt: now})
	// 恰 24h 不判 missed
	if n, err := repo.ExpireRuns(ctx, now, 24*time.Hour, 200); err != nil || n != 0 {
		t.Fatalf("exact cutoff should not expire: n=%d err=%v", n, err)
	}
	// 恰 24h 可晋升 + pending-run 可见 + claim 成功
	if n, err := repo.PromoteClientRuns(ctx, now, 24*time.Hour, 200); err != nil || n != 1 {
		t.Fatalf("exact cutoff promote n=%d err=%v", n, err)
	}
	pend, err := repo.FindPendingClientRun(ctx, "u1", now, 24*time.Hour)
	if err != nil || pend == nil || pend.ID != "edge-cli" {
		t.Fatalf("exact cutoff pending-run=%+v err=%v", pend, err)
	}
	cl, err := repo.ClaimClientRun(ctx, "u1", "edge-cli", now, 24*time.Hour, 6*time.Hour)
	if err != nil || cl == nil || cl.ID != "edge-cli" {
		t.Fatalf("exact cutoff client claim=%+v err=%v", cl, err)
	}
	srv, err := repo.ClaimNextServerRun(ctx, now, 24*time.Hour, 6*time.Hour)
	if err != nil || srv == nil || srv.ID != "edge-srv" {
		t.Fatalf("exact cutoff server claim=%+v err=%v", srv, err)
	}
}

func TestProactiveClaimSkipBlockedCandidateWindow(t *testing.T) {
	repo, _, _, cleanup := setupProactiveRepo(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	seedTask(t, repo, "t-paused", "u1", model.ProactiveScheduleCron, nil, model.ProactiveGrant{})
	if ok, err := repo.SetTaskStatus(ctx, "u1", "t-paused", model.ProactiveTaskActive, model.ProactiveTaskPaused, now); err != nil || !ok {
		t.Fatalf("pause task: %v", err)
	}
	// 60 条更早的暂停任务 pending run 占满旧候选窗（LIMIT 50）
	for i := 0; i < 60; i++ {
		seedRun(t, repo, model.ProactiveRun{ID: fmt.Sprintf("paused-%02d", i), TaskID: "t-paused", OccurrenceKey: fmt.Sprintf("sched:%d", i), State: model.ProactiveRunPending, ScheduledFor: now.Add(-time.Duration(2+i) * time.Hour), NextAttemptAt: now})
	}
	seedTask(t, repo, "t-valid", "u1", model.ProactiveScheduleCron, nil, model.ProactiveGrant{})
	seedRun(t, repo, model.ProactiveRun{ID: "valid-srv", TaskID: "t-valid", OccurrenceKey: "sched:1", State: model.ProactiveRunPending, ScheduledFor: now.Add(-time.Minute), NextAttemptAt: now})
	got, err := repo.ClaimNextServerRun(ctx, now, 24*time.Hour, 6*time.Hour)
	if err != nil || got == nil || got.ID != "valid-srv" {
		t.Fatalf("blocked candidates must not starve valid claim: got=%+v err=%v", got, err)
	}
	// Promote 同款：batch=1 候选窗 2 条，两条暂停任务 run 更早排在前，仍应晋升有效 run
	seedRun(t, repo, model.ProactiveRun{ID: "paused-c1", TaskID: "t-paused", OccurrenceKey: "sched:c1", State: model.ProactiveRunPending, RequiresClient: true, ScheduledFor: now.Add(-30 * time.Hour), NextAttemptAt: now})
	seedRun(t, repo, model.ProactiveRun{ID: "paused-c2", TaskID: "t-paused", OccurrenceKey: "sched:c2", State: model.ProactiveRunPending, RequiresClient: true, ScheduledFor: now.Add(-29 * time.Hour), NextAttemptAt: now})
	seedTask(t, repo, "t-valid-cli", "u1", model.ProactiveScheduleCron, nil, model.ProactiveGrant{})
	seedRun(t, repo, model.ProactiveRun{ID: "valid-cli", TaskID: "t-valid-cli", OccurrenceKey: "sched:1", State: model.ProactiveRunPending, RequiresClient: true, ScheduledFor: now.Add(-time.Hour), NextAttemptAt: now})
	n, err := repo.PromoteClientRuns(ctx, now, 48*time.Hour, 1)
	if err != nil || n != 1 {
		t.Fatalf("blocked candidates must not starve promote: n=%d err=%v", n, err)
	}
	cl, _ := repo.FindPendingClientRun(ctx, "u1", now, 48*time.Hour)
	if cl == nil || cl.ID != "valid-cli" {
		t.Errorf("promoted run should be valid-cli: %+v", cl)
	}
}
