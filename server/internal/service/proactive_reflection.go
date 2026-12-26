package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"xhan-helper/internal/config"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
)

// ReflectionInstruction — 隐藏 reflection 任务固定指令（不暴露给用户工具）。
const ReflectionInstruction = "主动发现：结合用户最近事件、记忆与历史投递，联网寻找用户不知道的新事实（必须带来源 URL），或对近期未闭环事件做一次适时追问；没有值得打扰用户的新增价值就静默。"

// FollowUpRefKey 返回追问去重键。
func FollowUpRefKey(eventID string) string { return "follow_up:" + eventID }

// ReflectionFollowUpCheck — 追问硬门输入。
type ReflectionFollowUpCheck struct {
	EventID    string
	Importance string // normal|high
	Reason     string
}

// ReflectionFinalizeGate — FinalizeRun 的 reflection 门控参数。
type ReflectionFinalizeGate struct {
	MaxDeliveriesPerDay int
	Location            *time.Location
	Now                 time.Time
}

// DeliveryHistoryFilter — proactive_history 查询条件。
type DeliveryHistoryFilter struct {
	From    *time.Time
	To      *time.Time
	State   string
	Keyword string
}

func isUniqueViolationErr(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "unique constraint") || strings.Contains(s, "duplicate entry") ||
		strings.Contains(s, "unique failed") || strings.Contains(s, "duplicate key")
}

func reflectionSystemKey(userID string) string { return "reflection:" + userID }

// FindReflectionTask 按 system_key 查隐藏 reflection 任务（内部使用）。
func (r *ProactiveRepo) FindReflectionTask(ctx context.Context, userID string) (*model.ProactiveTask, error) {
	var t model.ProactiveTask
	key := reflectionSystemKey(userID)
	err := r.db.WithContext(ctx).Where("system_key = ? AND user_id = ?", key, userID).First(&t).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// EnsureReflectionTask 幂等创建隐藏 reflection 任务（并发唯一冲突后重查）。
func (r *ProactiveRepo) EnsureReflectionTask(ctx context.Context, userID string, now time.Time, tz, instruction, grantJSON string) (*model.ProactiveTask, error) {
	now = now.UTC()
	if existing, err := r.FindReflectionTask(ctx, userID); err != nil {
		return nil, err
	} else if existing != nil {
		return existing, nil
	}
	if strings.TrimSpace(tz) == "" {
		tz = config.ProactiveDefaultTimezone
	}
	if strings.TrimSpace(instruction) == "" {
		instruction = ReflectionInstruction
	}
	key := reflectionSystemKey(userID)
	t := &model.ProactiveTask{
		ID:                  uuid.NewString(),
		UserID:              userID,
		Name:                "主动发现",
		Instruction:         instruction,
		Status:              model.ProactiveTaskActive,
		Origin:              model.ProactiveOriginReflection,
		TriggerKind:         model.ProactiveTriggerKindClientActive,
		SystemKey:           &key,
		ScheduleKind:        "",
		Timezone:            tz,
		GrantJSON:           grantJSON,
		RequiredOutputsJSON: "{}",
		ConfirmedAt:         &now,
		CreatedAt:           now,
		UpdatedAt:           now,
	}
	var created *model.ProactiveTask
	err := retryOnSQLiteBusy(ctx, func() error {
		cerr := r.db.WithContext(ctx).Create(t).Error
		if cerr == nil {
			created = t
			return nil
		}
		if isUniqueViolationErr(cerr) {
			existing, ferr := r.FindReflectionTask(ctx, userID)
			if ferr != nil {
				return ferr
			}
			if existing != nil {
				created = existing
				return nil
			}
		}
		return cerr
	})
	if err != nil {
		return nil, fmt.Errorf("ensure reflection task: %w", err)
	}
	return created, nil
}

// SetReflectionEnabled 开启/关闭 reflection 隐藏任务；关闭时同事务清理未开始的 run 与未打开投递。
// 锁顺序：task → run/delivery（与 FinalizeRun/claim 等一致）。
func (r *ProactiveRepo) SetReflectionEnabled(ctx context.Context, userID string, enabled bool, now time.Time, tz, instruction, grantJSON string) (*model.ProactiveTask, error) {
	now = now.UTC()
	if enabled {
		if _, err := r.EnsureReflectionTask(ctx, userID, now, tz, instruction, grantJSON); err != nil {
			return nil, err
		}
	}
	key := reflectionSystemKey(userID)
	var out *model.ProactiveTask
	err := retryOnSQLiteBusy(ctx, func() error {
		out = nil
		return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var t model.ProactiveTask
			err := lockRows(tx).Where("system_key = ? AND user_id = ?", key, userID).First(&t).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				if enabled {
					return fmt.Errorf("reflection task missing after ensure")
				}
				return nil
			}
			if err != nil {
				return err
			}
			if enabled {
				confirmedAt := t.ConfirmedAt
				if t.Status != model.ProactiveTaskActive || confirmedAt == nil {
					c := now
					confirmedAt = &c
				}
				updates := map[string]any{
					"status":       model.ProactiveTaskActive,
					"origin":       model.ProactiveOriginReflection,
					"trigger_kind": model.ProactiveTriggerKindClientActive,
					"instruction":  instruction,
					"timezone":     tz,
					"grant_json":   grantJSON,
					"confirmed_at": confirmedAt,
					"updated_at":   now,
				}
				if err := tx.Model(&model.ProactiveTask{}).Where("id = ?", t.ID).Updates(updates).Error; err != nil {
					return err
				}
				t.Status = model.ProactiveTaskActive
				t.Instruction = instruction
				t.Timezone = tz
				t.GrantJSON = grantJSON
				t.ConfirmedAt = confirmedAt
				t.UpdatedAt = now
				out = &t
				return nil
			}
			if err := tx.Model(&model.ProactiveTask{}).Where("id = ?", t.ID).
				Updates(map[string]any{"status": model.ProactiveTaskPaused, "next_scheduled_for": nil, "updated_at": now}).Error; err != nil {
				return err
			}
			if err := tx.Model(&model.ProactiveRun{}).
				Where("user_id = ? AND task_id = ? AND `trigger` = ? AND state IN ?", userID, t.ID, model.ProactiveTriggerReflection, []string{model.ProactiveRunPending, model.ProactiveRunPendingClient}).
				Updates(map[string]any{
					"state":       model.ProactiveRunCancelled,
					"error":       "reflection_disabled",
					"finished_at": now,
					"updated_at":  now,
				}).Error; err != nil {
				return err
			}
			if err := tx.Model(&model.ProactiveDelivery{}).
				Where("user_id = ? AND task_id = ? AND state = ?", userID, t.ID, model.ProactiveDeliveryPending).
				Updates(map[string]any{"state": model.ProactiveDeliveryDismissed}).Error; err != nil {
				return err
			}
			t.Status = model.ProactiveTaskPaused
			t.UpdatedAt = now
			out = &t
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// CreateReflectionRunIfEligible 服务端策略门：锁隐藏任务行，校验 opt-in/并发/冷却/每日评估上限。
func (r *ProactiveRepo) CreateReflectionRunIfEligible(ctx context.Context, userID string, now time.Time, cfg config.ProactiveReflectionConfig) (*model.ProactiveRun, *time.Time, string, error) {
	now = now.UTC()
	minInterval := time.Duration(cfg.MinIntervalMinutes) * time.Minute
	maxEval := cfg.MaxEvaluationsPerDay
	if maxEval <= 0 {
		maxEval = config.ProactiveReflectionDefaultMaxEvaluationsPerDay
	}
	key := reflectionSystemKey(userID)
	var (
		created *model.ProactiveRun
		nextAt  *time.Time
		reason  string
	)
	err := retryOnSQLiteBusy(ctx, func() error {
		created, nextAt, reason = nil, nil, ""
		return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var t model.ProactiveTask
			err := lockRows(tx).Where("system_key = ? AND user_id = ?", key, userID).First(&t).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				reason = "disabled"
				return nil
			}
			if err != nil {
				return err
			}
			if t.Status != model.ProactiveTaskActive || t.Origin != model.ProactiveOriginReflection {
				reason = "disabled"
				return nil
			}
			var busy int64
			if err := tx.Model(&model.ProactiveRun{}).
				Where("user_id = ? AND `trigger` = ? AND state IN ?", userID, model.ProactiveTriggerReflection, []string{model.ProactiveRunPending, model.ProactiveRunPendingClient, model.ProactiveRunRunning}).
				Count(&busy).Error; err != nil {
				return err
			}
			if busy > 0 {
				reason = "busy"
				return nil
			}
			var latest []model.ProactiveRun
			if err := tx.Where("user_id = ? AND `trigger` = ?", userID, model.ProactiveTriggerReflection).
				Order("created_at DESC, id DESC").Limit(1).Find(&latest).Error; err != nil {
				return err
			}
			if len(latest) > 0 && minInterval > 0 {
				cool := latest[0].CreatedAt.UTC().Add(minInterval)
				if now.Before(cool) {
					reason = "cooldown"
					nextAt = &cool
					return nil
				}
			}
			loc := snapshotLocation(t.Timezone)
			localNow := now.In(loc)
			dayStart := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, loc).UTC()
			dayEnd := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, 1).UTC()
			var todayCount int64
			if err := tx.Model(&model.ProactiveRun{}).
				Where("user_id = ? AND `trigger` = ? AND created_at >= ? AND created_at < ?", userID, model.ProactiveTriggerReflection, dayStart, dayEnd).
				Count(&todayCount).Error; err != nil {
				return err
			}
			if int(todayCount) >= maxEval {
				reason = "daily_limit"
				de := dayEnd
				nextAt = &de
				return nil
			}
			grant, gerr := t.ParseGrant()
			if gerr != nil {
				return fmt.Errorf("parse reflection grant: %w", gerr)
			}
			outs, oerr := t.ParseRequiredOutputs()
			if oerr != nil {
				return fmt.Errorf("parse reflection required outputs: %w", oerr)
			}
			runID := uuid.NewString()
			snap := model.ProactiveConfigSnapshot{
				TaskName:        t.Name,
				Instruction:     t.Instruction,
				ScheduleKind:    t.ScheduleKind,
				CronExpr:        t.CronExpr,
				RunAt:           t.RunAt,
				Timezone:        t.Timezone,
				Grant:           *grant,
				RequiredOutputs: *outs,
				MaxAttempts:     1,
				Origin:          model.ProactiveOriginReflection,
			}
			snapJSON, merr := json.Marshal(&snap)
			if merr != nil {
				return merr
			}
			run := &model.ProactiveRun{
				ID:                 runID,
				UserID:             userID,
				TaskID:             t.ID,
				Trigger:            model.ProactiveTriggerReflection,
				OccurrenceKey:      "reflection:" + runID,
				ScheduledFor:       now,
				ConfigSnapshotJSON: string(snapJSON),
				RequiresClient:     true,
				State:              model.ProactiveRunPendingClient,
				AttemptCount:       0,
				MaxAttempts:        1,
				NextAttemptAt:      now,
				CreatedAt:          now,
				UpdatedAt:          now,
			}
			if cerr := tx.Create(run).Error; cerr != nil {
				return cerr
			}
			created = run
			reason = "accepted"
			if minInterval > 0 {
				n := now.Add(minInterval)
				nextAt = &n
			}
			return nil
		})
	})
	if err != nil {
		return nil, nil, "", err
	}
	return created, nextAt, reason, nil
}

// ValidateReflectionFollowUp 追问硬门：事件归属/活跃窗口/重要度理由/未问过。
func (r *ProactiveRepo) ValidateReflectionFollowUp(ctx context.Context, userID string, now time.Time, check ReflectionFollowUpCheck, softDays, hardDays int) (bool, string, error) {
	now = now.UTC()
	var ev model.Event
	err := r.db.WithContext(ctx).Where("id = ? AND user_id = ?", check.EventID, userID).First(&ev).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, "event_not_found", nil
	}
	if err != nil {
		return false, "", err
	}
	if ev.IsDeleted {
		return false, "event_not_found", nil
	}
	lastActivity := ev.CreatedAt
	var mem model.UserMemory
	if err := r.db.WithContext(ctx).Where("user_id = ? AND event_id = ?", userID, ev.ID).
		Order("updated_at DESC, id DESC").Limit(1).Find(&mem).Error; err != nil {
		return false, "", err
	}
	if mem.ID != "" {
		lastActivity = mem.UpdatedAt
	} else if ev.LastMemoryAt != nil {
		lastActivity = *ev.LastMemoryAt
	} else if !ev.UpdatedAt.IsZero() {
		lastActivity = ev.UpdatedAt
	}
	age := now.Sub(lastActivity)
	if age < 0 {
		age = 0
	}
	soft := time.Duration(softDays) * 24 * time.Hour
	hard := time.Duration(hardDays) * 24 * time.Hour
	if age > hard {
		return false, "too_old", nil
	}
	if age > soft && check.Importance != "high" {
		return false, "too_old_need_high", nil
	}
	if check.Importance == "high" && strings.TrimSpace(check.Reason) == "" {
		return false, "missing_importance_reason", nil
	}
	refKey := FollowUpRefKey(check.EventID)
	var asked int64
	if err := r.db.WithContext(ctx).Model(&model.ProactiveDelivery{}).
		Where("user_id = ? AND ref_key = ?", userID, refKey).Count(&asked).Error; err != nil {
		return false, "", err
	}
	if asked > 0 {
		return false, "already_asked", nil
	}
	return true, "", nil
}

// ListDeliveriesForUser 本人投递历史分页查询（proactive_history / brief 共用；按 created_at DESC,id DESC）。
func (r *ProactiveRepo) ListDeliveriesForUser(ctx context.Context, userID string, filter DeliveryHistoryFilter, limit, offset int) ([]model.ProactiveDelivery, int64, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	q := r.db.WithContext(ctx).Model(&model.ProactiveDelivery{}).Where("user_id = ?", userID)
	if filter.From != nil {
		q = q.Where("created_at >= ?", filter.From.UTC())
	}
	if filter.To != nil {
		q = q.Where("created_at <= ?", filter.To.UTC())
	}
	if filter.State != "" {
		q = q.Where("state = ?", filter.State)
	}
	if kw := strings.TrimSpace(filter.Keyword); kw != "" {
		pattern := "%" + escapeLikeKeyword(kw) + "%"
		q = q.Where("(title LIKE ? ESCAPE '!' OR body LIKE ? ESCAPE '!')", pattern, pattern)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var rows []model.ProactiveDelivery
	if err := q.Order("created_at DESC, id DESC").Limit(limit).Offset(offset).Find(&rows).Error; err != nil {
		return nil, 0, err
	}
	return rows, total, nil
}

func escapeLikeKeyword(kw string) string {
	repl := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")
	return repl.Replace(kw)
}

// GetDeliveryForUser 按 id 查本人投递（他人/不存在统一 nil）。
func (r *ProactiveRepo) GetDeliveryForUser(ctx context.Context, userID, id string) (*model.ProactiveDelivery, error) {
	var d model.ProactiveDelivery
	err := r.db.WithContext(ctx).Where("id = ? AND user_id = ?", id, userID).First(&d).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

// countReflectionDeliveriesInRange 统计某时段内 reflection run 关联的投递数（FinalizeRun 日限门用）。
func countReflectionDeliveriesInRange(tx *gorm.DB, userID string, start, end time.Time) (int64, error) {
	var cnt int64
	err := tx.Model(&model.ProactiveDelivery{}).
		Joins("JOIN proactive_runs r ON r.id = proactive_deliveries.run_id").
		Where("proactive_deliveries.user_id = ? AND r.`trigger` = ? AND proactive_deliveries.created_at >= ? AND proactive_deliveries.created_at < ?",
			userID, model.ProactiveTriggerReflection, start.UTC(), end.UTC()).
		Count(&cnt).Error
	return cnt, err
}

// logReflectionDowngrade 记录门控降级原因（不记正文）。
func logReflectionDowngrade(run *model.ProactiveRun, reason string) {
	logging.L().Info("[proactive] reflection finalize downgraded to silent",
		zap.String("run_id", shortIDForLog(run.ID)),
		zap.String("reason", reason))
}
