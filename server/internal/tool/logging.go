package tool

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"time"
	"unicode/utf8"

	"go.uber.org/zap"

	"xhan-helper/internal/monitor"
)

// maxLoggedArgsBytes — 工具参数超过该字节数不解析/不复制，只记长度与跳过标记。
const maxLoggedArgsBytes = 4096

// LoggingWrapper — 工具日志装饰器，记录 Execute 的输入与投影后结果摘要。
// 外层应包在 RawContentWrapper / ProjectionWrapper 之外：日志只打投影后的长度/raw_id/错误，
// 不打完整内容（网页/本地文件内容不进日志）。
type LoggingWrapper struct {
	inner  Tool
	logger *zap.Logger
}

func NewLoggingWrapper(inner Tool, logger *zap.Logger) *LoggingWrapper {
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
	w.logInput(funcName, args)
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
	w.logger.Info(fmt.Sprintf("[%s.%s] OUTPUT", w.Name(), funcName),
		zap.Float64("elapsed_ms", elapsed),
		zap.Bool("success", success),
		zap.Int("data_bytes", dataBytes),
		zap.Int("data_runes", dataRunes),
		zap.String("raw_id", rawID),
		zap.Int("writes", writes),
		zap.String("error", errText),
	)
	return result
}

// logInput 只记顶层字段名与长度，不把参数值写进日志。
func (w *LoggingWrapper) logInput(funcName string, args json.RawMessage) {
	fields := []zap.Field{zap.Int("args_bytes", len(args))}
	if len(args) > maxLoggedArgsBytes {
		fields = append(fields, zap.Bool("args_parse_skipped", true))
		w.logger.Info(fmt.Sprintf("[%s.%s] INPUT", w.Name(), funcName), fields...)
		return
	}
	trimmed := bytes.TrimSpace(args)
	if len(trimmed) == 0 {
		fields = append(fields, zap.Int("args_chars", 0), zap.Strings("args_fields", nil))
		w.logger.Info(fmt.Sprintf("[%s.%s] INPUT", w.Name(), funcName), fields...)
		return
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		fields = append(fields, zap.Error(err))
		w.logger.Info(fmt.Sprintf("[%s.%s] INPUT", w.Name(), funcName), fields...)
		return
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	fields = append(fields,
		zap.Int("args_chars", utf8.RuneCount(trimmed)),
		zap.Strings("args_fields", keys),
	)
	w.logger.Info(fmt.Sprintf("[%s.%s] INPUT", w.Name(), funcName), fields...)
}

// dataRawID 从日志摘要目的提取顶层 raw_id（非对象/未投影返回空串；解析失败不影响业务，仅不展示）。
func dataRawID(data json.RawMessage, logger *zap.Logger) string {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return ""
	}
	var v struct {
		RawID string `json:"raw_id"`
	}
	if err := json.Unmarshal(trimmed, &v); err != nil {
		logger.Warn("[tool] log summary raw_id probe failed (ignored)", zap.Error(err))
		return ""
	}
	return v.RawID
}
