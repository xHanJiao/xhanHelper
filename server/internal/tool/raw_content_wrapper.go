package tool

import (
	"context"
	"encoding/json"
	"unicode/utf8"

	"fmt"
	"go.uber.org/zap"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
)

// RawContentStore — raw_contents 的最小读写接口（生产实现 = service.RawContentRepo）。
type RawContentStore interface {
	Store(ctx context.Context, userID, mimeType, content, refType, refID string, untrusted bool) (string, error)
	Get(ctx context.Context, rawID, userID string) (*model.RawContent, error)
}

// RawOverflowRule — 一个函数的原文溢出规则（只给「原文只此一份、超阈值必须外置」的函数用）。
//   - Extract 返回 (完整原文, 是否需要外置, err)；ThresholdChars > 0 时仅当原文 rune 数超过阈值才外置，
//     <= 0 表示 Extract 返回 ok 即外置（由 Extract 自行判断是否真的需要截断）。
//   - Project 把 Data 换成投影（保留业务字段 + raw_id/total_chars/truncated/hint）。
type RawOverflowRule struct {
	ThresholdChars int
	MimeType       string
	Untrusted      bool
	Extract        func(data json.RawMessage) (raw string, ok bool, err error)
	Project        func(data json.RawMessage, rawID string, totalChars int) (json.RawMessage, error)
}

// RawContentWrapper — 命中规则且超阈值时必然把完整原文写进 raw_contents，再返回投影。
// 写 raw 失败返回失败 Result（不退回把全文发给 LLM）。转发 Tool 接口与 Catalog。
type RawContentWrapper struct {
	inner Tool
	store RawContentStore
	rules map[string]RawOverflowRule
}

// NewRawContentWrapper 创建原文外置装饰器。inner/store 为 nil 时 panic（接线 bug 炸在明处）。
func NewRawContentWrapper(inner Tool, store RawContentStore, rules map[string]RawOverflowRule) *RawContentWrapper {
	if inner == nil || store == nil {
		panic("[tool] RawContentWrapper requires non-nil inner and store (wiring bug)")
	}
	return &RawContentWrapper{inner: inner, store: store, rules: rules}
}

func (w *RawContentWrapper) Name() string            { return w.inner.Name() }
func (w *RawContentWrapper) Description() string     { return w.inner.Description() }
func (w *RawContentWrapper) Functions() []FuncSchema { return w.inner.Functions() }
func (w *RawContentWrapper) ReadOnlyFuncs() map[string]bool {
	return w.inner.ReadOnlyFuncs()
}

func (w *RawContentWrapper) Catalog() (CatalogEntry, bool) {
	if p, ok := w.inner.(CatalogProvider); ok {
		return p.Catalog()
	}
	return CatalogEntry{}, false
}

func (w *RawContentWrapper) Execute(ec *ExecuteContext, funcName string, args json.RawMessage) *Result {
	res := w.inner.Execute(ec, funcName, args)
	if res == nil || !res.Success || res.Projected {
		return res
	}
	rule, ok := w.rules[funcName]
	if !ok || rule.Extract == nil || rule.Project == nil {
		return res
	}
	raw, need, err := rule.Extract(res.Data)
	if err != nil {
		// 提取失败说明规则与工具返回不匹配：fail closed，绝不把可能超限的原文直接交给 LLM。
		logging.L().Error(fmt.Sprintf("[tool] %s.%s raw extract failed", w.Name(), funcName), zap.Error(err))
		return &Result{Success: false, Error: "结果过大且解析失败（服务端错误，已记录日志）；请稍后重试"}
	}
	if !need {
		return res
	}
	totalChars := utf8.RuneCountInString(raw)
	if rule.ThresholdChars > 0 && totalChars <= rule.ThresholdChars {
		return res
	}
	mime := rule.MimeType
	if mime == "" {
		mime = "text/plain"
	}
	rawID, err := w.store.Store(ec.Ctx, ec.UserID, mime, raw, model.RawContentRefConversation, ec.ConvID, rule.Untrusted)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[tool] %s.%s raw store failed (user=%s conv=%s)", w.Name(), funcName, ec.UserID, ec.ConvID), zap.Error(err))
		return &Result{Success: false, Error: "结果过大且完整原文保存失败（服务端错误，已记录日志）；请稍后重试"}
	}
	projected, err := rule.Project(res.Data, rawID, totalChars)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[tool] %s.%s raw project failed (raw_id=%s)", w.Name(), funcName, rawID), zap.Error(err))
		return &Result{Success: false, Error: "结果投影失败（服务端错误，已记录日志）；请稍后重试"}
	}
	res.Data = projected
	res.Projected = true
	return res
}
