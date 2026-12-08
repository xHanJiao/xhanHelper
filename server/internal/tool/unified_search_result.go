package tool

import (
	"xhan-helper/internal/agent/retrieval"
)

// ==================== buildSearchResult ====================

func (t *UnifiedSearchTool) buildSearchResult(packets map[string][]retrieval.ContextPacket, includeScore bool) searchResult {
	var result searchResult
	for typ, pkts := range packets {
		if len(pkts) == 0 {
			continue
		}
		switch typ {
		case "memory":
			result.Memories = &unifiedDomainResult{
				Description: retrieval.DescMemory,
				Data:        t.convertEntityPackets(pkts, includeScore),
			}
		case "note":
			result.Notes = &unifiedDomainResult{
				Description: retrieval.DescNotes,
				Data:        t.convertEntityPackets(pkts, includeScore),
			}
		case "summary":
			result.Summaries = &unifiedDomainResult{
				Description: retrieval.DescSummary,
				Data:        t.convertSummaryPackets(pkts, includeScore),
			}
		case "event":
			result.Events = &unifiedDomainResult{
				Description: retrieval.DescEvents,
				Data:        t.convertEventPackets(pkts, includeScore),
			}
		case "history":
			result.History = &unifiedDomainResult{
				Description: retrieval.DescMessages,
				Data:        t.convertHistoryPackets(pkts, includeScore),
			}
		}
	}
	return result
}

// convertEntityPackets memory 和 note 共用（都使用 EntityMeta）
func (t *UnifiedSearchTool) convertEntityPackets(pkts []retrieval.ContextPacket, includeScore bool) []memoryItem {
	items := make([]memoryItem, 0, len(pkts))
	for _, p := range pkts {
		it := memoryItem{ID: p.ID}
		if meta, ok := p.Meta.(retrieval.EntityMeta); ok {
			it.Content = meta.Content
			it.Topic = meta.Topic
			if !meta.CreatedAt.IsZero() {
				it.CreatedAt = formatMsgTime(meta.CreatedAt)
			}
		}
		if includeScore {
			it.Score = roundScore(p.Score)
		}
		items = append(items, it)
	}
	return items
}

func (t *UnifiedSearchTool) convertSummaryPackets(pkts []retrieval.ContextPacket, includeScore bool) []summaryItem {
	items := make([]summaryItem, 0, len(pkts))
	for _, p := range pkts {
		it := summaryItem{ID: p.ID}
		if meta, ok := p.Meta.(retrieval.SummaryMeta); ok {
			it.SummaryText = meta.SummaryText
			it.Topics = meta.Topics
			it.CoverFromMsgID = meta.CoverFromMsgID
			it.CoverToMsgID = meta.CoverToMsgID
			it.ParentSummaryID = meta.ParentSummaryID
		}
		if includeScore {
			it.Score = roundScore(p.Score)
		}
		items = append(items, it)
	}
	return items
}

func (t *UnifiedSearchTool) convertEventPackets(pkts []retrieval.ContextPacket, includeScore bool) []eventHit {
	items := make([]eventHit, 0, len(pkts))
	for _, p := range pkts {
		meta, ok := p.Meta.(retrieval.EventMeta)
		if !ok {
			continue
		}
		it := eventHit{
			ID:          meta.EventID,
			Name:        meta.Title,
			Summary:     meta.Summary,
			Mode:        meta.Mode,
			MemoryCount: meta.MemoryCount,
		}
		if !meta.UpdatedAt.IsZero() {
			it.LastMemoryAt = formatMsgTime(meta.UpdatedAt)
		}
		if includeScore {
			it.Score = roundScore(p.Score)
		}
		items = append(items, it)
	}
	return items
}

func (t *UnifiedSearchTool) convertHistoryPackets(pkts []retrieval.ContextPacket, includeScore bool) []historyItem {
	items := make([]historyItem, 0, len(pkts))
	for _, p := range pkts {
		it := historyItem{ID: p.ID}
		if meta, ok := p.Meta.(retrieval.MessageMeta); ok {
			it.Content = meta.Content
			it.ConversationID = meta.ConversationID
			if !meta.CreatedAt.IsZero() {
				it.CreatedAt = formatMsgTime(meta.CreatedAt)
			}
		}
		if includeScore {
			it.Score = roundScore(p.Score)
		}
		items = append(items, it)
	}
	return items
}
