package tool

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"gorm.io/gorm"

	"go.uber.org/zap"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

type queryBillsArgs struct {
	StartDate    string  `json:"start_date,omitempty"`
	EndDate      string  `json:"end_date,omitempty"`
	Category     string  `json:"category,omitempty"`
	Category2    string  `json:"category2,omitempty"`
	Keyword      string  `json:"keyword,omitempty"`
	Owner        string  `json:"owner,omitempty"`
	OwnerIsEmpty bool    `json:"owner_is_empty,omitempty"`
	AmountMin    float64 `json:"amount_min,omitempty"`
	AmountMax    float64 `json:"amount_max,omitempty"`
	ConsumeType  string  `json:"consume_type,omitempty"`
	PayType      string  `json:"pay_type,omitempty"`
	SortBy       string  `json:"sort_by,omitempty"`
	SortOrder    string  `json:"sort_order,omitempty"`
	Limit        int     `json:"limit,omitempty"`
}

type getBillArgs struct {
	ID string `json:"id,omitempty"`
}

// billSummary — 返回给 LLM 的精简账单字段
type billSummary struct {
	ID          string  `json:"id"`
	Item        string  `json:"item"`
	Amount      float64 `json:"amount"`
	Category1   string  `json:"category1"`
	Category2   string  `json:"category2"`
	Date        string  `json:"date"`
	PayType     string  `json:"pay_type"`
	Owner       string  `json:"owner"`
	ConsumeType string  `json:"consume_type"`
	Remark      string  `json:"remark"`
}

func toBillSummaries(bills []model.Bill) []billSummary {
	result := make([]billSummary, len(bills))
	for i, b := range bills {
		result[i] = billSummary{
			ID:          b.ID,
			Item:        b.Item,
			Amount:      b.Amount,
			Category1:   b.Category1,
			Category2:   b.Category2,
			Date:        b.Date,
			PayType:     b.PayType,
			Owner:       b.Owner,
			ConsumeType: b.ConsumeType,
			Remark:      b.Remark,
		}
	}
	return result
}

func (t *BookkeepingTool) queryBills(ec *ExecuteContext, args json.RawMessage) *Result {
	var a queryBillsArgs
	if err := json.Unmarshal(args, &a); err != nil {
		logging.L().Error("[bookkeeping] parse args", zap.Error(err))
	}

	limit := a.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	bills, total, err := t.billRepo.ListFiltered(ec.Ctx, ec.UserID, service.BillFilter{
		StartDate:   a.StartDate,
		EndDate:     a.EndDate,
		Category1:   a.Category,
		Category2:   a.Category2,
		Keyword:     a.Keyword,
		Owner:       a.Owner,
		OwnerEmpty:  a.OwnerIsEmpty,
		AmountMin:   a.AmountMin,
		AmountMax:   a.AmountMax,
		ConsumeType: a.ConsumeType,
		PayType:     a.PayType,
		SortBy:      a.SortBy,
		SortOrder:   a.SortOrder,
	}, limit, 0)
	if err != nil {
		return &Result{Success: false, Error: "query bills failed: " + err.Error()}
	}

	summaries := toBillSummaries(bills)
	result := map[string]interface{}{
		"bills": summaries,
		"total": total,
	}
	if total > int64(limit) {
		result["notice"] = fmt.Sprintf("共 %d 条记录，仅返回前 %d 条，请缩小筛选范围或用 limit 增大", total, limit)
	}
	data, _ := json.Marshal(result)
	return &Result{Success: true, Data: data}
}

func (t *BookkeepingTool) pushBillCard(ec *ExecuteContext, args json.RawMessage) *Result {
	var req struct {
		ID string `json:"id"`
	}
	if err := decodeArgs(args, &req); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	req.ID = strings.TrimSpace(req.ID)
	if req.ID == "" {
		return &Result{Success: false, Error: "id 必填"}
	}
	bill, err := t.billRepo.GetBill(ec.Ctx, ec.UserID, req.ID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return &Result{Success: false, Error: "账单不存在"}
		}
		logging.L().Error(fmt.Sprintf("[bookkeeping] push_card user=%s id=%s", ec.UserID, req.ID), zap.Error(err))
		return &Result{Success: false, Error: "读取账单失败"}
	}
	return resultJSON(map[string]any{
		"id":        bill.ID,
		"category1": bill.Category1,
		"category2": bill.Category2,
		"item":      bill.Item,
		"amount":    bill.Amount,
	})
}

func (t *BookkeepingTool) getBillByID(ec *ExecuteContext, args json.RawMessage) *Result {
	var a getBillArgs
	if err := json.Unmarshal(args, &a); err != nil {
		return &Result{Success: false, Error: "invalid args: " + err.Error()}
	}
	if a.ID == "" {
		return &Result{Success: false, Error: "id is required"}
	}

	bill, err := t.billRepo.GetBill(ec.Ctx, ec.UserID, a.ID)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}
	}

	data, _ := json.Marshal(bill)
	return &Result{Success: true, Data: data}
}
