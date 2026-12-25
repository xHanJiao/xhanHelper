package retrieval

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"go.uber.org/zap"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// HistorySource — 跨会话历史消息上下文数据源
type HistorySource struct {
	vectorStore   VectorStore
	msgRepo       *service.MessageRepo
	embeddingRepo *service.EmbeddingRepo
	decayer       *TimeDecay
	retentionDays int
}

func NewHistorySource(vs VectorStore, msgRepo *service.MessageRepo, embeddingRepo *service.EmbeddingRepo, decayer *TimeDecay, retentionDays int) *HistorySource {
	return &HistorySource{vectorStore: vs, msgRepo: msgRepo, embeddingRepo: embeddingRepo, decayer: decayer, retentionDays: retentionDays}
}

func (s *HistorySource) Name() string { return "history" }

func (s *HistorySource) Warmup(ctx context.Context, embedder *llm.Embedder) {
	if s.vectorStore == nil || s.embeddingRepo == nil {
		panic("[vector] history warmup: skipped (no config)")
	}
	logging.S().Infof("[vector] history warmup: loading persisted message embeddings (retention_days=%d)...", s.retentionDays)

	const pageSize = 100
	loaded := 0
	var since time.Time
	if s.retentionDays > 0 {
		since = time.Now().AddDate(0, 0, -s.retentionDays)
	}

	for offset := 0; ; offset += pageSize {
		var embeddings []model.Embedding
		var err error
		if since.IsZero() {
			embeddings, err = s.embeddingRepo.ListByType(ctx, model.EntityTypeMessage, pageSize, offset)
		} else {
			embeddings, err = s.embeddingRepo.ListByTypeSince(ctx, model.EntityTypeMessage, since, pageSize, offset)
		}
		if err != nil {
			// 历史向量是增强项，不是启动依赖；查询失败只降级为空，不能拖垮整个服务。
			logging.L().Warn("[vector] history warmup: list embeddings error (skip history vectors)", zap.Error(err))
			break
		}
		if len(embeddings) == 0 {
			break
		}
		msgIDs := make([]string, 0, len(embeddings))
		for _, emb := range embeddings {
			msgIDs = append(msgIDs, emb.EntityID)
		}
		convByMsgID, cerr := s.msgRepo.ConversationIDsByMessageIDs(ctx, msgIDs)
		if cerr != nil {
			// 历史向量是增强项：查不到归属只跳过本页，不拖垮整个 warmup。
			logging.L().Warn("[vector] history warmup: load message conversation ids error (skip page)", zap.Error(cerr))
			if len(embeddings) < pageSize {
				break
			}
			continue
		}
		for _, emb := range embeddings {
			if emb.Embedding == nil {
				continue
			}
			convID := convByMsgID[emb.EntityID]
			if convID == "" {
				logging.S().Warnf("[vector] history warmup: message %s not found, skip vector", emb.EntityID)
				continue
			}
			vec, err := llm.StringToEmbedding(*emb.Embedding)
			if err != nil || len(vec) == 0 {
				logging.L().Error(fmt.Sprintf("[vector] history warmup: parse embedding %s failed", emb.EntityID), zap.Error(err))
				continue
			}
			s.vectorStore.Upsert(model.VectorPrefixMessage+emb.EntityID, vec, map[string]string{
				"type":    model.VectorTypeMessage,
				"user_id": emb.UserID,
				"conv_id": convID,
			})
			loaded++
		}
		if len(embeddings) < pageSize {
			break
		}
	}

	logging.S().Infof("[vector] history warmup: loaded=%d, total=%d in store", loaded, s.vectorStore.Size())
}

type historyHit struct {
	msg       *model.Message
	vecScore  float64
	freshness float64
}

// filterHits 从向量搜索结果中过滤出有效的历史消息命中，不按阈值过滤，阈值延迟到 Fetch 中与新鲜度组合
func (s *HistorySource) filterHits(ctx context.Context, queryVec []float64, userID string,
	excludeMsgIDs map[string]bool) ([]historyHit, []NearMissItem, error) {

	results := s.vectorStore.Search(queryVec, 20, func(e Entry) bool {
		return e.Metadata["type"] == model.VectorTypeMessage && e.Metadata["user_id"] == userID
	})
	if len(results) == 0 {
		return nil, nil, nil
	}

	var hits []historyHit
	var nearMiss []NearMissItem
	for _, res := range results {
		if !strings.HasPrefix(res.ID, model.VectorPrefixMessage) {
			nearMiss = append(nearMiss, NearMissItem{ID: res.ID, Text: res.ID, VectorScore: res.Score, Reason: "wrong_prefix"})
			continue
		}
		msgID := strings.TrimPrefix(res.ID, model.VectorPrefixMessage)
		if excludeMsgIDs != nil && excludeMsgIDs[msgID] {
			nearMiss = append(nearMiss, NearMissItem{ID: msgID, Text: msgID, VectorScore: res.Score, Reason: "already_in_context"})
			continue
		}
		msg, err := s.msgRepo.GetByIDCols(ctx, msgID)
		if err != nil || msg == nil {
			nearMiss = append(nearMiss, NearMissItem{ID: msgID, Text: msgID, VectorScore: res.Score, Reason: "db_not_found"})
			continue
		}
		if msg.UserID != userID {
			nearMiss = append(nearMiss, NearMissItem{ID: msgID, Text: msgID, VectorScore: res.Score, Reason: "not_owner"})
			continue
		}
		freshness := s.decayer.Freshness(msg.CreatedAt)
		hits = append(hits, historyHit{msg: msg, vecScore: res.Score, freshness: freshness})
	}
	return hits, nearMiss, nil
}

// buildPackets 将 historyHit 结果格式化为 ContextPacket（向量分降序）。
// prevUserMsgs 为每个命中提供前一条用户消息（同会话），用于消除叙事歧义。
func buildPackets(hits []historyHit, roundByUserMsgID map[string][]model.Message, prevUserMsgs map[string]*model.Message) ([]ContextPacket, []NearMissItem) {
	var packets []ContextPacket
	var nearMiss []NearMissItem
	for _, h := range hits {
		round, ok := roundByUserMsgID[h.msg.ID]
		if !ok {
			nearMiss = append(nearMiss, NearMissItem{ID: h.msg.ID, Text: h.msg.ID, VectorScore: h.vecScore, Reason: "round_empty"})
			continue
		}
		filtered := FilterMessageRound(round, h.msg.ID)
		if len(filtered) == 0 {
			nearMiss = append(nearMiss, NearMissItem{ID: h.msg.ID, Text: h.msg.ID, VectorScore: h.vecScore, Reason: "round_empty"})
			continue
		}

		// 前一条 user msg 提供叙事上下文，区分「计划」vs「事实」
		if prev, ok := prevUserMsgs[h.msg.ID]; ok && prev != nil {
			filtered = append([]model.Message{*prev}, filtered...)
		}

		text := FormatMessageRound(filtered, h.vecScore)
		msgs := make([]*model.Message, len(filtered))
		for i := range filtered {
			msgs[i] = &filtered[i]
		}
		hitDate := h.msg.CreatedAt
		packets = append(packets, ContextPacket{
			ID:    h.msg.ID,
			Type:  "history",
			Text:  text,
			Score: h.vecScore,
			Meta: HistoryMeta{
				Messages: msgs,
				HitDate:  &hitDate,
			},
		})
	}
	return packets, nearMiss
}

// fetchRounds 根据 hits 批量获取完整轮，返回 ID → round 映射
func (s *HistorySource) fetchRounds(ctx context.Context, hits []historyHit) (map[string][]model.Message, error) {
	var ids []string
	for _, h := range hits {
		ids = append(ids, h.msg.ID)
	}
	rounds, err := s.msgRepo.GetRoundsByUserMsgIDs(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("history fetch rounds: %w", err)
	}
	m := make(map[string][]model.Message, len(rounds))
	for _, r := range rounds {
		if len(r) > 0 && r[0].Role == "user" {
			m[r[0].ID] = r
		}
	}
	return m, nil
}

// fetchPreviousUserMsgs 获取每个命中点的前一条用户消息（同会话，按时间最近）。
// 提供叙事上下文，消除「计划 vs 事实」歧义——前一条 user msg 的语义流足以让 LLM 区分两者。
// 失败时仅记录日志，不中断流程——调用方在缺失时降级为现有行为（只返回命中轮次内的消息）。
func (s *HistorySource) fetchPreviousUserMsgs(ctx context.Context, hits []historyHit) map[string]*model.Message {
	result := make(map[string]*model.Message, len(hits))
	for _, h := range hits {
		prevMsgs, err := s.msgRepo.ListUserMessagesBefore(ctx, h.msg.ConversationID, h.msg.CreatedAt, 1)
		if err != nil {
			logging.L().Warn(fmt.Sprintf("[history] fetch previous user msg for %s", h.msg.ID), zap.Error(err))
			continue
		}
		if len(prevMsgs) > 0 {
			result[h.msg.ID] = &prevMsgs[0]
		}
	}
	return result
}

func (s *HistorySource) Fetch(ctx context.Context, opts SearchOptions) ([]ContextPacket, []NearMissItem, error) {
	queryVec := opts.Embedding
	userID := opts.UserID
	threshold := opts.History.Threshold
	limit := opts.History.Limit
	excludeMsgIDs := opts.ExcludeMsgIDs

	hits, nearMiss, err := s.filterHits(ctx, queryVec, userID, excludeMsgIDs)
	if err != nil {
		return nil, nil, err
	}
	if len(hits) == 0 {
		return nil, nearMiss, nil
	}

	// 用 V×F >= threshold 过滤
	var passed []historyHit
	for _, h := range hits {
		passScore := h.vecScore * h.freshness
		if passScore >= threshold {
			passed = append(passed, h)
		} else {
			nearMiss = append(nearMiss, NearMissItem{
				ID:          h.msg.ID,
				Text:        h.msg.ID,
				VectorScore: h.vecScore,
				Reason:      "below_threshold",
			})
		}
	}
	if len(passed) == 0 {
		return nil, nearMiss, nil
	}

	// 按向量分降序
	sort.Slice(passed, func(i, j int) bool {
		return passed[i].vecScore > passed[j].vecScore
	})

	// 取 top limit
	if len(passed) > limit {
		for _, h := range passed[limit:] {
			nearMiss = append(nearMiss, NearMissItem{
				ID:          h.msg.ID,
				Text:        h.msg.ID,
				VectorScore: h.vecScore,
				Reason:      "over_limit",
			})
		}
		passed = passed[:limit]
	}

	roundByUserMsgID, err := s.fetchRounds(ctx, passed)
	if err != nil {
		return nil, nearMiss, err
	}

	prevUserMsgs := s.fetchPreviousUserMsgs(ctx, passed)

	packets, extraNearMiss := buildPackets(passed, roundByUserMsgID, prevUserMsgs)
	nearMiss = append(nearMiss, extraNearMiss...)
	return packets, nearMiss, nil
}
