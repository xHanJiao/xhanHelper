package tool

import (
	"bytes"
	"encoding/json"
	"log"
	"time"
	"unicode/utf8"

	"xhan-helper/internal/monitor"
)

// LoggingWrapper — 工具日志装饰器，记录 Execute 的输入与投影后结果摘要。
// 外层应包在 RawContentWrapper / ProjectionWrapper 之外：日志只打投影后的长度/raw_id/错误，
// 不打完整内容（网页/本地文件内容不进日志）。
type LoggingWrapper struct {
	inner  Tool
	logger *log.Logger
}

func NewLoggingWrapper(inner Tool, logger *log.Logger) *LoggingWrapper {
	return &LoggingWrapper{inner: inner, logger: logger}
}

func (w *LoggingWrapper) Name() string            { return w.inner.Name() }
func (w *LoggingWrapper) Description() string     { return w.inner.Description() }
func (w *LoggingWrapper) Functions() []FuncSchema { return w.inner.Functions() }
func (w *LoggingWrapper) ReadOnlyFuncs() map[string]bool {
	return w.inner.ReadOnlyFuncs()
}

// Catalog 透传 CatalogProvider（若 inner 实现），保证被 wrapper 包裹的工具目录信息可用。
func (w *LoggingWrapper) Catalog() (CatalogEntry, bool) {
	if p, ok := w.inner.(CatalogProvider); ok {
		return p.Catalog()
	}
	return CatalogEntry{}, false
}

func (w *LoggingWrapper) Execute(ec *ExecuteContext, funcName string, args json.RawMessage) *Result {
	start := time.Now()
	w.logger.Printf("[%s.%s] INPUT: %s", w.Name(), funcName, string(args))
	result := w.inner.Execute(ec, funcName, args)
	elapsed := float64(time.Since(start).Microseconds()) / 1000
	success := false
	var dataBytes, dataRunes int
	var rawID string
	var errText string
	var writes int
	if result != nil {
		success = result.Success
		dataBytes = len(result.Data)
		dataRunes = utf8.RuneCount(result.Data)
		rawID = dataRawID(result.Data, w.logger)
		errText = result.Error
		writes = len(result.Writes)
	}
	monitor.IncToolCallWithLatency(w.Name(), funcName, !success, int64(elapsed))
	w.logger.Printf("[%s.%s] OUTPUT (%.2fms) success=%v data_bytes=%d data_runes=%d raw_id=%s writes=%d error=%q",
		w.Name(), funcName, elapsed, success, dataBytes, dataRunes, rawID, writes, errText)
	return result
}

// dataRawID 从日志摘要目的提取顶层 raw_id（非对象/未投影返回空串；解析失败不影响业务，仅不展示）。
func dataRawID(data json.RawMessage, logger *log.Logger) string {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return ""
	}
	var v struct {
		RawID string `json:"raw_id"`
	}
	if err := json.Unmarshal(trimmed, &v); err != nil {
		logger.Printf("[tool] log summary raw_id probe failed (ignored): %v", err)
		return ""
	}
	return v.RawID
}
