package tool

import (
	"encoding/json"
	"fmt"

	"go.uber.org/zap"
	"xhan-helper/internal/agent/retrieval"
	"xhan-helper/internal/logging"
)

// ==================== 关键词搜索 ====================

func (t *UnifiedSearchTool) keywordSearch(ec *ExecuteContext, args json.RawMessage) *Result {
	var a struct {
		Keywords string   `json:"keywords"`
		Types    []string `json:"types"`
		Topic    string   `json:"topic"`
		TopK     int      `json:"top_k"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return &Result{Success: false, Error: "invalid args: " + err.Error()}
	}
	if a.Keywords == "" {
		return &Result{Success: false, Error: "keywords is required"}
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

	keywords := splitKeywords(a.Keywords)
	if len(keywords) == 0 {
		return &Result{Success: false, Error: "no valid keywords extracted from input"}
	}

	packets := make(map[string][]retrieval.ContextPacket)
	var eventHits []eventHit
	historyRequested := false
	historyFailed := false
	historyWindow := keywordHistoryWindowDays
	for _, typ := range types {
		switch typ {
		case "memory":
			pkts := t.searchMemoriesByKeyword(ec, keywords, a.Topic, a.TopK)
			if len(pkts) > 0 {
				packets["memory"] = pkts
			}
		case "note":
			pkts := t.searchNotesByKeyword(ec, keywords, a.Topic, a.TopK)
			if len(pkts) > 0 {
				packets["note"] = pkts
			}
		case "summary":
			pkts := t.searchSummariesByKeyword(ec, keywords, a.TopK)
			if len(pkts) > 0 {
				packets["summary"] = pkts
			}
		case "event":
			hits, err := searchEventsByKeyword(ec.Ctx, t.eventRepo, t.memRepo, ec.UserID, keywords, a.TopK)
			if err != nil {
				logging.L().Warn("[unified_search] event keyword", zap.Error(err))
			} else if len(hits) > 0 {
				eventHits = hits
			}
		case "history":
			historyRequested = true
			pkts, days, err := t.searchHistoryByKeyword(ec, keywords, a.TopK)
			historyWindow = days
			if err != nil {
				historyFailed = true
			} else if len(pkts) > 0 {
				packets["history"] = pkts
			}
		}
	}

	result := t.buildSearchResult(packets, false)
	if historyRequested {
		if historyFailed {
			result.History = &unifiedDomainResult{
				Description: retrieval.DescMessages + "（历史关键词检索失败；请稍后重试，或改用 message_search 按时间/ID 查）",
				Data:        []historyItem{},
			}
		} else {
			desc := fmt.Sprintf("%s（本次关键词检索覆盖最近 %d 天；更早历史请用 message_search 按时间/ID 查，不支持关键词）",
				retrieval.DescMessages, historyWindow)
			if result.History == nil {
				result.History = &unifiedDomainResult{Description: desc + "。本次未命中。", Data: []historyItem{}}
			} else {
				result.History.Description = desc
			}
		}
	}
	if len(eventHits) > 0 {
		result.Events = &unifiedDomainResult{Description: retrieval.DescEvents, Data: eventHits}
	}
	data, _ := json.Marshal(result)
	return &Result{Success: true, Data: data}
}
