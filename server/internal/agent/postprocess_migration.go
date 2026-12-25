package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"gorm.io/gorm"

	"go.uber.org/zap"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

const (
	postProcessMigrationConsumer  = "_migration"
	postProcessMigrationScopeType = "global"
	postProcessMigrationScopeID   = "postprocess_v1"
	postProcessMigrationPageSize  = 100

	scopeTypeConversation = string(ScopeConversation)
	scopeTypeUser         = string(ScopeUser)
)

// PostProcessMigrationConfig — 启动迁移 MigratePostProcessingV1 依赖（必需依赖为 nil 时 panic）。
type PostProcessMigrationConfig struct {
	ConvRepo        *service.ConversationRepo
	UserRepo        *service.UserRepo
	MsgRepo         *service.MessageRepo
	MemRepo         *service.UserMemoryRepo
	DelayedTaskRepo *service.DelayedTaskRepo
	StateRepo       *service.PostProcessStateRepo
	Registry        *PostProcessRegistry
}

func (c *PostProcessMigrationConfig) validate() {
	if c == nil || c.ConvRepo == nil || c.UserRepo == nil || c.MsgRepo == nil ||
		c.MemRepo == nil || c.DelayedTaskRepo == nil || c.StateRepo == nil || c.Registry == nil {
		panic("postprocess migration: nil dependency (wiring bug)")
	}
}

// MigratePostProcessingV1 启动迁移（幂等）：
//   - Phase A（单事务）：转换旧 pending session_end（普通/无痕）及 failed 无痕任务为 conversation_idle，
//     回写旧 session 对应的 profile/event 补跑 cursor；
//   - Phase B（分批、每批独立事务、幂等）：为已有作用域初始化默认水位（跳过已存在行，不覆盖 Phase A 特殊 cursor）；
//   - Phase C：写入 migration marker 行（consumer=_migration, scope_type=global, scope_id=postprocess_v1）。
//
// 调用位置：appinit.InitAgents 中 go cronRunner.Start 之前同步执行；失败拒绝启动。
func MigratePostProcessingV1(ctx context.Context, cfg *PostProcessMigrationConfig) error {
	cfg.validate()
	marker, err := cfg.StateRepo.Get(ctx, postProcessMigrationConsumer, postProcessMigrationScopeType, postProcessMigrationScopeID)
	if err != nil {
		return fmt.Errorf("postprocess migration: check marker: %w", err)
	}
	if marker != nil {
		return nil
	}
	if err := migratePostProcessPhaseA(ctx, cfg); err != nil {
		return err
	}
	if err := migratePostProcessPhaseB(ctx, cfg); err != nil {
		return err
	}
	if err := cfg.StateRepo.SaveSuccess(ctx, postProcessMigrationConsumer, postProcessMigrationScopeType, postProcessMigrationScopeID, "", time.Now()); err != nil {
		return fmt.Errorf("postprocess migration: write marker: %w", err)
	}
	logging.S().Infof("[postprocess] migration v1 done (phase A/B/C)")
	return nil
}

// phaseAAccumulator 跨分页累积 Phase A 补跑起点：同一会话/用户可能有多条旧任务跨页，
// 必须汇总全部页后取最旧起点，避免后一页较新起点覆盖前一页更旧的 cursor。
type phaseAAccumulator struct {
	convStarts map[string]service.MessageCoord
	userStarts map[string]time.Time
}

// migratePostProcessPhaseA 单事务转换旧任务并回写补跑 cursor。崩溃整体回滚；重跑仍能匹配原 session_end 任务。
func migratePostProcessPhaseA(ctx context.Context, cfg *PostProcessMigrationConfig) error {
	return cfg.ConvRepo.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		afterID := ""
		now := time.Now()
		acc := phaseAAccumulator{
			convStarts: map[string]service.MessageCoord{},
			userStarts: map[string]time.Time{},
		}
		for {
			tasks, err := cfg.DelayedTaskRepo.ListByTypeAfterTx(tx, model.DelayedTaskTypeSessionEndLegacy,
				[]string{"pending", "failed"}, afterID, postProcessMigrationPageSize)
			if err != nil {
				return fmt.Errorf("postprocess migration phase A list tasks: %w", err)
			}
			if len(tasks) == 0 {
				break
			}
			afterID = tasks[len(tasks)-1].ID
			if err := migratePostProcessPhaseABatch(ctx, cfg, tx, tasks, now, &acc); err != nil {
				return err
			}
		}
		return savePhaseACursorsTx(cfg, tx, &acc, now)
	})
}

func migratePostProcessPhaseABatch(ctx context.Context, cfg *PostProcessMigrationConfig, tx *gorm.DB, tasks []model.DelayedTask, now time.Time, acc *phaseAAccumulator) error {
	type parsedTask struct {
		task  model.DelayedTask
		meta  model.DelayedTaskMeta
		conv  service.ConversationRef
		scope bool
	}
	var parsed []parsedTask
	convIDSet := map[string]bool{}
	var convIDs []string
	for _, task := range tasks {
		meta, err := task.ParseMeta()
		if err != nil || meta.ConvID == "" {
			logging.S().Warnf("[postprocess] migration phase A: bad session_end meta task=%s, skip", task.ID)
			continue
		}
		if !convIDSet[meta.ConvID] {
			convIDSet[meta.ConvID] = true
			convIDs = append(convIDs, meta.ConvID)
		}
		parsed = append(parsed, parsedTask{task: task, meta: meta})
	}
	if len(parsed) == 0 {
		return nil
	}
	refs, err := cfg.ConvRepo.ListRefsByIDsTx(tx, convIDs)
	if err != nil {
		return fmt.Errorf("postprocess migration phase A load conversations: %w", err)
	}
	convMap := make(map[string]service.ConversationRef, len(refs))
	for _, ref := range refs {
		convMap[ref.ID] = ref
	}

	type backfillItem struct {
		convID    string
		userID    string
		lastMsgID string
	}
	var backfill []backfillItem
	for i := range parsed {
		pt := &parsed[i]
		conv, ok := convMap[pt.meta.ConvID]
		if !ok {
			logging.S().Infof("[postprocess] migration phase A: task %s conv %s missing, keep unchecked", pt.task.ID, pt.meta.ConvID)
			continue
		}
		if conv.UserID != pt.task.UserID {
			logging.S().Infof("[postprocess] migration phase A: task %s conv %s user mismatch (task=%s conv=%s), keep unchecked", pt.task.ID, pt.meta.ConvID, pt.task.UserID, conv.UserID)
			continue
		}
		ephemeral := extraIsEphemeralForMigration(conv.Extra, pt.meta.ConvID)
		if pt.task.Status == "failed" && !ephemeral {
			logging.S().Errorf("[postprocess] migration phase A: failed non-ephemeral session_end task=%s left as-is", pt.task.ID)
			continue
		}
		metaJSON, err := json.Marshal(model.DelayedTaskMeta{ConvID: pt.meta.ConvID})
		if err != nil {
			return fmt.Errorf("postprocess migration phase A marshal meta: %w", err)
		}
		updates := map[string]any{
			"task_type": model.DelayedTaskTypeConversationIdle,
			"task_meta": string(metaJSON),
		}
		if pt.task.Status == "failed" {
			// failed 且无痕：重新入队销毁
			updates["status"] = "pending"
			updates["retry_count"] = 0
			updates["process_at"] = now
		}
		if err := cfg.DelayedTaskRepo.UpdateFieldsTx(tx, pt.task.ID, updates); err != nil {
			return fmt.Errorf("postprocess migration phase A update task %s: %w", pt.task.ID, err)
		}
		if ephemeral {
			continue
		}
		if pt.meta.LastMsgID != "" {
			backfill = append(backfill, backfillItem{convID: pt.meta.ConvID, userID: pt.task.UserID, lastMsgID: pt.meta.LastMsgID})
		} else {
			logging.S().Warnf("[postprocess] migration phase A: task %s missing last_msg_id, skip cursor backfill", pt.task.ID)
		}
	}

	if len(backfill) == 0 {
		return nil
	}
	lastIDs := make([]string, 0, len(backfill))
	lastSeen := map[string]bool{}
	for _, b := range backfill {
		if !lastSeen[b.lastMsgID] {
			lastSeen[b.lastMsgID] = true
			lastIDs = append(lastIDs, b.lastMsgID)
		}
	}
	lastMsgs, err := cfg.MsgRepo.GetByIDsAnyStatusTx(tx, lastIDs)
	if err != nil {
		return fmt.Errorf("postprocess migration phase A load last messages: %w", err)
	}
	type startCandidate struct {
		convID  string
		userID  string
		startID string
	}
	var starts []startCandidate
	startIDs := make([]string, 0)
	startSeen := map[string]bool{}
	for _, b := range backfill {
		lastMsg := lastMsgs[b.lastMsgID]
		if lastMsg == nil {
			logging.S().Warnf("[postprocess] migration phase A: conv %s last_msg %s missing, skip cursor backfill", b.convID, b.lastMsgID)
			continue
		}
		extra, err := ReadMsgExtra(lastMsg)
		if err != nil {
			logging.L().Warn(fmt.Sprintf("[postprocess] migration phase A: conv %s last_msg %s extra corrupt, skip backfill", b.convID, b.lastMsgID), zap.Error(err))
			continue
		}
		if extra.SessionStartMsgID == "" {
			logging.S().Warnf("[postprocess] migration phase A: conv %s last_msg %s missing session_start_msg_id, skip backfill", b.convID, b.lastMsgID)
			continue
		}
		starts = append(starts, startCandidate{convID: b.convID, userID: b.userID, startID: extra.SessionStartMsgID})
		if !startSeen[extra.SessionStartMsgID] {
			startSeen[extra.SessionStartMsgID] = true
			startIDs = append(startIDs, extra.SessionStartMsgID)
		}
	}
	if len(starts) == 0 {
		return nil
	}
	startMsgs, err := cfg.MsgRepo.GetByIDsAnyStatusTx(tx, startIDs)
	if err != nil {
		return fmt.Errorf("postprocess migration phase A load start messages: %w", err)
	}
	// 多个普通任务同一会话/用户时取最旧起点（跨页累积到 acc）
	for _, sc := range starts {
		startMsg := startMsgs[sc.startID]
		if startMsg == nil {
			logging.S().Warnf("[postprocess] migration phase A: conv %s session_start %s missing, skip cursor backfill", sc.convID, sc.startID)
			continue
		}
		coord := service.MessageCoord{Time: startMsg.CreatedAt, ID: startMsg.ID}
		if old, ok := acc.convStarts[sc.convID]; !ok || coordOlder(coord, old) {
			acc.convStarts[sc.convID] = coord
		}
		if old, ok := acc.userStarts[sc.userID]; !ok || coord.Time.Before(old) {
			acc.userStarts[sc.userID] = coord.Time
		}
	}
	return nil
}

// savePhaseACursorsTx 在 Phase A 同一事务内，为所有页累积出的最旧起点批量计算并写入补跑 cursor。
func savePhaseACursorsTx(cfg *PostProcessMigrationConfig, tx *gorm.DB, acc *phaseAAccumulator, now time.Time) error {
	if len(acc.convStarts) > 0 {
		prev, err := cfg.MsgRepo.PreviousUserMessageCoordsBeforeTx(tx, acc.convStarts)
		if err != nil {
			return fmt.Errorf("postprocess migration phase A previous user coords: %w", err)
		}
		convIDs := make([]string, 0, len(acc.convStarts))
		for convID := range acc.convStarts {
			convIDs = append(convIDs, convID)
		}
		sort.Strings(convIDs)
		for _, convID := range convIDs {
			if err := cfg.StateRepo.SaveSuccessTx(tx, profileConsumerName, scopeTypeConversation, convID, prev[convID], now); err != nil {
				return fmt.Errorf("postprocess migration phase A save profile cursor conv %s: %w", convID, err)
			}
		}
	}
	if len(acc.userStarts) > 0 {
		userIDs := make([]string, 0, len(acc.userStarts))
		for userID := range acc.userStarts {
			userIDs = append(userIDs, userID)
		}
		sort.Strings(userIDs)
		latest, err := cfg.MemRepo.LatestMemoryUpdatesByUsersTx(tx, userIDs)
		if err != nil {
			return fmt.Errorf("postprocess migration phase A load memory watermarks: %w", err)
		}
		for _, userID := range userIDs {
			oldStart := acc.userStarts[userID]
			var cursor string
			if u, ok := latest[userID]; !ok {
				cursor = encodeEventCursor(oldStart, nil)
			} else if u.UpdatedAt.Before(oldStart) {
				cursor = encodeEventCursor(u.UpdatedAt, u.IDs)
			} else {
				cursor = encodeEventCursor(oldStart, nil)
			}
			if err := cfg.StateRepo.SaveSuccessTx(tx, eventConsumerName, scopeTypeUser, userID, cursor, now); err != nil {
				return fmt.Errorf("postprocess migration phase A save event cursor user %s: %w", userID, err)
			}
		}
	}
	return nil
}

func coordOlder(a, b service.MessageCoord) bool {
	if !a.Time.Equal(b.Time) {
		return a.Time.Before(b.Time)
	}
	return a.ID < b.ID
}

func extraIsEphemeralForMigration(extraJSON, convID string) bool {
	if extraJSON == "" || extraJSON == "{}" {
		return false
	}
	var extra model.ConversationExtra
	if err := json.Unmarshal([]byte(extraJSON), &extra); err != nil {
		logging.L().Error(fmt.Sprintf("[postprocess] migration: conv %s extra parse error, treat as non-ephemeral", convID), zap.Error(err))
		return false
	}
	return extra.Ephemeral
}

// migratePostProcessPhaseB 分批幂等初始化已有作用域的默认水位（跳过已存在行）。
func migratePostProcessPhaseB(ctx context.Context, cfg *PostProcessMigrationConfig) error {
	for _, consumer := range cfg.Registry.Consumers() {
		switch consumer.Scope() {
		case ScopeConversation:
			if err := initConversationScopesForConsumer(ctx, cfg, consumer); err != nil {
				return err
			}
		case ScopeUser:
			if err := initUserScopesForConsumer(ctx, cfg, consumer); err != nil {
				return err
			}
		}
	}
	return nil
}

func initConversationScopesForConsumer(ctx context.Context, cfg *PostProcessMigrationConfig, consumer PostProcessConsumer) error {
	afterID := ""
	for {
		refs, err := cfg.ConvRepo.ListScopeRefsAfter(ctx, afterID, postProcessMigrationPageSize)
		if err != nil {
			return fmt.Errorf("postprocess migration phase B list conversations: %w", err)
		}
		if len(refs) == 0 {
			return nil
		}
		afterID = refs[len(refs)-1].ID
		ids := make([]string, 0, len(refs))
		for _, ref := range refs {
			ids = append(ids, ref.ID)
		}
		if err := initMissingScopes(ctx, cfg, consumer, ScopeConversation, ids); err != nil {
			return err
		}
		if len(refs) < postProcessMigrationPageSize {
			return nil
		}
	}
}

func initUserScopesForConsumer(ctx context.Context, cfg *PostProcessMigrationConfig, consumer PostProcessConsumer) error {
	afterID := ""
	for {
		ids, err := cfg.UserRepo.ListIDsAfter(ctx, afterID, postProcessMigrationPageSize)
		if err != nil {
			return fmt.Errorf("postprocess migration phase B list users: %w", err)
		}
		if len(ids) == 0 {
			return nil
		}
		afterID = ids[len(ids)-1]
		if err := initMissingScopes(ctx, cfg, consumer, ScopeUser, ids); err != nil {
			return err
		}
		if len(ids) < postProcessMigrationPageSize {
			return nil
		}
	}
}

func initMissingScopes(ctx context.Context, cfg *PostProcessMigrationConfig, consumer PostProcessConsumer, scopeType PostProcessScopeType, ids []string) error {
	existing, err := cfg.StateRepo.ExistingScopeIDs(ctx, consumer.Name(), string(scopeType), ids)
	if err != nil {
		return fmt.Errorf("postprocess migration phase B existing scopes: %w", err)
	}
	var missing []PostProcessScope
	for _, id := range ids {
		if !existing[id] {
			missing = append(missing, PostProcessScope{Type: scopeType, ID: id})
		}
	}
	if len(missing) == 0 {
		return nil
	}
	cursors, err := initCursorsForScopes(ctx, consumer, missing)
	if err != nil {
		return err
	}
	writes := make([]service.PostProcessSuccessWrite, 0, len(missing))
	for _, sc := range missing {
		writes = append(writes, service.PostProcessSuccessWrite{
			Consumer:  consumer.Name(),
			ScopeType: string(sc.Type),
			ScopeID:   sc.ID,
			Cursor:    cursors[sc.ID],
		})
	}
	if err := cfg.StateRepo.SaveSuccessBatch(ctx, writes, time.Now()); err != nil {
		return fmt.Errorf("postprocess migration phase B save cursors: %w", err)
	}
	return nil
}

func initCursorsForScopes(ctx context.Context, consumer PostProcessConsumer, scopes []PostProcessScope) (map[string]string, error) {
	out := make(map[string]string, len(scopes))
	if bc, ok := consumer.(PostProcessBatchInitConsumer); ok {
		res, err := bc.InitCursors(ctx, scopes)
		if err != nil {
			return nil, fmt.Errorf("postprocess migration init cursors %s: %w", consumer.Name(), err)
		}
		for _, sc := range scopes {
			out[sc.ID] = res[sc.ID]
		}
		return out, nil
	}
	for _, sc := range scopes {
		cur, err := consumer.InitCursor(ctx, sc)
		if err != nil {
			return nil, fmt.Errorf("postprocess migration init cursor %s/%s: %w", consumer.Name(), sc.ID, err)
		}
		out[sc.ID] = cur
	}
	return out, nil
}
