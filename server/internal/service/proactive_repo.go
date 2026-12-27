package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"go.uber.org/zap"
	"xhan-helper/internal/idgen"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/proactive"
)

// 主动任务仓储错误（controller / tool 映射 HTTP 状态码用）。
var (
	ErrProactiveNotFound    = errors.New("proactive not found")
	ErrProactiveBadRequest  = errors.New("proactive bad request")
	ErrProactiveConflict    = errors.New("proactive conflict")
	ErrProactiveGone        = errors.New("proactive gone")
	ErrProactiveFinalized   = errors.New("proactive run already finalized")
	ErrProactiveMaterialize = errors.New("proactive materialize cas conflict")
)

// ProactiveRepo — 主动任务三表（tasks / runs / deliveries）数据访问。
type ProactiveRepo struct {
	db *gorm.DB
}

func NewProactiveRepo(db *gorm.DB) *ProactiveRepo {
	if db == nil {
		panic("proactive_repo: db is required (wiring bug)")
	}
	return &ProactiveRepo{db: db}
}

func (r *ProactiveRepo) DB() *gorm.DB { return r.db }

// —— Tasks ——

func (r *ProactiveRepo) CreateTask(ctx context.Context, t *model.ProactiveTask) error {
	return r.db.WithContext(ctx).Create(t).Error
}

func (r *ProactiveRepo) FindTaskByID(ctx context.Context, userID, id string) (*model.ProactiveTask, error) {
	var t model.ProactiveTask
	q := r.db.WithContext(ctx).Where("id = ? AND user_id = ? AND origin = ?", id, userID, model.ProactiveOriginUser)
	err := q.First(&t).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func (r *ProactiveRepo) FindTaskByIDAny(ctx context.Context, id string) (*model.ProactiveTask, error) {
	var t model.ProactiveTask
	err := r.db.WithContext(ctx).Where("id = ?", id).First(&t).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// ListTasks 分页列出用户任务。status 为空默认排除 deleted；显式 status=deleted 可查。
func (r *ProactiveRepo) ListTasks(ctx context.Context, userID, status string, limit, offset int) ([]model.ProactiveTask, int64, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	q := r.db.WithContext(ctx).Model(&model.ProactiveTask{}).Where("user_id = ? AND origin = ?", userID, model.ProactiveOriginUser)
	if status == "" {
		q = q.Where("status <> ?", model.ProactiveTaskDeleted)
	} else {
		q = q.Where("status = ?", status)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var list []model.ProactiveTask
	err := q.Order("created_at DESC, id DESC").Limit(limit).Offset(offset).Find(&list).Error
	return list, total, err
}

// UpdateTask 更新任务配置（不写 status：状态迁移只走 SetTaskStatus/DeleteTask）。
// 以 CAS 拒绝更新已删除/已完成任务；返回是否更新成功。
func (r *ProactiveRepo) UpdateTask(ctx context.Context, t *model.ProactiveTask, now time.Time) (bool, error) {
	res := r.db.WithContext(ctx).Model(&model.ProactiveTask{}).
		Where("id = ? AND user_id = ? AND origin = ? AND status NOT IN ?", t.ID, t.UserID, model.ProactiveOriginUser, []string{model.ProactiveTaskDeleted, model.ProactiveTaskCompleted}).
		Updates(map[string]any{
			"name":                  t.Name,
			"instruction":           t.Instruction,
			"schedule_kind":         t.ScheduleKind,
			"run_at":                t.RunAt,
			"cron_expr":             t.CronExpr,
			"timezone":              t.Timezone,
			"next_scheduled_for":    t.NextScheduledFor,
			"last_scheduled_for":    t.LastScheduledFor,
			"grant_json":            t.GrantJSON,
			"required_outputs_json": t.RequiredOutputsJSON,
			"confirmed_at":          t.ConfirmedAt,
			"updated_at":            now.UTC(),
		})
	return res.RowsAffected == 1, res.Error
}

// SetTaskStatus 状态迁移（CAS：必须从 fromStatus 迁到 toStatus）。
func (r *ProactiveRepo) SetTaskStatus(ctx context.Context, userID, id, fromStatus, toStatus string, now time.Time) (bool, error) {
	res := r.db.WithContext(ctx).Model(&model.ProactiveTask{}).
		Where("id = ? AND user_id = ? AND origin = ? AND status = ?", id, userID, model.ProactiveOriginUser, fromStatus).
		Updates(map[string]any{"status": toStatus, "updated_at": now.UTC()})
	return res.RowsAffected == 1, res.Error
}

// DeleteTask 任务置 deleted，未开始（pending/pending_client）的 run 置 cancelled(task_deleted)；
// running 不打断、pending delivery 保留到过期。事务原子。
func (r *ProactiveRepo) DeleteTask(ctx context.Context, userID, id string, now time.Time) error {
	return retryOnSQLiteBusy(ctx, func() error {
		return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var t model.ProactiveTask
			if err := lockRows(tx).Where("id = ? AND user_id = ? AND origin = ?", id, userID, model.ProactiveOriginUser).First(&t).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return ErrProactiveNotFound
				}
				return err
			}
			if t.Status == model.ProactiveTaskDeleted {
				return ErrProactiveGone
			}
			if err := tx.Model(&model.ProactiveTask{}).Where("id = ?", id).
				Updates(map[string]any{"status": model.ProactiveTaskDeleted, "next_scheduled_for": nil, "confirmed_at": now.UTC(), "updated_at": now.UTC()}).Error; err != nil {
				return err
			}
			if err := tx.Model(&model.ProactiveRun{}).
				Where("task_id = ? AND state IN ?", id, []string{model.ProactiveRunPending, model.ProactiveRunPendingClient}).
				Updates(map[string]any{
					"state":       model.ProactiveRunCancelled,
					"error":       "task_deleted",
					"finished_at": now.UTC(),
					"updated_at":  now.UTC(),
				}).Error; err != nil {
				return err
			}
			return nil
		})
	})
}

// DueTasks 返回 active 且 next_scheduled_for <= now 的任务（LIMIT）。
func (r *ProactiveRepo) DueTasks(ctx context.Context, now time.Time, limit int) ([]model.ProactiveTask, error) {
	if limit <= 0 {
		limit = 20
	}
	var list []model.ProactiveTask
	err := r.db.WithContext(ctx).
		Where("status = ? AND origin = ? AND trigger_kind = ? AND next_scheduled_for IS NOT NULL AND next_scheduled_for <= ?",
			model.ProactiveTaskActive, model.ProactiveOriginUser, model.ProactiveTriggerKindSchedule, now.UTC()).
		Order("next_scheduled_for ASC, id ASC").Limit(limit).Find(&list).Error
	return list, err
}

// MaterializeDueTask 物化一个任务的到期 occurrence（事务 + 游标 CAS + 唯一冲突 DO NOTHING）。
// 返回新插入的 run 数（含 missed）。
func (r *ProactiveRepo) MaterializeDueTask(ctx context.Context, taskID string, now time.Time, catchUpWindow time.Duration, batch int, defaultMaxAttempts int) (int, error) {
	if batch <= 0 {
		batch = 200
	}
	if defaultMaxAttempts <= 0 {
		defaultMaxAttempts = 6
	}
	now = now.UTC()
	var created int
	err := retryOnSQLiteBusy(ctx, func() error {
		return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var t model.ProactiveTask
			if err := lockRows(tx).Where("id = ?", taskID).First(&t).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return nil
				}
				return err
			}
			if t.Status != model.ProactiveTaskActive || t.NextScheduledFor == nil || t.NextScheduledFor.After(now) {
				return nil
			}
			oldNext := t.NextScheduledFor.UTC()
			grant := &model.ProactiveGrant{Version: model.ProactiveGrantVersion}
			if t.GrantJSON != "" {
				if err := json.Unmarshal([]byte(t.GrantJSON), grant); err != nil {
					return fmt.Errorf("parse task grant: %w", err)
				}
			}
			outs := &model.ProactiveRequiredOutputs{}
			if t.RequiredOutputsJSON != "" {
				if err := json.Unmarshal([]byte(t.RequiredOutputsJSON), outs); err != nil {
					return fmt.Errorf("parse task required outputs: %w", err)
				}
			}
			maxAttempts := defaultMaxAttempts
			snapshot := model.ProactiveConfigSnapshot{
				TaskName:        t.Name,
				Instruction:     t.Instruction,
				ScheduleKind:    t.ScheduleKind,
				CronExpr:        t.CronExpr,
				RunAt:           t.RunAt,
				Timezone:        t.Timezone,
				Grant:           *grant,
				RequiredOutputs: *outs,
				MaxAttempts:     maxAttempts,
			}
			snapJSON, err := json.Marshal(&snapshot)
			if err != nil {
				return err
			}
			requiresClient := grant.RequiresClient()
			cursor := oldNext
			var lastOcc time.Time
			count := 0
			onceMissed := false
			for !cursor.After(now) && count < batch {
				occ := cursor
				state := model.ProactiveRunPending
				var finishedAt *time.Time
				if now.Sub(occ) > catchUpWindow {
					state = model.ProactiveRunMissed
					fa := now
					finishedAt = &fa
					if t.ScheduleKind == model.ProactiveScheduleOnce {
						onceMissed = true
					}
				}
				key := fmt.Sprintf("sched:%d", occ.Unix())
				run := model.ProactiveRun{
					ID:                 uuid.NewString(),
					UserID:             t.UserID,
					TaskID:             t.ID,
					Trigger:            model.ProactiveTriggerScheduled,
					OccurrenceKey:      key,
					ScheduledFor:       occ,
					ConfigSnapshotJSON: string(snapJSON),
					RequiresClient:     requiresClient,
					State:              state,
					AttemptCount:       0,
					MaxAttempts:        maxAttempts,
					NextAttemptAt:      now,
					FinishedAt:         finishedAt,
					Error:              "",
					CreatedAt:          now,
					UpdatedAt:          now,
				}
				if state == model.ProactiveRunMissed {
					run.Error = "missed"
				}
				var exists int64
				if err := tx.Model(&model.ProactiveRun{}).Where("task_id = ? AND occurrence_key = ?", t.ID, key).Count(&exists).Error; err != nil {
					return err
				}
				if exists == 0 {
					if err := tx.Create(&run).Error; err != nil {
						return err
					}
					created++
				}
				lastOcc = occ
				count++
				if t.ScheduleKind == model.ProactiveScheduleOnce {
					cursor = time.Time{}
					break
				}
				next, nerr := proactive.NextProactiveCron(t.CronExpr, t.Timezone, occ)
				if nerr != nil {
					return fmt.Errorf("compute next occurrence: %w", nerr)
				}
				cursor = next
			}
			var nextPtr *time.Time
			if !cursor.IsZero() && t.ScheduleKind != model.ProactiveScheduleOnce {
				n := cursor.UTC()
				nextPtr = &n
			}
			updates := map[string]any{
				"next_scheduled_for": nextPtr,
				"last_scheduled_for": lastOcc.UTC(),
				"updated_at":         now,
			}
			newStatus := t.Status
			if onceMissed && (t.Status == model.ProactiveTaskActive || t.Status == model.ProactiveTaskPaused) {
				newStatus = model.ProactiveTaskCompleted
			}
			updates["status"] = newStatus
			res := tx.Model(&model.ProactiveTask{}).
				Where("id = ? AND status = ? AND next_scheduled_for = ?", t.ID, model.ProactiveTaskActive, oldNext).
				Updates(updates)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				return ErrProactiveMaterialize
			}
			return nil
		})
	})
	if errors.Is(err, ErrProactiveMaterialize) {
		return 0, err
	}
	if err != nil {
		return 0, err
	}
	return created, nil
}

// completeOnceTasksTx 计划 occurrence 终态（scheduled）→ once 任务 complete（active/paused；deleted 保持）。
func completeOnceTasksTx(tx *gorm.DB, taskIDs []string, now time.Time) error {
	if len(taskIDs) == 0 {
		return nil
	}
	ids := dedupeStrings(taskIDs)
	return tx.Model(&model.ProactiveTask{}).
		Where("id IN ? AND schedule_kind = ? AND status IN ?", ids, model.ProactiveScheduleOnce, []string{model.ProactiveTaskActive, model.ProactiveTaskPaused}).
		Updates(map[string]any{"status": model.ProactiveTaskCompleted, "updated_at": now.UTC()}).Error
}

func dedupeStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// ExpireRuns 过期判定：attempt=0 超 24h 窗 → missed；attempt>0 超 max_attempts / deadline → failed。
// 计划 occurrence 终态后同步完成 once 任务。不进 delivery。
func (r *ProactiveRepo) ExpireRuns(ctx context.Context, now time.Time, window time.Duration, batch int) (int, error) {
	if batch <= 0 {
		batch = 200
	}
	now = now.UTC()
	cutoff := now.Add(-window)
	total := 0
	type rule struct {
		where  string
		args   []any
		state  string
		errMsg string
	}
	rules := []rule{
		{where: "state IN ? AND attempt_count = 0 AND scheduled_for < ?", args: []any{[]string{model.ProactiveRunPending, model.ProactiveRunPendingClient}, cutoff}, state: model.ProactiveRunMissed, errMsg: "missed"},
		{where: "state IN ? AND attempt_count > 0 AND attempt_count >= max_attempts", args: []any{[]string{model.ProactiveRunPending, model.ProactiveRunPendingClient}}, state: model.ProactiveRunFailed, errMsg: "retry_exhausted"},
		{where: "state IN ? AND deadline_at IS NOT NULL AND deadline_at <= ?", args: []any{[]string{model.ProactiveRunPending, model.ProactiveRunPendingClient}, now}, state: model.ProactiveRunFailed, errMsg: "deadline_exceeded"},
	}
	for _, rl := range rules {
		var runs []model.ProactiveRun
		if err := r.db.WithContext(ctx).Where(rl.where, rl.args...).Limit(batch).Find(&runs).Error; err != nil {
			return total, err
		}
		if len(runs) == 0 {
			continue
		}
		ids := make([]string, 0, len(runs))
		var taskIDs []string
		for i := range runs {
			ids = append(ids, runs[i].ID)
			if runs[i].Trigger == model.ProactiveTriggerScheduled {
				taskIDs = append(taskIDs, runs[i].TaskID)
			}
		}
		err := retryOnSQLiteBusy(ctx, func() error {
			return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
				// 统一锁序：先锁相关任务行（升序），再更新 run/task，避免与 task→run 路径 AB-BA 死锁。
				if len(taskIDs) > 0 {
					lockedIDs := dedupeStrings(taskIDs)
					sort.Strings(lockedIDs)
					var lockedTasks []model.ProactiveTask
					if lerr := lockRows(tx).Where("id IN ?", lockedIDs).Order("id ASC").Find(&lockedTasks).Error; lerr != nil {
						return lerr
					}
				}
				res := tx.Model(&model.ProactiveRun{}).Where("id IN ?", ids).
					Updates(map[string]any{
						"state":       rl.state,
						"error":       rl.errMsg,
						"finished_at": now,
						"updated_at":  now,
					})
				if res.Error != nil {
					return res.Error
				}
				total += int(res.RowsAffected)
				return completeOnceTasksTx(tx, taskIDs, now)
			})
		})
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

// PromoteClientRuns 把 requires_client 且到点的 pending run 晋升为 pending_client（同 task 无活跃 run）。
func (r *ProactiveRepo) PromoteClientRuns(ctx context.Context, now time.Time, window time.Duration, batch int) (int, error) {
	if batch <= 0 {
		batch = 200
	}
	now = now.UTC()
	cutoff := now.Add(-window)
	var candidates []model.ProactiveRun
	activeRunStates := []string{model.ProactiveRunRunning, model.ProactiveRunPendingClient}
	err := r.db.WithContext(ctx).
		Where("state = ? AND requires_client = ? AND next_attempt_at <= ? AND attempt_count = 0 AND scheduled_for >= ?",
			model.ProactiveRunPending, true, now, cutoff).
		Where("EXISTS (SELECT 1 FROM proactive_tasks t WHERE t.id = proactive_runs.task_id AND t.status = ?)", model.ProactiveTaskActive).
		Where("NOT EXISTS (SELECT 1 FROM proactive_runs r2 WHERE r2.task_id = proactive_runs.task_id AND r2.id <> proactive_runs.id AND r2.state IN ?)", activeRunStates).
		Order("scheduled_for ASC, id ASC").Limit(batch * 2).Find(&candidates).Error
	if err != nil {
		return 0, err
	}
	promoted := 0
	seenTask := map[string]bool{}
	for _, c := range candidates {
		if promoted >= batch {
			break
		}
		if seenTask[c.TaskID] {
			continue
		}
		seenTask[c.TaskID] = true
		var ok bool
		err := retryOnSQLiteBusy(ctx, func() error {
			ok = false
			return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
				var t model.ProactiveTask
				if err := lockRows(tx).Where("id = ?", c.TaskID).First(&t).Error; err != nil {
					if errors.Is(err, gorm.ErrRecordNotFound) {
						return nil
					}
					return err
				}
				if t.Status != model.ProactiveTaskActive {
					return nil
				}
				var active int64
				if err := tx.Model(&model.ProactiveRun{}).
					Where("task_id = ? AND id <> ? AND state IN ?", c.TaskID, c.ID, []string{model.ProactiveRunRunning, model.ProactiveRunPendingClient}).
					Count(&active).Error; err != nil {
					return err
				}
				if active > 0 {
					return nil
				}
				var run model.ProactiveRun
				if err := lockRows(tx).Where("id = ?", c.ID).First(&run).Error; err != nil {
					return err
				}
				if run.State != model.ProactiveRunPending || !run.RequiresClient || run.AttemptCount != 0 ||
					run.NextAttemptAt.After(now) || run.ScheduledFor.Before(cutoff) {
					return nil
				}
				res := tx.Model(&model.ProactiveRun{}).
					Where("id = ? AND state = ?", run.ID, model.ProactiveRunPending).
					Updates(map[string]any{"state": model.ProactiveRunPendingClient, "updated_at": now})
				if res.Error != nil {
					return res.Error
				}
				ok = res.RowsAffected == 1
				return nil
			})
		})
		if err != nil {
			return promoted, err
		}
		if ok {
			promoted++
		}
	}
	return promoted, nil
}

// ClaimNextServerRun 按空闲槽 claim 一条到期服务端 run（同 task 串行、first claim 写 deadline）。
func (r *ProactiveRepo) ClaimNextServerRun(ctx context.Context, now time.Time, window time.Duration, deadline time.Duration) (*model.ProactiveRun, error) {
	now = now.UTC()
	cutoff := now.Add(-window)
	var candidates []model.ProactiveRun
	activeRunStates := []string{model.ProactiveRunRunning, model.ProactiveRunPendingClient}
	err := r.db.WithContext(ctx).
		Where("state = ? AND requires_client = ? AND next_attempt_at <= ? AND attempt_count < max_attempts AND (deadline_at IS NULL OR deadline_at > ?) AND (attempt_count > 0 OR scheduled_for >= ?)",
			model.ProactiveRunPending, false, now, now, cutoff).
		Where("EXISTS (SELECT 1 FROM proactive_tasks t WHERE t.id = proactive_runs.task_id AND t.status = ?)", model.ProactiveTaskActive).
		Where("NOT EXISTS (SELECT 1 FROM proactive_runs r2 WHERE r2.task_id = proactive_runs.task_id AND r2.id <> proactive_runs.id AND r2.state IN ?)", activeRunStates).
		Order("scheduled_for ASC, id ASC").Limit(50).Find(&candidates).Error
	if err != nil {
		return nil, err
	}
	for i := range candidates {
		c := candidates[i]
		var claimed *model.ProactiveRun
		err := retryOnSQLiteBusy(ctx, func() error {
			claimed = nil
			return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
				var t model.ProactiveTask
				if err := lockRows(tx).Where("id = ?", c.TaskID).First(&t).Error; err != nil {
					if errors.Is(err, gorm.ErrRecordNotFound) {
						return nil
					}
					return err
				}
				if t.Status != model.ProactiveTaskActive {
					return nil
				}
				var active int64
				if err := tx.Model(&model.ProactiveRun{}).
					Where("task_id = ? AND id <> ? AND state IN ?", c.TaskID, c.ID, []string{model.ProactiveRunRunning, model.ProactiveRunPendingClient}).
					Count(&active).Error; err != nil {
					return err
				}
				if active > 0 {
					return nil
				}
				var run model.ProactiveRun
				if err := lockRows(tx).Where("id = ?", c.ID).First(&run).Error; err != nil {
					return err
				}
				if run.State != model.ProactiveRunPending || run.RequiresClient || run.NextAttemptAt.After(now) ||
					run.AttemptCount >= run.MaxAttempts || (run.DeadlineAt != nil && !run.DeadlineAt.After(now)) ||
					(run.AttemptCount == 0 && run.ScheduledFor.Before(cutoff)) {
					return nil
				}
				updates := map[string]any{
					"state":         model.ProactiveRunRunning,
					"attempt_count": run.AttemptCount + 1,
					"started_at":    now,
					"updated_at":    now,
				}
				if run.DeadlineAt == nil {
					dl := now.Add(deadline)
					updates["deadline_at"] = dl
				}
				res := tx.Model(&model.ProactiveRun{}).Where("id = ? AND state = ?", run.ID, model.ProactiveRunPending).Updates(updates)
				if res.Error != nil {
					return res.Error
				}
				if res.RowsAffected != 1 {
					return nil
				}
				if err := tx.Where("id = ?", run.ID).First(&run).Error; err != nil {
					return err
				}
				claimed = &run
				return nil
			})
		})
		if err != nil {
			return nil, err
		}
		if claimed != nil {
			return claimed, nil
		}
	}
	return nil, nil
}

// ClaimClientRun 客户端 execute 原子 claim（pending_client → running）。锁顺序：task → run。
func (r *ProactiveRepo) ClaimClientRun(ctx context.Context, userID, runID string, now time.Time, window time.Duration, deadline time.Duration) (*model.ProactiveRun, error) {
	now = now.UTC()
	cutoff := now.Add(-window)
	var pre model.ProactiveRun
	if err := r.db.WithContext(ctx).Select("id", "task_id").Where("id = ? AND user_id = ?", runID, userID).First(&pre).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrProactiveNotFound
		}
		return nil, err
	}
	var claimed *model.ProactiveRun
	err := retryOnSQLiteBusy(ctx, func() error {
		claimed = nil
		return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var t model.ProactiveTask
			terr := lockRows(tx).Where("id = ?", pre.TaskID).First(&t).Error
			if errors.Is(terr, gorm.ErrRecordNotFound) {
				terr = nil
			}
			if terr != nil {
				return terr
			}
			var run model.ProactiveRun
			if err := lockRows(tx).Where("id = ? AND user_id = ?", runID, userID).First(&run).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return ErrProactiveNotFound
				}
				return err
			}
			if run.State != model.ProactiveRunPendingClient {
				if run.State == model.ProactiveRunRunning {
					return ErrProactiveConflict
				}
				return ErrProactiveGone
			}
			if t.ID == "" || t.Status != model.ProactiveTaskActive {
				return ErrProactiveGone
			}
			if run.NextAttemptAt.After(now) {
				return ErrProactiveGone
			}
			if run.AttemptCount >= run.MaxAttempts {
				return ErrProactiveGone
			}
			if run.DeadlineAt != nil && !run.DeadlineAt.After(now) {
				return ErrProactiveGone
			}
			if run.AttemptCount == 0 && run.ScheduledFor.Before(cutoff) {
				return ErrProactiveGone
			}
			updates := map[string]any{
				"state":         model.ProactiveRunRunning,
				"attempt_count": run.AttemptCount + 1,
				"started_at":    now,
				"updated_at":    now,
			}
			if run.DeadlineAt == nil {
				updates["deadline_at"] = now.Add(deadline)
			}
			res := tx.Model(&model.ProactiveRun{}).Where("id = ? AND state = ?", run.ID, model.ProactiveRunPendingClient).Updates(updates)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return ErrProactiveConflict
			}
			if err := tx.Where("id = ?", run.ID).First(&run).Error; err != nil {
				return err
			}
			claimed = &run
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	return claimed, nil
}

// FindPendingClientRun 客户端轮询：最早一条可认领的 pending_client run（旧客户端仅 origin=user）。
func (r *ProactiveRepo) FindPendingClientRun(ctx context.Context, userID string, now time.Time, window time.Duration) (*model.ProactiveRun, error) {
	return r.FindPendingClientRunForClient(ctx, userID, now, window, false)
}

// FindPendingClientRunForClient 客户端轮询；includeReflection=false 时隔离 reflection run（旧客户端 capability 门）。
func (r *ProactiveRepo) FindPendingClientRunForClient(ctx context.Context, userID string, now time.Time, window time.Duration, includeReflection bool) (*model.ProactiveRun, error) {
	now = now.UTC()
	cutoff := now.Add(-window)
	var runs []model.ProactiveRun
	q := r.db.WithContext(ctx).
		Where("user_id = ? AND state = ? AND next_attempt_at <= ? AND attempt_count < max_attempts AND (deadline_at IS NULL OR deadline_at > ?) AND (attempt_count > 0 OR scheduled_for >= ?)",
			userID, model.ProactiveRunPendingClient, now, now, cutoff).
		Where("EXISTS (SELECT 1 FROM proactive_tasks t WHERE t.id = proactive_runs.task_id AND t.status = ?)", model.ProactiveTaskActive)
	if !includeReflection {
		q = q.Where("EXISTS (SELECT 1 FROM proactive_tasks t WHERE t.id = proactive_runs.task_id AND t.status = ? AND t.origin = ?)", model.ProactiveTaskActive, model.ProactiveOriginUser)
	}
	err := q.Order("scheduled_for ASC, id ASC").Limit(1).Find(&runs).Error
	if err != nil {
		return nil, err
	}
	if len(runs) == 0 {
		return nil, nil
	}
	return &runs[0], nil
}

// RecoverAllRunning 启动孤儿回收：所有 running → failed(scheduler_restarted)。
func (r *ProactiveRepo) RecoverAllRunning(ctx context.Context, now time.Time) (int, error) {
	now = now.UTC()
	res := r.db.WithContext(ctx).Model(&model.ProactiveRun{}).Where("state = ?", model.ProactiveRunRunning).
		Updates(map[string]any{"state": model.ProactiveRunFailed, "error": "scheduler_restarted", "finished_at": now, "updated_at": now})
	return int(res.RowsAffected), res.Error
}

// ReclaimStaleRunning 回收不在本进程活跃集合且 started_at 早于 cutoff 的 running。
func (r *ProactiveRepo) ReclaimStaleRunning(ctx context.Context, now, cutoff time.Time, activeRunIDs []string) (int, error) {
	q := r.db.WithContext(ctx).Model(&model.ProactiveRun{}).
		Where("state = ? AND started_at IS NOT NULL AND started_at < ?", model.ProactiveRunRunning, cutoff.UTC())
	if len(activeRunIDs) > 0 {
		q = q.Where("id NOT IN ?", activeRunIDs)
	}
	res := q.Updates(map[string]any{"state": model.ProactiveRunFailed, "error": "stale_running", "finished_at": now.UTC(), "updated_at": now.UTC()})
	return int(res.RowsAffected), res.Error
}

// FinalizeOpts — run 终态落库（done/need_user 与 delivery 同事务）。
type FinalizeOpts struct {
	State              string // done | need_user | failed | silent(reflection only)
	Summary            string
	ArtifactsJSON      string
	Error              string
	RefusalsJSON       string
	DeliveryKind       string // result | question | permission（state 非 done/need_user 时为空）
	DeliveryTitle      string
	DeliveryBody       string
	DeliveryCardTitle  string
	DeliveryCardBody   string
	DeliveryQuestion   string
	DeliveryDeniedJSON string
	DeliveryTTL        time.Duration
	RefKey             *string // 追问唯一键（reflection）
	ReflectionGate     *ReflectionFinalizeGate
}

// FinalizeRun 原子写 run 终态；done/need_user 同事务写 delivery（run_id 唯一兜底）。
// 锁顺序：task → run（与禁用/claim 等统一，避免 AB-BA 死锁）。
// 返回 ErrProactiveFinalized 表示已被其它路径终结（幂等保护）。
func (r *ProactiveRepo) FinalizeRun(ctx context.Context, runID string, now time.Time, opts FinalizeOpts) error {
	now = now.UTC()
	var pre model.ProactiveRun
	if err := r.db.WithContext(ctx).Select("id", "task_id").Where("id = ?", runID).First(&pre).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrProactiveNotFound
		}
		return err
	}
	return retryOnSQLiteBusy(ctx, func() error {
		return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var t model.ProactiveTask
			terr := lockRows(tx).Where("id = ?", pre.TaskID).First(&t).Error
			if terr != nil && !errors.Is(terr, gorm.ErrRecordNotFound) {
				return terr
			}
			var run model.ProactiveRun
			if err := lockRows(tx).Where("id = ?", runID).First(&run).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return ErrProactiveNotFound
				}
				return err
			}
			if run.State != model.ProactiveRunRunning {
				return ErrProactiveFinalized
			}
			snap, serr := run.ParseSnapshot()
			if serr != nil {
				logging.L().Warn("[proactive] parse run snapshot failed", zap.String("run_id", run.ID), zap.Error(serr))
				snap = nil
			}
			isReflection := snap != nil && snap.Origin == model.ProactiveOriginReflection
			if opts.State == model.ProactiveRunSilent && !isReflection {
				return fmt.Errorf("finalize run %s: silent state only allowed for reflection runs", runID)
			}
			state := opts.State
			summary := opts.Summary
			errorText := opts.Error
			if isReflection {
				if state != model.ProactiveRunDone && state != model.ProactiveRunNeedUser && state != model.ProactiveRunSilent && state != model.ProactiveRunFailed {
					return fmt.Errorf("finalize reflection run %s: invalid state %q", runID, state)
				}
				if t.ID == "" || t.Status != model.ProactiveTaskActive {
					if state != model.ProactiveRunSilent {
						logReflectionDowngrade(&run, "reflection_disabled")
					}
					state = model.ProactiveRunSilent
					summary = "reflection_disabled"
					errorText = ""
				}
			}
			deliver := state == model.ProactiveRunDone || state == model.ProactiveRunNeedUser
			if isReflection && deliver {
				gate := opts.ReflectionGate
				day := now
				loc := snapshotLocation(snap.Timezone)
				maxDeliveries := 0
				if gate != nil {
					if !gate.Now.IsZero() {
						day = gate.Now.UTC()
					}
					if gate.Location != nil {
						loc = gate.Location
					}
					maxDeliveries = gate.MaxDeliveriesPerDay
				}
				if maxDeliveries > 0 {
					localDay := day.In(loc)
					dayStart := time.Date(localDay.Year(), localDay.Month(), localDay.Day(), 0, 0, 0, 0, loc).UTC()
					dayEnd := time.Date(localDay.Year(), localDay.Month(), localDay.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, 1).UTC()
					used, cerr := countReflectionDeliveriesInRange(tx, run.UserID, dayStart, dayEnd)
					if cerr != nil {
						return cerr
					}
					if int(used) >= maxDeliveries {
						logReflectionDowngrade(&run, "reflection_daily_delivery_limit")
						state = model.ProactiveRunSilent
						summary = "reflection_daily_delivery_limit"
						errorText = ""
						deliver = false
					}
				}
				if deliver && opts.RefKey != nil {
					var existing int64
					if err := tx.Model(&model.ProactiveDelivery{}).
						Where("user_id = ? AND ref_key = ?", run.UserID, *opts.RefKey).Count(&existing).Error; err != nil {
						return err
					}
					if existing > 0 {
						logReflectionDowngrade(&run, "follow_up_already_asked")
						state = model.ProactiveRunSilent
						summary = "follow_up_already_asked"
						errorText = ""
						deliver = false
					}
				}
			}
			updates := map[string]any{
				"state":          state,
				"summary":        summary,
				"artifacts_json": opts.ArtifactsJSON,
				"error":          errorText,
				"refusals_json":  opts.RefusalsJSON,
				"finished_at":    now,
				"updated_at":     now,
			}
			res := tx.Model(&model.ProactiveRun{}).Where("id = ? AND state = ?", runID, model.ProactiveRunRunning).Updates(updates)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return ErrProactiveFinalized
			}
			if deliver {
				if opts.DeliveryKind == "" {
					return fmt.Errorf("finalize run %s: missing delivery kind for state %s", runID, state)
				}
				taskName := ""
				if snap != nil {
					taskName = snap.TaskName
				}
				expires := now.Add(opts.DeliveryTTL)
				if opts.DeliveryTTL <= 0 {
					expires = now.Add(7 * 24 * time.Hour)
				}
				title := opts.DeliveryTitle
				if isReflection && strings.TrimSpace(title) == "" {
					title = "主动发现"
				}
				d := model.ProactiveDelivery{
					ID:                   uuid.NewString(),
					UserID:               run.UserID,
					TaskID:               run.TaskID,
					TaskName:             taskName,
					RunID:                run.ID,
					RefKey:               opts.RefKey,
					Kind:                 opts.DeliveryKind,
					Title:                title,
					Body:                 opts.DeliveryBody,
					CardTitle:            opts.DeliveryCardTitle,
					CardBody:             opts.DeliveryCardBody,
					Question:             opts.DeliveryQuestion,
					PermissionDeniedJSON: opts.DeliveryDeniedJSON,
					State:                model.ProactiveDeliveryPending,
					CreatedAt:            now,
					ExpiresAt:            expires,
				}
				if isReflection {
					if cerr := tx.Create(&d).Error; cerr != nil {
						if isUniqueViolationErr(cerr) {
							reason := "delivery_conflict"
							if opts.RefKey != nil {
								reason = "follow_up_already_asked"
							}
							logReflectionDowngrade(&run, reason)
							if uerr := tx.Model(&model.ProactiveRun{}).Where("id = ?", runID).
								Updates(map[string]any{"state": model.ProactiveRunSilent, "summary": reason, "error": "", "updated_at": now}).Error; uerr != nil {
								return uerr
							}
						} else {
							return cerr
						}
					}
				} else {
					if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "run_id"}}, DoNothing: true}).Create(&d).Error; err != nil {
						return err
					}
				}
			}
			if run.Trigger == model.ProactiveTriggerScheduled {
				return completeOnceTasksTx(tx, []string{run.TaskID}, now)
			}
			return nil
		})
	})
}

// SetRunWorkerConv 记录 run 当前关联的隐藏 worker 会话 id。
func (r *ProactiveRepo) SetRunWorkerConv(ctx context.Context, runID, convID string) error {
	return r.db.WithContext(ctx).Model(&model.ProactiveRun{}).Where("id = ?", runID).
		Updates(map[string]any{"worker_conv_id": convID, "updated_at": time.Now().UTC()}).Error
}

// ScheduleRunRetry 处理 finish(retry)：重读 task 状态；deleted → cancelled(task_deleted)；
// 否则回 pending/pending_client 冻结（不判断 paused）。返回 (新 state, 是否 cancelled, err)。锁顺序 task → run。
func (r *ProactiveRepo) ScheduleRunRetry(ctx context.Context, runID string, now, nextAttempt time.Time, reason string) (string, bool, error) {
	now = now.UTC()
	nextAttempt = nextAttempt.UTC()
	var pre model.ProactiveRun
	if err := r.db.WithContext(ctx).Select("id", "task_id").Where("id = ?", runID).First(&pre).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", false, ErrProactiveNotFound
		}
		return "", false, err
	}
	var state string
	cancelled := false
	err := retryOnSQLiteBusy(ctx, func() error {
		state, cancelled = "", false
		return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var t model.ProactiveTask
			terr := lockRows(tx).Where("id = ?", pre.TaskID).First(&t).Error
			if terr != nil && !errors.Is(terr, gorm.ErrRecordNotFound) {
				return terr
			}
			var run model.ProactiveRun
			if err := lockRows(tx).Where("id = ?", runID).First(&run).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return ErrProactiveNotFound
				}
				return err
			}
			if run.State != model.ProactiveRunRunning {
				return ErrProactiveFinalized
			}
			if t.ID != "" && t.Status == model.ProactiveTaskDeleted {
				res := tx.Model(&model.ProactiveRun{}).Where("id = ? AND state = ?", runID, model.ProactiveRunRunning).
					Updates(map[string]any{"state": model.ProactiveRunCancelled, "error": "task_deleted", "finished_at": now, "updated_at": now})
				if res.Error != nil {
					return res.Error
				}
				cancelled = true
				state = model.ProactiveRunCancelled
				return nil
			}
			nextState := model.ProactiveRunPending
			if run.RequiresClient {
				nextState = model.ProactiveRunPendingClient
			}
			res := tx.Model(&model.ProactiveRun{}).Where("id = ? AND state = ?", runID, model.ProactiveRunRunning).
				Updates(map[string]any{
					"state":           nextState,
					"next_attempt_at": nextAttempt,
					"retry_reason":    reason,
					"error":           "",
					"updated_at":      now,
				})
			if res.Error != nil {
				return res.Error
			}
			state = nextState
			return nil
		})
	})
	return state, cancelled, err
}

// RequeueClientDisconnected 断流保险：无 durable write 且次数/deadline 允许 → 退回 pending_client
// （清空 worker_conv_id，下次 attempt 用新会话）；task deleted → cancelled；否则 failed(client_disconnected)。
// 锁顺序 task → run。返回 (requeued, cancelled, err)。
func (r *ProactiveRepo) RequeueClientDisconnected(ctx context.Context, runID string, now time.Time, retryDelay time.Duration) (bool, bool, error) {
	now = now.UTC()
	var pre model.ProactiveRun
	if err := r.db.WithContext(ctx).Select("id", "task_id").Where("id = ?", runID).First(&pre).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return false, false, ErrProactiveNotFound
		}
		return false, false, err
	}
	requeued, cancelled := false, false
	err := retryOnSQLiteBusy(ctx, func() error {
		requeued, cancelled = false, false
		return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var t model.ProactiveTask
			terr := lockRows(tx).Where("id = ?", pre.TaskID).First(&t).Error
			if terr != nil && !errors.Is(terr, gorm.ErrRecordNotFound) {
				return terr
			}
			var run model.ProactiveRun
			if err := lockRows(tx).Where("id = ?", runID).First(&run).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return ErrProactiveNotFound
				}
				return err
			}
			if run.State != model.ProactiveRunRunning {
				return ErrProactiveFinalized
			}
			if t.ID != "" && t.Status == model.ProactiveTaskDeleted {
				res := tx.Model(&model.ProactiveRun{}).Where("id = ? AND state = ?", runID, model.ProactiveRunRunning).
					Updates(map[string]any{"state": model.ProactiveRunCancelled, "error": "task_deleted", "finished_at": now, "updated_at": now})
				if res.Error != nil {
					return res.Error
				}
				cancelled = true
				return nil
			}
			canRequeue := run.AttemptCount < run.MaxAttempts && run.DeadlineAt != nil && now.Before(*run.DeadlineAt)
			if canRequeue {
				next := now.Add(retryDelay)
				res := tx.Model(&model.ProactiveRun{}).Where("id = ? AND state = ?", runID, model.ProactiveRunRunning).
					Updates(map[string]any{
						"state":           model.ProactiveRunPendingClient,
						"next_attempt_at": next,
						"worker_conv_id":  "",
						"error":           "",
						"updated_at":      now,
					})
				if res.Error != nil {
					return res.Error
				}
				requeued = true
				return nil
			}
			res := tx.Model(&model.ProactiveRun{}).Where("id = ? AND state = ?", runID, model.ProactiveRunRunning).
				Updates(map[string]any{
					"state":       model.ProactiveRunFailed,
					"error":       "client_disconnected",
					"finished_at": now,
					"updated_at":  now,
				})
			if res.Error != nil {
				return res.Error
			}
			return nil
		})
	})
	return requeued, cancelled, err
}

// —— Deliveries ——

func (r *ProactiveRepo) ExpireDeliveries(ctx context.Context, now time.Time) (int, error) {
	res := r.db.WithContext(ctx).Model(&model.ProactiveDelivery{}).
		Where("state = ? AND expires_at <= ?", model.ProactiveDeliveryPending, now.UTC()).
		Updates(map[string]any{"state": model.ProactiveDeliveryExpired})
	return int(res.RowsAffected), res.Error
}

func (r *ProactiveRepo) ListPendingDeliveries(ctx context.Context, userID string, now time.Time, limit int) ([]model.ProactiveDelivery, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	var list []model.ProactiveDelivery
	err := r.db.WithContext(ctx).
		Where("user_id = ? AND state = ? AND expires_at > ?", userID, model.ProactiveDeliveryPending, now.UTC()).
		Order("created_at ASC, id ASC").Limit(limit).Find(&list).Error
	return list, err
}

// DismissDeliveries 手动关闭一组待查看投递：仅本人仍 pending 且未过期的行置 dismissed。
// 幂等：已 opened/expired/dismissed 或不属于本人的行不匹配、不报错。
func (r *ProactiveRepo) DismissDeliveries(ctx context.Context, userID string, ids []string, now time.Time) (int, error) {
	uniq := dedupeStrings(ids)
	if len(uniq) == 0 {
		return 0, ErrProactiveBadRequest
	}
	res := r.db.WithContext(ctx).Model(&model.ProactiveDelivery{}).
		Where("user_id = ? AND id IN ? AND state = ? AND expires_at > ?", userID, uniq, model.ProactiveDeliveryPending, now.UTC()).
		Updates(map[string]any{"state": model.ProactiveDeliveryDismissed})
	return int(res.RowsAffected), res.Error
}

// OpenDeliveries 打开一组投递：事务内建会话 + 首条 assistant 消息 + 回填 delivery（并发幂等）。
func (r *ProactiveRepo) OpenDeliveries(ctx context.Context, userID string, ids []string, now time.Time) (string, error) {
	now = now.UTC()
	uniq := dedupeStrings(ids)
	if len(uniq) == 0 {
		return "", ErrProactiveBadRequest
	}
	sort.Strings(uniq)
	var convID string
	err := retryOnSQLiteBusy(ctx, func() error {
		convID = ""
		return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var rows []model.ProactiveDelivery
			if err := lockRows(tx).Where("id IN ?", uniq).Order("id ASC").Find(&rows).Error; err != nil {
				return err
			}
			byID := make(map[string]*model.ProactiveDelivery, len(rows))
			for i := range rows {
				byID[rows[i].ID] = &rows[i]
			}
			var pending []*model.ProactiveDelivery
			openedConv := map[string]bool{}
			for _, id := range uniq {
				row := byID[id]
				if row == nil || row.UserID != userID {
					return ErrProactiveNotFound
				}
				switch row.State {
				case model.ProactiveDeliveryExpired, model.ProactiveDeliveryDismissed:
					return ErrProactiveGone
				case model.ProactiveDeliveryPending:
					if !row.ExpiresAt.After(now) {
						return ErrProactiveGone
					}
					pending = append(pending, row)
				case model.ProactiveDeliveryOpened:
					openedConv[row.ConversationID] = true
				default:
					return ErrProactiveGone
				}
			}
			if len(pending) == 0 {
				if len(openedConv) == 1 {
					for cid := range openedConv {
						convID = cid
						return nil
					}
				}
				return ErrProactiveConflict
			}
			// 读取关联 run（日期按快照时区 / artifacts）
			runIDs := make([]string, 0, len(pending))
			for _, d := range pending {
				runIDs = append(runIDs, d.RunID)
			}
			var runs []model.ProactiveRun
			if err := tx.Where("id IN ?", runIDs).Find(&runs).Error; err != nil {
				return err
			}
			runByID := make(map[string]*model.ProactiveRun, len(runs))
			for i := range runs {
				runByID[runs[i].ID] = &runs[i]
			}
			sort.SliceStable(pending, func(i, j int) bool {
				if pending[i].CreatedAt.Equal(pending[j].CreatedAt) {
					return pending[i].ID < pending[j].ID
				}
				return pending[i].CreatedAt.Before(pending[j].CreatedAt)
			})
			isReflectionRun := func(runID string) bool {
				run := runByID[runID]
				if run == nil {
					return false
				}
				snap, err := run.ParseSnapshot()
				if err != nil || snap == nil {
					logging.L().Warn("[proactive] parse run snapshot failed", zap.String("run_id", run.ID), zap.Error(err))
					return false
				}
				return snap.Origin == model.ProactiveOriginReflection
			}
			title := ""
			body := ""
			if len(pending) == 1 {
				d := pending[0]
				title = deliveryTitle(d)
				body = d.Body
				if run := runByID[d.RunID]; run != nil {
					if snap, err := run.ParseSnapshot(); err != nil || snap == nil {
						logging.L().Warn("[proactive] parse run snapshot failed", zap.String("run_id", run.ID), zap.Error(err))
					} else {
						loc := snapshotLocation(snap.Timezone)
						date := run.ScheduledFor.In(loc).Format("2006-01-02")
						if snap.Origin == model.ProactiveOriginReflection {
							if strings.TrimSpace(d.Title) != "" {
								title = d.Title
							} else {
								title = d.TaskName + " · " + date
							}
						} else {
							title = d.TaskName + " · " + date
						}
					}
				}
			} else {
				title = fmt.Sprintf("主动任务结果（%d 条）", len(pending))
				var b strings.Builder
				for i, d := range pending {
					if i > 0 {
						b.WriteString("\n\n")
					}
					loc := time.UTC
					if run := runByID[d.RunID]; run != nil {
						if snap, err := run.ParseSnapshot(); err != nil || snap == nil {
							logging.L().Warn("[proactive] parse run snapshot failed", zap.String("run_id", run.ID), zap.Error(err))
						} else {
							loc = snapshotLocation(snap.Timezone)
						}
					}
					date := d.CreatedAt.In(loc).Format("2006-01-02")
					if run := runByID[d.RunID]; run != nil {
						date = run.ScheduledFor.In(loc).Format("2006-01-02")
					}
					heading := d.TaskName
					if isReflectionRun(d.RunID) && strings.TrimSpace(d.Title) != "" {
						heading = d.Title
					}
					fmt.Fprintf(&b, "### %s · %s\n%s", heading, date, d.Body)
				}
				body = b.String()
			}
			pctx := model.ProactiveContext{}
			for _, d := range pending {
				item := model.ProactiveContextItem{
					TaskID:     d.TaskID,
					TaskName:   d.TaskName,
					DeliveryID: d.ID,
					RunID:      d.RunID,
					Kind:       d.Kind,
					Question:   d.Question,
				}
				if run := runByID[d.RunID]; run != nil {
					item.Summary = run.Summary
					refs, rerr := run.ParseRefusals()
					if rerr != nil {
						logging.L().Warn("[proactive] parse run refusals failed", zap.String("run_id", run.ID), zap.Error(rerr))
					}
					for _, ref := range refs {
						if ref.Grantable {
							item.PermissionDenied = append(item.PermissionDenied, ref.Display())
						}
					}
				} else if d.PermissionDeniedJSON != "" {
					if err := json.Unmarshal([]byte(d.PermissionDeniedJSON), &item.PermissionDenied); err != nil {
						logging.L().Warn("[proactive] parse delivery permission denied failed", zap.String("delivery_id", d.ID), zap.Error(err))
					}
				}
				pctx.Items = append(pctx.Items, item)
			}
			extra := model.ConversationExtra{ProactiveContext: &pctx}
			extraJSON, err := json.Marshal(&extra)
			if err != nil {
				return err
			}
			conv := model.Conversation{
				ID:     uuid.NewString(),
				UserID: userID,
				Title:  truncateRunesProactive(title, 200),
				Mode:   model.ConvModeWork,
				Extra:  string(extraJSON),
			}
			if err := tx.Create(&conv).Error; err != nil {
				return err
			}
			msg := model.Message{
				ID:             idgen.NewMessageID(),
				ConversationID: conv.ID,
				UserID:         userID,
				Role:           "assistant",
				Content:        body,
				Status:         model.MsgStatusNormal,
			}
			if err := tx.Create(&msg).Error; err != nil {
				return err
			}
			pendingIDs := make([]string, 0, len(pending))
			for _, d := range pending {
				pendingIDs = append(pendingIDs, d.ID)
			}
			res := tx.Model(&model.ProactiveDelivery{}).
				Where("id IN ? AND state = ?", pendingIDs, model.ProactiveDeliveryPending).
				Updates(map[string]any{
					"state":           model.ProactiveDeliveryOpened,
					"conversation_id": conv.ID,
					"opened_at":       now,
				})
			if res.Error != nil {
				return res.Error
			}
			if int(res.RowsAffected) != len(pendingIDs) {
				return ErrProactiveConflict
			}
			convID = conv.ID
			return nil
		})
	})
	return convID, err
}

func deliveryTitle(d *model.ProactiveDelivery) string {
	if strings.TrimSpace(d.Title) != "" {
		return d.Title
	}
	return d.TaskName
}

func snapshotLocation(tz string) *time.Location {
	loc, err := time.LoadLocation(tz)
	if err != nil || loc == nil {
		logging.L().Warn("[proactive] invalid snapshot timezone, fallback UTC", zap.String("timezone", tz), zap.Error(err))
		return time.UTC
	}
	return loc
}

func truncateRunesProactive(s string, max int) string {
	rs := []rune(s)
	if max <= 0 || len(rs) <= max {
		return s
	}
	return string(rs[:max])
}

// —— Queries (list_runs / get_run / overview) ——

func (r *ProactiveRepo) ListRuns(ctx context.Context, userID, taskID, status string, limit, offset int) ([]model.ProactiveRun, int64, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	q := r.db.WithContext(ctx).Model(&model.ProactiveRun{}).
		Joins("JOIN proactive_tasks pt ON pt.id = proactive_runs.task_id AND pt.origin = ?", model.ProactiveOriginUser).
		Where("proactive_runs.user_id = ?", userID)
	if taskID != "" {
		q = q.Where("proactive_runs.task_id = ?", taskID)
	}
	if status != "" {
		q = q.Where("proactive_runs.state = ?", status)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var list []model.ProactiveRun
	err := q.Select("proactive_runs.*").Order("proactive_runs.created_at DESC, proactive_runs.id DESC").Limit(limit).Offset(offset).Find(&list).Error
	return list, total, err
}

// FindRunByID 用户工具侧查询：仅返回 origin=user 任务对应的 run（隐藏 reflection run 等同不存在）。
func (r *ProactiveRepo) FindRunByID(ctx context.Context, userID, runID string) (*model.ProactiveRun, error) {
	var run model.ProactiveRun
	err := r.db.WithContext(ctx).Model(&model.ProactiveRun{}).
		Joins("JOIN proactive_tasks pt ON pt.id = proactive_runs.task_id AND pt.origin = ?", model.ProactiveOriginUser).
		Where("proactive_runs.id = ? AND proactive_runs.user_id = ?", runID, userID).
		Select("proactive_runs.*").First(&run).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &run, nil
}

// FindRunByIDAnyForUser 内部/客户端执行路径：按 user 校验但任意 origin（reflection run 需配合 capability）。
func (r *ProactiveRepo) FindRunByIDAnyForUser(ctx context.Context, userID, runID string) (*model.ProactiveRun, error) {
	var run model.ProactiveRun
	err := r.db.WithContext(ctx).Where("id = ? AND user_id = ?", runID, userID).First(&run).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &run, nil
}

func (r *ProactiveRepo) FindRunByIDAny(ctx context.Context, runID string) (*model.ProactiveRun, error) {
	var run model.ProactiveRun
	err := r.db.WithContext(ctx).Where("id = ?", runID).First(&run).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &run, nil
}

func (r *ProactiveRepo) DeliveriesByRunIDs(ctx context.Context, runIDs []string) (map[string]*model.ProactiveDelivery, error) {
	out := make(map[string]*model.ProactiveDelivery)
	if len(runIDs) == 0 {
		return out, nil
	}
	var rows []model.ProactiveDelivery
	if err := r.db.WithContext(ctx).Where("run_id IN ?", runIDs).Find(&rows).Error; err != nil {
		return nil, err
	}
	for i := range rows {
		out[rows[i].RunID] = &rows[i]
	}
	return out, nil
}

func (r *ProactiveRepo) CountPendingDeliveriesByTask(ctx context.Context, userID string, now time.Time, taskIDs []string) (map[string]int64, error) {
	out := make(map[string]int64)
	if len(taskIDs) == 0 {
		return out, nil
	}
	type row struct {
		TaskID string
		Cnt    int64
	}
	var rows []row
	err := r.db.WithContext(ctx).Model(&model.ProactiveDelivery{}).
		Select("task_id, count(*) AS cnt").
		Where("user_id = ? AND state = ? AND expires_at > ? AND task_id IN ?", userID, model.ProactiveDeliveryPending, now.UTC(), taskIDs).
		Group("task_id").Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, rw := range rows {
		out[rw.TaskID] = rw.Cnt
	}
	return out, nil
}

func (r *ProactiveRepo) ListPendingDeliveriesByTask(ctx context.Context, userID, taskID string, now time.Time) ([]model.ProactiveDelivery, error) {
	var rows []model.ProactiveDelivery
	err := r.db.WithContext(ctx).
		Where("user_id = ? AND task_id = ? AND state = ? AND expires_at > ?", userID, taskID, model.ProactiveDeliveryPending, now.UTC()).
		Order("created_at DESC, id DESC").Find(&rows).Error
	return rows, err
}

// ListRunsForTasks 批量取多任务最近一条 run（overview 用；避免 N+1）。
func (r *ProactiveRepo) ListRunsForTasks(ctx context.Context, taskIDs []string) (map[string]*model.ProactiveRun, error) {
	out := make(map[string]*model.ProactiveRun)
	if len(taskIDs) == 0 {
		return out, nil
	}
	var runs []model.ProactiveRun
	if err := r.db.WithContext(ctx).Where("task_id IN ?", taskIDs).Order("created_at DESC, id DESC").Find(&runs).Error; err != nil {
		return nil, err
	}
	for i := range runs {
		if _, ok := out[runs[i].TaskID]; !ok {
			rr := runs[i]
			out[rr.TaskID] = &rr
		}
	}
	return out, nil
}

// OverviewTask / Overview / OverviewCounts — GET /api/proactive/overview 输出。
type OverviewTask struct {
	ID                   string           `json:"id"`
	Name                 string           `json:"name"`
	Status               string           `json:"status"`
	ScheduleSummary      string           `json:"schedule_summary"`
	NextScheduledFor     *time.Time       `json:"next_scheduled_for,omitempty"`
	Timezone             string           `json:"timezone"`
	LastRun              *OverviewLastRun `json:"last_run"`
	PendingDeliveryCount int64            `json:"pending_delivery_count"`
}

type OverviewLastRun struct {
	ID           string     `json:"id"`
	State        string     `json:"state"`
	Trigger      string     `json:"trigger"`
	ScheduledFor time.Time  `json:"scheduled_for"`
	FinishedAt   *time.Time `json:"finished_at,omitempty"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

type OverviewCounts struct {
	Active            int `json:"active"`
	Paused            int `json:"paused"`
	Completed         int `json:"completed"`
	Total             int `json:"total"`
	PendingDeliveries int `json:"pending_deliveries"`
}

type ProactiveOverview struct {
	Tasks  []OverviewTask `json:"tasks"`
	Counts OverviewCounts `json:"counts"`
}

// Overview 任务总览（默认排除 deleted；pending 计数仅 pending 且未过期；last_run 含 missed/cancelled/manual）。
func (r *ProactiveRepo) Overview(ctx context.Context, userID string, now time.Time) (*ProactiveOverview, error) {
	var tasks []model.ProactiveTask
	if err := r.db.WithContext(ctx).Where("user_id = ? AND origin = ? AND status <> ?", userID, model.ProactiveOriginUser, model.ProactiveTaskDeleted).
		Order("created_at DESC, id DESC").Find(&tasks).Error; err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(tasks))
	for i := range tasks {
		ids = append(ids, tasks[i].ID)
	}
	lastRuns, err := r.ListRunsForTasks(ctx, ids)
	if err != nil {
		return nil, err
	}
	pendingCounts, err := r.CountPendingDeliveriesByTask(ctx, userID, now, ids)
	if err != nil {
		return nil, err
	}
	out := &ProactiveOverview{Tasks: make([]OverviewTask, 0, len(tasks))}
	for i := range tasks {
		t := &tasks[i]
		item := OverviewTask{
			ID:                   t.ID,
			Name:                 t.Name,
			Status:               t.Status,
			ScheduleSummary:      proactive.DescribeProactiveSchedule(t.ScheduleKind, t.CronExpr, t.Timezone, t.RunAt),
			NextScheduledFor:     t.NextScheduledFor,
			Timezone:             t.Timezone,
			PendingDeliveryCount: pendingCounts[t.ID],
		}
		if lr := lastRuns[t.ID]; lr != nil {
			item.LastRun = &OverviewLastRun{
				ID:           lr.ID,
				State:        lr.State,
				Trigger:      lr.Trigger,
				ScheduledFor: lr.ScheduledFor,
				FinishedAt:   lr.FinishedAt,
				UpdatedAt:    lr.UpdatedAt,
			}
		}
		out.Tasks = append(out.Tasks, item)
		out.Counts.Total++
		out.Counts.PendingDeliveries += int(pendingCounts[t.ID])
		switch t.Status {
		case model.ProactiveTaskActive:
			out.Counts.Active++
		case model.ProactiveTaskPaused:
			out.Counts.Paused++
		case model.ProactiveTaskCompleted:
			out.Counts.Completed++
		}
	}
	return out, nil
}

// FindRunsByTaskLatest 取某任务最近一条 run（get_task 用）。
func (r *ProactiveRepo) LatestRunForTask(ctx context.Context, userID, taskID string) (*model.ProactiveRun, error) {
	var runs []model.ProactiveRun
	err := r.db.WithContext(ctx).Where("user_id = ? AND task_id = ?", userID, taskID).
		Order("created_at DESC, id DESC").Limit(1).Find(&runs).Error
	if err != nil {
		return nil, err
	}
	if len(runs) == 0 {
		return nil, nil
	}
	return &runs[0], nil
}

// HasActiveRun 某任务是否存在 running/pending_client（run_now busy 判断）。
func (r *ProactiveRepo) HasActiveRun(ctx context.Context, taskID string) (bool, error) {
	var cnt int64
	err := r.db.WithContext(ctx).Model(&model.ProactiveRun{}).
		Where("task_id = ? AND state IN ?", taskID, []string{model.ProactiveRunRunning, model.ProactiveRunPendingClient}).
		Count(&cnt).Error
	return cnt > 0, err
}

// CreateManualRun 新建 manual run（run_now 用）。
func (r *ProactiveRepo) CreateManualRun(ctx context.Context, t *model.ProactiveTask, now time.Time, defaultMaxAttempts int) (*model.ProactiveRun, error) {
	now = now.UTC()
	if defaultMaxAttempts <= 0 {
		defaultMaxAttempts = 6
	}
	grant, err := t.ParseGrant()
	if err != nil {
		return nil, err
	}
	outs, err := t.ParseRequiredOutputs()
	if err != nil {
		return nil, err
	}
	snap := model.ProactiveConfigSnapshot{
		TaskName:        t.Name,
		Instruction:     t.Instruction,
		ScheduleKind:    t.ScheduleKind,
		CronExpr:        t.CronExpr,
		RunAt:           t.RunAt,
		Timezone:        t.Timezone,
		Grant:           *grant,
		RequiredOutputs: *outs,
		MaxAttempts:     defaultMaxAttempts,
	}
	snapJSON, err := json.Marshal(&snap)
	if err != nil {
		return nil, err
	}
	run := &model.ProactiveRun{
		ID:                 uuid.NewString(),
		UserID:             t.UserID,
		TaskID:             t.ID,
		Trigger:            model.ProactiveTriggerManual,
		OccurrenceKey:      "manual:" + uuid.NewString(),
		ScheduledFor:       now,
		ConfigSnapshotJSON: string(snapJSON),
		RequiresClient:     grant.RequiresClient(),
		State:              model.ProactiveRunPending,
		AttemptCount:       0,
		MaxAttempts:        defaultMaxAttempts,
		NextAttemptAt:      now,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	if err := r.db.WithContext(ctx).Create(run).Error; err != nil {
		return nil, err
	}
	return run, nil
}

// LogProactiveTransition 统一日志一行（只带 id/状态/次数/错误码，不记正文）。
func LogProactiveTransition(component, runID, state string, attempt int, errCode string) {
	logging.L().Info("[proactive] "+component,
		zap.String("run_id", shortIDForLog(runID)),
		zap.String("state", state),
		zap.Int("attempt", attempt),
		zap.String("error_code", errCode))
}

func shortIDForLog(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}
