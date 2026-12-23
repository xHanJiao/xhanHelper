package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"xhan-helper/internal/llmcost"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// eventAssembleBatchLimit — event_assemble 单次 ListChangedAfter 取批上限（Run 内循环直到取空）。
const eventAssembleBatchLimit = 200

// eventConsumerName — event_assemble consumer 名（postprocess_states.consumer）。
const eventConsumerName = "event_assemble"

// eventCursor — event_assemble 水位游标 JSON 形态：{"t":"RFC3339Nano","ids":["<memoryID>",...]}。
type eventCursor struct {
	T   string   `json:"t"`
	IDs []string `json:"ids"`
}

// EventWorker — 事件拼装 consumer（PostProcessConsumer）。
//
// 输入是用户级记忆内容变更水位之后的记忆（按 (updated_at, id) 游标），Run 内循环分批直到取空。
// 失败语义：Assembler 硬错误 / stats.Failed>0 → 返回原 cursor + error（不推进）；
// stats.Unparsed>0 → 记日志并推进（避免同一批不可解析内容无限重试）。
type EventWorker struct {
	memRepo   *service.UserMemoryRepo
	assembler *EventAssembler
}

// EventWorkerConfig — EventWorker 依赖配置。
type EventWorkerConfig struct {
	MemRepo   *service.UserMemoryRepo
	Assembler *EventAssembler
}

// NewEventWorker 创建事件拼装 worker。必需依赖为 nil 时 panic（接线 bug 暴露在明处）。
func NewEventWorker(cfg *EventWorkerConfig) *EventWorker {
	if cfg.MemRepo == nil || cfg.Assembler == nil {
		panic("event worker: required dependency nil (wiring bug)")
	}
	return &EventWorker{memRepo: cfg.MemRepo, assembler: cfg.Assembler}
}

// Name 实现 PostProcessConsumer。
func (w *EventWorker) Name() string { return eventConsumerName }

// Scope 实现 PostProcessConsumer：事件水位按用户记录。
func (w *EventWorker) Scope() PostProcessScopeType { return ScopeUser }

// Run 实现 PostProcessConsumer。
func (w *EventWorker) Run(ctx context.Context, run PostProcessRun) (string, error) {
	if run.Scope.Type != ScopeUser || run.Scope.ID == "" {
		return run.Cursor, fmt.Errorf("event_assemble: invalid scope %s/%s", run.Scope.Type, run.Scope.ID)
	}
	userID := run.Scope.ID
	curT, curIDs, err := decodeEventCursor(run.Cursor)
	if err != nil {
		return run.Cursor, fmt.Errorf("event_assemble decode cursor: %w", err)
	}
	ctx = llmcost.WithScenario(ctx, llmcost.Scenario{
		Category:    llmcost.CategoryPostChat,
		SubCategory: llmcost.SubEventAssemble,
		UserID:      userID,
		ConvID:      run.TriggerConvID,
	})

	for {
		memories, err := w.memRepo.ListChangedAfter(ctx, userID, curT, curIDs, eventAssembleBatchLimit)
		if err != nil {
			return run.Cursor, fmt.Errorf("event_assemble list changed memories: %w", err)
		}
		if len(memories) == 0 {
			break
		}
		stats, err := w.assembler.Assemble(ctx, userID, memories)
		if err != nil {
			return run.Cursor, fmt.Errorf("event_assemble: %w", err)
		}
		if stats.Failed > 0 {
			return run.Cursor, fmt.Errorf("event_assemble: %d write failures in batch", stats.Failed)
		}
		if stats.Unparsed > 0 {
			log.Printf("[event] assemble: unparsed batches=%d (best-effort advance) user=%s conv=%s",
				stats.Unparsed, shortConvID(userID), shortConvID(run.TriggerConvID))
		}
		curT, curIDs = advanceEventCursor(curT, curIDs, memories)
		if len(memories) < eventAssembleBatchLimit {
			break
		}
	}
	return encodeEventCursor(curT, curIDs), nil
}

// InitCursor 实现 PostProcessConsumer：用户已有记忆 → MAX(updated_at)+同刻全部 ID；无记忆 → 空串。
func (w *EventWorker) InitCursor(ctx context.Context, scope PostProcessScope) (string, error) {
	updates, err := w.memRepo.LatestMemoryUpdatesByUsers(ctx, []string{scope.ID})
	if err != nil {
		return "", fmt.Errorf("event_assemble init cursor: %w", err)
	}
	u, ok := updates[scope.ID]
	if !ok {
		return "", nil
	}
	return encodeEventCursor(u.UpdatedAt, u.IDs), nil
}

// InitCursors 实现 PostProcessBatchInitConsumer：批量（GROUP BY/窗口函数）取各用户最新记忆水位。
func (w *EventWorker) InitCursors(ctx context.Context, scopes []PostProcessScope) (map[string]string, error) {
	ids := make([]string, 0, len(scopes))
	for _, sc := range scopes {
		ids = append(ids, sc.ID)
	}
	updates, err := w.memRepo.LatestMemoryUpdatesByUsers(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("event_assemble init cursors: %w", err)
	}
	out := make(map[string]string, len(scopes))
	for _, id := range ids {
		if u, ok := updates[id]; ok {
			out[id] = encodeEventCursor(u.UpdatedAt, u.IDs)
		} else {
			out[id] = ""
		}
	}
	return out, nil
}

// decodeEventCursor 解析 event 水位；空串返回零值。损坏/时间非法返回 error（不静默重放全部）。
func decodeEventCursor(cursor string) (time.Time, []string, error) {
	if strings.TrimSpace(cursor) == "" {
		return time.Time{}, nil, nil
	}
	var raw eventCursor
	if err := json.Unmarshal([]byte(cursor), &raw); err != nil {
		return time.Time{}, nil, fmt.Errorf("decode event cursor: %w", err)
	}
	if raw.T == "" {
		if len(raw.IDs) == 0 {
			return time.Time{}, nil, nil
		}
		return time.Time{}, nil, fmt.Errorf("decode event cursor: ids without t")
	}
	t, err := time.Parse(time.RFC3339Nano, raw.T)
	if err != nil {
		return time.Time{}, nil, fmt.Errorf("decode event cursor time: %w", err)
	}
	return t, raw.IDs, nil
}

func encodeEventCursor(t time.Time, ids []string) string {
	if t.IsZero() {
		return ""
	}
	if ids == nil {
		ids = []string{}
	}
	b, err := json.Marshal(eventCursor{T: t.Format(time.RFC3339Nano), IDs: ids})
	if err != nil {
		log.Printf("[event] encode cursor error: %v", err)
		return ""
	}
	return string(b)
}

// advanceEventCursor 根据本次处理完的批更新内存游标：取最大 updated_at 及同刻全部 ID。
func advanceEventCursor(curT time.Time, curIDs []string, batch []model.UserMemory) (time.Time, []string) {
	if len(batch) == 0 {
		return curT, curIDs
	}
	maxT := curT
	for _, m := range batch {
		if m.UpdatedAt.After(maxT) {
			maxT = m.UpdatedAt
		}
	}
	ids := curIDs
	if !maxT.Equal(curT) {
		ids = nil
	}
	seen := make(map[string]bool, len(ids)+len(batch))
	for _, id := range ids {
		seen[id] = true
	}
	out := append([]string(nil), ids...)
	for _, m := range batch {
		if m.UpdatedAt.Equal(maxT) && !seen[m.ID] {
			seen[m.ID] = true
			out = append(out, m.ID)
		}
	}
	return maxT, out
}

func shortConvID(id string) string {
	return id[:min(8, len(id))]
}
