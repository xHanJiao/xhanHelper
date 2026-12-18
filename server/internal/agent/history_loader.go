package agent

import (
	"context"
	"fmt"
	"log"
	"time"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
)

// HistoryLoadInput — 共享历史 loader 输入（主循环 controller 与 worker 续跑共用）。
type HistoryLoadInput struct {
	ConvID string
	// SkipHistory — 新 session 首条：不加载任何历史/旧 checkpoint（只返回空）。
	SkipHistory bool
	// WindowRounds — 主循环无 compaction 时的原窗口轮数（沿用 ListRecentRounds）。
	WindowRounds int
	// SessionStartMsgID — 当前 session 起始 user 消息 id（主循环传入；空 = 缺省/worker，保守按同会话）。
	SessionStartMsgID string
	// AllNormal — worker 无 compaction 时的回退：全部正常可渲染消息（不受窗口/旧 100 条/40k 截断）。
	AllNormal bool
}

// HistoryLoadResult — loader 输出。
type HistoryLoadResult struct {
	Messages   []llm.Message                 // 可直接作为 LLM 历史（第一条可能是 checkpoint user 消息）
	Compaction *model.ConversationCompaction // 非 nil = 本次使用了该 compaction 边界
}

// LoadHistory 共享历史加载：
//   - SkipHistory 直接跳过（不查 compaction、不注入旧 checkpoint）；
//   - 同 session 有合法 compaction → checkpoint user 消息 + through 之后全部正常消息；
//   - 最新 5 条 compaction 中 through 行物理不存在视为损坏，往前找同 session 的合法行；
//   - 否则回退原窗口 loader（主循环 ListRecentRounds / worker 全部正常消息）。
func (o *Orchestrator) LoadHistory(ctx context.Context, in HistoryLoadInput) (HistoryLoadResult, error) {
	if in.SkipHistory {
		return HistoryLoadResult{}, nil
	}
	if o.compRepo != nil && o.subMsgRepo != nil {
		if res, ok, err := o.tryLoadCompactionHistory(ctx, in); err != nil {
			return HistoryLoadResult{}, err
		} else if ok {
			return res, nil
		}
	}
	msgs, err := o.loadFallbackHistory(ctx, in)
	if err != nil {
		return HistoryLoadResult{}, err
	}
	return HistoryLoadResult{Messages: msgs}, nil
}

func (o *Orchestrator) tryLoadCompactionHistory(ctx context.Context, in HistoryLoadInput) (HistoryLoadResult, bool, error) {
	comps, err := o.compRepo.ListRecentByConversation(ctx, in.ConvID, 5)
	if err != nil {
		return HistoryLoadResult{}, false, fmt.Errorf("load recent compactions: %w", err)
	}
	if len(comps) == 0 {
		return HistoryLoadResult{}, false, nil
	}
	var sessionStart *model.Message
	if in.SessionStartMsgID != "" {
		row, err := o.subMsgRepo.GetByIDAnyStatus(ctx, in.SessionStartMsgID)
		if err != nil {
			return HistoryLoadResult{}, false, fmt.Errorf("load session start message: %w", err)
		}
		sessionStart = row // nil（物理找不到）→ 保守按同会话
	}
	// 一次批量取最多 5 条 compaction 的 through 行（不带 status，软删仍有效；不逐条 N+1）
	throughIDs := make([]string, 0, len(comps))
	for i := range comps {
		throughIDs = append(throughIDs, comps[i].ThroughMsgID)
	}
	throughByID, err := o.subMsgRepo.GetByIDsAnyStatus(ctx, throughIDs)
	if err != nil {
		return HistoryLoadResult{}, false, fmt.Errorf("load compaction through messages: %w", err)
	}
	for i := range comps {
		comp := &comps[i]
		throughRow := throughByID[comp.ThroughMsgID]
		if throughRow == nil {
			log.Printf("[compaction] loader: compaction %s through message %s missing, skip (conv=%s)",
				comp.ID, comp.ThroughMsgID, in.ConvID)
			continue
		}
		if sessionStart != nil && msgCoordAfter(sessionStart.CreatedAt, sessionStart.ID, throughRow.CreatedAt, throughRow.ID) {
			// 当前 session 起点晚于旧 compaction 边界：旧 session 的 checkpoint 不注入
			log.Printf("[compaction] loader: compaction %s is from older session, ignore (conv=%s)", comp.ID, in.ConvID)
			continue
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
	return HistoryLoadResult{}, false, nil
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
		log.Printf("[compaction] loader: keep_from message %s missing, tail empty (compaction=%s)", *comp.KeepFromMsgID, comp.ID)
		return nil, nil
	}
	if msgCoordAfter(keepRow.CreatedAt, keepRow.ID, throughRow.CreatedAt, throughRow.ID) {
		log.Printf("[compaction] loader: keep_from after through, tail empty (compaction=%s)", comp.ID)
		return nil, nil
	}
	rows, err := o.subMsgRepo.ListRenderableMessagesBetweenCoords(ctx, comp.ConversationID, keepRow.CreatedAt, keepRow.ID, throughRow.CreatedAt, throughRow.ID)
	if err != nil {
		return nil, fmt.Errorf("load compaction tail: %w", err)
	}
	return filterRenderableMessages(rows), nil
}

func (o *Orchestrator) loadFallbackHistory(ctx context.Context, in HistoryLoadInput) ([]llm.Message, error) {
	if o.subMsgRepo == nil {
		return nil, nil
	}
	if in.AllNormal {
		rows, err := o.subMsgRepo.ListRenderableMessages(ctx, in.ConvID)
		if err != nil {
			return nil, err
		}
		return BuildMessagesForFlash(filterRenderableMessages(rows), true), nil
	}
	n := in.WindowRounds
	if n <= 0 {
		n = 1
	}
	rounds, err := o.subMsgRepo.ListRecentRounds(ctx, in.ConvID, n)
	if err != nil {
		return nil, fmt.Errorf("list recent rounds: %w", err)
	}
	var history []model.Message
	for _, round := range rounds {
		history = append(history, FlattenRound(round)...)
	}
	return BuildMessagesForFlash(history, true), nil
}

// msgCoordAfter 判断 (t1,id1) 是否严格晚于 (t2,id2)（统一全序 created_at ASC, id ASC）。
func msgCoordAfter(t1 time.Time, id1 string, t2 time.Time, id2 string) bool {
	if !t1.Equal(t2) {
		return t1.After(t2)
	}
	return id1 > id2
}
