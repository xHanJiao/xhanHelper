package tool

import (
	"context"
	"sort"
	"sync"

	"fmt"
	"go.uber.org/zap"
	"xhan-helper/internal/agent/retrieval"
	"xhan-helper/internal/logging"
)

// ==================== 并发 Fetch ====================

func (t *UnifiedSearchTool) fetchAll(ctx context.Context, types []string, opts retrieval.SearchOptions) map[string][]retrieval.ContextPacket {
	type result struct {
		typ  string
		pkts []retrieval.ContextPacket
	}
	ch := make(chan result, len(types))
	var wg sync.WaitGroup

	for _, typ := range types {
		src, ok := t.sources[typ]
		if !ok {
			continue
		}
		wg.Add(1)
		go func(typ string, src retrieval.ContextSource) {
			defer wg.Done()
			pkts, _, err := src.Fetch(ctx, opts)
			if err != nil {
				logging.L().Warn(fmt.Sprintf("[unified_search] %s semantic", typ), zap.Error(err))
				return
			}
			if len(pkts) > 0 {
				ch <- result{typ: typ, pkts: pkts}
			}
		}(typ, src)
	}

	go func() {
		wg.Wait()
		close(ch)
	}()

	packets := make(map[string][]retrieval.ContextPacket)
	for r := range ch {
		packets[r.typ] = r.pkts
	}
	return packets
}

// mergePacketBatches 合并多 sub-query 的检索结果，同 ID 保留最高 Score。
// maxPerType 限制每域返回条数（防 sub-query 拆分放大：5 子查询 × topK 会超量）。
func mergePacketBatches(batches []map[string][]retrieval.ContextPacket, maxPerType int) map[string][]retrieval.ContextPacket {
	typeKey := make(map[string]map[string]retrieval.ContextPacket)
	for _, batch := range batches {
		for typ, pkts := range batch {
			if typeKey[typ] == nil {
				typeKey[typ] = make(map[string]retrieval.ContextPacket)
			}
			for _, p := range pkts {
				if existing, ok := typeKey[typ][p.ID]; !ok || p.Score > existing.Score {
					typeKey[typ][p.ID] = p
				}
			}
		}
	}
	if maxPerType <= 0 {
		maxPerType = 5
	}
	result := make(map[string][]retrieval.ContextPacket)
	for typ, idMap := range typeKey {
		pkts := make([]retrieval.ContextPacket, 0, len(idMap))
		for _, p := range idMap {
			pkts = append(pkts, p)
		}
		// 按 Score 降序，截断到 maxPerType
		sort.Slice(pkts, func(i, j int) bool { return pkts[i].Score > pkts[j].Score })
		if len(pkts) > maxPerType {
			pkts = pkts[:maxPerType]
		}
		result[typ] = pkts
	}
	return result
}
