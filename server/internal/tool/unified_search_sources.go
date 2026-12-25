package tool

import (
	"time"

	"go.uber.org/zap"
	"xhan-helper/internal/agent/retrieval"
	"xhan-helper/internal/logging"
)

// ==================== 各域关键词搜索（直调 repo） ====================

func (t *UnifiedSearchTool) searchMemoriesByKeyword(ec *ExecuteContext, keywords []string, topic string, limit int) []retrieval.ContextPacket {
	msgs, _, err := t.memRepo.SearchMemoriesByCursor(ec.Ctx, ec.UserID, keywords, topic, nil, nil, nil, limit)
	if err != nil {
		logging.L().Warn("[unified_search] memory keyword", zap.Error(err))
		return nil
	}
	pkts := make([]retrieval.ContextPacket, len(msgs))
	for i, m := range msgs {
		pkts[i] = retrieval.ContextPacket{
			ID:   m.ID,
			Type: "memory",
			Meta: retrieval.EntityMeta{Content: m.MemoryValue, Topic: m.Topic, CreatedAt: m.CreatedAt},
		}
	}
	return pkts
}

func (t *UnifiedSearchTool) searchNotesByKeyword(ec *ExecuteContext, keywords []string, topic string, limit int) []retrieval.ContextPacket {
	notes, _, err := t.noteRepo.SearchNotesByCursor(ec.Ctx, ec.UserID, keywords, topic, nil, nil, nil, limit)
	if err != nil {
		logging.L().Warn("[unified_search] note keyword", zap.Error(err))
		return nil
	}
	pkts := make([]retrieval.ContextPacket, len(notes))
	for i, n := range notes {
		pkts[i] = retrieval.ContextPacket{
			ID:   n.ID,
			Type: "note",
			Meta: retrieval.EntityMeta{Content: n.Content, Topic: n.Topic, CreatedAt: n.CreatedAt},
		}
	}
	return pkts
}

func (t *UnifiedSearchTool) searchSummariesByKeyword(ec *ExecuteContext, keywords []string, limit int) []retrieval.ContextPacket {
	summaries, err := t.summaryRepo.SearchByKeyword(ec.Ctx, ec.UserID, keywords, limit)
	if err != nil {
		logging.L().Warn("[unified_search] summary keyword", zap.Error(err))
		return nil
	}
	pkts := make([]retrieval.ContextPacket, 0, len(summaries))
	for _, s := range summaries {
		parentID := ""
		if s.ParentSummaryID != nil {
			parentID = *s.ParentSummaryID
		}
		pkts = append(pkts, retrieval.ContextPacket{
			ID:   s.ID,
			Type: "summary",
			Meta: retrieval.SummaryMeta{
				SummaryID:       s.ID,
				SummaryText:     s.SummaryText,
				CoverFromMsgID:  s.CoverFromMsgID,
				CoverToMsgID:    s.CoverToMsgID,
				ParentSummaryID: parentID,
				Topics:          s.Topics,
				CreatedAt:       s.CreatedAt,
			},
		})
	}
	return pkts
}

// searchHistoryByKeyword 返回命中的历史消息、实际使用的窗口天数与错误：
// 90 天无命中时放宽到 365 天；出错时由调用方标成「检索失败」，不要伪造成「未命中」。
func (t *UnifiedSearchTool) searchHistoryByKeyword(ec *ExecuteContext, keywords []string, limit int) ([]retrieval.ContextPacket, int, error) {
	pkts, err := t.searchHistoryByKeywordWithin(ec, keywords, limit, keywordHistoryWindowDays)
	if err != nil {
		logging.L().Warn("[unified_search] history keyword", zap.Error(err))
		return nil, keywordHistoryWindowDays, err
	}
	if len(pkts) > 0 {
		return pkts, keywordHistoryWindowDays, nil
	}
	pkts, err = t.searchHistoryByKeywordWithin(ec, keywords, limit, keywordHistoryFallbackDays)
	if err != nil {
		logging.L().Warn("[unified_search] history keyword fallback", zap.Error(err))
		return nil, keywordHistoryFallbackDays, err
	}
	return pkts, keywordHistoryFallbackDays, nil
}

func (t *UnifiedSearchTool) searchHistoryByKeywordWithin(ec *ExecuteContext, keywords []string, limit, days int) ([]retrieval.ContextPacket, error) {
	after := time.Now().AddDate(0, 0, -days)
	msgs, _, err := t.msgRepo.SearchMessagesByCursor(ec.Ctx, ec.UserID, keywords, "user", "", &after, nil, limit)
	if err != nil {
		return nil, err
	}
	pkts := make([]retrieval.ContextPacket, 0, len(msgs))
	for _, m := range msgs {
		pkts = append(pkts, retrieval.ContextPacket{
			ID:   m.ID,
			Type: "history",
			Meta: retrieval.MessageMeta{
				Content:        m.Content,
				CreatedAt:      m.CreatedAt,
				ConversationID: m.ConversationID,
			},
		})
	}
	return pkts, nil
}
