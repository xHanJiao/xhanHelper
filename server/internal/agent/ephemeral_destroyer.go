package agent

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"go.uber.org/zap"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// TaskTypeEphemeralPurge — 无痕会话物理销毁延迟任务类型
const TaskTypeEphemeralPurge = "ephemeral_purge"

const (
	purgeBatchSize  = 300
	purgeBatchPause = 150 * time.Millisecond
)

// EphemeralDestroyer — 无痕会话销毁器（两段式）。
//
// Stage A（BeginDestroy，同步毫秒级）：软删隐藏会话/消息 + 清内存向量 + 副表清理 + 入队 Stage B。
// Stage B（RunPurge，后台分批节流）：物理删除消息/向量，最后删会话行，可幂等续跑。
type EphemeralDestroyer struct {
	convRepo        *service.ConversationRepo
	memRepo         *service.UserMemoryRepo
	personFacts     *service.PersonFactRepo
	summaryRecalc   PersonSummaryRecomputer
	purger          *service.EntityPurger
	vectorStore     *VectorStore
	delayedTaskRepo *service.DelayedTaskRepo
}

// purgeSummaryTimeout — 隐私清理摘要重算显式超时（best-effort，不重试）。
const purgeSummaryTimeout = 30 * time.Second

// NewEphemeralDestroyer 创建销毁器。依赖为 nil 时 panic（接线 bug 炸在明处）。
func NewEphemeralDestroyer(convRepo *service.ConversationRepo, memRepo *service.UserMemoryRepo,
	personFacts *service.PersonFactRepo, summaryRecalc PersonSummaryRecomputer,
	purger *service.EntityPurger, vs *VectorStore, delayedTaskRepo *service.DelayedTaskRepo) *EphemeralDestroyer {
	if convRepo == nil || memRepo == nil || personFacts == nil || summaryRecalc == nil || purger == nil || vs == nil || delayedTaskRepo == nil {
		panic("ephemeral_destroyer: nil dependency (wiring bug)")
	}
	return &EphemeralDestroyer{convRepo: convRepo, memRepo: memRepo, personFacts: personFacts,
		summaryRecalc: summaryRecalc, purger: purger, vectorStore: vs, delayedTaskRepo: delayedTaskRepo}
}

// IsEphemeral 判断会话是否为无痕会话。
func (d *EphemeralDestroyer) IsEphemeral(ctx context.Context, convID string) (bool, error) {
	return d.convRepo.IsEphemeral(ctx, convID)
}

// BeginDestroy 执行 Stage A：隐藏会话与消息、清内存向量、入队物理销毁任务。
// 幂等：会话不存在则 no-op；同 conv 已有 pending 销毁任务则不重复入队。
func (d *EphemeralDestroyer) BeginDestroy(ctx context.Context, convID, userID string) error {
	scope, found, err := d.convRepo.BeginPurge(ctx, convID)
	if err != nil {
		return fmt.Errorf("begin purge: %w", err)
	}
	if !found {
		return nil
	}
	for _, id := range scope {
		d.vectorStore.DeleteByMetadata("conv_id", id)
	}
	// 这些会话写下的记忆也一并销毁：无痕的承诺是「不留下痕迹」，而记忆行没有 conv 关联时
	// 会永留并继续注入（会话从普通切无痕的 case 靠 source_conv_id 才能回溯，见
	// docs/design/ephemeral-conversation.md）。这里失败不阻断销毁——Stage B（RunPurge）
	// 会在删会话行之前重试一次，那时出处键还在；两次都失败才会永久残留（有日志）。
	if err := d.purgeMemories(ctx, scope); err != nil {
		logging.L().Warn(fmt.Sprintf("[ephemeral] purge memories failed (scope=%v, Stage B 会重试)", scope), zap.Error(err))
	}
	// 普通转无痕销毁：按 source_conv_id 硬删本会话产生的人物事实（失败 Warn，Stage B 重试）。
	purgedPeople, personErr := d.purgePersonFacts(ctx, userID, scope)
	if personErr != nil {
		logging.L().Warn(fmt.Sprintf("[ephemeral] purge person facts failed (scope=%v, Stage B 会重试)", scope), zap.Error(personErr))
	}
	// 先入队 Stage B 兜底，再做摘要 best-effort 重算（硬删失败未完成前不触发）。
	schedErr := d.SchedulePurge(ctx, userID, convID)
	if personErr == nil && len(purgedPeople) > 0 {
		d.recomputeSummariesBestEffort(ctx, userID, purgedPeople)
	}
	return schedErr
}

// purgePersonFacts 按 scope 硬删 source_conv_id 命中的 person_facts（不标 removed；无痕承诺物理销毁），
// 返回受影响 distinct person_id。失败返回错误由调用方告警/Stage B 重试。必需依赖缺失属接线 bug。
func (d *EphemeralDestroyer) purgePersonFacts(ctx context.Context, userID string, scope []string) ([]string, error) {
	if len(scope) == 0 {
		return nil, nil
	}
	if d.personFacts == nil || d.convRepo == nil {
		return nil, fmt.Errorf("person fact purge: nil repo (wiring bug)")
	}
	// 锁内重读/删除，避免与在线写入竞争；GET_LOCK 超时返回错误（Stage B 重试）。
	var ids []string
	var deleted int64
	var err error
	if userID == "" {
		// 历史异常行（空 user_id）：没有持锁写入口，直接按 scope 硬删，不能静默跳过。
		logging.L().Warn("[ephemeral] purge person facts with empty user_id (scope data anomaly)")
		ids, deleted, err = d.personFacts.DeleteBySourceConvs(ctx, "", scope)
	} else {
		err = service.WithPersonUserLock(ctx, d.convRepo.DB(), userID, func() error {
			var e error
			ids, deleted, e = d.personFacts.DeleteBySourceConvs(ctx, userID, scope)
			return e
		})
	}
	if err != nil {
		return nil, err
	}
	if deleted > 0 {
		logging.S().Infof("[ephemeral] purged %d person facts across %d cards (scope=%v)", deleted, len(ids), scope)
	}
	return ids, nil
}

func (d *EphemeralDestroyer) recomputeSummariesBestEffort(ctx context.Context, userID string, personIDs []string) {
	if d.summaryRecalc == nil || len(personIDs) == 0 {
		return
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), purgeSummaryTimeout)
	defer cancel()
	d.summaryRecalc.RecomputeAfterPurge(rctx, userID, personIDs)
}

// purgeUserIDForScope 阶段 B 只有 convID：从会话引用行取 user_id（含已软删/隐藏行）。
func (d *EphemeralDestroyer) purgeUserIDForScope(ctx context.Context, scope []string) (string, error) {
	refs, err := d.convRepo.ListRefsByIDs(ctx, scope)
	if err != nil {
		return "", err
	}
	for _, r := range refs {
		if r.UserID != "" {
			return r.UserID, nil
		}
	}
	return "", nil
}

// purgeUserIDsForScope 合并「会话引用行」与「person_facts 自身」里的 user_id，
// 会话行先被清理/缺失时仍能按 scope 定位并硬删事实；空 user_id 也保留以便按 scope 删除。
func (d *EphemeralDestroyer) purgeUserIDsForScope(ctx context.Context, scope []string) ([]string, error) {
	if len(scope) == 0 {
		return nil, nil
	}
	refs, err := d.convRepo.ListRefsByIDs(ctx, scope)
	if err != nil {
		return nil, err
	}
	factUsers, err := d.personFacts.ListUserIDsBySourceConvs(ctx, scope)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	var out []string
	for _, r := range refs {
		if !seen[r.UserID] {
			seen[r.UserID] = true
			out = append(out, r.UserID)
		}
	}
	for _, u := range factUsers {
		if !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	return out, nil
}

// SchedulePurge 入队一条 ephemeral_purge 延迟任务（同 user+conv 已有 pending 则去重）。
// 导出供 cron 在 conversation_idle 重试耗尽且会话仍无痕时转投 Stage B 兜底销毁。
func (d *EphemeralDestroyer) SchedulePurge(ctx context.Context, userID, convID string) error {
	return d.enqueuePurge(ctx, userID, convID)
}

// purgeMemories 删掉 scope 内会话写下的记忆并清派生数据（向量行/chunk/内存向量/版本快照）。
// 顺序是「先清派生、再删行」：派生清理失败时记忆行还在，重跑还能按同一出处找到它；
// 反过来会留下再也定位不到的 chunk 原文与向量行。幂等。
func (d *EphemeralDestroyer) purgeMemories(ctx context.Context, scope []string) error {
	ids, err := d.memRepo.ListIDsBySourceConvs(ctx, scope)
	if err != nil {
		return fmt.Errorf("list memories: %w", err)
	}
	if len(ids) == 0 {
		return nil
	}
	if err := d.purger.PurgeMany(ctx, model.EntityTypeMemory, ids); err != nil {
		return fmt.Errorf("purge memory derivations: %w", err)
	}
	if _, err := d.memRepo.DeleteIDs(ctx, ids); err != nil {
		return fmt.Errorf("delete memories: %w", err)
	}
	logging.S().Infof("[ephemeral] purged %d memories (scope=%v)", len(ids), scope)
	return nil
}

// enqueuePurge 入队一条 ephemeral_purge 延迟任务（去重：同 conv 已有 pending 则跳过）。
func (d *EphemeralDestroyer) enqueuePurge(ctx context.Context, userID, convID string) error {
	pending, err := d.delayedTaskRepo.FindPendingByUserAndType(ctx, userID, TaskTypeEphemeralPurge)
	if err != nil {
		// 查重是优化——出错时不 return，直接走 insert 分支。
		logging.L().Warn("[ephemeral] FindPendingByUserAndType , fallback to insert", zap.Error(err))
	} else {
		for _, t := range pending {
			if m, e := t.ParseMeta(); e == nil && m.ConvID == convID {
				return nil
			}
		}
	}
	job := &model.DelayedTask{
		ID:        uuid.New().String(),
		UserID:    userID,
		TaskType:  TaskTypeEphemeralPurge,
		Status:    "pending",
		ProcessAt: time.Now(),
	}
	if err := job.SetMeta(model.DelayedTaskMeta{ConvID: convID}); err != nil {
		return err
	}
	if err := d.delayedTaskRepo.Create(ctx, job); err != nil {
		return err
	}
	logging.S().Infof("[ephemeral] purge scheduled: conv=%s task=%s", shortID(convID), shortID(job.ID))
	return nil
}

// RunPurge 执行 Stage B：分批节流物理删除消息/向量，最后删会话行。幂等可续跑。
func (d *EphemeralDestroyer) RunPurge(ctx context.Context, convID string) error {
	scope, err := d.convRepo.ListScopeIDs(ctx, convID)
	if err != nil {
		return fmt.Errorf("list scope: %w", err)
	}
	// 幂等清内存向量：兜住 Stage A 未清（重启前）或重试耗尽转投 Stage B 的残留。
	for _, id := range scope {
		d.vectorStore.DeleteByMetadata("conv_id", id)
	}
	total := 0
	for {
		n, err := d.convRepo.PurgeMessageBatch(ctx, scope, purgeBatchSize)
		if err != nil {
			return fmt.Errorf("purge batch: %w", err)
		}
		total += n
		if n < purgeBatchSize {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(purgeBatchPause):
		}
	}
	// 删会话行是不可逆的一步：记忆清理在 Stage A 失败过就在这里再试一次，
	// 否则 FinishPurge 抹掉会话行后 source_conv_id 失去回溯目标，失败即永久残留。
	if err := d.purgeMemories(ctx, scope); err != nil {
		return fmt.Errorf("purge memories: %w", err)
	}
	// 人物事实硬删在 Stage B 重试一次（Stage A 失败过）；失败返回错误让 cron 重试。
	// 归属用户同时从会话行与 person_facts 自身解析，避免会话行已缺失时静默跳过残留事实。
	userIDs, err := d.purgeUserIDsForScope(ctx, scope)
	if err != nil {
		return fmt.Errorf("purge person facts: resolve user: %w", err)
	}
	for _, userID := range userIDs {
		purgedPeople, perr := d.purgePersonFacts(ctx, userID, scope)
		if perr != nil {
			return fmt.Errorf("purge person facts: %w", perr)
		}
		if len(purgedPeople) > 0 && userID != "" {
			d.recomputeSummariesBestEffort(ctx, userID, purgedPeople)
		}
	}
	if err := d.convRepo.FinishPurge(ctx, scope); err != nil {
		return fmt.Errorf("finish purge: %w", err)
	}
	logging.S().Infof("[ephemeral] purged conv=%s scope=%d msgs=%d", shortID(convID), len(scope), total)
	return nil
}
