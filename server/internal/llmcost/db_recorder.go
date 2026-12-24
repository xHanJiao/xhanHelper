package llmcost

import (
	"context"
	"encoding/json"
	"log"
	"sync/atomic"

	"xhan-helper/internal/config"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// DBRecorder 基于 channel 的异步 DB Recorder。
// 单 goroutine worker 消费，顺序写入，避免并发写竞争。
type DBRecorder struct {
	repo *service.LlmCostRepo
	ch   chan UsageRecord

	dropped atomic.Int64
	written atomic.Int64
	failed  atomic.Int64
}

// NewDBRecorder 创建 DBRecorder 并启动后台 worker。
func NewDBRecorder(repo *service.LlmCostRepo) *DBRecorder {
	r := &DBRecorder{
		repo: repo,
		ch:   make(chan UsageRecord, 1024),
	}
	go r.worker()
	return r
}

// Record 非阻塞投递记录。channel 满时丢弃并打 log。
func (r *DBRecorder) Record(record UsageRecord) {
	select {
	case r.ch <- record:
	default:
		r.dropped.Add(1)
		log.Printf("[llmcost] record channel full, dropping: cat=%s sub=%s model=%s",
			record.Category, record.SubCategory, record.Model)
	}
}

// Stats 返回写入队列快照，供监控看板展示。
func (r *DBRecorder) Stats() map[string]interface{} {
	return map[string]interface{}{
		"queued":  len(r.ch),
		"dropped": r.dropped.Load(),
		"written": r.written.Load(),
		"failed":  r.failed.Load(),
	}
}

// Close 关闭 channel，停止 worker（调用方负责等待 in-flight 写入完成）。
func (r *DBRecorder) Close() {
	close(r.ch)
}

// worker 消费 channel 并写入 DB。
func (r *DBRecorder) worker() {
	for record := range r.ch {
		status := record.Status
		if status == "" {
			status = StatusOK
		}
		detail := &model.LlmCostDetail{
			Date:                  record.Date.In(config.BJ).Format("2006-01-02"),
			UserID:                record.UserID,
			Category:              record.Category,
			SubCategory:           record.SubCategory,
			Model:                 record.Model,
			ConvID:                record.ConvID,
			AnchorMsgID:           record.AnchorMsgID,
			RefType:               record.RefType,
			RefID:                 record.RefID,
			PromptTokens:          int64(record.PromptTokens),
			PromptCacheHitTokens:  int64(record.PromptCacheHitTokens),
			PromptCacheMissTokens: int64(record.PromptCacheMissTokens),
			CompletionTokens:      int64(record.CompletionTokens),
			TotalTokens:           int64(record.TotalTokens),
			LatencyMs:             record.LatencyMs,
			Status:                status,
		}
		if record.Meta != nil {
			b, err := json.Marshal(record.Meta)
			if err != nil {
				log.Printf("[llmcost] marshal meta error: %v", err)
			} else {
				detail.MetaJSON = string(b)
			}
		}
		if err := r.repo.Insert(context.Background(), detail); err != nil {
			r.failed.Add(1)
			log.Printf("[llmcost] insert error: %v", err)
		} else {
			r.written.Add(1)
		}
	}
}
