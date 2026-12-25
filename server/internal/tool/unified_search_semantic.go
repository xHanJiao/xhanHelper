package tool

import (
	"encoding/json"

	"go.uber.org/zap"

	"xhan-helper/internal/agent/retrieval"
	"xhan-helper/internal/logging"
)

// ==================== 语义搜索 ====================

func (t *UnifiedSearchTool) semanticSearch(ec *ExecuteContext, args json.RawMessage) *Result {
	var a struct {
		Query string   `json:"query"`
		Types []string `json:"types"`
		TopK  int      `json:"top_k"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return &Result{Success: false, Error: "invalid args: " + err.Error()}
	}
	if a.Query == "" {
		return &Result{Success: false, Error: "query is required"}
	}
	if a.TopK <= 0 {
		a.TopK = 5
	}
	if a.TopK > 10 {
		a.TopK = 10
	}
	types := a.Types
	if len(types) == 0 {
		types = []string{"memory", "note", "summary", "event"}
	}

	subQueries := splitSubQueries(a.Query)
	if len(subQueries) == 0 {
		subQueries = []string{a.Query}
	}

	var packets map[string][]retrieval.ContextPacket
	if len(subQueries) == 1 {
		emb, err := t.embedder.Embed(ec.Ctx, subQueries[0])
		if err != nil {
			logging.L().Error("[unified_search] embed error", zap.Error(err))
			return &Result{Success: false, Error: "embed query failed"}
		}
		opts := t.buildSearchOptions(ec.UserID, subQueries[0], emb, a.TopK)
		packets = t.fetchAll(ec.Ctx, types, opts)
	} else {
		var batches []map[string][]retrieval.ContextPacket
		for _, sub := range subQueries {
			emb, err := t.embedder.Embed(ec.Ctx, sub)
			if err != nil {
				logging.L().Warn("[unified_search] embed sub-query failed",
					zap.Int("sub_query_chars", len(sub)),
					zap.Error(err))
				continue
			}
			opts := t.buildSearchOptions(ec.UserID, sub, emb, a.TopK)
			batch := t.fetchAll(ec.Ctx, types, opts)
			if len(batch) > 0 {
				batches = append(batches, batch)
			}
		}
		packets = mergePacketBatches(batches, a.TopK)
	}

	result := t.buildSearchResult(packets, true)
	data, _ := json.Marshal(result)
	return &Result{Success: true, Data: data}
}

// buildSearchOptions 构造 SearchOptions，提取公共逻辑
func (t *UnifiedSearchTool) buildSearchOptions(userID, query string, emb []float64, topK int) retrieval.SearchOptions {
	return retrieval.SearchOptions{
		Query:     query,
		UserID:    userID,
		Embedding: emb,
		Memory:    retrieval.SourceConfig{Threshold: 0.5, Limit: topK},
		Note:      retrieval.SourceConfig{Threshold: 0.5, Limit: topK},
		Summary:   retrieval.SourceConfig{Threshold: 0.55, Limit: topK},
		Event:     retrieval.SourceConfig{Threshold: 0.5, Limit: topK},
		History:   retrieval.SourceConfig{Threshold: 0.55, Limit: topK},
	}
}

// splitSubQueries 按空格/逗号/顿号拆分 query，最多取前 5 个片段
func splitSubQueries(query string) []string {
	parts := splitKeywords(query)
	if len(parts) > 5 {
		parts = parts[:5]
	}
	return parts
}
