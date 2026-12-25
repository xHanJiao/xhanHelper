package tool

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go.uber.org/zap"
	"unicode/utf8"
	"xhan-helper/internal/logging"
)

// ProjectionRule — 一个函数的稳定投影规则（原文已在别处持久化，只换 stub/截断，不碰 raw_contents）。
// Project 接收 inner Data 与 Data 的 rune 数，返回投影后的 Data；无变化时原样返回即可。
type ProjectionRule struct {
	ThresholdChars int
	Project        func(data json.RawMessage, totalChars int) (json.RawMessage, error)
}

// ProjectionWrapper — 首次发送前就把不该跨轮常驻的结果换成确定性 stub/截断。
// 无 store/raw_id；转发 Tool 接口与 Catalog。
type ProjectionWrapper struct {
	inner Tool
	rules map[string]ProjectionRule
}

// NewProjectionWrapper 创建稳定投影装饰器。inner 为 nil 时 panic（接线 bug 炸在明处）。
func NewProjectionWrapper(inner Tool, rules map[string]ProjectionRule) *ProjectionWrapper {
	if inner == nil {
		panic("[tool] ProjectionWrapper requires non-nil inner (wiring bug)")
	}
	return &ProjectionWrapper{inner: inner, rules: rules}
}

func (w *ProjectionWrapper) Name() string            { return w.inner.Name() }
func (w *ProjectionWrapper) Description() string     { return w.inner.Description() }
func (w *ProjectionWrapper) Functions() []FuncSchema { return w.inner.Functions() }
func (w *ProjectionWrapper) ReadOnlyFuncs() map[string]bool {
	return w.inner.ReadOnlyFuncs()
}

func (w *ProjectionWrapper) Catalog() (CatalogEntry, bool) {
	if p, ok := w.inner.(CatalogProvider); ok {
		return p.Catalog()
	}
	return CatalogEntry{}, false
}

func (w *ProjectionWrapper) Execute(ec *ExecuteContext, funcName string, args json.RawMessage) *Result {
	res := w.inner.Execute(ec, funcName, args)
	if res == nil || !res.Success || res.Projected {
		return res
	}
	rule, ok := w.rules[funcName]
	if !ok || rule.Project == nil {
		return res
	}
	totalChars := utf8.RuneCountInString(string(res.Data))
	if rule.ThresholdChars > 0 && totalChars <= rule.ThresholdChars {
		return res
	}
	out, err := rule.Project(res.Data, totalChars)
	if err != nil {
		// 投影失败保留原始结果（不产生截断残片，也不丢结果）。
		logging.L().Error(fmt.Sprintf("[tool] %s.%s projection failed", w.Name(), funcName), zap.Error(err))
		return res
	}
	if bytes.Equal(out, res.Data) {
		return res
	}
	res.Data = out
	res.Projected = true
	return res
}
