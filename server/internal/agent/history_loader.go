package agent

import (
	"context"
	"fmt"
	"time"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
)

// HistoryLoadInput — 共享历史 loader 输入（主循环 controller 与 worker 续跑共用）。
// 历史边界只认 compaction 检查点：有合法 checkpoint → checkpoint + through 之后全部正常消息；
// 否则 → 全部正常可渲染消息。
type HistoryLoadInput struct {
	ConvID string
}

// HistoryLoadResult — loader 输出。
type HistoryLoadResult struct {
	Messages   []llm.Message                 // 可直接作为 LLM 历史（第一条可能是 checkpoint user 消息）
	Compaction *model.ConversationCompaction // 非 nil = 本次使用了该 compaction 边界
}

// LoadHistory 共享历史加载：
//   - 最新 5 条 compaction 中 through 行物理存在视为合法（软删仍有效），取最新合法行：
//     checkpoint user 消息（summary + resource_extra + keep_from..through 尾段）+ through 之后全部 status=1 可渲染消息；
//   - 无合法 compaction → 该会话全部 status=1 可渲染消息（按 (created_at, id) 全序）。
func (o *Orchestrator) LoadHistory(ctx context.Context, in HistoryLoadInput) (HistoryLoadResult, error) {
	if o.compRepo != nil && o.subMsgRepo != nil {
		if res, ok, err := o.tryLoadCompactionHistory(ctx, in); err != nil {
			return HistoryLoadResult{}, err
		} else if ok {
			return res, nil
		}
	}
	if o.subMsgRepo == nil {
		return HistoryLoadResult{}, nil
	}
	rows, err := o.subMsgRepo.ListRenderableMessages(ctx, in.ConvID)
	if err != nil {
		return HistoryLoadResult{}, fmt.Errorf("list renderable messages: %w", err)
	}
	return HistoryLoadResult{Messages: BuildMessagesForFlash(filterRenderableMessages(rows), true)}, nil
}

func (o *Orchestrator) tryLoadCompactionHistory(ctx context.Context, in HistoryLoadInput) (HistoryLoadResult, bool, error) {
	comp, throughRow, err := o.compRepo.LatestValid(ctx, in.ConvID, o.subMsgRepo)
	if err != nil {
		return HistoryLoadResult{}, false, fmt.Errorf("load valid compaction: %w", err)
	}
	if comp == nil || throughRow == nil {
		return HistoryLoadResult{}, false, nil
	}
	tail, err := o.loadCompactionTail(ctx, comp, throughRow)
	if err != nil {
		return HistoryLoadResult{}, false, err
	}
	checkpoint := buildCheckpointMessage(comp, tail)
	after, err := o.subMsgRepo.ListRenderableMessagesAfterCoord(ctx, in.ConvID, throughRow.CreatedAt, throughRow.ID)
	if err != nil {
		return HistoryLoadResult{}, false, fmt.Errorf("load messages after compaction boundary: %w", err)
	}
	replayed := BuildMessagesForFlash(filterRenderableMessages(after), true)
	msgs := make([]llm.Message, 0, 1+len(replayed))
	msgs = append(msgs, checkpoint)
	msgs = append(msgs, replayed...)
	return HistoryLoadResult{Messages: msgs, Compaction: comp}, true, nil
}

// loadCompactionTail 按 keep_from..through 范围重建尾段原始消息（status=1、全序）。
// keep_from NULL → 空；keep_from 行物理不存在 → 空（只留 summary）；软删（status=2 行仍在）→ 顺延到之后第一条。
func (o *Orchestrator) loadCompactionTail(ctx context.Context, comp *model.ConversationCompaction, throughRow *model.Message) ([]model.Message, error) {
	if comp.KeepFromMsgID == nil || *comp.KeepFromMsgID == "" {
		return nil, nil
	}
	keepRow, err := o.subMsgRepo.GetByIDAnyStatus(ctx, *comp.KeepFromMsgID)
	if err != nil {
		return nil, fmt.Errorf("load compaction keep_from message: %w", err)
	}
	if keepRow == nil {
		logging.S().Warnf("[compaction] loader: keep_from message %s missing, tail empty (compaction=%s)", *comp.KeepFromMsgID, comp.ID)
		return nil, nil
	}
	if msgCoordAfter(keepRow.CreatedAt, keepRow.ID, throughRow.CreatedAt, throughRow.ID) {
		logging.S().Warnf("[compaction] loader: keep_from after through, tail empty (compaction=%s)", comp.ID)
		return nil, nil
	}
	rows, err := o.subMsgRepo.ListRenderableMessagesBetweenCoords(ctx, comp.ConversationID, keepRow.CreatedAt, keepRow.ID, throughRow.CreatedAt, throughRow.ID)
	if err != nil {
		return nil, fmt.Errorf("load compaction tail: %w", err)
	}
	return filterRenderableMessages(rows), nil
}

// msgCoordAfter 判断 (t1,id1) 是否严格晚于 (t2,id2)（统一全序 created_at ASC, id ASC）。
func msgCoordAfter(t1 time.Time, id1 string, t2 time.Time, id2 string) bool {
	if !t1.Equal(t2) {
		return t1.After(t2)
	}
	return id1 > id2
}
